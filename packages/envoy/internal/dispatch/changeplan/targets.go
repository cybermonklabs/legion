package changeplan

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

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
		add(p.request.Page.Issue)
	}
	if asked.selected {
		if len(p.selected) == 0 && len(p.targets) == 0 {
			return ask("I cannot find the issues you selected. Which issues do you mean?")
		}
		if len(p.unseen) != 0 {
			if err := p.source.Note(p.ctx, selectedUnseenNote(p.unseen)); err != nil {
				return err
			}
		}
		for _, key := range p.selected {
			p.issues[key] = p.ticked[key]
			add(key)
		}
	}
	if len(asked.fields) == 0 {
		return nil
	}
	settling := p.targets
	if len(settling) == 0 && asked.children && p.issues[p.request.Page.Issue] != nil {
		settling = []string{p.request.Page.Issue}
	}
	settled := (asked.perhapsDescribed || asked.children) && len(settling) != 0
	if settled {
		others, parent, err := p.settleTargets(settling)
		if err != nil {
			return err
		}
		asked.described, asked.children = others, asked.children || parent
	}
	pointed := len(p.targets) != 0
	if len(p.named) == 0 && p.request.Page.Issue == "" && !asked.selected {
		asked.children = false
	}
	if !pointed && !asked.children && !asked.described {
		if p.request.Page.Issue != "" && !settled {
			add(p.request.Page.Issue)
			return nil
		}
		if asked.this && !settled {
			earlier, err := p.earlier()
			if err != nil || earlier != "" {
				add(earlier)
				return err
			}
		}
		if asked.this && p.request.Page.Project != "" && !settled {
			return ask("Which issue do you mean? Give its key, or ask from its page.")
		}
		asked.described = !asked.create
	}
	if asked.children {
		parents := p.named
		if asked.selected {
			parents = slices.Concat(parents, slices.DeleteFunc(slices.Clone(p.selected), func(key string) bool { return slices.Contains(parents, key) }))
		}
		if page := p.request.Page.Issue; page != "" && (asked.this || len(parents) == 0) && !slices.Contains(parents, page) {
			parents = append(slices.Clone(parents), page)
		}
		for _, parent := range parents {
			var children []Issue
			if err := reading(p.ctx, p.source, "Read the sub-issues of "+parent, func() (string, error) {
				var err error
				children, _, err = p.source.Issues(p.ctx, Filter{Parent: parent})
				return "", err
			}); err != nil {
				return err
			}
			kept := 0
			if err := p.keepMatching(children, func(key string) {
				p.children[key] = !slices.Contains(p.targets, key)
				add(key)
				kept++
			}); err != nil {
				return err
			}
			switch {
			case kept != 0 || p.notParent[parent]:
			case len(children) == 0:
				p.empty = append(p.empty, parent+" has no sub-issues.")
			default:
				p.empty = append(p.empty, parent+" has no sub-issue that fits.")
			}
		}
		p.grouped = !pointed && !asked.mixed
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
	kept := 0
	var shared []string
	if err := p.keepMatching(candidates, func(key string) {
		if _, child := p.children[key]; child {
			shared = append(shared, key)
		} else {
			kept++
		}
		add(key)
	}); err != nil {
		return err
	}
	empty := strings.Join(append(slices.Clone(p.empty), ""), " ")
	if len(p.targets) == 0 && !asked.create && all > len(candidates) {
		return ask("%sI looked at the %d issues closest to your words, out of %d in %s, and none fits. Which issue do you mean? A label, a status or a person narrows it.", empty, len(candidates), all, filter.Project)
	}
	if len(p.targets) == 0 && !asked.create {
		return ask("%sI found no issue in %s that fits. Which issues do you mean?", empty, filter.Project)
	}
	if kept == 0 {
		also, err := p.alsoDescribed(shared)
		if err != nil {
			return err
		}
		if !also {
			p.empty = append(p.empty, "I found no issue in "+filter.Project+" that fits the issues you describe.")
		}
	}
	p.grouped = !pointed && !asked.mixed
	return nil
}

