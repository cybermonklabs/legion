//go:build testhooks

package refs

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

//nolint:paralleltest // installs pmdoc's process-wide block schema through schemanodes.InstallFromStore.
func TestABlockOfEachTypeThatWaitsOnAPersonHoldsItsAsk(t *testing.T) {
	var installed pmdoc.BlockSchema
	if err := json.Unmarshal(pmdoc.SchemaJSON(), &installed); err != nil {
		t.Fatalf("decode the installed block schema: %v", err)
	}
	pmdoctest.UseBlockSchema(t, installed)
	database := storetest.Open(t)
	ctx := t.Context()
	if _, err := database.Pool.Exec(ctx, `
		create temporary table added on commit drop as
		select name, place from unnest(array['inquiry', 'null']) with ordinality as named (name, place);

		insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		select kind, added.name, supertag, visibility, state,
		       attributes || jsonb_build_object('position', added.place + (
		           select max((attributes->>'position')::integer)
		           from graph_nodes where kind = 'supertag' and attributes->>'block_type' = 'true'
		       )), made_at, made_by, source_event
		from graph_nodes, added where kind = 'supertag' and id = 'ask';

		insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		select kind, added.name || '/' || split_part(id, '/', 2), supertag, visibility, state,
		       attributes, made_at, made_by, source_event
		from graph_nodes, added where kind = 'attribute' and id like 'ask/%';

		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
		select from_kind, added.name || '/' || split_part(from_id, '/', 2), kind, to_kind, added.name, at, who,
		       source_event, legacy_source_seq, asserted
		from graph_tuples, added
		where kind = 'attribute_of' and from_kind = 'attribute' and to_kind = 'supertag' and to_id = 'ask';

		update graph_nodes set attributes = jsonb_set(attributes, '{parents}', attributes->'parents' || '["inquiry", "null"]'::jsonb)
		where kind = 'supertag' and id = 'reading';
	`); err != nil {
		t.Fatalf("add inquiry and null, two more types that wait on a person, to the store's block schema: %v", err)
	}
	if err := schemanodes.InstallFromStore(ctx, database.Pool); err != nil {
		t.Fatalf("install the store's block schema: %v", err)
	}
	waiting := []string{"ask", "inquiry", "null"}
	if types := pmdoc.WaitingTypes(); !slices.Equal(types, waiting) {
		t.Fatalf("the types %q wait on a person, want %q", types, waiting)
	}

	for _, blockType := range waiting {
		t.Run(blockType, func(t *testing.T) {
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			createReferenceProject(t, tx, "CORE")
			createReferenceIssue(t, tx, "CORE-1", "CORE")
			insertSecondIssue(t, tx)
			document, refKey := createReferenceArtifact(t, tx, "CORE-1", "CORE", "notes")
			var ask string
			if err := tx.QueryRow(ctx, `
				insert into asks (issue_key, author, question, block_id, block_artifact_id)
				values ('CORE-1', '{"kind":"session","id":"s1"}', 'Which way for CORE-2?', 'q1', $1)
				returning id::text`, document).Scan(&ask); err != nil {
				t.Fatalf("write the block ask: %v", err)
			}
			requireHeld := func(when string, want bool) {
				t.Helper()
				var held bool
				if err := tx.QueryRow(ctx, `select `+AskBlockHeldSQL("a")+` from asks a where a.id = $1::uuid`, ask).Scan(&held); err != nil {
					t.Fatalf("read whether a block holds the ask: %v", err)
				}
				if held != want {
					t.Errorf("%s the ask reads as held = %t, want %t", when, held, want)
				}
			}
			requireOwedBy := func(change, statement string, args ...any) {
				t.Helper()
				settleFormsQueue(t, tx)
				execAll(t, tx, args, statement)
				if owed := formsOwed(t, tx); !slices.Equal(owed, []string{"ask " + ask}) {
					t.Errorf("the forms queue owes %v once %s, want the ask", owed, change)
				}
			}
			const hold = `
				insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
				values ($1::uuid, 'q1', $2, $3, '', 'Which way for CORE-2?', 1, now())`
			const retype = `update document_blocks set type = $2 where artifact_id = $1::uuid and block_id = 'q1'`

			requireOwedBy("its block comes", hold, document, refKey+"#q1", blockType)
			requireHeld("while its block stands", true)
			requireOwedBy("its block leaves", `delete from document_blocks where artifact_id = $1::uuid and block_id = 'q1'`, document)
			requireHeld("once its block left", false)
			requireOwedBy("its block comes back", hold, document, refKey+"#q1", blockType)
			requireOwedBy("its block becomes a paragraph", retype, document, "paragraph")
			requireHeld("while a paragraph has its block's id", false)
			requireOwedBy("the paragraph becomes its block again", retype, document, blockType)

			settleFormsQueue(t, tx)
			execAll(t, tx, []any{ask}, `insert into refs_forms_owed (kind, id) values ('ask', $1::uuid)`)
			indexOwedAsk(t, tx, ask)
			if edges := edgesFrom(t, tx, "ask", ask); len(edges) != 0 {
				t.Errorf("the ask whose block its document holds writes the edges %v, want none", edges)
			}
			if targets := askPartTargets(t, tx, ask); len(targets) != 0 {
				t.Errorf("the parts of the ask whose block its document holds link to %v, want nothing", targets)
			}
			resetOneSourceSeed(t, tx)
			seedInBatches(t, tx, 10, clock.Real())
			if owed := oneSourceSeedOwed(t, tx); !slices.Equal(owed, []string{"ask " + ask}) {
				t.Errorf("the one source seed owes %v, want the ask whose block its document holds", owed)
			}
		})
	}
}
