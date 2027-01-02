package specform

import (
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/sentence"
	"github.com/sjawhar/envoy/internal/dispatch/specform/ste"
)

const ruleStopNoSpace Rule = "stop-no-space"

var addressStart = wordRegexp(`(?i)^(?:[a-z][a-z0-9+.-]*://|www\.)`)

type judgedSentence struct {
	words      []string
	start, end int
}

func sentencesOf(line string) []judgedSentence {
	var sentences []judgedSentence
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
		sentences = append(sentences, judgedSentence{words: texts, start: from, end: end})
		from = end
	}
	for _, words := range ste.Words(line) {
		start := 0
		for index, word := range words {
			if sentence.Ends(word.Text) {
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

func (s judgedSentence) stopsWithNoSpace() []string {
	var found []string
	for _, word := range s.words {
		if !isAddress(word) && joinedStop(word) {
			found = append(found, word)
		}
	}
	return found
}

func isAddress(word string) bool {
	return addressStart.MatchString(strings.TrimLeft(word, sentence.OpeningMarks))
}

func stopNoSpaceBreak(word string) broken {
	return broken{rule: ruleStopNoSpace,
		detail: fmt.Sprintf("a stop in %q has no space after it, so Dispatch cannot find the end of the sentence", word)}
}

func joinedStop(word string) bool {
	return !sentence.IsInitialism(word) && len(joinedStops(word)) > 0
}

func joinedStops(word string) []int {
	var places []int
	afterLetter := false
	for index, letter := range word {
		if !sentence.IsStop(letter) || !afterLetter {
			afterLetter = afterLetter || isLetterOrDigit(letter)
			continue
		}
		rest := word[index+utf8.RuneLen(letter):]
		marks := len(rest) - len(strings.TrimLeft(rest, sentence.ClosingMarks))
		if next, _ := utf8.DecodeRuneInString(rest[marks:]); unicode.IsUpper(next) {
			places = append(places, index+utf8.RuneLen(letter)+marks)
		}
	}
	return places
}

func isLetterOrDigit(letter rune) bool {
	return unicode.IsLetter(letter) || unicode.IsDigit(letter)
}