func (p *planner) alsoDescribed(keys []string) (bool, error) {
	if len(keys) == 0 {
		return false, nil
	}
	questions := map[string]agentloop.Question{}
	for _, key := range keys {
		questions["also:"+key] = noul("Leave aside that issue `issues.%s` is a sub-issue that `request` asks to change. Is it also one of the further issues that `request` describes in words, such as by a label, a kind, a subject, a status, a priority or an assignee? Compare its labels, title, status, priority and assignee as they are now.", key)
	}
	found, err := p.decide(map[string]any{"issues": p.shown(keys)}, questions)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(keys, func(key string) bool { return found["also:"+key].Noul > clearly }), nil
}

func (p *planner) settleTargets(shown []string) (others, parent bool, err error) {
	questions := map[string]agentloop.Question{
		"others": noul("Does `request` ask to change further existing issues, beside those in `issues` and their sub-issues, which it describes in words and not by key, such as every open bug, the triage issues or the login bugs? Words such as this, it or here mean the open page's issue."),
	}
	for _, key := range p.targets {
		questions[key] = noul("Does `request` ask to change issue `issues.%s` itself? Answer no when it only names it as the parent, the place or the blocker of the issues it asks to change.", key)
		questions["children:"+key] = noul("Does `request` ask to change the sub-issues or children that issue `issues.%s` has now, as a group or by a description such as the open ones under it? Answer no when it only asks to put issues under it.", key)
	}
	found, err := p.decide(map[string]any{"issues": p.shown(shown)}, questions)
	if err != nil {
		return false, false, err
	}
	p.notParent = map[string]bool{}
	for _, key := range p.targets {
		p.notParent[key] = !found.yes("children:" + key)
		parent = parent || found.yes("children:"+key)
	}
	p.targets = slices.DeleteFunc(p.targets, func(key string) bool { return !found.yes(key) })
	return found.yes("others"), parent, nil
}

func (p *planner) candidates(filter Filter, assignee string) (kept []Issue, all int, err error) {
	err = reading(p.ctx, p.source, "Checked the issues in "+filter.Project, func() (string, error) {
		var ended string
		kept, all, ended, err = p.nearest(filter, assignee)
		return ended, err
	})
	if err != nil {
		return nil, 0, err
	}
	return kept, all, nil
}

func (p *planner) nearest(filter Filter, assignee string) (kept []Issue, all int, ended string, err error) {
	found, all, err := p.source.Issues(p.ctx, filter)
	if err != nil {
		return nil, 0, "", err
	}
	read := len(found)
	if assignee == unlisted {
		return nil, 0, "", unlistedAsk()
	}
	if assignee != anyone {
		found = slices.DeleteFunc(found, func(issue Issue) bool {
			return assignee == nobody && issue.Assignee != nil || assignee != nobody && (issue.Assignee == nil || *issue.Assignee != assignee)
		})
		if read == all {
			all = len(found)
		}
	}
	if len(found) <= maxCandidates && read >= all {
		return found, all, fmt.Sprintf("Checked %s in %s", counted(len(found), "issue"), filter.Project), nil
	}
	nearest, err := p.source.Closest(p.ctx, filter.Project, p.typed)
	if err != nil {
		return nil, 0, "", err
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
	return kept, all, fmt.Sprintf("Checked only the %d of %d issues in %s closest to your words, so others may fit too", len(kept), all, filter.Project), nil
}

const picksByLabel = "picks"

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
			questions["label:"+label] = choice(map[string]string{
				picksByLabel: fmt.Sprintf("It picks the issues to change by it: the issues that carry the label `%s`, or issues it calls %s issues, of the kind or subject that the label marks.", label, label),
				"changes":    fmt.Sprintf("It asks to add the label `%s` to issues or to take it off.", label),
				"other":      "It uses the word in another sense: not to pick which issues change, nor to add or remove the label.",
			}, "How does `request` use the word `%s`, which is also a label of the project?", label)
		}
	}
	found, err := p.decide(map[string]any{}, questions)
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
		if answer := found["label:"+label]; answer.Choice == picksByLabel && chosenLikelihood(answer) > 0.9 {
			filter.Labels = append(filter.Labels, label)
		}
	}
	return filter, sure("assignee"), nil
}

