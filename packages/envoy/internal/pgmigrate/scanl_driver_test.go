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

// lexSQLReference is lexSQL as it read a text before lexCandidates: its loop asks every rule of
// the state at every position and takes the longest match, the earliest rule in a tie. The loop
// is copied verbatim from lexSQL as the package held it at dispatch://INFRA-7377's base, but for
// its name, and kept beside the live driver as the result that driver is held to
// (TestFastDriverMatchesReferenceOnEveryMigrationAndBindStatement). It shares lexRules, the
// matchers and the actions with lexSQL, since what changed is which rules the driver asks, and
// no candidate table.
func lexSQLReference(text string, standardConformingStrings bool, emit func(sqlToken), hooks *lexHooks) int {
	l := &lexer{text: text, standardConformingStrings: standardConformingStrings, emit: emit, failAt: -1, hooks: hooks}
	for l.pos < len(text) {
		if l.state == lexXQS {
			// <xqs>{quotecontinue} is the only rule of this state with an action of its own.
			// <xqs>{quotecontinuefail}, <xqs>{other} and <xqs><<EOF>> share one action: throw
			// everything after the end quote back with yyless(0) and return the literal. That
			// action runs wherever {quotecontinue} does not match, so the three need no
			// patterns of their own and lexRules holds no row for this state.
			if n := matchQuotecontinue(l, l.pos); n > 0 {
				actQuotecontinue(l, l.pos, n)
			} else {
				actQuoteStopFail(l, l.pos, 0)
			}
			continue
		}
		best, length := -1, 0
		for r := range lexRules[l.state] {
			// flex takes the longest match, and the earliest rule of the file in a tie.
			if n := lexRules[l.state][r].match(l, l.pos); n > length {
				best, length = r, n
			}
		}
		if best < 0 {
			// No rule of this state matches. Every state of scan.l has a rule for any one byte,
			// so this is a state of this reading that has lost one, and the byte it cannot read
			// is a byte whose meaning it does not know: a carriage return in <xeu> was exactly
			// that, and skipping it printed the tail of a refused statement. Failing here covers
			// the rest of the text, which is the answer a reading that cannot go on owes, and
			// taking the byte keeps the loop finite.
			l.fail()
			l.pos++
			continue
		}
		lexRules[l.state][best].act(l, l.pos, length)
	}
	l.atEOF()
	return l.failAt
}

// driverText is one text TestFastDriverMatchesReferenceOnEveryMigrationAndBindStatement reads,
// with the name its failure gives it.
type driverText struct {
	name, text string
}

const (
	// driverMigrations is the directory of Dispatch's store migrations.
	driverMigrations = "../dispatch/store/migrations"
	// driverCipherMigrations is the directory of the secrets broker's store migrations, which this
	// package's runner applies too.
	driverCipherMigrations = "../cipher/store/migrations"
	// driverBindStatements is the file of the statements asof.Bind's tests and BenchmarkBind
	// bind; its first lines say how a line holds a statement.
	driverBindStatements = "../dispatch/asof/testdata/bind-statements.txt"
	// driverAlphabetDepth is how many pieces of driverAlphabet a text holds at most, so the
	// texts number about 44,000.
	driverAlphabetDepth = 3
)

// driverAlphabet builds every quote, prefix, escape and refusal scan.l reads apart: the pieces
// FuzzRedactedQuery seeds with, among them a {param} whose number no int32 holds and a quarter of
// NAMEDATALEN bytes of {op_chars}, four of which {operator} refuses.
var driverAlphabet = []string{
	"'", "''", `\`, `\'`, `"`, "--", "/*", "*/", "\n", " ", "$t$", "$", "1", ",",
	"B'", "X'", "N'", "E'", "U&'", "a", ".", "..", "e", "_", "\r", `\xff`,
	`\ud83d`, `\udc00`, `\udc00'`, `\u0000`, "0x", "0o", "0b", "$9999999999", strings.Repeat("@", 16),
}

