//go:build testhooks

package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const lastRetiredUpkeepIndex = "public.embeddings_dead_model"

var (
	upkeepIndexesInOrder = []string{
		"public.embeddings_pending", "public.embeddings_window_unembedded_since",
		"public.embeddings_window_embedded_since", lastRetiredUpkeepIndex,
	}
	issuesUpkeepTriggers = []string{
		"public.issues.issues_embeddings_enqueue", "public.issues.search_coverage_issues_rows",
		"public.issues.search_coverage_issues_truncate",
	}
)

func upkeepStanding(t *testing.T, store *Store) []string {
	t.Helper()
	standing, err := RetiredUpkeepStanding(context.Background(), store.Pool)
	if err != nil {
		t.Fatal(err)
	}
	return standing
}

func retireOnceFree(t *testing.T, store *Store) ([]string, error) {
	t.Helper()
	var dropped []string
	var err error
	testwait.Until(t, "the retirement's key to be free", func() (error, bool) {
		dropped, err = store.RetireSearchUpkeep(context.Background())
		return err, !errors.Is(err, ErrIndexRetirementHeld)
	})
	return dropped, err
}

func requireRetirementCompletes(t *testing.T, store *Store, want []string) {
	t.Helper()
	dropped, err := retireOnceFree(t, store)
	if err != nil || !slices.Equal(dropped, want) {
		t.Fatalf("the next retirement dropped %q, %v; want %q", dropped, err, want)
	}
	if standing := upkeepStanding(t, store); len(standing) != 0 {
		t.Fatalf("after the retirement %q stand", standing)
	}
}

func TestTheRetirementDropsTheContractsListAndNothingElse(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openSwitchedStore(t)
	before := catalogList(t, ctx, store, contractCatalog)
	if _, err := store.RetireSearchUpkeep(ctx); err != nil {
		t.Fatalf("RetireSearchUpkeep: %v", err)
	}
	after := catalogList(t, ctx, store, contractCatalog)
	want := slices.Clone(droppedObjects)
	for _, trigger := range keptTriggers() {
		want = append(want, "trigger "+trigger.table+"."+trigger.name)
	}
	compareCatalogLists(t, catalogDifference(before, after), want)
	compareCatalogLists(t, catalogDifference(after, before), nil)
	if standing := upkeepStanding(t, store); len(standing) != 0 {
		t.Errorf("RetiredUpkeepStanding answers %q once all of it is dropped", standing)
	}
	if again, err := store.RetireSearchUpkeep(ctx); err != nil || len(again) != 0 {
		t.Errorf("the second retirement dropped %q, %v; want nothing", again, err)
	}
}

func TestTheRetirementDropsNothingFromADatabaseThatIsNotActivated(t *testing.T) {
	t.Parallel()
	const window = `select embeddings_enqueue_window('document_block', 'older#b1', 'A window only embeddings holds', array['b1'])`
	const issue = `select embeddings_enqueue('issue', 'SWIT-1', 'An issue only embeddings holds')`
	const dead = `update embeddings set dead = true, dead_model = 'm'`
	for _, tc := range []struct {
		name   string
		before []string
		want   error
		names  string
	}{
		{name: "nothing written", want: ErrSearchUpkeepNotActivated},
		{name: "a waiting issue", before: []string{issue}, want: ErrSearchUpkeepNotActivated},
		{name: "a waiting window", before: []string{window}, want: ErrOlderUpkeepOwed, names: "document_block older#b1"},
		{name: "a dead window", before: []string{window, dead}, want: ErrOlderUpkeepOwed, names: "document_block older#b1"},
		{name: "a dead issue", before: []string{issue, dead}, want: ErrOlderUpkeepOwed, names: "issue SWIT-1"},
		{name: "an activation that was reset", want: ErrSearchUpkeepNotActivated,
			before: []string{activateUpkeep, `update search_upkeep_state set activated_at = null where id`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store := openTestStore(t)
			for _, statement := range tc.before {
				switchExec(t, store.Pool, statement)
			}
			const rows = `select coalesce(string_agg(e::text, E'\n' order by kind, id), '') from embeddings e`
			standing, held := upkeepStanding(t, store), readText(t, store, rows)
			dropped, err := store.RetireSearchUpkeep(t.Context())
			if !errors.Is(err, tc.want) || len(dropped) != 0 {
				t.Fatalf("RetireSearchUpkeep dropped %q, %v; want nothing and %v", dropped, err, tc.want)
			}
			if tc.names != "" && (!strings.Contains(err.Error(), tc.names) || !strings.Contains(err.Error(), "20261230232000_search_upkeep_switch_functions")) {
				t.Errorf("the refusal %q names neither %s nor the release that settles it", err, tc.names)
			}
			if after := upkeepStanding(t, store); !slices.Equal(after, standing) {
				t.Errorf("after the refusal %q stand, want %q", after, standing)
			}
			if after := readText(t, store, rows); after != held {
				t.Errorf("after the refusal embeddings holds\n%s\nwant\n%s", after, held)
			}
		})
	}
}

