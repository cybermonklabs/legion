package githubapi

import (
	"context"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// A fresh answer a reader gets is what the entry held while the cache's lock was held, so a
// refresh of the same entry that writes it at the same moment races nothing. The clock goes back
// after the refresh starts, so a reader finds the entry fresh while the refresh is in flight, and
// the refresh is let go as that reader starts. Run under -race, a reader that copied the entry
// after the unlock races the refresh's write whenever the reader takes the lock first, which
// fifty rounds make all but certain.
func TestAFreshReadIsTheEntryAsTheLockHeldIt(t *testing.T) {
	for round := range 50 {
		start := time.Now()
		var at atomic.Int64
		at.Store(start.UnixNano())
		cache := newResponseCache()
		cache.clock = func() time.Time { return time.Unix(0, at.Load()) }
		key := responseKey{path: "repos/acme/web/pulls/7"}
		if got, err := cache.read(t.Context(), key, nil, func(context.Context, string) (proxyResponse, error) {
			return proxyResponse{body: []byte("one"), status: http.StatusOK}, nil
		}); err != nil || string(got.body) != "one" {
			t.Fatalf("round %d, first read: %q, %v; want one", round, got.body, err)
		}

		at.Store(start.Add(2 * proxyFreshWindow).UnixNano())
		started, release, refreshed := make(chan struct{}), make(chan struct{}), make(chan error, 1)
		go func() {
			_, err := cache.read(context.Background(), key, nil, func(context.Context, string) (proxyResponse, error) {
				close(started)
				<-release
				return proxyResponse{body: []byte("two"), status: http.StatusOK}, nil
			})
			refreshed <- err
		}()
		testwait.Receive(t, fmt.Sprintf("the refresh of round %d to start", round), started)

		at.Store(start.Add(proxyFreshWindow / 2).UnixNano())
		close(release)
		got, err := cache.read(t.Context(), key, nil, func(context.Context, string) (proxyResponse, error) {
			return proxyResponse{}, nil
		})
		if err != nil || string(got.body) != "one" && string(got.body) != "two" {
			t.Fatalf("round %d, fresh read during the refresh: %q, %v; want one or two", round, got.body, err)
		}
		if err := testwait.Receive(t, fmt.Sprintf("the refresh of round %d to end", round), refreshed); err != nil {
			t.Fatalf("round %d, refreshing read: %v", round, err)
		}
	}
}
