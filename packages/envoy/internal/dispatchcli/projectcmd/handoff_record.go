package projectcmd

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func handoffRecord() (*cobra.Command, dispatchcli.Command) {
	cmd := &cobra.Command{Use: "record", Short: "Record a handoff for an issue phase.", Args: cobra.NoArgs}
	flags := cmd.Flags()
	flags.String("issue", "", readsIssueHelp+"; LEGION_ISSUE when absent")
	flags.String("phase", "", "The phase the handoff ends: a lowercase letter, then up to 31 lowercase letters, digits or hyphens, such as implement")
	flags.String("body", "", "The handoff body: one JSON object")
	flags.String("body-file", "", "Read the handoff body from FILE, or - for stdin")
	cmd.MarkFlagsMutuallyExclusive("body", "body-file")
	return cmd, dispatchcli.Command{Tool: "dispatch_handoff_write", Run: runHandoffRecord, Declaration: clikit.Declaration{
		Kind: clikit.Resource, Source: "dispatch",
		Description: "Record the handoff of one phase of an issue: a JSON object the next role reads. Each record of a phase is a new version. " +
			"The call needs a session, and records the handoff as that session's.",
		Input:     "Read the body from stdin when --body-file is -.",
		Output:    "The phase, the issue, the version and the id of the handoff recorded. --json prints the handoff summary.",
		Fields:    []string{"id", "issue_key", "phase", "version", "author", "created_at"},
		Errors:    "A call with no session fails with NO_SESSION. Dispatch refused the write, or could not be reached.",
		Authority: "Uses the caller's Dispatch credential, acting for the caller's session.",
		Flags:     map[string]clikit.FlagDetails{"body": {FileForm: "--body-file"}},
		Marks:     clikit.Marks{Writes: true},
		Examples:  []clikit.Example{{Command: `dispatch handoff record --issue INFRA-3469 --phase implement --body '{"summary":"The upload path is ready for review."}'`, Class: "fake"}},
	}}
}
