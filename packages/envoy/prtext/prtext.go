// Package prtext reads what the text of a pull request names for its attribution to a Dispatch
// issue: the issue keys a text names (Keys), its `Dispatch:` trailer lines (TrailerLines) and the
// keys they name (TrailerKeys), and the GitHub issues a body cites (CitedIssues). The Envoy
// listener reads a pull request body's inputs whole (ReadBody) before it cuts the body for its
// envelope, and Dispatch's attribution reads them with the same functions, from the whole body or
// from the inputs an envelope carries (ParseBodyInputs), so the two cannot disagree.
//
// Every reading that finds nothing answers an empty list, never nil: Dispatch stores a nil input as
// one it never read.
package prtext

import (
	"cmp"
	"encoding/json"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/distinct"
)

var issueKey = regexp.MustCompile(`\b[A-Z][A-Z0-9]{1,9}-[1-9][0-9]*\b`)

var dispatchTrailer = regexp.MustCompile(`(?im)^[ \t]*dispatch:[ \t]+(.*)$`)

// Keys is the issue keys texts name, in the order they first appear.
func Keys(texts ...string) []string {
	keys := distinct.New()
	for _, text := range texts {
		keys.Add(issueKey.FindAllString(text, -1)...)
	}
	return keys.List()
}

// IsKey reports whether text is one issue key and nothing else.
func IsKey(text string) bool {
	return text != "" && issueKey.FindString(text) == text
}

// TrailerLines is each `Dispatch:` trailer line of text, whole, in order: a line that starts,
// after spaces or tabs, with `dispatch:` in any case, then a space or a tab.
func TrailerLines(text string) []string {
	return append([]string{}, dispatchTrailer.FindAllString(text, -1)...)
}

// TrailerKeys is the issue keys the `Dispatch:` trailer lines of texts name, in the order they
// first appear.
func TrailerKeys(texts ...string) []string {
	keys := distinct.New()
	for _, text := range texts {
		for _, line := range dispatchTrailer.FindAllStringSubmatch(text, -1) {
			keys.Add(issueKey.FindAllString(line[1], -1)...)
		}
	}
	return keys.List()
}

// TrailerNaming is the first `Dispatch:` trailer line of text that names key, trimmed of spaces,
// tabs and carriage returns at its ends, and "" where none does.
func TrailerNaming(text, key string) string {
	for _, match := range dispatchTrailer.FindAllStringSubmatch(text, -1) {
		if slices.Contains(issueKey.FindAllString(match[1], -1), key) {
			return strings.Trim(match[0], " \t\r")
		}
	}
	return ""
}

// Reads counts what CitedIssues read of a Body: its passes over the text, the spans it was handed
// and their length in all, and the longest of them.
type Reads struct {
	Passes, Spans, Handed, Longest int
}

// Body is a text CitedIssues reads, counting its reads into reads where that is not nil.
type Body struct {
	text  string
	reads *Reads
}

// NewBody is text as CitedIssues reads it, counting its reads into reads, nil for none.
func NewBody(text string, reads *Reads) Body {
	return Body{text: text, reads: reads}
}

func (b Body) find(re *regexp.Regexp) [][]int {
	if b.reads != nil {
		b.reads.Passes++
	}
	return re.FindAllStringSubmatchIndex(b.text, -1)
}

func (b Body) span(from, to int) string {
	if b.reads != nil {
		b.reads.Spans++
		b.reads.Handed += to - from
		b.reads.Longest = max(b.reads.Longest, to-from)
	}
	return b.text[from:to]
}

var (
	githubIssuePath     = regexp.MustCompile(`/([\w.-]+)/([\w.-]+)/issues/([1-9][0-9]*)\b`)
	githubBareReference = regexp.MustCompile(`(?:^|[^\w&/#])#([1-9][0-9]{1,5})\b`)
)

const (
	maxHostName   = 253
	citationReach = 2*maxHostName + 1
)

// CitedIssues is the URL of each GitHub issue body cites, in the order the body cites them: each
// path of a github.com URL to an issue, and each bare #N, an issue of repo.
func CitedIssues(repo string, body Body) []string {
	type citation struct {
		at  int
		url string
	}
	citations := []citation{}
	for _, match := range body.find(githubIssuePath) {
		from := max(0, match[0]-citationReach)
		if !citesGitHubIssue(body.span(from, match[1]), match[0]-from) {
			continue
		}
		citations = append(citations, citation{match[0], "https://github.com/" + body.span(match[2], match[3]) + "/" + body.span(match[4], match[5]) + "/issues/" + body.span(match[6], match[7])})
	}
	for _, match := range body.find(githubBareReference) {
		citations = append(citations, citation{match[2], "https://github.com/" + repo + "/issues/" + body.span(match[2], match[3])})
	}
	slices.SortStableFunc(citations, func(a, b citation) int { return cmp.Compare(a.at, b.at) })
	urls := distinct.New()
	for _, c := range citations {
		urls.Add(c.url)
	}
	return urls.List()
}

func citesGitHubIssue(text string, pathAt int) bool {
	host := authorityBefore(text, pathAt)
	if host < 0 {
		return false
	}
	parsed, err := url.Parse("//" + text[host:])
	return err == nil && strings.EqualFold(parsed.Hostname(), "github.com") &&
		parsed.EscapedPath() == text[pathAt:]
}

func authorityBefore(body string, pathAt int) int {
	at := pathAt
	digits := at
	for digits > 0 && at-digits < maxHostName && isDigitByte(body[digits-1]) {
		digits--
	}
	if digits < at && digits > 0 && body[digits-1] == ':' {
		at = digits - 1
	}
	start := at
	for start > 0 && at-start < maxHostName && isHostByte(body[start-1]) {
		start--
	}
	if start == at || at-start >= maxHostName {
		return -1
	}
	return start
}

func isDigitByte(b byte) bool { return b >= '0' && b <= '9' }

func isHostByte(b byte) bool {
	return isDigitByte(b) || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b == '.' || b == '-'
}

// BodyInputs is what a pull request body gives its attribution, as ReadBody reads it: the issue
// keys it names (Keys), the GitHub issues it cites (CitedIssues) and its `Dispatch:` trailer lines
// (TrailerLines). The trailer lines stand in for the body wherever the attribution reads a
// trailer's text, its keys (TrailerKeys), the line that names a key (TrailerNaming) and the
// merge bot's claim, since every one of those reads the trailer lines alone.
type BodyInputs struct {
	Keys     []string `json:"keys"`
	Cites    []string `json:"cites"`
	Trailers []string `json:"trailers"`
}

// ReadBody reads the attribution inputs of body, the body of a pull request of repo.
func ReadBody(repo, body string) BodyInputs {
	return BodyInputs{Keys: Keys(body), Cites: CitedIssues(repo, NewBody(body, nil)), Trailers: TrailerLines(body)}
}

// Encode is b as an envelope carries it: a JSON object of the three lists, `keys`, `cites` and
// `trailers`, each present, empty or not.
func (b BodyInputs) Encode() string {
	encoded, _ := json.Marshal(b)
	return string(encoded)
}

// ParseBodyInputs is the BodyInputs text encodes (Encode), and false where text is not such an
// object with all three lists, so a caller reads no inputs from it rather than partial ones.
func ParseBodyInputs(text string) (BodyInputs, bool) {
	var b BodyInputs
	if json.Unmarshal([]byte(text), &b) != nil || b.Keys == nil || b.Cites == nil || b.Trailers == nil {
		return BodyInputs{}, false
	}
	return b, true
}
