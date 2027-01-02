package issuecmd

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchclient"
	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/recipients"
	"github.com/spf13/cobra"
)

const milestonesUnsupported = "This Dispatch server does not support milestones yet, so nothing was saved."

var (
	milestoneNativeIssue   = regexp.MustCompile(`^[A-Z][A-Z0-9]{1,9}-[0-9]+$`)
	milestoneExternalIssue = regexp.MustCompile(`^([^/\s]+)/([^/\s#]+)#([1-9][0-9]*)$`)
	milestoneBareNumber    = regexp.MustCompile(`^[1-9][0-9]*$`)
)

type milestoneWrite int

const (
	milestoneStored milestoneWrite = iota
	milestoneSetStored
	milestoneRemoved
)

type milestoneDryRun struct {
	Issue      string                             `json:"issue"`
	Milestones map[string]*issues.MilestoneChange `json:"milestones,omitempty"`
}

func runMilestoneList(ctx context.Context, x dispatchcli.Exec, args []string) error {
	if len(args) != 0 {
		return clikit.Usage("dispatch milestone list takes no operand; name the issue with --issue KEY")
	}
	ref, err := milestoneIssue(ctx, x)
	if err != nil {
		return err
	}
	if x.DryRun() {
		return printDryRun(x, milestoneDryRun{Issue: ref})
	}
	key, err := resolveIssue(ctx, x, ref)
	if err != nil {
		return err
	}
	query := issues.IssueReadV2Query{Include: []string{"milestones"}, Exclude: []string{"artifacts"}}
	var listed issues.MilestoneList
	answer, err := x.Step(ctx, "list-milestone", dispatchcli.StepInput{Path: map[string]string{"key": key}, Query: query.Values()}, &listed)
	if err != nil {
		var refused *dispatchclient.Error
		if errors.As(err, &refused) && refused.Problem.Status == http.StatusBadRequest && refused.Problem.Code == "INVALID_QUERY" {
			return clikit.Failure(clikit.Problem{Code: "MILESTONES_UNSUPPORTED", Detail: milestonesUnsupported, Applied: clikit.AppliedNo})
		}
		return err
	}
	lines := make([]string, 0, len(listed.Milestones))
	for _, row := range listed.Milestones {
		lines = append(lines, showMilestone(row))
	}
	text := strings.Join(lines, "\n")
	if text == "" {
		text = "No milestones"
	}
	return x.Print(clikit.Resource, answer.Body, text)
}

func runMilestoneSet(ctx context.Context, x dispatchcli.Exec, args []string) error {
	id, err := milestoneID("set", args)
	if err != nil {
		return err
	}
	change, err := milestoneSetChange(x.Command())
	if err != nil {
		return err
	}
	return writeMilestone(ctx, x, id, change, milestoneSetStored)
}

func runMilestoneClose(ctx context.Context, x dispatchcli.Exec, args []string) error {
	return markMilestone(ctx, x, "close", args, true)
}

func runMilestoneReopen(ctx context.Context, x dispatchcli.Exec, args []string) error {
	return markMilestone(ctx, x, "reopen", args, false)
}

func markMilestone(ctx context.Context, x dispatchcli.Exec, verb string, args []string, done bool) error {
	id, err := milestoneID(verb, args)
	if err != nil {
		return err
	}
	return writeMilestone(ctx, x, id, &issues.MilestoneChange{Done: &done}, milestoneStored)
}

func runMilestoneUpdate(ctx context.Context, x dispatchcli.Exec, args []string) error {
	id, err := milestoneID("update", args)
	if err != nil {
		return err
	}
	cmd := x.Command()
	dueDate := optionalString(cmd, "due-date")
	cleared, _ := cmd.Flags().GetBool("clear-due-date")
	change := &issues.MilestoneChange{}
	switch {
	case dueDate != nil && cleared:
		return clikit.Usage("Use --due-date or --clear-due-date, one at a time.")
	case cleared:
		change.DueDate = issues.Cleared[string]()
	case dueDate == nil:
		return clikit.Usage("dispatch milestone update needs --due-date DAY, or --clear-due-date to clear the deadline")
	case *dueDate == "":
		return clikit.Usage("--due-date needs a day as YYYY-MM-DD; use --clear-due-date to clear the deadline")
	default:
		change.DueDate = issues.Keep(*dueDate)
	}
	return writeMilestone(ctx, x, id, change, milestoneStored)
}

func runMilestoneDelete(ctx context.Context, x dispatchcli.Exec, args []string) error {
	id, err := milestoneID("delete", args)
	if err != nil {
		return err
	}
	return writeMilestone(ctx, x, id, nil, milestoneRemoved)
}

func milestoneID(verb string, args []string) (string, error) {
	if len(args) != 1 || strings.TrimSpace(args[0]) == "" {
		return "", clikit.Usage(fmt.Sprintf("dispatch milestone %s takes one operand, ID: the milestone's id, such as first-eval", verb))
	}
	return args[0], nil
}

