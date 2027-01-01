package outbox

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/roleresolution"
)

func TestTheBacklogCountsRoleClaimsTheBusRefuses(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	_, buckets := farHolders(t, 0, map[string]string{"reviewer": roleHolder})
	deps := Deps{Store: database, RoleClaims: buckets, Sessions: buckets}
	var first model.Event
	for index, row := range []struct {
		role  string
		actor model.Actor
	}{
		{"-" + strings.Repeat("a", 4000), backlogAlice},
		{strings.Repeat("b", 4001), model.Actor{Kind: "session", ID: "ses_writer"}},
	} {
		issue := fmt.Sprintf("T-%d", index+1)
		if index == 0 {
			seedIssue(t, database, issue, new("role:"+row.role))
		} else {
			seedSecondIssue(t, database, issue)
			if _, err := database.Pool.Exec(t.Context(), "update issues set route = $2 where key = $1", issue, "role:"+row.role); err != nil {
				t.Fatal(err)
			}
		}
		event := appendEvent(t, database, events.NewBroker(), model.Event{
			IssueKey: new(issue), Type: "child.status", Actor: row.actor,
			Payload: model.ChildStatusEventPayload{ChildKey: "T-child", From: "todo", To: "done"},
		})
		if index == 0 {
			first = event
		}
		if _, err := buckets.RoleClaim(t.Context(), row.role); !errors.Is(err, envoybustest.ErrRefused) {
			t.Fatalf("control: claim %d returned %v, want the real bus refusal", index, err)
		}
	}
	read, registry := servedBacklog(ampleBudget)
	read.readAt(t.Context(), deps, read.clock.Now())
	requireBacklogSample(t, registry, "with permanently refused claim keys", true, 0)
	requireUnsent(t, deps, "with permanently refused claim keys", map[string]int64{sendOwnerTopic: 2, sendRoleForward: 2})
	requireOldestOwed(t, deps, "with permanently refused claim keys", &Owed{
		EventID: first.ID, Owner: "T-1", Since: first.CreatedAt,
		Destinations: []OwedDestination{
			{Kind: sendOwnerTopic, Key: model.OwedTopicFamily},
			{Kind: sendRoleForward, Key: contracts.RoleTopicPrefix + "-" + strings.Repeat("a", 4000)},
		},
	})
	unreadable := deps
	unreadable.RoleClaims = unreadableRoleClaims{}
	read.readAt(t.Context(), unreadable, read.clock.Now())
	requireBacklogSample(t, registry, "with an ordinary failed claim read", false, 1)
}

type silentHolderSessions struct{ roleresolution.Windows }

func (silentHolderSessions) Holder(ctx context.Context, _ string) (roleresolution.SessionEntry, error) {
	<-ctx.Done()
	return roleresolution.SessionEntry{}, ctx.Err()
}

func (silentHolderSessions) LastSeenEntry(context.Context, string) roleresolution.SessionEntry {
	return roleresolution.SessionEntry{}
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

type changingBacklogClaims struct {
	mu    sync.Mutex
	reads int
}

func (c *changingBacklogClaims) RoleClaim(context.Context, string) (roleresolution.RoleClaim, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reads++
	if c.reads == 1 {
		return roleresolution.RoleClaim{HolderSessionID: roleHolder}, nil
	}
	return roleresolution.RoleClaim{HolderSessionID: "ses_writer"}, nil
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
	claims := &changingBacklogClaims{}
	deps := withHeldRoles(Deps{Store: database})
	deps.RoleClaims = claims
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
	claims := &changingBacklogClaims{}
	deps := withHeldRoles(Deps{Store: database})
	deps.RoleClaims = claims
	requireUnsent(t, deps, "with the second page written by the role's holder", map[string]int64{
		sendOwnerTopic: 2 * owedReadPage, sendRoleForward: owedReadPage,
	})
	if claims.reads != 1 {
		t.Fatalf("a count of two full pages read the role's claim %d times, want once", claims.reads)
	}
}

type stoppedRoleClaims struct {
	roleresolution.ClaimStore
	held                  atomic.Bool
	asked, ended, release chan struct{}
}

func (c *stoppedRoleClaims) RoleClaim(ctx context.Context, role string) (roleresolution.RoleClaim, error) {
	if !c.held.Load() {
		return c.ClaimStore.RoleClaim(ctx, role)
	}
	close(c.asked)
	<-ctx.Done()
	close(c.ended)
	<-c.release
	return roleresolution.RoleClaim{}, ctx.Err()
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
	claims := &stoppedRoleClaims{ClaimStore: deps.RoleClaims,
		asked: make(chan struct{}), ended: make(chan struct{}), release: make(chan struct{})}
	deps.RoleClaims = claims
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
