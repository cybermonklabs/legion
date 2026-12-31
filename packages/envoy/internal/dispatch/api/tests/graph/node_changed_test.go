//go:build testhooks

package graph_test

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type nodeChangedRow struct {
	actor   model.Actor
	notify  bool
	quiet   bool
	bytes   int
	raw     string
	payload model.NodeChangedEventPayload
}

func nodeChangedEvents(t *testing.T, database *store.Store, issue string) []nodeChangedRow {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select type, actor, notify, issue_key, payload::text from events where issue_key = $1 and type = $2 order by seq
	`, issue, model.NodeChangedEventType)
	if err != nil {
		t.Fatalf("read the node.changed events of %s: %v", issue, err)
	}
	defer rows.Close()
	var found []nodeChangedRow
	for rows.Next() {
		var row nodeChangedRow
		var kind, key, payload string
		var actor []byte
		if err := rows.Scan(&kind, &actor, &row.notify, &key, &payload); err != nil {
			t.Fatalf("read a node.changed event: %v", err)
		}
		if err := json.Unmarshal(actor, &row.actor); err != nil {
			t.Fatalf("decode a node.changed actor: %v", err)
		}
		if err := json.Unmarshal([]byte(payload), &row.payload); err != nil {
			t.Fatalf("decode a node.changed payload %s: %v", payload, err)
		}
		row.bytes, row.raw = len(payload), payload
		row.quiet = events.Quiet(model.Event{IssueKey: &key, Type: kind, Actor: row.actor, Payload: row.payload})
		found = append(found, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the node.changed events: %v", err)
	}
	return found
}

func describeChanged(node model.ChangedNode) string {
	before := "none"
	if node.StateBefore != nil {
		before = *node.StateBefore
	}
	return node.Act + " " + node.Kind + " " + before + "->" + node.StateAfter + " under " + node.Under
}

func describeAll(nodes []model.ChangedNode) []string {
	described := make([]string, len(nodes))
	for index, node := range nodes {
		described[index] = describeChanged(node)
	}
	return described
}

// A write batch of requirements and checks appends one node.changed on the issue in its own
// transaction, naming each node it changed in the order its ops first name it; a batch that
// changes nothing, and a refused one, append none. A person's act notifies, and an agent's is
// quiet: it wakes nobody, and only the pages open on the issue read it.
func TestANodeWriteBatchAppendsOneNodeChangedEvent(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	source := rig.source()
	messageID := source[len(source)-36:]

	proposed := rig.write("an agent proposes two requirements", nodeOperationsAgent,
		map[string]any{"op": "create", "kind": "requirement", "text": "Writes keep their order.", "under": source},
		map[string]any{"op": "create", "kind": "requirement", "text": "A write is read back at once.", "under": source},
	)
	logged := nodeChangedEvents(t, rig.database, rig.issue)
	if len(logged) != 1 {
		t.Fatalf("the agent's batch appended %d node.changed events, want 1", len(logged))
	}
	first := logged[0]
	under := "dispatch://" + rig.issue + "/message/" + messageID
	if got, want := describeAll(first.payload.Nodes), []string{
		"proposed requirement none->proposed under " + under,
		"proposed requirement none->proposed under " + under,
	}; !slices.Equal(got, want) {
		t.Fatalf("the agent's batch names %q, want %q", got, want)
	}
	for index, node := range first.payload.Nodes {
		if node.Address != proposed[index].Address {
			t.Errorf("node %d is %s, want %s, in the order of the ops", index, node.Address, proposed[index].Address)
		}
		if node.Author.Kind != "session" || node.Author.ID != "session-0123456789abcdef" {
			t.Errorf("node %d's author is %+v, want the agent's session", index, node.Author)
		}
	}
	if first.payload.Nodes[0].Text != "Writes keep their order." || first.payload.Nodes[0].TextCut {
		t.Errorf("the first node carries %q (cut %v), want its words whole", first.payload.Nodes[0].Text, first.payload.Nodes[0].TextCut)
	}
	if first.actor.Kind != "session" || first.notify || !first.quiet {
		t.Errorf("the agent's event is by %+v, notify %v, quiet %v; want the agent's, not notifying and quiet", first.actor, first.notify, first.quiet)
	}

	verdicts := rig.write("alice accepts one and rejects the other", "alice", nodeOp("settle", proposed[0]), nodeOp("delete", proposed[1]))
	logged = nodeChangedEvents(t, rig.database, rig.issue)
	if len(logged) != 2 {
		t.Fatalf("after alice's batch the issue holds %d node.changed events, want 2", len(logged))
	}
	verdict := logged[1]
	if got, want := describeAll(verdict.payload.Nodes), []string{
		"accepted requirement proposed->settled under " + under,
		"rejected requirement proposed->gone under " + under,
	}; !slices.Equal(got, want) {
		t.Fatalf("alice's batch names %q, want %q", got, want)
	}
	if verdict.actor.Kind != "user" || verdict.actor.ID != "alice" || !verdict.notify || verdict.quiet {
		t.Errorf("alice's event is by %+v, notify %v, quiet %v; want alice's, notifying and not quiet", verdict.actor, verdict.notify, verdict.quiet)
	}

	unchanged := rig.write("alice writes the settled requirement's words as they stand", "alice",
		map[string]any{"op": "text", "node": proposed[0].Address, "text": "Writes keep their order."})
	if unchanged[0].State != graphstore.StateSettled || unchanged[0].Revision != verdicts[0].Revision {
		t.Fatalf("the unchanged requirement answers %+v, want it settled at revision %s", unchanged[0], verdicts[0].Revision)
	}
	if got := len(nodeChangedEvents(t, rig.database, rig.issue)); got != 2 {
		t.Fatalf("a batch that changes no node left %d node.changed events, want still 2", got)
	}
	informing := rig.comment("alice", map[string]any{"body": "Order matters to every reader."})
	noted := rig.write("an agent names what informed the settled requirement", nodeOperationsAgent,
		nodeOp("set", unchanged[0], "informed_by", []string{informing}))
	if noted[0].Revision == unchanged[0].Revision {
		t.Fatalf("the change of informed_by left the revision at %s, want a new one", noted[0].Revision)
	}
	logged = nodeChangedEvents(t, rig.database, rig.issue)
	if len(logged) != 3 {
		t.Fatalf("a change of informed_by alone left %d node.changed events, want 3: the node has a new revision", len(logged))
	}
	informed := logged[2]
	if got, want := describeAll(informed.payload.Nodes), []string{"edited requirement settled->settled under " + under}; !slices.Equal(got, want) {
		t.Errorf("the change of informed_by names %q, want %q", got, want)
	}
	if informed.notify || !informed.quiet || strings.Contains(informed.raw, informing) || strings.Contains(informed.raw, "informed_by") {
		t.Errorf("the agent's change of informed_by: notify %v, quiet %v, payload %s; want quiet, waking nobody, and no informed_by", informed.notify, informed.quiet, informed.raw)
	}

	rig.refused("a batch whose second op is refused", rig.send("alice",
		map[string]any{"op": "create", "kind": "requirement", "text": "Never written.", "under": source},
		map[string]any{"op": "settle", "node": proposed[0].Address},
	), http.StatusConflict, "NODE_NOT_PROPOSED")
	if got := len(nodeChangedEvents(t, rig.database, rig.issue)); got != 3 {
		t.Fatalf("a refused batch left %d node.changed events, want still 3", got)
	}
}

// Each node a write changed is named with what the write did to it: a person's own requirement is
// accepted from the start, an edit of its words or a check's fields is edited, a new parent is
// moved, an undo of a delete is restored, an undo of an accept makes it a proposal again, a delete
// by its author is withdrawn and by anyone else rejected. The node's place is the canonical
// reference of its parent, whatever form the write named it in.
func TestANodeChangedNamesWhatTheWriteDidToEachNode(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	source := rig.source()
	other := rig.comment("alice", map[string]any{"body": "And the retries?"})
	last := func(name string) []string {
		t.Helper()
		logged := nodeChangedEvents(t, rig.database, rig.issue)
		if len(logged) == 0 {
			t.Fatalf("%s: no node.changed event", name)
		}
		return describeAll(logged[len(logged)-1].payload.Nodes)
	}
	want := func(name string, wanted ...string) {
		t.Helper()
		if got := last(name); !slices.Equal(got, wanted) {
			t.Fatalf("%s names %q, want %q", name, got, wanted)
		}
	}

	requirement := rig.requirement("alice", source)
	want("alice writes a requirement", "accepted requirement none->settled under "+source)
	check := rig.check("alice", requirement.Address)
	want("alice writes a check", "accepted check none->settled under "+requirement.Address)

	words := rig.write("alice edits the requirement's words", "alice", nodeOp("text", requirement, "text", "Writes keep the order they were sent in."))[0]
	want("alice's edit", "edited requirement settled->settled under "+source)
	if node := nodeChangedEvents(t, rig.database, rig.issue); node[len(node)-1].payload.Nodes[0].Text != "Writes keep the order they were sent in." {
		t.Fatalf("the edit carries %q, want the new words", node[len(node)-1].payload.Nodes[0].Text)
	}
	fields := rig.write("alice changes the check's surface", "alice", nodeOp("set", check, "fields", map[string]string{"surface": "api"}))[0]
	want("alice's field change", "edited check settled->settled under "+requirement.Address)
	moved := rig.write("alice moves the requirement", "alice", nodeOp("move", words, "under", other))[0]
	want("alice's move", "moved requirement settled->settled under "+other)
	unsettled := rig.write("alice undoes her accept", "alice", nodeOp("unsettle", moved))[0]
	want("alice's undo of an accept", "proposed requirement settled->proposed under "+other)
	settledAgain := rig.write("alice accepts it again", "alice", nodeOp("settle", unsettled))[0]
	gone := rig.write("alice deletes her requirement and its check", "alice", nodeOp("delete", fields), nodeOp("delete", settledAgain))
	want("alice's delete of her own", "withdrawn check settled->gone under "+requirement.Address, "withdrawn requirement settled->gone under "+other)
	rig.write("alice restores them", "alice", nodeOp("restore", gone[1]), nodeOp("restore", gone[0]))
	want("alice's undo of a delete", "restored requirement gone->settled under "+other, "restored check gone->settled under "+requirement.Address)

	agent := testserver.PersonalTokenOwnedBy(t, rig.database, "alice")
	own := rig.requirement(agent, source)
	want("an agent's proposal", "proposed requirement none->proposed under "+source)
	edited := rig.write("the agent edits its proposal", agent, nodeOp("text", own, "text", "Writes keep their order, always."))[0]
	want("the agent's edit", "edited requirement proposed->proposed under "+source)
	rig.write("bob rejects the agent's proposal", "bob", nodeOp("delete", edited))
	want("bob's delete of the agent's proposal", "rejected requirement proposed->gone under "+source)
}

// The v1 settle and state routes on a requirement or a check queue their node.changed through the
// one hook (queueNodeStateChanged): the state the node held before the write and the one it holds
// after, and nothing where the write moved no state.
func TestAStateWriteOfARequirementQueuesOneNodeChanged(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "TREE", "A conversation tree", "The quick brown fox jumps.\n")
	rig := nodeOperationsRig{t: t, handler: handler, database: database, issue: issue.Key}
	source := rig.source()
	proposal := rig.requirement(nodeOperationsAgent, source)
	id := proposal.Address[len(proposal.Address)-36:]
	alice := model.BrowserActor("alice")
	write := func(name, state string) []model.Event {
		t.Helper()
		ctx := context.Background()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		node, found, err := graphstore.ReadAnyNode(ctx, tx, graphstore.KindRequirement, id)
		if err != nil || !found {
			t.Fatalf("%s: read the requirement: found=%v err=%v", name, found, err)
		}
		previous := node.State
		if previous != state {
			if _, err := graphstore.WriteState(ctx, tx, []graphstore.Node{node}, state, time.Now().UTC(), alice); err != nil {
				t.Fatalf("%s: write the state: %v", name, err)
			}
		}
		changed, err := api.QueueNodeStateChangedForTest(served, ctx, tx, alice, issue.Key, graphstore.KindRequirement, id, previous)
		if err != nil {
			t.Fatalf("%s: queue the event: %v", name, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		return changed
	}
	if changed := write("alice settles it", graphstore.StateSettled); len(changed) != 1 {
		t.Fatalf("a settle queued %d events, want 1", len(changed))
	}
	if changed := write("alice settles it again", graphstore.StateSettled); len(changed) != 0 {
		t.Fatalf("a write of the state the node holds queued %d events, want none", len(changed))
	}
	write("alice deletes it", graphstore.StateGone)
	logged := nodeChangedEvents(t, database, issue.Key)
	if len(logged) != 3 {
		t.Fatalf("the issue holds %d node.changed events, want the agent's, the settle's and the delete's", len(logged))
	}
	if got, want := describeChanged(logged[1].payload.Nodes[0]), "accepted requirement proposed->settled under "+source; got != want {
		t.Fatalf("the settle names %q, want %q", got, want)
	}
	if got := logged[2].payload.Nodes[0]; got.Act != model.NodeActRejected || got.StateBefore == nil || *got.StateBefore != graphstore.StateSettled {
		t.Fatalf("the delete names %s, want the agent's settled proposal rejected", describeChanged(got))
	}
}

// TestAStateWriteAppendsNoEventAndReachesNoNodeOfTheConversation holds what the descriptions of the
// state routes say of events: a write on a node of any kind they reach appends none, and a requirement
// or a check of the conversation, whose writes append node.changed, is 404 there.
func TestAStateWriteAppendsNoEventAndReachesNoNodeOfTheConversation(t *testing.T) {
	t.Parallel()
	apitest.OnEachNodeRoutes(t, aStateWriteAppendsNoEventAndReachesNoNodeOfTheConversationOn)
}

func aStateWriteAppendsNoEventAndReachesNoNodeOfTheConversationOn(t *testing.T, routes apitest.NodeRoutes) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	tree := nodeOperationsRig{t: t, handler: rig.Handler, database: rig.Database, issue: rig.Issue}
	requirement := tree.requirement("alice", tree.source()).Address
	check := tree.check("alice", requirement).Address
	storeAddress := func(kind, address string) string { return kind + "/" + address[strings.LastIndex(address, "/")+1:] }
	created := func(path string, body map[string]any) string {
		t.Helper()
		answer := rig.Post(path, body, "alice")
		if answer.Code != http.StatusCreated {
			t.Fatalf("write %s: status=%d body=%s", path, answer.Code, answer.Body.String())
		}
		return apitest.DecodeBody[struct {
			Address string `json:"address"`
		}](t, answer).Address
	}
	lens := rig.Invoke(rig.Spec, graphstore.LensKindPreMortem, "alice", nil).Address
	choices := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+rig.Issue, "choices.md", ":::decision{#d1}\nKeep one.\n:::\n")
	question := tree.item("ask", "/api/v1/issues/"+rig.Issue+"/asks", map[string]any{"question": "Which one?"}, "alice")
	events := func() int64 {
		return apitest.CountRows(t, rig.Database, `select count(*) from events where issue_key = $1`, rig.Issue)
	}
	for _, node := range []struct {
		name, address string
		answers       int
	}{
		{"a requirement of the conversation", requirement, http.StatusNotFound},
		{"a requirement of the conversation by its store address", storeAddress(graphstore.KindRequirement, requirement), http.StatusNotFound},
		{"a check of the conversation", check, http.StatusNotFound},
		{"a check of the conversation by its store address", storeAddress(graphstore.KindCheck, check), http.StatusNotFound},
		{"a requirement of a document", rig.Requirement, http.StatusOK},
		{"a check of a document", rig.Check, http.StatusOK},
		{"a decision", refs.BlockRef("dispatch://"+rig.Issue+"/artifact/"+choices.Artifact.Slug, "d1"), http.StatusOK},
		{"an ask", graphstore.KindAsk + "/" + question, http.StatusOK},
		{"a finding", created(apitest.NodePath(lens, "findings"), map[string]any{"text": "A finding."}), http.StatusOK},
		{"a risk", created("/risks", map[string]any{"lens": lens, "heading": "A failure.", "early_warning": "A sign.", "prevention": "A guard."}), http.StatusOK},
		{"a constraint", created("/constraints", map[string]any{"standard": "RFC 9110", "reference": "section 9.2.2"}), http.StatusOK},
		{"a lens", lens, http.StatusOK},
	} {
		before := events()
		for _, write := range []string{"a write that changes its state", "the same write again"} {
			method, path, body := routes.State(rig.Issue, node.address, graphstore.StateProposed)
			answer := apitest.DispatchRequest(t, rig.Handler, method, path, body, "alice")
			if appended := events() - before; answer.Code != node.answers || appended != 0 {
				t.Errorf("%s, %s: status=%d body=%s with %d events appended, want %d and none", node.name, write, answer.Code, answer.Body.String(), appended, node.answers)
			}
		}
	}
}

type nodeWriteRecipients struct {
	Recipients model.WriteRecipients `json:"write_recipients"`
}

func sessionsOf(recipients model.WriteRecipients) []string {
	var sessions []string
	for _, item := range recipients.Items {
		if item.Kind == "session" {
			sessions = append(sessions, item.ID+" "+item.State)
		}
	}
	slices.Sort(sessions)
	return sessions
}

func claimIssueFor(t *testing.T, database *store.Store, key, session string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		update issues set claimed_by = jsonb_build_object('kind', 'session', 'id', $2::text),
			claimed_at = now()
		where key = $1
	`, key, session); err != nil {
		t.Fatalf("claim %s for %s: %v", key, session, err)
	}
}

