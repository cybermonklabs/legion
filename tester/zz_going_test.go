//go:build testhooks

package going_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func TestZTGoingRunOfAReadRow(t *testing.T) {
	for _, stage := range []string{"never", "before the approval", "after the approval"} {
		t.Run(stage, func(t *testing.T) {
			w := testserver.NewCommandWitness(t)
			path, plan, client := w.ProposeByToken(t)
			toRead := func() {
				apitest.SeedExec(t, w.Db, "drop the check", `alter table agent_tokens drop constraint if exists agent_tokens_scopes_check`)
				apitest.SeedExec(t, w.Db, "make the run's token read only", `update agent_tokens set scopes = '{read,person}' where id = (select token_id from going_run_grants where run_id = $1::uuid)`, plan.Run)
				caller, err := api.ServerGoingGrantCallerOnForTest(w.Server, t.Context(), w.Db.Pool, plan.Run, time.Now().Add(time.Hour), false)
				if err != nil {
					t.Fatalf("resolve the grant: %v", err)
				}
				credential := core.ResolvedCallerActorForTest(&caller).Credential
				t.Logf("the grant's credential: read only %v, scopes %v", credential.ReadOnly, credential.Scopes)
				if !credential.ReadOnly || slices.Contains(credential.Scopes, "read") {
					t.Errorf("the grant of a run whose token row holds read is read only %v with scopes %v, want true and no read", credential.ReadOnly, credential.Scopes)
				}
			}
			before := w.Issues(t)
			if stage == "before the approval" {
				toRead()
			}
			approved := w.ApproveUnderKey(t, path, plan, "approve")
			t.Logf("the approval: %d %.300s", approved.Code, approved.Body)
			if stage == "before the approval" && approved.Code != http.StatusOK {
				w.Unchanged(t, before)
				return
			}
			if stage == "after the approval" {
				toRead()
			}
			claim, err := client.Claim(t.Context(), agentwire.ClaimRequest{Instance: "zt"})
			if err != nil || claim.Run == nil || len(claim.Run.Rows) == 0 {
				t.Logf("the claim: %+v, %v", claim, err)
				if stage == "never" {
					t.Fatal("the control run was not claimed")
				}
				w.Unchanged(t, before)
				return
			}
			step := 1
			for _, record := range claim.Run.History {
				step = max(step, record.Step+1)
			}
			row := claim.Run.Rows[0]
			answer, err := client.Call(t.Context(), agentwire.CallRequest{Run: claim.Run.ID, LeaseToken: claim.Run.LeaseToken, Step: step, Call: 1,
				Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
			t.Logf("the approved call: %d %.300s, %v", answer.Status, answer.Body, err)
			wrote := slices.ContainsFunc(w.Issues(t), func(issue apitest.CommandIssue) bool { return strings.HasPrefix(issue.Title, "Approved ferry") })
			if stage == "never" && !wrote {
				t.Error("CONTROL: the run of a token that writes did not rename the issue")
			}
			if stage != "never" && wrote {
				t.Errorf("the run of a token row that holds read renamed the issue %s", stage)
			}
		})
	}
}
