//go:build testhooks

package access_test

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestALostReaderSeesNothingAndIsReported(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		ctx    func(context.Context) context.Context
		reason string
	}{
		"no reader":             {func(ctx context.Context) context.Context { return ctx }, "carries no reader"},
		"the server's own work": {store.WithSystemWork, "carries no reader"},
		"a reader nobody resolved": {func(ctx context.Context) context.Context {
			return core.WithRequestViewerForTest(ctx, model.BrowserActor("alice"))
		}, "nobody has resolved"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			reported := new(atomic.Pointer[string])
			ctx := row.ctx(context.WithValue(t.Context(), apitest.ExpectsLostReader{}, reported))
			if !core.ViewerHidesRowsForTest(ctx) || core.ProjectSeenForTest(ctx)("PUB") || core.ReferenceSeenForTest(ctx)("PUB") {
				t.Error("a context with no reader sees an issue")
			}
			if _, limited := core.RestrictedPersonViewerForTest(ctx); !limited {
				t.Error("a context with no reader names everybody")
			}
			if place := reported.Load(); place == nil || !strings.Contains(*place, "TestALostReaderSeesNothingAndIsReported") || !strings.Contains(*place, row.reason) {
				t.Errorf("the report is %v, want the function that asked and %q", place, row.reason)
			}
		})
	}
	server := core.AsServerForTest(t.Context())
	if _, limited := core.RestrictedPersonViewerForTest(server); limited || core.ViewerHidesRowsForTest(server) || !core.ProjectSeenForTest(server)("PRIV") {
		t.Error("the server's own reader does not see everything")
	}
}

func TestAReaderNobodyResolvedIsReadOnceNoConnectionIsHeld(t *testing.T) {
	t.Parallel()
	_, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	reported := new(atomic.Pointer[string])
	ctx := core.WithRequestViewerForTest(api.ServerRequestContextForTest(served, context.WithValue(t.Context(), apitest.ExpectsLostReader{}, reported)), model.BrowserActor("alice"))
	tx, err := api.ServerDepsForTest(served).System.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if !core.ViewerHidesRowsForTest(ctx) || reported.Load() == nil {
		t.Fatalf("a reader nobody resolved sees every row while a connection is held (reported %v)", reported.Load())
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	reported.Store(nil)
	if core.ViewerHidesRowsForTest(ctx) || reported.Load() != nil {
		t.Fatalf("the reader sees nothing once no connection is held (reported %v), want what alice sees: every public project", reported.Load())
	}
}

func TestALostReaderIsLoggedOnceForEachPlaceThatAsks(t *testing.T) {
	// Not parallel: it reads the process's default log, and starts the record of the places logged anew.
	logged := apitest.CaptureLog(t)
	core.LoggedLostReadersForTest.Clear()
	ctx := context.WithValue(t.Context(), apitest.ExpectsLostReader{}, new(atomic.Pointer[string]))
	for range 2 {
		core.ViewerHidesRowsForTest(ctx)
	}
	line := logged.String()
	if strings.Count(line, "an answer has no reader") != 1 || !strings.Contains(line, "level=ERROR") || !strings.Contains(line, "TestALostReaderIsLoggedOnceForEachPlaceThatAsks") {
		t.Errorf("two answers with no reader, asked at one place, log %q, want one error that names the place", line)
	}
}
