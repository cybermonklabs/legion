package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	pauseOffInTheSource = "comments.comments_refs_forms_owed_insert"
	pauseLaunchTrigger  = "workflow_run_launches.workflow_run_launch_team_lifecycle"
)

// pauseLaunchTimer is the function of the trigger that computes a launch's order boundary, written to
// column: the newest event the launch's issue has by then, and 0 where it has none.
func pauseLaunchTimer(column string) string {
	return `create or replace function record_launch_team_lifecycle() returns trigger language plpgsql as $$
		begin
			select coalesce(max(id), 0) into new.` + column + ` from events where issue_key = new.issue_key;
			return new;
		end $$;`
}

// openPauseCopy answers a database with two issues and a launch of each, whose order boundary its
// own trigger computed. One trigger that the multiply would pause is off there.
func openPauseCopy(t *testing.T) scrubRulesCopy {
	t.Helper()
	return scrubRulesCopy{t, storetest.OpenFilled(t, storetest.Filled{Key: "loadtest-pause-source", Fill: func(ctx context.Context, database *store.Store) error {
		writeSmallCopySource(t, database, "PSE", 2)
		if t.Failed() {
			return errors.New("the server wrote no source")
		}
		table, trigger, _ := strings.Cut(pauseOffInTheSource, ".")
		for _, statement := range []string{
			pauseLaunchTimer("team_lifecycle_event_id"),
			`insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id)
				select key, '00000000-0000-4000-8000-000000000001', 1, 'build', 'implementer', number, 1, 'ses_' || number, md5(key)::uuid from issues`,
			`alter table ` + table + ` disable trigger ` + trigger,
		} {
			if _, err := database.Pool.Exec(ctx, statement); err != nil {
				return fmt.Errorf("%s: %w", statement, err)
			}
		}
		return nil
	}})}
}

func pauseOptions(multiple int) copyOptions {
	return copyOptions{CopyID: "pause", Multiple: multiple, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC()}
}

func (c scrubRulesCopy) lines(query string, args ...any) []string {
	c.Helper()
	rows, err := c.database.Pool.Query(c.Context(), query, args...)
	if err != nil {
		c.Fatalf("%s: %v", query, err)
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		c.Fatalf("%s: %v", query, err)
	}
	return lines
}

func (c scrubRulesCopy) triggerModes() []string {
	c.Helper()
	return c.lines(`select tgrelid::regclass || '.' || tgname || ' ' || tgenabled::text from pg_trigger where not tgisinternal order by 1`)
}

func (c scrubRulesCopy) requireTriggers(modes []string) {
	c.Helper()
	after := c.triggerModes()
	if lost := slices.DeleteFunc(slices.Clone(modes), func(trigger string) bool { return slices.Contains(after, trigger) }); len(lost) > 0 {
		c.Errorf("these triggers of the source are in another mode: %q", lost)
	}
}

// keyTriggersIn is modes with each trigger that fills stored keys in the mode given.
func (c scrubRulesCopy) keyTriggersIn(mode string, modes []string) []string {
	c.Helper()
	keys := c.lines(`select tgrelid::regclass || '.' || tgname from pg_trigger t where not tgisinternal and ` + copyKeyTriggers)
	if len(keys) == 0 {
		c.Fatal("the schema holds no trigger that fills stored keys")
	}
	changed := slices.Clone(modes)
	for i, trigger := range changed {
		if name, _, _ := strings.Cut(trigger, " "); slices.Contains(keys, name) {
			changed[i] = name + " " + mode
		}
	}
	return changed
}

// launches says, for each launch, which event is the newest at or below its order boundary, and none
// for a boundary that is empty or below every event.
func (c scrubRulesCopy) launches() []string {
	c.Helper()
	return c.lines(`select l.issue_key || ' ' || coalesce(e.issue_key || ' ' || e.seq, '- 0') from workflow_run_launches l
		left join lateral (select issue_key, seq from events where id <= (to_jsonb(l) ->> 'team_lifecycle_event_id')::bigint order by id desc limit 1) e on true
		order by 1`)
}

