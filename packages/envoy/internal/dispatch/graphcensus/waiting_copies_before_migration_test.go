//go:build testhooks

package graphcensus

import (
	"encoding/json"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

//nolint:paralleltest // the sizing census installs pmdoc's process-wide block schema.
func TestTheAskCopyCensusCountsCopiesBeforeTheWaitingTypeMigration(t *testing.T) {
	var installed pmdoc.BlockSchema
	if err := json.Unmarshal(pmdoc.SchemaJSON(), &installed); err != nil {
		t.Fatalf("decode the installed block schema: %v", err)
	}
	pmdoctest.UseBlockSchema(t, installed)
	database := storetest.Open(t)
	ctx := t.Context()
	if _, err := database.Pool.Exec(ctx, `
		update graph_nodes set attributes = attributes - 'waits_on_person'
		where kind = 'supertag' and id = 'ask';

		insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('CORE-1', 'CORE', 1, 'One', '{"kind":"user","id":"alice"}', 'U');
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ('CORE-1', 'CORE', 'source', 'source.md', 'doc', false, '{"kind":"user","id":"alice"}'),
		       ('CORE-1', 'CORE', 'copy', 'copy.md', 'doc', false, '{"kind":"user","id":"alice"}');

		insert into asks (issue_key, author, question, created_at, block_artifact_id, block_id)
		select issue_key, '{"kind":"user","id":"alice"}', 'Which region?', now() - interval '40 days', id, 'a1'
		from artifacts where ref_key = 'CORE-1/source';

		insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
		select id, 'a1', ref_key || '#a1', 'ask', '', 'Which region?', 1, now()
		from artifacts where ref_key = 'CORE-1/copy';
	`); err != nil {
		t.Fatalf("write a source ask and its copy over the pre-migration schema: %v", err)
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
			if kind.Writes != 1 {
				t.Errorf("sizing ask_copy count = %d, want 1 before the migration", kind.Writes)
			}
			return
		}
	}
	t.Fatal("the sizing report has no ask_copy count")
}