func TestEachStepReadsTheActivationAgainUnderItsLock(t *testing.T) {
	t.Parallel()
	store := openSwitchedStore(t)
	standing := upkeepStanding(t, store)
	store.retirementHooks.afterDrop = func(_ context.Context, name string) {
		if name == lastRetiredUpkeepIndex {
			switchExec(t, store.Pool, `update search_upkeep_state set activated_at = null where id`)
		}
	}
	dropped, err := store.RetireSearchUpkeep(t.Context())
	if !errors.Is(err, ErrSearchUpkeepNotActivated) || !slices.Equal(dropped, upkeepIndexesInOrder) {
		t.Fatalf("with the activation reset after the indexes, the retirement dropped %q, %v; want %q and ErrSearchUpkeepNotActivated", dropped, err, upkeepIndexesInOrder)
	}
	if after := upkeepStanding(t, store); !slices.Equal(after, standing[len(dropped):]) {
		t.Errorf("after the reset %q stand, want %q", after, standing[len(dropped):])
	}
}

// An activation holds each of its input tables and then waits for the switch record, which the step has
// locked. A step that also waited for a table would hold up both until PostgreSQL ended one of them.
func TestAStepWaitsForNoTableThatAWaitingActivationHolds(t *testing.T) {
	t.Parallel()
	store := openSwitchedStore(t)
	var activation pgx.Tx
	store.retirementHooks.afterDrop = func(_ context.Context, name string) {
		if name != lastRetiredUpkeepIndex {
			return
		}
		switchExec(t, store.Pool, `update search_upkeep_state set activated_at = null where id`)
		activation = beginSwitchTx(t, store)
		switchExec(t, activation, `lock table issues, artifacts, artifact_versions, embeddings, components, check_results, handoffs in access share mode`)
	}
	if dropped, err := store.RetireSearchUpkeep(t.Context()); !errors.Is(err, ErrSearchUpkeepNotActivated) || !slices.Equal(dropped, upkeepIndexesInOrder) {
		t.Errorf("beside an activation that holds its inputs the retirement dropped %q, %v; want %q and ErrSearchUpkeepNotActivated", dropped, err, upkeepIndexesInOrder)
	}
	switchExec(t, activation, activateUpkeep)
	if err := activation.Commit(t.Context()); err != nil {
		t.Fatalf("commit the activation: %v", err)
	}
	store.retirementHooks.afterDrop = nil
	requireRetirementCompletes(t, store, upkeepStanding(t, store))
}

// PostgreSQL drops an index with a column it reads, under a lock that every read and write of the table
// waits for. A release before this one builds these indexes again, so one can stand after its drop.
func TestTheColumnsWaitForEachIndexThatReadsThem(t *testing.T) {
	t.Parallel()
	store := openSwitchedStore(t)
	store.retirementHooks.afterDrop = func(_ context.Context, name string) {
		if name == "public.artifact_versions.search_coverage_artifact_versions_truncate" {
			for _, index := range retiredUpkeepIndexes() {
				switchExec(t, store.Pool, "create index "+index.name+" on "+index.qualifiedTable()+" "+index.build)
			}
		}
	}
	dropped, err := store.RetireSearchUpkeep(t.Context())
	store.retirementHooks.afterDrop = nil
	if !errors.Is(err, ErrUpkeepRetirementDeferred) || errors.Is(err, ErrUpkeepColumnIndexed) || slices.Contains(dropped, "public.embeddings.dead") {
		t.Fatalf("with the indexes built again after their drop the retirement dropped %q, %v; want a deferral before the columns", dropped, err)
	}
	for _, index := range upkeepIndexesInOrder {
		if !strings.Contains(err.Error(), index) {
			t.Errorf("the deferral %q does not name %s", err, index)
		}
	}
	standing := upkeepStanding(t, store)
	for _, want := range slices.Concat(upkeepIndexesInOrder, []string{"public.embeddings.next_attempt_at", "public.embeddings.dead"}) {
		if !slices.Contains(standing, want) {
			t.Errorf("after the deferral %s is gone; want each index and column to stand", want)
		}
	}
	requireRetirementCompletes(t, store, standing)
}