func replicatedLaunches(t *testing.T, source []string, multiple int) []string {
	t.Helper()
	var want []string
	for _, launch := range source {
		var key, owner, seq string
		if _, err := fmt.Sscan(launch, &key, &owner, &seq); err != nil {
			t.Fatalf("read the launch %q: %v", launch, err)
		}
		for r := range multiple {
			of := owner
			if owner != "-" {
				of = replicaKey(t, owner, 2, r)
			}
			want = append(want, replicaKey(t, key, 2, r)+" "+of+" "+seq)
		}
	}
	slices.Sort(want)
	return want
}

func (c scrubRulesCopy) requireLaunches(want []string) {
	c.Helper()
	if got := c.launches(); !slices.Equal(got, want) {
		c.Errorf("the copy's launches stand at the events\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func (c scrubRulesCopy) requireRefusal(opts copyOptions, says string) {
	c.Helper()
	held := c.dump()
	if err := c.run(opts); err == nil || errors.Is(err, errCopyStopped) || !strings.Contains(err.Error(), says) || !strings.Contains(err.Error(), "copy the dump again from its start") {
		c.Errorf("the resume ended with %v, want a refusal that says %q and asks for a fresh copy", err, says)
	} else if c.dump() != held {
		c.Errorf("the resume that refused %s changed the copy", says)
	}
}

// TestAResumeRefusesAPauseThatLeftATriggerOn stops a copy while the triggers are off, and one in its
// index builds, where they are on again. It takes one trigger of each list out of the pause, as a
// program whose list lacks it leaves the copy: the resume names the trigger, asks for a fresh copy
// and changes nothing. With the whole pause back, the copy runs to its end, and each trigger has the
// mode of the source, that of the one that was off there too. A start of the finished copy that is
// refused leaves each in that mode.
func TestAResumeRefusesAPauseThatLeftATriggerOn(t *testing.T) {
	t.Parallel()
	for _, stop := range []struct {
		name string
		on   bool
	}{
		{"while the triggers are off", false},
		{"once they are on again", true},
	} {
		t.Run(stop.name, func(t *testing.T) {
			t.Parallel()
			c, opts := openPauseCopy(t), pauseOptions(2)
			modes, launches := c.triggerModes(), c.launches()
			opts.StopAfterSteps = 1
			if stop.on {
				meta, err := loadCopyTableMeta(t.Context(), c.database.Pool)
				if err != nil {
					t.Fatal(err)
				}
				order, _ := copyReplicatedTables(meta)
				opts.StopAfterSteps = len(order) + len(copyBulkWrites) + 1
			}
			if err := c.run(opts); !errors.Is(err, errCopyStopped) {
				t.Fatalf("the copy to stop ended with %v", err)
			}
			if on := c.lines(`select step from public.loadtest_copy_progress where step = 'resume triggers'`); (len(on) == 1) != stop.on {
				t.Fatalf("the stopped copy records the steps %q, want the triggers on again: %t", on, stop.on)
			}
			opts.StopAfterSteps = 1
			for _, left := range []struct{ list, trigger string }{
				{"the tables whose triggers after a write are off", "comments.comments_search_items_queue"},
				{"copyVectorTriggers", "artifact_versions.artifact_versions_search"},
				{"copyBoundaryTriggers", pauseLaunchTrigger},
				{"copyOwedTriggers", "artifact_reviews.check_states_owe_verification_approval"},
				{"copyReviewPinTriggers", "artifact_reviews.artifact_reviews_content_sha256_insert"},
				{"copyStepOrderTriggers", "workflow_nodes.workflow_step_node_insert"},
				{"copyUpkeepTriggers", "issues.search_upkeep_issues_insert"},
				{"copyWrittenVersionTriggers, asks", "asks.asks_written_version"},
				{"copyWrittenVersionTriggers, comments", "comments.comments_written_version"},
			} {
				t.Run(left.list, func(t *testing.T) {
					c := scrubRulesCopy{t, c.database}
					table, trigger, _ := strings.Cut(left.trigger, ".")
					paused := c.lines(`delete from loadtest_copy.paused_triggers where table_name = $1 and name = $2 returning enabled`, table, trigger)
					if len(paused) != 1 {
						t.Fatalf("the pause holds %s %d times, want it once", left.trigger, len(paused))
					}
					if !stop.on {
						c.exec(`alter table ` + table + ` enable trigger ` + trigger)
					}
					c.requireRefusal(opts, left.trigger)
					c.exec(`insert into loadtest_copy.paused_triggers (table_name, name, enabled) values ($1, $2, $3)`, table, trigger, paused[0])
					if !stop.on {
						c.exec(`alter table ` + table + ` disable trigger ` + trigger)
					}
				})
			}
			t.Run("a step made without the boundaries", func(t *testing.T) {
				c := scrubRulesCopy{t, c.database}
				c.exec(`update public.loadtest_copy_progress set record = null where step = 'maps'`)
				c.requireRefusal(opts, "step maps ")
				c.exec(`update public.loadtest_copy_progress p set record = q.record from public.loadtest_copy_progress q where p.step = 'maps' and q.step = 'pause triggers'`)
			})
			opts.StopAfterSteps = 0
			if err := c.run(opts); err != nil {
				t.Fatalf("the resume of the whole pause ended with %v", err)
			}
			c.requireTriggers(modes)
			c.requireLaunches(replicatedLaunches(t, launches, opts.Multiple))
			c.exec(`update public.loadtest_copy_progress set record = null where step = 'maps'`)
			c.requireRefusal(opts, "step maps ")
			c.requireTriggers(modes)
		})
	}
}

// TestACopyStoppedAtItsPauseGoesOn stops a copy before its pause is committed, which leaves every
// trigger as the source has it but for those that fill stored keys, which are off until the copy ends,
// and one as soon as it is, before a replica holds a row. Each copy then runs to its end.
func TestACopyStoppedAtItsPauseGoesOn(t *testing.T) {
	t.Parallel()
	for _, stop := range []struct {
		name, steps string
		paused      bool
	}{
		{"before the pause is committed", `'pause triggers'`, false},
		{"as soon as it is", `'replicate', 'replicate shard'`, true},
	} {
		t.Run(stop.name, func(t *testing.T) {
			t.Parallel()
			c, opts := openPauseCopy(t), pauseOptions(3)
			modes, launches := c.triggerModes(), c.launches()
			if err := (copyProgress{pool: c.database.Pool, copyID: opts.CopyID}).ensure(t.Context()); err != nil {
				t.Fatal(err)
			}
			c.exec(`alter table public.loadtest_copy_progress add constraint loadtest_stop check (step not in (` + stop.steps + `))`)
			if err := c.run(opts); err == nil || !strings.Contains(err.Error(), "loadtest_stop") {
				t.Fatalf("the copy to stop at its pause ended with %v", err)
			}
			c.exec(`alter table public.loadtest_copy_progress drop constraint loadtest_stop`)
			steps := c.lines(`select step from public.loadtest_copy_progress where step in ('replicate shards', 'pause triggers', 'replicate', 'replicate shard') order by step`)
			want := []string{"replicate shards"}
			if stop.paused {
				want = []string{"pause triggers", "replicate shards"}
				if on := slices.DeleteFunc(c.triggerModes(), func(trigger string) bool { return !strings.HasPrefix(trigger, pauseLaunchTrigger) }); !slices.Equal(on, []string{pauseLaunchTrigger + " D"}) {
					t.Errorf("the stopped copy has the trigger %q, want it off", on)
				}
			} else {
				c.requireTriggers(c.keyTriggersIn("D", modes))
			}
			if !slices.Equal(steps, want) {
				t.Fatalf("the stopped copy records the steps %q, want %q", steps, want)
			}
			c.requireLaunches(launches)
			if err := c.run(opts); err != nil {
				t.Fatalf("the resumed copy: %v", err)
			}
			c.requireTriggers(modes)
			c.requireLaunches(replicatedLaunches(t, launches, opts.Multiple))
		})
	}
}

// TestAnOrderBoundaryIsMappedOrTheCopyIsRefused copies launches in schemas that hold the boundary or
// its trigger under other names. A replica of a launch there would take its trigger's number, which
// is 0, or its source's as it is, so the copy stops before a replica holds a row, and names what it does
// not know. Every trigger is then as the source has it, but for those that fill stored keys, which are
// off once the copy writes. A bigint boundary of another name, a boundary of another type, or one whose
// trigger alone has another name stops it before it writes. The pause stops it where the check of the
// schema finds nothing: at a second trigger beside the known one, and at the trigger of a boundary that
// has both another name and another type. With the one trigger that this program knows, the refused copy
// runs to its end. An earlier server has neither the boundary nor the trigger, and its launches are
// copied, as are those whose boundary is above each number that the events' sequence gave.
func TestAnOrderBoundaryIsMappedOrTheCopyIsRefused(t *testing.T) {
	t.Parallel()
	const (
		renameTrigger = `alter trigger workflow_run_launch_team_lifecycle on workflow_run_launches rename to workflow_run_launch_cutoff;`
		renameColumn  = `alter table workflow_run_launches rename column team_lifecycle_event_id to cutoff_event_id;`
		unclassified  = `replicate table "workflow_run_launches" int8 column "cutoff_event_id" (bigint/int8) is not classified`
		unpaused      = "the multiply does not know how to pause "
	)
	for _, schema := range []struct {
		name, change, repair string
		refused              []string
		unwritten            bool
	}{
		{name: "a trigger of another name", change: renameTrigger, unwritten: true,
			refused: []string{`copyBoundaryTriggers names the trigger "workflow_run_launch_team_lifecycle"`},
			repair:  `alter trigger workflow_run_launch_cutoff on workflow_run_launches rename to workflow_run_launch_team_lifecycle`},
		{name: "a column of another name", change: renameColumn + pauseLaunchTimer("cutoff_event_id"), refused: []string{unclassified}, unwritten: true},
		{name: "a column and a trigger of other names", change: renameTrigger + renameColumn + pauseLaunchTimer("cutoff_event_id"), refused: []string{unclassified}, unwritten: true},
		{name: "a second trigger", change: `create trigger workflow_run_launch_cutoff before insert on workflow_run_launches for each row execute function record_launch_team_lifecycle()`,
			refused: []string{unpaused + "workflow_run_launches.workflow_run_launch_cutoff,", "EventBoundaryCols"},
			repair:  `drop trigger workflow_run_launch_cutoff on workflow_run_launches`},
		{name: "a column of another name and type", change: renameColumn + `alter table workflow_run_launches alter column cutoff_event_id type numeric;` + pauseLaunchTimer("cutoff_event_id"),
			refused: []string{unpaused + pauseLaunchTrigger + ",", "EventBoundaryCols"}},
		{name: "a column of another type", change: `alter table workflow_run_launches alter column team_lifecycle_event_id type numeric`, refused: []string{`"team_lifecycle_event_id" is numeric`, "EventBoundaryCols"}, unwritten: true},
		{name: "neither the column nor the trigger", change: `drop trigger workflow_run_launch_team_lifecycle on workflow_run_launches; alter table workflow_run_launches drop column team_lifecycle_event_id`},
		{name: "a boundary above the events' sequence", change: `update workflow_run_launches set team_lifecycle_event_id = (select last_value + 1000 from events_id_seq) where issue_key = 'PSE-1'`},
	} {
		t.Run(schema.name, func(t *testing.T) {
			t.Parallel()
			c, opts := openPauseCopy(t), pauseOptions(3)
			c.exec(schema.change)
			modes, launches := c.triggerModes(), c.launches()
			err := c.run(opts)
			if len(schema.refused) > 0 {
				if err == nil || slices.ContainsFunc(schema.refused, func(named string) bool { return !strings.Contains(err.Error(), named) }) {
					t.Fatalf("the copy ended with %v, want a refusal that names %q; its launches are\n%s", err, schema.refused,
						strings.Join(c.lines(`select to_jsonb(l)::text from workflow_run_launches l order by issue_key`), "\n"))
				}
				if schema.unwritten {
					c.requireTriggers(modes)
				} else {
					c.requireTriggers(c.keyTriggersIn("D", modes))
				}
				c.requireLaunches(launches)
				steps := c.lines(`select step from public.loadtest_copy_progress where step in ('census', 'pause triggers') order by step`)
				if want := []string{"census"}; !schema.unwritten && !slices.Equal(steps, want) || schema.unwritten && len(steps) > 0 {
					t.Errorf("the refused copy records the steps %q, want no pause, and a census only where the copy had begun: %t", steps, !schema.unwritten)
				}
				if schema.repair == "" {
					return
				}
				c.exec(schema.repair)
				modes, err = c.keyTriggersIn("O", c.triggerModes()), c.run(opts)
			}
			if err != nil {
				t.Fatalf("the copy ended with %v", err)
			}
			c.requireTriggers(modes)
			c.requireLaunches(replicatedLaunches(t, launches, opts.Multiple))
		})
	}
}
