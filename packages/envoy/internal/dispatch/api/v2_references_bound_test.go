package api

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// GET /api/v2/issues/{key}/references makes the read GET /api/v1/issues/{key}/references makes,
// one hop in each direction, under the same bound (issueClosure): a read that reaches
// referencesClosureBound answers 503 REFERENCES_TIMEOUT at about that bound, as /api/v1 does. refs
// is locked in another connection, so the read waits however fast it would run; the read before
// the lock answers 200. The waiting statement runs under the bound's remaining whole milliseconds,
// rounded down (setStatementBudget), so the read can answer up to a millisecond before the bound.
//
//nolint:paralleltest // it holds the read to a wall-clock budget, the route's 2 s (referencesClosureBound), which the package's parallel tests would share the machine with.
func TestV2IssueReferencesRefuseAtTheClosureBound(t *testing.T) {
	handler, database, _ := newTestServer(t, testServerOptions{referencesBound: referencesClosureBound})
	createReferenceAPIProject(t, handler, "CORE")
	issue := createReferenceAPIIssue(t, handler, "CORE")
	target := "/api/v2/issues/" + issue.Key + "/references"
	if response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice"); response.Code != http.StatusOK {
		t.Fatalf("v2 references before the lock: status=%d body=%s, want 200", response.Code, response.Body.String())
	}
	holdLock(t, database, "lock table refs in access exclusive mode")
	started := time.Now()
	response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	took := time.Since(started)
	if code, text := refusalOf(t, response); response.Code != http.StatusServiceUnavailable || code != "REFERENCES_TIMEOUT" ||
		!strings.Contains(text, referencesClosureBound.String()) {
		t.Fatalf("v2 references past the bound = %d %s %q, want 503 REFERENCES_TIMEOUT naming the %s bound", response.Code, code, text, referencesClosureBound)
	}
	if took < referencesClosureBound-time.Millisecond || took > referencesClosureBound+3*time.Second {
		t.Errorf("v2 references past the bound answered after %s, want about its %s bound", took, referencesClosureBound)
	}
}
