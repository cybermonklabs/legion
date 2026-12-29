package changeplan

import (
	"fmt"
	"slices"
	"strings"
)

var statusWords = map[string]string{
	"triage": "in triage", "backlog": "in the backlog", "icebox": "in the icebox", "todo": "to do",
	"in_progress": "in progress", "testing": "in testing", "needs_review": "waiting for review",
	"retro": "in retro", "done": "done",
}

var closedFields = map[string]string{
	"labels_add": "labels", "due_date": "due date", "blockers": "blockers",
}

type heldValue struct {
	one, many string
	keys      []string
}

func (h heldValue) words() string {
	if len(h.keys) == 1 {
		return h.keys[0] + " " + h.one
	}
	return joined(h.keys) + " " + h.many
}

func (p *planner) hold(operation, key, one, many string) {
	p.settled[operation] = true
	at := slices.IndexFunc(p.held, func(h heldValue) bool { return h.one == one })
	if at < 0 {
		p.held = append(p.held, heldValue{one: one, many: many})
		at = len(p.held) - 1
	}
	if !slices.Contains(p.held[at].keys, key) {
		p.held[at].keys = append(p.held[at].keys, key)
	}
}

func (p *planner) heldWords() string {
	said := make([]string, len(p.held))
	for i, held := range p.held {
		said[i] = held.words()
	}
	return strings.Join(said, ". ")
}

func (p *planner) closed(key, field string) bool {
	issue := p.issues[key]
	if issue == nil || issue.Status != "done" {
		return false
	}
	if _, reopens := p.reopenRow[key]; reopens {
		return false
	}
	if named, renamed := closedFields[field]; renamed {
		field = named
	}
	if !slices.Contains(p.shut[key], field) {
		p.shut[key] = append(p.shut[key], field)
	}
	for _, operation := range operations {
		if slices.Contains(operation.rows, field) || operation.id == field {
			p.settled[operation.id] = true
		}
	}
	return true
}

func (p *planner) closedWords() string {
	keys := slices.Sorted(mapsKeys(p.shut))
	var fields []string
	for _, key := range keys {
		for _, field := range p.shut[key] {
			if !slices.Contains(fields, field) {
				fields = append(fields, field)
			}
		}
	}
	if len(keys) == 1 {
		return fmt.Sprintf("%s is closed, so its %s cannot change", keys[0], listed(fields))
	}
	return fmt.Sprintf("%s are closed, so their %s cannot change", joined(keys), listed(fields))
}

func upperFirst(words string) string {
	if words == "" {
		return words
	}
	return strings.ToUpper(words[:1]) + words[1:]
}

func (p *planner) personName(email string) string {
	for _, person := range p.people {
		if person.Email == email && person.Name != "" {
			return person.Name
		}
	}
	return email
}
