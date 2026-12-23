package textreaders

import (
	"regexp"
	"slices"
	"strings"
)

// accessLine is the access line's message, in any form.
const accessLine = "dispatch: request"

// accessRoot is the start of a route= or path= value that only the server's access line holds:
// one under a root of the server's own routes (/api/, /ws/, /auth/, /debug/), one of its
// probes and its metrics (/healthz, /readyz, /livez, /metrics), or / alone, never a prefix of
// another path, since the daemon's and the listener's lines hold paths under /v1/; each slash may
// be escaped.
const accessRoot = `\\*/(?:(?:api|ws|auth|debug)\\*/|(?:healthz|readyz|livez|metrics)(?:[^-\w]|$)|(?:\\*['"` + "`" + `]|\s|\$(?:[^{(\w]|$)|$))`

var (
	// accessRoute matches the access line's route= and path= with a value that accessRoot starts,
	// and route= with the router's own route values, unmatched and refused: either alone reads the
	// request line by its text attributes. Neither counts after -, ., a word character, {, a comma,
	// [ or +, where the key is a flag, a JSON member, a metric's label or a query parameter.
	accessRoute = regexp.MustCompile(`(?:^|[^-.\w{,\[+])(?:(?:route|path)=` + accessRoot + `|route=(?:unmatched|refused)(?:[^-\w]|$))`)
	// accessAttribute matches the access line's method= with an HTTP method and status= with a
	// code: the daemon's own lines hold such keys too, so they read the request line only on a
	// line that names it (accessLine).
	accessAttribute = regexp.MustCompile(`(?:^|[^-.\w{,\[+])(?:method=(?:GET|POST|PUT|PATCH|DELETE|HEAD|OPTIONS)\b|status=\d)`)
	// shellDeclaration matches what comes before a key on a line that declares it in a shell
	// (readonly route=/api/...): a variable's value, which names no line.
	shellDeclaration = regexp.MustCompile(`^\s*(?:readonly|local|export|declare)\s+$`)
)

// rawReadOf matches slog's text form of the lines of messages: the msg= key, not a member of
// another name (after a pattern's boundary escape, \b, \B or \A, it is no member), any run of
// quotes, backslashes, question marks and dots (a pattern's stand-in for the quote), and one of
// the messages.
func rawReadOf(messages []Message) *regexp.Regexp {
	return regexp.MustCompile(`(?:^|[^.\w]|\\[bBA])msg=[\\"?.]*(?:` + alternation(messages) + `)`)
}

// readsRaw reports whether value, a string the code holds, reads the server's text form raw: on a
// line of value, a match of rawRead, of accessRoute that no shell's declaration comes before, or of
// accessAttribute on a line that names the access line, that no captured line holds where test,
// whether value is a test file's, holds that a captured line is a line the test feeds a reader.
// formatted is whether fmt writes value, whose stamp may then be a verb.
func readsRaw(rawRead *regexp.Regexp, value string, formatted, test bool) bool {
	stamp := capturedStamp
	if formatted {
		stamp = formattedStamp
	}
	for _, line := range strings.Split(value, "\n") {
		var spans [][2]int
		if test {
			spans = capturedSpans(line, stamp)
		}
		uncaptured := func(at int) bool {
			return !slices.ContainsFunc(spans, func(span [2]int) bool { return span[0] <= at && at < span[1] })
		}
		matched := func(pattern *regexp.Regexp) bool {
			return slices.ContainsFunc(pattern.FindAllStringIndex(line, -1), func(match []int) bool { return uncaptured(match[0]) })
		}
		if matched(rawRead) || strings.Contains(line, accessLine) && matched(accessAttribute) {
			return true
		}
		for _, match := range accessRoute.FindAllStringIndex(line, -1) {
			key := match[0] + strings.IndexAny(line[match[0]:match[1]], "rp")
			if uncaptured(key) && !shellDeclaration.MatchString(line[:key]) {
				return true
			}
		}
	}
	return false
}
