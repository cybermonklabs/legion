package commentcmd

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func commentUpdate() (*cobra.Command, dispatchcli.Command) {
	cmd := &cobra.Command{Use: "update ID", Short: "Correct a comment you wrote.", Args: cobra.ExactArgs(1)}
	cmd.Flags().String("body", "", "The entire replacement body.")
	cmd.Flags().String("body-file", "", "Read the replacement body from a file, or - for stdin.")
	d := commentDeclaration(
		"Correct a comment you wrote, even on a closed issue. For a suggestion, this changes its rationale, not its replacement. "+
			"Use dispatch comment reply for a new point. The edit keeps the ID, thread, and anchor. Dispatch refuses edits to deleted comments. "+
			"Use dispatch read <comment reference> --history for earlier bodies, who replaced them, and when.",
		"The edited comment, and a line that names it and its issue or document.",
		"dispatch comment update 01234567-0000-4000-8000-000000000001 --body 'Corrected: the retry window is 72 hours, not 24.'")
	d.Input = "With --body-file -, the body from stdin."
	d.Flags = map[string]clikit.FlagDetails{"body": {FileForm: "body-file"}}
	return cmd, dispatchcli.Command{Tool: "dispatch_edit_comment", Run: runCommentUpdate, Declaration: d}
}
