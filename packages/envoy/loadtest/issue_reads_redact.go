package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

// The issue-read run (dispatch://INFRA-7290) reads production's own lines and production's own
// sizes, and this repository is public: nothing committed names a production issue key, project
// key, session id, slug, filename, artifact id, host, address, caller, credential or bucket. So
// every production name the run carries is replaced by a placeholder (placeholders), the same one
// wherever it appears: in the committed fixtures (redactLine), in the workload file and the rates
// (issue_reads_rates.go), and in the seed, which writes each issue, document and session at its
// placeholder. The map from each production name to its placeholder (map.json) is a run input on
// Dispatch, never committed.

// Placeholder forms (the contract's table). An issue's placeholder is its project's and a number;
// an artifact's slug is doc-<n>, or file-<n> for a file or an image, and its filename doc-<n>.md,
// or file-<n>.<its extension>, which is never a slug of its owner, so a filename line misses the
// slug probe on the stack as it did in production (resolveDocumentReference).
const (
	placeholderHost     = "dispatch.example.invalid"
	placeholderUUIDForm = "00000000-0000-4000-8000-%012d"
)

// placeholders is the map from each production name to its placeholder, assigned in the order the
// names first appear, and map.json's form. Artifacts are keyed by their production id; Refs holds
// the placeholder of a reference no artifact the census knows holds (a miss), keyed by its owner's
// kind, its owner and the reference (refKey). A census, when given, says what each reference
// resolves to, so a document's slug and filename take one number.
type placeholders struct {
	Projects   map[string]string              `json:"projects"`
	Issues     map[string]string              `json:"issues"`
	Sessions   map[string]string              `json:"sessions"`
	Artifacts  map[string]artifactPlaceholder `json:"artifacts"`
	Refs       map[string]string              `json:"refs"`
	Blocks     map[string]string              `json:"blocks"`
	Identities map[string]int                 `json:"identities"`
	Addresses  map[string]string              `json:"addresses"`
	UserAgents map[string]string              `json:"user_agents"`
	// Next is each counter's last number: "project", "artifact", "session", "block", "identity",
	// "address", "user_agent", and "issue <project placeholder>" per project.
	Next map[string]int `json:"next"`

	census *issueCensus
}

// artifactPlaceholder is one artifact's placeholders: its name, which is its slug and its key in
// targets.json, its filename and the fixed uuid the committed fixtures name it by (the stack's own
// uuid replaces it in targets.json, read after the seed).
type artifactPlaceholder struct {
	Name     string `json:"name"`
	Filename string `json:"filename"`
	UUID     string `json:"uuid"`
	Kind     string `json:"kind,omitempty"`
	// Number is the n of its placeholders.
	Number int `json:"number"`
}

func newPlaceholders(census *issueCensus) *placeholders {
	p := &placeholders{}
	p.init(census)
	return p
}

func (p *placeholders) init(census *issueCensus) {
	for _, m := range []*map[string]string{&p.Projects, &p.Issues, &p.Sessions, &p.Refs, &p.Blocks, &p.Addresses, &p.UserAgents} {
		if *m == nil {
			*m = map[string]string{}
		}
	}
	if p.Artifacts == nil {
		p.Artifacts = map[string]artifactPlaceholder{}
	}
	if p.Identities == nil {
		p.Identities = map[string]int{}
	}
	if p.Next == nil {
		p.Next = map[string]int{}
	}
	if census == nil {
		census = newIssueCensus()
	}
	p.census = census
}

