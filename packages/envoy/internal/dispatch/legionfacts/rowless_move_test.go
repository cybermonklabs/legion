package legionfacts

import (
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion"
)

func reportedIssueWithNoRow(t *testing.T, run *consumer, root, child string) string {
	t.Helper()
	filed := run.at.Add(-time.Hour)
	middle := run.fileIssue(t, run.fixture.Project, 901, root, `{"kind":"user","id":"alice"}`, filed)
	run.exec(t, "move "+child+" under "+middle, `update issues set parent_key = $1 where key = $2`, middle, child)
	run.observe(t, middle, legion.FieldPhase, legion.PhaseImplementing, filed)
	return middle
}

func computedWhole(t *testing.T, run *consumer) map[string]Row {
	t.Helper()
	computed, _, err := ComputeProject(t.Context(), run.database.Pool, run.fixture.Project, run.at)
	if err != nil {
		t.Fatalf("compute %s whole: %v", run.fixture.Project, err)
	}
	whole := make(map[string]Row, len(computed))
	for _, row := range computed {
		whole[row.Issue] = row
	}
	return whole
}

func storedRowsAreTheWholeComputation(t *testing.T, run *consumer, whole map[string]Row, what string) {
	t.Helper()
	stored := run.rows(t)
	for _, key := range slices.Sorted(maps.Keys(eitherSide(stored, whole))) {
		row, holds := stored[key]
		want, answered := whole[key]
		switch {
		case !answered:
			t.Errorf("after %s, %s holds the stored row %s, and a computation of the whole project answers none", what, key, show(row))
		case !holds:
			t.Errorf("after %s, %s holds no stored row, and a computation of the whole project answers %s", what, key, show(want))
		default:
			want.UpdatedAt = row.UpdatedAt
			if difference := rowDifference(row, want); difference != "" {
				t.Errorf("after %s, the stored row of %s is not the row a computation of the whole project answers: %s", what, key, difference)
			}
		}
	}
}

func TestAMovedIssueWithNoRowChangesTheRowsOfTheTreeItLeft(t *testing.T) {
	t.Parallel()
	for _, move := range []struct {
		name  string
		write func(t *testing.T, run *consumer, middle, joined string)
	}{
		{"by its parent link", func(t *testing.T, run *consumer, middle, joined string) {
			run.exec(t, "move "+middle+" under "+joined, `update issues set parent_key = $1 where key = $2`, joined, middle)
			run.writeEventAs(t, middle, `{"kind":"user","id":"alice"}`, "issue.updated", `{"changed":["parent"]}`, run.at)
		}},
		{"by a tree observation", func(t *testing.T, run *consumer, middle, joined string) {
			run.observe(t, middle, legion.FieldTree, joined, run.at)
		}},
	} {
		t.Run(move.name, func(t *testing.T) {
			t.Parallel()
			run := newConsumer(t, 3)
			project := run.fixture.Project
			left, joined, child := run.fixture.Roots[0], run.fixture.Roots[1], run.fixture.Keys[1]
			middle := reportedIssueWithNoRow(t, run, left, child)

			run.pass(t)
			readWhole := computedWholeAt(t, run)[project]
			before := run.rows(t)
			if row, holds := before[middle]; holds {
				t.Fatalf("%s carries no Legion phase work and holds the stored row %s, so this test moves no issue without a row", middle, show(row))
			}
			for _, key := range []string{left, child} {
				if before[key].ClosedAt == nil {
					t.Fatalf("%s holds no closed row before the move, and this check needs the root and the child closed", key)
				}
			}
			if before[child].Tree != left {
				t.Fatalf("%s stores the root %q before the move, want %s through %s", child, before[child].Tree, left, middle)
			}

			move.write(t, run, middle, joined)
			stated := statedSet(t, run, []string{middle}, map[string]bool{middle: true})
			run.at = run.at.Add(time.Minute)
			changed := run.pass(t)
			after := run.rows(t)

			if at := computedWholeAt(t, run)[project]; !at.Equal(readWhole) {
				t.Fatalf("the pass after the move read %s whole (its record went from %s to %s), so it computed every row and this test examined nothing",
					project, readWhole.UTC(), at.UTC())
			}
			if after[child].Tree != joined {
				t.Fatalf("%s moved %s and %s stores the root %q, want %s, so this test moved nothing between trees",
					move.name, middle, child, after[child].Tree, joined)
			}
			whole := computedWhole(t, run)
			if whole[left].Children >= before[left].Children {
				t.Fatalf("%s counts %d children before the move and %d by a computation after it, so the move took nothing out of its tree and this test examined nothing",
					left, before[left].Children, whole[left].Children)
			}

			fresh := whole[left]
			fresh.UpdatedAt = after[left].UpdatedAt
			if difference := rowDifference(after[left], fresh); difference != "" {
				t.Errorf("%s is the root %s and %s left %s, and its stored row is not the row a computation of the whole project answers: %s",
					left, middle, child, move.name, difference)
			}
			if !slices.Contains(stated, left) {
				t.Errorf("the set the pass stated is %v, which does not hold the root %s left", stated, left)
			}
			if !slices.Contains(changed, left) {
				t.Errorf("%s is the root %s left and the pass left its row alone; it changed %v", left, child, changed)
			}
			if strayed := outside(changed, stated); len(strayed) > 0 {
				t.Errorf("the pass changed %d rows outside the set it stated: %v", len(strayed), strayed)
			}
			storedRowsAreTheWholeComputation(t, run, whole, "the move of "+middle+" "+move.name)
			t.Logf("%s, with no row, moved from %s to %s %s, carrying %s: the pass stated %d keys (%v) and changed %d rows (%v); %s counts %d children before and %d after, and waited on children %g h before and %g h after across its bars",
				middle, left, joined, move.name, child, len(stated), stated, len(changed), changed,
				left, before[left].Children, after[left].Children, waitedOnChildren(before[left]), waitedOnChildren(after[left]))
		})
	}
}

func waitedOnChildren(row Row) float64 {
	hours := 0.0
	for _, bar := range row.Bars {
		hours += bar.Segments.WaitingOnChildren
	}
	return hours
}
