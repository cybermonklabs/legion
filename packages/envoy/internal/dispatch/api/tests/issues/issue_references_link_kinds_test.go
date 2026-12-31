//go:build testhooks

package issues_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestTheIssueReferencesRouteListsNoDecidedBy(t *testing.T) {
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

	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/references", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/issues/%s/references: status=%d body=%s", issue.Key, response.Code, response.Body.String())
	}
	var links []string
	for _, row := range apitest.DecodeBody[model.IssueReferences](t, response).Links {
		links = append(links, row.Node.Kind+" "+row.Node.ID+" ["+strings.Join(row.Kinds, ",")+"]")
	}
	if want := []string{"issue " + cited.Key + " [mentions]"}; !slices.Equal(links, want) {
		t.Errorf("GET /api/v1/issues/%s/references lists the links %v, want %v: the decision's mention, and not its decided_by", issue.Key, links, want)
	}
}