func TestTheColumnsWaitForAnIndexThatTheRetirementDoesNotDrop(t *testing.T) {
	t.Parallel()
	store := openSwitchedStore(t)
	switchExec(t, store.Pool, "create index by_hand on public.embeddings (kind) where dead")
	dropped, err := store.RetireSearchUpkeep(t.Context())
	if !errors.Is(err, ErrUpkeepRetirementDeferred) || !errors.Is(err, ErrUpkeepColumnIndexed) ||
		!strings.HasSuffix(err.Error(), ": public.by_hand") || slices.Contains(dropped, "public.embeddings.dead") {
		t.Fatalf("with an index of someone else's on a column that goes the retirement dropped %q, %v; want a deferral before the columns that names that index alone", dropped, err)
	}
	standing := upkeepStanding(t, store)
	switchExec(t, store.Pool, "drop index public.by_hand")
	requireRetirementCompletes(t, store, standing)
}

func TestEachStepLocksOneTableUnderTheSwitch(t *testing.T) {
	t.Parallel()
	store := openSwitchedStore(t)
	var locked []string
	store.retirementHooks.beforeCommit = func(_ context.Context, _ string) {
		locked = append(locked, readText(t, store, `
			select coalesce(string_agg(distinct c.relname::text, ',' order by c.relname::text), '')
			from pg_locks l join pg_class c on c.oid = l.relation
			where l.database = (select oid from pg_database where datname = current_database())
			  and l.granted and l.mode in ('ShareRowExclusiveLock', 'ExclusiveLock', 'AccessExclusiveLock')
			  and c.relnamespace = 'public'::regnamespace and c.relkind = 'r'
			  and l.pid in (select pid from pg_locks where granted and mode = 'ExclusiveLock'
				and relation = 'public.search_upkeep_switched'::regclass)`))
	}
	if _, err := store.RetireSearchUpkeep(t.Context()); err != nil {
		t.Fatalf("RetireSearchUpkeep: %v", err)
	}
	want := []string{
		"issues,search_upkeep_switched",
		"artifacts,search_upkeep_switched",
		"artifact_versions,search_upkeep_switched",
		"embeddings,search_upkeep_switched",
		"components,search_upkeep_switched",
		"check_results,search_upkeep_switched",
		"handoffs,search_upkeep_switched",
		"search_upkeep_switched,server_processes",
		"search_coverage_counts,search_upkeep_switched",
		"search_coverage_deltas,search_upkeep_switched",
		"search_coverage_issues,search_upkeep_switched",
		"search_upkeep_switched",
		"embedding_issue_sources,search_upkeep_switched",
	}
	if !slices.Equal(locked, want) {
		t.Errorf("the steps held locks on\n%s\nwant\n%s", strings.Join(locked, "\n"), strings.Join(want, "\n"))
	}
}

