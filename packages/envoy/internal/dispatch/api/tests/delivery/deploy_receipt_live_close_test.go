//go:build testhooks

package delivery_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

func newLiveReceiptRig(t *testing.T) (*receiptRig, string) {
	t.Helper()
	options, github := testserver.AfterMergeGitHubOptions(t, nil)
	options.DeployRecorderRows = testserver.MustDeployRecorderRows(t, receiptRecorderPolicy())
	options.DeployRecorderOrigin = receiptOrigin
	served := testserver.NewBrokerTokenRigOn(t, options)
	caller := testserver.NewBrokerCaller(t)
	answer := apitest.DeploysOnlyToken(caller.Jkt)
	answer.Service, answer.Session = receiptService, receiptSession
	served.Broker.Says(receiptSession, answer)
	if _, err := delivery.SwitchDeployPointer(t.Context(), served.Database.Pool, true, true, "receipt-test-build"); err != nil {
		t.Fatalf("admit Apply receipts: %v", err)
	}
	issue := testserver.IssueInRepository(t, served.Handler, apitest.AfterMergeProject, receiptRepo, "A live check of a receipt-backed build").Key
	apitest.UploadDocument(t, served.Handler, "/api/v1/issues/"+issue, "verification.md", testserver.LiveDeployCheck(receiptProgram))
	apitest.WriteKnownMergeOnBase(t, served.Database, receiptRepo, 31, apitest.HeadCommit, issue, "main", apitest.AfterMergeM)
	apitest.VerifyFixturePullRepository(t, served.Database, receiptRepo, 31)
	github.Carry("main", apitest.AfterMergeM, apitest.AfterMergeC1, apitest.AfterMergeC2)
	github.Hold(apitest.AfterMergeM, apitest.AfterMergeC1, apitest.AfterMergeC2)
	return &receiptRig{BrokerTokenRig: served, caller: caller, t: t}, issue
}

func (r *receiptRig) closeDecision(t *testing.T, issue string) string {
	t.Helper()
	state := apitest.DecodeBody[issues.IssueCloseStateForTest](t, apitest.WantStatus(t, "read the close of "+issue,
		apitest.DispatchRequest(t, r.Handler, http.MethodGet, "/api/v2/issues/"+issue+"/close", nil, "alice"), http.StatusOK))
	decision, err := json.Marshal(struct {
		State    string                              `json:"state"`
		Blockers []issuekit.IssueCloseBlockerForTest `json:"blockers"`
	}{state.State, state.Blockers})
	if err != nil {
		t.Fatal(err)
	}
	return string(decision)
}

func TestARowThatIsNotCurrentChangesNoLiveResultAndNoCloseDecision(t *testing.T) {
	t.Parallel()
	for _, version := range deployVersions {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			rig, issue := newLiveReceiptRig(t)
			applied := appliedHoursAgo(6)
			proved := receiptBody(receiptProgram, apitest.AfterMergeC1, "live-current", applied)
			current := rig.post(version, receiptSession, proved, http.StatusCreated)
			if current.OrderOutcome != "current" {
				t.Fatalf("the receipt of the running build answered %s, want current", current.OrderOutcome)
			}
			pass := testserver.RecordAfterMerge(t, rig.Handler, issue, "live", "tester", "pass", apitest.AfterMergeC1)
			basis := apitest.ObservedDeploy{Program: receiptProgram, Commit: apitest.AfterMergeC1, DeployedAt: current.DeployedAt}
			apitest.RequireLiveDecision(t, "the receipt-backed build's live result",
				apitest.ReadLiveCheck(t, rig.Handler, issue, ""), "yes", "", apitest.AfterMergeC1, &basis)
			decided := rig.closeDecision(t, issue)
			confirmed, err := issuekit.Of(rig.Served.Server).ReadCloseChecks(t.Context(), issue, nil, false)
			if err != nil || confirmed == nil || confirmed.Refusal != nil {
				t.Fatalf("the close of %s read %+v, %v; want a close that confirms", issue, confirmed, err)
			}
			snapshot := core.CloseDeploysForTest(confirmed, receiptRepo).Deploys
			if len(snapshot) != 1 || snapshot[0].ID != current.ID {
				t.Fatalf("the close snapshot holds %+v, want deploy %d alone", snapshot, current.ID)
			}
			unchanged := func(what string) {
				t.Helper()
				read := apitest.ReadLiveCheck(t, rig.Handler, issue, "")
				apitest.RequireLiveDecision(t, "after "+what+", the live result", read, "yes", "", apitest.AfterMergeC1, &basis)
				apitest.RequireNotCounted(t, read, pass, "")
				if _, err := issuekit.Of(rig.Served.Server).ConfirmCloseCheckRead(t.Context(), rig.Database.Pool, issue, confirmed); err != nil {
					t.Fatalf("after %s, the close no longer confirms on deploy %d: %v", what, current.ID, err)
				}
				if now := rig.closeDecision(t, issue); now != decided {
					t.Fatalf("after %s, the close decision is %s, want %s", what, now, decided)
				}
			}
			unchanged("the receipt-backed build")

			earlier := receiptBody(receiptProgram, apitest.AfterMergeC2, "live-earlier", applied.Add(-time.Hour))
			tied := receiptBody(receiptProgram, apitest.AfterMergeC2, "live-tied", applied)
			legacy := apitest.DeployBody(receiptProgram, apitest.AfterMergeC2)
			legacy["repo"] = receiptRepo
			legacy["deployed_at"] = applied.Add(time.Hour).Format(time.RFC3339Nano)
			for _, post := range []struct {
				what    string
				body    map[string]any
				status  int
				outcome string
			}{
				{"a receipt that completed earlier", earlier, http.StatusCreated, "superseded"},
				{"a receipt at the same stored microsecond", tied, http.StatusCreated, "same_clock"},
				{"a five-field post at a pair that holds a receipt", legacy, http.StatusCreated, "order_unresolved"},
				{"a retry of the earlier receipt", earlier, http.StatusOK, "superseded"},
				{"a retry of the tied receipt", tied, http.StatusOK, "same_clock"},
				{"a retry of the five-field post", legacy, http.StatusCreated, "order_unresolved"},
				{"a retry of the receipt-backed build", proved, http.StatusOK, "current"},
			} {
				if answer := rig.post(version, receiptSession, post.body, post.status); answer.OrderOutcome != post.outcome {
					t.Fatalf("%s answered %s, want %s", post.what, answer.OrderOutcome, post.outcome)
				}
				unchanged(post.what)
			}

			testserver.WantClosed(t, apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/issues/"+issue+"/close", map[string]any{
				"request_id": uuid.NewString(), "expected_revision": apitest.ReadMarkedIssueState(t, rig.Database, issue).LastSeq,
			}, "alice"), core.CloseOutcomeClosedForTest)
		})
	}
}
