package githubapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/limitstate"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// stalledLimits is the shared rate-limit ledger (Limits) on a database connection that stopped
// answering: the first read of the limit on scope never answers and ends only when its own
// context does, as a query on a dead connection ends (store's healthProbeTimeout says why nothing
// else ends it). Every other read finds no limit. torn, closed as the row ends, frees a read still
// stalled then, so a row that fails leaves no goroutine blocked in its bubble.
type stalledLimits struct {
	scope   string
	torn    chan struct{}
	stalled atomic.Bool
}

func (l *stalledLimits) InForce(ctx context.Context, scopes ...string) (limitstate.Limit, bool, error) {
	match := false
	for _, scope := range scopes {
		match = match || scope == l.scope
	}
	if !match || !l.stalled.CompareAndSwap(false, true) {
		return limitstate.Limit{}, false, nil
	}
	select {
	case <-ctx.Done():
		return limitstate.Limit{}, false, ctx.Err()
	case <-l.torn:
		return limitstate.Limit{}, false, errors.New("the row ended with the limit read still stalled")
	}
}

func (l *stalledLimits) SharedInForce(ctx context.Context, scopes ...string) (limitstate.Limit, bool, error) {
	return l.InForce(ctx, scopes...)
}

// Held stalls on the first read of scope as InForce does.
func (l *stalledLimits) Held(ctx context.Context, scope string) ([]limitstate.Limit, error) {
	_, _, err := l.InForce(ctx, scope)
	return nil, err
}

func (l *stalledLimits) Record(context.Context, string, time.Duration) (limitstate.Limit, error) {
	return limitstate.Limit{}, nil
}

func (l *stalledLimits) RecordRESTPrimary(ctx context.Context, scope string, wait time.Duration) (limitstate.Limit, error) {
	return l.Record(ctx, scope, wait)
}

func (l *stalledLimits) Strike(_ context.Context, scope string, wait time.Duration) (limitstate.Limit, error) {
	return limitstate.Limit{Scope: scope, Wait: wait}, nil
}

// memoryGitHub answers the client's calls in memory from a limitGitHub, and refuses a call whose
// context has ended with that context's error, as net/http's own transport does.
type memoryGitHub struct{ fake *limitGitHub }

func (m memoryGitHub) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Body != nil {
		_ = r.Body.Close()
	}
	if err := r.Context().Err(); err != nil {
		return nil, err
	}
	recorder := httptest.NewRecorder()
	m.fake.serve(recorder, r)
	return recorder.Result(), nil
}

