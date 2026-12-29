package api

import (
	"cmp"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type routeOwnerLockCase struct {
	name  string
	route string
	ready func(t *testing.T, base routeFixture) lockedItemWrite
}

type routeFixture struct {
	options testServerOptions
	spec    string
}

func (b routeFixture) issue(t *testing.T, title string) itemRowFixture {
	t.Helper()
	spec := b.spec
	if spec == "" {
		spec = "A spec.\n"
	}
	return newItemRowFixture(t, b.options, title, spec)
}

var routeOwnerLockTable = []routeOwnerLockCase{
	{name: "the review route", route: "POST /api/v1/artifacts/{id}/reviews (createArtifactReview)", ready: readyArtifactReview},
	{name: "the version review route", route: "POST /api/v1/artifacts/{id}/versions/{number}/reviews (createArtifactVersionReview)", ready: readyArtifactVersionReview},
	{name: "the plan review route", route: "POST /api/v1/artifacts/{id}/plan-reviews (createArtifactPlanReview)", ready: readyPlanReview},
	{name: "the title correction route", route: "PATCH /api/v1/artifacts/{id} (renameArtifact)", ready: readyArtifactRename},
	{name: "the title correction route on a project document", route: "PATCH /api/v1/artifacts/{id} on a project document (renameArtifact)", ready: readyProjectDocumentRename},
	{name: "the document removal route", route: "DELETE /api/v1/artifacts/{id} (removeArtifact)", ready: readyArtifactRemoval},
	{name: "the named version route", route: "POST /api/v1/artifacts/{id}/versions (createNamedVersion)", ready: readyNamedVersion},
	{name: "the document edit route", route: "POST /api/v1/artifacts/{id}/edits (editArtifact)", ready: readyDocumentEdit},
	{name: "the mention retry route", route: "POST /api/v1/comments/{id}/deliveries (claimCommentDeliveryAttempt)", ready: readyMentionRetry},
	{name: "the message retry route", route: "POST /api/v1/messages/{id}/deliveries (recordPendingMessageDelivery)", ready: readyMessageRetry},
	{name: "the result record route held on the recording issue", route: "POST /api/v1/issues/{key}/results (recordResultUnderOwnerLocks)", ready: readyResultHeldOnTheRecordingIssue},
	{name: "the result record route held on the check's issue", route: "POST /api/v1/issues/{key}/results (recordResultUnderOwnerLocks)", ready: readyResultHeldOnTheChecksIssue},
	{name: "the design gates route", route: "PUT /api/v1/issues/{key}/design-gates (putIssueDesignGates)", ready: readyDesignGates},
	{name: "the role holders route", route: "PUT /api/v1/issues/{key}/role-holders (putIssueRoleHolders)", ready: readyRoleHolders},
	{name: "the project default assignee route", route: "PUT /api/v1/projects/{key}/default-assignee (putProjectDefaultAssignee)", ready: readyProjectDefaultAssignee},
	{name: "the project gated steps route", route: "PUT /api/v1/projects/{key}/gated-steps (putProjectGatedSteps)", ready: readyProjectGatedSteps},
	{name: "the project proven sessions on route", route: "PUT /api/v1/projects/{key}/proven-sessions (putProjectProvenSessions)", ready: readyProjectProvenSessionsOn},
	{name: "the project proven sessions off route", route: "DELETE /api/v1/projects/{key}/proven-sessions (deleteProjectProvenSessions)", ready: readyProjectProvenSessionsOff},
	{name: "the project default repository route", route: "PUT /api/v1/projects/{key}/default-repository (putProjectDefaultRepository)", ready: readyProjectDefaultRepository},
	{name: "the project file upload route", route: "POST /api/v1/projects/{key}/artifacts on a file it has (storeArtifact)", ready: readyProjectFileUpload},
	{name: "the ask follow route", route: "PUT /api/v1/asks/{id}/followers/{session_id} (changeAskFollower)", ready: readyAskFollow},
	{name: "the architecture source route on a new repository", route: "PUT /api/v1/projects/{key}/architecture-sources/{owner}/{repo} (putArchitectureSource)", ready: architectureSourceWindow.adds},
	{name: "the architecture source route on a repository it has", route: "PUT /api/v1/projects/{key}/architecture-sources/{owner}/{repo} (putArchitectureSource)", ready: architectureSourceWindow.moves},
	{name: "the architecture source removal route", route: "DELETE /api/v1/projects/{key}/architecture-sources/{owner}/{repo} (deleteArchitectureSource)", ready: architectureSourceWindow.removes},
	{name: "the spec source route on a new repository", route: "PUT /api/v1/projects/{key}/spec-sources/{owner}/{repo} (putSpecSource)", ready: specSourceWindow.adds},
	{name: "the spec source route on a repository it has", route: "PUT /api/v1/projects/{key}/spec-sources/{owner}/{repo} (putSpecSource)", ready: specSourceWindow.moves},
	{name: "the spec source removal route", route: "DELETE /api/v1/projects/{key}/spec-sources/{owner}/{repo} (deleteSpecSource)", ready: specSourceWindow.removes},
	{name: "the decision keep route on a node", route: "POST /api/v1/artifacts/{id}/blocks/{block_id}/keep (keepDecisionNode)", ready: readyDecisionNodeKeep},
	{name: "the decision keep route on a heading", route: "POST /api/v1/artifacts/{id}/blocks/{block_id}/keep (keepDecisionHeading)", ready: readyDecisionHeadingKeep},
	{name: "the ask snooze route on an issue's ask", route: "PUT /api/v1/me/asks/{id}/snooze (putAskSnooze)", ready: readyIssueAskSnooze},
	{name: "the ask snooze route on a project document's ask", route: "PUT /api/v1/me/asks/{id}/snooze on a project document's ask (putAskSnooze)", ready: readyDocumentAskSnooze},
	{name: "the ask un-snooze route on an issue's ask", route: "DELETE /api/v1/me/asks/{id}/snooze (deleteAskSnooze)", ready: readyIssueAskUnsnooze},
	{name: "the ask un-snooze route on a project document's ask", route: "DELETE /api/v1/me/asks/{id}/snooze on a project document's ask (deleteAskSnooze)", ready: readyDocumentAskUnsnooze},
}

// TestEveryRouteOnTheRouteTableWaitsForItsOwnerLockHoldingNoTransactionID holds the owner lock
// of each route of routeOwnerLockTable and requires the route to wait for it having written
// nothing, then to finish once the lock is given back (holdWriterBehindOwnerLock).
// If this test fails because it is brittle, delete it.
func TestEveryRouteOnTheRouteTableWaitsForItsOwnerLockHoldingNoTransactionID(t *testing.T) {
	t.Parallel()
	for _, row := range routeOwnerLockTable {
		t.Run(row.name, func(t *testing.T) { holdWriterBehindOwnerLock(t, row.route, row.ready(t, routeFixture{})) })
	}
}

func readyArtifactReview(t *testing.T, base routeFixture) lockedItemWrite {
	t.Helper()
	fixture := base.issue(t, "Review")
	return fixture.routeWrite(t, "the review it inserts",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodPost,
				"/api/v1/artifacts/"+fixture.artifactID+"/reviews", map[string]any{"state": "approved"}, "alice")
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusCreated {
				t.Fatalf("review the spec once the lock was released: status=%d body=%s",
					answer.Code, answer.Body.String())
			}
			if reviews := fixture.reviewCount(t, fixture.artifactID); reviews != 1 {
				t.Fatalf("the spec holds %d reviews, want the one the route wrote", reviews)
			}
		})
}

