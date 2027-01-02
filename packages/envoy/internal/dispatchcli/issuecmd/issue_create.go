package issuecmd

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func addIssueCreate(r dispatchcli.Registrar, parent *cobra.Command) {
	cmd := &cobra.Command{Use: "create", Short: "Create an issue for work not yet tracked", Args: cobra.ArbitraryArgs}
	flags := cmd.Flags()
	flags.String("project", "", "Project key, also required with --external; for work across projects, the project that owns most of it")
	flags.String("title", "", "The work or problem, in at most 1,000 UTF-16 units")
	flags.String("title-file", "", "Read the title from FILE, or - for stdin")
	flags.String("parent", "", "Parent issue key, in any project")
	flags.StringArray("needs", nil, "Key of an issue the new issue waits for, in any project; give it once for each key")
	flags.StringArray("advance", nil, "Priority ID from dispatch priority list that the issue adds to those it inherits; give it once for each")
	flags.Bool("clear-advances", false, "Send an empty list of priorities")
	flags.String("external", "", "Import the GitHub issue owner/repo#n; an import skips the duplicate check")
	flags.Bool("force", false, "Create after a near-duplicate refusal, once you read each listed issue and none covers the work")
	flags.String("spec", "", "Initial spec in Markdown")
	flags.String("spec-file", "", "Read the spec from FILE, or - for stdin")
	flags.StringArray("label", nil, "Initial label of at most 40 UTF-16 units; give it once for each, at most 20")
	flags.Bool("clear-labels", false, "Send an empty label list")
	flags.Int("priority", 0, "Priority from 0 (P0, highest) to 3 (P3, lowest)")
	flags.String("assignee", "", "Email of the person who owns the work, only when a person names them")
	flags.String("components-json", "", `Architecture components as JSON: {"mode":"explicit","ids":[...]}, {"mode":"none","reason":"..."} or {"mode":"inherit"}`)
	flags.String("components-json-file", "", "Read the components JSON from FILE, or - for stdin")
	flags.String("repo", "", "Target repository as owner/name")
	flags.String("due-date", "", "Due date as YYYY-MM-DD")
	flags.Bool("clear-due-date", false, "Create the issue with no due date")
	flags.StringArray("blocked-by", nil, "Retired: give --needs KEY2 once for each key")
	flags.Bool("clear-blocked-by", false, "Retired: remove a link with dispatch issue update KEY --remove-needs KEY2")
	_ = flags.MarkHidden("blocked-by")
	_ = flags.MarkHidden("clear-blocked-by")
	cmd.MarkFlagsMutuallyExclusive("title", "title-file")
	cmd.MarkFlagsMutuallyExclusive("spec", "spec-file")
	cmd.MarkFlagsMutuallyExclusive("components-json", "components-json-file")
	cmd.MarkFlagsMutuallyExclusive("advance", "clear-advances")
	cmd.MarkFlagsMutuallyExclusive("label", "clear-labels")
	cmd.MarkFlagsMutuallyExclusive("due-date", "clear-due-date")
	r.Add(parent, cmd, dispatchcli.Command{Tool: "dispatch_issue", Run: runIssueCreate, Declaration: clikit.Declaration{
		Kind: clikit.Resource, Source: "dispatch", Right: clikit.NoRight,
		Description: "Create an issue for work not yet tracked. Search with dispatch search first, and read or update an existing issue that covers the work. " +
			"If Dispatch refuses a near duplicate, read each match, and use --force only if none covers the work. Importing with --external skips the duplicate check. " +
			"The result says whether Dispatch found related items and how it searched.",
		Input: "Give --project and --title, or --title-file. Read stdin when a file input is -; give at most one input from stdin.",
		Flags: map[string]clikit.FlagDetails{
			"title": {FileForm: "--title-file"}, "spec": {FileForm: "--spec-file"}, "components-json": {FileForm: "--components-json-file"},
		},
		Output:    "The created issue, or the issue an earlier import holds, with the related-item check and the advice of the write.",
		Errors:    "The input breaks a bound, the server refuses the issue (409 POSSIBLE_DUPLICATE names the near copies), or it did not save a field it was sent.",
		Authority: "Uses the caller's Dispatch credential; Dispatch checks the project, the parent and the p0 scope.",
		Examples: []clikit.Example{
			{Command: "dispatch issue create --project DSP --title 'Native workspace'", Class: "fake"},
			{Command: "dispatch issue create --project DSP --title 'Native workspace' --needs DSP-2 --dry-run", Class: "dry-run"},
		},
		Marks: clikit.Marks{Writes: true},
	}})
}
