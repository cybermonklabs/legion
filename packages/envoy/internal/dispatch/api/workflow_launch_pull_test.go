package api

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

func TestLaunchReadChecksTheCurrentHeadOfItsBoundPull(t *testing.T) {
	rig := newTaskTextRig(t)
	rig.saved(t, "save task instructions for the launch", rig.bound.Token,
		map[string]any{"text": taskTextWork, "plan_id": rig.planID(t)})
	wantStatus(t, "the confirmed worker reads its saved text", rig.read(t, rig.bound), http.StatusOK)

	const (
		original = "acme/launch-repository"
		renamed  = "acme/renamed-launch-repository"
		number   = 97
		repoID   = 391
		pullID   = 391097
	)
	head := strings.Repeat("8", 40)
	moved := strings.Repeat("9", 40)
	place := report.Placement{Workspace: "issue", PlaceKey: rig.issue.Key, Repository: original, PullRequest: number,
		Revision: head, RepositoryID: repoID, PullID: pullID}
	q := rig.database.Pool
	tag, err := q.Exec(t.Context(), `update workflow_run_launches set placement = $3
		where issue_key = $1 and run_id = $2 and launch = 1`, rig.issue.Key, rig.attempt, place)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("record the fixture launch placement: %v (%v)", tag, err)
	}
	put := func(t *testing.T, repository, commit string, repositoryID, requestID int64) {
		t.Helper()
		tag, err := q.Exec(t.Context(), `insert into pull_request_heads
			(repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source, attribution_complete,
			 event_at, checked_at, verified_head_repository, verified_repository_head_sha, verified_repository_event_at,
			 pull_repository_id, pull_request_id)
			values ($1, $2, $3, 'legion/work', 'main', 'open', $4, 'title_body', true,
			        statement_timestamp(), statement_timestamp(), $1, $3, statement_timestamp(), $5, $6)
			on conflict (repo, number) do update set head_sha = excluded.head_sha, event_at = excluded.event_at,
			 checked_at = excluded.checked_at, verified_repository_head_sha = excluded.head_sha,
			 verified_repository_event_at = excluded.event_at,
			 pull_repository_id = excluded.pull_repository_id, pull_request_id = excluded.pull_request_id`,
			repository, number, commit, rig.issue.Key, repositoryID, requestID)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("record the observed head of %s: %v (%v)", repository, tag, err)
		}
	}
	read := func(t *testing.T, fields url.Values, binding string) *httptest.ResponseRecorder {
		t.Helper()
		fields.Set("task", "work")
		request := rig.requestFor(t, http.MethodGet, "/runs/"+rig.attempt+"/launches/1?"+fields.Encode(), rig.daemon, nil)
		request.Header.Set("X-Dispatch-Task-Session", rig.bound.Token)
		request.Header.Set("X-Dispatch-Task-Team", rig.team)
		request.Header.Set("X-Dispatch-Task-Binding", binding)
		return rig.serve(request)
	}
	pull := func(repository, commit string) url.Values {
		return url.Values{"pull_repository": {repository}, "pull_number": {"97"}, "pull_head": {commit}}
	}
	eligible := func(t *testing.T, what string, fields url.Values) {
		t.Helper()
		response := wantStatus(t, what, read(t, fields, rig.binding), http.StatusOK)
		answer := decodeBody[report.TaskLaunchEligibility](t, response)
		if !answer.Eligible || answer.TaskText == nil || answer.TaskText.Text != "" ||
			answer.TaskText.BoundAt == nil || answer.TaskText.ReadAt == nil {
			t.Fatalf("%s: want launch eligibility and saved-text times without the text, got %s", what, response.Body.String())
		}
	}

	put(t, original, head, repoID, pullID)
	t.Run("omitted", func(t *testing.T) { eligible(t, "ordinary launch read", url.Values{}) })
	t.Run("current", func(t *testing.T) { eligible(t, "current exact pull", pull(original, head)) })
	t.Run("partial", func(t *testing.T) {
		wantStatus(t, "partial pull comparison", read(t, url.Values{"pull_repository": {original}}, rig.binding), http.StatusBadRequest)
	})
	t.Run("wrong_binding", func(t *testing.T) {
		requireTextRefusal(t, "exact pull still needs the saved binding", read(t, pull(original, head), "b24bb087-8865-4ffe-927e-2308e1648e74"), apicode.RunReportForbidden)
	})
	t.Run("stale_head", func(t *testing.T) {
		put(t, original, moved, repoID, pullID)
		requireTextRefusal(t, "stored head moved", read(t, pull(original, head), rig.binding), apicode.RunReportConflict)
	})
	t.Run("rename", func(t *testing.T) {
		put(t, renamed, head, repoID, pullID)
		eligible(t, "same pull and repository IDs under the new spelling", pull(renamed, head))
	})
	t.Run("old_name_after_a_new_head", func(t *testing.T) {
		put(t, original, head, repoID, pullID)
		put(t, renamed, moved, repoID, pullID)
		requireTextRefusal(t, "the more recent renamed observation moved the head",
			read(t, pull(original, head), rig.binding), apicode.RunReportConflict)
	})
	t.Run("different_identity_same_spelling", func(t *testing.T) {
		put(t, original, head, 542, 542097)
		requireTextRefusal(t, "matching name and head cannot replace the IDs", read(t, pull(original, head), rig.binding), apicode.RunReportConflict)
	})
	t.Run("unidentified", func(t *testing.T) {
		if _, err := q.Exec(t.Context(), `update pull_request_heads set pull_repository_id = null, pull_request_id = null
			where repo = $1 and number = $2`, original, number); err != nil {
			t.Fatal(err)
		}
		requireTextRefusal(t, "missing repository and pull IDs carry no proof", read(t, pull(original, head), rig.binding), apicode.RunReportConflict)
	})
}
