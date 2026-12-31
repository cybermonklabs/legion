//go:build testhooks

package events

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

//nolint:paralleltest // it sets the process-wide accesslog.SetOutput.
func TestEachRequestOfAnObservationHasItsWaitAsItsFirst(t *testing.T) {
	const held = 40 * time.Millisecond
	logged := &logtest.Buffer{}
	t.Cleanup(accesslog.SetOutput(logged))
	db, _ := holdingScriptedHorizonDB(nil, scriptedObservation{newest: 8, xid: 101, selfProves: true})
	entered, release := make(chan struct{}), make(chan struct{})
	db.acquiring = func(ctx context.Context) error {
		wait := accesslog.SharedWaitOf(ctx)
		wait.Begin(time.Now())
		close(entered)
		<-release
		wait.End(time.Now(), true)
		return nil
	}
	horizon := newHeldHorizon(db)
	parked := make(chan struct{}, 1)
	horizon.afterObservationParked = func() { parked <- struct{}{} }
	served := make(chan struct{}, 2)
	serve := func() {
		handle := func(_ http.ResponseWriter, r *http.Request) {
			if _, _, err := horizon.observe(r.Context(), 0, &ownRuns{}); err != nil {
				t.Errorf("observe the horizon: %v", err)
			}
		}
		accesslog.HandlerOn("/r", http.HandlerFunc(handle), nil, nil, nil).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r", nil))
		served <- struct{}{}
	}
	go serve()
	testwait.Receive(t, "the observation to wait for its connection", entered)
	go serve()
	testwait.Receive(t, "the other request to park on the observation", parked)
	testwait.Pause(held)
	close(release)
	testwait.Receive(t, "one request to be served", served)
	testwait.Receive(t, "the other request to be served", served)
	lines := accesslogtest.Lines(logged.String())
	if len(lines) != 2 {
		t.Fatalf("%d request lines, want 2:\n%s", len(lines), logged.String())
	}
	for _, line := range lines {
		if ms, err := strconv.ParseInt(accesslogtest.Field(line, "db_first_wait_ms"), 10, 64); err != nil || ms < held.Milliseconds() {
			t.Errorf("the line %q has not the wait of the observation that the requests shared (%v)", line, err)
		}
	}
}
