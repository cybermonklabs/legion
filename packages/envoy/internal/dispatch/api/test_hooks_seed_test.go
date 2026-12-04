//go:build testhooks

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// postSeedHook posts body to a test seed hook path under the deployment's shared agent bearer, as
// the browser harness sends every database-level test hook.
func postSeedHook(t *testing.T, handler http.Handler, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return bearerRequest(t, handler, http.MethodPost, path, body)
}

// requireHookOK fails t unless response is 200 {"ok":true}.
func requireHookOK(t *testing.T, what string, response *httptest.ResponseRecorder) {
	t.Helper()
	if response.Code != http.StatusOK || strings.TrimSpace(response.Body.String()) != `{"ok":true}` {
		t.Fatalf("%s: status=%d body=%s, want 200 {\"ok\":true}", what, response.Code, response.Body.String())
	}
}

// requireHookWrote fails t unless response is 200 with "ok":true, whatever else a typed answer
// carries beside it.
func requireHookWrote(t *testing.T, what string, response *httptest.ResponseRecorder) {
	t.Helper()
	if answer := requireHookAnswer[testHookOK](t, what, response); !answer.OK {
		t.Fatalf("%s: answered %s, want ok", what, response.Body.String())
	}
}

// requireHookInvalidJSON fails t unless response is 400 INVALID_JSON.
func requireHookInvalidJSON(t *testing.T, what string, response *httptest.ResponseRecorder) {
	t.Helper()
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"INVALID_JSON"`) {
		t.Fatalf("%s: status=%d body=%s, want 400 INVALID_JSON", what, response.Code, response.Body.String())
	}
}

// requireHookAnswer fails t unless response is 200, and decodes its body as T.
func requireHookAnswer[T any](t *testing.T, what string, response *httptest.ResponseRecorder) T {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("%s: status=%d body=%s, want 200", what, response.Code, response.Body.String())
	}
	return decodeBody[T](t, response)
}

// requireHookRefusal fails t unless response is status with code.
func requireHookRefusal(t *testing.T, what string, response *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if response.Code != status || responseCode(t, response) != code {
		t.Fatalf("%s: status=%d body=%s, want %d %s", what, response.Code, response.Body.String(), status, code)
	}
}

// readTestStateHook is GET /api/v1/_test/state with query under the deployment's shared agent
// bearer, as the browser harness sends it.
func readTestStateHook(t *testing.T, handler http.Handler, query string) *httptest.ResponseRecorder {
	t.Helper()
	return dispatchRequestBearer(t, handler, "/api/v1/_test/state?"+query)
}

// decisionBlockBody is a body holding a decision block, which every product write of a text
// refuses (400 DECISION_BLOCK_IN_BODY).
const decisionBlockBody = ":::ask{urgency=\"high\"}\nWhich one?\n\n- A: first\n- B: second\n:::\n"

// TestSeedAndControlHooks exercises each seed and control test hook route and each kind it accepts,
// reading the written state back through a product route (or the state hook where no product route
// reads it), and asserts each POST hook refuses an undeclared JSON member with 400 INVALID_JSON.
func TestSeedAndControlHooks(t *testing.T) {
	t.Parallel()

	t.Run("seed_timestamps", func(t *testing.T) {
		t.Parallel()

		t.Run("event", func(t *testing.T) {
			t.Parallel()
			handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{testHooks: true})
			issue := createInteractionIssue(t, handler, "TIME", "Event timestamp", "# Spec\n")
			before := decodeBody[[]model.Event](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/events", nil, "alice"))
			if len(before) == 0 {
				t.Fatal("new issue wrote no event")
			}
			const want = "2026-01-02T03:04:05.123456Z"
			requireHookOK(t, "POST /api/v1/_test/seed/timestamps (event)", postSeedHook(t, handler, "/api/v1/_test/seed/timestamps", map[string]any{
				"event": map[string]any{"id": before[0].ID, "created_at": want},
			}))
			after := decodeBody[[]model.Event](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/events", nil, "alice"))
			var got time.Time
			for _, ev := range after {
				if ev.ID == before[0].ID {
					got = ev.CreatedAt
					break
				}
			}
			wantTime, err := time.Parse(time.RFC3339Nano, want)
			if err != nil {
				t.Fatalf("parse want: %v", err)
			}
			if !got.Equal(wantTime) {
				t.Fatalf("event %d created_at = %s, want %s", before[0].ID, got.Format(time.RFC3339Nano), want)
			}
		})

		t.Run("issue", func(t *testing.T) {
			t.Parallel()
			handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{testHooks: true})
			issue := createInteractionIssue(t, handler, "TIME", "Issue backdate", "# Spec\n")
			createdPriority := dispatchRequest(t, handler, http.MethodPost, "/api/v1/priorities", map[string]any{
				"owner": "alice", "title": "Backdate check",
			}, "alice")
			if createdPriority.Code != http.StatusCreated {
				t.Fatalf("create priority: status=%d body=%s", createdPriority.Code, createdPriority.Body.String())
			}
			priority := decodeBody[model.Priority](t, createdPriority)
			if patched := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{
				"advances": []string{priority.ID}, "status": "in_progress",
			}, "alice"); patched.Code != http.StatusOK {
				t.Fatalf("patch issue: status=%d body=%s", patched.Code, patched.Body.String())
			}
			beforeIssue := decodeBody[model.Issue](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key, nil, "alice"))
			beforeEvents := decodeBody[[]model.Event](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/events", nil, "alice"))
			beforePriorities := decodeBody[model.Priorities](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/priorities", nil, "alice"))
			if len(beforePriorities.Priorities) != 1 || beforePriorities.Priorities[0].Work.NewestEventAt == nil {
				t.Fatalf("priorities before backdate = %+v, want one priority with newest_event_at", beforePriorities.Priorities)
			}
			beforeNewest := *beforePriorities.Priorities[0].Work.NewestEventAt

			requireHookOK(t, "POST /api/v1/_test/seed/timestamps (issue)", postSeedHook(t, handler, "/api/v1/_test/seed/timestamps", map[string]any{
				"issue": map[string]any{"key": issue.Key, "interval": "2 hours"},
			}))

			afterIssue := decodeBody[model.Issue](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key, nil, "alice"))
			afterEvents := decodeBody[[]model.Event](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/events", nil, "alice"))
			afterPriorities := decodeBody[model.Priorities](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/priorities", nil, "alice"))

			if diff := beforeIssue.CreatedAt.Sub(afterIssue.CreatedAt); diff != 2*time.Hour {
				t.Errorf("issue created_at moved by %s, want 2h", diff)
			}
			if diff := beforeIssue.UpdatedAt.Sub(afterIssue.UpdatedAt); diff != 2*time.Hour {
				t.Errorf("issue updated_at moved by %s, want 2h", diff)
			}
			if len(afterEvents) != len(beforeEvents) || len(afterEvents) == 0 {
				t.Fatalf("events count = %d, want %d", len(afterEvents), len(beforeEvents))
			}
			for i := range beforeEvents {
				if diff := beforeEvents[i].CreatedAt.Sub(afterEvents[i].CreatedAt); diff != 2*time.Hour {
					t.Errorf("event %d created_at moved by %s, want 2h", beforeEvents[i].ID, diff)
				}
			}
			if len(afterPriorities.Priorities) != 1 || afterPriorities.Priorities[0].Work.NewestEventAt == nil {
				t.Fatalf("priorities after backdate = %+v, want one priority with newest_event_at", afterPriorities.Priorities)
			}
			if diff := beforeNewest.Sub(*afterPriorities.Priorities[0].Work.NewestEventAt); diff != 2*time.Hour {
				t.Errorf("priority newest_event_at (issues.last_event_at) moved by %s, want 2h", diff)
			}
		})

		t.Run("comment_created_at_and_back_by", func(t *testing.T) {
			t.Parallel()
			handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{testHooks: true})
			issue := createInteractionIssue(t, handler, "TIME", "Comment timestamps", "# Spec\n")
			first := decodeBody[model.Comment](t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{"body": "Exact stamp"}, "alice"))
			second := decodeBody[model.Comment](t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{"body": "Relative stamp"}, "alice"))

			const want = "2026-10-02T00:00:01.123456Z"
			requireHookOK(t, "POST /api/v1/_test/seed/timestamps (comment created_at)", postSeedHook(t, handler, "/api/v1/_test/seed/timestamps", map[string]any{
				"comment": map[string]any{"id": first.ID, "created_at": want},
			}))
			requireHookOK(t, "POST /api/v2/_test/seed/timestamps (comment back_by)", postSeedHook(t, handler, "/api/v2/_test/seed/timestamps", map[string]any{
				"comment": map[string]any{"id": second.ID, "back_by": "10 days"},
			}))

			comments := decodeBody[[]shapedComment](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/comments", nil, "alice"))
			byID := map[string]time.Time{}
			for _, c := range comments {
				byID[c.ID] = c.CreatedAt
			}
			wantTime, _ := time.Parse(time.RFC3339Nano, want)
			if !byID[first.ID].Equal(wantTime) {
				t.Errorf("first comment created_at = %s, want %s", byID[first.ID].Format(time.RFC3339Nano), want)
			}
			if age := time.Since(byID[second.ID]); age < 9*24*time.Hour || age > 11*24*time.Hour {
				t.Errorf("second comment age = %s, want ~10 days", age)
			}
		})

		t.Run("message", func(t *testing.T) {
			t.Parallel()
			handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{testHooks: true})
			issue := createInteractionIssue(t, handler, "TIME", "Message timestamp", "# Spec\n")
			msg := createIssueMessage(t, handler, issue.Key, map[string]any{"body": "Backdated message"}, "alice")

			const want = "2026-10-02T00:00:01.1235Z"
			requireHookOK(t, "POST /api/v1/_test/seed/timestamps (message)", postSeedHook(t, handler, "/api/v1/_test/seed/timestamps", map[string]any{
				"message": map[string]any{"id": msg.ID, "created_at": want},
			}))

			messages := decodeBody[[]messageRead](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/messages", nil, "alice"))
			wantTime, _ := time.Parse(time.RFC3339Nano, want)
			if len(messages) != 1 || !messages[0].Message.CreatedAt.Equal(wantTime) {
				t.Fatalf("messages = %+v, want one message at %s", messages, want)
			}
		})

		t.Run("ask", func(t *testing.T) {
			t.Parallel()
			handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{testHooks: true})
			issue := createInteractionIssue(t, handler, "TIME", "Ask timestamp", "# Spec\n")
			askID := createIssueAsk(t, handler, issue.Key, "When was this asked?")

			requireHookOK(t, "POST /api/v1/_test/seed/timestamps (ask)", postSeedHook(t, handler, "/api/v1/_test/seed/timestamps", map[string]any{
				"ask": map[string]any{"id": askID, "back_by": "23 hours"},
			}))

			got := decodeBody[askRead](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/"+askID, nil, "alice"))
			if age := time.Since(got.Ask.CreatedAt); age < 22*time.Hour || age > 24*time.Hour {
				t.Fatalf("ask age = %s, want ~23h", age)
			}
		})

		t.Run("handoff", func(t *testing.T) {
			t.Parallel()
			handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{testHooks: true})
			issue := createInteractionIssue(t, handler, "TIME", "Handoff timestamp", "# Spec\n")
			created := postHandoff(t, handler, issue.Key, "plan", `{"summary":"Planned"}`)
			if created.Code != http.StatusCreated {
				t.Fatalf("create handoff: status=%d body=%s", created.Code, created.Body.String())
			}
			handoff := decodeBody[model.HandoffSummary](t, created)

			const want = "2026-09-01T12:00:00Z"
			requireHookOK(t, "POST /api/v1/_test/seed/timestamps (handoff)", postSeedHook(t, handler, "/api/v1/_test/seed/timestamps", map[string]any{
				"handoff": map[string]any{"id": handoff.ID, "created_at": want},
			}))

			handoffs := decodeBody[[]model.HandoffSummary](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/handoffs", nil, "alice"))
			wantTime, _ := time.Parse(time.RFC3339Nano, want)
			if len(handoffs) != 1 || !handoffs[0].CreatedAt.Equal(wantTime) {
				t.Fatalf("handoffs = %+v, want one handoff at %s", handoffs, want)
			}
		})

		t.Run("refuses_undeclared_member", func(t *testing.T) {
			t.Parallel()
			handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{testHooks: true})
			requireHookInvalidJSON(t, "POST /api/v1/_test/seed/timestamps with undeclared member",
				postSeedHook(t, handler, "/api/v1/_test/seed/timestamps", map[string]any{"unknown_field": true}))
			requireHookInvalidJSON(t, "POST /api/v1/_test/seed/timestamps with no kind",
				postSeedHook(t, handler, "/api/v1/_test/seed/timestamps", map[string]any{}))
		})
	})

	t.Run("seed_issue_metadata", func(t *testing.T) {
		t.Parallel()

		t.Run("next_issue_number", func(t *testing.T) {
			t.Parallel()
			handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{testHooks: true})
			if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
				"key": "NUMS", "name": "Numbers",
			}, "alice"); response.Code != http.StatusCreated {
				t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
			}

			requireHookOK(t, "POST /api/v1/_test/seed/issue-metadata (next_issue_number)",
				postSeedHook(t, handler, "/api/v1/_test/seed/issue-metadata", map[string]any{
					"next_issue_number": map[string]any{"project": "NUMS", "next_number": 1042},
				}))

			created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
				"project": "NUMS", "title": "Numbered issue",
			}, "alice")
			if created.Code != http.StatusCreated {
				t.Fatalf("create issue: status=%d body=%s", created.Code, created.Body.String())
			}
			if issue := decodeBody[model.Issue](t, created); issue.Key != "NUMS-1042" {
				t.Fatalf("created issue key = %q, want NUMS-1042", issue.Key)
			}
		})

		t.Run("clear_issue_creator", func(t *testing.T) {
			t.Parallel()
			handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{testHooks: true})
			issue := createInteractionIssue(t, handler, "META", "Historical issue", "# Spec\n")

			requireHookOK(t, "POST /api/v1/_test/seed/issue-metadata (clear_issue_creator)",
				postSeedHook(t, handler, "/api/v1/_test/seed/issue-metadata", map[string]any{
					"clear_issue_creator": map[string]any{"issue_key": issue.Key},
				}))

			got := decodeBody[model.Issue](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key, nil, "alice"))
			if got.CreatedBy != nil {
				t.Fatalf("issue created_by = %+v, want nil", got.CreatedBy)
			}
		})

		t.Run("comment_author_service", func(t *testing.T) {
			t.Parallel()
			handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{testHooks: true})
			issue := createInteractionIssue(t, handler, "META", "Service comment", "# Spec\n")
			comment := decodeBody[model.Comment](t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
				"body": "Service-authored remark.",
			}, "alice"))
			const service = "system:serviceaccount:legion:legion-worker"

			requireHookOK(t, "POST /api/v2/_test/seed/issue-metadata (comment_author_service)",
				postSeedHook(t, handler, "/api/v2/_test/seed/issue-metadata", map[string]any{
					"comment_author_service": map[string]any{"comment_id": comment.ID, "service": service},
				}))

			comments := decodeBody[[]shapedComment](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/comments", nil, "alice"))
			if len(comments) != 1 || comments[0].Author.Service == nil || *comments[0].Author.Service != service {
				t.Fatalf("comments = %+v, want author.service = %q", comments, service)
			}
		})

		t.Run("external_link", func(t *testing.T) {
			t.Parallel()
			handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{testHooks: true})
			issue := createInteractionIssue(t, handler, "META", "Unsafe link", "# Spec\n")
			const unsafeURL = "javascript:alert(document.domain)"

			requireHookOK(t, "POST /api/v1/_test/seed/issue-metadata (external_link)",
				postSeedHook(t, handler, "/api/v1/_test/seed/issue-metadata", map[string]any{
					"external_link": map[string]any{"issue_key": issue.Key, "url": unsafeURL},
				}))

			got := decodeBody[model.Issue](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key, nil, "alice"))
			if len(got.ExternalLinks) != 1 || got.ExternalLinks[0].URL != unsafeURL || got.ExternalLinks[0].Kind != "url" {
				t.Fatalf("external_links = %+v, want [{URL:%q Kind:\"url\"}]", got.ExternalLinks, unsafeURL)
			}
		})

		t.Run("ref", func(t *testing.T) {
			t.Parallel()
			handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{testHooks: true})
			issue := createInteractionIssue(t, handler, "META", "Unknown ref kind", "# Spec\n")

			requireHookOK(t, "POST /api/v1/_test/seed/issue-metadata (ref)",
				postSeedHook(t, handler, "/api/v1/_test/seed/issue-metadata", map[string]any{
					"ref": map[string]any{
						"from_kind": "future", "from_id": "x#y", "to_kind": "issue", "to_id": issue.Key,
					},
				}))

			var held bool
			if err := database.Pool.QueryRow(context.Background(), `
				select exists (select 1 from refs where from_kind = 'future' and from_id = 'x#y' and to_kind = 'issue' and to_id = $1)
			`, issue.Key).Scan(&held); err != nil || !held {
				t.Fatalf("refs edge exists = %t (%v), want true", held, err)
			}
			// Product references read succeeds and skips the unknown edge.
			if response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/references", nil, "alice"); response.Code != http.StatusOK {
				t.Fatalf("GET /api/v1/issues/%s/references: status=%d body=%s", issue.Key, response.Code, response.Body.String())
			}
		})

		t.Run("event_pull_request_closed", func(t *testing.T) {
			t.Parallel()
			handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{testHooks: true})
			issue := createInteractionIssue(t, handler, "META", "Closed pull request", "# Spec\n")
			const prURL = "https://github.com/acme/widgets/pull/42"
			const since = "2026-09-10T12:00:00Z"

			requireHookOK(t, "POST /api/v1/_test/seed/issue-metadata (issue.pull_request_closed)",
				postSeedHook(t, handler, "/api/v1/_test/seed/issue-metadata", map[string]any{
					"event": map[string]any{
						"issue_key": issue.Key,
						"type":      "issue.pull_request_closed",
						"actor":     map[string]any{"kind": "system", "id": "pull-request-close"},
						"payload": map[string]any{
							"repo": "acme/widgets", "number": 42, "url": prURL,
							"rule": "done", "status": "done", "since": since,
							"comment_id": 123, "comment_url": prURL + "#issuecomment-123",
						},
					},
				}))

			events := decodeBody[[]model.Event](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/events", nil, "alice"))
			var found *model.Event
			for i := range events {
				if events[i].Type == "issue.pull_request_closed" {
					found = &events[i]
					break
				}
			}
			if found == nil {
				t.Fatalf("events = %+v, want issue.pull_request_closed", events)
			}
			if found.Actor.Kind != "system" || found.Actor.ID != "pull-request-close" {
				t.Errorf("actor = %+v, want system pull-request-close", found.Actor)
			}
			raw, err := json.Marshal(found.Payload)
			if err != nil || !strings.Contains(string(raw), prURL) {
				t.Errorf("payload = %s (%v), want url %s", string(raw), err, prURL)
			}
		})

		t.Run("event_session_origin_message_created", func(t *testing.T) {
			t.Parallel()
			handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{testHooks: true})
			issue := createInteractionIssue(t, handler, "META", "Session origin event", "# Spec\n")

			requireHookOK(t, "POST /api/v1/_test/seed/issue-metadata (backdated session-origin message.created)",
				postSeedHook(t, handler, "/api/v1/_test/seed/issue-metadata", map[string]any{
					"event": map[string]any{
						"issue_key": issue.Key,
						"type":      "message.created",
						"actor": map[string]any{
							"kind":   "session",
							"id":     "e2e-planner-1",
							"origin": map[string]any{"session_title": "Planner, first run"},
						},
						"payload": map[string]any{},
						"back_by": "4 days",
					},
				}))

			events := decodeBody[[]model.Event](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/events", nil, "alice"))
			var found *model.Event
			for i := range events {
				if events[i].Type == "message.created" {
					found = &events[i]
					break
				}
			}
			if found == nil {
				t.Fatalf("events = %+v, want message.created", events)
			}
			if age := time.Since(found.CreatedAt); age < 3*24*time.Hour || age > 5*24*time.Hour {
				t.Errorf("backdated event age = %s, want ~4 days", age)
			}
			titles, err := delivery.ResolveSessionTitles(context.Background(), database.Pool, []string{"e2e-planner-1"})
			if err != nil || titles["e2e-planner-1"] != "Planner, first run" {
				t.Fatalf("ResolveSessionTitles = %v (%v), want Planner, first run", titles, err)
			}
		})

		t.Run("refuses_undeclared_member", func(t *testing.T) {
			t.Parallel()
			handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{testHooks: true})
			requireHookInvalidJSON(t, "POST /api/v1/_test/seed/issue-metadata with undeclared member",
				postSeedHook(t, handler, "/api/v1/_test/seed/issue-metadata", map[string]any{"unknown_field": "x"}))
			requireHookInvalidJSON(t, "POST /api/v1/_test/seed/issue-metadata with no kind",
				postSeedHook(t, handler, "/api/v1/_test/seed/issue-metadata", map[string]any{}))
		})
	})

	t.Run("seed_comments", func(t *testing.T) {
		t.Parallel()

		t.Run("comment_with_a_decision_block", func(t *testing.T) {
			t.Parallel()
			handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{testHooks: true})
			issue := createInteractionIssue(t, handler, "SEED", "Decision block comment", "# Spec\n")
			refused := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
				"body": decisionBlockBody,
			}, "alice")
			requireHookRefusal(t, "the product comment route, the control", refused, http.StatusBadRequest, "DECISION_BLOCK_IN_BODY")

			author := map[string]any{"kind": "session", "id": "e2e-text-blocks-agent"}
			root := requireHookAnswer[testSeedCommentsAnswer](t, "POST /api/v1/_test/seed/comments (comment)",
				postSeedHook(t, handler, "/api/v1/_test/seed/comments", map[string]any{
					"comment": map[string]any{"issue_key": issue.Key, "author": author, "body": decisionBlockBody},
				}))
			reply := requireHookAnswer[testSeedCommentsAnswer](t, "POST /api/v2/_test/seed/comments (reply)",
				postSeedHook(t, handler, "/api/v2/_test/seed/comments", map[string]any{
					"comment": map[string]any{"issue_key": issue.Key, "author": author, "body": decisionBlockBody, "reply_to": root.ID},
				}))
			if !root.OK || root.ID == "" || !reply.OK || reply.ID == "" || root.ID == reply.ID {
				t.Fatalf("answers = %+v and %+v, want ok with a distinct id each", root, reply)
			}

			comments := decodeBody[[]shapedComment](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/comments", nil, "alice"))
			byID := map[string]shapedComment{}
			for _, comment := range comments {
				byID[comment.ID] = comment
			}
			if len(comments) != 2 {
				t.Fatalf("comments = %+v, want the two the hook wrote", comments)
			}
			if got := byID[root.ID]; got.Body != decisionBlockBody || got.Author.Kind != "session" || got.Author.ID != "e2e-text-blocks-agent" || got.ReplyTo != nil {
				t.Errorf("root comment = %+v, want the decision block body by the session, a thread head", got)
			}
			if got := byID[reply.ID]; got.ReplyTo == nil || *got.ReplyTo != root.ID {
				t.Errorf("reply comment = %+v, want reply_to %s", got, root.ID)
			}
		})

		t.Run("comment_in_an_ask_thread_hands_the_turn_on", func(t *testing.T) {
			t.Parallel()
			handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{testHooks: true})
			issue := createInteractionIssue(t, handler, "SEED", "Ask thread comment", "# Spec\n")
			askID := createIssueAsk(t, handler, issue.Key, "Which one?")

			byPerson := requireHookAnswer[testSeedCommentsAnswer](t, "POST /api/v1/_test/seed/comments (a person's ask reply)",
				postSeedHook(t, handler, "/api/v1/_test/seed/comments", map[string]any{
					"comment": map[string]any{
						"issue_key": issue.Key, "author": map[string]any{"kind": "user", "id": "alice"},
						"body": "A person's reply.", "ask_id": askID,
					},
				}))
			bySession := requireHookAnswer[testSeedCommentsAnswer](t, "POST /api/v1/_test/seed/comments (a session's ask reply)",
				postSeedHook(t, handler, "/api/v1/_test/seed/comments", map[string]any{
					"comment": map[string]any{
						"issue_key": issue.Key, "author": map[string]any{"kind": "session", "id": "e2e-agent"},
						"body": "A session's reply.", "ask_id": askID,
					},
				}))

			comments := decodeBody[[]shapedComment](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/comments", nil, "alice"))
			turns := map[string]string{}
			for _, comment := range comments {
				if comment.AskID == nil || *comment.AskID != askID || comment.Turn == nil {
					t.Errorf("comment %+v, want a reply in the ask's thread that names whose turn it is", comment.Comment)
					continue
				}
				turns[comment.ID] = *comment.Turn
			}
			if turns[byPerson.ID] != "agent" || turns[bySession.ID] != "human" {
				t.Errorf("turns = %v, want the person's reply to hand the turn to the agent (%s) and the session's to the human (%s)",
					turns, byPerson.ID, bySession.ID)
			}
		})

		t.Run("comment_with_an_explicit_id_shares_a_prefix", func(t *testing.T) {
			t.Parallel()
			handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{testHooks: true})
			issue := createInteractionIssue(t, handler, "SEED", "Twin comment", "# Spec\n")
			first := decodeBody[model.Comment](t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
				"body": "The first comment.",
			}, "alice"))
			twin := first.ID[:8] + "-1111-4111-8111-111111111111"

			answer := requireHookAnswer[testSeedCommentsAnswer](t, "POST /api/v1/_test/seed/comments (twin)",
				postSeedHook(t, handler, "/api/v1/_test/seed/comments", map[string]any{
					"comment": map[string]any{
						"issue_key": issue.Key, "author": map[string]any{"kind": "user", "id": "alice"},
						"body": "The twin of that comment.", "id": twin,
					},
				}))
			if answer.ID != twin {
				t.Fatalf("the hook answered id %q, want the id it was given, %s", answer.ID, twin)
			}
			candidates := ambiguousCandidates(t, handler, "/api/v1/comments/"+first.ID[:8], false, false)
			if got := []string{candidates[0].ID, candidates[1].ID}; !slices.Contains(got, first.ID) || !slices.Contains(got, twin) {
				t.Errorf("the prefix %s names %v, want both %s and %s", first.ID[:8], got, first.ID, twin)
			}
			requireHookRefusal(t, "POST /api/v1/_test/seed/comments naming an id a comment holds",
				postSeedHook(t, handler, "/api/v1/_test/seed/comments", map[string]any{
					"comment": map[string]any{
						"issue_key": issue.Key, "author": map[string]any{"kind": "user", "id": "alice"},
						"body": "Again.", "id": twin,
					},
				}), http.StatusInternalServerError, "TEST_HOOK_FAILED")
		})

		t.Run("bulk_reply_threads", func(t *testing.T) {
			t.Parallel()
			handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{testHooks: true})
			issue := createInteractionIssue(t, handler, "SEED", "Bulk threads", "# Spec\n")
			if warmed := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/comments", nil, "alice"); warmed.Code != http.StatusOK {
				t.Fatalf("GET comments before the hook: status=%d body=%s", warmed.Code, warmed.Body.String())
			}
			requireHookOK(t, "POST /api/v1/_test/seed/comments (bulk_reply_threads)",
				postSeedHook(t, handler, "/api/v1/_test/seed/comments", map[string]any{
					"bulk_reply_threads": map[string]any{
						"issue_key": issue.Key, "count": 3, "login": "alice",
						"session_id": "e2e-thread-session", "prefix": "Mirror", "older_than": 600,
					},
				}))

			comments := decodeBody[[]shapedComment](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/comments", nil, "alice"))
			byBody := map[string]shapedComment{}
			for _, comment := range comments {
				byBody[comment.Body] = comment
			}
			if len(comments) != 6 {
				t.Fatalf("comments = %d, want 3 roots and 3 replies", len(comments))
			}
			for g := 1; g <= 3; g++ {
				root, reply := byBody[fmt.Sprintf("Mirror root %d", g)], byBody[fmt.Sprintf("Mirror reply %d", g)]
				if root.ID == "" || root.Author.Kind != "user" || root.Author.ID != "alice" {
					t.Errorf("root %d = %+v, want a comment by the user alice", g, root.Comment)
				}
				if reply.ID == "" || reply.Author.Kind != "session" || reply.Author.ID != "e2e-thread-session" ||
					reply.ReplyTo == nil || *reply.ReplyTo != root.ID {
					t.Errorf("reply %d = %+v, want a reply by the session under root %s", g, reply.Comment, root.ID)
				}
				// Thread g's root is olderThan + 2g + 1 minutes old and its reply a minute after it.
				wantAge := time.Duration(600+2*g+1) * time.Minute
				if age := time.Since(root.CreatedAt); age < wantAge || age > wantAge+time.Minute {
					t.Errorf("root %d is %s old, want about %s", g, age, wantAge)
				}
				if gap := reply.CreatedAt.Sub(root.CreatedAt); gap != time.Minute {
					t.Errorf("reply %d follows its root by %s, want 1m", g, gap)
				}
			}
			// The triggers of the comments table wrote the reader's unread thread rows.
			replies := decodeBody[model.MyRepliesResponse](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/me/replies?state=unread", nil, "alice"))
			if replies.Total != 3 {
				t.Errorf("GET /api/v1/me/replies?state=unread total = %d, want the 3 threads", replies.Total)
			}
		})

		t.Run("scale_comments", func(t *testing.T) {
			t.Parallel()
			handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{testHooks: true})
			issue := createInteractionIssue(t, handler, "SEED", "Scale comments", "# Spec\n")
			before := decodeBody[model.Issue](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key, nil, "alice"))
			const roots, replies = 4, 2
			// The comment list and the activity feed keep what they last answered; each is read once
			// before the hook writes, so a write that left them stale would be read as the old answer.
			for _, list := range []string{"/comments", "/events"} {
				if warmed := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+list, nil, "alice"); warmed.Code != http.StatusOK {
					t.Fatalf("GET %s: status=%d body=%s", list, warmed.Code, warmed.Body.String())
				}
			}

			answer := requireHookAnswer[testSeedCommentsAnswer](t, "POST /api/v1/_test/seed/comments (scale_comments)",
				postSeedHook(t, handler, "/api/v1/_test/seed/comments", map[string]any{
					"scale_comments": map[string]any{
						"issue_key": issue.Key, "roots": roots, "replies": replies,
						"root_author":  map[string]any{"kind": "user", "id": "alice"},
						"reply_author": map[string]any{"kind": "session", "id": "e2e-planner"},
						"root_body":    "Comment {n} on the copy.",
						"reply_body":   "Reply {n} to the first comment on the copy.",
					},
				}))
			if !answer.OK || len(answer.Comments) != roots+replies {
				t.Fatalf("answer = %+v, want ok with the %d comments written", answer, roots+replies)
			}
			for i, written := range answer.Comments {
				if want := before.LastSeq + i + 1; written.Seq != want {
					t.Errorf("comment %d (%s) took seq %d, want %d, one after the other with no gap from the issue's last_seq %d",
						i, written.ID, written.Seq, want, before.LastSeq)
				}
			}

			// The comments list reads the rows in the order of their times, a millisecond apart.
			comments := decodeBody[[]shapedComment](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/comments", nil, "alice"))
			if len(comments) != roots+replies {
				t.Fatalf("comments = %d, want %d", len(comments), roots+replies)
			}
			for i, comment := range comments {
				want, by := fmt.Sprintf("Comment %d on the copy.", i+1), "alice"
				if i >= roots {
					want, by = fmt.Sprintf("Reply %d to the first comment on the copy.", i-roots+1), "e2e-planner"
				}
				if comment.Body != want || comment.Author.ID != by || comment.ID != answer.Comments[i].ID {
					t.Errorf("comment %d = %q by %s (%s), want %q by %s (%s)", i, comment.Body, comment.Author.ID, comment.ID, want, by, answer.Comments[i].ID)
				}
				if i >= roots && (comment.ReplyTo == nil || *comment.ReplyTo != comments[0].ID || comment.Answers == nil || *comment.Answers != comments[0].ID) {
					t.Errorf("reply %d = %+v, want it to reply to and answer the first comment %s", i-roots+1, comment.Comment, comments[0].ID)
				}
				if i > 0 && comment.CreatedAt.Sub(comments[i-1].CreatedAt) != time.Millisecond {
					t.Errorf("comment %d follows comment %d by %s, want 1ms", i, i-1, comment.CreatedAt.Sub(comments[i-1].CreatedAt))
				}
			}

			// Each comment has its comment.created event at the seq the hook answered, naming it.
			events := decodeBody[[]model.Event](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/events?after="+strconv.Itoa(before.LastSeq), nil, "alice"))
			created := []model.Event{}
			for _, event := range events {
				if event.Type == "comment.created" {
					created = append(created, event)
				}
			}
			if len(created) != roots+replies {
				t.Fatalf("events after seq %d = %+v, want %d comment.created", before.LastSeq, events, roots+replies)
			}
			for i, event := range created {
				payload, _ := event.Payload.(map[string]any)
				if event.Seq != answer.Comments[i].Seq || payload["id"] != answer.Comments[i].ID {
					t.Errorf("event %d = seq %d for comment %v, want seq %d for comment %s", i, event.Seq, payload["id"], answer.Comments[i].Seq, answer.Comments[i].ID)
				}
				if i >= roots && payload["thread_root_id"] != comments[0].ID {
					t.Errorf("reply event %d names thread root %v, want %s", i, payload["thread_root_id"], comments[0].ID)
				}
			}
			after := decodeBody[model.Issue](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key, nil, "alice"))
			if after.LastSeq != before.LastSeq+roots+replies {
				t.Errorf("issue last_seq = %d, want %d", after.LastSeq, before.LastSeq+roots+replies)
			}

			// The events are written as published and waking nobody, as a bulk write of the release
			// before wrote them, so the outbox has nothing of them to fan out.
			var unpublished int
			if err := database.Pool.QueryRow(context.Background(), `
				select count(*) from events
				where issue_key = $1 and type = 'comment.created' and (notify or published_at is null)
			`, issue.Key).Scan(&unpublished); err != nil || unpublished != 0 {
				t.Errorf("comment.created events left unpublished or notifying = %d (%v), want 0", unpublished, err)
			}

			// The rows name no node and owe their blocks until the block index takes them in.
			drain := requireHookAnswer[testStateAnswer](t, "GET /api/v1/_test/state?kind=drain",
				readTestStateHook(t, handler, "kind=drain&issues="+issue.Key))
			if drain.Drain == nil || drain.Drain.CommentsNamingNoNode != roots+replies || drain.Drain.CommentBlocksOwed != roots+replies {
				t.Errorf("drain = %+v, want %d comments naming no node and owing their blocks", drain.Drain, roots+replies)
			}
		})

		t.Run("refuses_undeclared_member", func(t *testing.T) {
			t.Parallel()
			handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{testHooks: true})
			requireHookInvalidJSON(t, "POST /api/v1/_test/seed/comments with undeclared member",
				postSeedHook(t, handler, "/api/v1/_test/seed/comments", map[string]any{"unknown_field": true}))
			requireHookInvalidJSON(t, "POST /api/v1/_test/seed/comments with no kind",
				postSeedHook(t, handler, "/api/v1/_test/seed/comments", map[string]any{}))
			requireHookInvalidJSON(t, "POST /api/v1/_test/seed/comments with two kinds",
				postSeedHook(t, handler, "/api/v1/_test/seed/comments", map[string]any{
					"comment": map[string]any{"issue_key": "SEED-1", "author": map[string]any{"kind": "user", "id": "alice"}, "body": "x"},
					"bulk_reply_threads": map[string]any{
						"issue_key": "SEED-1", "count": 1, "login": "alice", "session_id": "s", "prefix": "p",
					},
				}))
		})
	})

	t.Run("seed_messages", func(t *testing.T) {
		t.Parallel()

		t.Run("message_with_a_decision_block", func(t *testing.T) {
			t.Parallel()
			handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{testHooks: true})
			issue := createInteractionIssue(t, handler, "SEED", "Decision block message", "# Spec\n")
			refused := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
				"body": decisionBlockBody,
			}, "alice")
			requireHookRefusal(t, "the product message route, the control", refused, http.StatusBadRequest, "DECISION_BLOCK_IN_BODY")

			answer := requireHookAnswer[testSeedMessagesAnswer](t, "POST /api/v1/_test/seed/messages (message)",
				postSeedHook(t, handler, "/api/v1/_test/seed/messages", map[string]any{
					"message": map[string]any{
						"issue_key": issue.Key, "author": map[string]any{"kind": "session", "id": "e2e-text-blocks-agent"},
						"body": decisionBlockBody,
					},
				}))
			if !answer.OK || answer.ID == "" {
				t.Fatalf("answer = %+v, want ok with the new message's id", answer)
			}
			messages := decodeBody[[]messageRead](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/messages", nil, "alice"))
			if len(messages) != 1 || messages[0].Message.ID != answer.ID || messages[0].Message.Body != decisionBlockBody ||
				messages[0].Message.Author.Kind != "session" || messages[0].Message.Author.ID != "e2e-text-blocks-agent" ||
				messages[0].Message.InReplyTo != nil {
				t.Fatalf("messages = %+v, want the one root message the hook wrote (%s)", messages, answer.ID)
			}
		})

		t.Run("bulk_agent_threads", func(t *testing.T) {
			t.Parallel()
			handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{testHooks: true})

			requireHookOK(t, "POST /api/v2/_test/seed/messages (bulk_agent_threads)",
				postSeedHook(t, handler, "/api/v2/_test/seed/messages", map[string]any{
					"bulk_agent_threads": map[string]any{
						"count": 3, "login": "alice", "session_id": "e2e-thread-session", "prefix": "Rollout",
					},
				}))

			replies := decodeBody[model.MyRepliesResponse](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/me/replies?kind=agent&state=unread", nil, "alice"))
			if replies.Total != 3 || len(replies.Rows) != 3 {
				t.Fatalf("GET /api/v1/me/replies?kind=agent&state=unread = %+v, want the 3 Agent rows", replies)
			}
			for _, row := range replies.Rows {
				if row.Kind != "agent" || !strings.HasPrefix(row.Subject, "Rollout ask ") {
					t.Errorf("row %+v, want an Agent row whose subject is the message the reader sent, `Rollout ask N`", row)
				}
			}
		})

		t.Run("refuses_undeclared_member", func(t *testing.T) {
			t.Parallel()
			handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{testHooks: true})
			requireHookInvalidJSON(t, "POST /api/v1/_test/seed/messages with undeclared member",
				postSeedHook(t, handler, "/api/v1/_test/seed/messages", map[string]any{"unknown_field": true}))
			requireHookInvalidJSON(t, "POST /api/v1/_test/seed/messages with no kind",
				postSeedHook(t, handler, "/api/v1/_test/seed/messages", map[string]any{}))
		})
	})

	t.Run("state", func(t *testing.T) {
		t.Parallel()

		t.Run("inbox_unread", func(t *testing.T) {
			t.Parallel()
			handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{testHooks: true})
			issue := createInteractionIssue(t, handler, "SEED", "Unread threads", "# Spec\n")
			unread := func(path, login string) int {
				t.Helper()
				answer := requireHookAnswer[testStateAnswer](t, "GET "+path, dispatchRequestBearer(t, handler, path+"?kind=inbox_unread&login="+login))
				if answer.Kind != "inbox_unread" || answer.InboxUnread == nil || answer.InboxUnread.Login != login || answer.Drain != nil {
					t.Fatalf("GET %s answered %+v, want the inbox_unread member of %s alone", path, answer, login)
				}
				return answer.InboxUnread.Unread
			}
			if got := unread("/api/v1/_test/state", "alice"); got != 0 {
				t.Fatalf("unread before any thread = %d, want 0", got)
			}
			requireHookOK(t, "POST /api/v1/_test/seed/comments (bulk_reply_threads)",
				postSeedHook(t, handler, "/api/v1/_test/seed/comments", map[string]any{
					"bulk_reply_threads": map[string]any{
						"issue_key": issue.Key, "count": 5, "login": "alice", "session_id": "e2e-thread-session", "prefix": "Mirror",
					},
				}))
			if got := unread("/api/v1/_test/state", "alice"); got != 5 {
				t.Errorf("alice's unread threads = %d, want the 5 the hook wrote", got)
			}
			if got := unread("/api/v2/_test/state", "alice"); got != 5 {
				t.Errorf("alice's unread threads at /api/v2/_test/state = %d, want 5", got)
			}
			if got := unread("/api/v1/_test/state", "bob"); got != 0 {
				t.Errorf("bob's unread threads = %d, want 0", got)
			}
		})

		t.Run("drain", func(t *testing.T) {
			t.Parallel()
			handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{testHooks: true})
			issue := createInteractionIssue(t, handler, "SEED", "Drain state", "# Spec\n")
			other := createInteractionIssue(t, handler, "OTHER", "Other drain state", "# Spec\n")
			// Closing every room runs the settlements the new issues' specs owe, so none is left that
			// could delete the row the test owes the spec below.
			quiesceDocumentRooms(t, handler)
			for _, key := range []string{issue.Key, issue.Key, other.Key} {
				requireHookOK(t, "POST /api/v1/_test/seed/comments (bulk_reply_threads)",
					postSeedHook(t, handler, "/api/v1/_test/seed/comments", map[string]any{
						"bulk_reply_threads": map[string]any{
							"issue_key": key, "count": 1, "login": "alice", "session_id": "e2e-thread-session", "prefix": "Mirror",
						},
					}))
			}
			drain := func(query string) testStateDrain {
				t.Helper()
				answer := requireHookAnswer[testStateAnswer](t, "GET /api/v1/_test/state?"+query, readTestStateHook(t, handler, query))
				if answer.Kind != "drain" || answer.Drain == nil || answer.InboxUnread != nil {
					t.Fatalf("GET /api/v1/_test/state?%s answered %+v, want the drain member alone", query, answer)
				}
				return *answer.Drain
			}

			// Each comment the hook wrote names no node and owes its blocks; the issues given narrow
			// the two counts to their comments, and none given counts every comment.
			if got := drain("kind=drain&issues=" + issue.Key); got.CommentsNamingNoNode != 4 || got.CommentBlocksOwed != 4 {
				t.Errorf("drain of %s = %+v, want its 4 comments naming no node and owing their blocks", issue.Key, got)
			}
			if got := drain("kind=drain&issues=" + issue.Key + "&issues=" + other.Key); got.CommentsNamingNoNode != 6 || got.CommentBlocksOwed != 6 {
				t.Errorf("drain of %s and %s = %+v, want their 6 comments", issue.Key, other.Key, got)
			}
			if got := drain("kind=drain"); got.CommentsNamingNoNode != 6 || got.CommentBlocksOwed != 6 {
				t.Errorf("drain of every issue = %+v, want 6 comments", got)
			}

			// The document counts: a document with a settlement owed, and one the corpus names no row of.
			// Other documents may owe theirs as well, so the list is read for the spec's id and its order.
			spec := issue.PrimaryArtifactID
			for _, statement := range []string{
				`delete from doc_settlements_pending where artifact_id = $1::uuid`,
				`insert into doc_settlements_pending (artifact_id) values ($1::uuid)`,
			} {
				if _, err := database.Pool.Exec(context.Background(), statement, spec); err != nil {
					t.Fatalf("owe the spec a settlement (%s): %v", statement, err)
				}
			}
			got := drain("kind=drain&artifact_id=" + spec)
			if !slices.Contains(got.SettlementsPending, spec) || !slices.IsSorted(got.SettlementsPending) {
				t.Errorf("settlements_pending = %v, want it sorted and holding %s", got.SettlementsPending, spec)
			}
			if got.Artifact == nil || got.Artifact.ID != spec || got.Artifact.SettlementsPending != 1 || got.Artifact.LatestVersion == nil || *got.Artifact.LatestVersion < 1 {
				t.Errorf("artifact = %+v, want %s with one settlement owed and a stored version", got.Artifact, spec)
			}
			const nobody = "00000000-0000-4000-8000-000000000001"
			got = drain("kind=drain&artifact_id=" + nobody)
			if got.Artifact == nil || got.Artifact.SettlementsPending != 0 || got.Artifact.LatestVersion != nil || got.Artifact.IndexedVersion != nil || got.Artifact.FormsOwed != 0 {
				t.Errorf("artifact = %+v for a document nothing holds, want nothing owed and no version", got.Artifact)
			}
			if got := drain("kind=drain"); got.Artifact != nil {
				t.Errorf("artifact = %+v with no artifact_id, want none", got.Artifact)
			}
			if got.CheckResults != 0 || got.PullRequestHeads != 0 {
				t.Errorf("check_results = %d and pull_request_heads = %d, want 0 and 0 on a corpus that holds none", got.CheckResults, got.PullRequestHeads)
			}
		})

		t.Run("refuses_an_unknown_or_missing_parameter", func(t *testing.T) {
			t.Parallel()
			handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{testHooks: true})
			for name, query := range map[string]string{
				"no kind":                                 "",
				"a kind given twice":                      "kind=drain&kind=drain",
				"an unknown kind":                         "kind=weather",
				"an unknown parameter of inbox_unread":    "kind=inbox_unread&login=alice&unknown_field=1",
				"a parameter of drain given to inbox":     "kind=inbox_unread&login=alice&issues=SEED-1",
				"no login for inbox_unread":               "kind=inbox_unread",
				"an empty login for inbox_unread":         "kind=inbox_unread&login=",
				"a login given twice":                     "kind=inbox_unread&login=alice&login=bob",
				"an unknown parameter of drain":           "kind=drain&unknown_field=1",
				"a parameter of inbox_unread given drain": "kind=drain&login=alice",
				"an artifact_id that is no uuid":          "kind=drain&artifact_id=not-a-uuid",
				"an artifact_id given twice":              "kind=drain&artifact_id=00000000-0000-4000-8000-000000000001&artifact_id=00000000-0000-4000-8000-000000000002",
				"an empty issue":                          "kind=drain&issues=",
			} {
				requireHookRefusal(t, "GET /api/v1/_test/state with "+name, readTestStateHook(t, handler, query), http.StatusBadRequest, "INVALID_QUERY")
			}
			requireHookRefusal(t, "GET /api/v2/_test/state with an unknown parameter",
				dispatchRequestBearer(t, handler, "/api/v2/_test/state?kind=drain&unknown_field=1"), http.StatusBadRequest, "INVALID_QUERY")
		})
	})
}
