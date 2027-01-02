package commentcmd

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func addDeleteMessage(r dispatchcli.Registrar) {
	cmd := &cobra.Command{Use: "delete-message", Short: "Delete an issue message you wrote.", Args: cobra.NoArgs, Hidden: true}
	cmd.Flags().String("message", "", messageHelp)
	r.Add(r.Root(), cmd, dispatchcli.Command{Tool: "dispatch_delete_message", Run: runDeleteMessage, Guards: messageOwnerGuard("delete-message"), Declaration: clikit.Declaration{
		Kind: clikit.Resource, Source: source,
		Description: "Delete an issue message you wrote, as today's delete-message does. It stays until INFRA-9373 release 1 serves every production replica; comment delete ID takes its place.",
		Input:       "None. The command does not read stdin.",
		Output:      "The message and its issue, what no read gives again, and the Recipients line.",
		Errors:      "Exit 2 names a missing or invalid flag before any request. Exit 1 gives Dispatch's refusal; after DELETE_CONTENDED nothing changed, so run the same command again.",
		Authority:   authority,
		Examples:    []clikit.Example{{Command: "dispatch delete-message --message 01234567-0000-4000-8000-000000000001", Class: "fake"}},
		Marks:       clikit.Marks{Writes: true},
	}})
}
