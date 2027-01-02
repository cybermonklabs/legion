package corecmd

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/spf13/cobra"
)

func newAuthLoginCommand() *cobra.Command {
	cmd := &cobra.Command{Use: "login --device", Short: "Sign in to Dispatch through the secrets broker."}
	clikit.AddOutputFlags(cmd)
	flags := cmd.Flags()
	flags.Bool("device", false, "Use the broker's device authorization flow")
	flags.String("person", "", "Email address of the person who approves the sign-in")
	flags.String("scope", "", "Comma-separated Dispatch scopes, or none for a sign-in with no scopes")
	flags.String("reason", "", "Reason for requesting the sign-in")
	return cmd
}
