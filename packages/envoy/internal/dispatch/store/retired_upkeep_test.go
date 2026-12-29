package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"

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

func openSwitchedStore(t *testing.T) *Store {
	t.Helper()
	store := openTestStore(t)
	seedSwitchProject(t, store)
	switchExec(t, store.Pool, activateUpkeep)
	return store
}

func upkeepStanding(t *testing.T, store *Store) []string {
	t.Helper()
	standing, err := RetiredUpkeepStanding(context.Background(), store.Pool)
	if err != nil {
		t.Fatal(err)
	}
	return standing
}

// retireOnceFree retries while the key is held: a session that a deadline ended keeps it until
// PostgreSQL has ended its backend.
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
			if tc.names != "" && (!strings.Contains(err.Error(), tc.names) || !strings.Contains(err.Error(), "20261229181518_search_upkeep_switch_functions")) {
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
	left := upkeepStanding(t, store)
	calls := 0
	for len(left) != 0 {
		calls++
		ctx, stop := context.WithCancel(t.Context())
		store.retirementHooks.afterDrop = func(context.Context, string) { stop() }
		dropped, err := store.RetireSearchUpkeep(ctx)
		stop()
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Fatalf("call %d: %v", calls, err)
		}
		if len(dropped) == 0 || len(dropped) > len(left) || !slices.Equal(dropped, left[:len(dropped)]) {
			t.Fatalf("call %d dropped %q, want the first of %q", calls, dropped, left)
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
	}
	if calls != 17 {
		t.Errorf("the retirement took %d parts, want 4 indexes and 13 steps", calls)
	}
}

func TestAStepBehindAHeldLockLeavesTheRestForTheNextTry(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, hold string
		dropped    []string
	}{
		{"the release before at work", `lock table public.search_upkeep_switched in row share mode`, upkeepIndexesInOrder},
		{"an open write of a later step's table", `lock table artifacts in row exclusive mode`, slices.Concat(upkeepIndexesInOrder, issuesUpkeepTriggers)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store := openSwitchedStore(t)
			left := upkeepStanding(t, store)[len(tc.dropped):]
			holder := beginSwitchTx(t, store)
			switchExec(t, holder, tc.hold)
			dropped, err := store.RetireSearchUpkeep(t.Context())
			if !errors.Is(err, ErrUpkeepRetirementDeferred) || !ReadSQLState(err).Is(pgerrcode.LockNotAvailable) || !slices.Equal(dropped, tc.dropped) {
				t.Fatalf("behind %q the retirement dropped %q, %v; want %q and a deferral at the lock timeout", tc.hold, dropped, err, tc.dropped)
			}
			if standing := upkeepStanding(t, store); !slices.Equal(standing, left) {
				t.Fatalf("after the deferral %q stand, want %q", standing, left)
			}
			free := beginSwitchTx(t, store)
			switchExec(t, free, `lock table public.search_upkeep_switched in row share mode nowait`)
			for _, tx := range []interface{ Rollback(context.Context) error }{free, holder} {
				if err := tx.Rollback(context.Background()); err != nil {
					t.Fatal(err)
				}
			}
			requireRetirementCompletes(t, store, left)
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
