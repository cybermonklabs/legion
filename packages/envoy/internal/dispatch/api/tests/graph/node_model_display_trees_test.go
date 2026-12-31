//go:build testhooks

package graph_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

type nodeModelNodes struct {
	comment         model.Comment
	lens, premortem issues.LensInvokedForTest
	finding         issues.LensFindingForTest
	risk            issues.RiskWrittenForTest
	constraint      issues.ConstraintReadForTest
	run             going.GoingRequestForTest
}

func writeNodeModelNodes(t *testing.T, rig testserver.ReasoningRig) nodeModelNodes {
	t.Helper()
	linked := "dispatch://" + rig.Issue
	var nodes nodeModelNodes
	nodes.comment = apitest.CreateThreadComment(t, rig.Handler, rig.Issue, map[string]any{"body": "Check **this** <!-- aside --> first, as " + linked + " says."}, "alice")
	nodes.lens = rig.Invoke(rig.Spec, "trade-off", "alice", map[string]any{
		"verdict": "Keep **one** region.", "findings": []string{"A second region *doubles* the cost."},
	})
	nodes.finding = nodes.lens.Findings[0]
	nodes.premortem = rig.Invoke(rig.Spec, graphstore.LensKindPreMortem, "alice", map[string]any{"verdict": "The *migration* is the risk."})
	nodes.risk = apitest.DecodeBody[issues.RiskWrittenForTest](t, apitest.PostTrees(t, rig.Handler, "/api/v1/issues/"+rig.Issue+"/risks", map[string]any{
		"lens": nodes.premortem.Address, "heading": "The **migration** locks the table.",
		"early_warning": "Writes queue.", "prevention": "Build the index *concurrently*.",
	}, false, http.StatusCreated))
	nodes.constraint = apitest.DecodeBody[issues.ConstraintReadForTest](t, apitest.PostTrees(t, rig.Handler, "/api/v1/issues/"+rig.Issue+"/constraints",
		map[string]any{"standard": "RFC **9110**", "reference": "section 9.2.2"}, false, http.StatusCreated))
	nodes.run = apitest.DecodeBody[going.GoingRequestForTest](t, apitest.PostTrees(t, rig.Handler, "/api/v2/going-requests",
		map[string]any{"words": "Which **risk** comes first?"}, false, http.StatusCreated))
	return nodes
}

// If this test fails because it is brittle, delete it.
func TestAPersonsPageTitlesCarryTheirTreesOnlyUnderTheHeader(t *testing.T) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	nodes := writeNodeModelNodes(t, rig)
	want := map[string]string{
		nodes.comment.ID: graphstore.KindComment, nodes.lens.ID: graphstore.KindLens, nodes.premortem.ID: graphstore.KindLens,
		nodes.finding.ID: graphstore.KindLensBlock, nodes.risk.ID: graphstore.KindRisk,
		nodes.constraint.ID: graphstore.KindConstraint, nodes.run.ID: graphstore.KindInteraction,
	}
	for _, target := range []string{"/api/v1/people/alice/nodes", "/api/v2/nodes?person=alice"} {
		var page struct {
			Rows  []core.PersonNodeForTest `json:"rows"`
			Items []core.PersonNodeForTest `json:"items"`
		}
		if err := json.Unmarshal(apitest.TreesRequest(t, rig.Handler, target, true).Body.Bytes(), &page); err != nil {
			t.Fatalf("decode GET %s: %v", target, err)
		}
		listed := map[string]bool{}
		for _, row := range slices.Concat(page.Rows, page.Items) {
			kind, written := want[row.ID]
			if !written {
				continue
			}
			listed[row.ID] = true
			if row.Kind != kind {
				t.Errorf("GET %s lists %s as a %s, want a %s", target, row.ID, row.Kind, kind)
			}
			apitest.RequireTreeOf(t, "GET "+target+": the title of "+row.ID, json.RawMessage(row.TitleTree), row.Title, texttrees.ModeOfKind(row.Kind))
		}
		for id, kind := range want {
			if !listed[id] {
				t.Errorf("GET %s lists no row of the %s %s", target, kind, id)
			}
		}
		apitest.RequireNoTrees(t, "GET "+target, apitest.TreesRequest(t, rig.Handler, target, false))
	}

	node, _ := testserver.ReadOpenAPITree(t)
	document, _ := node.(map[string]any)
	apitest.RequireTreeInAnswerSchema(t, document, "/api/v1/people/{login}/nodes", "rows.0.title_tree")
}

