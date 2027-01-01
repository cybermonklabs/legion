package changeplan

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
)

const (
	unchanged  = "unchanged"
	nobody     = "nobody"
	unassigned = "unassigned"
	anyone     = "any"
	none       = "none"
	group      = "*"
)

var statusMeaning = map[string]string{
	"triage":       "Triage: not yet looked at.",
	"backlog":      "Backlog: accepted, not planned soon.",
	"icebox":       "Icebox: put away, not planned.",
	"todo":         "Todo: ready to start next.",
	"in_progress":  "In progress: someone works on it now.",
	"testing":      "Testing: the work is being tested.",
	"needs_review": "Needs review: the work waits for a review.",
	"retro":        "Retro: merged, with a retrospective to write.",
	"done":         "Done: closed, finished, resolved or cancelled.",
}

func encoded(value any) json.RawMessage {
	raw, _ := json.Marshal(value)
	return raw
}

func (p *planner) personOptions(whenNobody string) map[string]string {
	options := map[string]string{nobody: whenNobody}
	for _, person := range p.people {
		options[person.Email] = strings.TrimSpace(person.Name + " " + person.Email)
		if person.Email == p.request.Person {
			options[person.Email] += ", the person who wrote `request` (me, myself, I)"
		}
	}
	return options
}

func priorityOptions() map[string]string {
	return map[string]string{
		"0": "P0, urgent or the highest priority.", "1": "P1, high priority.", "2": "P2, medium or normal priority.",
		"3": "P3, low priority.", none: "No priority: it is to be cleared.",
	}
}

func with(options map[string]string, key, meaning string) map[string]string {
	options[key] = meaning
	return options
}

func (p *planner) meaning(key string) string {
	if meaning := p.relatives("")[key]; meaning != "" {
		return meaning
	}
	return "The existing issue " + key + ": " + p.issues[key].Title
}

func (p *planner) relatives(except string) map[string]string {
	options := map[string]string{}
	for _, key := range append(slices.Clone(p.named), p.request.Page.Issue) {
		if key != except && p.issues[key] != nil {
			options[key] = "The existing issue " + key + ": " + p.issues[key].Title
			if key == p.request.Page.Issue {
				options[key] += ". It is the open page's issue, which `request` can call this or it"
			}
		}
	}
	for index, issue := range p.created {
		options["$"+strconv.Itoa(index)] = "The new issue to be created: " + issue.Title
	}
	return options
}
