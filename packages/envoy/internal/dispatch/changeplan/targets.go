package changeplan

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
	found, err := p.decide(map[string]any{"issues": p.shown(p.targets)}, questions)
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
		if found["label:"+label].Noul > 0.9 {
			filter.Labels = append(filter.Labels, label)
		}
	}
	return filter, sure("assignee"), nil
}

func (p *planner) keepMatching(candidates []Issue, add func(string)) error {
	return p.match(candidates, "", "Is issue `issues.%s` one of the issues that `request` describes and asks to change? Compare its labels, title, status, priority and assignee as they are now with the description. Every status but done is open. A label can name the kind or the subject.", add)
}

func (p *planner) mention(asked intent) error {
	ties := asked.fields["block"] || asked.fields["unblock"] || asked.fields["parent"]
	given := len(p.named)
	if asked.this && p.request.Issue != "" && !slices.Contains(p.named, p.request.Issue) {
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
