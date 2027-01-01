// Package credentials finds the credentials in a text, for a writer that must leave them out of
// what it publishes or records: the pull-request result line Dispatch writes and the command a
// broker's release records.
//
// It runs gitleaks' default rule set, the gitleaks.toml of the release packages/envoy/go.mod
// pins, and the rules of credentials.toml beside it, through the gitleaks engine itself. The one
// list of shapes in Go code here is curl's options that take a credential
// (CurlCredentialLongOptions), which a rule of credentials.toml and the broker's reader of an
// argument vector both read. The engine's work grows faster than the text: for each finding it
// walks the text's line breaks to place it, and a rule's allowlist can read the finding's whole
// line, so a text of many findings costs about the findings times the text. Spans therefore reads
// at most the first ScanBytes of a text.
// Generic API key findings keep their own positions, including when another rule finds a
// containing value elsewhere on the same line.
package credentials

import (
	"cmp"
	"context"
	_ "embed"
	"fmt"
	stdregexp "regexp"
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/spf13/viper"
	"github.com/zricethezav/gitleaks/v8/config"
	"github.com/zricethezav/gitleaks/v8/detect"
	"github.com/zricethezav/gitleaks/v8/regexp"
	"github.com/zricethezav/gitleaks/v8/report"
)

//go:embed credentials.toml
var extraRules string

// CurlCredentialLongOptions are curl's long options whose value is a credential: a cookie
// (cookie), a user and password (user, proxy-user), a proxy with its user and password (proxy,
// preproxy), a client certificate with its password (cert, proxy-cert), a passphrase or TLS
// password (pass, proxy-pass, tlspassword, proxy-tlspassword) and a bearer token (oauth2-bearer). A
// certificate's path and a proxy's host are hidden with the password, which costs little. curl
// reads a long option by any prefix that names it alone and refuses one that names several, so a
// prefix of one of these is read as it: by the curl-credential-option rule of credentials.toml,
// which newDetector fills in from this list, and by CurlCredentialOption.
var CurlCredentialLongOptions = []string{
	"cookie", "user", "proxy-user", "proxy", "preproxy", "cert", "proxy-cert", "pass", "proxy-pass", "tlspassword",
	"proxy-tlspassword", "oauth2-bearer",
}

// CurlCredentialShortOptions are the letters of curl's short options whose value is a credential:
// -b, -u, -U, -E and -x.
const CurlCredentialShortOptions = "buUEx"

// CurlCredentialOption reports whether arg, a long option such as --proxy-u, is one of
// CurlCredentialLongOptions or a prefix of one.
func CurlCredentialOption(arg string) bool {
	name, ok := strings.CutPrefix(arg, "--")
	if !ok || name == "" {
		return false
	}
	return slices.ContainsFunc(CurlCredentialLongOptions, func(option string) bool { return strings.HasPrefix(option, name) })
}

var curlOptionSlots = sync.OnceValue(func() *strings.Replacer {
	seen := map[string]bool{}
	var prefixes []string
	for _, option := range CurlCredentialLongOptions {
		for n := 1; n <= len(option); n++ {
			if !seen[option[:n]] {
				seen[option[:n]] = true
				prefixes = append(prefixes, option[:n])
			}
		}
	}
	slices.SortFunc(prefixes, func(a, b string) int { return cmp.Or(cmp.Compare(len(b), len(a)), strings.Compare(a, b)) })
	for i, prefix := range prefixes {
		prefixes[i] = stdregexp.QuoteMeta(prefix)
	}
	return strings.NewReplacer(
		"<curl-long-options>", strings.Join(prefixes, "|"),
		"<curl-short-options>", stdregexp.QuoteMeta(CurlCredentialShortOptions),
	)
})

var detector = sync.OnceValue(func() *detect.Detector {
	d, err := newDetector(extraRules)
	if err != nil {
		panic("credentials: the rules do not compile: " + err.Error())
	}
	return d
})

