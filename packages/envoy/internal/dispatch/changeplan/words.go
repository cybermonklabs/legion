package changeplan

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

var (
	keyPattern    = regexp.MustCompile(`\b` + text.WrittenProjectShape + `-` + text.WrittenNumberShape + `\b`)
	quotePattern  = regexp.MustCompile("[\"“”`]([^\"“”`]{2,300})[\"“”`]|(?:^|[\\s(])['‘]([^'‘’]{2,300})['’](?:$|[\\s,.;)])")
	labelPattern  = regexp.MustCompile(`[\p{L}\p{N}][\p{L}\p{N}_:/.-]*`)
	fileSaid      = regexp.MustCompile(`(?i)^\s*file\s*:`)
	newSaid       = regexp.MustCompile(`(?i)\bnew (?:sub-?)?(?:issue|bug|task)s?\b`)
	labelSaid     = regexp.MustCompile(`(?i)\b(?:label|tag)`)
	titleStart    = regexp.MustCompile(`(?i)\b(?:to|as)\b|:`)
	clauseStart   = regexp.MustCompile(`(?i)[.,;]\s|\s(?:and|then)\s`)
	isoDate       = regexp.MustCompile(`\b20[0-9]{2}-[01][0-9]-[0-3][0-9]\b`)
	monthDate     = regexp.MustCompile(`(?i)\b(?:(jan|feb|mar|apr|may|jun|jul|aug|sep|oct|nov|dec)[a-z]*\.? ([0-3]?[0-9])|([0-3]?[0-9]) (jan|feb|mar|apr|may|jun|jul|aug|sep|oct|nov|dec)[a-z]*\.?)(?:,? (20[0-9]{2}))?\b`)
	relativeSpan  = regexp.MustCompile(`(?i)\bin (a|an|one|two|three|four|[0-9]{1,3}) (day|week|month)s?\b`)
	spelledNumber = map[string]int{"a": 1, "an": 1, "one": 1, "two": 2, "three": 3, "four": 4}
	monthNames    = []string{"jan", "feb", "mar", "apr", "may", "jun", "jul", "aug", "sep", "oct", "nov", "dec"}
	issueNoun     = regexp.MustCompile(`^(?:sub-?issues?|issues?|bugs?|tasks?|tickets?|follow-?ups?|child|children|stor(?:y|ies)|epics?|chores?|parts?)$`)
	childrenNoun  = regexp.MustCompile(`^(?:sub-?issues|children)$`)
	creating      = []string{"create", "file", "log", "open", "add", "raise", "write", "report", "make", "draft", "record", "track", "note", "capture", "jot"}
	counting      = []string{"a", "an", "another", "one", "two", "three", "four", "five", "some"}
	pointing      = []string{"this", "it", "that", "them", "these", "those", "here"}
	recasting     = []string{"make", "mark", "turn", "set", "call"}
)

func asksForNew(words string) bool {
	var tokens []string
	for _, token := range strings.FieldsFunc(strings.ToLower(words), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune("-'’", r)
	}) {
		if token = strings.Trim(token, "'’"); token != "" {
			tokens = append(tokens, token)
		}
	}
	key := func(token string) bool { return keyPattern.FindString(token) == token }
	owner := func(token string) (string, bool) {
		for _, mark := range []string{"'s", "’s"} {
			if named, owns := strings.CutSuffix(token, mark); owns && key(named) {
				return named, true
			}
		}
		return token, false
	}
	refers := func(at int) bool {
		if at < 0 || at >= len(tokens) {
			return false
		}
		token, _ := owner(tokens[at])
		return key(token) || slices.Contains(pointing, token)
	}
	noun := func(at int, pattern *regexp.Regexp) bool {
		return slices.ContainsFunc(tokens[at+1:min(len(tokens), at+4)], pattern.MatchString)
	}
	for at, token := range tokens {
		switch {
		case token == "new", strings.HasPrefix(token, "split"):
			return true
		case slices.Contains(creating, token) && at+1 < len(tokens):
			if _, owns := owner(tokens[at+1]); !refers(at+1) || owns && noun(at+1, issueNoun) && !(slices.Contains(recasting, token) && noun(at+1, childrenNoun)) {
				return true
			}
		case slices.Contains(counting, token) && !(refers(at-1) && at >= 2 && slices.Contains(recasting, tokens[at-2])) && noun(at, issueNoun):
			return true
		}
	}
	return false
}

