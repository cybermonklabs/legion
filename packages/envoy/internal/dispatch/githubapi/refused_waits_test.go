//go:build testhooks

package githubapi

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/connwait"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/testwait"
)

func waitForConnection(ctx context.Context) error {
	wait := connwait.Begin(ctx, accesslog.TimingOf(ctx), connwait.DefaultBounds, connwait.NewPlaces(1), nil)
	err := wait.Err()
	wait.End(err == nil)
	if err != nil {
		return fmt.Errorf("read the store: %w", err)
	}
	return nil
}

type waitingStore struct{ *fakeFacts }

func (s waitingStore) PullRequest(ctx context.Context, repository string, number int) (PullRequest, bool, error) {
	if err := waitForConnection(ctx); err != nil {
		return PullRequest{}, false, err
	}
	return s.fakeFacts.PullRequest(ctx, repository, number)
}

func (s waitingStore) Head(ctx context.Context, repository, sha string) (Head, bool, error) {
	if err := waitForConnection(ctx); err != nil {
		return Head{}, false, err
	}
	return s.fakeFacts.Head(ctx, repository, sha)
}

func (waitingStore) Number(ctx context.Context, _ string, _ int) (Sight, error) {
	return Seen, waitForConnection(ctx)
}

func (waitingStore) Commit(ctx context.Context, _, _ string) (Sight, error) {
	return Seen, waitForConnection(ctx)
}

func (waitingStore) Titled(ctx context.Context, _, _ string) (Sight, error) {
	return Seen, waitForConnection(ctx)
}

func readRefusingWait(t *testing.T, client *githubapp.Client, cache *responseCache, facts Facts, reader Reader, path string, nth int) (*httptest.ResponseRecorder, bool) {
	t.Helper()
	ctx, refused := connwait.RefuseWait(t.Context(), nth)
	response := httptest.NewRecorder()
	accesslog.HandlerFunc(Prefix, func(w http.ResponseWriter, r *http.Request) {
		proxyREST(w, r, client, facts, reader, cache)
	}, nil).ServeHTTP(response, httptest.NewRequestWithContext(ctx, http.MethodGet, Prefix+path, nil))
	return response, refused.Reached()
}

func wantTryAgain(t *testing.T, got *httptest.ResponseRecorder, code apicode.Code) {
	t.Helper()
	if got.Code != code.V1Status() || errorCode(t, got) != code.V1Name() {
		t.Errorf("status %d body %s, want %d %s", got.Code, got.Body.String(), code.V1Status(), code.V1Name())
	}
	if after := got.Header().Get("Retry-After"); !slices.Contains([]string{"1", "2", "3"}, after) {
		t.Errorf("Retry-After %q, want 1 to 3 s", after)
	}
}

//nolint:paralleltest // it swaps the default logger and access output (logtest.SetDefault, accesslog.SetOutput).
func TestARefusedWaitEndsAProxyReadWithoutGitHub(t *testing.T) {
	store := waitingStore{&fakeFacts{
		pulls: map[int]PullRequest{711: {Head: PullRequestHead{SHA: headSHA}, State: "open", Title: "Stored"}},
		heads: map[string]Head{headSHA: {CheckRuns: []CheckRun{storedRun(3, "build", "success", 6)}, WorkflowRuns: []WorkflowRun{}}},
	}}
	for _, row := range []struct {
		name, path         string
		waits, gitHubAfter int
	}{
		{name: "a stored pull request", path: "repos/acme/web/pulls/711", waits: 2},
		{name: "stored check runs", path: "repos/acme/web/commits/" + headSHA + "/check-runs", waits: 2},
		{name: "stored workflow runs", path: "repos/acme/web/actions/runs?head_sha=" + headSHA, waits: 2},
		{name: "an issue that GitHub answers", path: "repos/acme/web/issues/712", waits: 2, gitHubAfter: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			client, fake := newProxyRig(t)
			fake.read = answering(`{"number":712,"state":"open","title":"Ship it","repository_url":"https://api.github.com/repos/acme/web"}`)
			if _, err := client.RepositoryToken(t.Context(), "acme", "web"); err != nil {
				t.Fatal(err)
			}
			lookups, mints := fake.lookedUp(), fake.minted()
			logged := captureProxyLog(t)
			for nth := 1; ; nth++ {
				reads := len(fake.seen())
				got, reached := readRefusingWait(t, client, newResponseCache(), store, store, row.path, nth)
				wantReads := 0
				if row.gitHubAfter > 0 && nth > row.gitHubAfter {
					wantReads = 1
				}
				if asked := len(fake.seen()) - reads; asked != wantReads || fake.lookedUp() != lookups || fake.minted() != mints {
					t.Errorf("wait %d refused: %d reads of GitHub, want %d and no token lookup", nth, asked, wantReads)
				}
				if !reached {
					if got.Code != http.StatusOK || nth <= row.waits {
						t.Fatalf("%d waits, then status %d body %s; want %d waits and 200", nth-1, got.Code, got.Body.String(), row.waits)
					}
					break
				}
				want := apicode.DatabaseBusy
				if nth == 1 {
					want = apicode.Overloaded
				}
				wantTryAgain(t, got, want)
			}
			if faults := logged.Lines("level=ERROR"); faults != "" {
				t.Errorf("a refused wait wrote ERROR lines:\n%s", faults)
			}
		})
	}
}

