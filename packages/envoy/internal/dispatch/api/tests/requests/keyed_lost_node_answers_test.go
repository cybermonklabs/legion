//go:build testhooks

package requests_test

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type keptNode struct {
	Address  string `json:"address"`
	State    string `json:"state"`
	Revision string `json:"revision"`
}

type keptNodes struct {
	Nodes []keptNode `json:"nodes"`
}

func nodeSource(t *testing.T, handler http.Handler, issue, login string) string {
	t.Helper()
	sent := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/messages", map[string]any{"body": "Every write keeps its order."}, login)
	if sent.Code != http.StatusCreated {
		t.Fatalf("write the source: status=%d body=%s", sent.Code, sent.Body.String())
	}
	return "dispatch://" + issue + "/message/" + apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, sent).ID
}

func requirementAndCheck(under string) map[string]any {
	return map[string]any{"ops": []map[string]any{
		{"op": "create", "kind": "requirement", "text": "Writes keep their order.", "under": under},
		{
			"op": "create", "kind": "check", "text": "Two writes read back in order.", "serves": []string{"op:1"},
			"fields": map[string]string{"negative_control": "Swap the two writes: the check must fail."},
		},
	}}
}

func storedNodeRows(t *testing.T, database *store.Store) (nodes, changes int64) {
	t.Helper()
	return apitest.CountRows(t, database, `select count(*) from graph_nodes where kind in ('requirement', 'check')`),
		apitest.CountRows(t, database, `select count(*) from events where type = 'node.changed'`)
}

func repeatAfterLostAnswer(t *testing.T, database *store.Store, key string, send func() *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	t.Helper()
	if !apitest.CommittedAt(t, database, key) {
		t.Fatal("the write committed, and its key is not marked committed")
	}
	apitest.LoseAnswer(t, database, key)
	return send()
}

func TestANodeWriteWhoseAnswerWasLostReplaysItsNodes(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "TREE", "A conversation tree", "The quick brown fox jumps.\n").Key
	path := "/api/v2/issues/" + issue + "/node-operations"
	body := requirementAndCheck(nodeSource(t, handler, issue, "alice"))
	send := func() *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, handler, http.MethodPost, path, body, "alice", "nodes-made")
	}
	first := send()
	if first.Code != http.StatusOK || apitest.Replayed(first) {
		t.Fatalf("first: status=%d replayed=%v body=%s, want 200 run fresh", first.Code, apitest.Replayed(first), first.Body.String())
	}
	want := apitest.DecodeBody[keptNodes](t, first)
	if len(want.Nodes) != 2 || !strings.HasPrefix(want.Nodes[0].Address, "dispatch://requirement/") || !strings.HasPrefix(want.Nodes[1].Address, "dispatch://check/") {
		t.Fatalf("the write answers %+v, want a requirement and a check", want.Nodes)
	}
	nodes, changes := storedNodeRows(t, database)

	kept := send()
	if kept.Code != http.StatusOK || !apitest.Replayed(kept) || kept.Body.String() != first.Body.String() {
		t.Fatalf("a repeat of the kept answer: status=%d replayed=%v body=%s, want the first bytes %s",
			kept.Code, apitest.Replayed(kept), kept.Body.String(), first.Body.String())
	}

	again := repeatAfterLostAnswer(t, database, "nodes-made", send)
	if again.Code != http.StatusOK || !apitest.Replayed(again) {
		t.Fatalf("a repeat after the lost answer: status=%d replayed=%v body=%s, want 200 replayed", again.Code, apitest.Replayed(again), again.Body.String())
	}
	if got := apitest.DecodeBody[keptNodes](t, again); !reflect.DeepEqual(got, want) {
		t.Fatalf("a repeat after the lost answer = %+v, want the first answer %+v", got, want)
	}
	if afterNodes, afterChanges := storedNodeRows(t, database); afterNodes != nodes || afterChanges != changes || nodes != 2 {
		t.Fatalf("the store holds %d nodes and %d node.changed events, want the 2 nodes and %d events of the one write", afterNodes, afterChanges, changes)
	}
}

