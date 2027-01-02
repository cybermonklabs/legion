//go:build testhooks

package graph_test

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/conversationnodes"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type nodeOperationsRig struct {
	t        *testing.T
	handler  http.Handler
	database *store.Store
	issue    string
}

type nodeOperationAnswer struct {
	Address  string `json:"address"`
	State    string `json:"state"`
	Revision string `json:"revision"`
}

type nodeOperationsAnswer struct {
	Nodes []nodeOperationAnswer `json:"nodes"`
}

const nodeOperationsAgent = ""

func newNodeOperationsRig(t *testing.T) nodeOperationsRig {
	t.Helper()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "TREE", "A conversation tree", "The quick brown fox jumps.\n")
	return nodeOperationsRig{t: t, handler: handler, database: database, issue: issue.Key}
}

func (r nodeOperationsRig) send(login string, ops ...map[string]any) *httptest.ResponseRecorder {
	r.t.Helper()
	return r.sendTo(r.issue, login, ops...)
}

func (r nodeOperationsRig) sendTo(issue, login string, ops ...map[string]any) *httptest.ResponseRecorder {
	r.t.Helper()
	path := "/api/v2/issues/" + issue + "/node-operations"
	if login == nodeOperationsAgent {
		return apitest.SessionRequest(r.t, r.handler, http.MethodPost, path, map[string]any{"ops": ops, "actor": apitest.SessionActor()})
	}
	if strings.HasPrefix(login, "dsp_") {
		return apitest.AgentRequest(r.t, r.handler, http.MethodPost, path, map[string]any{
			"ops": ops, "actor": map[string]any{"kind": "session", "id": "ses_tree_writer01"},
		}, login)
	}
	return apitest.DispatchRequest(r.t, r.handler, http.MethodPost, path, map[string]any{"ops": ops}, login)
}