func readyArtifactVersionReview(t *testing.T, base routeFixture) lockedItemWrite {
	t.Helper()
	fixture := base.issue(t, "Version review")
	waitForArtifactVersion(t, fixture.handler, fixture.artifactID, 1)
	return fixture.routeWrite(t, "the review it inserts",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodPost,
				versionReviewPath(fixture.artifactID, "1"), map[string]any{"state": "approved"}, "alice")
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusCreated {
				t.Fatalf("review version 1 of the spec once the lock was released: status=%d body=%s",
					answer.Code, answer.Body.String())
			}
			if review := decodeBody[model.ArtifactReview](t, answer); review.Version != 1 || review.State != "approved" {
				t.Fatalf("the review = %#v, want an approval of version 1", review)
			}
			if reviews := fixture.reviewCount(t, fixture.artifactID); reviews != 1 {
				t.Fatalf("the spec holds %d reviews, want the one the route wrote", reviews)
			}
		})
}

func readyPlanReview(t *testing.T, base routeFixture) lockedItemWrite {
	t.Helper()
	fixture := base.issue(t, "Plan review")
	plan := uploadDocument(t, fixture.handler, "/api/v1/issues/"+fixture.issueKey, "plan.md", "# Plan\n\nOne task.\n")
	return fixture.routeWrite(t, "the plan review it inserts",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+plan.Artifact.ID+"/plan-reviews",
				map[string]any{"actor": sessionActor(), "version": plan.Version.Number})
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusCreated {
				t.Fatalf("record the plan review once the lock was released: status=%d body=%s",
					answer.Code, answer.Body.String())
			}
			if reviews := fixture.reviewCount(t, plan.Artifact.ID); reviews != 1 {
				t.Fatalf("the plan holds %d reviews, want the one the route wrote", reviews)
			}
		})
}

