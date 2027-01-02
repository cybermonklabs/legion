//go:build testhooks

package graph_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// TestNoCheckServesARequirementAboveYet reads one store through two servers: one that opens the
// writes that make a check serve a requirement of an issue above its own, as a test server may,
// and one of this release, which opens them on no issue. The second refuses a create of a check
// serving a requirement above, one serving a requirement above beside one of its own issue, and a
// set that adds a requirement above, each 400 NODE_OPERATION_INPUT naming the issue, and stores no
// node, no tuple and no node.changed. It still writes a check serving a requirement of its own
// issue, and a set that keeps a link the first server made. Once the issue above deletes the only
// requirement a check below serves, each server takes a write of the issue below that leaves that
// check as it is.
// If this test fails because it is brittle, delete it.
func TestNoCheckServesARequirementAboveYet(t *testing.T) {
	t.Parallel()
	rig := newChildServesRig(t)
	held := rig
	held.handler, _, _ = testserver.NewTestServer(t, testserver.TestServerOptions{Store: rig.database})
	above := rig.requirement("alice", rig.source())
	child := rig.newIssue("an issue under it", map[string]string{
		"project": "TREE", "title": "A tree under it", "spec": "Its spec.\n", "parent": rig.issue})
	childSource := rig.sourceIn(child)
	own := rig.requirementIn(child, "The child's **own** statement.")
	mine := held.checkMade("a check of the issue below serving its own requirement", child, "alice",
		"It runs.", childSource, own)
	stored := func() [3]int64 {
		t.Helper()
		return [3]int64{
			apitest.CountRows(t, rig.database, `select count(*) from graph_nodes where kind in ('requirement', 'check')`),
			apitest.CountRows(t, rig.database, `select count(*) from graph_tuples`),
			int64(len(nodeChangedEvents(t, rig.database, child))),
		}
	}
	before := stored()
	for name, send := range map[string]func() *httptest.ResponseRecorder{
		"a check serving the requirement above": func() *httptest.ResponseRecorder {
			return held.checkIn(child, "alice", "It runs.", childSource, above.Address)
		},
		"a check serving the requirement above beside its own": func() *httptest.ResponseRecorder {
			return held.checkIn(child, "alice", "It runs.", childSource, own, above.Address)
		},
		"a set adding the requirement above": func() *httptest.ResponseRecorder {
			return held.sendTo(child, "alice", nodeOp("set", mine, "serves", []string{own, above.Address}))
		},
	} {
		response := send()
		answer := apitest.DecodeBody[apitest.RefusalAnswer](t, response)
		if response.Code != http.StatusBadRequest || answer.Code != "NODE_OPERATION_INPUT" ||
			!strings.Contains(answer.Error, "issue "+child+" takes no check that serves a requirement of an issue above it yet") {
			t.Errorf("%s through the server of this release answers status=%d body=%s, want 400 NODE_OPERATION_INPUT saying %s takes no such check yet",
				name, response.Code, response.Body.String(), child)
		}
	}
	if after := stored(); after != before {
		t.Errorf("the held writes leave %v nodes, tuples and node.changed events, want %v", after, before)
	}
	linked := rig.checkMade("a check the opening server links to the requirement above", child, "alice",
		"The page draws **both** statements.", childSource, above.Address, own)
	if response := held.sendTo(child, "alice", nodeOp("set", linked, "serves", []string{above.Address})); response.Code != http.StatusOK {
		t.Fatalf("a set through the server of this release keeping the link above: status=%d body=%s, want 200",
			response.Code, response.Body.String())
	}
	held.write("the issue above deletes the only requirement the check below serves", "alice", nodeOp("delete", above))
	for name, server := range map[string]nodeOperationsRig{"the opening server": rig, "the server of this release": held} {
		response := server.sendTo(child, "alice", map[string]any{"op": "create", "kind": "requirement",
			"text": "A write below goes on.", "under": childSource})
		if response.Code != http.StatusOK {
			t.Errorf("a write of the issue below through %s after the requirement above went: status=%d body=%s, want 200",
				name, response.Code, response.Body.String())
		}
	}
}
