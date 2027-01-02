package githubapp

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/connwait"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
)

var poolBounds = connwait.Bounds{First: time.Second, Later: time.Second}

type fullPoolLimits struct {
	stalledLimits
	from  int32
	reads atomic.Int32
	free  chan struct{}
}

func (l *fullPoolLimits) Wait(ctx context.Context, _ string) (time.Duration, time.Time, error) {
	if l.reads.Add(1) < l.from {
		return 0, time.Time{}, nil
	}
	if shared := connwait.SharedOf(ctx); shared != nil {
		shared.Begin(poolBounds)
		select {
		case <-ctx.Done():
			shared.End()
			return 0, time.Time{}, ctx.Err()
		case <-l.free:
			shared.End()
			return 0, time.Time{}, nil
		}
	}
	wait := connwait.Begin(ctx, accesslog.TimingOf(ctx), poolBounds, connwait.NewPlaces(1))
	select {
	case <-wait.Done():
		err := wait.Err()
		wait.End(false)
		return 0, time.Time{}, err
	case <-l.free:
		wait.End(true)
		return 0, time.Time{}, nil
	}
}

func (l *fullPoolLimits) SharedWait(ctx context.Context, scope string) (time.Duration, time.Time, error) {
	return l.Wait(ctx, scope)
}

func fullPoolClient(t *testing.T, pemText string, from int) (*Client, *limitGitHub, *fullPoolLimits) {
	t.Helper()
	fake := &limitGitHub{installationID: 7}
	limits := &fullPoolLimits{from: int32(from), free: make(chan struct{})}
	client, err := New(&auth.AppConfig{ClientID: "Iv1.fullpool", PEM: pemText}, "https://github.test",
		WithHTTPClient(&http.Client{Transport: memoryGitHub{fake: fake}}), WithLimits(limits))
	if err != nil || client == nil {
		t.Fatalf("new client: %v", err)
	}
	return client, fake, limits
}

type callEnd struct {
	err  error
	took time.Duration
}

func callOfARequest(t *testing.T, call func(context.Context) error) <-chan callEnd {
	t.Helper()
	ended := make(chan callEnd, 1)
	go func() {
		began := time.Now()
		accesslog.HandlerFunc("/github", func(_ http.ResponseWriter, r *http.Request) {
			err := call(r.Context())
			ended <- callEnd{err, time.Since(began)}
		}, nil).ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/github", nil))
	}()
	synctest.Wait()
	return ended
}

func TestARequestRefusedTheConnectionOfALimitSendsGitHubNothingMore(t *testing.T) {
	t.Parallel()
	_, pemText := githubtest.Key(t)
	for _, row := range []struct {
		name       string
		call       func(context.Context, *Client) error
		sentBefore func(read int) int
		sent       int
	}{
		{name: "an installation's token", sent: 2, sentBefore: func(read int) int { return read - 1 },
			call: func(ctx context.Context, c *Client) error {
				_, err := c.RepositoryToken(ctx, "acme", "web")
				return err
			}},
		{name: "a read on the request's own line", sent: 1, sentBefore: func(int) int { return 0 },
			call: func(ctx context.Context, c *Client) error {
				_, _, _, err := c.readREST(ctx, http.MethodGet, c.base+"/app", "a-jwt", restOptions{scope: c.appScope})
				return err
			}},
		{name: "a GraphQL query", sent: 1, sentBefore: func(int) int { return 0 },
			call: func(ctx context.Context, c *Client) error {
				_, _, _, err := c.GraphQL(ctx, "ghs_not_minted_here", "query { viewer { login } }", nil)
				return err
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			for read, done := 1, false; !done; read++ {
				synctest.Test(t, func(t *testing.T) {
					client, fake, limits := fullPoolClient(t, pemText, read)
					end := <-callOfARequest(t, func(ctx context.Context) error { return row.call(ctx, client) })
					time.Sleep(2 * LimitRecordTimeout)
					synctest.Wait()
					sent := fake.count("")
					if done = int(limits.reads.Load()) < read; done {
						if end.err != nil || sent != row.sent || read == 1 {
							t.Errorf("with %d free connections: %v after %d calls of GitHub, want %d and no error", read-1, end.err, sent, row.sent)
						}
						return
					}
					if _, refused := connwait.Refused(end.err); !refused || end.took != poolBounds.First {
						t.Errorf("read %d of the limit got no connection: %v after %s, want a refused wait after %s", read, end.err, end.took, poolBounds.First)
					}
					if want := row.sentBefore(read); sent != want {
						t.Errorf("read %d of the limit got no connection: GitHub was sent %d calls, want %d", read, sent, want)
					}
					close(limits.free)
					end = <-callOfARequest(t, func(ctx context.Context) error { return row.call(ctx, client) })
					if sent := fake.count(""); end.err != nil || sent != row.sent {
						t.Errorf("sent again after read %d of the limit got no connection: %v after %d calls of GitHub in all, want %d and no error", read, end.err, sent, row.sent)
					}
				})
			}
		})
	}
}

