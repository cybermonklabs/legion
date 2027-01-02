package issuecmd

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

var issueStatuses = []string{"triage", "icebox", "backlog", "todo", "in_progress", "testing", "needs_review", "retro", "done"}

func addIssueUpdate(r dispatchcli.Registrar, parent *cobra.Command) {
	cmd := &cobra.Command{Use: "update KEY", Short: "Update fields, the status or the links of an issue", Args: cobra.ArbitraryArgs}
	flags := cmd.Flags()
	flags.String("status", "", "New lifecycle status")
	flags.String("reason", "", "With --status done, the nonblank reason, sent in the same write as the state; omit it with other statuses")
	flags.String("reason-file", "", "Read the reason from FILE, or - for stdin")
	flags.String("folded-into", "", "The issue that carries the work of a cancelled child: dispatch issue update CHILD --status done --folded-into CARRIER --reason WHY --expected-sequence LAST_SEQ")
	flags.Bool("ended", false, "Close abandoned or superseded work through Dispatch's reasoned close, with --status done, --reason and --expected-sequence alone")
	flags.Bool("include-children", false, "With --status, move the open issues under the issue with it, at every depth")
	flags.Bool("unlink-children", false, "With --status, detach the issue's open children without changing their status")
	flags.String("title", "", "The work or problem, in at most 1,000 UTF-16 units")
	flags.String("title-file", "", "Read the title from FILE, or - for stdin")
	flags.StringArray("label", nil, "Replace the label set; give it once for each label, at most 20 of at most 40 UTF-16 units")
	flags.Bool("clear-labels", false, "Send an empty label set")
	flags.StringArray("labels-add", nil, "Keep the labels and add this one; give it once for each")
	flags.Bool("clear-labels-add", false, "Send an empty list of labels to add")
	flags.Int("priority", 0, "Priority from 0 (P0, highest) to 3 (P3, lowest)")
	flags.Bool("clear-priority", false, "Clear the priority")
	flags.String("assignee", "", "Email of the person who owns the work, only when a person names them")
	flags.Bool("clear-assignee", false, "Unassign the issue")
	flags.StringArray("external-link", nil, "URL to link, merged with the issue's links by exact match; give it once for each")
	flags.Bool("clear-external-links", false, "Remove every external link")
	flags.String("remove-external-link", "", "Remove this one linked URL and keep the others")
	flags.String("route", "", "Route to role:NAME or session:ID; an empty value clears the route")
	flags.String("parent", "", "Parent issue key, in any project")
	flags.Bool("clear-parent", false, "Remove the parent")
	flags.StringArray("advance", nil, "Priority ID from dispatch priority list that the issue advances; give it once for each, the whole set")
	flags.Bool("clear-advances", false, "Send an empty list of priorities")
	flags.Int64("advances-revision", 0, "The revision of the Advances line of dispatch read KEY, sent with the whole set")
	flags.Int64("expected-sequence", 0, "The issue's last_seq; a fold and an ended close need it")
	flags.String("components-json", "", `Architecture components as JSON: {"mode":"explicit","ids":[...]}, {"mode":"none","reason":"..."} or {"mode":"inherit"}`)
	flags.String("components-json-file", "", "Read the components JSON from FILE, or - for stdin")
	flags.String("repo", "", "Target repository as owner/name; an empty value restores inheritance")
	flags.String("due-date", "", "Due date as YYYY-MM-DD")
	flags.Bool("clear-due-date", false, "Clear the due date")
	flags.String("before", "", "Move directly above this visible issue on the board")
	flags.String("after", "", "Move directly below this visible issue on the board")
	flags.StringArray("needs", nil, "Key of an issue that this issue waits for, added to its links; give it once for each")
	flags.StringArray("remove-needs", nil, "Key whose blocked-by link this call removes, keeping the others; give it once for each")
	flags.StringArray("blocked-by", nil, "Retired: give --needs KEY2 or --remove-needs KEY2 once for each key")
	flags.Bool("clear-blocked-by", false, "Retired: remove each link with --remove-needs KEY2")
	for _, name := range []string{"blocked-by", "clear-blocked-by"} {
		_ = flags.MarkHidden(name)
	}
	cmd.MarkFlagsMutuallyExclusive("reason", "reason-file")
	cmd.MarkFlagsMutuallyExclusive("title", "title-file")
	cmd.MarkFlagsMutuallyExclusive("components-json", "components-json-file")
	cmd.MarkFlagsMutuallyExclusive("label", "clear-labels")
	cmd.MarkFlagsMutuallyExclusive("labels-add", "clear-labels-add")
	cmd.MarkFlagsMutuallyExclusive("priority", "clear-priority")
	cmd.MarkFlagsMutuallyExclusive("assignee", "clear-assignee")
	cmd.MarkFlagsMutuallyExclusive("external-link", "clear-external-links")
	cmd.MarkFlagsMutuallyExclusive("parent", "clear-parent")
	cmd.MarkFlagsMutuallyExclusive("advance", "clear-advances")
	cmd.MarkFlagsMutuallyExclusive("due-date", "clear-due-date")
	r.Add(parent, cmd, dispatchcli.Command{
		Tool: "dispatch_issue_update", Run: runIssueUpdate, DryRunReads: true,
		Guards: map[string]dispatchcli.Guard{"set-state": closedIssueGuard},
		Declaration: clikit.Declaration{
			Kind: clikit.Resource, Source: "dispatch", Right: clikit.NoRight,
			Description: "Update at least one field of an issue, its status, or its blocked-by links. " +
				"--status done takes a nonblank --reason, and the state and its reason go in one write, so a refused close posts no note; " +
				"in a call that changes other fields too, those fields go first and the state goes last. " +
				"--needs KEY2 and --remove-needs KEY2 add or remove only the links they name, in a call of their own. " +
				"A fold (--folded-into) and an ended close (--ended) need --expected-sequence. " +
				"--include-children or --unlink-children go with --status alone.",
			Input:     "Give KEY and at least one change. Read stdin when a file input is -; give at most one input from stdin.",
			Arguments: []clikit.Argument{issueKeyArgument},
			Flags: map[string]clikit.FlagDetails{
				"status": {Values: issueStatuses}, "reason": {FileForm: "--reason-file"}, "title": {FileForm: "--title-file"},
				"components-json": {FileForm: "--components-json-file"},
			},
			Output:    "The issue after the write: each changed field, the status change with each issue it moved, or the blocked-by links, with the advice of the write.",
			Errors:    "The input breaks a rule of the update, the issue is closed before a close, or Dispatch refuses the write; a refusal of the state write after other fields were written names the steps applied.",
			Authority: "Uses the caller's Dispatch credential; Dispatch checks who may set each status, parent and label.",
			Examples: []clikit.Example{
				{Command: "dispatch issue update DSP-1 --priority 1 --before DSP-2", Class: "fake"},
				{Command: "dispatch issue update DSP-1 --status done --reason 'Shipped in #42'", Class: "fake"},
				{Command: "dispatch issue update DSP-1 --needs DSP-2 --dry-run", Class: "dry-run"},
			},
			Marks: clikit.Marks{Writes: true},
		},
	})
}
