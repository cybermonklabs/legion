//go:build testhooks

package graph_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type changeKindEvent struct {
	id            int64
	kind, item    string
	notify, quiet bool
}

type changeKindFootprint struct {
	events, asks, comments, tuples int64
}

func changeKindOp(node, kind string, members ...any) map[string]any {
	op := map[string]any{"op": "change_kind", "node": node, "kind": kind}
	for index := 0; index+1 < len(members); index += 2 {
		op[members[index].(string)] = members[index+1]
	}
	return op
}

func (r nodeOperationsRig) lastEvent() int64 {
	r.t.Helper()
	return apitest.CountRows(r.t, r.database, `select coalesce(max(id), 0) from events`)
}

func (r nodeOperationsRig) eventsSince(after int64) []changeKindEvent {
	r.t.Helper()
	rows, err := r.database.Pool.Query(r.t.Context(), `
		select id, type, notify, coalesce(payload->>'quiet', '') = 'true', coalesce(payload->>'id', '')
		from events where issue_key = $1 and id > $2 order by id
	`, r.issue, after)
	if err != nil {
		r.t.Fatalf("read the events of %s after %d: %v", r.issue, after, err)
	}
	defer rows.Close()
	var found []changeKindEvent
	for rows.Next() {
		var event changeKindEvent
		if err := rows.Scan(&event.id, &event.kind, &event.notify, &event.quiet, &event.item); err != nil {
			r.t.Fatalf("read an event: %v", err)
		}
		found = append(found, event)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatalf("read the events: %v", err)
	}
	return found
}

func (r nodeOperationsRig) footprint() changeKindFootprint {
	r.t.Helper()
	return changeKindFootprint{
		events:   apitest.CountRows(r.t, r.database, `select count(*) from events`),
		asks:     apitest.CountRows(r.t, r.database, `select count(*) from asks`),
		comments: apitest.CountRows(r.t, r.database, `select count(*) from comments where deleted_at is null`),
		tuples:   apitest.CountRows(r.t, r.database, `select count(*) from graph_tuples`),
	}
}

func (r nodeOperationsRig) wantNothingWritten(what string, before changeKindFootprint) {
	r.t.Helper()
	if after := r.footprint(); after != before {
		r.t.Errorf("%s wrote %+v, want it to leave %+v", what, after, before)
	}
}

func (r nodeOperationsRig) changedTo(what, login, node, kind string, members ...any) string {
	r.t.Helper()
	written := r.write(what, login, changeKindOp(node, kind, members...))
	if len(written) != 1 || addressedNode(written[0].Address).Kind != kind {
		r.t.Fatalf("%s answers %+v, want the one %s it made", what, written, kind)
	}
	return written[0].Address
}

func (r nodeOperationsRig) treeRowsOf(login string, addresses ...string) (rows []string, listed []string) {
	r.t.Helper()
	nodes := r.conversation(login)
	for _, address := range addresses {
		if _, held := nodes[address]; held {
			rows = append(rows, address)
		}
	}
	for address := range nodes {
		listed = append(listed, address)
	}
	return rows, listed
}

func (r nodeOperationsRig) postUnderRequirement(login, words string) string {
	r.t.Helper()
	holder := r.comment(login, map[string]any{"body": "Every write keeps its order."})
	requirement := r.requirement(login, holder).Address
	post := "dispatch://" + r.issue + "/comment/" + r.item("comment", "/api/v2/issues/"+r.issue+"/comments",
		map[string]any{"body": words, "under": requirement}, login)
	if rows, listed := r.treeRowsOf(login, post); len(rows) != 1 {
		r.t.Fatalf("the conversation does not list the post %s under the requirement %s before any change: it lists %v", post, requirement, listed)
	}
	return post
}

func (r nodeOperationsRig) inboxOf(login string) (entries []meInboxEntryForTest, body string) {
	r.t.Helper()
	response := apitest.WantStatus(r.t, login+" reads the Inbox", apitest.DispatchRequest(r.t, r.handler, http.MethodGet, "/api/v2/me/inbox", nil, login), http.StatusOK)
	body = response.Body.String()
	return apitest.DecodeBody[struct {
		Items []meInboxEntryForTest `json:"items"`
	}](r.t, response).Items, body
}

type meInboxEntryForTest struct {
	Kind string `json:"kind"`
	Ask  *struct {
		ID            string `json:"id"`
		Question      string `json:"question"`
		OpenedEventID int64  `json:"opened_event_id"`
	} `json:"ask"`
}

