package changeplan

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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

type operation struct {
	id, question, change string
	rows                 []string
}

var operations = []operation{
	{"create", "Does `request` ask for one or more new issues to be created, filed, opened, logged, made or added, such as a new bug, task, follow-up or sub-issue, or for an issue to be split into new ones?", "", nil},
	{"status", "Does `request` ask to change the status of an issue, such as to move it to a named status, start it, close it, finish it or reopen it?", "the status", []string{"status"}},
	{"priority", "Does `request` ask to set, raise, lower or clear the priority of an existing issue?", "the priority", []string{"priority"}},
	{"assignee", "Does `request` ask to assign, give or hand an existing issue to a person, or to take a person off it?", "the assignee", []string{"assignee"}},
	{"label_add", "Does `request` ask to add a label or tag to an existing issue?", "a label to add", []string{"labels", "labels_add"}},
	{"label_remove", "Does `request` ask to take a label or tag off an existing issue?", "a label to remove", []string{"labels"}},
	{"parent", "Does `request` ask to move or put existing issues or sub-issues under another issue, existing or new, or to take them out from under their parent?", "the parent", []string{"parent"}},
	{"block", "Does `request` say that one issue is, or should be marked as, blocked by, waiting for or dependent on another issue, or that one issue blocks or is to block another, such as: make this block A-1, this blocks A-1, A-1 is stuck on this?", "", nil},
	{"unblock", "Does `request` ask to remove a blocker or a dependency between two issues, so that one no longer waits for the other?", "a blocker to remove", []string{"dispatch_issue_blocker_remove"}},
	{"title", "Does `request` ask to rename an existing issue or change its title?", "the title", []string{"title"}},
	{"due", "Does `request` ask to set, move or clear the due date or deadline of an existing issue?", "the due date", []string{"due_date"}},
	{"release", "Does `request` ask to release, drop or clear the claim that someone holds on an existing issue, such as: release A-1?", "the claim", []string{"dispatch_claim"}},
	{"claim", "Does `request` ask to claim an existing issue for the person who writes?", "the claim", []string{"dispatch_claim"}},
}

type intent struct {
	create                    bool
	fields                    map[string]bool
	this, children, described bool
	relies, beyond            bool
	perhapsDescribed, mixed   bool
	strongly                  map[string]bool
}

func (i intent) changes() bool { return i.create || len(i.fields) != 0 }

