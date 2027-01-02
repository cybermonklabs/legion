//go:build testhooks

package delivery_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerservertest"
)

// storedWake is the wake flag of one envelope the real listener answered a send with, the copy it
// stored: "true", "false", or "" where the envelope carries none.
type storedWake struct {
	summary, wake string
}

// wakeFront stands before the real listener and presents Dispatch's identity on every request, as a
// projected service-account token does, and keeps the envelope that the listener answers each send
// with.
type wakeFront struct {
	url    string
	mu     sync.Mutex
	stored []storedWake
}

func newWakeFront(t *testing.T, listener *listenerservertest.Server) *wakeFront {
	t.Helper()
	target, err := url.Parse(listener.URL)
	if err != nil {
		t.Fatalf("parse the listener's address %q: %v", listener.URL, err)
	}
	identity := listener.Token(t, listenerservertest.DispatchPrincipal)
	front := &wakeFront{}
	server := httptest.NewServer(&httputil.ReverseProxy{
		Transport: http.DefaultTransport.(*http.Transport).Clone(),
		Rewrite: func(request *httputil.ProxyRequest) {
			request.SetURL(target)
			request.Out.Header.Set("Authorization", "Bearer "+identity)
		},
		ModifyResponse: func(response *http.Response) error {
			if response.Request.URL.Path != "/v1/messages/send" || response.StatusCode != http.StatusOK {
				return nil
			}
			body, err := io.ReadAll(response.Body)
			if err != nil {
				return err
			}
			response.Body = io.NopCloser(bytes.NewReader(body))
			var envelope struct {
				PayloadSummary string          `json:"payload_summary"`
				Wake           json.RawMessage `json:"wake"`
			}
			if err := json.Unmarshal(body, &envelope); err != nil {
				return fmt.Errorf("decode the listener's answer to a send: %w", err)
			}
			front.mu.Lock()
			front.stored = append(front.stored, storedWake{summary: envelope.PayloadSummary, wake: string(envelope.Wake)})
			front.mu.Unlock()
			return nil
		},
	})
	testcleanup.Add(t, server.Close)
	front.url = server.URL
	return front
}

// wakeOf waits for the listener to store a send whose summary holds marker and answers its wake flag.
func (f *wakeFront) wakeOf(t *testing.T, marker string) string {
	t.Helper()
	var found []storedWake
	testwait.Until(t, "the listener to store the delivery that says "+marker, func() ([]storedWake, bool) {
		f.mu.Lock()
		defer f.mu.Unlock()
		found = found[:0]
		for _, stored := range f.stored {
			if strings.Contains(stored.summary, marker) {
				found = append(found, stored)
			}
		}
		return append([]storedWake(nil), f.stored...), len(found) > 0
	})
	for _, other := range found[1:] {
		if other.wake != found[0].wake {
			t.Errorf("the listener stored deliveries that say %s with the wake flags %q and %q, want one flag", marker, found[0].wake, other.wake)
		}
	}
	return found[0].wake
}

// TestRelayCarriesWake sends Dispatch's own deliveries, a person's mention and message and an
// agent's mention, through the relay to the real listener, and reads the wake flag of the envelope
// the listener stored for each: true for the person's, false for the agent's, each written out.
func TestRelayCarriesWake(t *testing.T) {
	t.Parallel()
	listener := listenerservertest.Start(t)
	const session = "ses_relay_wake_target"
	listener.Register(t, session, "wake target", "aside", "btw", "steer")
	front := newWakeFront(t, listener)
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: front.url, Relay: true, EnvoyTimeout: apitest.PastAnyRun})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Each delivery says whether it wakes", "before")
	agent := apitest.SessionActor()
	apitest.SeedSession(t, database, agent["id"].(string), "TEST")
	target := "session:" + session

	apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "wake-person-mention: dispatch://agent/" + session + " please look.", "mentions": []map[string]any{{"target": target}},
	}))
	agentComment := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"actor": agent, "body": "wake-agent-mention: dispatch://agent/" + session + " for your notes.",
		"mentions": []map[string]any{{"target": target}},
	})
	apitest.DecodeMentionedComment(t, agentComment)
	if message := apitest.PostAgentMessage(t, handler, session, map[string]any{
		"body": "wake-person-message: is the cache warm?", "delivery": "btw",
	}, "alice"); message.Code != http.StatusCreated {
		t.Fatalf("a person's message to %s: status=%d body=%s", session, message.Code, message.Body.String())
	}

	for marker, want := range map[string]string{
		"wake-person-mention": "true",
		"wake-agent-mention":  "false",
		"wake-person-message": "true",
	} {
		if got := front.wakeOf(t, marker); got != want {
			t.Errorf("the listener stored the delivery that says %s with wake %q, want %q", marker, got, want)
		}
	}
}
