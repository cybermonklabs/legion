package asof

// TokenKind is how the statement scanner groups a span of SQL text.
type TokenKind = tokenKind

const (
	End       = tokenEnd
	Word      = tokenWord
	Quoted    = tokenQuoted
	Literal   = tokenString
	Open      = tokenOpen
	Close     = tokenClose
	Comma     = tokenComma
	Semicolon = tokenSemicolon
	Other     = tokenOther
)

// Token names the span [Start, End) in the source. A matching pair of parentheses has the
// same Depth; the tokens inside have a greater Depth.
type Token struct {
	Kind              TokenKind
	Start, End, Depth int
}

// TokenIterator reads tokens without looking for shadowed tables.
type TokenIterator struct{ scan scanner }

// Tokens starts a token reading of sql. The scanner skips whitespace and comments.
func Tokens(sql string) TokenIterator { return TokenIterator{scan: scanner{sql: sql}} }

// Next returns the next token, or one of kind End when the text is exhausted.
func (it *TokenIterator) Next() Token {
	t := it.scan.next()
	return Token{Kind: t.kind, Start: t.start, End: t.end, Depth: t.depth}
}

// Complete reports whether the reading ended outside quotes, comments and parentheses and
// contained no Unicode-escaped identifiers. Call it after Next reports End.
func (it *TokenIterator) Complete() bool {
	return !it.scan.incomplete && it.scan.depth == 0 && !it.scan.unicodeIdentifier
}

// LeavesReadOnly gives the reason a statement can change a transaction's mode or end it, or
// an empty string if it finds no such statement. It uses the same rules as Bind.
func LeavesReadOnly(sql string) string {
	scan := scanner{sql: sql}
	first := true
	for t := scan.next(); t.kind != tokenEnd; t = scan.next() {
		if t.depth == 0 && t.kind == tokenSemicolon {
			first = true
			continue
		}
		if first {
			rest := scan
			if reason := rest.leavesReadOnly(t); reason != "" {
				return reason
			}
			first = false
		}
	}
	return ""
}