// readPlaceholders reads map.json, or starts an empty map where the file does not exist.
func readPlaceholders(file string, census *issueCensus) (*placeholders, error) {
	p := &placeholders{}
	if err := readJSONFile(file, p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	p.init(census)
	return p, nil
}

func (p *placeholders) next(counter string) int {
	p.Next[counter]++
	return p.Next[counter]
}

// projectLetters is n written in the letters A to Z as a spreadsheet names its columns: 1 is A, 26
// Z, 27 AA.
func projectLetters(n int) string {
	var s []byte
	for ; n > 0; n = (n - 1) / 26 {
		s = append([]byte{byte('A' + (n-1)%26)}, s...)
	}
	return string(s)
}

// project is a project key's placeholder: PRJA, PRJB, ...
func (p *placeholders) project(key string) string {
	if ph, ok := p.Projects[key]; ok {
		return ph
	}
	ph := "PRJ" + projectLetters(p.next("project"))
	p.Projects[key] = ph
	return ph
}

// issue is an issue key's placeholder: its project's placeholder and its number in order of
// first appearance in that project (PRJA-7). A key with no project part is its own project's.
func (p *placeholders) issue(key string) string {
	if ph, ok := p.Issues[key]; ok {
		return ph
	}
	project := key
	if i := strings.LastIndexByte(key, '-'); i > 0 {
		project = key[:i]
	}
	prj := p.project(project)
	ph := prj + "-" + strconv.Itoa(p.next("issue "+prj))
	p.Issues[key] = ph
	return ph
}

// session is a session id's placeholder: session-<n>.
func (p *placeholders) session(id string) string {
	if ph, ok := p.Sessions[id]; ok {
		return ph
	}
	ph := "session-" + strconv.Itoa(p.next("session"))
	p.Sessions[id] = ph
	return ph
}

// artifact is an artifact's placeholders, by its production id: a document's doc-<n> and
// doc-<n>.md, a file's or an image's file-<n> and file-<n>.<its extension>. The census's kind and
// filename decide them; an artifact the census does not describe is taken for a document.
func (p *placeholders) artifact(id string) artifactPlaceholder {
	if ph, ok := p.Artifacts[id]; ok {
		return ph
	}
	a := p.census.artifacts[id]
	ph := placeholderArtifact(p.next("artifact"), a.Kind, a.Filename)
	p.Artifacts[id] = ph
	return ph
}

func placeholderArtifact(n int, kind, filename string) artifactPlaceholder {
	ph := artifactPlaceholder{Kind: kind, Number: n, UUID: fmt.Sprintf(placeholderUUIDForm, n)}
	if kind == "file" || kind == "image" {
		ph.Name = "file-" + strconv.Itoa(n)
		ph.Filename = ph.Name + "." + extensionOf(filename)
	} else {
		ph.Name = "doc-" + strconv.Itoa(n)
		ph.Filename = ph.Name + ".md"
	}
	return ph
}

var extensionGrammar = regexp.MustCompile(`^[a-z0-9]{1,10}$`)

// extensionOf is a filename's extension, lower-cased, or bin where it has none a placeholder can
// carry.
func extensionOf(filename string) string {
	if ext := strings.ToLower(strings.TrimPrefix(path.Ext(filename), ".")); extensionGrammar.MatchString(ext) {
		return ext
	}
	return "bin"
}

// slugGrammar is how Dispatch spells a slug (model.ArtifactSlug): lower-case letters and digits in
// runs joined by single dashes. A reference that is no slug is a filename.
var slugGrammar = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

func refKey(r ownerRef) string { return r.ownerKind + "/" + r.owner + "/" + r.ref }

// ref is the placeholder of a document reference as a line spelled it: the slug or the filename of
// the artifact the census resolves it to, in the spelling the line used; for a reference no known
// artifact holds, a placeholder of its own in the same spelling (a slug's doc-<n>, a filename's
// doc-<n>.md or file-<n>.<its extension>), which names nothing on the stack as it named nothing in
// production.
func (p *placeholders) ref(r ownerRef) string {
	if id, byFilename, ok := p.census.artifactOf(r); ok {
		ph := p.artifact(id)
		if byFilename {
			return ph.Filename
		}
		return ph.Name
	}
	key := refKey(r)
	if ph, ok := p.Refs[key]; ok {
		return ph
	}
	n := p.next("artifact")
	var ph string
	switch ext := strings.ToLower(strings.TrimPrefix(path.Ext(r.ref), ".")); {
	case slugGrammar.MatchString(r.ref):
		ph = "doc-" + strconv.Itoa(n)
	case ext == "md" || ext == "":
		ph = "doc-" + strconv.Itoa(n) + ".md"
	default:
		ph = "file-" + strconv.Itoa(n) + "." + extensionOf(r.ref)
	}
	p.Refs[key] = ph
	return ph
}

// block is a block id's placeholder, block-<n>: a block id is taken from its document's text.
func (p *placeholders) block(id string) string {
	if ph, ok := p.Blocks[id]; ok {
		return ph
	}
	ph := "block-" + strconv.Itoa(p.next("block"))
	p.Blocks[id] = ph
	return ph
}

// identity is the number of a caller or a credential's owner: the same person, session or subject
// takes the same number in the caller and in the credential fields.
func (p *placeholders) identity(id string) int {
	if n, ok := p.Identities[id]; ok {
		return n
	}
	n := p.next("identity")
	p.Identities[id] = n
	return n
}

// address is an address's placeholder, in TEST-NET-1 (192.0.2.<n>, RFC 5737).
func (p *placeholders) address(a string) string {
	if ph, ok := p.Addresses[a]; ok {
		return ph
	}
	ph := "192.0.2." + strconv.Itoa(p.next("address"))
	p.Addresses[a] = ph
	return ph
}

// keptUserAgentProducts are the clients whose product token a redacted line keeps: each names a
// program and its version, never a person. Any other user agent, and all that follows a kept
// product's first token (a browser's platform, a client's comment), is replaced.
var keptUserAgentProducts = map[string]bool{
	"Mozilla": true, "curl": true, "Bun": true, "Python-urllib": true, "Go-http-client": true, "node": true,
	"omp": true, "dispatch": true, "pi-envoy": true, "legion-daemon": true, issueReadsAgentProduct: true,
}

var userAgentVersion = regexp.MustCompile(`^[0-9A-Za-z._-]+$`)

// userAgent is a user agent as a redacted line keeps it: a kept product's first token
// (name/version), or user-agent-<n>. An empty one stays empty.
func (p *placeholders) userAgent(ua string) string {
	if ua == "" {
		return ""
	}
	token, _, _ := strings.Cut(ua, " ")
	if name, version, ok := strings.Cut(token, "/"); ok && keptUserAgentProducts[name] && userAgentVersion.MatchString(version) {
		return token
	}
	if ph, ok := p.UserAgents[ua]; ok {
		return ph
	}
	ph := "user-agent-" + strconv.Itoa(p.next("user_agent"))
	p.UserAgents[ua] = ph
	return ph
}

// credential is accesslog's credential field with its owner replaced: token:owner-<n>,
// service:subject-<n>, broker-token:person-<n>, broker-token:service:subject-<n>; shared-token
// names no owner and stays.
func (p *placeholders) credential(c string) (string, error) {
	if c == "shared-token" {
		return c, nil
	}
	kind, id, ok := strings.Cut(c, ":")
	if !ok || id == "" {
		return "", fmt.Errorf("credential: a value of no form the access line writes")
	}
	switch kind {
	case "token":
		return "token:owner-" + strconv.Itoa(p.identity(id)), nil
	case "service":
		return "service:subject-" + strconv.Itoa(p.identity(id)), nil
	case "broker-token":
		if service, ok := strings.CutPrefix(id, "service:"); ok {
			return "broker-token:service:subject-" + strconv.Itoa(p.identity(service)), nil
		}
		return "broker-token:person-" + strconv.Itoa(p.identity(id)), nil
	}
	return "", fmt.Errorf("credential: a kind %q the access line does not write", kind)
}

// redactedFieldsKept are the fields of an access line that name no caller, place or object: the
// line's time and level, the method and route pattern, the status and the timings, what a route
// noted of its own form (read_shape, a search's keyed hash and statement, a page's build), and
// where a read at a cut took its cut from (cut: as_of or token, never the cut itself).
var redactedFieldsKept = map[string]bool{
	"time": true, "level": true, "msg": true, "method": true, "route": true, "caller_kind": true,
	"status": true, "elapsed_ms": true, "bytes": true, "db_ms": true, "db_calls": true, "db_wait_ms": true,
	"roster_wait_ms": true, "read_shape": true, "cut": true, "search_key": true, "search_shape": true,
	"search_fallback": true, "web_build": true, "aborted": true,
}

// redactLine is the one redaction of the run: l with every production name replaced by its
// placeholder. The path's issue keys, project keys, session ids, document references, artifact
// ids and block ids become theirs (redactPath); caller becomes caller-<n>, credential its kind and
// owner-<n> (or subject-<n>, person-<n>), host the placeholder host, address and peer 192.0.2.<n>,
// and user_agent the product it names or user-agent-<n>. Every other field is kept only where it
// names nothing (redactedFieldsKept), and a field the redaction does not know refuses the line, so
// a field accesslog adds later cannot carry a name into a fixture.
func (p *placeholders) redactLine(l accessLine) (accessLine, error) {
	if !l.isRequest() {
		return accessLine{}, errors.New("not a request line: its msg is not " + strconv.Quote(accesslog.Message))
	}
	out := l.clone()
	for i, f := range out.fields {
		var err error
		value := f.value
		switch f.key {
		case "path":
			value, err = p.redactPath(l.get("route"), f.value)
		case "caller":
			if value != "" {
				value = "caller-" + strconv.Itoa(p.identity(f.value))
			}
		case "credential":
			value, err = p.credential(f.value)
		case "host":
			value = placeholderHost
		case "address", "peer":
			value = p.address(f.value)
		case "user_agent":
			value = p.userAgent(f.value)
		default:
			if !redactedFieldsKept[f.key] {
				err = fmt.Errorf("a field the redaction does not know: %s", f.key)
			}
		}
		if err != nil {
			return accessLine{}, err
		}
		out.fields[i].value = value
	}
	return out, nil
}

// redactPath is a line's path with each segment its route pattern names by a wildcard replaced by
// its placeholder. It refuses a path its route does not align with and a wildcard it does not know,
// since either could carry a name it would keep.
func (p *placeholders) redactPath(route, escaped string) (string, error) {
	rs := strings.Split(strings.Trim(route, "/"), "/")
	ps := strings.Split(strings.Trim(escaped, "/"), "/")
	if len(rs) != len(ps) {
		return "", fmt.Errorf("path: it does not align with its route %s", route)
	}
	var owner ownerRef
	out := make([]string, len(rs))
	for i, r := range rs {
		if !strings.HasPrefix(r, "{") {
			if r != ps[i] {
				return "", fmt.Errorf("path: it does not align with its route %s", route)
			}
			out[i] = r
			continue
		}
		raw, err := url.PathUnescape(ps[i])
		if err != nil {
			return "", fmt.Errorf("path: segment %d: %w", i+1, err)
		}
		prev := ""
		if i > 0 {
			prev = rs[i-1]
		}
		var ph string
		switch {
		case r == "{key}" && prev == "issues":
			owner = ownerRef{ownerKind: "issue", owner: raw}
			ph = p.issue(raw)
		case r == "{key}" && prev == "projects":
			owner = ownerRef{ownerKind: "project", owner: raw}
			ph = p.project(raw)
		case r == "{session_id}" && prev == "agents":
			owner = ownerRef{ownerKind: "session", owner: raw}
			ph = p.session(raw)
		case r == "{slug}" && prev == "artifacts" && owner.ownerKind != "":
			owner.ref = raw
			ph = p.ref(owner)
		case r == "{id}" && prev == "artifacts":
			ph = p.artifact(raw).UUID
		case r == "{number}":
			if _, err := strconv.Atoi(raw); err != nil {
				return "", fmt.Errorf("path: a version number that is no number")
			}
			ph = raw
		case r == "{block_id}":
			ph = p.block(raw)
		default:
			return "", fmt.Errorf("path: a wildcard the redaction does not know: %s of %s", r, route)
		}
		out[i] = url.PathEscape(ph)
	}
	return "/" + strings.Join(out, "/"), nil
}

// readAccessLines reads a file of access lines, one a line, as the committed fixtures hold them:
// a line that starts with # is a header, and a blank line is skipped. A line in the capture's
// form (<timestamp>\t<window>\t<line>) is read for its last field.
func readAccessLines(file string) ([]accessLine, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	var lines []accessLine
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	for n := 1; sc.Scan(); n++ {
		text := sc.Text()
		if i := strings.LastIndexByte(text, '\t'); i >= 0 {
			text = text[i+1:]
		}
		if strings.TrimSpace(text) == "" || strings.HasPrefix(text, "#") {
			continue
		}
		l, err := parseAccessLine(text)
		if err != nil {
			return nil, fmt.Errorf("%s line %d: %w", file, n, err)
		}
		lines = append(lines, l)
	}
	return lines, sc.Err()
}

// runIssueReadsRedact writes a fixture of redacted access lines from a file of production lines:
// each line redacted by redactLine under the placeholders of -map (read where the file exists,
// written back after, so the fixtures of one capture name one placeholder per name) and, with
// -census, the census's knowledge of each document's slug and filename. It writes nothing when any
// line is refused, and names the line.
func runIssueReadsRedact(args []string) error {
	fs := flag.NewFlagSet("issue-reads-redact", flag.ExitOnError)
	in := fs.String("in", "", "production access lines, one a line (the capture's <timestamp>\\t<window>\\t<line> form too)")
	out := fs.String("out", "", "the fixture to write")
	censusFile := fs.String("census", "", "the census's JSON lines (census.sh), so a document's slug and filename take one placeholder")
	mapFile := fs.String("map", "", "map.json: the placeholders to keep, written back with the names this file adds (never committed)")
	header := fs.String("header", "", "a header line for the fixture, written first after #")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if *in == "" || *out == "" || *mapFile == "" {
		return errors.New("-in, -out and -map are required")
	}
	var census *issueCensus
	if *censusFile != "" {
		var err error
		if census, err = readIssueCensus(*censusFile); err != nil {
			return err
		}
	}
	p, err := readPlaceholders(*mapFile, census)
	if err != nil {
		return err
	}
	lines, err := readAccessLines(*in)
	if err != nil {
		return err
	}
	var b strings.Builder
	if *header != "" {
		b.WriteString("# " + *header + "\n")
	}
	for i, l := range lines {
		redacted, err := p.redactLine(l)
		if err != nil {
			return fmt.Errorf("%s: line %d of its access lines: %w", *in, i+1, err)
		}
		b.WriteString(redacted.String() + "\n")
	}
	if err := os.WriteFile(*out, []byte(b.String()), 0o644); err != nil {
		return err
	}
	if err := writeJSONOut(*mapFile, p, true); err != nil {
		return err
	}
	fmt.Printf("%s: %d lines redacted into %s\n", *in, len(lines), *out)
	return nil
}