func sharedWords(asked, held string) int {
	stems := func(words string) map[string]bool {
		found := map[string]bool{}
		for _, word := range strings.FieldsFunc(strings.ToLower(words), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
			if word = strings.TrimSuffix(word, "s"); len(word) > 2 {
				found[word] = true
			}
		}
		return found
	}
	shared, holds := 0, stems(held)
	for word := range stems(asked) {
		if holds[word] {
			shared++
		}
	}
	return shared
}

func issueKeys(words string) []string {
	var keys []string
	for _, found := range keyPattern.FindAllString(words, -1) {
		if key, ok := text.WrittenIssueKey(found); ok && !slices.Contains(keys, key) {
			keys = append(keys, key)
		}
	}
	return keys
}

func knownKeys(keys, projects []string) []string {
	return slices.DeleteFunc(slices.Clone(keys), func(key string) bool {
		project, _, _ := strings.Cut(key, "-")
		return !slices.ContainsFunc(projects, func(known string) bool {
			held, _, _ := strings.Cut(known, " ")
			return strings.EqualFold(held, project)
		})
	})
}

func quoted(words string) []string {
	var spans []string
	for _, found := range quotePattern.FindAllStringSubmatch(words, -1) {
		if span := strings.TrimSpace(found[1] + found[2]); span != "" && !slices.Contains(spans, span) {
			spans = append(spans, span)
		}
	}
	return spans
}

func newTitles(words string) []string {
	if spans := quoted(words); len(spans) != 0 {
		return spans
	}
	var spans []string
	add := func(span string) {
		span = strings.TrimSpace(strings.TrimRight(strings.TrimSpace(span), ".,;"))
		if span != "" && len(spans) < 12 && !slices.Contains(spans, span) {
			spans = append(spans, span)
		}
	}
	for _, start := range titleStart.FindAllStringIndex(words, -1) {
		rest, _, _ := strings.Cut(words[start[1]:], "\n")
		add(rest)
		for _, end := range clauseStart.FindAllStringIndex(rest, -1) {
			add(rest[:end[0]])
		}
	}
	return spans
}

func labelWords(words string) []string {
	bare := keyPattern.ReplaceAllStringFunc(words, func(found string) string {
		if _, isKey := text.WrittenIssueKey(found); isKey {
			return " "
		}
		return found
	})
	var found []string
	for _, word := range labelPattern.FindAllString(bare, -1) {
		word = strings.TrimRight(word, ".:/-_")
		if len(word) > 1 && len(word) <= 40 && !slices.Contains(found, word) {
			found = append(found, word)
		}
	}
	return found[:min(len(found), 60)]
}

func dates(words string, now time.Time) []string {
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	var found []string
	add := func(at time.Time) {
		if text := at.Format(time.DateOnly); !slices.Contains(found, text) {
			found = append(found, text)
		}
	}
	for _, text := range isoDate.FindAllString(words, -1) {
		if at, err := time.Parse(time.DateOnly, text); err == nil {
			add(at)
		}
	}
	for _, match := range monthDate.FindAllStringSubmatch(words, -1) {
		name, number := match[1]+match[4], match[2]+match[3]
		month := slices.Index(monthNames, strings.ToLower(name)) + 1
		date, _ := strconv.Atoi(number)
		year, stated := day.Year(), match[5] != ""
		if stated {
			year, _ = strconv.Atoi(match[5])
		}
		at := time.Date(year, time.Month(month), date, 0, 0, 0, 0, time.UTC)
		if at.Day() != date {
			continue
		}
		if !stated && at.Before(day) {
			at = at.AddDate(1, 0, 0)
		}
		add(at)
	}
	for _, match := range relativeSpan.FindAllStringSubmatch(words, -1) {
		count, known := spelledNumber[strings.ToLower(match[1])]
		if !known {
			count, _ = strconv.Atoi(match[1])
		}
		switch strings.ToLower(match[2]) {
		case "day":
			add(day.AddDate(0, 0, count))
		case "week":
			add(day.AddDate(0, 0, 7*count))
		default:
			add(day.AddDate(0, count, 0))
		}
	}
	lower := strings.ToLower(words)
	if strings.Contains(lower, "today") {
		add(day)
	}
	if strings.Contains(lower, "tomorrow") {
		add(day.AddDate(0, 0, 1))
	}
	for ahead := 1; ahead <= 7; ahead++ {
		if at := day.AddDate(0, 0, ahead); strings.Contains(lower, strings.ToLower(at.Weekday().String())) {
			add(at)
			add(at.AddDate(0, 0, 7))
		}
	}
	if strings.Contains(lower, "month") {
		add(time.Date(day.Year(), day.Month()+1, 0, 0, 0, 0, 0, time.UTC))
	}
	if strings.Contains(lower, "week") {
		friday := (int(time.Friday) - int(day.Weekday()) + 7) % 7
		add(day.AddDate(0, 0, friday))
		add(day.AddDate(0, 0, friday+7))
	}
	return found
}

