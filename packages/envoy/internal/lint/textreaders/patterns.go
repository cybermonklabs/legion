package textreaders

import (
	"go/ast"
	"go/token"
	"regexp"
	"slices"
	"strings"
)

const accessLine = "dispatch: request"

const accessRoot = `\\*/(?:(?:api|ws|auth|debug)\\*/|(?:healthz|readyz|livez|metrics)(?:[^-\w]|$)|(?:\\*['"` + "`" + `]|\s|\$(?:[^{(\w]|$)|$))`

const accessMembers = "-.{,[+?&"

const escape = `\\(?:x\{[0-9A-Fa-f]+\}|x[0-9A-Fa-f]{2}|u[0-9A-Fa-f]{4}|[0-7]{1,3}|[A-Za-z]|[^0-9A-Za-z])`

const shellKeyword = `(?:readonly|local|export|declare)(?:\s+-\w+)*\s+`

var (
	keyCandidate   = regexp.MustCompile(`(?:msg|route|path|method|status)=`)
	keyAfter       = regexp.MustCompile(`^$|` + escape + `$|(?:` + escape + `|\W)(?:[+*]|\{\d+(?:,\d*)?\})\??$|(?:` + escape + `|[.\])])\?$`)
	accessPath     = regexp.MustCompile(`^` + accessRoot)
	routerRoute    = regexp.MustCompile(`^(?:unmatched|refused)(?:[^-\w]|$)`)
	shellStatement = regexp.MustCompile(`(^|;|&&|\|\|)\s*(` + shellKeyword + `)?$`)
)

func messageAfterKey(messages []Message) *regexp.Regexp {
	return regexp.MustCompile(`^(?:[\\"?.]|\(\?:|\(|[^|)"]*\|)*(?:` + alternation(messages) + `)`)
}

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

func keyStarts(before, members string) bool {
	if keyAfter.MatchString(before) {
		return true
	}
	last := before[len(before)-1]
	return !isWordByte(last) && strings.IndexByte(members, last) < 0
}

func assignedInShell(before string) bool {
	statement := shellStatement.FindStringSubmatch(before)
	return statement != nil && (statement[1] != "" || statement[2] != "") && outsideQuotes(before)
}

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

func isWordByte(b byte) bool {
	return b == '_' || '0' <= b && b <= '9' || 'a' <= b && b <= 'z' || 'A' <= b && b <= 'Z'
}
