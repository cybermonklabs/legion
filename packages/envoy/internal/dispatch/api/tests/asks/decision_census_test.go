//go:build testhooks

package asks_test

import (
	"context"
	"crypto/rand"
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/facts"
)

func requireReadingParent(t *testing.T, database *store.Store, document apitest.DecisionDocument, reading, want string) {
	t.Helper()
	var parent *string
	if err := database.Pool.QueryRow(context.Background(), `
		select parent_block_id from document_blocks where artifact_id = $1 and block_id = $2
	`, document.Id, reading).Scan(&parent); err != nil {
		t.Fatalf("read the row of the reading %s: %v", document.Address(reading), err)
	}
	if parent == nil || *parent != want {
		t.Fatalf("the row of the reading %s names the parent %v, want the ask block %s holding it", document.Address(reading), parent, want)
	}
}

func TestTheCensusReadsAReadingInAnAnsweredAskAsTheAskBlocksChild(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	documents := deps.Docs.(*docs.Service)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateSpecIssue(t, handler, "CORE", ":::requirement{#r1}\nOne.\n:::\n")
	const question = "Which transport?\n\n- REST: Plain HTTP\n- gRPC: Streaming\n"
	apitest.UploadAs(t, handler, issue.Key, "asks.md", ":::ask{#a1 urgency=\"med\" multiple=\"false\" shaped=\"dispatch://"+issue.Key+"/spec#b-r1\"}\n"+question+":::\n", "alice")
	apitest.SettleIssue(t, documents, issue.Key)
	askID := apitest.BlockAskID(t, handler, issue.Key, "a1")
	apitest.AnswerDecisionBlock(t, handler, askID, "bob", []string{"REST"}, "Plain HTTP for now.", nil)

	apitest.UploadAs(t, handler, issue.Key, "asks.md", "::::ask{#a1 urgency=\"med\" multiple=\"false\" shaped=\"dispatch://"+issue.Key+"/spec#b-r1\"}\n"+question+
		"\n:::reading{#g1}\nThe agent reads it as REST for every service.\n:::\n::::\n", "alice")
	own := apitest.ReadDecisionDocument(t, database, issue.Key, "asks-md")
	requireTypedNode(t, database, "a reading in the answered ask", own.Address("g1"), refs.ReadingSupertag, graphstore.KindAsk, askID)
	requireReadingParent(t, database, own, "g1", "a1")

	apitest.UploadAs(t, handler, issue.Key, "copy.md", "::::ask{#a1 urgency=\"med\" multiple=\"false\"}\n"+question+
		"\n:::reading{#g2}\nThe agent reads the copied answer as REST.\n:::\n::::\n", "alice")
	copied := apitest.ReadDecisionDocument(t, database, issue.Key, "copy-md")
	requireTypedNode(t, database, "a reading in a copy of the answered ask", copied.Address("g2"), refs.ReadingSupertag, graphstore.KindAsk, askID)
	requireReadingParent(t, database, copied, "g2", "a1")

	report := apitest.RequireTheCensusAgreesOver(t, database, "over readings in an answered ask and in its copy",
		"block", "reading_parent", "shaped", "ask_parent", "ask_anchor", "ask_answer")
	for _, kind := range report.Kinds {
		if kind.Kind == "reading_parent" && kind.Rows != 2 {
			t.Errorf("reading_parent read %d rows, want the two readings this test wrote", kind.Rows)
		}
	}
}

