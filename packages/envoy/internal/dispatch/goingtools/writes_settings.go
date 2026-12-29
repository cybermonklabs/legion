package goingtools

import (
	"encoding/json"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/toolspec"
)

// Setting is a change to how Dispatch is set up rather than to an issue: a project, the
// settings it carries, who may see it, or whether a person is a full member. The row's item
// is the project's key, or the person's login where the change names no project.
const Setting WriteClass = "setting"

const (
	projectsPath      = "/api/v2/projects"
	projectPath       = projectsPath + "/{key}"
	projectAccessPath = projectPath + "/access"
	accessPersonPath  = projectAccessPath + "/persons/{email}"
	memberPath        = "/api/v2/members/{email}"

	newIssueSettingsPath   = "/api/v2/settings/new-issue"
	deliverySettingsPath   = "/api/v2/settings/delivery"
	legionDaemonPath       = projectPath + "/legion/daemon"
	architectureSyncPath   = projectPath + "/architecture-syncs"
	architectureSourcePath = projectPath + "/architecture-sources/{owner}/{repo}"
)

// settingSpecs describes the operations the command bar has that no agent tool offers. They
// are not part of toolspec.DispatchTools, so no agent reads them and no CLI command answers
// to them; they exist because a person reaches these routes from the dashboard.
var settingSpecs = []toolspec.DispatchTool{
	{
		Name: "dispatch_project_update",
		Description: "Change a project's settings: the person unassigned work falls to, the repository its " +
			"issues take by default, and whether its sessions must be proved. A project cannot be renamed " +
			"or deleted. Name the project and each setting to change.",
		Arguments: []toolspec.ToolField{
			{Name: "project", Kind: toolspec.ToolFieldString, Required: true, Description: "The project's key."},
			{Name: "default_assignee", Kind: toolspec.ToolFieldString,
				Description: "The login of the person unassigned issues and asks fall to. They must have signed in."},
			{Name: "default_repository", Kind: toolspec.ToolFieldString, Nullable: true,
				Description: `The repository new issues take, as "owner/name". Null clears it.`},
			{Name: "proven_sessions", Kind: toolspec.ToolFieldBoolean,
				Description: "Whether the project's role holders must be published on a proved session."},
		},
		Example: json.RawMessage(`{"project":"CORE","default_assignee":"ada@example.com"}`),
	},
	{
		Name: "dispatch_project_access",
		Description: "Give a project to another person, change whether every full member sees it, or both. " +
			"Its owner or an administrator does this.",
		Arguments: []toolspec.ToolField{
			{Name: "project", Kind: toolspec.ToolFieldString, Required: true, Description: "The project's key."},
			{Name: "owner", Kind: toolspec.ToolFieldString,
				Description: "The login of the full member to give the project to. They must have signed in."},
			{Name: "visibility", Kind: toolspec.ToolFieldEnum, Values: []string{"public", "private"},
				Description: "public: every full member sees the project. private: its owner and the people its list names."},
		},
		Example: json.RawMessage(`{"project":"CORE","owner":"ada@example.com"}`),
	},
	{
		Name: "dispatch_project_member",
		Description: "Name a person on a project's list, so they see it, or take them off it. Its owner or " +
			"an administrator does this. Set remove true to take the person off the list.",
		Arguments: []toolspec.ToolField{
			{Name: "project", Kind: toolspec.ToolFieldString, Required: true, Description: "The project's key."},
			{Name: "person", Kind: toolspec.ToolFieldString, Required: true, Description: "The person's login."},
			{Name: "remove", Kind: toolspec.ToolFieldBoolean,
				Description: "True takes the person off the project's list. Absent or false names them on it."},
		},
		Example: json.RawMessage(`{"project":"CORE","person":"ada@example.com"}`),
	},
	{
		Name: "dispatch_member_kind",
		Description: "Make a person a full member, who sees every public project, or a restricted member, who " +
			"sees only the projects whose lists name them. An administrator signed in as themselves does this.",
		Arguments: []toolspec.ToolField{
			{Name: "person", Kind: toolspec.ToolFieldString, Required: true, Description: "The person's login."},
			{Name: "member_kind", Kind: toolspec.ToolFieldEnum, Required: true, Values: []string{"full", "restricted"},
				Description: "full: sees every public project. restricted: sees only the projects whose lists name them."},
		},
		Example: json.RawMessage(`{"person":"ada@example.com","member_kind":"full"}`),
	},
	{
		Name: "dispatch_new_issue_settings",
		Description: "Change what a new issue carries when Dispatch files it from the dashboard: the label " +
			"it takes and the conversation it is filed from. Set clear true to leave both unset.",
		Arguments: []toolspec.ToolField{
			{Name: "label", Kind: toolspec.ToolFieldString,
				Description: "The label a new issue takes. An empty string gives it none."},
			{Name: "session", Kind: toolspec.ToolFieldString,
				Description: "The session whose conversation a new issue is filed from. An empty string gives it none."},
			{Name: "clear", Kind: toolspec.ToolFieldBoolean, Description: "True leaves a new issue with neither."},
		},
		Example: json.RawMessage(`{"label":"triage","session":""}`),
	},
	{
		Name: "dispatch_delivery_settings",
		Description: "Change where Dispatch reads delivery from: the repository and workflow of the deploy, " +
			"the workflow of the pull-request checks, the jobs production is read from, and whose pull " +
			"requests count. Name each value to change; the rest stay as they stand.",
		Arguments: []toolspec.ToolField{
			{Name: "deploy_repository", Kind: toolspec.ToolFieldString,
				Description: `The repository the deploy runs in, as "owner/name".`},
			{Name: "deploy_workflow", Kind: toolspec.ToolFieldString, Description: "The path of the deploy's workflow."},
			{Name: "production_jobs", Kind: toolspec.ToolFieldArray,
				Item:        &toolspec.ToolField{Kind: toolspec.ToolFieldString},
				Description: "The names of the jobs a production deploy is read from."},
			{Name: "checks_workflow", Kind: toolspec.ToolFieldString,
				Description: "The path of the workflow of the pull-request checks."},
			{Name: "authors", Kind: toolspec.ToolFieldArray,
				Item:        &toolspec.ToolField{Kind: toolspec.ToolFieldString},
				Description: "The logins whose pull requests the delivery figures count."},
		},
		Example: json.RawMessage(`{"deploy_repository":"acme/ferry","deploy_workflow":".github/workflows/deploy.yml"}`),
	},
	{
		Name: "dispatch_legion_daemon",
		Description: "Give a project's Legion daemon the address it reads its state from, or take the " +
			"daemon off the project. Set remove true to take it off.",
		Arguments: []toolspec.ToolField{
			{Name: "project", Kind: toolspec.ToolFieldString, Required: true, Description: "The project's key."},
			{Name: "state_url", Kind: toolspec.ToolFieldString, Description: "The address the daemon reads its state from."},
			{Name: "remove", Kind: toolspec.ToolFieldBoolean, Description: "True takes the daemon off the project."},
		},
		Example: json.RawMessage(`{"project":"CORE","state_url":"https://example.com/state.json"}`),
	},
	{
		Name: "dispatch_architecture_repository",
		Description: "Name a repository whose architecture a project reads, with the branch it is read from, " +
			"or take the repository off the project. Set remove true to take it off.",
		Arguments: []toolspec.ToolField{
			{Name: "project", Kind: toolspec.ToolFieldString, Required: true, Description: "The project's key."},
			{Name: "owner", Kind: toolspec.ToolFieldString, Required: true, Description: "The repository's owner."},
			{Name: "repository", Kind: toolspec.ToolFieldString, Required: true, Description: "The repository's name."},
			{Name: "branch", Kind: toolspec.ToolFieldString, Description: "The branch the architecture is read from."},
			{Name: "remove", Kind: toolspec.ToolFieldBoolean, Description: "True takes the repository off the project."},
		},
		Example: json.RawMessage(`{"project":"CORE","owner":"acme","repository":"ferry","branch":"main"}`),
	},
}

