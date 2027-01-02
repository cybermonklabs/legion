package projectcmd

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func architectureSync() (*cobra.Command, dispatchcli.Command) {
	cmd := &cobra.Command{Use: "sync", Short: "Sync a project's architecture from its repositories.", Args: cobra.NoArgs}
	cmd.Flags().String("project", "", "Key of the project whose architecture sources to import, such as CORE")
	cmd.Flags().String("repo", "", "Import only this source, owner/name, such as acme/infra; without it, every source of the project imports")
	_ = cmd.MarkFlagRequired("project")
	return cmd, dispatchcli.Command{Tool: "dispatch_architecture_sync", Run: runArchitectureSync, Declaration: clikit.Declaration{
		Kind: clikit.List, Source: projectSource, Input: projectNoInput,
		Description: "Import components from a project's saved architecture sources now, rather than waiting for the five-minute schedule. " +
			"A failed source keeps its previous components. " +
			"If a reason names the GitHub App, its installation or the branch, check the GitHub App's access and the branch name. " +
			"On SOURCE_NOT_FOUND, list the saved sources with dispatch architecture source list --project KEY.",
		Output: "One line for each source: the commit it imported and when. When a source failed, the command prints nothing on stdout " +
			"and exits 1 with ARCHITECTURE_SYNC_FAILED, whose problems give each source's line: the reason of each failure and " +
			"what stays of its model. --json prints Dispatch's page of sources.",
		Fields:    architectureSourceFields,
		Errors:    "Dispatch refused the sync (an unknown project or source, or a missing right), a source failed to import, or Dispatch did not answer.",
		Authority: "Acts for the calling session, or for the signed-in person outside a session.",
		Examples: []clikit.Example{
			{Command: "dispatch architecture sync --project INFRA", Class: "fake"},
			{Command: "dispatch architecture sync --project INFRA --repo cybermonklabs/legion --dry-run", Class: "dry-run"},
		},
		Marks: clikit.Marks{Writes: true},
	}}
}
