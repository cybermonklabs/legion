package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// scrubRulesCopy is a database with the public project OPEN and with PRVA and PRVB, which only
// -private-projects calls private. PRVB's comment holds the word brindlemoor.
type scrubRulesCopy struct {
	*testing.T
	database *store.Store
}

func openScrubRulesCopy(t *testing.T) scrubRulesCopy {
	t.Helper()
	return scrubRulesCopy{t, storetest.OpenFilled(t, storetest.Filled{Key: "loadtest-scrub-rules-source", Fill: func(ctx context.Context, database *store.Store) error {
		for _, key := range []string{"OPEN", "PRVA", "PRVB"} {
			writeSmallCopySource(t, database, key, 1)
		}
		if t.Failed() {
			return errors.New("the server wrote no source")
		}
		if _, err := database.Pool.Exec(ctx, `update comments set body = 'The brindlemoor stands.' where issue_key = 'PRVB-1'`); err != nil {
			return err
		}
		_, err := database.Pool.Exec(ctx, `insert into people (email, refresh_token, confirmed_at) values ('alice', 'sealed', now())
			on conflict (email) do update set refresh_token = excluded.refresh_token, confirmed_at = excluded.confirmed_at`)
		return err
	}})}
}

func (c scrubRulesCopy) exec(sql string, args ...any) {
	c.Helper()
	if _, err := c.database.Pool.Exec(c.Context(), sql, args...); err != nil {
		c.Fatalf("%s: %v", sql, err)
	}
}

func (c scrubRulesCopy) run(opts copyOptions) error {
	c.Helper()
	_, err := copyDatabase(c.Context(), newStoreTestCopyTarget(c.T, c.database), opts)
	return err
}

// stopAt runs the copy until it first writes table.
func (c scrubRulesCopy) stopAt(table string, opts copyOptions) {
	c.Helper()
	c.exec(`alter table ` + table + ` add constraint loadtest_stop check (false) not valid`)
	if err := c.run(opts); err == nil || !strings.Contains(err.Error(), "loadtest_stop") {
		c.Fatalf("the copy to stop at its first write of %s ended with %v", table, err)
	}
	c.exec(`alter table ` + table + ` drop constraint loadtest_stop`)
}

func (c scrubRulesCopy) steps() string {
	c.Helper()
	var steps string
	if err := c.database.Pool.QueryRow(c.Context(), `select coalesce(string_agg(distinct step, ',' order by step), '')
		from public.loadtest_copy_progress where step like 'scrub%'`).Scan(&steps); err != nil {
		c.Fatal(err)
	}
	return steps
}

func (c scrubRulesCopy) dump() string {
	c.Helper()
	return dumpDataAsCopy(c.T, c.Context(), c.database)
}

func scrubRulesOptions() copyOptions {
	return copyOptions{CopyID: "scrub-rules", Multiple: 2, PrivateProjects: []string{"PRVA"}, SkipMigrate: true, RecoveryPoint: time.Now().Add(-72 * time.Hour).UTC()}
}

