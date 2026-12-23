package pgmigrate

import (
	"fmt"
	"strings"
)

const directivePrefix = "-- pgmigrate:"

type landedToken struct {
	kind sqlTokenKind
	text string
	line int
}

func landedTokens(sql string) []landedToken {
	var tokens []landedToken
	lineOf := lineCounter(sql)
	_ = scanSQL(sql, func(token sqlToken) error {
		if token.kind != sqlSpace && token.kind != sqlComment {
			tokens = append(tokens, landedToken{kind: token.kind, text: sql[token.start:token.end], line: lineOf(token.start)})
		}
		return nil
	})
	return tokens
}

func directiveLines(sql string) []landedToken {
	var directives []landedToken
	lineOf := lineCounter(sql)
	_ = scanSQL(sql, func(token sqlToken) error {
		if token.kind != sqlComment || !strings.HasPrefix(sql[token.start:token.end], directivePrefix) {
			return nil
		}
		start, end := strings.LastIndexByte(sql[:token.start], '\n')+1, len(sql)
		if n := strings.IndexByte(sql[token.end:], '\n'); n >= 0 {
			end = token.end + n
		}
		directives = append(directives, landedToken{kind: token.kind, text: sql[start:end], line: lineOf(token.start)})
		return nil
	})
	return directives
}

func lineCounter(sql string) func(offset int) int {
	line, counted := 1, 0
	return func(offset int) int {
		line += strings.Count(sql[counted:offset], "\n")
		counted = offset
		return line
	}
}

func landedDifference(base, head Migration) (string, bool) {
	baseTokens, headTokens := landedTokens(base.SQL), landedTokens(head.SQL)
	if i := firstDifference(baseTokens, headTokens, func(a, b landedToken) bool {
		return a.kind == b.kind && a.text == b.text
	}); i >= 0 {
		return head.Name + " changes a statement of a landed migration: " + differenceAt(baseTokens, headTokens, i, "token"), true
	}
	baseLines, headLines := directiveLines(base.SQL), directiveLines(head.SQL)
	if i := firstDifference(baseLines, headLines, func(a, b landedToken) bool {
		return a.text == b.text && a.line == b.line
	}); i >= 0 {
		return head.Name + " changes a directive line of a landed migration: " + differenceAt(baseLines, headLines, i, "directive line"), true
	}
	return "", false
}

func firstDifference(base, head []landedToken, same func(a, b landedToken) bool) int {
	for i := range max(len(base), len(head)) {
		if i >= len(base) || i >= len(head) || !same(base[i], head[i]) {
			return i
		}
	}
	return -1
}

func differenceAt(base, head []landedToken, i int, noun string) string {
	switch {
	case i >= len(head):
		return fmt.Sprintf("it lacks the %s %q of the base's line %d", noun, base[i].text, base[i].line)
	case i >= len(base):
		return fmt.Sprintf("its line %d has the %s %q, after the base's last %s", head[i].line, noun, head[i].text, noun)
	}
	return fmt.Sprintf("its line %d has the %s %q where the base's line %d has %q", head[i].line, noun, head[i].text, base[i].line, base[i].text)
}
