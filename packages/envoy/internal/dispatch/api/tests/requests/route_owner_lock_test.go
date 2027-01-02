//go:build testhooks

package requests_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type routeOwnerLockCase struct {
	name   string
	route  string
	ready  func(t *testing.T, base *ownerLockServer) apitest.LockedItemWrite
	events []string
}

var routeOwnerLockTable = []routeOwnerLockCase{
	{name: "the review route", route: "POST /api/v1/artifacts/{id}/reviews (createArtifactReview)", ready: readyArtifactReview, events: []string{"artifact.approved"}},
	{name: "the version review route", route: "POST /api/v1/artifacts/{id}/versions/{number}/reviews (createArtifactVersionReview)", ready: readyArtifactVersionReview, events: []string{"artifact.approved"}},
	{name: "the plan review route", route: "POST /api/v1/artifacts/{id}/plan-reviews (createArtifactPlanReview)", ready: readyPlanReview, events: []string{"artifact.approved"}},
	{name: "the title correction route", route: "PATCH /api/v1/artifacts/{id} (renameArtifact)", ready: readyArtifactRename, events: []string{"artifact.renamed"}},
	{name: "the title correction route on a project document", route: "PATCH /api/v1/artifacts/{id} on a project document (renameArtifact)", ready: readyProjectDocumentRename, events: []string{"artifact.renamed"}},
	{name: "the document removal route", route: "DELETE /api/v1/artifacts/{id} (removeArtifact)", ready: readyArtifactRemoval, events: []string{"artifact.removed"}},
	{name: "the named version route", route: "POST /api/v1/artifacts/{id}/versions (createNamedVersion)", ready: readyNamedVersion, events: []string{"artifact.version"}},
	{name: "the document edit route", route: "POST /api/v1/artifacts/{id}/edits (editArtifact)", ready: readyDocumentEdit, events: []string{"artifact.version"}},
	{name: "the mention retry route", route: "POST /api/v1/comments/{id}/deliveries (claimCommentDeliveryAttempt)", ready: readyMentionRetry},
	{name: "the message retry route", route: "POST /api/v1/messages/{id}/deliveries (claimCommentDeliveryAttempt)", ready: readyMessageRetry, events: []string{"comment.delivery"}},
	{name: "the result record route held on the recording issue", route: "POST /api/v1/issues/{key}/results (recordResultUnderOwnerLocks)", ready: readyResultHeldOnTheRecordingIssue, events: []string{"issue.role_holders_changed", "result.recorded"}},
	{name: "the result record route held on the check's issue", route: "POST /api/v1/issues/{key}/results (recordResultUnderOwnerLocks)", ready: readyResultHeldOnTheChecksIssue, events: []string{"issue.role_holders_changed", "result.recorded"}},
	{name: "the design gates route", route: "PUT /api/v1/issues/{key}/design-gates (putIssueDesignGates)", ready: readyDesignGates},
	{name: "the role holders route", route: "PUT /api/v2/issues/{key}/role-holder-set (putIssueRoleHoldersV2)", ready: readyRoleHolders, events: []string{"issue.role_holders_changed"}},
	{name: "the project default assignee route", route: "PUT /api/v1/projects/{key}/default-assignee (putProjectDefaultAssignee)", ready: readyProjectDefaultAssignee, events: []string{"settings.project_default_assignee.updated"}},
	{name: "the project gated steps route", route: "PUT /api/v1/projects/{key}/gated-steps (putProjectGatedSteps)", ready: readyProjectGatedSteps, events: []string{"project.updated"}},
	{name: "the project proven sessions on route", route: "PATCH /api/v2/projects/{key} of proven_sessions (patchProjectV2)", ready: readyProjectProvenSessionsOn, events: []string{"project.updated"}},
	{name: "the project proven sessions off route", route: "PATCH /api/v2/projects/{key} of proven_sessions (patchProjectV2)", ready: readyProjectProvenSessionsOff, events: []string{"project.updated"}},
	{name: "the project default repository route", route: "PATCH /api/v2/projects/{key} of default_repository (patchProjectV2)", ready: readyProjectDefaultRepository, events: []string{"project.updated"}},
	{name: "the project file upload route", route: "POST /api/v1/projects/{key}/artifacts on a file it has (storeArtifact)", ready: readyProjectFileUpload, events: []string{"artifact.version"}},
	{name: "the ask follow route", route: "PUT /api/v1/asks/{id}/followers/{session_id}", ready: readyAskFollow, events: []string{"ask.follower_added"}},
	{name: "the comment thread follow route", route: "PUT /api/v2/comments/{id}/followers/{session_id}", ready: readyThreadFollow, events: []string{"thread.follower_added"}},
	{name: "the architecture source route on a new repository", route: "PUT /api/v2/projects/{key}/architecture-sources/{owner}/{repo} (putArchitectureSourceV2)", ready: withSeparateRouteFixture(architectureSourceWindow.adds), events: []string{"settings.architecture_source.updated"}},
	{name: "the architecture source route on a repository it has", route: "PUT /api/v2/projects/{key}/architecture-sources/{owner}/{repo} (putArchitectureSourceV2)", ready: withSeparateRouteFixture(architectureSourceWindow.moves), events: []string{"settings.architecture_source.updated"}},
	{name: "the architecture source removal route", route: "DELETE /api/v2/projects/{key}/architecture-sources/{owner}/{repo} (deleteArchitectureSourceV2)", ready: withSeparateRouteFixture(architectureSourceWindow.removes), events: []string{"settings.architecture_source.updated"}},
	{name: "the spec source route on a new repository", route: "PUT /api/v2/projects/{key}/spec-sources/{owner}/{repo} (putSpecSourceV2)", ready: withSeparateRouteFixture(specSourceWindow.adds), events: []string{"settings.spec_source.updated"}},
	{name: "the spec source route on a repository it has", route: "PUT /api/v2/projects/{key}/spec-sources/{owner}/{repo} (putSpecSourceV2)", ready: withSeparateRouteFixture(specSourceWindow.moves), events: []string{"settings.spec_source.updated"}},
	{name: "the spec source removal route", route: "DELETE /api/v2/projects/{key}/spec-sources/{owner}/{repo} (deleteSpecSourceV2)", ready: withSeparateRouteFixture(specSourceWindow.removes), events: []string{"settings.spec_source.updated"}},
	{name: "the decision keep route", route: "POST /api/v1/artifacts/{id}/blocks/{block_id}/keep (WriteDecisionKeep)", ready: withSeparateRouteFixture(readyDecisionKeep), events: []string{"decision.kept"}},
}

