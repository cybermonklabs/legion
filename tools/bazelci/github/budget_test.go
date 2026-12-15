package github

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// budgetServer answers every run read with the rate headers limit and remaining.
func budgetServer(t *testing.T, remaining string) (*Client, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("X-RateLimit-Limit", "15000")
		w.Header().Set("X-RateLimit-Remaining", remaining)
		w.Write([]byte(`{"id":1}`))
	}))
	t.Cleanup(server.Close)
	c := NewClient(server.URL, "o/r", "")
	c.KeepBudget(SharedFloor)
	return c, &calls
}

func TestARequestUnderTheFloorIsRefusedAtOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	spent, calls := budgetServer(t, "4999")
	if _, err := spent.Run(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := spent.Run(ctx, 1); !errors.Is(err, ErrBudget) || calls.Load() != 1 || spent.Calls() != 1 {
		t.Errorf("under the floor: error %v after %d requests and %d counted calls, want ErrBudget and no second request", err, calls.Load(), spent.Calls())
	}
	// The control: at the floor, the client goes on.
	held, calls := budgetServer(t, "5000")
	for range 3 {
		if _, err := held.Run(ctx, 1); err != nil {
			t.Fatal(err)
		}
	}
	if calls.Load() != 3 || held.Calls() != 3 {
		t.Errorf("at the floor: %d requests and %d counted calls, want 3", calls.Load(), held.Calls())
	}
}

func TestAReadIsTriedThreeTimesOnA5xxAndThenIsTransient(t *testing.T) {
	t.Parallel()
	serve := func(bad int) (*Client, *atomic.Int32) {
		var calls atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if calls.Add(1) <= int32(bad) {
				http.Error(w, "Server Error", http.StatusBadGateway)
				return
			}
			w.Write([]byte(`{"id":1}`))
		}))
		t.Cleanup(server.Close)
		c := NewClient(server.URL, "o/r", "")
		c.backoff = time.Millisecond
		return c, &calls
	}
	twice, calls := serve(2)
	if _, err := twice.Run(context.Background(), 1); err != nil || calls.Load() != 3 {
		t.Errorf("two 502 answers, then an answer: %v after %d requests, want the third request's answer", err, calls.Load())
	}
	always, calls := serve(3)
	if _, err := always.Run(context.Background(), 1); !errors.Is(err, ErrTransient) || calls.Load() != 3 {
		t.Errorf("three 502 answers: %v after %d requests, want ErrTransient after three", err, calls.Load())
	}
	// A network error is a fault of the moment too.
	missing := NewClient("http://127.0.0.1:1", "o/r", "")
	missing.backoff = time.Millisecond
	if _, err := missing.Run(context.Background(), 1); !errors.Is(err, ErrTransient) {
		t.Errorf("no server: %v, want ErrTransient", err)
	}
}

func TestEachCallIsCountedUnderItsEndpoint(t *testing.T) {
	t.Parallel()
	for path, want := range map[string]string{
		"/repos/o/r/actions/workflows/ci.yaml/runs":     "run list",
		"/repos/o/r/actions/runs/7":                     "run",
		"/repos/o/r/actions/runs/7/attempts/2/jobs":     "job list",
		"/repos/o/r/actions/runs/7/artifacts":           "artifact list",
		"/repos/o/r/actions/artifacts/9/zip":            "artifact download",
		"/repos/o/r/actions/artifacts/9":                "artifact",
		"/repos/o/r/actions/artifacts":                  "named artifact list",
		"/repos/o/r/actions/jobs/5/logs":                "job log",
		"/repos/o/r/commits":                            "commit list",
		"/repos/o/r/git/commits/abc":                    "commit",
		"/repos/o/r/compare/a...b":                      "compare",
		"/api/v3/repos/o/r/actions/runs/7/artifacts":    "artifact list",
		"/repos/o/r/actions/runs/7/attempts/2/jobs/x":   "other",
		"/repos/o/r/actions/workflows/ci.yaml/dispatch": "other",
	} {
		if got := endpoint(path); got != want {
			t.Errorf("endpoint(%q) = %q, want %q", path, got, want)
		}
	}
	ctx := context.Background()
	c, _ := budgetServer(t, "14000")
	for range 2 {
		if _, err := c.Run(ctx, 1); err != nil {
			t.Fatal(err)
		}
	}
	if got := c.CallsByEndpoint(); len(got) != 1 || got["run"] != 2 || c.Calls() != 2 {
		t.Errorf("calls by endpoint %v of %d, want 2 run reads", got, c.Calls())
	}
}