// settingWrites binds each setting operation to the routes the person's own click takes.
// Every one of them changes how Dispatch is set up, so every one waits for the person.
var settingWrites = map[string]fieldWrite{
	"dispatch_project": {
		class: Setting, undo: NotUndone, event: "project.created", alwaysAsks: true,
		routes: []Route{{Method: http.MethodPost, Pattern: projectsPath}},
	},
	"dispatch_project_update": {
		class: Setting, undo: WriteBack, event: "project.updated", alwaysAsks: true,
		routes: []Route{{
			Method: http.MethodPatch, Pattern: projectPath, Path: map[string]string{"key": "project"},
			UndoRoutes: []string{http.MethodPatch + " " + projectPath},
		}},
	},
	"dispatch_project_access": {
		class: Setting, undo: WriteBack, event: "project.access_changed", alwaysAsks: true,
		routes: []Route{{
			Method: http.MethodPut, Pattern: projectAccessPath, Path: map[string]string{"key": "project"},
			UndoRoutes: []string{http.MethodPut + " " + projectAccessPath},
		}},
	},
	"dispatch_project_member": {
		class: Setting, undo: Reverse, event: "project.access_changed", alwaysAsks: true,
		routes: []Route{
			{
				Method: http.MethodDelete, Pattern: accessPersonPath, WhenArgument: "remove", WhenValue: true,
				Path:       map[string]string{"key": "project", "email": "person"},
				UndoRoutes: []string{http.MethodPut + " " + accessPersonPath},
			},
			{
				Method: http.MethodPut, Pattern: accessPersonPath,
				Path:       map[string]string{"key": "project", "email": "person"},
				UndoRoutes: []string{http.MethodDelete + " " + accessPersonPath},
			},
		},
	},
	"dispatch_member_kind": {
		class: Setting, undo: WriteBack, event: "member.updated", alwaysAsks: true,
		routes: []Route{{
			Method: http.MethodPut, Pattern: memberPath, Path: map[string]string{"email": "person"},
			UndoRoutes: []string{http.MethodPut + " " + memberPath},
		}},
	},
	"dispatch_new_issue_settings": {
		class: Setting, undo: NotUndone, event: "settings.updated", alwaysAsks: true,
		routes: []Route{
			{
				Method: http.MethodDelete, Pattern: newIssueSettingsPath,
				WhenArgument: "clear", WhenValue: true,
			},
			{Method: http.MethodPut, Pattern: newIssueSettingsPath},
		},
	},
	"dispatch_delivery_settings": {
		class: Setting, undo: NotUndone, event: "settings.updated", alwaysAsks: true,
		routes: []Route{{Method: http.MethodPut, Pattern: deliverySettingsPath}},
	},
	"dispatch_legion_daemon": {
		class: Setting, undo: Reverse, event: "project.legion_changed", alwaysAsks: true,
		routes: []Route{
			{
				Method: http.MethodDelete, Pattern: legionDaemonPath, WhenArgument: "remove", WhenValue: true,
				Path:       map[string]string{"key": "project"},
				UndoRoutes: []string{http.MethodPut + " " + legionDaemonPath},
			},
			{
				Method: http.MethodPut, Pattern: legionDaemonPath, Path: map[string]string{"key": "project"},
				UndoRoutes: []string{http.MethodDelete + " " + legionDaemonPath},
			},
		},
	},
	"dispatch_architecture_repository": {
		class: Setting, undo: NotUndone, event: "project.architecture_source_changed", alwaysAsks: true,
		routes: []Route{
			{
				Method: http.MethodDelete, Pattern: architectureSourcePath, WhenArgument: "remove", WhenValue: true,
				Path: map[string]string{"key": "project", "owner": "owner", "repo": "repository"},
			},
			{
				Method: http.MethodPut, Pattern: architectureSourcePath,
				Path: map[string]string{"key": "project", "owner": "owner", "repo": "repository"},
			},
		},
	},
	"dispatch_architecture_sync": {
		class: Setting, undo: NotUndone, event: "project.architecture_synced", alwaysAsks: true,
		routes: []Route{{
			Method: http.MethodPost, Pattern: architectureSyncPath, Path: map[string]string{"key": "project"},
		}},
	},
}

// settingTool returns a setting operation, whether its specification is generated for the
// agent tools or belongs to the command bar alone.
func settingTool(name string) (Tool, bool) {
	write, bound := settingWrites[name]
	if !bound {
		return Tool{}, false
	}
	if index, generated := specIndex[name]; generated {
		return write.tool(toolspec.DispatchTools[index]), true
	}
	for _, spec := range settingSpecs {
		if spec.Name == name {
			return write.tool(spec), true
		}
	}
	return Tool{}, false
}

// appendSettingWrites adds the operations the command bar has alone, after the generated
// ones. A setting operation that an agent tool also names is listed in generated order.
func appendSettingWrites(writes []Tool) []Tool {
	for _, spec := range settingSpecs {
		if _, generated := specIndex[spec.Name]; generated {
			continue
		}
		if write, bound := settingWrites[spec.Name]; bound {
			writes = append(writes, write.tool(spec))
		}
	}
	return writes
}
