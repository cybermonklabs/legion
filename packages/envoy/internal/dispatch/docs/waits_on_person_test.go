package docs

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// inquiryBlock is a block of `inquiry`, the type useInquiryAsTheWaitingType makes wait on a
// person, and nonwaitingAskBlock an ask block, which that manifest no longer treats as one.
const (
	inquiryBlock = `:::inquiry{#q1 urgency="med"}
Which transport?

- REST
- gRPC
:::
`
	nonwaitingAskBlock = `:::ask{#a1 urgency="med"}
Which region?

- East
- West
:::
`
)

// useInquiryAsTheWaitingType installs, through the server's path for the store's manifest, a block
// schema that adds the type `inquiry`, a copy of `ask`, waiting on a person and a parent of
// `reading`, and clears that property on `ask`. The caller restores the process-wide schema
// (pmdoctest.UseBlockSchema).
func useInquiryAsTheWaitingType(t *testing.T, database *store.Store) {
	t.Helper()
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
	if err := schemanodes.InstallFromStore(ctx, database.Pool); err != nil {
		t.Fatalf("install the store's block schema: %v", err)
	}
}

// specHead is the spec the restore tests below start from, with no block that waits on a person.
const specHead = "# Spec\n\n:::requirement{#r1}\nThe store holds the corpus.\n:::\n"

// inquiry is inquiryBlock under the block id id.
func inquiry(id string) string { return strings.Replace(inquiryBlock, "#q1", "#"+id, 1) }

// sourceless gives the spec an answered block of typ, which the release before's agent then
// drops, and points its ask's row at z5, a block no version of the spec held. It answers z5, the
// block's wording and the ask's id.
func sourceless(t *testing.T, issue *restoreIssue, typ string) (string, string, string) {
	t.Helper()
	issue.replaceAsPerson(issue.spec, specHead+"\n"+strings.Replace(inquiry("q5"), ":::inquiry{", ":::"+typ+"{", 1))
	held := issue.answer(issue.spec, "q5", "REST.")
	issue.replace(issue.spec, specHead)
	if _, err := issue.database.Pool.Exec(t.Context(), `update asks set block_id = 'z5' where id = $1`, held); err != nil {
		t.Fatalf("point the row of q5 at a block no version held: %v", err)
	}
	return "z5", "Which transport?", held
}
