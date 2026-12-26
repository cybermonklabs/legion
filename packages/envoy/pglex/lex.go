// Package pglex reads PostgreSQL tokens without a connection or a SQL parser.
package pglex

import "strings"

// Kind distinguishes tokens the PostgreSQL scanner treats differently.
type Kind int

const (
	sqlSpace Kind = iota
	sqlComment
	sqlString
	sqlDollarString
	sqlUnicodeEscape
	sqlQuotedIdentifier
	sqlWord
	sqlNumber
	sqlParam
	sqlOther
)

// Kinds returned by Lex and Scan.
const (
	Space            = sqlSpace
	Comment          = sqlComment
	String           = sqlString
	DollarString     = sqlDollarString
	UnicodeEscape    = sqlUnicodeEscape
	QuotedIdentifier = sqlQuotedIdentifier
	Word             = sqlWord
	Number           = sqlNumber
	Param            = sqlParam
	Other            = sqlOther
)

// Opaque reports whether the token can hide SQL text.
func (k Kind) Opaque() bool {
	switch k {
	case sqlString, sqlDollarString, sqlUnicodeEscape, sqlComment:
		return true
	}
	return false
}

// Lexeme holds its kind, half-open byte range, and decoded quoted identifier if present.
type Lexeme struct {
	Kind       Kind
	Start, End int
	Identifier string
}

// Lex visits tokens and returns the byte offset of the first lexical failure, or -1.
func Lex(text string, standardConformingStrings bool, visit func(Lexeme)) int {
	return lexSQL(text, standardConformingStrings, visit, nil)
}

// SQLTokenKind distinguishes words, quoted identifiers, literals, comments, whitespace and
// other SQL tokens. Quoted identifiers are not keywords.
type SQLTokenKind = Kind

// SQL token kinds preserve the distinctions made by PostgreSQL's lexer.
const (
	SQLSpace            = sqlSpace
	SQLComment          = sqlComment
	SQLString           = sqlString
	SQLDollarString     = sqlDollarString
	SQLUnicodeEscape    = sqlUnicodeEscape
	SQLQuotedIdentifier = sqlQuotedIdentifier
	SQLWord             = sqlWord
	SQLNumber           = sqlNumber
	SQLParam            = sqlParam
	SQLOther            = sqlOther
)

// SQLToken holds a token's kind and its original text, which shares text's storage in ScanTokens.
type SQLToken struct {
	Kind SQLTokenKind
	Text string
}

// ScanTokens visits text's tokens in order, under the given standard_conforming_strings setting,
// and reports whether lexical analysis succeeded. A false result can follow visits to tokens of
// malformed text. It does not validate SQL grammar.
func ScanTokens(text string, standardConformingStrings bool, visit func(SQLToken)) bool {
	return Lex(text, standardConformingStrings, func(token Lexeme) {
		visit(SQLToken{Kind: token.Kind, Text: text[token.Start:token.End]})
	}) < 0
}

// Scan visits tokens in standard-conforming mode until visit returns an error.
// Its return value is the visitor's error, not a lexical validity result.
func Scan(text string, visit func(Lexeme) error) error {
	var failure error
	lexSQL(text, true, func(token Lexeme) {
		if failure == nil {
			failure = visit(token)
		}
	}, nil)
	return failure
}

// WithoutComments replaces comment bytes with spaces, preserving line breaks and offsets.
func WithoutComments(text string) string {
	out := []byte(text)
	blankComments(text, out, 0, false)
	return string(out)
}

func blankComments(text string, out []byte, at int, body bool) {
	lexSQL(text, true, func(token Lexeme) {
		switch token.Kind {
		case sqlComment:
			for i := token.Start; i < token.End; i++ {
				if c := text[i]; c != '\n' && c != '\r' {
					out[at+i] = ' '
				}
			}
		case sqlDollarString:
			if body {
				return
			}
			quoted := text[token.Start:token.End]
			tag := quoted[:strings.IndexByte(quoted[1:], '$')+2]
			inner := quoted[len(tag):]
			if len(inner) >= len(tag) && strings.HasSuffix(inner, tag) {
				inner = inner[:len(inner)-len(tag)]
			}
			blankComments(inner, out, at+token.Start+len(tag), true)
		}
	}, nil)
}

// Statements splits text at semicolons outside comments and quoted text.
func Statements(text string) []string {
	blanked := WithoutComments(text)
	var statements []string
	from := 0
	cut := func(to int) {
		if statement := strings.TrimSpace(blanked[from:to]); statement != "" {
			statements = append(statements, statement)
		}
	}
	lexSQL(text, true, func(token Lexeme) {
		if token.Kind == sqlOther && text[token.Start:token.End] == ";" {
			cut(token.Start)
			from = token.End
		}
	}, nil)
	cut(len(text))
	return statements
}

func isDigit(c byte) bool { return '0' <= c && c <= '9' }

func isIdentStart(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || c == '_' || c >= 0x80
}

// IsIdentContinuation reports whether a byte can follow the first byte of an identifier.
func IsIdentContinuation(c byte) bool { return isIdentStart(c) || isDigit(c) || c == '$' }

// TruncateIdentifier clips an identifier to PostgreSQL's limit without splitting a UTF-8 character.
func TruncateIdentifier(name string) string {
	if len(name) < namedatalen {
		return name
	}
	clipped := 0
	for {
		n := utf8CharLength(name[clipped])
		if clipped+n > namedatalen-1 {
			return name[:clipped]
		}
		clipped += n
	}
}

func utf8CharLength(c byte) int {
	switch {
	case c&0x80 == 0:
		return 1
	case c&0xe0 == 0xc0:
		return 2
	case c&0xf0 == 0xe0:
		return 3
	case c&0xf8 == 0xf0:
		return 4
	}
	return 1
}
