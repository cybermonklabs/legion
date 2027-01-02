package issuecmd

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

const (
	milestoneTool      = "dispatch_milestone"
	milestoneIssueHelp = "The issue's key, such as DSP-1, or the owner/repo#n of a GitHub issue it imports; LEGION_ISSUE when absent"
	milestoneInput     = "Give ID, and the issue with --issue KEY or LEGION_ISSUE."
	milestoneErrors    = "The issue or the milestone does not exist, the caller may not change it, or the Dispatch server has no milestones."
	milestoneAuthority = "Uses the caller's Dispatch credential and session; while Legion holds the plan, only its architect may change a milestone other than its due date."
)

var milestoneIDArgument = clikit.Argument{Name: "ID", Binding: "id", Required: true, Description: "The milestone's id, such as first-eval."}

func addMilestone(r dispatchcli.Registrar) {
	group := r.Group("milestone", "Read and change the milestones of an issue")
	addMilestoneList(r, group)
	addMilestoneSet(r, group)
	addMilestoneClose(r, group)
	addMilestoneReopen(r, group)
	addMilestoneUpdate(r, group)
	addMilestoneDelete(r, group)
}

func milestoneLeafCommand(use, short string) *cobra.Command {
	cmd := &cobra.Command{Use: use, Short: short, Args: cobra.ArbitraryArgs}
	cmd.Flags().String("issue", "", milestoneIssueHelp)
	return cmd
}

func addMilestoneList(r dispatchcli.Registrar, parent *cobra.Command) {
	cmd := milestoneLeafCommand("list", "List the milestones of an issue")
	r.Add(parent, cmd, dispatchcli.Command{Tool: milestoneTool, Run: runMilestoneList, Declaration: clikit.Declaration{
		Kind: clikit.Resource, Source: "dispatch", Right: clikit.NoRight,
		Description: "List the milestones of an issue: each one's order, state, tasks, member issues, waits, expected delivery and due date.",
		Input:       "Give the issue with --issue KEY or LEGION_ISSUE.",
		Output:      "One line for each milestone, or No milestones. With --json, the issue as Dispatch answers it, with its milestones member.",
		Errors:      "The issue does not exist, or the Dispatch server has no milestones.",
		Authority:   "Uses the caller's Dispatch credential; Dispatch shows only the member issues and asks the caller may read.",
		Examples:    []clikit.Example{{Command: "dispatch milestone list --issue DSP-1", Class: "fake"}},
	}})
}

func addMilestoneSet(r dispatchcli.Registrar, parent *cobra.Command) {
	cmd := milestoneLeafCommand("set ID", "Create a milestone or change its fields")
	flags := cmd.Flags()
	flags.String("name", "", "The name, at most 200 characters; a new milestone needs a name")
	flags.Int("order", 0, "The order; lower values appear first")
	flags.StringArray("task", nil, "A task key of the plan; give it once for each task, in order, to replace the tasks")
	flags.Bool("clear-tasks", false, "Send an empty task list")
	flags.StringArray("issue-member", nil, "A member issue key; give it once for each, in order, to replace the visible members")
	flags.Bool("clear-issues", false, "Clear the visible member issues")
	flags.StringArray("wait-for-milestone", nil, "Another milestone id of this issue to wait for; give every visible wait to keep")
	flags.StringArray("wait-for-issue", nil, "Another issue key to wait for; give every visible wait to keep")
	flags.StringArray("wait-for-ask", nil, "An ask id to wait for; an answered or withdrawn ask fulfills the wait")
	flags.Bool("clear-waits", false, "Clear the visible milestone, issue and ask waits")
	flags.String("expected-at", "", "Your honest delivery estimate in RFC 3339 form; update it when facts change")
	flags.Bool("clear-expected", false, "Clear the expected delivery time")
	r.Add(parent, cmd, dispatchcli.Command{Tool: milestoneTool, Run: runMilestoneSet, Declaration: clikit.Declaration{
		Kind: clikit.Resource, Source: "dispatch", Right: clikit.NoRight,
		Description: "Create a milestone, something a person can use or see, or change its name, order, tasks, member issues, waits or expected delivery. " +
			"Record your own honest delivery estimate with --expected-at and update it when facts change; leave it out when you have no basis. " +
			"It replaces dispatch milestone set --id ID.",
		Input:     "Give ID, the issue with --issue KEY or LEGION_ISSUE, and at least one field to change. A list flag replaces the whole list.",
		Arguments: []clikit.Argument{milestoneIDArgument},
		Output:    "The milestone as stored, Created or Updated, with the tasks and member issues it dropped.",
		Errors:    milestoneErrors,
		Authority: milestoneAuthority,
		Examples: []clikit.Example{
			{Command: "dispatch milestone set first-eval --issue DSP-1 --name 'First evaluation available'", Class: "fake"},
			{Command: "dispatch milestone set first-eval --issue DSP-1 --expected-at 2030-04-05T12:00:00Z --dry-run", Class: "dry-run"},
		},
		Marks: clikit.Marks{Writes: true},
	}})
}

