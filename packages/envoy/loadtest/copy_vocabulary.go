package main

import (
	_ "embed"
	"strings"
	"unicode"
)

//go:embed copy_vocabulary.txt
var copyVocabularyText string

var copyServerVocabulary = func() map[string]bool {
	words := map[string]bool{}
	for _, word := range strings.Fields(copyVocabularyText) {
		words[word] = true
	}
	return words
}()

func copyWords(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}
