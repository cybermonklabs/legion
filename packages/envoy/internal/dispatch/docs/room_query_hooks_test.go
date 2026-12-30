//go:build testhooks

package docs

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestABackgroundShareReturnsMergedUpdatesWhenItsTurnIsCanceled(t *testing.T) {
	t.Parallel()
	pair := newSeededProcessPair(t, lostEditDocument)
	service, room := pair.taskB, pair.artifactID
	if err := service.warmLiveDocument(t.Context(), room); err != nil {
		t.Fatalf("load the room that will answer the share: %v", err)
	}
	const first = "Bob's first unappended paragraph."
	const second = "Bob's second unappended paragraph."
	pair.heldEditOnB(t, 1, model.Actor{Kind: "user", ID: "bob"}, appendBlocks(t, first+"\n"))
	finishEdit := holdPeerEdit(t, service, room, &service.beforeObserveUpdate, appendBlocks(t, second+"\n"))
	defer finishEdit()

	turn, cancel := context.WithCancel(t.Context())
	defer cancel()
	cancelOnDelivery := func(name string, _ *roomCursor, seq uint64, _ crdt.LoggedUpdate, _ *commitNote) {
		if name == room && seq != 0 {
			cancel()
		}
	}
	service.commitHooks.afterClassDelivered.Store(&cancelOnDelivery)
	updates, err := service.backgroundRoomShare(turn, room)
	service.commitHooks.afterClassDelivered.Store(nil)
	if !errors.Is(turn.Err(), context.Canceled) {
		t.Fatal("the share did not drain the held edit and cancel its turn")
	}
	stored := storedMarkdown(t, pair.database, room)
	shared := storedDocumentWith(t, pair.database, room, updates)
	for _, paragraph := range []string{first, second} {
		if strings.Contains(stored, paragraph) || !strings.Contains(shared, paragraph) {
			t.Fatalf("want %q absent from stored text and present after applying the share; stored %q, with share %q", paragraph, stored, shared)
		}
	}
	if err != nil {
		t.Fatalf("share returned both unappended paragraphs but reported %v; want no error", err)
	}
}