func milestoneSetChange(cmd *cobra.Command) (*issues.MilestoneChange, error) {
	flags := cmd.Flags()
	change := &issues.MilestoneChange{}
	var problems []string
	change.Name = optionalString(cmd, "name")
	if flags.Changed("order") {
		order, _ := flags.GetInt("order")
		change.Order = &order
	}
	for _, list := range []struct {
		flag, clear string
		into        **[]string
	}{{"task", "clear-tasks", &change.Tasks}, {"issue-member", "clear-issues", &change.Issues}} {
		values := milestoneValues(cmd, list.flag)
		cleared, _ := flags.GetBool(list.clear)
		switch {
		case flags.Changed(list.flag) && cleared:
			problems = append(problems, fmt.Sprintf("Use --%s or --%s, one at a time.", list.flag, list.clear))
		case flags.Changed(list.flag):
			*list.into = &values
		case cleared:
			*list.into = &[]string{}
		}
	}
	problems = append(problems, milestoneBlank("issue-member", milestoneValues(cmd, "issue-member"))...)
	waits := issues.MilestoneWaitsInput{Milestones: []string{}, Issues: []string{}, Asks: []string{}}
	given := false
	for _, wait := range []struct {
		flag string
		into *[]string
	}{{"wait-for-milestone", &waits.Milestones}, {"wait-for-issue", &waits.Issues}, {"wait-for-ask", &waits.Asks}} {
		if !flags.Changed(wait.flag) {
			continue
		}
		values := milestoneValues(cmd, wait.flag)
		*wait.into, given = values, true
		problems = append(problems, milestoneBlank(wait.flag, values)...)
	}
	clearWaits, _ := flags.GetBool("clear-waits")
	switch {
	case clearWaits && given:
		problems = append(problems, "Use --clear-waits on its own or give the waits to keep with --wait-for-milestone, --wait-for-issue or --wait-for-ask.")
	case clearWaits || given:
		change.WaitsFor = &waits
	}
	expectedAt := optionalString(cmd, "expected-at")
	clearExpected, _ := flags.GetBool("clear-expected")
	switch {
	case clearExpected && expectedAt != nil:
		problems = append(problems, "Use --expected-at or --clear-expected, one at a time.")
	case clearExpected:
		change.ExpectedAt = issues.Cleared[string]()
	case expectedAt != nil:
		change.ExpectedAt = issues.Keep(*expectedAt)
	}
	if len(problems) > 0 {
		return nil, clikit.Usage(problems...)
	}
	if *change == (issues.MilestoneChange{}) {
		return nil, clikit.Usage("Give a field to change. Run dispatch milestone set --help for the set flags.")
	}
	return change, nil
}

func milestoneValues(cmd *cobra.Command, name string) []string {
	if list, ok := cmd.Flags().Lookup(name).Value.(interface{ GetSlice() []string }); ok {
		return list.GetSlice()
	}
	return nil
}

func milestoneBlank(flag string, values []string) []string {
	if hasBlank(values) {
		return []string{fmt.Sprintf("--%s needs a value that is not empty", flag)}
	}
	return nil
}

func milestoneIssue(ctx context.Context, x dispatchcli.Exec) (string, error) {
	if flag := x.Command().Flags().Lookup("issue"); flag != nil && flag.Changed {
		if strings.TrimSpace(flag.Value.String()) == "" {
			return "", clikit.Usage("--issue needs the issue's key or owner/repo#n")
		}
		return milestoneReference(flag.Value.String()), nil
	}
	given := x.Getenv("LEGION_ISSUE")
	switch {
	case given == "":
		return "", clikit.Usage("issue is required; supply issue or set LEGION_ISSUE")
	case milestoneNativeIssue.MatchString(given) || milestoneExternalIssue.MatchString(given):
		return milestoneReference(given), nil
	case !milestoneBareNumber.MatchString(given):
		return "", clikit.Usage("LEGION_ISSUE must be a native issue key (e.g. LEGION-3), an external owner/repo#n reference, or a bare positive issue number")
	}
	repo, found := x.CwdRepo(ctx)
	if !found {
		return "", clikit.Usage("issue is required; LEGION_ISSUE needs a GitHub repository in cwd")
	}
	return repo + "#" + given, nil
}

func milestoneReference(value string) string {
	match := milestoneExternalIssue.FindStringSubmatch(strings.TrimSpace(value))
	if match == nil {
		return value
	}
	owner := strings.ToLower(strings.TrimSpace(match[1]))
	repo := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(match[2])), ".git")
	return owner + "/" + repo + "#" + match[3]
}