// A person's act wakes whom a person's comment on the issue wakes - the session that holds the
// issue's claim among them - and the author session of each proposal it judged, which holds no
// claim; an agent's own act wakes nobody, itself included.
func TestANodeChangedWakesWhomAPersonsCommentWakesAndTheProposalsAuthor(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	api.ServerDepsForTest(served).ResolveWriteDestinations = func(ctx context.Context, envoy func() context.Context, ids []int64) ([]model.WriteEventDestinations, error) {
		return outbox.SelectWriteDestinations(ctx, envoy, outbox.Deps{Store: database}, ids)
	}
	issue := apitest.CreateInteractionIssue(t, handler, "TREE", "A conversation tree", "The quick brown fox jumps.\n")
	rig := nodeOperationsRig{t: t, handler: handler, database: database, issue: issue.Key}
	const claimant, author = "ses_tree_claimant", "session-0123456789abcdef"
	claimIssueFor(t, database, issue.Key, claimant)
	source := rig.source()

	asAgent := rig.send(nodeOperationsAgent, map[string]any{"op": "create", "kind": "requirement", "text": "Writes keep their order.", "under": source})
	if asAgent.Code != http.StatusOK {
		t.Fatalf("the agent's proposal: status=%d body=%s", asAgent.Code, asAgent.Body.String())
	}
	if got := apitest.DecodeBody[nodeWriteRecipients](t, asAgent).Recipients; len(got.Items) != 0 || len(got.EventIDs) != 1 {
		t.Fatalf("the agent's proposal reaches %+v, want nobody, from one event", got)
	}

	proposal := apitest.DecodeBody[nodeOperationsAnswer](t, asAgent).Nodes[0]
	comment := rig.send("alice", map[string]any{"op": "settle", "node": proposal.Address, "revision": proposal.Revision})
	if comment.Code != http.StatusOK {
		t.Fatalf("alice's accept: status=%d body=%s", comment.Code, comment.Body.String())
	}
	got := apitest.DecodeBody[nodeWriteRecipients](t, comment).Recipients
	if want := []string{claimant + " routed", author + " routed"}; !slices.Equal(sessionsOf(got), want) || len(got.EventIDs) != 1 {
		t.Fatalf("alice's accept reaches %q (events %v), want %q", sessionsOf(got), got.EventIDs, want)
	}

	personal := rig.comment("alice", map[string]any{"body": "And the retries?"})
	own := rig.send("alice", map[string]any{"op": "create", "kind": "requirement", "text": "Reads see writes.", "under": personal})
	if own.Code != http.StatusOK {
		t.Fatalf("alice's own requirement: status=%d body=%s", own.Code, own.Body.String())
	}
	got = apitest.DecodeBody[nodeWriteRecipients](t, own).Recipients
	if want := []string{claimant + " routed"}; !slices.Equal(sessionsOf(got), want) || len(got.EventIDs) != 1 {
		t.Fatalf("alice's own requirement reaches %q (events %v), want %q: she wrote it, so no session is its author", sessionsOf(got), got.EventIDs, want)
	}
}

