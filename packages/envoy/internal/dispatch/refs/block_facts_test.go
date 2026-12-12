package refs

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestCanonicalDeferredFactsCountOmittedSiblingsAndRetractMovesAndRetypes(t *testing.T) {
	t.Parallel()
	database := parentDatabase(t)
	document := newParentDocument(t, database, "FACT", "canonical-md")
	alice := model.Actor{Kind: "user", ID: "alice"}
	ctx := context.Background()
	versions := []string{
		"An omitted top-level sibling.\n\n::::callout{#k kind=\"note\" title=\"\"}\nAn omitted child sibling.\n\n:::requirement{#r}\nThe requirement.\n:::\n::::\n",
		"An omitted top-level sibling.\n\n:::check{#r}\nThe moved and retyped check.\n:::\n\n::::callout{#k kind=\"note\" title=\"\"}\nThe container no longer holds a typed block.\n::::\n",
		"The typed block and its container are gone.\n",
	}
	for index, markdown := range versions {
		version := index + 1
		rendered := renderTypedVersion(t, markdown)
		recorded := document.writeVersion(t, version, rendered.markdown, alice)
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		facts, err := versionFacts(ctx, tx, document.artifact, version, rendered, writerSources(tx, document.artifact, alice))
		if err != nil {
			tx.Rollback(ctx)
			t.Fatal(err)
		}
		held, err := ReadBlockIndex(ctx, tx, document.artifact)
		if err != nil {
			tx.Rollback(ctx)
			t.Fatal(err)
		}
		record, err := ReadIndexedVersion(ctx, tx, document.artifact, version)
		if err != nil {
			tx.Rollback(ctx)
			t.Fatal(err)
		}
		plan, err := PlanDecisionNodes(ctx, tx, held, document.artifact, version, recorded.at, facts, graphstore.Uncaused{}, &AuthoredVersion{Record: record, Blocks: rendered.blocks, Pointers: rendered.pointers})
		if err != nil {
			tx.Rollback(ctx)
			t.Fatal(err)
		}
		if err := store.RunWrite(ctx, tx, plan.Queue); err != nil {
			tx.Rollback(ctx)
			t.Fatal(err)
		}
		if err := graphstore.Caused(ctx, tx, plan.Stated(), recorded.event); err != nil {
			tx.Rollback(ctx)
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		want := map[string]map[string]string{}
		if version == 1 {
			want["k"] = map[string]string{"node_type": "callout", "rank": "1"}
			want["r"] = map[string]string{"node_type": "requirement", "rank": "1"}
		} else if version == 2 {
			want["r"] = map[string]string{"node_type": "check", "rank": "1"}
		}
		check := func() {
			for _, id := range []string{"k", "r"} {
				for _, kind := range []string{"node_type", "rank"} {
					value, found, err := graphstore.CurrentValue(ctx, database.Pool, BlockNodeKind, document.address(id), kind)
					if err != nil {
						t.Fatal(err)
					}
					expected, holds := want[id][kind]
					if found != holds || holds && value != expected {
						t.Errorf("version %d %s/%s = %q (%t), want %q (%t)", version, id, kind, value, found, expected, holds)
					}
				}
			}
		}
		check()
		indexWhole(t, database, document, version, rendered, recorded)
		check()
	}
}

// A decision's climb breaks at a reading, but a requirement under the same callout needs that
// reading and everything above it, whichever of the two comes first in the document.
func TestTypedChainsCoverAncestorsADecisionClimbStopsAt(t *testing.T) {
	t.Parallel()
	blocks := []model.ArtifactBlock{
		{ID: "reading", Type: readingType, From: 0, To: 100},
		{ID: "callout", Type: "callout", From: 10, To: 90},
		{ID: "decision", Type: decisionType, From: 20, To: 40},
		{ID: "requirement", Type: "requirement", From: 50, To: 70},
	}
	if cover, want := authoredCover(blocks, []bool{true, true, true, true}, true), []bool{true, true, false, true}; !slices.Equal(cover, want) {
		t.Fatalf("cover = %v, want %v", cover, want)
	}
}
