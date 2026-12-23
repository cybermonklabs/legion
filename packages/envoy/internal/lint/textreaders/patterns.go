package textreaders

import (
	"go/ast"
	"go/token"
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

// escape is a pattern's backslash escape: of a letter (\b, \s), a hex or octal code (\x20, \x{20},
// \u0020, \040), or any other character.
const escape = `\\(?:x\{[0-9A-Fa-f]+\}|x[0-9A-Fa-f]{2}|u[0-9A-Fa-f]{4}|[0-7]{1,3}|[A-Za-z]|[^0-9A-Za-z])`

// shellKeyword is a shell's declaring keyword with its flags, and the space after them.
const shellKeyword = `(?:readonly|local|export|declare)(?:\s+-\w+)*\s+`

var (
	// keyCandidate matches each key of the server's text form a read can name: the message's and
	// the access line's.
	keyCandidate = regexp.MustCompile(`(?:msg|route|path|method|status)=`)
	// keyAfter matches what comes before a key that starts one whatever character ends it: nothing
	// (a line's start); a pattern's escape; a quantifier (+, *, {n,m}, lazy or not) of an escape or
	// of a character no word holds (\s+, .*, a space's +); or ? of an escape, a dot, a class or a
	// group (\s?, .?).
	keyAfter = regexp.MustCompile(`^$|` + escape + `$|(?:` + escape + `|\W)(?:[+*]|\{\d+(?:,\d*)?\})\??$|(?:` + escape + `|[.\])])\?$`)
	// accessPath matches the start of a route= or path= value that accessRoot starts.
	accessPath = regexp.MustCompile(`^` + accessRoot)
	// routerRoute matches the start of a route= value the router itself writes, unmatched or
	// refused, and not a longer word.
	routerRoute = regexp.MustCompile(`^(?:unmatched|refused)(?:[^-\w]|$)`)
	// shellStatement matches what comes before a key at a shell statement's start, with what starts
	// it (;, && or ||, or nothing at the line's start) and its declaring keyword, if it has one, as
	// its two groups. A single | is a pattern's alternation as often as a pipe, and an assignment
	// after a pipe sets nothing a reader uses.
	shellStatement = regexp.MustCompile(`(^|;|&&|\|\|)\s*(` + shellKeyword + `)?$`)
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
// may then be a verb; beside is whether another constant on value's line names the access line's
// message (besideAccess), as value's own line can.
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
// raw read, where access is whether the access line's message stands beside it: msg= with one of
// the server's messages (message); beside the access line's message, route=, path=, method= or
// status= with whatever follows but a shell's expansion ($?, $code) or a format's verb (%d), an
// empty value too; and elsewhere route= or path= with a value only the access line holds. The
// daemon's own lines hold method= and status= too, so they read the request line only beside its
// message. A key of the access line that a shell statement assigns names no line.
func reads(before, name, after string, access bool, message *regexp.Regexp) bool {
	if name == "msg=" {
		return keyStarts(before, ".") && message.MatchString(after)
	}
	if !keyStarts(before, accessMembers) || assignedInShell(before) {
		return false
	}
	switch {
	case access:
		return !strings.HasPrefix(after, "$") && !strings.HasPrefix(after, "%")
	case name == "route=":
		return accessPath.MatchString(after) || routerRoute.MatchString(after)
	case name == "path=":
		return accessPath.MatchString(after)
	}
	return false
}

// keyStarts reports whether a key starts after before: where keyAfter matches it, or after any
// character but a word character or one of members, after which the key is a member of another
// name. A query's ?status= and a word's q=a+status= stay members.
func keyStarts(before, members string) bool {
	if keyAfter.MatchString(before) {
		return true
	}
	last := before[len(before)-1]
	return !isWordByte(last) && strings.IndexByte(members, last) < 0
}

// assignedInShell reports whether a shell statement assigns the key that before comes ahead of:
// at a declaring keyword at the line's start, or after ;, && or || and a keyword or none, outside
// any quoted string, since inside one the key is a pattern's.
func assignedInShell(before string) bool {
	statement := shellStatement.FindStringSubmatch(before)
	return statement != nil && (statement[1] != "" || statement[2] != "") && outsideQuotes(before)
}

// outsideQuotes reports whether before ends outside any quoted string, as a shell reads its
// quotes: outside them a backslash escapes the next character; inside '...' nothing escapes and
// only ' closes; inside "..." a backslash escapes the next character and only " closes.
func outsideQuotes(before string) bool {
	var open byte
	for at := 0; at < len(before); at++ {
		switch character := before[at]; {
		case open == '\'':
			if character == '\'' {
				open = 0
			}
		case character == '\\':
			at++
		case open == '"':
			if character == '"' {
				open = 0
			}
		case character == '\'' || character == '"':
			open = character
		}
	}
	return open == 0
}

// besideAccess reports whether a string constant of statement, the innermost statement or value
// declaration that holds node, names the access line's message on node's own line, outside node,
// as a reader of that line sees it beside node's value (strings.Contains(line, "dispatch: request")
// && strings.Contains(line, "status=500")). The constants of a statement statement holds (a
// block's, a function literal's) are no constants of it. memo keeps the extents of each
// statement's constants that name the message.
func besideAccess(file heldFile, memo map[ast.Node][][2]token.Pos, statement, node ast.Node) bool {
	if statement == nil {
		return false
	}
	extents, ok := memo[statement]
	if !ok {
		ast.Inspect(statement, func(child ast.Node) bool {
			if _, ok := child.(ast.Stmt); ok && child != statement {
				return false
			}
			expression, ok := child.(ast.Expr)
			if !ok {
				return true
			}
			value, ok := constantString(file.info, expression)
			if !ok {
				return true
			}
			if strings.Contains(value, accessLine) {
				extents = append(extents, [2]token.Pos{expression.Pos(), expression.End()})
			}
			return false
		})
		memo[statement] = extents
	}
	line := file.lines.Line(node.Pos())
	return slices.ContainsFunc(extents, func(extent [2]token.Pos) bool {
		return (extent[1] <= node.Pos() || node.End() <= extent[0]) && file.lines.Line(extent[0]) == line
	})
}

// isWordByte reports whether b is a word character of a regular expression's \w.
func isWordByte(b byte) bool {
	return b == '_' || '0' <= b && b <= '9' || 'a' <= b && b <= 'z' || 'A' <= b && b <= 'Z'
}
