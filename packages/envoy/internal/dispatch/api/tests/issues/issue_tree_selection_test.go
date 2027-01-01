//go:build testhooks

package issues_test

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestIssueTreePlacesAnOrdinaryDocumentsCheckUnderOneRequirement(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateTestProject(t, handler, "TRCK")
	issue := apitest.CreateAtCutIssue(t, handler, "TRCK", "One check parent", map[string]any{
		"spec": ":::requirement{#need}\nKeep the check once.\n:::\n",
	})
	var body strings.Builder
	var checks []string
	for n := range 51 {
		block := fmt.Sprintf("proof-%02d", n)
		body.WriteString(apitest.CheckServing(block, "dispatch://"+issue+"/spec#b-need"))
		checks = append(checks, block)
	}
	document := testserver.CreateIssueDocument(t, handler, issue, "notes.md", body.String())
	documentRef := apitest.QmArtifactRefKey(t, database, document.ID)
	for n := range checks {
		checks[n] = documentRef + "#" + checks[n]
	}
	for _, trees := range []bool{false, true} {
		t.Run(fmt.Sprintf("trees=%t", trees), func(t *testing.T) {
			root := "/api/v2/issues/" + issue + "/tree"
			answer := apitest.DecodeBody[displaymodel.IssueTreeRead](t, apitest.TreesRequest(t, handler, root, trees))
			seen := make(map[string]bool)
			var continuation *string
			inspect := func(node displaymodel.IssueTreeNode) {
				if node.Kind != "block" || !strings.HasPrefix(node.ID, documentRef+"#proof-") {
					return
				}
				if seen[node.ID] {
					t.Errorf("tree repeats check %s", node.ID)
				}
				seen[node.ID] = true
				if node.Parent == nil || node.Parent.Kind != "block" || node.Parent.ID != issue+"/spec#need" {
					t.Errorf("check parent = %+v, want the served requirement", node.Parent)
				}
				if trees != (len(node.TextTree) > 0) {
					t.Errorf("trees=%t: check tree = %s", trees, node.TextTree)
				}
			}
			for _, node := range answer.Nodes {
				inspect(node)
				switch node.ID {
				case issue:
					if node.ChildCount != 2 {
						t.Errorf("root has %d children, want its requirement and ordinary document", node.ChildCount)
					}
				case documentRef:
					if node.ChildCount != 0 || node.ChildrenCursor != nil {
						t.Errorf("document counts checks owned by the requirement: %+v", node)
					}
				case issue + "/spec#need":
					if node.ChildCount != len(checks) || node.ChildrenCursor == nil {
						t.Fatalf("requirement child count=%d cursor=%v, want %d checks and continuation",
							node.ChildCount, node.ChildrenCursor, len(checks))
					}
					continuation = node.ChildrenCursor
				}
			}
			if len(seen) != 50 || continuation == nil {
				t.Fatalf("first page placed %d checks with cursor=%v, want 50 and continuation", len(seen), continuation)
			}
			params := url.Values{"branch": {issue + "/spec#need"}, "cursor": {*continuation}}
			last := apitest.DecodeBody[displaymodel.IssueTreeRead](t, apitest.TreesRequest(t, handler, root+"?"+params.Encode(), trees))
			if len(last.Nodes) != 1 || last.Cursor != nil || last.Remaining != nil {
				t.Fatalf("check continuation returns %+v, want one final check", last)
			}
			inspect(last.Nodes[0])
			for _, check := range checks {
				if !seen[check] {
					t.Errorf("tree omits check %s", check)
				}
			}
		})
	}
}

