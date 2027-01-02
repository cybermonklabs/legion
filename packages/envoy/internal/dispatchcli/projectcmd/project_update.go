package projectcmd

import (
	"slices"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func projectUpdate() (*cobra.Command, dispatchcli.Command) {
	cmd := &cobra.Command{Use: "update KEY", Short: "Change a project's defaults.", Args: func(_ *cobra.Command, args []string) error {
		if len(args) != 1 {
			return clikit.Usage("Give one KEY: the key of the project to change, such as DSP.")
		}
		return nil
	}}
	flags := cmd.Flags()
	flags.String("default-assignee", "", "Email of the person the project's unowned work lands on, who must have signed in to Dispatch")
	flags.String("default-repository", "", "Repository, owner/name, that an issue of the project resolves to when neither it nor an issue above it names one; an empty value clears it")
	flags.String("proven-sessions", "", "on or off: whether role-holder publications, recorded results' roles and P0 child filings count a session only on a credential that proves it")
	return cmd, dispatchcli.Command{Tool: "dispatch_config", Run: runProjectUpdate, Declaration: clikit.Declaration{
		Kind: clikit.Resource, Source: projectSource, Input: projectNoInput,
		Description: "Change a project's default assignee, default repository or proven-sessions setting. " +
			"Give at least one of --default-assignee, --default-repository and --proven-sessions: each flag given sends its field, " +
			"and a flag left out leaves its setting as it is. " +
			"The default assignee and turning proven sessions off need the settings right. " +
			"Turn proven sessions on only after the project's daemon and pods use their own tokens: earlier, it blocks " +
			"role-holder publications on the shared token, stops an architect on that token from filing a child with no " +
			"priority under a P0 parent, and records results made with that token without a role.",
		Arguments: []clikit.Argument{{Name: "KEY", Binding: "project", Required: true, Description: "Key of the project to change, such as DSP."}},
		Flags:     map[string]clikit.FlagDetails{"proven-sessions": {Values: []string{"on", "off"}}},
		Output:    "The project as Dispatch answered it, as indented JSON. --json prints Dispatch's answer byte for byte.",
		Fields:    append(slices.Clone(projectFields), "write_recipients"),
		Errors:    "Dispatch refused the change (an unknown project, a person who never signed in, an invalid repository, or a missing right), or Dispatch did not answer.",
		Authority: "Acts for the calling session, or for the signed-in person outside a session.",
		Examples: []clikit.Example{
			{Command: "dispatch project update DSP --default-assignee alice@example.com", Class: "fake"},
			{Command: "dispatch project update DSP --default-repository acme/widgets --proven-sessions on --dry-run", Class: "dry-run"},
		},
		Marks: clikit.Marks{Writes: true},
	}}
}