// The words of a batch's nodes together ride under one comment body's bound: a node's words ride
// whole while they fit their share, and the rest are cut at a line and marked, so a batch of 100
// long nodes stays far inside the bus's payload.
func TestANodeChangedCutsTheWordsOfABatchToOneEventBody(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	source := rig.source()
	long := strings.Repeat("A requirement long enough to share the bound.\n", 20)
	ops := make([]map[string]any, 100)
	for index := range ops {
		ops[index] = map[string]any{"op": "create", "kind": "requirement", "text": long, "under": source}
	}
	ops[0]["text"] = "Short."
	rig.write("alice writes 100 requirements", "alice", ops...)
	logged := nodeChangedEvents(t, rig.database, rig.issue)
	if len(logged) != 1 || len(logged[0].payload.Nodes) != 100 {
		t.Fatalf("the batch appended %d events, want one of 100 nodes", len(logged))
	}
	total := 0
	for index, node := range logged[0].payload.Nodes {
		units := len(utf16.Encode([]rune(node.Text)))
		total += units
		switch {
		case index == 0 && (node.Text != "Short." || node.TextCut):
			t.Fatalf("the short node carries %q (cut %v), want it whole", node.Text, node.TextCut)
		case index > 0 && (!node.TextCut || !strings.HasPrefix(long, node.Text) || !strings.HasSuffix(node.Text, ".")):
			t.Fatalf("node %d carries %d units (cut %v), want a cut at a line of its words", index, units, node.TextCut)
		}
	}
	if total > contracts.DispatchEventBodyMax {
		t.Fatalf("the batch carries %d units of words, past the %d of one event body", total, contracts.DispatchEventBodyMax)
	}
	if logged[0].bytes > 256*1024 {
		t.Fatalf("the payload is %d bytes, want well inside the bus's 1 MiB", logged[0].bytes)
	}
}

