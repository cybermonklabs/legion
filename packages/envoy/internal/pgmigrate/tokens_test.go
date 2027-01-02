package pgmigrate

import (
	"slices"
	"strings"
	"testing"
)

type wantToken struct {
	kind       TokenKind
	text       string
	depth      int
	identifier string
	dollar     bool
}

const (
	setsModes           = "it sets the modes of a transaction, and read write can make a read at a cut read-write"
	setsReadOnly        = "it sets transaction_read_only, and off can make a read at a cut read-write"
	setsDefaultReadOnly = "it sets default_transaction_read_only, and off can make a read at a cut read-write"
	endsTransaction     = "it ends the transaction rather than roll back to a savepoint, and the statements after it run outside the read-only transaction of the cut"
)

// A TokenReader gives what asof.Bind reads of a statement: each token's kind, its span and its depth of
// parentheses, a quoted identifier's name, and once the text is read, whether it ended whole
// (Complete), where scan.l refused it (FailAt) and whether it holds a U&"..." identifier. Each
// row reads a statement to its end. The rows are the shapes a reader of tokens reads apart from
// one another: every kind of token; depth, an unclosed "(" and an unmatched ")"; space and
// comments, a nested /* */ among them, skipped; a -- comment a carriage return ends; a literal
// continued over a newline, E'...' among them; each unterminated literal and comment; U&'...',
// which is a literal, against U&"...", which is a name its escapes can spell; B'...' and X'...',
// each one literal; $1events and 1.from, each one token scan.l refuses; e'\uD800', a first half
// of a surrogate pair with no second, refused at its literal's start and read to the end.
//
// LeavesReadOnly gives each of its reasons, in asof.Bind's words, for the first statement of a
// text that is one, and nothing for a text whose statements are none: a set of another
// parameter, a rollback to a savepoint, and a rollback or a set transaction inside a literal, a
// comment or parentheses.
//
// Reading a run of space is one step of the lexer, and reading plain SQL allocates nothing
// (testing.AllocsPerRun).
//
// Not parallel: testing.AllocsPerRun counts every allocation of the process, and a test running
// beside this one would add its own to the count.
func TestTokenReaderMatchesBindAndClassOfContracts(t *testing.T) {
	for _, row := range []struct {
		name     string
		sql      string
		tokens   []wantToken
		depth    int
		failAt   int
		complete bool
		unicode  bool
	}{
		{
			name: "every kind of token",
			sql:  `select a, "Ev""ents", 'x', $q$ d $q$, E'y', (1); f`,
			tokens: []wantToken{
				{kind: TokenWord, text: "select"}, {kind: TokenWord, text: "a"}, {kind: TokenComma, text: ","},
				{kind: TokenQuoted, text: `"Ev""ents"`, identifier: `Ev"ents`}, {kind: TokenComma, text: ","},
				{kind: TokenString, text: "'x'"}, {kind: TokenComma, text: ","},
				{kind: TokenString, text: "$q$ d $q$", dollar: true}, {kind: TokenComma, text: ","},
				{kind: TokenString, text: "E'y'"}, {kind: TokenComma, text: ","},
				{kind: TokenOpen, text: "("}, {kind: TokenOther, text: "1", depth: 1}, {kind: TokenClose, text: ")"},
				{kind: TokenSemicolon, text: ";"}, {kind: TokenWord, text: "f"},
			},
			failAt: -1, complete: true,
		},
		{
			name: "numbers, parameters, operators and the rest of {self}",
			sql:  "select $1::int + 1.5, t.c >= -2",
			tokens: []wantToken{
				{kind: TokenWord, text: "select"}, {kind: TokenOther, text: "$1"}, {kind: TokenOther, text: "::"},
				{kind: TokenWord, text: "int"}, {kind: TokenOther, text: "+"}, {kind: TokenOther, text: "1.5"},
				{kind: TokenComma, text: ","}, {kind: TokenWord, text: "t"}, {kind: TokenOther, text: "."},
				{kind: TokenWord, text: "c"}, {kind: TokenOther, text: ">="}, {kind: TokenOther, text: "-"},
				{kind: TokenOther, text: "2"},
			},
			failAt: -1, complete: true,
		},
		{
			name: "a pair of parentheses shares its depth",
			sql:  "select ((a), (b)) from (c)",
			tokens: []wantToken{
				{kind: TokenWord, text: "select"}, {kind: TokenOpen, text: "("}, {kind: TokenOpen, text: "(", depth: 1},
				{kind: TokenWord, text: "a", depth: 2}, {kind: TokenClose, text: ")", depth: 1}, {kind: TokenComma, text: ",", depth: 1},
				{kind: TokenOpen, text: "(", depth: 1}, {kind: TokenWord, text: "b", depth: 2}, {kind: TokenClose, text: ")", depth: 1},
				{kind: TokenClose, text: ")"}, {kind: TokenWord, text: "from"}, {kind: TokenOpen, text: "("},
				{kind: TokenWord, text: "c", depth: 1}, {kind: TokenClose, text: ")"},
			},
			failAt: -1, complete: true,
		},
		{
			name:   "an unclosed ( leaves the text incomplete",
			sql:    "select (a",
			tokens: []wantToken{{kind: TokenWord, text: "select"}, {kind: TokenOpen, text: "("}, {kind: TokenWord, text: "a", depth: 1}},
			depth:  1, failAt: -1,
		},
		{
			name: "an unmatched ) is clamped at depth 0 and leaves the text incomplete",
			sql:  "select a) from b",
			tokens: []wantToken{
				{kind: TokenWord, text: "select"}, {kind: TokenWord, text: "a"}, {kind: TokenClose, text: ")"},
				{kind: TokenWord, text: "from"}, {kind: TokenWord, text: "b"},
			},
			failAt: -1,
		},
		{
			name:     "space and comments, a nested /* /* */ */ among them, are no tokens",
			sql:      "  -- the head\n/* a /* nested */ comment */\tselect\v1 -- the tail",
			tokens:   []wantToken{{kind: TokenWord, text: "select"}, {kind: TokenOther, text: "1"}},
			failAt:   -1,
			complete: true,
		},
		{
			name: "a carriage return ends a -- comment",
			sql:  "select 1 -- the rest\rfrom t",
			tokens: []wantToken{
				{kind: TokenWord, text: "select"}, {kind: TokenOther, text: "1"}, {kind: TokenWord, text: "from"}, {kind: TokenWord, text: "t"},
			},
			failAt: -1, complete: true,
		},
		{
			name: "an E'...' literal continued over a newline is one literal, its escapes in each part",
			sql:  "select E'a\\'b' -- c\n  '\\'d' as x",
			tokens: []wantToken{
				{kind: TokenWord, text: "select"}, {kind: TokenString, text: "E'a\\'b' -- c\n  '\\'d'"},
				{kind: TokenWord, text: "as"}, {kind: TokenWord, text: "x"},
			},
			failAt: -1, complete: true,
		},
		{
			name:   "an unterminated literal runs to the end",
			sql:    "select 'abc",
			tokens: []wantToken{{kind: TokenWord, text: "select"}, {kind: TokenString, text: "'abc"}},
			failAt: 7,
		},
		{
			name:   "an unterminated comment",
			sql:    "select 1 /* a /* b */",
			tokens: []wantToken{{kind: TokenWord, text: "select"}, {kind: TokenOther, text: "1"}},
			failAt: 9,
		},
		{
			name:   "an unterminated quoted identifier",
			sql:    `select "ab`,
			tokens: []wantToken{{kind: TokenWord, text: "select"}, {kind: TokenQuoted, text: `"ab`, identifier: "ab"}},
			failAt: 7,
		},
		{
			name:   "an unterminated dollar-quoted literal",
			sql:    "select $$ab",
			tokens: []wantToken{{kind: TokenWord, text: "select"}, {kind: TokenString, text: "$$ab", dollar: true}},
			failAt: 7,
		},
		{
			name: "U&'...' is a literal",
			sql:  `select U&'\0065vents' from t`,
			tokens: []wantToken{
				{kind: TokenWord, text: "select"}, {kind: TokenString, text: `U&'\0065vents'`}, {kind: TokenWord, text: "from"}, {kind: TokenWord, text: "t"},
			},
			failAt: -1, complete: true,
		},
		{
			name: `U&"..." is an identifier its escapes can spell, and leaves the text incomplete`,
			sql:  `select * from U&"\0065vents"`,
			tokens: []wantToken{
				{kind: TokenWord, text: "select"}, {kind: TokenOther, text: "*"}, {kind: TokenWord, text: "from"}, {kind: TokenQuoted, text: `U&"\0065vents"`},
			},
			failAt: -1, unicode: true,
		},
		{
			name: "B'...', X'...' and the literal of N'...' are each one literal",
			sql:  "select B'101', X'1F', N'x'",
			tokens: []wantToken{
				{kind: TokenWord, text: "select"}, {kind: TokenString, text: "B'101'"}, {kind: TokenComma, text: ","},
				{kind: TokenString, text: "X'1F'"}, {kind: TokenComma, text: ","}, {kind: TokenWord, text: "N"}, {kind: TokenString, text: "'x'"},
			},
			failAt: -1, complete: true,
		},
		{
			name:   "$1events is one token scan.l refuses, and names no table",
			sql:    "select $1events",
			tokens: []wantToken{{kind: TokenWord, text: "select"}, {kind: TokenOther, text: "$1events"}},
			failAt: 7,
		},
		{
			name:   "1.from is one token scan.l refuses",
			sql:    "select 1.from t",
			tokens: []wantToken{{kind: TokenWord, text: "select"}, {kind: TokenOther, text: "1.from"}, {kind: TokenWord, text: "t"}},
			failAt: 7,
		},
		{
			name:   `e'\uD800' is refused at its literal and read to the end`,
			sql:    `select e'\uD800' from events`,
			tokens: []wantToken{{kind: TokenWord, text: "select"}, {kind: TokenString, text: `e'\uD800' from events`}},
			failAt: 7,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := Tokens(row.sql)
			from := 0
			for i, want := range row.tokens {
				got := r.Next()
				at := strings.Index(row.sql[from:], want.text)
				if at < 0 {
					t.Fatalf("token %d of the row, %q, is not in %q after byte %d", i, want.text, row.sql, from)
				}
				wanted := Token{Kind: want.kind, Start: from + at, End: from + at + len(want.text), Depth: want.depth, Identifier: want.identifier, DollarString: want.dollar}
				if got != wanted {
					t.Fatalf("token %d of %q is %+v, %q; want %+v, %q", i, row.sql, got, row.sql[got.Start:got.End], wanted, want.text)
				}
				from = got.End
			}
			end := Token{Kind: TokenEnd, Start: len(row.sql), End: len(row.sql), Depth: row.depth}
			for range 2 {
				if got := r.Next(); got != end {
					t.Fatalf("after its last token %q reads %+v, %q; want %+v", row.sql, got, row.sql[got.Start:got.End], end)
				}
			}
			if got := r.FailAt(); got != row.failAt {
				t.Errorf("FailAt() of %q = %d, want %d", row.sql, got, row.failAt)
			}
			if got := r.Complete(); got != row.complete {
				t.Errorf("Complete() of %q = %v, want %v", row.sql, got, row.complete)
			}
			if got := r.UnicodeIdentifier(); got != row.unicode {
				t.Errorf("UnicodeIdentifier() of %q = %v, want %v", row.sql, got, row.unicode)
			}
		})
	}

	t.Run("LeavesReadOnly", func(t *testing.T) {
		for _, row := range []struct {
			sql, reason string
		}{
			{"set transaction read write", setsModes},
			{"SET SESSION CHARACTERISTICS AS TRANSACTION READ WRITE", setsModes},
			{"set local session transaction isolation level serializable", setsModes},
			{"set transaction_read_only = off", setsReadOnly},
			{`set session "Default_Transaction_Read_Only" to off`, setsDefaultReadOnly},
			{"rollback", endsTransaction},
			{"rollback work", endsTransaction},
			{"ROLLBACK TRANSACTION;", endsTransaction},
			{"rollback to savepoint a", ""},
			{"rollback work to a", ""},
			{"set local statement_timeout = '15s'", ""},
			{"show transaction_read_only", ""},
			{"select 1", ""},
			{`set "transaction_read_only`, ""},
			{"select 1; set transaction read write", setsModes},
			{"set local statement_timeout = 1; rollback", endsTransaction},
			{"set; set transaction_read_only to off", setsReadOnly},
			{";; rollback", endsTransaction},
			{"select 'a; rollback'; select $$; rollback$$", ""},
			{"/* rollback */ select 1 -- ; rollback", ""},
			{"select f(1; rollback)", ""},
		} {
			if got := LeavesReadOnly(row.sql); got != row.reason {
				t.Errorf("LeavesReadOnly(%q) = %q, want %q", row.sql, got, row.reason)
			}
		}
	})

	t.Run("a run of space is one step", func(t *testing.T) {
		const sql = "select \t\n\v\f\r  x"
		r := Tokens(sql)
		r.Next()
		r.lexer.step()
		if at := strings.IndexByte(sql, 'x'); r.lexer.pos != at || r.lexer.have {
			t.Errorf("one step after select stands at byte %d with a token waiting %v; want byte %d, the x, and no token", r.lexer.pos, r.lexer.have, at)
		}
	})

	t.Run("plain SQL allocates nothing", func(t *testing.T) {
		const sql = `-- the open asks
			select a.id, a.question, "asks".state from asks a join issues i on i.key = a.issue_key
			where a.state = 'open' and i.project_key = $1 and a.body <> E'it is' /* not (closed) */
			and exists (select 1 from events e where e.type = $$ask.opened$$) order by a.created_at, a.id;`
		tokens := 0
		allocations := testing.AllocsPerRun(100, func() {
			tokens = 0
			r := Tokens(sql)
			for r.Next().Kind != TokenEnd {
				tokens++
			}
			if !r.Complete() {
				t.Fatalf("%q is not read whole", sql)
			}
		})
		if allocations != 0 {
			t.Errorf("reading %d tokens of plain SQL made %v allocations; want none", tokens, allocations)
		}
	})
}

