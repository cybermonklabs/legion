//go:build testhooks

package routes_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestClosedApprovalCorrectionWritesAnswerAndAllNamedReviews(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		both bool
	}{
		{name: "one document"},
		{name: "complete document set", both: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			handler := testserver.NewTestHandler(t)
			f := testserver.ClosedApprovalForCorrection(t, handler, tc.both)
			token := apitest.MintPersonalToken(t, handler, "alice", "correct-approval", nil)
			f.Body["actor"] = map[string]string{"kind": "session", "id": apitest.ActingSession}
			documents := f.Body["documents"].([]map[string]any)
			slices.Reverse(documents)
			corrected := apitest.AgentRequest(t, handler, http.MethodPost, f.Path, f.Body, token.Token)
			apitest.RequireTaken(t, "correct the closed approval", corrected, http.StatusCreated)
			result := apitest.DecodeBody[struct {
				Ask     model.Ask              `json:"ask"`
				Reviews []model.ArtifactReview `json:"reviews"`
			}](t, corrected)
			answer := result.Ask.Answer
			if result.Ask.ID != f.Ask.ID || result.Ask.State != "answered" || answer == nil || answer.User != "alice" ||
				!answer.At.After(f.Ask.Answer.At) || !slices.Equal(answer.Selected, []string{"Request changes"}) ||
				answer.Text == nil || *answer.Text != f.Body["reason"] {
				t.Fatalf("corrected ask = %+v, answer = %+v", result.Ask, answer)
			}
			apitest.RequireActingToken(t, "the corrected answer", answer.Act, apitest.ActingSession, token, model.ScopePerson, model.ScopeApprove)
			if len(result.Reviews) != len(documents) {
				t.Fatalf("returned reviews = %+v, want %d", result.Reviews, len(documents))
			}
			for _, document := range documents {
				id := document["artifact_id"].(string)
				returned := slices.IndexFunc(result.Reviews, func(r model.ArtifactReview) bool { return r.ArtifactID == id })
				reviews := apitest.ListReviews(t, handler, id)
				if returned < 0 || len(reviews) != 2 || reviews[0].ID != result.Reviews[returned].ID ||
					reviews[1].ID != document["expected_review_id"] || reviews[0].AskID == nil || *reviews[0].AskID != f.Ask.ID ||
					reviews[0].Version != document["version"] || reviews[0].State != "changes_requested" || reviews[0].Actor.ID != "alice" ||
					reviews[0].Reason == nil || *reviews[0].Reason != f.Body["reason"] {
					t.Fatalf("reviews for %s = %+v, response = %+v", id, reviews, result.Reviews)
				}
				apitest.RequireActingToken(t, "the corrected review", reviews[0].Actor.Act, apitest.ActingSession, token, model.ScopePerson, model.ScopeApprove)
			}
			read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+f.Issue+"/events", nil, "alice")
			apitest.RequireTaken(t, "read the closed approval events", read, http.StatusOK)
			var answers []model.AskAnsweredEventPayload
			changed := 0
			for _, event := range apitest.DecodeBody[[]struct {
				Type    string          `json:"type"`
				Payload json.RawMessage `json:"payload"`
			}](t, read) {
				switch event.Type {
				case "ask.answered":
					var payload model.AskAnsweredEventPayload
					if err := json.Unmarshal(event.Payload, &payload); err != nil {
						t.Fatal(err)
					}
					answers = append(answers, payload)
				case "artifact.changes_requested":
					changed++
				}
			}
			if len(answers) != 2 || answers[1].PreviousAnswer == nil || !answers[1].PreviousAnswer.At.Equal(f.Ask.Answer.At) || changed != len(documents) {
				t.Fatalf("answer history = %+v, changes-requested events = %d", answers, changed)
			}
		})
	}
}