func TestTheRetirementResumesAfterEveryPartWhileRequestsWrite(t *testing.T) {
	t.Parallel()
	store := openSwitchedStore(t)
	switchExec(t, store.Pool, `insert into architecture_sources (project_key, id, repo, branch, installation_id, created_by)
		values ('SWIT', 1, 'live/arch', 'main', 1, '{"kind":"system","id":"test"}')`)
	switchExec(t, store.Pool, `insert into architecture_snapshots (id, project_key, commit, files) values (906, 'SWIT', 'c1', '{}')`)
	left := upkeepStanding(t, store)
	calls := 0
	for len(left) != 0 {
		calls++
		ctx, stop := context.WithCancel(t.Context())
		var stopped []string
		stopBefore := func(_ context.Context, name string) {
			stopped = append(stopped, name)
			stop()
		}
		store.retirementHooks = retirementHooks{beforeCheck: stopBefore, beforeCommit: stopBefore}
		dropped, err := store.RetireSearchUpkeep(ctx)
		stop()
		if standing := upkeepStanding(t, store); !slices.Equal(standing, left) {
			t.Fatalf("after a stop before the commit of %q %q stand, want %q", stopped, standing, left)
		}
		if !errors.Is(err, context.Canceled) || len(dropped) != 0 || len(stopped) != 1 {
			t.Fatalf("stopped before the commit of %q, the retirement dropped %q, %v; want one stop, nothing dropped and %v", stopped, dropped, err, context.Canceled)
		}
		ctx, stop = context.WithCancel(t.Context())
		store.retirementHooks = retirementHooks{afterDrop: func(context.Context, string) { stop() }}
		dropped, err = store.RetireSearchUpkeep(ctx)
		stop()
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Fatalf("call %d: %v", calls, err)
		}
		if len(dropped) == 0 || len(dropped) > len(left) || !slices.Equal(dropped, left[:len(dropped)]) {
			t.Fatalf("call %d dropped %q, want the first of %q", calls, dropped, left)
		}
		if last := dropped[len(dropped)-1]; last != stopped[0] {
			t.Fatalf("call %d dropped the part that ends with %s, want the part stopped before, which ends with %s", calls, last, stopped[0])
		}
		left = left[len(dropped):]
		if standing := upkeepStanding(t, store); !slices.Equal(standing, left) {
			t.Fatalf("after call %d %q stand, want %q", calls, standing, left)
		}
		insertSwitchIssue(t, store.Pool, calls, "Written between two parts")
		switchExec(t, store.Pool, `insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
			values ('SWIT-' || $1::int, 'SWIT', 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}')`, calls)
		switchExec(t, store.Pool, `insert into artifact_versions (artifact_id, number, markdown, authors)
			select id, 1, 'A spec', '[]' from artifacts where issue_key = 'SWIT-' || $1::int`, calls)
		window := fmt.Sprintf("part-%d", calls)
		switchExec(t, store.Pool, `select embedding_windows_enqueue('document_block', $1,
			'[{"suffix":"b1","text":"A window between two parts","covers":["b1"]}]')`, window)
		requireSwitchText(t, store.Pool, "the queued window", "A window between two parts",
			`select text_snapshot from embedding_queue where kind = 'document_block' and id = $1 || '#b1'`, window)
		switchExec(t, store.Pool, `insert into embeddings (kind, id, text_snapshot, content_hash) values ('issue', 'SWIT-' || $1::int, 'x', 'x')`, calls)
		switchExec(t, store.Pool, `delete from embeddings where kind = 'issue' and id = 'SWIT-' || $1::int`, calls)
		importer := beginSwitchTx(t, store)
		switchExec(t, importer, `delete from components where project_key = 'SWIT' and source_id = 1`)
		switchExec(t, importer, `insert into components (project_key, id, title, prose, paths, snapshot_id, source_id)
			values ('SWIT', $1, $1, '', '{}', 906, 1)`, window)
		if err := importer.Commit(context.Background()); err != nil {
			t.Fatalf("replace the components after call %d: %v", calls, err)
		}
		switchExec(t, store.Pool, `insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id,
				check_version, check_sha256, role, commit_sha, verdict, actor)
			select issue_key, issue_key, id, 'k1', 1, 'digest', 'tester', repeat('a', 40), 'pass', '{"kind":"user","id":"alice"}'
			from artifacts where issue_key = 'SWIT-' || $1::int`, calls)
		switchExec(t, store.Pool, `insert into handoffs (issue_key, phase, version, body, author)
			select 'SWIT-1', 'implement', coalesce(max(version), 0) + 1, '{}', '{"kind":"user","id":"alice"}'
			from handoffs where issue_key = 'SWIT-1' and phase = 'implement'`)
		requireSwitchText(t, store.Pool, "the component, the check results and the newest handoff", fmt.Sprintf("%s, %d, %d", window, calls, calls),
			`select concat_ws(', ', (select string_agg(id, ' ') from components), (select count(*) from check_results), (select max(version) from handoffs))`)
	}
	if calls != 17 {
		t.Errorf("the retirement took %d parts, want 4 indexes and 13 steps", calls)
	}
}