func readTokens(text string) (tokens []Token, failAt int) {
	reader := Tokens(text)
	for token := reader.Next(); token.Kind != TokenEnd; token = reader.Next() {
		tokens = append(tokens, token)
	}
	return tokens, reader.FailAt()
}

// A copy of a TokenReader reads on from where it was made, whatever the original has read: neither
// takes a token, a literal's assembled text or a verdict on the text from the other. Each copy is
// read after the original has ended.
func TestACopiedTokenReaderReadsOnApart(t *testing.T) {
	t.Parallel()
	const text = `select "a""b", E'it\'s' '' /* a /* nested */ comment */ from (values ($$body$$, "c""d")) t where x = E'\n' ) and $1events`
	type verdict struct {
		failAt            int
		complete, unicode bool
	}
	rest := func(reader *TokenReader) (tokens []Token, end verdict) {
		for token := reader.Next(); token.Kind != TokenEnd; token = reader.Next() {
			tokens = append(tokens, token)
		}
		return tokens, verdict{reader.FailAt(), reader.Complete(), reader.UnicodeIdentifier()}
	}
	whole := Tokens(text)
	want, end := rest(&whole)
	if len(want) < 20 || end.failAt < 0 {
		t.Fatalf("the text holds %d tokens and fails at %d, want 20 or more and a failure", len(want), end.failAt)
	}
	for read := range want {
		original := Tokens(text)
		for range read {
			original.Next()
		}
		copied := original
		if got, ended := rest(&original); !slices.Equal(got, want[read:]) || ended != end {
			t.Errorf("the original, copied after %d tokens, reads on as %v, %+v; want %v, %+v", read, got, ended, want[read:], end)
		}
		if got, ended := rest(&copied); !slices.Equal(got, want[read:]) || ended != end {
			t.Errorf("the copy made after %d tokens reads on as %v, %+v; want %v, %+v", read, got, ended, want[read:], end)
		}
	}
}

