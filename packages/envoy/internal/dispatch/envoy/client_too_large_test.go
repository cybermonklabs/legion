package envoy

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestAMessageTheListenerRefusesForItsSizeGoesOutOnceMoreWithoutItsPayload(t *testing.T) {
	t.Parallel()
	const reason = "envoy: the message is too large: a message of 1040385 bytes"
	refusal := func(w http.ResponseWriter) {
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		_, _ = w.Write([]byte(`{"error":"` + reason + `"}`))
	}
	bare := func(w http.ResponseWriter) { w.WriteHeader(http.StatusRequestEntityTooLarge) }
	taken := func(w http.ResponseWriter) { _, _ = w.Write([]byte(`{"event_id":"envelope-1","recipient":"s1"}`)) }
	other := func(w http.ResponseWriter) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"no"}`))
	}
	frame := json.RawMessage(`{"event":{"id":7,"issue_key":"T-1","project":"T","type":"message.created","payload":{"id":"m1","body":"` +
		strings.Repeat("a", 2*model.StandInFieldBytes) + `"}},"delivery":{"attempt":1,"mode":"steer"}}`)
	const key = "m1:steer"
	for _, route := range []struct {
		name, path string
		send       func(*Client) (string, error)
	}{
		{"a send", sendRoute, func(c *Client) (string, error) {
			sent, err := c.Send(context.Background(), SendInput{TargetSession: "s1", Message: "hello", Payload: frame, IdempotencyKey: key,
				ControllerDelivery: contracts.ControllerDeliveryDeliberate})
			return sent.EnvelopeID, err
		}},
		{"a role publish", publishRoute, func(c *Client) (string, error) {
			published, err := c.PublishToRole(context.Background(), RolePublishInput{
				Role: "planner", Post: listenerwire.DispatchPost{Kind: listenerwire.DispatchPostMessage, ID: "m1"},
				Message: "hello", Payload: frame, IdempotencyKey: key, ControllerDelivery: contracts.ControllerDeliveryDeliberate,
			})
			return published.EnvelopeID, err
		}},
	} {
		for _, tc := range []struct {
			name    string
			answers []func(http.ResponseWriter)
			says    string
			large   bool
		}{
			{name: "refused once for its size", answers: []func(http.ResponseWriter){refusal, taken}},
			{name: "refused once for its size with no reason", answers: []func(http.ResponseWriter){bare, taken}},
			{name: "refused twice for its size", answers: []func(http.ResponseWriter){refusal, refusal}, says: reason, large: true},
			{name: "refused twice for its size with no reason", answers: []func(http.ResponseWriter){bare, bare}, says: "listener returned 413", large: true},
			{name: "control: taken at once", answers: []func(http.ResponseWriter){taken}},
			{name: "control: refused for another cause", answers: []func(http.ResponseWriter){other}, says: "no"},
		} {
			t.Run(route.name+" "+tc.name, func(t *testing.T) {
				t.Parallel()
				posts := make(chan listenerwire.MessageBody, len(tc.answers)+1)
				answered := 0
				listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var body listenerwire.MessageBody
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil || r.URL.Path != route.path {
						t.Errorf("the listener was posted %s (%v), want a message on %s", r.URL.Path, err, route.path)
					}
					posts <- body
					answer := tc.answers[min(answered, len(tc.answers)-1)]
					answered++
					answer(w)
				}))
				t.Cleanup(listener.Close)
				token := filepath.Join(t.TempDir(), "listener-account-token")
				writeAccountToken(t, token, accountToken(t, "system:serviceaccount:dispatch:example-dispatch", time.Now().Add(time.Hour)))
				client := New(listener.URL, WithAccountTokenFile(token), WithCallDeadline(clock.DeadlineAt(testwait.GiveUpAt(t))))
				envelope, err := route.send(client)
				if tc.says == "" && (err != nil || envelope != "envelope-1") {
					t.Fatalf("the send answered envelope %q, %v; want the one the listener stored", envelope, err)
				}
				if tc.says != "" && (err == nil || err.Error() != tc.says || errors.Is(err, ErrTooLarge) != tc.large) {
					t.Fatalf("the send answered %v (ErrTooLarge %t), want %q (ErrTooLarge %t)", err, errors.Is(err, ErrTooLarge), tc.says, tc.large)
				}
				if errors.Is(err, ErrUnavailable) {
					t.Errorf("the refusal %v reads as an outage, which the caller sends again", err)
				}
				if len(posts) != len(tc.answers) {
					t.Fatalf("the listener took %d posts, want %d", len(posts), len(tc.answers))
				}
				for n := range tc.answers {
					body, want := <-posts, string(frame)
					if n > 0 {
						want = model.StandInFrame(want)
					}
					if body.Payload == nil || *body.Payload != want || body.IdempotencyKey != key || body.Message != "hello" {
						t.Errorf("post %d carries %+v, want the payload %.200s under the key %s", n+1, body, want, key)
					}
				}
			})
		}
	}
}

func TestASendAppliesSessionCopyFormToItsProject(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		form    subjectnames.SessionCopyForm
		project string
		want    string
		named   bool
	}{
		{name: "form off with project", form: false, project: "TEST"},
		{name: "form off without project", form: false, project: ""},
		{name: "form on with project", form: true, project: "TEST", want: "TEST", named: true},
		{name: "form on without project", form: true, project: "", want: "_", named: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var body map[string]any
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Errorf("decode send body: %v", err)
				}
				_, _ = w.Write([]byte(`{"event_id":"envelope-1","recipient":"s1"}`))
			}))
			t.Cleanup(listener.Close)
			token := filepath.Join(t.TempDir(), "listener-account-token")
			writeAccountToken(t, token, accountToken(t, "system:serviceaccount:dispatch:example-dispatch", time.Now().Add(time.Hour)))
			client := New(listener.URL, WithAccountTokenFile(token), WithSessionCopyForm(tc.form), WithCallDeadline(clock.DeadlineAt(testwait.GiveUpAt(t))))
			if _, err := client.Send(context.Background(), SendInput{TargetSession: "s1", Message: "hello", IdempotencyKey: "k", Project: tc.project,
				ControllerDelivery: contracts.ControllerDeliveryDeliberate}); err != nil {
				t.Fatalf("Send: %v", err)
			}
			got, named := body["project"]
			if named != tc.named || tc.named && got != tc.want {
				t.Errorf("sent project = %v (named %t), want %q (named %t)", got, named, tc.want, tc.named)
			}
		})
	}
}
