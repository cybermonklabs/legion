package pgmigrate

import "strings"

// TokenKind is the kind of one token a TokenReader reads.
type TokenKind uint8

const (
	// TokenEnd is the end of the text: Next gives it at len(sql), and again on every call after.
	TokenEnd TokenKind = iota
	// TokenWord is {identifier}: a keyword, or an identifier that is not quoted.
	TokenWord
	// TokenQuoted is a quoted identifier, "...", or a U&"..." identifier (UnicodeIdentifier).
	TokenQuoted
	// TokenString is a literal: '...', E'...', B'...', X'...', U&'...' and a dollar-quoted
	// $tag$...$tag$ (DollarString). N'...' is the word N and the literal '...' after it, as
	// scan.l's {xnstart} reads it.
	TokenString
	// TokenOpen is "(".
	TokenOpen
	// TokenClose is ")".
	TokenClose
	// TokenComma is ",".
	TokenComma
	// TokenSemicolon is ";".
	TokenSemicolon
	// TokenOther is every other token: a number, a parameter, an operator, and the rest of
	// scan.l's {self} and {other}.
	TokenOther
)

// Token is one token a TokenReader reads, sql[Start:End], inside Depth parentheses: a "(" has
// the depth it opens at and a ")" the depth it closes to, so the two of a pair have one Depth.
type Token struct {
	Kind              TokenKind
	Start, End, Depth int
	// Identifier is a TokenQuoted "..."'s name: its bytes between the quotes, a doubled quote
	// read as one ("a""b" is a"b). A U&"..." has none, since its escapes can spell any name.
	Identifier string
	// DollarString is whether a TokenString is a dollar-quoted literal.
	DollarString bool
}

// TokenReader reads a SQL text token by token as PostgreSQL 18's lexer reads it with
// standard_conforming_strings on, the setting a statement pgx sends is read under: it is
// scanl.go's transcription of scan.l, the lexer lexSQL reads every text of this package with,
// read a token at a time. White space and comments are no tokens to it: Next takes a run of
// space in one step, reads a -- comment and a /* */ comment, which nests, without handing either
// out, and gives the token after them. A literal, a quoted identifier and a dollar-quoted body
// are each one token, as scan.l reads them: a literal goes on past a quote continuation, a --
// comment ends at a line feed or a carriage return, and a word inside any of them is no word of
// the statement.
//
// Tokens makes one. A TokenReader lives in its caller's variable, and reading a text allocates
// nothing but where a literal is assembled byte by byte: the name of a quoted identifier that
// holds a doubled quote, and an E'...' literal that holds an escape or goes on past a quote
// continuation. A copy reads on from where it was made, apart from the original.
type TokenReader struct {
	lexer lexer
	depth int
	// unmatchedClose is whether a ")" closed no "(".
	unmatchedClose bool
	// unicodeIdentifier is whether a U&"..." identifier was read.
	unicodeIdentifier bool
	// ended is whether the lexer has run scan.l's <<EOF>> rules (lexer.atEOF).
	ended bool
}

// Tokens is a TokenReader at the start of sql.
func Tokens(sql string) TokenReader {
	return TokenReader{lexer: lexer{text: sql, standardConformingStrings: true, failAt: -1}}
}

