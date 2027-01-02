// Package credentials finds the credentials in a text, for a writer that must leave them out of
// what it publishes or records: the result lines Dispatch answers for a check and the command a
// broker's release records.
//
// It runs gitleaks' default rule set, the gitleaks.toml of the release packages/envoy/go.mod
// pins, and the rules of credentials.toml beside it, through the gitleaks engine itself, with the
// start and the end of most of gitleaks' rules opened (openEnded), and it reads curl's options in
// Go (curlSpans): each line of a curl command, and each --cookie of any line. curl's options that
// take a credential (CurlCredentialLongOptions, CurlCredentialShortOptions) are the one list of
// shapes in Go code here, which that reader and the broker's reader of an argument vector both
// read. The engine's work grows faster than the text: for each finding it walks the text's line
// breaks to place it, and a rule's allowlist can read the finding's whole line, so a text of many
// findings costs about the findings times the text. Spans therefore reads at most the first
// ScanBytes of a text.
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
// prefix of one of these is read as it: by curlSpans, through curlOptionAt, and by
// CurlCredentialOption.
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

// curlOption is a curl option that takes a credential, after a blank or a line break: a cluster of
// short options (letters, digits and #, as in -4b and -#u) to its first letter of
// CurlCredentialShortOptions, whose value is the rest of the cluster or else the next word, as curl
// and the broker's reader of an argument vector read it (-u<token>:, whose letters may hold a b or
// an x), or any prefix of one of CurlCredentialLongOptions (--proxy-u reads as --proxy-user, as
// curl reads it), before a blank or =. curlValueSpan reads its value. A value may start with -:
// curl takes the word after the option whatever it is (--oauth2-bearer -R7q9…), and curlSpans
// reads such a word as an option too, as the broker's reader of an argument vector does, so the
// cluster of curl -oindex, whose first of those letters is the x at its end, hides its -b and the
// cookie after it. A letter of those inside the value of another short option is read as one too
// (the u of -oout.txt), as that reader reads it: more is hidden, not less.
const curlOption = `[ \t\r\n](?:-[0-9A-Za-z#]*?[<curl-short-options>][ \t]*|--(?:<curl-long-options>)(?:[ \t]+|=))`

// curlOptionAt is curlOption with its slots filled from credentials.go's lists, and cookieOptionAt
// is curl's --cookie alone, at a line's start or after a blank.
var (
	curlOptionAt   = sync.OnceValue(func() *stdregexp.Regexp { return filledCurlOption(curlOption) })
	cookieOptionAt = stdregexp.MustCompile(`(?:^|[ \t])--cookie(?:[ \t]+|=)`)
)

// filledCurlOption is pattern, curlOption or a form of it, with its slots filled from
// credentials.go's lists: each prefix of each of CurlCredentialLongOptions, longest first
// (curlLongPrefixes), and the letters of CurlCredentialShortOptions.
func filledCurlOption(pattern string) *stdregexp.Regexp {
	return stdregexp.MustCompile(strings.NewReplacer(
		"<curl-long-options>", curlLongPrefixes(),
		"<curl-short-options>", stdregexp.QuoteMeta(CurlCredentialShortOptions),
	).Replace(pattern))
}

// curlLongPrefixes is each prefix of each of CurlCredentialLongOptions once, longest first, quoted
// and joined with | for a regexp.
func curlLongPrefixes() string {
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
	return longestFirst(prefixes)
}

// longestFirst is names, longest first and then in order, quoted and joined with | for a regexp, so
// that an alternation tries a longer name before a name it starts with.
func longestFirst(names []string) string {
	names = slices.Clone(names)
	slices.SortFunc(names, func(a, b string) int { return cmp.Or(cmp.Compare(len(b), len(a)), strings.Compare(a, b)) })
	for i, name := range names {
		names[i] = stdregexp.QuoteMeta(name)
	}
	return strings.Join(names, "|")
}

var detector = sync.OnceValue(func() *detect.Detector {
	d, err := newDetector(extraRules)
	if err != nil {
		panic("credentials: the rules do not compile: " + err.Error())
	}
	return d
})

