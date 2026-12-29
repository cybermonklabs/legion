package goingplan

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
)

const (
	projectCreate = "dispatch_project"
	projectUpdate = "dispatch_project_update"
	projectAccess = "dispatch_project_access"
	projectMember = "dispatch_project_member"
	memberKind    = "dispatch_member_kind"
)

// projectSnapshot is what a setting row reads of its project before the change: the settings
// the project carries, who owns it, who sees it, and whose logins its list names.
type projectSnapshot struct {
	Key               string   `json:"key"`
	DefaultAssignee   string   `json:"default_assignee"`
	DefaultRepository *string  `json:"default_repository"`
	ProvenSessions    bool     `json:"proven_sessions"`
	Owner             string   `json:"owner"`
	Visibility        string   `json:"visibility"`
	People            []string `json:"people"`
}

// personSnapshot is what a setting row reads of the person it names.
type personSnapshot struct {
	Login      string `json:"login"`
	MemberKind string `json:"member_kind"`
}

func settingArgumentProblem(tool string, args map[string]any) error {
	switch tool {
	case projectCreate:
		if !hasText(args["key"]) || !hasText(args["name"]) {
			return refusal("creating a project needs a key and a name")
		}
	case projectUpdate:
		if !namesOne(args, "default_assignee", "default_repository", "proven_sessions") {
			return refusal("name a setting to change: default_assignee, default_repository or proven_sessions")
		}
	case projectAccess:
		if !namesOne(args, "owner", "visibility") {
			return refusal("name the owner to give the project to, the visibility to set, or both")
		}
	}
	return nil
}

func namesOne(args map[string]any, names ...string) bool {
	return slices.ContainsFunc(names, func(name string) bool {
		_, named := args[name]
		return named
	})
}

// readSettingTarget reads the project or the person the row names through the person's own
// visibility, and builds the body the route takes. A create reads nothing: its project does
// not exist yet.
func readSettingTarget(ctx context.Context, lookups Lookups, tool goingtools.Tool, args map[string]any, change *fieldChange) error {
	if tool.Spec.Name == projectCreate {
		change.project = strings.ToUpper(strings.TrimSpace(args["key"].(string)))
		change.body = pickFields(args, "key", "name", "default_assignee")
		return nil
	}
	if reference, named := args["project"].(string); named {
		project, err := readPlanItem[projectSnapshot](ctx, lookups, "project", reference)
		if err != nil {
			return err
		}
		if project.Key == "" {
			return fmt.Errorf("project lookup %q returned no key", reference)
		}
		change.project, change.settings = project.Key, project
	}
	if reference, named := args["person"].(string); named {
		person, err := readPlanItem[personSnapshot](ctx, lookups, "person", reference)
		if err != nil {
			return err
		}
		if person.Login == "" {
			return fmt.Errorf("person lookup %q returned no login", reference)
		}
		change.person, change.member = person.Login, person
	}
	switch tool.Spec.Name {
	case projectUpdate:
		change.body = pickFields(args, "default_assignee", "default_repository", "proven_sessions")
	case projectAccess:
		change.body = pickFields(args, "owner", "visibility")
	case memberKind:
		change.body = pickFields(args, "member_kind")
	}
	return nil
}

// settingItem is the record a setting row acts on as the person sees it: the project's key,
// or the person's login where the change names no project.
func settingItem(change fieldChange) string {
	if change.project != "" {
		return change.project
	}
	return change.person
}

// observeSetting says what the person reads beside a setting row: the names of what changes,
// what each holds now, and what the row would leave.
func observeSetting(tool goingtools.Tool, args map[string]any, change fieldChange) (fields []string, before, after any) {
	switch tool.Spec.Name {
	case projectCreate:
		return []string{"project"}, nil, change.body
	case projectMember:
		listed := slices.Contains(change.settings.People, change.person)
		remove, _ := args["remove"].(bool)
		return []string{"listed"}, map[string]any{"listed": listed}, map[string]any{"listed": !remove}
	case memberKind:
		return []string{"member_kind"},
			map[string]any{"member_kind": change.member.MemberKind},
			map[string]any{"member_kind": args["member_kind"]}
	}
	held := map[string]any{
		"default_assignee":   change.settings.DefaultAssignee,
		"default_repository": repositoryValue(change.settings.DefaultRepository),
		"proven_sessions":    change.settings.ProvenSessions,
		"owner":              change.settings.Owner,
		"visibility":         change.settings.Visibility,
	}
	fields = slices.Sorted(maps.Keys(change.body))
	was, wants := make(map[string]any, len(fields)), make(map[string]any, len(fields))
	for _, field := range fields {
		was[field], wants[field] = held[field], change.body[field]
	}
	return fields, was, wants
}

func repositoryValue(repository *string) any {
	if repository == nil {
		return nil
	}
	return *repository
}