// What a write did to a node follows from its state and content before and after the write and
// from its writer: an agent's delete of its own proposal, which it may make without approve, is
// withdrawn, as a person's delete of what she wrote is, and a delete by a writer that holds
// approve of another's node is rejected. A write that leaves a node in the state it held, with the
// content it held, did nothing to it, whatever revision its ops wrote, and so does a write that
// leaves a deleted node deleted.
func TestANodesActFollowsItsStatesItsContentAndItsWriter(t *testing.T) {
	t.Parallel()
	agent := model.Actor{Kind: "session", ID: "ses_tree_writer01", Proven: true}
	alice := model.BrowserActor("alice")
	alicesAgent := model.Actor{Kind: "user", ID: "alice", Proven: true, Act: &model.ActorAct{Session: "ses_tree_writer02", SessionProven: true}}
	alicesToken := model.Actor{Kind: "user", ID: "alice", Act: &model.ActorAct{TokenID: "tok_alice01"}}
	alicesRun := model.Actor{Kind: "user", ID: "alice", Act: &model.ActorAct{Agent: "pi", Run: "run_alice01"}}
	proposal := issues.NodeSnapshotFieldsForTest{State: graphstore.StateProposed, Text: "Writes keep their order.", UnderKind: graphstore.KindMessage, UnderID: "m-1", Revision: "1", Author: agent}
	agentsOfAlice := proposal
	agentsOfAlice.Author = alicesAgent
	alicesOwn := proposal
	alicesOwn.State, alicesOwn.Author = graphstore.StateSettled, alice
	settledProposal := proposal
	settledProposal.State = graphstore.StateSettled
	with := func(change func(*issues.NodeSnapshotFieldsForTest)) issues.NodeSnapshotFieldsForTest {
		node := proposal
		node.Revision = "2"
		change(&node)
		return node
	}
	for _, tc := range []struct {
		name   string
		was    *issues.NodeSnapshotFieldsForTest
		now    issues.NodeSnapshotFieldsForTest
		writer model.Actor
		want   string
	}{
		{"an agent's new node", nil, proposal, agent, model.NodeActProposed},
		{"a person's new node", nil, with(func(n *issues.NodeSnapshotFieldsForTest) { n.State = graphstore.StateSettled }), alice, model.NodeActAccepted},
		{"a node created and deleted in one write", nil, with(func(n *issues.NodeSnapshotFieldsForTest) { n.State = graphstore.StateGone }), agent, ""},
		{"a write that left the node as it was", &proposal, proposal, alice, ""},
		{"an agent's delete of its own proposal", &proposal, with(func(n *issues.NodeSnapshotFieldsForTest) { n.State = graphstore.StateGone }), agent, model.NodeActWithdrawn},
		{"a person's delete of an agent's proposal", &proposal, with(func(n *issues.NodeSnapshotFieldsForTest) { n.State = graphstore.StateGone }), alice, model.NodeActRejected},
		{"a person's delete at the browser of what an agent wrote with her token", &agentsOfAlice, with(func(n *issues.NodeSnapshotFieldsForTest) { n.State, n.Author = graphstore.StateGone, alicesAgent }), alice, model.NodeActRejected},
		{"a person's delete at the browser of what she wrote at the browser", &alicesOwn, with(func(n *issues.NodeSnapshotFieldsForTest) { n.State, n.Author = graphstore.StateGone, alice }), alice, model.NodeActWithdrawn},
		{"a person's delete with her token of what she wrote at the browser", &alicesOwn, with(func(n *issues.NodeSnapshotFieldsForTest) { n.State, n.Author = graphstore.StateGone, alice }), alicesToken, model.NodeActRejected},
		{"a run of her command bar deleting what that run wrote", &alicesOwn, with(func(n *issues.NodeSnapshotFieldsForTest) { n.State, n.Author = graphstore.StateGone, alicesRun }), alicesRun, model.NodeActRejected},
		{"that agent's delete of its own proposal", &agentsOfAlice, with(func(n *issues.NodeSnapshotFieldsForTest) { n.State, n.Author = graphstore.StateGone, alicesAgent }), alicesAgent, model.NodeActWithdrawn},
		{"a person's accept", &proposal, with(func(n *issues.NodeSnapshotFieldsForTest) { n.State = graphstore.StateSettled }), alice, model.NodeActAccepted},
		{"a new parent", &proposal, with(func(n *issues.NodeSnapshotFieldsForTest) { n.UnderKind, n.UnderID = graphstore.KindComment, "c-1" }), agent, model.NodeActMoved},
		{"a new place among its siblings alone", &proposal, with(func(n *issues.NodeSnapshotFieldsForTest) { n.Place = "a0" }), agent, model.NodeActMoved},
		{"a settled node's new place alone", &settledProposal, with(func(n *issues.NodeSnapshotFieldsForTest) { n.State, n.Place = graphstore.StateSettled, "a0" }), alice, model.NodeActMoved},
		{"new words and a new parent", &proposal, with(func(n *issues.NodeSnapshotFieldsForTest) { n.Text, n.UnderID = "Reads see writes.", "m-2" }), agent, model.NodeActEdited},
		{"a change of fields alone", &proposal, with(func(n *issues.NodeSnapshotFieldsForTest) { n.Fields = map[string]string{"when": "after_merge"} }), agent, model.NodeActEdited},
		{"a change of serves alone", &proposal, with(func(n *issues.NodeSnapshotFieldsForTest) { n.Serves = []string{"r-1"} }), agent, model.NodeActEdited},
		{"a change of informed_by alone", &proposal, with(func(n *issues.NodeSnapshotFieldsForTest) { n.InformedBy = []string{"comment/c-1"} }), agent, model.NodeActEdited},
		{"a delete and a restore in one write", &proposal, with(func(*issues.NodeSnapshotFieldsForTest) {}), alice, ""},
		{"an undo of an accept and an accept in one write", &settledProposal, with(func(n *issues.NodeSnapshotFieldsForTest) { n.State = graphstore.StateSettled }), alice, ""},
		{"a restore and a delete of a deleted node in one write", new(with(func(n *issues.NodeSnapshotFieldsForTest) { n.State, n.Revision = graphstore.StateGone, "1" })),
			with(func(n *issues.NodeSnapshotFieldsForTest) { n.State = graphstore.StateGone }), alice, ""},
		{"a restore, an edit and a delete of a deleted node in one write", new(with(func(n *issues.NodeSnapshotFieldsForTest) { n.State, n.Revision = graphstore.StateGone, "1" })),
			with(func(n *issues.NodeSnapshotFieldsForTest) { n.State, n.Text = graphstore.StateGone, "Reads see writes." }), alice, ""},
	} {
		if got := issues.NodeActForTest(tc.was, tc.now, tc.writer); got != tc.want {
			t.Errorf("%s: act %q, want %q", tc.name, got, tc.want)
		}
	}
	settled := with(func(n *issues.NodeSnapshotFieldsForTest) { n.State = graphstore.StateSettled })
	gone := with(func(n *issues.NodeSnapshotFieldsForTest) { n.State = graphstore.StateGone })
	if got := issues.NodeActForTest(&settled, with(func(*issues.NodeSnapshotFieldsForTest) {}), alice); got != model.NodeActProposed {
		t.Errorf("an undo of an accept: act %q, want proposed", got)
	}
	if got := issues.NodeActForTest(&gone, settled, alice); got != model.NodeActRestored {
		t.Errorf("an undo of a delete: act %q, want restored", got)
	}
}

