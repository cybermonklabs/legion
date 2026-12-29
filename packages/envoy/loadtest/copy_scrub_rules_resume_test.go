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

// TestARestoreThatNoScrubHasWrittenTakesTheRulesFirst stops a copy at the first write of its scrub,
// which leaves its census and its rules recorded and no row changed. So the copy may still take
// other private projects and another seed, and so may one whose older build recorded the census
// alone: each keeps its census under its own copy id, and ends with both projects' words replaced.
func TestARestoreThatNoScrubHasWrittenTakesTheRulesFirst(t *testing.T) {
	t.Parallel()
	for _, older := range []bool{false, true} {
		t.Run(fmt.Sprintf("a census alone: %t", older), func(t *testing.T) {
			t.Parallel()
			c, opts := openScrubRulesCopy(t), scrubRulesOptions()
			c.stopAt(orderedScrubTables()[0], opts)
			if steps := c.steps(); steps != "scrub-rules" {
				t.Errorf("the copy stopped at its scrub's first write records the steps %q, want its rules alone", steps)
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

// TestACopyStoppedInItsScrubEndsAsOneThatWasNot copies one source four times: twice without a stop,
// once stopped between two tables of the scrub and once stopped when the names are replaced. Each
// copy moves the source's times to its own start and keeps its own records, so neither is compared.
// A table that the two copies without a stop fill otherwise, as with a transaction's number, is held
// to its count of rows alone; no table of people's words may be one of those.
func TestACopyStoppedInItsScrubEndsAsOneThatWasNot(t *testing.T) {
	t.Parallel()
	const whole, again = "without a stop", "again without a stop"
	opts := scrubRulesOptions()
	var mu sync.Mutex
	copies := map[string]map[string]map[string]int{}
	t.Run("copy", func(t *testing.T) {
		for name, stop := range map[string]string{whole: "", again: "", "stopped between two tables": "issues", "stopped once its names are replaced": "people"} {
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
						tables[table][scrubRulesTime.ReplaceAllString(line, "T")]++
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
	varies := map[string]bool{}
	for table, rows := range copies[whole] {
		varies[table] = !maps.Equal(rows, copies[again][table])
	}
	for _, table := range []string{"public.artifact_versions", "public.artifacts", "public.comments", "public.events", "public.graph_nodes", "public.graph_tuples", "public.issues", "public.projects"} {
		if held, ok := varies[table]; !ok || held {
			t.Errorf("two copies without a stop hold other rows of %s, or none has the table", table)
		}
	}
	for name, tables := range copies {
		for _, table := range slices.Sorted(maps.Keys(tables)) {
			rows, want := tables[table], copies[whole][table]
			if varies[table] {
				t.Logf("%s: %d rows of %s, which two copies without a stop fill otherwise", name, count(rows), table)
				if count(rows) != count(want) {
					t.Errorf("the copy %s holds %d rows of %s, want %d", name, count(rows), table, count(want))
				}
				continue
			}
			for _, row := range slices.Sorted(maps.Keys(rows)) {
				if rows[row] != want[row] {
					t.Errorf("the copy %s holds in %s a row that one without a stop does not: %.300s", name, table, row)
				}
			}
			if count(rows) != count(want) {
				t.Errorf("the copy %s holds %d rows of %s, want %d", name, count(rows), table, count(want))
			}
		}
	}
}
