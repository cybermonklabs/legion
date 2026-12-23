package docs

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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

//nolint:paralleltest // installs pmdoc's process-wide block schema through schemanodes.InstallFromStore.
func TestATypeWaitsOnAPersonByTheStoresManifest(t *testing.T) {
	pmdoctest.UseBlockSchema(t, installedSchema(t))
	database := storetest.Open(t)
	useInquiryAsTheWaitingType(t, database)
	const markdown = inquiryBlock + "\n" + nonwaitingAskBlock
	tree, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatalf("parse the document against the store's schema: %v", err)
	}
	var visited []string
	pmdoc.WalkAskBlocks(tree, func(id string) { visited = append(visited, id) })
	if !slices.Equal(visited, []string{"q1"}) {
		t.Errorf("WalkAskBlocks visited %q, want only %q", visited, "q1")
	}
	askOnly, err := pmdoc.Parse(nonwaitingAskBlock)
	if err != nil {
		t.Fatal(err)
	}
	if pmdoc.HoldsAskBlock(askOnly) {
		t.Error("HoldsAskBlock returned true for a1 alone, want false")
	}

	artifactID := createDocument(t, database, "# First")
	service := newTestServiceOn(t, database)
	service.settle = time.Hour
	if _, err := joinedReplaceText(service, artifactID, markdown, model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("upload the document with q1 and a1: %v", err)
	}
	settleCurrentGeneration(t, service, artifactID)
	if rows := askRowsOn(t, service, artifactID); len(rows) != 1 || blockOf(rows[0]) != "q1" || rows[0].State != "open" {
		t.Errorf("upload's asks: %s; want one open ask on q1 and none on a1", askRowSummaries(rows))
	}
}
