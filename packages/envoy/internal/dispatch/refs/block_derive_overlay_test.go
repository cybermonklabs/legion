package refs

import (
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func TestADerivedIndexComparesThePositionsAnEarlierIndexingQueued(t *testing.T) {
	t.Parallel()
	first := deriveDocument(part{"a", "paragraph", "Alpha."}, part{"b", "paragraph", "Bravo."}, part{"c", "paragraph", "Charlie."})
	swapped := deriveDocument(part{"b", "paragraph", "Bravo."}, part{"a", "paragraph", "Alpha."}, part{"c", "paragraph", "Charlie."})
	d := deriveFixture(t, first)
	writer := model.Actor{Kind: "user", ID: "alice"}
	second := d.writeVersion(t, 2, swapped.markdown, writer)
	third := d.writeVersion(t, 3, first.markdown, writer)
	tx, err := d.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	swap := deriveComparedPlan(t, d, tx, 2, swapped, second, BlockIndex{})
	back := deriveComparedPlan(t, d, tx, 3, first, third, swap.Held())
	if !slices.Equal(back.placedIDs, []string{"a", "b"}) {
		t.Fatalf("restoring queued order places %v, want [a b]", back.placedIDs)
	}
	writeDerivedPlans(t, tx, []BlockIndexing{swap, back}, []versionRecord{second, third})
	if want := map[string]string{"a": "top 0", "b": "top 1", "c": "top 2"}; !reflect.DeepEqual(d.blockPlaces(t), want) {
		t.Fatalf("restored order = %v, want %v", d.blockPlaces(t), want)
	}
}

func TestADerivedIndexKeepsRespellingEligibilityAcrossQueuedChanges(t *testing.T) {
	t.Parallel()
	first := deriveDocument(part{"changed", "paragraph", "Before."}, part{"untouched", "paragraph", "Untouched."})
	next := deriveDocument(part{"changed", "paragraph", "After."}, part{"untouched", "paragraph", "Untouched."})
	d := deriveFixture(t, first)
	writer := model.Actor{Kind: "user", ID: "alice"}
	second := d.writeVersion(t, 2, next.markdown, writer)
	third := d.writeVersion(t, 3, first.markdown, writer)
	tx, err := d.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	whole, err := ReadBlockIndex(t.Context(), tx, d.artifact)
	if err != nil {
		t.Fatal(err)
	}
	if whole.respellable["changed"] != 1 || whole.respellable["untouched"] != 1 {
		t.Fatalf("legacy seed respellable versions = %v, want both at 1", whole.respellable)
	}
	changed := derivePlan(t, d, tx, whole, 2, next, second)
	if err := changed.KeepRespelled(t.Context(), tx); err != nil {
		t.Fatal(err)
	}
	overlaid, err := ReadBlockIndexOver(t.Context(), tx, d.artifact, changed.Held())
	if err != nil {
		t.Fatal(err)
	}
	if _, stale := overlaid.respellable["changed"]; stale || overlaid.respellable["untouched"] != 1 {
		t.Fatalf("queued respellable versions = %v, want untouched alone at 1", overlaid.respellable)
	}
	reversed := deriveComparedPlan(t, d, tx, 3, first, third, changed.Held())
	if err := reversed.KeepRespelled(t.Context(), tx); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(reversed.ids, []string{"changed"}) || !slices.Equal(reversed.textVersions, []int32{3}) || len(reversed.texts) != 1 || reversed.texts[0] == nil || *reversed.texts[0] != "Before." {
		t.Fatalf("reversal writes ids %v, versions %v, texts %v; want changed at 3 with Before.", reversed.ids, reversed.textVersions, reversed.texts)
	}
	writeDerivedPlans(t, tx, []BlockIndexing{changed, reversed}, []versionRecord{second, third})
	if version := d.changes(t)["changed"].version; version != 3 {
		t.Fatalf("reversed text stands at version %d, want 3", version)
	}
}

func TestAHeldThroughTheTypedTiesKeepsWhatTheBlockPassDropped(t *testing.T) {
	t.Parallel()
	for _, ties := range []string{"decision", "opened ask", "question citation"} {
		t.Run(ties, func(t *testing.T) {
			t.Parallel()
			d := newParentDocument(t, parentDatabase(t), "TIES", "ties-md")
			writer := model.Actor{Kind: "user", ID: "alice"}
			spec := "dispatch://" + d.issue + "/artifact/ties-md#b-r1"
			typed := ":::requirement{#r1}\nA requirement.\n:::\n\n" +
				":::decision{#d1 shaped=\"" + spec + "\"}\nWe chose REST.\n:::\n\n" +
				":::ask{#a1 shaped=\"" + spec + "\"}\nWhich transport?\n:::\n"
			first := renderTypedVersion(t, typed+"\n:::requirement{#restored}\nRestored.\n:::\n")
			without := renderTypedVersion(t, typed)
			firstRecord := d.writeVersion(t, 1, first.markdown, writer)
			indexWhole(t, d.database, d, 1, first, firstRecord)
			second := d.writeVersion(t, 2, without.markdown, writer)
			third := d.writeVersion(t, 3, first.markdown, writer)
			ask := answeredAsk(t, d, "a1", second.at)
			tx, err := d.database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(t.Context()) }()
			drop := deriveComparedPlan(t, d, tx, 2, blockDoc{markdown: without.markdown, blocks: without.blocks}, second, BlockIndex{})
			if !slices.Contains(drop.deleted, "restored") {
				t.Fatal("first plan did not drop the restored block")
			}
			facts, err := versionFacts(t.Context(), tx, d.artifact, 2, without, writerSources(tx, d.artifact, writer))
			if err != nil {
				t.Fatal(err)
			}
			var held BlockIndex
			switch ties {
			case "decision":
				plan, err := PlanDecisionNodes(t.Context(), tx, drop.Held(), d.artifact, 2, second.at, facts, graphstore.Uncaused{})
				if err != nil {
					t.Fatal(err)
				}
				if plan.blocks.artifactID == "" {
					t.Fatal("typed pass planned no ties")
				}
				held = plan.Held()
			case "opened ask":
				plan, err := PlanOpenedAskTies(t.Context(), tx, drop.Held(), d.artifact, 2, second.at, facts, map[string]string{"a1": ask})
				if err != nil {
					t.Fatal(err)
				}
				if plan.blocks.artifactID == "" {
					t.Fatal("opened-ask pass planned no ties")
				}
				held = plan.Held()
			case "question citation":
				record, err := ReadIndexedVersion(t.Context(), tx, d.artifact, 2)
				if err != nil {
					t.Fatal(err)
				}
				located := []text.Located{{Ref: text.Ref{Kind: graphstore.KindAsk, ID: ask}, Offset: without.blocks[0].From}}
				plan, err := PlanQuestionCitations(t.Context(), tx, drop.Held(), d.artifact, record, 2, second.at, second.at,
					without.markdown, text.Origins{}, without.blocks, located, facts, []string{ask})
				if err != nil {
					t.Fatal(err)
				}
				if plan.blocks.scope == nil {
					t.Fatal("question citation pass planned no links")
				}
				held = plan.Held()
			}
			if !held.overlay || !held.partial || held.HasNode("restored") || held.HasNode("missing") {
				t.Fatal("typed ties lost the partial overlay or inferred an absent node")
			}
			restore := deriveComparedPlan(t, d, tx, 3, blockDoc{markdown: first.markdown, blocks: first.blocks}, third, held)
			if !slices.Contains(restore.ids, "restored") {
				t.Fatalf("after %s ties, restored row not written afresh: %v", ties, restore.ids)
			}
		})
	}
}
