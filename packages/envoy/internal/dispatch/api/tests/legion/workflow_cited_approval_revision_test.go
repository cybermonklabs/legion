//go:build testhooks

package legion_test

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func TestCitedTaskApprovalAdvancesReadiness(t *testing.T) {
	t.Parallel()
	t.Run("named document", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewTaskWorkflowRig(t)
		apitest.AssignIssue(t, rig.Handler, rig.Issue.Key, "alice")
		apitest.PublishGatedSteps(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), []string{"spec"})
		apitest.ApproveVersion(t, rig.Handler, rig.Issue.Document, "alice", 1)
		const name = "archive-scope.md"
		doc := testserver.CreateIssueDocument(t, rig.Handler, rig.Issue.Key, name,
			":::requirement{#scope}\nRead the archive title.\n:::\n")
		testserver.AwaitSettled(t, rig.Database, doc.ID)
		apitest.ApproveVersion(t, rig.Handler, doc.ID, "alice", 1)
		draft := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+rig.Issue.Key, name,
			":::requirement{#scope}\nRead the archive title and its timestamp.\n:::\n")
		if draft.Artifact.ID != doc.ID || draft.Version.Number != 2 {
			t.Fatalf("named scope must have a separate unapproved v2: %+v", draft)
		}
		testserver.AwaitSettled(t, rig.Database, doc.ID)
		ref := "dispatch://" + rig.Issue.Key + "/artifact/" + doc.Slug + "#b-scope"
		checkCitedTaskReviewRevision(t, rig, ref+"@v2", ref+"@v1", func() {
			apitest.ApproveVersion(t, rig.Handler, doc.ID, "alice", 2)
		})
	})

	t.Run("older exact version", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewTaskWorkflowRig(t)
		apitest.AssignIssue(t, rig.Handler, rig.Issue.Key, "alice")
		apitest.PublishGatedSteps(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), []string{"spec"})
		testserver.WriteTaskApprovalSpec(t, rig, rig.Issue, 2, "Return two archive entries.")
		testserver.WriteTaskApprovalSpec(t, rig, rig.Issue, 3, "Return three archive entries.")
		apitest.ApproveVersion(t, rig.Handler, rig.Issue.Document, "alice", 3)
		ref := "dispatch://" + rig.Issue.Key + "/spec#b-limit"
		checkCitedTaskReviewRevision(t, rig, ref+"@v2", ref+"@v3", func() {
			ctx := t.Context()
			tx, err := rig.Database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if err := store.LockOwners(ctx, tx, store.IssueOwner(rig.Issue.Key)); err != nil {
				t.Fatal(err)
			}
			server := rig.Served
			artifact, err := core.ArtifactMetadataForTest(ctx, tx, rig.Issue.Document)
			if err != nil {
				t.Fatal(err)
			}
			documentCtx, ledger := api.ServerDepsForTest(server).Docs.Join(ctx, tx)
			defer ledger.Discard()
			document := model.AskApprovalDocument{ArtifactID: artifact.ID, Name: artifact.Name, Version: 2}
			if _, _, err := api.ServerQueueApprovalReviewsForTest(server, documentCtx, tx, ledger, artifact, nil, document, "approved",
				model.Actor{Kind: "user", ID: "alice"}, nil, nil); err != nil {
				t.Fatal(err)
			}
			if err := ledger.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			reviews := apitest.ListReviews(t, rig.Handler, artifact.ID)
			if len(reviews) != 2 || reviews[0].Version != 2 || reviews[0].State != "approved" ||
				reviews[1].Version != 3 || reviews[1].State != "approved" {
				t.Fatalf("the later commit must record v2 without superseding the higher approved v3: %+v", reviews)
			}
		})
	})
}

func checkCitedTaskReviewRevision(t *testing.T, rig testserver.TaskWorkflowRig, citation, independent string, approve func()) {
	t.Helper()
	keys := selectTaskApprovalPlan(t, rig, []taskApprovalFixture{{id: "work", serves: citation}, {id: "other", serves: independent}})
	previous, other := rig.Revision(t, "work"), rig.Revision(t, "other")
	team := uuid.NewString()
	old := apitest.TakeTaskBody(team, uuid.NewString(), previous)
	path := "/tasks/" + url.PathEscape(keys["work"]) + "/take"
	apitest.WantStatus(t, "the saved take cannot start unapproved cited work",
		rig.Call(t, http.MethodPost, path, rig.Daemon, old), http.StatusConflict)
	approve()
	if current := rig.Revision(t, "work"); current <= previous {
		t.Errorf("cited-approval-revision: exact review left %s at revision %d, originally %d", citation, current, previous)
	}
	if current := rig.Revision(t, "other"); current != other {
		t.Errorf("independent cited version advanced from revision %d to %d", other, current)
	}
	response := rig.Call(t, http.MethodPost, path, rig.Daemon, old)
	if response.Code != http.StatusConflict {
		t.Fatalf("stale-cited-approval-take: HTTP %d, want the saved pre-approval revision to stay stale: %s", response.Code, response.Body.String())
	}
	confirmTaskApprovalFixture(t, rig, "work", keys["work"], team)
}
