package projectcmd

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func architectureSync() (*cobra.Command, dispatchcli.Command) {
	cmd := &cobra.Command{Use: "sync", Short: "Sync a project's architecture from its repositories.", Args: cobra.NoArgs}
	return cmd, dispatchcli.Command{Tool: "dispatch_architecture_sync", Run: notBuilt, Declaration: clikit.Declaration{
		Kind: clikit.Resource, Source: "dispatch", Description: "Sync a project's architecture from its repositories.",
		Marks: clikit.Marks{Writes: true},
	}}
}
