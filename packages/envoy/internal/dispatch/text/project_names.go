package text

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// NamesProject says whether the words name a project by its key or by its name, in any case and
// as whole words: no letter or digit of any language stands right before or after it. The key at
// the head of an issue key, as in WEB-12, names that issue and not its project.
func NamesProject(words, key, name string) bool {
	lower := strings.ToLower(words)
	return holdsWord(lower, key) || holdsWord(lower, name)
}

func holdsWord(lower, word string) bool {
	word = strings.ToLower(strings.TrimSpace(word))
	for from := 0; word != ""; {
		at := strings.Index(lower[from:], word)
		if at < 0 {
			return false
		}
		at += from
		before, _ := utf8.DecodeLastRuneInString(lower[:at])
		rest := lower[at+len(word):]
		after, _ := utf8.DecodeRuneInString(rest)
		if !inWord(before) && !inWord(after) && !issueNumberAt(rest) {
			return true
		}
		from = at + 1
	}
	return false
}

func inWord(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsNumber(r)
}

func issueNumberAt(rest string) bool {
	return len(rest) > 1 && rest[0] == '-' && rest[1] >= '1' && rest[1] <= '9'
}
