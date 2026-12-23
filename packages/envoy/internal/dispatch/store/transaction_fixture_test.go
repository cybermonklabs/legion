package store

import (
	"context"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/longtx"
)

// A transaction fixture held past a test store's explicit 4 s whole-transaction timeout lifts it
// for its own transaction alone: a fixture opened with Pool.Begin, a statement sent alone and a
// copy each hold 4.5 s on connections whose sessions carry transaction_timeout=4s and commit,
// while a plain statement of 4.5 s on the same pool is still ended at 4 s and the setting reads
// 4s after them. The serving process does not install this timeout.
func TestATransactionFixtureLiftsOnlyItsOwnTransactionsDeadline(t *testing.T) {
	t.Parallel()
	bounded, err := url.Parse(watchedDatabase(t))
	if err != nil {
		t.Fatal(err)
	}
	query := bounded.Query()
	query.Set("transaction_timeout", "4s")
	bounded.RawQuery = query.Encode()
	store, log := openWatched(t, bounded.String(), false)
	ctx := context.Background()
	var setting string
	if err := store.Pool.QueryRow(ctx, `select current_setting('transaction_timeout')`).Scan(&setting); err != nil || setting != "4s" {
		t.Fatalf("the sessions' transaction_timeout reads %q (%v), want 4s", setting, err)
	}
	var ran sync.WaitGroup
	for _, way := range []string{"pool-begin", "exec", "copy"} {
		ran.Go(func() {
			if _, err := store.Pool.RunTransactionFixture(ctx, TransactionFixture{Way: way, Hold: 4500 * time.Millisecond}); err != nil {
				t.Errorf("%s held 4.5 s with its deadline lifted: %v", way, err)
			}
		})
	}
	ran.Wait()
	var ended *pgconn.PgError
	if _, err := store.Pool.Exec(ctx, `select pg_sleep(4.5)`); !errors.As(err, &ended) || ended.Code != "25P04" {
		t.Errorf("a plain statement of 4.5 s after the fixtures: %v, want the server's transaction timeout (25P04)", err)
	}
	if err := store.Pool.QueryRow(ctx, `select current_setting('transaction_timeout')`).Scan(&setting); err != nil || setting != "4s" {
		t.Errorf("after the fixtures the sessions' transaction_timeout reads %q (%v), want 4s", setting, err)
	}
	if lines := readLines(t, log.text.String(), time.Time{}, endOfTime); len(lines) > 0 {
		t.Errorf("fixtures of 4.5 s logged %+v", lines)
	}
}

