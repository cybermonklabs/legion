package projectcmd

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchclient"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/dispatchwire/projects"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/wholelist"
	"github.com/spf13/cobra"
)

const (
	settingTool            = "dispatch_config"
	settingSource          = "dispatch"
	settingProjectScope    = "project"
	settingDeploymentScope = "deployment"
	settingNoInput         = "None. The command does not read stdin."
	settingReadAuthority   = "Uses the caller's Dispatch credential and reads each setting with the caller's access."
	settingWriteAuthority  = "Needs the settings scope of the caller's Dispatch credential. The write records the acting session."
	settingUnknownExit     = 75
	settingUnknownMeaning  = "Dispatch may have taken the write. Read the setting before trying again."
	settingArgumentHelp    = "The setting: legion-daemon, default-repository, default-assignee, gated-steps, proven-sessions, " +
		"architecture-sources or spec-sources with --project KEY, or new-issue. A source is architecture-sources/OWNER/REPO or spec-sources/OWNER/REPO."
)

type settingRead int

const (
	settingReadLegionDaemon settingRead = iota
	settingReadProjectField
	settingReadArchitectureSources
	settingReadSpecSources
	settingReadNewIssue
)

type settingSpec struct {
	name        string
	scope       string
	readStep    string
	read        settingRead
	field       func(projects.SettingProject) any
	include     []string
	setStep     string
	deleteStep  string
	source      bool
	readOnly    string
	projectFlag string
}

var settingSpecs = []settingSpec{
	{name: "legion-daemon", scope: settingProjectScope, readStep: "read-legion-daemon", setStep: "set-legion-daemon", deleteStep: "delete-legion-daemon"},
	{name: "default-repository", scope: settingProjectScope, readStep: "list-project", read: settingReadProjectField,
		field: func(p projects.SettingProject) any { return p.DefaultRepository }, projectFlag: "--default-repository VALUE"},
	{name: "default-assignee", scope: settingProjectScope, readStep: "list-project-default-assignee", read: settingReadProjectField,
		field: func(p projects.SettingProject) any { return p.DefaultAssignee }, include: []string{"default_assignee"}, projectFlag: "--default-assignee VALUE"},
	{name: "gated-steps", scope: settingProjectScope, readStep: "list-project", read: settingReadProjectField,
		field: func(p projects.SettingProject) any { return p.GatedSteps }, readOnly: "gated-steps is read-only: the daemon publishes its configured steps at every boot."},
	{name: "proven-sessions", scope: settingProjectScope, readStep: "list-project", read: settingReadProjectField,
		field: func(p projects.SettingProject) any { return p.ProvenSessions }, projectFlag: "--proven-sessions on|off"},
	{name: "architecture-sources", scope: settingProjectScope, readStep: "list-architecture-source", read: settingReadArchitectureSources, setStep: "set-architecture-source", deleteStep: "delete-architecture-source", source: true},
	{name: "spec-sources", scope: settingProjectScope, readStep: "list-spec-source", read: settingReadSpecSources, setStep: "set-spec-source", deleteStep: "delete-spec-source", source: true},
	{name: "new-issue", scope: settingDeploymentScope, readStep: "read-new-issue", read: settingReadNewIssue, setStep: "set-new-issue", deleteStep: "delete-new-issue"},
}

var (
	settingProjectKey  = regexp.MustCompile(`^[A-Z][A-Z0-9]{1,9}$`)
	settingSourceOwner = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	settingSourceRepo  = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
)

type settingTarget struct {
	spec    *settingSpec
	name    string
	owner   string
	repo    string
	project string
}

func settingCommand(use, short string, operands int, names bool) *cobra.Command {
	cmd := &cobra.Command{Use: use, Short: short, Args: func(_ *cobra.Command, args []string) error {
		if len(args) == operands {
			return nil
		}
		switch operands {
		case 0:
			return clikit.Usage("setting list takes no SETTING or VALUE.")
		case 1:
			return clikit.Usage("Name one SETTING.")
		}
		return clikit.Usage("Name one SETTING and one VALUE.")
	}}
	cmd.Flags().String("project", "", "The project of a project setting, such as CORE")
	cmd.ValidArgsFunction = cobra.NoFileCompletions
	if names {
		cmd.ValidArgsFunction = completeSettingName
	}
	return cmd
}

func settingArguments(value bool) []clikit.Argument {
	arguments := []clikit.Argument{{Name: "SETTING", Binding: "setting", Description: settingArgumentHelp, Required: true}}
	if value {
		arguments = append(arguments, clikit.Argument{Name: "VALUE", Binding: "value", Required: true,
			Description: "The value: a URL for legion-daemon, a branch for a source, or a JSON object with string label and session for new-issue"})
	}
	return arguments
}

