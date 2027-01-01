//go:build testhooks

package legion_test

import (
	"bytes"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func TestWorkerReportRefusesRepositoryIDThatDiffersFromItsLaunch(t *testing.T) {
	t.Parallel()
	const number = apitest.SettlementPull
	repositoryID, pullID := apitest.TestPullIDs(apitest.SettlementRepo, number)
	f := testserver.NewBoundReportObservationReplayFixture(t)
	f.CheckLaunchPull(t, number, pullID)
	t.Log("PUT /api/v2/issues/{key}/runs/{run}/reports with the worker's session credential. The matching observation came from a signed pull_request webhook.")

	settlement := testserver.TaskSettlementFixture{TaskWorkflowRig: f.TaskWorkflowRig}
	attempt := apitest.TaskSlotIn(t, settlement.Workflow(t), "work").Attempt
	checkStanding := func(stage, receiptID string) {
		t.Helper()
		workflow := settlement.Workflow(t)
		source := apitest.TaskAttemptIn(t, workflow, attempt)
		dependent := apitest.TaskSlotIn(t, workflow, "dependent")
		var gotReceiptID string
		if source.Report != nil {
			gotReceiptID = source.Report.ID
		}
		wantPass := receiptID != ""
		wantDecision := report.TaskDecision("")
		if wantPass {
			wantDecision = "pass"
		}
		t.Logf("%s decision=%q pass_stands=%t current=%t attempt_receipt=%q dependent_ready=%t",
			stage, source.Decision, source.PassStands, source.Current, gotReceiptID, dependent.Ready)
		if !source.Current || source.Decision != wantDecision || source.PassStands != wantPass ||
			(source.Report != nil) != wantPass || gotReceiptID != receiptID || dependent.Ready != wantPass {
			t.Fatalf("%s: decision=%q, pass stands=%t, current=%t, receipt=%q, dependent ready=%t, want decision=%q, pass stands=%t, current=true, receipt=%q, dependent ready=%t",
				stage, source.Decision, source.PassStands, source.Current, gotReceiptID, dependent.Ready, wantDecision, wantPass, receiptID, wantPass)
		}
	}

	f.CheckEffects(t, "before report", 0)
	checkStanding("before report", "")
	refused := f.Serve(f.RequestWithRepositoryID(t, uuid.NewString(), repositoryID+1))
	if refused.Code != http.StatusConflict {
		t.Fatalf("worker report with a different repository ID returned HTTP %d %s, want 409 RUN_REPORT_CONFLICT", refused.Code, refused.Body)
	}
	t.Logf("worker report with a different repository ID returned HTTP %d", refused.Code)
	apitest.RequireRefused(t, refused, http.StatusConflict, "RUN_REPORT_CONFLICT")
	f.CheckEffects(t, "after refusal", 0)
	checkStanding("after refusal", "")

	key := uuid.NewString()
	accepted := f.RequireAcceptance(t, f.Serve(f.Request(t, key)), key)
	t.Logf("matching worker report under a fresh key accepted receipt %s", accepted.ID)
	f.CheckEffects(t, "after matching report", 1)
	checkStanding("after matching report", accepted.ID)
}

func TestRunReportReplaysFinalPullConflictAfterLostReply(t *testing.T) {
	t.Parallel()
	const number = apitest.SettlementPull + 1
	repositoryID, pullID := apitest.TestPullIDs(apitest.SettlementRepo, number)
	f := testserver.NewReportObservationReplayFixture(t, number, false)
	f.ObservePull(t, repositoryID, pullID+1)
	key := uuid.NewString()
	first := loseReportAnswer(t, f.Handler, f.Request(t, key), func() {})
	apitest.RequireRefused(t, first, http.StatusConflict, "RUN_REPORT_CONFLICT")
	if apitest.Replayed(first) || first.Header().Get(contracts.IdempotencyKeyHeader) != key {
		t.Fatalf("first conflict returned %s with headers %v", first.Body, first.Header())
	}
	f.CheckEffects(t, "first submission", 0)
	f.CheckKeptRefusals(t, key, 1)

	f.ObservePull(t, repositoryID, pullID)
	retry := f.Serve(f.Request(t, key))
	if retry.Code != http.StatusConflict || !bytes.Equal(retry.Body.Bytes(), first.Body.Bytes()) ||
		retry.Header().Get(contracts.IdempotencyKeyHeader) != key ||
		retry.Header().Get("Content-Type") != first.Header().Get("Content-Type") || !apitest.Replayed(retry) {
		t.Fatalf("retry after a matching observation = %d %s with headers %v, want the original conflict", retry.Code, retry.Body, retry.Header())
	}
	f.CheckEffects(t, "same-key retry", 0)

	freshKey := uuid.NewString()
	f.RequireAcceptance(t, f.Serve(f.Request(t, freshKey)), freshKey)
	f.CheckEffects(t, "fresh key", 1)
}

func TestRunReportAcceptsTheRecordedPullOnce(t *testing.T) {
	t.Parallel()
	const number = apitest.SettlementPull + 2
	repositoryID, pullID := apitest.TestPullIDs(apitest.SettlementRepo, number)
	for _, tc := range []struct {
		name          string
		nameOnly      bool
		reportFirst   bool
		signedWebhook bool
	}{
		{name: "IDs and report first", reportFirst: true, signedWebhook: true},
		{name: "name only and event first", nameOnly: true},
		{name: "name only and report first", nameOnly: true, reportFirst: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := testserver.NewReportObservationReplayFixture(t, number, tc.nameOnly)
			key := uuid.NewString()
			if tc.signedWebhook {
				f.CheckLaunchPull(t, 0, 0)
			}
			if tc.reportFirst {
				first := f.Serve(f.Request(t, key))
				apitest.RequireRefused(t, first, http.StatusServiceUnavailable, "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE")
				if apitest.Replayed(first) || first.Header().Get(contracts.IdempotencyKeyHeader) != key ||
					!strings.Contains(apitest.DecodeBody[core.ErrorBodyForTest](t, first).Error, "pull_request webhook") {
					t.Fatalf("pending report returned %s with headers %v", first.Body, first.Header())
				}
				f.CheckEffects(t, "before the event", 0)
				f.CheckKeptRefusals(t, key, 0)
			}
			at := time.Now().UTC()
			if tc.signedWebhook {
				f.ObserveSignedPull(t, repositoryID, pullID)
				f.CheckEffects(t, "after the webhook and before retry", 0)
			} else {
				f.ObservePullAt(t, repositoryID, pullID, at)
			}
			receipt := f.RequireAcceptance(t, loseReportAnswer(t, f.Handler, f.Request(t, key), func() {}), key)
			if tc.signedWebhook {
				f.CheckEffects(t, "after acceptance", 1)
			} else {
				f.ObservePullAt(t, repositoryID, pullID, at)
			}
			again := apitest.WantStatus(t, "replay the accepted report", f.Serve(f.Request(t, key)), http.StatusOK)
			if replay := apitest.DecodeBody[report.Receipt](t, again); !apitest.Replayed(again) ||
				again.Header().Get(contracts.IdempotencyKeyHeader) != key || replay.ID != receipt.ID {
				t.Fatalf("the repeated submission returned %s with headers %v, want receipt %s", again.Body, again.Header(), receipt.ID)
			}
			f.CheckEffects(t, "after replay", 1)
		})
	}
}

