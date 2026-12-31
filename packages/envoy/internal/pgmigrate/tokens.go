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
// Identifier is the text inside the quotes of a "..." identifier, and empty for a U&"..." one and
// for every other kind: Name gives the name of an unquoted identifier too.
type Token struct {
	Kind              TokenKind
	Start, End, Depth int
	Identifier        string
	DollarString      bool
}

// Name is the name that t, a token of sql, denotes: an unquoted identifier folded as PostgreSQL
// folds it, and either kind cut to PostgreSQL's length. ok is false for a token that is no
// identifier, and for a U&"..." one, whose escapes a TokenReader does not decode.
func (t Token) Name(sql string) (name string, ok bool) {
	switch {
	case t.Kind == TokenWord:
		return truncateIdentifier(downcaseIdentifier(sql[t.Start:t.End])), true
	case t.Kind == TokenQuoted && sql[t.Start] == '"':
		return truncateIdentifier(t.Identifier), true
	}
	return "", false
}

// IsWord reports whether t, a token of sql, is one of keywords, in any case. A quoted identifier is
// none.
func (t Token) IsWord(sql string, keywords ...string) bool {
	if t.Kind != TokenWord {
		return false
	}
	for _, keyword := range keywords {
		if strings.EqualFold(sql[t.Start:t.End], keyword) {
			return true
		}
	}
	return false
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
	lexer             lexer
	depth             int
	unmatchedClose    bool
	unicodeIdentifier bool
	ended             bool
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
			token.Kind = TokenQuoted
			r.unicodeIdentifier = true
		}
		return token
	}
}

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

var selfTokenKinds = func() (kinds [256]TokenKind) {
	for c := range kinds {
		kinds[c] = TokenOther
	}
	kinds['('], kinds[')'], kinds[','], kinds[';'] = TokenOpen, TokenClose, TokenComma, TokenSemicolon
	return kinds
}()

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
// Keywords are matched in any case.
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

func (r *TokenReader) leavesReadOnly(sql string, first Token) (string, Token) {
	switch {
	case first.IsWord(sql, "set"):
		t := r.Next()
		for t.IsWord(sql, "session", "local") {
			t = r.Next()
		}
		if t.IsWord(sql, "transaction", "characteristics") {
			return "it sets the modes of a transaction, and read write can make a transaction read-write", t
		}
		for _, parameter := range [...]string{"transaction_read_only", "default_transaction_read_only"} {
			if t.IsWord(sql, parameter) || isQuoted(sql, t, parameter) {
				return "it sets " + parameter + ", and off can make a transaction read-write", t
			}
		}
		return "", t
	case first.IsWord(sql, "rollback"):
		t := r.Next()
		if t.IsWord(sql, "work", "transaction") {
			t = r.Next()
		}
		if !t.IsWord(sql, "to") {
			return "it ends the transaction rather than roll back to a savepoint, and the statements after it run outside the read-only transaction", t
		}
		return "", t
	}
	return "", first
}

func isQuoted(sql string, t Token, name string) bool {
	return t.Kind == TokenQuoted && t.End-t.Start == len(name)+2 && sql[t.End-1] == '"' &&
		strings.EqualFold(sql[t.Start+1:t.End-1], name)
}
