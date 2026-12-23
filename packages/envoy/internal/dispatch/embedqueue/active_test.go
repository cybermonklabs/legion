package embedqueue

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// liveProcess writes the server_processes row of a server process whose embedder has identity,
// started startedAgo before the database's now() and live, and returns its instance id. The row
// names this build's owner lock protocol, and the statement writes the process's row of
// server_process_search_upkeep, as processes.Register writes them. Its heartbeat is
// staged stagedAhead past the database's now(), so the registry reads the process live
// (processes.Live) however long the test takes to reach the read, where a heartbeat stamped now()
// lapses processes.LiveWindow later, on a clock no test moves.
func liveProcess(t *testing.T, database *store.Store, identity string, startedAgo time.Duration) string {
	t.Helper()
	var id string
	if err := database.Pool.QueryRow(context.Background(), `
		with registered as (
			insert into server_processes (instance, signing_keys, schema_version, schema_creatable, embedder_identity, file_store, started_at, heartbeat_at, owner_lock_protocol)
			values (gen_random_uuid(), '{fingerprint}', 1, 1, $1, false, now() - make_interval(secs => $2), now() + make_interval(secs => $4), $3)
			returning instance
		), upkeep as (
			insert into server_process_search_upkeep (instance) select instance from registered
		)
		select instance::text from registered`, identity, startedAgo.Seconds(), store.OwnerLockProtocol, stagedAhead.Seconds()).Scan(&id); err != nil {
		t.Fatalf("add a server process embedding with %q: %v", identity, err)
	}
	return id
}

// expireProcess moves the heartbeat of the process id past the registry's live window, as a
// process that stopped without deregistering leaves it.
func expireProcess(t *testing.T, database *store.Store, id string) {
	t.Helper()
	mustExec(t, database.Pool, `update server_processes set heartbeat_at = now() - make_interval(secs => $2) where instance = $1::uuid`,
		id, (processes.LiveWindow + 5*time.Second).Seconds())
}

// activeIdentityRow is the identity embedder_active records.
func activeIdentityRow(t *testing.T, database *store.Store) string {
	t.Helper()
	var identity string
	if err := database.Pool.QueryRow(context.Background(), `select identity from embedder_active`).Scan(&identity); err != nil {
		t.Fatalf("read embedder_active: %v", err)
	}
	return identity
}

