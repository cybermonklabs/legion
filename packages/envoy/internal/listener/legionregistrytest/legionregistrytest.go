// Package legionregistrytest writes through the registry's routes and reads the bucket behind them.
package legionregistrytest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/legionagents"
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

// Listener is a listener's routes, and a store on the bucket that they write.
type Listener struct {
	Routes http.Handler
	Store  *legionagents.Store
}

// Stored fails the test where the bucket holds no entry of the session.
func (l *Listener) Stored(t testing.TB, sessionID string) legionagents.Entry {
	t.Helper()
	entry, err := l.Store.Entry(testwait.Context(t), sessionID)
	if err != nil {
		t.Fatalf("read %s in the registry: %v", sessionID, err)
	}
	return entry
}

// OfIssue returns the ids of an issue's agents, in the order of the store's answer.
func (l *Listener) OfIssue(t testing.TB, issue string) []string {
	t.Helper()
	agents, err := l.Store.ByIssue(testwait.Context(t), issue)
	if err != nil {
		t.Fatalf("list %s in the registry: %v", issue, err)
	}
	ids := make([]string, len(agents))
	for i, agent := range agents {
		ids[i] = agent.SessionID
	}
	return ids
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
