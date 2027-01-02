package corecmd

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func addAuthView(r dispatchcli.Registrar) {
	cmd := &cobra.Command{Use: "view", Short: "Show the caller's Dispatch identity and rights."}
	clikit.AddOutputFlags(cmd)
	r.Add(r.Group("auth", "Inspect or change the Dispatch sign-in."), cmd, dispatchcli.Command{
		Tool: "dispatch_whoami",
		Declaration: clikit.Declaration{
			Kind:        clikit.Resource,
			Source:      "dispatch_whoami",
			Right:       clikit.NoRight,
			Description: "Read the identity and scopes of the current Dispatch credential. Save the rights for local help and completion.",
			Input:       "No operands or standard input.",
			Output:      "Show the session, a person or service where known, and the credential's rights. JSON prints the server's answer.",
			Fields:      []string{"kind", "person", "session", "service", "project", "project_scope", "project_lost", "scopes", "/scopes/-", "cut", "member_kind", "sign_in_required", "admin", "origins", "/origins/-"},
			Errors:      "The local session is ambiguous, the server refused the credential, or the rights could not be saved.",
			Authority:   "Dispatch reports which identity and scopes the credential proves.",
			Examples:    []clikit.Example{{Command: "dispatch auth view", Class: "fake"}},
		},
		Run: runAuthView,
	})
	r.Migrate(clikit.MigrationRow{Old: "dispatch whoami", Class: clikit.MigrationRetired, New: []string{"dispatch auth view"}})
}
