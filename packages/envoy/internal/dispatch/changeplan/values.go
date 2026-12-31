package changeplan

import (
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (p *planner) values(asked intent) error {
	if err := p.blocks(asked); err != nil {
		return err
	}
	if err := p.createValues(); err != nil {
		return err
	}
	if len(asked.fields) == 0 {
		return nil
	}
	return p.fieldValues(asked)
}

func (p *planner) answerID(field, key string) string {
	if p.grouped {
		key = group
	}
	return field + ":" + key
}

func (p *planner) sharedQuestions(asked intent, key, subject string, words []string) map[string]agentloop.Question {
	questions := map[string]agentloop.Question{}
	if asked.fields["status"] {
		statuses := map[string]string{unchanged: "`request` does not ask to change the status."}
		for _, status := range model.IssueStatuses {
			statuses[status] = statusMeaning[status]
		}
		questions["status:"+key] = choice(statuses, "Which status does `request` ask %s to have after the change? To start it means in_progress, to close it means done, and to reopen it without a named status means todo.", subject)
	}
	if asked.fields["priority"] {
		questions["priority:"+key] = choice(with(priorityOptions(), unchanged, "`request` does not ask to change the priority."),
			"Which priority does `request` ask %s to have after the change?", subject)
	}
	if asked.fields["assignee"] {
		questions["assignee:"+key] = choice(with(p.personOptions("Nobody: there is to be no assignee."), unchanged, "`request` does not ask to change the assignee."),
			"Who does `request` ask to be the assignee of %s after the change?", subject)
	}
	if asked.fields["due"] {
		days := map[string]string{none: "The due date is to be cleared.", unchanged: "`request` does not ask to change the due date."}
		for _, day := range dates(p.said, p.request.Now) {
			days[day] = day
		}
		questions["due:"+key] = choice(days, "Today is %s. Which due date does `request` ask %s to have?", p.request.Now.Format("Monday 2006-01-02"), subject)
	}
	if asked.fields["parent"] {
		parents := with(p.relatives(key), unchanged, "`request` does not ask to move it under another issue.")
		parents[none] = "No parent: `request` asks to take it out from under its parent."
		questions["parent:"+key] = choice(parents, "Under which issue does `request` ask to put %s?", subject)
	}
	if asked.fields["label_add"] {
		for _, word := range words {
			questions["add:"+key+":"+word] = noul("Is `%s` itself the name of a label that `request` asks to add to %s?", word, subject)
		}
	}
	return questions
}

func (p *planner) ownQuestions(asked intent, key string) map[string]agentloop.Question {
	issue := p.issues[key]
	questions := map[string]agentloop.Question{}
	if titles := newTitles(p.said); asked.fields["title"] && len(titles) != 0 {
		options := map[string]string{unchanged: "`request` does not ask to rename this issue."}
		for index, title := range titles {
			options[strconv.Itoa(index)] = title
		}
		questions["title:"+key] = choice(options, "Which new title does `request` give issue `issues.%s`? Pick the whole title and nothing that `request` says after it.", key)
	}
	if asked.fields["label_remove"] {
		for _, label := range issue.Labels {
			questions[p.answerID("remove", key)+":"+label] = noul("Does `request` ask to take the label `%s` off %s?", label, p.subject(key))
		}
	}
	if asked.fields["release"] && issue.Claimed {
		questions["release:"+key] = noul("Does `request` ask to release the claim on issue `issues.%s`?", key)
	}
	if asked.fields["claim"] {
		questions["claim:"+key] = noul("Does `request` ask to claim issue `issues.%s`?", key)
	}
	return questions
}

func (p *planner) subject(key string) string {
	if p.grouped {
		return "the existing issues that `request` describes"
	}
	if len(p.created) != 0 {
		return "the existing issue `issues." + key + "` itself, leaving aside what it asks for a new issue,"
	}
	return "issue `issues." + key + "`"
}

func (p *planner) labelsNamed() ([]string, error) {
	labels, err := p.projectLabels()
	if err != nil {
		return nil, err
	}
	var named []string
	for _, word := range labelWords(p.said) {
		if !slices.Contains(labels, word) {
			own := slices.IndexFunc(labels, func(label string) bool { return nearWord(word, label) })
			if own >= 0 {
				word = labels[own]
			} else if !labelSaid.MatchString(p.said) {
				continue
			}
		}
		if !slices.Contains(named, word) {
			named = append(named, word)
		}
	}
	return named, nil
}

func (p *planner) fieldValues(asked intent) error {
	words, err := p.labelsNamed()
	if err != nil {
		return err
	}
	found := answers{}
	put := func(shown []string, questions map[string]agentloop.Question) error {
		if len(questions) == 0 {
			return nil
		}
		state := map[string]any{"issues": p.shown(shown)}
		if len(p.created) != 0 {
			state["new_issues"] = p.newTitles()
		}
		if len(p.texts) != 0 {
			state["issue_texts"] = p.texts
		}
		answered, err := p.decide(state, questions)
		maps.Copy(found, answered)
		return err
	}
	if p.grouped && len(p.targets) != 0 {
		sample := p.targets[:min(len(p.targets), groupSample)]
		if err := put(sample, p.sharedQuestions(asked, group, p.subject(""), words)); err != nil {
			return err
		}
	}
	for batch := range slices.Chunk(p.targets, batchSize) {
		questions := map[string]agentloop.Question{}
		for _, key := range batch {
			if !p.grouped {
				maps.Copy(questions, p.sharedQuestions(asked, key, p.subject(key), words))
			}
			maps.Copy(questions, p.ownQuestions(asked, key))
			if p.children[key] && !p.grouped && asked.fields["parent"] {
				questions["moves"] = noul("Does `request` ask to put the sub-issues themselves under another issue? Answer no when it asks to put only their parent there.")
			}
			if p.rolesDiffer(asked) {
				questions["itself:"+key] = noul("Does `request` ask to give %s a new status, priority, assignee, label or due date of its own? Answer no when `request` only names it as the parent, the blocker or the blocked one of another issue. %s.", p.subject(key), p.meaning(key))
			}
		}
		if err := put(batch, questions); err != nil {
			return err
		}
	}
	p.heard = leanings(found)
	written := p.inWritingOrder(found)
	if err := p.statusRows(found, written, func(from, _ string) bool { return from == "done" }); err != nil {
		return err
	}
	for _, key := range slices.Sorted(maps.Keys(p.freed)) {
		if err := p.update(key, map[string]any{"needs_remove": p.freed[key]}); err != nil {
			return err
		}
	}
	for _, key := range written {
		if err := p.fieldChanges(found, key, words); err != nil {
			return err
		}
	}
	for _, key := range slices.Sorted(maps.Keys(p.issues)) {
		if err := p.addBlockers(key); err != nil {
			return err
		}
	}
	return p.statusRows(found, written, func(_, to string) bool { return to == "done" })
}

var valueFields = map[string]string{"status": "status", "priority": "priority", "assignee": "assignee", "due": "due", "parent": "parent",
	"title": "title", "add": "label_add", "remove": "label_remove", "release": "release", "claim": "claim"}

func leanings(found answers) map[string]bool {
	heard := map[string]bool{}
	for id, answer := range found {
		field, rest, _ := strings.Cut(id, ":")
		key, _, _ := strings.Cut(rest, ":")
		operation, valued := valueFields[field]
		if !valued || onlyNamed(found, key) {
			continue
		}
		switch field {
		case "add", "remove", "release", "claim":
			heard[operation] = heard[operation] || answer.Noul > perhaps
		default:
			heard[operation] = heard[operation] || answer.Choice != unchanged || answer.Confidence <= likely
		}
	}
	return heard
}

func (p *planner) rolesDiffer(asked intent) bool {
	roles := 0
	for _, field := range []string{"block", "unblock", "parent"} {
		if asked.fields[field] {
			roles++
		}
	}
	return !p.grouped && len(p.targets) > 1 && roles != 0 && len(asked.fields) > roles
}

func (p *planner) inWritingOrder(found answers) []string {
	var order []string
	visited := map[string]bool{}
	var visit func(key string)
	visit = func(key string) {
		if visited[key] {
			return
		}
		visited[key] = true
		closes := found.pick(p.answerID("status", key)) == "done"
		if !closes {
			order = append(order, key)
		}
		for _, other := range p.targets {
			if parent := p.issues[other].Parent; parent != nil && *parent == key {
				visit(other)
			}
		}
		if closes {
			order = append(order, key)
		}
	}
	for _, key := range p.targets {
		if parent := p.issues[key].Parent; parent == nil || !slices.Contains(p.targets, *parent) {
			visit(key)
		}
	}
	for _, key := range p.targets {
		visit(key)
	}
	return order
}

func onlyNamed(found answers, key string) bool {
	itself, asked := found["itself:"+key]
	return asked && itself.Noul <= likely
}

func (p *planner) released(found answers, key string) bool {
	return p.issues[key].Claimed && (found.yes("release:"+key) || nearWord(p.said, "release") && found["release:"+key].Noul > perhaps)
}

func (p *planner) picked(found answers, key, field string) (string, bool) {
	answer, enough := found[p.answerID(field, key)], likely
	switch {
	case onlyNamed(found, key), answer.Choice == none, answer.Choice == nobody:
		enough = sure
	case p.released(found, key):
		enough = clearly
	}
	return answer.Choice, answer.Choice != "" && answer.Choice != unchanged && answer.Confidence > enough
}

func (p *planner) newStatus(found answers, key string) (string, bool) {
	status, moved := p.picked(found, key, "status")
	return status, moved && status != p.issues[key].Status
}

func (p *planner) statusRows(found answers, keys []string, when func(from, to string) bool) error {
	for _, key := range keys {
		if status, moved := p.newStatus(found, key); moved && when(p.issues[key].Status, status) {
			if err := p.update(key, map[string]any{"status": status}); err != nil {
				return err
			}
		}
	}
	return nil
}

func (p *planner) fieldChanges(found answers, key string, words []string) error {
	issue := p.issues[key]
	update := func(field string, value any, needs ...int) error {
		return p.update(key, map[string]any{field: value}, needs...)
	}
	noChange := onlyNamed(found, key)
	picked := func(field string) (string, bool) { return p.picked(found, key, field) }
	if index := found.pick("title:" + key); index != "" && index != unchanged {
		if title := newTitles(p.said)[number(index)]; title != issue.Title {
			if err := update("title", title); err != nil {
				return err
			}
		}
	}
	if p.released(found, key) {
		if err := p.call(http.MethodDelete, issuesPath+"/"+key+"/claim", nil); err != nil {
			return err
		}
	}
	if found.yes("claim:" + key) {
		if err := p.call(http.MethodPut, issuesPath+"/"+key+"/claim", map[string]any{}); err != nil {
			return err
		}
	}
	if status, moved := p.newStatus(found, key); moved && status != "done" && issue.Status != "done" {
		if err := update("status", status); err != nil {
			return err
		}
	}
	if priority, moved := picked("priority"); moved {
		switch {
		case priority == none && issue.Priority != nil:
			if err := update("priority", nil); err != nil {
				return err
			}
		case priority != none && (issue.Priority == nil || *issue.Priority != number(priority)):
			if err := update("priority", number(priority)); err != nil {
				return err
			}
		}
	}
	if person, moved := picked("assignee"); moved {
		switch {
		case person == nobody && issue.Assignee != nil:
			if err := update("assignee", nil); err != nil {
				return err
			}
		case person != nobody && (issue.Assignee == nil || *issue.Assignee != person):
			if err := update("assignee", person); err != nil {
				return err
			}
		}
	}
	var added []string
	for _, word := range found.named(p.answerID("add", key)+":", words) {
		if !noChange && !slices.Contains(issue.Labels, word) {
			added = append(added, word)
		}
	}
	kept := slices.DeleteFunc(slices.Clone(issue.Labels), func(label string) bool { return !noChange && found.yes(p.answerID("remove", key)+":"+label) })
	if len(kept) != len(issue.Labels) {
		if err := update("labels", append(kept, added...)); err != nil {
			return err
		}
	} else if len(added) != 0 {
		if err := update("labels_add", added); err != nil {
			return err
		}
	}
	if day, moved := picked("due"); moved {
		switch {
		case day == none && issue.DueDate != nil:
			if err := update("due_date", nil); err != nil {
				return err
			}
		case day != none && (issue.DueDate == nil || *issue.DueDate != day):
			if err := update("due_date", day); err != nil {
				return err
			}
		}
	}
	moves, moving := found["moves"]
	stays := p.children[key] && moving && moves.Noul <= clearly
	if parent := found.pick(p.answerID("parent", key)); !stays && parent != "" && parent != unchanged && found[p.answerID("parent", key)].Confidence > clearly {
		if parent == none {
			if issue.Parent != nil {
				if err := update("parent", nil); err != nil {
					return err
				}
			}
		} else if parent != key && !slices.Contains(p.waits[key], parent) && (issue.Parent == nil || *issue.Parent != parent) {
			if err := update("parent", parent, needed(parent)...); err != nil {
				return err
			}
		}
	}
	return nil
}
