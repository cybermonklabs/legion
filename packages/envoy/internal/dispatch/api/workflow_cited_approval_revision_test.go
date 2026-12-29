package api

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestCitedTaskApprovalAdvancesReadiness(t *testing.T) {
	t.Run("named document", func(t *testing.T) {
		rig := newTaskWorkflowRig(t)
		assignIssue(t, rig.handler, rig.issue.Key, "alice")
		publishGatedSteps(t, rig.handler, legionProjectOf(rig.issue.Key), []string{"spec"})
		approveVersion(t, rig.handler, rig.issue.Document, "alice", 1)
		const name = "archive-scope.md"
		doc := createIssueDocument(t, rig.handler, rig.issue.Key, name,
			":::requirement{#scope}\nRead the archive title.\n:::\n")
		awaitSettled(t, rig.database, doc.ID)
		approveVersion(t, rig.handler, doc.ID, "alice", 1)
		draft := uploadDocument(t, rig.handler, "/api/v1/issues/"+rig.issue.Key, name,
			":::requirement{#scope}\nRead the archive title and its timestamp.\n:::\n")
		if draft.Artifact.ID != doc.ID || draft.Version.Number != 2 {
			t.Fatalf("named scope must have a separate unapproved v2: %+v", draft)
		}
		awaitSettled(t, rig.database, doc.ID)
		ref := "dispatch://" + rig.issue.Key + "/artifact/" + doc.Slug + "#b-scope"
		checkCitedTaskReviewRevision(t, rig, ref+"@v2", ref+"@v1", func() {
			approveVersion(t, rig.handler, doc.ID, "alice", 2)
		})
	})

	t.Run("older exact version", func(t *testing.T) {
		rig := newTaskWorkflowRig(t)
		assignIssue(t, rig.handler, rig.issue.Key, "alice")
		publishGatedSteps(t, rig.handler, legionProjectOf(rig.issue.Key), []string{"spec"})
		writeTaskApprovalSpec(t, rig, rig.issue, 2, "Return two archive entries.")
		writeTaskApprovalSpec(t, rig, rig.issue, 3, "Return three archive entries.")
		approveVersion(t, rig.handler, rig.issue.Document, "alice", 3)
		ref := "dispatch://" + rig.issue.Key + "/spec#b-limit"
		checkCitedTaskReviewRevision(t, rig, ref+"@v2", ref+"@v3", func() {
			ctx := t.Context()
			tx, err := rig.database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if err := store.LockOwners(ctx, tx, store.IssueOwner(rig.issue.Key)); err != nil {
				t.Fatal(err)
			}
			server := rig.served
			artifact, err := artifactMetadata(ctx, tx, rig.issue.Document)
			if err != nil {
				t.Fatal(err)
			}
			documentCtx, ledger := server.deps.Docs.Join(ctx, tx)
			defer ledger.Discard()
			document := model.AskApprovalDocument{ArtifactID: artifact.ID, Name: artifact.Name, Version: 2}
			if _, _, err := server.queueApprovalReviews(documentCtx, tx, ledger, artifact, nil, document, "approved",
				model.Actor{Kind: "user", ID: "alice"}, nil, nil); err != nil {
				t.Fatal(err)
			}
			if err := ledger.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			reviews := listReviews(t, rig.handler, artifact.ID)
			if len(reviews) != 2 || reviews[0].Version != 2 || reviews[0].State != "approved" ||
				reviews[1].Version != 3 || reviews[1].State != "approved" {
				t.Fatalf("the later commit must record v2 without superseding the higher approved v3: %+v", reviews)
			}
		})
	})
}

func checkCitedTaskReviewRevision(t *testing.T, rig taskWorkflowRig, citation, independent string, approve func()) {
	t.Helper()
	keys := selectTaskApprovalPlan(t, rig, []taskApprovalFixture{{id: "work", serves: citation}, {id: "other", serves: independent}})
	previous, other := rig.revision(t, "work"), rig.revision(t, "other")
	team := uuid.NewString()
	old := takeTaskBody(team, uuid.NewString(), previous)
	path := "/tasks/" + url.PathEscape(keys["work"]) + "/take"
	wantStatus(t, "the saved take cannot start unapproved cited work",
		rig.call(t, http.MethodPost, path, rig.daemon, old), http.StatusConflict)
	approve()
	if current := rig.revision(t, "work"); current <= previous {
		t.Errorf("cited-approval-revision: exact review left %s at revision %d, originally %d", citation, current, previous)
	}
	if current := rig.revision(t, "other"); current != other {
		t.Errorf("independent cited version advanced from revision %d to %d", other, current)
	}
	response := rig.call(t, http.MethodPost, path, rig.daemon, old)
	if response.Code != http.StatusConflict {
		t.Fatalf("stale-cited-approval-take: HTTP %d, want the saved pre-approval revision to stay stale: %s", response.Code, response.Body.String())
	}
	confirmTaskApprovalFixture(t, rig, "work", keys["work"], team)
}
