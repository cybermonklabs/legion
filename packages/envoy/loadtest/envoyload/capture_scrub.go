// Package envoyload is the Envoy delivery harness, whose interface README.md in this directory
// gives. This file holds `loadgen envoy-capture scrub`, which turns a spike Job's raw captures
// into files a public repository may hold.
//
// The scrub reads a raw capture tree (-in) and the private values its run named (-rules), and
// writes a new tree (-out) in which:
//   - each declared value is replaced by its placeholder wherever it stands as a token of its own,
//     with no ASCII letter or digit beside it: the same placeholder for the same value in every
//     file and every path, so a node, a bucket or a registry that links two records still links
//     them. Placeholders are numbered by kind, in the order the rules file declares the values:
//     host-<n>.example, bucket-<n>, domain-<n> and identity-<n>. Domain placeholders contain no
//     dot, so a label key `<domain>/omp-session` becomes `domain-<n>/omp-session`;
//   - every credential the rules of credentialRules find becomes <removed>: a header's value, a
//     JSON field named as a credential, a setting or a flag's value, a URL's user info, a bearer
//     token and the known token shapes;
//   - every other byte is as it was: times, ids, generations and counts, so relative timing and
//     the joins on ids nobody declared private hold.
//
// A byte-exact file is copied unchanged: a NATS wire capture (`.wire`), whose MSG and HMSG frames
// count their own bytes; a gzip file, such as a heap profile, whose content is compressed and
// length-prefixed; and any other file that is not UTF-8 text. The scrub reads such a file (a gzip
// file decompressed) and refuses one that names a declared value or holds a credential, rather
// than corrupt its framing. The spike's cluster uses public fixture names alone, so its wire
// captures need no substitution.
//
// The scrub writes nothing and names every finding when any output would still name a declared
// value (inside a longer word), hold a credential, name a gs:// URL, a host below .internal, a
// ts.net host or a label or annotation key under a domain outside publicLabelDomains, when a JSON
// file would no longer parse, and for a symbolic link or another file that is not regular. A
// finding names its file and line, never the text, and a file whose path names a private value by
// its index alone. The output's scrub-manifest.json names each file with its mode, size, SHA-256,
// replacements by placeholder and credentials removed, and never a declared value.
package envoyload

import (
	"bufio"
	"bytes"
	"cmp"
	"compress/gzip"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

const captureUsage = `usage: loadgen envoy-capture scrub -in <raw dir> -out <new dir> -rules <file>`

// scrubManifestName is the file the scrub writes at the root of its output.
const scrubManifestName = "scrub-manifest.json"

// removed stands in for each credential the scrub removes.
const removed = "<removed>"

// maxDecompressed bounds the content the scrub decompresses from one gzip file to read it.
const maxDecompressed = 1 << 30

// Capture runs `loadgen envoy-capture`, whose one subcommand is scrub (this file's comment).
func Capture(args []string, stdout io.Writer) error {
	if len(args) == 0 || args[0] != "scrub" {
		return errors.New(captureUsage)
	}
	fl := flag.NewFlagSet("envoy-capture scrub", flag.ContinueOnError)
	in := fl.String("in", "", "the raw capture directory, as the spike Job's capture.tgz unpacks")
	out := fl.String("out", "", "the directory to write; it must not exist, and its parent must")
	rulesPath := fl.String("rules", "", `the private values: one "<kind> <value>" a line, kind host, bucket, domain or identity`)
	if err := fl.Parse(args[1:]); err != nil {
		return err
	}
	if *in == "" || *out == "" || *rulesPath == "" {
		return errors.New("-in, -out and -rules are required; " + captureUsage)
	}
	if fl.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q; %s", fl.Arg(0), captureUsage)
	}
	f, err := os.Open(*rulesPath)
	if err != nil {
		return err
	}
	declared, err := parseScrubRules(f)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("-rules: %w", err)
	}
	m, err := scrubTree(*in, *out, declared)
	if err != nil {
		return err
	}
	total := 0
	for _, p := range m.Placeholders {
		total += p.Replacements
	}
	fmt.Fprintf(stdout, "scrubbed %d files into %s: %d replacements, %d credentials removed\n", len(m.Files), *out, total, m.CredentialsRemoved)
	for _, p := range m.Placeholders {
		fmt.Fprintf(stdout, "  %s (%s): %d\n", p.Placeholder, p.Kind, p.Replacements)
	}
	return nil
}

