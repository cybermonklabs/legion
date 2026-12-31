package store

import (
	"fmt"
	"testing"
)

// The walk's one condition is written twice, in Go (RepositoryWalk) and in SQL (WalkTakes,
// walkExpectedAfter, walkCrossedAfter): each walk of a merge to its landing takes its rows by one or
// the other. This test holds the two to the same answer for each row a walk can meet, and holds
// WalkFinds, which narrows the rows to those an index serves, to every row WalkTakes takes. As a
// control, it shows that the condition the landing read used before, which took a landing without
// an id after the walk had crossed to another name, gives another answer on that row.
func TestAWalkTakesARowInSQLAsItDoesInGo(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := openTestStore(t).Pool
	const (
		source = "acme/widgets"
		own    = int64(41)
		other  = int64(42)
	)
	type row struct {
		repo string
		id   int64
	}
	var rows []row
	for _, repo := range []string{source, "Acme/Widgets", "acme/widgets-renamed"} {
		for _, id := range []int64{0, own, other} {
			rows = append(rows, row{repo, id})
		}
	}
	var walks []RepositoryWalk
	for _, expected := range []int64{0, own} {
		for _, crossed := range []bool{false, true} {
			walks = append(walks, RepositoryWalk{Source: source, Expected: expected, Crossed: crossed})
		}
	}
	const formerLandingCondition = `((lower(r.repo) = lower(w.source) or r.pull_repository_id = nullif(w.expected, 0))
		and not (coalesce(w.expected, 0) > 0 and coalesce(r.pull_repository_id, 0) > 0 and r.pull_repository_id <> w.expected))`
	query := `select ` + WalkTakes("r", "w.source", "w.expected", "w.crossed") + `,
			` + walkExpectedAfter("r", "w.expected") + `,
			` + walkCrossedAfter("r", "w.source", "w.crossed") + `,
			coalesce(` + WalkFinds("r", "w.source", "w.expected") + `, false),
			coalesce(` + formerLandingCondition + `, false)
		from (select $1::text as repo, nullif($2::bigint, 0) as pull_repository_id) r,
			(select $3::text as source, nullif($4::bigint, 0) as expected, $5::boolean as crossed) w`
	formerDiffers := false
	for _, w := range walks {
		for _, r := range rows {
			what := fmt.Sprintf("a walk at %+v meeting %s with the id %d", w, r.repo, r.id)
			var takes, crossed, finds, former bool
			var expected int64
			if err := pool.QueryRow(ctx, query, r.repo, r.id, w.Source, w.Expected, w.Crossed).
				Scan(&takes, &expected, &crossed, &finds, &former); err != nil {
				t.Fatalf("%s: %v", what, err)
			}
			if want := w.Takes(r.repo, r.id); takes != want {
				t.Errorf("%s: WalkTakes = %t, RepositoryWalk.Takes = %t", what, takes, want)
			}
			if after := w.After(r.repo, r.id); expected != after.Expected || crossed != after.Crossed {
				t.Errorf("%s: the SQL walk stands at expected %d, crossed %t after the row; RepositoryWalk.After at %+v", what, expected, crossed, after)
			}
			if takes && !finds {
				t.Errorf("%s: WalkTakes takes the row but WalkFinds does not find it", what)
			}
			if former != takes {
				formerDiffers = true
				if !(w.Crossed && former && !takes) {
					t.Errorf("%s: the former landing condition = %t, WalkTakes = %t; want them to differ only where the former takes a row after a crossing", what, former, takes)
				}
			}
		}
	}
	if !formerDiffers {
		t.Errorf("the former landing condition answers as WalkTakes on every row: this test cannot see a walk that takes a row without an id after a crossing")
	}
}
