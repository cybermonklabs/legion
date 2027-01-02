package launchercmd

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func addAgentView(program *clikit.Program, parent *cobra.Command, frame dispatchcli.Frame) {
	cmd := &cobra.Command{Use: "view", Short: "Show the calling agent's launcher identity"}
	out := clikit.AddOutputFlags(cmd)
	cmd.RunE = func(cmd *cobra.Command, _ []string) error { return runAgentView(cmd, frame, out) }
	parent.AddCommand(cmd)
	program.Declare(cmd, clikit.Declaration{
		Kind: clikit.Resource, Right: clikit.NoRight, Source: "launcher",
		Description: "Read the session, issue, role and saved directory from the local launcher.",
		Input:       "No arguments or stdin.", Output: "The identity the launcher returned.",
		Fields:    []string{"id", "state", "session", "issue", "role", "saved"},
		Errors:    "The launcher did not provide an identity or its session differs from the detected session.",
		Authority: "The launcher names the calling agent. This command contacts no Dispatch server.",
		Examples:  []clikit.Example{{Command: "dispatch agent view --json", Class: "fake"}},
		Operation: "launcher agent",
	})
}
