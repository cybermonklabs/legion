//go:build testhooks

package documents_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

func TestACheckWhoseWordsChangedCarriesNoApprovalThoughItsServesDidNot(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.SettlingCarryDocuments(t, apitest.PastTheRun)
	issue := apitest.CreateInteractionIssue(t, handler, "WORDS", "Check words", ":::requirement{#r1}\nThe read succeeds.\n:::\n")
	verification := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", fmt.Sprintf(":::check{#c1 serves=\"dispatch://%s/spec#b-r1\" surface=\"api\" run=\"go test ./x\"}\nThe read returns 200.\n:::\n", issue.Key))
	id := verification.Artifact.ID
	apitest.ReviewDocument(t, handler, id, "alice", "approved", "")
	apitest.ReviseDocument(t, handler, id, "The read returns 200.", "The read returns 404.", 2)
	apitest.RequireNoCarry(t, handler, id, 1, "stale")
	if approval := apitest.ReadApproval(t, handler, id).Approval; approval.Version == nil || *approval.Version != 1 {
		t.Fatalf("approval = %#v", approval)
	}
	var edges int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from block_refs r join artifacts a on r.from_node = a.ref_key || '#c1' join artifacts s on r.to_id = s.ref_key || '#r1' where a.id = $1 and s.id = $2 and r.to_kind = 'block' and r.kind = 'serves'`, id, issue.PrimaryArtifactID).Scan(&edges); err != nil {
		t.Fatal(err)
	}
	if edges != 1 {
		t.Fatalf("unchanged serves edges = %d, want 1", edges)
	}
	apitest.ReviseDocument(t, handler, id, "The read returns 404.", "The read returns 200.", 3)
	reviews := apitest.DocumentReviews(t, handler, id)
	approval := apitest.ReadApproval(t, handler, id).Approval
	if approval.State != "approved" || approval.Version == nil || *approval.Version != 3 || len(reviews) != 2 || reviews[0].Version != 3 || reviews[0].Reason == nil || len(*reviews[0].Reason) < len("Carried forward") || (*reviews[0].Reason)[:len("Carried forward")] != "Carried forward" {
		t.Fatalf("restore approval=%#v reviews=%#v", approval, reviews)
	}
}