func readyArtifactRename(t *testing.T, base routeFixture) lockedItemWrite {
	t.Helper()
	fixture := base.issue(t, "Rename")
	document := emptyDocument(t, fixture.handler, fixture.issueKey, "Notes")
	const corrected = "Field notes"
	return fixture.routeWrite(t, "the document's corrected title",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return correctTitle(t, handler, document.ID, corrected)
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusOK {
				t.Fatalf("correct the title once the lock was released: status=%d body=%s",
					answer.Code, answer.Body.String())
			}
			var name string
			if err := fixture.database.Pool.QueryRow(context.Background(),
				`select name from artifacts where id = $1`, document.ID).Scan(&name); err != nil {
				t.Fatalf("read the document's title: %v", err)
			}
			if name != corrected {
				t.Fatalf("the document's title = %q, want %q", name, corrected)
			}
		})
}

func readyProjectDocumentRename(t *testing.T, base routeFixture) lockedItemWrite {
	t.Helper()
	fixture := base.issue(t, "Project document rename")
	document := projectDesignNotes(t, fixture, cmp.Or(base.spec, "# Design notes\n"))
	const corrected = "Outbox design notes"
	write := fixture.routeWrite(t, "the project document's corrected title",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return correctTitle(t, handler, document.ID, corrected)
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusOK {
				t.Fatalf("correct the project document's title: status=%d body=%s", answer.Code, answer.Body.String())
			}
			if name := decodeBody[model.Artifact](t, answer).Name; name != corrected {
				t.Fatalf("the project document's title = %q, want %q", name, corrected)
			}
		})
	write.owner = store.ArtifactOwner(document.ID)
	return write
}

func projectDesignNotes(t *testing.T, fixture itemRowFixture, spec string) model.Artifact {
	t.Helper()
	document := createProjectDocument(t, fixture.handler, "LOCK", "Design notes", spec)
	waitForArtifactVersion(t, fixture.handler, document.ID, 1)
	return document
}

func readyArtifactRemoval(t *testing.T, base routeFixture) lockedItemWrite {
	t.Helper()
	fixture := base.issue(t, "Removal")
	document := emptyDocument(t, fixture.handler, fixture.issueKey, "Scratch")
	return fixture.routeWrite(t, "the document it removes",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return removeDocument(t, handler, document.ID)
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusNoContent {
				t.Fatalf("remove the document once the lock was released: status=%d body=%s",
					answer.Code, answer.Body.String())
			}
			var left bool
			if err := fixture.database.Pool.QueryRow(context.Background(),
				`select exists (select 1 from artifacts where id = $1)`, document.ID).Scan(&left); err != nil {
				t.Fatalf("read whether the document is left: %v", err)
			}
			if left {
				t.Fatal("the document is still there after its removal answered 204")
			}
		})
}

func readyNamedVersion(t *testing.T, base routeFixture) lockedItemWrite {
	t.Helper()
	fixture := base.issue(t, "Named version")
	return fixture.routeWrite(t, "the named version",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+fixture.artifactID+"/versions",
				map[string]string{"summary": "The version the held lock delays"}, "alice")
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusCreated || !decodeBody[model.Version](t, answer).Named {
				t.Fatalf("name the version once the lock was released: status=%d body=%s, want 201 and a named version",
					answer.Code, answer.Body.String())
			}
		})
}

