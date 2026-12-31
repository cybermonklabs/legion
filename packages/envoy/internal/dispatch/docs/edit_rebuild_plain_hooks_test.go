//go:build !race && testhooks

package docs

import (
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

//nolint:paralleltest // it holds a history of a million items.
func TestAnEditsRebuildRefusesWhereARoomMayBeOpen(t *testing.T) {
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	holdRoomsResident(t, service)
	appendEditHistory(t, service, artifactID)
	history := historyCountOf(t, service, artifactID)
	saved := savedVersionsOf(t, service, artifactID)
	refused := func(name, cause, next string) {
		t.Helper()
		_, err := applyEditPastDecodeCap(service, artifactID, nil)
		rebuildRefused(t, service, artifactID, name, err, cause, next, history)
	}

	gone := registerProcess(t, service.store, service.buildCommit+"-next")
	refused("a live process of another build", roomOtherBuild, editAfterDeploy)
	gone()

	service.afterForkRead = onFirst(artifactID, func() { service.rebuilding.Store(artifactID, struct{}{}) })
	refused("another rebuild of the document", roomRebuilding, readThenEdit)
	service.rebuilding.Delete(artifactID)

	var let func()
	var loaded <-chan error
	service.afterForkRead = onFirst(artifactID, func() { let, loaded = holdRoomLoad(t, service, artifactID) })
	refused("a room loading here after the cold read", roomOpenHere, closeThenEdit)
	service.afterForkRead = nil
	let()
	if err := testwait.Receive(t, "the room's load to return once its hook was let go", loaded); err != nil {
		t.Fatalf("load the document's room: %v", err)
	}
	if err := service.Evict(t.Context(), artifactID); err != nil {
		t.Fatalf("close the document's room: %v", err)
	}

	edit, err := applyEditPastDecodeCap(service, artifactID, nil)
	if err != nil || !edit.Changed || edit.Applied != 1 {
		t.Fatalf("edit with no room held: changed %t, applied %d, error %v; want one applied edit", edit.Changed, edit.Applied, err)
	}
	requireRebuiltEditHistory(t, service, artifactID, history, []crdt.ClientID{docstest.CapHistoryClient}, saved)
}
