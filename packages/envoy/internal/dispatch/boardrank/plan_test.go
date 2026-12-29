package boardrank

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func seedBoard(t *testing.T, database *store.Store, cards ...[3]any) {
	t.Helper()
	ctx := context.Background()
	projects := map[string]bool{}
	for _, card := range cards {
		key := card[0].(string)
		project := key[:len(key)-2]
		if !projects[project] {
			projects[project] = true
			if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ($1, $1, 'alice')`, project); err != nil {
				t.Fatalf("seed project %s: %v", project, err)
			}
		}
		if _, err := database.Pool.Exec(ctx, `insert into issues (key, project_key, number, title, created_by, rank, created_at)
			values ($1, $2, $3, $1, '{"kind":"user","id":"alice"}', $4, $5)`,
			key, project, int(key[len(key)-1]-'0'), card[1], time.Date(2026, 1, 1, 0, 0, card[2].(int), 0, time.UTC)); err != nil {
			t.Fatalf("seed issue %s: %v", key, err)
		}
	}
}

func oneOrder(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select key from issues order by rank, created_at, key collate "C"`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var keys []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			t.Fatal(err)
		}
		keys = append(keys, key)
	}
	return keys
}

var everyProject = access.VisibilityArgument(model.Viewer{All: true})

func TestPlanAndAllocateAMoveBetweenEqualNeighboursOfOtherProjects(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seedBoard(t, database, [3]any{"AA-1", "M", 1}, [3]any{"BB-1", "M", 2}, [3]any{"CC-1", "M", 3}, [3]any{"DD-1", "N", 4}, [3]any{"PP-1", "z", 5})
	after, before := "AA-1", "BB-1"
	plan, err := PlanMove(ctx, database.Pool, everyProject, "PP-1", &after, &before)
	if err != nil {
		t.Fatal(err)
	}
	var run []string
	for _, issue := range plan.Run {
		run = append(run, issue.Key)
	}
	if !plan.Renumber || !slices.Equal(run, []string{"BB-1", "CC-1"}) || !slices.Equal(plan.Owners, []string{"BB-1", "CC-1"}) ||
		!slices.Equal(plan.RankProjects, []string{"PP", "BB", "CC"}) {
		t.Fatalf("plan: renumber %t, run %v, owners %v, rank projects %v; want a renumber, run and owners [BB-1 CC-1], rank projects [PP BB CC]",
			plan.Renumber, run, plan.Owners, plan.RankProjects)
	}
	tx := begin(t, database)
	placed, err := Allocate(ctx, tx, everyProject, plan)
	if err != nil {
		t.Fatal(err)
	}
	var xid *string
	if err := tx.QueryRow(ctx, `select pg_current_xact_id_if_assigned()::text`).Scan(&xid); err != nil || xid != nil {
		t.Fatalf("the transaction's id after Allocate: %v (%v), want none: Allocate writes nothing", xid, err)
	}
	if err := WriteRun(ctx, tx, placed.Rewritten); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `update issues set rank = $2 where key = $1`, "PP-1", placed.Rank); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if got, want := oneOrder(t, database), []string{"AA-1", "PP-1", "BB-1", "CC-1", "DD-1"}; !slices.Equal(got, want) {
		t.Fatalf("the one order after the move: %v, want %v", got, want)
	}
	if len(placed.Rewritten) != 2 {
		t.Fatalf("rewritten %+v, want BB-1 and CC-1", placed.Rewritten)
	}
}

func TestAllocateAnswersErrPlanChangedWhenTheRunChanged(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seedBoard(t, database, [3]any{"AA-1", "M", 1}, [3]any{"BB-1", "M", 2}, [3]any{"CC-1", "M", 4}, [3]any{"PP-1", "z", 5})
	after, before := "AA-1", "BB-1"
	plan, err := PlanMove(ctx, database.Pool, everyProject, "PP-1", &after, &before)
	if err != nil {
		t.Fatal(err)
	}
	seedBoard(t, database, [3]any{"DD-1", "M", 3})
	tx := begin(t, database)
	if _, err := Allocate(ctx, tx, everyProject, plan); !errors.Is(err, ErrPlanChanged) {
		t.Fatalf("Allocate after DD-1 joined the run: %v, want ErrPlanChanged", err)
	}
}

