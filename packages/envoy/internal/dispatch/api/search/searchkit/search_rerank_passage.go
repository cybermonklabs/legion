package searchkit

import (
	"math"
	"strings"
	"unicode"
	"unicode/utf8"
)

const SearchRerankPassageCharacters = 1600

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
	n, length := 0, -1
	for n < len(passages) && length < SearchRerankCharacters {
		length += utf8.RuneCountInString(passages[n]) + 1
		n++
	}
	return runePrefix(strings.Join(passages[:n], " "), SearchRerankCharacters)
}

func rerankPassages(text string) []string {
	var passages []string
	var held, paragraph strings.Builder
	heldCharacters := 0
	flush := func() {
		if heldCharacters > 0 {
			passages = append(passages, held.String())
			held.Reset()
			heldCharacters = 0
		}
	}
	add := func() {
		rest := paragraph.String()
		paragraph.Reset()
		for {
			whole := runePrefix(rest, SearchRerankPassageCharacters)
			if len(whole) == len(rest) {
				break
			}
			cut := strings.LastIndexByte(whole, ' ')
			if cut < 0 || utf8.RuneCountInString(whole[:cut]) <= SearchRerankPassageCharacters/2 {
				cut = len(whole)
			}
			flush()
			passages = append(passages, rest[:cut])
			rest = strings.TrimPrefix(rest[cut:], " ")
		}
		if rest == "" {
			return
		}
		characters := utf8.RuneCountInString(rest)
		if heldCharacters > 0 && heldCharacters+1+characters > SearchRerankPassageCharacters {
			flush()
		}
		if heldCharacters > 0 {
			held.WriteByte(' ')
			heldCharacters++
		}
		held.WriteString(rest)
		heldCharacters += characters
	}
	for line := range strings.SplitSeq(text, "\n") {
		blank := true
		for word := range strings.FieldsSeq(line) {
			blank = false
			if paragraph.Len() > 0 {
				paragraph.WriteByte(' ')
			}
			paragraph.WriteString(word)
		}
		if blank && paragraph.Len() > 0 {
			add()
		}
	}
	add()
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
