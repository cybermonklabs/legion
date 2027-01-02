package artifactcmd

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func addRestore(r dispatchcli.Registrar, group *cobra.Command) {
	cmd := &cobra.Command{Use: "restore REF", Short: "Ask Dispatch to restore a deleted document.", Args: cobra.ExactArgs(1)}
	r.Add(group, cmd, dispatchcli.Command{Tool: "dispatch_artifact_restore", Run: runRestore, Declaration: clikit.Declaration{
		Kind: clikit.Resource, Source: "dispatch",
		Description: "Ask Dispatch to restore a deleted document, found among the owner's deleted documents too.",
		Input:       "REF is KEY/artifact/SLUG, PROJECT/artifact/SLUG, a dispatch:// or web address of a document, or an artifact ID, with no @vN.",
		Output:      "That Dispatch answered the restore, and the write's recipients.",
		Errors:      "A REF with @vN, or one that names a session's file, exits 2 before a request. A REF that matches no document, and the server's refusal (this Dispatch answers every restore 409 RESTORE_NOT_AVAILABLE), print the problem on stderr.",
		Authority:   "Uses the caller's Dispatch credential.",
		Examples:    []clikit.Example{{Command: "dispatch artifact restore DSP-1/artifact/old-notes-md", Class: "fake"}},
	}})
}
