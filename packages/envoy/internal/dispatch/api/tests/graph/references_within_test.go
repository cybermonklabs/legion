//go:build testhooks

package graph_test

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestTheReferencesReadNamesWhereInTheIssueEachLinkEnds(t *testing.T) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	commented := rig.Post("/comments", map[string]any{"body": "The second region costs twice as much."}, "alice")
	if commented.Code != http.StatusCreated {
		t.Fatalf("comment: status=%d body=%s", commented.Code, commented.Body.String())
	}
	comment := "dispatch://" + rig.Issue + "/comment/" + apitest.DecodeBody[model.Comment](t, commented).ID
	issue := "dispatch://" + rig.Issue
	var want []string
	for _, on := range []string{issue, rig.Spec, rig.Requirement, comment} {
		want = append(want, "part_of "+rig.Invoke(on, "trade-off", "alice", nil).Address+" at "+on)
	}
	rig.Invoke(rig.Spec, "trade-off", "alice", map[string]any{"visibility": graphstore.VisibilityAuthor})
	premortem := rig.Invoke(rig.Spec, graphstore.LensKindPreMortem, "alice", nil)
	want = append(want, "part_of "+premortem.Address+" at "+rig.Spec)
	written := rig.Post("/risks", map[string]any{
		"lens": premortem.Address, "heading": "The migration locks the table.", "early_warning": "Writes queue.",
		"prevention": "Build the index concurrently.", "prevented_by": rig.Check,
	}, "alice")
	if written.Code != http.StatusCreated {
		t.Fatalf("write the risk: status=%d body=%s", written.Code, written.Body.String())
	}
	want = append(want, "prevented_by "+apitest.DecodeBody[issues.RiskWrittenForTest](t, written).Address+" at "+rig.Check)
	slices.Sort(want)

	got := linksWithin(t, rig.Handler, issue)
	if !slices.Equal(got, want) {
		t.Errorf("bob reads %d links:\n%s\nwant %d:\n%s", len(got), strings.Join(got, "\n"), len(want), strings.Join(want, "\n"))
	}

	for _, wrong := range []struct {
		query     url.Values
		key, code string
	}{
		{url.Values{"to": {issue}}, "kind", "INVALID_INPUT"},
		{url.Values{"to": {issue}, "kind": {"prevented_by,mentions"}}, "kind", "INVALID_INPUT"},
		{url.Values{"to": {issue}, "kind": {"part_of"}, "dependency_kind": {"build"}}, "dependency_kind", "INVALID_INPUT"},
		{url.Values{"to": {rig.Spec}, "kind": {"part_of"}}, "within", "INVALID_QUERY"},
		{url.Values{"from": {issue}, "kind": {"part_of"}}, "within", "INVALID_QUERY"},
	} {
		wrong.query.Set("within", "true")
		refused := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/references?"+wrong.query.Encode(), nil, "bob")
		apitest.RequireRefused(t, refused, http.StatusBadRequest, wrong.code)
		if !strings.Contains(refused.Body.String(), wrong.key) {
			t.Errorf("%v is refused with %s, want words on %s", wrong.query, refused.Body.String(), wrong.key)
		}
	}
}

// TestALinkToADocumentThatBecameALensIsAtTheIssueItself: a document that was converted into a lens
// is answered as its issue, so what is linked to it is linked to the issue, and at is left out.
func TestALinkToADocumentThatBecameALensIsAtTheIssueItself(t *testing.T) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	issue := "dispatch://" + rig.Issue
	document := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+rig.Issue, "pre-mortem.md",
		"# Pre-mortem\n\n## Verdict (confidence: high)\n\nShip the first slice.\n\n"+
			"## Risk 0, nobody reads it\n\n- **Early warning:** no reader opens it.\n- **Prevention:** link it from the issue.\n\n"+
			"## What a world-class implementation looks like\n\nOne page.\n\n"+
			"## The smallest first slice that proves the model\n\nOne read.\n")
	address := issue + "/artifact/" + document.Artifact.Slug
	lens := "part_of " + rig.Invoke(address, "trade-off", "alice", nil).Address + " at "
	if got := linksWithin(t, rig.Handler, issue); !slices.Contains(got, lens+address) {
		t.Fatalf("before the conversion bob reads %v, want %q", got, lens+address)
	}
	converted := rig.Post("/artifacts/"+document.Artifact.Slug+"/premortem-convert",
		map[string]any{"prevented_by": []map[string]any{{"risk": 0, "checks": []string{}, "reason": "No check covers it."}}}, "alice")
	apitest.WantStatus(t, "convert the document into a lens", converted, http.StatusOK)
	if got := linksWithin(t, rig.Handler, issue); !slices.Contains(got, lens+issue) {
		t.Errorf("after the conversion bob reads %v, want %q", got, lens+issue)
	}
}

func linksWithin(t *testing.T, handler http.Handler, issue string) []string {
	t.Helper()
	read := apitest.DispatchRequest(t, handler, http.MethodGet,
		"/api/v2/references?"+url.Values{"to": {issue}, "within": {"true"}, "kind": {"prevented_by,part_of"}}.Encode(), nil, "bob")
	page := apitest.DecodeBody[struct {
		Items []struct {
			Node  model.GraphNode `json:"node"`
			Links []struct {
				model.GraphEdge
				At *model.GraphNode `json:"at"`
			} `json:"links"`
		} `json:"items"`
	}](t, apitest.WantStatus(t, "read what is linked within "+issue, read, http.StatusOK))
	var got []string
	for _, item := range page.Items {
		for _, link := range item.Links {
			at := issue
			if link.At != nil {
				if at = link.At.Ref; at == issue {
					t.Errorf("the link of %s names the issue asked about as at", link.Node.Ref)
				}
			}
			if link.Node.Ref != item.Node.Ref {
				t.Errorf("the item %s holds a link of %s", item.Node.Ref, link.Node.Ref)
			}
			got = append(got, link.Kind+" "+link.Node.Ref+" at "+at)
		}
	}
	slices.Sort(got)
	return got
}
