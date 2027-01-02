//go:build testhooks

package issues_test

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestTheReferencesOfADocumentListItsDecidedBy(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	cited := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	issue := apitest.CreateSpecIssue(t, handler, "CORE",
		":::decision{#d1 uncertainty=\"low\" uncertainty_reason=\"dispatch://"+cited.Key+" may reopen it\"}\nWe chose REST.\n:::\n")

	var decided int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from block_refs where artifact_id = $1::uuid and kind = $2 and to_kind = $3 and to_id = 'alice'
	`, issue.PrimaryArtifactID, graphstore.TupleDecidedBy, graphstore.KindPerson).Scan(&decided); err != nil {
		t.Fatalf("count the decided_by rows of %s's document: %v", issue.Key, err)
	}
	if decided != 1 {
		t.Fatalf("%s's document holds %d decided_by rows to person alice, want the one the server states for d1", issue.Key, decided)
	}

	target := "/api/v2/references?limit=200&from=dispatch://" + issue.Key + "/spec"
	response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	page := apitest.DecodeBody[core.PageForTest[model.GraphEdge]](t, response)
	var links []string
	for _, edge := range page.Items {
		links = append(links, edge.Kind+" "+edge.Node.Kind+" "+edge.Node.ID)
	}
	slices.Sort(links)
	want := []string{"attached_to issue " + issue.Key, "decided_by person alice", "mentions issue " + cited.Key}
	if page.Total != len(want) || !slices.Equal(links, want) {
		t.Errorf("GET %s lists %d links %v, want %v: the document's place, and the decision's decided_by and mention", target, page.Total, links, want)
	}
}
