//go:build testhooks

package delivery_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
)

type slowLog struct {
	slog.Handler
	message string
	pass    func()
}

func (l slowLog) Handle(ctx context.Context, record slog.Record) error {
	if record.Message == l.message {
		l.pass()
	}
	return l.Handler.Handle(ctx, record)
}

//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault).
func TestTheDeliveryRankCutoverIsTimedToItsCommitAndNotToItsLogLine(t *testing.T) {
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "LATE", "name": "Late"}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create the project: status=%d body=%s", response.Code, response.Body.String())
	}
	committedAt := time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)
	fake := clocktest.New(committedAt)
	delivery := events.NewLiveDelivery(metrics.New(), fake)
	deps.Events.TimeDeliveries(delivery)
	logged := false
	logtest.SetDefault(t, slowLog{
		Handler: slog.NewTextHandler(io.Discard, nil),
		message: "dispatch: made the delivery rank cutover: one board order across projects",
		pass: func() {
			logged = true
			fake.Advance(7 * time.Second)
		},
	})

	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	committed, err := issues.DeliveryRankCutover(deps, "6648664866486648664866486648664866486648")(t.Context(), tx)
	if err != nil {
		t.Fatalf("make the delivery rank cutover: %v", err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatalf("commit the delivery rank cutover: %v", err)
	}
	if committed == nil {
		t.Fatal("the delivery rank cutover was made already, want this one to make it")
	}
	committed()

	times := storetest.CommitTimes{}
	delivery.SendLast(t.Context(), times)
	if !logged || len(times) == 0 {
		t.Fatalf("the cutover logged its line: %t, and %d of its events have a commit time, want the line and at least one event", logged, len(times))
	}
	for id, at := range times {
		if !at.Equal(committedAt) {
			t.Errorf("event %d is timed to %s, want its commit's %s: the log line took 7 s", id, at, committedAt)
		}
	}
}
