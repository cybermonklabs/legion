package main

import (
	"context"
	"os"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire/tools"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func main() {
	decls := []tools.Declaration{{Tool: "dispatch_issue_view", Right: tools.RightPerson}}
	stdio := dispatchcli.Stdio{Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr}
	os.Exit(dispatchcli.Main(os.Args[1:], os.Getenv, stdio, decls, fixture))
}

func fixture(r dispatchcli.Registrar) {
	issue := r.Group("issue", "Work with issues")
	cmd := &cobra.Command{Use: "view", Short: "Read an issue"}
	clikit.AddOutputFlags(cmd)
	r.Add(issue, cmd, dispatchcli.Command{
		Tool:        "dispatch_issue_view",
		Declaration: clikit.Declaration{Kind: clikit.Resource, Right: clikit.Right("person"), Fields: []string{"key"}},
		Run: func(_ context.Context, x dispatchcli.Exec, _ []string) error {
			return x.Print(clikit.Resource, []byte("{\"key\":\"DSP-1\"}\n"), "DSP-1\n")
		},
	})
	r.Migrate(clikit.MigrationRow{Old: "dispatch issue-view", Class: clikit.MigrationRetired, New: []string{"dispatch issue view"}})
}
