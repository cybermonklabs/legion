package corecmd

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

var apiMethods = []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE"}

func addAPI(r dispatchcli.Registrar) {
	cmd := newAPICommand()
	r.Add(r.Root(), cmd, dispatchcli.Command{
		Tool: "dispatch_api",
		Declaration: clikit.Declaration{
			Kind:        clikit.Bytes,
			Source:      "dispatch_api",
			Right:       clikit.NoRight,
			Description: "Send one request to an HTTP route in Dispatch. The path may include a query.",
			Input:       "Use --body for an inline body, --body-file PATH to read a file, or --body-file - to read stdin. The command sends the bytes as supplied.",
			Output:      "The successful response body, byte for byte. The selected route decides its format.",
			Errors:      "Invalid input is refused before a request. A failed request prints the server's problem on stderr.",
			Authority:   "Dispatch checks the caller's credential and the route's rights.",
			Flags: map[string]clikit.FlagDetails{
				"method": {Values: apiMethods},
				"body":   {FileForm: "--body-file PATH"},
			},
			Examples: []clikit.Example{{Command: "dispatch api --path /api/v2/openapi", Class: "fake"}},
			Marks:    clikit.Marks{Writes: true},
		},
		Run: runAPI,
	})
	r.Migrate(
		clikit.MigrationRow{Old: "dispatch api", Class: clikit.MigrationUnchanged},
		clikit.MigrationRow{Old: "dispatch lens", Class: clikit.MigrationRetired, New: []string{"dispatch api"}, Note: "With the route POST /api/v2/issues/KEY/lenses."},
		clikit.MigrationRow{Old: "dispatch finding", Class: clikit.MigrationRetired, New: []string{"dispatch api"}, Note: "With the route POST /api/v2/issues/KEY/nodes/NODE/findings."},
		clikit.MigrationRow{Old: "dispatch risk", Class: clikit.MigrationRetired, New: []string{"dispatch api"}, Note: "With the route POST /api/v2/issues/KEY/risks."},
		clikit.MigrationRow{Old: "dispatch constraint", Class: clikit.MigrationRetired, New: []string{"dispatch api"}, Note: "With the route POST /api/v2/issues/KEY/constraints."},
		clikit.MigrationRow{Old: "dispatch constraints", Class: clikit.MigrationRetired, New: []string{"dispatch api"}, Note: "With the route GET /api/v2/issues/KEY/constraints."},
		clikit.MigrationRow{Old: "dispatch pointer", Class: clikit.MigrationRetired, New: []string{"dispatch api"}, Note: "With the route POST /api/v2/issues/KEY/nodes/NODE/pointers."},
		clikit.MigrationRow{Old: "dispatch lenses", Class: clikit.MigrationRetired, New: []string{"dispatch api"}, Note: "With the route GET /api/v2/lenses?on=NODE."},
		clikit.MigrationRow{Old: "dispatch state", Class: clikit.MigrationRetired, New: []string{"dispatch api"}, Note: "With the route PUT /api/v2/issues/KEY/nodes/NODE/state."},
		clikit.MigrationRow{Old: "dispatch settle", Class: clikit.MigrationRetired, New: []string{"dispatch api"}, Note: "With the route PUT /api/v2/issues/KEY/nodes/NODE/state and the state settled."},
		clikit.MigrationRow{Old: "dispatch proposed", Class: clikit.MigrationRetired, New: []string{"dispatch api"}, Note: "With the route GET /api/v2/issues/KEY/nodes?state=proposed."},
		clikit.MigrationRow{Old: "dispatch premortem-convert", Class: clikit.MigrationRetired, New: []string{"dispatch api"}, Note: "With the route POST /api/v1/issues/KEY/artifacts/SLUG/premortem-convert."},
	)
}

func newAPICommand() *cobra.Command {
	cmd := &cobra.Command{Use: "api --path PATH", Short: "Call a Dispatch HTTP API route."}
	clikit.AddOutputFlags(cmd)
	flags := cmd.Flags()
	flags.String("path", "", "Dispatch API path with an optional query")
	flags.String("method", "GET", "HTTP request method")
	flags.String("body", "", "Request body")
	flags.String("body-file", "", "Read the request body from a file or - for stdin")
	flags.String("idempotency-key", "", "Use this Idempotency-Key")
	return cmd
}
