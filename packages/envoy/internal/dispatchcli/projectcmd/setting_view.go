package projectcmd

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func settingView() (*cobra.Command, dispatchcli.Command) {
	cmd := &cobra.Command{Use: "view SETTING", Short: "Show one setting.", Args: cobra.ExactArgs(1)}
	return cmd, dispatchcli.Command{Tool: "dispatch_config", Run: notBuilt, Declaration: clikit.Declaration{
		Kind: clikit.Resource, Source: "dispatch", Description: "Show one setting.",
	}}
}
