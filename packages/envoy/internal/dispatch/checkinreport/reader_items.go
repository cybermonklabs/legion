package checkinreport

import (
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// ReaderItems holds one slice of linked question IDs per actionable From you item.
// An empty slice names an item with no linked questions.
type ReaderItems [][]string

func (r Report) ReaderItems(origins text.Origins) ReaderItems {
	var items ReaderItems
	for _, item := range r.FromYou {
		first := Field(item)
		if end := strings.IndexAny(first, ".!?;:"); end >= 0 {
			first = first[:end]
		}
		if !Empty(item) && bare(first) != "nothing now" {
			items = append(items, linkedQuestions(item, origins))
		}
	}
	return items
}

// NeedsReader reports whether an item has no question or still has a question that the reader
// cannot see as answered or resolved.
func (items ReaderItems) NeedsReader(states map[string]string) bool {
	for _, ids := range items {
		if len(ids) == 0 {
			return true
		}
		for _, id := range ids {
			if state := states[id]; state != "answered" && state != "resolved" {
				return true
			}
		}
	}
	return false
}

func linkedQuestions(item string, origins text.Origins) []string {
	var ids []string
	add := func(id string) {
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	for _, found := range pmdoc.ReadBodyReferences(item, origins) {
		if !found.InCode && found.Kind == "ask" {
			add(found.ID)
		}
	}
	if doc, err := pmdoc.Parse(item); err == nil {
		pmdoc.Walk(doc, func(node *pmdoc.Node) bool {
			if href, ok := hrefOf(node); ok {
				ref, found := text.ParsePagePath(href)
				if !found {
					ref, found = text.ParseRef(href, origins)
				}
				if found && ref.Kind == "ask" {
					add(ref.ID)
				}
			}
			return true
		})
	}
	return ids
}

var (
	formHeadings = []string{"overall", "finished", "doing", "blocked", "from you", "tasks"}
	formList     = regexp.MustCompile(`^\s*(?:[-*+•]|\d+[.)])\s+(.*)$`)
	formATX      = regexp.MustCompile(`^\s{0,3}#{1,6}(?:\s+(.*?))?(?:\s+#+)?\s*$`)
	formPlain    = regexp.MustCompile(`^\s*([^:]{1,80}?)\s*:\s*(.*)$`)
)

const (
	formBlocked = 3
	formFromYou = 4
	formTasks   = 5
)

// CommentFromYou reads the From you part of a form posted as a comment. It follows the pane's
// reportInText: headings may be omitted, and a recognized heading after Overall makes a form.
func CommentFromYou(body string) ([]string, bool) {
	var items []string
	var gap, listed bool
	part := 0
	for _, raw := range strings.Split(strings.ReplaceAll(strings.ReplaceAll(body, "\r\n", "\n"), "\r", "\n"), "\n") {
		line := strings.TrimSpace(raw)
		switch list := formList.FindStringSubmatch(raw); {
		case line == "":
			gap = true
			continue
		case list != nil:
			if part == formFromYou {
				items = append(items, strings.TrimSpace(list[1]))
			}
			listed, gap = true, false
			continue
		}
		label, rest, marked, emphasis := formLabel(raw)
		if next := formPart(label); next >= 0 {
			if next < part {
				return nil, false
			}
			part = next
			if part == formFromYou && rest != "" {
				items = append(items, rest)
				listed = false
			}
		} else if marked && !(emphasis && (part == formBlocked || part == formTasks)) {
			return nil, false
		} else if part == formFromYou {
			if listed && (!gap || strings.HasPrefix(raw, "  ") || strings.HasPrefix(raw, "\t")) && len(items) > 0 {
				last := len(items) - 1
				items[last] = strings.TrimSpace(items[last] + " " + line)
			} else {
				items = append(items, line)
				listed = false
			}
		}
		if part != formFromYou {
			listed = false
		}
		gap = false
	}
	return items, part != 0
}

func formPart(label string) int {
	label = strings.ToLower(strings.Join(strings.Fields(label), " "))
	switch {
	case strings.HasPrefix(label, "blocked "):
		return formBlocked
	case strings.HasPrefix(label, "task "):
		return formTasks
	default:
		return slices.Index(formHeadings, label)
	}
}

func formLabel(raw string) (label, rest string, marked, emphasis bool) {
	if atx := formATX.FindStringSubmatch(raw); atx != nil {
		line := strings.TrimSpace(atx[1])
		if label, rest, ok := formEmphasis(line); ok {
			return label, rest, true, false
		}
		label, rest, _ := strings.Cut(line, ":")
		return label, strings.TrimSpace(rest), true, false
	}
	if label, rest, ok := formEmphasis(strings.TrimSpace(raw)); ok {
		return label, rest, true, true
	}
	if plain := formPlain.FindStringSubmatch(raw); plain != nil {
		return plain[1], strings.TrimSpace(plain[2]), false, false
	}
	return "", "", false, false
}

func formEmphasis(line string) (label, rest string, ok bool) {
	for _, marks := range []string{"**", "__", "*", "_"} {
		inside, hasPrefix := strings.CutPrefix(line, marks)
		if !hasPrefix {
			continue
		}
		for start := 1; start < len(inside); {
			end := strings.Index(inside[start:], marks)
			if end < 0 {
				break
			}
			end += start
			after := inside[end+len(marks):]
			if strings.HasPrefix(after, "*") || strings.HasPrefix(after, "_") {
				start = end + 1
				continue
			}
			label, rest := strings.TrimSpace(inside[:end]), strings.TrimSpace(after)
			if label, ok := strings.CutSuffix(label, ":"); ok {
				return label, rest, true
			}
			if rest, ok := strings.CutPrefix(rest, ":"); ok {
				return label, strings.TrimSpace(rest), true
			}
			return "", "", false
		}
	}
	return "", "", false
}
