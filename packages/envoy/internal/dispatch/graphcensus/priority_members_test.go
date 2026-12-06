package graphcensus

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

var priorityMembersActor = model.Actor{Kind: "user", ID: "alice"}

// requireCensusEqual answers a helper that takes census, the census of one stored projection, over
// a database, fails the test with the census's lines unless the table equals its walk, and answers
// the report. stage names the write before it.
func requireCensusEqual[R tableWalkRow](census func(context.Context, *store.Store) (*tableWalkReport[R], error)) func(*testing.T, *store.Store, string) *tableWalkReport[R] {
	return func(t *testing.T, database *store.Store, stage string) *tableWalkReport[R] {
		t.Helper()
		report, err := census(context.Background(), database)
		if err != nil {
			t.Fatalf("%s: take the census: %v", stage, err)
		}
		if !report.Equal() {
			var buf bytes.Buffer
			report.Write(&buf)
			t.Fatalf("%s: %s disagrees with the walk:\n%s", stage, report.table, buf.String())
		}
		return report
	}
}

// requirePriorityMembersEqual holds priority_members to its walk (CensusPriorityMembers), and
// requireIssueResolvedEqual issue_resolved to its walks (CensusIssueResolved).
var (
	requirePriorityMembersEqual = requireCensusEqual(CensusPriorityMembers)
	requireIssueResolvedEqual   = requireCensusEqual(CensusIssueResolved)
)

func seedPriorityProject(t *testing.T, database *store.Store, project string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into projects (key, name, default_assignee) values ($1, $1, 'alice@d.example')
		on conflict (key) do nothing
	`, project); err != nil {
		t.Fatalf("seed project %s: %v", project, err)
	}
}

func insertPriorityIssue(t *testing.T, database *store.Store, project string, number int, parent *string) string {
	t.Helper()
	key := fmt.Sprintf("%s-%d", project, number)
	if _, err := database.Pool.Exec(context.Background(), `
		insert into issues (key, project_key, number, title, parent_key, created_by, rank)
		values ($1, $2, $3, $4, $5, '{"kind":"user","id":"alice"}', $6)
	`, key, project, number, "Issue "+key, parent, fmt.Sprintf("%08d", number)); err != nil {
		t.Fatalf("insert issue %s: %v", key, err)
	}
	return key
}

func createPriorityNode(t *testing.T, database *store.Store, id string) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin create priority %s: %v", id, err)
	}
	defer tx.Rollback(ctx)
	if err := prioritystore.Create(ctx, tx, id, map[string]string{
		prioritystore.AttributeTitle: "Priority " + id,
		prioritystore.AttributeRank:  "a0",
	}, priorityMembersActor, time.Now().UTC()); err != nil {
		t.Fatalf("create priority %s: %v", id, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit create priority %s: %v", id, err)
	}
}

func writeAdvance(t *testing.T, database *store.Store, issueKey, priorityID string, assert bool) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin advance write: %v", err)
	}
	defer tx.Rollback(ctx)
	if assert {
		err = prioritystore.Advance(ctx, tx, issueKey, priorityID, priorityMembersActor, time.Now().UTC())
	} else {
		err = prioritystore.Retract(ctx, tx, issueKey, priorityID, priorityMembersActor, time.Now().UTC())
	}
	if err != nil {
		t.Fatalf("advance(%t) %s -> %s: %v", assert, issueKey, priorityID, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit advance write: %v", err)
	}
}

func reparentIssue(t *testing.T, database *store.Store, key string, parent *string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		update issues set parent_key = $1 where key = $2
	`, parent, key); err != nil {
		t.Fatalf("reparent %s to %v: %v", key, parent, err)
	}
}

func readMemberRow(t *testing.T, database *store.Store, priorityID, issueKey string) (present, own, inherited bool) {
	t.Helper()
	err := database.Pool.QueryRow(context.Background(), `
		select own, inherited from priority_members where priority_id = $1 and issue_key = $2
	`, priorityID, issueKey).Scan(&own, &inherited)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, false, false
	}
	if err != nil {
		t.Fatalf("read priority_members(%s, %s): %v", priorityID, issueKey, err)
	}
	return true, own, inherited
}

