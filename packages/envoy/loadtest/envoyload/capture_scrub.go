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
//     field or an environment entry named as a credential, in JSON, in JSON inside a JSON string
//     and in YAML, a setting or a flag's value, the argument after a flag in a list, a URL's user
//     info, a bearer token and the known token shapes;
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
// ts.net host, a label or annotation key under a domain outside publicLabelDomains, or an account,
// a session, a queue, a compute class or a storage class that is no identity placeholder, when a
// JSON file would no longer parse, and for a symbolic link or another file that is not regular. It
// looks for each of these in the text, in the text with its JSON escapes decoded, and in the
// content of a field whose name ends in _b64 or _base64. It rewrites no escape, no encoded field
// and no YAML block, so it refuses a private value in the first two and a credential in the third,
// and an encoded field that it cannot decode to text. A finding names its file and line, never the
// text, and a file whose path names a private value by its index alone. The output's
// scrub-manifest.json names each file with its mode, size, SHA-256, replacements by placeholder and
// credentials removed, and never a declared value.
package envoyload

import (
	"bufio"
	"bytes"
	"cmp"
	"compress/gzip"
	"encoding/base64"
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
	"strconv"
	"strings"
	"unicode/utf8"
)

const captureUsage = `usage: loadgen envoy-capture scrub -in <raw dir> -out <new dir> -rules <file>`

const scrubManifestName = "scrub-manifest.json"

const removed = "<removed>"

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

type privateValue struct {
	kind        string
	lower       []byte
	placeholder string
	line        int
}

var placeholderFormats = map[string]string{
	"host":     "host-%d.example",
	"bucket":   "bucket-%d",
	"domain":   "domain-%d",
	"identity": "identity-%d",
}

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

