package artifactcmd

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

func addDelete(r dispatchcli.Registrar, group *cobra.Command) {
	cmd := &cobra.Command{Use: "delete REF", Short: "Remove an untouched document of an open issue for good.", Args: cobra.ExactArgs(1)}
	r.Add(group, cmd, dispatchcli.Command{Tool: "dispatch_artifact_delete", Run: runDelete, Declaration: clikit.Declaration{
		Kind: clikit.Resource, Source: "dispatch",
		Description: "Remove a document of an open issue that no one has written in yet, such as one made by typing a title. The removal is permanent: " +
			"Dispatch deletes its artifact row, its name takes a new upload and no restore brings it back. A document already deleted changes nothing.",
		Input:     "REF is KEY/artifact/SLUG, PROJECT/artifact/SLUG, a dispatch:// or web address of a document, or an artifact ID, with no @vN.",
		Output:    "What Dispatch removed, or when the document was already deleted, and the write's recipients.",
		Errors:    "A REF with @vN, or one that names a session's file, exits 2 before a request. A REF that matches no document, and the server's refusal (a project document, a document someone has written in, a document of a closed issue, or a credential without a person's right), print the problem on stderr.",
		Authority: "Needs a person's Dispatch credential.",
		Examples:  []clikit.Example{{Command: "dispatch artifact delete DSP-1/artifact/empty-notes-md", Class: "fake"}},
	}})
}