func TestTheCensusHoldsAnAgentWhoseOnlyActsAreADecisionAndAReading(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	ctx := context.Background()
	asBob := func(method, path string, body any) {
		t.Helper()
		if response := rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, method, path, body, "", ""), "bob")); response.Code != http.StatusCreated {
			t.Fatalf("%s %s as bob: status=%d body=%s", method, path, response.Code, response.Body.String())
		}
	}
	asBob(http.MethodPost, "/api/v1/projects", map[string]any{"key": apitest.BrokerTestProject, "name": "Broker"})
	asBob(http.MethodPost, "/api/v1/issues", map[string]any{
		"project": apitest.BrokerTestProject, "title": "A decision an agent writes", "spec": ":::requirement{#r1}\nOne.\n:::\n",
	})
	issue := apitest.BrokerTestProject + "-1"

	caller := testserver.NewBrokerCaller(t)
	const token = "a-token-for-the-deciding-agent"
	rig.Broker.Says(token, apitest.LiveNamedToken(caller.Jkt))
	if response := rig.Serve(caller.Presenting(t, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", token, map[string]any{
		"name": "agent.md",
		"content": "::::decision{#d1 shaped=\"dispatch://" + issue + "/spec#b-r1\"}\nThe agent decides.\n\n" +
			":::reading{#g1}\nThe agent reads it so.\n:::\n::::\n",
	})); response.Code != http.StatusCreated {
		t.Fatalf("the agent's upload: status=%d body=%s", response.Code, response.Body.String())
	}
	agent := apitest.ReadDecisionDocument(t, rig.Database, issue, "agent-md")
	apitest.RequireDecidedByNode(t, rig.Database, "the agent's decision", agent.Address("d1"), graphstore.KindSession, apitest.BrokerTestSession)
	if authors := apitest.CurrentTies(t, rig.Database, agent.Address("g1"), graphstore.TupleAuthoredBy); len(authors) != 1 ||
		authors[0].ToKind != graphstore.KindSession || authors[0].ToID != apitest.BrokerTestSession {
		t.Fatalf("the agent's reading states the authored_by %+v, want the session %s", authors, apitest.BrokerTestSession)
	}
	owners, err := graphstore.CurrentOut(ctx, rig.Database.Pool, graphstore.KindSession, apitest.BrokerTestSession, []string{graphstore.TupleAliasOf})
	if err != nil || len(owners) != 1 || owners[0].ToID != apitest.BrokerTestPerson {
		t.Fatalf("the agent's session states the alias_of %+v (%v), want one to %s, the person the broker proved it belongs to", owners, err, apitest.BrokerTestPerson)
	}
	var otherActs int
	if err := rig.Database.Pool.QueryRow(ctx, `
		select (select count(*) from comments where author->>'id' in ($1, $2) or author->>'owner' = $2)
		     + (select count(*) from asks where author->>'id' in ($1, $2) or author->>'owner' = $2)
		     + (select count(*) from ask_followers where session_id = $1)
	`, apitest.BrokerTestSession, apitest.BrokerTestPerson).Scan(&otherActs); err != nil {
		t.Fatalf("count the other acts of the agent and its person: %v", err)
	}
	if otherActs != 0 {
		t.Fatalf("the agent or its person wrote %d comment, ask or follower row(s), want none: the decision and the reading are their only acts", otherActs)
	}
	apitest.RequireTheCensusAgreesOver(t, rig.Database, "over an agent whose only acts are a decision and a reading",
		graphstore.KindSession, graphstore.KindPerson, graphstore.TupleDecidedBy, refs.TupleShaped, "reading_parent")
}

func TestTheCensusHoldsAPersonWhoseAnswerWasTakenOff(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	documents := deps.Docs.(*docs.Service)
	ctx := context.Background()
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateSpecIssue(t, handler, "CORE", "A spec.\n")
	apitest.UploadAs(t, handler, issue.Key, "asks.md", ":::ask{#a1 urgency=\"med\" multiple=\"false\"}\nWhich transport?\n\n- REST: Plain HTTP\n- gRPC: Streaming\n:::\n", "alice")
	apitest.SettleIssue(t, documents, issue.Key)
	askID := apitest.BlockAskID(t, handler, issue.Key, "a1")
	bobNamed := func(what string) {
		t.Helper()
		var answered, node bool
		if err := database.Pool.QueryRow(ctx, `
			select coalesce((select answer->>'user' = 'bob' from asks where id = $1::uuid), false),
			       exists (select 1 from graph_nodes where kind = $2 and id = 'bob' and state = $3)
		`, askID, graphstore.KindPerson, graphstore.StateLive).Scan(&answered, &node); err != nil {
			t.Fatalf("%s: read bob's answer and node: %v", what, err)
		}
		if !node {
			t.Fatalf("%s: bob holds no live node, so this test proves nothing of his", what)
		}
		t.Logf("%s: the asks row names bob's answer %t, and bob's node is live", what, answered)
	}

	apitest.AnswerDecisionBlock(t, handler, askID, "bob", []string{"REST"}, "Plain HTTP for now.", nil)
	bobNamed("after bob's answer")
	apitest.RequireTheCensusAgreesOver(t, database, "after bob's answer", graphstore.KindPerson, "ask_answer")

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the reopen: %v", err)
	}
	defer tx.Rollback(ctx)
	change := asks.Reopened()
	change.Who, change.At, change.Event = model.Actor{Kind: "user", ID: "alice"}, time.Now().UTC(), graphstore.NoEvent
	if settled, err := asks.SettleAtOnce(ctx, tx, askID, change); err != nil || settled.State != asks.StateOpen || settled.Answer != nil {
		t.Fatalf("reopen the ask: %+v, %v; want it open with no answer", settled, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the reopen: %v", err)
	}
	bobNamed("after the reopen")
	report := apitest.RequireTheCensusAgreesOver(t, database, "after the reopen", graphstore.KindPerson)
	for _, kind := range report.Kinds {
		switch {
		case kind.Kind == graphstore.KindPerson && kind.Rows != 2:
			t.Errorf("after the reopen the person kind reads %d rows, want alice, who asked, and bob, whose answer the reopen took off", kind.Rows)
		case kind.Kind == "ask_answer" && (kind.Rows != 0 || kind.Nodes != 0):
			t.Errorf("after the reopen ask_answer reads %d rows and %d nodes, want none: the reopen took the answer off both", kind.Rows, kind.Nodes)
		}
	}
}