const ownerLockParts = 5

// TestEveryRouteOnTheRouteTableWaitsForItsOwnerLockHoldingNoTransactionID1 and the tests
// after it share the rows of routeOwnerLockTable. Each holds the owner lock of each of its routes
// and requires the route to wait for it having written nothing, then to finish once the lock is
// given back (holdWriterBehindOwnerLock). Its server waits for earlier detached work before the
// next row starts.
// If this test fails because it is brittle, delete it.
func TestEveryRouteOnTheRouteTableWaitsForItsOwnerLockHoldingNoTransactionID1(t *testing.T) {
	requireRoutesWaitForTheirOwnerLock(t, 0)
}

func TestEveryRouteOnTheRouteTableWaitsForItsOwnerLockHoldingNoTransactionID2(t *testing.T) {
	requireRoutesWaitForTheirOwnerLock(t, 1)
}

func TestEveryRouteOnTheRouteTableWaitsForItsOwnerLockHoldingNoTransactionID3(t *testing.T) {
	requireRoutesWaitForTheirOwnerLock(t, 2)
}

func TestEveryRouteOnTheRouteTableWaitsForItsOwnerLockHoldingNoTransactionID4(t *testing.T) {
	requireRoutesWaitForTheirOwnerLock(t, 3)
}

func TestEveryRouteOnTheRouteTableWaitsForItsOwnerLockHoldingNoTransactionID5(t *testing.T) {
	requireRoutesWaitForTheirOwnerLock(t, 4)
}

func requireRoutesWaitForTheirOwnerLock(t *testing.T, part int) {
	t.Helper()
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	served := rig.Served
	server := &ownerLockServer{rig: rig, ItemRowFixture: testserver.ItemRowFixture{Handler: rig.Handler, Database: rig.Database, Deps: rig.Deps, Served: served}}
	for index, row := range routeOwnerLockTable {
		if index%ownerLockParts != part {
			continue
		}
		t.Run(row.name, func(t *testing.T) {
			testserver.AwaitBackgroundWrites(t, served)
			write := row.ready(t, server)
			testserver.AwaitSettledDocuments(t, write.Database)
			after := apitest.LastEventID(t, write.Database)
			apitest.HoldWriterBehindOwnerLock(t, row.route, write)
			// The message retry can append its event after the route answers.
			testserver.AwaitSettledDocuments(t, write.Database)
			if got := eventsAfter(t, write.Database, after); !slices.Equal(got, row.events) {
				t.Errorf("%s appended the events %q, want %q", row.route, got, row.events)
			}
		})
	}
}