func completeSettingName(_ *cobra.Command, args []string, prefix string) ([]string, cobra.ShellCompDirective) {
	if len(args) != 0 {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	var names []string
	for _, spec := range settingSpecs {
		if strings.HasPrefix(spec.name, prefix) {
			names = append(names, spec.name)
		}
	}
	return names, cobra.ShellCompDirectiveNoFileComp
}

func settingProjectOf(x dispatchcli.Exec) (string, error) {
	flags := x.Command().Flags()
	project, _ := flags.GetString("project")
	if flags.Changed("project") && !settingProjectKey.MatchString(project) {
		return "", clikit.Usage("--project is not a project key: an uppercase letter, then 1 to 9 uppercase letters or digits, such as CORE.")
	}
	return project, nil
}

func settingTargetOf(verb, raw, project string) (settingTarget, error) {
	name, rest, hasRest := strings.Cut(raw, "/")
	i := slices.IndexFunc(settingSpecs, func(spec settingSpec) bool { return spec.name == name })
	if i < 0 {
		return settingTarget{}, clikit.Usage(fmt.Sprintf("Unknown setting %s.", raw))
	}
	spec := &settingSpecs[i]
	target := settingTarget{spec: spec, name: raw, project: project}
	if verb != "view" && spec.projectFlag != "" {
		return target, clikit.Usage(fmt.Sprintf("setting %s does not change %s, a field of the project. Use dispatch project update %s %s.",
			verb, name, cmp.Or(project, "KEY"), spec.projectFlag))
	}
	switch {
	case spec.scope == settingProjectScope && project == "":
		return target, clikit.Usage("A project setting requires --project.")
	case spec.scope == settingDeploymentScope && project != "":
		return target, clikit.Usage(fmt.Sprintf("%s is a deployment setting and takes no project.", name))
	}
	if verb == "view" {
		if hasRest {
			return target, clikit.Usage("view takes only a setting.")
		}
		return target, nil
	}
	if spec.readOnly != "" {
		return target, clikit.Usage(spec.readOnly)
	}
	if !spec.source {
		if hasRest {
			return target, clikit.Usage(fmt.Sprintf("Unexpected path after %s.", name))
		}
		return target, nil
	}
	owner, repo, ok := strings.Cut(rest, "/")
	if !hasRest || !ok || !settingSourceOwner.MatchString(owner) || !settingSourceRepo.MatchString(repo) || repo == "." || repo == ".." {
		return target, clikit.Usage(fmt.Sprintf("Use %s/owner/name to name a source.", name))
	}
	target.owner, target.repo = owner, repo
	return target, nil
}

func (t settingTarget) path() map[string]string {
	if t.project == "" {
		return nil
	}
	path := map[string]string{"key": t.project}
	if t.owner != "" {
		path["owner"], path["repo"] = t.owner, t.repo
	}
	return path
}

func settingValueText(value string) error {
	if utf8.ValidString(value) && strings.IndexByte(value, 0) < 0 {
		return nil
	}
	code, what := "INVALID_UTF8", "a byte that is not UTF-8"
	if utf8.ValidString(value) {
		code, what = "NUL_CHARACTER", "a NUL character (U+0000)"
	}
	return clikit.Failure(clikit.Problem{Code: code, Applied: clikit.AppliedNo, Detail: fmt.Sprintf("VALUE holds %s, which Dispatch cannot store.", what)})
}

func settingNewIssueOf(value string) (projects.SettingNewIssue, error) {
	if !json.Valid([]byte(value)) {
		return projects.SettingNewIssue{}, clikit.Usage("Expected valid JSON.")
	}
	keys, members, object := settingObject([]byte(value))
	if !object {
		return projects.SettingNewIssue{}, clikit.Usage("Expected a JSON object.")
	}
	var strays []string
	for _, key := range keys {
		if quoted := strconv.Quote(key); key != "label" && key != "session" && !slices.Contains(strays, quoted) {
			strays = append(strays, quoted)
		}
	}
	if len(strays) > 0 {
		verb := "is no field"
		if len(strays) > 1 {
			verb = "are no fields"
		}
		return projects.SettingNewIssue{}, clikit.Usage(fmt.Sprintf("%s %s of new-issue, which takes label, session.", strings.Join(strays, ", "), verb))
	}
	var out projects.SettingNewIssue
	if !settingJSONString(members["label"]) || !settingJSONString(members["session"]) ||
		json.Unmarshal(members["label"], &out.Label) != nil || json.Unmarshal(members["session"], &out.Session) != nil {
		return projects.SettingNewIssue{}, clikit.Usage("Expected a JSON object with string label and session.")
	}
	return out, nil
}

func settingObject(data []byte) ([]string, map[string]json.RawMessage, bool) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return nil, nil, false
	}
	var keys []string
	members := map[string]json.RawMessage{}
	for decoder.More() {
		token, err := decoder.Token()
		key, isKey := token.(string)
		if err != nil || !isKey {
			return nil, nil, false
		}
		var raw json.RawMessage
		if err := decoder.Decode(&raw); err != nil {
			return nil, nil, false
		}
		if _, seen := members[key]; !seen {
			keys = append(keys, key)
		}
		members[key] = raw
	}
	return keys, members, true
}