// privateValue is one value of the rules file.
type privateValue struct {
	kind string
	// lower is the value in ASCII lower case: every match ignores ASCII case.
	lower       []byte
	placeholder string
	// line is the value's line in the rules file, which a message names in its place.
	line int
}

var placeholderFormats = map[string]string{
	"host":     "host-%d.example",
	"bucket":   "bucket-%d",
	"domain":   "domain-%d",
	"identity": "identity-%d",
}

// parseScrubRules reads a rules file: one "<kind> <value>" a line, `#` comments and blank lines
// aside. It returns the values in the order they are declared, and refuses a file that declares
// none (a scrub with no private value would pass a private name it was never told), a kind it
// does not know, a value under three bytes, one with a byte that is not printable ASCII, a value of
// digits alone under ten (it could match inside a time), one value declared under two kinds, and
// a value that is part of the text the scrub writes (a placeholder, or <removed>), which no output
// could then be told free of. No message names a value: each names its line.
func parseScrubRules(r io.Reader) ([]*privateValue, error) {
	var values []*privateValue
	seen := map[string]*privateValue{}
	counts := map[string]int{}
	sc := bufio.NewScanner(r)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 2 {
			return nil, fmt.Errorf("line %d: want \"<kind> <value>\"", n)
		}
		kind, value := fields[0], fields[1]
		format, ok := placeholderFormats[kind]
		if !ok {
			return nil, fmt.Errorf("line %d: kind %q is none of host, bucket, domain and identity", n, kind)
		}
		if err := checkPrivateValue(value); err != nil {
			return nil, fmt.Errorf("line %d: the %s %w", n, kind, err)
		}
		lower := asciiLower([]byte(value))
		if prev, ok := seen[string(lower)]; ok {
			if prev.kind != kind {
				return nil, fmt.Errorf("line %d: the value of line %d again, as a %s rather than a %s", n, prev.line, kind, prev.kind)
			}
			continue
		}
		counts[kind]++
		v := &privateValue{kind: kind, lower: lower, placeholder: fmt.Sprintf(format, counts[kind]), line: n}
		seen[string(lower)] = v
		values = append(values, v)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if len(values) == 0 {
		return nil, errors.New("the file declares no private value")
	}
	written := []string{removed}
	for _, v := range values {
		written = append(written, v.placeholder)
	}
	for _, v := range values {
		for _, w := range written {
			if bytes.Contains(asciiLower([]byte(w)), v.lower) {
				return nil, fmt.Errorf("line %d: the %s is part of %q, which the scrub writes, so no output could be told free of it", v.line, v.kind, w)
			}
		}
	}
	return values, nil
}

// checkPrivateValue says why value cannot be a private value, or nil.
func checkPrivateValue(value string) error {
	if len(value) < 3 {
		return errors.New("is under three bytes")
	}
	digits := true
	for _, c := range []byte(value) {
		if c <= ' ' || c > '~' {
			return errors.New("holds a byte that is not printable ASCII")
		}
		if c < '0' || c > '9' {
			digits = false
		}
	}
	if digits && len(value) < 10 {
		return errors.New("is digits alone and under ten of them, which could match inside a time")
	}
	return nil
}

// scrubber holds the declared values, indexed for substitute.
type scrubber struct {
	// declared is in the rules file's order; byFirst holds each value under its first byte,
	// longest first, so the longest value that fits a position takes it.
	declared []*privateValue
	byFirst  [256][]*privateValue
}

func newScrubber(declared []*privateValue) *scrubber {
	s := &scrubber{declared: declared}
	for _, v := range declared {
		s.byFirst[v.lower[0]] = append(s.byFirst[v.lower[0]], v)
	}
	for i := range s.byFirst {
		slices.SortStableFunc(s.byFirst[i], func(a, b *privateValue) int { return cmp.Compare(len(b.lower), len(a.lower)) })
	}
	return s
}

