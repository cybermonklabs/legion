//go:build testhooks

package graph_test

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// If this test fails because it is brittle, delete it.
func TestFindNodeUnderIssueDecodesTheStoreAddress(t *testing.T) {
	t.Parallel()
	fixture := testserver.SeedPrivateNode(t, true)
	ctx := context.Background()
	pool := fixture.Database.Pool
	reader, author := apitest.RecordedReader(t, pool, apitest.PrivateNodeReader()), apitest.RecordedReader(t, pool, apitest.PrivateNodeAuthor())
	other := apitest.CreateInteractionIssue(t, fixture.Handler, "OTHR", "Another issue", "# Spec\n\nElsewhere.\n")
	var otherSpec string
	if err := pool.QueryRow(ctx, `select ref_key from artifacts where id = $1::uuid`, other.PrimaryArtifactID).Scan(&otherSpec); err != nil {
		t.Fatalf("read the other issue's spec address: %v", err)
	}
	otherComment := apitest.CreateThreadComment(t, fixture.Handler, other.Key, map[string]any{"body": "A remark elsewhere."}, "alice").ID
	document := "dispatch://" + fixture.RefKey

	lens, risk, privateRisk, otherLens := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	finding := graphstore.KindLens + "/" + lens + "#finding"
	writeReasoning := func(issue string, nodes ...core.ReasoningNodeForTest) {
		t.Helper()
		testserver.WriteReasoningAs(t, fixture.Database, issue, author, nodes...)
	}
	writeReasoning(fixture.Issue,
		*core.NewReasoningNodeForTest(core.ReasoningNodeFieldsForTest{Kind: graphstore.KindLens, Id: lens, ParentKind: refs.BlockNodeKind, ParentID: fixture.First,
			Tuples: []graphstore.Tuple{{FromKind: graphstore.KindLens, FromID: lens, Kind: graphstore.TupleHasKind,
				ToKind: graphstore.KindLensKind, ToID: graphstore.LensKindPreMortem}}}),
		*core.NewReasoningNodeForTest(core.ReasoningNodeFieldsForTest{Kind: refs.BlockNodeKind, Id: finding, ParentKind: graphstore.KindLens, ParentID: lens,
			Tuples: []graphstore.Tuple{{FromKind: refs.BlockNodeKind, FromID: finding, Kind: graphstore.AttributeText,
				ToKind: graphstore.KindValue, ToID: "A finding of the pre-mortem."}}}),
		*core.NewReasoningNodeForTest(core.ReasoningNodeFieldsForTest{Kind: graphstore.KindRisk, Id: risk, ParentKind: graphstore.KindLens, ParentID: lens,
			Attributes: graphstore.RiskAttributes{Heading: "A risk everyone reads."}}),
		*core.NewReasoningNodeForTest(core.ReasoningNodeFieldsForTest{Kind: graphstore.KindRisk, Id: privateRisk, Visibility: graphstore.VisibilityAuthor,
			ParentKind: graphstore.KindLens, ParentID: lens, Attributes: graphstore.RiskAttributes{Heading: "A risk she keeps."}}),
	)
	writeReasoning(other.Key, *core.NewReasoningNodeForTest(core.ReasoningNodeFieldsForTest{Kind: graphstore.KindLens, Id: otherLens, ParentKind: graphstore.KindIssue, ParentID: other.Key}))
	run, err := api.ServerRecordGoingRequestForTest(testserver.DirectServer(core.Deps{Store: fixture.Database}), ctx, reader, "PRIV", "What stands under this issue?")
	if err != nil {
		t.Fatalf("record the reader's run: %v", err)
	}
	if node, found, err := refs.Node(ctx, pool, reader, graphstore.KindInteraction, run.ID, true); err != nil || !found || node.IssueKey != nil {
		t.Fatalf("the reader reads its run as %+v (found %t, %v), want it, under no issue", node, found, err)
	}
	if node, found, err := core.NodeOf(ctx, pool, reader, "", graphstore.KindInteraction, run.ID); err != nil || !found ||
		node.Kind != graphstore.KindInteraction || node.ID != run.ID || node.IssueKey != nil || node.State != graphstore.StateLive {
		t.Errorf("NodeOf(the reader's run) as its reader = %+v (found %t, %v), want the live run, under no issue", node, found, err)
	}
	if node, found, err := core.NodeOf(ctx, pool, author, "", graphstore.KindInteraction, run.ID); err != nil || found {
		t.Errorf("NodeOf(the reader's run) as another person = %+v (found %t, %v), want nothing", node, found, err)
	}

	for _, test := range []struct {
		name, id   string
		who        model.Actor
		kind, node string
		visibility string
	}{
		{"the issue by its store address", "issue/" + fixture.Issue, reader, "issue", fixture.Issue, graphstore.VisibilityProject},
		{"the issue by its dispatch address", "dispatch://" + fixture.Issue, reader, "issue", fixture.Issue, graphstore.VisibilityProject},
		{"the spec by its ref_key", "artifact/" + fixture.RefKey, reader, "artifact", fixture.SpecID, graphstore.VisibilityProject},
		{"a block of the spec by its node id", fixture.First, reader, refs.BlockNodeKind, fixture.First, graphstore.VisibilityProject},
		{"a block of the spec by its dispatch address", refs.BlockRef(document, "first"), reader, refs.BlockNodeKind, fixture.First, graphstore.VisibilityProject},
		{"a comment by its store address", "comment/" + fixture.PublicComment, reader, graphstore.KindComment, fixture.PublicComment, graphstore.VisibilityProject},
		{"a comment by its dispatch address", "dispatch://" + fixture.Issue + "/comment/" + fixture.PublicComment, reader, graphstore.KindComment, fixture.PublicComment, graphstore.VisibilityProject},
		{"the private block to its author", fixture.Private, author, refs.BlockNodeKind, fixture.Private, graphstore.VisibilityAuthor},
		{"the private comment to its author", "comment/" + fixture.PrivateComment, author, graphstore.KindComment, fixture.PrivateComment, graphstore.VisibilityAuthor},
		{"a lens on a block by its store address", "lens/" + lens, reader, graphstore.KindLens, lens, graphstore.VisibilityProject},
		{"a lens on a block by its dispatch address", "dispatch://lens/" + lens, reader, graphstore.KindLens, lens, graphstore.VisibilityProject},
		{"a finding by its node id", finding, reader, graphstore.KindLensBlock, finding, graphstore.VisibilityProject},
		{"a finding by its dispatch address", "dispatch://lens/" + lens + "#b-finding", reader, graphstore.KindLensBlock, finding, graphstore.VisibilityProject},
		{"a risk by its store address", "risk/" + risk, reader, graphstore.KindRisk, risk, graphstore.VisibilityProject},
		{"a risk by its dispatch address", "dispatch://risk/" + risk, reader, graphstore.KindRisk, risk, graphstore.VisibilityProject},
		{"the private risk to its author", "risk/" + privateRisk, author, graphstore.KindRisk, privateRisk, graphstore.VisibilityAuthor},
	} {
		t.Run(test.name, func(t *testing.T) {
			node, err := api.FindNodeUnderIssue(ctx, pool, test.who, fixture.Issue, test.id)
			if err != nil {
				t.Fatalf("FindNodeUnderIssue(%q, %q) as %s: %v", fixture.Issue, test.id, test.who.ID, err)
			}
			if node.Kind != test.kind || node.ID != test.node {
				t.Fatalf("FindNodeUnderIssue(%q, %q) = %s %s, want %s %s", fixture.Issue, test.id, node.Kind, node.ID, test.kind, test.node)
			}
			if node.IssueKey == nil || *node.IssueKey != fixture.Issue {
				t.Fatalf("FindNodeUnderIssue(%q, %q) answers a node of issue %v", fixture.Issue, test.id, node.IssueKey)
			}
			if node.State != graphstore.StateLive || node.Visibility != test.visibility {
				t.Fatalf("FindNodeUnderIssue(%q, %q) answers state %q and visibility %q, want %q and %q",
					fixture.Issue, test.id, node.State, node.Visibility, graphstore.StateLive, test.visibility)
			}
		})
	}

	for _, test := range []struct {
		name, key, id string
		who           model.Actor
	}{
		{"another issue under this one", fixture.Issue, "issue/" + other.Key, reader},
		{"this issue under another", other.Key, "issue/" + fixture.Issue, reader},
		{"another issue's spec", fixture.Issue, "artifact/" + otherSpec, reader},
		{"another issue's comment", fixture.Issue, "comment/" + otherComment, reader},
		{"this issue's block under another", other.Key, fixture.First, reader},
		{"a comment nobody wrote", fixture.Issue, "comment/00000000-0000-4000-8000-000000000000", reader},
		{"a block no version holds", fixture.Issue, fixture.RefKey + "#nosuchblock", reader},
		{"a run of the command bar, which stands under no issue", fixture.Issue, "interaction/" + run.ID, reader},
		{"a run's dispatch address", fixture.Issue, "dispatch://interaction/" + run.ID, reader},
		{"a lens nobody invoked", fixture.Issue, "lens/00000000-0000-4000-8000-000000000000", reader},
		{"another issue's lens", fixture.Issue, "lens/" + otherLens, reader},
		{"this issue's lens under another", other.Key, "lens/" + lens, reader},
		{"this issue's finding under another", other.Key, finding, reader},
		{"this issue's risk under another", other.Key, "risk/" + risk, reader},
		{"the private risk to another reader", fixture.Issue, "risk/" + privateRisk, reader},
		{"a kind with no loader", fixture.Issue, "supertag/requirement", reader},
		{"a kind that names nothing", fixture.Issue, "widget/" + fixture.Issue, reader},
		{"no kind", fixture.Issue, fixture.Issue, reader},
		{"no id", fixture.Issue, "issue/", reader},
		{"nothing", fixture.Issue, "", reader},
		{"a dispatch address that names nothing", fixture.Issue, "dispatch://" + fixture.Issue + "/nothing", reader},
		{"the private block to another reader", fixture.Issue, fixture.Private, reader},
		{"the private block's dispatch address to another reader", fixture.Issue, refs.BlockRef(document, apitest.PrivateBlockID), reader},
		{"the private comment to another reader", fixture.Issue, "comment/" + fixture.PrivateComment, reader},
	} {
		t.Run(test.name, func(t *testing.T) {
			node, err := api.FindNodeUnderIssue(ctx, pool, test.who, test.key, test.id)
			var refused *apicode.Refused
			if !errors.As(err, &refused) {
				t.Fatalf("FindNodeUnderIssue(%q, %q) = %s %s, %v; want a 404", test.key, test.id, node.Kind, node.ID, err)
			}
			var want *apicode.Refused
			if !errors.As(core.NodeNotFoundForTest(test.key, test.id), &want) {
				t.Fatalf("nodeNotFound(%q, %q) is no apicode.Refused", test.key, test.id)
			}
			if refused.Code.V1Status() != http.StatusNotFound || refused.Code.V1Name() != "NOT_FOUND" || refused.Message != want.Message {
				t.Fatalf("FindNodeUnderIssue(%q, %q) refused %d %s %q, want nodeNotFound's 404 NOT_FOUND %q",
					test.key, test.id, refused.Code.V1Status(), refused.Code.V1Name(), refused.Message, want.Message)
			}
		})
	}

	if node, err := api.FindNodeUnderIssue(ctx, pool, reader, other.Key, "lens/"+otherLens); err != nil || node.ID != otherLens {
		t.Errorf("FindNodeUnderIssue(%q, the lens on it) = %s %s, %v; want that lens", other.Key, node.Kind, node.ID, err)
	}
	for _, test := range []struct{ id, text, parentKind, parentID string }{
		{"lens/" + lens, "", refs.BlockNodeKind, fixture.First},
		{finding, "A finding of the pre-mortem.", graphstore.KindLens, lens},
		{"risk/" + risk, "A risk everyone reads.", graphstore.KindLens, lens},
	} {
		node, err := api.FindNodeUnderIssue(ctx, pool, reader, fixture.Issue, test.id)
		if err != nil {
			t.Fatalf("FindNodeUnderIssue(%q, %q): %v", fixture.Issue, test.id, err)
		}
		if node.Parent == nil || node.Parent.Kind != test.parentKind || node.Parent.ID != test.parentID {
			t.Errorf("%s stands under %+v, want %s %s", test.id, node.Parent, test.parentKind, test.parentID)
		}
		if test.text == "" {
			continue
		}
		edges, err := refs.Edges(ctx, pool, reader, refs.Query{Direction: "in", Kind: graphstore.KindLens, ID: lens})
		if err != nil {
			t.Fatalf("read the edges into the lens: %v", err)
		}
		var excerpt string
		for _, edge := range edges {
			if edge.Node.ID == node.ID && edge.Excerpt != nil {
				excerpt = edge.Excerpt.Text
			}
		}
		if excerpt != test.text {
			t.Errorf("the edge from %s into its lens shows %q, want %q", test.id, excerpt, test.text)
		}
	}
}
