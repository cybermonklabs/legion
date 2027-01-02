import os,shutil,glob
root=os.environ['LEGION_WORKSPACE']+'/packages/envoy/internal/dispatch/'
p2=os.environ['TMPDIR']+'/new/p2/'
def edit(path,pairs):
    s=open(root+path).read()
    for a,b in pairs:
        assert s.count(a)==1,(path,a[:90],s.count(a)); s=s.replace(a,b)
    open(root+path,'w').write(s)
for f in glob.glob(p2+'2027*.sql'): shutil.copy(f,root+'store/migrations/')
shutil.copy(p2+'priority_members_race_test.go',root+'api/tests/dependencies/')
g=root+'api/tests/dependencies/test_membership/dependency_unrelated_trees/'
for n in ['TestEachMarkedWriteHoldsThePriorityMembersKeyShared','TestACreateUnderAParentCommitsWhileAReparentInAnotherTreeIsHeldInItsRecompute','TestAMarkedRecomputeStoresNoRowOfATreeItDoesNotHold','TestAMarkedRecomputeRefusesAStatusOrEventWriterBeforeCopyingItsFields']: open(g+n,'w').close()
edit('treelocks/rounds.go',[
('''// request: it reads them once more, in each round before the walk.
type Write struct {
	Named
	Again func''','''// request: it reads them once more, in each round before the walk. Creates is a write that adds an issue
// to a tree and changes nothing else of it, so it can hold that tree shared.
type Write struct {
	Named
	Creates bool
	Again   func'''),
('''	Walk  func(ctx context.Context, tx pgx.Tx, holder Holder) error
}
''','''	Walk    func(ctx context.Context, tx pgx.Tx, holder Holder) error
}
'''),
('''// The count of a round can mix two states''','''// It marks tx as Mark does once a round held all.
//
// The count of a round can mix two states'''),
('''			trees.tx, trees.rounds = tx, round
			return trees, cost, nil
''','''			if err := Mark(ctx, tx, write.Creates); err != nil {
				return nil, cost, err
			}
			trees.tx, trees.rounds = tx, round
			return trees, cost, nil
'''),
('''func runRound(
''','''// Mark tells the database that the write of tx holds the issue trees that it changes: shared for one
// that only creates an issue, which can need no tree at all, and exclusive for any other. Its commit then
// stores what it changes for priority_members and issue_resolved beside the writes of other trees. The
// database tries those locks itself (dependency_trees_hold), and ends a write that lacks one with
// SQLSTATE 40001. A transaction that did both keeps the stronger mark.
func Mark(ctx context.Context, tx pgx.Tx, creates bool) error {
	_, err := tx.Exec(ctx, `select pg_catalog.set_config('dispatch.dependency_locks',
		case when $1 and pg_catalog.current_setting('dispatch.dependency_locks', true) is distinct from 'tree' then 'created' else 'tree' end, true)`, creates)
	return err
}

func runRound(
'''),
])
edit('api/issues/issuekit/issue_trees.go',[
("	trees := treelocks.Write{Named: treelocks.Named{Shared: blockers}, Walk: walkBlockers(blockers)}\n","	trees := treelocks.Write{Named: treelocks.Named{Shared: blockers}, Creates: true, Walk: walkBlockers(blockers)}\n"),
])
edit('api/issues/issuekit/issue_create.go',[
('''		if opened.trees, err = s.LockDependencyWrite(ctx, tx, createTrees(parentKey, blockers), apicode.DependencyCycle); err != nil {
			return opened, err
		}
	}
''','''		if opened.trees, err = s.LockDependencyWrite(ctx, tx, createTrees(parentKey, blockers), apicode.DependencyCycle); err != nil {
			return opened, err
		}
	} else if err := treelocks.Mark(ctx, tx, true); err != nil {
		return opened, err
	}
'''),
])
edit('store/advisorystore/rows.go',[
('''	"delivery_changes_drain":                {&DeliveryChangeLog},
''','''	"delivery_changes_drain":                {&DeliveryChangeLog},
	"dependency_trees_hold":                 {&DependencyTree, &PriorityMembers},
'''),
('''A write that only reads them, to check for a cycle, a parent's depth or an open child or to decide an inherited priority, holds it shared.",
''','''A write that only reads them, to check for a cycle, a parent's depth or an open child or to decide an inherited priority, holds it shared. The commit of such a write tries the lock of each tree whose issues' rows of priority_members and issue_resolved it computes, in the mode that the write's mark promises (dependency_trees_hold), and never waits for it there.",
'''),
('''	// PriorityMembers' statement takes it exclusive, through priority_members_lock, and only the SQL
	// function priority_members_lock_shared (migration 20261206010100) takes it shared, so the row
	// names that mode and its function apart (SQLModes), and the registry times only the exclusive
	// take.
''','''	// PriorityMembers' statement takes it exclusive, through priority_members_lock, in a transaction
	// that does not mark its issue trees (dispatch.dependency_locks). Only SQL takes it shared:
	// priority_members_lock_shared, and in a marked transaction priority_members_lock and
	// dependency_trees_hold too. So the row names that mode and its function apart (SQLModes), and the
	// registry times only the exclusive take.
'''),
])
edit('store/advisorystore/rows.go',[
("and issue_resolved_recompute, which the deferred triggers on issues and issue_components call at commit) takes it exclusive before it reads a source row.",
 "and issue_resolved_recompute, which the deferred triggers on issues and issue_components call at commit) takes it before it reads a source row: shared in a transaction that marks that it holds its issue trees, and exclusive in any other."),
("so every recompute must read after every writer committed before it.",
 "so every recompute must read after every writer committed before it. The locks of the issue trees order the marked writers of one tree among themselves, and this lock orders every other writer with all."),
])
def doc(path,pairs):
    path=os.environ['LEGION_WORKSPACE']+'/'+path
    s=open(path).read()
    for a,b in pairs:
        assert s.count(a)==1,(path,a[:90],s.count(a)); s=s.replace(a,b)
    open(path,'w').write(s)