func newDetector(extra string) (*detect.Detector, error) {
	vp := viper.New()
	vp.SetConfigType("toml")
	if err := vp.ReadConfig(strings.NewReader(config.DefaultConfig + "\n" + curlOptionSlots().Replace(extra))); err != nil {
		return nil, err
	}
	var raw config.ViperConfig
	if err := vp.Unmarshal(&raw); err != nil {
		return nil, err
	}
	cfg, err := raw.Translate()
	if err != nil {
		return nil, err
	}
	if cfg.Allowlists, err = anchorLiteralAllowlist(cfg.Allowlists); err != nil {
		return nil, err
	}
	for id, rule := range cfg.Rules {
		rule.Allowlists = nil
		cfg.Rules[id] = rule
	}
	allow := []struct{ rule, description, target, regex string }{
		{"generic-api-key", "a lowercase DNS name after a key that names a host", "match", hostAfterHostKey},
		{"assigned-secret", "a Dispatch key after a name that names one", "match", issueKeyAssignment},
		{"assigned-secret", "a GitHub owner and repository after a name that names a repository's key", "match", repositoryAfterRepositoryKey},
	}
	for _, a := range allow {
		rule, ok := cfg.Rules[a.rule]
		if !ok {
			continue
		}
		allowlist := &config.Allowlist{Description: a.description, RegexTarget: a.target, Regexes: []*regexp.Regexp{regexp.MustCompile(a.regex)}}
		if err := allowlist.Validate(); err != nil {
			return nil, err
		}
		rule.Allowlists = append(rule.Allowlists, allowlist)
		cfg.Rules[a.rule] = rule
	}
	if rule, ok := cfg.Rules["generic-api-key"]; ok {
		rule.RuleID = "publication-api-key"
		delete(cfg.Rules, "generic-api-key")
		cfg.Rules[rule.RuleID] = rule
	}
	d := detect.NewDetector(cfg)
	d.IgnoreGitleaksAllow = true
	return d, nil
}

const issueKeyAssignment = `^[^0-9A-Za-z_.-]?-{0,2}["']?(?i:issue|parent|epic|project)[_.-]?(?i:key)["']?[ \t]*[:=][ \t]*["']?[A-Z][A-Z0-9]*(?:-[0-9]+)?["']?$`

const repositoryAfterRepositoryKey = `^[^0-9A-Za-z_.-]?["']?(?i:deploy|repo|repository|github|git|ssh)[_.-](?i:key)["']?[ \t]*[:=][ \t]*["']?[A-Za-z0-9-]+/[A-Za-z0-9._-]+["']?$`

const (
	misanchoredLiteral = `(?i)^true|false|null$`
	anchoredLiteral    = `(?i)^(?:true|false|null)$`
)

func anchorLiteralAllowlist(allowlists []*config.Allowlist) ([]*config.Allowlist, error) {
	found := 0
	mended := make([]*config.Allowlist, 0, len(allowlists))
	for _, allowlist := range allowlists {
		regexes := slices.Clone(allowlist.Regexes)
		changed := false
		for i, r := range regexes {
			if r.String() == misanchoredLiteral {
				regexes[i] = regexp.MustCompile(anchoredLiteral)
				found++
				changed = true
			}
		}
		if !changed {
			mended = append(mended, allowlist)
			continue
		}
		rebuilt := &config.Allowlist{
			Description:    allowlist.Description,
			MatchCondition: allowlist.MatchCondition,
			Commits:        allowlist.Commits,
			Paths:          allowlist.Paths,
			RegexTarget:    allowlist.RegexTarget,
			Regexes:        regexes,
			StopWords:      allowlist.StopWords,
		}
		if err := rebuilt.Validate(); err != nil {
			return nil, err
		}
		mended = append(mended, rebuilt)
	}
	if found != 1 {
		return nil, fmt.Errorf("gitleaks' global allowlist holds %q %d times, want once: read the release's global allowlist again", misanchoredLiteral, found)
	}
	return mended, nil
}