func TestIssueTreeKeepsChecksWhoseRequirementIsUnreachable(t *testing.T) {
	t.Parallel()
	for _, fixture := range []struct {
		name, spec string
		reachable  bool
	}{
		{name: "quote", spec: "> :::requirement{#need}\n> Keep the check.\n> :::\n"},
		{name: "list", spec: "- An item.\n\n  :::requirement{#need}\n  Keep the check.\n  :::\n"},
		{name: "typed-under-quote", spec: "> ::::callout{#outer kind=\"note\" title=\"\"}\n> :::requirement{#need}\n> Keep the check.\n> :::\n> ::::\n"},
		{name: "typed", spec: "::::callout{#outer kind=\"note\" title=\"\"}\n:::requirement{#need}\nKeep the check.\n:::\n::::\n", reachable: true},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			handler, database := testserver.NewTestHandlerWithStore(t)
			apitest.CreateTestProject(t, handler, "TRUR")
			issue := apitest.CreateAtCutIssue(t, handler, "TRUR", "Reachable check parent", map[string]any{"spec": fixture.spec})
			document := testserver.CreateIssueDocument(t, handler, issue, "notes.md", apitest.CheckServing("proof", "dispatch://"+issue+"/spec#b-need"))
			documentRef := apitest.QmArtifactRefKey(t, database, document.ID)
			check := documentRef + "#proof"
			for _, trees := range []bool{false, true} {
				t.Run(fmt.Sprintf("trees=%t", trees), func(t *testing.T) {
					root := "/api/v2/issues/" + issue + "/tree"
					answer := apitest.DecodeBody[displaymodel.IssueTreeRead](t, apitest.TreesRequest(t, handler, root, trees))
					parentKind, parentID, documentChildren := "artifact", documentRef, 1
					if fixture.reachable {
						parentKind, parentID, documentChildren = "block", issue+"/spec#need", 0
					}
					checks, documents := 0, 0
					for _, node := range answer.Nodes {
						switch node.ID {
						case check:
							checks++
							if node.Parent == nil || node.Parent.Kind != parentKind || node.Parent.ID != parentID {
								t.Errorf("check parent = %+v, want %s %s", node.Parent, parentKind, parentID)
							}
							if trees != (len(node.TextTree) > 0) {
								t.Errorf("trees=%t: check tree = %s", trees, node.TextTree)
							}
						case documentRef:
							documents++
							if node.ChildCount != documentChildren || node.ChildrenCursor != nil {
								t.Errorf("document children = %d cursor=%v, want %d without continuation", node.ChildCount, node.ChildrenCursor, documentChildren)
							}
						}
					}
					if checks != 1 || documents != 1 || answer.Cursor != nil || answer.Remaining != nil {
						t.Fatalf("tree places check %d times and document %d times with cursor=%v remaining=%v",
							checks, documents, answer.Cursor, answer.Remaining)
					}
					branch := root + "?" + url.Values{"branch": {parentID}}.Encode()
					page := apitest.DecodeBody[displaymodel.IssueTreeRead](t, apitest.TreesRequest(t, handler, branch, trees))
					if len(page.Nodes) != 1 || page.Nodes[0].ID != check || page.Cursor != nil || page.Remaining != nil {
						t.Fatalf("selected parent branch = %+v, want the check once without continuation", page)
					}
				})
			}
		})
	}
}

func TestIssueTreeKeepsLongDocumentsWithoutRetryingUnprojectableBlocks(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateTestProject(t, handler, "TRLG")
	issue := apitest.CreateAtCutIssue(t, handler, "TRLG", "Long document source", nil)
	name := strings.Repeat("d", 2600-len(issue+"/-md")) + ".md"
	apitest.StoreDocumentPastTheGraphsBound(t, database, issue, name)
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts",
		map[string]any{"name": name, "content": apitest.BoundCallout("x")}, "alice")
	apitest.RequireTaken(t, "create the supported long document", created, http.StatusCreated)
	document := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, created).Artifact
	if len(document.RefKey) != 2600 {
		t.Fatalf("document reference has %d bytes, want 2600", len(document.RefKey))
	}
	root := "/api/v2/issues/" + issue + "/tree"
	for _, trees := range []bool{false, true} {
		t.Run(fmt.Sprintf("trees=%t", trees), func(t *testing.T) {
			response := apitest.TreesRequest(t, handler, root, trees)
			answer := apitest.DecodeBody[displaymodel.IssueTreeRead](t, response)
			found := false
			for _, node := range answer.Nodes {
				if node.Kind == "block" && strings.HasPrefix(node.ID, document.RefKey+"#") {
					t.Errorf("tree places an unprojectable block %q", node.ID)
				}
				if node.Kind == "artifact" && node.ID == document.RefKey {
					found = true
					if node.ChildCount != 0 || node.ChildrenCursor != nil {
						t.Errorf("long document counts unprojectable children: %+v", node)
					}
				}
			}
			if !found {
				t.Error("tree omits the supported long document")
			}
			for _, branch := range []string{document.RefKey, document.RefKey + "#x"} {
				response := apitest.TreesRequest(t, handler, root+"?"+url.Values{"branch": {branch}}.Encode(), trees)
				page := apitest.DecodeBody[displaymodel.IssueTreeRead](t, response)
				if len(page.Nodes) != 0 || page.Cursor != nil || page.Remaining != nil {
					t.Errorf("unprojectable branch returns nodes or continuation: %+v", page)
				}
			}
		})
	}
}