// A write that leaves a node in the state and with the content it held before names it in no
// node.changed, though each of its ops wrote a tuple of it: a delete and a restore, an undo of an
// accept and an accept, and a restore and a delete of a deleted node, each in one write. Control: a
// write that does the same to a node and edits another names the other alone.
func TestAWriteThatLeavesANodeAsItWasNamesItInNoNodeChanged(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	source := rig.source()
	live, other := rig.requirement("alice", source), rig.requirement("alice", source)
	gone := rig.write("alice deletes a third requirement", "alice", nodeOp("delete", rig.requirement("alice", source)))[0]
	before := len(nodeChangedEvents(t, rig.database, rig.issue))
	live = rig.write("alice deletes and restores a requirement in one write", "alice", nodeOp("delete", live), nodeOp("restore", live))[1]
	live = rig.write("alice undoes her accept and accepts again in one write", "alice", nodeOp("unsettle", live), nodeOp("settle", live))[1]
	rig.write("alice restores the deleted requirement and deletes it again in one write", "alice", nodeOp("restore", gone), nodeOp("delete", gone))
	if logged := nodeChangedEvents(t, rig.database, rig.issue); len(logged) != before {
		for _, row := range logged[before:] {
			t.Errorf("a write that left its node as it was appended a node.changed naming %q, want none", describeAll(row.payload.Nodes))
		}
	}
	rig.write("alice deletes and restores a requirement and edits another in one write", "alice",
		nodeOp("delete", live), nodeOp("restore", live), nodeOp("text", other, "text", "Every write keeps its order."))
	logged := nodeChangedEvents(t, rig.database, rig.issue)
	if got, want := describeAll(logged[len(logged)-1].payload.Nodes), []string{"edited requirement settled->settled under " + source}; !slices.Equal(got, want) {
		t.Errorf("control: the write that also edited another requirement names %q, want %q", got, want)
	}
}

