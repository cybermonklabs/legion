package graphcensus

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

var priorityMembersActor = model.Actor{Kind: "user", ID: "alice"}

type projectionCensus interface {
	Equal() bool
	Write(io.Writer)
}

func requireCensusEqual[P projectionCensus](table string, census func(context.Context, Snapshots) (P, error)) func(*testing.T, *store.Store, string) P {
	return func(t *testing.T, database *store.Store, stage string) P {
		t.Helper()
		report, err := census(context.Background(), database.Pool)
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

var (
	requirePriorityMembersEqual = requireCensusEqual("priority_members", CensusPriorityMembers)
	requireIssueResolvedEqual   = requireCensusEqual("issue_resolved", CensusIssueResolved)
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

type execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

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

	writeAdvance(t, database, root, "prio-alpha", true)
	requirePriorityMembersEqual(t, database, "after assert on root")
	if ok, own, inh := readMemberRow(t, database, "prio-alpha", root); !ok || !own || inh {
		t.Fatalf("root = (%t, own=%t, inh=%t), want (true, true, false)", ok, own, inh)
	}
	if ok, own, inh := readMemberRow(t, database, "prio-alpha", grandchild); !ok || own || !inh {
		t.Fatalf("grandchild = (%t, own=%t, inh=%t), want (true, false, true)", ok, own, inh)
	}

	writeAdvance(t, database, root, "prio-alpha", false)
	rep := requirePriorityMembersEqual(t, database, "after retract on root")
	if rep.TableCount != 0 {
		t.Fatalf("table count after retract = %d, want 0", rep.TableCount)
	}

	writeAdvance(t, database, root, "prio-alpha", true)
	requirePriorityMembersEqual(t, database, "after reassert on root")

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

	cycA := insertPriorityIssue(t, database, "MEM", 10, nil)
	cycB := insertPriorityIssue(t, database, "MEM", 11, &cycA)
	cycLeaf := insertPriorityIssue(t, database, "MEM", 12, &cycB)
	writeAdvance(t, database, cycA, "prio-alpha", true)
	reparentIssue(t, database, cycA, &cycB)
	requirePriorityMembersEqual(t, database, "after 2-node cycle reparent")
	if ok, own, inh := readMemberRow(t, database, "prio-alpha", cycA); !ok || !own || !inh {
		t.Fatalf("cycA in 2-node cycle = (%t, own=%t, inh=%t), want (true, true, true)", ok, own, inh)
	}
	if ok, own, inh := readMemberRow(t, database, "prio-alpha", cycLeaf); !ok || own || !inh {
		t.Fatalf("cycLeaf under cycle = (%t, own=%t, inh=%t), want (true, false, true)", ok, own, inh)
	}
	selfNode := insertPriorityIssue(t, database, "MEM", 13, nil)
	writeAdvance(t, database, selfNode, "prio-beta", true)
	reparentIssue(t, database, selfNode, &selfNode)
	requirePriorityMembersEqual(t, database, "after self-loop reparent")
	reparentIssue(t, database, cycA, nil)
	reparentIssue(t, database, selfNode, nil)
	requirePriorityMembersEqual(t, database, "after breaking cycles")

	newChild := insertPriorityIssue(t, database, "MEM", 20, &root)
	requirePriorityMembersEqual(t, database, "after inserting new child issue")
	if ok, own, inh := readMemberRow(t, database, "prio-alpha", newChild); !ok || own || !inh {
		t.Fatalf("newChild = (%t, own=%t, inh=%t), want (true, false, true)", ok, own, inh)
	}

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
	reparentIssue(t, database, chain[2], &chain[0])
	requirePriorityMembersEqual(t, database, "after shortening deep chain")
	if ok, _, inh := readMemberRow(t, database, "prio-alpha", chain[refs.IssueDepthCap+1]); !ok || !inh {
		t.Fatalf("former depth %d should now inherit at depth %d", refs.IssueDepthCap+1, refs.IssueDepthCap)
	}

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

	writeAdvance(t, database, "MEM-999999", "prio-alpha", true)
	requirePriorityMembersEqual(t, database, "after tuple for non-existent issue")
	if ok, _, _ := readMemberRow(t, database, "prio-alpha", "MEM-999999"); ok {
		t.Fatal("non-existent issue entered priority_members")
	}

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
	if err == nil || !store.ReadSQLState(err).Is(pgerrcode.ObjectNotInPrerequisiteState) || !strings.Contains(err.Error(), "READ COMMITTED") {
		t.Fatalf("commit reparent under REPEATABLE READ = %v, want SQLSTATE %s naming READ COMMITTED", err, pgerrcode.ObjectNotInPrerequisiteState)
	}
	requirePriorityMembersEqual(t, database, "after refused REPEATABLE READ reparent")

	t.Run("production counts corpus", func(t *testing.T) {
		t.Parallel()
		corpusDB := storetest.Open(t)
		seedProductionCountsCorpus(t, corpusDB)
		report := requirePriorityMembersEqual(t, corpusDB, "production counts corpus after its recompute")
		t.Logf("production corpus census: table=%d walk=%d md5=%s", report.TableCount, report.WalkCount, report.TableDigest)
		if report.TableCount < 10000 {
			t.Fatalf("corpus produced only %d membership pairs, want production-scale (>10,000)", report.TableCount)
		}
		writeAdvance(t, corpusDB, "PROD-1", "p-01", false)
		reparentIssue(t, corpusDB, "PROD-500", nil)
		requirePriorityMembersEqual(t, corpusDB, "production counts corpus after live mutations")
	})
}

func seedProductionCountsCorpus(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	seedPriorityProject(t, database, "PROD")
	for i := 1; i <= 14; i++ {
		createPriorityNode(t, database, fmt.Sprintf("p-%02d", i))
	}

	// The triggers recompute one issue's subtree for each row written, so the corpus is written with
	// them off and priority_members_recompute, which they call, then stores every issue's rows.
	if err := storetest.WithoutStatementTimeout(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			alter table issues disable trigger user;
			alter table priority_tuples disable trigger user;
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
			from generate_series(1, 17646) n;
		`); err != nil {
			return fmt.Errorf("seed 17646 issues: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			update issues
			set parent_key = 'PROD-' || (number - 1500)
			where project_key = 'PROD' and number > 6000
		`); err != nil {
			return fmt.Errorf("deepen corpus trees: %w", err)
		}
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
		if _, err := tx.Exec(ctx, `
			select priority_members_recompute((select array_agg(key) from issues), null, false);
			alter table issues enable trigger user;
			alter table priority_tuples enable trigger user;
		`); err != nil {
			return fmt.Errorf("store the corpus's membership: %w", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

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

func openBefore(t *testing.T, first int) *store.Store {
	t.Helper()
	before := versionBefore(t, first)
	return storetest.OpenFrom(t, fmt.Sprintf("this tree's runner through %d", before), func(databaseURL string) error {
		ctx := context.Background()
		database, err := store.Open(ctx, databaseURL)
		if err != nil {
			return fmt.Errorf("open the database: %w", err)
		}
		storetest.WithBuildDeadline(database)
		defer database.Pool.Close()
		return database.MigrateThrough(ctx, before)
	})
}

func TestConcurrentReparentAndAncestorAssertLeavePriorityMembersEqualToTheWalk(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedPriorityProject(t, database, "CONC")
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

type racedRound struct {
	priority, ancestor, x, y string
	underA, underY           int
}

type racedWrite struct {
	name  string
	write func(context.Context, pgx.Tx, racedRound) error
}

type racedOrder struct {
	name    string
	commits []string
}

func raceMoveAgainstAncestorWrite(t *testing.T, database *store.Store, project string, writes []racedWrite, orders []racedOrder, check func(*testing.T, racedRound, string)) {
	t.Helper()
	ctx := context.Background()
	const subtreeSize = 150
	t.Run("seed_writes_what_its_triggers_write", func(t *testing.T) {
		requireSubtreeSeedWritesWhatItsTriggersWrite(t, project, subtreeSize)
	})
	for at, order := range orders {
		t.Run(order.name, func(t *testing.T) {
			offset := 100000 * at
			for round := range 6 {
				base := 10000*(round+1) + offset
				r := racedRound{priority: fmt.Sprintf("%s-%s-%d", strings.ToLower(project), order.name, round), underA: base + 10, underY: base + 500}
				createPriorityNode(t, database, r.priority)
				r.ancestor = insertPriorityIssue(t, database, project, base+1, nil)
				r.x = insertPriorityIssue(t, database, project, base+2, &r.ancestor)
				r.y = insertPriorityIssue(t, database, project, base+3, nil)
				seedSubtrees(t, database, project, subtreeSize, subtree{r.underA, r.ancestor}, subtree{r.underY, r.y})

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

// subtree names one batch of seeded issues: the numbers from+1 to from+size, each a child of parent.
type subtree struct {
	from   int
	parent string
}

// insertSubtree inserts $3 issues of the project $4, numbered from $1+1, each a child of $2.
const insertSubtree = `
	insert into issues (key, project_key, number, title, parent_key, created_by, rank)
	select $4::text || '-' || ($1::int + n), $4::text, $1::int + n, 'Sub ' || n, $2, '{"kind":"user","id":"alice"}', lpad(($1::int + n)::text, 8, '0')
	from generate_series(1, $3::int) n`

// subtreeSeedTriggers are the deferred insert triggers on issues that seedSubtrees turns off. At the
// commit each calls, for its one new issue, priority_members_recompute(array[key], null, true) or
// issue_resolved_recompute(array[key], false).
var subtreeSeedTriggers = []string{"issues_priority_members_insert", "issues_issue_resolved_insert"}

// seedSubtrees inserts size issues under each subtree's parent in one transaction. A plain insert
// runs subtreeSeedTriggers once for each new issue, about 2.5 ms of PostgreSQL a row, and the
// 9,000 seeded issues made that about half of
// TestConcurrentReparentAndAncestorAssertLeavePriorityMembersEqualToTheWalk's time. Here the
// transaction turns the two triggers off for the insert, turns them on again, and calls their two
// functions once over every new key, which writes the rows the triggers would write
// (requireSubtreeSeedWritesWhatItsTriggersWrite). Every other trigger fires on each new row as
// before, and every trigger is on when the race that follows the seed runs.
func seedSubtrees(t *testing.T, database *store.Store, project string, size int, subtrees ...subtree) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the subtree seed: %v", err)
	}
	defer tx.Rollback(ctx)
	exec := func(what, sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("seed the subtrees: %s: %v", what, err)
		}
	}
	alter := func(action string) string {
		clauses := make([]string, len(subtreeSeedTriggers))
		for i, name := range subtreeSeedTriggers {
			clauses[i] = action + " trigger " + name
		}
		return "alter table issues " + strings.Join(clauses, ", ")
	}
	exec("turn the per-row recomputes off", alter("disable"))
	var keys []string
	for _, s := range subtrees {
		rows, err := tx.Query(ctx, insertSubtree+" returning key", s.from, s.parent, size, project)
		if err != nil {
			t.Fatalf("seed the subtree under %s: %v", s.parent, err)
		}
		inserted, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("seed the subtree under %s: %v", s.parent, err)
		}
		keys = append(keys, inserted...)
	}
	// ALTER TABLE refuses a table with pending trigger events, and the insert queued those of the
	// deferred triggers that stay on (task_progress_owe_issues): fire them now, as the commit would.
	exec("fire the other deferred triggers", "set constraints all immediate")
	exec("turn the per-row recomputes on", alter("enable"))
	exec("recompute priority_members", "select public.priority_members_recompute($1::text[], null, true)", keys)
	exec("recompute issue_resolved", "select public.issue_resolved_recompute($1::text[], false)", keys)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the subtree seed: %v", err)
	}
	var on int
	if err := database.Pool.QueryRow(ctx, `
		select count(*) from pg_trigger
		where tgrelid = 'public.issues'::regclass and tgname = any($1) and tgenabled = 'O'`, subtreeSeedTriggers).Scan(&on); err != nil {
		t.Fatalf("read the seed's triggers: %v", err)
	}
	if on != len(subtreeSeedTriggers) {
		t.Fatalf("after the subtree seed, %d of %v fire on an insert, want all", on, subtreeSeedTriggers)
	}
}

// requireSubtreeSeedWritesWhatItsTriggersWrite seeds the same issues on two databases, once by a
// plain insert of each subtree, whose triggers recompute each new issue alone, and once by
// seedSubtrees, and requires every row of the two tables those triggers write, priority_members and
// issue_resolved, to be the same on both. The subtrees hang under a parent and under its child, and
// the parent holds an asserted priority, a repository, a priority and a component, so each table
// holds a row of every issue that names them.
func requireSubtreeSeedWritesWhatItsTriggersWrite(t *testing.T, project string, size int) {
	t.Helper()
	ctx := context.Background()
	seeds := []struct {
		name string
		seed func(*testing.T, *store.Store, []subtree)
	}{
		{"a plain insert", func(t *testing.T, database *store.Store, subtrees []subtree) {
			for _, s := range subtrees {
				execIssues(t, database, "seed the subtree under "+s.parent, insertSubtree, s.from, s.parent, size, project)
			}
		}},
		{"seedSubtrees", func(t *testing.T, database *store.Store, subtrees []subtree) {
			seedSubtrees(t, database, project, size, subtrees...)
		}},
	}
	tables := []struct{ name, rows string }{
		{"priority_members", `
			select (to_jsonb(m) - 'created_at' || jsonb_build_object('created_at_is_the_issues', m.created_at = i.created_at))::text
			from priority_members m join issues i on i.key = m.issue_key
			order by m.priority_id, m.issue_key`},
		{"issue_resolved", `select to_jsonb(r)::text from issue_resolved r order by r.issue_key`},
	}
	read := make([][][]string, len(seeds))
	for i, seed := range seeds {
		database := storetest.Open(t)
		seedPriorityProject(t, database, project)
		createPriorityNode(t, database, "seed")
		parent := insertPriorityIssue(t, database, project, 1, nil)
		child := insertPriorityIssue(t, database, project, 2, &parent)
		execIssues(t, database, "give the parent a repository and a priority", `update issues set repo = 'acme/seed', priority = 2 where key = $1`, parent)
		execIssues(t, database, "attach the parent", `insert into issue_components (issue_key, mode, reason) values ($1, 'none', 'Seed')`, parent)
		writeAdvance(t, database, parent, "seed", true)
		seed.seed(t, database, []subtree{{10, parent}, {500, child}})
		for _, table := range tables {
			rows, err := database.Pool.Query(ctx, table.rows)
			if err != nil {
				t.Fatalf("after %s: read %s: %v", seed.name, table.name, err)
			}
			found, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatalf("after %s: read %s: %v", seed.name, table.name, err)
			}
			read[i] = append(read[i], found)
		}
	}
	for j, table := range tables {
		plain, seeded := read[0][j], read[1][j]
		if want := 2*size + 2; len(plain) != want {
			t.Fatalf("after %s, %s holds %d rows, want one for each of the %d issues", seeds[0].name, table.name, len(plain), want)
		}
		if slices.Equal(plain, seeded) {
			continue
		}
		at := 0
		for at < min(len(plain), len(seeded)) && plain[at] == seeded[at] {
			at++
		}
		row := func(rows []string) string {
			if at < len(rows) {
				return rows[at]
			}
			return "no row"
		}
		t.Fatalf("%s: %s wrote %d rows and %s %d; at row %d %s wrote\n  %s\nand %s wrote\n  %s",
			table.name, seeds[0].name, len(plain), seeds[1].name, len(seeded), at, seeds[0].name, row(plain), seeds[1].name, row(seeded))
	}
}