const hostAfterHostKey = `(?i:host(?:name)?|base|ur[il]|endpoint|domain|server|origin|audience|issuer)["']?[ \t]*(?:=|>|:{1,3}=|\|\||:|=>|\?=|,)[\x60'"\s=]{0,5}(?:[a-z0-9](?:[a-z0-9-]*[a-z0-9])?\.)+[a-z]{2,24}(?:[\x60'"\s;]|\\[nr])?$`

// ScanBytes is the most of a text Spans reads: its first 4 KiB. That holds the 80 runes a
// pull-request result line prints and the credentials it leaves out around them, an RSA private
// key of 4096 bits (about 3.2 KB) among them, and a broker's argument whole, which a release cuts
// to 256 bytes. The detector's work on a text made to cost it the most grows with the square of
// the text, so the cap is what bounds the work of one call, whatever a caller passes.
const ScanBytes = 4 << 10

// Spans is the byte span, [start, end), of each credential in text, in order, with spans that
// overlap or touch joined into one, and nil where text holds none. A span is a finding's secret:
// the part of the match its rule captures (a URL's userinfo, an assignment's value), or the whole
// match where the rule captures nothing (a private key). A text that holds a line break is scanned
// again with its line breaks taken out, so a token a terminal wrapped across lines is found too,
// at a span that runs over the break. A text that holds a mark that can close a word
// (withoutClosingMarks) is scanned again with those marks taken for blanks, so a token that a
// comma, a full stop or a bracket follows is found too.
//
// Spans reads the first ScanBytes of a longer text as a cut text (CutSpans), and its last span runs
// from the start of the word that cut runs through to the text's end: the rest is never read, so a
// credential may stand in it.
func Spans(text string) [][]int {
	if len(text) <= ScanBytes {
		return spans(detector(), text)
	}
	read := text[:ScanBytes]
	return merged(append(withLastWord(read, spans(detector(), read)), []int{len(read), len(text)}))
}

// CutSpans is Spans of a text that was cut at its end, with the last word added: the bytes after
// the text's last blank, which may be the start of a credential no rule finds until it is whole.
func CutSpans(text string) [][]int {
	return withLastWord(text, Spans(text))
}

func withLastWord(text string, found [][]int) [][]int {
	word := 0
	if blank := strings.LastIndexFunc(text, unicode.IsSpace); blank >= 0 {
		_, size := utf8.DecodeRuneInString(text[blank:])
		word = blank + size
	}
	if word == len(text) {
		return found
	}
	return merged(append(found, []int{word, len(text)}))
}

func spans(d *detect.Detector, text string) [][]int {
	found := spansAsWritten(d, text)
	if open, changed := withoutClosingMarks(text); changed {
		found = append(found, spansAsWritten(d, open)...)
	}
	return merged(found)
}

func spansAsWritten(d *detect.Detector, text string) [][]int {
	found := secretSpans(d, text)
	if joined, at := withoutLineBreaks(text); at != nil {
		for _, span := range secretSpans(d, joined) {
			found = append(found, []int{at[span[0]], at[span[1]-1] + 1})
		}
	}
	return found
}

// closingMarks are the ASCII marks that can close a word in prose or Markdown: a clause, a
// sentence, a bracket, an emphasis (*, ~) or a table cell (|). A quote and a ; are none of them:
// gitleaks' rules end a token at either already, and a blank in a quote's place would run a quoted
// value on to the end of its line.
const closingMarks = `),.:!?]}>*|~`

