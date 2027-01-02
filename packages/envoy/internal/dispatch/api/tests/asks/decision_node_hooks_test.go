//go:build testhooks

package asks_test

import (
	"context"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// If this test fails because it is brittle, delete it.
func TestDecisionNodeCarriesItsTuplesAndItsCertainty(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour, BrowserPeers: true})
	documents := deps.Docs.(*docs.Service)
	ctx := context.Background()

	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateSpecIssue(t, handler, "CORE", ":::requirement{#r1}\nOne.\n:::\n\n:::requirement{#r2}\nTwo.\n:::\n\n"+
		":::requirement{#r3}\nThree.\n:::\n\n:::decision{#f1 decided_by=\"bob\"}\nThe first document decides.\n:::\n")
	spec := apitest.ReadDecisionDocument(t, database, issue.Key, "spec")
	requireDecidedBy(t, database, "the issue's first document", spec.Address("f1"), "alice")
	apitest.RequireValue(t, database, spec.Address("f1"), refs.ValueUncertainty, "")
	apitest.RequireValue(t, database, spec.Address("f1"), refs.ValueUncertaintyReason, "")

	apitest.UploadAs(t, handler, issue.Key, "asks.md", ":::ask{#a1 urgency=\"med\" multiple=\"false\" shaped=\"dispatch://"+issue.Key+"/spec#b-r1\"}\n"+
		"Which transport?\n\n- REST: Plain HTTP\n- gRPC: Streaming\n:::\n", "alice")
	apitest.SettleIssue(t, documents, issue.Key)
	askID := apitest.BlockAskID(t, handler, issue.Key, "a1")
	askShaped, err := graphstore.CurrentOut(ctx, database.Pool, graphstore.KindAsk, askID, []string{graphstore.TupleShaped})
	if err != nil {
		t.Fatalf("read the shaped of the ask %s: %v", askID, err)
	}
	var opened int64
	var openedPayload model.ReferenceChangesPayload
	if err := database.Pool.QueryRow(ctx, `select id, payload from events where type = 'ask.opened' and payload->>'id' = $1`, askID).Scan(&opened, &openedPayload); err != nil {
		t.Fatalf("read the ask.opened of %s: %v", askID, err)
	}
	if !slices.ContainsFunc(openedPayload.ReferencesChanged, func(changed model.ChangedReference) bool {
		return changed.Kind == refs.BlockNodeKind && changed.ID == issue.Key+"/spec#r1"
	}) {
		t.Errorf("the ask.opened of %s names the changed references %+v, want the block %s/spec#r1 its shaped tie reaches", askID, openedPayload.ReferencesChanged, issue.Key)
	}
	if len(askShaped) != 1 || askShaped[0].ToKind != refs.BlockNodeKind || askShaped[0].ToID != issue.Key+"/spec#r1" {
		t.Fatalf("the ask %s states the shaped %+v once its settlement opened it, want one tuple to %s/spec#r1", askID, askShaped, issue.Key)
	}
	var marked int
	if err := database.Pool.QueryRow(ctx, `
		select count(*) from block_refs
		where block_id = 'a1' and kind = 'shaped' and node_kind = $1 and node_address = $2 and to_id = $3
	`, graphstore.KindAsk, askID, issue.Key+"/spec#r1").Scan(&marked); err != nil {
		t.Fatalf("read the new ask's shaped row: %v", err)
	}
	if marked != 1 {
		t.Fatalf("the new ask's shaped has %d block_refs rows marked ('ask', %s), want one", marked, askID)
	}
	apitest.AnswerDecisionBlock(t, handler, askID, "alice", []string{"REST"}, "", nil)
	apitest.RequireRefused(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
		"name": "asks.md", "content": ":::ask{#a1 urgency=\"med\" multiple=\"false\" uncertainty=\"low\"}\nWhich transport?\n\n- REST: Plain HTTP\n- gRPC: Streaming\n:::\n",
		"precondition": apitest.UploadBaseNamed(t, handler, "/api/v1/issues/"+issue.Key+"/artifacts", "asks.md"),
	}, "alice"), http.StatusBadRequest, "INVALID_MARKDOWN", `attribute "uncertainty"`)
	refusal := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
		"name": "asks.md", "content": ":::ask{#a1 urgency=\"med\" multiple=\"false\" uncertainty=\"low\"}\nWhich transport?\n\n- REST: Plain HTTP\n- gRPC: Streaming\n:::\n",
		"precondition": apitest.UploadBaseNamed(t, handler, "/api/v1/issues/"+issue.Key+"/artifacts", "asks.md"),
	}, "alice")
	for _, never := range []string{"alice", "answer", "content", "paragraph"} {
		if strings.Contains(refusal.Body.String(), never) {
			t.Errorf("the refusal of uncertainty on the answered ask names %q, want the undeclared attribute alone: %s", never, refusal.Body.String())
		}
	}

	shaped := "dispatch://" + issue.Key + "/spec#b-r1 dispatch://" + issue.Key + "/spec#b-r2 dispatch://" + issue.Key + "/spec#b-r3"
	decided := "::::decision{#d1 shaped=\"" + shaped + "\" from_ask=\"dispatch://" + issue.Key + "/ask/" + askID +
		"\" uncertainty=\"low\" uncertainty_reason=\"A client that needs streaming would change it.\" decided_by=\"bob\"}\nWe chose REST.\n\n" +
		":::reading{#g1}\nThe agent reads it as REST for every service.\n:::\n::::\n\n"
	upload := decided + ":::decision{#u1 decided_by=\"bob\" kept_by=\"user:mallory\" kept_text_sum=\"forged\"}\nThe upload decides.\n:::\n"
	apitest.UploadAs(t, handler, issue.Key, "choices.md", upload, "alice")
	decisions := apitest.ReadDecisionDocument(t, database, issue.Key, "choices-md")
	d1 := decisions.Address("d1")
	apitest.RequireSupertag(t, database, d1, "decision")
	apitest.RequireSupertag(t, database, decisions.Address("g1"), "reading")
	shapedTies := apitest.CurrentTies(t, database, d1, graphstore.TupleShaped)
	if len(shapedTies) != 3 {
		t.Fatalf("d1 states %d shaped tuples, want one for each of the three requirements: %+v", len(shapedTies), shapedTies)
	}
	for index, tuple := range shapedTies {
		if want := issue.Key + "/spec#r" + string(rune('1'+index)); tuple.ToKind != refs.BlockNodeKind || tuple.ToID != want {
			t.Errorf("shaped tuple %d of d1 reaches %s/%s, want block %s", index+1, tuple.ToKind, tuple.ToID, want)
		}
	}
	if parents := apitest.CurrentTies(t, database, d1, graphstore.TuplePartOf); len(parents) != 1 || parents[0].ToKind != "artifact" || parents[0].ToID != decisions.RefKey {
		t.Errorf("d1 states the part_of %+v, want one, to its document %s: its placement and its shaped stay apart", parents, decisions.RefKey)
	}
	fromAsk := apitest.CurrentTies(t, database, d1, graphstore.TupleFromAsk)
	if len(fromAsk) != 1 || fromAsk[0].ToKind != graphstore.KindAsk || fromAsk[0].ToID != askID {
		t.Fatalf("d1 states the from_ask %+v, want the ask %s", fromAsk, askID)
	}
	requireDecidedBy(t, database, "the upload", d1, "alice")
	entries := testserver.ReadEntries(t, handler, issue.Key)
	if entry := testserver.RequireEntry(t, entries, "d1", refs.BlockNodeKind+":"+d1); !slices.Equal(entry.FromAsk, []string{askID}) {
		t.Errorf("d1's entry answers the from_ask %v, want the ask %s its from_ask tuple reaches", entry.FromAsk, askID)
	}
	if entry := testserver.RequireEntry(t, entries, "the ask d1 settles", graphstore.KindAsk+":"+askID); entry.FromAsk == nil || len(entry.FromAsk) != 0 {
		t.Errorf("the ask's own entry answers the from_ask %v, want [] (not null)", entry.FromAsk)
	}
	apitest.RequireValue(t, database, d1, refs.ValueUncertainty, "low")
	apitest.RequireValue(t, database, d1, refs.ValueUncertaintyReason, "A client that needs streaming would change it.")
	if parents := apitest.CurrentTies(t, database, decisions.Address("g1"), graphstore.TuplePartOf); len(parents) != 1 || parents[0].ToID != d1 {
		t.Errorf("the reading g1 states the part_of %+v, want d1, the decision it reads", parents)
	}
	if authors := apitest.CurrentTies(t, database, decisions.Address("g1"), graphstore.TupleAuthoredBy); len(authors) != 1 || authors[0].ToID != "alice" {
		t.Errorf("the reading g1 states the authored_by %+v, want alice, whose credential the write proved", authors)
	}
	requireDecidedBy(t, database, "the upload", decisions.Address("u1"), "alice")
	apitest.RequireValue(t, database, decisions.Address("u1"), refs.ValueUncertainty, "")
	apitest.RequireValue(t, database, decisions.Address("u1"), refs.ValueUncertaintyReason, "")

	apitest.RequireAgentWrite(t, "an agent's upload", apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
		"name": "agent.md", "content": ":::decision{#s1 decided_by=\"alice\" kept_by=\"user:mallory\" kept_text_sum=\"forged\"}\nThe agent decides.\n:::\n", "actor": apitest.SessionActor(),
	}), http.StatusCreated)
	agent := apitest.ReadDecisionDocument(t, database, issue.Key, "agent-md")
	apitest.RequireDecidedByNode(t, database, "an agent's upload claiming alice", agent.Address("s1"), graphstore.KindSession, apitest.DecidingSession)
	apitest.RequireValue(t, database, agent.Address("s1"), refs.ValueUncertainty, "")
	apitest.RequireValue(t, database, agent.Address("s1"), refs.ValueUncertaintyReason, "")

	markdown := testserver.DocumentMarkdown(t, handler, decisions.Id)
	if !strings.Contains(markdown, `shaped="`+shaped+`"`) || strings.Contains(markdown, "decided_by") {
		t.Fatalf("choices.md reads back as\n%s\nwant d1's shaped rendered as serves is, %q, and no decided_by", markdown, `shaped="`+shaped+`"`)
	}
	apitest.UploadAs(t, handler, issue.Key, "choices.md", markdown, "alice")
	history, err := graphstore.History(ctx, database.Pool, refs.BlockNodeKind, d1, graphstore.TupleShaped)
	if err != nil {
		t.Fatalf("read the history of d1's shaped: %v", err)
	}
	for _, tuple := range history {
		if !tuple.Asserted {
			t.Errorf("uploading choices.md's own markdown retracted d1's shaped tuple to %s", tuple.ToID)
		}
	}
	if len(history) != 3 || len(apitest.CurrentTies(t, database, d1, graphstore.TupleShaped)) != 3 {
		t.Errorf("d1's shaped history holds %d tuples, want the three its first write appended and no other", len(history))
	}

	apitest.UploadAs(t, handler, issue.Key, "choices.md", decided+":::decision{#u1 decided_by=\"carol\"}\nThe upload decides again.\n:::\n", "alice")
	requireDecidedBy(t, database, "an upload claiming carol", decisions.Address("u1"), "alice")
	apitest.UploadAs(t, handler, issue.Key, "choices.md", decided+":::decision{#u1}\nBob rewords the upload's decision.\n:::\n", "bob")
	requireDecidedBy(t, database, "another writer's upload", decisions.Address("u1"), "alice")

	if _, err := database.Pool.Exec(ctx, `update document_block_versions set version = null where artifact_id = $1`, decisions.Id); err != nil {
		t.Fatalf("leave choices.md owed its block index: %v", err)
	}
	var owed int
	if err := database.Pool.QueryRow(ctx, `select count(*) from document_block_versions where version is null`).Scan(&owed); err != nil || owed != 1 {
		t.Fatalf("%d documents are owed their block index (%v), want choices.md alone", owed, err)
	}
	tick, err := documents.ReconcileBlockIndex(ctx, docs.BlockIndexCursors{}, nil)
	if err != nil {
		t.Fatalf("run the block-index reconciliation: %v", err)
	}
	newest := apitest.LatestVersion(t, database, decisions.Id).Number
	var indexed int
	if err := database.Pool.QueryRow(ctx, `select coalesce(version, 0) from document_block_versions where artifact_id = $1`, decisions.Id).Scan(&indexed); err != nil {
		t.Fatalf("read the version choices.md is indexed at: %v", err)
	}
	if tick.Documents != 1 || tick.LiveAhead != 0 || tick.OwedDocuments != 0 || indexed != newest {
		t.Fatalf("the index pass read %+v and left choices.md indexed at version %d (0 for owed), want it to index that one document at its newest version %d and leave none owed",
			tick, indexed, newest)
	}
	t.Logf("the index pass indexed %d document, choices.md at version %d, and left %d owed", tick.Documents, indexed, tick.OwedDocuments)
	if held := apitest.CurrentTies(t, database, d1, graphstore.TupleFromAsk); len(held) != 1 || held[0].ToID != askID {
		t.Errorf("after an index pass d1 states the from_ask %+v, want the ask %s still standing", held, askID)
	}
	requireDecidedBy(t, database, "an index pass", d1, "alice")
	requireDecidedBy(t, database, "an index pass", decisions.Address("u1"), "alice")

	testserver.EditSpec(t, handler, issue.Key, []map[string]any{
		{"op": "retype", "block": "f1", "type": "decision", "attributes": map[string]any{"decided_by": "carol"}},
		{"op": "insert", "after": "end", "markdown": "The spec grows.\n"},
	})
	requireDecidedBy(t, database, "the first document's decision after a claim of carol", spec.Address("f1"), "alice")

	created := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "CORE", "title": "Quarterly hiring forecast", "actor": apitest.SessionActor(),
		"spec": ":::decision{#s3 decided_by=\"alice\"}\nThe agent's first document decides.\n:::\n",
	})
	apitest.RequireAgentWrite(t, "an agent's issue", created, http.StatusCreated)
	agentSpec := apitest.ReadDecisionDocument(t, database, apitest.DecodeBody[model.Issue](t, created).Key, "spec")
	apitest.RequireDecidedByNode(t, database, "an agent's first document claiming alice", agentSpec.Address("s3"), graphstore.KindSession, apitest.DecidingSession)
	apitest.RequireValue(t, database, agentSpec.Address("s3"), refs.ValueUncertainty, "")

	apitest.UploadAs(t, handler, issue.Key, "editor.md", "The editor decides.\n", "alice")
	editor := apitest.ReadDecisionDocument(t, database, issue.Key, "editor-md")
	paragraph := testserver.BlockIDsByText(t, handler, editor.Id)["The editor decides."]
	testserver.EditIssueDocument(t, handler, issue.Key, "editor-md", []map[string]any{{"op": "retype", "block": paragraph, "type": "decision", "attributes": map[string]any{"decided_by": "bob", "kept_by": "mallory", "kept_text_sum": "forged"}}})
	requireDecidedBy(t, database, "the editor operation", editor.Address(paragraph), "alice")
	apitest.RequireValue(t, database, editor.Address(paragraph), refs.ValueUncertainty, "")
	testserver.EditIssueDocument(t, handler, issue.Key, "editor-md", []map[string]any{
		{"op": "retype", "block": paragraph, "type": "decision", "attributes": map[string]any{"decided_by": "carol"}},
		{"op": "insert", "after": "end", "markdown": "More.\n"},
	})
	requireDecidedBy(t, database, "an editor operation claiming carol", editor.Address(paragraph), "alice")
	testserver.EditIssueDocumentAs(t, handler, issue.Key, "editor-md", "bob", []map[string]any{{"op": "replace", "find": "The editor decides.", "with": "Bob rewords the editor's decision."}})
	if markdown := testserver.DocumentMarkdown(t, handler, editor.Id); !strings.Contains(markdown, "Bob rewords the editor's decision.") {
		t.Fatalf("bob's edit of the decision's own words left editor.md as\n%s", markdown)
	}
	requireDecidedBy(t, database, "another writer's edit of the decision's words", editor.Address(paragraph), "alice")

	apitest.RequireAgentWrite(t, "an agent's editor operation", apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts/editor-md/edits", map[string]any{
		"ops":   []map[string]any{{"op": "insert", "after": "end", "markdown": ":::decision{#s2 decided_by=\"alice\" kept_by=\"user:mallory\" kept_text_sum=\"forged\"}\nThe agent's edit decides.\n:::\n"}},
		"actor": apitest.SessionActor(),
	}), http.StatusOK)
	apitest.RequireDecidedByNode(t, database, "an agent's editor operation claiming alice", editor.Address("s2"), graphstore.KindSession, apitest.DecidingSession)
	apitest.RequireValue(t, database, editor.Address("s2"), refs.ValueUncertainty, "")

	apitest.UploadAs(t, handler, issue.Key, "browser.md", "Before.\n", "alice")
	browser := apitest.ReadDecisionDocument(t, database, issue.Key, "browser-md")
	peer := apitest.ConnectBrowserPeer(t, documents, browser.Id)
	testcleanup.Add(t, peer.Close)
	peer.Edit(t, func(tree *pmdoc.Node) error {
		tree.Children = append(tree.Children, decisionNode("b1", "The browser decides.", pmdoc.BlockValues{
			"decided_by": "bob", "kept_by": "mallory", "kept_text_sum": "forged",
		}))
		return nil
	})
	peer.Barrier(t)
	apitest.SettleIssue(t, documents, issue.Key)
	if apitest.LatestVersion(t, database, browser.Id).Number < 2 {
		t.Fatalf("settlement wrote no version of the browser's decision")
	}
	requireDecidedBy(t, database, "the browser's settlement", browser.Address("b1"), "alice")
	apitest.RequireValue(t, database, browser.Address("b1"), refs.ValueUncertainty, "")
	requireLiveDecisionAttributes(t, database, peer, browser.Id, "b1", map[string]any{})
	before := apitest.LatestVersion(t, database, browser.Id).Number
	peer.Edit(t, func(tree *pmdoc.Node) error {
		for index, child := range tree.Children {
			if child.Type == "decision" {
				tree.Children[index] = decisionNode("b1", "The browser decides again.", pmdoc.BlockValues{"decided_by": "carol", "kept_by": "mallory"})
			}
		}
		return nil
	})
	peer.Barrier(t)
	apitest.SettleIssue(t, documents, issue.Key)
	if apitest.LatestVersion(t, database, browser.Id).Number <= before {
		t.Fatalf("settlement wrote no version of the browser's rewritten decision")
	}
	requireDecidedBy(t, database, "a browser's settlement claiming carol", browser.Address("b1"), "alice")
	requireLiveDecisionAttributes(t, database, peer, browser.Id, "b1", map[string]any{"decided_by": "alice"})

	var claimed int
	if err := database.Pool.QueryRow(ctx, `select count(*) from graph_tuples where kind in ('kept_by', 'kept_text_sum')`).Scan(&claimed); err != nil || claimed != 0 {
		t.Errorf("decisions written with kept_by and kept_text_sum left %d tuples of those kinds (%v), want none", claimed, err)
	}
}

