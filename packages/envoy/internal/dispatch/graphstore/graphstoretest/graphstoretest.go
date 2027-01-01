package graphstoretest

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

func BaseAttributes() []string { return []string{"visibility", "state", "project", "parties"} }

func NodeStates() []string { return []string{"live", "gone", "proposed", "settled", "overtaken"} }

func NamesAsAWord(text string, names ...string) bool {
	for _, name := range names {
		if wordEnd(text, name, 0) < 0 {
			return false
		}
	}
	return true
}

func NamesInOrder(text string, names ...string) bool {
	from := 0
	for _, name := range names {
		from = wordEnd(text, name, from)
		if from < 0 {
			return false
		}
	}
	return true
}

const wordTrim = "\"'`()[]:;."

func wordEnd(text, name string, from int) int {
	first, _ := utf8.DecodeRuneInString(name)
	last, _ := utf8.DecodeLastRuneInString(name)
	for name != "" {
		found := strings.Index(text[from:], name)
		if found < 0 {
			return -1
		}
		start, end := from+found, from+found+len(name)
		if (wordEdge(first) || boundBefore(text[:start])) && (wordEdge(last) || boundAfter(text[end:])) {
			return end
		}
		from = start + 1
	}
	return -1
}

func wordEdge(r rune) bool { return wordSeparator(r) || strings.ContainsRune(wordTrim, r) }

func wordSeparator(r rune) bool { return unicode.IsSpace(r) || r == ',' }

func boundBefore(text string) bool {
	text = strings.TrimRight(text, wordTrim)
	r, _ := utf8.DecodeLastRuneInString(text)
	return text == "" || wordSeparator(r)
}

func boundAfter(text string) bool {
	text = strings.TrimLeft(text, wordTrim)
	r, _ := utf8.DecodeRuneInString(text)
	return text == "" || wordSeparator(r)
}
