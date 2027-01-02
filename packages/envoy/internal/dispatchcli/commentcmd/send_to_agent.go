package commentcmd

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func addSendToAgent(r dispatchcli.Registrar) {
	cmd := &cobra.Command{Use: "send-to-agent", Short: "Send a message to one agent in its own conversation.", Args: cobra.NoArgs, Hidden: true}
	flags := cmd.Flags()
	flags.String("session", "", "Bare session ID of the agent")
	flags.String("body", "", "The message")
	flags.String("body-file", "", "Read the message from FILE, or - for stdin")
	flags.String("delivery", "", "How the message arrives: btw, aside or steer")
	flags.String("in-reply-to", "", "A message ID in the same conversation to reply to")
	cmd.MarkFlagsMutuallyExclusive("body", "body-file")
	r.Add(r.Root(), cmd, dispatchcli.Command{Tool: "dispatch_send_to_agent", Run: runSendToAgent, Declaration: clikit.Declaration{
		Kind: clikit.Resource, Source: source,
		Description: "Send a message to one agent in its own conversation, as today's send-to-agent does. It stays until INFRA-9373 release 1 serves every production replica; comment create --session ID --delivery MODE takes its place.",
		Input:       noStdin,
		Flags:       map[string]clikit.FlagDetails{"body": {FileForm: "--body-file"}, "delivery": {Values: []string{"btw", "aside", "steer"}}},
		Output:      "The message id, how its delivery went, and the Recipients line.",
		Errors:      "Exit 2 names a missing or invalid flag before any request. Exit 1 gives Dispatch's refusal.",
		Authority:   "Needs a credential with the person scope.",
		Examples:    []clikit.Example{{Command: "dispatch send-to-agent --session 01234567-0000-4000-8000-000000000001 --delivery aside --body 'DSP-1: please write up the rota.'", Class: "fake"}},
		Marks:       clikit.Marks{Writes: true},
	}})
}
