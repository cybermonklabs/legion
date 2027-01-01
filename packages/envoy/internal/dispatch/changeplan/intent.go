package changeplan

import (
	"maps"
	"slices"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going/question"
)

type operation struct {
	id, question, change string
	rows                 []string
}

var operations = []operation{
	{"create", "Does `request` ask for one or more new issues to be created, filed, opened, logged, recorded, tracked, noted, captured, jotted down or added, such as a new bug, task, follow-up or sub-issue, or for an issue to be split into new ones? Answer no when it only asks to change issues that exist already, such as: make A-1 P1, make A-2 a sub-issue of A-1.", "", nil},
	{"status", "Does `request` ask to change the status of an issue, such as to move it to a named status, start it, close it, finish it or reopen it?", "the status", []string{"status"}},
	{"priority", "Does `request` ask to set, raise, lower or clear the priority of an existing issue?", "the priority", []string{"priority"}},
	{"assignee", "Does `request` ask to assign, give or hand an existing issue to a person, or to take a person off it?", "the assignee", []string{"assignee"}},
	{"label_add", "Does `request` ask to add a label or tag to an existing issue?", "a label to add", []string{"labels", "labels_add"}},
	{"label_remove", "Does `request` ask to take a label or tag off an existing issue?", "a label to remove", []string{"labels"}},
	{"parent", "Does `request` ask to move or put existing issues or sub-issues under another issue, existing or new, or to take them out from under their parent?", "the parent", []string{"parent"}},
	{"block", "Does `request` say that one issue is, or should be marked as, blocked by, waiting for or dependent on another issue, or that one issue blocks or is to block another, such as: make this block A-1, this blocks A-1, A-1 is stuck on this?", "", nil},
	{"unblock", "Does `request` ask to remove a blocker or a dependency between two issues, so that one no longer waits for the other?", "a blocker to remove", []string{"needs_remove"}},
	{"title", "Does `request` ask to rename an existing issue or change its title?", "the title", []string{"title"}},
	{"due", "Does `request` ask to set, move or clear the due date or deadline of an existing issue?", "the due date", []string{"due_date"}},
	{"release", "Does `request` ask to release, drop or clear the claim that someone holds on an existing issue, such as: release A-1?", "the claim", []string{"claim"}},
	{"claim", "Does `request` ask to claim an existing issue for the person who writes?", "the claim", []string{"claim"}},
}

type intent struct {
	create                         bool
	fields                         map[string]bool
	this, children, described, all bool
	relies, beyond, selected       bool
	perhapsDescribed, mixed        bool
	titled                         bool
	strongly                       map[string]bool
}

func (i intent) changes() bool { return i.create || len(i.fields) != 0 }

func (p *planner) intent() (intent, error) {
	state, questions := p.intentAsk()
	found, asking := answers{}, map[string]agentloop.Question{}
	for id, question := range questions {
		if held, kept := p.request.Line[id]; kept && misanswered(map[string]agentloop.Question{id: question}, answers{id: held}) == "" {
			found[id] = held
			continue
		}
		asking[id] = question
	}
	if len(asking) != 0 {
		asked, err := p.decide(state, asking)
		if err != nil {
			return intent{}, err
		}
		maps.Copy(found, asked)
	}
	return p.readIntent(found)
}

