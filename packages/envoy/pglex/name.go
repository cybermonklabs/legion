package pglex

// Name returns the name a Word or QuotedIdentifier token of text denotes, an unquoted name folded
// to lower case and every name truncated as PostgreSQL truncates it. It returns false for any
// other token, among them a U&"" identifier, whose escapes Lex does not decode.
func (l Lexeme) Name(text string) (string, bool) {
	switch l.Kind {
	case sqlWord:
		return TruncateIdentifier(DowncaseIdentifier(text[l.Start:l.End])), true
	case sqlQuotedIdentifier:
		return TruncateIdentifier(l.Identifier), true
	}
	return "", false
}

// DowncaseIdentifier folds the ASCII capitals of an unquoted name to lower case, as PostgreSQL
// folds them, and leaves every other byte as it is.
func DowncaseIdentifier(word string) string {
	var lowered []byte
	for i := range len(word) {
		if c := word[i]; 'A' <= c && c <= 'Z' {
			if lowered == nil {
				lowered = []byte(word)
			}
			lowered[i] = c + ('a' - 'A')
		}
	}
	if lowered == nil {
		return word
	}
	return string(lowered)
}
