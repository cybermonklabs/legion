package xidwindowtest

import (
	"regexp"
	"strings"
)

// xidIdentifier is an unquoted identifier at the start of a string.
var xidIdentifier = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_$]*`)

// xidWritingCTEBody is the body of a data-modifying CTE: an insert, update or delete, whose
// RETURNING gives only the rows it wrote.
var xidWritingCTEBody = regexp.MustCompile(`(?is)^\s*(insert\s+into|update|delete\s+from)\s`)

// xidSelectOfColumns is a select of plain columns from one relation, which it names: each row of
// its result is one row of that relation, since no aggregate, function, join or second relation
// can add one.
var xidSelectOfColumns = regexp.MustCompile(`(?is)^\s*select\s+(?:\*|[a-z_][\w.]*(?:\s*,\s*[a-z_][\w.]*)*)\s+from\s+([a-z_][\w$]*)\s*;?\s*$`)

// xidDollarQuote is the delimiter of a dollar-quoted string, $$ or $tag$, as Postgres reads a tag;
// a parameter, $n, is none. It is found anywhere in a statement, in a string or a name too, which
// only leaves more statements to the poller.
var xidDollarQuote = regexp.MustCompile(`\$(?:[A-Za-z_\x{80}-\x{10FFFF}][A-Za-z0-9_\x{80}-\x{10FFFF}]*)?\$`)

// xidRowsOfAWritingCTE reports whether sql is a WITH whose main query selects plain columns from
// one of its own data-modifying CTEs alone (xidSelectOfColumns, xidWritingCTEBody). Such a
// statement's command tag is SELECT, and its row count is the number of rows that CTE wrote and
// returned, so a row in its result is a row written. A statement this cannot read - a quoted name,
// a comment between its clauses, a dollar quote or a nested comment (xidDollarQuote,
// xidNestedComment), a join, an aggregate - is left to the poller.
func xidRowsOfAWritingCTE(sql string) bool {
	rest, ok := xidCutWord(sql, "with")
	if !ok || xidDollarQuote.MatchString(sql) || xidNestedComment(sql) {
		return false
	}
	rest, _ = xidCutWord(rest, "recursive")
	writing := map[string]bool{}
	for {
		rest = strings.TrimSpace(rest)
		name := xidIdentifier.FindString(rest)
		if name == "" {
			return false
		}
		rest = strings.TrimSpace(rest[len(name):])
		if strings.HasPrefix(rest, "(") {
			if _, rest, ok = xidCutParens(rest); !ok {
				return false
			}
		}
		if rest, ok = xidCutWord(rest, "as"); !ok {
			return false
		}
		rest, _ = xidCutWord(rest, "not")
		rest, _ = xidCutWord(rest, "materialized")
		body, after, ok := xidCutParens(rest)
		if !ok {
			return false
		}
		if xidWritingCTEBody.MatchString(body) {
			writing[strings.ToLower(name)] = true
		}
		if rest, ok = strings.CutPrefix(strings.TrimSpace(after), ","); !ok {
			break
		}
	}
	selected := xidSelectOfColumns.FindStringSubmatch(rest)
	return selected != nil && writing[strings.ToLower(selected[1])]
}

// xidNestedComment reports whether a block comment in sql holds a /* before the */ that ends it.
// Postgres nests block comments, so that */ closes only the inner one, and xidCutParens would end
// the comment there. The scan does not skip strings or line comments: a /* in one of them only
// leaves more statements to the poller.
func xidNestedComment(sql string) bool {
	for {
		start := strings.Index(sql, "/*")
		if start < 0 {
			return false
		}
		sql = sql[start+2:]
		end := strings.Index(sql, "*/")
		if end < 0 {
			return false
		}
		// The * of the */ counts too: Postgres reads /*/ inside a comment as a nested /*.
		if strings.Contains(sql[:end+1], "/*") {
			return true
		}
		sql = sql[end+2:]
	}
}

// xidCutWord cuts word, in any case, from the start of s after its leading space, where it is a
// whole identifier there.
func xidCutWord(s, word string) (string, bool) {
	s = strings.TrimSpace(s)
	if found := xidIdentifier.FindString(s); strings.EqualFold(found, word) {
		return s[len(found):], true
	}
	return s, false
}

// xidCutParens cuts the parenthesized part that s starts with, after its leading space, and
// returns what is inside it and what follows it. A parenthesis inside a string, a quoted name or a
// comment does not count. It cannot read a dollar quote or a nested comment, which
// xidRowsOfAWritingCTE declines first.
func xidCutParens(s string) (string, string, bool) {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "(") {
		return "", s, false
	}
	depth := 0
	for i := 0; i < len(s); i++ {
		var end int
		switch {
		case s[i] == '\'' || s[i] == '"':
			end = strings.IndexByte(s[i+1:], s[i])
			i += end + 1
		case strings.HasPrefix(s[i:], "--"):
			end = strings.IndexByte(s[i:], '\n')
			i += end
		case strings.HasPrefix(s[i:], "/*"):
			end = strings.Index(s[i+2:], "*/")
			i += end + 3
		case s[i] == '(':
			depth++
		case s[i] == ')':
			if depth--; depth == 0 {
				return s[1:i], s[i+1:], true
			}
		}
		if end < 0 {
			return "", s, false
		}
	}
	return "", s, false
}
