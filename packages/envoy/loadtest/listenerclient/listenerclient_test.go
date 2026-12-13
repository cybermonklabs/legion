package listenerclient

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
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
		if err := client.DeleteSession(ctx, "ses_a", "ses_a-instance"); err != nil {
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
