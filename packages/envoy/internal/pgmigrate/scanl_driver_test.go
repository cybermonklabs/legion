package pgmigrate

//ci:reads packages/envoy/internal/dispatch/store/migrations/* TestFastDriverMatchesReferenceOnEveryMigrationAndBindStatement
//ci:reads packages/envoy/internal/cipher/store/migrations/* TestFastDriverMatchesReferenceOnEveryMigrationAndBindStatement
//ci:reads packages/envoy/internal/dispatch/asof/testdata/bind-statements.txt TestFastDriverMatchesReferenceOnEveryMigrationAndBindStatement

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func lexSQLReference(text string, standardConformingStrings bool, emit func(sqlToken)) int {
	l := &lexer{text: text, standardConformingStrings: standardConformingStrings, emit: emit, failAt: -1}
	for l.pos < len(text) {
		if l.state == lexXQS {
			if n := matchQuotecontinue(l, l.pos); n > 0 {
				actQuotecontinue(l, l.pos, n)
			} else {
				actQuoteStopFail(l, l.pos, 0)
			}
			continue
		}
		best, length := -1, 0
		for r := range lexRules[l.state] {
			if n := lexRules[l.state][r].match(l, l.pos); n > length {
				best, length = r, n
			}
		}
		if best < 0 {
			l.fail()
			l.pos++
			continue
		}
		lexRules[l.state][best].act(l, l.pos, length)
	}
	l.atEOF()
	return l.failAt
}

type driverText struct {
	name, text string
}

const (
	driverMigrations       = "../dispatch/store/migrations"
	driverCipherMigrations = "../cipher/store/migrations"
	driverBindStatements   = "../dispatch/asof/testdata/bind-statements.txt"
	driverAlphabetDepth    = 3
)

// The driver asks the rules of a state only where the byte at the scan position begins their
// pattern (lexCandidates), and of those only the ones that can still win (lexCandidate.mayWin),
// and reads every text as lexSQLReference, which asks all of them everywhere, reads it. The
// texts are every *.up.sql and *.down.sql file of Dispatch's store migrations and of the secrets
// broker's (internal/cipher/store/migrations),
// every statement of asof's bind-statements.txt, which asof.Bind's tests and BenchmarkBind bind,
// and every text of up to driverAlphabetDepth pieces of alphabet. Each is read with
// standard_conforming_strings on and off, and the two drivers give the same tokens - kind, span
// and a quoted identifier's name - and the same byte scan.l refused the text on. A failure names
// the text and the first token that differs.
//
// Three more things hold over the same readings. At every step of the driver, each rule of the
// state that matches there matches as its pattern's first bytes say (lexMatcher.begins,
// oneByte and follows), which is what lexCandidates and the driver's choice of whom to ask are
// built from: a byte left out of a pattern's first bytes would leave that rule out of the
// candidates of that byte, where it can match, and a byte left out of its second bytes would
// leave it unasked where it can win. Each quoted identifier's name is its bytes between the
// quotes with each doubled quote read as one, which holds lexer.lit, whose literal is a run of
// the text until a byte that is not the run's next one makes it a copy. And a TokenReader reads
// each text, with standard_conforming_strings on, as lexSQL does, but for the space and the
// comments it skips (readerDisagreement).
//
// Controls: drop {xestart} from INITIAL's candidates for e and E in lexCandidates, and
// readings disagree, the first 20 named at the token an E'...' literal begins, the first of them
// a migration's E'\n' read as the word E; take the digits out of {identifier}'s second bytes
// (lexMatcher.follows), and the readings name {identifier} matching u0000 with a second byte its
// pattern does not go on with.
func TestFastDriverMatchesReferenceOnEveryMigrationAndBindStatement(t *testing.T) {
	t.Parallel()
	texts, migrations, statements, alphabetTexts := driverTexts(t)
	t.Logf("%d migrations, %d bind statements and %d texts of the alphabet, each read at both settings", migrations, statements, alphabetTexts)
	failures := 0
	for _, text := range texts {
		for _, standardConformingStrings := range []bool{true, false} {
			if problem := driverDisagreement(text.text, standardConformingStrings); problem != "" {
				failures++
				if failures <= 20 {
					t.Errorf("%s, standard_conforming_strings %v: %s", text.name, standardConformingStrings, problem)
				}
			}
		}
	}
	if failures > 20 {
		t.Errorf("%d readings in all disagree; the first 20 are above", failures)
	}
}

func migrationTexts(t *testing.T, dir, prefix string) []driverText {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var texts []driverText
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".up.sql") && !strings.HasSuffix(name, ".down.sql") {
			continue
		}
		text, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		texts = append(texts, driverText{name: prefix + name, text: string(text)})
	}
	return texts
}

func driverTexts(t *testing.T) (texts []driverText, migrations, statements, alphabetTexts int) {
	t.Helper()
	dispatchTexts := migrationTexts(t, driverMigrations, "")
	if len(dispatchTexts) <= 600 {
		t.Fatalf("%s holds %d migrations, and the test reads more than 600: its path is no longer the store's migrations", driverMigrations, len(dispatchTexts))
	}
	cipherTexts := migrationTexts(t, driverCipherMigrations, "cipher/")
	if len(cipherTexts) == 0 {
		t.Fatalf("%s holds no migration: its path is no longer the secrets broker's migrations", driverCipherMigrations)
	}
	texts = append(dispatchTexts, cipherTexts...)
	migrations = len(texts)
	corpus, err := os.ReadFile(driverBindStatements)
	if err != nil {
		t.Fatal(err)
	}
	for index, line := range strings.Split(string(corpus), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		statement, err := strconv.Unquote(line)
		if err != nil {
			t.Fatalf("%s:%d is not a Go string literal (%v): %s", driverBindStatements, index+1, err, line)
		}
		texts = append(texts, driverText{name: fmt.Sprintf("%s:%d", driverBindStatements, index+1), text: statement})
		statements++
	}
	if statements == 0 {
		t.Fatalf("%s holds no statement", driverBindStatements)
	}
	pieces := make([]string, 0, driverAlphabetDepth)
	var build func()
	build = func() {
		if len(pieces) > 0 {
			text := strings.Join(pieces, "")
			texts = append(texts, driverText{name: fmt.Sprintf("the alphabet's text %q", text), text: text})
			alphabetTexts++
		}
		if len(pieces) == driverAlphabetDepth {
			return
		}
		for _, piece := range alphabet {
			pieces = append(pieces, piece)
			build()
			pieces = pieces[:len(pieces)-1]
		}
	}
	build()
	return texts, migrations, statements, alphabetTexts
}