// A run that keeps its issues but moves to another rank while the move waits for its locks is a
// changed plan: the keys the plan made stand below the run's old rank.
func TestAllocateAnswersErrPlanChangedWhenTheRunMovedWhole(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seedBoard(t, database, [3]any{"AA-1", "M", 1}, [3]any{"BB-1", "M", 2}, [3]any{"PP-1", "z", 5})
	after, before := "AA-1", "BB-1"
	plan, err := PlanMove(ctx, database.Pool, everyProject, "PP-1", &after, &before)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `update issues set rank = 'N' where rank = 'M'`); err != nil {
		t.Fatal(err)
	}
	tx := begin(t, database)
	if _, err := Allocate(ctx, tx, everyProject, plan); !errors.Is(err, ErrPlanChanged) {
		t.Fatalf("Allocate after the run of AA-1 and BB-1 moved from M to N: %v, want ErrPlanChanged", err)
	}
}

func TestALoneNeighbourLocksTheIssueOnItsOtherSide(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seedBoard(t, database, [3]any{"CC-1", "M", 1}, [3]any{"DD-1", "N", 3}, [3]any{"RR-1", "y", 4})
	after, before := "CC-1", "DD-1"
	for _, row := range []struct {
		name          string
		after, before *string
		owner         string
	}{{"before DD-1", nil, &before, "CC-1"}, {"after CC-1", &after, nil, "DD-1"}} {
		plan, err := PlanMove(ctx, database.Pool, everyProject, "RR-1", row.after, row.before)
		if err != nil {
			t.Fatal(err)
		}
		if plan.Renumber || !slices.Equal(plan.Owners, []string{row.owner}) {
			t.Fatalf("plan of a move %s: renumber %t, owners %v; want an ordinary move that locks %s",
				row.name, plan.Renumber, plan.Owners, row.owner)
		}
	}
	plan, err := PlanMove(ctx, database.Pool, everyProject, "RR-1", nil, &before)
	if err != nil {
		t.Fatal(err)
	}
	seedBoard(t, database, [3]any{"EE-1", "M", 2})
	tx := begin(t, database)
	if _, err := Allocate(ctx, tx, everyProject, plan); !errors.Is(err, ErrPlanChanged) {
		t.Fatalf("Allocate after EE-1 came between CC-1 and DD-1: %v, want ErrPlanChanged", err)
	}
}

func TestNewIssueRankGoesAfterItsProjectsLastIssue(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seedBoard(t, database, [3]any{"XX-1", "M", 1}, [3]any{"XX-2", "N", 2}, [3]any{"YY-1", "zz", 3})
	got, err := NewIssueRank(ctx, database.Pool, "XX", "")
	if err != nil {
		t.Fatal(err)
	}
	if !(got > "N") {
		t.Fatalf("the new issue of XX ranks %q, want after XX's last rank N", got)
	}
}

// A child of XX-1 moved above its parent leaves the parent the last of the two; a new child stands
// after the parent, not after that child.
func TestNewIssueRankGoesAfterItsParentWhenAChildStandsAboveIt(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seedBoard(t, database, [3]any{"XX-1", "M", 1}, [3]any{"XX-2", "A", 2}, [3]any{"XX-3", "T", 3})
	if _, err := database.Pool.Exec(ctx, `update issues set parent_key = 'XX-1' where key = 'XX-2'`); err != nil {
		t.Fatal(err)
	}
	got, err := NewIssueRank(ctx, database.Pool, "XX", "XX-1")
	if err != nil {
		t.Fatal(err)
	}
	if !("M" < got && got < "T") {
		t.Fatalf("a new child of XX-1 ranks %q, want after its parent's rank M and before XX-3's T", got)
	}
}

