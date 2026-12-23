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
// a flag, a JSON member, a metric's label or a query's parameter (--method=, jsonPayload.route=,
// {method=, ,route=, ?status=, &status=, q=a+status=); a word character is one too.
const accessMembers = "-.{,[+?&"

// shellKeyword is a shell's declaring keyword with its flags, and the space after them.
const shellKeyword = `(?:readonly|local|export|declare)(?:\s+-\w+)*\s+`

var (
	// keyCandidate matches each key of the server's text form a read can name: the message's and
	// the access line's.
	keyCandidate = regexp.MustCompile(`(?:msg|route|path|method|status)=`)
	// escapeBefore matches a pattern's backslash escape that ends what comes before it: a letter
	// (\b, \s), a hex or octal code (\x20, \x{20}, \u0020, \040), or any other character escaped.
	escapeBefore = regexp.MustCompile(`\\(?:x\{[0-9A-Fa-f]+\}|x[0-9A-Fa-f]{2}|u[0-9A-Fa-f]{4}|[0-7]{1,3}|[A-Za-z]|[^0-9A-Za-z])$`)
	// quantifierBefore matches a pattern's quantifier but ? that ends what comes before a key: +, *,
	// {n}, {n,} or {n,m}, lazy or not.
	quantifierBefore = regexp.MustCompile(`(?:[+*]|\{\d+(?:,\d*)?\})\??$`)
	// accessPath matches the start of a route= or path= value that accessRoot starts.
	accessPath = regexp.MustCompile(`^` + accessRoot)
	// routerRoute matches the start of a route= value the router itself writes, unmatched or
	// refused, and not a longer word.
	routerRoute = regexp.MustCompile(`^(?:unmatched|refused)(?:[^-\w]|$)`)
	// patternValue matches the start of a route= or path= value that is itself a pattern: a group,
	// a class or an escape other than an escaped slash, after a / or not.
	patternValue = regexp.MustCompile(`^/?(?:[(\[]|\\+[^/\\])`)
	// shellStatement matches what comes before a key that a shell statement assigns: a declaring
	// keyword at the line's start (readonly route=/api/...), or ; or && and a keyword or none, or |
	// or || and a space and a keyword or none (...; status=("${PIPESTATUS[@]}")). A pattern's
	// alternation ((method=GET|status=500)) has no space after its |.
	shellStatement = regexp.MustCompile(`(?:^\s*` + shellKeyword + `|(?:;|&&)\s*(?:` + shellKeyword + `)?|\|\|?\s+(?:` + shellKeyword + `)?)$`)
)

// messageAfterKey matches the start of what follows msg= in a raw read of one of messages: any run
// of quotes, backslashes, question marks, dots, a group's opening ((, (?:) and an alternation's
// members (outbox|), and one of the messages.
func messageAfterKey(messages []Message) *regexp.Regexp {
	return regexp.MustCompile(`^(?:[\\"?.]|\(\?:|\(|[^|)"]*\|)*(?:` + alternation(messages) + `)`)
}

// rawReads are the offsets in value, a string the code holds, of the key of each raw read of the
// server's text form it holds, in order: each key on a line of value that reads judges a read,
// whose key no captured line holds where test, whether value is a test file's, holds that a
// captured line is a line the test feeds a reader. A key is judged by the text around it alone, so
// a read takes nothing from the read beside it. formatted is whether fmt writes value, whose stamp
// may then be a verb; beside is whether another constant of value's statement names the access
// line's message, as value's own line can.
func rawReads(message *regexp.Regexp, value string, formatted, test, beside bool) []int {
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
		access := beside || strings.Contains(line, accessLine)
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

// reads reports whether name, a key with before ahead of it and after behind it on a line, is a
// raw read, where access is whether the line, or its statement, names the access line's message:
// msg= with one of the server's messages (message); route= or path= with a value only the access
// line holds, or beside the access line's message one that is itself a pattern; and method= or
// status= beside the access line's message, whatever follows but a shell's expansion ($?, $code)
// or a format's verb (%d). The daemon's own lines hold method= and status= too, so they read the
// request line only beside its message. A key of the access line that a shell statement assigns
// names no line.
func reads(before, name, after string, access bool, message *regexp.Regexp) bool {
	if name == "msg=" {
		return keyStarts(before, ".") && message.MatchString(after)
	}
	if !keyStarts(before, accessMembers) || assignedInShell(before) {
		return false
	}
	switch name {
	case "route=":
		return accessPath.MatchString(after) || routerRoute.MatchString(after) || access && patternValue.MatchString(after)
	case "path=":
		return accessPath.MatchString(after) || access && patternValue.MatchString(after)
	case "method=", "status=":
		return access && !strings.HasPrefix(after, "$") && !strings.HasPrefix(after, "%")
	}
	return false
}

// keyStarts reports whether a key starts after before: at a line's start; after a pattern's
// backslash escape; after a quantifier (+, *, {n,m}) of an escape or of a character no word holds
// (.+, \s+, a space's +); after ? of an escape, a dot, a class or a group (\s?, .?); or after any
// character but a word character or one of members, after which the key is a member of another
// name. A query's ?status= and a word's q=a+status= stay members.
func keyStarts(before, members string) bool {
	if before == "" || escapeBefore.MatchString(before) {
		return true
	}
	if quantifier := quantifierBefore.FindString(before); quantifier != "" {
		atom := before[:len(before)-len(quantifier)]
		if atom != "" && (escapeBefore.MatchString(atom) || !isWordByte(atom[len(atom)-1])) {
			return true
		}
	}
	if atom, optional := strings.CutSuffix(before, "?"); optional && atom != "" &&
		(escapeBefore.MatchString(atom) || strings.IndexByte(".])", atom[len(atom)-1]) >= 0) {
		return true
	}
	last := before[len(before)-1]
	return !isWordByte(last) && strings.IndexByte(members, last) < 0
}

// assignedInShell reports whether a shell statement assigns the key that before comes ahead of:
// after what shellStatement matches, outside any quoted string of its line, since inside one the
// key is a pattern's.
func assignedInShell(before string) bool {
	return shellStatement.MatchString(before) && !quoted(before)
}

// quoted reports whether before ends inside a quoted string: whether it holds an odd number of
// unescaped single quotes or of unescaped double quotes, each with an even number of backslashes
// before it.
func quoted(before string) bool {
	singles, doubles := 0, 0
	for at := range len(before) {
		quote := before[at]
		if quote != '\'' && quote != '"' || backslashesBefore(before, at)%2 != 0 {
			continue
		}
		if quote == '\'' {
			singles++
		} else {
			doubles++
		}
	}
	return singles%2 != 0 || doubles%2 != 0
}

// isWordByte reports whether b is a word character of a regular expression's \w.
func isWordByte(b byte) bool {
	return b == '_' || '0' <= b && b <= '9' || 'a' <= b && b <= 'z' || 'A' <= b && b <= 'Z'
}