// A transaction fixture answers the identity the database gives its transaction, read from inside
// it, and the transaction log names that transaction by the same identity, with the fixture's own
// function first in its path. A way the fixtures do not know, and a store no watch follows, are
// refused.
func TestATransactionFixtureNamesItsWayAndTheTransactionItRan(t *testing.T) {
	t.Parallel()
	database := watchedDatabase(t)
	store, log := openWatched(t, database, false)
	ctx := context.Background()
	functions := map[string]string{"pool-begin": "fixtureBeginOnPool", "query": "fixtureQueryAlone", "room-appends": "fixtureQueueBeginOnRoomAppends"}
	results := map[string]TransactionFixtureResult{}
	var mu sync.Mutex
	var ran sync.WaitGroup
	for way := range functions {
		ran.Go(func() {
			result, err := store.Pool.RunTransactionFixture(ctx, TransactionFixture{Way: way, Hold: pastThresholdHold})
			if err != nil {
				t.Errorf("%s: %v", way, err)
			}
			mu.Lock()
			results[way] = result
			mu.Unlock()
		})
	}
	ran.Wait()
	lines := readLines(t, log.text.String(), time.Time{}, endOfTime)
	for way, function := range functions {
		result := results[way]
		if len(result.Transactions) != 1 || result.Transactions[0].PID <= 0 || result.Transactions[0].VXID == "" {
			t.Errorf("%s answered %+v, want one transaction's identity", way, result)
			continue
		}
		identity := result.Transactions[0]
		var named []longtx.Line
		for _, line := range lines {
			if line.Tx == identity.Tx {
				named = append(named, line)
			}
		}
		if len(named) != 2 || named[0].Kind != longtx.OpenLine || named[1].Kind != longtx.EndLine {
			t.Errorf("%s: the log names its transaction %s in %+v, want its open and end lines", way, identity.Tx, named)
			continue
		}
		for _, line := range named {
			if want := "dispatch/store." + function + " transaction_fixture.go:"; !strings.HasPrefix(line.Path, want) || line.PID != identity.PID || line.VXID != identity.VXID {
				t.Errorf("%s: line %+v, want the path to start %q and pid %d vxid %s", way, line, want, identity.PID, identity.VXID)
			}
		}
	}
	if _, err := store.Pool.RunTransactionFixture(ctx, TransactionFixture{Way: "no-such-way", Hold: time.Second}); !errors.Is(err, ErrUnknownTransactionFixture) {
		t.Errorf("an unknown way: %v, want ErrUnknownTransactionFixture", err)
	}
	plain, err := Open(ctx, database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(plain.Pool.Close)
	if _, err := plain.Pool.RunTransactionFixture(ctx, TransactionFixture{Way: "pool-begin", Hold: time.Second}); err == nil {
		t.Error("Open's store ran a transaction fixture, which only a serving process's store runs")
	}
}

// A transaction fixture's transactions are the test's, no write of the request that asked for
// them: each way that begins on a pool of the store, under a caller's context that carries a commit
// step in each slot, as a keyed request's carries its mark of its key (api's
// markRequestKeyCommitted), commits its transaction and takes neither step.
func TestATransactionFixtureTakesNoCommitStepOfItsCaller(t *testing.T) {
	t.Parallel()
	store, _ := openWatched(t, watchedDatabase(t), false)
	for _, way := range []string{"pool-begin", "pool-begin-tx", "migration-runner", "outbox", "text-trees", "observer-held"} {
		ctx, took := callerSteps(t.Context())
		result, err := store.Pool.RunTransactionFixture(ctx, TransactionFixture{Way: way, Hold: 10 * time.Millisecond, Keep: 10 * time.Millisecond})
		if err != nil || len(result.Transactions) != 1 {
			t.Errorf("%s answered %+v, %v; want one transaction it committed", way, result, err)
		}
		if ran := took(); len(ran) > 0 {
			t.Errorf("%s took its caller's commit steps %q, want none", way, ran)
		}
	}
}

// With the evidence threshold at 2.5 s, a transaction fixture held 3 s has one evidence record,
// under the identity the fixture read from inside its transaction: its tx, pid, backend_start and
// vxid are the fixture's, its path and its initiating_path name the fixture's own function first,
// and the transaction log's reader reads nothing of it.
func TestAFixtureHeldPastTheEvidenceThresholdHasItsEvidenceUnderTheIdentityItRead(t *testing.T) {
	t.Parallel()
	const threshold = 2500 * time.Millisecond
	store, log := openWatched(t, watchedDatabase(t), false, WithTransactionEvidenceAfter(threshold))
	ctx := context.Background()
	functions := map[string]string{"pool-begin": "fixtureBeginOnPool", "query": "fixtureQueryAlone", "room-appends": "fixtureQueueBeginOnRoomAppends"}
	results := map[string]TransactionFixtureResult{}
	var mu sync.Mutex
	var ran sync.WaitGroup
	for way := range functions {
		ran.Go(func() {
			result, err := store.Pool.RunTransactionFixture(ctx, TransactionFixture{Way: way, Hold: 3 * time.Second})
			if err != nil {
				t.Errorf("%s: %v", way, err)
			}
			mu.Lock()
			results[way] = result
			mu.Unlock()
		})
	}
	ran.Wait()
	if lines := readLines(t, log.text.String(), time.Time{}, endOfTime); len(lines) > 0 {
		t.Errorf("fixtures of 3 s logged %+v", lines)
	}
	evidence := evidenceEntries(t, log.text.String())
	if len(evidence) != len(functions) {
		t.Errorf("%d evidence records %+v, want one for each of the %d fixtures", len(evidence), evidence, len(functions))
	}
	for way, function := range functions {
		result := results[way]
		if len(result.Transactions) != 1 {
			t.Errorf("%s answered %+v, want one transaction's identity", way, result)
			continue
		}
		identity := result.Transactions[0]
		var named []longtx.Entry
		for _, entry := range evidence {
			if entry.Attributes[longtx.TxKey] == identity.Tx {
				named = append(named, entry)
			}
		}
		if len(named) != 1 {
			t.Errorf("%s: the evidence records name its transaction %s in %+v, want one", way, identity.Tx, named)
			continue
		}
		attributes := named[0].Attributes
		started, err := time.Parse(time.RFC3339Nano, attributes[longtx.BackendStartKey])
		if attributes[longtx.PIDKey] != strconv.Itoa(identity.PID) || err != nil || !started.Equal(identity.BackendStart) || attributes[longtx.VXIDKey] != identity.VXID {
			t.Errorf("%s: the evidence record names pid %s, backend_start %s and vxid %s, want the fixture's %d, %s and %s", way,
				attributes[longtx.PIDKey], attributes[longtx.BackendStartKey], attributes[longtx.VXIDKey], identity.PID, stamp(identity.BackendStart), identity.VXID)
		}
		if !strings.HasPrefix(attributes[longtx.PathKey], "dispatch/store."+function+" transaction_fixture.go:") ||
			!strings.HasPrefix(attributes[longtx.InitiatingPathKey], "dispatch/store."+function+" < ") {
			t.Errorf("%s: path %q and initiating_path %q, want each to start with %s", way, attributes[longtx.PathKey], attributes[longtx.InitiatingPathKey], function)
		}
		for _, fault := range evidenceFaults(named[0], threshold) {
			t.Errorf("%s: %s", way, fault)
		}
	}
}

// The own-read fixture keeps the observer's statement deadline before, during and after its
// controlled transaction. A real timed-out probe precedes an idle explicit transaction, whose
// transaction deadline alone is lifted and whose watch emits own-read coverage.
func TestTheObserverFixtureKeepsStatementBoundsWhileHoldingATransaction(t *testing.T) {
	t.Parallel()
	bounded, err := url.Parse(watchedDatabase(t))
	if err != nil {
		t.Fatal(err)
	}
	query := bounded.Query()
	query.Set("transaction_timeout", "4s")
	bounded.RawQuery = query.Encode()
	store, log := openWatched(t, bounded.String(), false)
	ctx := context.Background()
	started := time.Now()
	result, err := store.Pool.RunTransactionFixture(ctx, TransactionFixture{Way: "observer-own-read", Hold: 4800 * time.Millisecond})
	if err != nil || result.ProbeCode != "57014" || len(result.Transactions) != 1 {
		t.Fatalf("the observer fixture: result %+v, error %v; want its timed-out probe and one transaction identity", result, err)
	}
	if elapsed := time.Since(started); elapsed < 4800*time.Millisecond {
		t.Errorf("the observer fixture returned after %s, before its controlled hold", elapsed)
	}
	var statement, transaction string
	if err := store.Pool.observer.QueryRow(ctx,
		`select current_setting('statement_timeout'), current_setting('transaction_timeout')`).Scan(&statement, &transaction); err != nil {
		t.Fatal(err)
	}
	if statement != "1s" || transaction != "4s" {
		t.Errorf("after the fixture: statement_timeout=%q transaction_timeout=%q, want 1s and 4s", statement, transaction)
	}
	var refused *pgconn.PgError
	if _, err := store.Pool.observer.Exec(ctx, `select pg_sleep(1.5)`); !errors.As(err, &refused) || refused.Code != "57014" {
		t.Errorf("a statement after the idle transaction: %v, want statement timeout (57014)", err)
	}
	lines := readLines(t, log.text.String(), time.Time{}, endOfTime)
	if len(lines) != 1 || lines[0].Kind != longtx.CoverageLine || lines[0].Reason != longtx.ReasonOwnRead ||
		lines[0].PID != result.Transactions[0].PID {
		t.Errorf("the observer fixture's records: %+v, want its own-read coverage on its own backend", lines)
	}
}
