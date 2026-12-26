package pmdoc

import "strings"

// spelledLanguage is a code block's language as its opening fence's info string writes it, under a
// fence of fence's character, so that both readers, which take the info string's first word and
// decode its escapes and character references (decodeLanguages, decodeMarkdownText), read it
// back: each character no info string holds as written is written by languageCharacterSpelling,
// and every other as it stands. A language that reads back as written keeps its bytes, an inner
// tab among them (Go reads it back; the browser's engine reads the word before it).
func spelledLanguage(language string, fence byte) string {
	var written strings.Builder
	from := 0
	for index := range len(language) {
		spelling := languageCharacterSpelling(language, index, fence)
		if spelling == "" {
			continue
		}
		if written.Len() == 0 {
			written.Grow(len(language) + 8)
		}
		written.WriteString(language[from:index])
		written.WriteString(spelling)
		from = index + 1
	}
	if from == 0 {
		return language
	}
	written.WriteString(language[from:])
	return written.String()
}

// languageCharacterSpelling is how the language character at index is written in an info string
// under a fence of fence's character, or "" where it is written as it stands: a line feed, a
// carriage return and a space, each of which ends the language or the line, and a tab at either
// end, which the info string's trim drops, as their references; a backslash that would escape what
// is written after it, an ampersand that would open a character reference, and a leading tilde
// under a tilde fence, which would lengthen the fence, each behind a backslash.
func languageCharacterSpelling(language string, index int, fence byte) string {
	switch char := language[index]; {
	case char == '\n' || char == '\r' || char == ' ':
		return numericEntity(rune(char))
	case char == '\t' && (index == 0 || index == len(language)-1):
		return numericEntity('\t')
	case char == '\\':
		if next := index + 1; next < len(language) && (isASCIIPunctuation(language[next]) || languageCharacterSpelling(language, next, fence) != "") {
			return `\\`
		}
	case char == '&':
		if _, _, ok := characterReferenceAt(language, index); ok {
			return `\&`
		}
	case char == '~' && index == 0 && fence == '~':
		return `\~`
	}
	return ""
}
