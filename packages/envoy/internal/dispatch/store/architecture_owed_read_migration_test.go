package store

import (
	"context"
	"maps"
	"testing"
)

const architectureOwedReadVersion = 20261230122236

// pushIntakeHold is delivery.PushIntakeHold(), the duty hold the release before's pass reads; the
// migration names it by its text.
const pushIntakeHold = "delivery-intake-delivery-events"

// The owed-read migration makes owed each enabled source the release before reads at its next
// pass: one that release never read or marked due (succeeded_at null), one a save in Settings of
// that release reset (last_sync_at null, succeeded_at kept), and one whose last read failed
// (last_error), on a 5xx or a refusal of the App's access alike, which that release reads at each
// pass while succeeded_at keeps the time of an earlier success. A source whose last read succeeded
// and a source turned off in Settings are owed nothing. A source whose last read refused its notes
// at the tree it read (failed_tree_at equal to last_sync_at) is owed nothing while the push
// intake's hold is live, since that release then reads it only on an event, and is owed a read
// when the hold has expired or was never written, since that release then reads it at each pass. A
// refusal of the notes that a later failure replaced, or that a push of that release marked, is
// owed. Each owed source is due 5 minutes after its last read, as at that release's next pass, or
// at once where that time has passed: a source whose read failed 10 seconds before the migration
// is due 4 minutes 50 seconds after it. A second save in Settings 20 seconds after the migration
// keeps the read owed to the source that release saved, so one read serves both saves, as that
// release's next pass does.
func TestTheOwedReadMigrationOwesEachSourceTheReleaseBeforeReadsAtItsNextPass(t *testing.T) {
	t.Parallel()
	const nextPass = "due 300 s after its last read"
	for _, arm := range []struct {
		name         string
		hold         string
		notesRefused string
	}{{
		name:         "the push intake's hold live",
		hold:         `insert into duty_holds (name, holder, expires_at) values ($1, gen_random_uuid(), now() + interval '1 minute')`,
		notesRefused: "not owed",
	}, {
		name:         "the push intake's hold expired",
		hold:         `insert into duty_holds (name, holder, expires_at) values ($1, gen_random_uuid(), now() - interval '1 second')`,
		notesRefused: nextPass,
	}, {
		name:         "no push intake's hold",
		notesRefused: nextPass,
	}} {
		t.Run(arm.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			store := openMigratedTestStore(t, migrationBefore(t, architectureOwedReadVersion))
			if arm.hold != "" {
				if _, err := store.Pool.Exec(ctx, arm.hold, pushIntakeHold); err != nil {
					t.Fatalf("write the push intake's hold: %v", err)
				}
			}
			if _, err := store.Pool.Exec(ctx, `
				insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice');
				insert into architecture_sources
					(project_key, repo, branch, enabled, installation_id, created_by, last_sync_at, last_commit, last_error, succeeded_at)
				values
					('CORE', 'legion/never-read', 'main', true, 11, '{"kind":"user","id":"alice"}', null, null, null, null),
					('CORE', 'legion/saved', 'main', true, 11, '{"kind":"user","id":"alice"}', null, null, null, now() - interval '1 hour'),
					('CORE', 'legion/current', 'main', true, 11, '{"kind":"user","id":"alice"}', now(), 'c1', null, now()),
					('CORE', 'legion/unanswered', 'main', true, 11, '{"kind":"user","id":"alice"}', now(), 'c1',
						'GET commits/main: status 503', now() - interval '1 hour'),
					('CORE', 'legion/refused', 'main', true, 11, '{"kind":"user","id":"alice"}', now(), null,
						'the installation lacks Contents: read', now() - interval '1 hour'),
					('CORE', 'legion/turned-off', 'main', false, 11, '{"kind":"user","id":"alice"}', now(), 'c1',
						'GET commits/main: status 503', now() - interval '1 hour'),
					('CORE', 'legion/failed-10s-ago', 'main', true, 11, '{"kind":"user","id":"alice"}', now() - interval '10 seconds', 'c1',
						'GET commits/main: status 503', now() - interval '1 hour'),
					('CORE', 'legion/failed-an-hour-ago', 'main', true, 11, '{"kind":"user","id":"alice"}', now() - interval '1 hour', 'c1',
						'GET commits/main: status 503', now() - interval '2 hours');
				insert into architecture_sources
					(project_key, repo, branch, enabled, installation_id, created_by, last_sync_at, last_commit, last_error, succeeded_at,
					 failed_tree_at, failed_tree_sha, failed_tree_kind, failed_tree_build)
				values
					('CORE', 'legion/notes-refused', 'main', true, 11, '{"kind":"user","id":"alice"}', now(), 'c1',
						'notes do not parse', now() - interval '1 hour', now(), 't1', 'parse', 'b1'),
					('CORE', 'legion/notes-refused-then-unanswered', 'main', true, 11, '{"kind":"user","id":"alice"}', now(), 'c1',
						'GET commits/main: status 503', now() - interval '2 hours', now() - interval '1 hour', 't1', 'parse', 'b1'),
					('CORE', 'legion/notes-refused-then-pushed', 'main', true, 11, '{"kind":"user","id":"alice"}', now(), 'c1',
						'notes do not parse', null, now(), 't1', 'parse', 'b1');
			`); err != nil {
				t.Fatalf("seed the sources the release before stored: %v", err)
			}
			if err := store.migrate(ctx, migrationsThrough(t, architectureOwedReadVersion)); err != nil {
				t.Fatalf("apply the owed-read migration: %v", err)
			}
			// A source never read counts from the migration, which marked it owed.
			rows, err := store.Pool.Query(ctx, `
				select repo, case
					when read_owed_at is null then 'not owed'
					when read_retry_at is null then 'due at once'
					else 'due ' || extract(epoch from read_retry_at - coalesce(last_sync_at, read_owed_at))::bigint || ' s after its last read'
				end
				from architecture_sources order by repo
			`)
			if err != nil {
				t.Fatalf("read the owed reads: %v", err)
			}
			owed := map[string]string{}
			for rows.Next() {
				var repo, read string
				if err := rows.Scan(&repo, &read); err != nil {
					t.Fatalf("read an owed read: %v", err)
				}
				owed[repo] = read
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				t.Fatalf("read the owed reads: %v", err)
			}
			want := map[string]string{
				"legion/never-read":                    nextPass,
				"legion/saved":                         nextPass,
				"legion/current":                       "not owed",
				"legion/unanswered":                    nextPass,
				"legion/refused":                       nextPass,
				"legion/turned-off":                    "not owed",
				"legion/notes-refused":                 arm.notesRefused,
				"legion/notes-refused-then-unanswered": nextPass,
				"legion/notes-refused-then-pushed":     nextPass,
				"legion/failed-10s-ago":                nextPass,
				"legion/failed-an-hour-ago":            "due at once",
			}
			if !maps.Equal(owed, want) {
				t.Fatalf("after the migration the owed reads are %v; want %v", owed, want)
			}
			var dueIn float64
			if err := store.Pool.QueryRow(ctx, `
				select extract(epoch from read_retry_at - now())::float8 from architecture_sources where repo = 'legion/failed-10s-ago'
			`).Scan(&dueIn); err != nil {
				t.Fatalf("read the retry time of the source that failed 10 seconds before the migration: %v", err)
			}
			if dueIn <= 270 || dueIn > 290 {
				t.Fatalf("the source that failed 10 seconds before the migration is due in %.1f s; want 4 minutes 50 seconds after the migration at most", dueIn)
			}
			// The second save, 20 seconds after the migration, as the Settings PUT writes it.
			if _, err := store.Pool.Exec(ctx, `
				update architecture_sources
				set read_owed_at = read_owed_at - interval '20 seconds', read_retry_at = read_retry_at - interval '20 seconds'
				where repo = 'legion/saved'
			`); err != nil {
				t.Fatalf("let 20 seconds pass after the migration: %v", err)
			}
			type owedRead struct {
				owedAt, retryAt string
				marks, saves    int64
			}
			readOwed := func() owedRead {
				t.Helper()
				var read owedRead
				if err := store.Pool.QueryRow(ctx, `
					select read_owed_at::text, read_retry_at::text, read_marks, settings_saves
					from architecture_sources where repo = 'legion/saved'
				`).Scan(&read.owedAt, &read.retryAt, &read.marks, &read.saves); err != nil {
					t.Fatalf("read the owed read of the saved source: %v", err)
				}
				return read
			}
			before := readOwed()
			if _, err := store.Pool.Exec(ctx, `
				update architecture_sources
				set enabled = true, created_by = '{"kind":"user","id":"bob"}', last_sync_at = null, last_commit = null,
				    last_tree_sha = null, last_error = null, last_error_class = null
				where repo = 'legion/saved'
			`); err != nil {
				t.Fatalf("save the source in Settings again: %v", err)
			}
			after := readOwed()
			if want := (owedRead{before.owedAt, before.retryAt, before.marks + 1, before.saves + 1}); after != want {
				t.Fatalf("the save 20 seconds after the migration left the owed read %+v (before it %+v); want %+v, the one read the migration owed",
					after, before, want)
			}
		})
	}
}
