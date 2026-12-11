package graphcensus

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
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
	"github.com/sjawhar/envoy/internal/dispatch/storesmove"
	"github.com/sjawhar/envoy/internal/dispatch/storesmove/storesmovetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

var priorityMembersActor = model.Actor{Kind: "user", ID: "alice"}

// projectionCensus is the census of one stored projection against its walk, as
// CensusPriorityMembers and CensusIssueResolved answer it.
type projectionCensus interface {
	Equal() bool
	Write(io.Writer)
}

// requireCensusEqual answers a helper that takes census, the census of one stored projection,
// table, over a database, fails the test with the census's lines unless the table equals its walk,
// and answers the report. stage names the write before it.
func requireCensusEqual[P projectionCensus](table string, census func(context.Context, *store.Store) (P, error)) func(*testing.T, *store.Store, string) P {
	return func(t *testing.T, database *store.Store, stage string) P {
		t.Helper()
		report, err := census(context.Background(), database)
		if err != nil {
			t.Fatalf("%s: take the census of %s: %v", stage, table, err)
		}
		if !report.Equal() {
			var buf bytes.Buffer
			report.Write(&buf)
			t.Fatalf("%s: %s disagrees with the walk:\n%s", stage, table, buf.String())
		}
		return report
	}
}

// requirePriorityMembersEqual holds priority_members to its walk and its issues' fields
// (CensusPriorityMembers), and requireIssueResolvedEqual issue_resolved to its walks
// (CensusIssueResolved).
var (
	requirePriorityMembersEqual = requireCensusEqual("priority_members", CensusPriorityMembers)
	requireIssueResolvedEqual   = requireCensusEqual("issue_resolved", CensusIssueResolved)
)

// movedProjectionTemplate includes the boot swap, which installs the graph-backed recompute
// and its triggers. Migration-stage fixtures keep openBefore and the legacy writers below.
var movedProjectionTemplate = storetest.Filled{
	Key: "graphcensus projections after stores move",
	Fill: func(ctx context.Context, database *store.Store) error {
		_, err := storesmove.Move(ctx, database.Pool.Config().ConnString(), storesmove.Options{})
		return err
	},
}

func openMovedProjectionStore(t testing.TB) *store.Store {
	t.Helper()
	return storetest.OpenFilled(t, movedProjectionTemplate)
}

func moveProjectionStores(t *testing.T, database *store.Store) {
	t.Helper()
	result, err := storesmove.Move(context.Background(), database.Pool.Config().ConnString(), storesmove.Options{})
	if err != nil {
		t.Fatalf("move the projection fixture's stores: %v", err)
	}
	if !result.Moved {
		t.Fatal("the projection fixture's stores were already moved")
	}
}

func createLegacyPriorityNode(t *testing.T, database *store.Store, id string) {
	t.Helper()
	ctx := context.Background()
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		storesmovetest.CreatePriority(t, tx, id, map[string]string{
			"title": "Priority " + id, "rank": "a0",
		}, priorityMembersActor, time.Now().UTC())
		return nil
	}); err != nil {
		t.Fatalf("create pre-move priority %s: %v", id, err)
	}
}

// advanceLegacyPriority is the old writer's one append. It returns errors because fill-race
// callbacks run on a goroutine and must hand failures back rather than call Fatal there.
func advanceLegacyPriority(ctx context.Context, executor execer, issueKey, priorityID string, asserted bool) error {
	_, err := executor.Exec(ctx, `
		insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		values ('issue', $1, 'advances', 'priority', $2, $3, $4::jsonb, 0, $5)`,
		issueKey, priorityID, time.Now().UTC(), priorityMembersActor, asserted)
	return err
}

func writeLegacyAdvance(t *testing.T, database *store.Store, issueKey, priorityID string, asserted bool) {
	t.Helper()
	ctx := context.Background()
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		return advanceLegacyPriority(ctx, tx, issueKey, priorityID, asserted)
	}); err != nil {
		t.Fatalf("pre-move advance(%t) %s -> %s: %v", asserted, issueKey, priorityID, err)
	}
}