func (p *planner) keepMatching(candidates []Issue, add func(string)) error {
	return p.match(candidates, "", "Is issue `issues.%s` one of the issues that `request` describes and asks to change? Compare its labels, title, status, priority, assignee and parent as they are now with the description. A parent that `request` asks it to get is part of the change, not of the description. Every status but done is open. A label can name the kind or the subject.", add)
}

func (p *planner) mention(asked intent) error {
	ties := asked.fields["block"] || asked.fields["unblock"] || asked.fields["parent"]
	given := len(p.named)
	if asked.this && p.request.Page.Issue != "" && !slices.Contains(p.named, p.request.Page.Issue) {
		given++
	}
	if !(asked.titled && (ties || asked.create) || ties && !asked.create && given < 2) {
		return nil
	}
	projects := p.projectOptions()
	var candidates []Issue
	for _, project := range slices.Sorted(maps.Keys(projects)) {
		found, _, err := p.candidates(Filter{Project: project}, anyone)
		if err != nil {
			return err
		}
		candidates = append(candidates, found...)
	}
	candidates = slices.DeleteFunc(candidates, func(issue Issue) bool { return slices.Contains(p.named, issue.Key) })
	slices.SortStableFunc(candidates, func(a, b Issue) int { return sharedWords(p.said, b.Title) - sharedWords(p.said, a.Title) })
	candidates = candidates[:min(len(candidates), batchSize)]
	found := 0
	if err := p.match(candidates, "titled:", "Is issue `issues.%s` an existing issue that `request` names by its title or subject, and not by its key, in one of these roles: an issue that blocks or waits for another; the parent that issues or a new issue are to go under or become sub-issues of; the issue to split? Compare its title with the words of `request`.", func(key string) {
		p.named = append(p.named, key)
		found++
	}); err != nil {
		return err
	}
	if asked.create {
		given++
	}
	switch {
	case !asked.titled || found != 0 || given >= 2:
		return nil
	case len(projects) == 0:
		return ask("Which issue do you mean? Give its key, or the project to look in.")
	default:
		return ask("I found no issue by that title. Which issue do you mean? Give its key.")
	}
}

func (p *planner) match(candidates []Issue, prefix, question string, add func(string)) error {
	for batch := range slices.Chunk(candidates, batchSize) {
		listed := make(map[string]Issue, len(batch))
		questions := make(map[string]agentloop.Question, len(batch))
		for _, issue := range batch {
			listed[issue.Key] = issue
			questions[prefix+issue.Key] = noul(question, issue.Key)
		}
		found, err := p.decide(map[string]any{"issues": listed}, questions)
		if err != nil {
			return err
		}
		for _, issue := range batch {
			if found.yes(prefix + issue.Key) {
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
		if key == p.request.Page.Project || text.NamesProject(p.said, key, name) {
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

func (p *planner) earlier() (string, error) {
	var keys []string
	for at := len(p.done) - 1; at >= 0; at-- {
		for _, key := range issueKeys(p.done[at]) {
			if slices.Contains(keys, key) {
				continue
			}
			found, err := p.load(key)
			if err != nil {
				return "", err
			}
			if found {
				keys = append(keys, key)
			}
		}
	}
	switch len(keys) {
	case 0:
		return "", nil
	case 1:
		return keys[0], nil
	}
	options := map[string]string{none: "None of these: `request` means another issue, or none."}
	for _, key := range keys {
		options[key] = key + ": " + p.issues[key].Title
	}
	found, err := p.decide(map[string]any{}, map[string]agentloop.Question{
		"earlier": choice(options, "`request` speaks of an issue as it or this, names no key, and its page shows no issue. Which issue that `already_done` changed does it mean?"),
	})
	if err != nil {
		return "", err
	}
	if pick := found["earlier"]; pick.Choice != none && chosenLikelihood(pick) > likely {
		return pick.Choice, nil
	}
	return "", nil
}