func addMilestoneClose(r dispatchcli.Registrar, parent *cobra.Command) {
	cmd := milestoneLeafCommand("close ID", "Mark a milestone done")
	r.Add(parent, cmd, dispatchcli.Command{Tool: milestoneTool, Run: runMilestoneClose, Declaration: clikit.Declaration{
		Kind: clikit.Resource, Source: "dispatch", Right: clikit.NoRight,
		Description: "Mark a milestone done at the server's time. It replaces dispatch milestone done --id ID.",
		Input:       milestoneInput,
		Arguments:   []clikit.Argument{milestoneIDArgument},
		Output:      "The milestone as stored.",
		Errors:      milestoneErrors,
		Authority:   milestoneAuthority,
		Examples:    []clikit.Example{{Command: "dispatch milestone close first-eval --issue DSP-1", Class: "fake"}},
		Marks:       clikit.Marks{Writes: true},
	}})
}

func addMilestoneReopen(r dispatchcli.Registrar, parent *cobra.Command) {
	cmd := milestoneLeafCommand("reopen ID", "Clear a milestone's completion")
	r.Add(parent, cmd, dispatchcli.Command{Tool: milestoneTool, Run: runMilestoneReopen, Declaration: clikit.Declaration{
		Kind: clikit.Resource, Source: "dispatch", Right: clikit.NoRight,
		Description: "Clear a milestone's completion, so it is open again. It replaces dispatch milestone reopen --id ID.",
		Input:       milestoneInput,
		Arguments:   []clikit.Argument{milestoneIDArgument},
		Output:      "The milestone as stored.",
		Errors:      milestoneErrors,
		Authority:   milestoneAuthority,
		Examples:    []clikit.Example{{Command: "dispatch milestone reopen first-eval --issue DSP-1", Class: "fake"}},
		Marks:       clikit.Marks{Writes: true},
	}})
}

func addMilestoneUpdate(r dispatchcli.Registrar, parent *cobra.Command) {
	cmd := milestoneLeafCommand("update ID", "Set or clear a milestone's due date")
	cmd.Flags().String("due-date", "", "A date a person gave you, as YYYY-MM-DD")
	cmd.Flags().Bool("clear-due-date", false, "Clear the milestone's due date")
	r.Add(parent, cmd, dispatchcli.Command{Tool: milestoneTool, Run: runMilestoneUpdate, Declaration: clikit.Declaration{
		Kind: clikit.Resource, Source: "dispatch", Right: clikit.NoRight,
		Description: "Set a milestone's due date to a date a person gave you, or clear it. It replaces dispatch milestone due --id ID.",
		Input:       "Give ID, the issue with --issue KEY or LEGION_ISSUE, and --due-date DAY or --clear-due-date.",
		Arguments:   []clikit.Argument{milestoneIDArgument},
		Output:      "The milestone as stored, with who set its deadline and when.",
		Errors:      milestoneErrors,
		Authority:   "Uses the caller's Dispatch credential and session; whoever may set the issue's due date may set a milestone's.",
		Examples: []clikit.Example{
			{Command: "dispatch milestone update first-eval --issue DSP-1 --due-date 2030-04-05", Class: "fake"},
			{Command: "dispatch milestone update first-eval --issue DSP-1 --clear-due-date", Class: "fake"},
		},
		Marks: clikit.Marks{Writes: true},
	}})
}

func addMilestoneDelete(r dispatchcli.Registrar, parent *cobra.Command) {
	cmd := milestoneLeafCommand("delete ID", "Remove a milestone")
	r.Add(parent, cmd, dispatchcli.Command{Tool: milestoneTool, Run: runMilestoneDelete, Declaration: clikit.Declaration{
		Kind: clikit.Resource, Source: "dispatch", Right: clikit.NoRight,
		Description: "Remove a milestone and the waits on it. It replaces dispatch milestone remove --id ID.",
		Input:       milestoneInput,
		Arguments:   []clikit.Argument{milestoneIDArgument},
		Output:      "The milestone as it was removed.",
		Errors:      milestoneErrors,
		Authority:   milestoneAuthority,
		Examples:    []clikit.Example{{Command: "dispatch milestone delete first-eval --issue DSP-1", Class: "fake"}},
		Marks:       clikit.Marks{Writes: true},
	}})
}