func writeMilestone(ctx context.Context, x dispatchcli.Exec, id string, change *issues.MilestoneChange, write milestoneWrite) error {
	ref, err := milestoneIssue(ctx, x)
	if err != nil {
		return err
	}
	milestones := map[string]*issues.MilestoneChange{id: change}
	actor, err := dispatchcli.Actor(ctx, x)
	if err != nil {
		return err
	}
	if x.DryRun() {
		return printDryRun(x, milestoneDryRun{Issue: ref, Milestones: milestones})
	}
	key, err := resolveIssue(ctx, x, ref)
	if err != nil {
		return err
	}
	var written issues.MilestonesWritten
	in := dispatchcli.StepInput{Path: map[string]string{"key": key}, Body: issues.MilestonesInput{Actor: actor, Milestones: milestones}}
	answer, err := x.Step(ctx, "update-milestone", in, &written)
	if err != nil {
		return err
	}
	if written.MilestonesChange == nil {
		return clikit.Failure(clikit.Problem{Code: "MILESTONES_UNSUPPORTED", Detail: milestonesUnsupported, Applied: clikit.AppliedNo})
	}
	row, found := written.MilestonesChange[id]
	if !found {
		return clikit.Failure(clikit.Problem{
			Code:    "DISPATCH_ANSWER_LOST",
			Applied: clikit.AppliedAnswerLost,
			Detail: fmt.Sprintf("Dispatch wrote milestone %s of %s, but its answer holds no change of it, so this command cannot print what it made: "+
				"read it back with dispatch milestone list --issue %s.", id, key, key),
		})
	}
	stored := showMilestone(row.MilestoneRead)
	switch {
	case write == milestoneRemoved:
		stored = "Removed " + stored
	case write == milestoneSetStored && row.Created != nil && *row.Created:
		stored = "Created " + stored
	case write == milestoneSetStored:
		stored = "Updated " + stored
	}
	parts := []string{stored}
	if write != milestoneRemoved && len(row.DroppedTasks) > 0 {
		parts = append(parts, "dropped: "+strings.Join(row.DroppedTasks, ", "))
	}
	if write != milestoneRemoved && len(row.DroppedIssues) > 0 {
		parts = append(parts, "dropped issues: "+strings.Join(row.DroppedIssues, ", "))
	}
	return x.Print(clikit.Resource, answer.Body, recipients.Append(strings.Join(parts, " · "), answer.Body))
}

func showMilestone(row issues.MilestoneRead) string {
	parts := []string{fmt.Sprintf("%s %s (order %d)", row.ID, row.Name, row.Order)}
	if doneAt := milestoneValue(row.DoneAt); doneAt != "" {
		parts = append(parts, "done at "+doneAt)
	} else {
		parts = append(parts, "open")
	}
	if len(row.Tasks) > 0 {
		tasks := make([]string, len(row.Tasks))
		for i, key := range row.Tasks {
			tasks[i] = key
			if slices.Contains(row.MissingTasks, key) {
				tasks[i] += " (left the plan)"
			}
		}
		parts = append(parts, "tasks "+strings.Join(tasks, ", "))
	}
	if len(row.Issues) > 0 {
		parts = append(parts, "issues "+strings.Join(row.Issues, ", "))
	}
	if row.OmittedIssues > 0 {
		parts = append(parts, fmt.Sprintf("%d member issues omitted", row.OmittedIssues))
	}
	if waits := row.WaitsFor; waits != nil {
		if len(waits.Milestones) > 0 {
			parts = append(parts, "waits for milestones "+strings.Join(waits.Milestones, ", "))
		}
		if len(waits.Issues) > 0 {
			parts = append(parts, "waits for issues "+strings.Join(waits.Issues, ", "))
		}
		if waits.OmittedIssues > 0 {
			parts = append(parts, fmt.Sprintf("%d waiting issues omitted", waits.OmittedIssues))
		}
		if len(waits.Asks) > 0 {
			parts = append(parts, "waits for asks "+strings.Join(waits.Asks, ", "))
		}
		if waits.OmittedAsks > 0 {
			parts = append(parts, fmt.Sprintf("%d waiting asks omitted", waits.OmittedAsks))
		}
	}
	if expected := milestoneValue(row.ExpectedAt); expected != "" {
		parts = append(parts, "expected delivery "+expected)
		if first := milestoneValue(row.ExpectedFirstAt); first != "" && first != expected {
			parts = append(parts, "first estimate "+first)
		}
		var by string
		if row.ExpectedSetBy != nil {
			by = row.ExpectedSetBy.ID
		}
		if at := milestoneValue(row.ExpectedSetAt); by != "" || at != "" {
			estimate := "estimate set"
			if by != "" {
				estimate += " by " + by
			}
			if at != "" {
				estimate += " at " + at
			}
			parts = append(parts, estimate)
		}
	}
	if row.DueDate != nil {
		parts = append(parts, "due "+*row.DueDate)
		if row.DueDateBy != nil {
			setAt := "null"
			if row.DueDateSetAt != nil {
				setAt = *row.DueDateSetAt
			}
			parts = append(parts, fmt.Sprintf("deadline set by %s at %s", row.DueDateBy.ID, setAt))
		}
	}
	return strings.Join(parts, " · ")
}

func milestoneValue(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}