const (
	keyRank = "0000000000000000001"
	rowTen  = keyRank + "0"
)

func applyMove(t *testing.T, database *store.Store, self string, after, before *string) Plan {
	t.Helper()
	ctx := context.Background()
	plan, err := PlanMove(ctx, database.Pool, everyProject, self, after, before)
	if err != nil {
		t.Fatal(err)
	}
	tx := begin(t, database)
	placed, err := Allocate(ctx, tx, everyProject, plan)
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteRun(ctx, tx, placed.Rewritten); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `update issues set rank = $2 where key = $1`, self, placed.Rank); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return plan
}

func runKeys(plan Plan) []string {
	var keys []string
	for _, issue := range plan.Run {
		keys = append(keys, issue.Key)
	}
	return keys
}

func rankOf(t *testing.T, database *store.Store, key string) string {
	t.Helper()
	var value string
	if err := database.Pool.QueryRow(context.Background(), `select rank from issues where key = $1`, key).Scan(&value); err != nil {
		t.Fatal(err)
	}
	return value
}

// A move to a place where no key fits between the rank below it and the rank above it gives the
// issues of the rank above new ranks, in their order, above the moved issue's; also an issue of
// another project that lies between two named neighbours.
func TestAMoveWhereNoKeyFitsRenumbersTheIssuesOfTheRankAbove(t *testing.T) {
	t.Parallel()
	aa1, aa2, bb1 := "AA-1", "AA-2", "BB-1"
	for _, row := range []struct {
		name          string
		after, before *string
		owners        []string
	}{
		{"after AA-1", &aa1, nil, []string{"BB-1"}},
		{"before BB-1", nil, &bb1, []string{"BB-1", "AA-1"}},
		{"between AA-1 and AA-2", &aa1, &aa2, []string{"BB-1"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			seedBoard(t, database, [3]any{"AA-1", keyRank, 1}, [3]any{"BB-1", rowTen, 2}, [3]any{"AA-2", keyRank + "1", 3}, [3]any{"XX-1", "z", 4})
			plan := applyMove(t, database, "XX-1", row.after, row.before)
			if !plan.Renumber || !slices.Equal(runKeys(plan), []string{"BB-1"}) || !slices.Equal(plan.Owners, row.owners) ||
				!slices.Equal(plan.RankProjects, []string{"XX", "BB"}) {
				t.Fatalf("plan: renumber %t, run %v, owners %v, rank projects %v; want a renumber of run [BB-1], owners %v, rank projects [XX BB]",
					plan.Renumber, runKeys(plan), plan.Owners, plan.RankProjects, row.owners)
			}
			if got, want := oneOrder(t, database), []string{"AA-1", "XX-1", "BB-1", "AA-2"}; !slices.Equal(got, want) {
				t.Fatalf("the one order after the move: %v, want %v", got, want)
			}
		})
	}
}

// A move between two issues of one rank gives the moved issue and the run above it a key each.
// Where fewer fit below the next rank, the run takes in that rank's issues too; where enough fit,
// even in a run of zeros, the run is the equal issues alone.
func TestAMoveBetweenEqualNeighboursTakesInTheRankAboveOnlyWhereTooFewKeysFit(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		cards [][3]any
		run   []string
		order []string
	}{
		{"one key fits below the next rank", [][3]any{{"AA-1", "U", 1}, {"AA-2", "U", 2}, {"BB-1", "U00", 3}, {"CC-1", "V", 4}, {"XX-1", "z", 5}},
			[]string{"AA-2", "BB-1"}, []string{"AA-1", "XX-1", "AA-2", "BB-1", "CC-1"}},
		{"three keys fit below the next rank", [][3]any{{"AA-1", "U", 1}, {"AA-2", "U", 2}, {"AA-3", "U", 3}, {"BB-1", "U0000", 4}, {"XX-1", "z", 5}},
			[]string{"AA-2", "AA-3"}, []string{"AA-1", "XX-1", "AA-2", "AA-3", "BB-1"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			seedBoard(t, database, row.cards...)
			after, before := "AA-1", "AA-2"
			plan := applyMove(t, database, "XX-1", &after, &before)
			if !plan.Renumber || !slices.Equal(runKeys(plan), row.run) {
				t.Fatalf("plan: renumber %t, run %v; want a renumber of run %v", plan.Renumber, runKeys(plan), row.run)
			}
			if got := oneOrder(t, database); !slices.Equal(got, row.order) {
				t.Fatalf("the one order after the move: %v, want %v", got, row.order)
			}
		})
	}
}

