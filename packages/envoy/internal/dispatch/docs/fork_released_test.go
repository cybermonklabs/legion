package docs

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// Once an operation abandons a change after earlier updates were appended, a concurrent room
// commit releases the write's next operation (operationDocument). The route maps the release
// to 503 DOC_SERVICE_UNAVAILABLE, not an unclassified 500.
// This test exercises an appended edit, a growth-refused mark, a browser commit and another edit,
// checking the caller-visible ErrServiceUnavailable through documentErrorCode.
func TestAnEditWhoseForkWentAndWhoseRoomHasCommittedIsRefusedAsUnavailable(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n\nThird.\n")
	// Load a warm room so a commit after the read point can release this abandoned write.
	// A cold write's private stored document has no concurrent room commits.
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the document's room: %v", err)
	}
	agent := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	// A mark whose author carries more text than a document's anchor marks may hold: the growth
	// weigh refuses it once the write has moved its state, so the operation abandons that change
	// (liveOperation.abandon) and leaves the transaction the update it appended before it.
	heavy := model.Actor{Kind: "session", ID: "s" + strings.Repeat("a", maxAnchorBytes)}

	refusal := joinedWrite(service, func(ctx context.Context) error {
		first := []model.EditOp{{Op: "replace", Find: "First.", With: "First, agent."}}
		if _, err := service.ApplyOps(ctx, artifactID, first, agent, nil); err != nil {
			t.Fatalf("the agent's first edit: %v", err)
		}
		_, err := service.MarkQuote(ctx, artifactID, MarkSpec{Kind: MarkComment, ID: "c-heavy", By: heavy}, "Second", nil)
		if !errors.Is(err, ErrDocumentTooLarge) {
			t.Fatalf("the heavy mark answered %v, want the growth refusal that abandons the fork", err)
		}
		write := joinedLiveWrite(ctx, artifactID)
		if write == nil {
			t.Fatal("the transaction holds no write")
		}
		if write.cold {
			t.Fatal("the transaction forked the store, not the room its browser edits")
		}
		// The abandon rule: the read point held nothing
		// parked, so the replay of the write's recorded update rebuilds exactly the state its
		// rendering describes and that rendering stands, with the update the write appended.
		if write.tree == nil || len(write.updates) == 0 {
			t.Fatalf("after the refusal the write holds a rendering = %t and %d appended updates, want the rendering it recorded and the first edit's update", write.tree != nil, len(write.updates))
		}
		// The room commits a browser's edit, which moves it past the point the transaction read
		// it at, so the fork the next operation needs cannot be built on that read again.
		editAsPeer(t, service, artifactID, replaceRun("Third.", "Third, bob."))
		second := []model.EditOp{{Op: "replace", Find: "Second.", With: "Second, agent."}}
		outcome, err := service.ApplyOps(ctx, artifactID, second, agent, nil)
		if err == nil {
			t.Fatalf("the second edit was taken although the transaction's fork was gone: %+v", outcome)
		}
		return err
	})
	if !errors.Is(refusal, ErrServiceUnavailable) {
		t.Fatalf("the refused edit answered %v, want the service-unavailable refusal a route serves as 503", refusal)
	}
}
