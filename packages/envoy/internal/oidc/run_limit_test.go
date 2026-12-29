package oidc

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/runlimit"
)

func TestDiscoveryOutlivesItsClientOnlyUntilTheOriginalRunLimit(t *testing.T) {
	t.Parallel()
	for _, remaining := range []time.Duration{2 * time.Second, time.Minute} {
		t.Run(remaining.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				runs, request, leave := discoveryRunLimitRequest(t, remaining)
				read, started, _ := heldRunLimitDiscovery(t, runs)
				opener := make(chan error, 1)
				go func() {
					_, err := read.discover(request)
					opener <- err
				}()
				work := <-started
				leave()
				if err := <-opener; !errors.Is(err, ErrIssuerUnavailable) || !errors.Is(err, context.Canceled) {
					t.Fatalf("the departing discovery caller = %v, want its cancellation and issuer unavailable", err)
				}
				joined := make(chan error, 1)
				go func() {
					_, err := read.discover(t.Context())
					joined <- err
				}()
				synctest.Wait()
				bound := min(remaining, 10*time.Second)
				runs.Advance(bound - time.Nanosecond)
				synctest.Wait()
				if err := work.Err(); err != nil {
					t.Fatalf("discovery ended before its bound after its client left: %v", err)
				}
				select {
				case err := <-joined:
					t.Fatalf("the joined discovery caller answered before the shared read ended: %v", err)
				default:
				}
				runs.Advance(time.Nanosecond)
				synctest.Wait()
				if err := work.Err(); !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("discovery at its bound = %v, want deadline exceeded", err)
				}
				if err := <-joined; !errors.Is(err, ErrIssuerUnavailable) || !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("the joined discovery caller = %v, want issuer unavailable and deadline exceeded", err)
				}
			})
		})
	}
}

func TestDiscoveryWaitersRunLimitDoesNotEndAnotherCallersRead(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		runs, request, _ := discoveryRunLimitRequest(t, 2*time.Second)
		read, started, release := heldRunLimitDiscovery(t, runs)
		opener := make(chan error, 1)
		go func() {
			value, err := read.discover(t.Context())
			if err == nil && value != "the discovery document" {
				t.Errorf("discovery = %q, want the discovery document", value)
			}
			opener <- err
		}()
		work := <-started
		joined := make(chan error, 1)
		go func() {
			_, err := read.discover(request)
			joined <- err
		}()
		synctest.Wait()
		runs.Advance(2 * time.Second)
		synctest.Wait()
		if err := <-joined; !errors.Is(err, ErrIssuerUnavailable) || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("the limited discovery waiter = %v, want its deadline and issuer unavailable", err)
		}
		if err := work.Err(); err != nil {
			t.Fatalf("the waiter's limit ended another caller's discovery: %v", err)
		}
		release()
		if err := <-opener; err != nil {
			t.Fatalf("discovery for the caller that owns the read after its waiter ended: %v", err)
		}
	})
}

func TestAKeySetReadOutlivesItsClientOnlyUntilTheOriginalRunLimit(t *testing.T) {
	t.Parallel()
	for _, remaining := range []time.Duration{2 * time.Second, time.Minute} {
		t.Run(remaining.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				runs, request, leave := discoveryRunLimitRequest(t, remaining)
				keys, started, _ := heldRunLimitKeys(t, runs)
				opener := make(chan error, 1)
				go func() {
					_, err := keys.Key(request, "missing-key", "RS256")
					opener <- err
				}()
				work := <-started
				leave()
				if err := <-opener; !errors.Is(err, ErrKeySet) || !errors.Is(err, context.Canceled) {
					t.Fatalf("the departing key caller = %v, want its cancellation and a key-set error", err)
				}
				joined := make(chan error, 1)
				go func() {
					_, err := keys.Key(t.Context(), "missing-key", "RS256")
					joined <- err
				}()
				synctest.Wait()
				bound := min(remaining, 10*time.Second)
				runs.Advance(bound - time.Nanosecond)
				synctest.Wait()
				if err := work.Err(); err != nil {
					t.Fatalf("the key-set read ended before its bound after its client left: %v", err)
				}
				select {
				case err := <-joined:
					t.Fatalf("the joined key caller answered before the shared read ended: %v", err)
				default:
				}
				runs.Advance(time.Nanosecond)
				synctest.Wait()
				if err := work.Err(); !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("the key-set read at its bound = %v, want deadline exceeded", err)
				}
				if err := <-joined; !errors.Is(err, ErrKeySet) || !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("the joined key caller = %v, want a key-set error and deadline exceeded", err)
				}
			})
		})
	}
}