// The one key between a rank and that rank followed by two zeros leaves no room on either side of
// it; the moves that come next to it renumber, and every move lands where it was asked to.
func TestMovesNextToTheOneKeyOfTwoZerosLandWhereAsked(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedBoard(t, database, [3]any{"AA-1", keyRank, 1}, [3]any{"AA-2", keyRank + "00", 2}, [3]any{"XX-1", "x", 3}, [3]any{"YY-1", "y", 4}, [3]any{"ZZ-1", "z", 5})
	aa1, aa2 := "AA-1", "AA-2"
	if plan := applyMove(t, database, "XX-1", &aa1, nil); plan.Renumber || rankOf(t, database, "XX-1") != keyRank+"0" {
		t.Fatalf("XX-1 after AA-1: renumber %t, rank %q; want rank %q and no renumber", plan.Renumber, rankOf(t, database, "XX-1"), keyRank+"0")
	}
	if plan := applyMove(t, database, "YY-1", &aa1, nil); !plan.Renumber {
		t.Fatalf("YY-1 after AA-1: no renumber, want one, since no key fits between %q and %q", keyRank, keyRank+"0")
	}
	applyMove(t, database, "ZZ-1", nil, &aa2)
	if got, want := oneOrder(t, database), []string{"AA-1", "YY-1", "XX-1", "ZZ-1", "AA-2"}; !slices.Equal(got, want) {
		t.Fatalf("the one order after the moves: %v, want %v", got, want)
	}
}

func TestAllocateAnswersErrPlanChangedWhenTheRoomRanOutUnderTheMove(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seedBoard(t, database, [3]any{"AA-1", keyRank, 1}, [3]any{"AA-2", keyRank + "00", 2}, [3]any{"XX-1", "z", 3})
	after := "AA-1"
	plan, err := PlanMove(ctx, database.Pool, everyProject, "XX-1", &after, nil)
	if err != nil || plan.Renumber {
		t.Fatalf("plan: renumber %t, %v; want an ordinary move", plan.Renumber, err)
	}
	seedBoard(t, database, [3]any{"BB-1", keyRank + "0", 4})
	tx := begin(t, database)
	if _, err := Allocate(ctx, tx, everyProject, plan); !errors.Is(err, ErrPlanChanged) {
		t.Fatalf("Allocate after BB-1 took the one key: %v, want ErrPlanChanged", err)
	}
}

