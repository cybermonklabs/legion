package github

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

// spentServer answers every run read with its first answer saying 10 of 15,000 calls are left,
// until the reset it names, and every later answer saying 14,000.
func spentServer(t *testing.T, reset time.Time) (*Client, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		remaining := "14000"
		if calls.Add(1) == 1 {
			remaining = "10"
		}
		w.Header().Set("X-RateLimit-Limit", "15000")
		w.Header().Set("X-RateLimit-Remaining", remaining)
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
		w.Write([]byte(`{"id":1}`))
	}))
	t.Cleanup(server.Close)
	c := NewClient(server.URL, "o/r", "")
	c.KeepBudget(SharedFloor)
	return c, &calls
}

func TestARequestUnderTheFloorFailsOrWaitsForTheReset(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	refused, calls := spentServer(t, time.Now().Add(time.Second))
	if _, err := refused.Run(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := refused.Run(ctx, 1); !errors.Is(err, ErrBudget) || calls.Load() != 1 {
		t.Errorf("under the floor with no wait: error %v after %d calls, want ErrBudget and no second call", err, calls.Load())
	}

	waits, calls := spentServer(t, time.Now().Add(time.Second))
	waits.WaitForBudget(time.Now().Add(time.Minute))
	if _, err := waits.Run(ctx, 1); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if _, err := waits.Run(ctx, 1); err != nil || calls.Load() != 2 || time.Since(start) < 500*time.Millisecond {
		t.Errorf("a wait that outlasts the reset: error %v, %d calls, %v waited; want the second call after the reset", err, calls.Load(), time.Since(start))
	}

	late, calls := spentServer(t, time.Now().Add(time.Hour))
	late.WaitForBudget(time.Now().Add(time.Minute))
	if _, err := late.Run(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := late.Run(ctx, 1); !errors.Is(err, ErrBudget) || calls.Load() != 1 {
		t.Errorf("a reset after the wait ends: error %v after %d calls, want ErrBudget at once", err, calls.Load())
	}
}
