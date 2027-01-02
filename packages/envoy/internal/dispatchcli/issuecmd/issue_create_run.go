package issuecmd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/advice"
	"github.com/sjawhar/envoy/internal/dispatchcli/recipients"
	"github.com/sjawhar/envoy/internal/dispatchcli/subscribe"
	"github.com/sjawhar/envoy/internal/dispatchcli/wholelist"
	"github.com/spf13/cobra"
)

const architectureComponentsAction = "Review the `using-dispatch` skill to attach it to the parts it changes or mark it as non-architectural with a reason."

type createdIssue struct {
	issues.Written
	Advice *advice.Advice `json:"advice"`
}

type architectureSource struct {
	Repo string `json:"repo"`
}

func runIssueCreate(ctx context.Context, x dispatchcli.Exec, args []string) error {
	cmd := x.Command()
	if err := refuseRetiredBlockedBy(cmd); err != nil {
		return err
	}
	if len(args) > 0 {
		return clikit.Usage(fmt.Sprintf("dispatch issue create takes no operand, got %q; name the project with --project", args[0]))
	}
	in, spec, err := createInput(x, cmd)
	if err != nil {
		return err
	}
	if x.DryRun() {
		return printDryRun(x, in)
	}
	if in.Actor, err = dispatchcli.Actor(ctx, x); err != nil {
		return err
	}
	var created createdIssue
	answer, err := x.Step(ctx, "create-issue", dispatchcli.StepInput{Body: in}, &created)
	if err != nil {
		return err
	}
	isNew := answer.Status == http.StatusCreated
	verb := "already holds"
	if isNew {
		verb = "created"
	}
	if err := refuseUnsaved(verb, created.Key, in.Repo, in.DueDate, created.Repo, created.DueDate); err != nil {
		return err
	}
	link := x.Link("/issues/" + url.PathEscape(created.Key))
	suffixes := ""
	if created.Assignee.Set {
		if created.Assignee.Value == nil {
			suffixes = "; unassigned"
		} else {
			suffixes = "; assigned to " + *created.Assignee.Value
		}
	}
	suffixes += subscribe.NotSubscribed(ctx, x, subscribe.IssueTopic(created.Key))
	line := fmt.Sprintf("Dispatch already holds %s: %s → %s; nothing was created%s", created.Key, created.Title, link, suffixes)
	if isNew {
		line = fmt.Sprintf("Created %s: %s → %s%s", created.Key, created.Title, link, suffixes)
	}
	x.Written(line)
	compared := advice.ComparedByMeaning(ctx, x, advice.Written{
		Step: "search-related", Project: created.Project, Issue: created.Key, Title: created.Title, Text: spec,
	}, created.Advice)
	others := advice.OtherLines(func() ([]string, error) {
		lines := advice.Lines("dispatch_issue", created.Key, created.Advice, advice.Options{PrimarySpec: in.Spec != nil})
		if guidance := architectureGuidance(ctx, x, created.Project, created.Components); guidance != "" {
			lines = append(lines, guidance)
		}
		return lines, nil
	})
	text := []string{line}
	if isNew {
		var suggestions *advice.Suggestions
		if compared != nil {
			suggestions = compared.Suggestions
		}
		text = append(text, advice.RelatedCheckLines(suggestions, advice.Check{Project: created.Project, Text: in.Title, Link: x.Link})...)
		text = append(text, advice.DecisionSupportLine)
	}
	text = append(text, others...)
	return x.Print(clikit.Resource, answer.Body, recipients.Append(strings.Join(text, "\n"), answer.Body))
}

func createInput(x dispatchcli.Exec, cmd *cobra.Command) (issues.CreateInput, string, error) {
	flags := cmd.Flags()
	var problems []string
	in := issues.CreateInput{}
	project, _ := flags.GetString("project")
	if !flags.Changed("project") || project == "" {
		problems = append(problems, "--project is required: give the key of the project that owns the work")
	}
	in.Project = project
	if !flags.Changed("title") && !flags.Changed("title-file") {
		problems = append(problems, "--title or --title-file is required")
	}
	if problem := stdinOnce(cmd, "title-file", "spec-file", "components-json-file"); problem != "" {
		return in, "", clikit.Usage(problem)
	}
	title, err := readText(x, cmd, "title")
	if err != nil {
		return in, "", err
	}
	if units16(title) > contracts.IssueTitleMax {
		problems = append(problems, fmt.Sprintf("--title holds %d UTF-16 units; give at most 1,000", units16(title)))
	}
	in.Title = title
	in.Parent = optionalString(cmd, "parent")
	needs, _ := flags.GetStringArray("needs")
	problems = append(problems, keyList("needs", needs, contracts.MaxIssueBlockers)...)
	in.Needs = needs
	if flags.Changed("advance") || flags.Changed("clear-advances") {
		advances, _ := flags.GetStringArray("advance")
		problems = append(problems, keyList("advance", advances, contracts.MaxIssueAdvances)...)
		in.Advances = nonNilList(advances)
	}
	in.External = optionalString(cmd, "external")
	if flags.Changed("force") {
		force, _ := flags.GetBool("force")
		in.Force = &force
	}
	if flags.Changed("spec") || flags.Changed("spec-file") {
		spec, err := readText(x, cmd, "spec")
		if err != nil {
			return in, "", err
		}
		in.Spec = &spec
	}
	if flags.Changed("label") || flags.Changed("clear-labels") {
		labels, _ := flags.GetStringArray("label")
		problems = append(problems, labelList("label", labels)...)
		in.Labels = nonNilList(labels)
	}
	if flags.Changed("priority") {
		priority, _ := flags.GetInt("priority")
		if priority < 0 || priority > 3 {
			problems = append(problems, fmt.Sprintf("--priority is %d; give 0 (P0, highest) to 3 (P3, lowest)", priority))
		}
		in.Priority = &priority
	}
	in.Assignee = optionalString(cmd, "assignee")
	if flags.Changed("components-json") || flags.Changed("components-json-file") {
		components, err := componentsInput(x, cmd)
		if err != nil {
			return in, "", err
		}
		in.Components = components
	}
	in.Repo = optionalString(cmd, "repo")
	if flags.Changed("due-date") {
		due, _ := flags.GetString("due-date")
		in.DueDate = issues.Keep(due)
	} else if flags.Changed("clear-due-date") {
		in.DueDate = issues.Cleared[string]()
	}
	if len(problems) > 0 {
		return in, "", clikit.Usage(problems...)
	}
	spec := ""
	if in.Spec != nil {
		spec = *in.Spec
	}
	return in, spec, nil
}

