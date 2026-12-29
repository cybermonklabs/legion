package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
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
			modes := []string{"the copy"}
			if state.stop == "" {
				modes = append(modes, "-check-complete")
			}
			for _, other := range []struct {
				name, says, record string
				change             func(*copyOptions)
			}{
				{name: "no record of its rules", says: "does not say which privacy rules", record: `delete from public.loadtest_copy_progress where step = 'scrub-rules'`},
				{name: "the rules of another build", says: "other privacy rules", record: `update public.loadtest_copy_progress set record = record || '{"rules":"another"}' where step = 'scrub-rules'`},
				{name: "another private project", says: "other -private-projects", change: func(o *copyOptions) { o.PrivateProjects = []string{"PRVB", "PRVA"} }},
				{name: "another seed", says: "other -scrub-seed", change: func(o *copyOptions) { o.ScrubSeed = 7 }},
			} {
				for _, mode := range modes {
					c.exec(`create table held_rules as select * from public.loadtest_copy_progress where step = 'scrub-rules'`)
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
					c.exec(`insert into public.loadtest_copy_progress select * from held_rules`)
					c.exec(`drop table held_rules`)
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
// which leaves the rules recorded and no row changed. So the copy may still take other private
// projects and another seed, and then ends with both projects' words replaced.
func TestARestoreThatNoScrubHasWrittenTakesTheRulesFirst(t *testing.T) {
	t.Parallel()
	c, opts := openScrubRulesCopy(t), scrubRulesOptions()
	c.stopAt(orderedScrubTables()[0], opts)
	if steps := c.steps(); steps != "scrub-rules" {
		t.Errorf("the copy stopped at its scrub's first write records the steps %q, want its rules alone", steps)
	}
	opts.PrivateProjects, opts.ScrubSeed = []string{"PRVA", "PRVB"}, 7
	if err := c.run(opts); err != nil {
		t.Fatalf("the restore no scrub has written: %v", err)
	}
	if strings.Contains(c.dump(), "brindlemoor") {
		t.Error("PRVB's comment stands as it was written")
	}
	opts.CheckComplete = true
	if err := c.run(opts); err != nil {
		t.Errorf("-check-complete with what scrubbed the copy: %v", err)
	}
}

var scrubRulesTime = regexp.MustCompile(`\d{4}-\d\d-\d\d[T ]\d\d:\d\d:\d\d(\.\d+)?(Z|[+-]\d\d(:?\d\d)?)?`)

// TestACopyStoppedInItsScrubEndsAsOneThatWasNot copies one source three times: without a stop,
// stopped between two tables of the scrub, and stopped once the names are replaced. The three hold
// the same rows but for their times, which each copy moves to its own start, and its own records.
func TestACopyStoppedInItsScrubEndsAsOneThatWasNot(t *testing.T) {
	t.Parallel()
	opts := scrubRulesOptions()
	rows := map[string]map[string]int{}
	stops := []string{"", "issues", "people"}
	for _, stop := range stops {
		c := openScrubRulesCopy(t)
		if stop != "" {
			c.stopAt(stop, opts)
		}
		if err := c.run(opts); err != nil {
			t.Fatalf("the copy stopped at %q: %v", stop, err)
		}
		held, table := map[string]int{}, ""
		for line := range strings.SplitSeq(c.dump(), "\n") {
			if strings.HasPrefix(line, "COPY ") {
				table = line
			}
			if !strings.Contains(table, "loadtest_") {
				held[table+" "+scrubRulesTime.ReplaceAllString(line, "T")]++
			}
		}
		rows[stop] = held
	}
	for _, stop := range stops[1:] {
		if maps.Equal(rows[""], rows[stop]) {
			continue
		}
		var differ []string
		for _, pair := range [][2]string{{"", stop}, {stop, ""}} {
			for row, n := range rows[pair[0]] {
				if rows[pair[1]][row] != n {
					differ = append(differ, fmt.Sprintf("stopped at %q: %.300s", pair[0], row))
				}
			}
		}
		slices.Sort(differ)
		t.Errorf("the copy stopped at %s ends with other rows, %d in all:\n%s", stop, len(differ), strings.Join(differ[:min(len(differ), 12)], "\n"))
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
