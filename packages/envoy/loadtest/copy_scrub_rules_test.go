package main

import (
	"log"
	"slices"
	"strings"
	"testing"
	"time"
)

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
				{name: "another private project", says: "other -private-projects; names that a scrub replaced cannot be classified again, and the same dump still calls the project public: delete this copy", change: func(o *copyOptions) { o.PrivateProjects = []string{"PRVB", "PRVA"} }},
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
			if err := c.run(foreign); err == nil || !strings.Contains(err.Error(), `copy "scrub-rules-again"`) || !strings.Contains(err.Error(), `go on with -copy-id "scrub-rules", or restore the dump afresh`) {
				t.Errorf("a second copy id over the scrubbed database ended with %v, want a refusal that names both ids and what to do", err)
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

// TestACopyIsCompleteAfterALaterBuildMigratedIt rolls a finished copy of a dump that Dispatch's image
// migrated to a later build. Its own record says how it was made, so -check-complete needs no
// -image-migrated, which takes only the migrations of the builds that a dump may come from.
func TestACopyIsCompleteAfterALaterBuildMigratedIt(t *testing.T) {
	t.Parallel()
	c := openScrubRulesCopy(t)
	if err := c.run(copyOptions{CopyID: "rolled", Multiple: 1, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	c.exec(`update public.loadtest_copy_progress set record = record || '{"image_migrated": true}' where step = $1`, copyStepCensus)
	check := copyOptions{CopyID: "rolled", CheckComplete: true}
	if err := c.run(check); err == nil || !strings.Contains(err.Error(), copyStepSearchFill) {
		t.Errorf("-check-complete of a copy whose record says -image-migrated ended with %v, want its search fill asked for", err)
	}
	c.exec(`update public.loadtest_copy_progress set step = $1 where step = $2`, copyStepSearchFill, copyStepSearch)
	c.exec(`insert into schema_migrations (version, name, checksum) select max(version) + 1, 'a later build', 'later' from schema_migrations`)
	if err := c.run(check); err != nil {
		t.Errorf("-check-complete of a copy that a later build migrated ended with %v", err)
	}
	check.ImageMigrated, check.AfterCopyFills = true, []string{"search_items"}
	if err := c.run(check); err == nil || !strings.Contains(err.Error(), "migration ledger differs") {
		t.Errorf("-check-complete -image-migrated of that copy ended with %v, want its migrations refused", err)
	}
}

// TestAFinishedCopyPassesWithTheNamedRules gives a finished copy the rules of another build. Only the
// digest that the copy holds lets it pass, and the log names it beside this build's. The named rules
// change nothing for a copy with another private project, and the check without them still refuses.
func TestAFinishedCopyPassesWithTheNamedRules(t *testing.T) {
	t.Parallel()
	c, opts := openScrubRulesCopy(t), scrubRulesOptions()
	if err := c.run(opts); err != nil {
		t.Fatal(err)
	}
	held := strings.Repeat("a1", 32)
	c.exec(`update public.loadtest_copy_progress set record = record || jsonb_build_object('rules', $1::text) where step = 'scrub-rules'`, held)
	own, err := copyScrubRules()
	if err != nil {
		t.Fatal(err)
	}
	opts.CheckComplete = true
	for _, check := range []struct {
		name, accept, refusal string
		private               []string
	}{
		{name: "no named rules", refusal: "other privacy rules", private: opts.PrivateProjects},
		{name: "this build's rules", accept: own, refusal: "other privacy rules", private: opts.PrivateProjects},
		{name: "rules that differ in the last digit", accept: held[:63] + "2", refusal: "other privacy rules", private: opts.PrivateProjects},
		{name: "the copy's rules and another private project", accept: held, refusal: "other -private-projects", private: []string{"PRVA", "PRVB"}},
		{name: "the copy's rules", accept: held, private: opts.PrivateProjects},
	} {
		changed := opts
		changed.AcceptScrubRules, changed.PrivateProjects = check.accept, check.private
		err := c.run(changed)
		if check.refusal == "" && err != nil {
			t.Errorf("-check-complete with %s ended with %v, want it to pass", check.name, err)
		}
		if check.refusal != "" && (err == nil || !strings.Contains(err.Error(), check.refusal)) {
			t.Errorf("-check-complete with %s ended with %v, want a refusal that says %q", check.name, err, check.refusal)
		}
	}
	opts.AcceptScrubRules = held
	var logged strings.Builder
	if err := (copyProgress{pool: c.database.Pool, copyID: opts.CopyID}).requireFinishedScrub(t.Context(), opts, log.New(&logged, "", 0)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logged.String(), held) || !strings.Contains(logged.String(), own) {
		t.Errorf("the check logged %q, want the copy's digest %s and this build's %s", logged.String(), held, own)
	}
}

func TestTheNamedRulesAreOneWholeDigestOfAFinishedCopy(t *testing.T) {
	t.Parallel()
	whole := strings.Repeat("0f", 32)
	for _, c := range []struct {
		name, refusal string
		args          []string
	}{
		{name: "one whole digest", args: []string{"-check-complete", "-accept-scrub-rules", whole}},
		{name: "a part of one", refusal: "the whole digest", args: []string{"-check-complete", "-accept-scrub-rules", whole[:12]}},
		{name: "none", refusal: "the whole digest", args: []string{"-check-complete", "-accept-scrub-rules", ""}},
		{name: "two", refusal: "given once", args: []string{"-check-complete", "-accept-scrub-rules", whole, "-accept-scrub-rules", whole}},
		{name: "a scrub that goes on", refusal: "goes with -check-complete alone", args: []string{"-private-projects", "none", "-accept-scrub-rules", whole}},
	} {
		_, opts, err := parseCopyCLI(append([]string{
			"-dsn-file", credentialFileAt(t, "dsn", "postgres://user@127.0.0.1:5432/dispatch?sslmode=disable\n"), "-target", "cloudsql",
			"-instance", "loadtest-clone-1", "-prod-address", "192.0.2.10", "-instance-prefix", "loadtest-clone-", "-copy-id", "done",
		}, c.args...))
		if c.refusal == "" && (err != nil || opts.AcceptScrubRules != whole) {
			t.Errorf("%s reads %q, %v, want %q", c.name, opts.AcceptScrubRules, err, whole)
		}
		if c.refusal != "" && (err == nil || !strings.Contains(err.Error(), c.refusal)) {
			t.Errorf("%s ended with %v, want a refusal that says %q", c.name, err, c.refusal)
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
