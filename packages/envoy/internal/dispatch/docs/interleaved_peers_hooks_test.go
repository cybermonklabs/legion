//go:build testhooks

package docs

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestARoomWhosePeersUpdatesReachItsPersistenceOutOfOrderSettlesBoth(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	var attempts atomic.Int64
	service.afterSettleWarm = func(string) { attempts.Add(1) }
	var first atomic.Uint64
	var holding atomic.Bool
	held, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	releaseHeld := func() { releaseOnce.Do(func() { close(release) }) }
	testcleanup.Add(t, releaseHeld)
	load := service.srv.OnLoadDocument
	service.srv.OnLoadDocument = func(ctx context.Context, room string, doc *crdt.Doc) error {
		if err := load(ctx, room, doc); err != nil {
			return err
		}
		doc.OnUpdate(func([]byte, any) {
			client := crdt.ClientID(first.Load())
			if client != 0 && doc.StateVector().Clock(client) > 0 && holding.CompareAndSwap(true, false) {
				close(held)
				<-release
			}
		})
		return nil
	}
	seedServiceText(t, service, artifactID, "before")
	server := httptest.NewServer(http.HandlerFunc(service.ServeHTTP))
	testcleanup.Add(t, server.Close)
	alpha := connectWriter(t, server.URL, artifactID, "alice")
	beta := connectWriter(t, server.URL, artifactID, "alice")
	first.Store(uint64(alpha.Doc.ClientID()))
	seeded := service.srv.GetDoc(artifactID).StateVector()
	holdsRoom := func(peer *docstest.Peer) bool {
		has := peer.Doc.StateVector()
		for client, clock := range seeded {
			if has.Clock(client) < clock {
				return false
			}
		}
		return true
	}
	waitFor(t, 10*time.Second, "both peers to hold the room's document", func() bool {
		return holdsRoom(alpha) && holdsRoom(beta)
	})

	ctx := context.Background()
	before := latestVersionNumber(t, service, artifactID)
	storedClock := func(client crdt.ClientID) uint64 {
		stored, err := service.persistence.Load(ctx, artifactID)
		if err != nil {
			t.Fatalf("load the stored document: %v", err)
		}
		document := newDocumentCopy()
		if err := crdt.ApplyUpdateV1(document, stored.Update, nil); err != nil {
			t.Fatalf("decode the stored document: %v", err)
		}
		return document.StateVector().Clock(client)
	}

	holding.Store(true)
	if _, err := alpha.Send(typeParagraph(alpha.Doc, "alpha")); err != nil {
		t.Fatalf("send the first peer's keystroke: %v", err)
	}
	testwait.Receive(t, "the room to apply the first peer's update", held)
	if _, err := beta.Send(typeParagraph(beta.Doc, "beta")); err != nil {
		t.Fatalf("send the second peer's keystroke: %v", err)
	}
	waitFor(t, 10*time.Second, "the second peer's update to be stored", func() bool {
		return storedClock(beta.Doc.ClientID()) > 0
	})
	if storedClock(alpha.Doc.ClientID()) == 0 {
		t.Fatal("the second peer's update was stored ahead of the first's, which the room committed before it")
	}

	state := service.room(artifactID)
	state.mu.Lock()
	generation := state.roomGeneration
	state.mu.Unlock()
	service.settleRoom(artifactID, generation)
	if attempts.Load() == 0 {
		t.Fatal("no settlement ran while the first peer's update was held")
	}
	if got := latestVersionNumber(t, service, artifactID); got != before+1 {
		t.Fatalf("latest version = %d, want %d: the settlement's, while the first peer's hand-over is held", got, before+1)
	}
	var markdown string
	if err := service.store.Pool.QueryRow(ctx, `
		select markdown from artifact_versions where artifact_id = $1 and number = $2
	`, artifactID, before+1).Scan(&markdown); err != nil {
		t.Fatalf("read the settled version: %v", err)
	}
	if !strings.Contains(markdown, "alpha") || !strings.Contains(markdown, "beta") {
		t.Fatalf("settled version = %q, want both peers' paragraphs", markdown)
	}

	stored := storedUpdateCount(t, service.store, artifactID)
	releaseHeld()
	waitFor(t, 10*time.Second, "the room to count no update its persistence has not taken", func() bool {
		return !service.hasPendingUpdates(artifactID) && !service.hasDurableAppend(artifactID)
	})
	if after := storedUpdateCount(t, service.store, artifactID); after != stored {
		t.Fatalf("the first peer's held hand-over left %d stored updates, want %d: it was stored already", after, stored)
	}
	assertStoredOrder(t, service, artifactID)
}