// TestPriorityMembersEqualsTheWalkAfterEveryWriteKind proves that priority_members equals the
// recursive walk (count, md5 digest, own and inherited flags, zero differences in either direction)
// after every kind of source write — assert, retract, reassert, reparent down and up, a reparent
// that makes a cycle, a new child issue, a subtree deeper than refs.IssueDepthCap (32), a priority
// made gone, a seed under a seed, a tuple naming a missing issue — and that an event-append update
// of issues does not fire the trigger, while a write to a source under REPEATABLE READ is refused
// naming READ COMMITTED. It also runs the census over a corpus at production's counts (17,646
// issues, 14 priorities, 899 relations), whose largest priority holds 3,617 issues.
func TestPriorityMembersEqualsTheWalkAfterEveryWriteKind(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedPriorityProject(t, database, "MEM")

	createPriorityNode(t, database, "prio-alpha")
	createPriorityNode(t, database, "prio-beta")

	root := insertPriorityIssue(t, database, "MEM", 1, nil)
	child := insertPriorityIssue(t, database, "MEM", 2, &root)
	grandchild := insertPriorityIssue(t, database, "MEM", 3, &child)
	other := insertPriorityIssue(t, database, "MEM", 4, nil)

	// 1. Assert
	writeAdvance(t, database, root, "prio-alpha", true)
	requirePriorityMembersEqual(t, database, "after assert on root")
	if ok, own, inh := readMemberRow(t, database, "prio-alpha", root); !ok || !own || inh {
		t.Fatalf("root = (%t, own=%t, inh=%t), want (true, true, false)", ok, own, inh)
	}
	if ok, own, inh := readMemberRow(t, database, "prio-alpha", grandchild); !ok || own || !inh {
		t.Fatalf("grandchild = (%t, own=%t, inh=%t), want (true, false, true)", ok, own, inh)
	}

	// 2. Retract
	writeAdvance(t, database, root, "prio-alpha", false)
	rep := requirePriorityMembersEqual(t, database, "after retract on root")
	if rep.TableCount != 0 {
		t.Fatalf("table count after retract = %d, want 0", rep.TableCount)
	}

	// 3. Reassert
	writeAdvance(t, database, root, "prio-alpha", true)
	requirePriorityMembersEqual(t, database, "after reassert on root")

	// 4. Reparent down (other moved under root) and up (other moved back to root, child moved under other)
	reparentIssue(t, database, other, &root)
	requirePriorityMembersEqual(t, database, "after reparent down")
	if ok, own, inh := readMemberRow(t, database, "prio-alpha", other); !ok || own || !inh {
		t.Fatalf("other under root = (%t, own=%t, inh=%t), want (true, false, true)", ok, own, inh)
	}
	reparentIssue(t, database, other, nil)
	requirePriorityMembersEqual(t, database, "after reparent up to root")
	if ok, _, _ := readMemberRow(t, database, "prio-alpha", other); ok {
		t.Fatal("other still in priority_members after unparenting")
	}
	writeAdvance(t, database, other, "prio-beta", true)
	reparentIssue(t, database, child, &other)
	requirePriorityMembersEqual(t, database, "after reparent child from root to other")
	if ok, _, _ := readMemberRow(t, database, "prio-alpha", grandchild); ok {
		t.Fatal("grandchild still carries prio-alpha after parent moved to other")
	}
	if ok, own, inh := readMemberRow(t, database, "prio-beta", grandchild); !ok || own || !inh {
		t.Fatalf("grandchild under other = (%t, own=%t, inh=%t), want (true, false, true)", ok, own, inh)
	}

	// 5. Reparent that makes a cycle (2-node cycle and self-loop), then break the cycle.
	cycA := insertPriorityIssue(t, database, "MEM", 10, nil)
	cycB := insertPriorityIssue(t, database, "MEM", 11, &cycA)
	cycLeaf := insertPriorityIssue(t, database, "MEM", 12, &cycB)
	writeAdvance(t, database, cycA, "prio-alpha", true)
	reparentIssue(t, database, cycA, &cycB) // cycA <-> cycB
	requirePriorityMembersEqual(t, database, "after 2-node cycle reparent")
	if ok, own, inh := readMemberRow(t, database, "prio-alpha", cycA); !ok || !own || !inh {
		t.Fatalf("cycA in 2-node cycle = (%t, own=%t, inh=%t), want (true, true, true)", ok, own, inh)
	}
	if ok, own, inh := readMemberRow(t, database, "prio-alpha", cycLeaf); !ok || own || !inh {
		t.Fatalf("cycLeaf under cycle = (%t, own=%t, inh=%t), want (true, false, true)", ok, own, inh)
	}
	selfNode := insertPriorityIssue(t, database, "MEM", 13, nil)
	writeAdvance(t, database, selfNode, "prio-beta", true)
	reparentIssue(t, database, selfNode, &selfNode) // self-loop
	requirePriorityMembersEqual(t, database, "after self-loop reparent")
	reparentIssue(t, database, cycA, nil)
	reparentIssue(t, database, selfNode, nil)
	requirePriorityMembersEqual(t, database, "after breaking cycles")

	// 6. New child issue inserted with parent_key
	newChild := insertPriorityIssue(t, database, "MEM", 20, &root)
	requirePriorityMembersEqual(t, database, "after inserting new child issue")
	if ok, own, inh := readMemberRow(t, database, "prio-alpha", newChild); !ok || own || !inh {
		t.Fatalf("newChild = (%t, own=%t, inh=%t), want (true, false, true)", ok, own, inh)
	}

	// 7. Subtree deeper than refs.IssueDepthCap (32): depth 0..32 are members, 33..35 are not.
	chain := make([]string, refs.IssueDepthCap+4)
	for i := range chain {
		var p *string
		if i > 0 {
			p = &chain[i-1]
		}
		chain[i] = insertPriorityIssue(t, database, "MEM", 100+i, p)
	}
	writeAdvance(t, database, chain[0], "prio-alpha", true)
	requirePriorityMembersEqual(t, database, "after assert on chain deeper than cap")
	if ok, own, inh := readMemberRow(t, database, "prio-alpha", chain[refs.IssueDepthCap]); !ok || own || !inh {
		t.Fatalf("depth %d = (%t, own=%t, inh=%t), want member", refs.IssueDepthCap, ok, own, inh)
	}
	if ok, _, _ := readMemberRow(t, database, "prio-alpha", chain[refs.IssueDepthCap+1]); ok {
		t.Fatalf("depth %d is in priority_members, want excluded past cap %d", refs.IssueDepthCap+1, refs.IssueDepthCap)
	}
	// Reparent chain[2] directly under chain[0], bringing chain[33] to depth 32.
	reparentIssue(t, database, chain[2], &chain[0])
	requirePriorityMembersEqual(t, database, "after shortening deep chain")
	if ok, _, inh := readMemberRow(t, database, "prio-alpha", chain[refs.IssueDepthCap+1]); !ok || !inh {
		t.Fatalf("former depth %d should now inherit at depth %d", refs.IssueDepthCap+1, refs.IssueDepthCap)
	}

	// 8. Priority made gone: pairs remain in priority_members and match the walk.
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin mark priority gone: %v", err)
	}
	if err := prioritystore.SetState(ctx, tx, "prio-beta", prioritystore.StateGone, priorityMembersActor, time.Now().UTC()); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("mark prio-beta gone: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit mark priority gone: %v", err)
	}
	requirePriorityMembersEqual(t, database, "after priority made gone")
	if ok, _, _ := readMemberRow(t, database, "prio-beta", other); !ok {
		t.Fatal("gone priority's member row was removed; priority_members must keep gone priorities' pairs")
	}

	// 9. Seed under a seed
	seedTop := insertPriorityIssue(t, database, "MEM", 200, nil)
	seedSub := insertPriorityIssue(t, database, "MEM", 201, &seedTop)
	writeAdvance(t, database, seedTop, "prio-alpha", true)
	writeAdvance(t, database, seedSub, "prio-alpha", true)
	requirePriorityMembersEqual(t, database, "after seed under seed")
	if ok, own, inh := readMemberRow(t, database, "prio-alpha", seedSub); !ok || !own || !inh {
		t.Fatalf("seedSub under seedTop = (%t, own=%t, inh=%t), want (true, true, true)", ok, own, inh)
	}
	writeAdvance(t, database, seedTop, "prio-alpha", false)
	requirePriorityMembersEqual(t, database, "after retracting upper seed")
	if ok, own, inh := readMemberRow(t, database, "prio-alpha", seedSub); !ok || !own || inh {
		t.Fatalf("seedSub after upper retract = (%t, own=%t, inh=%t), want (true, true, false)", ok, own, inh)
	}
	writeAdvance(t, database, seedTop, "prio-alpha", true)
	writeAdvance(t, database, seedSub, "prio-alpha", false)
	requirePriorityMembersEqual(t, database, "after retracting lower seed")
	if ok, own, inh := readMemberRow(t, database, "prio-alpha", seedSub); !ok || own || !inh {
		t.Fatalf("seedSub after lower retract = (%t, own=%t, inh=%t), want (true, false, true)", ok, own, inh)
	}

	// 10. Tuple naming an issue that does not exist in issues: must not enter priority_members.
	writeAdvance(t, database, "MEM-999999", "prio-alpha", true)
	requirePriorityMembersEqual(t, database, "after tuple for non-existent issue")
	if ok, _, _ := readMemberRow(t, database, "prio-alpha", "MEM-999999"); ok {
		t.Fatal("non-existent issue entered priority_members")
	}

	// 11. Event-append update of issues does not fire the trigger (succeeds under REPEATABLE READ),
	// whereas a parent_key update under REPEATABLE READ is refused naming READ COMMITTED.
	rrEventTx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatalf("begin repeatable-read event update: %v", err)
	}
	if _, err := rrEventTx.Exec(ctx, `update issues set last_seq = last_seq + 1, updated_at = now() where key = $1`, root); err != nil {
		_ = rrEventTx.Rollback(ctx)
		t.Fatalf("event-style update under REPEATABLE READ: %v", err)
	}
	if err := rrEventTx.Commit(ctx); err != nil {
		t.Fatalf("commit event-style update under REPEATABLE READ failed (trigger fired on non-parent_key update): %v", err)
	}

	rrParentTx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatalf("begin repeatable-read reparent: %v", err)
	}
	if _, err := rrParentTx.Exec(ctx, `update issues set parent_key = $1 where key = $2`, other, root); err != nil {
		_ = rrParentTx.Rollback(ctx)
		t.Fatalf("reparent statement under REPEATABLE READ: %v", err)
	}
	err = rrParentTx.Commit(ctx)
	var pgErr *pgconn.PgError
	if err == nil || !errors.As(err, &pgErr) || pgErr.Code != "55000" || !strings.Contains(err.Error(), "READ COMMITTED") {
		t.Fatalf("commit reparent under REPEATABLE READ = %v, want SQLSTATE 55000 naming READ COMMITTED", err)
	}
	requirePriorityMembersEqual(t, database, "after refused REPEATABLE READ reparent")

	// 12. Production-count corpus: 17,646 issues, 14 priorities, 899 asserted advances relations,
	// with the largest priority, p-01, holding 3,617 issues, verified by census.
	t.Run("production counts corpus", func(t *testing.T) {
		t.Parallel()
		corpusDB := openBefore(t, firstPriorityMembersMigration, "openBeforePriorityMembers")
		seedProductionCountsCorpus(t, corpusDB)
		if _, err := corpusDB.FillPriorityMembers(ctx); err != nil {
			t.Fatalf("fill production counts corpus: %v", err)
		}
		report := requirePriorityMembersEqual(t, corpusDB, "production counts corpus after fill")
		t.Logf("production corpus census: table=%d walk=%d md5=%s", report.TableCount, report.WalkCount, report.TableDigest)
		if report.TableCount < 10000 {
			t.Fatalf("corpus produced only %d membership pairs, want production-scale (>10,000)", report.TableCount)
		}
		// Apply live trigger mutations on top of the production-scale corpus and re-verify.
		writeAdvance(t, corpusDB, "PROD-1", "p-01", false)
		reparentIssue(t, corpusDB, "PROD-500", nil)
		requirePriorityMembersEqual(t, corpusDB, "production counts corpus after live mutations")
	})
}