// An open page's stream carries a node.changed with each node's address and act alone: the words,
// the check fields and the authors stay in what reaches the sessions, and a page reads them again
// through the conversation read, which checks who may read the issue. One that does not decode names
// no node, and still reaches the page, so it holds back no later event of the stream.
func TestAnOpenPagesNodeChangedCarriesNoWordsFieldsOrAuthors(t *testing.T) {
	t.Parallel()
	full := model.NodeChangedEventPayload{ByPerson: true, Nodes: []model.ChangedNode{{
		Address: "dispatch://check/7d1c2b3a-4e5f-4a6b-8c7d-9e0f1a2b3c4d", Kind: "check", Text: "PRIVATE_NODE_WORDS",
		Under: "dispatch://requirement/0b7e2a52-4c4f-4f3e-9d55-2f1a8f6f0c10", StateBefore: new("proposed"), StateAfter: "proposed",
		Act: model.NodeActEdited, Author: model.Actor{Kind: "session", ID: "ses_private_author"},
		Fields: map[string]string{"surface": "PRIVATE_FIELD_VALUE"}, Serves: []string{"dispatch://requirement/0b7e2a52-4c4f-4f3e-9d55-2f1a8f6f0c10"},
	}}}
	stored, err := json.Marshal(full)
	if err != nil {
		t.Fatalf("encode the payload: %v", err)
	}
	issue := "TREE-1"
	const named = `{"nodes":[{"address":"dispatch://check/7d1c2b3a-4e5f-4a6b-8c7d-9e0f1a2b3c4d","act":"edited"}]}`
	for name, frame := range map[string]struct {
		payload any
		want    string
	}{
		"as written":   {payload: full, want: named},
		"as read back": {payload: json.RawMessage(stored), want: named},
		"as read back, with a member that does not decode": {
			payload: json.RawMessage(`{"nodes":[{"address":7,"text":"PRIVATE_NODE_WORDS"}],"by_person":true}`), want: `{"nodes":[]}`,
		},
	} {
		encoded, err := core.EncodeLiveEventForTest(model.Event{ID: 7, IssueKey: &issue, Type: model.NodeChangedEventType, Actor: model.BrowserActor("alice"), Payload: frame.payload})
		if err != nil {
			t.Fatalf("%s: encode the page's event: %v", name, err)
		}
		var page struct {
			Payload json.RawMessage `json:"payload"`
		}
		if err := json.Unmarshal(encoded, &page); err != nil {
			t.Fatalf("%s: decode %s: %v", name, encoded, err)
		}
		if string(page.Payload) != frame.want {
			t.Errorf("%s: the page's payload is %s, want %s", name, page.Payload, frame.want)
		}
		for _, secret := range []string{"PRIVATE_NODE_WORDS", "PRIVATE_FIELD_VALUE", "ses_private_author"} {
			if strings.Contains(string(encoded), secret) {
				t.Errorf("%s: the page's event carries %s: %s", name, secret, encoded)
			}
		}
	}
}

// A person's edit of a check's fields or of what it serves names each field it changed with the
// new value, and the requirements the check serves now by their addresses, and nothing of a field
// it left alone; a change of words alone names no field.
func TestANodeChangedNamesTheFieldsAWriteChangedWithTheirNewValues(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	source := rig.source()
	first, second := rig.requirement("alice", source), rig.requirement("alice", source)
	check := rig.check("alice", first.Address)
	edited := rig.write("alice sets the check's surface", "alice", nodeOp("set", check, "fields", map[string]string{"surface": "api"}))[0]
	served := rig.write("alice makes the check serve the second requirement too", "alice", nodeOp("set", edited, "serves", []string{first.Address, second.Address}))[0]
	rig.write("alice rewords the check", "alice", nodeOp("text", served, "text", "Two writes read back in the order sent."))
	changed := nodeChangedEvents(t, rig.database, rig.issue)
	if len(changed) < 3 {
		t.Fatalf("%d node.changed events, want at least 3", len(changed))
	}
	last := changed[len(changed)-3:]
	for index, want := range []struct {
		fields map[string]string
		serves []string
	}{
		{fields: map[string]string{"surface": "api"}},
		{serves: slices.Sorted(slices.Values([]string{first.Address, second.Address}))},
		{},
	} {
		node := last[index].payload.Nodes[0]
		if node.Act != model.NodeActEdited || !maps.Equal(node.Fields, want.fields) || !slices.Equal(slices.Sorted(slices.Values(node.Serves)), want.serves) {
			t.Errorf("write %d: act %s, fields %v, serves %v; want edited, fields %v, serves %v", index+1, node.Act, node.Fields, node.Serves, want.fields, want.serves)
		}
	}
}

