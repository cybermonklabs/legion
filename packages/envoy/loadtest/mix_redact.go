package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

// The redaction of a request line, which mix-fetch applies to every line before it counts it and
// mix-redact applies to a captured line before it enters the tree as a fixture: the caller, the
// session ids, the address, the host and the peer become placeholders, each value one placeholder
// for the whole run so that distinct callers stay distinct. A fixture's keys become FIXT-<n> and
// its other ids placeholder uuids too; the mix keeps keys and uuids, which the replay draws its
// items by, and replaces every other value a path's wildcard took.

// redactProject is the Google project a fixture's entry names in place of the one it was read from.
const redactProject = "example-project"

// redactor maps each identifying value of a run to its placeholder.
type redactor struct {
	// fixture is whether the run writes a fixture: keys and uuids become placeholders, and the
	// host, address and peer placeholders. Otherwise (mix-fetch) keys and uuids stay, and the
	// host, address and peer, which no part of the mix reads, are dropped.
	fixture bool
	values  map[string]map[string]string
}

func newRedactor(fixture bool) *redactor {
	return &redactor{fixture: fixture, values: map[string]map[string]string{}}
}

// placeholder is value's placeholder of class, made by format from the class's count of values so
// far the first time value is seen.
func (r *redactor) placeholder(class, value, format string) string {
	seen := r.values[class]
	if seen == nil {
		seen = map[string]string{}
		r.values[class] = seen
	}
	if p, ok := seen[value]; ok {
		return p
	}
	p := fmt.Sprintf(format, len(seen)+1)
	seen[value] = p
	return p
}

func (r *redactor) issueKey(key string) string { return r.placeholder("key", key, "FIXT-%d") }

// projectKey is a project key's placeholder: FIXT for the first, FIXT2 and on for the next.
func (r *redactor) projectKey(key string) string {
	if p := r.placeholder("project", key, "FIXT%d"); p != "FIXT1" {
		return p
	}
	return "FIXT"
}

func (r *redactor) uuid(id string) string {
	return r.placeholder("uuid", strings.ToLower(id), "00000000-0000-4000-8000-%012d")
}

func (r *redactor) person(email string) string {
	return r.placeholder("person", strings.ToLower(email), "person-%d@example.com")
}

// session is a session id's placeholder: in a fixture a uuid of its own run (variant 9, where
// every other id's is variant 8), so its line keeps the shape of the real one and no session's
// placeholder is the text of a document's; in the mix session-<n>, which no reader can take for
// an id.
func (r *redactor) session(id string) string {
	if r.fixture && uuidShape.MatchString(id) {
		return r.placeholder("session", strings.ToLower(id), "00000000-0000-4000-9000-%012d")
	}
	return r.placeholder("session", id, "session-%d")
}

// caller is the placeholder of a caller id of kind, or of a credential's holder: a person's email,
// a session's id, `service:<subject>`, or other text.
func (r *redactor) caller(kind, id string) string {
	switch {
	case id == "":
		return ""
	case uuidShape.MatchString(id), kind == accesslog.KindSession:
		return r.session(id)
	case strings.Contains(id, "@"):
		return r.person(id)
	case strings.HasPrefix(id, "service:"):
		return "service:" + r.placeholder("service", id, "service-%d")
	}
	return r.placeholder("caller", id, "caller-%d")
}

// credential is the line's credential with its holder replaced: `token:<owner>` keeps `token:`.
func (r *redactor) credential(credential string) string {
	kind, holder, ok := strings.Cut(credential, ":")
	if !ok {
		return credential
	}
	return kind + ":" + r.caller(kind, holder)
}

// host is a fixture's placeholder of a request's Host: the in-cluster Service's name and the
// tailnet's name each keep their kind, so a fixture still tells the two paths apart, and the port.
func (r *redactor) host(host string) string {
	name, port, err := net.SplitHostPort(host)
	hasPort := err == nil
	if !hasPort {
		name = host
	}
	switch {
	case strings.HasSuffix(name, ".svc.cluster.local"):
		name = "dispatch.svc.example.internal"
	case strings.HasSuffix(name, ".ts.net"):
		name = "dispatch.example.internal"
	default:
		name = r.placeholder("host", name, "host-%d.example.internal")
	}
	if hasPort {
		return name + ":" + port
	}
	return name
}

