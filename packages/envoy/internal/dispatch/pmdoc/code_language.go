package pmdoc

import "strings"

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
