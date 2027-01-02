package projectcmd

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func projectList() (*cobra.Command, dispatchcli.Command) {
	cmd := &cobra.Command{Use: "list", Short: "List projects.", Args: cobra.NoArgs}
	return cmd, dispatchcli.Command{Tool: "dispatch_projects", Run: notBuilt, Declaration: clikit.Declaration{
		Kind: clikit.List, Source: "dispatch", Description: "List projects.",
	}}
}
