package asof

type TokenKind = tokenKind

const (
	End       = tokenEnd
	Word      = tokenWord
	Quoted    = tokenQuoted
	Open      = tokenOpen
	Close     = tokenClose
	Comma     = tokenComma
	Semicolon = tokenSemicolon
)

type Token struct {
	Kind              TokenKind
	Start, End, Depth int
}

type TokenIterator struct{ scan scanner }

func Tokens(sql string) TokenIterator { return TokenIterator{scan: scanner{sql: sql}} }

func (it *TokenIterator) Next() Token {
	t := it.scan.next()
	return Token{Kind: t.kind, Start: t.start, End: t.end, Depth: t.depth}
}

func (it *TokenIterator) Complete() bool {
	return !it.scan.incomplete && it.scan.depth == 0 && !it.scan.unicodeIdentifier
}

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
