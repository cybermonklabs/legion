package changeplan

import (
	"fmt"
	"net/http"
	"slices"
	"strconv"

	"github.com/sjawhar/envoy/agentloop"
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
	named, err := p.labelsNamed()
	if err != nil {
		return err
	}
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
	for index, issue := range p.created {
		id := "$" + strconv.Itoa(index)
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
		if parent := found.pick("parent:" + id); parent != none && parent != "" && !slices.Contains(blockers, parent) {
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