// seedProductionCountsCorpus writes 17,646 issues in 1,524 trees, 14 live priorities and 899
// asserted `advances` tuples, matching production's counts, on database, which is at the schema
// before the stored priority membership (openBefore), and then applies the
// membership's migrations. The largest priority, p-01, holds 3,617 issues: PROD-1's tree of 2,977
// and the trees of its 64 other relations.
func seedProductionCountsCorpus(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	// The corpus is written before the projection's migrations, so the bulk inserts below fire no
	// trigger, and FillPriorityMembers then fills it as it fills a deployment's rows.
	seedPriorityProject(t, database, "PROD")
	// The 14 priorities, p-01..p-14, that the 899 advances relations below are dealt to.
	for i := 1; i <= 14; i++ {
		createPriorityNode(t, database, fmt.Sprintf("p-%02d", i))
	}

	// Writes the 17,646 issues, their deepening and the 899 tuples with statement_timeout off; the
	// migrations and FillPriorityMembers under test keep the role's default.
	if err := storetest.WithoutStatementTimeout(ctx, database.Pool, func(tx pgx.Tx) error {
		// 17,646 issues in 1,524 trees, whose roots are PROD-1 and PROD-2978..4500. PROD-2..2977
		// make PROD-1's tree of 2,977 issues, three children to a parent and 7 links deep, and
		// PROD-4501..17646 are children of the other roots until the update below deepens them.
		if _, err := tx.Exec(ctx, `
			insert into issues (key, project_key, number, title, parent_key, created_by, rank)
			select 'PROD-' || n,
			       'PROD',
			       n,
			       'Prod issue ' || n,
			       case
			         when n = 1 then null
			         when n <= 2977 then 'PROD-' || ((n - 2) / 3 + 1)
			         when n <= 4500 then null
			         else 'PROD-' || (2978 + (n - 4501) % 1523)
			       end,
			       '{"kind":"user","id":"alice"}',
			       lpad(n::text, 8, '0')
			from generate_series(1, 17646) n
		`); err != nil {
			return fmt.Errorf("seed 17646 issues: %w", err)
		}
		// Deepen the other trees with a single update: each issue above PROD-6000 moves under the
		// issue 1,500 below it, so the deepest issue is 9 links below its root, a tree of 10 levels.
		if _, err := tx.Exec(ctx, `
			update issues
			set parent_key = 'PROD-' || (number - 1500)
			where project_key = 'PROD' and number > 6000
		`); err != nil {
			return fmt.Errorf("deepen corpus trees: %w", err)
		}
		// 899 asserted advances relations, dealt to p-01..p-14 in turn: the first on PROD-1, the
		// rest on PROD-2979..3876, each the root of a tree of 10 issues. p-01 takes 65 of them,
		// PROD-1 and 64 others, so it holds 2,977 + 640 = 3,617 issues.
		if _, err := tx.Exec(ctx, `
			insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			select 'issue',
			       case when n = 1 then 'PROD-1' else 'PROD-' || (2977 + n) end,
			       'advances',
			       'priority',
			       'p-' || lpad((((n - 1) % 14) + 1)::text, 2, '0'),
			       now(),
			       '{"kind":"user","id":"alice"}',
			       0,
			       true
			from generate_series(1, 899) n
		`); err != nil {
			return fmt.Errorf("seed 899 advances tuples: %w", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate corpus database: %v", err)
	}
}

// firstPriorityMembersMigration is the first of the stored priority membership's three migrations,
// 20261203101732 to 20261203101734.
const firstPriorityMembersMigration = 20261203101732

// priorityMembersFillWaitingLine is the line FillPriorityMembers logs once, when it begins to wait
// for the transactions older than the migration: the text of the store package's constant of the
// same name.
const priorityMembersFillWaitingLine = "dispatch: the priority_members fill is waiting for transactions older than the migration"

// versionBefore is the version of the migration that sorts right before first, read from the
// store package's migration files as the store package's migrationBefore reads them: the schema of
// a release that does not carry the migrations from first on.
func versionBefore(t *testing.T, first int) int {
	t.Helper()
	entries, err := os.ReadDir("../store/migrations")
	if err != nil {
		t.Fatalf("read the migrations directory: %v", err)
	}
	before := 0
	for _, entry := range entries {
		digits, _, _ := strings.Cut(entry.Name(), "_")
		number, err := strconv.Atoi(digits)
		if err != nil {
			t.Fatalf("%s: %v", entry.Name(), err)
		}
		if number < first && number > before {
			before = number
		}
	}
	if before == 0 {
		t.Fatalf("no migration sorts before %d", first)
	}
	return before
}

// openBefore is a store this tree's runner migrated through the version before first
// (versionBefore) and no further, so a test can write rows the triggers of the migrations from
// first on never saw, as a deployment holds them before that release, and then apply the
// migrations with database.Migrate. label names the template the store is a copy of.
func openBefore(t *testing.T, first int, label string) *store.Store {
	t.Helper()
	before := versionBefore(t, first)
	return storetest.OpenFrom(t, fmt.Sprintf("this tree's runner through %d (%s)", before, label), func(databaseURL string) error {
		ctx := context.Background()
		database, err := store.Open(ctx, databaseURL)
		if err != nil {
			return fmt.Errorf("open the database: %w", err)
		}
		defer database.Pool.Close()
		return database.MigrateThrough(ctx, before)
	})
}

// TestConcurrentReparentAndAncestorAssertLeavePriorityMembersEqualToTheWalk: two concurrent
// transactions — Tx A reparenting Y under X, and Tx B asserting a priority P on an ancestor A of X
// — execute their DML before either commits, and then commit in both launch orders. With the
// deferred constraint triggers serialized by the shared advisory transaction lock, every round
// ends with zero census differences.
//
// Negative control: removing the advisory lock from priority_members_recompute allows both
// deferred triggers to read before either transaction commits, leaving Y and its subtree missing
// from priority_members and failing the census immediately.
func TestConcurrentReparentAndAncestorAssertLeavePriorityMembersEqualToTheWalk(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedPriorityProject(t, database, "CONC")
	raceMoveAgainstAncestorWrite(t, database, "CONC", [2]string{"reparent_first", "assert_first"},
		func(ctx context.Context, tx pgx.Tx, round racedRound) error {
			if err := prioritystore.Advance(ctx, tx, round.ancestor, round.priority, priorityMembersActor, time.Now().UTC()); err != nil {
				return fmt.Errorf("assert %s on ancestor %s: %w", round.priority, round.ancestor, err)
			}
			return nil
		},
		func(t *testing.T, round racedRound, stage string) {
			requirePriorityMembersEqual(t, database, stage)
			if ok, own, inh := readMemberRow(t, database, round.priority, round.y); !ok || own || !inh {
				t.Fatalf("%s: Y = (%t, own=%t, inh=%t), want (true, false, true)", stage, ok, own, inh)
			}
		})
}

// racedRound is one round of raceMoveAgainstAncestorWrite: the round's priority, the ancestor A,
// X under it, and Y, which moves under X.
type racedRound struct {
	priority, ancestor, x, y string
}

// raceMoveAgainstAncestorWrite runs six rounds of two concurrent transactions over project in each
// of two launch orders, which orders names: in the first the move commits first, in the second the
// ancestor's write. Each round makes its priority, A, X under it and Y, and the two transactions:
// one moves Y under X, the other writes A (write). Both perform their statements before either
// commits, and then commit at once, the one the order puts first a millisecond ahead of the other.
// check then holds the round's result, which stage names.
func raceMoveAgainstAncestorWrite(t *testing.T, database *store.Store, project string, orders [2]string, write func(context.Context, pgx.Tx, racedRound) error, check func(*testing.T, racedRound, string)) {
	t.Helper()
	ctx := context.Background()
	// Give A and Y substantial subtrees (150 descendants each) so each recompute performs real
	// work during COMMIT, making an unlocked race overlap deterministically rather than by luck.
	const subtreeSize = 150
	for order, commitOrder := range orders {
		t.Run(commitOrder, func(t *testing.T) {
			// The second order's issues take numbers above the first's.
			offset := 100000 * order
			for round := range 6 {
				base := 10000*(round+1) + offset
				r := racedRound{priority: fmt.Sprintf("%s-%s-%d", strings.ToLower(project), commitOrder, round)}
				createPriorityNode(t, database, r.priority)
				r.ancestor = insertPriorityIssue(t, database, project, base+1, nil)
				r.x = insertPriorityIssue(t, database, project, base+2, &r.ancestor)
				r.y = insertPriorityIssue(t, database, project, base+3, nil)

				// Bulk-insert descendants under A and Y.
				for _, subtree := range []struct {
					from   int
					parent string
				}{{base + 10, r.ancestor}, {base + 500, r.y}} {
					if _, err := database.Pool.Exec(ctx, `
						insert into issues (key, project_key, number, title, parent_key, created_by, rank)
						select $4::text || '-' || ($1::int + n), $4::text, $1::int + n, 'Sub ' || n, $2, '{"kind":"user","id":"alice"}', lpad(($1::int + n)::text, 8, '0')
						from generate_series(1, $3::int) n
					`, subtree.from, subtree.parent, subtreeSize, project); err != nil {
						t.Fatalf("seed the subtree under %s: %v", subtree.parent, err)
					}
				}

				txMove, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin the move: %v", err)
				}
				txAncestor, err := database.Pool.Begin(ctx)
				if err != nil {
					_ = txMove.Rollback(ctx)
					t.Fatalf("begin the ancestor's write: %v", err)
				}

				// Both transactions perform their DML before either commits.
				if _, err := txMove.Exec(ctx, `update issues set parent_key = $1 where key = $2`, r.x, r.y); err != nil {
					_ = txMove.Rollback(ctx)
					_ = txAncestor.Rollback(ctx)
					t.Fatalf("move Y under X: %v", err)
				}
				if err := write(ctx, txAncestor, r); err != nil {
					_ = txMove.Rollback(ctx)
					_ = txAncestor.Rollback(ctx)
					t.Fatal(err)
				}

				// Commit concurrently in the requested launch order.
				start := make(chan struct{})
				errs := make(chan error, 2)
				commitTx := func(name string, tx pgx.Tx, delay time.Duration) {
					<-start
					if delay > 0 {
						time.Sleep(delay)
					}
					if err := tx.Commit(ctx); err != nil {
						errs <- fmt.Errorf("%s commit: %w", name, err)
						return
					}
					errs <- nil
				}
				var moveDelay, ancestorDelay time.Duration
				if order == 0 {
					ancestorDelay = time.Millisecond
				} else {
					moveDelay = time.Millisecond
				}
				go commitTx("move", txMove, moveDelay)
				go commitTx("ancestor", txAncestor, ancestorDelay)
				close(start)

				for range 2 {
					if err := testwait.Receive(t, "concurrent commit", errs); err != nil {
						t.Fatal(err)
					}
				}

				check(t, r, fmt.Sprintf("%s round %d", commitOrder, round))
			}
		})
	}
}

// TestPriorityMembersFillBackfillsPreMigrationRowsWhileWritesContinue seeds a database before
// migrations 20261203101732, 20261203101733 and 20261203101734 exist, holds an older transaction
// open across the migrations, confirms priority_members_fill.done reads false before the fill runs,
// starts the fill and requires that it waits for the older transaction (it has not returned, and
// done still reads false), ends that transaction, runs concurrent live writes (asserts, retracts,
// reparents, new children) on another connection while the batched fill runs, and proves done
// reads true and zero census differences at the end.
//
// It stays serial: it reads the fill's log through the default logger, which a fill in another
// test of this package would write to as well.
//
// Negative control: a FillPriorityMembers that skips its wait for the transactions older than the
// migration records itself done while oldTx is still open, and the test fails with
// `PriorityMembersFillDone = true while the pre-migration transaction was still open, want false`.
func TestPriorityMembersFillBackfillsPreMigrationRowsWhileWritesContinue(t *testing.T) {
	ctx := context.Background()
	database := openBefore(t, firstPriorityMembersMigration, "openBeforePriorityMembers")

	seedPriorityProject(t, database, "FILL")
	createPriorityNode(t, database, "fill-p1")
	createPriorityNode(t, database, "fill-p2")
	createPriorityNode(t, database, "fill-p3")

	// Seed 1,200 pre-migration issues across multiple batches (> 2 * PriorityMembersBatch) in
	// trees of depth 4, plus pre-migration advances tuples.
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, parent_key, created_by, rank)
		select 'FILL-' || lpad(n::text, 4, '0'),
		       'FILL',
		       n,
		       'Pre-migration ' || n,
		       case when n <= 100 then null else 'FILL-' || lpad(((n - 1) / 3)::text, 4, '0') end,
		       '{"kind":"user","id":"alice"}',
		       lpad(n::text, 8, '0')
		from generate_series(1, 1200) n
	`); err != nil {
		t.Fatalf("seed 1200 pre-migration issues: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		select 'issue',
		       'FILL-' || lpad(n::text, 4, '0'),
		       'advances',
		       'priority',
		       case when n % 2 = 0 then 'fill-p1' else 'fill-p2' end,
		       now(),
		       '{"kind":"user","id":"alice"}',
		       0,
		       true
		from generate_series(1, 60) n
	`); err != nil {
		t.Fatalf("seed pre-migration advances tuples: %v", err)
	}

	fillWhileWritesContinue(t, database, fillRace{
		name:        "PriorityMembersFill",
		fill:        (*store.Store).FillPriorityMembers,
		done:        (*store.Store).PriorityMembersFillDone,
		waitingLine: priorityMembersFillWaitingLine,
	}, func(ctx context.Context, tx pgx.Tx, i int) error {
		issueA := fmt.Sprintf("FILL-%04d", 10+i)
		issueB := fmt.Sprintf("FILL-%04d", 700+i)
		parent := fmt.Sprintf("FILL-%04d", 1+(i%10))
		if err := prioritystore.Advance(ctx, tx, issueA, "fill-p3", priorityMembersActor, time.Now().UTC()); err != nil {
			return fmt.Errorf("live assert %d: %w", i, err)
		}
		if i%3 == 0 {
			if err := prioritystore.Retract(ctx, tx, fmt.Sprintf("FILL-%04d", 2+i), "fill-p1", priorityMembersActor, time.Now().UTC()); err != nil {
				return fmt.Errorf("live retract %d: %w", i, err)
			}
		}
		if _, err := tx.Exec(ctx, `update issues set parent_key = $1 where key = $2`, parent, issueB); err != nil {
			return fmt.Errorf("live reparent %d: %w", i, err)
		}
		newNum := 2000 + i
		if _, err := tx.Exec(ctx, `
			insert into issues (key, project_key, number, title, parent_key, created_by, rank)
			values ($1, 'FILL', $2, 'Live child', $3, '{"kind":"user","id":"alice"}', $4)
		`, fmt.Sprintf("FILL-%04d", newNum), newNum, parent, fmt.Sprintf("%08d", newNum)); err != nil {
			return fmt.Errorf("live child insert %d: %w", i, err)
		}
		return nil
	})

	report := requirePriorityMembersEqual(t, database, "after fill with concurrent live writes")
	t.Logf("fill census: table=%d walk=%d md5=%s", report.TableCount, report.WalkCount, report.TableDigest)
	if report.TableCount == 0 {
		t.Fatal("expected non-empty priority_members after fill")
	}
}

