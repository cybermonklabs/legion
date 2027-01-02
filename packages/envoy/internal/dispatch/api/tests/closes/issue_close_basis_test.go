//go:build testhooks

package closes_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func storedFinalizations(t *testing.T, rig testserver.CloseRig, issue string) []model.PullRequestFinalizedEventPayload {
	t.Helper()
	rows, err := rig.Database.Pool.Query(t.Context(), `select payload from events where issue_key = $1 and type = $2 order by id`,
		issue, delivery.FinalizedEventType)
	if err != nil {
		t.Fatalf("read the finalizations stored for %s: %v", issue, err)
	}
	defer rows.Close()
	var stored []model.PullRequestFinalizedEventPayload
	for rows.Next() {
		var raw []byte
		var payload model.PullRequestFinalizedEventPayload
		if err := rows.Scan(&raw); err != nil || json.Unmarshal(raw, &payload) != nil {
			t.Fatalf("read a finalization stored for %s: %v %s", issue, err, raw)
		}
		stored = append(stored, payload)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the finalizations stored for %s: %v", issue, err)
	}
	return stored
}

func finalizeThroughTheBroker(t *testing.T, rig testserver.CloseRig, head delivery.PullRequestHead) {
	t.Helper()
	at := testserver.DatabaseNow(t, rig.Database.Pool)
	head.MergedAt, head.EventAt, head.CheckedAt = &at, &at, &at
	if err := delivery.UpsertPullRequestHead(t.Context(), rig.Database.Pool, api.ServerDepsForTest(rig.Served).Events, apitest.WithTestPullIDs(head)); err != nil {
		t.Fatalf("record %s#%d merged into %s: %v", head.Repo, head.Number, head.BaseRef, err)
	}
}