// withoutClosingMarks is text with each run of closingMarks that ends a word, and each character
// beyond ASCII that is a punctuation mark, a symbol or a space (an em dash, a closing quotation
// mark, a …, a no-break space), replaced by blanks, one for each byte, and whether it replaced any.
// Most of gitleaks' rules end a token at a blank, a quote, a ; or the text's end, so a token that
// such a mark follows (used npm_…, and it failed) is not found as written. No token holds one of
// these characters at its end, and the copy has text's length, so a span of it is the span of text.
// It can lose an assignment's : (password: …), which the scan of text as written still reads.
func withoutClosingMarks(text string) (string, bool) {
	var open []byte
	blank := func(from, to int) {
		if open == nil {
			open = []byte(text)
		}
		for i := from; i < to; i++ {
			open[i] = ' '
		}
	}
	for i := 0; i < len(text); {
		r, size := utf8.DecodeRuneInString(text[i:])
		if r >= utf8.RuneSelf && (unicode.IsPunct(r) || unicode.IsSymbol(r) || unicode.IsSpace(r)) {
			blank(i, i+size)
		}
		i += size
	}
	at := func(i int) byte {
		if open != nil {
			return open[i]
		}
		return text[i]
	}
	for end := len(text); end > 0; end-- {
		if end < len(text) && !isBlank(at(end)) {
			continue
		}
		start := end
		for start > 0 && strings.IndexByte(closingMarks, at(start-1)) >= 0 {
			start--
		}
		if start < end {
			blank(start, end)
			end = start + 1
		}
	}
	if open == nil {
		return text, false
	}
	return string(open), true
}

func isBlank(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '\v' || b == '\f'
}

func withoutLineBreaks(text string) (joined string, at []int) {
	if !strings.ContainsAny(text, "\r\n") {
		return text, nil
	}
	var b strings.Builder
	b.Grow(len(text))
	at = make([]int, 0, len(text))
	for i := range len(text) {
		if text[i] == '\r' || text[i] == '\n' {
			continue
		}
		b.WriteByte(text[i])
		at = append(at, i)
	}
	return b.String(), at
}

func secretSpans(d *detect.Detector, text string) [][]int {
	findings := d.DetectContext(context.Background(), detect.Fragment{Raw: text})
	if len(findings) == 0 {
		return nil
	}
	var lineStarts []int
	for i := range len(text) {
		if text[i] == '\n' {
			lineStarts = append(lineStarts, i+1)
		}
	}
	found := make([][]int, 0, len(findings))
	for i := range findings {
		found = append(found, secretSpan(d, text, lineStarts, &findings[i]))
	}
	return found
}

func secretSpan(d *detect.Detector, text string, lineStarts []int, finding *report.Finding) []int {
	line := min(max(finding.StartLine, 0), len(lineStarts))
	start := 0
	if line > 0 {
		start = lineStarts[line-1]
	}
	at := start + finding.StartColumn - 1
	if line > 0 {
		at--
	}
	for at >= 0 && at < len(text) && text[at] == '\n' {
		at++
	}
	if at < 0 || at > len(text) || !strings.HasPrefix(text[at:], finding.Match) {
		if i := strings.Index(text[start:], finding.Match); i >= 0 {
			at = start + i
		} else {
			at = strings.Index(text, finding.Match)
		}
	}
	whole := []int{at, at + len(finding.Match)}
	groups := d.Config.Rules[finding.RuleID].Regex.FindStringSubmatchIndex(finding.Match)
	pick := -1
	if rule := d.Config.Rules[finding.RuleID]; rule.SecretGroup > 0 {
		pick = rule.SecretGroup
	} else {
		for g := 1; 2*g+1 < len(groups); g++ {
			if groups[2*g+1] > groups[2*g] {
				pick = g
				break
			}
		}
	}
	if pick < 0 || 2*pick+1 >= len(groups) || groups[2*pick] < 0 {
		return whole
	}
	secret := []int{at + groups[2*pick], at + groups[2*pick+1]}
	if text[secret[0]:secret[1]] != finding.Secret {
		return whole
	}
	return secret
}

func merged(spans [][]int) [][]int {
	if len(spans) == 0 {
		return nil
	}
	slices.SortFunc(spans, func(a, b []int) int { return a[0] - b[0] })
	out := [][]int{spans[0]}
	for _, span := range spans[1:] {
		last := out[len(out)-1]
		if span[0] <= last[1] {
			last[1] = max(last[1], span[1])
			continue
		}
		out = append(out, span)
	}
	return out
}
