package specform

import (
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/specform/ste"
)

const ruleStopNoSpace Rule = "stop-no-space"

const closingMarks = "\"'\u201d\u2019)]"

const openingMarks = "\"'\u201c\u2018(["

var initialism = wordRegexp(`^(?:\pL\.){2,}$`)

var addressStart = wordRegexp(`(?i)^(?:[a-z][a-z0-9+.-]*://|www\.)`)

type sentence struct {
	words      []string
	start, end int
}

func sentencesOf(line string) []sentence {
	var sentences []sentence
	from := 0
	keep := func(words []ste.Word) {
		if !slices.ContainsFunc(words, func(word ste.Word) bool { return hasLetter(word.Text) }) {
			return
		}
		texts := make([]string, len(words))
		for index, word := range words {
			texts[index] = word.Text
		}
		end := words[len(words)-1].End
		sentences = append(sentences, sentence{words: texts, start: from, end: end})
		from = end
	}
	for _, words := range ste.Words(line) {
		start := 0
		for index, word := range words {
			if endsSentence(word.Text) {
				keep(words[start : index+1])
				start = index + 1
			}
		}
		if start < len(words) {
			keep(words[start:])
		}
	}
	if len(sentences) > 0 {
		sentences[len(sentences)-1].end = len(line)
	}
	return sentences
}

func (s sentence) stopsWithNoSpace() []string {
	var found []string
	for _, word := range s.words {
		if !isAddress(word) && joinedStop(word) {
			found = append(found, word)
		}
	}
	return found
}

func isAddress(word string) bool {
	return addressStart.MatchString(strings.TrimLeft(word, openingMarks))
}

func stopNoSpaceBreak(word string) broken {
	return broken{rule: ruleStopNoSpace,
		detail: fmt.Sprintf("a stop in %q has no space after it, so Dispatch cannot find the end of the sentence", word)}
}

func endsSentence(word string) bool {
	last, _ := utf8.DecodeLastRuneInString(strings.TrimRight(word, closingMarks))
	return isStop(last) && !isInitialism(word)
}

func joinedStop(word string) bool {
	return !isInitialism(word) && len(joinedStops(word)) > 0
}

func joinedStops(word string) []int {
	var places []int
	afterLetter := false
	for index, letter := range word {
		if !isStop(letter) || !afterLetter {
			afterLetter = afterLetter || isLetterOrDigit(letter)
			continue
		}
		rest := word[index+utf8.RuneLen(letter):]
		marks := len(rest) - len(strings.TrimLeft(rest, closingMarks))
		if next, _ := utf8.DecodeRuneInString(rest[marks:]); unicode.IsUpper(next) {
			places = append(places, index+utf8.RuneLen(letter)+marks)
		}
	}
	return places
}

func isInitialism(word string) bool {
	return initialism.MatchString(strings.TrimRight(strings.TrimLeft(word, openingMarks), closingMarks+",:;"))
}

func isStop(letter rune) bool {
	return letter == '.' || letter == '!' || letter == '?'
}

func isLetterOrDigit(letter rune) bool {
	return unicode.IsLetter(letter) || unicode.IsDigit(letter)
}
