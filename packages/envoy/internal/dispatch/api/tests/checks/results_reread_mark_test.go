//go:build testhooks

package checks_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// rereadRig is an issue of acme/widgets with a verification of two checks and a pass of k1 at a
// head, read through a GitHub stand-in that records each request, so a results read asks GitHub
// for the repository and for the commit's pull requests.
type rereadRig struct {
	standIn  testserver.ReadThroughStandIn
	handler  http.Handler
	database *store.Store
	issue    string
	at       time.Time
}

func newRereadRig(t *testing.T, project string) rereadRig {
	t.Helper()
	standIn := testserver.NewReadThroughStandIn(t, "acme/widgets")
	handler, database, served := standIn.Process(t, nil)
	rig := rereadRig{standIn: standIn, handler: handler, database: database, at: standingResultsClock(served).Now()}
	rig.issue = testserver.IssueInRepository(t, handler, project, "acme/widgets", "Reread marks").Key
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+rig.issue, "verification.md", apitest.TwoChecks)
	if recorded := testserver.RecordResult(t, handler, rig.issue, apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil)); recorded.Code != http.StatusCreated {
		t.Fatalf("setup: record a pass of k1: status=%d body=%s", recorded.Code, recorded.Body.String())
	}
	return rig
}

// readInAProcess reads query in a process of its own, whose results clock reads the rig's time,
// and returns the answer and each request the read sent GitHub.
func (r rereadRig) readInAProcess(t *testing.T, query string) (*httptest.ResponseRecorder, []string) {
	t.Helper()
	handler, _, served := r.standIn.Process(t, r.database)
	standingResultsClock(served).Set(r.at)
	sent := r.standIn.Fake.Sent()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+r.issue+"/results"+query, nil, "alice")
	return response, r.standIn.Fake.SentSince(sent)
}

// The results route takes reread=ci_unread once, beside each view of the results, and refuses it
// twice, so a client can mark its timer reads.
func TestTheResultsRouteAcceptsTheRereadMarkOnce(t *testing.T) {
	t.Parallel()
	rig := newRereadRig(t, "REREADA")
	for _, query := range []string{
		"?reread=ci_unread",
		"?results=standing&reread=ci_unread",
		"?results=standing&comparisons=none&reread=ci_unread",
		"?check=k1&reread=ci_unread",
		"?exclude=results&reread=ci_unread",
	} {
		if response := apitest.DispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/issues/"+rig.issue+"/results"+query, nil, "alice"); response.Code != http.StatusOK {
			t.Errorf("the read %s: status=%d body=%s, want 200", query, response.Code, response.Body.String())
		}
	}
	twice := apitest.DispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/issues/"+rig.issue+"/results?reread=ci_unread&reread=ci_unread", nil, "alice")
	if code, text := testserver.RefusalOf(t, twice); twice.Code != http.StatusBadRequest || code != apicode.InvalidQuery.V1Name() || !strings.Contains(text, "reread=ci_unread at most once") {
		t.Errorf("the read that gives reread twice: status=%d body=%s, want 400 %s that names reread=ci_unread at most once",
			twice.Code, twice.Body.String(), apicode.InvalidQuery.V1Name())
	}
}

// The results route refuses a reread value other than ci_unread, with the query refusal, before
// it reads anything.
func TestTheResultsRouteRefusesAnotherRereadValue(t *testing.T) {
	t.Parallel()
	rig := newRereadRig(t, "REREADB")
	for _, query := range []string{"?reread=", "?reread=ci", "?reread=CI_UNREAD", "?reread=person", "?results=standing&reread=timer"} {
		sent := rig.standIn.Fake.Sent()
		response := apitest.DispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/issues/"+rig.issue+"/results"+query, nil, "alice")
		if code, text := testserver.RefusalOf(t, response); response.Code != http.StatusBadRequest || code != apicode.InvalidQuery.V1Name() || !strings.Contains(text, "reread=ci_unread at most once") {
			t.Errorf("the read %s: status=%d body=%s, want 400 %s that names reread=ci_unread at most once",
				query, response.Code, response.Body.String(), apicode.InvalidQuery.V1Name())
		}
		if asked := rig.standIn.Fake.SentSince(sent); len(asked) != 0 {
			t.Errorf("the refused read %s sent GitHub %v, want nothing", query, asked)
		}
	}
}

// The mark changes no answer and no request: in one state, a marked read in a process of its own
// answers the bytes that an unmarked read in a process of its own answers, and sends GitHub the same
// requests in the same order. An unmarked read before and after it shows the state held still.
func TestTheRereadMarkChangesNoAnswer(t *testing.T) {
	t.Parallel()
	rig := newRereadRig(t, "REREADC")
	for _, view := range []string{"", "results=standing", "results=standing&comparisons=none", "check=k1"} {
		joined := func(mark string) string {
			parts := slices.DeleteFunc([]string{view, mark}, func(part string) bool { return part == "" })
			if len(parts) == 0 {
				return ""
			}
			return "?" + strings.Join(parts, "&")
		}
		rig.readInAProcess(t, joined(""))
		before, beforeSent := rig.readInAProcess(t, joined(""))
		marked, markedSent := rig.readInAProcess(t, joined("reread=ci_unread"))
		after, afterSent := rig.readInAProcess(t, joined(""))
		for _, read := range []*httptest.ResponseRecorder{before, marked, after} {
			if read.Code != http.StatusOK {
				t.Fatalf("setup: a read of view %q: status=%d body=%s", view, read.Code, read.Body.String())
			}
		}
		if before.Body.String() != after.Body.String() || !slices.Equal(beforeSent, afterSent) {
			t.Fatalf("setup: two unmarked reads of view %q in one state differ:\n%s\n%v\n%s\n%v", view, before.Body.String(), beforeSent, after.Body.String(), afterSent)
		}
		if len(beforeSent) == 0 {
			t.Fatalf("setup: an unmarked read of view %q in a process of its own sent GitHub nothing", view)
		}
		if marked.Body.String() != before.Body.String() {
			t.Errorf("the marked read of view %q answered\n%s\nwant the unmarked read's\n%s", view, marked.Body.String(), before.Body.String())
		}
		if !slices.Equal(markedSent, beforeSent) {
			t.Errorf("the marked read of view %q sent GitHub %v, want the unmarked read's %v", view, markedSent, beforeSent)
		}
	}
}
