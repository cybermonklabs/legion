//go:build testhooks

package docs

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// TestAResidentCarryRendersTheApprovedVersionOnceAcrossEdits makes two agent edits under an
// approved version another renderer stored. They both make the whole-tree refusal to carry an
// approval across a prose change. The room keeps the approved version's rendering after the
// first edit, and the second neither renders it again nor replaces that entry.
func TestAResidentCarryRendersTheApprovedVersionOnceAcrossEdits(t *testing.T) {
	// Not parallel: countRenders records the document renders of the whole process.
	const spec = "Context, original.\n\n:::decision{#d1}\nShip on Friday.\n:::\n"
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	holdRoomsResident(t, service)
	seedServiceText(t, service, artifactID, spec)
	settleCurrentGeneration(t, service, artifactID)
	approvedNumber := latestVersionNumber(t, service, artifactID)
	approvedText := latestVersionMarkdown(t, service, artifactID)
	if _, err := service.store.Pool.Exec(t.Context(), `update artifact_versions set renderer_version = $3 where artifact_id = $1 and number = $2`, artifactID, approvedNumber, pmdoc.RendererVersion-1); err != nil {
		t.Fatal(err)
	}
	approveStoredVersion(t, service.store, artifactID, approvedNumber, "alice")
	peer := newRoomPeer(t, service, artifactID, 711, model.Actor{Kind: "user", ID: "reader"}, nil)
	peer.sync()
	edit := func(find, with string) {
		t.Helper()
		if err := joinedWrite(service, func(ctx context.Context) error {
			actor := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
			if _, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "replace", Find: find, With: with}}, actor, nil); err != nil {
				return err
			}
			_, err := service.SnapshotVersion(ctx, artifactID, actor)
			return err
		}); err != nil {
			t.Fatalf("replace %q with %q: %v", find, with, err)
		}
	}
	edit("Context, original.", "Context, first edit.")
	room := service.renderingOf(peer.room())
	entry := room.approvedCarry.get(approvedNumber, pmdoc.ServedSchema())
	if entry == nil || entry.text != approvedText {
		t.Fatalf("the first edit kept approved rendering %+v, want version %d's %q", entry, approvedNumber, approvedText)
	}
	renders := countRenders(t)
	edit("Context, first edit.", "Context, second edit.")
	if got := room.approvedCarry.get(approvedNumber, pmdoc.ServedSchema()); got != entry {
		t.Fatal("the second edit replaced the approved rendering the first edit kept")
	}
	if count := rendersOf(renders(), approvedText); count != 0 {
		t.Fatalf("the second edit rendered the approved version %d times, want none:\n%s", count, renderedList(renders()))
	}
	if reviews, approvals := carriedReviews(t, service.store, artifactID); reviews != 1 || approvals != 0 {
		t.Fatalf("the prose edits left %d reviews and %d carried approvals, want the original review alone", reviews, approvals)
	}
	if got := latestVersionNumber(t, service, artifactID); got != approvedNumber+2 {
		t.Fatalf("two content edits wrote latest version %d, want %d", got, approvedNumber+2)
	}
	if got := latestVersionMarkdown(t, service, artifactID); !strings.Contains(got, "Context, second edit.") || !strings.Contains(got, "Ship on Friday.") {
		t.Fatalf("the stored version is %q, want the second edit and the unchanged decision", got)
	}
}
