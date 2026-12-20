package main

import (
	_ "embed"
	"strings"
	"unicode"
)

// copyVocabularyText is copyServerVocabulary's words, one a line, sorted.
// TestTheCopyKeepsEveryWordOfTheServersCode reads them from the server's code and fails naming
// each word the file lacks or holds beyond the code's.
//
//go:embed copy_vocabulary.txt
var copyVocabularyText string

// copyServerVocabulary is every word (copyWords) of the server's own values: the string constants
// of each package the Dispatch server imports from this module, and the JSON field names of their
// types. The id rule (scrubPrivateIDs) keeps such a word in a private row, since the server's code,
// which is public, holds it, and a reader compares the column with it.
var copyServerVocabulary = func() map[string]bool {
	words := map[string]bool{}
	for _, word := range strings.Fields(copyVocabularyText) {
		words[word] = true
	}
	return words
}()

// copyWords are the words of s: its runs of letters and digits.
func copyWords(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}
