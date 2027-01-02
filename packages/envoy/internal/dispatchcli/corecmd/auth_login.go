package corecmd

import (
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func addAuthLogin(r dispatchcli.Registrar) {
	cmd := newAuthLoginCommand()
	r.Add(r.Group("auth", "Inspect or change the Dispatch sign-in."), cmd, dispatchcli.Command{
		Declaration: clikit.Declaration{
			Kind:        clikit.Interactive,
			Source:      "local",
			Right:       clikit.NoRight,
			Description: "Ask the secrets broker for a Dispatch sign-in through a device login. It asks for the scope person unless --scope names other sign-in scopes, and holds exactly the scopes that the person approves.",
			Input:       "Use --device and give the approver's email with --person or AGENT_SECRETS_PERSON. AGENT_SECRETS_URL selects the broker.",
			Output:      "The verification instructions go to stderr while the command waits. On approval the command saves the login and prints its credential identifier, expiration and approved scopes.",
			Fields:      []string{"credential_id", "expires_at", "scopes", "/scopes/-"},
			Errors:      "The broker could not issue an approved device login, or a local file could not be saved.",
			Authority:   "The person named in the request approves the login through the secrets broker.",
			Examples:    []clikit.Example{{Command: "dispatch auth login --device --person ada@example.test --scope person", Class: "fake"}},
			Marks:       clikit.Marks{Writes: true},
		},
		Run: runAuthLogin,
	})
	r.Migrate(clikit.MigrationRow{Old: "dispatch login", Class: clikit.MigrationRetired, New: []string{"dispatch auth login"}})
}

func newAuthLoginCommand() *cobra.Command {
	cmd := &cobra.Command{Use: "login --device", Short: "Sign in to Dispatch through the secrets broker."}
	clikit.AddOutputFlags(cmd)
	flags := cmd.Flags()
	flags.Bool("device", false, "Use the broker's device authorization flow")
	flags.String("person", "", "Email address of the person who approves the sign-in")
	flags.String("scope", "person", "Comma-separated Dispatch sign-in scopes, from "+strings.Join(contracts.DispatchSignInScopes, ", ")+", or none for a sign-in with no scopes")
	flags.String("reason", "", "Reason for requesting the sign-in")
	return cmd
}