func TestANodeEditWhoseAnswerWasLostReplaysTheNewRevision(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "TREE", "A conversation tree", "The quick brown fox jumps.\n").Key
	path := "/api/v2/issues/" + issue + "/node-operations"
	created := apitest.DispatchRequest(t, handler, http.MethodPost, path, map[string]any{"ops": []map[string]any{
		{"op": "create", "kind": "requirement", "text": "Writes keep their order.", "under": nodeSource(t, handler, issue, "alice")},
	}}, "alice")
	if created.Code != http.StatusOK {
		t.Fatalf("create the requirement: status=%d body=%s", created.Code, created.Body.String())
	}
	node := apitest.DecodeBody[keptNodes](t, created).Nodes[0]
	body := map[string]any{"ops": []map[string]any{{"op": "text", "node": node.Address, "revision": node.Revision, "text": "Writes keep the order they were sent in."}}}
	send := func() *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, handler, http.MethodPost, path, body, "alice", "node-edited")
	}
	first := send()
	if first.Code != http.StatusOK {
		t.Fatalf("edit: status=%d body=%s", first.Code, first.Body.String())
	}
	want := apitest.DecodeBody[keptNodes](t, first)
	if len(want.Nodes) != 1 || want.Nodes[0].Address != node.Address || want.Nodes[0].Revision == node.Revision {
		t.Fatalf("the edit answers %+v, want %s at a new revision", want.Nodes, node.Address)
	}
	nodes, changes := storedNodeRows(t, database)

	again := repeatAfterLostAnswer(t, database, "node-edited", send)
	if again.Code != http.StatusOK || !apitest.Replayed(again) {
		t.Fatalf("a repeat after the lost answer: status=%d replayed=%v body=%s, want 200 replayed", again.Code, apitest.Replayed(again), again.Body.String())
	}
	if got := apitest.DecodeBody[keptNodes](t, again); !reflect.DeepEqual(got, want) {
		t.Fatalf("a repeat after the lost answer = %+v, want the first answer %+v", got, want)
	}
	if afterNodes, afterChanges := storedNodeRows(t, database); afterNodes != nodes || afterChanges != changes {
		t.Fatalf("the store holds %d nodes and %d node.changed events, want the %d and %d of the one edit", afterNodes, afterChanges, nodes, changes)
	}
}

func TestANodeStateWhoseAnswerWasLostIsReplayedOnlyWhileItsNodeIsRead(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "TREE", "A conversation tree", "The quick brown fox jumps.\n").Key
	invoked := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue+"/lenses", map[string]any{"on": "dispatch://" + issue, "kind": "trade-off"}, "alice")
	apitest.RequireTaken(t, "write a lens", invoked, http.StatusCreated)
	lens := apitest.DecodeBody[keptNode](t, invoked).Address
	body := map[string]any{"ops": []map[string]any{{"op": "state", "node": lens, "state": graphstore.StateProposed}}}
	send := func() *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue+"/node-operations", body, "alice", "state-written")
	}
	first := send()
	apitest.RequireTaken(t, "propose the lens", first, http.StatusOK)
	again := repeatAfterLostAnswer(t, database, "state-written", send)
	if got, want := apitest.DecodeBody[keptNodes](t, again), apitest.DecodeBody[keptNodes](t, first); again.Code != http.StatusOK || !apitest.Replayed(again) || !reflect.DeepEqual(got, want) {
		t.Fatalf("a repeat after the lost answer: status=%d replayed=%v body=%s, want 200 replayed with %+v", again.Code, apitest.Replayed(again), again.Body.String(), want)
	}
	apitest.RequireTaken(t, "take the lens to gone", apitest.WriteStateAs(t, handler, issue, lens, graphstore.StateGone, "alice"), http.StatusOK)
	withheld := send()
	refusal := apitest.DecodeBody[map[string]any](t, withheld)
	_, names := refusal["write_recipients"]
	if withheld.Code != http.StatusOK || !apitest.Replayed(withheld) || refusal["code"] != contracts.IdempotencyAnswerNotKept || names || strings.Contains(withheld.Body.String(), lens) {
		t.Fatalf("a repeat after the lens is gone: status=%d replayed=%v body=%s, want 200 %s, replayed, naming no lens and no recipients",
			withheld.Code, apitest.Replayed(withheld), withheld.Body.String(), contracts.IdempotencyAnswerNotKept)
	}
}

