package pgmigrate

import "github.com/sjawhar/envoy/pglex"

// TokenKind is the class of a token that WalkTokens visits.
type TokenKind int

const (
	// TokenSpace is whitespace.
	TokenSpace TokenKind = iota
	// TokenComment is a -- comment or a /* */ comment, nested as PostgreSQL nests them.
	TokenComment
	// TokenString is a plain, escape, bit, hex, Unicode or dollar-quoted string constant.
	TokenString
	// TokenQuotedName is a double-quoted identifier; its Token's Name is the name it denotes. A U&""
	// identifier, whose escapes WalkTokens does not decode, is TokenOther.
	TokenQuotedName
	// TokenWord is a keyword or an unquoted identifier.
	TokenWord
	// TokenOther is a number, a parameter, an operator or a punctuation character.
	TokenOther
)

// Token is one token of SQL text, read as PostgreSQL's scan.l reads it with
// standard_conforming_strings on: the text's [Start, End) bytes.
type Token struct {
	Kind       TokenKind
	Start, End int
	Name       string
}

// Identifier returns the name this token denotes, with unquoted names folded and all names
// truncated as PostgreSQL truncates them. It returns false for tokens that are not identifiers.
func (t Token) Identifier(text string) (string, bool) {
	switch t.Kind {
	case TokenWord:
		return pglex.TruncateIdentifier(downcaseIdentifier(text[t.Start:t.End])), true
	case TokenQuotedName:
		return pglex.TruncateIdentifier(t.Name), true
	}
	return "", false
}

// WalkTokens calls visit for each token of text in order, leaving string contents opaque.
// It returns -1 on success, or the byte offset of the first token that failed lexing.
// Tokens from a failed walk can be incomplete.
func WalkTokens(text string, visit func(Token)) int {
	return pglex.Lex(text, true, func(token pglex.Lexeme) {
		kind := TokenOther
		switch token.Kind {
		case pglex.Space:
			kind = TokenSpace
		case pglex.Comment:
			kind = TokenComment
		case pglex.String, pglex.DollarString:
			kind = TokenString
		case pglex.UnicodeEscape:
			if token.Start+2 < len(text) && text[token.Start+2] == '\'' {
				kind = TokenString
			}
		case pglex.QuotedIdentifier:
			kind = TokenQuotedName
		case pglex.Word:
			kind = TokenWord
		}
		visit(Token{Kind: kind, Start: token.Start, End: token.End, Name: token.Identifier})
	})
}
