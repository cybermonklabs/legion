//go:build !race && testhooks

package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// The xid window tests (INFRA-636, plan test T1) drive each write route through the real handler
// on a fixture the size of the load harness's large specs, and judge the transaction the request
// ran with xidwindowtest's xid rig: from the statement that gave the transaction its xid to its
// COMMIT, no statement-free gap over 5 ms, and no more time in gaps than in statements (plan D6).
// Every measurement declares the shape of the window it shows (xidwindowtest.XidShape): the most
// statements that window may hold and what they are, which the rig holds it to in every build -
// xidwindowtest.XidBatchedWindow for a route whose write phase is one queued batch, and
// xidwindowtest.XidWindowOf for one whose window legitimately holds more. A route that runs an
// advisory read in its transaction (write advice, the claim's Legion-managed walk) is also held
// to running none inside the window (refuseAdvisoryReadsInXidWindow): those reads are queries,
// back to back, which D6 alone would pass. Each request runs under a marked context
// (xidwindowtest.MarkXid), so only the transactions the request itself ran are judged; the server's
// background work shares the pool but not the verdict. The server settles documents only after
// xidFixtureSettlesNothing, past any test's deadline, so no settlement races the measured request,
// except where a route needs settlement to have run first (the block ask). The fixture itself is
// xid_fixture_test.go's.
//
// This file, the route window table's (route_xid_window_test.go and the files of its rows),
// issue_ask_repair_xid_window_test.go and delivery's xid_window_test.go build without the race
// detector (`//go:build !race`). Under it the rig judges no gap (xidwindowtest.XidJudgesGaps) and the
// shape is the same rule in either build, so a race run of these tests proved nothing the plain
// run does not, at about four times the plain run's cost: this package's api_alone_test and
// delivery's delivery_alone_test, each by the prefix TestXidWindow, run them alone in the plain
// build, judging shape and gaps both.
//
// Seeding the fixture is most of what a window test would cost: twenty anchored writes on a 40 KB
// spec, each of which renders the spec, about fifteen seconds of a race-built run on a two-core
// pod against well under one for the measured request. So each fixture is seeded once per test
// binary, into a filled template every fixture of its seeding clones (newXidFixture,
// storetest.OpenFilled), and the measurements run as steps on as few fixtures as their requests
// allow (runXidSteps), each step a subtest that seeds what its own request needs, waits for the
// work that seeding left running to end and measures that request alone. A step anchors its
// writes on a spare cell of its own (takeSpare) and acts on a seed item no other step touches, so
// it meets the fixture as a fixture of its own would show it,
// plus the rows the steps before it added beside its own; and the steps of a run are ordered so
// that no step meets a state that would send its request down another path: the anchored writes
// before the spec is versioned, the versions before an approval request is open (every version
// moves an open request, a path of its own on the route window table), and the claim last. A
// measurement whose request needs what no run can leave it - a spec its approver approved, a
// request over two documents, a document store that fails a load, an ask a step before it closed
// - keeps a fixture of its own.

// advisoryStatement opens the savepoint of each advisory read a write runs in its transaction: a
// session's write advice (writeAdvice, write_advice.go) and a claim's Legion-managed walk
// (claimLegionManagedStatus, issue_claim.go). Each bounds its queries with it.
const advisoryStatement = "set local statement_timeout = '500ms'"

// xidDeliverySessions is the fake listener's one live session, s1, the recipient every delivery
// window test is measured on.
const xidDeliverySessions = `[{"session_id":"s1","title":"planner","dir":"/w/legion","machine_id":"m1","roles":[],"capabilities":["aside","btw","steer"],"last_seen":42}]`

// xidSessionReply is the mentioned session answering one delivery attempt, as its host answers
// the frame it was handed.
func xidSessionReply(t *testing.T, h http.Handler, path string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	body["actor"] = map[string]any{"kind": "session", "id": "s1"}
	return bearerRequest(t, h, http.MethodPost, path, body)
}

// xidCitingBody is a reply body that makes its index do every piece of document work a body can
// ask of it: it writes issueKey bare, so the index resolves a reference and stores an edge for
// it, and a `#id`, so the index reads the document the reply belongs to - the issue's spec, of
// the harness's size - and scans its lines for question blocks (refs.QuestionMap). A body citing
// neither sends neither read, so a window measured on one proves nothing about where the index
// runs.
func xidCitingBody(text, issueKey string) string {
	return text + " " + issueKey + " says so, and #migration-scope is the block to read."
}
