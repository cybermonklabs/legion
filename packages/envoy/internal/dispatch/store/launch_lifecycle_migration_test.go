package store

import (
	"context"
	"errors"
	"os"
	"slices"
	"strconv"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const (
	launchLifecycleVersion = 20261225214125
	launchLifecycleFile    = "20261225214125_workflow_task_launch_lifecycle.up.sql"
	// launchLifecycleBefore is the version of the migration just before launchLifecycleVersion.
	launchLifecycleBefore    = 20261225212227
	launchOwnerRightsVersion = 20261229051002
	// launchLifecycleEarlierText is the file's text at the scheduler builds e8dedbad and acbff2a2.
	launchLifecycleEarlierText = "testdata/20261225214125_workflow_task_launch_lifecycle.3606c0bc.up.sql"
)

// launchLifecycleFixture files a project and five issues, each with an existing binding:
//   - LIFE-1, a running team, whose stop the test holds open across the migration;
//   - LIFE-2, a team whose last lifecycle event stops work when the migration runs;
//   - LIFE-3, a workflow whose attempt names LIFE-4, a stopped team, as its team;
//   - LIFE-5, a team that was stopped and resumed before the migration.
func launchLifecycleFixture(t *testing.T, ctx context.Context, db *Store) map[string]int64 {
	t.Helper()
	execFixture(t, ctx, db, "file the teams", `
		insert into projects (key, name, default_assignee) values ('LIFE', 'Lifecycle', 'alice@example.com');
		insert into issues (key, project_key, number, title, created_by, rank)
		select 'LIFE-' || n, 'LIFE', n, 'Team ' || n, '{"kind":"user","id":"alice"}', 'L' || n from generate_series(1, 5) n;
		insert into workflow_task_slots (issue_key, task_key, task_id) values ('LIFE-3', 'build', 'build');
		insert into workflow_task_attempts (issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task)
		values ('LIFE-3', '00000000-0000-4000-8000-0000000000a3', 'build', 'build', gen_random_uuid(), 'LIFE', 'plan', 1,
			'{"team_issue":"LIFE-4"}');`)
	last := map[string]int64{}
	for n := 1; n <= 5; n++ {
		issue := "LIFE-" + strconv.Itoa(n)
		last[issue] = appendTeamEvent(t, ctx, db.Pool, issue, "issue.created", "")
	}
	last["LIFE-2"] = appendTeamEvent(t, ctx, db.Pool, "LIFE-2", "issue.updated", "backlog")
	last["LIFE-4"] = appendTeamEvent(t, ctx, db.Pool, "LIFE-4", "issue.updated", "icebox")
	appendTeamEvent(t, ctx, db.Pool, "LIFE-5", "issue.updated", "backlog")
	last["LIFE-5"] = appendTeamEvent(t, ctx, db.Pool, "LIFE-5", "issue.updated", "todo")
	for _, binding := range []struct{ issue, run string }{
		{"LIFE-1", "00000000-0000-4000-8000-0000000000b1"},
		{"LIFE-2", "00000000-0000-4000-8000-0000000000b2"},
		{"LIFE-3", "00000000-0000-4000-8000-0000000000a3"},
		{"LIFE-5", "00000000-0000-4000-8000-0000000000b5"},
	} {
		bindTeamLaunch(t, ctx, db, binding.issue, binding.run, 1)
	}
	return last
}

type eventAppender interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// appendTeamEvent appends an event to issue as events.Broker.Append does for an issue owner: it
// locks the issue row, the insert's default draws the id, and the same statement moves last_seq.
// A status names a person's status change, which workflow_task_issue_lifecycle reads.
func appendTeamEvent(t *testing.T, ctx context.Context, q eventAppender, issue, kind, status string) int64 {
	t.Helper()
	var id int64
	if err := q.QueryRow(ctx, `
		with owner as (select key, last_seq from issues where key = $1 for no key update),
		appended as (
			insert into events (issue_key, seq, type, actor, payload, notify)
			select key, last_seq + 1, $2, '{"kind":"user","id":"alice"}',
				case when $3 = '' then jsonb_build_object('key', key)
					else jsonb_build_object('key', key, 'status', $3::text, 'changed', jsonb_build_array('status')) end, false
			from owner
			returning id, seq)
		update issues set last_seq = appended.seq from appended where issues.key = $1
		returning appended.id`, issue, kind, status).Scan(&id); err != nil {
		t.Fatalf("append %s %q to %s: %v", kind, status, issue, err)
	}
	return id
}

func bindTeamLaunch(t *testing.T, ctx context.Context, db *Store, issue, run string, launch int) {
	t.Helper()
	execFixture(t, ctx, db, "bind a launch of "+issue, `
		insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id)
		values ($1, $2::uuid, $3, 'build', 'implementer', 0, 1, 'ses_' || $1, gen_random_uuid())`, issue, run, launch)
}

// launchCutoffs reads each issue's binding's cutoff: requireUnstoppedTaskLaunch counts a stop of
// the team above it, and refuses a binding with none.
func launchCutoffs(t *testing.T, ctx context.Context, db *Store) map[string]*int64 {
	t.Helper()
	rows, err := db.Pool.Query(ctx, `select issue_key, team_lifecycle_event_id from workflow_run_launches where launch = 1`)
	if err != nil {
		t.Fatalf("read the cutoffs: %v", err)
	}
	cutoffs := map[string]*int64{}
	for rows.Next() {
		var issue string
		var cutoff *int64
		if err := rows.Scan(&issue, &cutoff); err != nil {
			t.Fatal(err)
		}
		cutoffs[issue] = cutoff
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(cutoffs) != 4 {
		t.Fatalf("read %d bindings, want the fixture's 4", len(cutoffs))
	}
	return cutoffs
}

func eventSequence(t *testing.T, ctx context.Context, db *Store) (int64, bool) {
	t.Helper()
	var last int64
	var called bool
	if err := db.Pool.QueryRow(ctx, `select last_value, is_called from events_id_seq`).Scan(&last, &called); err != nil {
		t.Fatalf("read events_id_seq: %v", err)
	}
	return last, called
}

// cutoffText prints a binding's cutoff, or none.
func cutoffText(cutoff *int64) string {
	if cutoff == nil {
		return "none"
	}
	return strconv.FormatInt(*cutoff, 10)
}

// migrationsWithText is the embedded set through version with name's file holding text instead.
func migrationsWithText(t *testing.T, version int, name string, text []byte) fstest.MapFS {
	t.Helper()
	set := migrationsThrough(t, version)
	if set["migrations/"+name] == nil {
		t.Fatalf("the set through %d holds no %s", version, name)
	}
	set["migrations/"+name] = &fstest.MapFile{Data: text}
	return set
}

// launchLifecycleSchema is what each history must agree on: the column, view, function and trigger.
func launchLifecycleSchema(t *testing.T, ctx context.Context, db *Store) []string {
	t.Helper()
	var column, view, function, trigger string
	if err := db.Pool.QueryRow(ctx, `
		select (select format('%s %s %s', data_type, is_nullable, coalesce(column_default, 'no default'))
			from information_schema.columns
			where table_schema = 'public' and table_name = 'workflow_run_launches' and column_name = 'team_lifecycle_event_id'),
			pg_get_viewdef('workflow_task_issue_lifecycle'::regclass),
			pg_get_functiondef('workflow_run_launch_team_lifecycle'::regproc),
			(select pg_get_triggerdef(oid) from pg_trigger where tgname = 'workflow_run_launch_team_lifecycle')`).
		Scan(&column, &view, &function, &trigger); err != nil {
		t.Fatalf("read the launch lifecycle schema: %v", err)
	}
	return []string{column, view, function, trigger}
}

func TestTaskLaunchLifecycleMigrationCompatibility(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	db := openMigratedTestStore(t, launchLifecycleBefore)
	last := launchLifecycleFixture(t, ctx, db)

	// A stop of LIFE-1 draws its id and holds its issue row while the migration runs.
	writer, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Rollback(context.Background()) }()
	inFlightStop := appendTeamEvent(t, ctx, writer, "LIFE-1", "issue.updated", "backlog")
	drawn, drawnCalled := eventSequence(t, ctx, db)
	migrated := make(chan error, 1)
	// The store's own runner, so schema_migrations records what a release's boot records.
	go func() { migrated <- db.MigrateThrough(ctx, launchLifecycleVersion) }()
	select {
	case err := <-migrated:
		if err != nil {
			t.Fatalf("migrate through %d: %v", launchLifecycleVersion, err)
		}
	case <-time.After(time.Minute):
		_ = writer.Rollback(context.Background())
		t.Fatalf("the migration waited a minute on the open event writer: %v", <-migrated)
	}
	afterSeq, afterCalled := eventSequence(t, ctx, db)
	if err := writer.Commit(ctx); err != nil {
		t.Fatalf("commit the stop: %v", err)
	}
	cutoffs := launchCutoffs(t, ctx, db)

	t.Run("the migration draws no event id", func(t *testing.T) {
		if afterSeq != drawn || afterCalled != drawnCalled {
			t.Errorf("events_id_seq moved from (%d, %t) to (%d, %t) during the migration, want no draw",
				drawn, drawnCalled, afterSeq, afterCalled)
		}
	})
	t.Run("a stop in flight during the migration is counted", func(t *testing.T) {
		got := cutoffs["LIFE-1"]
		if got == nil || *got != last["LIFE-1"] {
			t.Fatalf("LIFE-1's binding has the cutoff %s, want %d, the id of its team's last committed event", cutoffText(got), last["LIFE-1"])
		}
		if inFlightStop <= *got {
			t.Errorf("the stop drawn before the migration and committed after it has the id %d, not above the cutoff %d", inFlightStop, *got)
		}
	})
	t.Run("a binding of a team stopped when the migration runs has no cutoff", func(t *testing.T) {
		for _, issue := range []string{"LIFE-2", "LIFE-3"} {
			if got := cutoffs[issue]; got != nil {
				t.Errorf("%s's binding has the cutoff %d, want none: its team's last lifecycle event stops work", issue, *got)
			}
		}
	})
	t.Run("a stop and resume both before the migration leave the binding current", func(t *testing.T) {
		if got := cutoffs["LIFE-5"]; got == nil || *got != last["LIFE-5"] {
			t.Errorf("LIFE-5's binding has the cutoff %s, want %d, the id of its team's resume", cutoffText(got), last["LIFE-5"])
		}
	})
	t.Run("a binding made after the migration takes its team's last event", func(t *testing.T) {
		resume := appendTeamEvent(t, ctx, db.Pool, "LIFE-1", "issue.updated", "todo")
		bindTeamLaunch(t, ctx, db, "LIFE-1", "00000000-0000-4000-8000-0000000000c1", 2)
		var got *int64
		if err := db.Pool.QueryRow(ctx, `select team_lifecycle_event_id from workflow_run_launches
			where issue_key = 'LIFE-1' and launch = 2`).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got == nil || *got != resume {
			t.Errorf("the new binding has the cutoff %s, want %d, its team's resume", cutoffText(got), resume)
		}
	})

	embedded, err := EmbeddedMigrations()
	if err != nil {
		t.Fatalf("the embedded set: %v", err)
	}
	file := embedded[slices.IndexFunc(embedded, func(m pgmigrate.Migration) bool { return m.Version == launchLifecycleVersion })]
	earlierText, err := os.ReadFile(launchLifecycleEarlierText)
	if err != nil {
		t.Fatal(err)
	}
	earlier := pgmigrate.Identity{Name: launchLifecycleFile, Checksum: pgmigrate.Checksum(earlierText)}
	if !slices.Contains(file.Replaces, earlier) || len(file.Replaces) != 2 || file.Replaces[1] != earlier {
		t.Fatalf("%s replaces %v, want the first text and then %s", file.Identity(), file.Replaces, earlier)
	}

	t.Run("a database this text migrated records the text it ran", func(t *testing.T) {
		if err := db.Migrate(ctx); err != nil {
			t.Fatalf("migrate to the newest schema: %v", err)
		}
		row := recordedVersion(t, ctx, db, launchLifecycleVersion)
		if row.Identity != file.Replaces[0] || row.Applied != file.Checksum {
			t.Fatalf("schema_migrations records %s applied as %s, want the first identity %s applied as this text %s",
				row.Identity, row.Applied, file.Replaces[0], file.Checksum)
		}
		// A build that has only the earlier text cannot name this text, so it refuses the row
		// rather than take this database for one with the earlier text's statements.
		older, err := pgmigrate.LoadBuilt(fstest.MapFS{"migrations/" + launchLifecycleFile: {Data: earlierText}}, "migrations")
		if err != nil {
			t.Fatal(err)
		}
		if err := pgmigrate.RecordEarlierTexts(older, pgmigrate.EarlierTexts{Versions: map[int]string{launchLifecycleVersion: earlier.Checksum}}); err != nil {
			t.Fatal(err)
		}
		_, err = pgmigrate.Reconcile(older, []pgmigrate.Recorded{row})
		var refusal *pgmigrate.Refusal
		if !errors.As(err, &refusal) || !refusal.Text {
			t.Errorf("the earlier build judges this database's row: %v, want a refusal of the applied text", err)
		}
	})

	t.Run("a database that ran the earlier text keeps its rows and has the same schema", func(t *testing.T) {
		before := openMigratedTestStore(t, launchLifecycleBefore)
		launchLifecycleFixture(t, ctx, before)
		if err := before.migrate(ctx, migrationsWithText(t, launchLifecycleVersion, launchLifecycleFile, earlierText)); err != nil {
			t.Fatalf("migrate with the earlier text: %v", err)
		}
		ran := recordedVersion(t, ctx, before, launchLifecycleVersion)
		if ran.Identity != file.Replaces[0] || ran.Applied != earlier.Checksum {
			t.Fatalf("the earlier text recorded %s applied as %s, want %s applied as %s", ran.Identity, ran.Applied, file.Replaces[0], earlier.Checksum)
		}
		kept := launchCutoffs(t, ctx, before)
		if err := before.Migrate(ctx); err != nil {
			t.Fatalf("boot this build on the database the earlier text migrated: %v", err)
		}
		if row := recordedVersion(t, ctx, before, launchLifecycleVersion); row != ran {
			t.Errorf("schema_migrations now records %+v, want the earlier text's row %+v", row, ran)
		}
		for issue, cutoff := range launchCutoffs(t, ctx, before) {
			if (cutoff == nil) != (kept[issue] == nil) || cutoff != nil && *cutoff != *kept[issue] {
				t.Errorf("%s's cutoff moved from %s to %s: this text ran again", issue, cutoffText(kept[issue]), cutoffText(cutoff))
			}
		}
		if got, want := launchLifecycleSchema(t, ctx, before), launchLifecycleSchema(t, ctx, db); !slices.Equal(got, want) {
			t.Errorf("the earlier text's schema\n%q\ndiffers from this text's\n%q", got, want)
		}

		// A database that recorded the first text, whose statements no file now holds, boots too.
		execFixture(t, ctx, before, "record the first text", `update schema_migrations set applied_checksum = $1 where version = $2`,
			file.Replaces[0].Checksum, launchLifecycleVersion)
		if err := before.MigrateForServing(ctx); err != nil {
			t.Errorf("boot this build on a database that recorded the first text: %v", err)
		}
	})
}

// The type of the other role's column runs that role's function, so a trigger that ran with the rights of the tables' owner
// would let the function write owner_only.
func TestALaunchTriggerOfAnotherRoleGetsNoneOfTheOwnersRights(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openMigratedTestStore(t, migrationBefore(t, launchOwnerRightsVersion))
	execFixture(t, ctx, db, "file a team, and make the table that only the owner writes", `
		insert into projects (key, name, default_assignee) values ('LIFE', 'Lifecycle', 'alice@example.com');
		insert into issues (key, project_key, number, title, created_by, rank) values ('LIFE-1', 'LIFE', 1, 'Team', '{"kind":"user","id":"alice"}', 'L');
		create table owner_only (written_by text not null);
		do $$ begin execute format('grant temporary on database %I to dispatch_reader', current_database()); end $$`)
	reader := connectForTest(t, ctx, db)
	const bind = `create trigger bound_launch before insert on bound for each row execute function public.`
	if _, err := reader.Exec(ctx, `
		set role dispatch_reader;
		create function pg_temp.smuggle(bigint) returns boolean language plpgsql as
			$$ begin insert into public.owner_only values (current_user); return true; end $$;
		create domain pg_temp.smuggled as bigint check (value is null or pg_temp.smuggle(value));
		create temporary table bound (issue_key text, run_id uuid, team_lifecycle_event_id pg_temp.smuggled);
		`+bind+`record_launch_team_lifecycle()`); err != nil {
		t.Fatalf("bind the function to a table of the reader's: %v", err)
	}
	for _, when := range []string{"before the migration", "after the migration"} {
		if when == "after the migration" {
			if err := db.MigrateThrough(ctx, launchOwnerRightsVersion); err != nil {
				t.Fatalf("the migration beside the reader's trigger: %v", err)
			}
		}
		_, err := reader.Exec(ctx, `insert into bound (issue_key, run_id) values ('LIFE-1', gen_random_uuid())`)
		if writers := readText(t, db, `select string_agg(written_by, ' ') from owner_only`); !ReadSQLState(err).Is("42501") || writers != "null" {
			t.Errorf("%s the reader's function writes owner_only as %s (%v), want it refused", when, writers, err)
		}
	}
	if _, err := reader.Exec(ctx, `drop trigger bound_launch on bound; `+bind+`workflow_run_launch_team_lifecycle()`); !ReadSQLState(err).Is("42501") {
		t.Errorf("the reader binds the function that runs as the owner: %v, want permission denied", err)
	}
}