// ActivateSearchUpkeepForTest runs the server's search upkeep worker until it activates. The external
// test package sets it, since the worker's package imports this one.
var ActivateSearchUpkeepForTest func(t *testing.T, store *Store)

func openNewActivatedStore(t *testing.T) *Store {
	t.Helper()
	store := openTestStore(t)
	ActivateSearchUpkeepForTest(t, store)
	return store
}

func openStoreBeforeTheSwitchFunctions(t *testing.T) *Store {
	t.Helper()
	store := openTestStore(t)
	if err := runDownScript(t, store, upkeepSwitchFunctionsFile, psqlStops); err != nil {
		t.Fatalf("%s.down.sql: %v", upkeepSwitchFunctionsFile, err)
	}
	return store
}

func migrateToTheSwitchFunctions(t *testing.T, store *Store, switched, stand string) {
	t.Helper()
	requireSwitchText(t, store.Pool, "whether the kept triggers stand before the migration", "true", keptTriggersStand)
	if err := store.Migrate(t.Context()); err != nil {
		t.Fatalf("migrate to the switch functions: %v", err)
	}
	requireSwitchText(t, store.Pool, "the switch record after the migration", switched, upkeepSwitched)
	requireSwitchText(t, store.Pool, "whether the kept triggers stand after the migration", stand, keptTriggersStand)
}

func openEmptyActivatedStore(t *testing.T) *Store {
	t.Helper()
	store := openStoreBeforeTheSwitchFunctions(t)
	migrateToTheSwitchFunctions(t, store, "false", "true")
	ActivateSearchUpkeepForTest(t, store)
	return store
}

func openStoreActivatedBeforeTheSwitchFunctions(t *testing.T) *Store {
	t.Helper()
	store := openStoreBeforeTheSwitchFunctions(t)
	seedSwitchProject(t, store)
	insertSwitchIssue(t, store.Pool, 1, "Written before the switch")
	enqueueSwitchWindows(t, store.Pool, switchWindow{"b1", "A window before the switch", []string{"b1"}})
	ActivateSearchUpkeepForTest(t, store)
	migrateToTheSwitchFunctions(t, store, "true", "false")
	return store
}

type lockedUpkeepTable struct {
	name, mode    string
	before        []string
	lockedEarlier bool
}

func tablesTheStepsLock() []lockedUpkeepTable {
	var before []string
	locked := map[string]bool{}
	for _, index := range retiredUpkeepIndexes() {
		before = append(before, index.qualified(index.name))
		locked[index.table] = true
	}
	tables := []lockedUpkeepTable{{name: "search_upkeep_switched", mode: "row share", before: slices.Clone(before)}}
	for _, step := range retiredUpkeepSteps {
		var names []string
		for _, object := range step {
			if object.kind != retiredUpkeepFunction {
				names = append(names, cmp.Or(object.relation, object.name))
			}
		}
		slices.Sort(names)
		for _, name := range slices.Compact(names) {
			tables = append(tables, lockedUpkeepTable{name, "row exclusive", slices.Clone(before), locked[name]})
			locked[name] = true
		}
		before = append(before, qualifiedUpkeep(step)...)
	}
	return tables
}

