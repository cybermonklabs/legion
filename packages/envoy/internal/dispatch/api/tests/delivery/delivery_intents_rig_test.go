//go:build testhooks

package delivery_test

import (
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

<<<<<<< HEAD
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

func isListenerSendPath(path string) bool {
	return path == "/v1/messages/send" || path == "/v1/messages/send/search-v1"
}

func (r listenerRequest) String() string {
	if isListenerSendPath(r.path) {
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
		if r.Method == http.MethodPost && isListenerSendPath(r.URL.Path) {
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
		if isListenerSendPath(request.path) && request.message == message {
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

=======
>>>>>>> 0db96eb6b7ed7064f11f4664698cc65ca2ea9993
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