func eventsAfter(t *testing.T, database *store.Store, after int64) []string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select type from events where id > $1 order by id`, after)
	if err != nil {
		t.Fatalf("read the route's events: %v", err)
	}
	events, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the route's events: %v", err)
	}
	return events
}

// ownerLockServer gives each row that uses the shared server a project and issue of its own.
type ownerLockServer struct {
	testserver.ItemRowFixture
	rig      *testserver.BrokerTokenRig
	projects int
}

func withSeparateRouteFixture(ready func(*testing.T, testserver.RouteFixture) apitest.LockedItemWrite) func(*testing.T, *ownerLockServer) apitest.LockedItemWrite {
	return func(t *testing.T, _ *ownerLockServer) apitest.LockedItemWrite {
		t.Helper()
		return ready(t, testserver.RouteFixture{})
	}
}

func (s *ownerLockServer) Issue(t *testing.T, title string) testserver.ItemRowFixture {
	t.Helper()
	return s.IssueWithSpec(t, title, "A spec.\n")
}

func (s *ownerLockServer) IssueWithSpec(t *testing.T, title, spec string) testserver.ItemRowFixture {
	t.Helper()
	s.projects++
	issue := apitest.CreateInteractionIssue(t, s.Handler, "LOCK"+strconv.Itoa(s.projects), title, spec)
	fixture := s.ItemRowFixture
	fixture.IssueKey, fixture.ArtifactID = issue.Key, issue.PrimaryArtifactID
	return fixture
}

// ownerLockProject is the project of fixture's issue.
func ownerLockProject(fixture testserver.ItemRowFixture) string {
	project, _, _ := strings.Cut(fixture.IssueKey, "-")
	return project
}

func readyArtifactReview(t *testing.T, base *ownerLockServer) apitest.LockedItemWrite {
	t.Helper()
	fixture := base.Issue(t, "Review")
	return fixture.RouteWrite(t, "the review it inserts",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodPost,
				"/api/v1/artifacts/"+fixture.ArtifactID+"/reviews", map[string]any{"state": "approved"}, "alice")
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusCreated {
				t.Fatalf("review the spec once the lock was released: status=%d body=%s",
					answer.Code, answer.Body.String())
			}
			if reviews := fixture.ReviewCount(t, fixture.ArtifactID); reviews != 1 {
				t.Fatalf("the spec holds %d reviews, want the one the route wrote", reviews)
			}
		})
}

func readyArtifactVersionReview(t *testing.T, base *ownerLockServer) apitest.LockedItemWrite {
	t.Helper()
	fixture := base.Issue(t, "Version review")
	apitest.WaitForArtifactVersion(t, fixture.Handler, fixture.ArtifactID, 1)
	return fixture.RouteWrite(t, "the review it inserts",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodPost,
				apitest.VersionReviewPath(fixture.ArtifactID, "1"), map[string]any{"state": "approved"}, "alice")
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusCreated {
				t.Fatalf("review version 1 of the spec once the lock was released: status=%d body=%s",
					answer.Code, answer.Body.String())
			}
			if review := apitest.DecodeBody[model.ArtifactReview](t, answer); review.Version != 1 || review.State != "approved" {
				t.Fatalf("the review = %#v, want an approval of version 1", review)
			}
			if reviews := fixture.ReviewCount(t, fixture.ArtifactID); reviews != 1 {
				t.Fatalf("the spec holds %d reviews, want the one the route wrote", reviews)
			}
		})
}

func readyPlanReview(t *testing.T, base *ownerLockServer) apitest.LockedItemWrite {
	t.Helper()
	fixture := base.Issue(t, "Plan review")
	plan := apitest.UploadDocument(t, fixture.Handler, "/api/v1/issues/"+fixture.IssueKey, "plan.md", "# Plan\n\nOne task.\n")
	return fixture.RouteWrite(t, "the plan review it inserts",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+plan.Artifact.ID+"/plan-reviews",
				map[string]any{"actor": apitest.SessionActor(), "version": plan.Version.Number})
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusCreated {
				t.Fatalf("record the plan review once the lock was released: status=%d body=%s",
					answer.Code, answer.Body.String())
			}
			if reviews := fixture.ReviewCount(t, plan.Artifact.ID); reviews != 1 {
				t.Fatalf("the plan holds %d reviews, want the one the route wrote", reviews)
			}
		})
}

func readyArtifactRename(t *testing.T, base *ownerLockServer) apitest.LockedItemWrite {
	t.Helper()
	fixture := base.Issue(t, "Rename")
	document := apitest.EmptyDocument(t, fixture.Handler, fixture.IssueKey, "Notes")
	const corrected = "Field notes"
	return fixture.RouteWrite(t, "the document's corrected title",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return apitest.CorrectTitle(t, handler, document.ID, corrected)
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusOK {
				t.Fatalf("correct the title once the lock was released: status=%d body=%s",
					answer.Code, answer.Body.String())
			}
			var name string
			if err := fixture.Database.Pool.QueryRow(context.Background(),
				`select name from artifacts where id = $1`, document.ID).Scan(&name); err != nil {
				t.Fatalf("read the document's title: %v", err)
			}
			if name != corrected {
				t.Fatalf("the document's title = %q, want %q", name, corrected)
			}
		})
}

func readyProjectDocumentRename(t *testing.T, base *ownerLockServer) apitest.LockedItemWrite {
	t.Helper()
	fixture := base.Issue(t, "Project document rename")
	document := projectDesignNotes(t, fixture, "# Design notes\n")
	const corrected = "Outbox design notes"
	write := fixture.RouteWrite(t, "the project document's corrected title",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return apitest.CorrectTitle(t, handler, document.ID, corrected)
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusOK {
				t.Fatalf("correct the project document's title: status=%d body=%s", answer.Code, answer.Body.String())
			}
			if name := apitest.DecodeBody[model.Artifact](t, answer).Name; name != corrected {
				t.Fatalf("the project document's title = %q, want %q", name, corrected)
			}
		})
	write.Owner = store.ArtifactOwner(document.ID)
	return write
}

func projectDesignNotes(t *testing.T, fixture testserver.ItemRowFixture, spec string) model.Artifact {
	t.Helper()
	document := testserver.CreateProjectDocument(t, fixture.Handler, ownerLockProject(fixture), "Design notes", spec)
	apitest.WaitForArtifactVersion(t, fixture.Handler, document.ID, 1)
	return document
}

func readyArtifactRemoval(t *testing.T, base *ownerLockServer) apitest.LockedItemWrite {
	t.Helper()
	fixture := base.Issue(t, "Removal")
	document := apitest.EmptyDocument(t, fixture.Handler, fixture.IssueKey, "Scratch")
	return fixture.RouteWrite(t, "the document it removes",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return apitest.RemoveDocument(t, handler, document.ID)
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusNoContent {
				t.Fatalf("remove the document once the lock was released: status=%d body=%s",
					answer.Code, answer.Body.String())
			}
			var left bool
			if err := fixture.Database.Pool.QueryRow(context.Background(),
				`select exists (select 1 from artifacts where id = $1)`, document.ID).Scan(&left); err != nil {
				t.Fatalf("read whether the document is left: %v", err)
			}
			if left {
				t.Fatal("the document is still there after its removal answered 204")
			}
		})
}

func readyNamedVersion(t *testing.T, base *ownerLockServer) apitest.LockedItemWrite {
	t.Helper()
	fixture := base.Issue(t, "Named version")
	return fixture.RouteWrite(t, "the named version",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+fixture.ArtifactID+"/versions",
				map[string]string{"summary": "The version the held lock delays"}, "alice")
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusCreated || !apitest.DecodeBody[model.Version](t, answer).Named {
				t.Fatalf("name the version once the lock was released: status=%d body=%s, want 201 and a named version",
					answer.Code, answer.Body.String())
			}
		})
}

func readyDocumentEdit(t *testing.T, base *ownerLockServer) apitest.LockedItemWrite {
	t.Helper()
	fixture := base.IssueWithSpec(t, "Document edit", "before\n")
	return fixture.RouteWrite(t, "the document's edit",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+fixture.ArtifactID+"/edits", map[string]any{
				"ops":   []map[string]string{{"op": "replace", "find": "before", "with": "after"}},
				"actor": apitest.SessionActor(),
			})
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusOK || apitest.DecodeBody[struct {
				Applied int `json:"applied"`
			}](t, answer).Applied != 1 {
				t.Fatalf("edit the document once the lock was released: status=%d body=%s, want 200 and one op applied",
					answer.Code, answer.Body.String())
			}
		})
}

func readyMentionRetry(t *testing.T, base *ownerLockServer) apitest.LockedItemWrite {
	t.Helper()
	return testserver.MentionRetryWrite(t, testserver.RouteFixture{}, apitest.ItemRowSessionListener(t, "steer").URL,
		"The session this mention names is sent it twice.",
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusCreated || apitest.DecodeBody[apitest.CommentDeliveryRead](t, answer).Attempt != 2 {
				t.Fatalf("retry the mention once the lock was released: status=%d body=%s, want 201 and attempt 2",
					answer.Code, answer.Body.String())
			}
		},
		func(t *testing.T, _ pgx.Tx, fixture testserver.ItemRowFixture, commentID string) {
			if attempts := fixture.RowCount(t, `select count(*) from comment_deliveries where comment_id = $1`, commentID); attempts != 1 {
				t.Fatalf("the mention holds %d attempts while this test holds its owner's lock, want its one "+
					"first attempt: the Retry committed its claim under a writer holding that owner", attempts)
			}
		})
}

func readyMessageRetry(t *testing.T, base *ownerLockServer) apitest.LockedItemWrite {
	t.Helper()
	return testserver.MessageRetryWrite(t, testserver.RouteFixture{}, apitest.ItemRowSessionListener(t, "btw").URL, "Did this ship?",
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusCreated || apitest.DecodeBody[model.MessageDelivery](t, answer).Attempt != 2 {
				t.Fatalf("retry the message once the lock was released: status=%d body=%s, want 201 and attempt 2",
					answer.Code, answer.Body.String())
			}
		},
		func(t *testing.T, _ pgx.Tx, fixture testserver.ItemRowFixture, messageID string) {
			if attempts := fixture.RowCount(t, `select count(*) from comment_deliveries where comment_id = $1`, messageID); attempts != 1 {
				t.Fatalf("the message holds %d attempts while this test holds its issue's lock, want its one "+
					"first attempt: the Retry committed its claim under a writer holding that owner", attempts)
			}
		})
}

func readyResultRecord(t *testing.T, base *ownerLockServer, heldOnTheChecksIssue bool) apitest.LockedItemWrite {
	t.Helper()
	fixture := base.Issue(t, "Result record")
	verification := apitest.UploadDocument(t, fixture.Handler, "/api/v1/issues/"+fixture.IssueKey, "verification.md", apitest.TwoChecks)
	child := apitest.DecodeBody[model.Issue](t, apitest.DispatchRequest(t, fixture.Handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": ownerLockProject(fixture), "title": "Child", "parent": fixture.IssueKey, "force": true}, "alice"))
	var reworded int
	write := fixture.RouteWrite(t, "the result it records",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return testserver.RecordResult(t, handler, child.Key, apitest.ResultBody("k1", "fail", apitest.HeadCommit, map[string]any{"failed": 2}))
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusCreated {
				t.Fatalf("record the result once the lock was released: status=%d body=%s",
					answer.Code, answer.Body.String())
			}
			if results := fixture.RowCount(t, `select count(*) from check_results where issue_key = $1`, child.Key); results != 1 {
				t.Fatalf("the child holds %d results, want the one the route recorded", results)
			}
			if recorded := apitest.DecodeBody[apitest.RecordedResult](t, answer).Result.CheckVersion; heldOnTheChecksIssue && recorded != reworded {
				t.Fatalf("the result was judged by check version %d, want %d, the version committed while it "+
					"waited on the check's issue: it read the check before that issue's owner lock", recorded, reworded)
			}
		})
	if !heldOnTheChecksIssue {
		write.Owner = store.IssueOwner(child.Key)
		return write
	}
	write.Meanwhile = func(t *testing.T, holder pgx.Tx) {
		if err := holder.QueryRow(context.Background(), `
			update document_blocks set changed_version = changed_version + 1
			where artifact_id = $1::uuid and block_id = 'k1' and type = 'check'
			returning changed_version
		`, verification.Artifact.ID).Scan(&reworded); err != nil {
			t.Fatalf("move the check's indexed version: %v", err)
		}
	}
	return write
}

func readyResultHeldOnTheRecordingIssue(t *testing.T, base *ownerLockServer) apitest.LockedItemWrite {
	return readyResultRecord(t, base, false)
}

func readyResultHeldOnTheChecksIssue(t *testing.T, base *ownerLockServer) apitest.LockedItemWrite {
	return readyResultRecord(t, base, true)
}

func readyDesignGates(t *testing.T, base *ownerLockServer) apitest.LockedItemWrite {
	t.Helper()
	fixture := base.Issue(t, "Design gates")
	return fixture.RouteWrite(t, "the issue's design gates",
		func(handler http.Handler) *httptest.ResponseRecorder {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, base.rig.DesignGatesRequest(t, fixture.IssueKey, map[string]any{
				"gates": []core.IssueDesignGateForTest{{Step: "spec", ArtifactID: fixture.ArtifactID}},
			}))
			return response
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusOK {
				t.Fatalf("publish the gates once the lock was released: status=%d body=%s",
					answer.Code, answer.Body.String())
			}
			if gates := fixture.RowCount(t, `select count(*) from design_gates where issue = $1`, fixture.IssueKey); gates != 1 {
				t.Fatalf("the issue holds %d design gates, want the one the route published", gates)
			}
		})
}

func roleHolderRouteWrite(t *testing.T, base *ownerLockServer, path string, holder func(session string) any) apitest.LockedItemWrite {
	t.Helper()
	fixture := base.Issue(t, "Role holder "+path)
	project := core.LegionProjectOfForTest(fixture.IssueKey)
	url := strings.ReplaceAll(path, "{key}", fixture.IssueKey)
	publish := func(handler http.Handler, session string) *httptest.ResponseRecorder {
		return apitest.BearerRequest(t, handler, http.MethodPut, url,
			map[string]any{"holders": []any{holder(session)}, "actor": apitest.DaemonSessionOf(project)})
	}
	if seeded := publish(fixture.Handler, "ses-a"); seeded.Code != http.StatusOK {
		t.Fatalf("seed the issue's tester: status=%d body=%s", seeded.Code, seeded.Body.String())
	}
	return fixture.RouteWrite(t, "the issue's role holders",
		func(handler http.Handler) *httptest.ResponseRecorder { return publish(handler, "ses-b") },
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusOK {
				t.Fatalf("publish the role holders once the lock was released: status=%d body=%s",
					answer.Code, answer.Body.String())
			}
			if holders := fixture.RowCount(t, `select count(*) from issue_role_session_holders where issue_key = $1`, fixture.IssueKey); holders != 1 {
				t.Fatalf("the issue holds %d role holders, want the one the route published", holders)
			}
			testserver.RequireHeldRole(t, fixture.Database, fixture.IssueKey, "ses-b", "tester")
		})
}

func readyRoleHolders(t *testing.T, base *ownerLockServer) apitest.LockedItemWrite {
	t.Helper()
	return roleHolderRouteWrite(t, base, "/api/v2/issues/{key}/role-holder-set",
		func(session string) any { return map[string]any{"role": "tester", "session": session} })
}

func readyProjectDefaultAssignee(t *testing.T, base *ownerLockServer) apitest.LockedItemWrite {
	t.Helper()
	fixture := base.Issue(t, "Default assignee")
	project := ownerLockProject(fixture)
	write := fixture.RouteWrite(t, "the project's default assignee",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/projects/"+project+"/default-assignee",
				map[string]any{"assignee": "alice"}, "alice")
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusOK {
				t.Fatalf("set the default assignee once the lock was released: status=%d body=%s",
					answer.Code, answer.Body.String())
			}
			if set := fixture.RowCount(t, `select count(*) from projects where key = $1 and default_assignee is not null`, project); set != 1 {
				t.Fatal("the project names no default assignee after the route answered 200")
			}
		})
	write.Owner = store.ProjectOwner(project)
	return write
}

func readyProjectFileUpload(t *testing.T, base *ownerLockServer) apitest.LockedItemWrite {
	t.Helper()
	fixture := testserver.RouteFixture{Options: testserver.TestServerOptions{Files: filestest.NewMemory()}}.Issue(t, "Project file upload")
	first := apitest.MultipartRequest(t, fixture.Handler, "/api/v1/projects/LOCK/artifacts", map[string]string{"name": "shot.png"},
		"shot.png", "image/png", apitest.PngBytes("first"), "alice")
	if first.Code != http.StatusCreated {
		t.Fatalf("upload the project's file: status=%d body=%s", first.Code, first.Body.String())
	}
	file := apitest.DecodeBody[apitest.UploadedArtifact](t, first).Artifact
	write := fixture.RouteWrite(t, "the file's next version",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return apitest.MultipartRequest(t, handler, "/api/v1/projects/LOCK/artifacts", map[string]string{"name": "shot.png"},
				"shot.png", "image/png", apitest.PngBytes("second"), "alice")
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusCreated {
				t.Fatalf("upload the file again once the lock was released: status=%d body=%s",
					answer.Code, answer.Body.String())
			}
			if uploaded := apitest.DecodeBody[apitest.UploadedArtifact](t, answer); uploaded.Artifact.ID != file.ID || uploaded.Version.Number != 2 {
				t.Fatalf("the upload wrote version %d of %s, want version 2 of %s",
					uploaded.Version.Number, uploaded.Artifact.ID, file.ID)
			}
		})
	write.Owner = store.ArtifactOwner(file.ID)
	return write
}

func readyAskFollow(t *testing.T, base *ownerLockServer) apitest.LockedItemWrite {
	t.Helper()
	fixture := base.Issue(t, "Ask follow")
	created := apitest.DispatchRequest(t, fixture.Handler, http.MethodPost, "/api/v1/issues/"+fixture.IssueKey+"/asks",
		map[string]any{"question": "Who follows this?"}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create the ask: status=%d body=%s", created.Code, created.Body.String())
	}
	ask := apitest.DecodeBody[model.Ask](t, created)
	return fixture.RouteWrite(t, "the ask's follower row",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/asks/"+ask.ID+"/followers/s3", nil, "alice")
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusNoContent {
				t.Fatalf("follow the ask once the lock was released: status=%d body=%s", answer.Code, answer.Body.String())
			}
			if followers := fixture.RowCount(t, `select count(*) from ask_followers where ask_id = $1 and session_id = 's3'`, ask.ID); followers != 1 {
				t.Fatalf("the ask has %d followers named s3, want the one the route added", followers)
			}
		})
}

func readyThreadFollow(t *testing.T, base *ownerLockServer) apitest.LockedItemWrite {
	t.Helper()
	fixture := base.Issue(t, "Thread follow")
	comment := apitest.CreateReferenceAPIComment(t, fixture.Handler, fixture.IssueKey, "Who follows this?").ID
	var waiting time.Time
	write := fixture.RouteWrite(t, "the thread's follower link",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/comments/"+comment+"/followers/s3", nil, "alice")
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusOK {
				t.Fatalf("follow the thread once the lock was released: status=%d body=%s", answer.Code, answer.Body.String())
			}
			if followers := fixture.RowCount(t, `select count(*) from graph_tuples where from_kind = 'comment' and from_id = $1 and kind = 'followed_by' and to_id = 's3' and asserted`, comment); followers != 1 {
				t.Fatalf("the thread has %d followers named s3, want the one the route added", followers)
			}
			var at time.Time
			if err := fixture.Database.Pool.QueryRow(t.Context(), `select at from graph_tuples where from_kind = 'comment' and from_id = $1 and kind = 'followed_by'`, comment).Scan(&at); err != nil {
				t.Fatalf("read the time of the follow: %v", err)
			}
			if at.Before(waiting) {
				t.Fatalf("the follow is of %s, and at %s it still waited for the lock: what the lock let by counts as newer", at, waiting)
			}
		})
	write.Meanwhile = func(t *testing.T, holder pgx.Tx) {
		if err := holder.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&waiting); err != nil {
			t.Fatalf("read the time while the follow waits: %v", err)
		}
	}
	return write
}

func readyProjectGatedSteps(t *testing.T, base *ownerLockServer) apitest.LockedItemWrite {
	t.Helper()
	fixture := base.Issue(t, "Gated steps")
	project := ownerLockProject(fixture)
	testserver.AwaitSettledDocuments(t, fixture.Database)
	after := apitest.LastEventID(t, fixture.Database)
	write := fixture.RouteWrite(t, "the project's gated steps",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return apitest.AgentRequest(t, handler, http.MethodPut, "/api/v1/projects/"+project+"/gated-steps",
				map[string]any{"steps": []string{"spec"}, "actor": apitest.SessionActor()}, "agent-token")
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusOK {
				t.Fatalf("publish the gated steps once the lock was released: status=%d body=%s",
					answer.Code, answer.Body.String())
			}
			if set := fixture.RowCount(t, `select count(*) from projects where key = $1 and gated_steps = array['spec']`, project); set != 1 {
				t.Fatal("the project gates nothing after the route answered 200")
			}
			apitest.RequireOnlyEvent(t, fixture.Database, after, "project.updated", store.ProjectOwner(project),
				map[string]any{"key": project, "gated_steps": []string{"spec"}})
		})
	write.Owner = store.ProjectOwner(project)
	return write
}

func readyProjectProvenSessionsOn(t *testing.T, base *ownerLockServer) apitest.LockedItemWrite {
	t.Helper()
	fixture := base.Issue(t, "Proven sessions on")
	project := ownerLockProject(fixture)
	write := fixture.RouteWrite(t, "the project's proven-sessions setting",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/projects/"+project, map[string]any{"proven_sessions": true}, "alice")
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusOK {
				t.Fatalf("turn the setting on once the lock was released: status=%d body=%s",
					answer.Code, answer.Body.String())
			}
			if on := fixture.RowCount(t, `select count(*) from projects where key = $1 and proven_sessions`, project); on != 1 {
				t.Fatal("the project's setting is off after the route answered 200")
			}
		})
	write.Owner = store.ProjectOwner(project)
	return write
}

func readyProjectProvenSessionsOff(t *testing.T, base *ownerLockServer) apitest.LockedItemWrite {
	t.Helper()
	fixture := base.Issue(t, "Proven sessions off")
	project := ownerLockProject(fixture)
	if on := apitest.DispatchRequest(t, fixture.Handler, http.MethodPatch, "/api/v2/projects/"+project, map[string]any{"proven_sessions": true}, "alice"); on.Code != http.StatusOK {
		t.Fatalf("turn the project's setting on: status=%d body=%s", on.Code, on.Body.String())
	}
	write := fixture.RouteWrite(t, "the project's proven-sessions setting",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/projects/"+project, map[string]any{"proven_sessions": false}, "alice")
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusOK {
				t.Fatalf("turn the setting off once the lock was released: status=%d body=%s",
					answer.Code, answer.Body.String())
			}
			if on := fixture.RowCount(t, `select count(*) from projects where key = $1 and proven_sessions`, project); on != 0 {
				t.Fatal("the project's setting is on after the route answered 200")
			}
		})
	write.Owner = store.ProjectOwner(project)
	return write
}

func readyProjectDefaultRepository(t *testing.T, base *ownerLockServer) apitest.LockedItemWrite {
	t.Helper()
	fixture := base.Issue(t, "Default repository")
	project := ownerLockProject(fixture)
	write := fixture.RouteWrite(t, "the project's default repository",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/projects/"+project,
				map[string]any{"default_repository": "acme/widgets"}, "alice")
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusOK {
				t.Fatalf("set the default repository once the lock was released: status=%d body=%s",
					answer.Code, answer.Body.String())
			}
			if set := fixture.RowCount(t, `select count(*) from projects where key = $1 and default_repo = 'acme/widgets'`, project); set != 1 {
				t.Fatal("the project names no default repository after the route answered 200")
			}
		})
	write.Owner = store.ProjectOwner(project)
	return write
}

// A delivery's send is settled in a transaction of its own once the listener answers, and that
// transaction takes the receipt owner's lock before it updates the attempt (settleRelayIntent,
// events.Broker.LockOwners), so it waits for a writer of that owner holding no transaction id.
// The test holds the message's send at the listener, takes the issue's owner lock while it is
// held, then lets the send answer: the settle must queue behind the lock having updated nothing,
// and record the attempt sent once the lock is given back.
//
// That settle is the relay's, made after the write has answered: the create's own answer carries
// the attempt as it stood inside its wait for the relay's outcome, so what the lock holds up is
// read on the attempt row, not on the request (dispatch://INFRA-7343).
func TestADeliverySettleWaitsForItsReceiptOwnersLockHoldingNoTransactionID(t *testing.T) {
	t.Parallel()
	entered, release := make(chan struct{}, 1), make(chan struct{})
	sessions := `[{"session_id":"s1","title":"planner","capabilities":["btw"]}]`
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			apitest.WriteSessionRecord(t, w, sessions, "s1")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(sessions))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			entered <- struct{}{}
			<-release
			_, _ = w.Write([]byte(`{"event_id":"settle-envelope","recipient":"s1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	testcleanup.Add(t, listener.Close)
	var released bool
	defer func() {
		if !released {
			close(release)
		}
	}()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL, Settle: time.Hour, Relay: true})
	issue := apitest.CreateInteractionIssue(t, handler, "LOCK", "Delivery settle", "A spec.\n")
	ctx := context.Background()

	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages",
			map[string]any{"body": "Did this ship?", "target": "session:s1", "delivery": "btw"}, "alice")
	}()
	testwait.Until(t, "the message's send to reach the listener", func() (bool, bool) {
		select {
		case <-entered:
			return true, true
		case response := <-answered:
			t.Fatalf("the message answered %d %s before its send reached the listener", response.Code, response.Body.String())
		default:
		}
		return false, false
	})
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder: %v", err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if err := store.LockOwner(ctx, holder, store.IssueOwner(issue.Key)); err != nil {
		t.Fatalf("hold the issue's owner lock: %v", err)
	}
	released = true
	close(release)
	var never chan *httptest.ResponseRecorder
	if _, _, holdingXid := storetest.AwaitOwnerLockWaiter(t, database, "the relay's settle", never); holdingXid != 0 {
		t.Fatal("the send's settle waits for the issue's owner lock with a transaction id already open: it updated " +
			"the attempt before it took that lock, under a writer holding the issue's owner")
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release the owner lock: %v", err)
	}
	response := apitest.AwaitResponse(t, answered)
	if response.Code != http.StatusCreated {
		t.Fatalf("the message once the lock was released: status=%d body=%s", response.Code, response.Body.String())
	}
	message := apitest.DecodeBody[model.Message](t, response)
	if settled := testserver.SettledMessageDelivery(t, database, message.ID, 1); settled.State != "sent" {
		t.Fatalf("the message's attempt = %#v, want it settled sent once the owner lock was given back", settled)
	}
}
