package api

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func requireRulesAllowed(t *testing.T, what string, answer *httptest.ResponseRecorder) {
	t.Helper()
	if answer.Code != http.StatusOK {
		t.Fatalf("%s: %d %s", what, answer.Code, answer.Body.String())
	}
	if rules := decodeBody[writingRulesResponse](t, answer); rules.Text == "" {
		t.Fatalf("%s: no rules text returned", what)
	}
}

// TestTheWritingRulesShowTheRulesForAWriteItsTargetRefuses: the computation makes none of the
// target write's own checks. A delivery reply from a session the attempt does not name gets the
// rules at /api/v1 and /api/v2, the reply itself is still refused REPLY_FORBIDDEN, and the
// computation changes no attempt.
func TestTheWritingRulesShowTheRulesForAWriteItsTargetRefuses(t *testing.T) {
	t.Parallel()
	rig := newRoleRouteReplies(t)
	const role, recipient, other = "written-rules-role", "rules-recipient", "rules-other-session"
	rig.listener.claim(role, recipient, true)
	message := rig.message(t, role, recipient, "Please review this deployment.")
	comment := rig.mention(t, role, recipient, "Please review this rollback.")
	for _, version := range []string{"/api/v1", "/api/v2"} {
		suffix := "/reply"
		if version == "/api/v2" {
			suffix = "/replies"
		}
		for _, path := range []string{version + "/messages/" + message.ID + suffix, version + "/comments/" + comment.ID + suffix} {
			body := map[string]any{"attempt": 1, "body": "The host's answer.", "actor": map[string]any{"kind": "session", "id": other}}
			requireRulesAllowed(t, path, bearerRequest(t, rig.handler, http.MethodPost, version+"/writing-rules", map[string]any{"route": "POST " + path, "body": body}))
			requireRefused(t, bearerRequest(t, rig.handler, http.MethodPost, path, body), http.StatusForbidden, "REPLY_FORBIDDEN")
		}
	}
	if session, state, reply := rig.messageAttempt(t, message); session != recipient || state != "sent" || reply != nil {
		t.Fatalf("the rules changed the message attempt: %s %s %v", session, state, reply)
	}
	if session, state, reply := rig.commentAttempt(t, comment); session == nil || *session != recipient || state != "sent" || reply != nil {
		t.Fatalf("the rules changed the comment attempt: %v %s %v", session, state, reply)
	}
}

func TestTheWritingRulesKeepLiveRoleAndReplacementReplyAllowances(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"/api/v1", "/api/v2"} {
		for _, allowance := range []string{"role", "replacement"} {
			t.Run(version+"/"+allowance, func(t *testing.T) {
				rig := newRoleRouteReplies(t)
				const role, recipient, successor = "rules-live-role", "rules-original-session", "rules-successor-session"
				var message model.Message
				var comment mentionedCommentRead
				if allowance == "role" {
					rig.listener.claim(role, recipient, true)
					message = rig.message(t, role, recipient, "The role receives this question.")
					comment = rig.mention(t, role, recipient, "The role receives this comment.")
					rig.listener.claim(role, successor, true)
				} else {
					message = rig.direct(t, recipient, "The original session receives this question.")
					comment = rig.mentionOf(t, "session:"+recipient, recipient, "The original session receives this comment.")
					rig.listener.replace(recipient, successor)
				}
				suffix := "/reply"
				if version == "/api/v2" {
					suffix = "/replies"
				}
				for _, path := range []string{version + "/messages/" + message.ID + suffix, version + "/comments/" + comment.ID + suffix} {
					body := map[string]any{"attempt": 1, "body": "The current host answers.", "actor": map[string]any{"kind": "session", "id": successor}}
					rules := bearerRequest(t, rig.handler, http.MethodPost, version+"/writing-rules", map[string]any{"route": "POST " + path, "body": body})
					requireRulesAllowed(t, allowance+" "+path, rules)
				}
				if _, _, reply := rig.messageAttempt(t, message); reply != nil {
					t.Fatal("the rules computation acknowledged the message")
				}
				if _, _, reply := rig.commentAttempt(t, comment); reply != nil {
					t.Fatal("the rules computation acknowledged the comment")
				}
				for _, path := range []string{version + "/messages/" + message.ID + suffix, version + "/comments/" + comment.ID + suffix} {
					body := map[string]any{"attempt": 1, "body": "The current host answers.", "actor": map[string]any{"kind": "session", "id": successor}}
					if sent := bearerRequest(t, rig.handler, http.MethodPost, path, body); sent.Code != http.StatusCreated {
						t.Fatalf("the allowed target: %d %s", sent.Code, sent.Body.String())
					}
				}
			})
		}
	}
}

