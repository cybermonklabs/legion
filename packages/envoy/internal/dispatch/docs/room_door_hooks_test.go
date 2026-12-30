//go:build testhooks

package docs

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestAReadBesideAStaleRoomAnswersTheStoredDocument(t *testing.T) {
	t.Parallel()
	room := openRoomAcrossDelete(t)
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

// If this test fails because it is brittle, delete it.
func TestAStaleRoomsRenderingAndVerdictAreNotRead(t *testing.T) {
	t.Parallel()
	for _, reader := range []string{"rendering", "schema verdict"} {
		t.Run(reader, func(t *testing.T) {
			room := openRoomAcrossDelete(t)
			if err := restoreDocument(context.Background(), room.database, "DOC-1", room.artifactID); err != nil {
				t.Fatal(err)
			}
			room.requireHeldAcrossTheRestore(t)
			rendering := room.service.renderingOf(room.service.srv.GetDoc(room.artifactID))
			if rendering == nil || rendering.verdictUnder(pmdoc.ServedSchema()) == verdictUnknown {
				t.Fatal("the stale room has no cached rendering verdict, so the read below proves nothing")
			}
			switch reader {
			case "rendering":
				live, rendered, err := room.service.residentRendering(context.Background(), room.artifactID)
				if err != nil || live != nil || rendered != nil {
					t.Fatalf("read the stale room's rendering = %p, %p, %v; want no resident document or rendering", live, rendered, err)
				}
			case "schema verdict":
				verdict, err := room.service.residentVerdict(context.Background(), room.artifactID, pmdoc.ServedSchema())
				if err != nil || verdict != verdictUnknown {
					t.Fatalf("read the stale room's schema verdict = %v, %v; want unknown", verdict, err)
				}
			}
		})
	}
}
