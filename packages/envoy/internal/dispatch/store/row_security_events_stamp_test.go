package store

import (
	"maps"
	"slices"
	"testing"
)

// Several stages write the stamp of events, and each replaces the whole function. So the cases read the installed schema:
// a stage that leaves out what an earlier one added shows here, and not in the text of any single migration.
func TestTheInstalledStampOfEventsHoldsEveryStagesRule(t *testing.T) {
	t.Parallel()
	for _, rule := range []struct {
		name, source, kind, payload string
		want, without               string
	}{
		{
			name: "a notice of an undelivered message takes the project of its source", source: "events", kind: "role.undelivered",
			payload: `jsonb_build_object('role', 'keeper', 'event_id', (select id from events where issue_key = 'STAMPB-1'))`,
			want:    "{STAMPB} f {}", without: "{} f {}",
		},
		{
			name: "the state of an unknown agent belongs to nobody", source: "agent_sessions", kind: "user_agent_state.updated",
			payload: `jsonb_build_object('session_id', 'never-recorded')`,
			want:    "{} t {}", without: "{} f {}",
		},
	} {
		t.Run(rule.name, func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			changeRow(t, database, `insert into projects (key, name, default_assignee, owner) select key, key, 'carol', 'carol' from unnest(array['STAMPA', 'STAMPB']) key`)
			changeRow(t, database, `insert into issues (key, project_key, number, title, created_by, rank)
				select project || '-1', project, 1, project, '{"kind":"user","id":"carol"}', 'a' from unnest(array['STAMPA', 'STAMPB']) project`)
			changeRow(t, database, `insert into events (issue_key, seq, type, actor, payload, notify)
				values ('STAMPB-1', 1, 'message.created', '{"kind":"system","id":"test"}', '{}', false)`)
			stamped := func() string {
				t.Helper()
				return readText(t, database, `insert into events (issue_key, seq, type, actor, payload, notify)
					select 'STAMPA-1', count(*) + 1, '`+rule.kind+`', '{"kind":"system","id":"dispatch-outbox"}', `+rule.payload+`, false
					from events where issue_key = 'STAMPA-1'
					returning concat_ws(' ', target_project_keys, target_owner_required, target_parties)`)
			}
			if held := stamped(); held != rule.want {
				t.Errorf("the installed stamp gives %s the targets %q, want %q", rule.kind, held, rule.want)
			}
			classes := maps.Clone(RowSecurityClasses)
			events := classes["events"]
			events.Targets = slices.DeleteFunc(slices.Clone(events.Targets), func(edge RowSecurityParent) bool { return edge.Table == rule.source })
			classes["events"] = events
			function, err := classes.stampSQL("events")
			if err != nil {
				t.Fatal(err)
			}
			changeRow(t, database, function)
			if held := stamped(); held != rule.without {
				t.Errorf("a stamp without %s gives %s the targets %q, want %q, or this case would not find the loss", rule.source, rule.kind, held, rule.without)
			}
		})
	}
}
