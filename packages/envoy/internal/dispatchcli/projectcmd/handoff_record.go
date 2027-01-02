package projectcmd

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func handoffRecord() (*cobra.Command, dispatchcli.Command) {
	cmd := &cobra.Command{Use: "record", Short: "Record a handoff for an issue phase.", Args: cobra.NoArgs}
	return cmd, dispatchcli.Command{Tool: "dispatch_handoff_write", Run: notBuilt, Declaration: clikit.Declaration{
		Kind: clikit.Resource, Source: "dispatch", Description: "Record a handoff for an issue phase.",
		Marks: clikit.Marks{Writes: true},
	}}
}
