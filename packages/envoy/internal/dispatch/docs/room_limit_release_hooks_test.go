//go:build testhooks

package docs

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestUnstoredTextAloneKeepsADocumentOpen(t *testing.T) {
	t.Parallel()
	deps := testServiceDeps(storetest.Open(t))
	deps.Settle, deps.TestHooks = time.Hour, true
	service := New(deps)
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		if err := service.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	server := newTestServer(t, service)
	service.srv.RoomIdleTimeout = time.Hour
	ids := denseDocuments(t, service, 2, 1)
	stored := storedBytes(t, service, ids[0])
	if err := service.HoldRoomPersistence(ids[0], time.Hour); err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { service.hooks.releasePersistenceHold(ids[0]) })
	commitWithNoPage(t, service, ids[0], "Held.")
	live := service.srv.GetDoc(ids[0])
	testwait.Until(t, "the save of the commit to be due", func() (bool, bool) {
		state := service.lockState(ids[0])
		defer service.unlockState(ids[0], state)
		due := service.stopSettleTimer(state.settle)
		return due, due
	})
	requireUnstoredTextAlone := func(when string) {
		t.Helper()
		state := service.lockState(ids[0])
		saves := state.settling > 0 || service.isSettleTimerArmed(state.settle)
		service.unlockState(ids[0], state)
		if now := storedBytes(t, service, ids[0]); saves || !service.hasDurableAppend(ids[0]) || now != stored {
			t.Fatalf("%s: a save of the document is due or runs: %t, its text waits to be stored: %t, and its rows went from %d to %d bytes; want unstored text and no save",
				when, saves, service.hasDurableAppend(ids[0]), stored, now)
		}
	}

	requireUnstoredTextAlone("before the page comes")
	refuseBusyPage(t, service, server.URL, ids[1], "a page while the only other document holds unstored text")
	if service.srv.GetDoc(ids[0]) != live {
		t.Error("the document that holds unstored text closed for another page")
	}
	requireUnstoredTextAlone("after the page was refused")
	service.hooks.releasePersistenceHold(ids[0])
	waitForLandedAppends(t, service, ids[0])
	if text := storedMarkdownOf(t, service, ids[0]); !strings.Contains(text, "Held.") {
		t.Error("the document lost its text")
	}
}
