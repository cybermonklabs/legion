package outbox

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type silentHolderSessions struct{}

func (silentHolderSessions) Session(ctx context.Context, _ string) (envoy.Session, error) {
	<-ctx.Done()
	return envoy.Session{}, ctx.Err()
}

func TestTheBacklogReadsASessionOnlyWhenTheClaimNamesItsAuthor(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", new("role:reviewer"))
	first := appendEvent(t, database, events.NewBroker(), model.Event{
		IssueKey: new("T-1"), Type: "child.status", Actor: model.Actor{Kind: "session", ID: "ses_writer"},
		Payload: model.ChildStatusEventPayload{ChildKey: "T-child", From: "todo", To: "done"},
	})
	deps := withHeldRoles(Deps{Store: database})
	deps.Sessions = silentHolderSessions{}
	read, registry := servedBacklog(5 * time.Second)
	read.readAt(t.Context(), deps, read.clock.Now())
	requireBacklogSample(t, registry, "with another holder's session silent", true, 0)
	requireUnsent(t, deps, "with another holder's session silent", map[string]int64{sendOwnerTopic: 1, sendRoleForward: 1})
	requireOldestOwed(t, deps, "with another holder's session silent", &Owed{
		EventID: first.ID, Owner: "T-1", Since: first.CreatedAt,
		Destinations: []OwedDestination{
			{Kind: sendOwnerTopic, Key: model.OwedTopicFamily},
			{Kind: sendRoleForward, Key: contracts.RoleTopicPrefix + "reviewer"},
		},
	})
	appendEvent(t, database, events.NewBroker(), model.Event{
		IssueKey: new("T-1"), Type: "child.status", Actor: model.Actor{Kind: "session", ID: roleHolder},
		Payload: model.ChildStatusEventPayload{ChildKey: "T-child", From: "todo", To: "done"},
	})
	read.budget = 250 * time.Millisecond
	read.readAt(t.Context(), deps, read.clock.Now())
	requireBacklogSample(t, registry, "with the author's own session silent", false, 1)
	deps = withHeldRoles(Deps{Store: database})
	requireUnsent(t, deps, "with the author's own session live", map[string]int64{sendOwnerTopic: 2, sendRoleForward: 1})
}

type changingRoleHolders struct {
	mu    sync.Mutex
	reads int
}

func (c *changingRoleHolders) Holder(context.Context, string) (envoy.RoleHolder, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reads++
	if c.reads == 1 {
		return envoy.RoleHolder{SessionID: roleHolder}, nil
	}
	return envoy.RoleHolder{SessionID: "ses_writer"}, nil
}

func TestTheBacklogKeepsOneClaimAcrossPagesAndFullResolution(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", new("role:reviewer"))
	for _, author := range []string{"ses_writer", roleHolder} {
		appendEvent(t, database, events.NewBroker(), model.Event{
			IssueKey: new("T-1"), Type: "child.status", Actor: model.Actor{Kind: "session", ID: author},
			Payload: model.ChildStatusEventPayload{ChildKey: "T-child", From: "todo", To: "done"},
		})
	}
	claims := &changingRoleHolders{}
	deps := withHeldRoles(Deps{Store: database})
	deps.RoleHolders = claims
	var destinations [][]OwedDestination
	if err := readOwed(t.Context(), deps, ampleBudget, func(ctx context.Context, reader *owedReader) error {
		return reader.each(ctx, 1, func(owed owedEvent) bool {
			destinations = append(destinations, owed.destinations)
			return true
		})
	}); err != nil {
		t.Fatal(err)
	}
	if len(destinations) != 2 || len(destinations[0]) != 2 || len(destinations[1]) != 1 ||
		!slices.Contains(destinations[0], OwedDestination{Kind: sendRoleForward, Key: contracts.RoleTopicPrefix + "reviewer"}) {
		t.Fatalf("two events under one claim owe %v, want the first role copy alone", destinations)
	}
}

