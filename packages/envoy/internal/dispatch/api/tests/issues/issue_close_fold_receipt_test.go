//go:build testhooks

package issues_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// newestCloseSeq is the sequence of the issue's newest issue.closed event.
func newestCloseSeq(t *testing.T, rig *testserver.LegionStatusRig, key string) float64 {
	t.Helper()
	var seq int64
	if err := rig.Database.Pool.QueryRow(t.Context(), `select seq from events where issue_key = $1 and type = 'issue.closed'
		order by seq desc limit 1`, key).Scan(&seq); err != nil {
		t.Fatalf("read the newest issue.closed of %s: %v", key, err)
	}
	return float64(seq)
}

// A fold and a managing parent's reasoned cancellation both close a child as cancelled. The daemon
// reads GET /close to learn whether a child it settled was folded, so the read names the request
// the close carries: null for a fold, and the cancellation's own request for a reasoned one.
func TestTheCloseReadNamesNoRequestForAFoldAndTheRequestOfAReasonedCancellation(t *testing.T) {
	t.Parallel()
	rig := childStatusRig(t)
	parent := rig.Issue(t, []string{"legion"}, "", "in_progress")
	rig.PublishRoles(t, parent, testserver.ArchitectOf(apitest.ChildStatusArchitect))
	managing := rig.ProvenSession(t, apitest.ChildStatusArchitect)
	carrier := rig.Issue(t, nil, "", "in_progress")
	readClose := func(t *testing.T, child string) map[string]any {
		t.Helper()
		response := rig.AsPerson(t, http.MethodGet, "/api/v2/issues/"+child+"/close", nil)
		apitest.RequireTaken(t, "read the close of "+child, response, http.StatusOK)
		return apitest.DecodeBody[map[string]any](t, response)
	}

	folded := rig.Issue(t, nil, parent, "testing")
	apitest.RequireTaken(t, "the managing parent folds a child", managing.Send(t, http.MethodPatch, "/api/v2/issues/"+folded, map[string]any{
		"status": "done", "folded_into": carrier, "fold_reason": "The receiving issue carries the remaining work.",
		"expected_sequence": apitest.IssueLastSeq(t, rig.Database, folded),
	}), http.StatusOK)
	fold := readClose(t, folded)
	foldRequest, named := fold["close_request_id"]
	if fold["disposition"] != "cancelled" || fold["folded_into"] != carrier || fold["close_sequence"] != newestCloseSeq(t, rig, folded) {
		t.Fatalf("the fold's close read is %+v, want a cancellation into %s at its close event", fold, carrier)
	}
	if !named || foldRequest != nil {
		t.Fatalf("the fold's close read is %+v, want close_request_id present and null", fold)
	}

	cancelled := rig.Issue(t, nil, parent, "todo")
	path := "/api/v2/issues/" + cancelled + "/close"
	requestID := uuid.NewString()
	body := map[string]any{"request_id": requestID, "expected_revision": apitest.IssueLastSeq(t, rig.Database, cancelled)}
	testserver.WantCloseError(t, managing.Send(t, http.MethodPost, path, body), apicode.CloseCallerForbidden)
	const reason = "The child will not deliver its work."
	body["reason"] = reason
	stranger := rig.ProvenSession(t, "ses-not-the-parents-architect")
	testserver.WantCloseError(t, stranger.Send(t, http.MethodPost, path, body), apicode.CloseCallerForbidden)
	testserver.WantCloseError(t, rig.AsPerson(t, http.MethodPost, path, body), apicode.CloseCallerForbidden)
	daemon := rig.Credential(t, apitest.LegionDaemonToken)
	testserver.WantCloseError(t, daemon.Send(t, http.MethodPost, path, body), apicode.CloseCallerForbidden)
	body["request_id"] = "not-a-uuid"
	testserver.WantCloseError(t, managing.Send(t, http.MethodPost, path, body), apicode.CloseInput)
	body["request_id"] = requestID
	first := managing.Send(t, http.MethodPost, path, body)
	if record := testserver.WantClosed(t, first, core.CloseOutcomeClosedForTest); record.Actor != (core.IssueCloseActorForTest{Kind: "session", ID: apitest.ChildStatusArchitect}) ||
		record.RequestID != requestID || record.Reason != reason {
		t.Fatalf("the cancellation answered %+v, want its architect, request %s and reason %q", record, requestID, reason)
	}
	cancellation := readClose(t, cancelled)
	if cancellation["disposition"] != "cancelled" || cancellation["close_sequence"] != newestCloseSeq(t, rig, cancelled) {
		t.Fatalf("the reasoned cancellation's close read is %+v, want a cancellation at its close event", cancellation)
	}
	if _, target := cancellation["folded_into"]; target || cancellation["close_request_id"] != requestID {
		t.Fatalf("the reasoned cancellation's close read is %+v, want close_request_id %s and no folded_into", cancellation, requestID)
	}

	rig.PublishRoles(t, parent, testserver.ArchitectOf("ses-replacement-architect"))
	if again := managing.Send(t, http.MethodPost, path, body); again.Code != http.StatusOK || !sameCloseRecord(again, first) {
		t.Fatalf("the original architect's replay answered %d %s, want the first answer %s", again.Code, again.Body.String(), first.Body.String())
	}
	body["request_id"] = uuid.NewString()
	testserver.WantCloseError(t, managing.Send(t, http.MethodPost, path, body), apicode.CloseCallerForbidden)
}

