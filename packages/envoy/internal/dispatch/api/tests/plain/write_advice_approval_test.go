//go:build testhooks

package plain_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestDocumentEditAdviceNamesTheApprovalItSuperseded(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateAdviceProject(t, handler, "GATE")
	spec := "# Transport\n\nThe design, as approved.\n"
	issue := testserver.CreateAdviceIssue(t, handler, "GATE", "Approved spec", &spec)
	approved := apitest.ApproveAdviceDocument(t, handler, issue.PrimaryArtifactID)

	advice := testserver.EditAdviceDocument(t, handler, issue.PrimaryArtifactID, "A stale sentence, removed.")
	superseded := advice.SupersededApproval
	if superseded == nil {
		t.Fatalf("advice = %#v, want the approval the edit superseded", advice)
	}
	if superseded.ApprovedVersion != approved || superseded.Version != approved+1 || superseded.ApprovedBy != "alice" {
		t.Fatalf("superseded_approval = %#v, want version %d superseding the approval of %d by alice",
			superseded, approved+1, approved)
	}

	again := testserver.EditAdviceDocument(t, handler, issue.PrimaryArtifactID, "One more line.")
	if again.SupersededApproval != nil {
		t.Fatalf("second edit's superseded_approval = %#v, want none: the approval was already stale", again.SupersededApproval)
	}
}

func TestPlanEditAdviceNamesThePlanReviewsApprovalItSuperseded(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateAdviceProject(t, handler, "PLANGATE")
	spec := "# Transport\n\nThe design.\n"
	issue := testserver.CreateAdviceIssue(t, handler, "PLANGATE", "Reviewed plan", &spec)
	plan := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "plan.md", "# Plan\n\nThe plan, as reviewed.\n")
	recorded := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+plan.Artifact.ID+"/plan-reviews",
		map[string]any{"actor": apitest.AdviceSessionActor("session-plan-review"), "version": 1})
	if recorded.Code != http.StatusCreated {
		t.Fatalf("record the plan review: status=%d body=%s", recorded.Code, recorded.Body.String())
	}

	advice := testserver.EditAdviceDocument(t, handler, plan.Artifact.ID, "A step the review never read.")
	superseded := advice.SupersededApproval
	if superseded == nil || superseded.ApprovedVersion != 1 || superseded.Version != 2 ||
		superseded.ApprovedBy != "session-plan-review" {
		t.Fatalf("plan edit superseded_approval = %#v, want version 2 superseding the plan review's "+
			"approval of 1 by session-plan-review", superseded)
	}
}

func TestAnEditsAdviceNamesNoApproverItsWriterMayNotSee(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	const outsider, token, reviewer = "advice-reader@example.com", "a-token-of-the-private-reviewer", "session-private-reviewer"
	testserver.SeedMember(t, rig.Database, rig.Deps, outsider, "full", "")
	apitest.SeedExec(t, rig.Database, "the reviewer, a session of the private project",
		`insert into agent_sessions (id, project_key, placed_by_broker, person) values ($1, $2, true, $3)`,
		reviewer, apitest.PrivateTestProject, apitest.BrokerTestPerson)
	answer := apitest.LiveNamedToken(rig.Caller.Jkt)
	answer.Session, answer.Projects = reviewer, []string{apitest.PrivateTestProject}
	rig.Broker.Says(token, answer)
	requireApprover := func(writer, want string) {
		t.Helper()
		issue := rig.Issue(t, apitest.BrokerTestProject, "A plan that a session of another project reviews", nil)
		plan := testserver.UploadIssueDocument(t, rig.Handler, issue, "plan.md", "# Plan\n\nThe plan, as reviewed.\n")
		apitest.RequireTaken(t, "record the plan review", rig.Send(t, token, http.MethodPost, "/api/v1/artifacts/"+plan.ID+"/plan-reviews",
			map[string]any{"version": 1}), http.StatusCreated)
		edited := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/artifacts/"+plan.ID+"/edits", map[string]any{
			"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": "A step the review never read."}},
		}, writer)
		superseded := testserver.AdviceFromResponse(t, edited.Code, edited.Body.String()).SupersededApproval
		if superseded == nil || superseded.ApprovedVersion != 1 || superseded.Version != 2 || superseded.ApprovedBy != want {
			t.Errorf("superseded_approval of %s's edit = %#v, want version 2 superseding the approval of 1 by %s", writer, superseded, want)
		}
	}
	requireApprover(outsider, reviewer)
	rig.MakePrivate(t)
	requireApprover(outsider, contracts.DispatchHiddenWorkflowActorID)
	requireApprover(apitest.BrokerTestPerson, reviewer)
}

func TestDocumentEditAdviceSupersedesNoApprovalWhenThereIsNone(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateAdviceProject(t, handler, "NOGATE")
	spec := "# Draft\n\nNobody has approved this.\n"
	issue := testserver.CreateAdviceIssue(t, handler, "NOGATE", "Unapproved spec", &spec)

	advice := testserver.EditAdviceDocument(t, handler, issue.PrimaryArtifactID, "A line.")
	if advice.SupersededApproval != nil {
		t.Fatalf("unapproved document's superseded_approval = %#v, want none", advice.SupersededApproval)
	}

	apitest.ReviewAdviceDocument(t, handler, issue.PrimaryArtifactID, map[string]any{
		"state": "changes_requested", "reason": "Name the rollback path.",
	})
	afterChanges := testserver.EditAdviceDocument(t, handler, issue.PrimaryArtifactID, "Another line.")
	if afterChanges.SupersededApproval != nil {
		t.Fatalf("changes-requested document's superseded_approval = %#v, want none", afterChanges.SupersededApproval)
	}
}