// Next is the next token: a TokenEnd at the end of the text. Where scan.l refuses the text - an
// unterminated literal, trailing junk after a number - Next reads on as scan.l's rules read on,
// and FailAt says where the refusal was: an unterminated literal or comment runs to the end, and
// a number with trailing junk ($1events, 1.from) is one TokenOther.
func (r *TokenReader) Next() Token {
	l := &r.lexer
	for {
		for !l.have && l.pos < len(l.text) {
			if l.state == lexInitial && lexSpaceRuns[l.text[l.pos]] {
				// {whitespace} reading a run of space, which actWhitespace takes and hands
				// nobody: what step does there, without its search for the rule.
				l.pos += matchWhitespace(l, l.pos)
				continue
			}
			l.step()
		}
		if !l.have && !r.ended {
			r.ended = true
			l.atEOF()
		}
		if !l.have {
			return Token{Kind: TokenEnd, Start: len(l.text), End: len(l.text), Depth: r.depth}
		}
		l.have = false
		t := &l.tok
		if t.kind == sqlComment {
			continue
		}
		token := Token{Kind: tokenKinds[t.kind], Start: t.start, End: t.end, Depth: r.depth}
		switch {
		case t.kind == sqlOther && t.end == t.start+1:
			// "(", ")", "," and ";" are each one byte of {self}, which no other rule of
			// INITIAL that returns sqlOther reads.
			switch token.Kind = selfTokenKinds[l.text[t.start]]; token.Kind {
			case TokenOpen:
				r.depth++
			case TokenClose:
				if r.depth > 0 {
					r.depth--
				} else {
					r.unmatchedClose = true
				}
				token.Depth = r.depth
			}
		case t.kind == sqlQuotedIdentifier:
			token.Identifier = t.identifier
		case t.kind == sqlDollarString:
			token.DollarString = true
		case t.kind == sqlUnicodeEscape && l.text[t.start+2] == '"':
			// {xusstart} [uU]&{quote} or {xuistart} [uU]&{dquote}: the third byte says which.
			token.Kind = TokenQuoted
			r.unicodeIdentifier = true
		}
		return token
	}
}

// tokenKinds is the TokenKind of each kind of token lexer returns that a TokenReader gives (Next
// skips a comment, and the lexer returns no space to it): U&'...' and U&"..." are the one kind of
// token to the lexer, which Next tells apart, and so are a one-byte {self} and the rest of
// sqlOther (selfTokenKinds).
var tokenKinds = [...]TokenKind{
	sqlString:           TokenString,
	sqlDollarString:     TokenString,
	sqlUnicodeEscape:    TokenString,
	sqlQuotedIdentifier: TokenQuoted,
	sqlWord:             TokenWord,
	sqlNumber:           TokenOther,
	sqlParam:            TokenOther,
	sqlOther:            TokenOther,
}

// selfTokenKinds is the TokenKind of a one-byte token of sqlOther, by its byte.
var selfTokenKinds = func() (kinds [256]TokenKind) {
	for c := range kinds {
		kinds[c] = TokenOther
	}
	kinds['('], kinds[')'], kinds[','], kinds[';'] = TokenOpen, TokenClose, TokenComma, TokenSemicolon
	return kinds
}()

// lexSpaceRuns is, for each byte, whether it is one of {space} and INITIAL's candidates there are
// {whitespace} and after it only rules that match one byte at most ({other}, at every space but
// the line feed, which {other} does not take). There {whitespace} matches the run of space from
// that byte, at least the byte itself, so it wins, and actWhitespace to a reader with no emit is
// the end of the run: Next takes the run without a step, as step would have taken it. It is built
// from lexCandidates, so a rule that came to begin with a byte of space and go on past it would
// take that byte out of it.
var lexSpaceRuns = func() (runs [256]bool) {
	for c := range runs {
		list := lexCandidates[lexInitial][c]
		runs[c] = isLexSpace(byte(c)) && len(list) > 0 &&
			list[0].matcher == matcherWhitespace && list[0].action == actionWhitespace
		for _, later := range list[min(1, len(list)):] {
			if lexFollows[later.matcher] != [4]uint64{} {
				runs[c] = false
			}
		}
	}
	return runs
}()

// Complete reports whether the text read so far is whole: scan.l refused none of it (FailAt),
// so it ended outside every literal, quoted identifier and comment, every ")" closed a "(" and
// every "(" is closed, and it holds no U&"..." identifier (UnicodeIdentifier). Once Next has
// given TokenEnd it speaks for the whole text.
func (r *TokenReader) Complete() bool {
	return r.lexer.failAt < 0 && r.depth == 0 && !r.unmatchedClose && !r.unicodeIdentifier
}

