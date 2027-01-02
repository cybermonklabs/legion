package commentcmd

import (
	"context"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/postref"
	"github.com/spf13/cobra"
)

const messageHelp = "A whole message id, or a dispatch://KEY/message/<id> address, whose id may be the start of the id, at least 8 hex characters."

func addEditMessage(r dispatchcli.Registrar) {
	cmd := &cobra.Command{Use: "edit-message", Short: "Correct an issue message you wrote.", Args: cobra.NoArgs, Hidden: true}
	flags := cmd.Flags()
	flags.String("message", "", messageHelp)
	flags.String("body", "", "The whole replacement body")
	flags.String("body-file", "", "Read the replacement body from FILE, or - for stdin")
	cmd.MarkFlagsMutuallyExclusive("body", "body-file")
	r.Add(r.Root(), cmd, dispatchcli.Command{Tool: "dispatch_edit_message", Run: runEditMessage, Guards: messageOwnerGuard("update-message"), Declaration: clikit.Declaration{
		Kind: clikit.Resource, Source: source,
		Description: "Correct an issue message you wrote, as today's edit-message does. It stays until INFRA-9373 release 1 serves every production replica; comment update ID takes its place.",
		Input:       noStdin,
		Flags:       map[string]clikit.FlagDetails{"body": {FileForm: "--body-file"}},
		Output:      "The message and its issue, and the Recipients line.",
		Errors:      "Exit 2 names a missing or invalid flag before any request. Exit 1 gives Dispatch's refusal, or a message reference that names another issue.",
		Authority:   authority,
		Examples:    []clikit.Example{{Command: "dispatch edit-message --message 01234567-0000-4000-8000-000000000001 --body 'Corrected: the export runs at 02:00 UTC.'", Class: "fake"}},
		Marks:       clikit.Marks{Writes: true},
	}})
}

func messageOwnerGuard(step string) map[string]dispatchcli.Guard {
	return map[string]dispatchcli.Guard{step: func(context.Context, dispatchcli.Exec, dispatchcli.StepInput) error { return nil }}
}

func messageArgument(x dispatchcli.Exec) (string, error) {
	value, _ := flagValue(x, "message")
	if value == "" {
		return "", clikit.Usage("--message is required")
	}
	if err := postref.CheckMessage("message", value); err != nil {
		return "", err
	}
	return value, nil
}

func resolveMessage(ctx context.Context, x dispatchcli.Exec, value string) (string, error) {
	sessionID, err := hostSession(ctx, x)
	if err != nil {
		return "", err
	}
	return postref.MessageID(ctx, x, "message", value, sessionID, postref.Steps{})
}
