package githubapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAShortGraphQLReadWaitsForOneWindowQuery(t *testing.T) {
	for _, queries := range []int{17, 22, 55} {
		t.Run(fmt.Sprint(queries), func(t *testing.T) {
			gate := newGraphQLSlotRig(t, false)
			windowDone := make(chan error, 1)
			go func() {
				for range queries {
					if err := gate.query(gate.ctx, gate.window, gate.windowToken, "query Window { viewer { login } }"); err != nil {
						windowDone <- err
						return
					}
				}
				windowDone <- nil
			}()
			testwait.Receive(t, "the window query arriving at GitHub", gate.windowArrived)
			asked := gate.clock.Now()
			shortDone := gate.shortQuery(gate.ctx)
			gate.awaitQueue(t)
			gate.release()
			arrived := testwait.Receive(t, "the short read arriving at GitHub", gate.shortArrived)
			if err := testwait.Receive(t, "the short read ending", shortDone); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the window finishing its queries", windowDone); err != nil {
				t.Fatal(err)
			}
			if took := arrived.Sub(asked); took != windowSlotQueryTime || took >= 30*time.Second {
				t.Fatalf("the short read waited %s behind a %d-query pass, want one query's %s, under 30s", took, queries, windowSlotQueryTime)
			}
			t.Logf("the short read waited %s behind %d window queries", arrived.Sub(asked), queries)
		})
	}
}

func TestAQueuedGraphQLReadSeesTheSecondaryLimitThatTheSlotHolderRecorded(t *testing.T) {
	gate := newGraphQLSlotRig(t, true)
	windowDone := make(chan error, 1)
	go func() {
		windowDone <- gate.query(gate.ctx, gate.window, gate.windowToken, "query Window { viewer { login } }")
	}()
	testwait.Receive(t, "the first query holding the installation slot", gate.windowArrived)
	shortDone := gate.shortQuery(gate.ctx)
	gate.awaitQueue(t)
	gate.release()
	if limit, ok := AsRateLimit(testwait.Receive(t, "the first query's secondary limit", windowDone)); !ok || limit.Held || limit.Status != http.StatusOK {
		t.Fatalf("the first query got %v, want GitHub's HTTP 200 limit", limit)
	}
	if limit, ok := AsRateLimit(testwait.Receive(t, "the queued read seeing the recorded cooldown", shortDone)); !ok || !limit.Held {
		t.Fatalf("the queued query got %v, want a held limit", limit)
	}
	select {
	case <-gate.shortArrived:
		t.Fatal("the queued query reached GitHub after the holder recorded a secondary limit")
	default:
	}
}

func TestCancelingAnInstallationSlotWaitDoesNotReleaseTheHolder(t *testing.T) {
	gate := newGraphQLSlotRig(t, false)
	windowDone := make(chan error, 1)
	go func() {
		windowDone <- gate.query(gate.ctx, gate.window, gate.windowToken, "query Window { viewer { login } }")
	}()
	testwait.Receive(t, "the window taking the installation slot", gate.windowArrived)
	ctx, cancel := context.WithCancel(gate.ctx)
	defer cancel()
	shortDone := gate.shortQuery(ctx)
	gate.awaitQueue(t)
	cancel()
	if err := testwait.Receive(t, "the canceled slot waiter ending", shortDone); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled waiter: %v", err)
	}
	nextDone := gate.shortQuery(gate.ctx)
	gate.awaitQueue(t)
	gate.release()
	if err := testwait.Receive(t, "the window query ending", windowDone); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the next reader taking the released slot", nextDone); err != nil {
		t.Fatal(err)
	}
}

const windowSlotQueryTime = 2800 * time.Millisecond

type graphQLSlotRig struct {
	ctx         context.Context
	pool        *store.Pool
	clock       *clocktest.Fake
	window      *Client
	short       *Client
	windowToken string
	shortToken  string

	windowArrived chan struct{}
	shortArrived  chan time.Time
	release       func()
}

func newGraphQLSlotRig(t *testing.T, secondaryLimit bool) *graphQLSlotRig {
	t.Helper()
	gate := &graphQLSlotRig{ctx: testwait.Context(t), clock: clocktest.New(time.Unix(0, 0)),
		windowArrived: make(chan struct{}), shortArrived: make(chan time.Time, 2)}
	unblock := make(chan struct{})
	gate.release = sync.OnceFunc(func() { close(unblock) })
	var windowQueries atomic.Int64
	fake := &limitGitHub{installationID: 7}
	fake.server = githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/graphql" {
			fake.serve(w, r)
			return
		}
		var request struct{ Query string }
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			return
		}
		if request.Query == "query Short { viewer { login } }" {
			gate.shortArrived <- gate.clock.Now()
		} else {
			if windowQueries.Add(1) == 1 {
				close(gate.windowArrived)
				select {
				case <-unblock:
				case <-r.Context().Done():
					return
				}
			}
			gate.clock.Advance(windowSlotQueryTime)
			if secondaryLimit {
				w.Header().Set("Retry-After", "60")
				_, _ = fmt.Fprint(w, `{"data":null,"errors":[{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}]}`)
				return
			}
		}
		_, _ = fmt.Fprint(w, `{"data":{"viewer":{"login":"dispatch"}}}`)
	}})
	database, a, b := twoProcesses(t, fake, WithRateLimitClock(gate.clock))
	t.Cleanup(gate.release)
	gate.pool, gate.window, gate.short = database.Pool, a, b
	var err error
	gate.windowToken, err = a.Token(gate.ctx, 7)
	if err != nil {
		t.Fatal(err)
	}
	gate.shortToken, err = b.Token(gate.ctx, 7)
	if err != nil {
		t.Fatal(err)
	}
	if gate.windowToken == gate.shortToken {
		t.Fatal("the two processes must use distinct tokens for the same installation")
	}
	return gate
}

func (g *graphQLSlotRig) query(ctx context.Context, client *Client, token, query string) error {
	_, status, header, err := client.GraphQL(ctx, token, query, nil)
	if err != nil {
		return err
	}
	return CheckResponse(status, header, nil)
}

func (g *graphQLSlotRig) shortQuery(ctx context.Context) <-chan error {
	done := make(chan error, 1)
	go func() { done <- g.query(ctx, g.short, g.shortToken, "query Short { viewer { login } }") }()
	return done
}

// awaitQueue distinguishes a request waiting in Postgres from one already sent to GitHub.
func (g *graphQLSlotRig) awaitQueue(t *testing.T) {
	t.Helper()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-g.shortArrived:
			t.Fatal("the short read reached GitHub while the window query was still in flight")
		default:
		}
		var queued bool
		err := g.pool.QueryRow(g.ctx, `select exists (select from pg_locks
			where not granted and locktype = 'advisory' and database = (select oid from pg_database where datname = current_database()))`).Scan(&queued)
		if err != nil {
			t.Fatal(err)
		}
		if queued {
			return
		}
		select {
		case <-g.shortArrived:
			t.Fatal("the short read reached GitHub while the window query was still in flight")
		case <-tick.C:
		case <-g.ctx.Done():
			t.Fatal("the short read neither queued on the installation nor reached GitHub")
		}
	}
}