// close_request_id names the request of every close that has one: a verified close names its
// request, and a person's ordinary close names none.
func TestTheCloseReadNamesTheRequestOfAVerifiedCloseAndNoneForAnOrdinaryClose(t *testing.T) {
	t.Parallel()
	readClose := func(t *testing.T, rig testserver.CloseRig) map[string]any {
		t.Helper()
		route := *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodGet, Pattern: "/api/v2/issues/" + rig.Issue + "/close"}})
		return apitest.DecodeBody[map[string]any](t, apitest.WantStatus(t, "read the close of "+rig.Issue,
			rig.Serve(rig.Request(t, route, testserver.TourRequest{As: rig.Daemon}, "")), http.StatusOK))
	}

	verified := testserver.NewCloseRig(t, "CRQV")
	verified.ProtectedMerge(t, 70)
	request := uuid.NewString()
	testserver.WantClosed(t, verified.Close(t, verified.Daemon, request, verified.Revision(t)), core.CloseOutcomeClosedForTest)
	if read := readClose(t, verified); read["disposition"] != "verified" || read["close_request_id"] != request {
		t.Fatalf("the verified close read is %+v, want disposition verified and close_request_id %s", read, request)
	}

	ordinary := testserver.NewCloseRig(t, "CRQO")
	ordinary.PatchDone(t, ordinary.Issue)
	read := readClose(t, ordinary)
	named, present := read["close_request_id"]
	if read["disposition"] != "ordinary" || !present || named != nil {
		t.Fatalf("the ordinary close read is %+v, want disposition ordinary and close_request_id present and null", read)
	}
}

func TestAReasonedCancellationSettlesAndWithdrawsTheChildsOpenQuestions(t *testing.T) {
	t.Parallel()
	rig := childStatusRigOn(t, testserver.TestServerOptions{Settle: time.Hour})
	parent := rig.Issue(t, []string{"legion"}, "", "in_progress")
	rig.PublishRoles(t, parent, testserver.ArchitectOf(apitest.ChildStatusArchitect))
	managing := rig.ProvenSession(t, apitest.ChildStatusArchitect)
	child := rig.Issue(t, nil, parent, "todo")
	apitest.RequireTaken(t, "ask a question that cites the parent", managing.Send(t, http.MethodPost, "/api/v1/issues/"+child+"/asks",
		map[string]any{"question": "Does dispatch://" + parent + " still need this child?"}), http.StatusCreated)
	notes := testserver.UploadIssueDocument(t, rig.Handler, child, "notes.md", "The child's notes.\n").ID
	apitest.RequireTaken(t, "write a decision that no settlement read yet", managing.Send(t, http.MethodPost, "/api/v1/artifacts/"+notes+"/edits",
		map[string]any{"ops": []map[string]string{{
			"op": "insert", "after": "end", "markdown": ":::ask{#late-decision urgency=\"high\" multiple=\"false\"}\nShip dispatch://" + parent + " late?\n:::\n",
		}}}), http.StatusOK)
	states := func() (open, resolved int) {
		t.Helper()
		if err := rig.Database.Pool.QueryRow(t.Context(), `
			select count(*) filter (where state = 'open'), count(*) filter (where state = 'resolved') from asks where issue_key = $1
		`, child).Scan(&open, &resolved); err != nil {
			t.Fatalf("read the asks of %s: %v", child, err)
		}
		return open, resolved
	}
	if open, resolved := states(); open != 1 || resolved != 0 {
		t.Fatalf("before the close %s holds %d open and %d resolved asks, want the one posted", child, open, resolved)
	}
	cancel := func() *httptest.ResponseRecorder {
		t.Helper()
		return managing.Send(t, http.MethodPost, "/api/v2/issues/"+child+"/close", map[string]any{
			"request_id": uuid.NewString(), "expected_revision": apitest.IssueLastSeq(t, rig.Database, child), "reason": "The child will not deliver its work.",
		})
	}
	testserver.WantCloseRefused(t, cancel(), apicode.CloseRevisionStale)
	if open, resolved := states(); open != 2 || resolved != 0 {
		t.Fatalf("after the settlement %s holds %d open and %d resolved asks, want the posted one and the decision open", child, open, resolved)
	}
	testserver.WantClosed(t, cancel(), core.CloseOutcomeClosedForTest)
	if open, resolved := states(); open != 0 || resolved != 2 {
		t.Fatalf("after the close %s holds %d open and %d resolved asks, want both withdrawn", child, open, resolved)
	}
}