func TestRunReportWaitsForSignedPullAfterResultReadThrough(t *testing.T) {
	t.Parallel()
	f := testserver.NewResultFirstReportObservationReplayFixture(t)
	repositoryID, pullID := apitest.TestPullIDs(apitest.SettlementRepo, apitest.SettlementPull)
	key := uuid.NewString()
	f.CheckEffects(t, "after the result and before the report", 0)

	first := f.Serve(f.Request(t, key))
	t.Logf("report before signed pull_request delivery: key=%s status=%d replayed=%t", key, first.Code, apitest.Replayed(first))
	if first.Code != http.StatusServiceUnavailable {
		t.Errorf("report key %s returned HTTP %d before any signed pull_request delivery, want pending: %s", key, first.Code, first.Body)
	} else {
		refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, first)
		if refusal.Code != "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE" || !strings.Contains(refusal.Error, "pull_request webhook") {
			t.Errorf("expected the report to wait for a pull_request webhook: %s", first.Body)
		}
	}
	if apitest.Replayed(first) || first.Header().Get(contracts.IdempotencyKeyHeader) != key {
		t.Errorf("the first report did not echo its original key %s without replay: %v", key, first.Header())
	}
	f.CheckEffects(t, "after the report and before the signed webhook", 0)
	f.CheckKeptRefusals(t, key, 0)

	f.ObserveSignedPull(t, repositoryID, pullID)
	f.CheckEffects(t, "after the signed webhook and before retry", 0)
	var receipt report.Receipt
	if first.Code == http.StatusOK {
		receipt = f.RequireAcceptance(t, first, key)
		t.Logf("report key %s already committed receipt %s before the signed webhook", key, receipt.ID)
	} else {
		retry := loseReportAnswer(t, f.Handler, f.Request(t, key), func() {})
		receipt = f.RequireAcceptance(t, retry, key)
		t.Logf("report key %s committed receipt %s after the signed webhook", key, receipt.ID)
	}
	f.CheckEffects(t, "before replay", 1)

	again := apitest.WantStatus(t, "replay the report under its original key", f.Serve(f.Request(t, key)), http.StatusOK)
	replay := apitest.DecodeBody[report.Receipt](t, again)
	t.Logf("report replay: key=%s receipt=%s replayed=%t", key, replay.ID, apitest.Replayed(again))
	if !apitest.Replayed(again) || again.Header().Get(contracts.IdempotencyKeyHeader) != key || replay.ID != receipt.ID {
		t.Errorf("the repeated submission returned %s with headers %v, want receipt %s for key %s", again.Body, again.Header(), receipt.ID, key)
	}
	f.CheckEffects(t, "after replay", 1)
	f.CheckKeptRefusals(t, key, 0)
}