// UnicodeIdentifier reports whether the text read so far holds a U&"..." identifier, whose
// escapes can spell any name.
func (r *TokenReader) UnicodeIdentifier() bool { return r.unicodeIdentifier }

// FailAt is where scan.l first refused the text read so far, or -1: the first byte of the token
// it refused, which for a literal is the literal's own start (lexer.failAt says why).
func (r *TokenReader) FailAt() int { return r.lexer.failAt }

// LeavesReadOnly says how sql can take a read out of the read-only transaction it runs in, or
// gives "" where it cannot. It reads the first token of each of sql's statements, which a ";" of
// depth 0 parts, and the reason is the first statement's, of the first that is one of these:
//
//   - A set statement whose next word, after any session or local, is transaction or
//     characteristics: set transaction read write makes a transaction read-write, and set
//     session characteristics as transaction read write the session's next ones. Each of these
//     forms is refused, whatever modes it names, since a list of modes can hold read write
//     after other modes.
//   - A set statement that names the parameter transaction_read_only or
//     default_transaction_read_only, as a word or a quoted identifier in any case, as
//     PostgreSQL matches a parameter's name.
//   - A rollback that does not roll back to a savepoint: it ends the transaction, and the
//     statements after it run outside it. Only rollback [work | transaction] to ... passes.
//
// Keywords are matched in any case. These are the reasons asof.Bind gives for a statement it
// would otherwise pass unchanged, in its words.
func LeavesReadOnly(sql string) string {
	r := Tokens(sql)
	t := r.Next()
	for t.Kind != TokenEnd {
		var reason string
		if reason, t = r.leavesReadOnly(sql, t); reason != "" {
			return reason
		}
		for t.Kind != TokenEnd && (t.Kind != TokenSemicolon || t.Depth != 0) {
			t = r.Next()
		}
		if t.Kind == TokenSemicolon {
			t = r.Next()
		}
	}
	return ""
}

// leavesReadOnly is LeavesReadOnly's reason for the statement whose first token is first, or ""
// and the first token after first that it read and did not take as part of the statement's
// head, which is first itself where it read none.
func (r *TokenReader) leavesReadOnly(sql string, first Token) (string, Token) {
	switch {
	case isWord(sql, first, "set"):
		// set [ session | local ] { transaction mode, ... | session characteristics as
		// transaction mode, ... | parameter { to | = } value }
		t := r.Next()
		for isWord(sql, t, "session") || isWord(sql, t, "local") {
			t = r.Next()
		}
		if isWord(sql, t, "transaction") || isWord(sql, t, "characteristics") {
			return "it sets the modes of a transaction, and read write can make a read at a cut read-write", t
		}
		for _, parameter := range [...]string{"transaction_read_only", "default_transaction_read_only"} {
			if isWord(sql, t, parameter) || isQuoted(sql, t, parameter) {
				return "it sets " + parameter + ", and off can make a read at a cut read-write", t
			}
		}
		return "", t
	case isWord(sql, first, "rollback"):
		// rollback [ work | transaction ] to [ savepoint ] name
		t := r.Next()
		if isWord(sql, t, "work") || isWord(sql, t, "transaction") {
			t = r.Next()
		}
		if !isWord(sql, t, "to") {
			return "it ends the transaction rather than roll back to a savepoint, and the statements after it run outside the read-only transaction of the cut", t
		}
		return "", t
	}
	return "", first
}

// isWord reports whether t is the word keyword, in any case.
func isWord(sql string, t Token, keyword string) bool {
	return t.Kind == TokenWord && strings.EqualFold(sql[t.Start:t.End], keyword)
}

// isQuoted reports whether t is a quoted identifier "name", closed, in any case, as PostgreSQL
// matches the name of a parameter.
func isQuoted(sql string, t Token, name string) bool {
	return t.Kind == TokenQuoted && t.End-t.Start == len(name)+2 && sql[t.End-1] == '"' &&
		strings.EqualFold(sql[t.Start+1:t.End-1], name)
}
