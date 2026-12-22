//go:build testhooks

package graphcensus

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

//nolint:paralleltest // the sizing census installs pmdoc's process-wide block schema.
func TestTheAskCopyCensusCountsTheStoresWaitingTypes(t *testing.T) {
	var installed pmdoc.BlockSchema
	if err := json.Unmarshal(pmdoc.SchemaJSON(), &installed); err != nil {
		t.Fatalf("decode the installed block schema: %v", err)
	}
	pmdoctest.UseBlockSchema(t, installed)
	database := storetest.Open(t)
	ctx := t.Context()
	if _, err := database.Pool.Exec(ctx, `
		insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		select kind, 'inquiry', supertag, visibility, state,
		       attributes || jsonb_build_object('waits_on_person', true, 'position', (
		           select max((attributes->>'position')::integer) + 1
		           from graph_nodes where kind = 'supertag' and attributes->>'block_type' = 'true'
		       )), made_at, made_by, source_event
		from graph_nodes where kind = 'supertag' and id = 'ask';

		insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		select kind, 'inquiry/' || split_part(id, '/', 2), supertag, visibility, state,
		       attributes, made_at, made_by, source_event
		from graph_nodes where kind = 'attribute' and id like 'ask/%';

		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
		select from_kind, 'inquiry/' || split_part(from_id, '/', 2), kind, to_kind, 'inquiry', at, who,
		       source_event, legacy_source_seq, asserted
		from graph_tuples
		where kind = 'attribute_of' and from_kind = 'attribute' and to_kind = 'supertag' and to_id = 'ask';

		update graph_nodes set attributes = attributes || '{"waits_on_person":false}'::jsonb
		where kind = 'supertag' and id = 'ask';

		update graph_nodes set attributes = jsonb_set(attributes, '{parents}', coalesce(attributes->'parents', '[]'::jsonb) || '["inquiry"]'::jsonb)
		where kind = 'supertag' and id = 'reading';
	`); err != nil {
		t.Fatalf("flag inquiry and clear ask in the store's block schema: %v", err)
	}
	// Each copied block shares an id with an ask on a different document of the same issue.
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('CORE-1', 'CORE', 1, 'One', '{"kind":"user","id":"alice"}', 'U');
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ('CORE-1', 'CORE', 'source', 'source.md', 'doc', false, '{"kind":"user","id":"alice"}'),
		       ('CORE-1', 'CORE', 'copy', 'copy.md', 'doc', false, '{"kind":"user","id":"alice"}');

		insert into asks (issue_key, author, question, created_at, block_artifact_id, block_id)
		select d.issue_key, '{"kind":"user","id":"alice"}', b.question, now() - interval '40 days', d.id, b.id
		from artifacts d cross join (values ('q1', 'Which transport?'), ('q2', 'Which format?'), ('a1', 'Which region?')) b(id, question)
		where d.ref_key = 'CORE-1/source';

		insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
		select d.id, b.id, d.ref_key || '#' || b.id, b.type, '', b.question, 1, now()
		from artifacts d cross join (values
		    ('q1', 'inquiry', 'Which transport?'), ('q2', 'inquiry', 'Which format?'), ('a1', 'ask', 'Which region?')
		) b(id, type, question)
		where d.ref_key = 'CORE-1/copy';
	`); err != nil {
		t.Fatalf("write source asks and their three copies: %v", err)
	}
	report, err := StoreCensus(ctx, database.Pool.Config().ConnString(), true, declining())
	if err != nil {
		t.Fatalf("take the sizing census: %v", err)
	}
	if report.Sizing == nil {
		t.Fatal("the census has no sizing report")
	}
	for _, kind := range report.Sizing.Kinds {
		if kind.Name == "ask_copy" {
			if kind.Writes != 2 {
				t.Errorf("sizing ask_copy count = %d, want 2 (the two inquiry copies only)", kind.Writes)
			}
			return
		}
	}
	t.Fatal("the sizing report has no ask_copy count")
}
