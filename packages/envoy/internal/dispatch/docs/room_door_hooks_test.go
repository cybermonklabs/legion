//go:build testhooks

package docs

import (
	"context"
	"strings"
	"testing"
)

// A room that stays open across a document's delete and its restore holds what its browsers typed
// while the document was deleted, which the store never will: its instance is behind the
// document's count of deletes, and the restore cleared the mark that said so. Every reader that
// takes document state from a room asks the one door (residentRoomAt, residentRoom), which answers
// such an instance as absent, so a read of the document answers the stored text.
func TestAReadBesideAStaleRoomAnswersTheStoredDocument(t *testing.T) {
	t.Parallel()
	room := openRoomAcrossDelete(t, false)
	if err := restoreDocument(context.Background(), room.database, "DOC-1", room.artifactID); err != nil {
		t.Fatal(err)
	}
	room.requireHeldAcrossTheRestore(t)
	if got := residentRoomMarkdown(t, room.service, room.artifactID); !strings.Contains(got, refusedKeystrokeText) {
		t.Fatalf("the room holds %q, want what alice typed while the document was deleted: nothing here is tested", got)
	}

	text, err := room.service.Text(context.Background(), room.artifactID)
	if err != nil || strings.Contains(text, refusedKeystrokeText) {
		t.Fatalf("a read of the restored document beside the room that outlived the delete answered %q (%v), want the stored text %q",
			text, err, room.text)
	}
}

// A room's cached rendering and schema verdict belong to its instance, not to the document after
// a delete and restore. Neither reader may use the cache of an instance behind the row's count.
func TestAStaleRoomsRenderingAndVerdictAreNotRead(t *testing.T) {
	t.Parallel()
	for _, reader := range []string{"rendering", "schema verdict"} {
		t.Run(reader, func(t *testing.T) {
			room := openRoomAcrossDelete(t, false)
			if err := restoreDocument(context.Background(), room.database, "DOC-1", room.artifactID); err != nil {
				t.Fatal(err)
			}
			room.requireHeldAcrossTheRestore(t)
			rendering := room.service.renderingOf(room.service.srv.GetDoc(room.artifactID))
			if rendering == nil || schemaVerdict(rendering.verdict.Load()) == verdictUnknown {
				t.Fatal("the stale room has no cached rendering verdict, so the read below proves nothing")
			}
			switch reader {
			case "rendering":
				live, rendered, err := room.service.residentRendering(context.Background(), room.artifactID)
				if err != nil || live != nil || rendered != nil {
					t.Fatalf("read the stale room's rendering = %p, %p, %v; want no resident document or rendering", live, rendered, err)
				}
			case "schema verdict":
				verdict, err := room.service.residentVerdict(context.Background(), room.artifactID)
				if err != nil || verdict != verdictUnknown {
					t.Fatalf("read the stale room's schema verdict = %v, %v; want unknown", verdict, err)
				}
			}
		})
	}
}