func (p *planner) intent() (intent, error) {
	questions := map[string]agentloop.Question{
		"this":      noul("Does `request` point at the open page's issue without its key, with words such as this, it, here or this issue?"),
		"children":  noul("Does `request` ask to change or move the sub-issues or children that an issue has already, as a group, without naming each of them by key? Answer no when it only asks to put issues under another one."),
		"described": noul("Does `request` ask to change existing issues that it describes by label, status, priority, assignee, kind or subject and not by key, such as every open bug, the login issues, or the P3s in the backlog? Answer yes also when it names other issues by key beside them."),
		"beyond":    noul("Does `request` ask, beside or instead of changes to the fields of issues, to post a comment or a message, to write or edit a spec or another text, to delete something, or to run something?"),
		"relies":    noul("Must someone read an issue's spec, description or comments to learn which value or which parts `request` asks for, because the request does not state them?"),
		"mixed":     noul("Does `request` ask for one change to some of the existing issues it describes and a different change to others, such as closing one kind and setting the priority of another kind? Answer no when every issue it describes gets the same change or the same changes."),
	}
	if p.request.Issue == "" {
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
	found, err := p.decide(decisionInput{}, questions)
	if err != nil {
		return intent{}, err
	}
	for _, key := range p.unknown {
		if found.yes("key:" + key) {
			return intent{}, ask("I cannot find %s. Which issue do you mean?", key)
		}
	}
	asked := intent{
		create: found.yes("op:create") || fileSaid.MatchString(p.said), fields: map[string]bool{}, this: found.yes("this"),
		children: found.yes("children"), described: found.yes("described"),
		relies: found["relies"].Noul > sure, beyond: found["beyond"].Noul > sure,
		perhapsDescribed: found["described"].Noul > perhaps, mixed: found.yes("mixed"), strongly: map[string]bool{},
	}
	if p.request.Issue == "" && asked.this && found["this"].Noul > found["described"].Noul {
		asked.described = false
	}
	for _, operation := range operations[1:] {
		if found.yes("op:" + operation.id) {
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
	if (nearWord(p.said, "sub-issue") || nearWord(p.said, "children")) && found["children"].Noul > perhaps {
		asked.children = true
	}
	if (asked.fields["block"] || asked.fields["unblock"]) && found["op:parent"].Noul < clearly {
		delete(asked.fields, "parent")
	}
	return asked, nil
}

func (p *planner) target(asked intent) error {
	add := func(key string) {
		if key != "" && p.issues[key] != nil && !slices.Contains(p.targets, key) {
			p.targets = append(p.targets, key)
		}
	}
	for _, key := range p.named {
		add(key)
	}
	if asked.this {
		add(p.request.Issue)
	}
	if len(asked.fields) == 0 {
		return nil
	}
	if asked.perhapsDescribed && len(p.targets) != 0 {
		var err error
		if asked.described, err = p.settleTargets(); err != nil {
			return err
		}
	}
	pointed := len(p.targets) != 0
	if len(p.named) == 0 && p.request.Issue == "" {
		asked.children = false
	}
	if !pointed && !asked.children && !asked.described {
		if p.request.Issue != "" {
			add(p.request.Issue)
			return nil
		}
		if asked.this && p.request.Project != "" {
			return ask("Which issue do you mean? Give its key, or ask from its page.")
		}
		asked.described = !asked.create
	}
	if asked.children {
		parents := p.named
		if page := p.request.Issue; page != "" && (asked.this || len(parents) == 0) && !slices.Contains(parents, page) {
			parents = append(slices.Clone(parents), page)
		}
		for _, parent := range parents {
			children, _, err := p.source.Issues(p.ctx, Filter{Parent: parent})
			if err != nil {
				return err
			}
			if err := p.keepMatching(children, func(key string) {
				p.children[key] = !slices.Contains(p.targets, key)
				add(key)
			}); err != nil {
				return err
			}
			if err := p.source.Note(p.ctx, "Read the sub-issues of "+parent); err != nil {
				return err
			}
		}
		p.grouped = !pointed && !asked.mixed
		if !pointed && len(p.targets) != 0 {
			return nil
		}
	}
	if !asked.described {
		return nil
	}
	filter, assignee, err := p.filter()
	if err != nil {
		return err
	}
	candidates, all, err := p.candidates(filter, assignee)
	if err != nil {
		return err
	}
	if err := p.keepMatching(candidates, add); err != nil {
		return err
	}
	if len(p.targets) == 0 && !asked.create && all > len(candidates) {
		return ask("I looked at the %d issues closest to your words, out of %d in %s, and none fits. Which issue do you mean? A label, a status or a person narrows it.", len(candidates), all, filter.Project)
	}
	if len(p.targets) == 0 && !asked.create {
		return ask("I found no issue in %s that fits. Which issues do you mean?", filter.Project)
	}
	p.grouped = !pointed && !asked.mixed
	return nil
}

func (p *planner) settleTargets() (others bool, err error) {
	questions := map[string]agentloop.Question{
		"others": noul("Does `request` ask to change further existing issues, beside those in `issues` and their sub-issues, which it describes in words and not by key, such as every open bug, the triage issues or the login bugs? Words such as this, it or here mean the open page's issue."),
	}
	for _, key := range p.targets {
		questions[key] = noul("Does `request` ask to change issue `issues.%s` itself? Answer no when it only names it as the parent, the place or the blocker of the issues it asks to change.", key)
	}
	found, err := p.decide(decisionInput{Issues: p.shown(p.targets)}, questions)
	if err != nil {
		return false, err
	}
	others = found.yes("others")
	if others {
		p.targets = slices.DeleteFunc(p.targets, func(key string) bool { return !found.yes(key) })
	}
	return others, nil
}

func (p *planner) candidates(filter Filter, assignee string) (kept []Issue, all int, err error) {
	found, all, err := p.source.Issues(p.ctx, filter)
	if err != nil {
		return nil, 0, err
	}
	read := len(found)
	if assignee != anyone {
		found = slices.DeleteFunc(found, func(issue Issue) bool {
			return assignee == nobody && issue.Assignee != nil || assignee != nobody && (issue.Assignee == nil || *issue.Assignee != assignee)
		})
		if read == all {
			all = len(found)
		}
	}
	if len(found) <= maxCandidates && read >= all {
		return found, all, p.source.Note(p.ctx, fmt.Sprintf("Checked %s in %s", counted(len(found), "issue"), filter.Project))
	}
	nearest, err := p.source.Closest(p.ctx, filter.Project, p.typed)
	if err != nil {
		return nil, 0, err
	}
	near := make(map[string]int, len(found))
	for _, issue := range found {
		near[issue.Key] = sharedWords(p.said, issue.Title+" "+strings.Join(issue.Labels, " "))
		if slices.Contains(nearest, issue.Key) {
			near[issue.Key]++
		}
	}
	slices.SortStableFunc(found, func(a, b Issue) int { return near[b.Key] - near[a.Key] })
	kept = found[:min(len(found), maxCandidates)]
	return kept, all, p.source.Note(p.ctx, fmt.Sprintf("Checked only the %d of %d issues in %s closest to your words, so others may fit too", len(kept), all, filter.Project))
}

func (p *planner) filter() (Filter, string, error) {
	projects := p.projectOptions()
	if len(projects) == 0 {
		return Filter{}, "", ask("Which issue do you mean? Give its key, or the project to look in.")
	}
	statuses := map[string]string{
		"open": "Open issues in general, whatever their status, or no status is mentioned.",
		"any":  "Open and closed issues alike, said in so many words.",
	}
	for _, status := range model.IssueStatuses {
		statuses[status] = statusMeaning[status]
	}
	questions := map[string]agentloop.Question{
		"status":  choice(statuses, "Which issues does `request` pick by the status they have now, before the change it asks for? Do not answer with the status they are to get."),
		"project": choice(projects, "In which project are the existing issues that `request` asks to change?"),
		"priority": choice(with(priorityOptions(), anyone, "It does not pick them by the priority they have now."),
			"Which issues does `request` pick by the priority they have now, before the change it asks for? Do not answer with the priority they are to get."),
		"assignee": choice(with(p.personOptions("The issues that nobody is assigned to now."), anyone, "It does not pick them by who is assigned to them now."),
			"Which issues does `request` pick by the person assigned to them now, before the change it asks for? Do not answer with the person they are to go to."),
	}
	labels, err := p.projectLabels()
	if err != nil {
		return Filter{}, "", err
	}
	var near []string
	for _, label := range labels {
		if nearWord(p.said, label) {
			near = append(near, label)
			questions["label:"+label] = noul("Does `request` pick the issues to change by the label `%s` that they already carry? Answer no when it asks to add or remove that label, or only uses the word for a kind or subject of issue.", label)
		}
	}
	found, err := p.decide(decisionInput{}, questions)
	if err != nil {
		return Filter{}, "", err
	}
	sure := func(id string) string {
		if found[id].Confidence < 0.6 {
			return anyone
		}
		return found.pick(id)
	}
	filter := Filter{Project: found.pick("project")}
	if priority := sure("priority"); priority != anyone && priority != none {
		filter.Priorities = []int{number(priority)}
	}
	switch status := found.pick("status"); {
	case status == "open" || found["status"].Confidence < 0.6:
		filter.Open = true
	case status != "any":
		filter.Statuses = []string{status}
	}
	for _, label := range near {
		if found["label:"+label].Noul > 0.9 {
			filter.Labels = append(filter.Labels, label)
		}
	}
	return filter, sure("assignee"), nil
}

func (p *planner) keepMatching(candidates []Issue, add func(string)) error {
	for batch := range slices.Chunk(candidates, batchSize) {
		listed := make(map[string]*Issue, len(batch))
		questions := make(map[string]agentloop.Question, len(batch))
		for _, issue := range batch {
			listed[issue.Key] = &issue
			questions[issue.Key] = noul("Is issue `issues.%s` one of the issues that `request` describes and asks to change? Compare its labels, title, status, priority and assignee as they are now with the description. Every status but done is open. A label can name the kind or the subject.", issue.Key)
		}
		found, err := p.decide(decisionInput{Issues: listed}, questions)
		if err != nil {
			return err
		}
		for _, issue := range batch {
			if found.yes(issue.Key) {
				p.issues[issue.Key] = &issue
				add(issue.Key)
			}
		}
	}
	return nil
}

func (p *planner) projectOptions() map[string]string {
	options := map[string]string{}
	for _, project := range p.projects {
		key, name, _ := strings.Cut(project, " ")
		if key == p.request.Project || nearWord(p.said, key) || (name != "" && strings.Contains(strings.ToLower(p.said), strings.ToLower(name))) {
			options[key] = strings.TrimSpace("The project " + key + " " + name)
		}
	}
	for _, key := range p.named {
		options[p.issues[key].Project] = "The project " + p.issues[key].Project
	}
	return options
}

func (p *planner) projectLabels() ([]string, error) {
	if p.labels != nil {
		return p.labels, nil
	}
	seen := map[string]bool{}
	for key := range p.projectOptions() {
		labels, err := p.source.Labels(p.ctx, key)
		if err != nil {
			return nil, err
		}
		for _, label := range labels {
			seen[label] = true
		}
	}
	p.labels = append([]string{}, slices.Sorted(maps.Keys(seen))...)
	return p.labels, nil
}

func (p *planner) noteUnplanned(asked intent) error {
	var missing []string
	for _, operation := range operations {
		if !asked.strongly[operation.id] || slices.ContainsFunc(operation.rows, func(row string) bool { return p.planned[row] }) || operation.change == "" {
			continue
		}
		if operation.id == "status" && len(p.created) != 0 {
			if err := p.source.Note(p.ctx, "Left out: a new issue cannot get its status in the plan that makes it"); err != nil {
				return err
			}
			continue
		}
		if !slices.Contains(missing, operation.change) {
			missing = append(missing, operation.change)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	return p.source.Note(p.ctx, "Left out: I found nothing to change for "+listed(missing))
}