type busyLimits struct{ *stallingLimits }

func (l busyLimits) Wait(ctx context.Context, _ string) (time.Duration, time.Time, error) {
	if !l.stall.Load() {
		return 0, time.Time{}, nil
	}
	lookup := connwait.SharedOf(ctx)
	lookup.Begin(connwait.DefaultBounds)
	_, _, err := l.stallingLimits.Wait(ctx, "")
	lookup.End(err == nil)
	return 0, time.Time{}, err
}

func TestAProxyReadRefusedTheConnectionOfItsLimitIsNoGitHubFailure(t *testing.T) {
	t.Parallel()
	for name, tokenHeld := range map[string]bool{"at the lookup of its token": false, "at the read itself": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			limits := busyLimits{&stallingLimits{released: make(chan struct{})}}
			client, fake := newProxyRig(t, githubapp.WithLimits(limits))
			if tokenHeld {
				if _, err := client.RepositoryToken(t.Context(), "acme", "web"); err != nil {
					t.Fatal(err)
				}
			}
			lookups := fake.lookedUp()
			limits.stall.Store(true)
			t.Cleanup(func() { close(limits.released) })
			cache := newResponseCache()
			got, reached := readRefusingWait(t, client, cache, nil, nil, "repos/acme/web/pulls/713", 1)
			if !reached {
				t.Fatalf("the read waited for no connection: status %d body %s", got.Code, got.Body.String())
			}
			wantTryAgain(t, got, apicode.Overloaded)
			testwait.Eventually(t, "the read that no request waits for to end", func() bool {
				cache.mu.Lock()
				defer cache.mu.Unlock()
				return len(cache.pending) == 0
			})
			if fake.lookedUp() != lookups || len(fake.seen()) != 0 {
				t.Errorf("GitHub was asked for the installation %d times more and for %q, want neither", fake.lookedUp()-lookups, fake.seen())
			}
		})
	}
}

func TestEachCallerOfOneProxyReadHasItsOwnWait(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		cache, key := newResponseCache(), responseKey{path: "/shared"}
		bounds, free := connwait.Bounds{First: time.Second, Later: time.Second}, make(chan struct{})
		fetch := func(ctx context.Context, _ string) (proxyResponse, error) {
			shared := connwait.SharedOf(ctx)
			if shared == nil {
				wait := connwait.Begin(ctx, accesslog.TimingOf(ctx), bounds, connwait.NewPlaces(1), nil)
				defer wait.End(false)
				<-wait.Done()
				return proxyResponse{}, wait.Err()
			}
			shared.Begin(bounds)
			<-free
			shared.End(true)
			return proxyResponse{status: http.StatusOK}, nil
		}
		read := func() <-chan error {
			ended := make(chan error, 1)
			go accesslog.HandlerFunc(Prefix, func(_ http.ResponseWriter, r *http.Request) {
				_, err := cache.read(r.Context(), key, nil, fetch)
				ended <- err
			}, nil).ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodGet, Prefix+"shared", nil))
			synctest.Wait()
			return ended
		}
		first := read()
		time.Sleep(bounds.First / 2)
		second := read()
		if _, refused := connwait.Refused(<-first); !refused {
			t.Error("the caller that waited past its bound was not refused")
		}
		close(free)
		if err := <-second; err != nil {
			t.Errorf("the caller whose own wait had not passed its bound got %v, want the answer", err)
		}
	})
}