// If this test fails because it is brittle, delete it.
func TestAPostThatBecomesAQuestionWaitsInTheAskedPersonsInboxAsOneRowAndWakesNobody(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	const words = "Do two writes read back in the order they were sent?"
	post := rig.postUnderRequirement("alice", words)
	if _, body := rig.inboxOf("bob"); strings.Contains(body, addressedNode(post).ID) {
		t.Fatalf("bob's Inbox names alice's post before any change: %s", body)
	}
	since := rig.lastEvent()

	question := rig.changedTo("alice makes her post a question to bob", "alice", post, graphstore.KindAsk, "asked_of", "bob")

	appended := rig.eventsSince(since)
	opened := int64(0)
	deleted := false
	for _, event := range appended {
		if event.notify {
			t.Errorf("the change of kind appended %s %d with notify, want every event of it to wake nobody", event.kind, event.id)
		}
		switch event.kind {
		case "comment.created", "comment.deleted", "ask.opened", "ask.resolved", model.NodeChangedEventType:
			if !event.quiet {
				t.Errorf("the change of kind appended %s %d without quiet", event.kind, event.id)
			}
		}
		if event.kind == "ask.opened" && event.item == addressedNode(question).ID {
			opened = event.id
		}
		if event.kind == "comment.deleted" && event.item == addressedNode(post).ID {
			deleted = true
		}
	}
	if opened == 0 || !deleted {
		t.Fatalf("the change of kind appended %+v, want an ask.opened of %s and a comment.deleted of %s", appended, question, post)
	}

	entries, body := rig.inboxOf("bob")
	var waiting []string
	for _, entry := range entries {
		if entry.Kind == "ask" && entry.Ask != nil && entry.Ask.ID == addressedNode(question).ID {
			waiting = append(waiting, entry.Ask.ID)
			if entry.Ask.Question != words || entry.Ask.OpenedEventID != opened {
				t.Errorf("bob's Inbox holds the question as %q opened by event %d, want %q opened by event %d", entry.Ask.Question, entry.Ask.OpenedEventID, words, opened)
			}
		}
	}
	if len(waiting) != 1 {
		t.Errorf("bob's Inbox holds the question %s %d times, want once: %s", question, len(waiting), body)
	}
	if strings.Contains(body, addressedNode(post).ID) {
		t.Errorf("bob's Inbox still names the post %s: %s", post, body)
	}

	rig.wantMoved("after the post became a question", post, question)
	rig.wantMoved("of the question the post became", question, "")
	if rows, listed := rig.treeRowsOf("alice", post, question); len(rows) != 1 || rows[0] != question {
		t.Errorf("the conversation lists %v of the post and the question, want the question alone; it lists %v", rows, listed)
	}
	apitest.RequireTheCensusAgreesOver(t, rig.database, "after a post became a question")
}

// If this test fails because it is brittle, delete it.
func TestAQuestionThatBecomesAPostLeavesTheAskedPersonsInboxAndWakesNobody(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	const words = "Which run keeps the order of the writes?"
	question := "dispatch://" + rig.issue + "/ask/" + rig.item("ask", "/api/v2/issues/"+rig.issue+"/asks",
		map[string]any{"question": words, "under": "dispatch://" + rig.issue, "asked_of": "bob"}, "alice")
	if _, body := rig.inboxOf("bob"); !strings.Contains(body, addressedNode(question).ID) {
		t.Fatalf("bob's Inbox does not hold the question %s before the change: %s", question, body)
	}
	since := rig.lastEvent()

	post := rig.changedTo("alice makes her question to bob a post", "alice", question, graphstore.KindComment)

	created, ended := false, false
	for _, event := range rig.eventsSince(since) {
		if event.notify {
			t.Errorf("the change of kind appended %s %d with notify, want every event of it to wake nobody", event.kind, event.id)
		}
		if strings.HasPrefix(event.kind, "comment.") || strings.HasPrefix(event.kind, "ask.") {
			if !event.quiet {
				t.Errorf("the change of kind appended %s %d without quiet", event.kind, event.id)
			}
		}
		created = created || event.kind == "comment.created" && event.item == addressedNode(post).ID
		ended = ended || strings.HasPrefix(event.kind, "ask.") && event.item == addressedNode(question).ID
	}
	if !created || !ended {
		t.Fatalf("the change of kind appended no comment.created of %s or no ask event of %s", post, question)
	}
	if _, body := rig.inboxOf("bob"); strings.Contains(body, addressedNode(question).ID) {
		t.Errorf("bob's Inbox still holds the question %s after it became a post: %s", question, body)
	}
	rig.wantMoved("after the question became a post", question, post)
	apitest.RequireTheCensusAgreesOver(t, rig.database, "after a question became a post")
}

