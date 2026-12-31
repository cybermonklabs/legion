//go:build testhooks

package delivery_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

type intentRig struct {
	*readAsBeforeRig
	served   *api.ServerForTest
	listened *listenerLog
}

func newIntentRig(t *testing.T, project string, listener *readAsBeforeListener, fake *clocktest.Fake, options testserver.TestServerOptions) *intentRig {
	t.Helper()
	listened := newListenerLog(t, listener.url)
	options.EnvoyURL = listened.url
	if fake == nil {
		options.EnvoyTimeout = apitest.PastAnyRun
	} else {
		listener.calls.On(fake)
		options.Clock = fake
	}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
	issue := apitest.CreateInteractionIssue(t, handler, project, "Deliveries read as before", "before")
	return &intentRig{
		readAsBeforeRig: &readAsBeforeRig{handler: handler, database: database, served: served, listener: listener, clock: fake, issue: issue.Key},
		served:          served,
		listened:        listened,
	}
}

type listenerLog struct {
	url string

	mu       sync.Mutex
	requests []listenerRequest
	gate     chan struct{}
}

type listenerRequest struct {
	method, path         string
	message, session     string
	role, idempotencyKey string
}

func (r listenerRequest) String() string {
	if r.path == "/v1/messages/send" {
		return fmt.Sprintf("%s %s (message %q to session %q role %q, key %q)", r.method, r.path, r.message, r.session, r.role, r.idempotencyKey)
	}
	return r.method + " " + r.path
}

func newListenerLog(t *testing.T, upstream string) *listenerLog {
	t.Helper()
	target, err := url.Parse(upstream)
	if err != nil {
		t.Fatalf("parse the stand-in listener's address %q: %v", upstream, err)
	}
	forward := httputil.NewSingleHostReverseProxy(target)
	forward.Transport = &http.Transport{}
	l := &listenerLog{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		request := listenerRequest{method: r.Method, path: r.URL.Path}
		if r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send" {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("read a send at the listener's front: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			var send listenerwire.SendRequest
			if err := json.Unmarshal(body, &send); err != nil {
				t.Errorf("decode a send at the listener's front: %v", err)
			}
			request.message, request.session, request.role, request.idempotencyKey = send.Message, send.TargetSession, send.Role, send.IdempotencyKey
			r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
		}
		l.mu.Lock()
		l.requests = append(l.requests, request)
		gate := l.gate
		l.mu.Unlock()
		if gate != nil {
			select {
			case <-gate:
			case <-r.Context().Done():
				return
			}
		}
		forward.ServeHTTP(w, r)
	}))
	testcleanup.Add(t, server.Close)
	l.url = server.URL
	return l
}

func (l *listenerLog) Mark() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.requests)
}

func (l *listenerLog) Since(mark int) []listenerRequest {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.requests[mark:])
}

func (l *listenerLog) sendsOf(message string) []listenerRequest {
	l.mu.Lock()
	defer l.mu.Unlock()
	var sends []listenerRequest
	for _, request := range l.requests {
		if request.path == "/v1/messages/send" && request.message == message {
			sends = append(sends, request)
		}
	}
	return sends
}

func (l *listenerLog) awaitSendOf(t *testing.T, message string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("a send of %q to reach the listener", message), func() (int, bool) {
		sends := len(l.sendsOf(message))
		return sends, sends > 0
	})
}

func (l *listenerLog) Hold(t *testing.T) func() {
	t.Helper()
	gate := make(chan struct{})
	l.mu.Lock()
	if l.gate != nil {
		l.mu.Unlock()
		t.Fatal("the listener's front is held already")
	}
	l.gate = gate
	l.mu.Unlock()
	release := sync.OnceFunc(func() {
		l.mu.Lock()
		l.gate = nil
		l.mu.Unlock()
		close(gate)
	})
	testcleanup.Add(t, release)
	return release
}

func intentShapes(t *testing.T, database *store.Store, posts ...string) []string {
	t.Helper()
	var shapes []string
	for _, intent := range testserver.IntentsOf(t, database, posts...) {
		shape := fmt.Sprintf("%s %s attempt %d %s", intent.PostKind, intent.Target, intent.Attempt, intent.State)
		if intent.LastError != nil {
			shape += ": " + *intent.LastError
		}
		shapes = append(shapes, shape)
	}
	return shapes
}

func awaitIntentOfMessage(t *testing.T, database *store.Store, body string) (string, []model.DeliveryIntent) {
	t.Helper()
	intents := testwait.Until(t, fmt.Sprintf("the message %q to commit its delivery intent", body), func() ([]model.DeliveryIntent, bool) {
		intents, err := testserver.ReadDeliveryIntents(context.Background(), database.Pool,
			`post_id in (select id from messages where body = $1)`, body)
		if err != nil {
			t.Fatalf("read the delivery intents of the message %q: %v (delivery_intents is the table of dispatch://INFRA-7343's W2, and the writers commit their intents in it from its W3)", body, err)
		}
		return intents, len(intents) > 0
	})
	return intents[0].PostID, intents
}
