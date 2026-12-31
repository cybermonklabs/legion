//go:build testhooks

package routes_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestResolvingADecidedSuggestionKeepsItsDecision(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	route := tour.RequireMounted(t, http.MethodPut, "/comments/{id}/state")
	alice, bob := testserver.TourPerson("alice"), testserver.TourPerson("bob")
	issue := tour.Issue(t)
	id := tour.Suggestion(t, issue, true)
	put := func(t *testing.T, state string, as testserver.TourCaller) *httptest.ResponseRecorder {
		t.Helper()
		return tour.Send(t, route, testserver.TourRequest{Path: map[string]string{"id": id}, Body: map[string]any{"state": state}, As: as}, "")
	}
	resolution := func(t *testing.T) (by string, at time.Time) {
		t.Helper()
		if err := tour.Database.Pool.QueryRow(t.Context(),
			`select resolved_by->>'id', resolved_at from comments where id = $1`, id).Scan(&by, &at); err != nil {
			t.Fatalf("read the suggestion's resolution: %v", err)
		}
		return by, at
	}
	if accepted := put(t, "accepted", alice); accepted.Code != http.StatusOK {
		t.Fatalf("alice accepts her suggestion: %d %s", accepted.Code, accepted.Body.String())
	}
	events := tour.EventCount(t, issue.Key, "")
	acceptedBy, acceptedAt := resolution(t)

	if again := put(t, "resolved", alice); again.Code != http.StatusOK {
		t.Fatalf("the accepter resolving her accepted suggestion answered %d %s, want 200", again.Code, again.Body.String())
	}
	if by, at := resolution(t); by != acceptedBy || !at.Equal(acceptedAt) {
		t.Errorf("the accepter's resolve rewrote the resolution to %s at %v, want %s at %v kept", by, at, acceptedBy, acceptedAt)
	}
	if after := tour.EventCount(t, issue.Key, ""); after != events {
		t.Errorf("the accepter's resolve of her accepted suggestion appended %d events, want none", after-events)
	}

	other := put(t, "resolved", bob)
	if code, _ := testserver.RefusalOf(t, other); other.Code != http.StatusConflict || code != "ALREADY_ACTIONED" {
		t.Errorf("bob resolving alice's accepted suggestion answered %d %s, want 409 ALREADY_ACTIONED", other.Code, other.Body.String())
	}
	if by, _ := resolution(t); by != acceptedBy {
		t.Errorf("bob's resolve made %s the suggestion's resolver, want %s kept", by, acceptedBy)
	}

	repeat := put(t, "accepted", alice)
	if repeat.Code != http.StatusOK {
		t.Fatalf("the accepter's repeat of her accept answered %d %s, want 200", repeat.Code, repeat.Body.String())
	}
	var answer map[string]json.RawMessage
	if err := json.Unmarshal(repeat.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode the repeat's answer: %v", err)
	}
	if lost, carried := answer["lost"]; !carried || string(lost) != "null" {
		t.Errorf("the repeat of an accept answered lost %s (carried %v), want null", lost, carried)
	}
	if after := tour.EventCount(t, issue.Key, ""); after != events {
		t.Errorf("the decided suggestion's repeats appended %d events, want none", after-events)
	}
}
