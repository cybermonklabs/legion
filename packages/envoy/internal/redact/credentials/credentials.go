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
// curl reads it), before a blank or =. curlWords reads its value. A value may start with -:
// curl takes the word after the option whatever it is (--oauth2-bearer -R7q9…), and curlSpans
// reads such a word as an option too, as the broker's reader of an argument vector does, so the
// cluster of curl -oindex, whose first of those letters is the x at its end, hides its -b and the
// cookie after it. A letter of those inside the value of another short option is read as one too
// (the u of -oout.txt), as that reader reads it: more is hidden, not less.
const curlOption = `[ \t\r\n](?:-[0-9A-Za-z#]*?[<curl-short-options>][ \t]*|--(?:<curl-long-options>)(?:[ \t]+|=))`

// curlOptionAt is curlOption with its slots filled from credentials.go's lists, and cookieOptionAt
// is curl's --cookie alone, at a line's start or after a blank.
var (
	curlOptionAt = sync.OnceValue(func() *stdregexp.Regexp {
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
		return stdregexp.MustCompile(strings.NewReplacer(
			"<curl-long-options>", strings.Join(prefixes, "|"),
			"<curl-short-options>", stdregexp.QuoteMeta(CurlCredentialShortOptions),
		).Replace(curlOption))
	})
	cookieOptionAt = stdregexp.MustCompile(`(?:^|[ \t])--cookie(?:[ \t]+|=)`)
)

var detector = sync.OnceValue(func() *detect.Detector {
	d, err := newDetector(extraRules)
	if err != nil {
		panic("credentials: the rules do not compile: " + err.Error())
	}
	return d
})

