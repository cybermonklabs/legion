package changeplan

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going/agentwire"
)

const (
	settingGate = "setting"
	settingPick = "setting_operation"
)

// settingChoices are the changes the bar makes to how Dispatch is set up rather than to an
// issue. The planner picks one of them, or asks.
var settingChoices = map[string]string{
	"project_create": "`request` asks to create a new project of Dispatch",
	"project_update": "`request` asks to change a project's default assignee, the repository its issues take by default, or whether its sessions must be proved",
	"project_access": "`request` asks to give a project to another person, or to change whether every full member sees it",
	"project_member": "`request` asks to name a person on a project's list of the people who may see it, or to take them off that list",
	"member_kind":    "`request` asks to make a person a full member of this Dispatch, or a restricted one",
}

var (
	projectKeyWord = regexp.MustCompile(`\b[A-Z][A-Z0-9]{1,8}\b`)
	repositoryWord = regexp.MustCompile(`\b[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+\b`)
	namedPhrase    = regexp.MustCompile(`(?i)\b(?:called|named)\s+"?([^".,;]+)"?`)
	quotedPhrase   = regexp.MustCompile(`"([^"]+)"`)
)

// settingChanges plans one change to how Dispatch is set up. It answers done when it planned a
// change or asked the person a question, so the issue planner never reads such a request. It
// never guesses: where the typed judgments are unsure, or the request leaves out a value the
// route needs, it asks instead.
func (p *planner) settingChanges(asked intent) (*agentwire.PlanProposal, bool, error) {
	if !asked.fields[settingGate] {
		return nil, false, nil
	}
	if asked.create || len(asked.actions) != 0 || len(asked.fields) > 1 {
		p.gone = append(p.gone, "the part of the request that changes issues, which goes in a plan of its own")
		if err := p.source.Note(p.ctx, "Left out: a change of how Dispatch is set up is planned on its own"); err != nil {
			return nil, true, err
		}
	}
	picked, err := p.decide(map[string]any{"projects": p.projects, "people": p.people}, map[string]agentloop.Question{
		settingPick: choice(settingChoices, "Which one of these changes does `request` ask for?"),
	})
	if err != nil {
		return nil, true, err
	}
	operation := picked.pick(settingPick)
	if _, known := settingChoices[operation]; !known || picked[settingPick].Confidence <= likely {
		return nil, true, ask("I can create a project, change a project's settings, give it to another person, change who " +
			"sees it, name a person on its list or take them off it, and make a person a full or a restricted member. " +
			"Which of those should I do?")
	}
	tool, arguments, summary, err := p.settingChange(operation)
	if err != nil {
		return nil, true, err
	}
	if err := p.change(tool, arguments); err != nil {
		return nil, true, err
	}
	return &agentwire.PlanProposal{Summary: summary, Changes: p.changes}, true, nil
}

func (p *planner) settingChange(operation string) (string, map[string]any, string, error) {
	if operation == "project_create" {
		return p.newProjectChange()
	}
	if operation == "member_kind" {
		person, err := p.settingPerson("Which person does `request` name?")
		if err != nil {
			return "", nil, "", err
		}
		kind, err := p.decide(map[string]any{"people": p.people}, map[string]agentloop.Question{
			"kind": choice(map[string]string{
				"full":       "`request` asks to make the person a full member, who sees every public project",
				"restricted": "`request` asks to make the person a restricted member, who sees only the projects whose lists name them",
			}, "Which kind of member does `request` ask to make %s?", person),
		})
		if err != nil {
			return "", nil, "", err
		}
		if kind.pick("kind") == "" || kind["kind"].Confidence <= likely {
			return "", nil, "", ask("Should %s be a full member or a restricted member?", person)
		}
		return "dispatch_member_kind", map[string]any{"person": person, "member_kind": kind.pick("kind")},
			fmt.Sprintf("Make %s a %s member.", person, kind.pick("kind")), nil
	}
	project, err := p.settingProject()
	if err != nil {
		return "", nil, "", err
	}
	switch operation {
	case "project_member":
		person, err := p.settingPerson("Which person does `request` name?")
		if err != nil {
			return "", nil, "", err
		}
		off, err := p.decide(map[string]any{}, map[string]agentloop.Question{
			"remove": noul("Does `request` ask to take %s off %s's list, rather than to name them on it?", person, project),
		})
		if err != nil {
			return "", nil, "", err
		}
		arguments := map[string]any{"project": project, "person": person}
		if off.yes("remove") {
			arguments["remove"] = true
			return "dispatch_project_member", arguments,
				fmt.Sprintf("Take %s off %s's list.", person, project), nil
		}
		return "dispatch_project_member", arguments, fmt.Sprintf("Name %s on %s's list.", person, project), nil
	case "project_access":
		return p.projectAccessChange(project)
	default:
		return p.projectUpdateChange(project)
	}
}

func (p *planner) projectAccessChange(project string) (string, map[string]any, string, error) {
	found, err := p.decide(map[string]any{"people": p.people}, map[string]agentloop.Question{
		"owner": noul("Does `request` ask to give %s to another person, or to change who owns it?", project),
		"visibility": choice(map[string]string{
			"public":    "`request` asks that every full member sees the project",
			"private":   "`request` asks that only its owner and the people its list names see the project",
			"unchanged": "`request` does not ask to change who sees the project",
		}, "What does `request` ask about who sees %s?", project),
	})
	if err != nil {
		return "", nil, "", err
	}
	arguments, said := map[string]any{"project": project}, []string(nil)
	if found.yes("owner") {
		owner, err := p.settingPerson("Which person does `request` ask to give the project to?")
		if err != nil {
			return "", nil, "", err
		}
		arguments["owner"], said = owner, append(said, "give it to "+owner)
	}
	if visibility := found.pick("visibility"); visibility == "public" || visibility == "private" {
		if found["visibility"].Confidence <= likely {
			return "", nil, "", ask("Should %s be public, so that every full member sees it, or private?", project)
		}
		arguments["visibility"], said = visibility, append(said, "make it "+visibility)
	}
	if len(said) == 0 {
		return "", nil, "", ask("Should I give %s to another person, change who sees it, or both?", project)
	}
	return "dispatch_project_access", arguments, fmt.Sprintf("On %s, %s.", project, strings.Join(said, " and ")), nil
}

