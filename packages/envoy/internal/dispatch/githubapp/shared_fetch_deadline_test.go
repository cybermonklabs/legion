package githubapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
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

func (l *stalledLimits) Wait(ctx context.Context, scope string) (time.Duration, time.Time, error) {
	if scope != l.scope || !l.stalled.CompareAndSwap(false, true) {
		return 0, time.Time{}, nil
	}
	select {
	case <-ctx.Done():
		return 0, time.Time{}, ctx.Err()
	case <-l.torn:
		return 0, time.Time{}, errors.New("the row ended with the limit read still stalled")
	}
}

func (l *stalledLimits) Record(context.Context, string, time.Duration) error { return nil }

func (l *stalledLimits) Strike(_ context.Context, scope string, wait time.Duration) (ratelimit.Limit, error) {
	return ratelimit.Limit{Scope: scope, Wait: wait}, nil
}

// memoryGitHub answers the client's calls in memory from a limitGitHub, and refuses a call whose
// context has ended with that context's error, as net/http's own transport does. It answers a
// token mint mintHeld after the mint arrives, on the clock of the bubble it runs in.
type memoryGitHub struct {
	fake     *limitGitHub
	mintHeld time.Duration
}

func (m memoryGitHub) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Body != nil {
		_ = r.Body.Close()
	}
	if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/access_tokens") {
		time.Sleep(m.mintHeld)
	}
	if err := r.Context().Err(); err != nil {
		return nil, err
	}
	recorder := httptest.NewRecorder()
	m.fake.serve(recorder, r)
	return recorder.Result(), nil
}

// A cached lookup's shared fetch (ttlCache.get), stalled in the shared rate-limit read, ends with
// DeadlineExceeded, and an error that names its own deadline, exactly at that deadline, counted
// from the fetch's start: at sharedFetchTimeout for its lookup's call count, written out here at
// the default RequestTimeout and at a client's own (WithRequestTimeout), or at the test's own end
// under WithRequestDeadline. A caller with a shorter deadline of its own still leaves at it, and
// the next caller of the key gets the answer of a fresh fetch, which GitHub serves. The rows run
// in a synctest bubble, whose clock moves only while every goroutine in it waits, so each deadline
// is exact and no row sleeps it.
func TestAStalledSharedLookupEndsAtItsOwnDeadline(t *testing.T) {
	t.Parallel()
	_, pemText := testKeyPEM(t)
	repositoryToken := func(ctx context.Context, c *Client) error {
		_, err := c.RepositoryToken(ctx, "acme", "web")
		return err
	}
	for _, row := range []struct {
		name string
		// scope is the limit whose first read stalls: the App's for a lookup the App's JWT signs,
		// and the installation's for a read made with its token.
		scope string
		// requestTimeout, when set, is the client's own bound on each call (WithRequestTimeout).
		requestTimeout time.Duration
		// deadline, when set, is the end the client gives each call (WithRequestDeadline), that
		// long after the row began.
		deadline time.Duration
		// mintHeld is how long GitHub takes to answer a token mint, before the read that stalls.
		mintHeld time.Duration
		want     time.Duration
		lookup   func(context.Context, *Client) error
		// served is the request the fresh fetch sends in place of the one the stall held: GitHub
		// is sent it once, since the timed-out one never left the client.
		served string
	}{
		{name: "a repository's installation", scope: AppScope, want: 30 * time.Second, lookup: repositoryToken,
			served: "GET /repos/acme/web/installation "},
		{name: "an installation's grant", scope: AppScope, want: 30 * time.Second, lookup: func(ctx context.Context, c *Client) error {
			_, err := c.Token(ctx, 7)
			return err
		}, served: "GET /app/installations/7 "},
		{name: "the App's installations", scope: AppScope, want: 530 * time.Second, lookup: func(ctx context.Context, c *Client) error {
			_, err := c.ListInstallations(ctx)
			return err
		}, served: "GET /app/installations "},
		{name: "an installation's repositories", scope: InstallationScope(7), mintHeld: 10 * time.Second, want: 580 * time.Second,
			lookup: func(ctx context.Context, c *Client) error {
				_, err := c.ListInstallationRepositoriesByID(ctx, 7)
				return err
			}, served: "GET /installation/repositories "},
		{name: "a repository's installation under a client's own request timeout", scope: AppScope, requestTimeout: time.Hour,
			want: time.Hour + 10*time.Second, lookup: repositoryToken, served: "GET /repos/acme/web/installation "},
		{name: "a repository's installation under a test's own end", scope: AppScope, deadline: time.Hour, want: time.Hour, lookup: repositoryToken},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				limits := &stalledLimits{scope: row.scope, torn: make(chan struct{})}
				defer close(limits.torn)
				began := time.Now()
				fake := &limitGitHub{installationID: 7}
				options := []Option{WithHTTPClient(&http.Client{Transport: memoryGitHub{fake: fake, mintHeld: row.mintHeld}}), WithLimits(limits)}
				if row.requestTimeout > 0 {
					options = append(options, WithRequestTimeout(row.requestTimeout))
				}
				if row.deadline > 0 {
					options = append(options, WithRequestDeadline(clock.DeadlineAt(began.Add(row.deadline), true)))
				}
				client, err := New(&auth.AppConfig{ClientID: "Iv1.stalled", PEM: pemText}, "https://github.test", options...)
				if err != nil || client == nil {
					t.Fatalf("new client: %v", err)
				}

				// The first caller has no deadline of its own: only the shared fetch's ends its wait.
				first := make(chan error, 1)
				go func() { first <- row.lookup(context.Background(), client) }()
				synctest.Wait()

				const early = time.Second
				ctx, cancel := context.WithTimeout(context.Background(), early)
				defer cancel()
				if err := row.lookup(ctx, client); !errors.Is(err, context.DeadlineExceeded) || time.Since(began) != early {
					t.Fatalf("a caller with its own %s deadline that joined the stalled fetch left after %s with %v, want "+
						"DeadlineExceeded at its own deadline", early, time.Since(began), err)
				}

				// Not a blocking receive: a fetch that never ends must fail the row with this
				// message, not with the bubble's deadlock report.
				time.Sleep(row.want - early - time.Nanosecond)
				synctest.Wait()
				select {
				case err := <-first:
					t.Fatalf("the stalled shared fetch had already ended %s after it began, short of its %s deadline: %v", time.Since(began), row.want, err)
				default:
				}
				time.Sleep(time.Nanosecond)
				synctest.Wait()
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

				if row.deadline > 0 {
					// Every call this client sends ends at the test's end, which has now passed.
					return
				}
				if err := row.lookup(context.Background(), client); err != nil {
					t.Fatalf("the lookup after the stalled fetch ended = %v, want a fresh fetch's answer", err)
				}
				if got := fake.count(row.served); got != 1 {
					t.Fatalf("GitHub was sent %q %d times, want once, by the fresh fetch after the stalled one ended", row.served, got)
				}
			})
		})
	}
}