func settingJSONString(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 && trimmed[0] == '"'
}

func settingDryRun(x dispatchcli.Exec, action, setting string, value *string, project string) error {
	body, err := settingJSON(struct {
		Action  string  `json:"action"`
		Setting string  `json:"setting,omitempty"`
		Value   *string `json:"value,omitempty"`
		Project string  `json:"project,omitempty"`
	}{action, setting, value, project})
	if err != nil {
		return err
	}
	return x.Print(clikit.Composite, body, settingText(body))
}

func settingJSON(v any) ([]byte, error) {
	var b bytes.Buffer
	encoder := json.NewEncoder(&b)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(v); err != nil {
		return nil, clikit.Failure(clikit.Problem{Code: "FAILED", Detail: "Could not encode the result: " + err.Error()})
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}

func settingText(body []byte) string {
	if len(bytes.TrimSpace(body)) == 0 {
		return "null\n"
	}
	var b bytes.Buffer
	if err := json.Indent(&b, bytes.TrimSpace(body), "", "  "); err != nil {
		return string(body) + "\n"
	}
	return b.String() + "\n"
}

func settingError(err error) string {
	var remote *dispatchclient.Error
	if errors.As(err, &remote) {
		detail := cmp.Or(remote.Problem.Detail, remote.Problem.Error)
		if remote.Problem.Code == "" {
			return detail
		}
		return remote.Problem.Code + ": " + detail
	}
	var command *clikit.CommandError
	if errors.As(err, &command) {
		detail := cmp.Or(command.Problem.Detail, strings.Join(command.Problem.Problems, " "))
		if command.Problem.Code == "" {
			return detail
		}
		return command.Problem.Code + ": " + detail
	}
	return err.Error()
}

type settingRows struct {
	rows []projects.SettingProject
	err  error
}

type settingReader struct {
	x        dispatchcli.Exec
	project  string
	projects map[string]*settingRows
}

func newSettingReader(x dispatchcli.Exec, project string) *settingReader {
	return &settingReader{x: x, project: project, projects: map[string]*settingRows{}}
}

func (r *settingReader) read(ctx context.Context, spec *settingSpec) (json.RawMessage, error) {
	var path map[string]string
	if spec.scope == settingProjectScope {
		path = map[string]string{"key": r.project}
	}
	switch spec.read {
	case settingReadProjectField:
		return r.projectField(ctx, spec)
	case settingReadArchitectureSources:
		rows, err := r.architectureSources(ctx, spec.readStep, path)
		if err != nil {
			return nil, err
		}
		return settingJSON(rows)
	case settingReadSpecSources:
		return settingWhole[[]projects.SettingSpecSource](ctx, r.x, spec.readStep, path)
	case settingReadNewIssue:
		return settingWhole[*projects.SettingNewIssue](ctx, r.x, spec.readStep, path)
	}
	return settingWhole[*projects.SettingLegionDaemon](ctx, r.x, spec.readStep, path)
}

func settingWhole[T any](ctx context.Context, x dispatchcli.Exec, step string, path map[string]string) (json.RawMessage, error) {
	var value T
	answer, err := x.Step(ctx, step, dispatchcli.StepInput{Path: path}, &value)
	if err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(answer.Body)) == 0 {
		return nil, clikit.Failure(clikit.Problem{Code: "INVALID_RESPONSE", Applied: clikit.AppliedNo, Detail: "Dispatch returned a non-JSON setting."})
	}
	return settingValue(value)
}

func settingValue(v any) (json.RawMessage, error) {
	value, err := json.Marshal(v)
	if err != nil {
		return nil, clikit.Failure(clikit.Problem{Code: "FAILED", Detail: "Could not encode the result: " + err.Error()})
	}
	return value, nil
}

