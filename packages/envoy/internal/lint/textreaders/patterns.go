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

// accessMembers are the characters after which an access line's key is no key of the text line but
// a flag, a JSON member, a metric's label or a query parameter (--method=, jsonPayload.route=,
// {method=, ,route=); a word character is one too.
const accessMembers = "-.{,[+"

var (
	// keyCandidate matches each key of the server's text form a read can name: the message's and
	// the access line's.
	keyCandidate = regexp.MustCompile(`(?:msg|route|path|method|status)=`)
	// escapeBefore matches a pattern's backslash escape that ends what comes before a key, after
	// which the key starts whatever character the escape ends in: a letter (\b, \s), a hex or octal
	// code (\x20, \x{20}, \u0020, \040), or any other character escaped.
	escapeBefore = regexp.MustCompile(`\\(?:x\{[0-9A-Fa-f]+\}|x[0-9A-Fa-f]{2}|u[0-9A-Fa-f]{4}|[0-7]{1,3}|[A-Za-z]|[^0-9A-Za-z])$`)
	// quantifierBefore matches a pattern's quantifier of a dot, a class or a group that ends what
	// comes before a key (.+, [^ ]*, (a|b){2,}?).
	quantifierBefore = regexp.MustCompile(`[.\])](?:[+*?]|\{\d+(?:,\d*)?\})\??$`)
	// accessPath matches the start of a route= or path= value that accessRoot starts.
	accessPath = regexp.MustCompile(`^` + accessRoot)
	// routerRoute matches the start of a route= value the router itself writes, unmatched or
	// refused, and not a longer word.
	routerRoute = regexp.MustCompile(`^(?:unmatched|refused)(?:[^-\w]|$)`)
	// shellDeclaration matches what comes before a key on a line that declares it in a shell
	// (readonly route=/api/...): a variable's value, which names no line.
	shellDeclaration = regexp.MustCompile(`^\s*(?:readonly|local|export|declare)\s+$`)
	// shellAssignment matches what comes before a key that a shell statement assigns (status=$?,
	// ...; status=("${PIPESTATUS[@]}")): at a line's start or after ; or &&, or after | or || and a
	// space, which a pattern's alternation ((method=GET|status=500)) has none of, with a declaring
	// keyword and its flags or none.
	shellAssignment = regexp.MustCompile(`(?:^\s*|;\s*|&&\s*|\|\|?\s+)(?:(?:readonly|local|export|declare)(?:\s+-[A-Za-z]+)*\s+)?$`)
)

// messageAfterKey matches the start of what follows msg= in a raw read of one of messages: any run
// of quotes, backslashes, question marks and dots (a pattern's stand-in for the quote), and one of
// the messages.
func messageAfterKey(messages []Message) *regexp.Regexp {
	return regexp.MustCompile(`^[\\"?.]*(?:` + alternation(messages) + `)`)
}

// rawReads are the offsets in value, a string the code holds, of the key of each raw read of the
// server's text form it holds, in order: each key on a line of value that keyStarts admits after
// what comes before it, and that reads, whose key no captured line holds where test, whether value
// is a test file's, holds that a captured line is a line the test feeds a reader. A key is judged
// by the text around it alone, so a read takes nothing from the read beside it. formatted is
// whether fmt writes value, whose stamp may then be a verb.
func rawReads(message *regexp.Regexp, value string, formatted, test bool) []int {
	stamp := capturedStamp
	if formatted {
		stamp = formattedStamp
	}
	var keys []int
	offset := 0
	for _, line := range strings.Split(value, "\n") {
		var spans [][2]int
		if test {
			spans = capturedSpans(line, stamp)
		}
		access := strings.Contains(line, accessLine)
		for _, candidate := range keyCandidate.FindAllStringIndex(line, -1) {
			key, after := candidate[0], candidate[1]
			if slices.ContainsFunc(spans, func(span [2]int) bool { return span[0] <= key && key < span[1] }) {
				continue
			}
			if reads(line[:key], line[key:after], line[after:], access, message) {
				keys = append(keys, offset+key)
			}
		}
		offset += len(line) + 1
	}
	return keys
}

// reads reports whether name, a key with before ahead of it and after behind it on a line that
// names the access line's message where access holds, is a raw read: msg= with one of the
// server's messages (message); route= or path= with a value only the access line holds, which no
// shell declares; method= or status= on a line that names the access line's message, whatever
// follows but a shell's expansion ($?, $code) or a format's verb (%d), which no shell statement
// assigns. The daemon's own lines hold method= and status= too, so they read the request line only
// beside its message.
func reads(before, name, after string, access bool, message *regexp.Regexp) bool {
	switch name {
	case "msg=":
		return keyStarts(before, ".") && message.MatchString(after)
	case "route=":
		return keyStarts(before, accessMembers) && (accessPath.MatchString(after) || routerRoute.MatchString(after)) &&
			!shellDeclaration.MatchString(before)
	case "path=":
		return keyStarts(before, accessMembers) && accessPath.MatchString(after) && !shellDeclaration.MatchString(before)
	default:
		return access && keyStarts(before, accessMembers) && !strings.HasPrefix(after, "$") && !strings.HasPrefix(after, "%") &&
			!shellAssignment.MatchString(before)
	}
}

// keyStarts reports whether a key starts after before: at a line's start, after a pattern's
// backslash escape or a quantifier, or after any character but a word character or one of members,
// after which the key is a member of another name.
func keyStarts(before, members string) bool {
	if before == "" || escapeBefore.MatchString(before) || quantifierBefore.MatchString(before) {
		return true
	}
	last := before[len(before)-1]
	return !isWordByte(last) && strings.IndexByte(members, last) < 0
}

// isWordByte reports whether b is a word character of a regular expression's \w.
func isWordByte(b byte) bool {
	return b == '_' || '0' <= b && b <= '9' || 'a' <= b && b <= 'z' || 'A' <= b && b <= 'Z'
}
