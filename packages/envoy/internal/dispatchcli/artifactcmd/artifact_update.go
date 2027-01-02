package artifactcmd

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func addUpdate(r dispatchcli.Registrar, group *cobra.Command) {
	cmd := &cobra.Command{Use: "update REF", Short: "Rename a document; its slug stays.", Args: cobra.ExactArgs(1)}
	cmd.Flags().String("name", "", "The document's new name")
	r.Add(group, cmd, dispatchcli.Command{Tool: "dispatch_artifact_rename", Run: runUpdate, Declaration: clikit.Declaration{
		Kind: clikit.Resource, Source: "dispatch",
		Description: "Rename a live document. Its slug stays, so every reference to it still reads it.",
		Input:       "REF is KEY/artifact/SLUG, PROJECT/artifact/SLUG, a dispatch:// or web address of a document, or an artifact ID, with no @vN. --name is required.",
		Output:      "The old and new names, the slug that stays, and the write's recipients.",
		Errors:      "A REF with @vN, one that names a session's file, or no --name exits 2 before a request. A REF that matches no document, a removed document, and the server's refusal of the new name print the problem on stderr.",
		Authority:   "Uses the caller's Dispatch credential.",
		Examples:    []clikit.Example{{Command: "dispatch artifact update DSP-1/artifact/notes-md --name 'Rollout notes.md'", Class: "fake"}},
	}})
}
