package docs

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestRereadSourceReplaysSynthesizedContainerIDs(t *testing.T) {
	t.Parallel()
	schema := pmdoc.CurrentSchemaContext()
	const markdown = "- First\n- Second\n\n| Head |\n| --- |\n| Cell |\n\n:::check{#saved}\nKeep.\n:::\n"
	tree, ids, err := schema.ParseRenderingForReread(markdown)
	if err != nil || len(ids) == 0 {
		t.Fatalf("capture original identities: %v, %d records", err, len(ids))
	}
	again, err := schema.ReplayRendering(markdown, ids)
	if err != nil || !tree.EqualWithBlockIDs(again) {
		t.Fatalf("replayed source changed identities: %v", err)
	}
	if _, err := schema.ReplayRendering(markdown, ids[:len(ids)-1]); !errors.Is(err, pmdoc.ErrSchema) {
		t.Fatalf("missing synthesized identity = %v", err)
	}
	wrong := slices.Clone(ids)
	wrong[0].Type = "wrong"
	if _, err := schema.ReplayRendering(markdown, wrong); !errors.Is(err, pmdoc.ErrSchema) {
		t.Fatalf("wrong synthesized type = %v", err)
	}
}

//nolint:paralleltest // It holds an announced install while a later ledger reuses an evicted entry.
func TestRereadCacheHitPreparesBeforeLateLedgerPromotion(t *testing.T) {
	original := installedSchema(t)
	pmdoctest.UseBlockSchema(t, original)
	service, artifactID := editCostCreatedRoom(t, ":::plan_task{#task}\nWork.\n:::\n\nUnrelated.\n")
	service.settle = time.Hour
	if err := service.warmLiveDocument(t.Context(), artifactID); err != nil {
		t.Fatal(err)
	}
	service.schemaEnabled.Store(false)
	if registration := service.schemaRegistration.Swap(nil); registration != nil {
		registration.Close()
	}
	stored := versionMarkdown(t, service.store, artifactID, 1)
	production := pmdoc.BeginSchemaProduction()
	entry, err := rereadFactsOfProduction(t.Context(), 1, stored, wholeCauseApprovedVersion, production)
	production.Close()
	if err != nil {
		t.Fatal(err)
	}
	cache := service.rereadRoom(artifactID)
	cache.keep(entry, false)
	blocker := pmdoc.BeginSchemaUse()
	defer blocker.Close()
	installed := make(chan error, 1)
	installCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	candidate := lifecycleCalloutSchema(t, true)
	go func() { installed <- pmdoc.InstallContext(installCtx, candidate) }()
	testwait.UntilBeforeAnswer(t, "announced schema", "schema installation", installed, func() (pmdoc.SchemaTransitionState, bool) {
		state, _ := pmdoc.SchemaTransitionStateForTest()
		return state, state.Announced
	})
	tx, err := service.store.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	ctx, ledger := service.Join(t.Context(), tx)
	defer ledger.Discard()
	hit, err := rereadFacts(ctx, tx, rereadVersion{artifactID: artifactID, number: 1, stored: stored, queued: true, approved: true})
	if err != nil || hit != entry {
		t.Fatalf("queued cache hit = %p, %v, want %p", hit, err, entry)
	}
	cache.mu.Lock()
	cache.latest, cache.approved = nil, nil
	cache.mu.Unlock()
	blocker.Close()
	if err := testwait.Receive(t, "publication with entry only on later ledger", installed); err != nil {
		t.Fatal(err)
	}
	if !entry.schema.Facts().Context.EqualEffective(pmdoc.CurrentSchemaContext()) {
		t.Fatal("evicted ledger entry retained stale schema facts")
	}
	whole, blocks, parses := pmdoc.RenderActivityForTest(ledger.joinRereads)
	if cache.entry(1) != entry || whole != 0 || blocks != 0 || parses != 0 {
		t.Fatalf("promotion lost entry or performed work: %d/%d/%d", whole, blocks, parses)
	}
}

//nolint:paralleltest // It publishes between the preliminary and final carry snapshots.
func TestRereadCarryPairCapturesPublicationBetweenReads(t *testing.T) {
	original := installedSchema(t)
	pmdoctest.UseBlockSchema(t, original)
	const stored = ":::ask{#ask urgency=\"low\" state=\"open\"}\nWhich?\n\n- One\n- Two\n:::\n"
	production := pmdoc.BeginSchemaProduction()
	entry, err := rereadFactsOfProduction(t.Context(), 1, stored, wholeCauseApprovedVersion, production)
	if err != nil {
		production.Close()
		t.Fatal(err)
	}
	tree, err := entry.originalTree()
	if err != nil {
		production.Close()
		t.Fatal(err)
	}
	rendered := renderedTree{tree: tree, markdown: entry.text, offsets: entry.offsets, layout: entry.layout, schema: entry.schema}
	_, before := captureCarryRendering(t.Context(), rendered)
	blocker := pmdoc.BeginSchemaUse()
	defer blocker.Close()
	production.Close()
	installed := make(chan error, 1)
	installCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	candidate := lifecycleCalloutSchema(t, true)
	go func() { installed <- pmdoc.InstallContext(installCtx, candidate) }()
	testwait.UntilBeforeAnswer(t, "announced schema", "schema installation", installed, func() (pmdoc.SchemaTransitionState, bool) {
		state, _ := pmdoc.SchemaTransitionStateForTest()
		return state, state.Announced
	})
	later := pmdoc.BeginSchemaProduction()
	if err := entry.prepareUse(t.Context(), later); err != nil {
		later.Close()
		t.Fatal(err)
	}
	later.Close()
	blocker.Close()
	if err := testwait.Receive(t, "schema publication between carry reads", installed); err != nil {
		t.Fatal(err)
	}
	_, input, err := captureCarryPair(t.Context(), rendered, carryInput{facts: func() (*rereadEntry, error) { return entry, nil }})
	if err != nil || input.context.EqualEffective(before) || !input.context.EqualEffective(input.approvedFacts.Context) {
		t.Fatalf("final pair mixed the preliminary context: %v", err)
	}
}