// fillRace is a projection's boot fill as fillWhileWritesContinue drives it: its name, the fill, the
// read of whether its record reads done, and the line it logs once it begins to wait for the
// transactions older than the migration.
type fillRace struct {
	name        string
	fill        func(*store.Store, context.Context) (int64, error)
	done        func(*store.Store, context.Context) (bool, error)
	waitingLine string
}

// fillWhileWritesContinue holds an older transaction open across the migrations database has yet
// to apply, applies them, and requires fill's record to read not done before the fill runs; it
// then starts the fill and requires that it waits for the older transaction (it has not returned,
// and its record still reads not done), ends that transaction, and runs 25 live writes on another
// connection while the batched fill runs, each write (live) in a transaction of its own. It fails
// the test unless the fill and every write succeed and the record then reads done.
func fillWhileWritesContinue(t *testing.T, database *store.Store, fill fillRace, live func(context.Context, pgx.Tx, int) error) {
	t.Helper()
	ctx := context.Background()
	done := func(when string) bool {
		t.Helper()
		read, err := fill.done(database, ctx)
		if err != nil {
			t.Fatalf("read %sDone %s: %v", fill.name, when, err)
		}
		return read
	}

	// Hold a pre-migration transaction with an assigned xid across the migration so the fill must
	// wait for pg_snapshot_xmin(pg_current_snapshot()) > migration_xid.
	oldConn, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect the pre-migration transaction: %v", err)
	}
	defer oldConn.Close(ctx)
	oldTx, err := oldConn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the pre-migration transaction: %v", err)
	}
	defer oldTx.Rollback(ctx)
	if _, err := oldTx.Exec(ctx, `select pg_current_xact_id()`); err != nil {
		t.Fatalf("assign an xid to the pre-migration transaction: %v", err)
	}

	// Apply the projection's migrations.
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("apply the migrations: %v", err)
	}
	if done("right after the migrations") {
		t.Fatalf("%sDone = true before the fill ran, want false", fill.name)
	}

	// Start the fill and wait until it has reached its wait for oldTx, which it says by the line
	// it logs once it begins to wait (the store's tests of each fill's wait read it the same way),
	// or has returned. oldTx is still open, so the fill's record must still read not done and the
	// fill must not have returned: a fill that does not wait for the transactions older than the
	// migration batches through at once and records itself done.
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	fillResult := make(chan error, 1)
	go func() {
		_, err := fill.fill(database, ctx)
		fillResult <- err
	}()
	var returned bool
	var returnedErr error
	testwait.Eventually(t, "the fill to reach its wait for the pre-migration transaction, or to return", func() bool {
		for _, record := range records.Records() {
			if record.Message == fill.waitingLine {
				return true
			}
		}
		select {
		case returnedErr = <-fillResult:
			returned = true
			return true
		default:
			return false
		}
	})
	if done("while the fill waits for the pre-migration transaction") {
		t.Fatalf("%sDone = true while the pre-migration transaction was still open, want false", fill.name)
	}
	if returned {
		t.Fatalf("the fill returned (%v) while the pre-migration transaction was still open", returnedErr)
	}
	select {
	case err := <-fillResult:
		t.Fatalf("the fill returned (%v) while the pre-migration transaction was still open", err)
	default:
	}

	// End oldTx, which the fill waits for, and concurrently drive live writes on another
	// connection while the fill runs.
	if err := oldTx.Commit(ctx); err != nil {
		t.Fatalf("commit the pre-migration transaction: %v", err)
	}
	var writers sync.WaitGroup
	writeErrs := make(chan error, 1)
	writers.Add(1)
	go func() {
		defer writers.Done()
		for i := range 25 {
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				writeErrs <- fmt.Errorf("begin live write %d: %w", i, err)
				return
			}
			if err := live(ctx, tx, i); err != nil {
				_ = tx.Rollback(ctx)
				writeErrs <- err
				return
			}
			if err := tx.Commit(ctx); err != nil {
				writeErrs <- fmt.Errorf("commit live write %d: %w", i, err)
				return
			}
		}
		writeErrs <- nil
	}()

	if err := testwait.Receive(t, "the fill to finish", fillResult); err != nil {
		t.Fatalf("the fill failed: %v", err)
	}
	writers.Wait()
	if err := <-writeErrs; err != nil {
		t.Fatalf("the concurrent live writer failed: %v", err)
	}
	if !done("after the fill") {
		t.Fatalf("%sDone = false after the fill completed, want true", fill.name)
	}
}
