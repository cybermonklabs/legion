package artifactcmd

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

const checkFindingsExit = 3

func addArtifactCheck(r dispatchcli.Registrar, group *cobra.Command) {
	cmd, c := artifactCheck()
	r.Add(group, cmd, c)
}

func artifactCheck() (*cobra.Command, dispatchcli.Command) {
	cmd := &cobra.Command{
		Use:   "check [REF]",
		Short: "Check the form of The Spec in a document, or in the spec and the Verification document of an issue.",
		Args:  cobra.MaximumNArgs(1),
	}
	cmd.Flags().String("root", "", "KEY: list the scope and the counts of the spec and the Verification document of each issue under the root issue KEY. It takes no REF and no --terms.")
	cmd.Flags().Bool("terms", false, "List the terms of the root of the document, with each definition and the document that gives it, in place of the findings.")
	return cmd, dispatchcli.Command{Tool: "dispatch_spec_form", Run: checkRun, Declaration: clikit.Declaration{
		Kind: clikit.Composite, Source: "Dispatch API",
		Description: "Check whether the text of a document has the form of The Spec that an approval request needs. " +
			"REF names one document, at version N with @vN and else at its newest version. An issue KEY checks its spec and its " +
			"Verification document together, and with no REF, LEGION_ISSUE names the issue. Each finding names the text and the " +
			"rule that it breaks; with no finding, the output counts the texts that Dispatch read. For a document outside the " +
			"scope of a root, the output says why its findings refuse no approval request. --root KEY lists the scope and the " +
			"counts of the spec and the Verification document of each issue under the root KEY, with no REF, and --terms lists " +
			"the terms of the root. The check writes nothing.",
		Arguments: []clikit.Argument{{Name: "REF", Binding: "ref", Description: "The document: KEY/spec, KEY/plan, KEY/artifact/SLUG, " +
			"PROJECT/artifact/SLUG, a dispatch:// address, a Dispatch link or a whole artifact id, with @vN for one version. An " +
			"issue KEY checks the spec and the Verification document of the issue. With no REF, LEGION_ISSUE names the issue."}},
		Input: "None. The command does not read stdin.",
		Output: "The findings, one line each, in the words of Dispatch; with no finding, a line that counts the texts that Dispatch " +
			"read. For an issue, the name and the version of each document, then its lines. --root prints a line for each issue " +
			"under the root and for each of its documents, then the counts; --terms prints the list of terms. With --json, the " +
			"document, its version, scope, refuses_approval, findings_total and findings, one such entry for each document of an " +
			"issue, the counts for --root, or the root, the terms and the unread versions for --terms.",
		Errors: "REF does not parse, names an agent's file or names an issue with a version, or --root has no value, names " +
			"no issue KEY, or goes with REF or --terms (exit 2); no issue or document matches REF; Dispatch refuses the read (NO_VERSION for a document with " +
			"no settled version, INVALID_INPUT for a file or a picture, ARTIFACT_NOT_FOUND, ISSUE_NOT_FOUND); or Dispatch did not " +
			"answer. The command prints nothing on stdout.",
		ExitCodes: []clikit.Exit{{Code: checkFindingsExit, Meaning: "The check found texts that break the form of The Spec. The findings are on stdout."}},
		Authority: "Uses the caller's Dispatch credential to read only the issues and documents that it can see.",
		Marks:     clikit.Marks{Writes: false},
		Examples: checkExamples("dispatch artifact check DSP-1/spec@v3", "dispatch artifact check DSP-1",
			"dispatch artifact check --root DSP-1", "dispatch artifact check DSP-1/spec --terms"),
	}}
}
