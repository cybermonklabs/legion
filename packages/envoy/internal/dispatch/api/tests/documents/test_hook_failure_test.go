//go:build testhooks

package documents_test

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/reearth/ygo/persistence"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const failingHookDocument = "failing-hook-document"

type failingHookLoad struct {
	docs.VersionedStore
	failure atomic.Pointer[string]
}

func (s *failingHookLoad) Load(ctx context.Context, room string) (persistence.LoadResult, error) {
	if room != failingHookDocument {
		return s.VersionedStore.Load(ctx, room)
	}
	return persistence.LoadResult{}, &pgconn.PgError{Code: pgerrcode.InternalError, Message: *s.failure.Load()}
}

// A test hook whose read of the document store fails answers one body whatever the store's error
// said, and its log line names that failure by its SQLSTATE and holds none of its text.
//
//nolint:paralleltest // it swaps the default logger (apitest.CaptureLog, logtest.SetDefault).
func TestATestHookFailureAnswersAFixedMessage(t *testing.T) {
	failing := &failingHookLoad{}
	handler, _ := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		failing.VersionedStore = docs.NewPgVersioned(database)
		service := docs.New(docs.Deps{Store: database, Persistence: failing, Events: events.NewBroker(), Settle: time.Hour, TestHooks: true})
		apitest.ShutDownAtEnd(t, service)
		return service
	}, func(input *api.DepsInput) { input.TestHooks.Enabled = true })
	logged := apitest.CaptureLog(t)
	var answers []string
	for _, planted := range []string{apitest.PlantedCanary(), "https://user:" + apitest.PlantedCanary() + "@store.example refused"} {
		failing.failure.Store(&planted)
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+failingHookDocument+"/_test/yjs-state", nil, "alice")
		if response.Code != http.StatusInternalServerError || apitest.RefusalCode(response.Body.Bytes()) != "TEST_HOOK_FAILED" {
			t.Fatalf("the hook answered %d %s, want 500 TEST_HOOK_FAILED", response.Code, response.Body)
		}
		if strings.Contains(response.Body.String()+logged.String(), planted) {
			t.Errorf("the store's text %q is in the answer %s or in the log:\n%s", planted, response.Body, logged)
		}
		answers = append(answers, response.Body.String())
	}
	if answers[0] != answers[1] {
		t.Errorf("two failures of the store were answered %q and %q, want one answer", answers[0], answers[1])
	}
	if lines := strings.Count(logged.String(), "pg_code=XX000"); lines != len(answers) {
		t.Errorf("%d log lines name the store's failure by its SQLSTATE, want %d:\n%s", lines, len(answers), logged)
	}
}