func TestClosedApprovalCorrectionByBrowserAfterSessionlessDelegation(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "VER", "Correct a sessionless approval", "A spec\n")
	requested := apitest.DispatchRequest(t, handler, http.MethodPost, apitest.ApprovalRequestsAt("v2", issue.PrimaryArtifactID), nil, "bob")
	apitest.RequireTaken(t, "open approval request in the browser", requested, http.StatusCreated)
	request := apitest.DecodeBody[apitest.ApprovalRequestAsk](t, requested)
	if request.Ask == nil {
		t.Fatal("no approval request")
	}
	askID := request.Ask.ID
	token := apitest.MintPersonalToken(t, handler, "alice", "sessionless-approval", []string{model.ScopePerson, model.ScopeApprove})
	answered := apitest.AgentRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer",
		map[string]any{"selected": []string{"Approve"}, "expected_edited_at": nil}, token.Token)
	apitest.RequireTaken(t, "approve with the sessionless token", answered, http.StatusOK)
	ask := testserver.ReadBlockAsk(t, handler, askID)
	if ask.Author.Kind != "user" || ask.Author.ID != "bob" || ask.Author.Act != nil || ask.Answer == nil {
		t.Fatalf("ask = %+v, want a browser author and an answer", ask)
	}
	apitest.RequireActingToken(t, "original answer", ask.Answer.Act, "", token, model.ScopePerson, model.ScopeApprove)
	id := issue.PrimaryArtifactID
	reviews := apitest.ListReviews(t, handler, id)
	if len(reviews) != 1 || reviews[0].AskID == nil || *reviews[0].AskID != askID {
		t.Fatalf("reviews = %+v, want one review for %s", reviews, askID)
	}
	apitest.RequireActingToken(t, "original review", reviews[0].Actor.Act, "", token, model.ScopePerson, model.ScopeApprove)
	body := map[string]any{
		"expected_answer_at": ask.Answer.At, "expected_edited_at": ask.EditedAt,
		"documents": []map[string]any{{"artifact_id": id, "version": reviews[0].Version, "expected_review_id": reviews[0].ID}},
		"state":     "changes_requested", "reason": "Please clarify the condition.",
	}
	f := testserver.ApprovalCorrectionFixture{Handler: handler, Issue: issue.Key, Ask: ask,
		Path: "/api/v2/asks/" + askID + "/approval-review-corrections", Body: body}
	requireUnwritten(f, t, body, "bob", http.StatusForbidden, "NOT_ANSWERER")
	before := reviewEvents(t, f)
	for _, tc := range []struct {
		query string
		body  map[string]any
		code  string
		want  int
	}{
		{body: body, code: "INVALID_REVIEW", want: http.StatusBadRequest},
		{query: "?session=" + apitest.ActingSession, body: body, code: "INVALID_REVIEW", want: http.StatusBadRequest},
		{query: "?session=" + apitest.ActingSession, body: maps.Clone(body), code: "ACTOR_SESSION_MISMATCH", want: http.StatusForbidden},
	} {
		if tc.code == "ACTOR_SESSION_MISMATCH" {
			tc.body["actor"] = map[string]string{"kind": "session", "id": "another-worker"}
		}
		refused := apitest.AgentRequest(t, handler, http.MethodPost, f.Path+tc.query, tc.body, token.Token)
		code, _ := testserver.RefusalOf(t, refused)
		if refused.Code != tc.want || code != tc.code {
			t.Fatalf("token correction = %d %s, want %d %s", refused.Code, refused.Body.String(), tc.want, tc.code)
		}
	}
	if after := reviewEvents(t, f); !slices.Equal(after, before) {
		t.Fatalf("refused token corrections wrote events: before %v, after %v", before, after)
	}

	corrected := apitest.DispatchRequest(t, handler, http.MethodPost, f.Path, body, "alice")
	apitest.RequireTaken(t, "correct as the browser without a worker session", corrected, http.StatusCreated)
	latest := testserver.ReadBlockAsk(t, handler, askID)
	if latest.Answer == nil || latest.Answer.User != "alice" || latest.Answer.Act != nil ||
		!latest.Answer.At.After(ask.Answer.At) || !slices.Equal(latest.Answer.Selected, []string{"Request changes"}) {
		t.Fatalf("corrected answer = %+v, want alice's browser correction", latest.Answer)
	}
	updated := apitest.ListReviews(t, handler, id)
	if len(updated) != 2 || updated[0].Actor.Kind != "user" || updated[0].Actor.ID != "alice" ||
		!updated[0].Actor.Proven || updated[0].Actor.Act != nil || updated[0].State != "changes_requested" ||
		updated[1].ID != reviews[0].ID {
		t.Fatalf("reviews = %+v, want alice's browser review followed by the original delegated review", updated)
	}
	after := reviewEvents(t, f)
	var history model.AskAnsweredEventPayload
	if len(after) != len(before)+2 {
		t.Fatalf("events before = %d, after = %d, want a correction and a replacement review", len(before), len(after))
	}
	if err := json.Unmarshal([]byte(after[len(before)]), &history); err != nil {
		t.Fatal(err)
	}
	if history.PreviousAnswer == nil || !history.PreviousAnswer.At.Equal(ask.Answer.At) {
		t.Fatalf("correction history = %+v, want the original answer", history)
	}
	apitest.RequireActingToken(t, "previous answer in correction history", history.PreviousAnswer.Act, "", token, model.ScopePerson, model.ScopeApprove)
}