func TestEachRequestThatWaitsForOneMintHasItsOwnBound(t *testing.T) {
	t.Parallel()
	_, pemText := githubtest.Key(t)
	for name, freed := range map[string]bool{"a connection is free in time": true, "no connection is free": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				const mintRead = 2
				client, fake, limits := fullPoolClient(t, pemText, mintRead)
				token := func(ctx context.Context) error {
					_, err := client.Token(ctx, 7)
					return err
				}
				first := callOfARequest(t, token)
				time.Sleep(poolBounds.First / 2)
				second := callOfARequest(t, token)
				end := <-first
				if _, refused := connwait.Refused(end.err); !refused {
					t.Errorf("the request that began the mint ended with %v, want a refused wait", end.err)
				}
				synctest.Wait()
				if freed {
					close(limits.free)
				}
				end = <-second
				if _, refused := connwait.Refused(end.err); refused == freed || freed && end.err != nil {
					t.Errorf("the request that joined the mint ended with %v, want it refused: %t", end.err, !freed)
				}
				if !freed && end.took != poolBounds.First {
					t.Errorf("the request that joined the mint was refused after %s, want %s", end.took, poolBounds.First)
				}
				if minted := fake.count("POST /app/installations/7/access_tokens"); freed && minted != 1 || !freed && minted != 0 {
					t.Errorf("GitHub minted %d tokens, with a connection free in time: %t", minted, freed)
				}
			})
		})
	}
}

func TestALimitGitHubAnswersIsRecordedPastTheRequestsOwnBounds(t *testing.T) {
	t.Parallel()
	_, pemText := githubtest.Key(t)
	waits := connwait.Bounds{First: 200 * time.Millisecond, Later: 400 * time.Millisecond}
	for _, row := range []struct {
		name string
		call func(context.Context, *Client) error
	}{
		{name: "a REST read", call: func(ctx context.Context, c *Client) error {
			_, _, _, err := c.readREST(ctx, http.MethodGet, c.base+"/app", "a-jwt", restOptions{scope: c.appScope})
			return err
		}},
		{name: "a GraphQL query", call: func(ctx context.Context, c *Client) error {
			_, _, _, err := c.GraphQL(ctx, "ghs_not_minted_here", "query { viewer { login } }", nil)
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			bounded := storetest.WithConnectionWaits(t, database, waits)
			fake := startLimitGitHub(t)
			limited := func(w http.ResponseWriter) {
				time.AfterFunc(waits.Later*3/2, storetest.HoldConnections(t, bounded.Pool, 0))
				w.Header().Set("X-RateLimit-Remaining", "0")
				w.Header().Set("Retry-After", stagedRetryAfter)
				w.WriteHeader(http.StatusForbidden)
				fmt.Fprint(w, `{"message":"API rate limit exceeded"}`)
			}
			fake.limitWith("/app", limited)
			fake.answerGraphQL(graphQLAnswer{write: limited})
			process := func(from *store.Store) *Client {
				client, err := New(&auth.AppConfig{ClientID: "Iv1.recorded", PEM: pemText}, fake.server.URL, WithLimits(ratelimit.New(from.Pool)))
				if err != nil || client == nil {
					t.Fatalf("new client: %v", err)
				}
				return client
			}

			met := make(chan error, 1)
			client := process(bounded)
			accesslog.HandlerFunc("/github", func(_ http.ResponseWriter, r *http.Request) {
				met <- row.call(r.Context(), client)
			}, nil).ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/github", nil))
			if limit, ok := AsRateLimit(<-met); !ok || limit.Held {
				t.Fatalf("the request that met GitHub's limit ended with %+v (a limit: %t), want the limit GitHub answered", limit, ok)
			}

			requireHeld(t, row.call(t.Context(), process(storetest.SecondProcess(t, database))), "the same call from another process")
			if sent := fake.count(""); sent != 1 {
				t.Errorf("GitHub was sent %d requests, want the one that met the limit", sent)
			}
		})
	}
}

