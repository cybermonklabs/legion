package refs

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var readsWithoutAViewer = map[string]string{}

// recordCall runs one call of a read.
type recordCall func(function, call string, run func() error)

func graphReads(ctx context.Context, q store.Queryer, record recordCall) {
	who := model.Actor{Kind: "user", ID: "alice"}
	record("Edges", "Edges of CORE-1", func() error { return Edges(ctx, q, who, "CORE-1") })
}

func TestTheCensusRuns(t *testing.T) {
	graphReads(context.Background(), nil, func(function, call string, run func() error) {})
}
