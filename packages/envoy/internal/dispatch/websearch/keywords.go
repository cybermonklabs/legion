package websearch

import (
	"strings"
	"unicode"
)

// keywordsMost is the longest a keyword query is, in words.
const keywordsMost = 6

// Keywords turns a person's question into the short keyword queries a keyword engine answers:
// the filler of a sentence dropped, what is left cut into queries of at most six words, and at
// most queries of them, the first holding the words the question opens with. A question that
// holds nothing but filler comes back as its own words, since a search of nothing finds nothing.
func Keywords(query string, queries int) []string {
	if queries < 1 {
		queries = 1
	}
	words := searchWords(query)
	kept := make([]string, 0, len(words))
	for _, word := range words {
		if !searchFiller[strings.ToLower(word)] {
			kept = append(kept, word)
		}
	}
	if len(kept) == 0 {
		kept = words
	}
	cut := make([]string, 0, queries)
	for len(kept) > 0 && len(cut) < queries {
		take := min(len(kept), keywordsMost)
		cut = append(cut, strings.Join(kept[:take], " "))
		kept = kept[take:]
	}
	return cut
}

func searchWords(query string) []string {
	fields := strings.FieldsFunc(query, func(r rune) bool {
		return unicode.IsSpace(r)
	})
	words := make([]string, 0, len(fields))
	for _, field := range fields {
		word := strings.Trim(field, `.,;:!?"'()[]{}<>`)
		if word != "" {
			words = append(words, word)
		}
	}
	return words
}

// searchFiller is the words a keyword engine gains nothing from: the articles, question words,
// pronouns, auxiliaries, prepositions and conjunctions a sentence carries and a page's keywords
// do not.
var searchFiller = map[string]bool{
	"a": true, "about": true, "an": true, "and": true, "any": true, "are": true, "as": true,
	"at": true, "be": true, "been": true, "being": true, "but": true, "by": true, "can": true,
	"could": true, "did": true, "do": true, "does": true, "for": true, "from": true, "had": true,
	"has": true, "have": true, "he": true, "her": true, "here": true, "his": true, "how": true,
	"i": true, "in": true, "into": true, "is": true, "it": true, "its": true, "may": true,
	"me": true, "might": true, "must": true, "my": true, "of": true, "on": true, "or": true,
	"our": true, "please": true, "shall": true, "she": true, "should": true, "so": true,
	"some": true, "than": true, "that": true, "the": true, "their": true, "them": true,
	"then": true, "there": true, "these": true, "they": true, "this": true, "those": true,
	"to": true, "was": true, "we": true, "were": true, "what": true, "when": true, "where": true,
	"which": true, "while": true, "who": true, "whom": true, "whose": true, "why": true,
	"will": true, "with": true, "would": true, "you": true, "your": true,
}
