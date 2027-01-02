package projectcmd

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func architectureSourceList() (*cobra.Command, dispatchcli.Command) {
	cmd := &cobra.Command{Use: "list", Short: "List a project's architecture sources.", Args: cobra.NoArgs}
	cmd.Flags().String("project", "", "Key of the project whose architecture sources to list, such as CORE")
	_ = cmd.MarkFlagRequired("project")
	projectPageFlags(cmd, "sources")
	return cmd, dispatchcli.Command{Tool: "dispatch_architecture_source", Run: runArchitectureSourceList, Declaration: clikit.Declaration{
		Kind: clikit.List, Source: projectSource, Input: projectNoInput,
		Description: "List the repositories whose .dispatch/architecture/ files define a project's components, one page at a time. " +
			"Each repository is one source. " +
			"Use dispatch setting set architecture-sources/OWNER/REPO BRANCH --project KEY or dispatch setting delete " +
			"architecture-sources/OWNER/REPO --project KEY to change the sources, and dispatch architecture sync to import them now.",
		Output: "A heading, then one line for each source: owner/repo@branch, its last imported commit, its component count and " +
			"its last error. A last line gives the offset of the next page when the list has more. --json prints Dispatch's page; " +
			"with --all, every source as {\"items\", \"total\"}.",
		Fields:    architectureSourceFields,
		Errors:    "Dispatch refused the read (an unknown project or a project the caller cannot read), or Dispatch did not answer.",
		Authority: "Reads the sources of a project that the caller's credential can see.",
		Examples: []clikit.Example{
			{Command: "dispatch architecture source list --project INFRA", Class: "fake"},
			{Command: "dispatch architecture source list --project INFRA --fields repo,branch", Class: "fake"},
		},
	}}
}