// substitute replaces each declared value that stands as a token of its own in data with its
// placeholder, counting each replacement under its placeholder in counts.
func (s *scrubber) substitute(data []byte, counts map[string]int) []byte {
	var out bytes.Buffer
	last, replaced := 0, false
	for i := 0; i < len(data); {
		v := s.matchAt(data, i)
		if v == nil {
			i++
			continue
		}
		out.Write(data[last:i])
		out.WriteString(v.placeholder)
		counts[v.placeholder]++
		i += len(v.lower)
		last, replaced = i, true
	}
	if !replaced {
		return data
	}
	out.Write(data[last:])
	return out.Bytes()
}

// matchAt is the longest declared value that starts at data[i] and stands as a token of its own,
// or nil.
func (s *scrubber) matchAt(data []byte, i int) *privateValue {
	for _, v := range s.byFirst[asciiLowerByte(data[i])] {
		end := i + len(v.lower)
		if end > len(data) || !bytes.EqualFold(data[i:end], v.lower) {
			continue
		}
		if tokenStart(data, i) && tokenEdge(data, end) {
			return v
		}
	}
	return nil
}

// tokenStart reports whether data[i] starts a token: its left neighbour is a token edge or a
// percent-encoded slash (%2F), as Cloud Storage's selfLink and mediaLink encode path separators.
func tokenStart(data []byte, i int) bool {
	if tokenEdge(data, i-1) {
		return true
	}
	return i >= 3 && data[i-3] == '%' && data[i-2] == '2' && (data[i-1] == 'F' || data[i-1] == 'f')
}

