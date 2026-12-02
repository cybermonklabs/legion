package pgmigrate

import (
	"fmt"
	"strings"
)

// directivePrefix opens a directive: a -- comment the runner reads to decide how it applies a
// file, as it reads nonTransactionalMarker. The statement rule holds every comment that begins
// with it as a directive, whatever follows the prefix, and the line it stands on as a directive
// line, so a directive a later runner comes to read is held from the first: a landed file neither
// gains one nor loses one.
const directivePrefix = "-- pgmigrate:"

// landedToken is one token of a migration's text as the statement rule compares it: its kind, its
// exact text and the line of the file it begins on.
type landedToken struct {
	kind sqlTokenKind
	text string
	line int
}

// landedTokens is the statements of sql as Postgres reads them (scanSQL): every token but space
// and comments, in order. A string literal, a quoted identifier and a dollar-quoted body are one
// token each, so a comment inside a function's body is part of that body's token, and its edit is
// an edit of the statement.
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

// directiveLines is each directive line of sql: the whole line that each -- comment Postgres reads
// (scanSQL) whose text begins with directivePrefix stands on, byte for byte from the byte after
// the line break before it to the next line break or the end of sql, with the line's number. A
// byte the runner reads is part of the directive, so no byte of the line is left out, a carriage
// return included: the scanner ends a -- comment at a carriage return as at a line break, so the
// comment's own text never holds one, while nonTransactionalHeader reads line 1 up to its line
// break less one carriage return, and a second carriage return, or a byte after one on that line,
// makes it read the file as unmarked. The prefix's words inside a literal are part of that
// literal's token, which landedTokens compares.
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

// directiveReading is what the runner reads of a migration's directives, each field as the runner
// reads it: nonTransactional, whether it applies the file outside a transaction, as
// nonTransactionalHeader reads line 1. A directive the runner comes to read is one more field,
// read in directiveReadings and named in String.
type directiveReading struct {
	nonTransactional bool
}

// directiveReadings is the runner's reading of the directives of sql.
func directiveReadings(sql string) directiveReading {
	return directiveReading{nonTransactional: nonTransactionalHeader(sql)}
}

// String is the reading as landedDifference's refusal names it.
func (r directiveReading) String() string {
	if r.nonTransactional {
		return "non-transactional"
	}
	return "transactional"
}

// lineCounter answers the line of each offset of sql it is given, 1 + the line breaks before it,
// for offsets given in increasing order: it counts each byte once, where counting from the start
// for each token would count a long file's bytes once a token.
func lineCounter(sql string) func(offset int) int {
	line, counted := 1, 0
	return func(offset int) int {
		line += strings.Count(sql[counted:offset], "\n")
		counted = offset
		return line
	}
}

// landedDifference is the first difference the statement rule finds between base, a migration the
// base commit holds, and head, this head's file of its version, written as a reason that names the
// head's file, and whether there is one. It is the first token whose kind or exact text differs,
// case included, or that one of the two lacks (landedTokens); where every token agrees, it is the
// first directive line that differs, byte for byte, by its text or by its line (directiveLines);
// where those agree too, it is a directive the runner reads otherwise in head than in base
// (directiveReadings). A byte the runner reads is part of the directive, so the lines are compared
// whole, and first; the runner's own reading then refuses what that comparison passes and the
// runner still reads otherwise. The space between tokens and every comment off a directive line,
// a replaces line among them, are prose, which the rule leaves to the chain of replaces lines.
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
	if baseReading, headReading := directiveReadings(base.SQL), directiveReadings(head.SQL); baseReading != headReading {
		return fmt.Sprintf("%s changes how the runner reads a directive of a landed migration: the runner reads the base's file as %s and this file as %s", head.Name, baseReading, headReading), true
	}
	return "", false
}

// firstDifference is the index of the first token of base and head that differs from the other's
// under same, or that one of the two lacks; -1 where both hold the same number of tokens and each
// agrees with the other's.
func firstDifference(base, head []landedToken, same func(a, b landedToken) bool) int {
	for i := range max(len(base), len(head)) {
		if i >= len(base) || i >= len(head) || !same(base[i], head[i]) {
			return i
		}
	}
	return -1
}

// differenceAt writes the difference of base and head at index i (firstDifference) as the head's
// file reads it, each token with its line: the head's token and the base's, or the one token of
// the side that has one there. noun names what a token is.
func differenceAt(base, head []landedToken, i int, noun string) string {
	switch {
	case i >= len(head):
		return fmt.Sprintf("it lacks the %s %q of the base's line %d", noun, base[i].text, base[i].line)
	case i >= len(base):
		return fmt.Sprintf("its line %d has the %s %q, after the base's last %s", head[i].line, noun, head[i].text, noun)
	}
	return fmt.Sprintf("its line %d has the %s %q where the base's line %d has %q", head[i].line, noun, head[i].text, base[i].line, base[i].text)
}
