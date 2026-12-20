package boardrank

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// seedBoard writes projects and issues straight into database: each card its key, rank and
// creation time, the second ordinal of 2026.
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

// PlanMove of an issue between two neighbours of other projects that share a rank plans a move
// between equal neighbours: the run is every issue of that rank from the second neighbour on, of
// any project, whose owners join the writer's and whose projects' rank keys it tries. Allocate
// then answers the run's new ranks and writes nothing, so the writer's transaction still has no
// id; WriteRun writes them, and the issue lands between its neighbours, every other issue in its
// place.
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
	if !plan.Equal || !slices.Equal(run, []string{"BB-1", "CC-1"}) || !slices.Equal(plan.Owners, []string{"BB-1", "CC-1"}) ||
		!slices.Equal(plan.RankProjects, []string{"PP", "BB", "CC"}) {
		t.Fatalf("plan: equal %t, run %v, owners %v, rank projects %v; want equal, run and owners [BB-1 CC-1], rank projects [PP BB CC]",
			plan.Equal, run, plan.Owners, plan.RankProjects)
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

// Allocate reads the plan's run again under the writer's locks and answers ErrPlanChanged where
// an issue joined it after the plan, so the writer plans again and locks that issue too.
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

// A move that names one neighbour lands next to the issue on that neighbour's other side, which
// it did not name: PlanMove names that issue among the owners the writer locks, and Allocate
// answers ErrPlanChanged where another issue stands there under the locks, so the writer plans
// again and locks that one instead.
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
		if plan.Equal || !slices.Equal(plan.Owners, []string{row.owner}) {
			t.Fatalf("plan of a move %s: equal %t, owners %v; want an ordinary move that locks %s",
				row.name, plan.Equal, plan.Owners, row.owner)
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

// NewIssueRank ranks a new issue with no parent after its own project's last issue, as before the
// one order.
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