// A read of the shared rate limit that never answers, as on a database connection that stopped
// answering, ends at LimitRecordTimeout, and the call is still sent.
// The REST transport (buildREST, heldRoute) sends the repository installation
// lookup. GraphQL reads its own scope before send. The query has no other
// deadline, and the lookup has only its shared fetch's outer bound. The read's
// bound ends each wait first. The rows run in a synctest bubble, whose clock
// moves only while every goroutine in it waits, so the bound is
// exact and no row sleeps it.
func TestARateLimitReadThatNeverAnswersEndsAtItsBoundAndTheCallIsSent(t *testing.T) {
	t.Parallel()
	_, pemText := githubtest.Key(t)
	for _, row := range []struct {
		name   string
		scope  string
		call   func(context.Context, *Client) error
		served string
	}{
		{name: "a REST request", scope: AppScope, served: "GET /repos/acme/web/installation ",
			call: func(ctx context.Context, c *Client) error {
				_, err := c.RepositoryToken(ctx, "acme", "web")
				return err
			}},
		{name: "a GraphQL query", scope: GraphQLScope, served: "POST /graphql ",
			call: func(ctx context.Context, c *Client) error {
				_, _, _, err := c.GraphQL(ctx, "ghs_not_minted_here", "query { viewer { login } }", nil)
				return err
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				limits := &stalledLimits{scope: row.scope, torn: make(chan struct{})}
				defer close(limits.torn)
				fake := &limitGitHub{installationID: 7}
				client, err := New(&auth.AppConfig{ClientID: "Iv1.stalledread", PEM: pemText}, "https://github.test",
					WithHTTPClient(&http.Client{Transport: memoryGitHub{fake: fake}}), WithLimits(limits))
				if err != nil || client == nil {
					t.Fatalf("new client: %v", err)
				}
				began := time.Now()
				done := make(chan error, 1)
				go func() { done <- row.call(context.Background(), client) }()

				// Not a blocking receive: a read that never ends must fail the row with this
				// message, not with the bubble's deadlock report.
				testwait.Idle(t, LimitRecordTimeout-time.Nanosecond, "a timer of the client's own that ended the rate-limit read before its LimitRecordTimeout bound would fire inside this span, which stops a nanosecond short of that bound")
				select {
				case err := <-done:
					t.Fatalf("the call had already ended %s after it began, short of the read's %s bound: %v", time.Since(began), LimitRecordTimeout, err)
				default:
				}
				if got := fake.count(row.served); got != 0 {
					t.Fatalf("GitHub was sent %q %d times while the rate-limit read stalled, want none", row.served, got)
				}
				synctest.Sleep(time.Nanosecond)
				select {
				case err := <-done:
					if err != nil {
						t.Fatalf("the call after the rate-limit read ended at its bound = %v, want GitHub's answer", err)
					}
				default:
					t.Fatalf("the call was still waiting %s after it began, at the rate-limit read's %s bound: the read "+
						"has no bound of its own, so a database that stopped answering holds the call", time.Since(began), LimitRecordTimeout)
				}
				if got := fake.count(row.served); got != 1 {
					t.Fatalf("GitHub was sent %q %d times, want once, after the rate-limit read ended at its bound", row.served, got)
				}
			})
		})
	}
}

// A cached lookup's shared fetch (ttlCache.get) that never answers, a step that outlives its own
// bound, ends with DeadlineExceeded, and an error that names its own deadline, exactly at that
// outer deadline: sharedFetchTimeout for the fetch's call count, written out here at the default
// RequestTimeout and at a client's own (WithRequestTimeout), or at the test's own end under
// WithRequestDeadline. A caller with a shorter deadline of its own still leaves at it, and the next
// caller of the key runs a fresh fetch. The rows run in a synctest bubble, so each deadline is exact.
func TestASharedFetchThatNeverAnswersEndsAtItsOwnDeadline(t *testing.T) {
	t.Parallel()
	_, pemText := githubtest.Key(t)
	for _, row := range []struct {
		name  string
		calls int
		// requestTimeout, when set, is the client's own bound on each call (WithRequestTimeout).
		requestTimeout time.Duration
		// deadline, when set, is the end the client gives each call (WithRequestDeadline), that
		// long after the row began.
		deadline time.Duration
		want     time.Duration
	}{
		{name: "one call", calls: installationLookupCalls, want: 30 * time.Second},
		{name: "the App's installations", calls: installationListCalls, want: 530 * time.Second},
		{name: "an installation's repositories", calls: installationRepositoriesCalls, want: 580 * time.Second},
		{name: "one call under a client's own request timeout", calls: installationLookupCalls, requestTimeout: time.Hour,
			want: time.Hour + 10*time.Second},
		{name: "one call under a test's own end", calls: installationLookupCalls, deadline: time.Hour, want: time.Hour},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				torn := make(chan struct{})
				defer close(torn)
				began := time.Now()
				var options []Option
				if row.requestTimeout > 0 {
					options = append(options, WithRequestTimeout(row.requestTimeout))
				}
				if row.deadline > 0 {
					options = append(options, WithRequestDeadline(clock.DeadlineAt(began.Add(row.deadline), true)))
				}
				client, err := New(&auth.AppConfig{ClientID: "Iv1.stalledfetch", PEM: pemText}, "https://github.test", options...)
				if err != nil || client == nil {
					t.Fatalf("new client: %v", err)
				}
				var fetches atomic.Int64
				stalled := func(ctx context.Context) (int64, error) {
					fetches.Add(1)
					select {
					case <-ctx.Done():
						return 0, ctx.Err()
					case <-torn:
						return 0, errors.New("the row ended with the fetch still stalled")
					}
				}

				// The first caller has no deadline of its own: only the shared fetch's ends its wait.
				first := make(chan error, 1)
				go func() {
					_, err := client.repositories.get(context.Background(), "acme/web", row.calls, stalled)
					first <- err
				}()
				synctest.Wait()

				const early = time.Second
				ctx, cancel := context.WithTimeout(context.Background(), early)
				defer cancel()
				if _, err := client.repositories.get(ctx, "acme/web", row.calls, stalled); !errors.Is(err, context.DeadlineExceeded) || time.Since(began) != early {
					t.Fatalf("a caller with its own %s deadline that joined the stalled fetch left after %s with %v, want "+
						"DeadlineExceeded at its own deadline", early, time.Since(began), err)
				}

				// Not a blocking receive: a fetch that never ends must fail the row with this
				// message, not with the bubble's deadlock report.
				testwait.Idle(t, row.want-early-time.Nanosecond, "a timer of the client's own that ended the shared fetch before its own deadline would fire inside this span, which stops a nanosecond short of that deadline")
				select {
				case err := <-first:
					t.Fatalf("the stalled shared fetch had already ended %s after it began, short of its %s deadline: %v", time.Since(began), row.want, err)
				default:
				}
				synctest.Sleep(time.Nanosecond)
				select {
				case err := <-first:
					if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "ran past its own deadline") {
						t.Fatalf("the stalled shared fetch ended at its deadline with %v, want DeadlineExceeded in an error "+
							"that says the shared lookup ran past its own deadline", err)
					}
				default:
					t.Fatalf("the stalled shared fetch was still running %s after it began, at its own %s deadline: "+
						"its context has no deadline, or a later one, and every later caller of the key joins it "+
						"until that ends", time.Since(began), row.want)
				}

				id, err := client.repositories.get(context.Background(), "acme/web", row.calls, func(context.Context) (int64, error) {
					fetches.Add(1)
					return 7, nil
				})
				if err != nil || id != 7 {
					t.Fatalf("the lookup after the stalled fetch ended = (%d, %v), want a fresh fetch's 7", id, err)
				}
				if got := fetches.Load(); got != 2 {
					t.Fatalf("the key was fetched %d times, want twice: the stalled fetch and a fresh one", got)
				}
			})
		})
	}
}

