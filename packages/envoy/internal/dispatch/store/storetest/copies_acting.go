package storetest

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// INFRA-7591's R1 copies onto each row of its class the project its row-security rule reads, and
// those copies act only while no build without the change serves (plan P13): a database this
// tree's runner migrates holds migration 20261206171402's literal rows, writing and reading false,
// with the mark stamped at the migration's now(), so no trigger sets a copy, no policy reads one,
// and a full pass of the fill waits one store.OwnerLockMarkWindow, an hour, before it starts. A
// deployment stands with the copies acting once its first full pass has ended. The functions here
// bring a test's own database to that state, as plan section 12's one setup gives it, and take it
// back out of it for a fixture that writes what the copies refuse.

// openCopiesOffKey is the key of the template OpenCopiesOff clones.
const openCopiesOffKey = "this tree's runner, with no pass of R1's fill (storetest.OpenCopiesOff)"

// markAged is how far past store.OwnerLockMarkWindow AgeRuleProjectMark writes the mark back, so a
// read a moment later still finds it older than the window.
const markAged = time.Minute

// OpenCopiesOff is Open for the tests whose subject is R1's switch or its fill: a store on a new
// database this tree's runner migrated whole, on which no pass of the fill ran, so writing and
// reading are false and the mark stands as the migration stamped it, younger than
// store.OwnerLockMarkWindow. A test that needs a pass to start calls AgeRuleProjectMark first.
func OpenCopiesOff(t testing.TB) *store.Store {
	t.Helper()
	return OpenFrom(t, openCopiesOffKey, func(databaseURL string) error {
		return throughStore(databaseURL, migrateCopiesOff)
	})
}

// AgeRuleProjectMark writes, as the owner, the mark's seen_at back past store.OwnerLockMarkWindow,
// under the gate shared (store.RuleProjectGateNamespace, store.RuleProjectGateKey), which every
// path that writes the mark takes before it: so store.EarlierRuleProjectWriter, which reads an
// earlier build while the mark is younger than that window, answers false where no live row of
// an earlier build is in the registry, and a full pass of the fill can start without the test
// waiting an hour on a clock.
func AgeRuleProjectMark(ctx context.Context, database *store.Store) error {
	return pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select pg_catalog.pg_advisory_xact_lock_shared($1, $2)`, store.RuleProjectGateNamespace, store.RuleProjectGateKey); err != nil {
			return fmt.Errorf("take the gate of R1's copies to age the mark: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			update public.rule_project_earlier_mark
			set seen_at = least(seen_at, pg_catalog.now() - pg_catalog.make_interval(secs => $1))
			where singleton`, (store.OwnerLockMarkWindow + markAged).Seconds()); err != nil {
			return fmt.Errorf("age the mark of an earlier build's arrival: %w", err)
		}
		return nil
	})
}

// MakeCopiesActing brings database to R1's copies acting, the state a deployment stands in once
// its first full pass has ended (plan section 12's one setup), in four steps: it reads that no
// server_processes row of an earlier build is live (store.EarlierRuleProjectProcessLive, the
// registry's half of store.EarlierRuleProjectWriter, which answers false on a database this tree's
// runner migrated and on a restored copy of production, whose heartbeats are older than its
// window); ages the mark (AgeRuleProjectMark); runs pass to its end, database.FillRuleProjects
// where pass is nil, whose own gate is the production one; and reads that reading is then true.
// It answers an error where any step fails. It takes a context and answers an error, so a
// template's build and a TestMain can call it before any test runs; CopiesActing is its form for
// a test.
func MakeCopiesActing(ctx context.Context, database *store.Store, pass func(context.Context) error) error {
	live, err := store.EarlierRuleProjectProcessLive(ctx, database.Pool)
	if err != nil {
		return err
	}
	if live {
		return errors.New("storetest: a process of a build without R1's copies is live in server_processes (rule_project_writer 0, heartbeat within store.OwnerLockLegacyWindow), so no pass of the fill turns the copies on")
	}
	if err := AgeRuleProjectMark(ctx, database); err != nil {
		return err
	}
	if pass == nil {
		pass = func(ctx context.Context) error {
			_, err := database.FillRuleProjects(ctx)
			return err
		}
	}
	if err := pass(ctx); err != nil {
		return fmt.Errorf("storetest: run the pass of R1's fill that turns the copies on: %w", err)
	}
	var reading bool
	if err := database.Pool.QueryRow(ctx, `select reading from public.rule_project_reading where singleton`).Scan(&reading); err != nil {
		return fmt.Errorf("storetest: read whether R1's copies are read: %w", err)
	}
	if !reading {
		return errors.New("storetest: the pass of R1's fill ended and reading is still false, so the copies do not act")
	}
	return nil
}

// CopiesActing is MakeCopiesActing for a test: it fails t on MakeCopiesActing's error.
func CopiesActing(t testing.TB, database *store.Store) {
	t.Helper()
	if err := MakeCopiesActing(context.Background(), database, nil); err != nil {
		t.Fatal(err)
	}
}

// WithCopiesOff runs write, a fixture's write that R1's copies refuse while they act (plan
// section 12: a delete, a clear or a move of the project of a graph node that holds one, or of its
// identity, which P12's trigger answers with 0A000 while writing is on), with the copies off, and
// then brings them back on. In one transaction it takes the gate exclusively, then the mark's row
// and then the reading row, in P13's order, as the browser suite's reset does
// (packages/dispatch/e2e/seed.ts): it turns writing and reading off and moves generation, runs
// write, and commits. It then calls MakeCopiesActing, whose pass is the full pass R1 runs at each
// start of the copies, so every row the write left without its copy, or with a copy the write made
// stale, is filled before the test reads it. It fails t where any step fails. No server statement
// makes these writes; the refusal stays in every path that is not a test's.
func WithCopiesOff(t testing.TB, database *store.Store, write func(ctx context.Context, tx pgx.Tx) error) {
	t.Helper()
	ctx := context.Background()
	err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select pg_catalog.pg_advisory_xact_lock($1, $2)`, store.RuleProjectGateNamespace, store.RuleProjectGateKey); err != nil {
			return fmt.Errorf("take the gate of R1's copies: %w", err)
		}
		if _, err := tx.Exec(ctx, `update public.rule_project_earlier_mark set writing = false, generation = generation + 1 where singleton`); err != nil {
			return fmt.Errorf("turn writing off: %w", err)
		}
		if _, err := tx.Exec(ctx, `update public.rule_project_reading set reading = false where singleton`); err != nil {
			return fmt.Errorf("turn reading off: %w", err)
		}
		return write(ctx, tx)
	})
	if err != nil {
		t.Fatalf("storetest: write with R1's copies off: %v", err)
	}
	CopiesActing(t, database)
}
