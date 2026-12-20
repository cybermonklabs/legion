package listenerclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/listenerwire"
)

// Every call sends the bearer when the client holds one and no Authorization header when it holds
// none, whichever route it calls.
func TestEveryCallSendsTheBearerOnlyWhenThereIsOne(t *testing.T) {
	var mu sync.Mutex
	headers := map[string][]string{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		headers[r.URL.Path] = append(headers[r.URL.Path], r.Header.Values("Authorization")...)
		if len(r.Header.Values("Authorization")) == 0 {
			headers[r.URL.Path] = append(headers[r.URL.Path], "<none>")
		}
		mu.Unlock()
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(server.Close)
	ctx := context.Background()
	for _, token := range []string{"", "stack-token"} {
		client := &Client{URL: server.URL, Token: token, HTTP: server.Client()}
		if _, err := client.Subscribe(ctx, listenerwire.SubscribeRequest{SessionID: "ses_a"}); err != nil {
			t.Fatalf("subscribe: %v", err)
		}
		if err := client.Publish(ctx, listenerwire.PublishRequest{Topic: "notifications.team.a"}); err != nil {
			t.Fatalf("publish: %v", err)
		}
		if err := client.Send(ctx, listenerwire.SendRequest{TargetSession: "ses_b"}); err != nil {
			t.Fatalf("send: %v", err)
		}
		if _, err := client.Unsubscribe(ctx, listenerwire.UnsubscribeRequest{SessionID: "ses_a"}); err != nil {
			t.Fatalf("unsubscribe: %v", err)
		}
		if err := client.SetRole(ctx, "ses_a", "team.lead", "ses_a-instance"); err != nil {
			t.Fatalf("set role: %v", err)
		}
		if _, err := client.DeleteSession(ctx, "ses_a", "ses_a-instance"); err != nil {
			t.Fatalf("delete session: %v", err)
		}
		if _, _, err := client.Sessions(ctx); err != nil {
			t.Fatalf("sessions: %v", err)
		}
		if _, err := client.Metrics(ctx); err != nil {
			t.Fatalf("metrics: %v", err)
		}
	}
	for _, route := range []string{"/v1/interests/subscribe", "/v1/messages/publish", "/v1/messages/send", "/v1/interests/unsubscribe", "/v1/roles/set", SessionsRoute + "/ses_a", SessionsRoute, "/metrics"} {
		got := headers[route]
		if len(got) != 2 || got[0] != "<none>" || got[1] != "Bearer stack-token" {
			t.Errorf("%s got Authorization %q, want none with no token and %q with one", route, got, "Bearer stack-token")
		}
	}
}

func TestSetRoleKeepsTheLegacyHTTPClaimantAndRefusal(t *testing.T) {
	t.Parallel()
	const sessionID, role, instance = "ses_claimant", "INFRA.benchmark-role", "claimant-instance"
	for _, status := range []int{http.StatusOK, http.StatusConflict} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/v1/roles/set" {
					t.Errorf("claim route = %s %s, want POST /v1/roles/set", r.Method, r.URL.Path)
				}
				var body map[string]json.RawMessage
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Errorf("decode claim: %v", err)
					http.Error(w, "unreadable claim", http.StatusBadRequest)
					return
				}
				if len(body) != 3 || body["session_id"] == nil || body["role"] == nil || body["client_instance_id"] == nil {
					t.Errorf("claim fields = %v, want only session_id, role and client_instance_id", body)
				}
				raw, err := json.Marshal(body)
				if err != nil {
					t.Errorf("encode claim fields: %v", err)
					http.Error(w, "unreadable claim", http.StatusBadRequest)
					return
				}
				var claim listenerwire.LegacyRoleSetHTTPRequest
				if err := json.Unmarshal(raw, &claim); err != nil || claim.SessionID != sessionID || claim.Role != role || claim.ClientInstanceID != instance || claim.Soft || claim.PreviousSessionID != "" || claim.IfClaimRevision != nil || len(claim.IfHolderSessionID) != 0 {
					t.Errorf("HTTP claim = %+v (%v), want hard claim of %s for %s by %s with no condition or predecessor", claim, err, role, sessionID, instance)
				}
				w.WriteHeader(status)
				_, _ = io.WriteString(w, `{"error":"claim refused"}`)
			}))
			t.Cleanup(server.Close)
			client := &Client{URL: server.URL, HTTP: server.Client()}
			err := client.SetRole(t.Context(), sessionID, role, instance)
			var refusal *Refusal
			if status == http.StatusOK {
				if err != nil {
					t.Fatalf("claim failed: %v", err)
				}
			} else if !errors.As(err, &refusal) || refusal.Status != status {
				t.Fatalf("claim error = %v, want the listener's %d refusal", err, status)
			}
		})
	}
}

