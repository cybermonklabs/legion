//go:build testhooks

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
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

// requireHookInvalidJSON fails t unless response is 400 INVALID_JSON.
func requireHookInvalidJSON(t *testing.T, what string, response *httptest.ResponseRecorder) {
	t.Helper()
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"INVALID_JSON"`) {
		t.Fatalf("%s: status=%d body=%s, want 400 INVALID_JSON", what, response.Code, response.Body.String())
	}
}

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
}