// address is a fixture's placeholder of an address: one of the documentation ranges of RFC 5737
// and RFC 3849, by the address's family.
func (r *redactor) address(address string) string {
	ip, err := netip.ParseAddr(address)
	switch {
	case err != nil:
		return r.placeholder("address", address, "address-%d")
	case ip.Is4():
		return r.placeholder("ipv4", address, "192.0.2.%d")
	}
	return r.placeholder("ipv6", address, "2001:db8::%x")
}

// hole is the placeholder of the value a path's wildcard name took.
func (r *redactor) hole(name, value string) string {
	switch {
	case name == "session_id":
		return r.session(value)
	case !keyOrUUID(value):
		return r.placeholder("hole."+name, value, name+"-%d")
	case !r.fixture || numberShape.MatchString(value):
		return value
	case issueKeyShape.MatchString(value):
		return r.issueKey(value)
	case projectKeyShape.MatchString(value):
		return r.projectKey(value)
	}
	return r.uuid(value)
}

// path is the line's path with each wildcard's value replaced (hole). A path that does not have
// its route's shape (an unmatched path) is caller text: a fixture replaces every key, uuid and
// email in it, and the mix keeps it, since no part of the mix reads it.
func (r *redactor) path(route, path string) string {
	var holes []lineField
	if strings.Contains(route, "{") {
		holes = pathHoles(route, path)
	}
	if holes == nil {
		if r.fixture {
			return r.text(path)
		}
		return path
	}
	pattern := strings.Split(strings.TrimPrefix(route, "/"), "/")
	segments := strings.Split(strings.TrimPrefix(path, "/"), "/")
	for i, part := range pattern {
		if !strings.HasPrefix(part, "{") || !strings.HasSuffix(part, "}") {
			continue
		}
		hole := holes[0]
		holes = holes[1:]
		if strings.HasSuffix(part, "...}") {
			segments = append(segments[:i], r.hole(hole.Key, hole.Value))
			break
		}
		segments[i] = r.hole(hole.Key, hole.Value)
	}
	return "/" + strings.Join(segments, "/")
}