// An agent's act is quiet whatever token it holds - a broker token of a session or a person's own
// token without approve - so it wakes nobody; a person's act at the browser wakes the claimant
// and the session that wrote the node, which a broker token names as the session the person's
// credential acted for; and a person's delete of what an agent wrote with her token is rejected,
// while that agent's delete of its own proposal is withdrawn.
func TestANodeChangedHearsWhoActedAndWhichSessionWroteTheNodeFromTheTokens(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	api.ServerDepsForTest(rig.Served).ResolveWriteDestinations = func(ctx context.Context, envoy func() context.Context, ids []int64) ([]model.WriteEventDestinations, error) {
		return outbox.SelectWriteDestinations(ctx, envoy, outbox.Deps{Store: rig.Database}, ids)
	}
	key := brokerTreeIssue(t, rig)
	source := brokerTreeSource(t, rig, key)
	const claimant = "ses_tree_claimant"
	claimIssueFor(t, rig.Database, key, claimant)
	agent := newTreeAgent(t, rig, "ses_a1b2c3d4e5f6")
	personal := testserver.PersonalTokenOwnedBy(t, rig.Database, apitest.BrokerTestPerson, model.ScopePerson)
	path := "/api/v2/issues/" + key + "/node-operations"
	create := map[string]any{"op": "create", "kind": "requirement", "text": "Writes keep their order.", "under": source}
	type answer struct {
		nodes      []nodeOperationAnswer
		recipients model.WriteRecipients
	}
	sent := func(name string, response *httptest.ResponseRecorder) answer {
		t.Helper()
		if response.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s, want 200", name, response.Code, response.Body.String())
		}
		return answer{apitest.DecodeBody[nodeOperationsAnswer](t, response).Nodes, apitest.DecodeBody[nodeWriteRecipients](t, response).Recipients}
	}
	byAgent := func(name string, ops ...map[string]any) answer {
		t.Helper()
		return sent(name, rig.Serve(agent.caller.Presenting(t, http.MethodPost, path, agent.session, map[string]any{"ops": ops})))
	}
	byPerson := func(name string, ops ...map[string]any) answer {
		t.Helper()
		return sent(name, rig.AsPerson(t, http.MethodPost, path, map[string]any{"ops": ops}))
	}
	byToken := func(name string, ops ...map[string]any) answer {
		t.Helper()
		return sent(name, apitest.AgentRequest(t, rig.Handler, http.MethodPost, path, map[string]any{"ops": ops}, personal))
	}
	lastEvent := func(name string) nodeChangedRow {
		t.Helper()
		found := nodeChangedEvents(t, rig.Database, key)
		if len(found) == 0 {
			t.Fatalf("%s: no node.changed", name)
		}
		return found[len(found)-1]
	}

	proposal := byAgent("an agent proposes with a broker token", create)
	if got := lastEvent("the broker token's proposal"); !got.quiet || got.notify || got.payload.ByPerson ||
		got.payload.Nodes[0].Author.ActingSession() != agent.session || len(proposal.recipients.Items) != 0 {
		t.Errorf("the broker token's proposal: quiet %v, notify %v, by_person %v, author's session %q, reaches %v; want quiet, nobody, the author's session %s",
			got.quiet, got.notify, got.payload.ByPerson, got.payload.Nodes[0].Author.ActingSession(), sessionsOf(proposal.recipients), agent.session)
	}
	tokens := byToken("a person's own token without approve proposes", create)
	if got := lastEvent("the personal token's proposal"); !got.quiet || got.notify || got.payload.ByPerson || len(tokens.recipients.Items) != 0 {
		t.Errorf("the personal token's proposal: quiet %v, notify %v, by_person %v, reaches %v; want quiet and nobody",
			got.quiet, got.notify, got.payload.ByPerson, sessionsOf(tokens.recipients))
	}

	accepted := byPerson("the person accepts the agent's proposal", nodeOp("settle", proposal.nodes[0]))
	if got := lastEvent("the accept"); got.quiet || !got.payload.ByPerson {
		t.Errorf("the person's accept: quiet %v, by_person %v; want loud, by a person", got.quiet, got.payload.ByPerson)
	}
	if got, want := sessionsOf(accepted.recipients), []string{agent.session + " routed", claimant + " routed"}; !slices.Equal(got, want) {
		t.Errorf("the person's accept reaches %q, want %q", got, want)
	}

	another := byAgent("the agent proposes another requirement", create)
	byPerson("the person deletes it at the browser", nodeOp("delete", another.nodes[0]))
	if got := lastEvent("the person's delete").payload.Nodes[0].Act; got != model.NodeActRejected {
		t.Errorf("the person's delete of what her agent wrote is %s, want rejected", got)
	}
	own := byAgent("the agent proposes a third requirement", create)
	byAgent("the agent deletes its own proposal", nodeOp("delete", own.nodes[0]))
	if got := lastEvent("the agent's delete").payload.Nodes[0].Act; got != model.NodeActWithdrawn {
		t.Errorf("the agent's delete of its own proposal is %s, want withdrawn", got)
	}
}