func readyDocumentEdit(t *testing.T, base routeFixture) lockedItemWrite {
	t.Helper()
	fixture := newItemRowFixture(t, base.options, "Document edit", "before\n")
	return fixture.routeWrite(t, "the document's edit",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+fixture.artifactID+"/edits", map[string]any{
				"ops":   []map[string]string{{"op": "replace", "find": "before", "with": "after"}},
				"actor": sessionActor(),
			})
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusOK || decodeBody[struct {
				Applied int `json:"applied"`
			}](t, answer).Applied != 1 {
				t.Fatalf("edit the document once the lock was released: status=%d body=%s, want 200 and one op applied",
					answer.Code, answer.Body.String())
			}
		})
}

func readyMentionRetry(t *testing.T, base routeFixture) lockedItemWrite {
	t.Helper()
	return mentionRetryWrite(t, base, itemRowSessionListener(t, "steer").URL,
		"The session this mention names is sent it twice.",
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusCreated || decodeBody[commentDeliveryRead](t, answer).Attempt != 2 {
				t.Fatalf("retry the mention once the lock was released: status=%d body=%s, want 201 and attempt 2",
					answer.Code, answer.Body.String())
			}
		},
		func(t *testing.T, _ pgx.Tx, fixture itemRowFixture, commentID string) {
			if attempts := fixture.rowCount(t, `select count(*) from comment_deliveries where comment_id = $1`, commentID); attempts != 1 {
				t.Fatalf("the mention holds %d attempts while this test holds its owner's lock, want its one "+
					"first attempt: the Retry committed its claim under a writer holding that owner", attempts)
			}
		})
}

func mentionRetryWrite(
	t *testing.T,
	base routeFixture,
	listenerURL, body string,
	answered func(t *testing.T, answer *httptest.ResponseRecorder),
	meanwhile func(t *testing.T, holder pgx.Tx, fixture itemRowFixture, commentID string),
) lockedItemWrite {
	t.Helper()
	base.options.envoyURL = listenerURL
	fixture := base.issue(t, "Mention retry")
	comment := decodeMentionedComment(t, postMentionedComment(t, fixture.handler, fixture.issueKey, map[string]any{
		"body":     body,
		"mentions": []map[string]any{{"target": "session:s1"}},
	}))
	if !base.options.relay {
		relaySeededIntents(t, fixture.served, fixture.database, comment.ID)
	}
	settledCommentDeliveries(t, fixture.database, comment.ID)
	write := fixture.routeWrite(t, "the delivery attempt it claims",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/deliveries",
				map[string]any{"delivery": "steer"}, "alice")
		},
		answered)
	write.meanwhile = func(t *testing.T, holder pgx.Tx) { meanwhile(t, holder, fixture, comment.ID) }
	return write
}

func readyMessageRetry(t *testing.T, base routeFixture) lockedItemWrite {
	t.Helper()
	return messageRetryWrite(t, base, itemRowSessionListener(t, "btw").URL, "Did this ship?",
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusCreated || decodeBody[model.MessageDelivery](t, answer).Attempt != 2 {
				t.Fatalf("retry the message once the lock was released: status=%d body=%s, want 201 and attempt 2",
					answer.Code, answer.Body.String())
			}
		},
		func(t *testing.T, _ pgx.Tx, fixture itemRowFixture, messageID string) {
			if attempts := fixture.rowCount(t, `select count(*) from message_deliveries where message_id = $1`, messageID); attempts != 1 {
				t.Fatalf("the message holds %d attempts while this test holds its issue's lock, want its one "+
					"first attempt: the Retry committed its claim under a writer holding that owner", attempts)
			}
		})
}

func messageRetryWrite(
	t *testing.T,
	base routeFixture,
	listenerURL, body string,
	answered func(t *testing.T, answer *httptest.ResponseRecorder),
	meanwhile func(t *testing.T, holder pgx.Tx, fixture itemRowFixture, messageID string),
) lockedItemWrite {
	t.Helper()
	base.options.envoyURL, base.options.relay = listenerURL, true
	fixture := base.issue(t, "Message retry")
	message := createIssueMessage(t, fixture.handler, fixture.issueKey, map[string]any{
		"body": body, "target": "session:s1", "delivery": "btw",
	}, "alice")
	if len(message.Deliveries) != 1 || message.Deliveries[0].State != "sent" {
		t.Fatalf("the message this row retries = %#v, want one attempt sent to the listener's session",
			message.Deliveries)
	}
	write := fixture.routeWrite(t, "the delivery attempt it claims",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodPost, "/api/v1/messages/"+message.ID+"/deliveries",
				map[string]any{"delivery": "btw"}, "alice")
		},
		answered)
	write.meanwhile = func(t *testing.T, holder pgx.Tx) { meanwhile(t, holder, fixture, message.ID) }
	return write
}