func architectureGuidance(ctx context.Context, x dispatchcli.Exec, project string, components issues.Components) string {
	if components.Mode == "none" || len(components.IDs) > 0 {
		return ""
	}
	read := func(ctx context.Context, limit, offset int) (wholelist.Page[architectureSource], error) {
		var page wholelist.Page[architectureSource]
		_, err := x.Step(ctx, "list-architecture-source", dispatchcli.StepInput{
			Path:  map[string]string{"key": project},
			Query: url.Values{"limit": {strconv.Itoa(limit)}, "offset": {strconv.Itoa(offset)}},
		}, &page)
		return page, err
	}
	sources, err := wholelist.Read(ctx, read, func(s architectureSource) string { return s.Repo }, wholelist.KeptChanging)
	if err != nil {
		return fmt.Sprintf("Could not check whether project %s has an architecture model: %s. %s", project, err.Error(), architectureComponentsAction)
	}
	if len(sources) == 0 {
		return ""
	}
	return fmt.Sprintf("Project %s has an architecture model, but this issue is not linked to any of its current components. %s", project, architectureComponentsAction)
}

func componentsInput(x dispatchcli.Exec, cmd *cobra.Command) (json.RawMessage, error) {
	raw, err := readText(x, cmd, "components-json")
	if err != nil {
		return nil, err
	}
	var components struct {
		Mode   *string   `json:"mode"`
		IDs    *[]string `json:"ids"`
		Reason *string   `json:"reason"`
	}
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.DisallowUnknownFields()
	refuse := clikit.Usage(`--components-json must be {"mode":"explicit","ids":[...]}, {"mode":"none","reason":"..."} or {"mode":"inherit"}: components mode explicit names ids, and mode none names a reason.`)
	if err := decoder.Decode(&components); err != nil || decoder.More() || components.Mode == nil {
		return nil, refuse
	}
	switch *components.Mode {
	case "inherit", "explicit", "none":
	default:
		return nil, refuse
	}
	if ids := components.IDs; ids != nil {
		if len(*ids) == 0 || len(*ids) > contracts.MaxIssueComponents || hasBlank(*ids) {
			return nil, refuse
		}
	}
	if components.Reason != nil && *components.Reason == "" {
		return nil, refuse
	}
	if *components.Mode == "explicit" && components.IDs == nil ||
		*components.Mode == "none" && (components.Reason == nil || strings.TrimSpace(*components.Reason) == "") {
		return nil, refuse
	}
	out := struct {
		Mode   string    `json:"mode"`
		IDs    *[]string `json:"ids,omitempty"`
		Reason *string   `json:"reason,omitempty"`
	}{*components.Mode, components.IDs, components.Reason}
	return json.Marshal(out)
}

func refuseUnsaved(verb, key string, repo *string, due issues.Clearable[string], savedRepo, savedDue issues.Clearable[string]) error {
	if repo != nil && !savedRepo.Set {
		lost := *repo + " was not saved"
		if *repo == "" {
			lost = "the repository was not cleared"
		}
		return unsaved(fmt.Sprintf("Dispatch %s %s without its repository: this Dispatch server predates repository fields, so %s; upgrade the server", verb, key, lost))
	}
	if !due.Set || savedDue.Set {
		return nil
	}
	clears := due.Value == nil || *due.Value == ""
	if clears && verb != "updated" {
		return nil
	}
	lost := "the due date was not cleared"
	if !clears {
		lost = *due.Value + " was not saved"
	}
	return unsaved(fmt.Sprintf("Dispatch %s %s without its due date: this Dispatch server predates due dates, so %s; upgrade the server", verb, key, lost))
}

func unsaved(detail string) error {
	return clikit.Failure(clikit.Problem{Code: "SERVER_TOO_OLD", Detail: detail, Applied: clikit.AppliedYes})
}

func printDryRun(x dispatchcli.Exec, input any) error {
	body, err := json.Marshal(input)
	if err != nil {
		return err
	}
	var text bytes.Buffer
	if err := json.Indent(&text, body, "", "  "); err != nil {
		return err
	}
	return x.Print(clikit.Resource, body, text.String())
}
