package text

import (
	"regexp"
	"strings"
)

// HoldsWord says whether words hold word, trimmed, as a whole word: no letter or digit stands
// beside it. It compares the case of each as given.
func HoldsWord(words, word string) bool {
	word = strings.TrimSpace(word)
	return word != "" && strings.Contains(words, word) &&
		regexp.MustCompile(`(^|[^\pL\pN])`+regexp.QuoteMeta(word)+`($|[^\pL\pN])`).MatchString(words)
}