func readyResultRecord(t *testing.T, base routeFixture, heldOnTheChecksIssue bool) lockedItemWrite {
	t.Helper()
	fixture := base.issue(t, "Result record")
	verification := uploadDocument(t, fixture.handler, "/api/v1/issues/"+fixture.issueKey, "verification.md", twoChecks)
	child := decodeBody[model.Issue](t, dispatchRequest(t, fixture.handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "LOCK", "title": "Child", "parent": fixture.issueKey, "force": true}, "alice"))
	var reworded int
	write := fixture.routeWrite(t, "the result it records",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return recordResult(t, handler, child.Key, resultBody("k1", "fail", headCommit, map[string]any{"failed": 2}))
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusCreated {
				t.Fatalf("record the result once the lock was released: status=%d body=%s",
					answer.Code, answer.Body.String())
			}
			if results := fixture.rowCount(t, `select count(*) from check_results where issue_key = $1`, child.Key); results != 1 {
				t.Fatalf("the child holds %d results, want the one the route recorded", results)
			}
			if recorded := decodeBody[recordedResult](t, answer).Result.CheckVersion; heldOnTheChecksIssue && recorded != reworded {
				t.Fatalf("the result was judged by check version %d, want %d, the version committed while it "+
					"waited on the check's issue: it read the check before that issue's owner lock", recorded, reworded)
			}
		})
	if !heldOnTheChecksIssue {
		write.owner = store.IssueOwner(child.Key)
		return write
	}
	write.meanwhile = func(t *testing.T, holder pgx.Tx) {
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

func readyResultHeldOnTheRecordingIssue(t *testing.T, base routeFixture) lockedItemWrite {
	return readyResultRecord(t, base, false)
}

func readyResultHeldOnTheChecksIssue(t *testing.T, base routeFixture) lockedItemWrite {
	return readyResultRecord(t, base, true)
}

func readyDesignGates(t *testing.T, base routeFixture) lockedItemWrite {
	t.Helper()
	fixture := base.issue(t, "Design gates")
	return fixture.routeWrite(t, "the issue's design gates",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return publishDesignGatesResponse(t, handler, fixture.issueKey, map[string]any{
				"gates": []issueDesignGate{{Step: "spec", ArtifactID: fixture.artifactID}}, "actor": sessionActor(),
			})
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusOK {
				t.Fatalf("publish the gates once the lock was released: status=%d body=%s",
					answer.Code, answer.Body.String())
			}
			if gates := fixture.rowCount(t, `select count(*) from design_gates where issue = $1`, fixture.issueKey); gates != 1 {
				t.Fatalf("the issue holds %d design gates, want the one the route published", gates)
			}
		})
}

func roleHolderRouteWrite(t *testing.T, base routeFixture, path string, holder func(session string) any) lockedItemWrite {
	t.Helper()
	fixture := base.issue(t, "Role holder "+path)
	project := legionProjectOf(fixture.issueKey)
	url := strings.ReplaceAll(path, "{key}", fixture.issueKey)
	publish := func(handler http.Handler, session string) *httptest.ResponseRecorder {
		return bearerRequest(t, handler, http.MethodPut, url,
			map[string]any{"holders": []any{holder(session)}, "actor": daemonSessionOf(project)})
	}
	if seeded := publish(fixture.handler, "ses-a"); seeded.Code != http.StatusOK {
		t.Fatalf("seed the issue's tester: status=%d body=%s", seeded.Code, seeded.Body.String())
	}
	return fixture.routeWrite(t, "the issue's role holders",
		func(handler http.Handler) *httptest.ResponseRecorder { return publish(handler, "ses-b") },
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusOK {
				t.Fatalf("publish the role holders once the lock was released: status=%d body=%s",
					answer.Code, answer.Body.String())
			}
			if holders := fixture.rowCount(t, `select count(*) from issue_role_holders where issue_key = $1`, fixture.issueKey); holders != 1 {
				t.Fatalf("the issue holds %d role holders, want the one the route published", holders)
			}
			requireHeldRole(t, fixture.database, fixture.issueKey, "ses-b", "tester")
		})
}

