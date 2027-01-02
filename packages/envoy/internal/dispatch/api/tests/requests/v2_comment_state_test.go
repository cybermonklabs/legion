//go:build testhooks

package requests_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
	for _, member := range []string{"lost", "sentence", "before_version"} {
		if value, carried := answer[member]; !carried || string(value) != "null" {
			t.Errorf("the repeat of an accept answered %s %s (carried %v), want null", member, value, carried)
		}
	}
	if after := tour.EventCount(t, issue.Key, ""); after != events {
		t.Errorf("the decided suggestion's repeats appended %d events, want none", after-events)
	}
}

func TestOnlyARepeatedDecisionReadsWhoDecided(t *testing.T) {
	t.Parallel()
	read := errors.New("a read")
	bob, accepted := model.Actor{Kind: "user", ID: "bob"}, true
	pending := model.Comment{Suggestion: &model.Suggestion{ReplaceWith: "red"}}
	decided := model.Comment{Suggestion: &model.Suggestion{ReplaceWith: "red", Accepted: &accepted}, Resolved: true, ResolvedBy: &bob}
	for _, row := range []struct {
		name, state string
		comment     model.Comment
		want        error
	}{
		{"a first accept", "accepted", pending, nil},
		{"a first reject", "rejected", pending, nil},
		{"a resolve", "resolved", pending, nil},
		{"the resolve of a decided suggestion", "resolved", decided, nil},
		{"the reopen of a decided suggestion", "open", decided, nil},
		{"the opposite decision", "rejected", decided, nil},
		{"the same decision again", "accepted", decided, read},
	} {
		_, err := conversations.CommentStateUnchanged(t.Context(), core.RefusedQueryer{Err: read}, row.comment, conversations.CommentStateInput{State: row.state}, bob)
		if !errors.Is(err, row.want) {
			t.Errorf("%s: %v, want %v", row.name, err, row.want)
		}
	}
}

func TestARepeatedDecisionIsItsDecidersAlone(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	route := tour.RequireMounted(t, http.MethodPut, "/comments/{id}/state")
	alice, bob := testserver.TourPerson("alice"), testserver.TourPerson("bob")
	for _, decision := range []string{"accepted", "rejected"} {
		t.Run(decision, func(t *testing.T) {
			issue := tour.Issue(t)
			id := tour.Suggestion(t, issue, true)
			put := func(state string, as testserver.TourCaller) *httptest.ResponseRecorder {
				t.Helper()
				return tour.Send(t, route, testserver.TourRequest{Path: map[string]string{"id": id}, Body: map[string]any{"state": state}, As: as}, "")
			}
			refused := func(what string, response *httptest.ResponseRecorder, status int, want string) {
				t.Helper()
				if code, _ := testserver.RefusalOf(t, response); response.Code != status || code != want {
					t.Errorf("%s answered %d %s, want %d %s", what, response.Code, response.Body.String(), status, want)
				}
			}
			for _, step := range []struct {
				state string
				as    testserver.TourCaller
			}{{decision, bob}, {"open", alice}, {"resolved", alice}} {
				if response := put(step.state, step.as); response.Code != http.StatusOK {
					t.Fatalf("%s sends %s: %d %s, want 200", step.as.Login, step.state, response.Code, response.Body.String())
				}
			}
			events := tour.EventCount(t, issue.Key, "")
			refused("the decision from alice, who only resolved the thread,", put(decision, alice), http.StatusConflict, "ALREADY_ACTIONED")
			if repeat := put(decision, bob); repeat.Code != http.StatusOK {
				t.Errorf("bob's repeat of his decision answered %d %s, want 200", repeat.Code, repeat.Body.String())
			}
			if after := tour.EventCount(t, issue.Key, ""); after != events {
				t.Errorf("the repeats of the decision appended %d events, want none", after-events)
			}
		})
	}
}
