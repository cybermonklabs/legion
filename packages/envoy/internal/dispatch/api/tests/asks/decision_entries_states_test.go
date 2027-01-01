//go:build testhooks

package asks_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
)

func TestTheDecisionsReadListsADecisionAnAskAndAReadingAtEveryStateButGone(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	documents := deps.Docs.(*docs.Service)
	ctx := context.Background()
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateSpecIssue(t, handler, "CORE", "A spec.\n")
	apitest.UploadAs(t, handler, issue.Key, "asks.md", ":::"+readingA1+":::\n", "alice")
	apitest.SettleIssue(t, documents, issue.Key)
	askID := apitest.BlockAskID(t, handler, issue.Key, "a1")
	apitest.AnswerDecisionBlock(t, handler, askID, "bob", []string{"REST"}, "REST, until a client streams.", nil)
	apitest.AgentUploadAs(t, handler, issue.Key, "choices.md",
		"::::decision{#d1}\nWe ship REST first.\n\n:::reading{#g1}\nThe agent reads it as REST for every service.\n:::\n::::\n", nil)
	choices := apitest.ReadDecisionDocument(t, database, issue.Key, "choices-md")
	d1, g1 := choices.Address("d1"), choices.Address("g1")
	decisionNode, askNode := refs.BlockNodeKind+":"+d1, graphstore.KindAsk+":"+askID

	requireListed := func(when, state string) {
		t.Helper()
		entries := testserver.ReadEntries(t, handler, issue.Key)
		decision := testserver.RequireEntry(t, entries, when+": the decision", decisionNode)
		ask := testserver.RequireEntry(t, entries, when+": the ask", askNode)
		readings := entryReadings(decision)
		if len(readings) != 1 || !strings.HasPrefix(readings[0], g1+"<-") {
			t.Errorf("%s: the decision answers the readings %v, want g1, %s", when, readings, g1)
		}
		if decision.State != state || ask.State != state {
			t.Errorf("%s: the decision answers the state %q and the ask %q, want %q", when, decision.State, ask.State, state)
		}
		if len(decision.Readings) == 1 && decision.Readings[0].State != state {
			t.Errorf("%s: the reading g1 answers the state %q, want %q", when, decision.Readings[0].State, state)
		}
	}
	requireListed("all three live", graphstore.StateLive)

	addresses := []string{d1, g1, graphstore.KindAsk + "/" + askID}
	for _, address := range addresses {
		if response := apitest.WriteStateAs(t, handler, issue.Key, address, graphstore.StateProposed, "alice"); response.Code != http.StatusOK {
			t.Fatalf("write proposed on %s: status=%d body=%s", address, response.Code, response.Body.String())
		}
	}
	requireListed("all three proposed", graphstore.StateProposed)
	for _, address := range addresses {
		response := apitest.DispatchRequest(t, handler, http.MethodPost, apitest.StatePath(issue.Key, address, "settle"), nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("settle %s: status=%d body=%s", address, response.Code, response.Body.String())
		}
	}
	requireListed("all three settled", graphstore.StateSettled)
	for _, address := range addresses {
		if response := apitest.WriteStateAs(t, handler, issue.Key, address, graphstore.StateOvertaken, "alice"); response.Code != http.StatusOK {
			t.Fatalf("write overtaken on %s: status=%d body=%s", address, response.Code, response.Body.String())
		}
	}
	requireListed("all three overtaken", graphstore.StateOvertaken)

	apitest.AgentUploadAs(t, handler, issue.Key, "drops.md", ":::decision{#d1}\nKeep one.\n:::\n\n:::decision{#d2}\nDrop one.\n:::\n", nil)
	drops := apitest.ReadDecisionDocument(t, database, issue.Key, "drops-md")
	if indexed := apitest.BlockIndexVersion(t, database, drops.Id); indexed == nil || *indexed != 1 {
		t.Fatalf("the first version of drops.md is indexed at %v, want 1, by its own write", indexed)
	}
	kept, dropped := refs.BlockNodeKind+":"+drops.Address("d1"), refs.BlockNodeKind+":"+drops.Address("d2")
	if response := apitest.WriteStateAs(t, handler, issue.Key, drops.Address("d2"), graphstore.StateProposed, "alice"); response.Code != http.StatusOK {
		t.Fatalf("write proposed on d2: status=%d body=%s", response.Code, response.Body.String())
	}
	testserver.RequireEntry(t, testserver.ReadEntries(t, handler, issue.Key), "the proposed d2", dropped)
	apitest.AgentUploadAs(t, handler, issue.Key, "drops.md",
		strings.Repeat("- x\n", apitest.ItemsOverTheBlockBound)+"\n:::decision{#d1}\nKeep one.\n:::\n", nil)
	if indexed := apitest.BlockIndexVersion(t, database, drops.Id); indexed != nil {
		t.Fatalf("the second version of drops.md is indexed at %d, want it owed: no block index runs past the bound", *indexed)
	}
	node, held, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, database.Pool, refs.BlockNodeKind, drops.Address("d2"))
	if err != nil || !held || node.State != graphstore.StateGone {
		t.Errorf("the proposed d2 the deferred version dropped is held %t at the state %q (%v), want gone", held, node.State, err)
	}
	entries := testserver.ReadEntries(t, handler, issue.Key)
	testserver.RequireEntry(t, entries, "the kept d1 after the deferred version", kept)
	if listed := slices.ContainsFunc(entries, func(entry issues.DecisionEntryForTest) bool { return testserver.EntryKey(entry) == dropped }); listed {
		t.Errorf("the Decisions read still lists %s, which the deferred version dropped", dropped)
	}
}
