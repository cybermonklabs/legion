package projectcmd

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func settingList() (*cobra.Command, dispatchcli.Command) {
	cmd := &cobra.Command{Use: "list", Short: "List settings.", Args: cobra.NoArgs}
	return cmd, dispatchcli.Command{Tool: "dispatch_config", Run: notBuilt, Declaration: clikit.Declaration{
		Kind: clikit.List, Source: "dispatch", Description: "List settings.",
	}}
}
