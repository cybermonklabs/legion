package corecmd

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func addRead(r dispatchcli.Registrar) {
	cmd := &cobra.Command{Use: "read REF", Short: "Read an issue, document, file or handoff.", Args: func(_ *cobra.Command, args []string) error {
		if len(args) != 1 {
			return clikit.Usage("Give one REF, such as DSP-1 or DSP-1/spec.")
		}
		return nil
	}}
	flags := cmd.Flags()
	flags.Int("events", 10, "Show the newest N issue events, oldest first")
	flags.Bool("all-events", false, "Show all issue events, oldest first")
	flags.Int("offset", 0, "Skip this many issue references before the page")
	flags.Bool("history", false, "Show the correction history of a comment or message")
	flags.String("view", "", "Read the issue plan or conversation tree")
	flags.String("references", "", "Read all references in the in or out direction")
	flags.Bool("blocks", false, "Show block IDs and the document version")
	flags.String("as-of", "", "Read the record as it stood at TIME")
	flags.StringP("output", "o", "", "Write only the document, handoff or file contents to FILE, or to stdout with -")
	r.Add(r.Root(), cmd, dispatchcli.Command{Tool: "dispatch_read", Run: runRead, Declaration: clikit.Declaration{
		Kind: clikit.Composite, Source: "dispatch", Right: clikit.NoRight,
		Description: "Read an issue, document, uploaded file or handoff by its Dispatch address. Append @vN to select a stored version.",
		Arguments:   []clikit.Argument{{Name: "REF", Binding: "ref", Description: "Issue key or address of an item in Dispatch", Required: true}},
		Flags:       map[string]clikit.FlagDetails{"references": {Values: []string{"in", "out"}}, "view": {Values: []string{"plan", "conversation"}}},
		Input:       "None. The command does not read stdin.",
		Output:      "The selected record and its metadata. --output FILE writes only the contents to FILE, and --output - writes them alone to stdout.",
		Fields:      []string{"key", "title", "status", "parent", "claim", "claim_liveness", "reach", "advances", "advances_revision", "components", "progress", "left_out", "events", "children", "comment", "ask", "message", "replies", "history", "view", "items", "blocked_by", "start_wait", "start_hold_reason", "legion", "node", "/node/ref", "/node/kind", "markdown", "file", "handoff", "versions", "links", "referenced_by", "references", "token", "delete_count", "version", "approval", "asks", "blocks", "open_threads", "sha256"},
		Authority:   "Uses the caller's Dispatch credential to read only records it can see.",
		Examples:    []clikit.Example{{Command: "dispatch read DSP-1/spec@v2", Class: "fake"}},
	}})
	r.Migrate(
		clikit.MigrationRow{Old: "dispatch read REF", Class: clikit.MigrationUnchanged},
		clikit.MigrationRow{Old: "dispatch read --issue KEY", Class: clikit.MigrationRetired, New: []string{"dispatch read KEY"}},
		clikit.MigrationRow{Old: "dispatch read --ref REF", Class: clikit.MigrationRetired, New: []string{"dispatch read REF"}},
		clikit.MigrationRow{Old: "dispatch read --comment ID", Class: clikit.MigrationRetired, New: []string{"dispatch read ID"}},
		clikit.MigrationRow{Old: "dispatch read --message ID", Class: clikit.MigrationRetired, New: []string{"dispatch read ID"}},
		clikit.MigrationRow{Old: "dispatch doc-read REF", Class: clikit.MigrationRetired, New: []string{"dispatch read REF"}, Note: "With an issue key as REF, the new form is dispatch read KEY/spec."},
		clikit.MigrationRow{Old: "dispatch doc-read", Class: clikit.MigrationRetired, New: []string{"dispatch read REF", "dispatch read KEY/spec"}, Note: "Add @vN to REF to read version N."},
		clikit.MigrationRow{Old: "dispatch doc-read --issue KEY", Class: clikit.MigrationRetired, New: []string{"dispatch read KEY/spec"}},
		clikit.MigrationRow{Old: "dispatch handoff-read", Class: clikit.MigrationRetired, New: []string{"dispatch read KEY/handoff/PHASE"}, Note: "Add @vN to read version N."},
		clikit.MigrationRow{Old: "dispatch handoff-read --issue KEY --phase PHASE", Class: clikit.MigrationRetired, New: []string{"dispatch read KEY/handoff/PHASE"}},
		clikit.MigrationRow{Old: "dispatch start-state", Class: clikit.MigrationRetired, Note: "dispatch read KEY prints why the issue waits."},
	)
}