func (p *planner) intentAsk() (map[string]any, map[string]agentloop.Question) {
	questions := map[string]agentloop.Question{
		"this":      noul("Does `request` point at the open page's issue without its key, with words such as this, it, here or this issue?"),
		"children":  noul("Does `request` ask to change or move the sub-issues or children that an issue has already, as a group, without naming each of them by key? Answer no when it only asks to put issues under another one."),
		"described": noul("Does `request` ask to change existing issues that it describes by label, status, priority, assignee, kind or subject and not by key, such as every open bug, the login issues, or the P3s in the backlog? Answer yes also when it names other issues by key beside them."),
		"beyond":    noul("Does `request` ask, beside or instead of changes to the fields of issues, to post a comment or a message, to write or edit a spec or another text, to delete something, or to run something?"),
		"relies":    noul("Must someone read an issue's spec, description or comments to learn which value or which parts `request` asks for, because the request does not state them?"),
		"mixed":     noul("Does `request` ask for one change to some of the existing issues it describes and a different change to others, such as closing one kind and setting the priority of another kind? Answer no when every issue it describes gets the same change or the same changes."),
		"titled":    noul("Does `request` name an existing issue by its title or subject, and not by its key, in one of these roles: an issue that blocks or waits for another; the parent that issues or a new issue are to go under or become sub-issues of; the issue to split? Words such as this or it name no issue."),
	}
	questions[question.Drafts] = question.DraftsQuestion()
	if p.request.Page.Issue == "" {
		questions["this"] = noul("Does `request` say which existing issue it means only with a word such as this, it, that, these or them, and with no key, title, subject, status, label or person that would tell the issue apart? Answer no when it means every issue of the project, such as everything here.")
	}
	claims := nearWord(p.said, "claim")
	for _, operation := range operations {
		if claims || operation.id != "claim" && (operation.id != "release" || nearWord(p.said, "release")) {
			questions["op:"+operation.id] = noul("%s", operation.question)
		}
	}
	for _, key := range p.unknown {
		questions["key:"+key] = noul("Does `request` use `%s` as the key of an issue that it asks about, and not as the name of a standard, a product, a version or another thing?", key)
	}
	state := map[string]any{}
	if len(p.request.Selected) != 0 {
		state["selected_issues"] = p.tickedShown()
		this := "these, them, those, this, the selected ones, the ticked ones or all of them"
		if p.request.Page.Issue != "" {
			this = "these, them, those, the selected ones, the ticked ones or all of them, and not with this, it or this issue, which mean the open page's issue"
		}
		questions["selected"] = noul("The person ticked the issues in `selected_issues` in a list on the page. Does `request` point at them without their keys, with words such as %s? A label, a status, a priority or a person in `request` can say what to set on them, which is not a description of other issues. Answer no when it names the issues it asks about by key, title or description and does not also point at the ticked ones.", this)
	}
	return state, questions
}

func (p *planner) readIntent(found answers) (intent, error) {
	for _, key := range p.unknown {
		if found.yes("key:" + key) {
			return intent{}, askError{question: Unfound(key)}
		}
	}
	asked := intent{
		create: found.yes("op:create") || fileSaid.MatchString(p.said), fields: map[string]bool{}, this: found.yes("this"),
		children: found.yes("children"), described: found.yes("described"),
		relies: found["relies"].Noul > sure, beyond: found["beyond"].Noul > sure && !found.yes(question.Drafts),
		perhapsDescribed: found["described"].Noul > perhaps, mixed: found.yes("mixed"), titled: found.yes("titled"), strongly: map[string]bool{},
	}
	asked.selected = found.yes("selected") && (len(p.named) == 0 || found["selected"].Noul > clearly)
	if p.request.Page.Issue == "" && asked.this && found["this"].Noul > found["described"].Noul {
		asked.described = false
	}
	for _, operation := range operations[1:] {
		if found.yes("op:"+operation.id) || p.routes(operation) {
			asked.fields[operation.id] = true
		}
		asked.strongly[operation.id] = found["op:"+operation.id].Noul > firmly
	}
	for _, said := range []string{"block", "unblock", "release"} {
		if nearWord(p.said, said) && found["op:"+said].Noul > perhaps && (said != "release" || !found.yes("op:label_add")) {
			asked.fields[said] = true
		}
	}
	if newSaid.MatchString(p.said) && found["op:create"].Noul > perhaps {
		asked.create = true
	}
	if asked.create && len(asked.fields) != 0 && (len(p.named) != 0 || asked.this && p.request.Page.Issue != "") && !fileSaid.MatchString(p.said) && !asksForNew(p.said) {
		asked.create = false
	}
	if (nearWord(p.said, "sub-issue") || nearWord(p.said, "children")) && found["children"].Noul > perhaps {
		asked.children = true
	}
	if (asked.fields["block"] || asked.fields["unblock"]) && found["op:parent"].Noul < clearly {
		delete(asked.fields, "parent")
	}
	return asked, nil
}

func (p *planner) routes(operation operation) bool {
	return slices.ContainsFunc(operation.rows, func(member string) bool {
		_, routed := p.request.Routed[member]
		return routed
	})
}
