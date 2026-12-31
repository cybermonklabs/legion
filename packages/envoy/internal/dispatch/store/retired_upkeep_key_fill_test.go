package store

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

var keyedUpkeepTables = []string{"search_coverage_issues", "embedding_issue_sources"}

func leaveOnlyTheirKeyFills(t *testing.T, store *Store) {
	t.Helper()
	if err := store.NameKeyFillSteps(t.Context()); err != nil {
		t.Fatal(err)
	}
	switchExec(t, store.Pool, `update key_fills set started_at = now(), done_at = now() where table_name <> all($1)`, keyedUpkeepTables)
}

func retireAll(t *testing.T, store *Store) {
	t.Helper()
	if _, err := store.RetireSearchUpkeep(t.Context()); err != nil {
		t.Fatalf("RetireSearchUpkeep: %v", err)
	}
}

func requireKeyFillEnds(t *testing.T, store *Store) {
	t.Helper()
	if err := store.FillKeys(t.Context(), discardLog); err != nil {
		t.Fatalf("the key fill beside the retirement: %v", err)
	}
	if done, err := store.KeyFillsDone(t.Context()); err != nil || !done {
		left, _ := keyFillsLeft(t.Context(), store.Pool)
		t.Fatalf("KeyFillsDone = %t, %v, with %q left; want true", done, err, left)
	}
}

type heldKeyFill struct {
	release func()
	ended   chan error
}

func holdKeyFillAtItsFirstBatch(t *testing.T, store *Store, table string) heldKeyFill {
	t.Helper()
	walks, released := make(chan struct{}), make(chan struct{})
	held := heldKeyFill{sync.OnceFunc(func() { close(released) }), make(chan error, 1)}
	var first sync.Once
	filling := owedStoreAtBoundary(t, store, statementTracer(func(sql string) {
		if strings.HasPrefix(strings.ToLower(sql), "begin") {
			first.Do(func() {
				close(walks)
				<-released
			})
		}
	}))
	t.Cleanup(held.release)
	fills := slices.DeleteFunc(rowSecurityKeyFills(), func(fill keyFill) bool { return fill.table != table })
	go func() { held.ended <- filling.fillKeys(context.Background(), discardLog, RowSecurityClasses, fills) }()
	testwait.Receive(t, "the key fill of "+table+" to reach its first batch", walks)
	return held
}

func retireUnderAWaitingBatchOfEachTable(t *testing.T, store *Store) {
	t.Helper()
	leaveOnlyTheirKeyFills(t, store)
	fills := map[string]heldKeyFill{}
	for _, table := range keyedUpkeepTables {
		fills[table] = holdKeyFillAtItsFirstBatch(t, store, table)
	}
	store.retirementHooks.beforeCommit = func(_ context.Context, name string) {
		for table, fill := range fills {
			if !strings.HasPrefix(name, "public."+table) {
				continue
			}
			fill.release()
			testwait.Eventually(t, "a batch of the key fill to wait for "+table, func() bool {
				return readText(t, store, `select exists (select from pg_catalog.pg_locks
					where database = (select oid from pg_catalog.pg_database where datname = current_database())
					  and relation = to_regclass('public.`+table+`') and not granted)::text`) == "true"
			})
		}
	}
	retireAll(t, store)
	for table, fill := range fills {
		if err := testwait.Receive(t, "the key fill of "+table, fill.ended); err != nil {
			t.Fatalf("the batch that waited while %s was dropped: %v", table, err)
		}
	}
}

func TestTheKeyFillEndsWheneverItsTablesAreRetired(t *testing.T) {
	t.Parallel()
	for name, retire := range map[string]func(*testing.T, *Store){
		"before the fill starts":          retireAll,
		"while a batch waits for a table": retireUnderAWaitingBatchOfEachTable,
		"after the fill has ended": func(t *testing.T, store *Store) {
			leaveOnlyTheirKeyFills(t, store)
			requireKeyFillEnds(t, store)
			retireAll(t, store)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store := openSwitchedStore(t)
			retire(t, store)
			requireKeyFillEnds(t, store)
		})
	}
}

const newestMigrationBesideTheRetirement = 20261230232000

func TestEachLaterMigrationAppliesAfterTheRetirement(t *testing.T) {
	t.Parallel()
	store := openMigratedTestStore(t, newestMigrationBesideTheRetirement)
	switchExec(t, store.Pool, activateUpkeep)
	retireAll(t, store)
	if err := store.Migrate(t.Context()); err != nil {
		t.Fatalf("a migration after %d does not apply to a database that has dropped the older search upkeep, as production has: ask whether an object stands before you name it (README.md, \"Removing the older search upkeep\"): %v",
			newestMigrationBesideTheRetirement, err)
	}
}
