//go:build testhooks

package store

import (
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	agentMarksMergeVersion = 20270102043727
	agentMarksLeaveVersion = 20270102064920
)

// TestTheKeyFillOfTheReleaseBeforeEndsPastAgentMarks runs the migrations of user_agents while the key fill of the release
// before stands before its first batch.
func TestTheKeyFillOfTheReleaseBeforeEndsPastAgentMarks(t *testing.T) {
	t.Parallel()
	const everyRow = `select jsonb_build_array((select jsonb_agg(to_jsonb(r) order by session_id) from user_agent_read r),
		(select jsonb_agg(to_jsonb(s) order by session_id) from user_agent_state s),
		(select jsonb_agg(to_jsonb(p) order by session_id) from user_agent_pin p), (select jsonb_agg(to_jsonb(u)) from user_threads u))::text`
	older := []string{"user_agent_pin", "user_agent_read", "user_agent_state"}
	tables := append(slices.Clone(older), "user_threads")
	for name, leaves := range map[string]bool{"before the three tables leave it": false, "after the three tables left it": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			before := migrationBefore(t, agentMarksMergeVersion)
			db := openMigratedTestStore(t, before)
			seedContentProjects(t, db)
			for _, statement := range []string{
				`insert into user_agent_read (login, session_id, read_through) values ('bob', 's1', '2026-12-02Z'), ('bob', 's2', '2026-12-01Z')`,
				`insert into user_agent_state (login, session_id, cleared_before) values ('bob', 's1', '2026-12-02Z')`,
				`insert into user_agent_pin (login, session_id, pinned_at) values ('bob', 's2', '2026-12-02Z')`,
				`insert into user_threads (login, thread_id, kind, project_key, read_through)
					values ('bob', 'a7000000-0000-4000-8000-000000000001', 'comment', 'SEEDA', '2026-12-02Z')`,
			} {
				changeRow(t, db, statement)
			}
			keyed := readText(t, db, everyRow)
			if err := pgx.BeginFunc(t.Context(), db.Pool, func(tx pgx.Tx) error {
				statements := []string{`update user_threads set subject_project = null, owner = null, parties = null, target_project_keys = null`}
				for _, table := range older {
					statements = append(statements, `update `+table+` set project_key = null, owner = null, parties = null`)
				}
				return inReplicaRole(t.Context(), tx, statements...)
			}); err != nil {
				t.Fatal(err)
			}
			if readText(t, db, everyRow) == keyed {
				t.Fatal("control: the rows hold their keys before the key fill")
			}
			earlier := cloneRowSecurityClasses(RowSecurityClasses)
			delete(earlier, "user_agents")
			for _, table := range older {
				class := earlier[table]
				class.Leaving = ""
				earlier[table] = class
			}
			fills := slices.DeleteFunc(earlier.keyFills(), func(fill keyFill) bool { return !slices.Contains(tables, fill.table) })
			if len(fills) != len(tables) {
				t.Fatalf("the key fill of the release before has %d steps for %q, want one for each", len(fills), tables)
			}
			fill := holdKeyFillOf(t, db, earlier, fills)

			through, open := agentMarksMergeVersion, older
			if leaves {
				through, open = agentMarksLeaveVersion, nil
			}
			migrateAbove(t, db, before, through)
			stepsOpen := func(names []string) string {
				t.Helper()
				var steps string
				if err := db.Pool.QueryRow(t.Context(), `select coalesce(string_agg(named, ' ' order by named), '') from unnest($1::text[]) named
					where not exists (select from key_fills where table_name = named and done_at is not null)`, names).Scan(&steps); err != nil {
					t.Fatal(err)
				}
				return steps
			}
			if steps := stepsOpen(older); steps != strings.Join(open, " ") {
				t.Errorf("after the migration the open steps are %q, want %q", steps, strings.Join(open, " "))
			}
			fill.release()
			if err := testwait.Receive(t, "the key fill of the release before", fill.ended); err != nil {
				t.Errorf("the key fill of the release before ends with %v", err)
			}
			contentWant(t, db, `select paused || ' ' || coalesce(stopped_because, 'no stop') from key_fill_control`, "false no stop")
			if steps := stepsOpen(tables); steps != "" {
				t.Errorf("after the key fill the steps %q are open, want none", steps)
			}
			if !leaves {
				contentWant(t, db, everyRow, keyed)
			}
		})
	}
}