// Each cached lookup sizes its shared fetch's deadline by the most calls its own fetch sends: a
// repository's installation and an installation's grant by one call, the App's installations by
// installationListCalls, and an installation's repositories by installationRepositoriesCalls,
// whose fetch then looks up the grant, a fetch of its own, by one.
func TestEachCachedLookupSizesItsDeadlineByItsOwnCalls(t *testing.T) {
	t.Parallel()
	_, pemText := githubtest.Key(t)
	for _, row := range []struct {
		name   string
		lookup func(context.Context, *Client) error
		want   []int
	}{
		{name: "a repository's installation", want: []int{installationLookupCalls}, lookup: func(ctx context.Context, c *Client) error {
			_, err := c.RepositoryToken(ctx, "acme", "web")
			return err
		}},
		{name: "an installation's grant", want: []int{installationLookupCalls}, lookup: func(ctx context.Context, c *Client) error {
			_, err := c.Token(ctx, 7)
			return err
		}},
		{name: "the App's installations", want: []int{installationListCalls}, lookup: func(ctx context.Context, c *Client) error {
			_, err := c.ListInstallations(ctx)
			return err
		}},
		{name: "an installation's repositories", want: []int{installationRepositoriesCalls, installationLookupCalls},
			lookup: func(ctx context.Context, c *Client) error {
				_, err := c.ListInstallationRepositoriesByID(ctx, 7)
				return err
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			client, err := New(&auth.AppConfig{ClientID: "Iv1.calls", PEM: pemText}, "https://github.test",
				WithHTTPClient(&http.Client{Transport: memoryGitHub{fake: &limitGitHub{installationID: 7}}}))
			if err != nil || client == nil {
				t.Fatalf("new client: %v", err)
			}
			var mu sync.Mutex
			var sized []int
			record := func(ctx context.Context, calls int) (context.Context, context.CancelFunc) {
				mu.Lock()
				sized = append(sized, calls)
				mu.Unlock()
				return context.WithCancel(ctx)
			}
			client.repositories.bound = record
			client.installations.bound = record
			client.grants.bound = record
			client.installationRepos.bound = record
			if err := row.lookup(context.Background(), client); err != nil {
				t.Fatalf("lookup: %v", err)
			}
			mu.Lock()
			defer mu.Unlock()
			if fmt.Sprint(sized) != fmt.Sprint(row.want) {
				t.Fatalf("the lookup's shared fetches were sized by %v calls, want %v", sized, row.want)
			}
		})
	}
}