func TestAKeySetWaitersRunLimitDoesNotEndAnotherCallersRead(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		runs, request, _ := discoveryRunLimitRequest(t, 2*time.Second)
		keys, started, release := heldRunLimitKeys(t, runs)
		opener := make(chan error, 1)
		go func() {
			_, err := keys.Key(t.Context(), "missing-key", "RS256")
			opener <- err
		}()
		work := <-started
		joined := make(chan error, 1)
		go func() {
			_, err := keys.Key(request, "missing-key", "RS256")
			joined <- err
		}()
		synctest.Wait()
		runs.Advance(2 * time.Second)
		synctest.Wait()
		if err := <-joined; !errors.Is(err, ErrKeySet) || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("the limited key waiter = %v, want its deadline and a key-set error", err)
		}
		if err := work.Err(); err != nil {
			t.Fatalf("the waiter's limit ended another caller's key-set read: %v", err)
		}
		release()
		if err := <-opener; !errors.Is(err, ErrNoKey) || errors.Is(err, ErrKeySet) {
			t.Fatalf("the empty key set after the waiter left = %v, want no matching key without a read failure", err)
		}
	})
}

func discoveryRunLimitRequest(t *testing.T, remaining time.Duration) (*clocktest.Fake, context.Context, context.CancelFunc) {
	t.Helper()
	start := time.Now()
	runs := clocktest.New(start)
	client, leave := context.WithCancel(t.Context())
	request, end := (runlimit.Limit{Clock: runs, Until: start.Add(10 * time.Minute)}).End(client)
	t.Cleanup(end)
	t.Cleanup(leave)
	runs.Advance(10*time.Minute - remaining)
	return runs, request, func() {
		leave()
		end()
	}
}

func heldRunLimitDiscovery(t *testing.T, runs *clocktest.Fake) (*discovery[string], <-chan context.Context, func()) {
	t.Helper()
	started := make(chan context.Context, 1)
	released := make(chan struct{})
	release := sync.OnceFunc(func() { close(released) })
	t.Cleanup(release)
	read := newDiscovery("https://issuer.example", func(ctx context.Context) (string, error) {
		started <- ctx
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-released:
			return "the discovery document", nil
		}
	}, lazyOptionsOf([]LazyOption{WithWaitArm(runs.WithTimeout)}))
	return read, started, release
}

func heldRunLimitKeys(t *testing.T, runs *clocktest.Fake) (*Keys, <-chan context.Context, func()) {
	t.Helper()
	started := make(chan context.Context, 1)
	released := make(chan struct{})
	release := sync.OnceFunc(func() { close(released) })
	t.Cleanup(release)
	keys := NewKeysAt("https://issuer.example/keys", WithWaitArm(runs.WithTimeout))
	keys.HTTPClient = &http.Client{Transport: bodyHoldRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodGet || r.URL.String() != "https://issuer.example/keys" {
			t.Errorf("unexpected key-set read: %s %s", r.Method, r.URL)
		}
		started <- r.Context()
		select {
		case <-r.Context().Done():
			return nil, r.Context().Err()
		case <-released:
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"keys":[]}`)), Request: r}, nil
		}
	})}
	return keys, started, release
}
