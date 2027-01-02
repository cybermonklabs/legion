package advice

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"
)

// DecisionSupportLine is the line that a write which may lead to asking a person prints after its
// related-item check.
const DecisionSupportLine = "Before asking a person, run skill://dispatch-decision-support; post none of its list, nor a summary, in an ask, reply, comment, message or document."

// Check is what the lines of a related-item check need beside its result: the project to search,
// the text that was checked, the link of a path (the caller's Exec.Link; nil prints the path), and
// the answer lines of asks that the caller read, by ask ID.
type Check struct {
	Project string
	Text    string
	Link    func(string) string
	Answers map[string][]string
}

// RelatedCheckLines is the related-item check of a write: the related items, the answered
// questions of other projects, the likely duplicate and the near copies the caller forced past.
// With no result, or a check that was not made, it names the search to run instead.
func RelatedCheckLines(s *Suggestions, c Check) []string {
	if s == nil {
		return []string{notMadeLine("the server sent no check result", c, "")}
	}
	lines := relatedCheckForm(s, c)
	if len(s.OtherProjects) > 0 {
		lines = append(lines, "Answered questions in other projects:")
		for _, item := range s.OtherProjects {
			lines = append(lines, relatedItemLines(item, c, true)...)
		}
	}
	if d := s.LikelyDuplicate; d != nil {
		lines = append(lines,
			fmt.Sprintf("Likely duplicate: %s [%s] %s → %s", d.Key, d.Status, d.Title, c.link(d.Href)),
			"Read it. If it is the same work, fold this issue into it by the duplicate rule of skill://using-dispatch.")
	}
	if s.NearCopyCheck != "" {
		lines = append(lines, "No near-copy check was made: "+s.NearCopyCheck+".")
	}
	for _, m := range s.TitleMatches {
		lines = append(lines, fmt.Sprintf("Near copy you forced past: %s [%s] %s → %s", m.Key, m.Status, m.Title, c.link(m.Href)))
	}
	return lines
}

// DecisionBlockLines is the related-item check of each ask block that a write added, or, when the
// server sent no check of them, the count of new blocks and the search to run.
func DecisionBlockLines(a *Advice, c Check) []string {
	if a == nil || a.EditBlocks == nil {
		return nil
	}
	if a.DecisionBlockChecks == nil {
		added := a.DecisionBlocksAdded
		if added == 0 {
			return nil
		}
		noun := "blocks"
		if added == 1 {
			noun = "block"
		}
		return []string{fmt.Sprintf("%d new ask %s:", added, noun), notMadeLine("the server sent no check result", c, "")}
	}
	var lines []string
	for _, check := range a.DecisionBlockChecks {
		block := c
		block.Text = check.Question
		lines = append(lines, "Ask block "+check.BlockID+":")
		lines = append(lines, RelatedCheckLines(check.Suggestions, block)...)
	}
	return lines
}

// DeclinedAskLines names each question of issue that a person declined to answer, with its link
// and their note.
func DeclinedAskLines(a *Advice, issue string, link func(string) string) []string {
	if a == nil || len(a.DeclinedAsks) == 0 {
		return nil
	}
	head := "This issue holds a question a person declined to answer. Ask it again only if the facts have changed:"
	if n := len(a.DeclinedAsks); n != 1 {
		head = "This issue holds " + strconv.Itoa(n) + " questions a person declined to answer. Ask one again only if the facts have changed:"
	}
	c := Check{Link: link}
	lines := []string{head}
	for _, ask := range a.DeclinedAsks {
		lines = append(lines, "- Declined: "+ask.Question+" → "+c.link("/issues/"+encodeURIComponent(issue)+"/asks/"+encodeURIComponent(ask.ID)))
		if ask.Note != "" {
			lines = append(lines, "  Their note: "+ask.Note)
		}
	}
	return lines
}

func (c Check) link(href string) string {
	if c.Link == nil {
		return href
	}
	return c.Link(href)
}

func relatedCheckForm(s *Suggestions, c Check) []string {
	if s.Outcome == "not_made" || (s.Outcome == "" && s.Missing != "") {
		reason := s.Missing
		if reason == "" {
			reason = "the server gave no reason"
		}
		return []string{notMadeLine(reason, c, s.SearchQuery)}
	}
	mode, known := modeWords(s)
	if len(s.Related) > 0 {
		head := "Related items:"
		if known {
			head = "Related items (searched by " + mode + "):"
		}
		lines := []string{head}
		for _, item := range s.Related {
			lines = append(lines, relatedItemLines(item, c, false)...)
		}
		return lines
	}
	switch s.Outcome {
	case "":
		return []string{notMadeLine("the server did not say whether it searched", c, s.SearchQuery)}
	case "found", "none":
		if known {
			return []string{"Related-item check searched (" + mode + ") and found nothing."}
		}
		return []string{"Related-item check searched and found nothing."}
	}
	return []string{notMadeLine("the server answered an outcome this client does not know ("+s.Outcome+")", c, s.SearchQuery)}
}

func modeWords(s *Suggestions) (string, bool) {
	switch s.Search {
	case "":
		return "", false
	case "meaning_and_keywords":
		return "meaning and keywords", true
	}
	words := s.Search
	if words == "keywords_only" {
		words = "keywords only"
	}
	if s.SearchNote == "" {
		return words, true
	}
	return words + ": " + s.SearchNote, true
}

func relatedItemLines(item Hit, c Check, namesProject bool) []string {
	label := item.Owner.Name + " (" + item.Owner.Project + "/" + item.Owner.Slug + ")"
	if item.Owner.Kind == "issue" {
		label = item.Owner.Key + " [" + item.Owner.Status + "] " + item.Owner.Title
		if namesProject && item.Owner.Project != "" {
			label = item.Owner.Project + ": " + label
		}
	}
	lines := []string{"- " + label + " → " + c.link(item.Href)}
	if item.Kind != "ask" {
		return lines
	}
	if answer, ok := c.Answers[item.ID]; ok {
		return append(lines, answer...)
	}
	state := ""
	if item.Ask != nil {
		state = item.Ask.State
	}
	switch state {
	case "open":
		return append(lines, "  Open: no answer yet.")
	case "answered":
		return append(lines, "  Answered. Open the link to read the answer.")
	case "resolved":
		return append(lines, "  Closed. Open the link to read the ask.")
	}
	return append(lines, "  Answer state not reported. Open the link to read the ask.")
}

func notMadeLine(reason string, c Check, searchQuery string) string {
	words := strings.TrimSpace(searchQuery)
	if words == "" {
		words = searchWords(c.Text)
	}
	query := " with two or three of its words as --query"
	if words != "" {
		query = " --query '" + strings.ReplaceAll(words, "'", `'\''`) + "'"
	}
	return "No related-item check was made: " + reason + ". Search before you rely on this being new: dispatch search --project " + c.Project + query
}

func searchWords(text string) string {
	words := strings.FieldsFunc(text, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r) && r != '_'
	})
	var kept []string
	for _, word := range words {
		letters := 0
		for _, r := range word {
			if unicode.IsLetter(r) {
				letters++
			}
		}
		if letters >= 4 {
			kept = append(kept, word)
			if len(kept) == 3 {
				break
			}
		}
	}
	return strings.Join(kept, " ")
}

func encodeURIComponent(s string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for i := range len(s) {
		c := s[i]
		if 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || strings.IndexByte("-_.!~*'()", c) >= 0 {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hex[c>>4])
		b.WriteByte(hex[c&15])
	}
	return b.String()
}