func TestTaskCheckResultDoesNotDiscoverAPullFromAChild(t *testing.T) {
	t.Parallel()
	t.Run("task issue posts its own check", func(t *testing.T) {
		t.Parallel()
		testserver.CheckTaskCheckResultDiscovery(t, false)
	})
	t.Run("non-task child posts the task ancestor check", func(t *testing.T) {
		t.Parallel()
		testserver.CheckTaskCheckResultDiscovery(t, true)
	})
}

func TestRunLaunchUsesCompletePullObservations(t *testing.T) {
	t.Parallel()
	const repo, number = apitest.SettlementRepo, apitest.SettlementPull
	repositoryID, pullID := apitest.TestPullIDs(repo, number)
	for _, tc := range []struct {
		name        string
		named       bool
		observation string
		undated     string
		wantIDs     bool
	}{
		{name: "no pull number stays unanchored"},
		{name: "named pull is not yet observed", named: true},
		{name: "named pull has only a pull ID", named: true, observation: "partial"},
		{name: "complete named pull supplies both IDs", named: true, observation: "complete", wantIDs: true},
		{name: "newer undated observation belongs to another repository", named: true, observation: "complete", undated: "other"},
		{name: "newer undated named pull supplies both IDs", named: true, observation: "complete", undated: "named", wantIDs: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			rig.HoldSettlementRepository(t)
			apitest.SeedExec(t, rig.Database, "the server has no recorded project repository ID",
				`delete from project_repository_ids where project = $1 and repo = $2`, core.LegionProjectOfForTest(rig.Issue.Key), repo)
			rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer", "merges": true})
			team := uuid.NewString()
			attempt := rig.Take(t, "work", team)
			worker := rig.Worker(t, "session-no-project-repository-id")
			rig.Github.RejectRequests(t)
			apitest.WriteHead(t, rig.Database, repo, number+1, apitest.TaskWorkflowHead, "open", "")
			if tc.observation != "" {
				apitest.WriteHead(t, rig.Database, repo, number, apitest.TaskWorkflowHead, "open", "")
			}
			if tc.observation == "partial" {
				apitest.SeedExec(t, rig.Database, "leave only the named observation's pull ID",
					`update pull_request_heads set pull_repository_id = null where repo = $1 and number = $2`, repo, number)
			}
			if tc.undated != "" {
				foreignID := repositoryID + 1
				apitest.SeedExec(t, rig.Database, "store a complete observation of another repository using the same name",
					`update pull_request_heads set pull_repository_id = $3, pull_request_id = $4
						where repo = $1 and number = $2`, repo, number+1, foreignID, apitest.TestPullID(foreignID, number+1))
				undated := number
				if tc.undated == "other" {
					undated = number + 1
				}
				apitest.SeedExec(t, rig.Database, "only the newer observation lacks an event timestamp",
					`update pull_request_heads set
						event_at = case when number = $2 then null else now() - interval '2 hours' end,
						checked_at = now() - interval '1 hour' where repo = $1`, repo, undated)
			}
			wantPullNumber := 0
			if tc.named {
				f := testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: team}
				f.ConfirmAt(t, attempt, worker, apitest.TaskWorkflowHead)
				wantPullNumber = number
			} else {
				rig.Confirm(t, attempt, team, worker)
			}
			var placement report.Placement
			if err := rig.Database.Pool.QueryRow(t.Context(), `select placement from workflow_run_launches
				where issue_key = $1 and run_id = $2 and launch = 1`, rig.Issue.Key, attempt).Scan(&placement); err != nil {
				t.Fatal(err)
			}
			wantRepositoryID, wantPullID := int64(0), int64(0)
			if tc.wantIDs {
				wantRepositoryID, wantPullID = repositoryID, pullID
			}
			if placement.Repository != repo || placement.RepositoryID != wantRepositoryID || placement.PullID != wantPullID || placement.PullRequest != wantPullNumber {
				t.Fatalf("stored placement = %+v, want repository ID %d, pull number %d and pull ID %d", placement, wantRepositoryID, wantPullNumber, wantPullID)
			}
		})
	}
}
