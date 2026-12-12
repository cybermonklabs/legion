//go:build testhooks

package graphcensus

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// censusLockOff is the negative control of the tests that hold a census and the drop of
// document_block_texts to one order: a census then takes no lock of the block history
// (censusHooks' lockOff), and each of those tests must fail.
var censusLockOff = flag.Bool("census-lock-off", false,
	"take the census of the block-history tests without its lock of the block history, which they must fail under")

// blockSpansMigration is the migration that makes document_block_history and document_block_spans.
const blockSpansMigration = 20261202155452

// openBeforeTheBlockSpans is a store on a new database migrated through the migration before
// blockSpansMigration alone: the schema a release before the block-text rule leaves, where
// document_block_texts holds the block history and no view reads it.
func openBeforeTheBlockSpans(t *testing.T) *store.Store {
	t.Helper()
	var before int
	if err := storetest.Open(t).Pool.QueryRow(context.Background(),
		`select max(version) from schema_migrations where version < $1`, blockSpansMigration).Scan(&before); err != nil {
		t.Fatalf("read the migration before %d: %v", blockSpansMigration, err)
	}
	return storetest.OpenFrom(t, fmt.Sprintf("this tree's runner through %d, before the block spans", before), func(databaseURL string) error {
		ctx := context.Background()
		database, err := store.Open(ctx, databaseURL)
		if err != nil {
			return fmt.Errorf("open the database: %w", err)
		}
		defer database.Pool.Close()
		return database.MigrateThrough(ctx, before)
	})
}

// dropWaits reports whether a transaction of database that takes the lock the drop of table
// takes, access exclusive, has to wait for it: it gives the lock 200 ms and rolls back either way.
func dropWaits(ctx context.Context, database *store.Store, table string) (bool, error) {
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, `set local lock_timeout = '200ms'`); err != nil {
		return false, err
	}
	_, err = tx.Exec(ctx, `lock table `+table+` in access exclusive mode`)
	var refused *pgconn.PgError
	if errors.As(err, &refused) && refused.Code == "55P03" {
		return true, nil
	}
	return false, err
}

// A census holds the relation its block history is read from, and through a view the table under
// it, in access share mode from before its snapshot is taken until it ends, so the migration that
// drops document_block_texts waits for it: at the census's own hook, right after the look-up of
// the store whose first select takes its snapshot, its session holds that lock on each relation,
// and a transaction that asks for the table as a drop does waits. Once the census ends the same
// transaction is given the table at once. It holds for a database the block spans migration has
// reached, where the census reads the view, and for one it has not, where it reads the table.
//
// Negative control: -census-lock-off takes the census without its lock, and both rows fail.
//
// Not parallel: a census with its sizing installs the store's block schema in the process
// (installStoreBlockSchema), so this test must not run beside another test, and a test that does
// not call t.Parallel ends before Go starts the package's parallel tests.
func TestTheCensusLocksTheBlockHistoryBeforeItsSnapshot(t *testing.T) {
	for _, c := range []struct {
		name   string
		open   func(*testing.T) *store.Store
		locked []string
	}{
		{"after the block spans migration", func(t *testing.T) *store.Store { return storetest.Open(t) }, []string{blockHistoryView, blockTextsTable}},
		{"before the block spans migration", openBeforeTheBlockSpans, []string{blockTextsTable}},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx := context.Background()
			database := c.open(t)
			var held []string
			waited, ran := false, 0
			_, err := storeCensus(ctx, database.Pool.Config().ConnString(), true, nil, censusHooks{
				lockOff: *censusLockOff,
				afterCensusSnapshot: func(ctx context.Context) error {
					ran++
					rows, err := database.Pool.Query(ctx, `
						select c.relname::text
						from pg_locks l
						join pg_stat_activity a on a.pid = l.pid
						join pg_class c on c.oid = l.relation
						where a.application_name = $1 and a.datname = current_database()
						  and l.locktype = 'relation' and l.mode = 'AccessShareLock' and l.granted
						  and c.relname = any($2)
						order by 1`, applicationName, []string{blockHistoryView, blockTextsTable})
					if err != nil {
						return err
					}
					if held, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
						return err
					}
					waited, err = dropWaits(ctx, database, blockTextsTable)
					return err
				},
			})
			if err != nil {
				t.Fatalf("take the census: %v", err)
			}
			if ran != 1 {
				t.Fatalf("the census ran its hook after its snapshot %d times, want once", ran)
			}
			if !slices.Equal(held, c.locked) {
				t.Errorf("right after its snapshot the census holds an access share lock on %q, want on %q", held, c.locked)
			}
			if !waited {
				t.Errorf("a transaction that asks for %s as its drop does was given it while the census ran, want it to wait for the census", blockTextsTable)
			}
			if waits, err := dropWaits(ctx, database, blockTextsTable); err != nil || waits {
				t.Errorf("once the census ended, a transaction that asks for %s as its drop does waits=%t (%v), want it given the table", blockTextsTable, waits, err)
			}
		})
	}
}

