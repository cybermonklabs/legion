//go:build testhooks

package store

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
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

func holdKeyFillAtItsFirstBatch(t *testing.T, store *Store, classes RowSecurityList, table string) heldKeyFill {
	t.Helper()
	return holdKeyFillOf(t, store, classes, slices.DeleteFunc(classes.keyFills(), func(fill keyFill) bool { return fill.table != table }))
}

func holdKeyFillOf(t *testing.T, store *Store, classes RowSecurityList, fills []keyFill) heldKeyFill {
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
	go func() { held.ended <- filling.fillKeys(context.Background(), discardLog, classes, fills) }()
	testwait.Receive(t, "the key fill of "+fills[0].table+" to reach its first batch", walks)
	return held
}

func retireUnderAWaitingBatchOfEachTable(t *testing.T, store *Store) {
	t.Helper()
	leaveOnlyTheirKeyFills(t, store)
	fills := map[string]heldKeyFill{}
	for _, table := range keyedUpkeepTables {
		fills[table] = holdKeyFillAtItsFirstBatch(t, store, RowSecurityClasses, table)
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

const searchItemsUnkeyedVersion = 20270102084000

func openStoreBeforeSearchItemsAreUnkeyed(t *testing.T) *Store {
	t.Helper()
	const (
		id    = "'7d000000-0000-4000-8000-000000000001'"
		carol = `'{"kind":"user","id":"carol"}'`
	)
	store := openMigratedTestStore(t, migrationBefore(t, searchItemsUnkeyedVersion))
	seedContentProjects(t, store)
	messagesAlone(t, store)
	for _, statement := range []string{
		`insert into artifacts (id, project_key, slug, name, kind, created_by) values (` + id + `, 'SEEDA', 'words', 'words', 'doc', ` + carol + `)`,
		`insert into comments (id, issue_key, author, body) values (` + id + `, 'KEYCASE-1', ` + carol + `, 'words')`,
		`insert into asks (id, issue_key, author, question) values (` + id + `, 'KEYCASE-1', ` + carol + `, 'words?')`,
		`insert into messages (id, issue_key, author, body) values (` + id + `, 'KEYCASE-1', ` + carol + `, 'words')`,
	} {
		contentExec(t, store, statement)
	}
	stripRowSecurityProtection(t, store, []string{"artifacts", "asks", "comments", "messages"})
	if err := pgx.BeginFunc(t.Context(), store.Pool, func(tx pgx.Tx) error {
		return inReplicaRole(t.Context(), tx, `insert into search_items (kind, id, project_key, written_at, node_kind, node_id, text, search)
			select kind, id, 'SEEDA', now(), kind, id, 'words', ''
			from (values ('issue', 'KEYCASE-1'), ('document', `+id+`), ('comment', `+id+`), ('ask', `+id+`), ('message', `+id+`)) item(kind, id)`)
	}); err != nil {
		t.Fatal(err)
	}
	return store
}

// TestTheKeyFillWritesNoSearchItemOnceTheTableHasLeftIt: a server of the release before runs until this one has taken its
// place, and its key fill still has the step of search_items. The mark by hand ends that step ahead of the migration.
func TestTheKeyFillWritesNoSearchItemOnceTheTableHasLeftIt(t *testing.T) {
	t.Parallel()
	older := leftThrough(RowSecurityClasses, "")
	fillAsBefore := func(t *testing.T, store *Store) {
		t.Helper()
		if err := store.fillKeys(t.Context(), discardLog, older, older.keyFills()); err != nil {
			t.Fatalf("the key fill of the release before: %v", err)
		}
	}
	for stands, reach := range map[string]func(*testing.T, *Store) heldKeyFill{
		"before the fill": func(*testing.T, *Store) heldKeyFill { return heldKeyFill{} },
		"before the fill, with the step marked by hand": func(t *testing.T, store *Store) heldKeyFill {
			contentExec(t, store, `insert into key_fills (table_name, done_at) values ('search_items', now())`)
			return heldKeyFill{}
		},
		"in the step": func(t *testing.T, store *Store) heldKeyFill {
			return holdKeyFillAtItsFirstBatch(t, store, older, "search_items")
		},
		"after the fill": func(t *testing.T, store *Store) heldKeyFill {
			fillAsBefore(t, store)
			contentWant(t, store, `select count(*)::text from search_items where subject_project = 'SEEDA'`, "5")
			return heldKeyFill{}
		},
	} {
		for server, fill := range map[string]func(*testing.T, *Store){
			"this release":       func(*testing.T, *Store) {},
			"the release before": fillAsBefore,
		} {
			t.Run(stands+", filled by "+server, func(t *testing.T) {
				t.Parallel()
				store := openStoreBeforeSearchItemsAreUnkeyed(t)
				held := reach(t, store)
				items := func() string {
					return readText(t, store, `select string_agg(concat_ws(' ', kind, id, ctid, xmin), ', ' order by kind, id) from search_items`)
				}
				before := items()
				migrateAbove(t, store, migrationBefore(t, searchItemsUnkeyedVersion), latestVersion)
				if held.release != nil {
					held.release()
					if err := testwait.Receive(t, "the step of search_items", held.ended); err != nil {
						t.Fatalf("the step of search_items that the migration met: %v", err)
					}
				}
				fill(t, store)
				requireKeyFillEnds(t, store)
				for _, table := range []string{"artifacts", "asks", "comments", "messages"} {
					requireFilled(t, store, table, 1)
				}
				facts.LoadHandWrittenRows(t, store.Pool)
				changeRow(t, store, `update artifacts set project_key = 'SEEDB'`)
				facts.ExecItems(t, store.Pool, `update comments set issue_key = 'KEYCASE-2'`)
				facts.ExecItems(t, store.Pool, `update asks set issue_key = 'KEYCASE-2'`)
				changeRow(t, store, `update messages set issue_key = 'KEYCASE-2'`)
				if after := items(); after != before {
					t.Errorf("the rows of search_items were %s and are %s, want none written", before, after)
				}
			})
		}
	}
}