func TestTokensDistinguishUnicodeNamesFromStrings(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		text string
		kind TokenKind
	}{
		{`U&"r\006fute"`, TokenQuoted},
		{`u&"r\006fute"`, TokenQuoted},
		{`U&'r\006fute'`, TokenString},
		{`u&'r\006fute'`, TokenString},
	} {
		t.Run(tc.text, func(t *testing.T) {
			tokens, failure := readTokens(tc.text)
			if failure != -1 {
				t.Fatalf("Tokens(%q) failed at byte %d", tc.text, failure)
			}
			if len(tokens) != 1 {
				t.Fatalf("Tokens(%q) gave %d tokens, want 1", tc.text, len(tokens))
			}
			token := tokens[0]
			if token.Kind != tc.kind || token.Start != 0 || token.End != len(tc.text) {
				t.Errorf("Tokens(%q) gave %+v, want kind %d over all bytes", tc.text, token, tc.kind)
			}
			if name, ok := token.Name(tc.text); ok {
				t.Errorf("Name(%q) returned %q, want no identifier", tc.text, name)
			}
			reader := Tokens(tc.text)
			reader.Next()
			if kind := reader.lexer.tok.kind; kind != sqlUnicodeEscape {
				t.Errorf("the lexer read %q as token kind %d, want %d, a Unicode-escaped token", tc.text, kind, sqlUnicodeEscape)
			}
		})
	}
}