func (p *planner) projectUpdateChange(project string) (string, map[string]any, string, error) {
	found, err := p.decide(map[string]any{"people": p.people}, map[string]agentloop.Question{
		"assignee": noul("Does `request` ask to change who unassigned issues and asks of %s fall to, its default assignee?", project),
		"proven": choice(map[string]string{
			"on":        "`request` asks to turn the project's proven-sessions setting on",
			"off":       "`request` asks to turn the project's proven-sessions setting off",
			"unchanged": "`request` does not ask about the project's proven-sessions setting",
		}, "What does `request` ask about whether %s's sessions must be proved?", project),
		"repository": noul("Does `request` ask to change or clear the repository that %s's new issues take by default?", project),
		"clear":      noul("Does `request` ask to clear, remove or unset the default repository rather than set it to a named one?"),
	})
	if err != nil {
		return "", nil, "", err
	}
	arguments, said := map[string]any{"project": project}, []string(nil)
	if found.yes("assignee") {
		assignee, err := p.settingPerson("Which person does `request` name as the default assignee?")
		if err != nil {
			return "", nil, "", err
		}
		arguments["default_assignee"], said = assignee, append(said, "its unassigned work falls to "+assignee)
	}
	if proven := found.pick("proven"); proven == "on" || proven == "off" {
		if found["proven"].Confidence <= likely {
			return "", nil, "", ask("Should %s's proven-sessions setting be on or off?", project)
		}
		arguments["proven_sessions"], said = proven == "on", append(said, "its proven-sessions setting is "+proven)
	}
	if found.yes("repository") {
		if found.yes("clear") {
			arguments["default_repository"], said = nil, append(said, "it has no default repository")
		} else {
			named := slices.Compact(repositoryWord.FindAllString(p.said, -1))
			if len(named) != 1 {
				return "", nil, "", ask(`Which repository should %s take by default, as "owner/name"?`, project)
			}
			arguments["default_repository"], said = named[0], append(said, "its issues take "+named[0])
		}
	}
	if len(said) == 0 {
		return "", nil, "", ask("What should change about %s: its default assignee, the repository its issues take, or whether its sessions must be proved?", project)
	}
	return "dispatch_project_update", arguments, fmt.Sprintf("On %s, %s.", project, strings.Join(said, ", and ")), nil
}

func (p *planner) newProjectChange() (string, map[string]any, string, error) {
	held := projectKeys(p.projects)
	var key string
	for _, word := range projectKeyWord.FindAllString(p.said, -1) {
		if slices.Contains(held, word) || word == key {
			continue
		}
		if key != "" {
			return "", nil, "", ask("Which key should the new project take, and what should it be called?")
		}
		key = word
	}
	name := ""
	if said := namedPhrase.FindStringSubmatch(p.said); said != nil {
		name = strings.TrimSpace(said[1])
	} else if said := quotedPhrase.FindStringSubmatch(p.said); said != nil {
		name = strings.TrimSpace(said[1])
	}
	if key == "" || name == "" {
		return "", nil, "", ask(`Which key should the new project take, and what should it be called, such as CORE called "Core"?`)
	}
	return "dispatch_project", map[string]any{"key": key, "name": name},
		fmt.Sprintf("Create the project %s, called %s.", key, name), nil
}

// settingProject is the project a setting row acts on: the one the request names by key, else
// the project of the page the person writes from. It asks where neither names one.
func (p *planner) settingProject() (string, error) {
	held := projectKeys(p.projects)
	var named []string
	for _, word := range projectKeyWord.FindAllString(p.said, -1) {
		if slices.Contains(held, word) && !slices.Contains(named, word) {
			named = append(named, word)
		}
	}
	switch {
	case len(named) == 1:
		return named[0], nil
	case len(named) == 0 && slices.Contains(held, p.request.Project):
		return p.request.Project, nil
	case len(named) == 0:
		return "", ask("Which project do you mean?")
	default:
		return "", ask("Which project do you mean, %s?", joined(named))
	}
}

// settingPerson is the person a setting row names. It asks where the request names none of the
// people this Dispatch knows, or where the typed judgment is unsure which it names.
func (p *planner) settingPerson(question string) (string, error) {
	if len(p.people) == 0 {
		return "", ask("I know of nobody to name. Who do you mean?")
	}
	options := make(map[string]string, len(p.people))
	for _, person := range p.people {
		options[person.Email] = fmt.Sprintf("`request` names %s (%s)", person.Name, person.Email)
	}
	found, err := p.decide(map[string]any{"people": p.people}, map[string]agentloop.Question{
		"person": choice(options, "%s", question),
	})
	if err != nil {
		return "", err
	}
	picked := found.pick("person")
	if _, known := options[picked]; !known || found["person"].Confidence <= likely {
		return "", ask("Which person do you mean?")
	}
	return picked, nil
}

func projectKeys(listed []string) []string {
	keys := make([]string, 0, len(listed))
	for _, line := range listed {
		key, _, _ := strings.Cut(line, " ")
		keys = append(keys, key)
	}
	return keys
}
