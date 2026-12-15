package github

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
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
