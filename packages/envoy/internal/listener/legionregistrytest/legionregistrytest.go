// Package legionregistrytest writes through the registry's routes and reads the bucket behind them.
package legionregistrytest

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Entry is the body that records a session of project infra.
func Entry(id, issue, role, started string) string {
	return fmt.Sprintf(`{"session_id":%q,"legion_project":"infra","issue":%q,"role":%q,"role_token":%q,"title":%q,"harness":"omp","started_at":%q}`,
		id, issue, role, "legion-infra-"+strings.ToLower(issue)+"-"+role, "Legion "+role+" · "+issue, started)
}

// Decode fails the test where body is no T.
func Decode[T any](t *testing.T, body string) T {
	t.Helper()
	var value T
	if err := json.Unmarshal([]byte(body), &value); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	return value
}

// Bucket is the registry's bucket, which the listener's routes write and none of them reads.
type Bucket struct {
	nats.KeyValue
}

// OpenBucket opens the bucket on conn, and makes it where the server has none.
func OpenBucket(t testing.TB, conn *nats.Conn) Bucket {
	t.Helper()
	if _, err := legionagents.Open(testwait.Context(t), conn, legionagents.WithReplicas(1)); err != nil {
		t.Fatalf("open the legion agent registry: %v", err)
	}
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("JetStream: %v", err)
	}
	kv, err := js.KeyValue(bus.LegionAgentBucket)
	if err != nil {
		t.Fatalf("open the legion agent bucket: %v", err)
	}
	return Bucket{kv}
}

// Entry answers legionagents.ErrNotFound where the bucket holds no entry of the session.
func (b Bucket) Entry(sessionID string) (legionagents.Entry, error) {
	found, err := b.Get("session." + sessionID)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return legionagents.Entry{}, legionagents.ErrNotFound
	}
	if err != nil {
		return legionagents.Entry{}, err
	}
	return legionagents.DecodeEntry(sessionID, found.Value())
}

// Project also says whether the bucket holds a record of the project.
func (b Bucket) Project(project string) (record legionagents.Project, found bool, err error) {
	stored, err := b.Get("project." + project)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return record, false, nil
	}
	if err != nil {
		return record, false, err
	}
	return record, true, json.Unmarshal(stored.Value(), &record)
}

// Listener is a listener's routes, and the bucket that they write.
type Listener struct {
	Routes http.Handler
	Bucket Bucket
}

// Stored fails the test where the bucket holds no entry of the session.
func (l *Listener) Stored(t testing.TB, sessionID string) legionagents.Entry {
	t.Helper()
	entry, err := l.Bucket.Entry(sessionID)
	if err != nil {
		t.Fatalf("read %s in the registry: %v", sessionID, err)
	}
	return entry
}

// Do asks the routes with no credential.
func (l *Listener) Do(t testing.TB, method, target, body string) *httptest.ResponseRecorder {
	t.Helper()
	recorder := httptest.NewRecorder()
	l.Routes.ServeHTTP(recorder, httptest.NewRequestWithContext(testwait.Context(t), method, target, strings.NewReader(body)))
	return recorder
}

// Want is Do for a request whose answer has to have status. It returns the answer's body.
func (l *Listener) Want(t testing.TB, status int, method, target, body string) string {
	t.Helper()
	recorder := l.Do(t, method, target, body)
	if recorder.Code != status {
		t.Fatalf("%s %s = %d %s, want %d", method, target, recorder.Code, recorder.Body.String(), status)
	}
	return recorder.Body.String()
}
