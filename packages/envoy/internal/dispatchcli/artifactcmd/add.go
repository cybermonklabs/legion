// Package artifactcmd holds the artifact leaves of the Go dispatch that write and check documents:
// artifact upload, edit, check, delete, restore and update. They take the place of today's artifact,
// doc-edit, spec-form, artifact-delete, artifact-restore and artifact-rename, whose rows the
// migration table holds.
package artifactcmd

import (
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

type leaf func() (*cobra.Command, dispatchcli.Command)

// Add registers the leaves under the group artifact.
func Add(r dispatchcli.Registrar) {
	artifact := r.Group("artifact", "Write, check and manage the documents, files and pictures of issues and projects.")
	for _, l := range []leaf{artifactDelete, artifactRestore, artifactUpdate} {
		cmd, c := l()
		r.Add(artifact, cmd, c)
	}
}
