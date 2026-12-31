//go:build testhooks

package docs

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

//nolint:paralleltest // it records every document render the process makes in the package variable documentRenders (countRenders), which refuses a second recorder and would count the renders of the tests beside it.
func TestAWriteReadsAnOlderRenderersTextAgainOnlyWhereTheTwoCanBeOneDocument(t *testing.T) {
	const (
		plain   = "Before ![x](i.png) after.\n"
		linked  = "Before [![x](i.png)](https://u.com) after.\n"
		changed = "Behind ![x](i.png) after.\n"
		titled  = "Before ![x](i.png \"a\nb\") after.\n"
	)
	alice := model.Actor{Kind: "user", ID: "alice"}
	database := storetest.Open(t)
	for row, write := range []struct {
		name          string
		stored        string
		renderer      int
		sent          string
		version, read bool
	}{
		{"a changed document of the renderer before", plain, 12, plain + "\nA line more.\n", true, false},
		{"a change that keeps the length", plain, 12, changed, true, false},
		{"the same document", plain, 12, plain, false, false},
		{"a picture gets a link", plain, 12, linked, true, false},
		{"a title's line feed gets its reference", titled, 12, titled, false, true},
		{"a picture gets a link and the document a line", plain, 12, linked + "\nA line more.\n", true, false},
		{"a changed document of an older renderer", plain, 11, changed, true, true},
		{"a changed document of this renderer", plain, pmdoc.RendererVersion, changed, true, false},
	} {
		t.Run(write.name, func(t *testing.T) {
			service := newTestServiceOn(t, database)
			artifactID := createIssueDocument(t, database, row+1, "# First")
			service.settle = time.Hour
			rendering, _, err := pmdoc.RenderingOf(write.stored)
			if err != nil {
				t.Fatal(err)
			}
			seedSettledDocument(t, service, artifactID, rendering)
			if _, err := service.store.Pool.Exec(context.Background(), `
				update artifact_versions set renderer_version = $2, markdown = $3
				where artifact_id = $1 and number = (select max(number) from artifact_versions where artifact_id = $1)
			`, artifactID, write.renderer, write.stored); err != nil {
				t.Fatal(err)
			}
			precondition, err := replacementPrecondition(context.Background(), service, artifactID)
			if err != nil {
				t.Fatal(err)
			}
			renders := countRenders(t)
			var written VersionResult
			beforeVersion := 0
			if err := joinedWrite(service, func(ctx context.Context) error {
				if _, err := service.ReplaceText(ctx, artifactID, write.sent, alice, precondition); err != nil {
					return err
				}
				beforeVersion = len(renders())
				var err error
				written, err = service.SnapshotVersion(ctx, artifactID, alice)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if written.Wrote != write.version {
				t.Errorf("the write stored a version = %t, want %t", written.Wrote, write.version)
			}
			ownRenders := 0
			if write.sent == write.stored {
				ownRenders = 1
			}
			if again := rendersOf(renders()[beforeVersion:], rendering) > ownRenders; again != write.read {
				t.Errorf("the write read the stored text again = %t, want %t", again, write.read)
			}
		})
	}
}