func readyRoleHolders(t *testing.T, base routeFixture) lockedItemWrite {
	t.Helper()
	return roleHolderRouteWrite(t, base, "/api/v1/issues/{key}/role-holders",
		func(session string) any { return map[string]any{"role": "tester", "session": session} })
}

func readyProjectDefaultAssignee(t *testing.T, base routeFixture) lockedItemWrite {
	t.Helper()
	fixture := base.issue(t, "Default assignee")
	write := fixture.routeWrite(t, "the project's default assignee",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodPut, "/api/v1/projects/LOCK/default-assignee",
				map[string]any{"assignee": "alice"}, "alice")
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusOK {
				t.Fatalf("set the default assignee once the lock was released: status=%d body=%s",
					answer.Code, answer.Body.String())
			}
			if set := fixture.rowCount(t, `select count(*) from projects where key = $1 and default_assignee is not null`, "LOCK"); set != 1 {
				t.Fatal("the project names no default assignee after the route answered 200")
			}
		})
	write.owner = store.ProjectOwner("LOCK")
	return write
}

func readyProjectFileUpload(t *testing.T, base routeFixture) lockedItemWrite {
	t.Helper()
	base.options.files = filestest.NewMemory()
	fixture := base.issue(t, "Project file upload")
	first := multipartRequest(t, fixture.handler, "/api/v1/projects/LOCK/artifacts", map[string]string{"name": "shot.png"},
		"shot.png", "image/png", pngBytes("first"), "alice")
	if first.Code != http.StatusCreated {
		t.Fatalf("upload the project's file: status=%d body=%s", first.Code, first.Body.String())
	}
	file := decodeBody[uploadedArtifact](t, first).Artifact
	write := fixture.routeWrite(t, "the file's next version",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return multipartRequest(t, handler, "/api/v1/projects/LOCK/artifacts", map[string]string{"name": "shot.png"},
				"shot.png", "image/png", pngBytes("second"), "alice")
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusCreated {
				t.Fatalf("upload the file again once the lock was released: status=%d body=%s",
					answer.Code, answer.Body.String())
			}
			if uploaded := decodeBody[uploadedArtifact](t, answer); uploaded.Artifact.ID != file.ID || uploaded.Version.Number != 2 {
				t.Fatalf("the upload wrote version %d of %s, want version 2 of %s",
					uploaded.Version.Number, uploaded.Artifact.ID, file.ID)
			}
		})
	write.owner = store.ArtifactOwner(file.ID)
	return write
}

func readyAskFollow(t *testing.T, base routeFixture) lockedItemWrite {
	t.Helper()
	fixture := base.issue(t, "Ask follow")
	created := dispatchRequest(t, fixture.handler, http.MethodPost, "/api/v1/issues/"+fixture.issueKey+"/asks",
		map[string]any{"question": "Who follows this?"}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create the ask: status=%d body=%s", created.Code, created.Body.String())
	}
	ask := decodeBody[model.Ask](t, created)
	return fixture.routeWrite(t, "the ask's follower row",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodPut, "/api/v1/asks/"+ask.ID+"/followers/s3", nil, "alice")
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusNoContent {
				t.Fatalf("follow the ask once the lock was released: status=%d body=%s", answer.Code, answer.Body.String())
			}
			if followers := fixture.rowCount(t, `select count(*) from ask_followers where ask_id = $1 and session_id = 's3'`, ask.ID); followers != 1 {
				t.Fatalf("the ask has %d followers named s3, want the one the route added", followers)
			}
		})
}

func readyProjectGatedSteps(t *testing.T, base routeFixture) lockedItemWrite {
	t.Helper()
	fixture := base.issue(t, "Gated steps")
	awaitSettledDocuments(t, fixture.database)
	after := lastEventID(t, fixture.database)
	write := fixture.routeWrite(t, "the project's gated steps",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return agentRequest(t, handler, http.MethodPut, "/api/v1/projects/LOCK/gated-steps",
				map[string]any{"steps": []string{"spec"}, "actor": sessionActor()}, "agent-token")
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusOK {
				t.Fatalf("publish the gated steps once the lock was released: status=%d body=%s",
					answer.Code, answer.Body.String())
			}
			if set := fixture.rowCount(t, `select count(*) from projects where key = $1 and gated_steps = array['spec']`, "LOCK"); set != 1 {
				t.Fatal("the project gates nothing after the route answered 200")
			}
			requireOnlyEvent(t, fixture.database, after, "project.updated", store.ProjectOwner("LOCK"),
				map[string]any{"key": "LOCK", "gated_steps": []string{"spec"}})
		})
	write.owner = store.ProjectOwner("LOCK")
	return write
}