type pagingGitHub struct{ requests atomic.Int64 }

func (p *pagingGitHub) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Body != nil {
		_ = r.Body.Close()
	}
	p.requests.Add(1)
	recorder := httptest.NewRecorder()
	if r.URL.Path == "/app/installations" || r.URL.Path == "/installation/repositories" {
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		githubtest.LinkNextPage(recorder, r, page+1)
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/app/installations":
		page := make([]map[string]any, installationsPerPage)
		for i := range page {
			page[i] = map[string]any{"id": i + 1, "account": map[string]string{"login": "acme"}}
		}
		_ = json.NewEncoder(recorder).Encode(page)
	case r.Method == http.MethodGet && r.URL.Path == "/app/installations/7":
		_ = json.NewEncoder(recorder).Encode(map[string]any{"id": 7, "permissions": map[string]string{"contents": "read", "metadata": "read"}})
	case r.Method == http.MethodPost && r.URL.Path == "/app/installations/7/access_tokens":
		recorder.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(recorder).Encode(map[string]any{"token": "ghs_paging", "expires_at": time.Now().Add(time.Hour)})
	case r.Method == http.MethodGet && r.URL.Path == "/installation/repositories":
		repositories := make([]map[string]string, installationRepositoriesPerPage)
		for i := range repositories {
			repositories[i] = map[string]string{"full_name": fmt.Sprintf("acme/repository-%d", i)}
		}
		_ = json.NewEncoder(recorder).Encode(map[string]any{"repositories": repositories})
	default:
		recorder.WriteHeader(http.StatusNotFound)
	}
	return recorder.Result(), nil
}

// The entry cap and the deadline are independent: a fast listing can exceed
// the deadline's call budget, but not the entry cap.
func TestAPaginatedLookupHasAnEntryCapDistinctFromItsDeadline(t *testing.T) {
	t.Parallel()
	_, pemText := githubtest.Key(t)
	for _, row := range []struct {
		name    string
		want    int64
		budget  int
		refusal string
		lookup  func(context.Context, *Client) error
	}{
		{name: "the App's installations", want: 1001, budget: installationListCalls, refusal: "more than 100000 installations",
			lookup: func(ctx context.Context, c *Client) error {
				_, err := c.ListInstallations(ctx)
				return err
			}},
		{name: "an installation's repositories", want: 1003, budget: installationRepositoriesCalls, refusal: "more than 100000 repositories",
			lookup: func(ctx context.Context, c *Client) error {
				_, err := c.ListInstallationRepositoriesByID(ctx, 7)
				return err
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			github := &pagingGitHub{}
			client, err := New(&auth.AppConfig{ClientID: "Iv1.paging", PEM: pemText}, "https://github.test", WithHTTPClient(&http.Client{Transport: github}))
			if err != nil || client == nil {
				t.Fatalf("new client: %v", err)
			}
			if err := row.lookup(context.Background(), client); !errors.Is(err, ErrInstallationListingTooLarge) || !strings.Contains(err.Error(), row.refusal) {
				t.Fatalf("the lookup against full pages = %v, want ErrInstallationListingTooLarge and %q", err, row.refusal)
			}
			if got := github.requests.Load(); got != row.want || got <= int64(row.budget) {
				t.Fatalf("the lookup sent %d requests, want %d and more than the deadline budget of %d", got, row.want, row.budget)
			}
		})
	}
}