// The driver asks the rules of a state only where the byte at the scan position begins their
// pattern (lexCandidates), and of those only the ones that can still win (lexCandidate.mayWin),
// and reads every text as lexSQLReference, which asks all of them everywhere, reads it. The
// texts are every *.up.sql and *.down.sql file of Dispatch's store migrations and of the secrets
// broker's (internal/cipher/store/migrations),
// every statement of asof's bind-statements.txt, which asof.Bind's tests and BenchmarkBind bind,
// and every text of up to driverAlphabetDepth pieces of driverAlphabet. Each is read with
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
// Controls: drop {xestart} from INITIAL's candidates for e and E in lexCandidates, and 4,106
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

// migrationTexts is every *.up.sql and *.down.sql file of dir, each named its file name after
// prefix.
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

// driverTexts are the texts TestFastDriverMatchesReferenceOnEveryMigrationAndBindStatement reads,
// and how many of them are migrations, bind statements and texts of the alphabet.
func driverTexts(t *testing.T) (texts []driverText, migrations, statements, alphabetTexts int) {
	t.Helper()
	dispatchTexts := migrationTexts(t, driverMigrations, "")
	// The store held 612 when this was written: fewer than 600 is a directory this test no
	// longer reads, not a store that lost its migrations.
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
		for _, piece := range driverAlphabet {
			pieces = append(pieces, piece)
			build()
			pieces = pieces[:len(pieces)-1]
		}
	}
	build()
	return texts, migrations, statements, alphabetTexts
}

// driverDisagreement is how lexSQL's reading of text at standardConformingStrings departs from
// lexSQLReference's, from lexMatcher's first bytes, or from a quoted identifier's name, or, with
// standard_conforming_strings on, how a TokenReader's reading departs from lexSQL's; or "" where
// it departs from none.
func driverDisagreement(text string, standardConformingStrings bool) string {
	var fast, reference []sqlToken
	fastFailure := lexSQL(text, standardConformingStrings, func(token sqlToken) { fast = append(fast, token) }, nil)
	referenceFailure := lexSQLReference(text, standardConformingStrings, func(token sqlToken) { reference = append(reference, token) }, nil)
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

// readerDisagreement is how a TokenReader's reading of text departs from lexSQL's tokens of it
// and the byte lexSQL says scan.l refused it on, both with standard_conforming_strings on, or "":
// the reader gives each of those tokens but space and comments, in order, over the same bytes,
// of the kind readerKind says, with its quoted identifier's name and its dollar quote, and ends
// refused on the same byte. That holds what the reader does apart from lexSQL - pulling each
// token out of the lexer rather than being handed it, and taking a run of space without a step
// (lexSpaceRuns) - to lexSQL's reading.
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

// readerKind is the TokenKind of token, which lexSQL read in text: a word, a quoted identifier
// or a U&"...", a literal or U&'...', one of ( ) , ; and any other.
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

// quotedName is the name the quoted identifier that begins at text[start] spells: its bytes up to
// the quote that closes it, or to the end where none does, each doubled quote read as one.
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

// tokenAt describes tokens[i] of text, or says there is none.
func tokenAt(text string, tokens []sqlToken, i int) string {
	if i >= len(tokens) {
		return "past the last token"
	}
	token := tokens[i]
	return fmt.Sprintf("%+v, %q", token, text[token.start:token.end])
}

// firstByteMiss is the first rule that matched, at a step of lexSQL's reading of text, otherwise
// than its pattern's first bytes say - at a byte it does not begin with (lexMatcher.begins), one
// byte long where it matches no byte alone (oneByte), or longer with a second byte it does not go
// on with (follows) - or "" where none did. Each rule of the state is asked on a copy of the
// lexer, whose run of {op_chars} each is handed afresh, so the asking changes nothing of the
// reading.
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
