package changeplan

import (
	"bytes"
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

var (
	digitsPattern  = regexp.MustCompile(`[0-9]+`)
	lettersPattern = regexp.MustCompile(`\p{L}+`)
	addressPattern = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)+`)
	handlePattern  = regexp.MustCompile(`(?:^|[^A-Za-z0-9._%+-])@([A-Za-z0-9](?:[A-Za-z0-9_.-]*[A-Za-z0-9])?)`)
	namePattern    = regexp.MustCompile(`(?:^|[^\p{L}\p{N}])(\p{Lu}\p{Ll}+(?:['’-]\p{L}+)*)`)
	listMarker     = regexp.MustCompile(`^\s*(?:[-*+]|[0-9]+[.)])$`)

	numberWords = map[string]string{"two": "2", "three": "3", "four": "4", "five": "5", "six": "6", "seven": "7",
		"eight": "8", "nine": "9", "ten": "10", "eleven": "11", "twelve": "12", "thirteen": "13", "fourteen": "14",
		"fifteen": "15", "sixteen": "16", "seventeen": "17", "eighteen": "18", "nineteen": "19", "twenty": "20",
		"thirty": "30", "forty": "40", "fifty": "50", "sixty": "60", "seventy": "70", "eighty": "80", "ninety": "90",
		"hundred": "100", "thousand": "1000", "million": "1000000", "billion": "1000000000", "dozen": "12"}
	dayWords = []string{"monday", "tuesday", "wednesday", "thursday", "friday", "saturday", "sunday",
		"today", "tonight", "tomorrow", "yesterday"}
	monthWords = []string{"january", "february", "march", "april", "may", "june", "july", "august", "september",
		"october", "november", "december"}
)

// unsaid lists the facts in written that said does not give: issue keys, numbers, days and months,
// email addresses, handles, and capitalised names inside a sentence. Words count as given in any case.
func unsaid(written, said string) []string {
	var missing []string
	add := func(fact string) {
		if !slices.Contains(missing, fact) {
			missing = append(missing, fact)
		}
	}
	keys := issueKeys(said)
	for _, key := range issueKeys(written) {
		if !slices.Contains(keys, key) {
			add(key)
		}
	}
	words := map[string]bool{}
	for _, word := range lettersPattern.FindAllString(said, -1) {
		words[strings.ToLower(word)] = true
	}
	numbers := map[string]bool{}
	for _, digits := range digitsPattern.FindAllString(said, -1) {
		numbers[plainNumber(digits)] = true
	}
	for word, digits := range numberWords {
		if words[word] {
			numbers[digits] = true
		}
	}
	for _, digits := range digitsPattern.FindAllString(written, -1) {
		if !numbers[plainNumber(digits)] {
			add(digits)
		}
	}
	for _, word := range lettersPattern.FindAllString(written, -1) {
		folded := strings.ToLower(word)
		if words[folded] {
			continue
		}
		digits, counted := numberWords[folded]
		first, _ := utf8.DecodeRuneInString(word)
		if (counted && !numbers[digits]) || slices.Contains(dayWords, folded) || (unicode.IsUpper(first) && slices.Contains(monthWords, folded)) {
			add(word)
		}
	}
	lower := strings.ToLower(said)
	for _, address := range addressPattern.FindAllString(written, -1) {
		if !strings.Contains(lower, strings.ToLower(address)) {
			add(address)
		}
	}
	for _, found := range handlePattern.FindAllStringSubmatch(written, -1) {
		if handle := strings.ToLower(found[1]); !strings.Contains(lower, "@"+handle) && !words[handle] {
			add("@" + found[1])
		}
	}
	for _, at := range namePattern.FindAllStringSubmatchIndex(written, -1) {
		name := written[at[2]:at[3]]
		if !sentenceStart(written, at[2]) && slices.ContainsFunc(lettersPattern.FindAllString(name, -1), func(part string) bool { return !words[strings.ToLower(part)] }) {
			add(name)
		}
	}
	return missing
}

func plainNumber(digits string) string {
	if trimmed := strings.TrimLeft(digits, "0"); trimmed != "" {
		return trimmed
	}
	return "0"
}

func sentenceStart(written string, at int) bool {
	before := strings.TrimRightFunc(written[:at], func(r rune) bool {
		return (unicode.IsSpace(r) && r != '\n') || strings.ContainsRune("*_\"'“”‘’([>#`", r)
	})
	if before == "" {
		return true
	}
	if last, _ := utf8.DecodeLastRuneInString(before); strings.ContainsRune(".!?:;\n", last) {
		return true
	}
	return listMarker.MatchString(before[strings.LastIndex(before, "\n")+1:])
}

func plainJSON(value any) string {
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(value)
	return out.String()
}
