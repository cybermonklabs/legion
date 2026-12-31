//go:build testhooks

package graph_test

import (
	"context"
	"net/http"
	"reflect"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestALaterVersionMovesNoUnanchoredItemsVersion(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	ctx := context.Background()
	apitest.CreateReferenceAPIProject(t, handler, "CORE")

	issue := apitest.CreateSpecIssue(t, handler, "CORE", "Context paragraph.\n")
	specRef := "dispatch://" + issue.Key + "/spec"
	approval := apitest.DecodeBody[struct {
		Ask model.Ask `json:"ask"`
	}](t, apitest.Created(t, "request approval of the spec at version 1", apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/approval-requests", map[string]any{
		"actor": apitest.SessionActor(),
	}))).Ask

	design := testserver.CreateProjectDocument(t, handler, "CORE", "Design notes", "# Design\n")
	designRef := "dispatch://CORE/artifact/" + design.Slug
	comment := apitest.DecodeBody[model.Comment](t, apitest.Created(t, "comment on version 1 of the project document", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+design.ID+"/comments", map[string]any{
		"body": "Looks right.",
	}, "alice")))
	ask := apitest.DecodeBody[model.Ask](t, apitest.Created(t, "ask on version 1 of the project document", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+design.ID+"/asks", map[string]any{
		"question": "Ship the design?",
	}, "alice")))

	later := testserver.EditSpec(t, handler, issue.Key, []map[string]any{{"op": "insert", "after": "end", "markdown": "Later paragraph."}})
	apitest.Created(t, "write version 2 of the project document", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects/CORE/artifacts", map[string]any{
		"name": "Design notes", "content": "# Design\n\nRevised.\n",
		"precondition": apitest.UploadBase(t, handler, design.ID),
	}, "alice"))
	var followed int
	if err := database.Pool.QueryRow(ctx, `select (approval->>'version')::int from asks where id = $1`, approval.ID).Scan(&followed); err != nil {
		t.Fatalf("read the approval request's version: %v", err)
	}
	if followed != later.Number || later.Number != 2 {
		t.Fatalf("the approval request names version %d after the spec's version %d, want both 2", followed, later.Number)
	}

	ofSpec := &model.NodeParent{Kind: "artifact", ID: issue.PrimaryArtifactID, Ref: specRef,
		NamedDocument: model.NamedDocumentOf(model.TextScope{Named: true, Document: issue.PrimaryArtifactID})}
	ofDesign := &model.NodeParent{Kind: "artifact", ID: design.ID, Ref: designRef,
		NamedDocument: model.NamedDocumentOf(model.TextScope{Named: true, Document: design.ID})}
	for _, test := range []struct {
		what, ref string
		parent    *model.NodeParent
	}{
		{"the approval request", "dispatch://" + issue.Key + "/ask/" + approval.ID, ofSpec},
		{"the project document's comment", designRef + "/comment/" + comment.ID, ofDesign},
		{"the project document's ask", designRef + "/ask/" + ask.ID, ofDesign},
	} {
		node := apitest.ReadNode(t, handler, test.ref)
		if !reflect.DeepEqual(node.Parent, test.parent) || node.ParentVersion == nil || *node.ParentVersion != 1 {
			t.Fatalf("%s after the document's version 2: %s, want part of %+v at version 1", test.what, apitest.FactsOf(node), *test.parent)
		}
	}
}
