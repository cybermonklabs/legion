package api

import (
	"math"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const searchRerankPassageCharacters = 1600

var (
	searchPlanNeeds = regexp.MustCompile(`needs[ \t]*=[ \t]*"[^"]*"`)
	searchPlanIssue = regexp.MustCompile(`issue[ \t]*=[ \t]*"[^"]*"`)
)

func withoutPlanBindings(text string) string {
	return searchPlanIssue.ReplaceAllString(searchPlanNeeds.ReplaceAllString(text, ""), "")
}

func eachRerankWord(text string, word func(string)) {
	lower := strings.ToLower(text)
	start := -1
	for i, r := range lower {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			if start < 0 {
				start = i
			}
		} else if start >= 0 {
			word(lower[start:i])
			start = -1
		}
	}
	if start >= 0 {
		word(lower[start:])
	}
}

func rerankTerms(query string) map[string]int {
	terms := map[string]int{}
	eachRerankWord(query, func(word string) {
		if _, found := terms[word]; !found {
			terms[word] = len(terms)
		}
	})
	return terms
}

func bestRerankPassage(terms map[string]int, passages []string) int {
	if len(passages) == 1 {
		return 0
	}
	counts := make([]int, len(passages)*len(terms))
	lengths := make([]int, len(passages))
	holding := make([]int, len(terms))
	total := 0
	for i, passage := range passages {
		row := counts[i*len(terms) : (i+1)*len(terms)]
		eachRerankWord(passage, func(word string) {
			lengths[i]++
			if t, found := terms[word]; found {
				row[t]++
			}
		})
		total += lengths[i]
		for t, n := range row {
			if n > 0 {
				holding[t]++
			}
		}
	}
	mean := max(float64(total)/float64(len(passages)), 1)
	best, most := 0, 0.0
	for i := range passages {
		score := 0.0
		for t, n := range counts[i*len(terms) : (i+1)*len(terms)] {
			if n == 0 {
				continue
			}
			idf := math.Log(1 + (float64(len(passages)-holding[t])+0.5)/(float64(holding[t])+0.5))
			score += idf * float64(n) * 2.2 / (float64(n) + 1.2*(0.25+0.75*float64(lengths[i])/mean))
		}
		if score > most {
			best, most = i, score
		}
	}
	return best
}

func rerankOpening(passages []string) string {
	n, length := 0, 0
	for n < len(passages) && length < searchRerankCharacters {
		length += utf8.RuneCountInString(passages[n]) + 1
		n++
	}
	return runePrefix(strings.Join(passages[:n], " "), searchRerankCharacters)
}

func rerankPassages(text string) []string {
	var passages []string
	held := ""
	flush := func() {
		if held != "" {
			passages = append(passages, held)
			held = ""
		}
	}
	add := func(paragraph string) {
		for utf8.RuneCountInString(paragraph) > searchRerankPassageCharacters {
			whole := runePrefix(paragraph, searchRerankPassageCharacters)
			cut := strings.LastIndexByte(whole, ' ')
			if cut < 0 || utf8.RuneCountInString(whole[:cut]) <= searchRerankPassageCharacters/2 {
				cut = len(whole)
			}
			flush()
			passages = append(passages, paragraph[:cut])
			paragraph = strings.TrimSpace(paragraph[cut:])
		}
		if paragraph == "" {
			return
		}
		if held != "" && utf8.RuneCountInString(held)+1+utf8.RuneCountInString(paragraph) > searchRerankPassageCharacters {
			flush()
		}
		if held != "" {
			held += " "
		}
		held += paragraph
	}
	var words []string
	for line := range strings.SplitSeq(text, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 && len(words) > 0 {
			add(strings.Join(words, " "))
			words = words[:0]
		}
		words = append(words, fields...)
	}
	add(strings.Join(words, " "))
	flush()
	if len(passages) == 0 {
		return []string{""}
	}
	return passages
}

func runePrefix(text string, n int) string {
	for i := range text {
		if n == 0 {
			return text[:i]
		}
		n--
	}
	return text
}
