package commentcmd

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func addMessage(r dispatchcli.Registrar) {
	cmd := &cobra.Command{Use: "message", Short: "Post a message on an issue, or answer a message sent to this session.", Args: cobra.NoArgs, Hidden: true}
	flags := cmd.Flags()
	flags.String("issue", "", "Issue key or owner/repo#n; defaults to LEGION_ISSUE")
	flags.String("body", "", "The message")
	flags.String("body-file", "", "Read the message from FILE, or - for stdin")
	flags.String("in-reply-to", "", "A whole message ID, a dispatch://KEY/message/<id> address, or a block of one")
	flags.StringArray("image", nil, "A picture to attach; repeat for more")
	cmd.MarkFlagsMutuallyExclusive("body", "body-file")
	r.Add(r.Root(), cmd, dispatchcli.Command{Tool: "dispatch_message", Run: runMessage, Declaration: clikit.Declaration{
		Kind: clikit.Resource, Source: source,
		Description: "Post a message on an issue, or, with a bare --in-reply-to and no issue, answer a message that reached this session, as today's message does. It stays until INFRA-9373 release 1 serves every production replica; comment create and comment reply take its place.",
		Input:       noStdin,
		Flags:       map[string]clikit.FlagDetails{"body": {FileForm: "--body-file"}},
		Output:      "The message and its address, or the reply and how it stands, the advice of the write, and the Recipients line.",
		Errors:      "Exit 2 names a missing or invalid flag before any request. Exit 1 gives Dispatch's refusal, or an --image, which this build does not upload.",
		Authority:   authority,
		Examples:    []clikit.Example{{Command: "dispatch message --issue DSP-1 --body 'The export now runs at 02:00 UTC.'", Class: "fake"}},
		Marks:       clikit.Marks{Writes: true},
	}})
}
