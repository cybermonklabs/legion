package store

import (
	"fmt"
	"strings"
	"testing"
)

// The walk's one condition is written twice, in Go (RepositoryWalk.Takes) and in SQL (WalkTakes):
// each walk of a merge to its landing takes its rows by one or the other. This test holds the two to
// the same answer for each row a walk can meet, and holds WalkFinds, which narrows the rows to those
// an index serves, to every row WalkTakes takes. As a control, it shows that the condition of the
// previous revision, by which a walk that does not cross names refused a row under its source's name
// that carries another id than the one it expects, gives another answer on exactly those rows: such a
// walk now takes every row under its source's name, as main does (review round 9, finding 3).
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
	const formerCondition = `(case when w.crossed
		then coalesce(r.pull_repository_id, 0) > 0 and r.pull_repository_id = w.expected
		else lower(r.repo) = lower(w.source) and (coalesce(r.pull_repository_id, 0) = 0
			or coalesce(w.expected, 0) = 0 or r.pull_repository_id = w.expected) end)`
	query := `select ` + WalkTakes("r", "w.source", "w.expected", "w.crossed") + `,
			coalesce(` + WalkFinds("r", "w.source", "w.expected") + `, false),
			coalesce(` + formerCondition + `, false)
		from (select $1::text as repo, nullif($2::bigint, 0) as pull_repository_id) r,
			(select $3::text as source, nullif($4::bigint, 0) as expected, $5::boolean as crossed) w`
	formerDiffers := false
	for _, w := range walks {
		for _, r := range rows {
			what := fmt.Sprintf("a walk %+v meeting %s with the id %d", w, r.repo, r.id)
			var takes, finds, former bool
			if err := pool.QueryRow(ctx, query, r.repo, r.id, w.Source, w.Expected, w.Crossed).Scan(&takes, &finds, &former); err != nil {
				t.Fatalf("%s: %v", what, err)
			}
			if want := w.Takes(r.repo, r.id); takes != want {
				t.Errorf("%s: WalkTakes = %t, RepositoryWalk.Takes = %t", what, takes, want)
			}
			if takes && !finds {
				t.Errorf("%s: WalkTakes takes the row but WalkFinds does not find it", what)
			}
			if former != takes {
				formerDiffers = true
				if w.Crossed || former || !strings.EqualFold(r.repo, source) || r.id <= 0 || w.Expected <= 0 || r.id == w.Expected {
					t.Errorf("%s: the former condition = %t, WalkTakes = %t; want them to differ only where a walk that does not cross names meets a row under its source's name with another id than the one it expects, which the former refused", what, former, takes)
				}
			}
		}
	}
	if !formerDiffers {
		t.Errorf("the former condition answers as WalkTakes on every row: this test cannot see a walk that does not cross names take a row under its source's name with another id")
	}
}
