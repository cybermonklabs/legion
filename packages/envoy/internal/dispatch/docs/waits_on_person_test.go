package docs

import (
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
// schema that adds the type `inquiry`, a copy of `ask`, waiting on a person, and clears that
// property on `ask`. The caller restores the process-wide schema (pmdoctest.UseBlockSchema).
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
	`); err != nil {
		t.Fatalf("flag inquiry and clear ask in the store's block schema: %v", err)
	}
	if err := schemanodes.InstallFromStore(ctx, database.Pool); err != nil {
		t.Fatalf("install the store's block schema: %v", err)
	}
}