doc('packages/envoy/ARCHITECTURE.md',[
('''  A create with no parent and no blocker takes none of them, since nothing can name its issue before it commits.
''','''  A create with no parent and no blocker takes none of them, since nothing can name its issue before it commits.

- `priority_members` and `issue_resolved` store what an issue inherits from the issues above it, and the commit of a write computes them under one advisory key, `dispatch-priority-members`.
  A write that holds the locks of its issue trees marks its transaction (`treelocks.Mark`, the setting `dispatch.dependency_locks`) and takes that key shared, so writes on unrelated trees commit beside each other.
  Every other transaction that computes those rows, such as one of an earlier build, a seed or SQL by hand, takes the key exclusive and waits for each marked write.
  The computation does not trust the mark: `dependency_trees_hold` tries the lock of each tree whose issues it reads, and of the tree that a moved issue left, shared for a create and exclusive for any other write.
  A write that lacks one of them ends with SQLSTATE 40001 and runs again, so a missed lock costs a repeat and stores no wrong row.
  These are the only takes of a tree lock outside `internal/dispatch/treelocks`.
  They come after the key, in the other order than the rounds of a write, and cannot deadlock with them because they try and never wait.
  A marked computation also locks the rows of the issues that it computes, and never waits for one: a write in flight on such a row would copy its status or its last event onto rows that the computation replaces.
'''),
("  `dispatch_app` alone may call two with their owner's rights: `priority_members_lock_shared`, which the trigger on `events` calls with the writer's rights, and `priority_members_recompute`.\n",
 "  `dispatch_app` alone may call three with their owner's rights: `priority_members_lock_shared`, which the trigger on `events` calls with the writer's rights, `dependency_trees_hold`, which the trigger that keeps `issue_resolved` calls with them, and `priority_members_recompute`.\n"),
("so the feed's commit does not wait, under the advisory lock of `priority_members`, for a project row that a create holds.\n",
 "so the feed's commit does not wait for a project row that a create holds while it holds the key of `priority_members`, in either mode.\n"),
])
p=glob.glob(os.environ['LEGION_WORKSPACE']+'/packages/envoy/.changes/unreleased/INFRA-10576-*.yaml')[0]
s=open(p).read()
a='''
  The database refuses the registration of each process below'''