// vectorsByModel counts the rows that hold a vector, by the identity that made it.
func vectorsByModel(t *testing.T, database *store.Store) map[string]int {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select model, count(*) from embeddings where embedding is not null group by model`)
	if err != nil {
		t.Fatalf("count vectors: %v", err)
	}
	defer rows.Close()
	counts := map[string]int{}
	for rows.Next() {
		var model string
		var count int
		if err := rows.Scan(&model, &count); err != nil {
			t.Fatalf("count vectors: %v", err)
		}
		counts[model] = count
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("count vectors: %v", err)
	}
	return counts
}

// Two server processes whose embedders have different identities: the first to look records its
// own as active, and the other drops no vector, embeds no row and sends no canary while the active
// identity's process is live. Once that process's row lapses, the other's identity becomes active,
// and its pass drops the first identity's vectors and its queue embeds them again. When the first
// process is live again, its identity stays inactive: the active one is still carried.
func TestOnlyTheActiveEmbedderIdentityDropsAndEmbeds(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	second := storetest.SecondProcess(t, database)
	seeded := seedEveryKind(t, database.Pool, "ACTV")
	first := liveProcess(t, database, configuredIdentity, 2*time.Minute)
	liveProcess(t, database, foreignIdentity, time.Minute)

	firstEmbedder := newPlaceEmbedder(configuredIdentity)
	firstDeps := Deps{Store: database, Embedder: firstEmbedder}
	cover(t, firstDeps)
	drain(t, firstDeps)
	if got := vectorsByModel(t, database); got[configuredIdentity] != seeded || len(got) != 1 {
		t.Fatalf("vectors after the first process drained = %v, want %d of %q", got, seeded, configuredIdentity)
	}
	// One more item, pending, which the inactive process must leave for the active one.
	seedIssue(t, database, "ACTV", "ACTV-2", "Written while both serve")

	secondEmbedder := newPlaceEmbedder(foreignIdentity)
	secondDeps := Deps{Store: second, Embedder: secondEmbedder}
	before := snapshotRows(t, database)
	cover(t, secondDeps)
	drain(t, secondDeps)
	if len(secondEmbedder.calls) != 0 {
		t.Errorf("the inactive process called its embedder %d times, want none", len(secondEmbedder.calls))
	}
	after := snapshotRows(t, database)
	for key, row := range before {
		if after[key] != row {
			t.Errorf("the inactive process changed %s: model %q -> %q, vector %t -> %t",
				key, row.model, after[key].model, row.embedding != "", after[key].embedding != "")
		}
	}
	if pendingCount(t, database) != 1 {
		t.Errorf("pending rows after the inactive process ran = %d, want the one new issue", pendingCount(t, database))
	}
	if got := activeIdentityRow(t, database); got != configuredIdentity {
		t.Fatalf("active identity after the first process looked = %q, want its own %q", got, configuredIdentity)
	}

	// The other identity's process is still live (liveProcess stages its heartbeat ahead).
	expireProcess(t, database, first)
	cover(t, secondDeps)
	drain(t, secondDeps)
	if got := activeIdentityRow(t, database); got != foreignIdentity {
		t.Fatalf("active identity once the first process lapsed = %q, want %q", got, foreignIdentity)
	}
	if got := vectorsByModel(t, database); got[foreignIdentity] != seeded+1 || len(got) != 1 {
		t.Fatalf("vectors once the second identity is active = %v, want %d of %q", got, seeded+1, foreignIdentity)
	}

	// The first process serves again, its heartbeat staged ahead as liveProcess stages one: the
	// second identity is still carried, so it stays active.
	mustExec(t, database.Pool, `update server_processes set heartbeat_at = now() + make_interval(secs => $2) where instance = $1::uuid`,
		first, stagedAhead.Seconds())
	firstEmbedder.calls = nil
	before = snapshotRows(t, database)
	cover(t, firstDeps)
	drain(t, firstDeps)
	if len(firstEmbedder.calls) != 0 || fmt.Sprint(snapshotRows(t, database)) != fmt.Sprint(before) {
		t.Errorf("the first process, back but no longer active, called its embedder %d times or changed rows", len(firstEmbedder.calls))
	}
	if got := activeIdentityRow(t, database); got != foreignIdentity {
		t.Errorf("active identity with both live again = %q, want %q", got, foreignIdentity)
	}
}

// A process of the active identity that restarts registers again with a later start than a live
// process of another identity. The active identity is carried throughout, so it stays active: the
// other process drops nothing, and the restarted process embeds.
func TestARestartKeepsItsIdentityActive(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	second := storetest.SecondProcess(t, database)
	seedIssue(t, database, "RSTR", "RSTR-1", "Embedded before the restart")
	first := liveProcess(t, database, configuredIdentity, 2*time.Minute)
	liveProcess(t, database, foreignIdentity, time.Minute)
	drain(t, Deps{Store: database, Embedder: newPlaceEmbedder(configuredIdentity)})

	// The restart: the new process's row is written before the old one's is deleted, in one
	// transaction here, and it starts after the other identity's process. Its heartbeat is staged
	// ahead as liveProcess stages one, and the other process's still is.
	mustExec(t, database.Pool, `
		with gone as (
			delete from server_processes where instance = $1::uuid
			returning instance
		), gone_upkeep as (
			delete from server_process_search_upkeep s using gone where s.instance = gone.instance
		), registered as (
			insert into server_processes (instance, signing_keys, schema_version, schema_creatable, embedder_identity, file_store, heartbeat_at, owner_lock_protocol)
			values (gen_random_uuid(), '{fingerprint}', 1, 1, $2, false, now() + make_interval(secs => $4), $3)
			returning instance
		)
		insert into server_process_search_upkeep (instance) select instance from registered`,
		first, configuredIdentity, store.OwnerLockProtocol, stagedAhead.Seconds())

	secondEmbedder := newPlaceEmbedder(foreignIdentity)
	cover(t, Deps{Store: second, Embedder: secondEmbedder})
	drain(t, Deps{Store: second, Embedder: secondEmbedder})
	if len(secondEmbedder.calls) != 0 {
		t.Errorf("the other identity's process called its embedder %d times, want none", len(secondEmbedder.calls))
	}
	if got := activeIdentityRow(t, database); got != configuredIdentity {
		t.Fatalf("active identity after the restart = %q, want %q", got, configuredIdentity)
	}

	seedIssue(t, database, "RSTR", "RSTR-2", "Written after the restart")
	restarted := newPlaceEmbedder(configuredIdentity)
	drain(t, Deps{Store: database, Embedder: restarted})
	if len(restarted.calls) != 1 || len(restarted.calls[0]) != 1 {
		t.Errorf("the restarted process embedded %v, want the one new issue", restarted.calls)
	}
	if got := vectorsByModel(t, database); got[configuredIdentity] != 2 || len(got) != 1 {
		t.Errorf("vectors after the restart = %v, want 2 of %q", got, configuredIdentity)
	}
}

// A holder of the embedding queue's hold whose identity stops being active ends its hold, and a
// live process of the active identity takes it and embeds. Here the holder's server process lapses
// from the registry while its Run loop keeps the hold renewed, as a process whose heartbeats fail
// does, and the other process's identity then becomes active.
func TestAHolderWhoseIdentityIsNoLongerActiveLeavesTheHold(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	second := storetest.SecondProcess(t, database)
	activateTestQueue(t, database)
	first := liveProcess(t, database, configuredIdentity, 2*time.Minute)
	liveProcess(t, database, foreignIdentity, time.Minute)
	liveHolder := func(ctx context.Context) (uuid.UUID, error) {
		var holder uuid.UUID
		err := database.Pool.QueryRow(ctx, `select holder from duty_holds where name = $1 and expires_at > now()`, HoldName).Scan(&holder)
		return holder, err
	}

	ctx, cancel := context.WithCancel(t.Context())
	var running sync.WaitGroup
	defer running.Wait()
	defer cancel()
	formerDeps := Deps{Store: database, Embedder: newPlaceEmbedder(configuredIdentity), Leases: storetest.RawLeases(t, database.Pool)}
	running.Go(func() { Run(ctx, formerDeps) })
	var former uuid.UUID
	testwait.Eventually(t, "the first process to take the queue's hold", func() bool {
		holder, err := liveHolder(t.Context())
		former = holder
		return err == nil
	})

	embedded := make(chan string, 1)
	successor := &oneTextEmbedder{call: func(text string) ([][]float32, error) {
		if holder, err := liveHolder(ctx); err != nil || holder == former {
			if ctx.Err() == nil {
				t.Errorf("the second process embedded with the live hold %v, the former holder's %v: %v", holder, former, err)
			}
			return nil, fmt.Errorf("embedded under the former holder's hold %v: %v", holder, err)
		}
		select {
		case embedded <- text:
		default:
		}
		return fakeVectors(1), nil
	}}
	// The window is queued after the successor's first scan can have run, so it gets the wake the
	// listener would send.
	wake := make(chan struct{}, 1)
	successorDeps := Deps{Store: second, Embedder: successor, Leases: storetest.RawLeases(t, second.Pool), Wake: wake}
	running.Go(func() { Run(ctx, successorDeps) })

	expireProcess(t, database, first)
	testwait.Eventually(t, "the second process's identity to become active", func() bool {
		return activeIdentityRow(t, database) == foreignIdentity
	})
	queueTestWindow(t, database, "succeeded#1", "Waiting for the active identity")
	wake <- struct{}{}
	if got := testwait.Receive(t, "the second process to embed under a hold of its own", embedded); got != "Waiting for the active identity" {
		t.Fatalf("the second process embedded %q", got)
	}
	testwait.Eventually(t, "the second process's vector to be stored", func() bool { return pendingCount(t, database) == 0 })
}

// Two processes whose places differ reserve against the one embeddings_rate_limit row, each with
// its own ceiling: the bucket never refills faster than the larger ceiling, and each waits out
// its debt at its own, so together they never take more than the larger ceiling per minute, and
// neither stops the other. The ceilings are small, so a "minute" of tokens passes in seconds.
//
// Both processes wait out their debts on one fake clock (Deps.Clock), and the window passes on it:
// once both are waiting, the test moves it to the earliest wait armed, and the bucket's own clock,
// PostgreSQL's now(), passes the same span with it, taken back off the row's last_refill_at before
// the move, so the next reservation refills by it. A reservation also refills by what PostgreSQL's
// clock passed on its own while the test ran, so the limit is the larger ceiling's over the window
// and that time, read on the same clock. A limit that reads a clock is allowed here on two
// conditions (dispatch://INFRA-3149/comment/6fbd1944-aff5-4aff-89a3-31349bae75ae), which the test
// keeps: PostgreSQL stamps both ends of that time (emptied, from the update's now(), and the
// read's now()), and the test reads it after both processes stop, so after the last grant.
func TestTwoCeilingsTogetherNeverPassTheLargerOne(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	second := storetest.SecondProcess(t, database)
	ctx := context.Background()
	const (
		smaller = 600  // 10 tokens a second
		larger  = 1200 // 20 tokens a second
		tokens  = 5
		window  = 3 * time.Second
	)
	var emptied time.Time
	if err := database.Pool.QueryRow(ctx,
		`update embeddings_rate_limit set tokens_available = 0, last_refill_at = now() returning last_refill_at`).Scan(&emptied); err != nil {
		t.Fatalf("empty the bucket: %v", err)
	}

	fake := newQueueClock(t, database)
	started := fake.Now()
	taken := make([]int, 2)
	var wg sync.WaitGroup
	for i, side := range []struct {
		database *store.Store
		ceiling  int
	}{{database, smaller}, {second, larger}} {
		wg.Go(func() {
			for {
				reserveTokens(ctx, Deps{Store: side.database, Clock: fake}, tokens, side.ceiling)
				if fake.Now().Sub(started) > window {
					return
				}
				taken[i] += tokens
			}
		})
	}
	stopped := make(chan struct{})
	go func() {
		wg.Wait()
		close(stopped)
	}()
	for fake.Now().Sub(started) <= window {
		next := fake.AwaitArmed(t, "both processes to wait out their debts", 2)[0]
		mustExec(t, database.Pool, `update embeddings_rate_limit set last_refill_at = last_refill_at - make_interval(secs => $1)`,
			next.Sub(fake.Now()).Seconds())
		fake.Set(next)
	}
	// Past the window each process stops once its wait is out, counting nothing more.
	testwait.Until(t, "both processes to stop once the window has passed", func() ([]time.Time, bool) {
		select {
		case <-stopped:
			return nil, true
		default:
		}
		armed := fake.Armed()
		if len(armed) > 0 {
			fake.Set(armed[len(armed)-1])
		}
		return armed, false
	})
	var drifted float64
	if err := database.Pool.QueryRow(ctx, `select extract(epoch from now() - $1::timestamptz)::float8`, emptied).Scan(&drifted); err != nil {
		t.Fatalf("read how far PostgreSQL's clock passed: %v", err)
	}
	elapsed := window.Seconds() + drifted
	total := taken[0] + taken[1]
	// One reservation per process may be in flight at the window's edge.
	if limit := float64(larger)/60*elapsed + 2*tokens; float64(total) > limit {
		t.Errorf("the two processes took %d tokens in %.1fs (%v), want at most %.0f: the larger ceiling's %d a minute", total, elapsed, taken, limit, larger)
	}
	if taken[0] == 0 || taken[1] == 0 {
		t.Errorf("tokens taken = %v, want each process to take some", taken)
	}
}