// TestACopyGoesOnOnlyWithTheScrubThatWroteIt stops a copy between two tables of its scrub, stops one
// once its names are replaced, and finishes one. Each refuses, before it writes a row, to go on where
// it does not say what scrubbed it, or where the rules, the private projects or the seed are others,
// and to be scrubbed again under another copy id; the finished one refuses -check-complete the same
// way. Each then goes on to its end with what scrubbed it.
func TestACopyGoesOnOnlyWithTheScrubThatWroteIt(t *testing.T) {
	t.Parallel()
	for _, state := range []struct{ name, stop, steps string }{
		{"stopped between two tables", "issues", "scrub-rules,scrub-stage"},
		{"stopped once its names are replaced", "people", "scrub-ids,scrub-rules,scrub-stage"},
		{"finished", "", "scrub,scrub-rules"},
	} {
		t.Run(state.name, func(t *testing.T) {
			t.Parallel()
			c, opts := openScrubRulesCopy(t), scrubRulesOptions()
			if state.stop != "" {
				c.stopAt(state.stop, opts)
			} else if err := c.run(opts); err != nil {
				t.Fatal(err)
			}
			if steps := c.steps(); steps != state.steps {
				t.Errorf("the copy records the steps %s of its scrub, want %s", steps, state.steps)
			}
			var rules string
			if err := c.database.Pool.QueryRow(t.Context(), `select coalesce((select record::text from public.loadtest_copy_progress where step = 'scrub-rules'), '')`).Scan(&rules); err != nil {
				t.Fatal(err)
			}
			modes := []string{"the copy"}
			if state.stop == "" {
				modes = append(modes, "-check-complete")
			}
			for _, other := range []struct {
				name, says, record string
				change             func(*copyOptions)
			}{
				{name: "another private project", says: "other -private-projects", change: func(o *copyOptions) { o.PrivateProjects = []string{"PRVB", "PRVA"} }},
				{name: "another seed", says: "other -scrub-seed", change: func(o *copyOptions) { o.ScrubSeed = 7 }},
				{name: "no record of its rules", says: "does not say which privacy rules", record: `delete from public.loadtest_copy_progress where step = 'scrub-rules'`},
				{name: "the rules of another build", says: "other privacy rules", record: `update public.loadtest_copy_progress set record = record || '{"rules":"another"}' where step = 'scrub-rules'`},
			} {
				for _, mode := range modes {
					changed := opts
					changed.CheckComplete = mode == "-check-complete"
					if other.change != nil {
						other.change(&changed)
					} else {
						c.exec(other.record)
					}
					before := c.dump()
					if err := c.run(changed); err == nil {
						t.Errorf("%s with %s went on, and PRVB's comment stands as it was written: %t", mode, other.name, strings.Contains(c.dump(), "brindlemoor"))
					} else if !strings.Contains(err.Error(), other.says) || !strings.Contains(err.Error(), "under a new copy id") {
						t.Errorf("%s with %s ended with %v, want a refusal that says %q and asks for a new copy id", mode, other.name, err, other.says)
					} else if c.dump() != before {
						t.Errorf("%s with %s was refused after it wrote the database", mode, other.name)
					}
					c.exec(`delete from public.loadtest_copy_progress where step = 'scrub-rules'`)
					if rules != "" {
						c.exec(`insert into public.loadtest_copy_progress (copy_id, step, table_name, replica, record) values ($1, 'scrub-rules', '', 0, $2::jsonb)`, opts.CopyID, rules)
					}
				}
			}
			foreign := opts
			foreign.CopyID = "scrub-rules-again"
			if err := c.run(foreign); err == nil || !strings.Contains(err.Error(), "the scrub of another copy id has written this database") {
				t.Errorf("a second copy id over the scrubbed database ended with %v, want a refusal", err)
			}
			if err := c.run(opts); err != nil {
				t.Errorf("the copy with what scrubbed it: %v", err)
			}
			if err := c.run(copyOptions{CheckComplete: true, CopyID: opts.CopyID}); err != nil {
				t.Errorf("-check-complete with no word of the private projects: %v", err)
			}
		})
	}
}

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

func TestTheCompletenessCheckTakesThePrivateProjects(t *testing.T) {
	t.Parallel()
	for flag, want := range map[string][]string{"": nil, "none": {}, "PRVA,PRVB": {"PRVA", "PRVB"}} {
		args := []string{
			"--dsn-file", credentialFileAt(t, "dsn", "postgres://user@127.0.0.1:5432/dispatch?sslmode=disable\n"), "--target", "cloudsql",
			"--instance", "loadtest-clone-1", "--prod-address", "192.0.2.10", "--instance-prefix", "loadtest-clone-", "--check-complete", "--copy-id", "done",
		}
		if flag != "" {
			args = append(args, "--private-projects", flag)
		}
		_, opts, err := parseCopyCLI(args)
		if err != nil || !slices.Equal(opts.PrivateProjects, want) || (opts.PrivateProjects == nil) != (want == nil) {
			t.Errorf("-check-complete -private-projects %q reads %#v, %v, want %#v", flag, opts.PrivateProjects, err, want)
		}
	}
}