// A session's delete answers the outcome the listener names: removed, kept with its reason, or no
// outcome where a 200 carries none or no body a reader can decode; a refusal is the call's error
// and no answer. The request names the session in its path and its client instance in the query.
func TestADeleteAnswersTheOutcomeTheListenerNames(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		status  int
		body    string
		answer  bool
		deleted *bool
		reason  string
	}{
		{name: "deleted", status: http.StatusOK, body: `{"deleted":true}`, answer: true, deleted: new(true)},
		{name: "kept", status: http.StatusOK, body: `{"deleted":false,"reason":"the registration belongs to another client instance"}`, answer: true,
			deleted: new(false), reason: "the registration belongs to another client instance"},
		{name: "no outcome named", status: http.StatusOK, body: `{}`, answer: true},
		{name: "no body", status: http.StatusOK},
		{name: "refused", status: http.StatusServiceUnavailable, body: `{"error":"draining"}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var requests []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				requests = append(requests, r.Method+" "+r.URL.EscapedPath()+"?"+r.URL.RawQuery)
				mu.Unlock()
				w.WriteHeader(row.status)
				_, _ = io.WriteString(w, row.body)
			}))
			t.Cleanup(server.Close)
			client := &Client{URL: server.URL, HTTP: server.Client()}
			answer, err := client.DeleteSession(t.Context(), "ses_a/b", "ses_a-instance")
			var refusal *Refusal
			switch {
			case row.status != http.StatusOK && (!errors.As(err, &refusal) || refusal.Status != row.status || answer != nil):
				t.Errorf("the refused delete answered %+v with error %v, want no answer and a %d refusal", answer, err, row.status)
			case row.status == http.StatusOK && err != nil:
				t.Errorf("the delete failed: %v", err)
			case row.status == http.StatusOK && (answer != nil) != row.answer:
				t.Errorf("the delete answered %+v, want an answer %t", answer, row.answer)
			case answer != nil && (!equalOutcome(answer.Deleted, row.deleted) || answer.Reason != row.reason):
				t.Errorf("the delete answered deleted %v and reason %q, want %v and %q", outcomeText(answer.Deleted), answer.Reason, outcomeText(row.deleted), row.reason)
			}
			mu.Lock()
			defer mu.Unlock()
			if want := []string{"DELETE /v1/sessions/ses_a%2Fb?client_instance_id=ses_a-instance"}; !slices.Equal(requests, want) {
				t.Errorf("the listener took %q, want %q", requests, want)
			}
		})
	}
}

// equalOutcome is whether two delete outcomes are both unknown or both the same.
func equalOutcome(a, b *bool) bool {
	return (a == nil) == (b == nil) && (a == nil || *a == *b)
}

// outcomeText is a delete outcome written out, nil as unknown.
func outcomeText(deleted *bool) string {
	if deleted == nil {
		return "unknown"
	}
	return fmt.Sprint(*deleted)
}

// A /metrics read answers the listener's whole text exposition as it came, and an answer outside
// 2xx is a Refusal holding what the listener said. An answer that states a length and ends before
// it, after a prefix that is itself a valid exposition, is the read's error and no bytes, never a
// reading: the server writes that answer on its own connection and closes it after the prefix.
func TestMetricsAnswersOnlyAWholeExposition(t *testing.T) {
	t.Parallel()
	const exposition = "# HELP envoy_relay_frames_total Frames the relay sent, by their answer.\n" +
		"# TYPE envoy_relay_frames_total counter\n" +
		"envoy_relay_frames_total{answer=\"received\"} 10\n"
	serve := func(t *testing.T, handler http.HandlerFunc) *Client {
		t.Helper()
		server := httptest.NewServer(handler)
		t.Cleanup(server.Close)
		return &Client{URL: server.URL, Token: "stack-token", HTTP: server.Client()}
	}

	t.Run("whole_answer", func(t *testing.T) {
		t.Parallel()
		client := serve(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet || r.URL.Path != "/metrics" {
				http.Error(w, "no such route", http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Type", "text/plain; version=0.0.4")
			_, _ = io.WriteString(w, exposition)
		})
		body, err := client.Metrics(t.Context())
		if err != nil {
			t.Fatalf("the whole answer: %v", err)
		}
		if string(body) != exposition {
			t.Fatalf("the whole answer read %q, want %q", body, exposition)
		}
	})

	t.Run("cut_short", func(t *testing.T) {
		t.Parallel()
		client := serve(t, func(w http.ResponseWriter, _ *http.Request) {
			conn, buffered, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Errorf("take the connection: %v", err)
				return
			}
			defer conn.Close()
			_, _ = fmt.Fprintf(buffered, "HTTP/1.1 200 OK\r\nContent-Type: text/plain; version=0.0.4\r\nContent-Length: %d\r\n\r\n%s", len(exposition)+64, exposition)
			if err := buffered.Flush(); err != nil {
				t.Errorf("write the cut answer: %v", err)
			}
		})
		body, err := client.Metrics(t.Context())
		if !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("the answer cut after a valid exposition read %q with error %v, want %v", body, err, io.ErrUnexpectedEOF)
		}
		if body != nil {
			t.Fatalf("the cut answer answered %q beside its error, want no bytes", body)
		}
	})

	t.Run("refused", func(t *testing.T) {
		t.Parallel()
		const said = "listener draining\n"
		client := serve(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, said)
		})
		body, err := client.Metrics(t.Context())
		var refusal *Refusal
		if !errors.As(err, &refusal) {
			t.Fatalf("the 503 answer read %q with error %v, want a refusal", body, err)
		}
		if refusal.URL != client.URL+"/metrics" || refusal.Status != http.StatusServiceUnavailable || string(refusal.Body) != said || string(body) != said {
			t.Fatalf("the 503 answer read %q with refusal %s %d %q, want %s %d %q", body, refusal.URL, refusal.Status, refusal.Body, client.URL+"/metrics", http.StatusServiceUnavailable, said)
		}
	})
}