func TestTokenNameFoldsAndTruncatesNames(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		text string
		want string
	}{
		{"unquoted case", "MiXeD_É", "mixed_É"},
		{"quoted case", `"MiXeD_É"`, "MiXeD_É"},
		{"doubled quote", `"r""oute"`, `r"oute`},
		{"63 ASCII bytes", strings.Repeat("A", 63), strings.Repeat("a", 63)},
		{"64 ASCII bytes", strings.Repeat("A", 64), strings.Repeat("a", 63)},
		{"quoted ASCII bytes", `"` + strings.Repeat("A", 64) + `"`, strings.Repeat("A", 63)},
		{"UTF8 fits", strings.Repeat("A", 61) + "é", strings.Repeat("a", 61) + "é"},
		{"UTF8 retained before truncation", strings.Repeat("A", 61) + "éZ", strings.Repeat("a", 61) + "é"},
		{"UTF8 crosses boundary", strings.Repeat("A", 62) + "é", strings.Repeat("a", 62)},
		{"quoted UTF8 crosses boundary", `"` + strings.Repeat("A", 62) + "é" + `"`, strings.Repeat("A", 62)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tokens, failure := readTokens(tc.text)
			if failure != -1 {
				t.Fatalf("Tokens(%q) failed at byte %d", tc.text, failure)
			}
			if len(tokens) != 1 {
				t.Fatalf("Tokens(%q) gave %d tokens, want 1", tc.text, len(tokens))
			}
			if name, ok := tokens[0].Name(tc.text); !ok || name != tc.want {
				t.Errorf("Name(%q) = (%q, %t), want (%q, true)", tc.text, name, ok, tc.want)
			}
		})
	}
}

func TestTokensReportMalformedIdentifiers(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		text    string
		failure int
	}{
		{`"route`, 0},
		{` "route`, 1},
		{`""`, 0},
		{`U&"route`, 0},
		{`route /* unfinished`, 6},
		{`"route" /* unfinished`, 8},
		{`"route"`, -1},
		{`"r""oute"`, -1},
		{` /* complete */ "route" -- complete`, -1},
	} {
		t.Run(tc.text, func(t *testing.T) {
			_, failure := readTokens(tc.text)
			if failure != tc.failure {
				t.Errorf("Tokens(%q) failed at byte %d, want %d", tc.text, failure, tc.failure)
			}
		})
	}
}