// A person's move of a comment, then of an ask, through the node operations route appends one
// node.changed each, naming the post alone: its address and kind, the act moved, the node it now
// stands under, the session that wrote it, its state before and after, and its words. The words
// ride the event as a requirement's do: a move takes only a post every reader of the issue sees, so
// they are no more private than the event. A move that leaves the post where it stands names it
// nowhere. A move wakes nobody - not the claimant, not the post's author - and makes no Inbox entry
// and no mention; a write that also accepts a proposal names both nodes in one event and wakes whom
// the accept wakes alone.
func TestAMoveOfACommentOrAnAskAppendsOneNodeChangedAndWakesNobody(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	api.ServerDepsForTest(served).ResolveWriteDestinations = func(ctx context.Context, envoy func() context.Context, ids []int64) ([]model.WriteEventDestinations, error) {
		return outbox.SelectWriteDestinations(ctx, envoy, outbox.Deps{Store: database}, ids)
	}
	issue := apitest.CreateInteractionIssue(t, handler, "TREE", "A conversation tree", "The quick brown fox jumps.\n")
	rig := treeOrderRig{nodeOperationsRig{t: t, handler: handler, database: database, issue: issue.Key}}
	const claimant, poster, words = "ses_tree_claimant", "session-0123456789abcdef", "Writes keep the order they were sent in."
	claimIssueFor(t, database, issue.Key, claimant)
	top := "dispatch://" + issue.Key
	source := rig.source()
	requirement := rig.rule(source, "")
	question := rig.ask(top, "")
	post := rig.comment(nodeOperationsAgent, map[string]any{"body": words})
	proposal := rig.requirement(testserver.PersonalTokenOwnedBy(t, database, "alice"), source)

	type written struct {
		recipients model.WriteRecipients
		logged     []nodeChangedRow
	}
	write := func(name string, ops ...map[string]any) written {
		t.Helper()
		was := len(nodeChangedEvents(t, database, issue.Key))
		response := rig.send("alice", ops...)
		if response.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s, want 200", name, response.Code, response.Body.String())
		}
		return written{apitest.DecodeBody[nodeWriteRecipients](t, response).Recipients, nodeChangedEvents(t, database, issue.Key)[was:]}
	}
	wantMoved := func(name string, got model.ChangedNode, address, kind, text, under string) {
		t.Helper()
		if want := "moved " + kind + " live->live under " + under; describeChanged(got) != want || got.Address != address ||
			got.Text != text || got.TextCut || got.Author.ActingSession() != poster || got.Fields != nil || got.Serves != nil {
			t.Errorf("%s names %s %s %q (cut %v) by %q, want %s %s %q whole by %s",
				name, describeChanged(got), got.Address, got.Text, got.TextCut, got.Author.ActingSession(), want, address, text, poster)
		}
	}
	wantQuiet := func(name string, got written) model.ChangedNode {
		t.Helper()
		if len(got.logged) != 1 || len(got.logged[0].payload.Nodes) != 1 {
			t.Fatalf("%s appended %d node.changed events, want one that names one node", name, len(got.logged))
		}
		if event := got.logged[0]; event.notify || !event.quiet || len(got.recipients.Items) != 0 || len(got.recipients.EventIDs) != 1 {
			t.Errorf("%s: notify %v, quiet %v, reaches %q from events %v; want quiet, reaching nobody, from one event",
				name, event.notify, event.quiet, sessionsOf(got.recipients), got.recipients.EventIDs)
		}
		return got.logged[0].payload.Nodes[0]
	}
	inboxes := func() map[string]string {
		t.Helper()
		read := map[string]string{}
		for _, login := range []string{"alice", "bob"} {
			response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/inbox?waiting_on=anyone", nil, login)
			apitest.WantStatus(t, login+" reads the Inbox", response, http.StatusOK)
			read[login] = response.Body.String()
		}
		return read
	}
	mentions := func() int64 {
		t.Helper()
		return apitest.CountRows(t, database, `select (select count(*) from delivery_intents) + (select count(*) from comment_mentions)
			+ (select count(*) from item_person_mentions)`)
	}
	inboxesBefore, mentionsBefore := inboxes(), mentions()
	if !strings.Contains(inboxesBefore["alice"], addressedNode(question).ID) {
		t.Fatalf("control: alice's Inbox does not hold the question, so it cannot show a move of it: %s", inboxesBefore["alice"])
	}

	wantMoved("the comment's move", wantQuiet("the comment's move", write("alice moves the agent's comment under its question", moveOp(post, question))),
		post, "comment", words, question)
	wantMoved("the question's move", wantQuiet("the question's move", write("alice moves the agent's question under the requirement", moveOp(question, requirement))),
		question, "ask", "What next?", requirement)
	if stays := write("alice moves the question under the requirement it stands under", moveOp(question, requirement)); len(stays.logged) != 0 || len(stays.recipients.EventIDs) != 0 {
		t.Errorf("a move that leaves the question where it stands appended %d node.changed events (events %v), want none", len(stays.logged), stays.recipients.EventIDs)
	}
	if got := inboxes(); !maps.Equal(got, inboxesBefore) {
		t.Errorf("the moves changed the Inboxes from\n%v\nto\n%v", inboxesBefore, got)
	}
	if got := mentions(); got != mentionsBefore {
		t.Errorf("the moves left %d delivery intents and mentions, want the %d before them", got, mentionsBefore)
	}

	both := write("alice moves the comment back to the top and accepts a proposal in one write", moveOp(post, top), nodeOp("settle", proposal))
	if len(both.logged) != 1 || len(both.logged[0].payload.Nodes) != 2 {
		t.Fatalf("the write that moved a comment and accepted a proposal appended %d node.changed events, want one that names both", len(both.logged))
	}
	nodes := both.logged[0].payload.Nodes
	wantMoved("the write's first node", nodes[0], post, "comment", words, top)
	if got, want := describeChanged(nodes[1]), "accepted requirement proposed->settled under "+source; got != want || nodes[1].Address != proposal.Address {
		t.Errorf("the write's second node is %s %s, want %s %s", got, nodes[1].Address, want, proposal.Address)
	}
	accepted := []string{claimant + " routed"}
	if session := nodes[1].Author.ActingSession(); session != "" {
		accepted = append(accepted, session+" routed")
		slices.Sort(accepted)
	}
	if slices.Contains(accepted, poster+" routed") {
		t.Fatalf("control: the proposal's author is the post's author %s, so this write cannot tell whether the move woke it", poster)
	}
	if event := both.logged[0]; !event.notify || event.quiet || !slices.Equal(sessionsOf(both.recipients), accepted) {
		t.Errorf("the write that moved and accepted: notify %v, quiet %v, reaches %q; want it to notify and reach %q, and not the post's author %s",
			event.notify, event.quiet, sessionsOf(both.recipients), accepted, poster)
	}
}
