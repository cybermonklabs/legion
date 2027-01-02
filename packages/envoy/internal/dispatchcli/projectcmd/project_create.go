package projectcmd

import (
	"slices"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func projectCreate() (*cobra.Command, dispatchcli.Command) {
	cmd := &cobra.Command{Use: "create", Short: "Create a project.", Args: cobra.NoArgs}
	flags := cmd.Flags()
	flags.String("key", "", "Project key: an uppercase letter, then 1 to 9 uppercase letters or digits, such as CORE")
	flags.String("name", "", "Project name with visible text, at most 80 UTF-16 units")
	flags.String("default-assignee", "", "Email of the default assignee, who must have signed in to Dispatch")
	_ = cmd.MarkFlagRequired("key")
	_ = cmd.MarkFlagRequired("name")
	return cmd, dispatchcli.Command{Tool: "dispatch_project", Run: runProjectCreate, Declaration: clikit.Declaration{
		Kind: clikit.Resource, Source: projectSource, Input: projectNoInput,
		Description: "Create a project only when a person asks for one. Dispatch has no command that renames or deletes a project, " +
			"so run dispatch project list first and derive the key from the name. " +
			"Use dispatch issue create for work that belongs in a project that exists. " +
			"Unassigned issues and asks of the project fall back to the default assignee. Without --default-assignee, " +
			"Dispatch uses the person who creates the project, or the person the credential acts for; a credential that acts " +
			"for nobody must name one. On PROJECT_EXISTS after a retry, check whether the first call created the project. " +
			"On PROJECT_SCOPE_DEPLOYMENT, use a credential that can write deployment settings.",
		Output: "A line that names the project, when it was created and its link, a line that names its default assignee, " +
			"and the Recipients line of the write. --json prints Dispatch's answer.",
		Fields:    append(slices.Clone(projectFields), "write_recipients"),
		Errors:    "Dispatch refused the project (an invalid or used key, an invalid name, or a missing right), or Dispatch did not answer.",
		Authority: "Acts for the calling session, or for the signed-in person outside a session.",
		Examples: []clikit.Example{
			{Command: "dispatch project create --key DOC --name Documentation", Class: "fake"},
			{Command: "dispatch project create --key DOC --name Documentation --default-assignee alice@example.com --dry-run", Class: "dry-run"},
		},
		Marks: clikit.Marks{Writes: true},
	}}
}