type scrubber struct {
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

func tokenStart(data []byte, i int) bool {
	if tokenEdge(data, i-1) {
		return true
	}
	return i >= 3 && data[i-3] == '%' && data[i-2] == '2' && (data[i-1] == 'F' || data[i-1] == 'f')
}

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

type credentialRule struct {
	name  string
	re    *regexp.Regexp
	words []string
}

const (
	doubleQuotedSettingValue = `"(?:(?:[^"\\\r\n,:\]}]|\\.)(?:[^"\\\r\n]|\\.)*)?"`
	quotedInJSONString       = `\\"(?:[^"\\\r\n]|\\[^"\r\n])*\\"|'[^'\r\n]*'`
	settingValueInJSONString = quotedInJSONString + `|[^\s,;}\])"'\\]+`
	settingValue             = doubleQuotedSettingValue + `|` + settingValueInJSONString
	flagValue                = doubleQuotedSettingValue + `|` + quotedInJSONString + `|[^\s"'\\]+`
	quotedYAMLValue          = `"(?:[^"\\\r\n]|\\.)*"|'[^'\r\n]*'`
	plainYAMLLine            = `[^\s"'#|>{\[][^\r\n]*`

	credentialField = `(?:(?i:pass|pwd|jwt|sig|authorization|proxy-authorization|cookie|set-cookie` +
		`|[a-z0-9_./-]*(?:password|passwd|passphrase|secret|[_-](?:token|pass|pwd)|auth[_-]?token|nkey[_-]?seed` +
		`|(?:private|api|access|secret|signing|encryption)[_-]?key)(?:_(?:b64|base64))?)` +
		`|[A-Za-z0-9_./-]*[a-z0-9](?:Token|Pass|Pwd)` +
		`|[A-Z0-9_]+(?:TOKEN|KEY|PASS|PWD|_(?:SEED|PEM|CREDENTIALS?|COOKIE|JWT))(?:_B64)?)`
	credentialEntry = `(?:` + credentialField + `|(?i:token)|(?:TOKEN|KEY|PASS|PWD|SEED|PEM|CREDENTIALS?|COOKIE|JWT)(?:_B64)?)`
	encodedName     = `(?i:[a-z0-9_]*_(?:b64|base64))`
	yamlBlockHeader = `[|>](?:[1-9][-+]?|[-+][1-9]?)?`

	jsonStringDepths = 3
	jsonSpace        = `(?:\s|\\+[nrt])*`
)

func jsonString(depth int) (quote, value string) {
	escape := strings.Repeat(`\\`, 1<<depth)
	quote = strings.Repeat(`\\`, 1<<depth-1) + `"`
	return quote, quote + `((?:[^"\\]|` + escape + `(?:` + escape + `|` + quote + `|[^"\\]))*)` + quote
}

func jsonKey(quote, name string) string { return quote + name + quote + jsonSpace + `:` + jsonSpace }

func fieldPatterns(name string) []string {
	var patterns []string
	for depth := range jsonStringDepths {
		quote, value := jsonString(depth)
		patterns = append(patterns, jsonKey(quote, name)+value)
	}
	return patterns
}

func entryPatterns(name string) []string {
	var patterns []string
	for depth := range jsonStringDepths {
		quote, value := jsonString(depth)
		named, valued := jsonKey(quote, `name`)+quote+name+quote, jsonKey(quote, `value`)+value
		comma := jsonSpace + `,` + jsonSpace
		patterns = append(patterns, named+comma+valued, valued+comma+named)
	}
	named := `name:[ \t]*["']?` + name + `["']?[ \t]*`
	for _, form := range []struct{ start, plain, next, end string }{
		{`^[ \t]*(?:-[ \t]+)?`, plainYAMLLine, `\r?\n[ \t]*`, `\r?$`},
		{`\{[ \t]*`, `[^\s"',{}\[\]][^,{}\[\]\r\n]*`, `,[ \t]*`, `[,}]`},
	} {
		valued := `value:[ \t]*(` + quotedYAMLValue + `|` + form.plain + `)`
		patterns = append(patterns,
			`(?m:`+form.start+named+form.next+valued+`)`,
			`(?m:`+form.start+valued+`[ \t]*`+form.next+named+form.end+`)`)
	}
	return patterns
}

func argumentPatterns(name string) []string {
	var patterns []string
	for depth := range jsonStringDepths {
		quote, value := jsonString(depth)
		patterns = append(patterns, quote+`--?`+name+quote+jsonSpace+`,`+jsonSpace+value)
	}
	return append(patterns,
		`(?m:^[ \t]*-[ \t]+["']?--?`+name+`["']?[ \t]*\r?\n[ \t]*-[ \t]+(`+quotedYAMLValue+`|`+plainYAMLLine+`))`,
		`[\[,][ \t]*'?--?`+name+`'?[ \t]*,[ \t]*(`+quotedYAMLValue+`|[^\s"',\[\]{}][^,\[\]{}\r\n]*)`)
}

func anyPattern(patterns ...string) *regexp.Regexp {
	return regexp.MustCompile(strings.Join(patterns, `|`))
}

func matchedValue(m []int) (start, end int) {
	for i := 2; i < len(m); i += 2 {
		if m[i] >= 0 {
			return m[i], m[i+1]
		}
	}
	return 0, 0
}

func holdsAny(lower []byte, words []string) bool {
	return slices.ContainsFunc(words, func(word string) bool { return bytes.Contains(lower, []byte(word)) })
}

var credentialWords = []string{"pass", "pwd", "secret", "token", "key", "jwt", "sig", "authorization", "cookie", "seed", "pem", "credential"}

var credentialRules = []credentialRule{
	{"a JSON field named as a credential", anyPattern(fieldPatterns(credentialField)...), nil},
	{"an environment entry named as a credential", anyPattern(entryPatterns(credentialEntry)...), nil},
	{"an argument after a flag named as a credential", anyPattern(argumentPatterns(credentialEntry)...), nil},
	{"a header's value", regexp.MustCompile(`(?i)\b(?:authorization|proxy-authorization|cookie|set-cookie|x-api-key|x-goog-api-key|x-auth-token|x-amz-security-token|private-token)[ \t]*:[ \t]*([^\r\n"'\\]+)`), []string{"authorization", "cookie", "-key", "-token"}},
	{"a flag's value", regexp.MustCompile(`(?:^|[\s"'])--?` + credentialEntry + `(?:=|[ \t]+)(` + flagValue + `)`), nil},
	{"a setting's value", regexp.MustCompile(`(?:^|[\s{,;(])` + credentialField + `[ \t]*[:=][ \t]*(` + settingValue + `)`), nil},
	{"a setting's value in a JSON string", regexp.MustCompile(`"` + credentialField + `[ \t]*[:=][ \t]*(` + settingValueInJSONString + `)`), nil},
	{"a URL's user info", regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://([^\s/@"'<>\\]+)@`), []string{"@"}},
	{"a credential query parameter", regexp.MustCompile(`[?&]` + credentialEntry + `=([^\s&#"'\\]+)`), nil},
	{"a key query parameter", regexp.MustCompile(`(?i)[?&]key=([^\s&#"'\\]+)`), []string{"?key=", "&key="}},
	{"a bearer token", regexp.MustCompile(`(?i)\bbearer[ \t]+([A-Za-z0-9._~+/=-]{8,})`), []string{"bearer"}},
	{"a Google access token", regexp.MustCompile(`\b(ya29\.[0-9A-Za-z_.-]{10,})`), []string{"ya29."}},
	{"a GitHub token", regexp.MustCompile(`\b(gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,})`), []string{"ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_"}},
	{"a Slack token", regexp.MustCompile(`\b(xox[abposr]-[A-Za-z0-9-]{10,})`), []string{"xox"}},
	{"an AWS access key", regexp.MustCompile(`\b(AKIA[0-9A-Z]{16})\b`), []string{"akia"}},
	{"a JSON web token", regexp.MustCompile(`\b(eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,})`), []string{"eyj"}},
	{"a NATS seed", regexp.MustCompile(`(S[ACNOUX][A-Z2-7]{56})\b`), []string{"sa", "sc", "sn", "so", "su", "sx"}},
	{"a private key", regexp.MustCompile(`(-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z ]*PRIVATE KEY-----)`), []string{"private key-----"}},
}

var foreignSecretCount = regexp.MustCompile(`\bforeign_secret:[ \t]*[0-9]{1,6}$`)

func (r credentialRule) spans(data, lower []byte, named bool) [][2]int {
	if r.words == nil && !named || r.words != nil && !holdsAny(lower, r.words) {
		return nil
	}
	var spans [][2]int
	for _, m := range r.re.FindAllSubmatchIndex(data, -1) {
		start, end := matchedValue(m)
		if value := data[start:end]; start == end || string(value) == removed || noCredential.Match(value) || foreignSecretCount.Match(data[m[0]:end]) {
			continue
		}
		spans = append(spans, [2]int{start, end})
	}
	return spans
}

func removeCredentials(data []byte) ([]byte, int) {
	n := 0
	lower := asciiLower(data)
	named := namesACredential(data, lower)
	for _, r := range credentialRules {
		spans := r.spans(data, lower, named)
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

var (
	noCredential      = regexp.MustCompile(`^(?:true|false|null|` + yamlBlockHeader + `)$`)
	credentialNameRun = regexp.MustCompile(`^-*` + credentialEntry + `$`)
	fieldWithoutText  = regexp.MustCompile(`^\\*["']` + jsonSpace + `:` + jsonSpace + `[^\s"'\\]`)
)

func namesACredential(data, lower []byte) bool {
	for at := 0; at < len(data); at++ {
		start := at
		for at < len(data) && nameByte(lower[at]) {
			at++
		}
		if name := lower[start:at]; holdsAny(name, credentialWords) && credentialNameRun.Match(data[start:at]) && !fieldWithoutText.Match(data[at:]) {
			return true
		}
	}
	return false
}

func nameByte(c byte) bool {
	return 'a' <= c && c <= 'z' || '0' <= c && c <= '9' || c == '_' || c == '.' || c == '/' || c == '-'
}

var residueRules = []struct {
	re     *regexp.Regexp
	reason string
	words  []string
}{
	{regexp.MustCompile(`(?i)gs://`), "names a gs:// URL", []string{"gs://"}},
	{regexp.MustCompile(`(?i)\.internal\b`), "names a host below .internal", []string{".internal"}},
	{regexp.MustCompile(`(?i)\.ts\.net\b`), "names a ts.net host", []string{".ts.net"}},
	{regexp.MustCompile(`(?m)^[ \t]*(?:-[ \t]+)?(?:["']?` + credentialField + `["']?|name:[ \t]*["']?` + credentialEntry + `["']?[ \t]*\r?\n[ \t]*value)[ \t]*:[ \t]*` + yamlBlockHeader + `[ \t]*(?:#[^\r\n]*)?\r?$`),
		"holds a credential in a YAML block, which the scrub does not remove", []string{":|", " |", "\t|", ":>", " >", "\t>"}},
}

const sessionEntryName = "SESSION"

var (
	identityField = anyPattern(append(entryPatterns(`(?:`+sessionEntryName+`|NATS_STORE_CLASS)`),
		`(?i:\b(?:submitter[-_]account|omp-session|(?:cluster-|local-)?queue-name|compute[-_]?class|storage[-_]class|storageClassName))(?:\\*["'])?\s*[:=]\s*(?:\\*["'])?([^\s"'\\,;{}\]]+)`)...)
	identityWords       = []string{"submitter", "omp-session", "queue-name", "compute-class", "compute_class", "computeclass", "storage-class", "storage_class", "storageclassname", "nats_store_class"}
	identityPlaceholder = regexp.MustCompile(`^identity-[0-9]+$`)

	encodedField = anyPattern(append(slices.Concat(entryPatterns(encodedName), fieldPatterns(encodedName)),
		`\b`+encodedName+`[ \t]*[:=][ \t]*(`+settingValue+`)`)...)
	encodedWords = []string{"_b64", "_base64"}
)

var labelKeyRules = []*regexp.Regexp{
	regexp.MustCompile(`"((?:[a-z0-9](?:[-a-z0-9]*[a-z0-9])?\.)+[a-z]{2,63})/[^"\s]*"\s*:`),
	regexp.MustCompile(`(?m)^[ \t]*(?:-[ \t]+)?['"]?((?:[a-z0-9](?:[-a-z0-9]*[a-z0-9])?\.)+[a-z]{2,63})/[A-Za-z0-9_.-]+['"]?[ \t]*:`),
}

var publicLabelDomains = []string{"kubernetes.io", "k8s.io", "x-k8s.io", "gke.io", "google.com", "googleapis.com", "example", "example.com", "example.net", "example.org"}

func publicLabelDomain(domain string) bool {
	for _, d := range publicLabelDomains {
		if domain == d || strings.HasSuffix(domain, "."+d) {
			return true
		}
	}
	return false
}

type finding struct {
	file   string
	line   int
	reason string
}

const (
	exactForm   = " in a byte-exact file, which the scrub copies unchanged"
	escapeForm  = " in a JSON escape, which the scrub does not rewrite"
	encodedForm = " in an encoded field, which the scrub does not rewrite"
)

func (s *scrubber) residue(file string, data []byte, form string) []finding {
	var found []finding
	lines := newLineIndex(data)
	seen := map[finding]bool{}
	add := func(offset int, reason, form string) {
		bare := finding{line: lines.at(offset), reason: reason}
		if !seen[bare] {
			seen[bare] = true
			found = append(found, finding{file: file, line: bare.line, reason: reason + form})
		}
	}
	for _, h := range s.hits(data) {
		add(h.at, h.reason, cmp.Or(form, h.remedy))
	}
	text := decodeJSONEscapes(data)
	if len(text.passes) > 0 {
		for _, h := range s.hits(text.data) {
			add(text.raw(h.at), h.reason, cmp.Or(form, escapeForm))
		}
	}
	if !holdsAny(asciiLower(text.data), encodedWords) {
		return found
	}
	for _, m := range encodedField.FindAllSubmatchIndex(text.data, -1) {
		start, end := matchedValue(m)
		value := bytes.Trim(text.data[start:end], `"'\`)
		if len(value) == 0 || value[0] == '$' || string(value) == removed {
			continue
		}
		at := text.raw(start)
		content, err := decodeField(value)
		if err != nil {
			add(at, "holds an encoded field that the scrub cannot read: "+err.Error(), "")
			continue
		}
		for _, f := range s.residue(file, content, encodedForm) {
			add(at, f.reason, "")
		}
	}
	return found
}

type hit struct {
	at             int
	reason, remedy string
}

func (s *scrubber) hits(data []byte) []hit {
	var hits []hit
	lower := asciiLower(data)
	for _, v := range s.declared {
		for from := 0; ; {
			i := bytes.Index(lower[from:], v.lower)
			if i < 0 {
				break
			}
			hits = append(hits, hit{from + i, fmt.Sprintf("names the %s of rules line %d", v.kind, v.line), " inside a longer word: declare that word as well"})
			from += i + len(v.lower)
		}
	}
	named := namesACredential(data, lower)
	for _, r := range credentialRules {
		for _, span := range r.spans(data, lower, named) {
			hits = append(hits, hit{at: span[0], reason: "holds " + r.name})
		}
	}
	for _, r := range residueRules {
		if !holdsAny(lower, r.words) {
			continue
		}
		for _, m := range r.re.FindAllIndex(data, -1) {
			hits = append(hits, hit{at: m[0], reason: r.reason})
		}
	}
	for _, re := range labelKeyRules {
		for _, m := range re.FindAllSubmatchIndex(lower, -1) {
			if domain := string(lower[m[2]:m[3]]); !publicLabelDomain(domain) {
				hits = append(hits, hit{m[2], "names a label or annotation key under a domain that is not public", ": declare it as a domain"})
			}
		}
	}
	if holdsAny(lower, identityWords) || bytes.Contains(data, []byte(sessionEntryName)) {
		for _, m := range identityField.FindAllSubmatchIndex(data, -1) {
			start, end := matchedValue(m)
			if value := bytes.Trim(data[start:end], `"'`); len(value) > 0 && !identityPlaceholder.Match(value) {
				hits = append(hits, hit{start, "names an account, a session, a queue or a class that is no placeholder", ": declare it as an identity"})
			}
		}
	}
	return hits
}

type escapeShift struct{ at, lost int }

type decodedText struct {
	data   []byte
	passes [][]escapeShift
}

func (t decodedText) raw(offset int) int {
	for _, shifts := range slices.Backward(t.passes) {
		before, _ := slices.BinarySearchFunc(shifts, offset+1, func(s escapeShift, at int) int { return cmp.Compare(s.at, at) })
		if before > 0 {
			offset += shifts[before-1].lost
		}
	}
	return offset
}

func decodeJSONEscapes(data []byte) decodedText {
	text := decodedText{data: data}
	for {
		decoded, shifts := decodeEscapeLevel(text.data)
		if len(shifts) == 0 {
			return text
		}
		text.data, text.passes = decoded, append(text.passes, shifts)
	}
}

func decodeEscapeLevel(data []byte) ([]byte, []escapeShift) {
	if bytes.IndexByte(data, '\\') < 0 {
		return data, nil
	}
	var shifts []escapeShift
	out := make([]byte, 0, len(data))
	for i := 0; i < len(data); {
		next := bytes.IndexByte(data[i:], '\\')
		if next < 0 {
			out = append(out, data[i:]...)
			break
		}
		out = append(out, data[i:i+next]...)
		i += next
		decoded, width := jsonEscape(data[i:])
		if width == 0 {
			out = append(out, '\\')
			i++
			continue
		}
		out = utf8.AppendRune(out, decoded)
		i += width
		shifts = append(shifts, escapeShift{at: len(out), lost: i - len(out)})
	}
	return out, shifts
}

func jsonEscape(data []byte) (decoded rune, width int) {
	if len(data) < 2 {
		return 0, 0
	}
	switch data[1] {
	case '"', '\\', '/':
		return rune(data[1]), 2
	case 'b':
		return '\b', 2
	case 'f':
		return '\f', 2
	case 'n':
		return '\n', 2
	case 'r':
		return '\r', 2
	case 't':
		return '\t', 2
	case 'u':
		if len(data) >= 6 {
			if code, err := strconv.ParseUint(string(data[2:6]), 16, 16); err == nil {
				return rune(code), 6
			}
		}
	}
	return 0, 0
}

func decodeField(value []byte) ([]byte, error) {
	text := strings.Join(strings.Fields(string(value)), "")
	for _, encoding := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		content, err := encoding.DecodeString(text)
		if err != nil {
			continue
		}
		if isGzip(content) {
			if content, err = gunzip(content); err != nil {
				return nil, err
			}
		}
		if !utf8.Valid(content) || bytes.IndexByte(content, 0) >= 0 {
			return nil, errors.New("it decodes to no text")
		}
		return content, nil
	}
	return nil, errors.New("it is no base64")
}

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

type scrubFile struct {
	Path               string         `json:"path"`
	Mode               string         `json:"mode"`
	Bytes              int            `json:"bytes"`
	SHA256             string         `json:"sha256"`
	PathChanged        bool           `json:"path_changed,omitempty"`
	Replacements       map[string]int `json:"replacements,omitempty"`
	CredentialsRemoved int            `json:"credentials_removed,omitempty"`
}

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
		if pf := s.residue(outRel, []byte(outRel), ""); len(pf) > 0 {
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

func exactFile(rel string, data []byte) bool {
	return path.Ext(rel) == ".wire" || isGzip(data) || !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0
}

func isGzip(data []byte) bool {
	return len(data) >= 2 && data[0] == 0x1f && data[1] == 0x8b
}

func gunzip(data []byte) ([]byte, error) {
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, errors.New("its gzip content does not open")
	}
	defer zr.Close()
	content, err := io.ReadAll(io.LimitReader(zr, maxDecompressed+1))
	if err != nil || len(content) > maxDecompressed {
		return nil, errors.New("its gzip content does not read whole")
	}
	return content, nil
}

func (s *scrubber) exactResidue(label string, data []byte) []finding {
	if !isGzip(data) {
		return s.residue(label, data, exactForm)
	}
	content, err := gunzip(data)
	if err != nil {
		return []finding{{file: label, reason: "is a file that the scrub cannot read: " + err.Error()}}
	}
	found := s.residue(label, content, exactForm)
	for i := range found {
		found[i].reason += " (in its decompressed content)"
	}
	return append(s.residue(label, data, exactForm), found...)
}

func (s *scrubber) scrubText(label string, data []byte, counts map[string]int) ([]byte, string, int, []finding) {
	mode := textMode(data)
	out, n := removeCredentials(s.substitute(data, counts))
	found := s.residue(label, out, "")
	switch {
	case mode == "json" && !json.Valid(out):
		found = append(found, finding{file: label, reason: "was JSON and no longer parses after the scrub"})
	case mode == "jsonl" && textMode(out) != "jsonl":
		found = append(found, finding{file: label, reason: "was JSON lines and no longer parses as such after the scrub"})
	}
	return out, mode, n, found
}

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