// A census that looks up the block history on a database the block spans migration has not
// reached names document_block_texts. Where every migration through the contract ones then
// commits before the census locks that table, the lock finds no such table, and the census begins
// again from its look-up, once: it finds the view, locks it, and reads the sizing through it. The
// test commits them from the census's own hook between the look-up and the lock - this tree's
// pending migrations, a copy of the rows into document_block_spans with the copy's row marked
// done, and the contract migrations (refstest.ApplyContract) - over a seeded history
// (seedSizedHistory), and holds every term of the sizing to what a census of the same database
// read before any of that, from the table.
func TestACensusBeginsAgainWhereTheContractCommittedBeforeItsLock(t *testing.T) {
	ctx := context.Background()
	database := openBeforeTheBlockSpans(t)
	seedSizedHistory(t, database)
	before := sizedTerms(t, sizingCensus(t, database))
	if before["block"].writes == 0 || before["block_restored"].writes == 0 || before["block_gone"].writes == 0 {
		t.Fatalf("the sizing of the seeded history reads %+v, want a first text, a restored one and a deletion among its block terms", before)
	}
	lookups := 0
	report, err := storeCensus(ctx, database.Pool.Config().ConnString(), true, nil, censusHooks{
		lockOff: *censusLockOff,
		afterHistoryLookup: func(ctx context.Context) error {
			lookups++
			if lookups > 1 {
				return nil
			}
			if err := database.Migrate(ctx); err != nil {
				return err
			}
			if _, err := database.Pool.Exec(ctx, `
				insert into document_block_spans (artifact_id, block_id, version, text)
				select artifact_id, block_id, version, text from document_block_texts;
				update document_block_spans_copy set sweeping = false, copied_at = now(), verified_at = now();
			`); err != nil {
				return err
			}
			refstest.ApplyContract(t, database.Pool)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("take the census over the contract migrations: %v", err)
	}
	if lookups != 2 {
		t.Fatalf("the census looked the block history up %d times, want twice: once before the contract migrations and once after its lock found no table", lookups)
	}
	var printed bytes.Buffer
	report.Write(&printed)
	if after := sizedTerms(t, printed.String()); fmt.Sprint(after) != fmt.Sprint(before) {
		t.Errorf("after the contract migrations the sizing reads %+v, want what it read from the table before them, %+v", after, before)
	}
}

// A census begins again from its look-up once and no more: where the relation it then names is
// gone too before its second lock, it ends with that lock's error, undefined_table. The test
// drops, from the census's hook between each look-up and its lock, the relation the look-up
// found: the view first, then the table.
func TestACensusThatFindsNoBlockHistoryTwiceEndsWithTheLocksError(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	lookups := 0
	_, err := storeCensus(ctx, database.Pool.Config().ConnString(), true, nil, censusHooks{
		afterHistoryLookup: func(ctx context.Context) error {
			lookups++
			drop := `drop view ` + blockHistoryView
			if lookups > 1 {
				drop = `drop table ` + blockTextsTable + ` cascade`
			}
			_, err := database.Pool.Exec(ctx, drop)
			return err
		},
	})
	var refused *pgconn.PgError
	if !errors.As(err, &refused) || refused.Code != "42P01" {
		t.Fatalf("the census ended with %v, want the undefined_table of its second lock", err)
	}
	if lookups != 2 {
		t.Fatalf("the census looked the block history up %d times, want twice", lookups)
	}
}
