package api

import (
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func seedSightMetadata(t *testing.T, f *sightFixture) {
	t.Helper()
	definition := uuid.NewString()
	seedExec(t, f.rig.database, "record the control reader's private definition", `
		insert into definitions (id, person, ask_id, project, words, inputs, definitions)
		values ($1::uuid, $2, $3::uuid, $4, array['HIDDEN terminology'], array['text'],
			'[{"words":"HIDDEN terminology","meaning":"HIDDEN source words","links":[]}]'::jsonb)`,
		definition, sightControl, f.hidden.ask, sightHidden)
	if err := f.rig.database.RecordDefineUse(t.Context(), f.rig.database.Pool, store.DefineUse{
		DefinitionID: definition, Person: sightControl, Project: sightHidden,
		Words: []string{"HIDDEN terminology"}, Answers: "ask:" + f.hidden.ask,
	}); err != nil {
		t.Fatal(err)
	}
	seedExec(t, f.rig.database, "record a private related check", `
		insert into related_checks (project_key, source_kind, source_issue_key, source_ask_id,
			actor_kind, actor_id, outcome, search, terms, keyword_ms, total_ms, related_count)
		values ($1, 'ask', $2, $3::uuid, 'user', $4, 'found', 'keywords_only', array['HIDDEN'], 1, 2, 1)`,
		sightHidden, f.hidden.issue, f.hidden.ask, sightControl)
	seedExec(t, f.rig.database, "record a private suggestion to a visible target", `
		insert into write_suggestions (source_kind, source_issue_key, source_ask_id, actor_kind, actor_id,
			role, rank, suggested_kind, suggested_id, suggested_issue_key, suggested_project_key)
		values ('ask', $1, $2::uuid, 'user', $3, 'other_project', 0, 'issue', $4, $4, $5)`,
		f.hidden.issue, f.hidden.ask, sightControl, f.seen.issue, sightSeen)
	if f.hiddenHandoff == "" {
		if err := f.rig.database.Pool.QueryRow(t.Context(), `
			insert into handoffs (issue_key, phase, version, body, author)
			select $1, 'plan', coalesce(max(version), 0) + 1, '{"summary":"HIDDEN handoff"}',
				jsonb_build_object('kind', 'user', 'id', $2::text)
			from handoffs where issue_key = $1 and phase = 'plan'
			returning id::text`, f.hidden.issue, sightControl).Scan(&f.hiddenHandoff); err != nil {
			t.Fatal(err)
		}
	}
}