// pagingGitHub answers every page of the App's installations and of an installation's
// repositories full, as GitHub answers an App installed past maxInstallations and an installation
// that covers more than maxInstallationRepositories, and the grant and token mint of installation
// 7. It counts every request it is sent.
type pagingGitHub struct{ requests atomic.Int64 }

func (p *pagingGitHub) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Body != nil {
		_ = r.Body.Close()
	}
	p.requests.Add(1)
	recorder := httptest.NewRecorder()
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

// A paginated cached lookup sends exactly the most calls its shared fetch's deadline is sized by:
// against a GitHub that answers every page full, the App's installations end in the refusal past
// maxInstallations after installationListCalls requests, and an installation's repositories, after
// its grant and its token's mint, end in the refusal past maxInstallationRepositories after
// installationRepositoriesCalls. A page loop changed to send another call, with no change to its
// count, fails here, rather than in a deployment where the deadline cuts a slow, healthy lookup.
func TestAPaginatedLookupSendsTheCallsItsDeadlineCounts(t *testing.T) {
	t.Parallel()
	_, pemText := testKeyPEM(t)
	for _, row := range []struct {
		name    string
		want    int64
		refusal string
		lookup  func(context.Context, *Client) error
	}{
		{name: "the App's installations", want: installationListCalls, refusal: fmt.Sprintf("more than %d installations", maxInstallations),
			lookup: func(ctx context.Context, c *Client) error {
				_, err := c.ListInstallations(ctx)
				return err
			}},
		{name: "an installation's repositories", want: installationRepositoriesCalls, refusal: fmt.Sprintf("more than %d repositories", maxInstallationRepositories),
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
			if err := row.lookup(context.Background(), client); err == nil || !strings.Contains(err.Error(), row.refusal) {
				t.Fatalf("the lookup against full pages = %v, want the refusal %q", err, row.refusal)
			}
			if got := github.requests.Load(); got != row.want {
				t.Fatalf("the lookup sent %d requests, want %d, the calls its shared fetch's deadline is sized by", got, row.want)
			}
		})
	}
}