// TestAVerifiedCloseTakesOnlyAProtectedFinalizationAsDelivery: the task's reported pull request is
// finalized into an intermediate branch while every other condition of the close holds, and the close
// stays refused for delivery alone until the same pull request's finalization of the reported commit
// is protected. A joiner attributed to another issue delivers the input only once its own issue's
// finalization is stored, and a finalization stored on the wrong issue delivers nothing.
func TestAVerifiedCloseTakesOnlyAProtectedFinalizationAsDelivery(t *testing.T) {
	t.Parallel()
	t.Run("an intermediate finalization", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewCloseRig(t, "VCLBI")
		plan := map[string]any{"tasks": []any{apitest.CloseTask("work", map[string]any{"merges": true})}}
		apitest.WantStatus(t, "register the task plan", rig.PutPlan(t, uuid.NewString(), plan), http.StatusOK)
		rig.SeedAttemptAt(t, "work", uuid.NewString(), uuid.NewString(), fmt.Sprintf(`{"repository":%q,"number":80}`, apitest.CloseRepo), apitest.HeadCommit)
		rig.ApproveVerification(t, apitest.CheckStatesBlock("k1", apitest.CiCheckOrdinary, "The command exits successfully."))
		rig.Record(t, "k1", "pass", apitest.HeadCommit)
		issue := rig.Issue
		finalizeThroughTheBroker(t, rig, delivery.PullRequestHead{
			Repo: apitest.CloseRepo, Number: 80, HeadSHA: apitest.HeadCommit, HeadRef: "legion/work", BaseRef: "integration",
			State: "merged", MergeCommitSHA: apitest.IntegrationCommit, IssueKey: &issue, AttributionSource: "title",
			AttributionComplete: true, VerifiedHeadRepository: apitest.CloseRepo,
		})

		testserver.WantCloseRefused(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), apicode.CloseDeliveryMissing, "work")
		intermediate := model.PullRequestFinalizedEventPayload{Repository: apitest.CloseRepo, Number: 80, Head: apitest.HeadCommit,
			Merge: apitest.IntegrationCommit, State: "merged", Base: "integration"}
		if stored := storedFinalizations(t, rig, issue); !slices.Equal(stored, []model.PullRequestFinalizedEventPayload{intermediate}) {
			t.Fatalf("%s stores the finalizations %+v, want the one unprotected finalization %+v of the reported commit into the intermediate branch",
				issue, stored, intermediate)
		}
		state := rig.CloseState(t, rig.Daemon)
		if len(state.Blockers) != 1 || state.Blockers[0].Rule != apicode.CloseDeliveryMissing.Name() || !slices.Equal(state.Blockers[0].Keys, []string{"work"}) {
			t.Fatalf("with the reported pull request merged into an intermediate branch the close state lists %+v, want the missing delivery of work alone", state.Blockers)
		}
		if status := rig.Status(t); status == "done" {
			t.Fatalf("the refused close left %s %s", issue, status)
		}

		finalizeThroughTheBroker(t, rig, delivery.PullRequestHead{
			Repo: apitest.CloseRepo, Number: 80, HeadSHA: apitest.HeadCommit, HeadRef: "legion/work", BaseRef: "main",
			State: "merged", MergeCommitSHA: apitest.MergeCommit, IssueKey: &issue, AttributionSource: "title",
			AttributionComplete: true, VerifiedHeadRepository: apitest.CloseRepo,
		})
		protected := model.PullRequestFinalizedEventPayload{Repository: apitest.CloseRepo, Number: 80, Head: apitest.HeadCommit,
			Merge: apitest.MergeCommit, State: "merged", Base: "main", Protected: true}
		if stored := storedFinalizations(t, rig, issue); !slices.Equal(stored, []model.PullRequestFinalizedEventPayload{intermediate, protected}) {
			t.Fatalf("%s stores the finalizations %+v, want the intermediate one and then the protected one %+v of the reported commit", issue, stored, protected)
		}
		testserver.WantClosed(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), core.CloseOutcomeClosedForTest)
		if status := rig.Status(t); status != "done" {
			t.Fatalf("after the protected finalization %s is %s, want done", issue, status)
		}
	})

	t.Run("an attributed carrier", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewCloseRig(t, "VCLBC")
		carrier := apitest.IssueOfProject(t, rig.Handler, rig.Project, "The joiner's issue", apitest.AfterMergeChecks)
		apitest.SeedJoinedPulls(t, rig.Database, rig.Issue, &carrier, true)
		plan := map[string]any{"tasks": []any{apitest.CloseTask("input", map[string]any{"merges": true})}}
		apitest.WantStatus(t, "register the input task's plan", rig.PutPlan(t, uuid.NewString(), plan), http.StatusOK)
		rig.SeedAttempt(t, "input", uuid.NewString(), uuid.NewString(), fmt.Sprintf(`{"repository":%q,"number":1358}`, apitest.CloseRepo))
		apitest.FinishJoinedPull(t, rig.Database)
		testserver.WantCloseRefused(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), apicode.CloseDeliveryMissing, "input")

		wrong := model.PullRequestFinalizedEventPayload{Repository: apitest.CloseRepo, Number: 1360, Head: apitest.IntegrationCommit, Base: "main",
			Merge: apitest.MergeCommit, State: "merged", Protected: true}
		tx, err := rig.Database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(t.Context())
		if _, err := api.ServerDepsForTest(rig.Served).Events.Append(t.Context(), tx, core.OwnerEventForTest(core.IssueOwnerForTest(rig.Issue),
			delivery.FinalizedEventType, model.Actor{Kind: "system", ID: "fixture-delivery"}, wrong)); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		testserver.WantCloseRefused(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), apicode.CloseDeliveryMissing, "input")

		finalizeThroughTheBroker(t, rig, delivery.PullRequestHead{
			Repo: apitest.CloseRepo, Number: 1360, HeadSHA: apitest.IntegrationCommit, HeadRef: "legion/join", BaseRef: "main",
			State: "merged", MergeCommitSHA: apitest.MergeCommit, VerifiedHeadRepository: apitest.CloseRepo,
			IssueKey: &carrier, AttributionComplete: true, AttributionSource: "title",
		})
		if stored := storedFinalizations(t, rig, carrier); !slices.Contains(stored, wrong) {
			t.Fatalf("the carrier %s stores the finalizations %+v, want its own protected finalization %+v", carrier, stored, wrong)
		}
		testserver.WantClosed(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), core.CloseOutcomeClosedForTest)
	})
}