func incompressibleText(t *testing.T, n int) string {
	t.Helper()
	const alphabet = "abcdefghijklmnopqrstuvwxyz0123456789"
	text := make([]byte, n)
	if _, err := rand.Read(text); err != nil {
		t.Fatalf("read random bytes: %v", err)
	}
	for index, b := range text {
		text[index] = alphabet[int(b)%len(alphabet)]
	}
	return string(text)
}

func TestTheCensusHoldsTheAuthorOfAnAskPastTheBound(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	ctx := context.Background()
	facts.LetRowsDiffer(t, database.Pool)
	apitest.CreateReferenceAPIProject(t, handler, "LKY")
	slug := incompressibleText(t, 2688)
	var document, refKey string
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (project_key, slug, name, kind, created_by)
		values ('LKY', $1, $1, 'doc', '{"kind":"user","id":"alice"}')
		returning id::text, ref_key
	`, slug).Scan(&document, &refKey); err != nil {
		t.Fatalf("create the long-keyed document: %v", err)
	}
	if graphstore.AddressFits(refKey) {
		t.Fatalf("the document's ref_key fits the store's bound, so this proves nothing")
	}
	asked := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+document+"/asks", map[string]any{
		"question": "Keep the document's long name?",
	}, "bob")
	if asked.Code != http.StatusCreated {
		t.Fatalf("bob asks on the long-keyed document: status=%d body=%s", asked.Code, asked.Body.String())
	}
	askID := apitest.DecodeBody[apitest.WrittenRecord](t, asked).ID
	var marked bool
	if err := database.Pool.QueryRow(ctx, `select node_kind is not null from asks where id = $1::uuid`, askID).Scan(&marked); err != nil {
		t.Fatalf("read the ask's row: %v", err)
	}
	authors, err := graphstore.CurrentOut(ctx, database.Pool, graphstore.KindAsk, askID, []string{graphstore.TupleAuthoredBy})
	if err != nil {
		t.Fatalf("read the ask's authored_by: %v", err)
	}
	_, bobHeld, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, database.Pool, graphstore.KindPerson, "bob")
	if err != nil || marked || !bobHeld || len(authors) != 1 || authors[0].ToID != "bob" {
		t.Fatalf("the ask's row names its node %t, bob holds a node %t (%v), and the ask states the authored_by %+v; want an unmarked row, bob's node and one authored_by to him",
			marked, bobHeld, err, authors)
	}
	report := apitest.RequireTheCensusAgreesOver(t, database, "over an ask past the bound", graphstore.KindPerson)
	for _, kind := range report.Kinds {
		if kind.Kind == "ask_parent" && (kind.PastBound != 1 || kind.Unmarked != 0) {
			t.Errorf("ask_parent counts %d ask(s) past the bound and %d unmarked, want the one ask past the bound and none unmarked",
				kind.PastBound, kind.Unmarked)
		}
	}
}