func TestACountKeepsOneClaimAcrossFullPages(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedCountPages(t, database, 2*owedReadPage)
	if _, err := database.Pool.Exec(t.Context(), `update issues set route = 'role:reviewer' where key = 'T-1'`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(t.Context(), `update events set actor = jsonb_build_object('kind', 'session', 'id',
		case when seq <= $1::int then 'ses_writer' else $2::text end)`, owedReadPage, roleHolder); err != nil {
		t.Fatal(err)
	}
	claims := &changingRoleHolders{}
	deps := withHeldRoles(Deps{Store: database})
	deps.RoleHolders = claims
	requireUnsent(t, deps, "with the second page written by the role's holder", map[string]int64{
		sendOwnerTopic: 2 * owedReadPage, sendRoleForward: owedReadPage,
	})
	if claims.reads != 1 {
		t.Fatalf("a count of two full pages read the role's claim %d times, want once", claims.reads)
	}
}

type stoppedRoleHolders struct {
	RoleHolders
	held                  atomic.Bool
	asked, ended, release chan struct{}
}

func (c *stoppedRoleHolders) Holder(ctx context.Context, role string) (envoy.RoleHolder, error) {
	if !c.held.Load() {
		return c.RoleHolders.Holder(ctx, role)
	}
	close(c.asked)
	<-ctx.Done()
	close(c.ended)
	<-c.release
	return envoy.RoleHolder{}, ctx.Err()
}

func TestABacklogLoopStoppedInARoleReadJoinsItAndLeavesNoSample(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", new("role:reviewer"))
	appendEvent(t, database, events.NewBroker(), model.Event{
		IssueKey: new("T-1"), Type: "child.status", Actor: model.Actor{Kind: "session", ID: "ses_writer"},
		Payload: model.ChildStatusEventPayload{ChildKey: "T-child", From: "todo", To: "done"},
	})
	deps := withHeldRoles(Deps{Store: database})
	claims := &stoppedRoleHolders{RoleHolders: deps.RoleHolders,
		asked: make(chan struct{}), ended: make(chan struct{}), release: make(chan struct{})}
	deps.RoleHolders = claims
	read, registry := servedBacklog(ampleBudget)
	fake := clocktest.New(fixtureTime)
	read.clock = fake

	ctx, stop := context.WithCancel(t.Context())
	release := sync.OnceFunc(func() { close(claims.release) })
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		read.readEvery(ctx, deps)
	}()
	defer func() {
		stop()
		release()
		testwait.ReceiveInCleanup(t, "the loop to return", returned)
	}()

	next := fixtureTime.Add(owedCountRest)
	fake.AwaitArmedAt(t, "the rest after the first count", next)
	requireBacklogSample(t, registry, "after the first count", true, 0)
	claims.held.Store(true)
	fake.Set(next)
	testwait.Receive(t, "the second count's role read", claims.asked)
	requireBacklogSample(t, registry, "during the second count", true, 0)

	stop()
	testwait.Receive(t, "the end of the role read's context", claims.ended)
	testwait.Quiet(t, "the loop's return", returned, 200*time.Millisecond,
		"a loop that waits for its role read shows nothing, and one that left it behind returns by itself")
	release()
	testwait.Receive(t, "the loop to return", returned)
	requireBacklogSample(t, registry, "after the loop stopped", false, 1)
}

func TestAnExpiredBacklogReadReturnsItsHealthyConnection(t *testing.T) {
	t.Parallel()
	database := storetest.SingleConnection(t, storetest.Open(t))
	pid := func() uint32 {
		t.Helper()
		var got uint32
		if err := database.Pool.QueryRow(t.Context(), "select pg_backend_pid()").Scan(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	before := pid()
	opened := database.Pool.Stat().NewConnsCount()
	for range 3 {
		ctx, cancel := context.WithCancel(t.Context())
		err := readOwed(ctx, Deps{Store: database}, ampleBudget, func(ctx context.Context, reader *owedReader) error {
			var one int
			if err := reader.tx.QueryRow(ctx, "select 1").Scan(&one); err != nil {
				return err
			}
			cancel()
			return ctx.Err()
		})
		cancel()
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled read returned %v", err)
		}
		if after := pid(); after != before {
			t.Fatalf("canceled role-side read replaced healthy backend %d with %d", before, after)
		}
	}
	if added := database.Pool.Stat().NewConnsCount() - opened; added != 0 {
		t.Fatalf("three canceled reads opened %d new connections, want none", added)
	}
}

func TestABacklogDeadlineDuringRoleResolutionKeepsTheConnection(t *testing.T) {
	t.Parallel()
	database := storetest.Reopened(t, storetest.Open(t), func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
	})
	var before uint32
	if err := database.Pool.QueryRow(t.Context(), "select pg_backend_pid()").Scan(&before); err != nil {
		t.Fatal(err)
	}
	err := readOwed(t.Context(), Deps{Store: database}, 100*time.Millisecond, func(ctx context.Context, reader *owedReader) error {
		<-ctx.Done()
		return ctx.Err()
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expired read returned %v", err)
	}
	var after uint32
	if err := database.Pool.QueryRow(t.Context(), "select pg_backend_pid()").Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Fatalf("expired role-side read replaced healthy backend %d with %d", before, after)
	}
}