type heldRecords struct {
	stalledLimits
	free   chan struct{}
	mu     sync.Mutex
	scopes []string
}

func (l *heldRecords) Record(ctx context.Context, scope string, wait time.Duration, _ ratelimit.Cause) (ratelimit.Limit, error) {
	select {
	case <-l.free:
	case <-ctx.Done():
		return ratelimit.Limit{}, ctx.Err()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.scopes = append(l.scopes, scope)
	return ratelimit.Limit{Scope: scope, Wait: wait}, nil
}

func (l *heldRecords) Strike(ctx context.Context, scope string, wait time.Duration, cause ratelimit.Cause) (ratelimit.Limit, error) {
	return l.Record(ctx, scope, wait, cause)
}

func (l *heldRecords) recorded() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.scopes)
}

// TestARefusedRequestWaitsForNoRecordOfTheLimitItsQueryMet refuses another wait of the request while GitHub answers its query
// with a limit. The query returns while the record of that limit still waits, and the record is there once it can be made.
func TestARefusedRequestWaitsForNoRecordOfTheLimitItsQueryMet(t *testing.T) {
	t.Parallel()
	_, pemText := githubtest.Key(t)
	for _, row := range []struct {
		name, answer string
		scopes       []string
	}{
		{name: "the GraphQL limit", answer: `{"data":null,"errors":[{"type":"RATE_LIMITED","message":"API rate limit exceeded for installation"}]}`,
			scopes: []string{graphQLScope(InstallationScope(7))}},
		{name: "the secondary limit", answer: `{"data":null,"errors":[{"message":"You have exceeded a secondary rate limit."}]}`,
			scopes: []string{GraphQLScope, InstallationScope(7)}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				fake, limits := &limitGitHub{installationID: 7}, &heldRecords{free: make(chan struct{})}
				client, err := New(&auth.AppConfig{ClientID: "Iv1.heldrecords", PEM: pemText}, "https://github.test",
					WithHTTPClient(&http.Client{Transport: memoryGitHub{fake: fake}}), WithLimits(limits))
				if err != nil || client == nil {
					t.Fatalf("new client: %v", err)
				}
				token, err := client.Token(t.Context(), 7)
				if err != nil {
					t.Fatalf("mint a token: %v", err)
				}
				end := <-callOfARequest(t, func(ctx context.Context) error {
					ctx = connwait.WithRecordsBeside(ctx, func(record func()) bool {
						go record()
						return true
					})
					fake.answerGraphQL(graphQLAnswer{write: func(w http.ResponseWriter) {
						_ = connwait.Refuse(ctx)
						fmt.Fprint(w, row.answer)
					}})
					_, _, _, err := client.GraphQL(ctx, token, "query { viewer { login } }", nil)
					return err
				})
				if limit, met := AsRateLimit(end.err); !met || limit.Held || end.took != 0 || len(limits.recorded()) != 0 {
					t.Errorf("the query ended with %v after %s and the records %v, want GitHub's limit at once and no record yet", end.err, end.took, limits.recorded())
				}
				close(limits.free)
				synctest.Wait()
				if got := limits.recorded(); !slices.Equal(got, row.scopes) {
					t.Errorf("the records are %v, want %v", got, row.scopes)
				}
			})
		})
	}
}
