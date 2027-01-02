package pgmigratetest

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func TestAPartOfASetThatLacksItsCoveredFilesStartsFromTheNewestBaselineThatFits(t *testing.T) {
	t.Parallel()
	over := func(version, last int, without ...int) pgmigrate.Migration {
		baseline := pgmigrate.Migration{Version: version, Name: fmt.Sprintf("%d_baseline.up.sql", version), Baseline: &pgmigrate.Baseline{}}
		for covered := 1; covered <= last; covered++ {
			if !slices.Contains(without, covered) {
				baseline.Baseline.Covers = append(baseline.Baseline.Covers, pgmigrate.Covered{Version: covered})
			}
		}
		return baseline
	}
	whole := []pgmigrate.Migration{{Version: 1}, {Version: 2}, {Version: 3}, {Version: 4}, {Version: 5}, {Version: 6}, over(7, 3), over(8, 6), {Version: 9}}
	for _, row := range []struct {
		name   string
		set    []pgmigrate.Migration
		target int
		start  int
		files  []int
	}{
		{"a target below a file that the newest baseline covers", whole[3:], 5, 7, []int{4, 5}},
		{"a target at the last file that the newest baseline covers", whole[3:], 6, 8, nil},
		{"a target above the newest baseline", whole[3:], 9, 8, []int{9}},
		{"a set that holds each covered file", whole, 2, 0, []int{1, 2}},
		{"a target at a file that merged late, below each baseline", []pgmigrate.Migration{{Version: 2}, over(4, 3, 2), over(8, 7, 2, 4)}, 2, 8, []int{2}},
	} {
		plan := pgmigrate.PlanRun(row.set, nil, Through(row.set, row.target))
		start, files := 0, []int(nil)
		if plan.Baseline != nil {
			start = plan.Baseline.Version
		}
		for _, m := range plan.Steps {
			if m.Baseline == nil {
				files = append(files, m.Version)
			}
		}
		if start != row.start || !slices.Equal(files, row.files) {
			t.Errorf("%s: the run starts from baseline %d and runs the files %v; want %d and %v", row.name, start, files, row.start, row.files)
		}
	}
}

func TestATableOfAnOlderBaselineIsKnownBesideANewerOneThatLacksIt(t *testing.T) {
	t.Parallel()
	const first = "migrations/0001_first.up.sql"
	set := fstest.MapFS{
		first:                           {Data: []byte("create table things (id integer);\n")},
		"migrations/0002_change.up.sql": {Data: []byte("alter table things add column kind text;\n")},
		"migrations/0003_drop.up.sql":   {Data: []byte("drop table things;\n")},
	}
	files, err := pgmigrate.LoadBuilt(set, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	baseline := func(covered int, body string) *fstest.MapFile {
		header := pgmigrate.Baseline{From: strings.Repeat("a", 40), Release: strings.Repeat("b", 40)}
		for _, file := range files[:covered] {
			header.Covers = append(header.Covers, pgmigrate.CoveredRecord(file))
		}
		return &fstest.MapFile{Data: []byte(header.Header() + body)}
	}
	set["migrations/0004_baseline.up.sql"] = baseline(1, "create table things (id integer);\n")
	set["migrations/0005_baseline.up.sql"] = baseline(3, "select 1;\n")
	delete(set, first)
	if err := CheckTouchedTablesAreKnown(set, "migrations"); err != nil {
		t.Errorf("the check refuses a table that the older baseline creates: %v", err)
	}
	delete(set, "migrations/0004_baseline.up.sql")
	if err := CheckTouchedTablesAreKnown(set, "migrations"); err == nil || !strings.Contains(err.Error(), "0002_change.up.sql") {
		t.Errorf("without the baseline that creates the table, the check answers %v; want a refusal that names 0002_change.up.sql", err)
	}
}