func TestDocumentUploadAdviceNamesTheApprovalItSuperseded(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateAdviceProject(t, handler, "UPGATE")
	spec := "# Transport\n\nThe design, as approved.\n"
	issue := testserver.CreateAdviceIssue(t, handler, "UPGATE", "Approved spec", &spec)
	approved := apitest.ApproveAdviceDocument(t, handler, issue.PrimaryArtifactID)

	replaced := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
		"actor": apitest.AdviceSessionActor("session-editor"),
		"name":  "spec.md", "content": "# Transport\n\nThe design, rewritten.\n",
		"precondition": apitest.UploadBase(t, handler, issue.PrimaryArtifactID),
	})
	advice := testserver.AdviceFromResponse(t, replaced.Code, replaced.Body.String())
	superseded := advice.SupersededApproval
	if superseded == nil || superseded.ApprovedVersion != approved || superseded.Version != approved+1 {
		t.Fatalf("upload advice = %#v (superseded %#v), want version %d superseding the approval of %d",
			advice, superseded, approved+1, approved)
	}
}

func TestNewestReviewAsApprovalReportsOnlyTheVersionItSuperseded(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateAdviceProject(t, handler, "RULE")
	spec := "# Rule\n\nApproved once.\n"
	issue := testserver.CreateAdviceIssue(t, handler, "RULE", "Rule rows", &spec)
	approved := apitest.ApproveAdviceDocument(t, handler, issue.PrimaryArtifactID)

	for _, test := range []struct {
		name    string
		version int
		want    bool
	}{
		{name: "the version right above the approved one", version: approved + 1, want: true},
		{name: "the approved version itself, as the approval carry writes it", version: approved, want: false},
		{name: "a version two above it, whose approval was already stale", version: approved + 2, want: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := newestApprovalOf(t, database, issue.PrimaryArtifactID, test.version)
			if (got != nil) != test.want {
				t.Fatalf("superseded approval at version %d = %#v, want reported=%t", test.version, got, test.want)
			}
			if got != nil && (got.ApprovedVersion != approved || got.ApprovedBy != "alice") {
				t.Fatalf("superseded approval = %#v, want the approval of version %d by alice", got, approved)
			}
		})
	}
}

func TestNewestReviewAsApprovalReadsTheOrderTheReviewsCommittedIn(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateAdviceProject(t, handler, "ORDER")
	spec := "# Order\n\nApproved once.\n"
	issue := testserver.CreateAdviceIssue(t, handler, "ORDER", "Commit order", &spec)
	approved := apitest.ApproveAdviceDocument(t, handler, issue.PrimaryArtifactID)

	if _, err := database.Pool.Exec(context.Background(), `
		insert into artifact_reviews (artifact_id, version, state, actor, event_seq, created_at)
		select $1, $2, 'approved', '{"kind":"user","id":"alice"}'::jsonb,
		       max(event_seq) + 1, min(created_at) - interval '1 second'
		from artifact_reviews where artifact_id = $1
	`, issue.PrimaryArtifactID, approved+1); err != nil {
		t.Fatalf("insert the carry's approval: %v", err)
	}

	if got := newestApprovalOf(t, database, issue.PrimaryArtifactID, approved+1); got != nil {
		t.Fatalf("superseded approval = %#v, want none: the newest review approves the version this write stored", got)
	}
}

func newestApprovalOf(t *testing.T, database *store.Store, artifactID string, version int) *displaymodel.SupersededApproval {
	t.Helper()
	approval, err := core.NewestReviewAsApprovalForTest(context.Background(), database.Pool, artifactID, version)
	if err != nil {
		t.Fatalf("read the newest review: %v", err)
	}
	return approval
}

func TestProjectDocumentEditAdviceCarriesTheApprovalItSuperseded(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateAdviceProject(t, handler, "PROJGATE")
	upload := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects/PROJGATE/artifacts", map[string]string{
		"name": "notes.md", "content": "# Notes\n\nApproved.\n",
	}, "alice")
	if upload.Code != http.StatusCreated {
		t.Fatalf("project upload: status=%d body=%s", upload.Code, upload.Body.String())
	}
	document := apitest.DecodeBody[struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}](t, upload)
	approved := apitest.ApproveAdviceDocument(t, handler, document.Artifact.ID)

	edited := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.Artifact.ID+"/edits", map[string]any{
		"actor": apitest.AdviceSessionActor("session-editor"),
		"ops":   []map[string]any{{"op": "insert", "markdown": "A line.", "after": "end"}},
	})
	if edited.Code != http.StatusOK {
		t.Fatalf("project document edit: status=%d body=%s", edited.Code, edited.Body.String())
	}
	var raw struct {
		Advice struct {
			DecisionBlocksAdded *int                             `json:"decision_blocks_added"`
			SupersededApproval  *displaymodel.SupersededApproval `json:"superseded_approval"`
		} `json:"advice"`
	}
	if err := json.Unmarshal(edited.Body.Bytes(), &raw); err != nil {
		t.Fatalf("decode project document edit: %v", err)
	}
	if raw.Advice.DecisionBlocksAdded == nil || *raw.Advice.DecisionBlocksAdded != 0 {
		t.Fatalf("project document edit advice = %#v, want the block count beside the approval", raw.Advice)
	}
	if raw.Advice.SupersededApproval == nil || raw.Advice.SupersededApproval.ApprovedVersion != approved {
		t.Fatalf("project document edit superseded_approval = %#v, want the approval of version %d",
			raw.Advice.SupersededApproval, approved)
	}
}
