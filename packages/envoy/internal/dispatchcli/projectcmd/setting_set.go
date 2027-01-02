package projectcmd

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func settingSet() (*cobra.Command, dispatchcli.Command) {
	cmd := &cobra.Command{Use: "set SETTING VALUE", Short: "Set a setting.", Args: cobra.ExactArgs(2)}
	return cmd, dispatchcli.Command{Tool: "dispatch_config", Run: notBuilt, Declaration: clikit.Declaration{
		Kind: clikit.Resource, Source: "dispatch", Description: "Set a setting.",
		Marks: clikit.Marks{Writes: true},
	}}
}