// joinedDetector is the detector with each rule that starts a token at openStart starting one at
// joinedStart instead (JoinedSpans).
var joinedDetector = sync.OnceValue(func() *detect.Detector {
	d, err := detectorStarting(extraRules, joinedStart)
	if err != nil {
		panic("credentials: the rules do not compile: " + err.Error())
	}
	return d
})

func newDetector(extra string) (*detect.Detector, error) {
	return detectorStarting(extra, openStart)
}

// detectorStarting is the detector of gitleaks' rules and extra, each rule opened (opened) with
// start in the place of the \b before a token.
func detectorStarting(extra, start string) (*detect.Detector, error) {
	cfg, err := gitleaksConfig(extra)
	if err != nil {
		return nil, err
	}
	if cfg.Allowlists, err = anchorLiteralAllowlist(cfg.Allowlists); err != nil {
		return nil, err
	}
	for id, rule := range cfg.Rules {
		rule.Allowlists = nil
		if rule.Regex != nil {
			if rule.Regex, err = opened(id, rule.Regex, start); err != nil {
				return nil, fmt.Errorf("rule %s: %w", id, err)
			}
		}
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

// gitleaksConfig is gitleaks' default configuration with the rules of extra added, as gitleaks
// reads it.
func gitleaksConfig(extra string) (config.Config, error) {
	vp := viper.New()
	vp.SetConfigType("toml")
	if err := vp.ReadConfig(strings.NewReader(config.DefaultConfig + "\n" + extra)); err != nil {
		return config.Config{}, err
	}
	var raw config.ViperConfig
	if err := vp.Unmarshal(&raw); err != nil {
		return config.Config{}, err
	}
	return raw.Translate()
}

// gitleaksEnd is how most of gitleaks' rules end a token: before a blank, a quote, a backtick, a ;,
// an escaped line break or the text's end. azureEnd is how its Azure client secret rule ends one.
// openEnd, which openEnded puts in the place of gitleaksEnd, ends a token before any character
// that is no ASCII letter or digit. azureOpenEnd, which it puts in the place of azureEnd, ends one
// at a word boundary without reading the mark there, or before a mark that is no blank: that rule
// reads the blank, quote or assignment's mark before a secret, so a second secret one blank after a
// first needs that blank left to its start. This end stops a secret that ends in a - . or ~ before
// a blank before that mark, and finds none of the shortest length, which has no character to give
// back, so credentials.toml's azure-ad-client-secret-mark-end reads such a secret whole. openStart,
// which openEnded puts in the place of a \b before a token, also starts one after a _. joinedStart,
// which joinedDetector puts in the place of openStart, starts one anywhere: after a letter or a
// digit too, where a deleted line break joined the token to the word before it (JoinedSpans).
// azureStart is how the Azure client secret rules start a secret: after the text's start, a blank,
// a quote or an assignment's mark. headerStart is how credentials.toml's header rules start a
// header's name: at a word boundary, or after curl's -H option or a group of short options that
// ends in H.
const (
	gitleaksEnd  = `(?:[\x60'"\s;]|\\[nr]|$)`
	azureEnd     = `(?:$|[\\'"\x60\s<),])`
	openEnd      = `(?:[^0-9A-Za-z]|$)`
	azureOpenEnd = `(?:\b|$|[^0-9A-Za-z\s])`
	openStart    = `(?:\b|_)`
	joinedStart  = ``
	azureStart   = `(?:^|[\\'"\x60\s>=:(,)])`
	headerStart  = `(?:\b|(?:^|[ \t])-[a-z]*H)`
)

// markStarts are the rules that start a token, or the header name before one, after a mark group
// of their own rather than at openStart (TestEachRuleThatKeepsAStartOrAnEndIsListed), each with
// that group as the rule writes it. joinedDetector drops the group, so a deleted line break that
// joined one of their tokens or headers to the word before it (DENYAuthorization: Bearer …) hides
// it no more than it hides the others. A release that writes one of them otherwise fails
// detectorStarting.
var markStarts = map[string]string{
	"azure-ad-client-secret":          azureStart,
	"azure-ad-client-secret-mark-end": azureStart,
	"dispatch-agent-token":            `(?:^|[^0-9A-Za-z_-])`,
	"authorization-header":            headerStart,
	"cookie-header":                   headerStart,
}

// closingEnd is where gitleaks' generic-api-key rule ends a value in the detector: where gitleaks
// ends it, and also before a run of the ASCII marks that close a word in prose or Markdown (a
// clause, a sentence, a bracket, an emphasis, a table's cell) that a blank, the text's end or a
// mark beyond ASCII follows (set auth=…, ok; (key=…); auth=…”), and before a comma or a &
// (auth=…,mode=fast). It takes that comma or & and no more, so the next name and its mark are left
// to the next finding (auth=…,auth=…). The rule does not take openEnd: one of
// its two forms of value holds letters, digits, + and / alone, and the other also . = and -, so
// openEnd would let it take the start of a path, a host name or a URL after a key's word, up to the
// first mark its value cannot hold (token: login.example.com/api).
const closingEnd = `(?:[\x60'"\s;]|\\[nr]|[),.:!?\]}>*|~]*(?:\s|$|[^\x00-\x7F\p{L}\p{N}\p{M}])|[,&])`

// rewritten are the rules whose regex openEnded cannot open as their shape asks, each as gitleaks
// writes it and as the detector runs it. The Sourcegraph rule also reads 40 hex digits alone where
// a text names Sourcegraph, the shape of a commit SHA: that form keeps gitleaks' start and end, so
// a link to a commit of a Sourcegraph repository stays readable, while its sgp_ forms start after a
// _ and end at any mark. A release that writes one of them otherwise fails newDetector.
var rewritten = map[string]struct{ from, to string }{
	"sourcegraph-access-token": {
		from: `(?i)\b(\b(sgp_(?:[a-fA-F0-9]{16}|local)_[a-fA-F0-9]{40}|sgp_[a-fA-F0-9]{40}|[a-fA-F0-9]{40})\b)` + gitleaksEnd,
		to:   `(?i)` + openStart + `(sgp_(?:[a-fA-F0-9]{16}|local)_[a-fA-F0-9]{40}|sgp_[a-fA-F0-9]{40})` + openEnd + `|\b([a-fA-F0-9]{40})\b` + gitleaksEnd,
	},
}

// opened is the regex the detector runs for the rule id, which gitleaks writes as expr: the rule of
// rewritten, generic-api-key with closingEnd at its end, and each other rule openEnded, with start
// in the place of openStart; where start is joinedStart, a rule of markStarts also without its
// mark group.
func opened(id string, expr *regexp.Regexp, start string) (*regexp.Regexp, error) {
	source := expr.String()
	body := source
	if r, ok := rewritten[id]; ok {
		if source != r.from {
			return nil, fmt.Errorf("gitleaks writes it as %q, not as rewritten holds it: read the release's rule again", source)
		}
		body = r.to
	} else if id == "generic-api-key" {
		rest, ok := strings.CutSuffix(source, gitleaksEnd)
		if !ok {
			return nil, fmt.Errorf("it does not end in %s: read the release's rule again", gitleaksEnd)
		}
		body = rest + closingEnd
	} else {
		body = openEnded(source, unnamedGroups(expr) > 0)
	}
	body = strings.ReplaceAll(body, openStart, start)
	if mark, ok := markStarts[id]; ok {
		if strings.Count(body, mark) != 1 {
			return nil, fmt.Errorf("it does not start its token after %s once: read the release's rule again", mark)
		}
		if start == joinedStart {
			body = strings.Replace(body, mark, "", 1)
		}
	}
	if body == source {
		return expr, nil
	}
	return stdregexp.Compile(body)
}

// openEnded is a rule's regex, source as gitleaks writes it, with each gitleaksEnd in it replaced
// by openEnd and each azureEnd by azureOpenEnd, and a \b at its start (after an optional (?i)) or
// at the start of an alternative (|\b() replaced by openStart. As gitleaks writes them, those rules
// miss a token that a comma, a full stop, a bracket, a slash, a & or a tag follows with or without
// a blank after it (npm_…, [npm_…](x), a=npm_…&b=1, npm_…</b>), and one that a _ glues to a word
// before it (k_npm_…). A rule whose token may hold a - or a _ can now also end a token there, which
// hides the start of a longer word: more, not less. Where a rule that starts at a \b has no group
// that captures (captures says whether it has one), openEnded puts its token in one, up to a \b or
// a mark that ends it (tokenEnd), so a finding's secret holds no _ before the token.
func openEnded(source string, captures bool) string {
	body := strings.ReplaceAll(source, gitleaksEnd, openEnd)
	body = strings.ReplaceAll(body, azureEnd, azureOpenEnd)
	body = strings.ReplaceAll(body, `|\b(`, `|`+openStart+`(`)
	flags := ""
	if rest, ok := strings.CutPrefix(body, "(?i)"); ok {
		flags, body = "(?i)", rest
	}
	rest, ok := strings.CutPrefix(body, `\b`)
	if !ok {
		return flags + body
	}
	if captures {
		return flags + openStart + rest
	}
	token, end := rest, ""
	if at := tokenEnd.FindStringIndex(rest); at != nil {
		token, end = rest[:at[0]], rest[at[0]:]
	}
	return flags + openStart + "(" + token + ")" + end
}

// tokenEnd is how a rule that captures nothing ends its token: a \b, or a group that reads one mark
// the token cannot hold, or the text's end (Sentry's (?:[^a-zA-Z0-9+/]|\z)).
var tokenEnd = stdregexp.MustCompile(`(?:\\b|\(\?:\[\^[^\]]*\]\|\\z\))$`)

// unnamedGroups is how many groups of expr capture with no name. gitleaks takes a finding's secret
// from the first of its groups that is not empty, named or not; a named group of a gitleaks rule
// is one form of the token's start (the JWT in base64 names a group for each header), so
// secretSpan takes no named group for the secret.
func unnamedGroups(expr *regexp.Regexp) int {
	n := 0
	for _, name := range expr.SubexpNames()[1:] {
		if name == "" {
			n++
		}
	}
	return n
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

// hostAfterHostKey is a lowercase DNS name after a key that names a host, to the end of a finding
// of generic-api-key, with the rule's end in the detector (closingEnd).
const hostAfterHostKey = `(?i:host(?:name)?|base|ur[il]|endpoint|domain|server|origin|audience|issuer)["']?[ \t]*(?:=|>|:{1,3}=|\|\||:|=>|\?=|,)[\x60'"\s=]{0,5}(?:[a-z0-9](?:[a-z0-9-]*[a-z0-9])?\.)+[a-z]{2,24}` + closingEnd + `?$`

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
// at a span that runs over the break.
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

// JoinedSpans is the span of each credential in text that a word before it may hide from Spans,
// as Spans answers spans, for a reader of text that a writer cleaned by deleting its line breaks
// (the broker's record.Sanitize). The deletion joins a token on its own line to the word before it
// (DENY, a line break, then sk_live_… is stored as DENYsk_live_…), and a rule that starts a token
// at a word boundary or a _ (openStart), or after a mark of its own (markStarts), does not find it
// there. This detector (joinedDetector) starts such a token anywhere. The deletion of a tab or a
// line break also joins a curl option to the word before it or to its value, and joinedCurlSpans
// reads such an option. It reads the first ScanBytes of text, as Spans does, and Spans answers the
// rest of a longer one, so a reader takes both. A token can now start inside a longer word (the
// rk_test_… of work_test_…), which hides more and never less.
func JoinedSpans(text string) [][]int {
	return spansWith(joinedDetector(), joinedCurlSpans, text[:min(len(text), ScanBytes)])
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
	return spansWith(d, curlSpans, text)
}

// spansWith is the spans of text that d and curl, a reader of curl commands, find in it, as given
// and with its line breaks taken out.
func spansWith(d *detect.Detector, curl func(string) [][]int, text string) [][]int {
	found := secretSpans(d, curl, text)
	if joined, at := withoutLineBreaks(text); at != nil {
		for _, span := range secretSpans(d, curl, joined) {
			found = append(found, []int{at[span[0]], at[span[1]-1] + 1})
		}
	}
	return merged(found)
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

func secretSpans(d *detect.Detector, curl func(string) [][]int, text string) [][]int {
	found := curl(text)
	findings := d.DetectContext(context.Background(), detect.Fragment{Raw: text})
	if len(findings) == 0 {
		return found
	}
	var lineStarts []int
	for i := range len(text) {
		if text[i] == '\n' {
			lineStarts = append(lineStarts, i+1)
		}
	}
	for i := range findings {
		found = append(found, secretSpan(d, text, lineStarts, &findings[i]))
	}
	return found
}

// curlWord is the word curl, which starts a curl command, also where a word runs into it: a writer
// that deletes line breaks (the broker's record.Sanitize) joins a command on its own line to the
// word before it, so DENY, a line break, then curl -u joe:… is stored as DENYcurl -u joe:….
var curlWord = stdregexp.MustCompile(`curl\b`)

// curlSpans is the span of the value of each curl option that takes a credential in text, on each
// line from the word curl to the line's end (curlValues), and on each line after a curl line that
// ends in a \, which a shell joins to it (curl \ then -4b sid=… on the next line). It reads a line
// whatever the rules find on it: gitleaks' global allowlist drops a value such as $HTTPS_PROXY,
// /tmp/jar or x, and a rule matches once from the word curl, so a reader that started from a rule's
// finding would print the later values of curl -x $HTTPS_PROXY -b sid=…. On a line that holds
// --cookie, it also reads each --cookie alone (cookieOptionAt) over the whole line, with or without
// the word curl before it, as a command a log prints over several lines puts one on a line of its
// own, also at the line's start and after a quoted value; a cookie that holds the word curl
// (sid=a1-curl-z9) is read whole. It reads no -b there: the -b of another command (git checkout -b)
// names no cookie. Where a \ ends a line after an option, the first word of the next line, after
// the blanks that indent it, is that option's value. Where both read one value, Spans merges the
// two spans.
func curlSpans(text string) [][]int {
	return curlSpansWith(text, firstOf(curlOptionAt()))
}

// joinedCurlSpans is curlSpans of a text whose writer deleted its tabs and line breaks (the broker's
// record.Sanitize), where an option may stand where a deleted rune stood (joinedCurlOption).
func joinedCurlSpans(text string) [][]int {
	return curlSpansWith(text, joinedCurlOption)
}

// optionFinder is the index in text where the value of the first curl option that takes a
// credential in text[from:to] starts, or -1 where text[from:to] holds none.
type optionFinder func(text string, from, to int) int

// firstOf is the optionFinder of option, whose match ends where the option's value starts.
func firstOf(option *stdregexp.Regexp) optionFinder {
	return func(text string, from, to int) int {
		at := option.FindStringIndex(text[from:to])
		if at == nil {
			return -1
		}
		return from + at[1]
	}
}

func curlSpansWith(text string, option optionFinder) [][]int {
	var found [][]int
	continued, pending := false, false
	for start := 0; start < len(text); {
		end, next := len(text), len(text)
		if i := strings.IndexAny(text[start:], "\r\n"); i >= 0 {
			end, next = start+i, start+i+1
			if text[end] == '\r' && next < len(text) && text[next] == '\n' {
				next++
			}
		}
		line := text[start:end]
		if pending {
			if span := curlValueSpan(text, end-len(strings.TrimLeft(line, " \t")), end); span != nil {
				found = append(found, span)
			}
		}
		pending = false
		if strings.Contains(line, "--cookie") {
			values, more := curlValues(text, start, end, firstOf(cookieOptionAt))
			found, pending = append(found, values...), more
		}
		from := -1
		if continued {
			from = start - 1
		} else if at := curlWord.FindStringIndex(line); at != nil {
			from = start + at[1]
		}
		if from >= 0 {
			values, more := curlValues(text, from, end, option)
			found, pending = append(found, values...), pending || more
		}
		continued = from >= 0 && strings.HasSuffix(strings.TrimRight(line, " \t"), `\`)
		start = next
	}
	return found
}

// curlValues is the span of the value of each option that option finds in text[from:to], the rest
// of a line after the word curl or a line with no curl, and whether the last option's value is on
// the next line. A \ after an option with only blanks after it to the line's end is a shell's mark
// that the line goes on, and a \ and blanks before a value are that mark where the text's line
// breaks were taken out (withoutLineBreaks), so neither is a value. A value that starts with - is
// read as an option too, as curlOption says. An option that starts inside a value read before is
// not read again, so the reader reads each byte in one value at most, and its work grows with the
// line, where a value can run over the rest of a line (--cookie=-a\ --cookie=-a\ …).
func curlValues(text string, from, to int, option optionFinder) (found [][]int, pending bool) {
	read := from
	for from < to {
		value := option(text, from, to)
		if value < 0 {
			break
		}
		if value < read {
			from = value
			continue
		}
		if value < to && text[value] == '\\' {
			after := value + 1
			for after < to && (text[after] == ' ' || text[after] == '\t') {
				after++
			}
			if after == to {
				return found, true
			}
			if after > value+1 {
				value = after
			}
		}
		span := curlValueSpan(text, value, to)
		if span == nil {
			from = value
			continue
		}
		found = append(found, span)
		read = span[1]
		if text[value] == '-' {
			from = value - 1
		} else {
			from = span[1]
		}
	}
	return found, false
}

// curlLongerOptions are curl's long options (curl 8.14.1, curl --help all) whose name starts with
// the whole name of one of CurlCredentialLongOptions and that take no credential. The joined read
// (joinedCurlOption) reads a whole name with its value right after it, and it reads these names as
// the options they are: --user-agent is no --user whose value is -agent.
var curlLongerOptions = []string{
	"cert-status", "cert-type", "cookie-jar", "proxy-anyauth", "proxy-basic", "proxy-ca-native",
	"proxy-cacert", "proxy-capath", "proxy-cert-type", "proxy-ciphers", "proxy-crlfile", "proxy-digest",
	"proxy-header", "proxy-http2", "proxy-insecure", "proxy-key", "proxy-key-type", "proxy-negotiate",
	"proxy-ntlm", "proxy-pinnedpubkey", "proxy-service-name", "proxy-ssl-allow-beast",
	"proxy-ssl-auto-client-cert", "proxy-tls13-ciphers", "proxy-tlsauthtype", "proxy-tlsuser",
	"proxy-tlsv1", "proxy1.0", "proxytunnel", "user-agent",
}

// cookieValue is the start of a cookie's value as -b takes it: a cookie's name (the token
// characters of RFC 6265) and =.
var cookieValue = stdregexp.MustCompile("^[!#$%&'*+.^_`|~0-9A-Za-z-]+=")

// joinedCurlReaders are the patterns of joinedCurlOption: curlOption with a \ also before the
// option (afterMark); a long option after any character (long), a prefix of one of
// CurlCredentialLongOptions before a blank or =, or a whole name before a blank, = or its value; and
// a cluster of short options to its first letter of CurlCredentialShortOptions (short), which the
// first group holds.
type joinedCurlReaders struct {
	afterMark, long, short *stdregexp.Regexp
}

var joinedCurlPatterns = sync.OnceValue(func() joinedCurlReaders {
	const blank = `[ \t\r\n]`
	if !strings.HasPrefix(curlOption, blank) {
		panic("credentials: curlOption no longer starts with " + blank + ": read joinedCurlPatterns again")
	}
	return joinedCurlReaders{
		afterMark: filledCurlOption(`[ \t\r\n\\]` + curlOption[len(blank):]),
		long: stdregexp.MustCompile(`--(?:(?:` + curlLongPrefixes() + `)(?:[ \t]+|=)|(?:` +
			longestFirst(CurlCredentialLongOptions) + `)(?:[ \t]+|=)?)`),
		short: stdregexp.MustCompile(`-[0-9A-Za-z#]*?([` + stdregexp.QuoteMeta(CurlCredentialShortOptions) + `])[ \t]*`),
	}
})

// joinedCurlOption is the optionFinder of a text whose writer deleted its tabs and line breaks,
// where a curl option may stand where a deleted rune stood, with nothing between it and the word
// before it or its value. It finds the first of:
//   - curlOption, also after a \: a shell's mark, a line break, then the option unindented or after
//     a tab, is stored as \-u name:… or \--user name:…;
//   - a long option after any character (curl--user name:…, -s--user name:…): a prefix of one of
//     CurlCredentialLongOptions before a blank or =, or a whole name before a blank, = or its value
//     itself (--username:… for --user, a tab, name:…). A name that runs on into one of
//     curlLongerOptions is that option (--user-agent, --cookie-jar); a value may start with -;
//   - a cluster of short options after any character but a -, whose value has the form of the
//     option's value: a : with a character that is no blank after it for -u, -U, -E and -x
//     (name:password, a certificate and its password, a proxy with its login), and a cookie's
//     name and = for -b (curl-u name:…, -X POST-u name:…, curl -s-uname:…). The value is the next
//     word or stands right after the letter, but inside an address, a word with :// before the -,
//     only the next word (https://x.test/a-u name:…). So the -u of my-url and of
//     https://app-us1.example:8443, the -Requ of the header X-Request-Id: 7 and the -E of
//     Accept-Encoding: gzip, whose : has a blank after it, are no options. A header written with
//     no blank after its : may be hidden.
//
// This hides more than curl reads, never less.
func joinedCurlOption(text string, from, to int) int {
	readers := joinedCurlPatterns()
	start, value := -1, -1
	take := func(at, end int) {
		if start < 0 || at < start {
			start, value = at, end
		}
	}
	if at := readers.afterMark.FindStringIndex(text[from:to]); at != nil {
		take(from+at[0], from+at[1])
	}
	for pos := from; pos < to && (start < 0 || pos < start); {
		at := readers.long.FindStringIndex(text[pos:to])
		if at == nil {
			break
		}
		if !runsOnIntoALongerOption(text[pos+at[0]+2 : to]) {
			take(pos+at[0], pos+at[1])
			break
		}
		pos += at[0] + 1
	}
	for pos := from; pos < to && (start < 0 || pos < start); {
		match := readers.short.FindStringSubmatchIndex(text[pos:to])
		if match == nil {
			break
		}
		at, end, letter := pos+match[0], pos+match[1], text[pos+match[2]]
		if (at == 0 || text[at-1] != '-') && shortValueHasItsForm(text, at, pos+match[3], end, to, letter) {
			take(at, end)
			break
		}
		pos = at + 1
	}
	return value
}

// runsOnIntoALongerOption reports whether name, the text after a long option's --, starts with one
// of curlLongerOptions.
func runsOnIntoALongerOption(name string) bool {
	return slices.ContainsFunc(curlLongerOptions, func(option string) bool { return strings.HasPrefix(name, option) })
}

// shortValueHasItsForm reports whether the value at text[value:to] of the short option letter, whose
// cluster starts at text[at] and ends after the letter at text[after], has the form joinedCurlOption
// needs: after a blank where the cluster stands inside an address, and then a : with a character
// after it for -u, -U, -E and -x, or a cookie's name and = for -b.
func shortValueHasItsForm(text string, at, after, value, to int, letter byte) bool {
	if value == after && strings.Contains(text[strings.LastIndexAny(text[:at], " \t\n\f\r")+1:at], "://") {
		return false
	}
	span := curlValueSpan(text, value, to)
	if span == nil {
		return false
	}
	word := text[span[0]:span[1]]
	if letter == 'b' {
		return cookieValue.MatchString(word)
	}
	colon := strings.IndexByte(word, ':')
	return colon >= 0 && colon < len(word)-1
}

// curlValueSpan is the span of the value that starts at text[at] and ends by to, or nil where none
// does. The value is the word there as a shell reads it, of quoted and unquoted parts up to a blank
// or a backtick outside quotes (joe:"my pass"), where a backslash keeps the character after it in
// the word, a blank among them (a=1\;\ sid=…), also a quote inside double quotes ("sid=a\" b"), and
// the inside of a word that one pair of quotes holds whole. A quote after backslashes (\", \' or
// \\\") opens a part, as a command inside another pair of quotes (a JSON string, an argument to
// ssh) writes its value's quotes. The part runs to the next same quote after exactly as many
// backslashes. A quote after more backslashes belongs to a deeper pair (\"x=\\\"q r\\\"\"), and a
// quote after none belongs to another value (the " of -b "a=1; sid=…" after joe:p\"q), so neither
// closes the part. A part that no quote closes runs to to: the line's end, or the text's end where
// the line breaks were taken out (withoutLineBreaks). This hides the lines after a value that holds
// one escaped quote alone (joe:p\"q). But a terminal may wrap a quoted value over lines, and a cut
// may take its closing quote away, and then the rest of the value stands on those lines.
func curlValueSpan(text string, at, to int) []int {
	if at >= to {
		return nil
	}
	if quote := text[at]; quote == '"' || quote == '\'' {
		if end := closingQuote(text, at+1, to, quote, 0); end >= 0 && (end+1 == to || curlBlank(text[end+1])) {
			if end == at+1 {
				return nil
			}
			return []int{at + 1, end}
		}
	}
	end := at
word:
	for end < to {
		switch c := text[end]; {
		case c == '"' || c == '\'':
			end = afterPart(text, end+1, to, c, 0)
		case c == '\\':
			quote := end
			for quote < to && text[quote] == '\\' {
				quote++
			}
			if quote < to && (text[quote] == '"' || text[quote] == '\'') {
				end = afterPart(text, quote+1, to, text[quote], quote-end)
			} else {
				end = min(end+2, to)
			}
		case c == '`' || curlBlank(c):
			break word
		default:
			end++
		}
	}
	if end == at {
		return nil
	}
	return []int{at, end}
}

// afterPart is the end of a quoted part whose inside starts at text[from], after its closing quote
// (closingQuote), or to where no quote closes it.
func afterPart(text string, from, to int, quote byte, backslashes int) int {
	if end := closingQuote(text, from, to, quote, backslashes); end >= 0 {
		return end + 1
	}
	return to
}

// closingQuote is the index of the quote in text[from:to] that closes a part that quote opened
// after backslashes backslashes, or -1 where none does. After none, a " closes at the first "
// after an even run of backslashes, which keep the character after them in pairs, and a ' at the
// first '. After one or more, the quote closes at the first same quote after exactly as many. The
// quote that opened the part stands at text[from-1], so a run counted back from a quote in
// text[from:to] holds no backslash before the part.
func closingQuote(text string, from, to int, quote byte, backslashes int) int {
	for from < to {
		i := strings.IndexByte(text[from:to], quote)
		if i < 0 {
			return -1
		}
		at := from + i
		run := 0
		for text[at-run-1] == '\\' {
			run++
		}
		closes := quote == '\'' || run%2 == 0
		if backslashes > 0 {
			closes = run == backslashes
		}
		if closes {
			return at
		}
		from = at + 1
	}
	return -1
}

// curlBlank reports whether c ends a word outside quotes: a blank of Go's regexp \s, which is a
// space, a tab, a line feed, a form feed or a carriage return.
func curlBlank(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\f' || c == '\r'
}

// firstGroup is the first capture group of match, as FindStringSubmatchIndex returns it, that is
// not empty and has no name in names, or -1 where there is none.
func firstGroup(match []int, names []string) int {
	for g := 1; 2*g+1 < len(match); g++ {
		if match[2*g+1] > match[2*g] && names[g] == "" {
			return g
		}
	}
	return -1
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
	rule := d.Config.Rules[finding.RuleID]
	groups := rule.Regex.FindStringSubmatchIndex(finding.Match)
	pick := rule.SecretGroup
	if pick <= 0 {
		pick = firstGroup(groups, rule.Regex.SubexpNames())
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
