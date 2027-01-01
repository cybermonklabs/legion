//go:build testhooks

package graph_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

type blockLink struct {
	Kind                   string
	FromKind, ToKind       string
	FromDocument, FromID   string
	ToDocument, ToID       string
	FromBlockID, ToBlockID string
	CreatedAt              time.Time
}

func compareBlockLinks(t *testing.T, stage string, got []apitest.BlockLink, want []blockLink) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: links = %#v, want %d", stage, got, len(want))
	}
	for index, link := range got {
		gotLink := blockLink{
			Kind:     link.Kind,
			FromKind: link.From.Kind, ToKind: link.To.Kind,
			FromDocument: link.From.Document, FromID: link.From.ID,
			ToDocument: link.To.Document, ToID: link.To.ID,
			FromBlockID: link.From.BlockID, ToBlockID: link.To.BlockID,
			CreatedAt: link.CreatedAt.UTC(),
		}
		wanted := want[index]
		wanted.CreatedAt = wanted.CreatedAt.UTC()
		if gotLink != wanted {
			t.Fatalf("%s: link %d = %#v, want %#v", stage, index, gotLink, wanted)
		}
	}
}

func TestBlockLinksListLinksFromBlocksOfOneDocumentToBlocksOfAnother(t *testing.T) {
	t.Parallel()
	handler, database := testserver.BlockIndexHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	holdIt := ":::callout{#hold-it kind=\"note\" title=\"\"}\nHold it.\n:::"
	issue := apitest.CreateSpecIssue(t, handler, "CORE", apitest.ShipIt("Ship it.")+"\n\n"+holdIt+"\n\nOther paragraph.\n")
	specRef := "dispatch://" + issue.Key + "/spec"
	specKey := issue.Key + "/spec"

	shipParagraph := "Ship per " + specRef + "#b-ship%5Fit."
	rollout := testserver.UploadIssueDocument(t, handler, issue.Key, "rollout.md",
		":::callout{#first_call kind=\"note\" title=\"\"}\nDecided.\n:::\n\n"+shipParagraph+"\n")
	rolloutRef := "dispatch://" + issue.Key + "/artifact/" + rollout.Slug
	rolloutKey := rollout.RefKey
	rolloutV1 := apitest.LatestVersion(t, database, rollout.ID)
	holdParagraph := "Hold per " + specRef + "#b-hold-it."
	testserver.EditIssueDocument(t, handler, issue.Key, rollout.Slug, []map[string]any{{"op": "insert", "after": "end", "markdown": holdParagraph}})
	rolloutV2 := apitest.LatestVersion(t, database, rollout.ID)
	if rolloutV1.Number != 1 || rolloutV2.Number != 2 {
		t.Fatalf("rollout.md versions = %d, %d, want 1, 2", rolloutV1.Number, rolloutV2.Number)
	}

	citeParagraph := "Spec cites " + rolloutRef + "#b-first%5Fcall."
	testserver.EditSpec(t, handler, issue.Key, []map[string]any{{"op": "insert", "markdown": citeParagraph, "before": "Other paragraph."}})
	specV2 := apitest.LatestVersion(t, database, issue.PrimaryArtifactID)

	rolloutBlocks := testserver.BlockIDsByText(t, handler, rollout.ID)
	shipFrom, holdFrom := rolloutBlocks[shipParagraph], rolloutBlocks[holdParagraph]
	citeFrom := testserver.BlockIDsByText(t, handler, issue.PrimaryArtifactID)[citeParagraph]
	if shipFrom == "" || holdFrom == "" || citeFrom == "" {
		t.Fatalf("citing paragraphs' ids = %q, %q, %q, want each listed by GET …/blocks", shipFrom, holdFrom, citeFrom)
	}

	for _, document := range []struct{ ref, id string }{{rolloutRef, rollout.ID}, {specRef, issue.PrimaryArtifactID}} {
		if node := apitest.ReadNode(t, handler, document.ref); node.Kind != "artifact" || node.ID != document.id || node.Ref != document.ref {
			t.Fatalf("the node of %s = %#v, want the document %s", document.ref, node, document.id)
		}
	}
	compareBlockLinks(t, "rollout.md to the spec", apitest.ReadBlockLinks(t, handler, rolloutRef, specRef), []blockLink{
		{
			Kind:         "mentions",
			FromDocument: rolloutRef, FromID: rolloutKey + "#" + holdFrom, FromKind: "block", FromBlockID: holdFrom,
			ToDocument: specRef, ToID: specKey + "#hold-it", ToKind: "block", ToBlockID: "hold-it",
			CreatedAt: rolloutV2.CreatedAt,
		},
		{
			Kind:         "mentions",
			FromDocument: rolloutRef, FromID: rolloutKey + "#" + shipFrom, FromKind: "block", FromBlockID: shipFrom,
			ToDocument: specRef, ToID: specKey + "#ship_it", ToKind: "block", ToBlockID: "ship_it",
			CreatedAt: rolloutV1.CreatedAt,
		},
	})

	compareBlockLinks(t, "the spec to rollout.md", apitest.ReadBlockLinks(t, handler, specRef, rolloutRef), []blockLink{{
		Kind:         "mentions",
		FromDocument: specRef, FromID: specKey + "#" + citeFrom, FromKind: "block", FromBlockID: citeFrom,
		ToDocument: rolloutRef, ToID: rolloutKey + "#first_call", ToKind: "block", ToBlockID: "first_call",
		CreatedAt: specV2.CreatedAt,
	}})
}

func TestBlockLinksListALinkWithinOneDocument(t *testing.T) {
	t.Parallel()
	handler, database := testserver.BlockIndexHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue, blockRef := apitest.CreateShipItSpec(t, handler, "CORE")
	specRef := "dispatch://" + issue.Key + "/spec"

	compareBlockLinks(t, "the spec to itself before any link", apitest.ReadBlockLinks(t, handler, specRef, specRef), nil)

	paragraph := "See " + blockRef + "."
	testserver.EditSpec(t, handler, issue.Key, []map[string]any{{"op": "insert", "markdown": paragraph, "before": "Other paragraph."}})
	version := apitest.LatestVersion(t, database, issue.PrimaryArtifactID)
	paragraphID := testserver.BlockIDsByText(t, handler, issue.PrimaryArtifactID)[paragraph]
	if paragraphID == "" {
		t.Fatalf("the inserted paragraph %q is not among GET …/blocks", paragraph)
	}
	compareBlockLinks(t, "the spec to itself", apitest.ReadBlockLinks(t, handler, specRef, specRef), []blockLink{{
		Kind:         "mentions",
		FromDocument: specRef, FromID: issue.Key + "/spec#" + paragraphID, FromKind: "block", FromBlockID: paragraphID,
		ToDocument: specRef, ToID: issue.Key + "/spec#ship_it", ToKind: "block", ToBlockID: "ship_it",
		CreatedAt: version.CreatedAt,
	}})
}