func TestTheWritingRulesKeepUploadOwnerRefusalsAtBothVersions(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	open := createTestIssue(t, handler, "RUP", "An open upload owner")
	closed := createTestIssue(t, handler, "RUC", "A closed upload owner")
	closeIssue(t, handler, closed)
	awaitBackgroundWrites(t, served)
	before := issueCreateRowCounts(t, database)
	for _, version := range []string{"/api/v1", "/api/v2"} {
		for _, row := range []struct {
			key    string
			status int
			code   string
		}{
			{open, http.StatusOK, ""},
			{closed, http.StatusConflict, "ISSUE_CLOSED"},
			{"RUP-99999", http.StatusNotFound, "NOT_FOUND"},
		} {
			path := version + "/issues/" + row.key + "/artifacts"
			body := map[string]any{"name": "notes.md", "content": "The deployment checks passed."}
			rules := dispatchRequest(t, handler, http.MethodPost, version+"/writing-rules", map[string]any{
				"route": "POST " + path, "body": body,
			}, "alice")
			if row.code == "" {
				requireRulesAllowed(t, path, rules)
				if got := decodeBody[writingRulesResponse](t, rules).Reader; got != "alice" {
					t.Fatalf("open upload reader = %q, want alice", got)
				}
				continue
			}
			code := row.code
			if version == "/api/v2" && row.status == http.StatusNotFound {
				code = "ISSUE_NOT_FOUND"
			}
			target := dispatchRequest(t, handler, http.MethodPost, path, body, "alice")
			requireRefused(t, target, row.status, code)
			requireRefused(t, rules, row.status, code)
			if rules.Body.String() != target.Body.String() {
				t.Fatalf("%s: rules returned %s; target returned %s", path, rules.Body.String(), target.Body.String())
			}
		}
	}
	awaitBackgroundWrites(t, served)
	if after := issueCreateRowCounts(t, database); !maps.Equal(after, before) {
		t.Fatalf("upload rules or refused uploads changed stored rows from %v to %v", before, after)
	}
}

// readerRoutesWithNoReadDecision is every route of routes that names a reader rule other than
// readerNone and has no read decision: its row names the default kind and its reader rule reads
// no record (readerVisibility), or its gates-only decision gives no reason. These are the routes
// TestEveryWritingRulesTargetHasAReadDecision fails on.
func readerRoutesWithNoReadDecision(routes []apiRoute) []string {
	probe := httptest.NewRequest(http.MethodPost, "/", nil)
	var missing []string
	for _, route := range routes {
		if route.Writing.Reader == "" || route.Writing.Reader == readerNone {
			continue
		}
		check := route.Writing.Access
		_, _, reads := readerVisibility(probe, route.Writing.Reader, nil)
		if check.kind == "" && !reads || check.kind == rulesGatesOnly && check.reason == "" {
			missing = append(missing, route.Method+" "+route.Pattern)
		}
	}
	slices.Sort(missing)
	return missing
}

