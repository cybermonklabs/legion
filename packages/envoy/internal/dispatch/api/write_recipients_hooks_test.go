//go:build testhooks

package api_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/sqlstate"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A write whose first attempt meets a serialization failure at its commit, after it appended its
// event, runs again, and its answer names the audience of the attempt that committed alone: each
// attempt names recipients from a capture of its own (nameWriteRecipients, inside writeAttempts),
// which hears only committed events (events.WithCommittedObserver). So the event the first attempt
// appended and rolled back names nobody, and the committed event is named once.
func TestARetriedWriteNamesTheRecipientsOfTheAttemptThatCommitted(t *testing.T) {
	t.Parallel()
	f := newRecipientFixtureWith(t, api.TestHooks{Enabled: true})
	path := "/api/v1/issues/" + f.issue + "/comments"
	arm := f.request(t, http.MethodPost, "/api/v1/writes/_test/conflicts", map[string]any{
		"method": http.MethodPost, "path": path, "sqlstate": pgerrcode.SerializationFailure, "attempts": 1,
		"place": store.CommitConflict, "transaction": 1, "statement": "",
	}, false, "", false)
	if arm.Code != http.StatusCreated {
		t.Fatalf("arm the conflict: %d %s", arm.Code, arm.Body.String())
	}
	var armed struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(arm.Body.Bytes(), &armed); err != nil || armed.ID == "" {
		t.Fatalf("the armed conflict names no case: %s", arm.Body.String())
	}
	body := "A comment whose first attempt rolled back."
	audience := audienceOf(t, f.request(t, http.MethodPost, path, map[string]any{"body": body}, false, "", false))

	// The trace holds every request's attempts on the path, the fixture's own comments among them:
	// this request's attempts are the ones under the request id of the attempt the case refused.
	traced := f.request(t, http.MethodGet, "/api/v1/writes/_test/attempts?"+url.Values{"method": {http.MethodPost}, "path": {path}}.Encode(), nil, false, "", false)
	var trace struct {
		Attempts []struct {
			RequestID string             `json:"request_id"`
			Attempt   int                `json:"attempt"`
			CaseID    string             `json:"case_id"`
			SQLState  string             `json:"sqlstate"`
			Place     store.RefusalPlace `json:"place"`
			Status    int                `json:"status"`
		} `json:"attempts"`
	}
	if err := json.Unmarshal(traced.Body.Bytes(), &trace); err != nil {
		t.Fatalf("attempts: %d %s", traced.Code, traced.Body.String())
	}
	var request string
	for _, attempt := range trace.Attempts {
		if attempt.CaseID == armed.ID {
			request = attempt.RequestID
		}
	}
	var attempts []int
	var refused, answered bool
	for _, attempt := range trace.Attempts {
		if request == "" || attempt.RequestID != request {
			continue
		}
		attempts = append(attempts, attempt.Attempt)
		switch attempt.Attempt {
		case 1:
			refused = sqlstate.SQLStateOf(attempt.SQLState).Is(pgerrcode.SerializationFailure) && attempt.Place == store.AtCommit
		case 2:
			answered = attempt.Status == http.StatusCreated
		}
	}
	if !slices.Equal(attempts, []int{1, 2}) || !refused || !answered {
		t.Fatalf("the write's attempts %v (refused at commit %t, second answered 201 %t), want attempt 1 refused "+pgerrcode.SerializationFailure+" at its commit and attempt 2 answered 201: %s",
			attempts, refused, answered, traced.Body.String())
	}

	listed := f.request(t, http.MethodGet, "/api/v1/issues/"+f.issue+"/events", nil, false, "", false)
	var logged []model.Event
	if err := json.Unmarshal(listed.Body.Bytes(), &logged); err != nil {
		t.Fatalf("the issue's events: %d %s", listed.Code, listed.Body.String())
	}
	var committed []int64
	for _, event := range logged {
		if payload, _ := event.Payload.(map[string]any); event.Type == "comment.created" && payload["body"] == body {
			committed = append(committed, event.ID)
		}
	}
	if len(committed) != 1 {
		t.Fatalf("the issue logs %d comment.created events of the write, want the second attempt's one: %v", len(committed), committed)
	}
	if !audience.Known || !slices.Equal(audience.EventIDs, committed) {
		t.Fatalf("the answer names the events %v (known=%t), want only the committed event %v, known", audience.EventIDs, audience.Known, committed)
	}
	named := 0
	for _, item := range audience.Items {
		if item.ID == "recipient" {
			named++
		}
	}
	if named != 1 {
		t.Fatalf("the answer names the issue's receiving session %d times, want once: %#v", named, audience.Items)
	}
}