func (r *settingReader) projectField(ctx context.Context, spec *settingSpec) (json.RawMessage, error) {
	kept := r.projects[spec.readStep]
	if kept == nil {
		rows, err := r.projectRows(ctx, spec)
		kept = &settingRows{rows: rows, err: err}
		r.projects[spec.readStep] = kept
	}
	if kept.err != nil {
		return nil, kept.err
	}
	for _, project := range kept.rows {
		if project.Key == r.project {
			return settingValue(spec.field(project))
		}
	}
	return nil, clikit.Failure(clikit.Problem{Code: "PROJECT_NOT_FOUND", Applied: clikit.AppliedNo, Detail: fmt.Sprintf("Project %s was not found.", r.project)})
}

func (r *settingReader) projectRows(ctx context.Context, spec *settingSpec) ([]projects.SettingProject, error) {
	read := func(ctx context.Context, limit, offset int) (wholelist.Page[projects.SettingProject], error) {
		query := projects.SettingProjectsQuery{PageQuery: dispatchwire.PageQuery{Limit: limit, Offset: offset}, Include: spec.include}
		var page dispatchwire.Page[projects.SettingProject]
		_, err := r.x.Step(ctx, spec.readStep, dispatchcli.StepInput{Query: query.Values()}, &page)
		return wholelist.Page[projects.SettingProject]{Items: page.Items, Total: &page.Total}, err
	}
	return wholelist.Read(ctx, read, func(project projects.SettingProject) string { return project.Key }, wholelist.KeptChanging)
}

func (r *settingReader) architectureSources(ctx context.Context, step string, path map[string]string) ([]json.RawMessage, error) {
	read := func(ctx context.Context, limit, offset int) (wholelist.Page[json.RawMessage], error) {
		query := projects.SettingArchitectureSourcesQuery{PageQuery: dispatchwire.PageQuery{Limit: limit, Offset: offset}}
		var page dispatchwire.Page[json.RawMessage]
		_, err := r.x.Step(ctx, step, dispatchcli.StepInput{Path: path, Query: query.Values()}, &page)
		return wholelist.Page[json.RawMessage]{Items: page.Items, Total: &page.Total}, err
	}
	repo := func(row json.RawMessage) string {
		var source projects.SettingSource
		if json.Unmarshal(row, &source) != nil {
			return string(row)
		}
		return source.Repo
	}
	return wholelist.Read(ctx, read, repo, wholelist.KeptChanging)
}

type settingWriteResult struct {
	Setting         string          `json:"setting"`
	Value           json.RawMessage `json:"value"`
	WriteRecipients json.RawMessage `json:"write_recipients,omitempty"`
}

func settingWriteAnswer(x dispatchcli.Exec, answer dispatchclient.Answer, name string, noContent bool) error {
	body := bytes.TrimSpace(answer.Body)
	keys, members, object := settingObject(body)
	object = object && json.Valid(body)
	var expected bool
	if noContent {
		_, hasRecipients := members["write_recipients"]
		_, hasValue := members["value"]
		negotiated := object && hasValue && hasRecipients && string(bytes.TrimSpace(members["value"])) == "null"
		expected = answer.Status == http.StatusNoContent && len(body) == 0 || answer.Status == http.StatusOK && negotiated
	} else {
		expected = answer.Status == http.StatusOK && len(body) > 0 && json.Valid(body)
	}
	if !expected {
		detail := fmt.Sprintf("Dispatch returned an unexpected response (%d); the write may have taken effect. Read the setting before retrying.", answer.Status)
		return &dispatchclient.Error{Outcome: dispatchclient.Unknown, Sent: true, Problem: dispatchwire.Problem{
			Type: dispatchwire.ProblemType("UNEXPECTED_RESPONSE"), Title: "Unexpected response", Status: answer.Status,
			Code: "UNEXPECTED_RESPONSE", Detail: detail, Error: detail, Applied: string(dispatchclient.Unknown),
		}}
	}
	result := settingWriteResult{Setting: name, Value: json.RawMessage(body)}
	if object && members["write_recipients"] != nil {
		result.WriteRecipients = members["write_recipients"]
		var rest bytes.Buffer
		rest.WriteByte('{')
		for _, key := range keys {
			if key == "write_recipients" {
				continue
			}
			if rest.Len() > 1 {
				rest.WriteByte(',')
			}
			quoted, err := settingJSON(key)
			if err != nil {
				return err
			}
			rest.Write(quoted)
			rest.WriteByte(':')
			rest.Write(members[key])
		}
		rest.WriteByte('}')
		result.Value = rest.Bytes()
	}
	if noContent {
		result.Value = json.RawMessage("null")
	}
	out, err := settingJSON(result)
	if err != nil {
		return err
	}
	return x.Print(clikit.Composite, out, settingText(body))
}
