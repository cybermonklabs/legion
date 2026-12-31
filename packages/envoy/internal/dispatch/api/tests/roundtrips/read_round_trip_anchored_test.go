//go:build testhooks

package roundtrips_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

//nolint:paralleltest // the round-trip tests append to one ROUND_TRIP_REPORT file.
func TestTheReadsOfAnAnchoredRootSendOneCountOnEachPool(t *testing.T) {
	testAnchoredRoundTrips(t, false)
}

//nolint:paralleltest // the round-trip tests append to one ROUND_TRIP_REPORT file.
func TestTheReadsOfAnAnchoredRootSendOneCountOnEachPoolAtACut(t *testing.T) {
	testAnchoredRoundTrips(t, true)
}

func testAnchoredRoundTrips(t *testing.T, atCut bool) {
	t.Helper()
	when, forms := "present", []routedRoundTripRead{{apitest.SingleAskRoute, ""}, {v2AskRoute, "include=thread"}, {apitest.V1CommentRoute, ""}, {apitest.V2CommentRoute, ""}}
	if atCut {
		when, forms = "cut", []routedRoundTripRead{{apitest.SingleAskRoute, ""}, {apitest.V1CommentRoute, ""}}
	}
	database := storetest.Open(t)
	seed, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: database, Settle: time.Hour})
	issue := apitest.CreateInteractionIssue(t, seed, "RANCHOR", "Anchored roots", "Before it.\n\nThe passage of the anchor.\n").Key
	path, anchor := "/api/v1/issues/"+issue, map[string]any{"artifact": "spec", "quote": "The passage"}
	reply := func(i int) []string { return []string{fmt.Sprintf("Anchored reply %04d.", i)} }
	corpus := threadCorpus{ask: createRoundTripAsk(t, seed, path+"/asks", map[string]any{"question": "Which passage?", "actor": apitest.SessionActor(), "anchor": anchor})}
	root := apitest.CreateThreadComment(t, seed, issue, map[string]any{"body": "This passage.", "anchor": anchor}, "bob")
	if root.Anchor == nil || root.Anchor.NamesNoBlock() {
		t.Fatalf("the anchored comment names no block: %+v", root.Anchor)
	}
	corpus.comment = root.ID
	replies := []model.Comment{
		apitest.SessionComment(t, seed, path+"/comments", map[string]any{"body": reply(0)[0], "ask_id": corpus.ask}),
		apitest.CreateThreadComment(t, seed, issue, map[string]any{"body": reply(0)[0], "reply_to": corpus.comment}, "bob"),
	}
	testserver.AwaitBackgroundWrites(t, served)

	table, counts, held := roundTripTable(t, atCut), map[string]readCounts{}, 1
	for _, n := range []int{1, 1000} {
		for _, written := range replies {
			copyRoundTripUnit(t, database, roundTripUnit{ids: []string{written.ID}, tokens: reply(0)}, held, n, reply)
		}
		held = n
		var cut asof.Cut
		if atCut {
			cut = apitest.DatabaseCut(t, database)
		}
		names, descriptions := testserver.RoundTripStatementNames(t, cut)
		for _, form := range forms {
			row := roundTripRowOf(t, form.pattern, form.query)
			target := row.Target(corpus)
			if atCut {
				target = testserver.WithAsOf(t, target, cut)
			}
			t.Run(fmt.Sprintf("n=%d/%s", n, row.label()), func(t *testing.T) {
				answer := apitest.DispatchRequest(t, seed, http.MethodGet, target, nil, "alice").Body.String()
				if strings.Contains(answer, `"anchor_block":`) == atCut {
					t.Errorf("the answer holds its anchor's block: %t, want %t: %.400s", atCut, !atCut, answer)
				}
				apitest.RequireSeedCount(t, "replies of the anchored root", strings.Count(answer, "Anchored reply "), n)
				rig := testserver.NewReadWireRig(t, database, 2, testserver.TestServerOptions{})
				rig.AnchoredRoot, rig.ReadsDocuments = true, !atCut
				first, second := rig.Acquire(t), rig.Acquire(t)
				first.Release()
				second.Release()
				stages, status, code := row.expected(when)
				runRoundTripRead(t, rig, table, row, row.label()+" (anchored to a passage)", apitest.SightGateStages, stages, status, code, target, n, when, names, descriptions, counts)
			})
		}
	}
}