assert s.count(a)==1
s=s.replace(a,'''
  Such writes on unrelated issue trees also commit beside each other: each one computes the priorities, the repository and the components that its issues inherit without a turn at a lock that all of them share. Before, one commit at a time did that, so a move of a large tree held up each create. One whose tree meets another write at that moment runs again, up to three times, and then answers `503 WRITE_CONFLICT` with `Retry-After: 1`.
'''+a)
open(p,'w').write(s)
f='api/tests/search/issue_create_schema_install_trees_test.go'
s=open(root+f).read()
s=s.replace('''import (
	"fmt"
	"testing"
''','''import (
	"fmt"
	"net/http/httptest"
	"reflect"
	"testing"
''').replace('''	"github.com/sjawhar/envoy/internal/testcleanup"
)
''','''	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)
''')
s+='''
//nolint:paralleltest // It installs block schemas for the whole process (pmdoctest.UseBlockSchema).
func TestAnIssueCreateAnInstallOvertakesWhileItWaitsForItsTreeStoresWhatAnUndisturbedOneStores(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindDefault(t, pmdoc.BuiltSchemaVersion()+1, "note"))
	type stored struct {
		rows map[string]int64
		spec string
	}
	create := func(whileItWaits func()) (stored, int) {
		t.Helper()
		handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.NearCopyVerdictOptions(t))
		parent := apitest.CreateListedIssues(t, handler, "SCHEMA", 1)[0]
		before, passes := apitest.IssueCreateRowCounts(t, database), 0
		served.Hooks.NearCopyGateRun = func() { passes++ }
		held, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = held.Rollback(t.Context()) }()
		if _, err := held.Exec(t.Context(), `select pg_advisory_xact_lock($1, hashtext($2))`, advisorystore.DependencyTreeLockNamespace, parent); err != nil {
			t.Fatal(err)
		}
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			answered <- apitest.CreateIssueRequest(t, handler, map[string]any{
				"project": "SCHEMA", "title": "Astrolabe calibration drifts after a reseat", "parent": parent,
				"spec": apitest.DuplicateSpecAstrolabe + "\\n\\n:::callout{#c1}\\nRecord each offset.\\n:::\\n",
			})
		}()
		testwait.Eventually(t, "the create to wait for the tree of its parent", func() bool {
			return apitest.CountRows(t, database, `select count(*) from pg_locks where not granted and locktype = 'advisory' and classid = $1::int::oid
				and database = (select oid from pg_database where datname = current_database())`, advisorystore.DependencyTreeLockNamespace) == 1
		})
		whileItWaits()
		if err := held.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
		issue := testserver.RequireAnsweredCreate(t, testwait.Receive(t, "the create to answer", answered))
		rows := apitest.IssueCreateRowCounts(t, database)
		for table := range rows {
			rows[table] -= before[table]
		}
		return stored{rows, testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID)}, passes
	}
	got, passes := create(func() {
		if err := pmdoc.Install(pmdoctest.CalloutKindDefault(t, 1, "warning")); err != nil {
			t.Errorf("install while the create waits: %v", err)
		}
	})
	want, undisturbed := create(func() {})
	if passes != 2 || undisturbed != 1 {
		t.Errorf("the create that an install overtook ran %d times and the other one %d times, want twice and once", passes, undisturbed)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the create that an install overtook stored\\n  %+v\\nwant what an undisturbed one stores\\n  %+v", got, want)
	}
}
'''
open(root+f,'w').write(s)
shutil.copy(p2+'priority_members_tree_catalog_test.go',root+'store/')
f='graphcensus/priority_members_lock_order_test.go'
s=open(root+f).read()
a='func TestATransactionThatTakesTheLockSharedAndThenExclusiveTakesItExclusiveFirst('
assert s.count(a)==1
s=s.replace(a,'''func TestAMarkedRecomputeBesideACommentThatWaitsForItsSessionsTitleIsRefusedWithoutADeadlock(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openLockOrderStore(t, "LOCKE", "lock-e")
	parent := lockOrderMember(t, database, "LOCKE", 1, "lock-e")
	moved := insertPriorityIssue(t, database, "LOCKE", 2, nil)
	commented := insertPriorityIssue(t, database, "LOCKE", 3, &moved)

	move := beginLockOrder(t, ctx, database)
	if err := treelocks.Mark(ctx, move, false); err != nil {
		t.Fatalf("mark the move: %v", err)
	}
	lockOrderExec(t, ctx, move, "move "+moved+" under "+parent, `update issues set parent_key = $1 where key = $2`, parent, moved)
	appendTitled(t, ctx, move, parent, "issue.updated")
	comment := beginLockOrder(t, ctx, database)
	appendTitled(t, ctx, comment, commented, "comment.created")

	fireNow(t, ctx, move, "events_session_title")
	commentFired := fireBehind(t, ctx, move, comment, "events_session_title")
	_, err := move.Exec(ctx, `set constraints issues_priority_members_parent immediate`)
	if state := store.ReadSQLState(err); !state.Is(pgerrcode.SerializationFailure) {
		t.Errorf("the move's recompute, which reads the issue that the comment holds, answered %v; want SQLSTATE %s", err, pgerrcode.SerializationFailure)
	}
	if err := move.Rollback(ctx); err != nil {
		t.Fatalf("end the move: %v", err)
	}
	commitAtOnce(t, ctx, lockOrderCommit{name: "the comment", tx: comment, before: commentFired})
	requirePriorityMembersEqual(t, database, "after the comment")
	requireSessionTitled(t, database)
}

'''+a)
s=s.replace('''	"github.com/jackc/pgx/v5"

''','''	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

''',1).replace('''	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
''','''	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/treelocks"
''',1)
open(root+f,'w').write(s)