func driverDisagreement(text string, standardConformingStrings bool) string {
	var fast, reference []sqlToken
	fastFailure := lexSQL(text, standardConformingStrings, func(token sqlToken) { fast = append(fast, token) })
	referenceFailure := lexSQLReference(text, standardConformingStrings, func(token sqlToken) { reference = append(reference, token) })
	for i := range max(len(fast), len(reference)) {
		if i >= len(fast) || i >= len(reference) || fast[i] != reference[i] {
			return fmt.Sprintf("token %d is %s, and the reference driver reads %s", i, tokenAt(text, fast, i), tokenAt(text, reference, i))
		}
	}
	if fastFailure != referenceFailure {
		return fmt.Sprintf("scan.l refused the text at byte %d, and at byte %d by the reference driver", fastFailure, referenceFailure)
	}
	if miss := firstByteMiss(text, standardConformingStrings); miss != "" {
		return miss
	}
	for _, token := range fast {
		if token.kind != sqlQuotedIdentifier {
			continue
		}
		if want := quotedName(text, token.start); token.identifier != want {
			return fmt.Sprintf("the quoted identifier %q at byte %d is named %q, and its bytes name %q", text[token.start:token.end], token.start, token.identifier, want)
		}
	}
	if standardConformingStrings {
		return readerDisagreement(text, fast, fastFailure)
	}
	return ""
}

func readerDisagreement(text string, tokens []sqlToken, failure int) string {
	r := Tokens(text)
	read := 0
	for _, want := range tokens {
		if want.kind == sqlSpace || want.kind == sqlComment {
			continue
		}
		got := r.Next()
		if got.Kind != readerKind(text, want) || got.Start != want.start || got.End != want.end ||
			got.Identifier != want.identifier || got.DollarString != (want.kind == sqlDollarString) {
			return fmt.Sprintf("the reader's token %d is %+v, %q, and lexSQL reads %+v, %q", read, got, text[got.Start:got.End], want, text[want.start:want.end])
		}
		read++
	}
	if got := r.Next(); got.Kind != TokenEnd {
		return fmt.Sprintf("the reader's token %d is %+v, %q, and lexSQL reads no more", read, got, text[got.Start:got.End])
	}
	if r.FailAt() != failure {
		return fmt.Sprintf("the reader says scan.l refused the text at byte %d, and lexSQL at byte %d", r.FailAt(), failure)
	}
	return ""
}

func readerKind(text string, token sqlToken) TokenKind {
	switch token.kind {
	case sqlWord:
		return TokenWord
	case sqlQuotedIdentifier:
		return TokenQuoted
	case sqlString, sqlDollarString:
		return TokenString
	case sqlUnicodeEscape:
		if strings.HasPrefix(text[token.start+1:], `&"`) {
			return TokenQuoted
		}
		return TokenString
	}
	switch text[token.start:token.end] {
	case "(":
		return TokenOpen
	case ")":
		return TokenClose
	case ",":
		return TokenComma
	case ";":
		return TokenSemicolon
	}
	return TokenOther
}

func quotedName(text string, start int) string {
	var name strings.Builder
	for i := start + 1; i < len(text); i++ {
		if text[i] == '"' {
			if i+1 >= len(text) || text[i+1] != '"' {
				break
			}
			i++
		}
		name.WriteByte(text[i])
	}
	return name.String()
}

func tokenAt(text string, tokens []sqlToken, i int) string {
	if i >= len(tokens) {
		return "past the last token"
	}
	token := tokens[i]
	return fmt.Sprintf("%+v, %q", token, text[token.start:token.end])
}

func firstByteMiss(text string, standardConformingStrings bool) string {
	l := lexer{text: text, standardConformingStrings: standardConformingStrings, emit: func(sqlToken) {}, failAt: -1}
	for l.pos < len(text) {
		probe := l
		for _, rule := range lexRules[l.state] {
			probe.op = l.op
			n := rule.match(&probe, l.pos)
			switch {
			case n <= 0:
			case !rule.matcher.begins(text[l.pos]):
				return fmt.Sprintf("%s matches at byte %d, %q, which its pattern does not begin with", rule.name, l.pos, text[l.pos])
			case n == 1 && !rule.matcher.oneByte():
				return fmt.Sprintf("%s matches the one byte %q at byte %d, and its pattern matches no byte alone", rule.name, text[l.pos], l.pos)
			case n > 1 && !rule.matcher.follows(text[l.pos+1]):
				return fmt.Sprintf("%s matches %q at byte %d, and its pattern goes on with no %q", rule.name, text[l.pos:l.pos+n], l.pos, text[l.pos+1])
			}
		}
		l.step()
	}
	return ""
}

func (r lexRule) match(l *lexer, i int) int { return r.matcher.match(l, i) }

func (r lexRule) act(l *lexer, i, n int) { r.action.act(l, i, n) }
