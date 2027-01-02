package corecmd

import "github.com/spf13/cobra"

func newAPICommand() *cobra.Command {
	cmd := &cobra.Command{Use: "api"}
	flags := cmd.Flags()
	flags.String("path", "", "Dispatch API path with an optional query")
	flags.String("method", "GET", "HTTP request method")
	flags.String("body", "", "Request body")
	flags.String("body-file", "", "Read the request body from a file or - for stdin")
	flags.String("idempotency-key", "", "Use this Idempotency-Key")
	return cmd
}