// The route refuses this caller before it looks at the key, so the kept answer is never read.
func TestANodeWriteRepeatedByACallerWhoLostTheIssueLearnsNothing(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	issue := rig.Issue(t, apitest.PrivateTestProject, "A private conversation tree", nil)
	rig.MakePrivate(t)
	path := "/api/v2/issues/" + issue + "/node-operations"
	body := requirementAndCheck(nodeSource(t, rig.Handler, issue, apitest.BrokerTestPerson))
	key := uuid.NewString()
	first := apitest.KeyedRequest(t, rig.Handler, http.MethodPost, path, body, apitest.BrokerTestPerson, key)
	apitest.RequireTaken(t, "the person's own write", first, http.StatusOK)
	written := apitest.DecodeBody[keptNodes](t, first)
	scoped := func(key string) *httptest.ResponseRecorder {
		request := rig.Caller.Presenting(t, http.MethodPost, path, apitest.ScopedToken, body)
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		return rig.Serve(request)
	}
	fresh := scoped(uuid.NewString())
	again := repeatAfterLostAnswer(t, rig.Database, key, func() *httptest.ResponseRecorder { return scoped(key) })
	freshCode, _ := testserver.RefusalOf(t, fresh)
	againCode, _ := testserver.RefusalOf(t, again)
	if fresh.Code < 400 || again.Code != fresh.Code || againCode != freshCode || apitest.Replayed(again) {
		t.Fatalf("the scoped repeat: status=%d code=%s replayed=%v, want the refusal of a fresh scoped write, %d %s",
			again.Code, againCode, apitest.Replayed(again), fresh.Code, freshCode)
	}
	for _, node := range written.Nodes {
		if strings.Contains(again.Body.String(), node.Address) {
			t.Fatalf("the scoped repeat names %s: %s", node.Address, again.Body.String())
		}
	}
}

func TestANodeWriteRepeatedByATokenThatMayNotWriteAsItsActorLearnsNothing(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	const personToken = "a person-scoped token of the browser's person"
	rig.Broker.Says(personToken, apitest.PersonScopedTokenAnswer(rig.Caller.Jkt))
	issue := rig.Issue(t, apitest.BrokerTestProject, "A conversation tree two credentials read", nil)
	for _, write := range []struct{ name, query, token string }{
		{"the body's actor names another session", "", apitest.ScopedToken},
		{"the session parameter names another session", "?session=" + anotherSessionID, personToken},
	} {
		t.Run(write.name, func(t *testing.T) {
			path := "/api/v2/issues/" + issue + "/node-operations" + write.query
			body := requirementAndCheck(nodeSource(t, rig.Handler, issue, apitest.BrokerTestPerson))
			if write.query == "" {
				body["actor"] = anotherSession
			}
			key := uuid.NewString()
			browser := func() *httptest.ResponseRecorder {
				return apitest.KeyedRequest(t, rig.Handler, http.MethodPost, path, body, apitest.BrokerTestPerson, key)
			}
			token := func(key string) *httptest.ResponseRecorder {
				request := rig.Caller.Presenting(t, http.MethodPost, path, write.token, body)
				request.Header.Set(contracts.IdempotencyKeyHeader, key)
				return rig.Serve(request)
			}
			first := browser()
			apitest.RequireTaken(t, "the browser's write", first, http.StatusOK)
			written := apitest.DecodeBody[keptNodes](t, first)
			mismatch := apicode.ActorSessionMismatch.Name()
			fresh := token(uuid.NewString())
			if code, _ := testserver.RefusalOf(t, fresh); fresh.Code != http.StatusForbidden || code != mismatch {
				t.Fatalf("the token's own write: status=%d body=%s, want 403 %s", fresh.Code, fresh.Body.String(), mismatch)
			}
			again := repeatAfterLostAnswer(t, rig.Database, key, func() *httptest.ResponseRecorder { return token(key) })
			if code, _ := testserver.RefusalOf(t, again); again.Code != fresh.Code || code != mismatch || apitest.Replayed(again) {
				t.Fatalf("the token's repeat: status=%d replayed=%v body=%s, want the refusal of its own write, 403 %s",
					again.Code, apitest.Replayed(again), again.Body.String(), mismatch)
			}
			for _, node := range written.Nodes {
				if strings.Contains(again.Body.String(), node.Address) {
					t.Fatalf("the token's repeat names %s: %s", node.Address, again.Body.String())
				}
			}
			own := browser()
			if got := apitest.DecodeBody[keptNodes](t, own); own.Code != http.StatusOK || !apitest.Replayed(own) || !reflect.DeepEqual(got, written) {
				t.Fatalf("the browser's repeat: status=%d replayed=%v body=%s, want 200 replayed with %+v", own.Code, apitest.Replayed(own), own.Body.String(), written)
			}
		})
	}
}
