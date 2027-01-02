package projectcmd

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func projectCreate() (*cobra.Command, dispatchcli.Command) {
	cmd := &cobra.Command{Use: "create", Short: "Create a project.", Args: cobra.NoArgs}
	return cmd, dispatchcli.Command{Tool: "dispatch_project", Run: notBuilt, Declaration: clikit.Declaration{
		Kind: clikit.Resource, Source: "dispatch", Description: "Create a project.",
		Marks: clikit.Marks{Writes: true},
	}}
}