// If this test fails because it is brittle, delete it.
func TestANodeModelReferenceTargetCarriesItsNameTreeOnlyUnderTheHeader(t *testing.T) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	nodes := writeNodeModelNodes(t, rig)
	named := []string{
		nodes.lens.Address, nodes.risk.Address, nodes.constraint.Address,
		"dispatch://" + graphstore.KindInteraction + "/" + nodes.run.ID, "dispatch://" + graphstore.KindLensKind + "/trade-off",
	}
	references := append(slices.Clone(named), nodes.finding.Address)
	for _, route := range testserver.ReferenceTargetsRoutes {
		target := route.Target(references...)
		carrying, members, _ := route.Read(t, rig.Handler, references, apitest.ListReadOptions{Trees: true})
		if carrying.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", target, carrying.Code, carrying.Body.String())
		}
		for index, member := range members[:len(named)] {
			if member.Gone {
				t.Fatalf("GET %s answers %s gone: %+v", target, named[index], member)
			}
			apitest.RequireTreeOf(t, "GET "+target+": the name of "+named[index], json.RawMessage(member.NameTree), member.Name,
				texttrees.ModeOfKind(member.Kind))
		}
		if finding := members[len(named)]; finding.Gone || len(finding.TextTree) == 0 || len(finding.NameTree) != 0 {
			t.Errorf("GET %s answers the finding %s as %+v, want its text_tree and no name_tree", target, nodes.finding.Address, finding)
		}
		apitest.RequireNoTrees(t, "GET "+target, apitest.TreesRequest(t, rig.Handler, target, false))
		alone := route.Target(named...)
		withTrees := apitest.TreesRequest(t, rig.Handler, alone, true).Header().Get("ETag")
		withoutTrees := apitest.TreesRequest(t, rig.Handler, alone, false).Header().Get("ETag")
		if withTrees == "" || withoutTrees == "" || withTrees == withoutTrees {
			t.Errorf("GET %s answers the ETag %q with the trees and %q without them, want two tags", alone, withTrees, withoutTrees)
		}
	}

	node, _ := testserver.ReadOpenAPITree(t)
	document, _ := node.(map[string]any)
	apitest.RequireTreeInAnswerSchema(t, document, "/api/v1/reference-targets", "targets.0.name_tree")
}

// If this test fails because it is brittle, delete it.
func TestAProposedNodesExcerptCarriesItsTreeOnlyUnderTheHeader(t *testing.T) {
	t.Parallel()
	apitest.OnEachNodeRoutes(t, aProposedNodesExcerptCarriesItsTreeOnlyUnderTheHeaderOn)
}