func TestClosedApprovalCorrectionRejectsStaleReceipts(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	f := testserver.ClosedApprovalForCorrection(t, handler, true)
	documents := f.Body["documents"].([]map[string]any)
	for _, tc := range []struct {
		name   string
		login  string
		status int
		code   string
		change func(map[string]any)
	}{
		{"answer moved", "alice", http.StatusConflict, "ASK_ANSWER_CHANGED", func(body map[string]any) {
			body["expected_answer_at"] = f.Ask.Answer.At.Add(-time.Second)
		}},
		{"ask reworded", "alice", http.StatusConflict, "ASK_EDITED", func(body map[string]any) {
			body["expected_edited_at"] = f.Ask.Answer.At
		}},
		{"missing member", "alice", http.StatusConflict, "REVIEW_VERSION_MOVED", func(body map[string]any) {
			body["documents"] = documents[:1]
		}},
		{"repeated member", "alice", http.StatusBadRequest, "INVALID_REVIEW", func(body map[string]any) {
			body["documents"] = []map[string]any{documents[0], documents[0]}
		}},
		{"stale sibling receipt", "alice", http.StatusConflict, "REVIEW_VERSION_MOVED", func(body map[string]any) {
			second := maps.Clone(documents[1])
			second["expected_review_id"] = uuid.NewString()
			body["documents"] = []map[string]any{documents[0], second}
		}},
		{"different person", "bob", http.StatusForbidden, "NOT_ANSWERER", func(map[string]any) {}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := maps.Clone(f.Body)
			tc.change(body)
			requireUnwritten(f, t, body, tc.login, tc.status, tc.code)
		})
	}
}

func TestClosedApprovalCorrectionRefusesASecondReviewOfTheSameVersion(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	f := testserver.ClosedApprovalForCorrection(t, handler, false)
	document := f.Body["documents"].([]map[string]any)[0]
	review := apitest.ReviewDocument(t, handler, document["artifact_id"].(string), "alice", "approved", "Human review")
	if review.Version != document["version"] || review.ID == document["expected_review_id"] {
		t.Fatalf("superseding review = %+v, original = %+v", review, document)
	}
	requireUnwritten(f, t, f.Body, "alice", http.StatusConflict, "REVIEW_VERSION_MOVED")
	wrongAsk := maps.Clone(f.Body)
	wrongReview := maps.Clone(document)
	wrongReview["expected_review_id"] = review.ID
	wrongAsk["documents"] = []map[string]any{wrongReview}
	requireUnwritten(f, t, wrongAsk, "alice", http.StatusConflict, "REVIEW_VERSION_MOVED")
}

func requireUnwritten(f testserver.ApprovalCorrectionFixture, t *testing.T, body map[string]any, login string, status int, code string) {
	t.Helper()
	before := reviewEvents(t, f)
	documents := f.Body["documents"].([]map[string]any)
	reviews := map[string][]string{}
	for _, document := range documents {
		id := document["artifact_id"].(string)
		for _, review := range apitest.ListReviews(t, f.Handler, id) {
			reviews[id] = append(reviews[id], review.ID)
		}
		if len(reviews[id]) == 0 {
			t.Fatalf("no original reviews for %s", id)
		}
	}
	response := apitest.DispatchRequest(t, f.Handler, http.MethodPost, f.Path, body, login)
	got, _ := testserver.RefusalOf(t, response)
	if response.Code != status || got != code || response.Header().Get("Content-Type") != apirefusal.ProblemContentType {
		t.Fatalf("correction = %d %s %s, want a %d %s problem", response.Code, response.Header().Get("Content-Type"), response.Body.String(), status, code)
	}
	after := reviewEvents(t, f)
	if !slices.Equal(before, after) {
		t.Fatalf("correction wrote events: before %v, after %v", before, after)
	}
	still := testserver.ReadBlockAsk(t, f.Handler, f.Ask.ID)
	if still.Answer == nil || !still.Answer.At.Equal(f.Ask.Answer.At) || !slices.Equal(still.Answer.Selected, []string{"Approve"}) {
		t.Fatalf("correction changed the answer to %+v", still.Answer)
	}
	for id, want := range reviews {
		var have []string
		for _, review := range apitest.ListReviews(t, f.Handler, id) {
			have = append(have, review.ID)
		}
		if !slices.Equal(have, want) {
			t.Fatalf("correction wrote reviews to %s: before %v, after %v", id, want, have)
		}
	}
}

