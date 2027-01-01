package changeplan

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going/agentwire"
)

func (p *planner) called(reference string) string {
	if made := needed(reference); len(made) != 0 {
		return "“" + p.created[made[0]].Title + "”"
	}
	return reference
}

func (p *planner) newTitles() map[string]string {
	titles := map[string]string{}
	for index, issue := range p.created {
		titles["$"+strconv.Itoa(index)] = issue.Title
	}
	return titles
}

func (p *planner) createValues() error {
	if len(p.created) == 0 {
		return nil
	}
	projects := p.projectOptions()
	if len(projects) == 0 {
		return ask("Which project should hold the new issue?")
	}
	labels, err := p.projectLabels()
	if err != nil {
		return err
	}
	named, err := p.labelChoices()
	if err != nil {
		return err
	}
	words := p.unnamedWords(named)
	fresh := slices.DeleteFunc(named, func(word string) bool { return slices.Contains(labels, word) })
	questions := map[string]agentloop.Question{}
	for index := range p.created {
		id := "$" + strconv.Itoa(index)
		parents := p.relatives("")
		for later := index; later < len(p.created); later++ {
			delete(parents, "$"+strconv.Itoa(later))
		}
		questions["project:"+id] = choice(projects, "In which project should the new issue `new_issues.%s` be created?", id)
		questions["parent:"+id] = choice(with(parents, none, "No parent: `request` does not say to put it under another issue."),
			"Under which issue does `request` ask to put the new issue `new_issues.%s`, as its child, sub-issue, part or follow-up? When `request` splits an issue, every part goes under that issue. An issue that only blocks the new one is not its parent.", id)
		questions["priority:"+id] = choice(with(priorityOptions(), none, "`request` states no priority for it."), "Which priority does `request` state for the new issue `new_issues.%s`?", id)
		questions["assignee:"+id] = choice(with(p.personOptions("`request` says nothing of who gets it."), unassigned, "`request` says to leave it without an assignee."), "Whom does `request` ask to assign the new issue `new_issues.%s` to?", id)
		if days := dates(p.said, p.request.Now); len(days) != 0 {
			options := map[string]string{none: "`request` states no due date for it."}
			for _, day := range days {
				options[day] = day
			}
			questions["due:"+id] = choice(options, "Today is %s. Which due date does `request` state for the new issue `new_issues.%s`?", p.request.Now.Format("Monday 2006-01-02"), id)
		}
		for _, label := range labels {
			if nearWord(p.said, label) {
				questions["label:"+id+":"+label] = noul("Does `request` ask for the new issue `new_issues.%s` to carry the label `%s`, or call it a %s?", id, label, label)
			}
		}
		for _, word := range fresh {
			questions["fresh:"+id+":"+word] = noul("Is `%s` itself the name of a label or tag that `request` asks to give the new issue `new_issues.%s`?", word, id)
		}
		if len(words) != 0 {
			questions["word:"+id] = wordQuestion(words, "the new issue `new_issues."+id+"`")
		}
	}
	if len(p.created) > 1 {
		for _, label := range labels {
			if nearWord(p.said, label) {
				questions["label:all:"+label] = noul("Does `request` ask for every one of the new issues to carry the label `%s`, or call them all a %s, such as in: file %ss for?", label, label, label)
			}
		}
	}
	found, err := p.decide(map[string]any{"new_issues": p.newTitles(), "named_issues": p.shown(p.named)}, questions)
	if err != nil {
		return err
	}
	p.known = map[int]string{}
	children := map[string][]Issue{}
	for index, issue := range p.created {
		id := "$" + strconv.Itoa(index)
		parent := found.pick("parent:" + id)
		known, err := p.knownChild(children, parent, issue.Title)
		if err != nil {
			return err
		}
		if err := p.noteKnown(known, parent, issue.Title); err != nil {
			return err
		}
		arguments := map[string]any{"title": issue.Title, "project": found.pick("project:" + id)}
		var needs []int
		var blockers []string
		for _, other := range slices.Sorted(slices.Values(p.waits[id])) {
			made := needed(other)
			if len(made) != 0 && made[0] > index {
				if err := p.source.Note(p.ctx, fmt.Sprintf("Left out: “%s” cannot wait for “%s”, which this plan makes after it", issue.Title, p.created[made[0]].Title)); err != nil {
					return err
				}
				continue
			}
			blockers = append(blockers, other)
			needs = append(needs, made...)
		}
		if len(blockers) != 0 {
			arguments["blocked_by"] = blockers
		}
		if parent != none && parent != "" && !slices.Contains(blockers, parent) {
			arguments["parent"] = parent
			needs = append(needs, needed(parent)...)
		}
		stated := func(field string) string {
			if answer := found[field+":"+id]; answer.Confidence > clearly {
				return answer.Choice
			}
			return ""
		}
		if priority := stated("priority"); priority != none && priority != "" {
			arguments["priority"] = number(priority)
		}
		switch person := stated("assignee"); person {
		case nobody, "":
		case unassigned:
			if err := p.source.Note(p.ctx, "Left out: “"+issue.Title+"” goes to you, since a new issue always goes to somebody"); err != nil {
				return err
			}
		default:
			arguments["assignee"] = person
		}
		if day := stated("due"); day != "" && day != none {
			arguments["due_date"] = day
		}
		var carried []string
		for _, label := range labels {
			if found.yes("label:"+id+":"+label) || found.yes("label:all:"+label) {
				carried = append(carried, label)
			}
		}
		for _, word := range fresh {
			if found["fresh:"+id+":"+word].Noul > clearly {
				carried = append(carried, word)
			}
		}
		if word := wordLabelled(found["word:"+id]); word != "" && !slices.Contains(carried, word) {
			carried = append(carried, word)
		}
		if len(carried) != 0 {
			arguments["labels"] = carried
		}
		if issue.Spec != "" {
			arguments["spec"] = issue.Spec
		}
		if err := p.call(http.MethodPost, issuesPath, arguments, needs...); err != nil {
			return err
		}
	}
	return nil
}

