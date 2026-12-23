package goingjudge

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
)

type createSlot struct {
	ID      string `json:"id"`
	Subject string `json:"subject"`
	Title   string `json:"literal_title,omitempty"`
	Draft   bool   `json:"draft_title,omitempty"`
}

var (
	projectKey       = regexp.MustCompile(contracts.ProjectKeyPattern)
	splitLead        = regexp.MustCompile(`(?i)^split\s+(\S+(?:\s+issue)?)\s+into\s+`)
	titledOccurrence = regexp.MustCompile(`(?i)^(?:(?:([0-9]+|an?|zero|one|two|three|four|five|six|seven|eight|nine|ten)\s+)?(?:new\s+)?(?:child\s+)?(issues?)\s+titled\s+)?("(?:[^"\\]|\\.)*")`)
	draftOccurrence  = regexp.MustCompile(`(?i)^(?:an?\s+)?([\pL\pN][\pL\pN _-]*?)\s+(?:child\s+)?issue\s*\((?:draft|write|suggest)\s+[^()]*\btitle\b[^()]*\)`)
	moveChildren     = regexp.MustCompile(`(?i)^(?:[.;]\s*|(?:,\s*)?and\s+)move\s+all\s+(?:of\s+)?(?:its|the)\s+(?:sub[- ]?issues|(?:direct\s+)?children)\s+(?:under|to|into)\s+(?:the\s+)?(?:(?:appropriate|corresponding)\s+)?new\s+(?:child\s+)?issues?[.!?]?$`)
	occurrenceJoin   = regexp.MustCompile(`(?i)^(?:,\s*(?:and\s+)?|and\s+)`)
	slotKey          = regexp.MustCompile(`^[a-z0-9]+(?:[-_][a-z0-9]+)*$`)
)

func nativeIssueKey(key string) bool {
	project, number, found := strings.Cut(key, "-")
	if !found || !projectKey.MatchString(project) || number == "" || number[0] == '0' {
		return false
	}
	for _, digit := range number {
		if digit < '0' || digit > '9' {
			return false
		}
	}
	return true
}

// A split needs a named parent and explicit occurrences. Recognize quoted
// titles and explicit title-drafting requests; leave a request whose structure
// is not clear to the person rather than letting prose choose its rows.
func splitOccurrences(input Input) (string, []createSlot) {
	words := strings.TrimSpace(input.Words)
	lead := splitLead.FindStringSubmatch(words)
	if lead == nil {
		return "", nil
	}
	key := lead[1]
	if strings.EqualFold(key, "this issue") {
		key = input.PageIssue
	}
	key = strings.ToUpper(key)
	if !nativeIssueKey(key) {
		return "", nil
	}

	words = words[len(lead[0]):]
	var slots []createSlot
	seen := make(map[string]bool)
	declaredCount := 0
	for {
		var slot createSlot
		if titled := titledOccurrence.FindStringSubmatch(words); titled != nil {
			title, err := strconv.Unquote(titled[3])
			if err != nil || strings.TrimSpace(title) == "" {
				return "", nil
			}
			if strings.EqualFold(titled[2], "issues") && titled[1] != "" {
				declaredCount = occurrenceCount(titled[1])
				if len(slots) != 0 || declaredCount < 2 {
					return "", nil
				}
			}
			slot.Subject, slot.Title = title, title
			words = words[len(titled[0]):]
		} else if draft := draftOccurrence.FindStringSubmatch(words); draft != nil {
			slot.Subject, slot.Draft = draft[1], true
			words = words[len(draft[0]):]
		} else {
			return "", nil
		}
		base := strings.Join(strings.Fields(strings.ToLower(slot.Subject)), "-")
		if len(base) > 32 || !slotKey.MatchString(base) || base == noMatch {
			base = "new-issue-" + strconv.Itoa(len(slots)+1)
		}
		slot.ID = base
		for n := 2; seen[slot.ID]; n++ {
			slot.ID = base + "-" + strconv.Itoa(n)
		}
		seen[slot.ID] = true
		slots = append(slots, slot)

		words = strings.TrimSpace(words)
		if moveChildren.MatchString(words) {
			if declaredCount != 0 && declaredCount != len(slots) {
				return "", nil
			}
			return key, slots
		}
		join := occurrenceJoin.FindString(words)
		if join == "" {
			return "", nil
		}
		words = words[len(join):]
	}
}

func occurrenceCount(word string) int {
	if n, err := strconv.Atoi(word); err == nil {
		return n
	}
	for i, name := range [...]string{"zero", "one", "two", "three", "four", "five", "six", "seven", "eight", "nine", "ten"} {
		if strings.EqualFold(name, word) {
			return i
		}
	}
	return 0
}