// TestEveryWritingRulesTargetHasAReadDecision holds every route of either version that names a
// reader rule to a read decision: the record its reader rule reads, a document its path names, or
// gates alone with the reason. A v1 ask state route whose path alone names the state names it
// (rulesTargetCheck.operation), and a review names the session of the person's act from its body
// (rulesTargetCheck.actSessionFromBody), so the computation reads neither from the path's text.
func TestEveryWritingRulesTargetHasAReadDecision(t *testing.T) {
	t.Parallel()
	routes := (&server{deps: Deps{TestHooksEnabled: true}}).routes()
	for _, name := range readerRoutesWithNoReadDecision(routes) {
		t.Errorf("%s names a reader rule but has no writing-rules read decision", name)
	}
	operations := map[string]string{"POST /api/v1/asks/{id}/answer": "answered", "POST /api/v1/asks/{id}/decline": "declined"}
	for _, route := range routes {
		name := route.Method + " " + route.Pattern
		if route.Writing.Reader == "" {
			continue
		}
		if got := route.Writing.Access.operation; got != operations[name] {
			t.Errorf("%s names the operation %q, want %q", name, got, operations[name])
		}
		if reviews := strings.HasSuffix(route.Pattern, "/reviews"); route.Writing.Access.actSessionFromBody != reviews {
			t.Errorf("%s: actSessionFromBody is %t, want %t", name, route.Writing.Access.actSessionFromBody, reviews)
		}
	}
}

// TestTheReadDecisionGuardFindsAReaderRouteWithNoRead is the guard's negative control: a route
// whose reader rule reads no record and names no kind, and one whose gates-only decision gives no
// reason, are found; a route whose reader rule reads a record, one that names a document, and one
// with no reader are not.
func TestTheReadDecisionGuardFindsAReaderRouteWithNoRead(t *testing.T) {
	t.Parallel()
	route := func(pattern string, policy writingRoute) apiRoute {
		return apiRoute{routeRow: routeRow{Method: http.MethodPost, Pattern: pattern, Writing: policy}}
	}
	routes := []apiRoute{
		route("/api/v1/undecided/comments", writingRoute{Reader: readerRule("reads_nothing")}),
		route("/api/v1/unreasoned/comments", writingRoute{Reader: readerIssue, Access: rulesTargetCheck{kind: rulesGatesOnly}}),
		route("/api/v1/decided/comments", writingRoute{Reader: readerIssue}),
		route("/api/v1/documents/edits", writingRoute{Reader: readerDocument, Access: rulesTargetCheck{kind: rulesDocumentWrite}}),
		route("/api/v1/plain/labels", writingRoute{}),
	}
	want := []string{"POST /api/v1/undecided/comments", "POST /api/v1/unreasoned/comments"}
	if got := readerRoutesWithNoReadDecision(routes); !slices.Equal(got, want) {
		t.Errorf("routes with no read decision = %q, want %q", got, want)
	}
}

// TestTheWritingRulesOfANonUUIDReplyAnswerNoReader: a reply whose path names no message by an id
// gets the rules with no reader. The computation reads the record as the target reads it, and the
// reply's reader rule reads no message under an id that is no uuid (readAnsweredMessage), so no
// person reads the text; the reply itself is still refused 404 MESSAGE_NOT_FOUND by its own
// handler. The computation answers this at /api/v1 and /api/v2 alike, since the target is the
// same v1 route either way.
func TestTheWritingRulesOfANonUUIDReplyAnswerNoReader(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	const path = "/api/v1/messages/not-a-uuid/reply"
	body := map[string]any{
		"attempt": 1, "body": "The deployment passed.",
		"actor": map[string]any{"kind": "session", "id": "rules-reply-writer"},
	}
	requireRefused(t, bearerRequest(t, handler, http.MethodPost, path, body), http.StatusNotFound, "MESSAGE_NOT_FOUND")
	for _, version := range []string{"/api/v1", "/api/v2"} {
		rules := bearerRequest(t, handler, http.MethodPost, version+"/writing-rules", map[string]any{
			"route": "POST " + path, "body": body,
		})
		if rules.Code != http.StatusOK {
			t.Fatalf("%s: the rules of a reply to no message answered %d %s, want 200", version, rules.Code, rules.Body.String())
		}
		if answer := decodeBody[writingRulesResponse](t, rules); answer.Reader != "" || answer.Text != writingRulesBase {
			t.Fatalf("%s: the rules name the reader %q, or a text past the base rules: %.200s", version, answer.Reader, answer.Text)
		}
	}
}