func nearWord(words, name string) bool {
	fold := func(text string) string {
		return strings.TrimSuffix(strings.Map(func(r rune) rune {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				return unicode.ToLower(r)
			}
			return -1
		}, text), "s")
	}
	want := fold(name)
	return want != "" && slices.ContainsFunc(labelWords(words), func(word string) bool { return fold(word) == want })
}

func joined(keys []string) string {
	switch len(keys) {
	case 0:
		return "it"
	case 1:
		return keys[0]
	case 2, 3:
		return strings.Join(keys[:len(keys)-1], ", ") + " and " + keys[len(keys)-1]
	default:
		return fmt.Sprintf("%s, %s and %d more", keys[0], keys[1], len(keys)-2)
	}
}

const (
	selectedUnseenStart = "Left out: "
	selectedUnseenEnd   = ", which you selected and I cannot find"
)

func selectedUnseenNote(keys []string) string {
	return selectedUnseenStart + joined(keys) + selectedUnseenEnd
}

// SelectedUnseen returns the keys that words names when words is the note on the ticked issues of a request
// that the person cannot read. It names no more than the keys: a word of any other text answers false.
func SelectedUnseen(words string) ([]string, bool) {
	listed, started := strings.CutPrefix(words, selectedUnseenStart)
	listed, ended := strings.CutSuffix(listed, selectedUnseenEnd)
	keys := keyPattern.FindAllString(listed, -1)
	if !started || !ended || len(keys) == 0 {
		return nil, false
	}
	if listed == joined(keys) {
		return keys, true
	}
	more, cut := strings.CutPrefix(listed, strings.Join(keys, ", ")+" and ")
	more, counted := strings.CutSuffix(more, " more")
	if n, err := strconv.Atoi(more); len(keys) != 2 || !cut || !counted || err != nil || n < 2 || strconv.Itoa(n) != more {
		return nil, false
	}
	return keys, true
}

func listed(names []string) string {
	last := len(names) - 1
	if last == 0 {
		return names[0]
	}
	return strings.Join(names[:last], ", ") + " and " + names[last]
}

func counted(count int, noun string) string {
	if count == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", count, noun)
}

type answers map[string]agentloop.Decision

func (a answers) yes(id string) bool { return a[id].Noul > likely }

func (a answers) named(prefix string, words []string) []string {
	var sure []string
	best, next, first := 0.0, 0.0, ""
	for _, word := range words {
		likelihood := a[prefix+word].Noul
		if likelihood > likely {
			sure = append(sure, word)
		}
		if likelihood > best {
			best, next, first = likelihood, best, word
		} else if likelihood > next {
			next = likelihood
		}
	}
	if len(sure) == 0 && best > 0.2 && best > 1.5*next {
		return []string{first}
	}
	return sure
}

func (a answers) pick(id string) string { return a[id].Choice }

func noul(format string, args ...any) agentloop.Question {
	return agentloop.Question{Type: "noul", Instructions: fmt.Sprintf(format, args...)}
}

func choice(options map[string]string, format string, args ...any) agentloop.Question {
	return agentloop.Question{Type: "choice", Instructions: fmt.Sprintf(format, args...), Criteria: encoded(options)}
}