func newDetector(extra string) (*detect.Detector, error) {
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
			if rule.Regex, err = opened(id, rule.Regex); err != nil {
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
// which openEnded puts in the place of a \b before a token, also starts one after a _.
const (
	gitleaksEnd  = `(?:[\x60'"\s;]|\\[nr]|$)`
	azureEnd     = `(?:$|[\\'"\x60\s<),])`
	openEnd      = `(?:[^0-9A-Za-z]|$)`
	azureOpenEnd = `(?:\b|$|[^0-9A-Za-z\s])`
	openStart    = `(?:\b|_)`
)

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
// rewritten, generic-api-key with closingEnd at its end, and each other rule openEnded.
func opened(id string, expr *regexp.Regexp) (*regexp.Regexp, error) {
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
	found := secretSpans(d, text)
	if joined, at := withoutLineBreaks(text); at != nil {
		for _, span := range secretSpans(d, joined) {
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

func secretSpans(d *detect.Detector, text string) [][]int {
	found := curlSpans(text)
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

// curlWord is the word curl, which starts a curl command.
var curlWord = stdregexp.MustCompile(`\bcurl\b`)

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
			at := end - len(strings.TrimLeft(line, " \t"))
			if start, _, longer, ok := newCurlWords(text, at, end).value(at); ok {
				found = append(found, []int{start, longer})
			}
		}
		pending = false
		if strings.Contains(line, "--cookie") {
			values, more := curlValues(text, start, end, cookieOptionAt)
			found, pending = append(found, values...), more
		}
		from := -1
		if continued {
			from = start - 1
		} else if at := curlWord.FindStringIndex(line); at != nil {
			from = start + at[1]
		}
		if from >= 0 {
			values, more := curlValues(text, from, end, curlOptionAt())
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
// read as an option too, as curlOption says.
//
// curlWords reads each value in two ways, and the span runs to the end of the longer reading. An
// option inside the longer reading is a word of the value in one way and an option in the other,
// so the next option is looked for after the end of the shorter reading, and an option that starts
// inside the shorter reading is not read. A span starts after the end of the spans found before
// it, so curlValues returns each byte of the line in one span at most. Its work grows with the line
// too, however far the values run over the options after them (--cookie=-a\ --cookie=-a\ …), as
// curlWords finds each closing quote and each word's end once for the line.
func curlValues(text string, from, to int, option *stdregexp.Regexp) (found [][]int, pending bool) {
	var words *curlWords
	read, returned := from, from
	for from < to {
		at := option.FindStringIndex(text[from:to])
		if at == nil {
			break
		}
		value := from + at[1]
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
		if words == nil {
			words = newCurlWords(text, from, to)
		}
		start, shorter, longer, ok := words.value(value)
		if !ok {
			from = value
			continue
		}
		if start = max(start, returned); start < longer {
			found = append(found, []int{start, longer})
			returned = longer
		}
		read = shorter
		if text[value] == '-' {
			from = value - 1
		} else {
			from = shorter
		}
	}
	return found, false
}

// The two ways in which curlWords reads a word. A curl command inside another pair of quotes (a
// JSON string, an argument to ssh) writes its value's quotes after backslashes (\", \' or \\\"),
// and there such a quote opens a part of the value (escapedOpens). A shell reads a quote after a
// backslash as a byte of the word (escapedStays), as in joe:p\"q. The reader cannot tell how many
// pairs of quotes hold the command, so it reads each word in both ways and hides what either
// reads.
const (
	escapedOpens = iota
	escapedStays
)

// curlWords reads the words of one line, text[from:to], for curlValues. A word is the value of an
// option as a shell reads it: quoted and unquoted parts up to a blank or a backtick outside quotes
// (joe:"my pass"), or the inside of a word that one pair of quotes holds whole. In escapedOpens, a
// run of backslashes keeps the one byte after it in the word, a blank too, whatever the length of
// the run. Each pair of quotes around a command doubles the backslashes before an escaped blank, so
// a shell's a=1\;\ sid=… is a=1\\;\\ sid=… in a JSON string. In escapedStays, as a shell reads the
// command, an odd run keeps the one byte after it and an even run keeps none, so a blank after an
// even run ends the word (-b a=1\\ -u joe:…). In escapedOpens, a quote after backslashes opens a
// part that runs to the next same quote after exactly as many backslashes. A quote after more
// backslashes belongs to a deeper pair (\"x=\\\"q r\\\"\"), and a quote after none belongs to
// another value (the " of -b "a=1; sid=…" after joe:p\"q), so neither closes the part. In
// escapedStays, a quote after an odd run is the one byte that the run keeps, and a quote after an
// even run opens a part.
//
// A part that no quote closes runs to to: the line's end, or the text's end where the line breaks
// were taken out (withoutLineBreaks). This hides the lines after a value that holds one escaped
// quote alone (joe:p\"q). But a terminal may wrap a quoted value over lines, and a cut may take its
// closing quote away, and then the rest of the value stands on those lines.
type curlWords struct {
	text     string
	from, to int
	// closer[i-from] is the index of the quote that closes the part that the quote at text[i]
	// opens, or -1 where none does.
	closer []int
	// ends[way][i-from] is the end of the word read in way from text[i], or 0 where that word was
	// not read yet. A word that is read ends after its first byte, so its end is not 0.
	ends [2][]int
}

// newCurlWords is curlWords of text[from:to], with the closing quote of each quote found in one
// pass from to back to from. A " that opens a part is closed by the first " after an even run of
// backslashes, which keep the byte after them in pairs inside double quotes. A ' that opens a part
// is closed by the first '. A quote after a run of backslashes is closed by the first same quote
// after exactly as many. Each backslash is in the run before one quote at most, so the pass counts
// each byte of the line once.
func newCurlWords(text string, from, to int) *curlWords {
	w := &curlWords{text: text, from: from, to: to, closer: make([]int, to-from), ends: [2][]int{make([]int, to-from), make([]int, to-from)}}
	double, single := -1, -1
	type quoteRun struct {
		quote byte
		run   int
	}
	nearest := map[quoteRun]int{}
	for i := to - 1; i >= from; i-- {
		quote := text[i]
		if quote != '"' && quote != '\'' {
			continue
		}
		run := 0
		for i-run > 0 && text[i-run-1] == '\\' {
			run++
		}
		closer := single
		if quote == '"' {
			closer = double
		}
		if run > 0 {
			closer = -1
			if at, ok := nearest[quoteRun{quote, run}]; ok {
				closer = at
			}
		}
		w.closer[i-from] = closer
		nearest[quoteRun{quote, run}] = i
		if quote == '\'' {
			single = i
		} else if run%2 == 0 {
			double = i
		}
	}
	return w
}

// value is the value that starts at text[at], read in both ways: its start, and the ends of the
// shorter and the longer reading, or false where there is none (at is to, a blank or a backtick is
// there, or a pair of quotes holds nothing). A value that one pair of quotes holds whole, up to a
// blank or to, starts inside the quotes, and both ways read it the same.
func (w *curlWords) value(at int) (start, shorter, longer int, ok bool) {
	if at >= w.to {
		return 0, 0, 0, false
	}
	if quote := w.text[at]; quote == '"' || quote == '\'' {
		if end := w.closer[at-w.from]; end >= 0 && (end+1 == w.to || curlBlank(w.text[end+1])) {
			return at + 1, end, end, end > at+1
		}
	}
	first, second := w.end(at, escapedOpens), w.end(at, escapedStays)
	return at, min(first, second), max(first, second), first > at
}

// end is the end of the word that starts at text[at], read in way: at the first blank or backtick
// outside its parts, or at to. How the word goes on from a byte does not depend on where the word
// started. So a word that reaches a byte that an earlier word went through in the same way ends
// where that word ends. end goes to such a byte or to the word's end, and then writes the end at
// each byte it went through. So it goes through each byte of the line at most twice in each way.
func (w *curlWords) end(at, way int) int {
	ends := w.ends[way]
	end := at
	for end < w.to && ends[end-w.from] == 0 {
		next, goesOn := w.next(end, way)
		if !goesOn {
			break
		}
		end = next
	}
	if end < w.to && ends[end-w.from] != 0 {
		end = ends[end-w.from]
	}
	for i := at; i < end && ends[i-w.from] == 0; i, _ = w.next(i, way) {
		ends[i-w.from] = end
	}
	return end
}

// next is where a word read in way goes on after text[i], or false where a blank or a backtick at
// text[i] ends it. A quote opens a part that runs past its closing quote, or to to where none
// closes it. In escapedOpens, a run of backslashes keeps the one byte after it, and a quote after
// the run opens a part. In escapedStays, an odd run keeps the one byte after it, and an even run
// keeps none: each pair of backslashes is one backslash of the word, so a blank after the run ends
// the word and the next word is an option again (-b a=1\\ -u joe:…).
func (w *curlWords) next(i, way int) (int, bool) {
	switch c := w.text[i]; {
	case c == '`' || curlBlank(c):
		return i, false
	case c == '"' || c == '\'':
		return w.afterPart(i), true
	case c == '\\':
		run := i
		for run < w.to && w.text[run] == '\\' {
			run++
		}
		switch {
		case run == w.to:
			return w.to, true
		case way == escapedOpens && (w.text[run] == '"' || w.text[run] == '\''):
			return w.afterPart(run), true
		case way == escapedStays && (run-i)%2 == 0:
			return run, true
		}
		return run + 1, true
	}
	return i + 1, true
}

// afterPart is the end of the part that the quote at text[quote] opens: after its closing quote, or
// to where none closes it.
func (w *curlWords) afterPart(quote int) int {
	if end := w.closer[quote-w.from]; end >= 0 {
		return end + 1
	}
	return w.to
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
