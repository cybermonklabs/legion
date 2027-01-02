//go:build testhooks

package issues_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func plainTree(t *testing.T, handler http.Handler, issue, login string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, "/api/v2/issues/"+issue+"/tree", nil)
	asReader(login, true)(request)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("GET the tree of %s as %s: status=%d body=%s", issue, login, response.Code, response.Body.String())
	}
	return response
}

func plainTreeBody(t *testing.T, handler http.Handler, issue, login string) []byte {
	t.Helper()
	return plainTree(t, handler, issue, login).Body.Bytes()
}

func plainTreeNode(t *testing.T, read displaymodel.IssueTreeRead, kind, id string) displaymodel.IssueTreeNode {
	t.Helper()
	for _, node := range read.Nodes {
		if node.Kind == kind && node.ID == id {
			return node
		}
	}
	t.Fatalf("the tree read lists no %s %s: %s", kind, id, apitest.AsJSON(t, read.Nodes))
	return displaymodel.IssueTreeNode{}
}

func TestTheTreeReadCarriesTheLensesOnADocumentRequirementAndAConstraint(t *testing.T) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	c := reasonedConversation(t, rig)
	constraint := c.constraint("RFC 3339", cvAt(1))
	other := apitest.CreateSpecIssue(t, rig.Handler, "RSN", "Other words.\n")
	plainBefore := plainTreeBody(t, rig.Handler, other.Key, "bob")
	if bytes.Contains(plainTreeBody(t, rig.Handler, rig.Issue, "bob"), []byte(`"lenses"`)) {
		t.Fatal("the tree read of an issue with no lens carries lenses")
	}

	onConstraint := "dispatch://constraint/" + constraint
	onRequirement := rig.Invoke(rig.Requirement, "trade-off", "alice", map[string]any{
		"verdict": "Keep **one** region.", "findings": []string{"A second region *doubles* the cost."},
	})
	onFinding := rig.Invoke(onRequirement.Findings[0].Address, "botec", "alice", nil)
	constrained := rig.Invoke(onConstraint, "inversion", "alice", map[string]any{"findings": []string{"The format drifts."}})
	private := rig.Invoke(onConstraint, "second-order", "alice", map[string]any{"visibility": graphstore.VisibilityAuthor})
	onIssue := rig.Invoke("dispatch://"+rig.Issue, "trade-off", "alice", map[string]any{"verdict": "The issue is worth it."})

	read := apitest.DecodeBody[displaymodel.IssueTreeRead](t, plainTree(t, rig.Handler, rig.Issue, "bob"))
	requirement := plainTreeNode(t, read, refs.BlockNodeKind, rig.RequirementNode)
	if got, want := cvLensAddresses(requirement.Lenses), []string{onRequirement.Address, onFinding.Address}; !slices.Equal(got, want) {
		t.Fatalf("the document requirement carries the lenses %v, want %v", got, want)
	}
	lens := requirement.Lenses[0]
	if lens.On == nil || *lens.On != rig.Requirement || len(lens.Findings) != 1 || lens.Findings[0].Text != "A second region *doubles* the cost." ||
		len(lens.Findings[0].TextTree) == 0 || len(lens.VerdictTree) == 0 {
		t.Errorf("the requirement's lens reads %s, want it on %s with its finding and their trees", apitest.AsJSON(t, lens), rig.Requirement)
	}
	if on := requirement.Lenses[1].On; on == nil || *on != onRequirement.Findings[0].Address {
		t.Errorf("the lens on the finding reads on %v, want %s", on, onRequirement.Findings[0].Address)
	}
	constraintNode := plainTreeNode(t, read, graphstore.KindConstraint, constraint)
	if got := cvLensAddresses(constraintNode.Lenses); !slices.Equal(got, []string{constrained.Address}) {
		t.Fatalf("bob reads the lenses %v on the constraint, want %s alone, without alice's own lens %s", got, constrained.Address, private.Address)
	}
	if lens := constraintNode.Lenses[0]; lens.On == nil || *lens.On != onConstraint || len(lens.Findings) != 1 || lens.Findings[0].Text != "The format drifts." {
		t.Errorf("the constraint's lens reads %s, want it on %s with its finding", apitest.AsJSON(t, lens), onConstraint)
	}
	if got := cvLensAddresses(read.Lenses); !slices.Equal(got, []string{onIssue.Address}) {
		t.Errorf("the first page carries the issue's lenses %v, want %s", got, onIssue.Address)
	}
	if plainAfter := plainTreeBody(t, rig.Handler, other.Key, "bob"); !bytes.Equal(plainAfter, plainBefore) || bytes.Contains(plainAfter, []byte(`"lenses"`)) {
		t.Errorf("the tree read of an issue with no lens changed:\nbefore %s\nafter  %s", plainBefore, plainAfter)
	}
}
