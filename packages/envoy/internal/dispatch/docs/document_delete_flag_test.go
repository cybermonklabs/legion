//go:build testhooks

package docs

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/safedeletehooks"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheFlagControlOnlyLetsPreviouslyAdmittedSocketsStoreAfterRestore(t *testing.T) {
	t.Parallel()
	for _, control := range []bool{false, true} {
		name := "normal checks"
		if control {
			name = "control"
		}
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "flag")
			writeFlag := func(value string) {
				if err := os.WriteFile(path, []byte(value), 0600); err != nil {
					t.Fatal(err)
				}
			}
			writeFlag("off")
			rig := newStoreHoldRigWith(t, func(deps *Deps) { deps.DocumentDeleteFile = path })
			old := connectWithScope(t, rig.serverURL, rig.artifactID, "alice", "read-write", "before\n")
			lateToken := mustDialPage(t, rig.serverURL, rig.artifactID, currentDeleteCheckPage(""))
			readUntil(t, lateToken, hocuspocusSync)
			writeFlag("project:DOC")
			newer := connectWithScope(t, rig.serverURL, rig.artifactID, "bob", "read-write", "before\n")
			rig.switches.Set(safedeletehooks.Settings{CountCheckOpenFlagOnly: control})

			markDocumentDeleted(t, rig.database, "DOC-1", rig.artifactID)
			if err := rig.service.CloseDeletedRoom(t.Context(), rig.artifactID); err != nil {
				t.Fatalf("close the deleted room: %v", err)
			}
			if err := restoreDocument(t.Context(), rig.database, "DOC-1", rig.artifactID); err != nil {
				t.Fatal(err)
			}
			requireEnds(t, newer, "admitted while delete was on for the project")
			requireEarlierPageRefused(t, rig.serverURL, rig.artifactID, currentDeleteCheckPage(""), "that first connects after the restore")
			if !control {
				requireEnds(t, old, "delete closes the old socket without the control")
				return
			}

			state := rig.service.lockState(rig.artifactID)
			generation := state.roomGeneration
			rig.service.unlockState(rig.artifactID, state)
			rig.service.settleRoom(rig.artifactID, generation)
			waitForRefusedAppendClose(t, rig.service)

			requireTokenWritable(t, lateToken, rig.artifactID, "on the socket opened before the flag changed")
			const edit = "The original socket sent this after the restore."
			typeOver(t, old, "before", edit)
			testwait.Until(t, "the original socket's edit to reach Postgres", func() (int, bool) {
				rows := storedRowsOf(t, rig.database, rig.artifactID, old.Doc.ClientID())
				return rows, rows > 0
			})
			if got := storedMarkdown(t, rig.database, rig.artifactID); got != edit+"\n" {
				t.Fatalf("Postgres renders %q after the original socket sent an edit, want %q", got, edit+"\n")
			}
		})
	}
}