func requireDeferralBehind(t *testing.T, store *Store, table lockedUpkeepTable) []string {
	t.Helper()
	standing := upkeepStanding(t, store)
	left := standing
	for len(left) != 0 && slices.Contains(table.before, left[0]) {
		left = left[1:]
	}
	want := standing[:len(standing)-len(left)]
	holder := beginSwitchTx(t, store)
	hold := func() { switchExec(t, holder, "lock table public."+table.name+" in "+table.mode+" mode") }
	if table.lockedEarlier && len(want) != 0 {
		store.retirementHooks.afterDrop = func(_ context.Context, name string) {
			if name == want[len(want)-1] {
				hold()
			}
		}
	} else {
		hold()
	}
	dropped, err := store.RetireSearchUpkeep(t.Context())
	store.retirementHooks.afterDrop = nil
	if !errors.Is(err, ErrUpkeepRetirementDeferred) || !ReadSQLState(err).Is(pgerrcode.LockNotAvailable) || !slices.Equal(dropped, want) {
		t.Fatalf("behind a %s lock of %s the retirement dropped %q, %v; want %q and a deferral at the lock timeout", table.mode, table.name, dropped, err, want)
	}
	if standing := upkeepStanding(t, store); !slices.Equal(standing, left) {
		t.Fatalf("after the deferral behind %s %q stand, want %q", table.name, standing, left)
	}
	free := beginSwitchTx(t, store)
	switchExec(t, free, `lock table public.search_upkeep_switched in row share mode nowait`)
	for _, tx := range []interface{ Rollback(context.Context) error }{free, holder} {
		if err := tx.Rollback(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	return dropped
}

func TestAStepBehindAHeldLockLeavesTheRestForTheNextTry(t *testing.T) {
	t.Parallel()
	tables := tablesTheStepsLock()
	artifacts := slices.IndexFunc(tables, func(table lockedUpkeepTable) bool { return table.name == "artifacts" })
	for _, tc := range []struct {
		name    string
		open    func(*testing.T) *Store
		held    []lockedUpkeepTable
		dropped []string
	}{
		{"the release before at work", openNewActivatedStore, tables[:1], upkeepIndexesInOrder},
		{"an open write of a later step's table", openNewActivatedStore, tables[artifacts : artifacts+1], slices.Concat(upkeepIndexesInOrder, issuesUpkeepTriggers)},
		{"each table in turn, new", openNewActivatedStore, tables, nil},
		{"each table in turn, unswitched and empty", openEmptyActivatedStore, tables, nil},
		{"each table in turn, switched", openStoreActivatedBeforeTheSwitchFunctions, tables, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store := tc.open(t)
			var dropped []string
			for _, table := range tc.held {
				dropped = append(dropped, requireDeferralBehind(t, store, table)...)
			}
			if tc.dropped != nil && !slices.Equal(dropped, tc.dropped) {
				t.Fatalf("behind %s the retirement dropped %q, want %q", tc.held[0].name, dropped, tc.dropped)
			}
			requireRetirementCompletes(t, store, upkeepStanding(t, store))
		})
	}
}

// The retirement's clock is a fake, so only what the case names can end the step: PostgreSQL's own
// timer where the client is stalled, and the client's deadline where the fake moves.
func TestAStepPastItsDeadlineRollsBackAndLetsItsLocksGo(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		stall func(t *testing.T, store *Store, fake *clocktest.Fake)
		ended func(error) bool
	}{
		{"a stalled client", func(t *testing.T, store *Store, _ *clocktest.Fake) {
			testwait.Until(t, "PostgreSQL to end the stalled step's session", func() (string, bool) {
				holders := readText(t, store, `select count(*)::text from pg_locks
					where granted and mode = 'ExclusiveLock' and relation = 'public.search_upkeep_switched'::regclass
					  and database = (select oid from pg_database where datname = current_database())`)
				return holders, holders == "0"
			})
			insertSwitchIssue(t, store.Pool, 1, "Written once the session ended")
		}, func(err error) bool { return ReadSQLState(err).Is("25P04") }},
		{"a deadline before the commit", func(_ *testing.T, _ *Store, fake *clocktest.Fake) {
			fake.Advance(5 * time.Second)
		}, func(err error) bool { return errors.Is(err, context.DeadlineExceeded) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store := openSwitchedStore(t)
			left := upkeepStanding(t, store)[len(upkeepIndexesInOrder):]
			fake := clocktest.New(time.Now())
			store.locking.Clock = fake
			store.retirementHooks.beforeCommit = func(context.Context, string) { tc.stall(t, store, fake) }
			dropped, err := store.RetireSearchUpkeep(t.Context())
			if !errors.Is(err, ErrUpkeepRetirementDeferred) || !tc.ended(err) || !slices.Equal(dropped, upkeepIndexesInOrder) {
				t.Fatalf("the retirement dropped %q, %v; want %q and a deferral at the step's deadline", dropped, err, upkeepIndexesInOrder)
			}
			if standing := upkeepStanding(t, store); !slices.Equal(standing, left) {
				t.Fatalf("after the deadline %q stand, want %q", standing, left)
			}
			store.retirementHooks.beforeCommit = nil
			requireRetirementCompletes(t, store, left)
		})
	}
}