var (
	textEmail    = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}`)
	textIssueKey = regexp.MustCompile(`\b[A-Z][A-Z0-9]*-[0-9]+\b`)
	textTailnet  = regexp.MustCompile(`[A-Za-z0-9.-]+\.ts\.net`)
)

// text is free text with every uuid, email, issue key and tailnet name in it replaced.
func (r *redactor) text(s string) string {
	s = uuidPattern.ReplaceAllStringFunc(s, r.uuid)
	s = textEmail.ReplaceAllStringFunc(s, r.person)
	s = textIssueKey.ReplaceAllStringFunc(s, r.issueKey)
	return textTailnet.ReplaceAllStringFunc(s, r.host)
}

// fields redacts a request line's fields in place and returns them.
func (r *redactor) fields(fields []lineField) []lineField {
	var route, kind string
	for _, field := range fields {
		switch field.Key {
		case "route":
			route = field.Value
		case "caller_kind":
			kind = field.Value
		}
	}
	for i, field := range fields {
		switch field.Key {
		case "path":
			fields[i].Value = r.path(route, field.Value)
		case "caller":
			fields[i].Value = r.caller(kind, field.Value)
		case "credential":
			fields[i].Value = r.credential(field.Value)
		case "host":
			fields[i].Value = r.dropOr(r.host, field.Value)
		case "address", "peer":
			fields[i].Value = r.dropOr(r.address, field.Value)
		}
	}
	return fields
}

// dropOr is value's placeholder in a fixture, and nothing in the mix.
func (r *redactor) dropOr(placeholder func(string) string, value string) string {
	if !r.fixture || value == "" {
		return ""
	}
	return placeholder(value)
}

// line is a captured line, in either form, redacted for a fixture. A request line's fields are
// redacted as fields redacts them. Any other line of the JSON form, such as an envelope's, has
// every string in it, at any depth, but its message, msg and time replaced by the placeholder
// <member>-redacted, so its member names, its JSON types and its numbers stay as captured.
func (r *redactor) line(text string) (string, error) {
	fields, err := parseLineFields(text)
	if err != nil {
		return "", err
	}
	if len(fields) == 0 || fields[0].Kind == lineText || namesRequestMessage(fields) {
		return renderLineFields(r.fields(fields)), nil
	}
	for i, field := range fields {
		switch {
		case field.Key == "message" || field.Key == "msg" || field.Key == "time":
		case field.Kind == lineJSONString:
			fields[i].Value = field.Key + "-redacted"
		default:
			dec := json.NewDecoder(strings.NewReader(field.Value))
			dec.UseNumber()
			var out bytes.Buffer
			if err := jsonPlaceholders(dec, &out, field.Key); err != nil {
				return "", fmt.Errorf("the member %s: %w", field.Key, err)
			}
			fields[i].Value = out.String()
		}
	}
	return renderLineFields(fields), nil
}

// jsonPlaceholders copies the next JSON value of dec, a decoder that keeps numbers' text
// (UseNumber), to out in its own order, with each string in it the placeholder of the member it is
// of (key), an array's elements being of the array's member.
func jsonPlaceholders(dec *json.Decoder, out *bytes.Buffer, key string) error {
	token, err := dec.Token()
	if err != nil {
		return err
	}
	switch t := token.(type) {
	case json.Delim:
		end := byte('}')
		if t == '[' {
			end = ']'
		}
		out.WriteByte(byte(t))
		for first := true; dec.More(); first = false {
			if !first {
				out.WriteByte(',')
			}
			member := key
			if t == '{' {
				name, err := dec.Token()
				if err != nil {
					return err
				}
				member, _ = name.(string)
				writeJSONString(out, member)
				out.WriteByte(':')
			}
			if err := jsonPlaceholders(dec, out, member); err != nil {
				return err
			}
		}
		if _, err := dec.Token(); err != nil {
			return err
		}
		out.WriteByte(end)
	case string:
		writeJSONString(out, key+"-redacted")
	case json.Number:
		out.WriteString(t.String())
	case bool:
		out.WriteString(strconv.FormatBool(t))
	case nil:
		out.WriteString("null")
	}
	return nil
}

// entry is a captured entry redacted for a fixture: its line redacted (line), its log and its
// resource renamed to the placeholder project, and every resource label but the namespace and the
// container dropped.
func (r *redactor) entry(entry loggingEntry) (loggingEntry, error) {
	line, err := r.line(entry.line())
	if err != nil {
		return loggingEntry{}, err
	}
	if len(entry.JSONPayload) > 0 {
		entry.JSONPayload = json.RawMessage(line)
	} else {
		entry.TextPayload = line
	}
	if _, log, ok := strings.Cut(entry.LogName, "/logs/"); ok {
		entry.LogName = "projects/" + redactProject + "/logs/" + log
	}
	if entry.Resource != nil {
		labels := map[string]string{}
		for _, keep := range []string{"namespace_name", "container_name"} {
			if v, ok := entry.Resource.Labels[keep]; ok {
				labels[keep] = v
			}
		}
		if _, ok := entry.Resource.Labels["project_id"]; ok {
			labels["project_id"] = redactProject
		}
		entry.Resource = &loggingResource{Type: entry.Resource.Type, Labels: labels}
	}
	return entry, nil
}

// answerFreeText are the fields of a Dispatch answer whose strings are text a person or a session
// wrote or named (a document's name, a version's summary, a session's machine and working
// directory): a fixture holds a placeholder for each.
var answerFreeText = map[string]bool{
	"body": true, "cwd": true, "description": true, "host": true, "machine": true, "markdown": true,
	"name": true, "owner": true, "pane": true, "session_title": true, "summary": true, "text": true,
	"title": true, "tmux": true,
}

// answer is a captured HTTP answer (curl -i: its status line, its headers, a blank line and its
// body) redacted for a fixture. Its status line and headers stay, each key, uuid and email in a
// header replaced (text) before the body's, so the key a Link header names is FIXT-1 in each
// answer of one issue; its JSON body is reduced to the first item of each list, each free-text
// field (answerFreeText) a placeholder and every other string redacted as text, the project field
// a project key's placeholder. Content-Length is the redacted body's, and curl's Transfer-Encoding
// (curl writes the body it de-chunked) becomes it, so the fixture reads as one HTTP answer.
func (r *redactor) answer(raw []byte) ([]byte, error) {
	head, body, ok := bytes.Cut(raw, []byte("\r\n\r\n"))
	if !ok {
		return nil, errors.New("the answer has no blank line after its headers")
	}
	lines := strings.Split(string(head), "\r\n")
	length := -1
	for i, line := range lines[1:] {
		name, _, _ := strings.Cut(line, ":")
		switch strings.ToLower(name) {
		case "content-length", "transfer-encoding":
			length = i + 1
		default:
			lines[i+1] = r.text(line)
		}
	}
	var redacted bytes.Buffer
	if len(bytes.TrimSpace(body)) > 0 {
		dec := json.NewDecoder(bytes.NewReader(body))
		dec.UseNumber()
		if err := r.answerJSON(dec, &redacted, ""); err != nil {
			return nil, fmt.Errorf("the answer's body: %w", err)
		}
		if bytes.HasSuffix(body, []byte("\n")) {
			redacted.WriteByte('\n')
		}
	}
	if length > 0 {
		lines[length] = "Content-Length: " + strconv.Itoa(redacted.Len())
	}
	var out bytes.Buffer
	for _, line := range lines {
		out.WriteString(line + "\r\n")
	}
	out.WriteString("\r\n")
	out.Write(redacted.Bytes())
	return out.Bytes(), nil
}

// answerJSON copies the next JSON value of dec to out, redacted, in its own key order; key is the
// field the value is of.
func (r *redactor) answerJSON(dec *json.Decoder, out *bytes.Buffer, key string) error {
	token, err := dec.Token()
	if err != nil {
		return err
	}
	switch t := token.(type) {
	case json.Delim:
		switch t {
		case '{':
			if err := r.answerObject(dec, out); err != nil {
				return err
			}
		case '[':
			if err := r.answerList(dec, out, key); err != nil {
				return err
			}
		}
		if _, err := dec.Token(); err != nil {
			return err
		}
	case string:
		switch {
		case answerFreeText[key]:
			t = key + "-redacted"
		case key == "project" && projectKeyShape.MatchString(t):
			t = r.projectKey(t)
		default:
			t = r.text(t)
		}
		writeJSONString(out, t)
	case json.Number:
		out.WriteString(t.String())
	case bool:
		out.WriteString(strconv.FormatBool(t))
	case nil:
		out.WriteString("null")
	}
	return nil
}

// answerObject redacts a JSON object's values (the opening '{' already read, the closing '}' left
// for answerJSON's delim token read).
func (r *redactor) answerObject(dec *json.Decoder, out *bytes.Buffer) error {
	out.WriteByte('{')
	for first := true; dec.More(); first = false {
		name, err := dec.Token()
		if err != nil {
			return err
		}
		if !first {
			out.WriteByte(',')
		}
		writeJSONString(out, name.(string))
		out.WriteByte(':')
		if err := r.answerJSON(dec, out, name.(string)); err != nil {
			return err
		}
	}
	out.WriteByte('}')
	return nil
}

// answerList redacts a JSON array's first element and drops the rest (the opening '[' already read,
// the closing ']' left for answerJSON's delim token read).
func (r *redactor) answerList(dec *json.Decoder, out *bytes.Buffer, key string) error {
	out.WriteByte('[')
	if dec.More() {
		if err := r.answerJSON(dec, out, key); err != nil {
			return err
		}
		for dec.More() {
			var skipped json.RawMessage
			if err := dec.Decode(&skipped); err != nil {
				return err
			}
		}
	}
	out.WriteByte(']')
	return nil
}

func writeJSONString(out *bytes.Buffer, s string) {
	b, _ := json.Marshal(s)
	out.Write(b)
}

// runMixRedact is loadgen mix-redact.
func runMixRedact(args []string) error {
	fs := newCommandFlagSet("mix-redact", "", "")
	in := fs.String("in", "", "the captured file: a page of `gcloud logging read --format=json`, with -line one stderr line of the JSON form, or with -answer a `curl -sS -i` answer (required)")
	out := fs.String("out", "", "where the redacted fixture is written (required)")
	entry := fs.Int("entry", 0, "the index of the page's entry the fixture keeps")
	line := fs.Bool("line", false, "the file is one line of the JSON form as the server wrote it to stderr, written redacted as one line")
	answer := fs.Bool("answer", false, "the file is an HTTP answer, not a page of request lines")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen mix-redact -in <page.json> [-entry <n>] -out <fixture.json>")
		_, _ = fmt.Fprintln(fs.Output(), "       loadgen mix-redact -line -in <line.json> -out <fixture.line.json>")
		_, _ = fmt.Fprintln(fs.Output(), "       loadgen mix-redact -answer -in <answer.http> -out <fixture.http>")
		_, _ = fmt.Fprintln(fs.Output(), "Reduces a page of request lines read from the request-log view to one entry and redacts")
		_, _ = fmt.Fprintln(fs.Output(), "it with mix-fetch's redaction (caller, session ids, address, host and peer to placeholders,")
		_, _ = fmt.Fprintln(fs.Output(), "keys to FIXT-<n>, ids to placeholder uuids), in either form; an entry of the JSON form that")
		_, _ = fmt.Fprintln(fs.Output(), "is no request line keeps its message, msg and time, and every other string becomes")
		_, _ = fmt.Fprintln(fs.Output(), "<member>-redacted. With -line it redacts one stderr line of the JSON form the same way, and")
		_, _ = fmt.Fprintln(fs.Output(), "with -answer a captured HTTP answer.")
		fs.PrintDefaults()
	}
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *in == "":
		return errors.New("-in is required: the captured file")
	case *out == "":
		return errors.New("-out is required: where the fixture is written")
	case *line && *answer:
		return errors.New("-line and -answer are two kinds of captured file: give one")
	}
	raw, err := os.ReadFile(*in)
	if err != nil {
		return err
	}
	redacted, err := mixRedact(raw, *answer, *line, *entry)
	if err != nil {
		return fmt.Errorf("%s: %w", *in, err)
	}
	return os.WriteFile(*out, redacted, 0o644)
}

// mixRedact is the fixture mix-redact writes from raw: an HTTP answer (answer), one stderr line of
// the JSON form (line), else entry index of a page of entries.
func mixRedact(raw []byte, answer, line bool, index int) ([]byte, error) {
	r := newRedactor(true)
	switch {
	case answer:
		return r.answer(raw)
	case line:
		text, err := jsonLineOf(raw)
		if err != nil {
			return nil, err
		}
		redacted, err := r.line(text)
		if err != nil {
			return nil, err
		}
		return []byte(redacted + "\n"), nil
	}
	var page []json.RawMessage
	if err := json.Unmarshal(raw, &page); err != nil {
		return nil, fmt.Errorf("not a JSON page of entries: %w", err)
	}
	if index < 0 || index >= len(page) {
		return nil, fmt.Errorf("the page holds %d entries, so it has no entry %d", len(page), index)
	}
	var e loggingEntry
	if err := json.Unmarshal(page[index], &e); err != nil {
		return nil, fmt.Errorf("entry %d: %w", index, err)
	}
	e, err := r.entry(e)
	if err != nil {
		return nil, fmt.Errorf("entry %d: %w", index, err)
	}
	return fixturePage(e)
}

// jsonLineOf is raw as one line of the JSON form, refused where it is not one.
func jsonLineOf(raw []byte) (string, error) {
	text := strings.TrimSpace(string(raw))
	if !strings.HasPrefix(text, "{") || strings.Contains(text, "\n") {
		return "", errors.New("not one line of the JSON form: one JSON object on one line")
	}
	return text, nil
}

// fixturePage is the one-entry page a fixture holds, in the shape of `gcloud logging read
// --format=json`.
func fixturePage(e loggingEntry) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode([]loggingEntry{e}); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// runMixWrap is loadgen mix-wrap.
func runMixWrap(args []string) error {
	fs := newCommandFlagSet("mix-wrap", "", "")
	envelope := fs.String("envelope", "", "a one-entry page of a JSON entry of the server's container, redacted by mix-redact (required)")
	line := fs.String("line", "", "one stderr line of the JSON form, redacted by mix-redact -line (required)")
	out := fs.String("out", "", "where the one-entry page is written (required)")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen mix-wrap -envelope <envelope.json> -line <fixture.line.json> -out <fixture.json>")
		_, _ = fmt.Fprintln(fs.Output(), "Writes the line as Cloud Logging holds it: a one-entry page whose jsonPayload is the line")
		_, _ = fmt.Fprintln(fs.Output(), "less its severity, whose severity and timestamp are the line's, and whose resource and log")
		_, _ = fmt.Fprintln(fs.Output(), "name are the envelope's.")
		fs.PrintDefaults()
	}
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *envelope == "":
		return errors.New("-envelope is required: the entry whose resource and log name the line takes")
	case *line == "":
		return errors.New("-line is required: the line to wrap")
	case *out == "":
		return errors.New("-out is required: where the page is written")
	}
	env, err := os.ReadFile(*envelope)
	if err != nil {
		return err
	}
	raw, err := os.ReadFile(*line)
	if err != nil {
		return err
	}
	wrapped, err := mixWrap(env, raw)
	if err != nil {
		return fmt.Errorf("%s in %s: %w", *line, *envelope, err)
	}
	return os.WriteFile(*out, wrapped, 0o644)
}

