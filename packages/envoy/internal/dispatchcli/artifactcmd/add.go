// Package artifactcmd holds the artifact leaves of the Go dispatch that write or check documents:
// artifact upload, delete, restore, update, edit and check. artifact approve and review are
// reviewcmd's.
package artifactcmd

import (
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

const groupShort = "Upload, change, remove and check Dispatch documents."

// Add registers the artifact leaves of this group with the frame.
func Add(r dispatchcli.Registrar) {
	group := r.Group("artifact", groupShort)
	addUpload(r, group)
	addDelete(r, group)
	addRestore(r, group)
	addUpdate(r, group)
	addEdit(r, group)
	addArtifactCheck(r, group)
}

func stringFlag(cmd *cobra.Command, name string) (string, bool) {
	flag := cmd.Flags().Lookup(name)
	if flag == nil || !flag.Changed {
		return "", false
	}
	return flag.Value.String(), true
}