func number(text string) int {
	value, _ := strconv.Atoi(text)
	return value
}

func (p *planner) shown(keys []string) map[string]*Issue {
	shown := make(map[string]*Issue, len(keys))
	for _, key := range keys {
		shown[key] = p.issues[key]
	}
	return shown
}

func (p *planner) tickedShown() map[string]*Issue {
	shown := make(map[string]*Issue, len(p.selected))
	for _, key := range p.selected {
		shown[key] = p.ticked[key]
	}
	return shown
}

func (p *planner) knownChild(children map[string][]Issue, parent, title string) (string, error) {
	if parent == none || parent == "" || strings.HasPrefix(parent, "$") {
		return "", nil
	}
	if _, read := children[parent]; !read {
		under, _, err := p.source.Issues(p.ctx, Filter{Parent: parent})
		if err != nil {
			return "", err
		}
		children[parent] = under
	}
	for _, child := range children[parent] {
		if child.Status != "done" && strings.EqualFold(strings.TrimSpace(child.Title), strings.TrimSpace(title)) {
			return child.Key, nil
		}
	}
	return "", nil
}

func (p *planner) noteKnown(known, parent, title string) error {
	switch {
	case known == "":
		return nil
	case len(p.created) > 1:
		p.known[len(p.changes)] = known
		return p.source.Note(p.ctx, fmt.Sprintf("Left out: “%s”, since %s under %s already has that title", title, known, parent))
	}
	return p.source.Note(p.ctx, fmt.Sprintf("%s under %s has the same title", known, parent))
}

func (p *planner) dropKnown() error {
	if len(p.known) == 0 {
		return nil
	}
	moved := map[int]int{}
	var kept []agentwire.PlanChange
	for at, change := range p.changes {
		if _, known := p.known[at]; !known {
			moved[at] = len(kept)
			kept = append(kept, change)
		}
	}
	reference := func(index int) string {
		if key, known := p.known[index]; known {
			return key
		}
		return "$" + strconv.Itoa(moved[index])
	}
	for at, change := range kept {
		raw, err := rewrittenRefs(change, reference)
		if err != nil {
			return err
		}
		kept[at].Arguments = raw
		kept[at].Needs = nil
		for _, index := range change.Needs {
			if _, known := p.known[index]; !known {
				kept[at].Needs = append(kept[at].Needs, moved[index])
			}
		}
	}
	p.changes = kept
	return nil
}

func rewrittenRefs(change agentwire.PlanChange, reference func(int) string) (json.RawMessage, error) {
	var arguments map[string]any
	if err := json.Unmarshal(change.Arguments, &arguments); err != nil {
		return nil, err
	}
	if path, isText := arguments["path"].(string); isText {
		segments := strings.Split(path, "/")
		for index, segment := range segments {
			segments[index] = referenced(segment, change.Needs, reference).(string)
		}
		arguments["path"] = strings.Join(segments, "/")
	}
	if body, isObject := arguments["body"].(map[string]any); isObject {
		for name, value := range body {
			body[name] = referenced(value, change.Needs, reference)
		}
	}
	return json.Marshal(arguments)
}

func referenced(value any, needs []int, reference func(int) string) any {
	switch typed := value.(type) {
	case string:
		digits, prefixed := strings.CutPrefix(typed, "$")
		index, err := strconv.Atoi(digits)
		if !prefixed || err != nil || strings.Trim(digits, "0123456789") != "" || !slices.Contains(needs, index) {
			return typed
		}
		return reference(index)
	case []any:
		moved := make([]any, len(typed))
		for at, item := range typed {
			moved[at] = referenced(item, needs, reference)
		}
		return moved
	}
	return value
}