// mixWrap is line's Cloud Logging form in envelope, a one-entry page: the entry's jsonPayload is
// the line less its severity, its severity is the line's, as GKE's logging agent moves it, its
// timestamp is the line's time, which requestLineOf reads before the line's own, and its resource
// and log name are the envelope's. The envelope's insertId and receiveTimestamp are its own
// entry's, so the page carries neither.
func mixWrap(envelope, line []byte) ([]byte, error) {
	var page []loggingEntry
	if err := json.Unmarshal(envelope, &page); err != nil {
		return nil, fmt.Errorf("the envelope is not a JSON page of entries: %w", err)
	}
	if len(page) != 1 {
		return nil, fmt.Errorf("the envelope holds %d entries, not one", len(page))
	}
	text, err := jsonLineOf(line)
	if err != nil {
		return nil, err
	}
	fields, err := parseLineFields(text)
	if err != nil {
		return nil, err
	}
	e := loggingEntry{LogName: page[0].LogName, Resource: page[0].Resource}
	payload := make([]lineField, 0, len(fields))
	var at string
	for _, field := range fields {
		switch field.Key {
		case "severity":
			e.Severity = field.Value
			continue
		case "time":
			at = field.Value
		}
		payload = append(payload, field)
	}
	if e.Severity == "" {
		return nil, errors.New("the line has no severity")
	}
	if e.Timestamp, err = time.Parse(time.RFC3339Nano, at); err != nil {
		return nil, fmt.Errorf("the line's time %q: %w", at, err)
	}
	e.JSONPayload = json.RawMessage(renderLineFields(payload))
	return fixturePage(e)
}
