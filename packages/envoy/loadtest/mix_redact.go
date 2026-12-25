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

const redactProject = "example-project"

type redactor struct {
	fixture bool
	values  map[string]map[string]string
}

func newRedactor(fixture bool) *redactor {
	return &redactor{fixture: fixture, values: map[string]map[string]string{}}
}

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

func (r *redactor) session(id string) string {
	if r.fixture && uuidShape.MatchString(id) {
		return r.placeholder("session", strings.ToLower(id), "00000000-0000-4000-9000-%012d")
	}
	return r.placeholder("session", id, "session-%d")
}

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

func (r *redactor) credential(credential string) string {
	kind, holder, ok := strings.Cut(credential, ":")
	if !ok {
		return credential
	}
	return kind + ":" + r.caller(kind, holder)
}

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

func (r *redactor) hole(name, value string) string {
	switch {
	case name == "session_id":
		return r.session(value)
	case !keyOrUUID(value):
		return r.placeholder("hole."+name, value, redactedHoleFormat(name))
	case !r.fixture || numberShape.MatchString(value):
		return value
	case issueKeyShape.MatchString(value):
		return r.issueKey(value)
	case projectKeyShape.MatchString(value):
		return r.projectKey(value)
	}
	return r.uuid(value)
}

func redactedHoleFormat(name string) string { return name + "-%d" }

func isRedactedHoleValue(name, value string) bool {
	format := redactedHoleFormat(name)
	var n int
	_, err := fmt.Sscanf(value, format, &n)
	return err == nil && n > 0 && fmt.Sprintf(format, n) == value
}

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

func (r *redactor) text(s string) string {
	s = uuidPattern.ReplaceAllStringFunc(s, r.uuid)
	s = textEmail.ReplaceAllStringFunc(s, r.person)
	s = textIssueKey.ReplaceAllStringFunc(s, r.issueKey)
	return textTailnet.ReplaceAllStringFunc(s, r.host)
}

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

func (r *redactor) dropOr(placeholder func(string) string, value string) string {
	if !r.fixture || value == "" {
		return ""
	}
	return placeholder(value)
}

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

var answerFreeText = map[string]bool{
	"body": true, "cwd": true, "description": true, "host": true, "machine": true, "markdown": true,
	"name": true, "owner": true, "pane": true, "session_title": true, "summary": true, "text": true,
	"title": true, "tmux": true,
}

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

func jsonLineOf(raw []byte) (string, error) {
	text := strings.TrimSpace(string(raw))
	if !strings.HasPrefix(text, "{") || strings.Contains(text, "\n") {
		return "", errors.New("not one line of the JSON form: one JSON object on one line")
	}
	return text, nil
}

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
