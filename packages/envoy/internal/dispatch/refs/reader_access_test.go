package refs

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func recordedReader(t testing.TB, q store.Queryer, who model.Actor) model.Actor {
	t.Helper()
	viewer, err := access.RecordedViewer(context.Background(), q, who)
	if err != nil {
		t.Fatalf("resolve what %s %q sees: %v", who.Kind, who.ID, err)
	}
	who.Viewer = &viewer
	return who
}