func (r nodeOperationsRig) write(name, login string, ops ...map[string]any) []nodeOperationAnswer {
	r.t.Helper()
	response := r.send(login, ops...)
	if response.Code != http.StatusOK {
		r.t.Fatalf("%s: status=%d body=%s, want 200", name, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[nodeOperationsAnswer](r.t, response).Nodes
}

func (r nodeOperationsRig) create(name, login string, op map[string]any) nodeOperationAnswer {
	r.t.Helper()
	op["op"] = "create"
	return r.write(name, login, op)[0]
}

func (r nodeOperationsRig) refused(name string, response *httptest.ResponseRecorder, status int, code string) {
	r.t.Helper()
	r.t.Logf("%s: status=%d body=%s", name, response.Code, response.Body.String())
	if response.Code != status {
		r.t.Fatalf("%s: status=%d body=%s, want %d %s", name, response.Code, response.Body.String(), status, code)
	}
	if got := apitest.DecodeBody[apitest.RefusalAnswer](r.t, response).Code; got != code {
		r.t.Fatalf("%s is refused %s, want %s", name, got, code)
	}
}

func (r nodeOperationsRig) item(kind, path string, body map[string]any, login string) string {
	r.t.Helper()
	var response *httptest.ResponseRecorder
	if login == nodeOperationsAgent {
		body["actor"] = apitest.SessionActor()
		response = apitest.SessionRequest(r.t, r.handler, http.MethodPost, path, body)
	} else {
		response = apitest.DispatchRequest(r.t, r.handler, http.MethodPost, path, body, login)
	}
	if response.Code != http.StatusCreated {
		r.t.Fatalf("write the %s: status=%d body=%s", kind, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](r.t, response).ID
}

func (r nodeOperationsRig) message(login string, body map[string]any) string {
	r.t.Helper()
	return "dispatch://" + r.issue + "/message/" + r.item("message", "/api/v1/issues/"+r.issue+"/messages", body, login)
}

func (r nodeOperationsRig) comment(login string, body map[string]any) string {
	r.t.Helper()
	return "dispatch://" + r.issue + "/comment/" + r.item("comment", "/api/v1/issues/"+r.issue+"/comments", body, login)
}

func (r nodeOperationsRig) source() string {
	r.t.Helper()
	return r.message("alice", map[string]any{"body": "Every write keeps its order."})
}

func (r nodeOperationsRig) requirement(login, under string) nodeOperationAnswer {
	r.t.Helper()
	return r.create("create a requirement", login, map[string]any{"kind": "requirement", "text": "Writes keep their order.", "under": under})
}

func (r nodeOperationsRig) check(login string, serves ...string) nodeOperationAnswer {
	r.t.Helper()
	return r.create("create a check", login, map[string]any{
		"kind": "check", "text": "Two writes read back in order.", "serves": serves,
		"fields": map[string]string{"when": "after_merge"},
	})
}

func (r nodeOperationsRig) storedNodes() (nodes, tuples int64) {
	r.t.Helper()
	nodes = apitest.CountRows(r.t, r.database, `select count(*) from graph_nodes where kind in ('requirement', 'check')`)
	tuples = apitest.CountRows(r.t, r.database, `select count(*) from graph_tuples where from_kind in ('requirement', 'check')`)
	return nodes, tuples
}

func nodeOp(op string, node nodeOperationAnswer, extra ...any) map[string]any {
	return withMembers(map[string]any{"op": op, "node": node.Address, "revision": node.Revision}, extra)
}

func stateOp(node, state string, extra ...any) map[string]any {
	return withMembers(map[string]any{"op": conversationnodes.OpState, "node": node, "state": state}, extra)
}

func withMembers(body map[string]any, extra []any) map[string]any {
	for index := 0; index+1 < len(extra); index += 2 {
		body[extra[index].(string)] = extra[index+1]
	}
	return body
}

func (r nodeOperationsRig) lens(login, kind string, more map[string]any) string {
	r.t.Helper()
	return r.lensOn(r.issue, login, kind, more)
}

func (r nodeOperationsRig) lensOn(issue, login, kind string, more map[string]any) string {
	r.t.Helper()
	body := map[string]any{"on": "dispatch://" + issue, "kind": kind}
	maps.Copy(body, more)
	response := apitest.DispatchRequest(r.t, r.handler, http.MethodPost, "/api/v2/issues/"+issue+"/lenses", body, login)
	apitest.RequireTaken(r.t, "write a lens", response, http.StatusCreated)
	return apitest.DecodeBody[issues.LensInvokedForTest](r.t, response).Address
}

// If this test fails because it is brittle, delete it.
func TestANodeStandsOnlyUnderASourceOfItsIssue(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	needs := func(name, under string) {
		t.Helper()
		rig.refused(name, rig.send("alice", map[string]any{"op": "create", "kind": "requirement", "text": "A rule.", "under": under}),
			http.StatusBadRequest, "NODE_NEEDS_SOURCE")
	}
	takes := func(name, under string) {
		t.Helper()
		if written := rig.requirement("alice", under); written.State != graphstore.StateSettled {
			t.Fatalf("%s: the requirement is %s, want settled", name, written.State)
		}
	}
	forAlice := testserver.PersonalTokenOwnedBy(t, rig.database, "alice", model.ScopePerson)
	bySession := func(kind, path string, body map[string]any) string {
		t.Helper()
		body["actor"] = map[string]any{"kind": "session", "id": apitest.ActingSession}
		response := apitest.AgentRequest(t, rig.handler, http.MethodPost, path+"?session="+apitest.ActingSession, body, forAlice)
		if response.Code != http.StatusCreated {
			t.Fatalf("a session writes the %s for alice: status=%d body=%s", kind, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[struct {
			ID string `json:"id"`
		}](t, response).ID
	}
	messages, comments := "/api/v1/issues/"+rig.issue+"/messages", "/api/v1/issues/"+rig.issue+"/comments"

	takes("a person's message", rig.source())
	needs("a message a session made for alice", "dispatch://"+rig.issue+"/message/"+bySession("message", messages, map[string]any{"body": "Keep the order."}))
	takes("a comment alice made", rig.comment("alice", map[string]any{"body": "Keep the order."}))
	needs("a comment a session made for alice", "dispatch://"+rig.issue+"/comment/"+bySession("comment", comments, map[string]any{"body": "Keep the order."}))
	takes("a person's message to a session", rig.message("alice", map[string]any{"body": "Keep the order.", "target": "session:s1", "delivery": "steer"}))

	agentMessage := rig.message(nodeOperationsAgent, map[string]any{"body": "I would keep the order."})
	needs("an agent's message no person replied to", agentMessage)
	bySession("reply", messages, map[string]any{"body": "Yes, keep it.", "in_reply_to": agentMessage[len(agentMessage)-36:]})
	needs("an agent's message a session replied to for alice", agentMessage)
	rig.message("alice", map[string]any{"body": "Yes, keep it.", "in_reply_to": agentMessage[len(agentMessage)-36:]})
	takes("an agent's message a person replied to", agentMessage)

	agentComment := rig.comment(nodeOperationsAgent, map[string]any{"body": "The order matters."})
	needs("an agent's comment no person replied to", agentComment)
	bySession("reply", comments, map[string]any{"body": "Agreed.", "reply_to": agentComment[len(agentComment)-36:]})
	needs("an agent's comment a session replied to for alice", agentComment)
	rig.comment("alice", map[string]any{"body": "Agreed.", "reply_to": agentComment[len(agentComment)-36:]})
	takes("an agent's comment a person replied to", agentComment)
	takes("a comment alice made on the spec's text", rig.comment("alice", map[string]any{
		"body": "On the fox.", "anchor": map[string]string{"artifact": "spec", "quote": "brown fox"},
	}))
	onText := rig.comment(nodeOperationsAgent, map[string]any{
		"body": "The fox could jump twice.", "anchor": map[string]string{"artifact": "spec", "quote": "quick brown"},
	})
	needs("an agent's comment on the spec's text no person replied to", onText)
	takes("alice's reply in a thread that starts on the spec's text",
		rig.comment("alice", map[string]any{"body": "Once is enough.", "reply_to": onText[len(onText)-36:]}))
	takes("an agent's comment on the spec's text a person replied to", onText)

	answered := func(name, login string) string {
		t.Helper()
		ask := rig.item("ask", "/api/v1/issues/"+rig.issue+"/asks", map[string]any{
			"question": "Keep the order?", "options": []map[string]string{{"label": "Yes"}, {"label": "No"}},
		}, nodeOperationsAgent)
		needs("an ask no one answered", "dispatch://"+rig.issue+"/ask/"+ask)
		path, body := "/api/v1/asks/"+ask+"/answer", map[string]any{"selected": []string{"Yes"}}
		if strings.HasPrefix(login, "dsp_") {
			body["expected_edited_at"] = nil
			body["actor"] = map[string]any{"kind": "session", "id": apitest.ActingSession}
			apitest.WantStatus(t, name, apitest.AgentRequest(t, rig.handler, http.MethodPost, path+"?session="+apitest.ActingSession, body, login), http.StatusOK)
		} else {
			apitest.WantStatus(t, name, apitest.DispatchRequest(t, rig.handler, http.MethodPost, path, body, login), http.StatusOK)
		}
		return "dispatch://" + rig.issue + "/ask/" + ask
	}
	takes("an ask a person answered", answered("alice answers the ask", "alice"))
	needs("an ask a session answered for alice without approve", answered("a session answers for alice without approve", forAlice))
	takes("an ask a session answered for alice with approve", answered("a session answers for alice with approve",
		testserver.PersonalTokenOwnedBy(t, rig.database, "alice", model.ScopePerson, model.ScopeApprove)))

	constraint := func(issue string, extra map[string]any) string {
		body := map[string]any{"standard": "RFC 9110", "reference": "section 9.2.2"}
		for key, value := range extra {
			body[key] = value
		}
		written := apitest.DispatchRequest(t, rig.handler, http.MethodPost, "/api/v2/issues/"+issue+"/constraints", body, "alice")
		apitest.WantStatus(t, "write a constraint", written, http.StatusCreated)
		return apitest.DecodeBody[issues.ConstraintReadForTest](t, written).Address
	}
	takes("a constraint every reader sees", constraint(rig.issue, nil))
	needs("a constraint its author alone sees", constraint(rig.issue, map[string]any{"visibility": graphstore.VisibilityAuthor}))

	other := testserver.CreateTestIssue(t, rig.handler, "ELSE", "Another issue")
	needs("a constraint of another issue", constraint(other, nil))
	needs("a message of another issue", "dispatch://"+other+"/message/"+rig.item("message", "/api/v1/issues/"+other+"/messages",
		map[string]any{"body": "Elsewhere."}, "alice"))
	here := rig.message("alice", map[string]any{"body": "Here."})
	first, second := rig.requirement("alice", here), rig.requirement("alice", strings.Replace(here, "/message/", "/comment/", 1))
	elsewhere := apitest.DecodeBody[nodeOperationsAnswer](t, rig.sendTo(other, "alice", map[string]any{
		"op": "create", "kind": "requirement", "text": "Its own rule.",
		"under": "dispatch://" + other + "/message/" + rig.item("message", "/api/v1/issues/"+other+"/messages", map[string]any{"body": "There."}, "alice"),
	})).Nodes
	if len(elsewhere) != 1 {
		t.Fatalf("the other issue's requirement was not written")
	}
	rig.refused("a check serving a requirement of another issue", rig.send("alice", map[string]any{
		"op": "create", "kind": "check", "text": "A check.", "under": here, "serves": []string{elsewhere[0].Address},
		"fields": map[string]string{"when": "after_merge"},
	}), http.StatusBadRequest, "NODE_OPERATION_INPUT")
	rig.refused("a check under a requirement of another issue", rig.send("alice", map[string]any{
		"op": "create", "kind": "check", "text": "A check.", "under": elsewhere[0].Address, "serves": []string{first.Address},
		"fields": map[string]string{"when": "after_merge"},
	}), http.StatusBadRequest, "NODE_NEEDS_SOURCE")

	for _, node := range []nodeOperationAnswer{first, second} {
		if ranks := apitest.CountRows(t, rig.database, `select count(*) from graph_tuples where from_kind = 'requirement' and from_id = $1 and kind = $2`,
			node.Address[len(node.Address)-36:], graphstore.AttributePlace); ranks != 0 {
			t.Fatalf("the requirement %s, written with no after, holds %d ranks, want none: it stands by its time", node.Address, ranks)
		}
	}
}

func issueReadsOfConversationNodes(issue string) []string {
	return []string{"/api/v1/issues/" + issue, "/api/v2/issues/" + issue + "?exclude=artifacts&include=conversation_nodes"}
}

func TestTheIssueReadSaysWhetherTheConversationHoldsARequirementOrACheck(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	other := apitest.CreateInteractionIssue(t, rig.handler, "SIDE", "Another conversation tree", "A spec.\n").Key
	holds := func(when, issue string, want bool) {
		t.Helper()
		for _, target := range issueReadsOfConversationNodes(issue) {
			response := apitest.WantStatus(t, "read "+target, apitest.DispatchRequest(t, rig.handler, http.MethodGet, target, nil, "bob"), http.StatusOK)
			read := apitest.DecodeBody[map[string]json.RawMessage](t, response)
			if wanted, _ := json.Marshal(want); string(read["conversation_nodes"]) != string(wanted) {
				t.Fatalf("%s, GET %s answers conversation_nodes %q, want %s", when, target, read["conversation_nodes"], wanted)
			}
		}
	}

	holds("on a new issue", rig.issue, false)
	source := rig.source()
	rig.comment("alice", map[string]any{"body": "Which order?"})
	apitest.CreateIssueAsk(t, rig.handler, rig.issue, "Which order do writes keep?")
	holds("with only posts and an ask", rig.issue, false)

	proposal := rig.requirement(nodeOperationsAgent, source)
	holds("after an agent proposes a requirement", rig.issue, true)
	holds("with a requirement on another issue alone", other, false)
	if rejected := rig.write("alice rejects the proposal", "alice", nodeOp("delete", proposal))[0]; rejected.State != graphstore.StateGone {
		t.Fatalf("the rejected proposal is %s, want gone", rejected.State)
	}
	holds("after alice rejects the requirement", rig.issue, true)
}

func conversationOf(t *testing.T, handler http.Handler, issue, login string) []displaymodel.IssueTreeNode {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issue+"/tree?view=conversation", nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("read the conversation of %s as %s: status=%d body=%s", issue, login, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[displaymodel.IssueTreeRead](t, response).Nodes
}

// The issue read's conversation_nodes is, for each reader, whether the conversation read of that
// reader lists a requirement or a check of the issue. A proposal a person rejected is listed; a
// requirement its own writer withdrew, a requirement whose of_issue a later tuple retracted, and a
// requirement kept for its author, from every other reader, are not. The kept requirement is
// seeded: no route writes one.
func TestConversationNodesIsWhetherTheReadersConversationListsARequirementOrACheck(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	create := func(issue, login string) nodeOperationAnswer {
		t.Helper()
		source := "dispatch://" + issue + "/message/" + rig.item("message", "/api/v1/issues/"+issue+"/messages",
			map[string]any{"body": "Every write keeps its order."}, "alice")
		response := rig.sendTo(issue, login, map[string]any{"op": "create", "kind": "requirement", "text": "Writes keep their order.", "under": source})
		if response.Code != http.StatusOK {
			t.Fatalf("create a requirement on %s: status=%d body=%s", issue, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[nodeOperationsAnswer](t, response).Nodes[0]
	}
	write := func(issue, login string, op map[string]any) {
		t.Helper()
		if response := rig.sendTo(issue, login, op); response.Code != http.StatusOK {
			t.Fatalf("%s on %s: status=%d body=%s", op["op"], issue, response.Code, response.Body.String())
		}
	}
	idOf := func(node nodeOperationAnswer) string { return addressedNode(node.Address).ID }
	for _, row := range []struct {
		name       string
		arrange    func(issue string)
		alice, bob bool
	}{
		{"posts alone", func(issue string) {
			rig.item("message", "/api/v1/issues/"+issue+"/messages", map[string]any{"body": "Every write keeps its order."}, "alice")
		}, false, false},
		{"an agent's proposal", func(issue string) { create(issue, nodeOperationsAgent) }, true, true},
		{"a person's requirement", func(issue string) { create(issue, "alice") }, true, true},
		{"a proposal a person rejected", func(issue string) {
			write(issue, "alice", nodeOp("delete", create(issue, nodeOperationsAgent)))
		}, true, true},
		{"a requirement its writer withdrew", func(issue string) {
			write(issue, "alice", nodeOp("delete", create(issue, "alice")))
		}, false, false},
		{"a requirement whose of_issue is retracted", func(issue string) {
			apitest.SeedExec(t, rig.database, "retract the requirement's of_issue", `
				insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
				values ('requirement', $1, 'of_issue', 'issue', $2, now(), '{"kind":"user","id":"alice"}', 0, false)
			`, idOf(create(issue, "alice")), issue)
		}, false, false},
		{"a requirement alice keeps for herself", func(issue string) {
			apitest.SeedExec(t, rig.database, "keep the requirement for alice",
				`update graph_nodes set visibility = 'author' where kind = 'requirement' and id = $1`, idOf(create(issue, "alice")))
		}, true, false},
	} {
		issue := createUnderIssue(t, rig.handler, "TREE", row.name)
		row.arrange(issue)
		for _, reader := range []struct {
			login string
			want  bool
		}{{"alice", row.alice}, {"bob", row.bob}} {
			lists := false
			for _, node := range conversationOf(t, rig.handler, issue, reader.login) {
				lists = lists || node.Kind == graphstore.KindRequirement || node.Kind == graphstore.KindCheck
			}
			if lists != reader.want {
				t.Errorf("%s: %s's conversation read lists a requirement or a check: %t, want %t", row.name, reader.login, lists, reader.want)
			}
			for _, target := range issueReadsOfConversationNodes(issue) {
				response := apitest.WantStatus(t, "read "+target, apitest.DispatchRequest(t, rig.handler, http.MethodGet, target, nil, reader.login), http.StatusOK)
				if field := apitest.DecodeBody[map[string]json.RawMessage](t, response)["conversation_nodes"]; string(field) != strconv.FormatBool(lists) {
					t.Errorf("%s: %s's GET %s answers conversation_nodes %s, and the conversation read lists a node: %t", row.name, reader.login, target, field, lists)
				}
			}
		}
	}
}

// TestARequirementPlacedUnderAMessageStandsUnderItsComment: an older build stored a requirement
// under a post by the message's name. A move to that post, by either address, changes nothing of the
// requirement, a requirement written after it stands right after it, and a move away and back places
// it last. Production change that fails it: a move or a place that looks for the comment's name alone.
func TestARequirementPlacedUnderAMessageStandsUnderItsComment(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	comment := rig.comment("alice", map[string]any{"body": "Every write keeps its order."})
	message := strings.Replace(comment, "/comment/", "/message/", 1)
	post := comment[len(comment)-36:]
	requireOrder := func(when string, want ...nodeOperationAnswer) {
		t.Helper()
		var stands, wants []string
		for _, node := range conversationOf(t, rig.handler, rig.issue, "alice") {
			if node.Kind == graphstore.KindRequirement && node.Parent != nil && node.Parent.Kind == graphstore.KindComment && node.Parent.ID == post {
				stands = append(stands, node.ID)
			}
		}
		for _, node := range want {
			wants = append(wants, node.Address[len(node.Address)-36:])
		}
		if !slices.Equal(stands, wants) {
			t.Errorf("%s: the requirements under the post are %v, want %v", when, stands, wants)
		}
	}
	older, last := rig.requirement("alice", comment), rig.requirement("alice", comment)
	apitest.MovePartOf(t, rig.database, rig.issue, graphstore.KindRequirement, older.Address[len(older.Address)-36:], graphstore.KindMessage, post, false)
	requireOrder("stored under the message's name", older, last)
	_, before := rig.storedNodes()
	for _, under := range []string{comment, message} {
		rig.write("move it to its own place", "alice", map[string]any{"op": "move", "node": older.Address, "under": under})
	}
	if _, after := rig.storedNodes(); after != before {
		t.Errorf("a move to its own place wrote %d tuples, want none", after-before)
	}
	next := rig.create("the next one", "alice", map[string]any{
		"op": "create", "kind": "requirement", "text": "The next one.", "under": message, "after": older.Address,
	})
	requireOrder("one written after it", older, next, last)
	for _, under := range []string{rig.source(), comment} {
		rig.write("move it away and back", "alice", map[string]any{"op": "move", "node": older.Address, "under": under})
	}
	requireOrder("moved away and back", next, last, older)
}

// TestATreeWriteNamesAMovedPostBeforeItsNodeIsWritten: an older build's message is a comment at once,
// and a pass writes its graph node later. Until then a comment moves after the post, a
// requirement stands under the post and names it in informed_by, an ask moves under it, and the post
// itself moves, each as with its node. Production change that fails it: a check that asks for the node of a comment.
func TestATreeWriteNamesAMovedPostBeforeItsNodeIsWritten(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	ctx := context.Background()
	var post string
	if err := rig.database.Pool.QueryRow(ctx, `
		insert into messages (issue_key, author, body) values ($1, '{"kind":"user","id":"alice"}', 'Every write keeps its order.') returning id::text`,
		rig.issue).Scan(&post); err != nil {
		t.Fatalf("write the older build's message: %v", err)
	}
	holds := func(when string, want bool) {
		t.Helper()
		var held bool
		if err := rig.database.Pool.QueryRow(ctx, `select exists (select from graph_nodes where kind = 'comment' and id = $1)`, post).Scan(&held); err != nil {
			t.Fatal(err)
		}
		if held != want {
			t.Fatalf("%s the store holds a node of the post: %t, want %t", when, held, want)
		}
	}
	holds("before the writes", false)
	here := "dispatch://" + rig.issue + "/message/" + post
	first := rig.comment("alice", map[string]any{"body": "Which comes first?"})
	after := rig.write("a comment moves after the post", "alice", map[string]any{
		"op": "move", "node": first, "under": "dispatch://" + rig.issue, "after": here,
	})[0]
	beside := rig.create("a requirement under that comment, which the conversation lists for it", "alice", map[string]any{
		"kind": "requirement", "text": "Writes keep their order.", "under": first,
	})
	under := rig.create("a requirement under the post, informed by it", "alice", map[string]any{
		"kind": "requirement", "text": "Reads keep it too.", "under": here, "informed_by": []string{here},
	})
	ask := rig.item("ask", "/api/v1/issues/"+rig.issue+"/asks", map[string]any{"question": "Which order?", "type": "text", "actor": apitest.SessionActor()}, nodeOperationsAgent)
	rig.write("an ask moves under the post", "alice", map[string]any{"op": "move", "node": "dispatch://" + rig.issue + "/ask/" + ask, "under": here})
	moved := rig.write("the post moves", "alice", map[string]any{"op": "move", "node": here, "under": "dispatch://" + rig.issue, "after": after.Address})
	holds("after the writes", false)
	if len(moved) != 1 || moved[0].State != graphstore.StateLive || moved[0].Revision == "" {
		t.Errorf("the post's move answers %+v, want it live at a revision", moved)
	}
	events := nodeChangedEvents(t, rig.database, rig.issue)
	if last := describeAll(events[len(events)-1].payload.Nodes); !slices.Equal(last, []string{"moved comment live->live under dispatch://" + rig.issue}) {
		t.Errorf("the post's move is told as %q", last)
	}
	parents := map[string]string{}
	var roots []string
	for _, node := range conversationOf(t, rig.handler, rig.issue, "alice") {
		if node.Parent == nil || node.Parent.Kind == graphstore.KindIssue {
			roots = append(roots, node.ID)
			continue
		}
		parents[node.ID] = node.Parent.ID
	}
	if want := []string{addressedNode(first).ID, post}; !slices.Equal(roots, want) {
		t.Errorf("the tree's first level is %v, want %v", roots, want)
	}
	if want := map[string]string{addressedNode(beside.Address).ID: addressedNode(first).ID, addressedNode(under.Address).ID: post, ask: post}; !maps.Equal(parents, want) {
		t.Errorf("the nodes beneath stand under %v, want %v", parents, want)
	}
}

// If this test fails because it is brittle, delete it.
func TestOnlyACredentialThatHoldsApproveSettlesARequirement(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	source := rig.source()

	proposal := rig.requirement(nodeOperationsAgent, source)
	if proposal.State != graphstore.StateProposed {
		t.Fatalf("an agent's requirement is %s, want proposed", proposal.State)
	}
	person := testserver.PersonalTokenOwnedBy(t, rig.database, "bob", model.ScopePerson)
	byToken := apitest.AgentRequest(t, rig.handler, http.MethodPost, "/api/v2/issues/"+rig.issue+"/node-operations", map[string]any{"ops": []map[string]any{{
		"op": "create", "kind": "requirement", "text": "A person's rule, by token.", "under": source,
	}}}, person)
	if byToken.Code != http.StatusOK || apitest.DecodeBody[nodeOperationsAnswer](t, byToken).Nodes[0].State != graphstore.StateProposed {
		t.Fatalf("a person's token without approve writes: status=%d body=%s, want a proposed requirement", byToken.Code, byToken.Body.String())
	}
	rig.refused("an agent settles its proposal", rig.send(nodeOperationsAgent, nodeOp("settle", proposal)), http.StatusForbidden, "SETTLE_NOT_PERMITTED")

	settled := rig.write("alice settles the proposal", "alice", nodeOp("settle", proposal))[0]
	if settled.State != graphstore.StateSettled || settled.Revision == proposal.Revision {
		t.Fatalf("the settled requirement answers %+v, want settled at a new revision", settled)
	}
	rig.refused("settle a settled requirement", rig.send("alice", nodeOp("settle", settled)), http.StatusConflict, "NODE_NOT_PROPOSED")
	rig.refused("an agent unsettles it", rig.send(nodeOperationsAgent, nodeOp("unsettle", settled)), http.StatusForbidden, "SETTLE_NOT_PERMITTED")

	edited := rig.write("an agent edits the settled requirement", nodeOperationsAgent, nodeOp("text", settled, "text", "Writes keep the order they were sent in."))[0]
	if edited.State != graphstore.StateProposed || edited.Revision == settled.Revision {
		t.Fatalf("an agent's edit of a settled requirement answers %+v, want it proposed at a new revision", edited)
	}
	rig.refused("unsettle a proposed requirement", rig.send("alice", nodeOp("unsettle", edited)), http.StatusConflict, "NODE_NOT_SETTLED")

	again := rig.write("alice settles it again", "alice", nodeOp("settle", edited))[0]
	unsettled := rig.write("alice unsettles it", "alice", nodeOp("unsettle", again))[0]
	if unsettled.State != graphstore.StateProposed || unsettled.Revision == again.Revision {
		t.Fatalf("an unsettled requirement answers %+v, want proposed at a new revision", unsettled)
	}
	gone := rig.write("alice deletes it", "alice", nodeOp("delete", unsettled))[0]
	rig.refused("unsettle a gone requirement", rig.send("alice", nodeOp("unsettle", gone)), http.StatusConflict, "NODE_GONE")
	rig.refused("edit a gone requirement", rig.send("alice", nodeOp("text", gone, "text", "Changed.")), http.StatusConflict, "NODE_GONE")
}

//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.RequireLockWaitsPastTheRolesDefault sets, a wall-clock bound parallel tests' load could push a statement past.
func TestANodeOperationWaitsForItsNodePastTheRolesDefault(t *testing.T) {
	rig := newNodeOperationsRig(t)
	requirement := rig.requirement("alice", rig.source())
	id := requirement.Address[len(requirement.Address)-36:]
	comment := rig.comment("alice", map[string]any{"body": "A thought of its own."})
	storetest.RequireLockWaitsPastTheRolesDefault(t, rig.database, []storetest.LockWait{{
		Name: "the node an operation changes (conversationnodes.Apply)",
		Hold: func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, graphstore.NodeRowLockSQL, graphstore.KindRequirement, id)
			return err
		},
		Wait: func(ctx context.Context, tx pgx.Tx) error {
			_, err := conversationnodes.Apply(ctx, tx, model.BrowserActor("alice"), rig.issue, []conversationnodes.NodeOperation{
				{Op: conversationnodes.OpText, Node: requirement.Address, Text: "Writes keep the order they came in."},
			}, nil)
			return err
		},
	}, {
		Name: "the comment that a move places (conversationnodes.Apply)",
		Hold: func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, graphstore.NodeRowLockSQL, graphstore.KindComment, comment[len(comment)-36:])
			return err
		},
		Wait: func(ctx context.Context, tx pgx.Tx) error {
			_, err := conversationnodes.Apply(ctx, tx, model.BrowserActor("alice"), rig.issue, []conversationnodes.NodeOperation{
				{Op: conversationnodes.OpMove, Node: comment, Under: requirement.Address},
			}, nil)
			return err
		},
	}})
}

// If this test fails because it is brittle, delete it.
func TestTheStoreRefusesASettleByAWriterWithoutApprove(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	proposal := rig.requirement(nodeOperationsAgent, rig.source())
	id := proposal.Address[len(proposal.Address)-36:]
	settle := func(writer model.Actor) error {
		ctx := context.Background()
		tx, err := rig.database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		node, found, err := graphstore.ReadAnyNode(ctx, tx, graphstore.KindRequirement, id)
		if err != nil || !found {
			t.Fatalf("read the requirement: found=%v err=%v", found, err)
		}
		node.State, node.Restates, node.KeepsCause, node.Changed = graphstore.StateSettled, false, true, true
		node.MadeBy, node.MadeAt, node.SourceEvent = writer, time.Now().UTC(), graphstore.NoEvent
		return graphstore.Write(ctx, tx, []graphstore.Node{node}, nil)
	}
	agent := model.Actor{Kind: "session", ID: "session-0123456789abcdef", Credential: &model.Credential{Scopes: []string{}}}
	var permission *graphstore.ConversationPermissionError
	if err := settle(agent); !errors.As(err, &permission) {
		t.Fatalf("the store settles a requirement for a writer without approve: %v", err)
	}
	if err := settle(model.BrowserActor("alice")); err != nil {
		t.Fatalf("the store refuses a settle by a writer with approve: %v", err)
	}
}

// If this test fails because it is brittle, delete it.
func TestADeleteAndARestoreFollowTheNodesAuthorAndItsFormerState(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	source := rig.source()

	shared := rig.requirement(nodeOperationsAgent, source)
	rig.refused("the shared bearer, which proves no author, deletes its proposal", rig.send(nodeOperationsAgent, nodeOp("delete", shared)),
		http.StatusForbidden, "DELETE_NOT_PERMITTED")

	unproven := testserver.PersonalTokenOwnedBy(t, rig.database, "alice")
	claimed := rig.requirement(unproven, source)
	rig.refused("a token without person, which names a session it does not prove, deletes its proposal",
		rig.send(unproven, nodeOp("delete", claimed)), http.StatusForbidden, "DELETE_NOT_PERMITTED")

	agent := testserver.PersonalTokenOwnedBy(t, rig.database, "alice", model.ScopePerson)
	own := rig.requirement(agent, source)
	if own.State != graphstore.StateProposed {
		t.Fatalf("a requirement written on a token without approve is %s, want proposed", own.State)
	}
	ownGone := rig.write("an agent deletes its proposal", agent, nodeOp("delete", own))[0]
	if ownGone.State != graphstore.StateGone {
		t.Fatalf("the agent's deleted proposal is %s", ownGone.State)
	}
	restored := rig.write("the agent restores it", agent, nodeOp("restore", ownGone))[0]
	if restored.State != graphstore.StateProposed {
		t.Fatalf("the agent's restored proposal is %s, want proposed", restored.State)
	}
	rig.refused("restore a node that is not gone", rig.send("bob", nodeOp("restore", restored)), http.StatusConflict, "NODE_NOT_GONE")

	settled := rig.requirement("bob", source)
	rig.refused("an agent deletes another's settled requirement", rig.send(agent, nodeOp("delete", settled)),
		http.StatusForbidden, "DELETE_NOT_PERMITTED")
	others := rig.write("bob unsettles his requirement", "bob", nodeOp("unsettle", settled))[0]
	rig.refused("an agent deletes another's proposal", rig.send(agent, nodeOp("delete", others)),
		http.StatusForbidden, "DELETE_NOT_PERMITTED")

	settledAgain := rig.requirement("bob", source)
	byBob := rig.write("bob deletes the agent's proposal and his settled requirement", "bob",
		nodeOp("delete", restored), nodeOp("delete", settledAgain))
	rig.refused("an agent restores what bob deleted", rig.send(agent, nodeOp("restore", byBob[0])),
		http.StatusForbidden, "DELETE_NOT_PERMITTED")
	back := rig.write("bob restores both", "bob", nodeOp("restore", byBob[0]), nodeOp("restore", byBob[1]))
	if back[0].State != graphstore.StateProposed || back[1].State != graphstore.StateSettled {
		t.Fatalf("the restored nodes are %s and %s, want proposed and settled as before their delete", back[0].State, back[1].State)
	}
}

// If this test fails because it is brittle, delete it.
func TestAStaleRevisionIsRefusedNamingTheCurrentOne(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	written := rig.requirement("alice", rig.source())
	moved := rig.write("change the text", "alice", nodeOp("text", written, "text", "Writes keep their order, always."))[0]
	if moved.Revision == written.Revision {
		t.Fatalf("a text change kept the revision %s", written.Revision)
	}
	stale := rig.send("alice", nodeOp("text", written, "text", "A stale change."))
	if stale.Code != http.StatusConflict {
		t.Fatalf("a stale revision: status=%d body=%s, want 409", stale.Code, stale.Body.String())
	}
	body := apitest.DecodeBody[struct {
		Code            string `json:"code"`
		Node            string `json:"node"`
		CurrentRevision string `json:"current_revision"`
	}](t, stale)
	if body.Code != "NODE_CHANGED" || body.Node != written.Address || body.CurrentRevision != moved.Revision {
		t.Fatalf("a stale revision answers %+v, want NODE_CHANGED naming %s at %s", body, written.Address, moved.Revision)
	}

	lens := rig.lens("alice", "trade-off", nil)
	proposed := rig.write("propose a lens", "alice", stateOp(lens, graphstore.StateProposed))[0]
	settled := rig.write("settle it at its revision", "alice", stateOp(lens, graphstore.StateSettled, "revision", proposed.Revision))[0]
	if proposed.Address != lens || settled.Address != lens || settled.State != graphstore.StateSettled || settled.Revision == proposed.Revision {
		t.Fatalf("the lens %s is answered %+v and then %+v, want it proposed and then settled at a new revision", lens, proposed, settled)
	}
	hidden := rig.lens("alice", "trade-off", map[string]any{"visibility": graphstore.VisibilityAuthor})
	nobodys, elsewhere := "dispatch://lens/"+uuid.NewString(), rig.lensOn(apitest.CreateInteractionIssue(t, rig.handler, "ELSE", "Another tree", "Words.\n").Key, "alice", "trade-off", nil)
	for name, op := range map[string]func(node string) map[string]any{
		"state": func(node string) map[string]any {
			return stateOp(node, graphstore.StateOvertaken, "revision", proposed.Revision)
		},
		"pointers": func(node string) map[string]any {
			return map[string]any{
				"op": conversationnodes.OpPointers, "node": node, "kind": graphstore.TupleHasKind, "action": issuekit.PointerRetarget,
				"from": "trade-off", "to": "botec", "revision": proposed.Revision,
			}
		},
	} {
		stale := rig.send("alice", op(lens))
		got := apitest.DecodeBody[core.NodeChangedBody](t, stale)
		if stale.Code != http.StatusConflict || got.Code != apicode.NodeChanged.Name() || got.Node != lens || got.CurrentRevision != settled.Revision {
			t.Errorf("a %s op at a stale revision answers %d %s, want 409 NODE_CHANGED naming %s at %s", name, stale.Code, stale.Body.String(), lens, settled.Revision)
		}
		for what, address := range map[string]string{"alice's hidden lens": hidden, "another issue's lens": elsewhere} {
			apitest.RequireNobodysAnswer(t, "bob's "+name+" op on "+what, rig.send("bob", op(address)), rig.send("bob", op(nobodys)), address, nobodys)
		}
	}

	start := make(chan struct{})
	answers := make([]*httptest.ResponseRecorder, 2)
	var wait sync.WaitGroup
	for index := range answers {
		wait.Add(1)
		go func() {
			defer wait.Done()
			<-start
			answers[index] = rig.send("alice", nodeOp("text", moved, "text", "A racing change."))
		}()
	}
	close(start)
	wait.Wait()
	codes := []int{answers[0].Code, answers[1].Code}
	slices.Sort(codes)
	if codes[0] != http.StatusOK || codes[1] != http.StatusConflict {
		t.Fatalf("two writers at one revision answer %v, want one 200 and one 409", codes)
	}
}

func (r nodeOperationsRig) presentText(node nodeOperationAnswer) string {
	r.t.Helper()
	var text string
	if err := r.database.Pool.QueryRow(context.Background(), `
		select to_id from graph_tuples where from_kind = 'requirement' and from_id = $1 and kind = 'text' and asserted
		order by seq desc limit 1`, node.Address[len(node.Address)-36:]).Scan(&text); err != nil {
		r.t.Fatal(err)
	}
	return text
}

// If this test fails because it is brittle, delete it.
func TestAnAgentReplacesNoWordsAPersonWroteWithoutNamingTheRevision(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	proposal := rig.requirement(nodeOperationsAgent, rig.source())
	personWords := "Every row stays, archived rows too."
	edited := rig.write("alice rewords the agent's proposal", "alice", nodeOp("text", proposal, "text", personWords))[0]
	if edited.State != graphstore.StateProposed {
		t.Fatalf("alice's edit of a proposal answers %+v, want it still proposed", edited)
	}
	agentWords := "Only active rows stay."
	rig.refused("the agent's edit at the revision it read", rig.send(nodeOperationsAgent, nodeOp("text", proposal, "text", agentWords)),
		http.StatusConflict, "NODE_CHANGED")
	blind := rig.send(nodeOperationsAgent, map[string]any{"op": "text", "node": proposal.Address, "text": agentWords})
	rig.refused("the agent's edit naming no revision", blind, http.StatusConflict, "NODE_CHANGED")
	body := apitest.DecodeBody[struct {
		Error           string `json:"error"`
		Node            string `json:"node"`
		CurrentRevision string `json:"current_revision"`
	}](t, blind)
	if body.Node != proposal.Address || body.CurrentRevision != edited.Revision || !strings.Contains(body.Error, "read the node") {
		t.Fatalf("the edit naming no revision answers %+v, want the node at revision %s and words telling the caller to read it", body, edited.Revision)
	}
	if text := rig.presentText(proposal); text != personWords {
		t.Fatalf("the requirement reads %q after the refused edit, want alice's words", text)
	}

	seen := rig.write("the agent edits at the revision alice's edit left", nodeOperationsAgent, nodeOp("text", edited, "text", agentWords))[0]
	own := rig.write("the agent rewords its own words naming no revision", nodeOperationsAgent,
		map[string]any{"op": "text", "node": proposal.Address, "text": agentWords + " For now."})[0]
	if seen.State != graphstore.StateProposed || own.State != graphstore.StateProposed || rig.presentText(proposal) != agentWords+" For now." {
		t.Fatalf("the agent's edits answer %+v and %+v, want both proposed and its last words held", seen, own)
	}
	settled := rig.write("alice accepts the agent's words", "alice", nodeOp("settle", own))[0]
	rewritten := rig.write("bob, who holds approve, rewords it naming no revision", "bob",
		map[string]any{"op": "text", "node": proposal.Address, "text": personWords})[0]
	if settled.State != graphstore.StateSettled || rewritten.State != graphstore.StateSettled {
		t.Fatalf("the settle and bob's edit answer %+v and %+v, want both settled", settled, rewritten)
	}
	rig.refused("the agent rewords bob's settled words naming no revision",
		rig.send(nodeOperationsAgent, map[string]any{"op": "text", "node": proposal.Address, "text": agentWords}), http.StatusConflict, "NODE_CHANGED")
	again := rig.write("the agent rewords them at their revision", nodeOperationsAgent, nodeOp("text", rewritten, "text", agentWords))[0]
	if again.State != graphstore.StateProposed {
		t.Fatalf("the agent's edit of a settled requirement at its revision answers %+v, want it proposed again", again)
	}
}

// If this test fails because it is brittle, delete it.
func TestAnAgentReplacesNoFieldOrServesAPersonWroteWithoutNamingTheRevision(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	source := rig.source()
	first, second := rig.requirement("alice", source), rig.requirement("alice", source)
	check := rig.check(nodeOperationsAgent, first.Address)
	both := rig.write("alice makes the agent's check serve both requirements", "alice",
		nodeOp("set", check, "serves", []string{first.Address, second.Address}))[0]
	rig.refused("the agent narrows serves naming no revision",
		rig.send(nodeOperationsAgent, map[string]any{"op": "set", "node": check.Address, "serves": []string{first.Address}}),
		http.StatusConflict, "NODE_CHANGED")
	run := rig.write("the agent sets a field no person wrote, naming no revision", nodeOperationsAgent,
		map[string]any{"op": "set", "node": check.Address, "fields": map[string]string{"run": "go test ./..."}})[0]
	if run.Revision == both.Revision {
		t.Fatalf("the agent's field write kept the revision %s", both.Revision)
	}
	rewritten := rig.write("alice rewrites that field", "alice", nodeOp("set", run, "fields", map[string]string{"run": "go test -count=1 ./..."}))[0]
	rig.refused("the agent clears alice's field naming no revision",
		rig.send(nodeOperationsAgent, map[string]any{"op": "set", "node": check.Address, "fields": map[string]string{"run": ""}}),
		http.StatusConflict, "NODE_CHANGED")
	rig.write("the agent clears it at the revision alice's write left", nodeOperationsAgent, nodeOp("set", rewritten, "fields", map[string]string{"run": ""}))
}

// If this test fails because it is brittle, delete it.
func TestARevisionAnEarlierOpOfTheWriteNamedCoversItsLaterOps(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	source := rig.source()
	proposal := rig.requirement(nodeOperationsAgent, source)
	edited := rig.write("alice rewords the agent's proposal", "alice", nodeOp("text", proposal, "text", "Every row stays."))[0]
	other := rig.message("alice", map[string]any{"body": "Rows are kept for a year."})
	written := rig.write("the agent moves it at its revision and rewords it in the same write", nodeOperationsAgent,
		nodeOp("move", edited, "under", other), map[string]any{"op": "text", "node": proposal.Address, "text": "Rows stay a year."})
	if rig.presentText(proposal) != "Rows stay a year." || written[1].State != graphstore.StateProposed {
		t.Fatalf("the write answers %+v and the requirement reads %q, want the agent's words", written, rig.presentText(proposal))
	}
}

// If this test fails because it is brittle, delete it.
func TestAnApproversEditOfASettledNodeNamesThemItsSettler(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	proposal := rig.requirement(nodeOperationsAgent, rig.source())
	settled := rig.write("alice accepts the agent's proposal", "alice", nodeOp("settle", proposal))[0]
	settler := func() string {
		t.Helper()
		held, found, err := graphstore.ReadConversationNode(context.Background(), rig.database.Pool, graphstore.KindRequirement,
			proposal.Address[len(proposal.Address)-36:])
		if err != nil || !found || held.State != graphstore.StateSettled {
			t.Fatalf("read the requirement: %+v found=%t err=%v, want it settled", held, found, err)
		}
		return held.StatedBy.ID
	}
	if got := settler(); got != "alice" {
		t.Fatalf("the accepted requirement names %q its settler, want alice", got)
	}
	edited := rig.write("bob, who holds approve, rewords the settled requirement", "bob",
		nodeOp("text", settled, "text", "Writes keep the order they were sent in."))[0]
	if edited.State != graphstore.StateSettled {
		t.Fatalf("bob's edit answers %+v, want it settled", edited)
	}
	if got := settler(); got != "bob" {
		t.Fatalf("the requirement bob reworded names %q its settler, want bob, whose act made its present words stand", got)
	}
}

// If this test fails because it is brittle, delete it.
func TestARefusedOpWritesNothingAndAClosedIssueTakesNoWrite(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	source := rig.source()
	nodes, tuples := rig.storedNodes()
	rig.refused("a batch whose third op fails", rig.send("alice",
		map[string]any{"op": "create", "kind": "requirement", "text": "First.", "under": source},
		map[string]any{"op": "create", "kind": "requirement", "text": "Second.", "under": source},
		map[string]any{"op": "create", "kind": "check", "text": "Third.", "under": source, "serves": []string{"dispatch://requirement/not-a-uuid"}},
	), http.StatusBadRequest, "NODE_OPERATION_INPUT")
	if afterNodes, afterTuples := rig.storedNodes(); afterNodes != nodes || afterTuples != tuples {
		t.Fatalf("a refused batch left %d nodes and %d tuples, want %d and %d", afterNodes, afterTuples, nodes, tuples)
	}

	earlier := rig.lens("alice", "trade-off", nil)
	lens := rig.lens("alice", "conway", nil)
	graph := func() int64 {
		t.Helper()
		return apitest.CountRows(t, rig.database, `select (select count(*) from graph_nodes) + (select count(*) from graph_tuples) + (select count(*) from events)`)
	}
	pointed := map[string]any{"op": conversationnodes.OpPointers, "node": lens, "kind": graphstore.TupleTriggeredBy, "action": issuekit.PointerAppend, "to": earlier}
	created := map[string]any{"op": "create", "kind": "requirement", "text": "Third.", "under": source}
	before := graph()
	rig.refused("a state, pointers and a create whose last op fails", rig.send("alice", stateOp(lens, graphstore.StateProposed), pointed,
		map[string]any{"op": "create", "kind": "requirement", "text": "Third.", "under": "dispatch://lens/" + uuid.NewString()}),
		http.StatusBadRequest, "NODE_NEEDS_SOURCE")
	rig.refused("a create and pointers whose last op, a state, fails", rig.send("alice", created, pointed, stateOp(earlier, graphstore.StateSettled)),
		http.StatusConflict, "NODE_NOT_PROPOSED")
	rig.refused("a create and a state whose last op, pointers, fails", rig.send("alice", created, stateOp(lens, graphstore.StateProposed),
		map[string]any{"op": conversationnodes.OpPointers, "node": earlier, "kind": graphstore.TupleTriggeredBy, "action": issuekit.PointerAppend, "to": lens}),
		http.StatusBadRequest, "INVALID_POINTER")
	if after := graph(); after != before {
		t.Fatalf("the refused batches left %d nodes, tuples and events, want the %d before them", after, before)
	}
	taken := rig.write("a state, pointers and a create", "alice", stateOp(lens, graphstore.StateProposed), pointed, created)
	if len(taken) != 3 || taken[0] != taken[1] || taken[0].Address != lens || taken[0].State != graphstore.StateProposed || taken[2].State != graphstore.StateSettled || graph() == before {
		t.Fatalf("a state, pointers and a create answer %+v, want the lens %s proposed twice at one revision and the settled requirement", taken, lens)
	}
	for name, op := range map[string]map[string]any{
		"a state with a text":      stateOp(lens, graphstore.StateLive, "text", "Words."),
		"a state with a kind":      stateOp(lens, graphstore.StateLive, "kind", graphstore.TupleHasKind),
		"a state with a far end":   stateOp(lens, graphstore.StateLive, "to", earlier),
		"pointers with a state":    {"op": conversationnodes.OpPointers, "node": lens, "kind": graphstore.TupleTriggeredBy, "action": issuekit.PointerRetract, "to": earlier, "state": graphstore.StateLive},
		"pointers with a place":    {"op": conversationnodes.OpPointers, "node": lens, "kind": graphstore.TupleTriggeredBy, "action": issuekit.PointerRetract, "to": earlier, "under": source},
		"a settle with a state":    {"op": "settle", "node": taken[2].Address, "state": graphstore.StateSettled},
		"a create with an action":  {"op": "create", "kind": "requirement", "text": "Fourth.", "under": source, "action": issuekit.PointerAppend},
		"a create with a from end": {"op": "create", "kind": "requirement", "text": "Fourth.", "under": source, "from": earlier},
	} {
		rig.refused(name, rig.send("alice", op), http.StatusBadRequest, "NODE_OPERATION_INPUT")
	}

	requirement := rig.requirement("alice", source)
	rig.refused("a before_merge check without a negative control", rig.send("alice", map[string]any{
		"op": "create", "kind": "check", "text": "Runs before merge.", "serves": []string{requirement.Address},
	}), http.StatusBadRequest, "NEGATIVE_CONTROL_REQUIRED")
	rig.refused("a check field outside its choices", rig.send("alice", map[string]any{
		"op": "create", "kind": "check", "text": "Runs someday.", "serves": []string{requirement.Address},
		"fields": map[string]string{"when": "someday"},
	}), http.StatusBadRequest, "INVALID_ATTRIBUTE_VALUE")
	check := rig.create("a before_merge check with its negative control", "alice", map[string]any{
		"kind": "check", "text": "Runs before merge.", "serves": []string{requirement.Address},
		"fields": map[string]string{"negative_control": "Reverse the order and watch it fail."},
	})
	rig.refused("a set that clears when", rig.send("alice", nodeOp("set", check, "fields", map[string]string{"when": ""})),
		http.StatusBadRequest, "NODE_OPERATION_INPUT")
	rig.refused("a check under a requirement it does not serve", rig.send("alice", map[string]any{
		"op": "create", "kind": "check", "text": "Misplaced.", "under": requirement.Address,
		"serves": []string{rig.requirement("alice", source).Address}, "fields": map[string]string{"when": "after_merge"},
	}), http.StatusBadRequest, "NODE_NEEDS_SOURCE")

	apitest.CloseIssue(t, rig.handler, rig.issue)
	rig.refused("a write to a closed issue", rig.send("alice", nodeOp("text", requirement, "text", "After the close.")),
		http.StatusConflict, "ISSUE_CLOSED")
	rig.refused("a state and a text on a closed issue", rig.send("alice", stateOp(lens, graphstore.StateLive), nodeOp("text", requirement, "text", "After the close.")),
		http.StatusConflict, "ISSUE_CLOSED")
	rig.write("a state and pointers on a closed issue, which their routes take", "alice", stateOp(lens, graphstore.StateLive),
		map[string]any{"op": conversationnodes.OpPointers, "node": lens, "kind": graphstore.TupleTriggeredBy, "action": issuekit.PointerRetract, "to": earlier})
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestACheckNodeIsJudgedUnderTheBlockSchemaItsWriteCommitsWith(t *testing.T) {
	for _, step := range []struct {
		name, surface string
		commits       int
	}{
		{"a value the installed schema keeps", "browser", 2},
		{"a value the installed schema drops", "api", 1},
	} {
		t.Run(step.name, func(t *testing.T) {
			apitest.UseServedBlockSchema(t)
			rig := newNodeOperationsRig(t)
			requirement := rig.requirement("alice", rig.source())
			nodes, tuples := rig.storedNodes()
			commits := apitest.InstallAtDirectCommit(t, apitest.SchemaWithAttribute(t, "check", "surface", func(surface *pmdoc.BlockAttribute) {
				surface.Choices = []string{"browser", "cli"}
			}))
			response := rig.send("alice", map[string]any{
				"op": "create", "kind": "check", "text": "Runs before merge.", "serves": []string{requirement.Address},
				"fields": map[string]string{"surface": step.surface, "negative_control": "Reverse the order and watch it fail."},
			})
			if got := int(commits.Load()); got != step.commits {
				t.Fatalf("the write reached %d commits, want %d: status=%d body=%s", got, step.commits, response.Code, response.Body.String())
			}
			afterNodes, afterTuples := rig.storedNodes()
			if step.surface == "api" {
				rig.refused("a check whose surface the installed schema drops", response, http.StatusBadRequest, "INVALID_ATTRIBUTE_VALUE")
				if afterNodes != nodes || afterTuples != tuples {
					t.Fatalf("the refused check left %d nodes and %d tuples, want %d and %d", afterNodes, afterTuples, nodes, tuples)
				}
				return
			}
			if response.Code != http.StatusOK || afterNodes != nodes+1 {
				t.Fatalf("the overtaken write answered %d %s and left %d nodes, want 200 and %d", response.Code, response.Body.String(), afterNodes, nodes+1)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestEveryCheckKeepsARequirementItServes(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	source := rig.source()
	requirement := rig.requirement("alice", source)
	check := rig.check(nodeOperationsAgent, requirement.Address)
	if placed := apitest.CountRows(t, rig.database, `
		select count(*) from graph_nodes n join issues i on i.key = '`+rig.issue+`'
		where n.id in ('`+requirement.Address[len(requirement.Address)-36:]+`', '`+check.Address[len(check.Address)-36:]+`')
		  and n.project_key = i.project_key`); placed != 2 {
		t.Fatalf("%d of the requirement and the check are stored in their issue's project, want both", placed)
	}
	nodes, tuples := rig.storedNodes()

	alone := rig.send("alice", nodeOp("delete", requirement))
	if alone.Code != http.StatusConflict {
		t.Fatalf("delete a requirement its check serves alone: status=%d body=%s, want 409", alone.Code, alone.Body.String())
	}
	refusal := apitest.DecodeBody[struct {
		Code   string   `json:"code"`
		Checks []string `json:"checks"`
	}](t, alone)
	if refusal.Code != "REQUIREMENT_HAS_CHECKS" || !slices.Equal(refusal.Checks, []string{check.Address}) {
		t.Fatalf("delete a requirement its check serves alone answers %+v, want REQUIREMENT_HAS_CHECKS naming %s", refusal, check.Address)
	}
	if afterNodes, afterTuples := rig.storedNodes(); afterNodes != nodes || afterTuples != tuples {
		t.Fatalf("a refused delete left %d nodes and %d tuples, want %d and %d", afterNodes, afterTuples, nodes, tuples)
	}

	both := rig.write("delete the requirement and its check", "alice", nodeOp("delete", requirement), nodeOp("delete", check))
	if both[0].State != graphstore.StateGone || both[1].State != graphstore.StateGone {
		t.Fatalf("the deleted pair is %s and %s", both[0].State, both[1].State)
	}
	rig.refused("restore the check alone", rig.send("alice", nodeOp("restore", both[1])), http.StatusConflict, "REQUIREMENT_HAS_CHECKS")
	back := rig.write("restore the requirement and its check", "alice", nodeOp("restore", both[0]), nodeOp("restore", both[1]))
	if back[0].State != graphstore.StateSettled || back[1].State != graphstore.StateProposed {
		t.Fatalf("the restored pair is %s and %s, want settled and proposed as before", back[0].State, back[1].State)
	}

	second := rig.requirement("alice", source)
	shared := rig.check("alice", back[0].Address, second.Address)
	kept := rig.write("delete one of two requirements a check serves", "alice", nodeOp("delete", second))
	if kept[0].State != graphstore.StateGone {
		t.Fatalf("the second requirement is %s, want gone", kept[0].State)
	}
	rig.refused("delete the requirement both checks still serve", rig.send("alice", nodeOp("delete", back[0])),
		http.StatusConflict, "REQUIREMENT_HAS_CHECKS")
	third := rig.requirement("alice", source)
	rig.refused("a check's serves moved off the requirement it stands under", rig.send("alice",
		nodeOp("set", shared, "serves", []string{third.Address})), http.StatusBadRequest, "NODE_NEEDS_SOURCE")
	moved := rig.write("move the check's serves and its place to a new requirement", "alice",
		nodeOp("set", shared, "serves", []string{third.Address}),
		map[string]any{"op": "move", "node": shared.Address, "under": third.Address})
	if moved[1].State != graphstore.StateSettled || moved[1].Revision == shared.Revision {
		t.Fatalf("the check whose serves and place moved answers %+v, want settled at a new revision", moved[1])
	}
}

// If this test fails because it is brittle, delete it.
func TestARestoredNodeComesBackOnlyWhereAWriteCouldPlaceIt(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	state := func(node nodeOperationAnswer) string {
		t.Helper()
		var held string
		if err := rig.database.Pool.QueryRow(context.Background(), `select state from graph_nodes where id = $1`,
			node.Address[len(node.Address)-36:]).Scan(&held); err != nil {
			t.Fatalf("read the state of %s: %v", node.Address, err)
		}
		return held
	}
	comment := rig.comment("alice", map[string]any{"body": "Keep every write in order."})
	requirement, stays := rig.requirement("alice", comment), rig.requirement("alice", comment)
	gone := rig.write("delete the requirement", "alice", nodeOp("delete", requirement))[0]
	apitest.WantStatus(t, "alice deletes the comment", apitest.DispatchRequest(t, rig.handler, http.MethodDelete,
		"/api/v1/comments/"+comment[len(comment)-36:], nil, "alice"), http.StatusOK)
	if held := state(stays); held != graphstore.StateSettled {
		t.Fatalf("a requirement whose source was deleted later is %s, want settled as it was", held)
	}
	nodes, tuples := rig.storedNodes()
	rig.refused("restore a requirement whose source was deleted while it was gone", rig.send("alice", nodeOp("restore", gone)),
		http.StatusBadRequest, "NODE_NEEDS_SOURCE")
	if afterNodes, afterTuples := rig.storedNodes(); afterNodes != nodes || afterTuples != tuples || state(gone) != graphstore.StateGone {
		t.Fatalf("a refused restore left %d nodes and %d tuples and the requirement %s, want %d, %d and gone",
			afterNodes, afterTuples, state(gone), nodes, tuples)
	}
	rig.refused("restore it and move it under a message in the same write", rig.send("alice",
		nodeOp("restore", gone), map[string]any{"op": "move", "node": gone.Address, "under": rig.source()}),
		http.StatusBadRequest, "NODE_NEEDS_SOURCE")

	first, second := rig.requirement("alice", rig.source()), rig.requirement("alice", rig.source())
	check := rig.check("alice", first.Address, second.Address)
	firstGone := rig.write("delete the requirement the check stands under, which serves another too", "alice", nodeOp("delete", first))[0]
	revision, err := graphstore.NodeRevision(context.Background(), rig.database.Pool, graphstore.KindCheck, check.Address[len(check.Address)-36:])
	if err != nil || revision != check.Revision || state(check) != graphstore.StateSettled {
		t.Fatalf("the check under the deleted requirement is %s at %q (%v), want settled at %s as it was", state(check), revision, err, check.Revision)
	}
	rig.refused("create a check under the deleted requirement", rig.send("alice", map[string]any{
		"op": "create", "kind": "check", "text": "Under a gone rule.", "under": first.Address, "serves": []string{second.Address},
		"fields": map[string]string{"when": "after_merge"},
	}), http.StatusBadRequest, "NODE_NEEDS_SOURCE")
	checkGone := rig.write("delete the check", "alice", nodeOp("delete", check))[0]
	if back := rig.write("restore the check under its deleted requirement", "alice", nodeOp("restore", checkGone))[0]; back.State != graphstore.StateSettled {
		t.Fatalf("the restored check is %s, want settled as before its delete", back.State)
	}
	rig.write("restore the requirement", "alice", nodeOp("restore", firstGone))
	placed, err := graphstore.CurrentOut(context.Background(), rig.database.Pool, graphstore.KindCheck, check.Address[len(check.Address)-36:],
		[]string{graphstore.TuplePartOf})
	if err != nil || len(placed) != 1 || placed[0].ToKind != graphstore.KindRequirement || conversationnodes.Address(placed[0].ToKind, placed[0].ToID) != first.Address {
		t.Fatalf("the check stands under %+v (%v), want the requirement %s as before", placed, err, first.Address)
	}
}

// If this test fails because it is brittle, delete it.
func TestTwoWritesNamingEachOthersNodesAreRefusedWithoutWaiting(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	ctx := context.Background()
	other := testserver.CreateTestIssue(t, rig.handler, "ELSE", "Another issue")
	ours := rig.requirement("alice", rig.source())
	theirs := apitest.DecodeBody[nodeOperationsAnswer](t, rig.sendTo(other, "alice", map[string]any{
		"op": "create", "kind": "requirement", "text": "Its own rule.",
		"under": "dispatch://" + other + "/message/" + rig.item("message", "/api/v1/issues/"+other+"/messages", map[string]any{"body": "There."}, "alice"),
	})).Nodes
	if len(theirs) != 1 {
		t.Fatalf("the other issue's requirement was not written")
	}
	edit := func(tx pgx.Tx, issue string, node nodeOperationAnswer, words string) error {
		_, err := conversationnodes.Apply(ctx, tx, model.BrowserActor("alice"), issue,
			[]conversationnodes.NodeOperation{{Op: conversationnodes.OpText, Node: node.Address, Text: words}}, nil)
		return err
	}
	writers := make([]pgx.Tx, 2)
	for index, own := range []struct {
		issue string
		node  nodeOperationAnswer
	}{{rig.issue, ours}, {other, theirs[0]}} {
		tx, err := rig.database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if err := edit(tx, own.issue, own.node, "Each edits its own first."); err != nil {
			t.Fatalf("edit the node of %s: %v", own.issue, err)
		}
		writers[index] = tx
	}
	answers := make(chan error, 2)
	go func() { answers <- edit(writers[0], rig.issue, theirs[0], "Named from the other issue.") }()
	go func() { answers <- edit(writers[1], other, ours, "Named from the other issue.") }()
	for range 2 {
		select {
		case err := <-answers:
			var refusal *conversationnodes.Refusal
			if !errors.As(err, &refusal) || refusal.Code != apicode.NotFound {
				t.Errorf("a write naming a node of another issue, whose writer holds that node, answers %v, want 404 NOT_FOUND", err)
			}
		case <-time.After(20 * time.Second):
			t.Fatal("a write naming a node of another issue waits on that issue's writer")
		}
	}
}

type treeAgent struct {
	caller  *testserver.BrokerCaller
	session string
}

func newTreeAgent(t *testing.T, rig *testserver.BrokerTokenRig, session string) *treeAgent {
	t.Helper()
	caller := testserver.NewBrokerCaller(t)
	answer := apitest.PersonScopedTokenAnswer(caller.Jkt)
	answer.Session = session
	rig.Broker.Says(session, answer)
	return &treeAgent{caller: caller, session: session}
}

func brokerTreeIssue(t *testing.T, rig *testserver.BrokerTokenRig) string {
	t.Helper()
	if created := rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": apitest.BrokerTestProject, "name": "Broker"}); created.Code != http.StatusCreated {
		t.Fatalf("create the project as a person: status=%d body=%s", created.Code, created.Body.String())
	}
	issued := rig.AsPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": apitest.BrokerTestProject, "title": "Rules an agent may not drop", "spec": "# Spec",
	})
	if issued.Code != http.StatusCreated {
		t.Fatalf("create the issue as a person: status=%d body=%s", issued.Code, issued.Body.String())
	}
	return apitest.DecodeBody[struct {
		Key string `json:"key"`
	}](t, issued).Key
}

func postAuthor(t *testing.T, rig *testserver.BrokerTokenRig, id string) (model.Actor, []byte) {
	t.Helper()
	var stored []byte
	if err := rig.Database.Pool.QueryRow(context.Background(), `select author from comments where id = $1::uuid`, id).Scan(&stored); err != nil {
		t.Fatalf("read the author of the comment %s: %v", id, err)
	}
	var author model.Actor
	if err := json.Unmarshal(stored, &author); err != nil {
		t.Fatalf("decode the author %s: %v", stored, err)
	}
	return author, stored
}

func brokerTreeSource(t *testing.T, rig *testserver.BrokerTokenRig, key string) string {
	t.Helper()
	sent := rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+key+"/messages", map[string]any{"body": "Keep every write in order."})
	if sent.Code != http.StatusCreated {
		t.Fatalf("alice writes the source: status=%d body=%s", sent.Code, sent.Body.String())
	}
	return "dispatch://" + key + "/message/" + apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, sent).ID
}

// If this test fails because it is brittle, delete it.
func TestAPersonalTokenThatNamesAnAgentsSessionIsNotThatAgent(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	key := brokerTreeIssue(t, rig)
	agent := newTreeAgent(t, rig, "ses_a1b2c3d4e5f6")
	token := testserver.PersonalTokenOwnedBy(t, rig.Database, apitest.BrokerTestPerson, model.ScopePerson)
	path := "/api/v2/issues/" + key + "/node-operations"
	byAgent := func(name string, op map[string]any) nodeOperationAnswer {
		t.Helper()
		response := rig.Serve(agent.caller.Presenting(t, http.MethodPost, path, agent.session, map[string]any{"ops": []map[string]any{op}}))
		if response.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s, want 200", name, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[nodeOperationsAnswer](t, response).Nodes[0]
	}
	byToken := func(name string, op map[string]any) {
		t.Helper()
		response := apitest.AgentRequest(t, rig.Handler, http.MethodPost, path+"?session="+agent.session, map[string]any{"ops": []map[string]any{op}}, token)
		if response.Code != http.StatusForbidden || apitest.DecodeBody[apitest.RefusalAnswer](t, response).Code != "DELETE_NOT_PERMITTED" {
			t.Errorf("%s: status=%d body=%s, want 403 DELETE_NOT_PERMITTED", name, response.Code, response.Body.String())
		}
	}
	proposal := byAgent("the agent proposes a requirement", map[string]any{
		"op": "create", "kind": "requirement", "text": "Writes keep their order.", "under": brokerTreeSource(t, rig, key),
	})
	byToken("alice's personal token, naming the agent's session, deletes its proposal", nodeOp("delete", proposal))
	gone := byAgent("the agent deletes its proposal", nodeOp("delete", proposal))
	byToken("the token, naming the agent's session, restores it", nodeOp("restore", gone))
	byAgent("the agent restores it", nodeOp("restore", gone))
}

// If this test fails because it is brittle, delete it.
func TestATokenNeverRestoresWhatItsPersonDeletedAtTheBrowser(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	token := testserver.PersonalTokenOwnedBy(t, rig.database, "alice", model.ScopePerson)
	proposal := rig.requirement(token, rig.source())
	gone := rig.write("alice deletes the token's proposal at the browser", "alice", nodeOp("delete", proposal))[0]
	rig.refused("the token restores what alice deleted", rig.send(token, nodeOp("restore", gone)), http.StatusForbidden, "DELETE_NOT_PERMITTED")
	deleted := rig.write("the token deletes its own proposal", token, nodeOp("delete", rig.requirement(token, rig.source())))[0]
	rig.write("the token restores what it deleted", token, nodeOp("restore", deleted))
}

// If this test fails because it is brittle, delete it.
func TestAnAgentOfAPersonDeletesOnlyAProposalItWroteThatWasNeverSettled(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	key := brokerTreeIssue(t, rig)
	source := brokerTreeSource(t, rig, key)
	a, b := newTreeAgent(t, rig, "ses_a1b2c3d4e5f6"), newTreeAgent(t, rig, "ses_f6e5d4c3b2a1")
	path := "/api/v2/issues/" + key + "/node-operations"
	send := func(by *treeAgent, ops ...map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		if by == nil {
			return rig.AsPerson(t, http.MethodPost, path, map[string]any{"ops": ops})
		}
		return rig.Serve(by.caller.Presenting(t, http.MethodPost, path, by.session, map[string]any{"ops": ops}))
	}
	write := func(name string, by *treeAgent, op map[string]any) nodeOperationAnswer {
		t.Helper()
		response := send(by, op)
		if response.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s, want 200", name, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[nodeOperationsAnswer](t, response).Nodes[0]
	}
	refused := func(name string, response *httptest.ResponseRecorder) {
		t.Helper()
		if response.Code != http.StatusForbidden || apitest.DecodeBody[apitest.RefusalAnswer](t, response).Code != "DELETE_NOT_PERMITTED" {
			t.Errorf("%s: status=%d body=%s, want 403 DELETE_NOT_PERMITTED", name, response.Code, response.Body.String())
		}
	}
	create := map[string]any{"op": "create", "kind": "requirement", "text": "Writes keep their order.", "under": source}

	accepted := write("alice writes a requirement", nil, create)
	edited := write("an agent of alice edits it", a, nodeOp("text", accepted, "text", "Writes keep the order they were sent in."))
	if accepted.State != graphstore.StateSettled || edited.State != graphstore.StateProposed {
		t.Fatalf("alice's requirement is %s and %s after her agent's edit, want settled, then proposed", accepted.State, edited.State)
	}
	refused("that agent deletes the requirement it made proposed", send(a, nodeOp("delete", edited)))

	proposal := write("an agent proposes a requirement", a, create)
	settled := write("alice accepts it", nil, nodeOp("settle", proposal))
	reworded := write("the agent edits it", a, nodeOp("text", settled, "text", "Writes keep the order they were sent in."))
	refused("the agent deletes its proposal, which was accepted once", send(a, nodeOp("delete", reworded)))

	own := write("an agent proposes another requirement", a, create)
	var stored []byte
	if err := rig.Database.Pool.QueryRow(context.Background(), `select made_by from graph_nodes where id = $1`,
		own.Address[len(own.Address)-36:]).Scan(&stored); err != nil {
		t.Fatalf("read the proposal's author: %v", err)
	}
	var author model.Actor
	if err := json.Unmarshal(stored, &author); err != nil {
		t.Fatalf("decode the proposal's author %s: %v", stored, err)
	}
	if author.Kind != "user" || author.ID != apitest.BrokerTestPerson || !author.Proven ||
		author.Act == nil || author.Act.Session != a.session || !author.Act.SessionProven {
		t.Fatalf("the agent's proposal is stored as written by %s, want %s acting through the proven session %s", stored, apitest.BrokerTestPerson, a.session)
	}
	refused("another agent of alice deletes it", send(b, nodeOp("delete", own)))
	gone := write("the agent that wrote it deletes it", a, nodeOp("delete", own))
	refused("another agent of alice restores it", send(b, nodeOp("restore", gone)))
	back := write("the agent that deleted it restores it", a, nodeOp("restore", gone))
	for _, node := range []nodeOperationAnswer{edited, reworded, back} {
		write("alice deletes "+node.Address, nil, nodeOp("delete", node))
	}
}

// If this test fails because it is brittle, delete it.
func TestAPostAnAgentOfAPersonWroteIsNoSourceOfARequirement(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	key := brokerTreeIssue(t, rig)
	agent := newTreeAgent(t, rig, "ses_a1b2c3d4e5f6")
	ctx := context.Background()
	const alone = `{"kind":"session","id":"ses_f6e5d4c3b2a1"}`
	seed := func(statement string, args ...any) string {
		t.Helper()
		var id string
		if err := rig.Database.Pool.QueryRow(ctx, statement, args...).Scan(&id); err != nil {
			t.Fatalf("seed an agent's post: %v", err)
		}
		return id
	}
	agentComment := func(head any) string {
		return seed(`insert into comments (issue_key, author, body, reply_to, answers)
			values ($1, $2::jsonb, 'The order matters.', $3::uuid, $3::uuid) returning id::text`, key, alone, head)
	}
	post := func(by *treeAgent, path string, body map[string]any) string {
		t.Helper()
		var response *httptest.ResponseRecorder
		if by == nil {
			response = rig.AsPerson(t, http.MethodPost, path, body)
		} else {
			response = rig.Serve(by.caller.Presenting(t, http.MethodPost, path, by.session, body))
		}
		if response.Code != http.StatusCreated {
			t.Fatalf("post to %s: status=%d body=%s", path, response.Code, response.Body.String())
		}
		id := apitest.DecodeBody[struct {
			ID string `json:"id"`
		}](t, response).ID
		author, stored := postAuthor(t, rig, id)
		switch {
		case by != nil && (author.Act == nil || author.Act.Session != by.session):
			t.Fatalf("the agent's post to %s is stored as written by %s, which names no act of the session %s", path, stored, by.session)
		case by == nil && (author.Kind != "user" || author.ID != apitest.BrokerTestPerson || author.Act != nil && author.Act.Session != ""):
			t.Fatalf("alice's post to %s is stored as written by %s, want %s herself", path, stored, apitest.BrokerTestPerson)
		}
		return id
	}
	comments, messages := "/api/v1/issues/"+key+"/comments", "/api/v1/issues/"+key+"/messages"
	for _, source := range []struct {
		name, kind string
		post       func(by *treeAgent) string
	}{
		{"a comment", graphstore.KindComment, func(by *treeAgent) string {
			return post(by, comments, map[string]any{"body": "Keep the order."})
		}},
		{"an agent's comment replied to", graphstore.KindComment, func(by *treeAgent) string {
			root := agentComment(nil)
			post(by, comments, map[string]any{"body": "Agreed.", "reply_to": root})
			return root
		}},
		{"an agent's comment answered in its thread", graphstore.KindComment, func(by *treeAgent) string {
			head := agentComment(nil)
			answered := agentComment(head)
			reply := post(by, comments, map[string]any{"body": "Agreed.", "reply_to": answered})
			var replyTo, answers string
			if err := rig.Database.Pool.QueryRow(ctx, `select reply_to::text, answers::text from comments where id = $1::uuid`, reply).
				Scan(&replyTo, &answers); err != nil || replyTo != head || answers != answered {
				t.Fatalf("the reply is stored under %s answering %s (%v), want under the head %s answering %s", replyTo, answers, err, head, answered)
			}
			return answered
		}},
		{"a message", graphstore.KindMessage, func(by *treeAgent) string {
			return post(by, messages, map[string]any{"body": "Keep the order."})
		}},
		{"an agent's message replied to", graphstore.KindMessage, func(by *treeAgent) string {
			root := agentComment(nil)
			post(by, messages, map[string]any{"body": "Yes, keep it.", "in_reply_to": root})
			return root
		}},
	} {
		for _, writer := range []struct {
			name  string
			by    *treeAgent
			taken bool
		}{{"alice at the browser", nil, true}, {"an agent of alice", agent, false}} {
			under := "dispatch://" + key + "/" + source.kind + "/" + source.post(writer.by)
			response := rig.AsPerson(t, http.MethodPost, "/api/v2/issues/"+key+"/node-operations", map[string]any{"ops": []map[string]any{{
				"op": "create", "kind": "requirement", "text": "Writes keep their order.", "under": under,
			}}})
			switch {
			case writer.taken && response.Code != http.StatusOK:
				t.Errorf("a requirement under %s, written by %s: status=%d body=%s, want 200", source.name, writer.name, response.Code, response.Body.String())
			case !writer.taken && (response.Code != http.StatusBadRequest || apitest.DecodeBody[apitest.RefusalAnswer](t, response).Code != "NODE_NEEDS_SOURCE"):
				t.Errorf("a requirement under %s, written by %s: status=%d body=%s, want 400 NODE_NEEDS_SOURCE", source.name, writer.name, response.Code, response.Body.String())
			}
		}
	}
}

// settle, unsettle, delete and restore write the state of the node and read nothing else, so a
// write that names text, under, after, serves, informed_by or fields with one of them is refused: the writer would
// otherwise take it as written.
func TestASettleUnsettleDeleteOrRestoreNamingWordsAPlaceServesOrFieldsIsRefused(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	source := rig.source()
	proposal := rig.requirement(nodeOperationsAgent, source)
	named := []struct {
		name, member string
		value        any
	}{
		{"text", "text", "Written by the way."},
		{"a place", "under", source},
		{"serves", "serves", []string{source}},
		{"fields", "fields", map[string]any{"when": "before_merge"}},
		{"a place after a node", "after", source},
		{"what informed it", "informed_by", []string{source}},
	}
	for _, op := range []string{"settle", "unsettle", "delete", "restore"} {
		for _, with := range named {
			rig.refused(op+" naming "+with.name, rig.send("alice", nodeOp(op, proposal, with.member, with.value)),
				http.StatusBadRequest, "NODE_OPERATION_INPUT")
		}
	}
	settled := rig.write("alice settles it with node and revision alone", "alice", nodeOp("settle", proposal))[0]
	if settled.State != graphstore.StateSettled {
		t.Errorf("a settle of node and revision alone answers %+v, want it settled", settled)
	}
}

func (r nodeOperationsRig) informedBy(node nodeOperationAnswer) []string {
	r.t.Helper()
	rows, err := r.database.Pool.Query(context.Background(), `
		select kind || '/' || id from (
			select distinct on (to_kind, to_id) to_kind as kind, to_id as id, asserted from graph_tuples
			where from_kind = 'requirement' and from_id = $1 and kind = $2
			order by to_kind, to_id, seq desc
		) newest where asserted order by 1`, node.Address[len(node.Address)-36:], graphstore.TupleInformedBy)
	if err != nil {
		r.t.Fatalf("read what informed %s: %v", node.Address, err)
	}
	named, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		r.t.Fatalf("read what informed %s: %v", node.Address, err)
	}
	return named
}

func (r nodeOperationsRig) newestOut(node nodeOperationAnswer, kind string) []string {
	r.t.Helper()
	parts := strings.Split(node.Address, "/")
	rows, err := r.database.Pool.Query(context.Background(), `
		select 'dispatch://' || kind || '/' || id from (
			select distinct on (to_kind, to_id) to_kind as kind, to_id as id, asserted from graph_tuples
			where from_kind = $1 and from_id = $2 and kind = $3
			order by to_kind, to_id, seq desc
		) newest where asserted order by 1`, parts[len(parts)-2], parts[len(parts)-1], kind)
	if err != nil {
		r.t.Fatalf("read the %s of %s: %v", kind, node.Address, err)
	}
	named, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		r.t.Fatalf("read the %s of %s: %v", kind, node.Address, err)
	}
	return named
}

func informedItem(address string) string {
	parts := strings.Split(address, "/")
	return parts[len(parts)-2] + "/" + parts[len(parts)-1]
}

// If this test fails because it is brittle, delete it.
func TestARequirementNamesWhatInformedItBesideItsSource(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	source := rig.source()
	agentComment := rig.comment(nodeOperationsAgent, map[string]any{"body": "The order matters."})
	ask := "dispatch://" + rig.issue + "/ask/" + rig.item("ask", "/api/v1/issues/"+rig.issue+"/asks", map[string]any{
		"question": "Keep the order?", "options": []map[string]string{{"label": "Yes"}, {"label": "No"}},
	}, nodeOperationsAgent)
	created := func(name, login string, informed ...string) *httptest.ResponseRecorder {
		t.Helper()
		return rig.send(login, map[string]any{
			"op": "create", "kind": "requirement", "text": "Writes keep their order.", "under": source, "informed_by": informed,
		})
	}

	requirement := apitest.DecodeBody[nodeOperationsAnswer](t, created("create", nodeOperationsAgent, agentComment, ask, agentComment)).Nodes[0]
	if got, want := rig.informedBy(requirement), []string{informedItem(ask), informedItem(agentComment)}; !slices.Equal(got, want) {
		t.Fatalf("the new requirement was informed by %v, want %v: an agent's comment and an open ask inform a requirement, though neither is a source", got, want)
	}
	agentPost := informedItem(agentComment)[len("comment/"):]
	twice := apitest.DecodeBody[nodeOperationsAnswer](t, created("one post by both its addresses", nodeOperationsAgent, agentComment, "dispatch://"+rig.issue+"/message/"+agentPost)).Nodes[0]
	if got := rig.informedBy(twice); !slices.Equal(got, []string{"comment/" + agentPost}) {
		t.Fatalf("a post named by its comment and its message address informs the requirement as %v, want the comment alone", got)
	}
	capitals := agentComment[:len(agentComment)-len(agentPost)] + strings.ToUpper(agentPost)
	shouted := apitest.DecodeBody[nodeOperationsAnswer](t, created("a comment's id in capitals", nodeOperationsAgent, capitals)).Nodes[0]
	if got := rig.informedBy(shouted); !slices.Equal(got, []string{"comment/" + agentPost}) {
		t.Fatalf("informed_by %s stores the link to %v, want [comment/%s]", capitals, got, agentPost)
	}
	twiceID := twice.Address[len(twice.Address)-36:]
	apitest.SeedExec(t, rig.database, "the tuples an older build wrote", `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		select 'requirement', $1, 'informed_by', named.kind, $2, now(), '{"kind":"user","id":"alice"}', 0, named.kind = 'message'
		from unnest(array['comment', 'message']) named(kind)`, twiceID, agentPost)
	held := rig.write("read the node", nodeOperationsAgent, map[string]any{"op": "text", "node": twice.Address, "text": "Writes keep their order."})[0]
	kept := rig.write("name the post the older build named", nodeOperationsAgent, nodeOp("set", held, "informed_by", []string{agentComment}))[0]
	if got := rig.informedBy(kept); !slices.Equal(got, []string{"message/" + agentPost}) || kept.Revision != held.Revision {
		t.Fatalf("naming the post an older build named leaves informed_by %v at revision %s (was %s), want it as it was", got, kept.Revision, held.Revision)
	}
	emptied := rig.write("clear the older build's informed_by", nodeOperationsAgent, nodeOp("set", kept, "informed_by", []string{}))[0]
	if got := rig.informedBy(emptied); len(got) != 0 {
		t.Fatalf("set [] leaves the older build's informed_by %v, want none", got)
	}
	replaced := rig.write("replace informed_by", nodeOperationsAgent, nodeOp("set", requirement, "informed_by", []string{ask}))[0]
	if got := rig.informedBy(replaced); !slices.Equal(got, []string{informedItem(ask)}) {
		t.Fatalf("set replaces informed_by with %v, want [%s]", got, informedItem(ask))
	}
	cleared := rig.write("clear informed_by", nodeOperationsAgent, nodeOp("set", replaced, "informed_by", []string{}))[0]
	if got := rig.informedBy(cleared); len(got) != 0 || cleared.Revision == replaced.Revision {
		t.Fatalf("set [] leaves informed_by %v at revision %s (was %s), want none at a new revision", got, cleared.Revision, replaced.Revision)
	}

	authorOnly := apitest.DispatchRequest(t, rig.handler, http.MethodPost, "/api/v2/issues/"+rig.issue+"/constraints", map[string]any{
		"standard": "RFC 9110", "reference": "section 9.2.2", "visibility": graphstore.VisibilityAuthor,
	}, "alice")
	apitest.WantStatus(t, "alice writes a constraint she alone reads", authorOnly, http.StatusCreated)
	private := apitest.DecodeBody[issues.ConstraintReadForTest](t, authorOnly).Address
	rig.refused("an agent names a constraint it does not read", created("unreadable", nodeOperationsAgent, private),
		http.StatusBadRequest, "INFORMED_BY_UNREADABLE")
	apitest.WantStatus(t, "alice names the constraint she reads", created("readable", "alice", private), http.StatusOK)

	other := testserver.CreateTestIssue(t, rig.handler, "ELSE", "Another issue")
	elsewhere := rig.item("message", "/api/v1/issues/"+other+"/messages", map[string]any{"body": "Elsewhere."}, "alice")
	rig.refused("a message of another issue", created("other issue", "alice", "dispatch://"+other+"/message/"+elsewhere),
		http.StatusBadRequest, "INFORMED_BY_UNREADABLE")
	rig.refused("another issue's message under this issue's key", created("forged key", "alice", "dispatch://"+rig.issue+"/message/"+elsewhere),
		http.StatusBadRequest, "INFORMED_BY_UNREADABLE")
	rig.refused("a comment no one wrote", created("missing", "alice", "dispatch://"+rig.issue+"/comment/01234567-0000-4000-8000-000000000009"),
		http.StatusBadRequest, "INFORMED_BY_UNREADABLE")
	deleted := rig.comment("alice", map[string]any{"body": "Gone soon."})
	if _, err := rig.database.Pool.Exec(context.Background(), `update comments set deleted_at = now() where id = $1::uuid`,
		deleted[len(deleted)-36:]); err != nil {
		t.Fatalf("delete the comment: %v", err)
	}
	rig.refused("a deleted comment", rig.send("alice", nodeOp("set", cleared, "informed_by", []string{deleted})),
		http.StatusBadRequest, "INFORMED_BY_UNREADABLE")
	rig.refused("a requirement is no further source", created("a requirement", "alice", requirement.Address),
		http.StatusBadRequest, "NODE_OPERATION_INPUT")
	rig.refused("a check takes no informed_by", rig.send("alice", map[string]any{
		"op": "create", "kind": "check", "text": "Two writes read back in order.", "serves": []string{requirement.Address},
		"fields": map[string]string{"when": "after_merge"}, "informed_by": []string{ask},
	}), http.StatusBadRequest, "NODE_OPERATION_INPUT")
	rig.refused("informed_by licenses no requirement", rig.send(nodeOperationsAgent, map[string]any{
		"op": "create", "kind": "requirement", "text": "A rule.", "under": agentComment, "informed_by": []string{source},
	}), http.StatusBadRequest, "NODE_NEEDS_SOURCE")
}

// If this test fails because it is brittle, delete it.
func TestAnAgentsChangeOfInformedByAloneLeavesASettledRequirementSettled(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	source := rig.source()
	first, second := rig.comment("alice", map[string]any{"body": "Order first."}), rig.comment("alice", map[string]any{"body": "Order always."})
	settled := rig.write("alice settles the proposal", "alice", nodeOp("settle", rig.requirement(nodeOperationsAgent, source)))[0]

	noted := rig.write("an agent notes what informed it", nodeOperationsAgent, nodeOp("set", settled, "informed_by", []string{first}))[0]
	if noted.State != graphstore.StateSettled || noted.Revision == settled.Revision {
		t.Fatalf("an agent's change of informed_by alone answers %+v, want it settled at a new revision", noted)
	}
	written := rig.write("an agent changes informed_by and the words", nodeOperationsAgent,
		nodeOp("set", noted, "informed_by", []string{second}),
		map[string]any{"op": "text", "node": noted.Address, "text": "Writes keep the order they were sent in."})
	if last := written[len(written)-1]; last.State != graphstore.StateProposed {
		t.Fatalf("an agent's change of informed_by and of the words answers %+v, want it proposed", last)
	}
	if got := rig.informedBy(written[0]); !slices.Equal(got, []string{informedItem(second)}) {
		t.Fatalf("the requirement was informed by %v, want [%s]", got, informedItem(second))
	}
}

func TestAnAgentReplacesNoInformedByListAPersonWroteUnseen(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	source := rig.source()
	first := rig.comment("alice", map[string]any{"body": "Order first."})
	second := rig.comment("alice", map[string]any{"body": "Order always."})
	third := rig.comment("alice", map[string]any{"body": "Order on retry too."})
	read := rig.write("an agent notes two sources", nodeOperationsAgent,
		nodeOp("set", rig.requirement(nodeOperationsAgent, source), "informed_by", []string{first, second}))[0]
	added := rig.write("a person adds a third", "alice", nodeOp("set", read, "informed_by", []string{first, second, third}))[0]

	blind := rig.send(nodeOperationsAgent, map[string]any{"op": "set", "node": read.Address, "informed_by": []string{first, second}})
	apitest.WantStatus(t, "an agent's list without a revision over a person's list", blind, http.StatusConflict)
	if !strings.Contains(blind.Body.String(), "NODE_CHANGED") || !strings.Contains(blind.Body.String(), added.Revision) {
		t.Fatalf("the refusal is %s, want NODE_CHANGED naming revision %s", blind.Body.String(), added.Revision)
	}
	apitest.WantStatus(t, "an agent's list at the revision it read", rig.send(nodeOperationsAgent, nodeOp("set", read, "informed_by", []string{first, second})), http.StatusConflict)
	want := []string{informedItem(first), informedItem(second), informedItem(third)}
	slices.Sort(want)
	if got := rig.informedBy(added); !slices.Equal(got, want) {
		t.Fatalf("the requirement was informed by %v, want the person's %v", got, want)
	}
	rig.write("an agent replaces the list at the current revision", nodeOperationsAgent, nodeOp("set", added, "informed_by", []string{first}))
}

// If this test fails because it is brittle, delete it.
func TestOneWriteChangesTheWordsAndTheSourcesOfANodeAtTheRevisionItRead(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	source := rig.source()
	first := rig.comment("alice", map[string]any{"body": "Order first."})
	second := rig.comment("alice", map[string]any{"body": "Order always."})
	words := "Writes keep the order they were sent in."

	read := rig.write("alice settles a proposal", "alice", nodeOp("settle", rig.requirement(nodeOperationsAgent, source)))[0]
	written := rig.write("an agent changes the words and the sources at the revision it read", nodeOperationsAgent,
		nodeOp("text", read, "text", words), nodeOp("set", read, "informed_by", []string{first}))
	last := written[len(written)-1]
	if last.State != graphstore.StateProposed || last.Revision == read.Revision {
		t.Fatalf("the write of words and sources answers %+v, want it proposed at a new revision", last)
	}
	if got := rig.informedBy(last); !slices.Equal(got, []string{informedItem(first)}) {
		t.Fatalf("the requirement was informed by %v, want [%s]", got, informedItem(first))
	}

	again := rig.write("an agent changes the sources and the words at the revision it read", nodeOperationsAgent,
		nodeOp("set", last, "informed_by", []string{second}), nodeOp("text", last, "text", words+" Always."))
	if got := rig.informedBy(again[len(again)-1]); !slices.Equal(got, []string{informedItem(second)}) {
		t.Fatalf("the requirement was informed by %v, want [%s]", got, informedItem(second))
	}
}

// If this test fails because it is brittle, delete it.
func TestARefusedWriteNamesTheRevisionItsNodeKeeps(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	source, other := rig.source(), rig.source()
	proposed := rig.requirement(nodeOperationsAgent, source)
	read := rig.write("alice rewords the proposal", "alice", nodeOp("text", proposed, "text", "Writes keep the order a person named."))[0]

	refuse := func(when string) {
		t.Helper()
		refused := rig.send(nodeOperationsAgent,
			map[string]any{"op": "move", "node": read.Address, "under": other},
			map[string]any{"op": "text", "node": read.Address, "text": "Writes keep their order."})
		apitest.WantStatus(t, "an agent moves a node and rewords a person's words unseen, "+when, refused, http.StatusConflict)
		if !strings.Contains(refused.Body.String(), read.Revision) {
			t.Fatalf("the refusal %s is %s, want the revision %s the node keeps once the write rolls back", when, refused.Body.String(), read.Revision)
		}
	}
	refuse("with each writer in its tuple")
	storetest.LeaveWritersToEvents(t, rig.database, graphstore.AttributeText)
	refuse("with each writer in its event alone")
	rig.write("the agent sends the words again at that revision", nodeOperationsAgent,
		nodeOp("text", read, "text", "Writes keep their order."))
}

// bob writes no requirement under a constraint alice keeps for herself, moves none there, and names
// it in no informed_by: each answer is the one a constraint that does not exist gets, so bob learns
// nothing of hers. alice may not write a requirement under it either, since the tree and node.changed
// name a requirement's source to every reader of the issue.
func TestARequirementStandsUnderAndIsInformedByOnlyAConstraintItsWriterMayName(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	written := apitest.DispatchRequest(t, rig.handler, http.MethodPost, "/api/v2/issues/"+rig.issue+"/constraints", map[string]any{
		"standard": "RFC 9110", "reference": "section 9.2.2", "visibility": graphstore.VisibilityAuthor,
	}, "alice")
	apitest.WantStatus(t, "alice writes a constraint she alone reads", written, http.StatusCreated)
	private := apitest.DecodeBody[issues.ConstraintReadForTest](t, written).Address
	ids := regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	missing := ids.ReplaceAllString(private, uuid.NewString())
	source := rig.source()
	moved := rig.requirement("bob", source)
	create := func(under string, informed ...string) map[string]any {
		return map[string]any{"op": "create", "kind": "requirement", "text": "A rule.", "under": under, "informed_by": informed}
	}
	for _, op := range []struct {
		name, code string
		write      func(sent string) map[string]any
	}{
		{"a requirement under", "NODE_NEEDS_SOURCE", func(sent string) map[string]any { return create(sent) }},
		{"a move under", "NODE_NEEDS_SOURCE", func(sent string) map[string]any { return nodeOp("move", moved, "under", sent) }},
		{"a requirement informed by", "INFORMED_BY_UNREADABLE", func(sent string) map[string]any { return create(source, sent) }},
	} {
		var said []string
		for _, sent := range []string{missing, private} {
			response := rig.send("bob", op.write(sent))
			if response.Code != http.StatusBadRequest || apitest.DecodeBody[apitest.RefusalAnswer](t, response).Code != op.code {
				t.Errorf("%s %s: status=%d body=%s, want 400 %s", op.name, sent, response.Code, response.Body.String(), op.code)
				continue
			}
			said = append(said, ids.ReplaceAllString(strings.ReplaceAll(response.Body.String(), sent, "<sent>"), "<id>"))
		}
		if len(said) == 2 && said[0] != said[1] {
			t.Errorf("%s: alice's constraint answers %s, unlike %s for no constraint", op.name, said[1], said[0])
		}
	}
	rig.refused("alice writes a requirement under her own constraint", rig.send("alice", create(private)),
		http.StatusBadRequest, "NODE_NEEDS_SOURCE")
}

func TestOneWriteProposesARequirementAndTheCheckThatServesIt(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	written := rig.write("an agent proposes a requirement and its check", nodeOperationsAgent,
		map[string]any{"op": "create", "kind": "requirement", "text": "Writes keep their order.", "under": rig.source()},
		map[string]any{
			"op": "create", "kind": "check", "text": "Two writes read back in order.", "serves": []string{"op:1"},
			"fields": map[string]string{"negative_control": "Swap the two writes: the check must fail."},
		})
	if len(written) != 2 || !strings.HasPrefix(written[0].Address, "dispatch://requirement/") ||
		!strings.HasPrefix(written[1].Address, "dispatch://check/") || written[1].State != graphstore.StateProposed {
		t.Fatalf("the write answers %+v, want the requirement, then the proposed check", written)
	}
	for _, kind := range []string{graphstore.TupleServes, graphstore.TuplePartOf} {
		if got := rig.newestOut(written[1], kind); !slices.Equal(got, []string{written[0].Address}) {
			t.Fatalf("the check's %s is %v, want [%s]", kind, got, written[0].Address)
		}
	}

	placed := rig.write("a check of a new requirement stands under that requirement", nodeOperationsAgent,
		map[string]any{"op": "create", "kind": "requirement", "text": "Reads see the newest write.", "under": rig.source()},
		map[string]any{
			"op": "create", "kind": "check", "text": "A read after a write sees it.", "serves": []string{written[0].Address, "op:1"},
			"under": "op:1", "fields": map[string]string{"when": "after_merge"},
		})
	if got := rig.newestOut(placed[1], graphstore.TuplePartOf); !slices.Equal(got, []string{placed[0].Address}) {
		t.Fatalf("the check stands under %v, want [%s]", got, placed[0].Address)
	}
}

func TestAnOpNamesOnlyANodeAnEarlierCreateOfItsWriteMade(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	source := rig.source()
	existing := rig.requirement(nodeOperationsAgent, source)
	requirement := map[string]any{"op": "create", "kind": "requirement", "text": "Writes keep their order.", "under": source}
	check := func(serves ...string) map[string]any {
		return map[string]any{
			"op": "create", "kind": "check", "text": "Two writes read back in order.", "serves": serves,
			"fields": map[string]string{"when": "after_merge"},
		}
	}
	nodes, tuples := rig.storedNodes()
	for _, refused := range []struct {
		name, code, says string
		ops              []map[string]any
	}{
		{"op:0", "NODE_OPERATION_INPUT", "counting from 1", []map[string]any{requirement, check("op:0")}},
		{"op:01", "NODE_OPERATION_INPUT", "counting from 1", []map[string]any{requirement, check("op:01")}},
		{"an op that names itself", "NODE_OPERATION_INPUT", "this op or a later one", []map[string]any{requirement, check("op:2")}},
		{"an op that names a later one", "NODE_OPERATION_INPUT", "this op or a later one", []map[string]any{check("op:2"), requirement}},
		{"an op that names one that made no node", "NODE_OPERATION_INPUT", "makes no node", []map[string]any{
			nodeOp("text", existing, "text", "Writes keep the order they were sent in."), check("op:1"),
		}},
		{"serves that names a check", "NODE_OPERATION_INPUT", "takes only a requirement", []map[string]any{check(existing.Address), check("op:1")}},
		{"a later op that removes the new requirement", "NODE_OPERATION_INPUT", "is no address of a requirement or a check", []map[string]any{
			requirement, check("op:1"), {"op": "delete", "node": "op:1"},
		}},
		{"a check its write refuses", "NEGATIVE_CONTROL_REQUIRED", "negative_control", []map[string]any{requirement, {
			"op": "create", "kind": "check", "text": "Two writes read back in order.", "serves": []string{"op:1"},
		}}},
	} {
		response := rig.send(nodeOperationsAgent, refused.ops...)
		rig.refused(refused.name, response, http.StatusBadRequest, refused.code)
		if !strings.Contains(response.Body.String(), refused.says) {
			t.Fatalf("%s is refused with %s, want words that say %q", refused.name, response.Body.String(), refused.says)
		}
		if afterNodes, afterTuples := rig.storedNodes(); afterNodes != nodes || afterTuples != tuples {
			t.Fatalf("%s left %d nodes and %d tuples, want the %d and %d before it", refused.name, afterNodes, afterTuples, nodes, tuples)
		}
	}
}
