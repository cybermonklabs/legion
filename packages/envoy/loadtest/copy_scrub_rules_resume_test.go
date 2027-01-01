package main

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
)

// TestARestoreThatNoScrubHasWrittenTakesTheRulesFirst stops a copy at the first stage of its scrub,
// which leaves its census and its rules recorded and no name replaced. So the copy may still take
// other private projects and another seed, and so may one whose older build recorded the census
// alone: each keeps its census under its own copy id, and ends with both projects' words replaced.
func TestARestoreThatNoScrubHasWrittenTakesTheRulesFirst(t *testing.T) {
	t.Parallel()
	for _, older := range []bool{false, true} {
		t.Run(fmt.Sprintf("a census alone: %t", older), func(t *testing.T) {
			t.Parallel()
			c, opts := openScrubRulesCopy(t), scrubRulesOptions()
			if err := (copyProgress{pool: c.database.Pool, copyID: opts.CopyID}).ensure(t.Context()); err != nil {
				t.Fatal(err)
			}
			c.exec(`alter table public.loadtest_copy_progress add constraint loadtest_stop check (step <> '` + copyStepScrubStage + `')`)
			if err := c.run(opts); err == nil || !strings.Contains(err.Error(), "loadtest_stop") {
				t.Fatalf("the copy to stop at its scrub's first stage ended with %v", err)
			}
			c.exec(`alter table public.loadtest_copy_progress drop constraint loadtest_stop`)
			if steps := c.steps(); steps != "scrub-rules" {
				t.Errorf("the copy stopped at its scrub's first stage records the steps %q, want its rules alone", steps)
			}
			if older {
				c.exec(`delete from public.loadtest_copy_progress where step = 'scrub-rules'`)
			}
			census := func() (held string) {
				t.Helper()
				if err := c.database.Pool.QueryRow(t.Context(), `select string_agg(copy_id || ' at ' || done_at, ', ')
					from public.loadtest_copy_progress where step = 'census'`).Scan(&held); err != nil {
					t.Fatal(err)
				}
				return held
			}
			before := census()
			opts.PrivateProjects, opts.ScrubSeed = []string{"PRVA", "PRVB"}, 7
			if err := c.run(opts); err != nil {
				t.Fatalf("the restore no scrub has written: %v", err)
			}
			if after := census(); after != before {
				t.Errorf("the copy's census is %s, want the one it held, %s", after, before)
			}
			if strings.Contains(c.dump(), "brindlemoor") {
				t.Error("PRVB's comment stands as it was written")
			}
			opts.CheckComplete = true
			if err := c.run(opts); err != nil {
				t.Errorf("-check-complete with what scrubbed the copy: %v", err)
			}
		})
	}
}

var scrubRulesTime = regexp.MustCompile(`\d{4}-\d\d-\d\d[T ]\d\d:\d\d:\d\d(\.\d+)?(Z|[+-]\d\d(:?\d\d)?)?`)

// scrubRulesMadeAnew names each table whose rows hold a value that every copy makes anew, so two
// copies of one source are held there to the same count of rows alone.
var scrubRulesMadeAnew = map[string]string{
	"public.doc_updates":                 "a private document's new room draws its client's number",
	"public.question_document_revisions": "a row holds its transaction's number",
	"public.question_owner_revisions":    "a row holds its transaction's number",
	"public.question_version_revisions":  "a row holds its transaction's number",
	"public.search_coverage_issues":      "a row's inputs hold the moved time of its issue and a transaction's number",
	"public.search_term_totals":          "a row holds the server's snapshot, which two copies share only by chance",
}

// scrubRulesNumber is the last column of search_items_unwritten, the number of the transaction that wrote the
// row. A trigger writes the row when the copy writes the item to search_items, so each copy has the same kinds
// and ids with numbers of its own.
var scrubRulesNumber = regexp.MustCompile(`\t\d+$`)

// TestACopyStoppedInItsScrubEndsAsOneThatWasNot copies one source three times: without a stop,
// stopped between two tables of the scrub, and stopped when the names are replaced. Each copy moves
// the source's times to its own start and keeps its own records, so neither is compared.
func TestACopyStoppedInItsScrubEndsAsOneThatWasNot(t *testing.T) {
	t.Parallel()
	const whole = "without a stop"
	opts := scrubRulesOptions()
	var mu sync.Mutex
	copies := map[string]map[string]map[string]int{}
	t.Run("copy", func(t *testing.T) {
		for name, stop := range map[string]string{whole: "", "stopped between two tables": "issues", "stopped once its names are replaced": "people"} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				c := openScrubRulesCopy(t)
				if stop != "" {
					c.stopAt(stop, opts)
				}
				if err := c.run(opts); err != nil {
					t.Fatal(err)
				}
				tables, table := map[string]map[string]int{}, ""
				for line := range strings.SplitSeq(c.dump(), "\n") {
					if name, ok := strings.CutPrefix(line, "COPY "); ok {
						table = strings.TrimSuffix(name, " FROM stdin;")
						tables[table] = map[string]int{}
					} else if table != "" && !strings.Contains(table, "loadtest_") {
						row := scrubRulesTime.ReplaceAllString(line, "T")
						if table == "public.search_items_unwritten" {
							row = scrubRulesNumber.ReplaceAllString(row, "")
						}
						tables[table][row]++
					}
				}
				mu.Lock()
				defer mu.Unlock()
				copies[name] = tables
			})
		}
	})
	if t.Failed() {
		t.FailNow()
	}
	count := func(rows map[string]int) (n int) {
		for _, held := range rows {
			n += held
		}
		return n
	}
	for table := range scrubRulesMadeAnew {
		if copies[whole][table] == nil {
			t.Errorf("the copy has no table %s", table)
		}
	}
	for name, tables := range copies {
		for _, table := range slices.Sorted(maps.Keys(tables)) {
			rows, want := tables[table], copies[whole][table]
			if count(rows) != count(want) {
				t.Errorf("the copy %s holds %d rows of %s, want %d", name, count(rows), table, count(want))
			}
			if scrubRulesMadeAnew[table] != "" {
				continue
			}
			for _, row := range slices.Sorted(maps.Keys(rows)) {
				if rows[row] != want[row] {
					t.Errorf("the copy %s holds in %s a row that one without a stop does not: %.300s", name, table, row)
				}
			}
		}
	}
}