func seedPriorityProject(t *testing.T, database *store.Store, project string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into projects (key, name, default_assignee) values ($1, $1, 'alice@d.example')
		on conflict (key) do nothing
	`, project); err != nil {
		t.Fatalf("seed project %s: %v", project, err)
	}
}

// execer is what insertIssue writes through: a transaction of the test's (pgx.Tx) or the store's
// pool.
type execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// insertIssue inserts the issue number of project, under parent where it is not nil, through
// executor, and answers its key.
func insertIssue(t *testing.T, ctx context.Context, executor execer, project string, number int, parent *string) string {
	t.Helper()
	key := fmt.Sprintf("%s-%d", project, number)
	if _, err := executor.Exec(ctx, `
		insert into issues (key, project_key, number, title, parent_key, created_by, rank)
		values ($1, $2, $3, $4, $5, '{"kind":"user","id":"alice"}', $6)
	`, key, project, number, "Issue "+key, parent, fmt.Sprintf("%08d", number)); err != nil {
		t.Fatalf("insert issue %s: %v", key, err)
	}
	return key
}

// insertPriorityIssue is insertIssue on the store's pool, outside any transaction of the test's.
func insertPriorityIssue(t *testing.T, database *store.Store, project string, number int, parent *string) string {
	t.Helper()
	return insertIssue(t, context.Background(), database.Pool, project, number, parent)
}

func createPriorityNode(t *testing.T, database *store.Store, id string) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin create priority %s: %v", id, err)
	}
	defer tx.Rollback(ctx)
	if err := prioritystore.Create(ctx, tx, id, prioritystore.Attributes{
		Title: "Priority " + id,
		Rank:  "a0",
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
// made gone, a seed under a seed, a tuple naming a missing issue — and that an update of issues
// naming no value the table follows does not fire a trigger, while a write to a source under
// REPEATABLE READ is refused naming READ COMMITTED. It also runs the census over a corpus at
// production's counts (17,646 issues, 14 priorities, 899 relations), whose largest priority holds
// 3,617 issues.
func TestPriorityMembersEqualsTheWalkAfterEveryWriteKind(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMovedProjectionStore(t)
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

	// 11. An update of issues that names neither parent_key nor a value the table stores fires no
	// trigger (succeeds under REPEATABLE READ), whereas a parent_key update under REPEATABLE READ is
	// refused naming READ COMMITTED. An event append's update moves last_seq, which the table
	// stores since 20261206010100, so it fires that pair's trigger and is held under REPEATABLE READ
	// in TestPriorityMembersKeepTheirIssueFieldsAfterEveryWriteKind.
	rrEventTx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatalf("begin repeatable-read update: %v", err)
	}
	if _, err := rrEventTx.Exec(ctx, `update issues set updated_at = now() where key = $1`, root); err != nil {
		_ = rrEventTx.Rollback(ctx)
		t.Fatalf("update of updated_at under REPEATABLE READ: %v", err)
	}
	if err := rrEventTx.Commit(ctx); err != nil {
		t.Fatalf("commit an update of updated_at under REPEATABLE READ failed (a trigger fired on an update that names no stored value): %v", err)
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
		report := requireLegacyPriorityMembersEqual(t, corpusDB, "production counts corpus after fill")
		t.Logf("production corpus census: table=%d walk=%d md5=%s", report.TableCount, report.WalkCount, report.TableDigest)
		if report.TableCount < 10000 {
			t.Fatalf("corpus produced only %d membership pairs, want production-scale (>10,000)", report.TableCount)
		}
		moveProjectionStores(t, corpusDB)
		requirePriorityMembersEqual(t, corpusDB, "production counts corpus after the boot move")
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

	// 17,646 issues in 1,524 trees, whose roots are PROD-1 and PROD-2978..4500. PROD-2..2977 make
	// PROD-1's tree of 2,977 issues, three children to a parent and 7 links deep, and
	// PROD-4501..17646 are children of the other roots until the update below deepens them.
	if _, err := database.Pool.Exec(ctx, `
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
		t.Fatalf("seed 17646 issues: %v", err)
	}
	// Deepen the other trees with a single update: each issue above PROD-6000 moves under the issue
	// 1,500 below it, so the deepest issue is 9 links below its root, a tree of 10 levels.
	if _, err := database.Pool.Exec(ctx, `
		update issues
		set parent_key = 'PROD-' || (number - 1500)
		where project_key = 'PROD' and number > 6000
	`); err != nil {
		t.Fatalf("deepen corpus trees: %v", err)
	}

	// 14 priorities and 899 asserted advances relations, dealt to p-01..p-14 in turn: the first on
	// PROD-1, the rest on PROD-2979..3876, each the root of a tree of 10 issues. p-01 takes 65 of
	// them, PROD-1 and 64 others, so it holds 2,977 + 640 = 3,617 issues.
	for i := 1; i <= 14; i++ {
		createLegacyPriorityNode(t, database, fmt.Sprintf("p-%02d", i))
	}
	if _, err := database.Pool.Exec(ctx, `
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
		t.Fatalf("seed 899 advances tuples: %v", err)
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

// TestConcurrentReparentAndAncestorAssertLeavePriorityMembersEqualToTheWalk: five concurrent
// transactions — Tx A reparenting Y under X, Tx B asserting a priority P on an ancestor A of X,
// Tx C moving the status of, closing and claiming issues under A and under Y, Tx D appending an
// event to issues under A and under Y as an append writes issues (last_seq and its newest-event
// pair), and Tx E moving the status of issues under A and under Y and appending an event to the
// same issues in one transaction, as PATCH /api/v1/issues/{key} does, whose rows the first two
// recompute and insert — execute their DML before any commits, and then commit in five launch
// orders, each of the five first. With the recomputes of Tx A and Tx B taking the advisory
// transaction lock exclusive and the deferred triggers of Tx C, Tx D and Tx E (20261206010101)
// taking it shared, every round ends with zero census differences, the fields and the pair each
// row stores included, so no append's pair is lost to a recompute that read its issue before the
// append committed, and no commit deadlocks: Tx C, Tx D and Tx E write the rows of disjoint issues
// beside each other, each after every recompute committed before it, and hold the issues rows they
// moved, which no holder of the lock locks. Tx E is the case where one transaction fires both of
// those triggers while Tx A's recompute rewrites the same issues' rows: it holds no row of
// priority_members while it waits for the lock, since both its triggers write those rows only once
// they hold it.
//
// Negative controls: removing the advisory lock from priority_members_recompute allows the
// deferred triggers to read before the others commit, leaving Y and its subtree missing from
// priority_members, or a row with the fields its issue held before Tx C, and failing the census
// immediately; removing it from issues_priority_members_pair leaves the rows a recompute rewrote
// while Tx D waited with the pair before Tx D's append, and the census names them.
func TestConcurrentReparentAndAncestorAssertLeavePriorityMembersEqualToTheWalk(t *testing.T) {
	t.Parallel()
	database := openMovedProjectionStore(t)
	seedPriorityProject(t, database, "CONC")
	// fieldsMoved is how many issues of each subtree Tx C writes the fields of, Tx D appends to
	// the next as many, and Tx E moves and appends to the as many after those.
	const fieldsMoved = 40
	raceMoveAgainstAncestorWrite(t, database, "CONC",
		[]racedWrite{
			{"assert", func(ctx context.Context, tx pgx.Tx, round racedRound) error {
				if err := prioritystore.Advance(ctx, tx, round.ancestor, round.priority, priorityMembersActor, time.Now().UTC()); err != nil {
					return fmt.Errorf("assert %s on ancestor %s: %w", round.priority, round.ancestor, err)
				}
				return nil
			}},
			{"fields", func(ctx context.Context, tx pgx.Tx, round racedRound) error {
				for _, write := range []struct {
					what, sql string
					first     int
				}{
					{"move the status of and claim issues under Y", `
						update issues set status = 'in_progress', claimed_by = '{"kind":"user","id":"alice"}', claimed_at = now()
						where project_key = 'CONC' and number between $1::int + 1 and $1::int + $2::int`, round.underY},
					{"close issues under A", `
						update issues set status = 'done', closed_at = now()
						where project_key = 'CONC' and number between $1::int + 1 and $1::int + $2::int`, round.underA},
				} {
					if _, err := tx.Exec(ctx, write.sql, write.first, fieldsMoved); err != nil {
						return fmt.Errorf("%s: %w", write.what, err)
					}
				}
				return nil
			}},
			// Tx D appends to the next fieldsMoved issues of each subtree as an append writes
			// issues (events/broker.go): last_seq and the newest-event pair, in one update.
			{"append", func(ctx context.Context, tx pgx.Tx, round racedRound) error {
				for _, first := range []int{round.underY + fieldsMoved, round.underA + fieldsMoved} {
					if _, err := tx.Exec(ctx, `
						update issues set last_seq = last_seq + 1, last_event_at = clock_timestamp(), last_event_at_seq = last_seq + 1
						where project_key = 'CONC' and number between $1::int + 1 and $1::int + $2::int`, first, fieldsMoved); err != nil {
						return fmt.Errorf("append to the issues from %d: %w", first, err)
					}
				}
				return nil
			}},
			// Tx E moves the status of the next fieldsMoved issues of each subtree and appends an
			// event to each of them, in one transaction, as a status patch does.
			{"patch", func(ctx context.Context, tx pgx.Tx, round racedRound) error {
				for _, first := range []int{round.underY + 2*fieldsMoved, round.underA + 2*fieldsMoved} {
					for _, write := range []string{
						`update issues set status = 'in_progress'
						where project_key = 'CONC' and number between $1::int + 1 and $1::int + $2::int`,
						`update issues set last_seq = last_seq + 1, last_event_at = clock_timestamp(), last_event_at_seq = last_seq + 1
						where project_key = 'CONC' and number between $1::int + 1 and $1::int + $2::int`,
					} {
						if _, err := tx.Exec(ctx, write, first, fieldsMoved); err != nil {
							return fmt.Errorf("move and append to the issues from %d: %w", first, err)
						}
					}
				}
				return nil
			}},
		},
		[]racedOrder{
			{"reparent_first", []string{"move", "assert", "fields", "append", "patch"}},
			{"assert_first", []string{"assert", "fields", "append", "patch", "move"}},
			{"fields_first", []string{"fields", "append", "patch", "move", "assert"}},
			{"append_first", []string{"append", "patch", "move", "assert", "fields"}},
			{"patch_first", []string{"patch", "move", "assert", "fields", "append"}},
		},
		func(t *testing.T, round racedRound, stage string) {
			requirePriorityMembersEqual(t, database, stage)
			if ok, own, inh := readMemberRow(t, database, round.priority, round.y); !ok || own || !inh {
				t.Fatalf("%s: Y = (%t, own=%t, inh=%t), want (true, false, true)", stage, ok, own, inh)
			}
			for _, from := range []int{round.underY, round.underA, round.underY + fieldsMoved, round.underA + fieldsMoved,
				round.underY + 2*fieldsMoved, round.underA + 2*fieldsMoved} {
				requireStoredFields(t, database, fmt.Sprintf("CONC-%d", from+1), 1, stage)
			}
		})
}

// racedRound is one round of raceMoveAgainstAncestorWrite: the round's priority, the ancestor A,
// X under it, and Y, which moves under X; and the numbers before the first issue of the subtree
// under A (underA) and of the one under Y (underY), each of whose issues takes the next number.
type racedRound struct {
	priority, ancestor, x, y string
	underA, underY           int
}

// racedWrite is one transaction of a round of raceMoveAgainstAncestorWrite beside the move: its
// name, which an order of the commits (racedOrder) names it by, and its statements.
type racedWrite struct {
	name  string
	write func(context.Context, pgx.Tx, racedRound) error
}

// racedOrder is one launch order of the commits of raceMoveAgainstAncestorWrite: the subtest's
// name, and the names of the transactions, "move" and each racedWrite's, in the order their
// commits launch.
type racedOrder struct {
	name    string
	commits []string
}

// raceMoveAgainstAncestorWrite runs six rounds of concurrent transactions over project in each of
// orders, in a subtest of the order's name. Each round makes its priority, A, X under it and Y, and
// 150 issues under A and as many under Y, and the transactions: "move" moves Y under X, and each of
// writes runs its statements, the first of them A's (the ancestor's write). All perform their
// statements before any commits, in that order, and then commit at once, in the order's launch
// order, each a millisecond after the one before it. check then holds the round's result, which
// stage names.
func raceMoveAgainstAncestorWrite(t *testing.T, database *store.Store, project string, writes []racedWrite, orders []racedOrder, check func(*testing.T, racedRound, string)) {
	t.Helper()
	ctx := context.Background()
	// Give A and Y substantial subtrees (150 descendants each) so each recompute performs real
	// work during COMMIT, making an unlocked race overlap deterministically rather than by luck.
	const subtreeSize = 150
	for at, order := range orders {
		t.Run(order.name, func(t *testing.T) {
			// Each order's issues take numbers above the order's before it.
			offset := 100000 * at
			for round := range 6 {
				base := 10000*(round+1) + offset
				r := racedRound{priority: fmt.Sprintf("%s-%s-%d", strings.ToLower(project), order.name, round), underA: base + 10, underY: base + 500}
				createPriorityNode(t, database, r.priority)
				r.ancestor = insertPriorityIssue(t, database, project, base+1, nil)
				r.x = insertPriorityIssue(t, database, project, base+2, &r.ancestor)
				r.y = insertPriorityIssue(t, database, project, base+3, nil)

				// Bulk-insert descendants under A and Y.
				for _, subtree := range []struct {
					from   int
					parent string
				}{{r.underA, r.ancestor}, {r.underY, r.y}} {
					if _, err := database.Pool.Exec(ctx, `
						insert into issues (key, project_key, number, title, parent_key, created_by, rank)
						select $4::text || '-' || ($1::int + n), $4::text, $1::int + n, 'Sub ' || n, $2, '{"kind":"user","id":"alice"}', lpad(($1::int + n)::text, 8, '0')
						from generate_series(1, $3::int) n
					`, subtree.from, subtree.parent, subtreeSize, project); err != nil {
						t.Fatalf("seed the subtree under %s: %v", subtree.parent, err)
					}
				}

				txs := map[string]pgx.Tx{}
				rollback := func() {
					for _, tx := range txs {
						_ = tx.Rollback(ctx)
					}
				}
				begin := func(name string) pgx.Tx {
					tx, err := database.Pool.Begin(ctx)
					if err != nil {
						rollback()
						t.Fatalf("begin the %s: %v", name, err)
					}
					txs[name] = tx
					return tx
				}

				// The transactions perform their DML before any commits.
				if _, err := begin("move").Exec(ctx, `update issues set parent_key = $1 where key = $2`, r.x, r.y); err != nil {
					rollback()
					t.Fatalf("move Y under X: %v", err)
				}
				for _, w := range writes {
					if err := w.write(ctx, begin(w.name), r); err != nil {
						rollback()
						t.Fatal(err)
					}
				}

				// Commit concurrently in the order's launch order.
				start := make(chan struct{})
				errs := make(chan error, len(txs))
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
				for delay, name := range order.commits {
					go commitTx(name, txs[name], time.Duration(delay)*time.Millisecond)
				}
				close(start)

				for range txs {
					if err := testwait.Receive(t, "concurrent commit", errs); err != nil {
						t.Fatal(err)
					}
				}

				check(t, r, fmt.Sprintf("%s round %d", order.name, round))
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
	createLegacyPriorityNode(t, database, "fill-p1")
	createLegacyPriorityNode(t, database, "fill-p2")
	createLegacyPriorityNode(t, database, "fill-p3")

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
		if err := advanceLegacyPriority(ctx, tx, issueA, "fill-p3", true); err != nil {
			return fmt.Errorf("live assert %d: %w", i, err)
		}
		if i%3 == 0 {
			if err := advanceLegacyPriority(ctx, tx, fmt.Sprintf("FILL-%04d", 2+i), "fill-p1", false); err != nil {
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

	report := requireLegacyPriorityMembersEqual(t, database, "after fill with concurrent live writes")
	t.Logf("fill census: table=%d walk=%d md5=%s", report.TableCount, report.WalkCount, report.TableDigest)
	if report.TableCount == 0 {
		t.Fatal("expected non-empty priority_members after fill")
	}
	moveProjectionStores(t, database)
	requirePriorityMembersEqual(t, database, "after the filled stores move at boot")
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
	oldTx := holdOlderTransaction(t, database)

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
	fillResult, returned, returnedErr := startFillUntilWaiting(t, func(ctx context.Context) (int64, error) { return fill.fill(database, ctx) },
		fill.waitingLine, "the fill to reach its wait for the pre-migration transaction, or to return")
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

// holdOlderTransaction begins a transaction on a connection of its own and takes it an id, so a
// fill whose migration comes after it waits for it until it ends. The test's cleanup rolls it back
// where it is still open and closes the connection.
func holdOlderTransaction(t *testing.T, database *store.Store) pgx.Tx {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect a transaction older than the migration: %v", err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin a transaction older than the migration: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if _, err := tx.Exec(ctx, `select pg_current_xact_id()`); err != nil {
		t.Fatalf("take a transaction id older than the migration: %v", err)
	}
	return tx
}

// startFillUntilWaiting starts fill in a goroutine, with the default logger recording into a
// recorder of its own (logtest.SetDefault), and waits, as what says, until the fill has logged
// waitingLine, the line it logs once it begins to wait for the transactions older than its
// migration, or has returned. It answers the channel the fill's error arrives on, and whether the
// fill returned before it logged that line and with what error.
func startFillUntilWaiting(t *testing.T, fill func(context.Context) (int64, error), waitingLine, what string) (fillResult chan error, returned bool, returnedErr error) {
	t.Helper()
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	fillResult = make(chan error, 1)
	go func() {
		_, err := fill(context.Background())
		fillResult <- err
	}()
	testwait.Eventually(t, what, func() bool {
		for _, record := range records.Records() {
			if record.Message == waitingLine {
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
	return fillResult, returned, returnedErr
}

// legacyPriorityMembersCensus reads the pre-move source explicitly. Its relation and descent
// are the prioritystore reads of main at b7563a8277b6f7c0f422231635dc920d5f053ce0, whose
// migrations the historical fill tests exercise. It must not follow current prioritystore
// helpers onto the graph before those tests run the boot swap.
var legacyPriorityMembersCensus = tableWalkCensus{
	table: "priority_members",
	terms: `member_children as materialized (
	select parent_key, key from issues where parent_key is not null
),
members_seed as (
	select newest.from_id as key, newest.to_id as priority
	from (
		select distinct on (t.from_id, t.to_id) t.from_id, t.to_id, t.asserted
		from priority_tuples t
		where t.from_kind = 'issue' and t.kind = 'advances' and t.to_kind = 'priority'
		order by t.from_id, t.to_id, t.seq desc
	) newest
	join issues i on i.key = newest.from_id
	where newest.asserted
),
members_spread as (
	select s.key, s.priority, 0 as depth from members_seed s
	union all
	select c.key, m.priority, m.depth + 1
	from members_spread m join member_children c on c.parent_key = m.key
	where m.depth < 32
)`,
	walk: `select priority as priority_id,
	       key as issue_key,
	       bool_or(depth = 0) as own,
	       bool_or(depth > 0) as inherited
	from members_spread
	group by priority, key`,
	keys:   []string{"priority_id", "issue_key"},
	values: []string{"own", "inherited"},
	digest: `priority_id, issue_key, own::text, inherited::text`,
	sample: `priority_id, issue_key, own, inherited`,
}

// censusLegacyPriorityMembers keeps the production census's transaction, counts, digests,
// samples and stored-field comparison, but takes its pairs from the historical source above.
func censusLegacyPriorityMembers(ctx context.Context, database *store.Store) (*PriorityMembersReport, error) {
	tx, err := beginCensus(ctx, database, legacyPriorityMembersCensus.table)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	walk, err := censusTableWalkIn[PriorityMemberDifference](ctx, tx, legacyPriorityMembersCensus)
	if err != nil {
		return nil, err
	}
	report := &PriorityMembersReport{tableWalkReport: *walk}
	if err := tx.QueryRow(ctx, `select count(*) from (`+priorityMemberFieldsDifferingQuery+`
		) fields_differing`).Scan(&report.FieldsDiffering); err != nil {
		return nil, fmt.Errorf("read pre-move priority_members fields_differing: %w", err)
	}
	if report.FieldsDiffering > 0 {
		diffs, err := readPriorityMemberFieldsDiffs(ctx, tx)
		if err != nil {
			return nil, fmt.Errorf("read pre-move priority_members field samples: %w", err)
		}
		report.ReportedFieldsDiffering = diffs
	}
	return report, nil
}

var requireLegacyPriorityMembersEqual = requireCensusEqual("priority_members before the boot move", censusLegacyPriorityMembers)
