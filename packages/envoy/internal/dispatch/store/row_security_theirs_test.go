package store

import "testing"

// TestTheJoinedStampsKeepTheRulesOfTheContentStages: the joined stage writes the stamps of events and graph_nodes again, with
// more sources, and both rules belong to the stage before it.
func TestTheJoinedStampsKeepTheRulesOfTheContentStages(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, project := range []string{"HOME", "SEEN", "PRIV"} {
		plant(t, database, "projects", map[string]any{"key": project})
	}
	plant(t, database, "issues", map[string]any{"key": "HOME-1", "project_key": "HOME"})
	changeRow(t, database, `insert into events (issue_key, type, actor, payload, notify, seq) values
		('HOME-1', 'role.undelivered', '{"kind":"system","id":"dispatch-outbox"}', '{"role":"reviewer"}', false, 1),
		('HOME-1', 'issue.updated', '{"kind":"user","id":"carol"}', '{}', false, 2)`)
	contentWant(t, database, `select string_agg(concat_ws(' ', type, target_project_keys), ', ' order by seq) from events`,
		"role.undelivered {*}, issue.updated {}")
	for role, want := range map[string]string{
		"PRIV.reviewer":             "PRIV {PRIV}",
		"legion-seen-tester":        "SEEN {SEEN}",
		"legion-seen-priv-7-tester": "SEEN {PRIV,SEEN}",
		"reviewer":                  "{}",
	} {
		changeRow(t, database, `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			values ('role', $1, 'role', 'project', 'live', now(), '{"kind":"user","id":"carol"}', 0)`, role)
		contentWant(t, database, `select concat_ws(' ', subject_project, target_project_keys) from graph_nodes where kind = 'role' and id = `+QuoteLiteral(role), want)
	}
}
