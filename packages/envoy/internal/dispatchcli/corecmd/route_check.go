package corecmd

import (
	"context"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire/tools"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func addRouteCheck(r dispatchcli.Registrar) {
	cmd := &cobra.Command{Use: "check", Short: "Check the command's routes against the server's OpenAPI documents."}
	clikit.AddOutputFlags(cmd)
	r.Add(r.Group("route", "Check Dispatch API routes."), cmd, dispatchcli.Command{
		Declaration: clikit.Declaration{
			Kind:        clikit.Check,
			Source:      "local",
			Right:       clikit.NoRight,
			Description: "Read the public and internal OpenAPI documents. Check the operations, query parameters and request body members used by this dispatch build.",
			Input:       "No operands or standard input.",
			Output:      "Whether the route check passed, with any routes that the server does not list in an OpenAPI document.",
			Fields:      []string{"passed", "reasons", "/reasons/-", "unlisted", "/unlisted/-"},
			Errors:      "A document could not be checked or a declared operation, query parameter or body member is missing.",
			Authority:   "The two OpenAPI documents are read without a credential.",
			Examples:    []clikit.Example{{Command: "dispatch route check", Class: "fake"}},
		},
		Run: func(ctx context.Context, x dispatchcli.Exec, _ []string) error {
			return runRouteCheck(ctx, x, tools.All)
		},
	})
}