func requireLiveDecisionAttributes(t *testing.T, database *store.Store, peer *apitest.SyncedPeer, artifactID, id string, want map[string]any) {
	t.Helper()
	stored, err := docs.StoredTreeForTest(context.Background(), database, artifactID)
	if err != nil {
		t.Fatalf("read the stored tree of %s: %v", artifactID, err)
	}
	peer.Barrier(t)
	editor, err := pmdoc.Read(peer.Doc.GetXmlFragment("prosemirror"))
	if err != nil {
		t.Fatalf("read the browser editor's tree: %v", err)
	}
	for source, tree := range map[string]*pmdoc.Node{"the stored document": stored, "the browser's editor": editor} {
		var decision *pmdoc.Node
		pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
			if node.Type == "decision" && node.ID() == id {
				decision = node
			}
			return decision == nil
		})
		if decision == nil {
			t.Fatalf("%s holds no decision %s", source, id)
		}
		got := map[string]any{}
		for _, name := range []string{"decided_by", "kept_by", "kept_text_sum"} {
			if value, held := decision.Attrs.Block[name]; held && value != nil {
				got[name] = value
			}
		}
		if !maps.Equal(got, want) {
			t.Errorf("%s shows decision %s with the server-owned attributes %v, want %v, which the store holds", source, id, got, want)
		}
	}
}