// Where no key fits after a parent and before its project's next rank, a new issue under it
// takes the parent's rank, and the next one under it takes the rank of the first: the board orders
// issues of one rank by their creation.
func TestNewIssueRankTakesTheRankItGoesAfterWhereNoKeyFits(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, row := range []struct {
		name, next string
		ranks      []string
	}{
		{"next rank one zero longer", rowTen, []string{keyRank, keyRank}},
		{"next rank two zeros longer", keyRank + "00", []string{keyRank + "0", keyRank + "0"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			seedBoard(t, database, [3]any{"PP-1", keyRank, 1}, [3]any{"PP-2", row.next, 2})
			for i, want := range row.ranks {
				got, err := NewIssueRank(ctx, database.Pool, "PP", "PP-1")
				if err != nil || got != want {
					t.Fatalf("child %d of PP-1: rank %q, %v; want %q", i+1, got, err, want)
				}
				if _, err := database.Pool.Exec(ctx, `insert into issues (key, project_key, number, title, created_by, rank, parent_key)
					values ($1, 'PP', $2, $1, '{"kind":"user","id":"alice"}', $3, 'PP-1')`, fmt.Sprintf("PP-%d", i+3), i+3, got); err != nil {
					t.Fatal(err)
				}
			}
			if got, want := oneOrder(t, database), []string{"PP-1", "PP-3", "PP-4", "PP-2"}; !slices.Equal(got, want) {
				t.Fatalf("the one order after two children of PP-1: %v, want %v", got, want)
			}
		})
	}
}

// A create whose transaction began before an issue of the rank it would take was made would stand
// before that issue, as the board orders issues of one rank by creation; it answers ErrMadeLater.
func TestNewIssueRankRefusesTheRankOfAnIssueMadeAfterTheCreateBegan(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seedBoard(t, database, [3]any{"PP-1", keyRank, 1}, [3]any{"PP-2", rowTen, 2})
	create, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = create.Rollback(ctx) }()
	if got, err := NewIssueRank(ctx, create, "PP", "PP-1"); err != nil || got != keyRank {
		t.Fatalf("a child of PP-1 before any issue of its rank is made: rank %q, %v; want %q", got, err, keyRank)
	}
	if _, err := database.Pool.Exec(ctx, `insert into issues (key, project_key, number, title, created_by, rank, parent_key)
		values ('PP-3', 'PP', 3, 'PP-3', '{"kind":"user","id":"alice"}', $1, 'PP-1')`, keyRank); err != nil {
		t.Fatal(err)
	}
	if got, err := NewIssueRank(ctx, create, "PP", "PP-1"); !errors.Is(err, ErrMadeLater) {
		t.Fatalf("a child of PP-1 after PP-3 of its rank %q was made in another transaction: rank %q, %v; want ErrMadeLater", keyRank, got, err)
	}
}

// Writes of a board rank hold the renumber key shared (LockRankWrite) and run at once; a move that
// renumbers tries it alone (TryRenumber) and answers a *Contended while one of them runs.
func TestAMoveThatRenumbersMeetsEachRankWriteThatRuns(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	begin := func() pgx.Tx {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		return tx
	}
	writes := []pgx.Tx{begin(), begin()}
	for i, write := range writes {
		if err := LockRankWrite(ctx, write); err != nil {
			t.Fatalf("rank write %d: %v", i+1, err)
		}
	}
	renumber := begin()
	var contended *Contended
	if err := TryRenumber(ctx, renumber); !errors.As(err, &contended) {
		t.Fatalf("a renumber while two rank writes run: %v, want a *Contended", err)
	}
	var key int64
	if err := database.Pool.QueryRow(ctx, `select hashtext('issue-rank-renumber')::bigint`).Scan(&key); err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf("the board's renumber key %d is held", key); !contended.Renumber || contended.Key != key || contended.Project != "" || contended.Error() != want {
		t.Fatalf("a refused renumber answered %+v (%q), want the renumber key %d, Renumber set, no project, %q", *contended, contended.Error(), key, want)
	}
	for _, write := range writes {
		if err := write.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if err := WaitKey(ctx, database.Pool, contended); err != nil {
		t.Fatalf("wait for the renumber key %d once the rank writes ended: %v", contended.Key, err)
	}
	if err := TryRenumber(ctx, renumber); err != nil {
		t.Fatalf("a renumber once the rank writes ended: %v, want the key", err)
	}
	if err := TryRenumber(ctx, begin()); !errors.As(err, &contended) {
		t.Fatalf("a second renumber while one runs: %v, want a *Contended", err)
	}
}