func readyProjectProvenSessionsOn(t *testing.T, base routeFixture) lockedItemWrite {
	t.Helper()
	fixture := base.issue(t, "Proven sessions on")
	write := fixture.routeWrite(t, "the project's proven-sessions setting",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodPut, "/api/v1/projects/LOCK/proven-sessions", nil, "alice")
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusOK {
				t.Fatalf("turn the setting on once the lock was released: status=%d body=%s",
					answer.Code, answer.Body.String())
			}
			if on := fixture.rowCount(t, `select count(*) from projects where key = $1 and proven_sessions`, "LOCK"); on != 1 {
				t.Fatal("the project's setting is off after the route answered 200")
			}
		})
	write.owner = store.ProjectOwner("LOCK")
	return write
}

func readyProjectProvenSessionsOff(t *testing.T, base routeFixture) lockedItemWrite {
	t.Helper()
	fixture := base.issue(t, "Proven sessions off")
	if on := dispatchRequest(t, fixture.handler, http.MethodPut, "/api/v1/projects/LOCK/proven-sessions", nil, "alice"); on.Code != http.StatusOK {
		t.Fatalf("turn the project's setting on: status=%d body=%s", on.Code, on.Body.String())
	}
	write := fixture.routeWrite(t, "the project's proven-sessions setting",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodDelete, "/api/v1/projects/LOCK/proven-sessions", nil, "alice")
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusOK {
				t.Fatalf("turn the setting off once the lock was released: status=%d body=%s",
					answer.Code, answer.Body.String())
			}
			if on := fixture.rowCount(t, `select count(*) from projects where key = $1 and proven_sessions`, "LOCK"); on != 0 {
				t.Fatal("the project's setting is on after the route answered 200")
			}
		})
	write.owner = store.ProjectOwner("LOCK")
	return write
}

func readyProjectDefaultRepository(t *testing.T, base routeFixture) lockedItemWrite {
	t.Helper()
	fixture := base.issue(t, "Default repository")
	write := fixture.routeWrite(t, "the project's default repository",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodPut, "/api/v1/projects/LOCK/default-repository",
				map[string]any{"repo": "acme/widgets"}, "alice")
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusOK {
				t.Fatalf("set the default repository once the lock was released: status=%d body=%s",
					answer.Code, answer.Body.String())
			}
			if set := fixture.rowCount(t, `select count(*) from projects where key = $1 and default_repo = 'acme/widgets'`, "LOCK"); set != 1 {
				t.Fatal("the project names no default repository after the route answered 200")
			}
		})
	write.owner = store.ProjectOwner("LOCK")
	return write
}

func (f itemRowFixture) rowCount(t *testing.T, query string, arg any) int {
	t.Helper()
	var count int
	if err := f.database.Pool.QueryRow(context.Background(), query, arg).Scan(&count); err != nil {
		t.Fatalf("count: %v", err)
	}
	return count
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
			writeSessionRecord(t, w, sessions, "s1")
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
	handler, database, _ := newTestServer(t, testServerOptions{envoyURL: listener.URL, settle: time.Hour, relay: true})
	issue := createInteractionIssue(t, handler, "LOCK", "Delivery settle", "A spec.\n")
	ctx := context.Background()

	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages",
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
	response := awaitResponse(t, answered)
	if response.Code != http.StatusCreated {
		t.Fatalf("the message once the lock was released: status=%d body=%s", response.Code, response.Body.String())
	}
	message := decodeBody[model.Message](t, response)
	if settled := settledMessageDelivery(t, database, message.ID, 1); settled.State != "sent" {
		t.Fatalf("the message's attempt = %#v, want it settled sent once the owner lock was given back", settled)
	}
}

func (f itemRowFixture) reviewCount(t *testing.T, artifactID string) int {
	t.Helper()
	var count int
	if err := f.database.Pool.QueryRow(context.Background(),
		`select count(*) from artifact_reviews where artifact_id = $1`, artifactID).Scan(&count); err != nil {
		t.Fatalf("count the document's reviews: %v", err)
	}
	return count
}