// tokenEdge reports whether data[j] can border a token: it lies outside data or is no ASCII
// letter or digit.
func tokenEdge(data []byte, j int) bool {
	if j < 0 || j >= len(data) {
		return true
	}
	c := data[j]
	return !(c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z')
}

func asciiLowerByte(c byte) byte {
	if c >= 'A' && c <= 'Z' {
		return c + 'a' - 'A'
	}
	return c
}

func asciiLower(b []byte) []byte {
	for i, c := range b {
		if asciiLowerByte(c) != c {
			out := bytes.Clone(b)
			for j := i; j < len(out); j++ {
				out[j] = asciiLowerByte(out[j])
			}
			return out
		}
	}
	return b
}

// credentialRule finds one form of credential; group is the submatch that holds the credential
// itself, which the scrub replaces, never the name before it.
type credentialRule struct {
	name  string
	re    *regexp.Regexp
	group int
}

// The parts the setting rules of credentialRules share, so that no two of them drift apart.
// upperSettingName is the name of an upper-case setting named as a credential, with what joins it
// to its value. settingValue is each form of a setting's value: double-quoted, in escaped quotes
// (\"...\", as a JSON string holds a quoted value), single-quoted, or bare up to a delimiter.
// settingValueInJSONString is each form but the double-quoted one, for a setting whose name starts
// a JSON string, where a quote ends the string.
const (
	upperSettingName = `[A-Z0-9_]*_(?:TOKEN|SECRET|PASSWORD|KEY)[ \t]*[:=][ \t]*`
	// A double-quoted value starts with none of ",", ":", "]" and "}": inside a JSON string, a
	// quote followed by one of them is the string's own end and what comes after it, so an empty
	// setting there keeps its quote. An empty "" is still a value.
	doubleQuotedSettingValue = `"(?:(?:[^"\\\r\n,:\]}]|\\.)(?:[^"\\\r\n]|\\.)*)?"`
	settingValueInJSONString = `\\"(?:[^"\\\r\n]|\\[^"\r\n])*\\"|'[^'\r\n]*'|[^\s,;}\])"'\\]+`
	settingValue             = doubleQuotedSettingValue + `|` + settingValueInJSONString
)

// credentialRules are the credential forms the scrub removes, in the order it applies them: a
// header rule removes a whole "Bearer <token>" value before the bearer rule could. A bare `token`
// name is no rule of its own: the listener's relay names reply tokens so, and the captures join on
// them; the token shapes below find the tokens a bearer of one uses. An environment setting whose
// name is upper-case letters, digits and underscores ending in _TOKEN, _SECRET, _PASSWORD or _KEY
// loses its value wherever its name starts a token; the rule is case-sensitive, so a lower-case
// field such as dedupe_key keeps its value. Inside a JSON string (an environment array, a Job's
// script) a quote ends the string, so a double-quoted value starts with nothing that follows a
// string's end (doubleQuotedSettingValue): an empty value there keeps the quote and the entry
// after it. A value in escaped quotes there loses the quotes with it. No unquoted value takes a
// backslash, so a header or a setting inside a JSON string loses its value and keeps the escape
// after it, and the JSON still parses.
var credentialRules = []credentialRule{
	{"a JSON field named as a credential", regexp.MustCompile(`(?i)"(?:password|passwd|pass|pwd|auth_token|access_token|refresh_token|id_token|client_secret|secret|private_key|api_key|apikey|jwt|sig|authorization|proxy-authorization|cookie|set-cookie)"\s*:\s*"((?:[^"\\]|\\.)*)"`), 1},
	{"a header's value", regexp.MustCompile(`(?i)\b(?:authorization|proxy-authorization|cookie|set-cookie|x-api-key|x-goog-api-key|x-auth-token|x-amz-security-token|private-token)[ \t]*:[ \t]*([^\r\n"'\\]+)`), 1},
	{"a setting's value", regexp.MustCompile(`(?i)(?:^|[\s{,;(])(?:password|passwd|pass|pwd|auth_token|access_token|refresh_token|client_secret|secret)[ \t]*[:=][ \t]*(` + settingValue + `)`), 1},
	{"an upper-case setting's value", regexp.MustCompile(`(?:^|[\s{,;(])` + upperSettingName + `(` + settingValue + `)`), 1},
	{"an upper-case setting's value in a JSON string", regexp.MustCompile(`"` + upperSettingName + `(` + settingValueInJSONString + `)`), 1},
	{"a flag's value", regexp.MustCompile(`(?i)(?:^|\s)--?(?:password|passwd|pass|auth-token|access-token|client-secret|secret|token)(?:=|[ \t]+)("[^"\r\n]*"|'[^'\r\n]*'|[^\s"'\\]+)`), 1},
	{"a URL's user info", regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://([^\s/@"'<>\\]+)@`), 1},
	{"a credential query parameter", regexp.MustCompile(`(?i)[?&](?:password|auth_token|access_token|refresh_token|id_token|client_secret|api_key|key|token)=([^\s&#"'\\]+)`), 1},
	{"a bearer token", regexp.MustCompile(`(?i)\bbearer[ \t]+([A-Za-z0-9._~+/=-]{8,})`), 1},
	{"a Google access token", regexp.MustCompile(`\b(ya29\.[0-9A-Za-z_.-]{10,})`), 1},
	{"a GitHub token", regexp.MustCompile(`\b(gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,})`), 1},
	{"a Slack token", regexp.MustCompile(`\b(xox[abposr]-[A-Za-z0-9-]{10,})`), 1},
	{"an AWS access key", regexp.MustCompile(`\b(AKIA[0-9A-Z]{16})\b`), 1},
	{"a JSON web token", regexp.MustCompile(`\b(eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,})`), 1},
	{"a private key", regexp.MustCompile(`(-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z ]*PRIVATE KEY-----)`), 1},
}

// spans are the credentials r finds in data, each as its start and end offset, in order. A value
// that is already <removed>, or empty, is none.
func (r credentialRule) spans(data []byte) [][2]int {
	var spans [][2]int
	for _, m := range r.re.FindAllSubmatchIndex(data, -1) {
		start, end := m[2*r.group], m[2*r.group+1]
		if start < 0 || start == end || string(data[start:end]) == removed {
			continue
		}
		spans = append(spans, [2]int{start, end})
	}
	return spans
}

// removeCredentials replaces each credential of credentialRules in data with <removed>, and
// returns the result and how many it replaced. A value that is already <removed>, or empty, is
// left as it is.
func removeCredentials(data []byte) ([]byte, int) {
	n := 0
	for _, r := range credentialRules {
		spans := r.spans(data)
		if len(spans) == 0 {
			continue
		}
		var out bytes.Buffer
		last := 0
		for _, span := range spans {
			out.Write(data[last:span[0]])
			out.WriteString(removed)
			last = span[1]
		}
		n += len(spans)
		out.Write(data[last:])
		data = out.Bytes()
	}
	return data, n
}

// residueRules are names no output may hold, declared or not.
var residueRules = []struct {
	re     *regexp.Regexp
	reason string
}{
	{regexp.MustCompile(`(?i)gs://`), "names a gs:// URL"},
	{regexp.MustCompile(`(?i)\.internal\b`), "names a host below .internal"},
	{regexp.MustCompile(`(?i)\.ts\.net\b`), "names a ts.net host"},
}

// labelKeyRules find a label or annotation key under a domain: a JSON object key and a YAML
// mapping key. The first submatch is the domain.
var labelKeyRules = []*regexp.Regexp{
	regexp.MustCompile(`"((?:[a-z0-9](?:[-a-z0-9]*[a-z0-9])?\.)+[a-z]{2,63})/[^"\s]*"\s*:`),
	regexp.MustCompile(`(?m)^[ \t]*(?:-[ \t]+)?['"]?((?:[a-z0-9](?:[-a-z0-9]*[a-z0-9])?\.)+[a-z]{2,63})/[A-Za-z0-9_.-]+['"]?[ \t]*:`),
}

// publicLabelDomains are the domains whose label and annotation keys a capture may hold: those of
// Kubernetes, its Job and queue controllers and the cloud's own, and the reserved example names.
// A key under any other domain is refused until its domain is declared or added here.
var publicLabelDomains = []string{"kubernetes.io", "k8s.io", "x-k8s.io", "gke.io", "google.com", "googleapis.com", "example", "example.com", "example.net", "example.org"}

func publicLabelDomain(domain string) bool {
	for _, d := range publicLabelDomains {
		if domain == d || strings.HasSuffix(domain, "."+d) {
			return true
		}
	}
	return false
}

// finding is one reason the scrub refuses: a file (by its output path) and a line of it.
type finding struct {
	file   string
	line   int
	reason string
}

// residue answers the findings in data, an output file's content (or a byte-exact file's, as it
// is or decompressed): each declared value, each credential and each name of residueRules and
// labelKeyRules. exact says the file is copied byte for byte, which the reasons say.
func (s *scrubber) residue(file string, data []byte, exact bool) []finding {
	var found []finding
	// The line index is built at the first finding: most data has none.
	var lines lineIndex
	indexed := false
	add := func(offset int, reason string) {
		if !indexed {
			lines, indexed = newLineIndex(data), true
		}
		found = append(found, finding{file: file, line: lines.at(offset), reason: reason})
	}
	lower := asciiLower(data)
	for _, v := range s.declared {
		for from := 0; ; {
			i := bytes.Index(lower[from:], v.lower)
			if i < 0 {
				break
			}
			if exact {
				add(from+i, fmt.Sprintf("names the %s of rules line %d in a byte-exact file, which the scrub copies unchanged", v.kind, v.line))
			} else {
				add(from+i, fmt.Sprintf("names the %s of rules line %d inside a longer word: declare that word as well", v.kind, v.line))
			}
			from += i + len(v.lower)
		}
	}
	for _, r := range credentialRules {
		for _, span := range r.spans(data) {
			if exact {
				add(span[0], "holds "+r.name+" in a byte-exact file, which the scrub cannot remove without changing its bytes")
			} else {
				add(span[0], "still holds "+r.name)
			}
		}
	}
	for _, r := range residueRules {
		for _, m := range r.re.FindAllIndex(data, -1) {
			add(m[0], r.reason)
		}
	}
	for _, re := range labelKeyRules {
		for _, m := range re.FindAllSubmatchIndex(lower, -1) {
			if domain := string(lower[m[2]:m[3]]); !publicLabelDomain(domain) {
				add(m[2], "names a label or annotation key under a domain that is not public: declare it as a domain")
			}
		}
	}
	return found
}

// lineIndex answers the line of a byte offset.
type lineIndex []int

func newLineIndex(data []byte) lineIndex {
	var starts lineIndex
	for i, c := range data {
		if c == '\n' {
			starts = append(starts, i)
		}
	}
	return starts
}

func (l lineIndex) at(offset int) int {
	i, _ := slices.BinarySearch(l, offset)
	return i + 1
}

// scrubManifest is the scrub-manifest.json the scrub writes at the root of its output.
type scrubManifest struct {
	Schema             int                `json:"schema"`
	Placeholders       []scrubPlaceholder `json:"placeholders"`
	CredentialsRemoved int                `json:"credentials_removed"`
	Files              []scrubFile        `json:"files"`
}

type scrubPlaceholder struct {
	Kind         string `json:"kind"`
	Placeholder  string `json:"placeholder"`
	Replacements int    `json:"replacements"`
}

// scrubFile is one output file. Mode is text, json, jsonl (each nonempty line a JSON value) or
// exact (copied byte for byte). PathChanged says the scrub replaced a value in its path.
type scrubFile struct {
	Path               string         `json:"path"`
	Mode               string         `json:"mode"`
	Bytes              int            `json:"bytes"`
	SHA256             string         `json:"sha256"`
	PathChanged        bool           `json:"path_changed,omitempty"`
	Replacements       map[string]int `json:"replacements,omitempty"`
	CredentialsRemoved int            `json:"credentials_removed,omitempty"`
}

// scrubTree scrubs the tree in into the new directory out, as this file's comment says. It writes
// into a directory of its own beside out and renames it to out only when no file has a finding,
// so a refused scrub leaves nothing behind.
func scrubTree(in, out string, declared []*privateValue) (scrubManifest, error) {
	s := newScrubber(declared)
	if st, err := os.Stat(in); err != nil {
		return scrubManifest{}, err
	} else if !st.IsDir() {
		return scrubManifest{}, fmt.Errorf("-in %s is not a directory", in)
	}
	if _, err := os.Lstat(out); err == nil {
		return scrubManifest{}, fmt.Errorf("-out %s exists: the scrub writes a new directory", out)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return scrubManifest{}, err
	}
	var rels []string
	var found []finding
	err := filepath.WalkDir(in, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(in, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if !d.Type().IsRegular() {
			found = append(found, finding{file: "non-regular entry (path withheld)", reason: "is not a regular file (a symbolic link, a device or a pipe)"})
			return nil
		}
		rels = append(rels, rel)
		return nil
	})
	if err != nil {
		return scrubManifest{}, err
	}
	slices.Sort(rels)
	tmp, err := os.MkdirTemp(filepath.Dir(out), "."+filepath.Base(out)+".scrub-")
	if err != nil {
		return scrubManifest{}, err
	}
	keep := false
	defer func() {
		if !keep {
			_ = os.RemoveAll(tmp)
		}
	}()
	m := scrubManifest{Schema: 1}
	counts := map[string]int{}
	outPaths := map[string]bool{scrubManifestName: true}
	for i, rel := range rels {
		pathCounts := map[string]int{}
		outRel := string(s.substitute([]byte(rel), pathCounts))
		label := outRel
		if pf := s.residue(outRel, []byte(outRel), false); len(pf) > 0 {
			label = fmt.Sprintf("file %d of the walk (its path names a private value)", i+1)
			for _, f := range pf {
				found = append(found, finding{file: label, reason: "its path " + f.reason})
			}
		}
		if outPaths[outRel] {
			found = append(found, finding{file: label, reason: "takes an output path another file or the scrub manifest takes"})
			continue
		}
		outPaths[outRel] = true
		data, err := os.ReadFile(filepath.Join(in, filepath.FromSlash(rel)))
		if err != nil {
			return scrubManifest{}, err
		}
		f := scrubFile{Path: outRel, PathChanged: outRel != rel, Replacements: pathCounts}
		var written []byte
		var fileFound []finding
		if exactFile(rel, data) {
			f.Mode = "exact"
			written = data
			fileFound = s.exactResidue(label, data)
		} else {
			written, f.Mode, f.CredentialsRemoved, fileFound = s.scrubText(label, data, f.Replacements)
		}
		found = append(found, fileFound...)
		for p, n := range f.Replacements {
			counts[p] += n
		}
		if len(f.Replacements) == 0 {
			f.Replacements = nil
		}
		m.CredentialsRemoved += f.CredentialsRemoved
		f.Bytes, f.SHA256 = len(written), sha256Hex(written)
		m.Files = append(m.Files, f)
		if len(found) > 0 {
			continue
		}
		dst := filepath.Join(tmp, filepath.FromSlash(outRel))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return scrubManifest{}, err
		}
		if err := os.WriteFile(dst, written, 0o644); err != nil {
			return scrubManifest{}, err
		}
	}
	if len(found) > 0 {
		return scrubManifest{}, refusal(found)
	}
	for _, v := range declared {
		m.Placeholders = append(m.Placeholders, scrubPlaceholder{Kind: v.kind, Placeholder: v.placeholder, Replacements: counts[v.placeholder]})
	}
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return scrubManifest{}, err
	}
	if err := os.WriteFile(filepath.Join(tmp, scrubManifestName), append(b, '\n'), 0o644); err != nil {
		return scrubManifest{}, err
	}
	if err := os.Chmod(tmp, 0o755); err != nil {
		return scrubManifest{}, err
	}
	if err := os.Rename(tmp, out); err != nil {
		return scrubManifest{}, err
	}
	keep = true
	return m, nil
}