func aProposedNodesExcerptCarriesItsTreeOnlyUnderTheHeaderOn(t *testing.T, routes apitest.NodeRoutes) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	rig.Routes = routes
	nodes := writeNodeModelNodes(t, rig)
	rig.WriteState(graphstore.KindLens+"/"+nodes.lens.ID, graphstore.StateProposed)
	rig.WriteState(graphstore.KindRisk+"/"+nodes.risk.ID, graphstore.StateProposed)
	const footnoted = "A proposed paragraph reads the note[^k1] too."
	notes := testserver.UploadIssueDocument(t, rig.Handler, rig.Issue, "notes.md", "Intro paragraph.\n\n"+footnoted+"\n\n"+apitest.FootnoteDefinedOutside)
	footnotedID := testserver.BlockIDsByText(t, rig.Handler, notes.ID)[footnoted]
	if footnotedID == "" {
		t.Fatalf("the notes list no block of the paragraph %q", footnoted)
	}
	if stored := apitest.StoredBlockText(t, rig.Database, notes.ID, footnotedID); strings.Contains(stored, "]:") {
		t.Fatalf("the paragraph's stored text %q holds a footnote definition, want the call alone", stored)
	}
	paragraph := refs.BlockRef("dispatch://"+rig.Issue+"/artifact/"+notes.Slug, footnotedID)
	rig.WriteState(paragraph, graphstore.StateProposed)
	proposed := []string{nodes.lens.Address, nodes.risk.Address, paragraph}

	target := routes.Proposed(rig.Issue)
	read := testserver.ProposedOf(t, routes, rig.Issue, apitest.TreesRequest(t, rig.Handler, target, true))
	var answered []string
	for _, held := range read {
		if !slices.Contains(proposed, held.Node.Ref) {
			continue
		}
		answered = append(answered, held.Node.Ref)
		if held.Excerpt == nil {
			t.Fatalf("GET %s answers %s with no excerpt", target, held.Node.Ref)
		}
		what := "GET " + target + ": the excerpt of " + held.Node.Ref
		if held.Node.Ref == paragraph {
			apitest.RequireFootnotedTree(t, what, json.RawMessage(held.Excerpt.TextTree),
				&apitest.FootnotedReference{Label: "k1", Follows: "A proposed paragraph reads the note"}, "A proposed paragraph reads the note", " too.")
			continue
		}
		apitest.RequireTreeOf(t, what, json.RawMessage(held.Excerpt.TextTree), held.Excerpt.Text, core.GraphTextModeForTest(held.Node))
	}
	if slices.Sort(answered); !slices.Equal(answered, slices.Sorted(slices.Values(proposed))) {
		t.Errorf("GET %s answers the proposed nodes %v, want %v", target, answered, proposed)
	}
	apitest.RequireNoTrees(t, "GET "+target, apitest.TreesRequest(t, rig.Handler, target, false))

	version, pattern, items := core.ApiV1ForTest, "/api/v1/issues/{key}/proposed", "nodes."
	if routes.Version == "v2" {
		version, pattern, items = core.ApiV2ForTest, "/api/v2/issues/{key}/nodes", "items."
	}
	node, _ := testserver.ReadOpenAPITreeOf(t, version)
	document, _ := node.(map[string]any)
	apitest.RequireTreeInAnswerSchema(t, document, pattern, items+"0.excerpt.text_tree")
}

// If this test fails because it is brittle, delete it.
func TestTheLensCataloguesTextsCarryTheirTreesOnlyUnderTheHeader(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	const target = "/api/v1/schema/blocks"
	read := apitest.DecodeBody[documents.BlockSchemaReadForTest](t, apitest.TreesRequest(t, handler, target, true))
	if len(read.LensKinds) == 0 {
		t.Fatalf("GET %s answers no lens kind, so the read proves nothing", target)
	}
	for _, kind := range read.LensKinds {
		apitest.RequireTreeOf(t, "the words of the lens kind "+kind.ID, json.RawMessage(kind.WordsTree), kind.Words, pmdoc.DisplayLatest)
		for _, source := range kind.Sources {
			apitest.RequireTreeOf(t, "the standard of "+source.Ref, json.RawMessage(source.StandardTree), source.Standard, pmdoc.DisplayLatest)
			apitest.RequireTreeOf(t, "the reference of "+source.Ref, json.RawMessage(source.ReferenceTree), source.Reference, pmdoc.DisplayLatest)
		}
	}
	apitest.RequireNoTrees(t, "GET "+target, apitest.TreesRequest(t, handler, target, false))

	node, _ := testserver.ReadOpenAPITree(t)
	document, _ := node.(map[string]any)
	for _, path := range []string{"lens_kinds.0.words_tree", "lens_kinds.0.sources.0.standard_tree", "lens_kinds.0.sources.0.reference_tree"} {
		apitest.RequireTreeInAnswerSchema(t, document, target, path)
	}
}

// If this test fails because it is brittle, delete it.
func TestAGoingQuestionsWordsCarryTheirTreeOnlyUnderTheHeader(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	const route = "/api/v2/going-requests"
	asked := "Which **risk** comes first?"
	answer := apitest.PostTrees(t, handler, route, map[string]any{"words": asked}, true, http.StatusCreated)
	apitest.RequireTextTrees(t, "POST "+route, answer, "", []apitest.WrittenText{{Field: "words", Markdown: asked}}, nil)
	unasked := "And *which* comes next?"
	apitest.RequireNoTrees(t, "POST "+route, apitest.PostTrees(t, handler, route, map[string]any{"words": unasked}, false, http.StatusCreated))
	for _, words := range []string{asked, unasked} {
		testserver.RequireStoredTree(t, database, "the words of a question asked at "+route, words)
	}
}