func reviewEvents(t *testing.T, f testserver.ApprovalCorrectionFixture) []string {
	t.Helper()
	var payloads []string
	for _, event := range apitest.IssueEvents(t, f.Handler, f.Issue) {
		switch event.Type {
		case "ask.answered", "artifact.approved", "artifact.changes_requested":
			payloads = append(payloads, string(event.Payload))
		}
	}
	if len(payloads) < 2 {
		t.Fatalf("no original answer and review events: %v", payloads)
	}
	return payloads
}

func TestClosedApprovalCorrectionRefusesAChangedSibling(t *testing.T) {
	t.Parallel()
	for _, settled := range []bool{false, true} {
		name := "unsettled edit"
		if settled {
			name = "new settled version"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			options := testserver.TestServerOptions{}
			if !settled {
				options.DocumentClock = clocktest.Held()
				options.BrowserPeers = true
			}
			handler, database, deps := testserver.NewTestServer(t, options)
			f := testserver.ClosedApprovalForCorrection(t, handler, true)
			document := f.Body["documents"].([]map[string]any)[1]
			id := document["artifact_id"].(string)
			version := document["version"].(int)
			if settled {
				apitest.ReviseDocument(t, handler, id, "One.", "Two.", version+1)
			} else {
				peer := apitest.ConnectBrowserPeer(t, deps.Docs.(*docs.Service), id)
				stored := apitest.StoredUpdateCount(t, database, id)
				peer.AppendParagraph(t, "Two.")
				peer.Barrier(t)
				apitest.AwaitStoredUpdates(t, database, id, stored+1)
				if approval := apitest.ReadApproval(t, handler, id).Approval; approval == nil || approval.LatestVersion != version {
					t.Fatalf("latest approval = %+v, want the original settled version %d", approval, version)
				}
			}
			requireUnwritten(f, t, f.Body, "alice", http.StatusConflict, "REVIEW_VERSION_MOVED")
		})
	}
}

func TestClosedApprovalCorrectionCommitsOnlyOneConcurrentChange(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	f := testserver.ClosedApprovalForCorrection(t, handler, true)
	before := len(reviewEvents(t, f))
	start := make(chan struct{})
	answers := make(chan *httptest.ResponseRecorder, 2)
	for _, reason := range []string{"Check the input.", "Check the output."} {
		body := maps.Clone(f.Body)
		body["reason"] = reason
		req := apitest.NewDispatchRequest(t, http.MethodPost, f.Path, body, "alice")
		go func() {
			<-start
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			answers <- rec
		}()
	}
	close(start)
	var statuses []int
	for range 2 {
		response := <-answers
		statuses = append(statuses, response.Code)
		if response.Code == http.StatusConflict {
			code, _ := testserver.RefusalOf(t, response)
			if code != "ASK_ANSWER_CHANGED" {
				t.Fatalf("lost race with %s, want ASK_ANSWER_CHANGED", response.Body.String())
			}
		}
	}
	slices.Sort(statuses)
	if !slices.Equal(statuses, []int{http.StatusCreated, http.StatusConflict}) {
		t.Fatalf("concurrent correction statuses = %v, want one write and one stale answer", statuses)
	}
	if after := len(reviewEvents(t, f)); after != before+3 {
		t.Fatalf("correction events before = %d, after = %d, want one answer and two reviews written", before, after)
	}
	for _, doc := range f.Body["documents"].([]map[string]any) {
		if reviews := apitest.ListReviews(t, handler, doc["artifact_id"].(string)); len(reviews) != 2 {
			t.Fatalf("reviews = %+v, want only the original and one correction", reviews)
		}
	}
}