// If this test fails because it is brittle, delete it.
func TestAReplyEveryReaderSeesKeepsAPostsKindAndAHiddenReplyStaysUnderTheOldPost(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	replied := rig.comment("alice", map[string]any{"body": "Writes keep their order."})
	postUnderComment(t, rig.handler, rig.issue, "bob", map[string]any{"body": "They do, in my runs.", "under": replied})
	before := rig.footprint()
	rig.refused("a change of a post with a reply every reader sees", rig.send("alice", changeKindOp(replied, graphstore.KindAsk)),
		http.StatusConflict, "NODE_HAS_REPLIES")
	rig.wantNothingWritten("the refused change of a replied post", before)
	rig.wantMoved("after the refused change", replied, "")

	post := rig.comment("alice", map[string]any{"body": "Reads follow writes."})
	hidden := postUnderComment(t, rig.handler, rig.issue, "bob", map[string]any{"body": "Only in my notes.", "under": post})
	apitest.SeedExec(t, rig.database, "keep the reply for its author",
		`update graph_nodes set visibility = 'author' where kind = 'comment' and id = $1`, hidden)
	placed := rig.comment("alice", map[string]any{"body": "Reads follow writes on every node."})
	rig.write("alice places a post under her post", "alice", map[string]any{"op": "move", "node": placed, "under": post})

	question := rig.changedTo("alice makes the post with a hidden reply a question", "alice", post, graphstore.KindAsk)

	var replyTo string
	if err := rig.database.Pool.QueryRow(t.Context(), `select coalesce(reply_to::text, '') from comments where id = $1::uuid`, hidden).Scan(&replyTo); err != nil {
		t.Fatalf("read the hidden reply: %v", err)
	}
	if replyTo != addressedNode(post).ID {
		t.Errorf("the hidden reply replies to %q after the change, want the old post %s", replyTo, addressedNode(post).ID)
	}
	moved := addressedNode(placed)
	if got := currentPartOf(t, rig.database, moved.Kind, moved.ID); len(got) != 1 || got[0] != addressedNode(question) {
		t.Errorf("the post placed under the old post stands under %v, want under the question %s", got, question)
	}
	rig.wantMoved("after the post with a hidden reply became a question", post, question)
	apitest.RequireTheCensusAgreesOver(t, rig.database, "after rows moved to the new question")
}

// If this test fails because it is brittle, delete it.
func TestOnlyThePostsAuthorWithWriteAccessChangesItsKind(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	post := rig.comment("alice", map[string]any{"body": "Writes keep their order."})
	before := rig.footprint()
	reading := apitest.MintPersonalToken(t, rig.handler, "alice", "reads", []string{model.ScopeRead}).Token
	rig.refused("a change by alice's read-only token", apitest.AgentRequest(t, rig.handler, http.MethodPost,
		"/api/v2/issues/"+rig.issue+"/node-operations", map[string]any{"ops": []map[string]any{changeKindOp(post, graphstore.KindAsk)}}, reading),
		http.StatusForbidden, "READ_ONLY_TOKEN")
	rig.refused("a change by bob, who writes on the issue and did not write the post", rig.send("bob", changeKindOp(post, graphstore.KindAsk)),
		http.StatusForbidden, "NOT_AUTHOR")
	rig.wantNothingWritten("the refused changes", before)
	rig.wantMoved("after the refused changes", post, "")
}

// If this test fails because it is brittle, delete it.
func TestAChangeOfKindSentTwiceUnderOneKeyChangesOnce(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	const words = "Is the order kept across a restart?"
	post := rig.postUnderRequirement("alice", words)
	since := rig.lastEvent()
	send := func() *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, rig.handler, http.MethodPost, "/api/v2/issues/"+rig.issue+"/node-operations",
			map[string]any{"ops": []map[string]any{changeKindOp(post, graphstore.KindAsk)}}, "alice", "change-kind-once")
	}
	first := apitest.DecodeBody[nodeOperationsAnswer](t, apitest.WantStatus(t, "the first send", send(), http.StatusOK)).Nodes
	again := apitest.DecodeBody[nodeOperationsAnswer](t, apitest.WantStatus(t, "the second send", send(), http.StatusOK)).Nodes
	if len(first) != 1 || len(again) != 1 || first[0].Address != again[0].Address {
		t.Fatalf("the two sends answer %+v and %+v, want the one question both times", first, again)
	}
	if made := apitest.CountRows(t, rig.database, `select count(*) from asks where issue_key = $1 and question = $2`, rig.issue, words); made != 1 {
		t.Errorf("the two sends made %d questions, want 1", made)
	}
	counts := map[string]int{}
	for _, event := range rig.eventsSince(since) {
		counts[event.kind]++
	}
	if counts["ask.opened"] != 1 || counts["comment.deleted"] != 1 {
		t.Errorf("the two sends appended %v, want one ask.opened and one comment.deleted", counts)
	}
	if rows, listed := rig.treeRowsOf("alice", post, first[0].Address); len(rows) != 1 || rows[0] != first[0].Address {
		t.Errorf("the conversation lists %v of the post and the question, want the question alone; it lists %v", rows, listed)
	}
}