// exactFile reports whether the scrub copies the file at rel byte for byte: a NATS wire capture,
// a gzip file, or a file that is not UTF-8 text.
func exactFile(rel string, data []byte) bool {
	return path.Ext(rel) == ".wire" || isGzip(data) || !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0
}

func isGzip(data []byte) bool {
	return len(data) >= 2 && data[0] == 0x1f && data[1] == 0x8b
}

// exactResidue reads a byte-exact file, a gzip file decompressed, for residue.
func (s *scrubber) exactResidue(label string, data []byte) []finding {
	if !isGzip(data) {
		return s.residue(label, data, true)
	}
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return []finding{{file: label, reason: "is a gzip file that does not open, so the scrub cannot read it"}}
	}
	defer zr.Close()
	content, err := io.ReadAll(io.LimitReader(zr, maxDecompressed+1))
	if err == nil && len(content) > maxDecompressed {
		err = errors.New("over the bound")
	}
	if err != nil {
		return []finding{{file: label, reason: "is a gzip file whose content the scrub cannot read whole"}}
	}
	found := s.residue(label, content, true)
	for i := range found {
		found[i].reason += " (in its decompressed content)"
	}
	return append(s.residue(label, data, true), found...)
}

// scrubText substitutes the declared values in a text file and removes its credentials, and
// answers the output, its mode, the credentials removed and the findings: residue, and a JSON
// file or JSON-lines file that no longer parses.
func (s *scrubber) scrubText(label string, data []byte, counts map[string]int) ([]byte, string, int, []finding) {
	mode := textMode(data)
	out, n := removeCredentials(s.substitute(data, counts))
	found := s.residue(label, out, false)
	switch {
	case mode == "json" && !json.Valid(out):
		found = append(found, finding{file: label, reason: "was JSON and no longer parses after the scrub"})
	case mode == "jsonl" && textMode(out) != "jsonl":
		found = append(found, finding{file: label, reason: "was JSON lines and no longer parses as such after the scrub"})
	}
	return out, mode, n, found
}

