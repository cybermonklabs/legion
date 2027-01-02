package projectcmd

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func limitList() (*cobra.Command, dispatchcli.Command) {
	cmd := &cobra.Command{Use: "list", Short: "List the caller's limits.", Args: cobra.NoArgs}
	return cmd, dispatchcli.Command{Tool: "dispatch_limits", Run: runLimitList, Declaration: clikit.Declaration{
		Kind: clikit.Resource, Source: "dispatch",
		Description: "Read the server's limits for write bodies, ask questions and options, event bodies, requests, documents and handoffs. " +
			"The server refuses writes that exceed the write limits. The event-body limit cuts only the event copy. " +
			"Read the original comment or message for the full body.",
		Input:     "None. The command does not read stdin.",
		Output:    "One line for each limit that Dispatch holds a write to. --json prints the limits object of GET /api/v2/schema.",
		Fields:    []string{"block_units", "item_blocks", "ask_units", "ask_question_units", "approval_summary_units", "ask_options", "event_body_units", "request_bytes", "document_bytes", "handoff_bytes", "file_bytes", "file_too_large"},
		Errors:    "Dispatch refused the read, or could not be reached.",
		Authority: "Uses the caller's Dispatch credential; any signed-in caller reads the limits.",
		Examples:  []clikit.Example{{Command: "dispatch limit list", Class: "fake"}},
	}}
}
