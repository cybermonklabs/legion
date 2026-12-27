package docs

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestSchemaShutdownReleasesUnclaimedSourceOwners(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	service := New(Deps{Store: database, Events: events.NewBroker(), Settle: time.Hour})
	stopped := false
	defer func() {
		if !stopped {
			_ = service.Shutdown(context.Background())
		}
	}()
	tree, err := pmdoc.Parse(":::plan_task{#kept}\nWork.\n:::\n\nTail.\n")
	if err != nil {
		t.Fatal(err)
	}
	rendering, err := layoutRenderingOf(tree)
	if err != nil {
		t.Fatal(err)
	}
	preload := &preloadedDocument{rendered: admissionRendering{tree: tree, rendering: rendering}}
	service.preloads.Store("unclaimed-preload", preload)
	load := service.beginRoomLoad("unclaimed-load")
	load.read(guardedLoadResult{}, admissionRendering{tree: tree, rendering: rendering})
	if err := service.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	stopped = true
	if _, held := service.preloads.Load("unclaimed-preload"); held {
		t.Fatal("shutdown retained an unclaimed preload")
	}
	if _, held := service.roomLoads.Load("unclaimed-load"); held {
		t.Fatal("shutdown retained an unclaimed room load")
	}
	preload.mu.Lock()
	preloadRetained := preload.rendered.tree != nil || preload.rendered.rendering != nil || preload.doc != nil
	preload.mu.Unlock()
	load.mu.Lock()
	loadRetained := load.rendered.tree != nil || load.rendered.rendering != nil || load.state != nil || load.guarded != nil || load.appended != nil
	load.mu.Unlock()
	if preloadRetained || loadRetained {
		t.Fatalf("shutdown retained exact source: preload=%t load=%t", preloadRetained, loadRetained)
	}
	if service.schemaRegistration.Load() != nil {
		t.Fatal("shutdown kept its schema participant registered")
	}
}