// textMode is json for a JSON value, jsonl for lines that are each a JSON value (blank lines
// aside, at least one), and text otherwise.
func textMode(data []byte) string {
	if json.Valid(data) {
		return "json"
	}
	lines := 0
	for line := range bytes.SplitSeq(data, []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		if !json.Valid(line) {
			return "text"
		}
		lines++
	}
	if lines == 0 {
		return "text"
	}
	return "jsonl"
}

// refusal is the error of a refused scrub: each finding on a line of its own, in file and line
// order, at most maxFindings of them.
func refusal(found []finding) error {
	slices.SortStableFunc(found, func(a, b finding) int {
		return cmp.Or(strings.Compare(a.file, b.file), cmp.Compare(a.line, b.line))
	})
	const maxFindings = 200
	var b strings.Builder
	fmt.Fprintf(&b, "the scrub refused %d findings and wrote nothing:", len(found))
	for i, f := range found {
		if i == maxFindings {
			fmt.Fprintf(&b, "\n  and %d more", len(found)-maxFindings)
			break
		}
		if f.line > 0 {
			fmt.Fprintf(&b, "\n  %s:%d: %s", f.file, f.line, f.reason)
		} else {
			fmt.Fprintf(&b, "\n  %s: %s", f.file, f.reason)
		}
	}
	return errors.New(b.String())
}
