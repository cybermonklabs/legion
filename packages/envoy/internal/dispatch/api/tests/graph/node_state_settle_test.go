//go:build testhooks

package graph_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// If this test fails because it is brittle, delete it.
func TestSettlingAProposedNodeIsOneWriteByAPersonOrItsAuthor(t *testing.T) {
	t.Parallel()
	routes := apitest.NodeRoutes{}
	settle := testserver.NewSettleRig(t)
	rig, issuer, issue, spec := settle.BrokerTokenRig, settle.Issuer, settle.Issue, settle.Spec
	asFirst, asSecond := settle.AsFirst, settle.AsSecond
	ctx := context.Background()
	refKey := issue.Key + "/spec"

	const firstSession, secondSession = apitest.SettleFirstSession, apitest.SettleSecondSession
	firstPerson, secondPerson := apitest.SettleFirstPerson, apitest.SettleSecondPerson
	asBearer := func(method, path string, body map[string]any) *httptest.ResponseRecorder {
		body["actor"] = apitest.SessionActor()
		return rig.Serve(apitest.BrokerRequest(t, method, path, body, "Bearer agent-token", ""))
	}
	personal := testserver.PersonalTokenOwnedBy(t, rig.Database, "alice", model.ScopePerson)
	asPersonalToken := func(method, path string, body map[string]any) *httptest.ResponseRecorder {
		return rig.Serve(apitest.BrokerRequest(t, method, path, body, "Bearer "+personal, ""))
	}

	edits := "/api/v2/artifacts/" + issue.PrimaryArtifactID + "/edits"
	insert := func(blockIDs ...string) map[string]any {
		var markdown strings.Builder
		for _, id := range blockIDs {
			markdown.WriteString(":::requirement{#" + id + "}\nThe requirement " + id + " holds.\n:::\n\n")
		}
		return map[string]any{
			"ops":     []map[string]string{{"op": "insert", "after": "end", "markdown": markdown.String()}},
			"summary": "Add " + strings.Join(blockIDs, " and "),
		}
	}
	for name, response := range map[string]func() *httptest.ResponseRecorder{
		"the first agent's": func() *httptest.ResponseRecorder { return asFirst(http.MethodPost, edits, insert("r-first")) },
		"the second agent's": func() *httptest.ResponseRecorder {
			return asSecond(http.MethodPost, edits, insert("r-second-a", "r-second-b"))
		},
		"the shared bearer's": func() *httptest.ResponseRecorder {
			return asBearer(http.MethodPost, edits, insert("r-shared", "r-live"))
		},
	} {
		if written := response(); written.Code != http.StatusOK {
			t.Fatalf("write %s requirement: status=%d body=%s", name, written.Code, written.Body.String())
		}
	}
	requireMadeBy := func(blockID string, author model.Actor) {
		t.Helper()
		node, held, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, rig.Database.Pool, refs.BlockNodeKind, refKey+"#"+blockID)
		if err != nil || !held || !node.MadeBy.SameCredential(author) || node.MadeBy.Proven != author.Proven {
			t.Fatalf("%s is made by %+v (held %t, %v), want %+v: the test's premise is who wrote each requirement", blockID, node.MadeBy, held, err, author)
		}
	}
	secondAgent := model.Actor{Kind: "session", ID: secondSession, Owner: &secondPerson, Proven: true}
	sharedBearer := model.Actor{Kind: "session", ID: apitest.SessionActor()["id"].(string)}
	for blockID, author := range map[string]model.Actor{
		"r-first":    {Kind: "session", ID: firstSession, Owner: &firstPerson, Proven: true},
		"r-second-a": secondAgent,
		"r-second-b": secondAgent,
		"r-shared":   sharedBearer,
		"r-live":     sharedBearer,
	} {
		requireMadeBy(blockID, author)
	}

	requirement := func(blockID string) string { return refs.BlockRef(spec, blockID) }
	for blockID, as := range map[string]func(method, path string, body any) *httptest.ResponseRecorder{
		"r-first": asFirst, "r-second-a": asSecond, "r-second-b": asSecond,
	} {
		if response := as(routes.State(issue.Key, requirement(blockID), graphstore.StateProposed)); response.Code != http.StatusOK {
			t.Fatalf("its author marks %s proposed: status=%d body=%s", blockID, response.Code, response.Body.String())
		}
	}
	if response := routes.WriteStateAs(t, rig.Handler, issue.Key, requirement("r-shared"), graphstore.StateProposed, "alice"); response.Code != http.StatusOK {
		t.Fatalf("alice marks r-shared proposed: status=%d body=%s", response.Code, response.Body.String())
	}
	lensWritten := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/lenses", map[string]any{
		"on": spec, "kind": "trade-off", "visibility": graphstore.VisibilityAuthor,
	}, "alice")
	if lensWritten.Code != http.StatusCreated {
		t.Fatalf("write alice's hidden lens: status=%d body=%s", lensWritten.Code, lensWritten.Body.String())
	}
	hidden := apitest.DecodeBody[issues.LensInvokedForTest](t, lensWritten)
	if response := routes.WriteStateAs(t, rig.Handler, issue.Key, hidden.Address, graphstore.StateProposed, "alice"); response.Code != http.StatusOK {
		t.Fatalf("mark alice's hidden lens proposed: status=%d body=%s", response.Code, response.Body.String())
	}

	requireSettled := func(name, blockID string, response *httptest.ResponseRecorder, writer model.Actor) {
		t.Helper()
		if response.Code != http.StatusOK {
			t.Fatalf("%s settles %s: status=%d body=%s, want 200", name, blockID, response.Code, response.Body.String())
		}
		requireNodeState(t, rig.Handler, requirement(blockID), graphstore.StateSettled)
		if newest := newestStateTuple(t, rig.Database, refs.BlockNodeKind, refKey+"#"+blockID); newest.ToID != graphstore.StateSettled || !newest.Who.SameAs(writer) {
			t.Fatalf("%s's newest state tuple is %s written by %+v, want settled written by %+v", blockID, newest.ToID, newest.Who, writer)
		}
	}
	requireRefusedSettle := func(name, blockID string, response *httptest.ResponseRecorder, status int, code string) {
		t.Helper()
		refusal := apitest.RequireRefused(t, response, status, code)
		if !strings.Contains(refusal.Error, requirement(blockID)) {
			t.Fatalf("%s is refused %q, which does not name the node %s", name, refusal.Error, requirement(blockID))
		}
	}

	alice := model.Actor{Kind: "user", ID: "alice"}
	requireSettled("alice's cookie", "r-second-a",
		routes.SettleAs(t, rig.Handler, issue.Key, requirement("r-second-a"), "alice"), alice)
	requireSettled("the first agent", "r-first",
		asFirst(routes.Settle(issue.Key, requirement("r-first"))), model.Actor{Kind: "session", ID: firstSession})

	if response := asFirst(routes.Settle(issue.Key, requirement("r-second-b"))); response.Code != http.StatusForbidden {
		t.Fatalf("the first agent's settle of the second agent's proposal %s answers %d %s, want 403 %s naming the node id",
			requirement("r-second-b"), response.Code, response.Body.String(), apicode.SettleNotPermitted.Name())
	} else {
		requireRefusedSettle("the first agent's settle of the second agent's proposal", "r-second-b", response, http.StatusForbidden, apicode.SettleNotPermitted.Name())
	}
	requireNodeState(t, rig.Handler, requirement("r-second-b"), graphstore.StateProposed)

	requireSettled("alice's personal token", "r-second-b", asPersonalToken(routes.Settle(issue.Key, requirement("r-second-b"))), alice)

	const firstTokenSession, secondTokenSession = "ses_alice_first_token", "ses_alice_second_token"
	asAliceToken := func(token, session string) func(method, path string, body map[string]any) *httptest.ResponseRecorder {
		return func(method, path string, body map[string]any) *httptest.ResponseRecorder {
			body["actor"] = map[string]any{"kind": "session", "id": session}
			return rig.Serve(apitest.BrokerRequest(t, method, path, body, "Bearer "+token, ""))
		}
	}
	firstToken, secondToken := testserver.PersonalTokenOwnedBy(t, rig.Database, "alice"), testserver.PersonalTokenOwnedBy(t, rig.Database, "alice")
	if written := asAliceToken(firstToken, firstTokenSession)(http.MethodPost, edits, insert("r-token")); written.Code != http.StatusOK {
		t.Fatalf("write the requirement of alice's first token: status=%d body=%s", written.Code, written.Body.String())
	}
	aliceLogin := "alice"
	if node, held, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, rig.Database.Pool, refs.BlockNodeKind, refKey+"#r-token"); err != nil || !held ||
		!node.MadeBy.SameCredential(model.Actor{Kind: "session", ID: firstTokenSession, Owner: &aliceLogin}) {
		t.Fatalf("r-token is made by %+v (held %t, %v), want the session alice's first token named, hers", node.MadeBy, held, err)
	}
	if response := routes.WriteStateAs(t, rig.Handler, issue.Key, requirement("r-token"), graphstore.StateProposed, "alice"); response.Code != http.StatusOK {
		t.Fatalf("mark r-token proposed: status=%d body=%s", response.Code, response.Body.String())
	}
	otherWorkload := issuer.Mint(t, issuer.Signing, issuer.Claims("system:serviceaccount:legion:another-workload", apitest.ServiceTokenAudience))
	requireRefusedSettle("another workload's pod token's settle of alice's token's proposal", "r-token",
		asAliceToken(otherWorkload, "ses_another_workload")(routes.Settle(issue.Key, requirement("r-token"))),
		http.StatusForbidden, apicode.SettleNotPermitted.Name())
	requireNodeState(t, rig.Handler, requirement("r-token"), graphstore.StateProposed)
	requireSettled("alice's second personal token without the person scope", "r-token",
		asAliceToken(secondToken, secondTokenSession)(routes.Settle(issue.Key, requirement("r-token"))),
		model.Actor{Kind: "session", ID: secondTokenSession})

	requireRefusedSettle("alice's settle of a node already settled", "r-second-a",
		routes.SettleAs(t, rig.Handler, issue.Key, requirement("r-second-a"), "alice"),
		http.StatusConflict, apicode.NodeNotProposed.Name())

	requireRefusedSettle("the shared bearer's settle of its own proposal", "r-shared",
		asBearer(routes.Settle(issue.Key, requirement("r-shared"))), http.StatusForbidden, apicode.SettleNotPermitted.Name())
	requireNodeState(t, rig.Handler, requirement("r-shared"), graphstore.StateProposed)

	nobody := graphstore.KindLens + "/" + uuid.NewString()
	hiddenID := graphstore.KindLens + "/" + hidden.ID
	seen := asFirst(routes.Settle(issue.Key, hiddenID))
	unwritten := asFirst(routes.Settle(issue.Key, nobody))
	t.Logf("the first agent's settle of alice's hidden lens: status=%d body=%s", seen.Code, seen.Body.String())
	t.Logf("the first agent's settle of a lens nobody wrote: status=%d body=%s", unwritten.Code, unwritten.Body.String())
	if seen.Code != unwritten.Code || unwritten.Code != http.StatusNotFound ||
		!bytes.Equal(seen.Body.Bytes(), bytes.ReplaceAll(unwritten.Body.Bytes(), []byte(nobody), []byte(hiddenID))) {
		t.Fatalf("the hidden lens answers %d %s and a lens nobody wrote %d %s, want one 404 once the id is substituted",
			seen.Code, seen.Body.String(), unwritten.Code, unwritten.Body.String())
	}
	requireNodeState(t, rig.Handler, hidden.Address, graphstore.StateProposed)

	if written := asSecond(http.MethodPost, edits, insert("r-second-c")); written.Code != http.StatusOK {
		t.Fatalf("write the second agent's third requirement: status=%d body=%s", written.Code, written.Body.String())
	}
	requireMadeBy("r-second-c", secondAgent)
	if response := asSecond(routes.State(issue.Key, requirement("r-second-c"), graphstore.StateProposed)); response.Code != http.StatusOK {
		t.Fatalf("mark r-second-c proposed: status=%d body=%s", response.Code, response.Body.String())
	}
	requireSettled("the second agent", "r-second-c",
		asSecond(routes.Settle(issue.Key, requirement("r-second-c"))), model.Actor{Kind: "session", ID: secondSession})

	const aliceFirstSession, aliceSecondSession = "ses_alice_agent_0001", "ses_alice_agent_0002"
	asAliceFirst := settle.Agent(t, aliceFirstSession, aliceLogin, "alice's-first-session-token")
	asAliceSecond := settle.Agent(t, aliceSecondSession, aliceLogin, "alice's-second-session-token")
	if written := asAliceFirst(http.MethodPost, edits, insert("r-alice")); written.Code != http.StatusOK {
		t.Fatalf("write the requirement of alice's first broker session: status=%d body=%s", written.Code, written.Body.String())
	}
	requireMadeBy("r-alice", model.Actor{Kind: "session", ID: aliceFirstSession, Owner: &aliceLogin, Proven: true})
	if response := asAliceFirst(routes.State(issue.Key, requirement("r-alice"), graphstore.StateProposed)); response.Code != http.StatusOK {
		t.Fatalf("mark r-alice proposed: status=%d body=%s", response.Code, response.Body.String())
	}
	requireSettled("alice's second broker session", "r-alice",
		asAliceSecond(routes.Settle(issue.Key, requirement("r-alice"))), model.Actor{Kind: "session", ID: aliceSecondSession})

	verification := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.CheckServing("k-live", requirement("r-live")))
	check := refs.BlockRef("dispatch://"+issue.Key+"/artifact/"+verification.Artifact.Slug, "k-live")
	checkNode := verification.Artifact.RefKey + "#k-live"
	if response := routes.WriteStateAs(t, rig.Handler, issue.Key, check, graphstore.StateProposed, "alice"); response.Code != http.StatusOK {
		t.Fatalf("alice marks her check %s proposed: status=%d body=%s", check, response.Code, response.Body.String())
	}
	checksServingLive := func() int {
		t.Helper()
		return apitest.RequirementOf(t, apitest.ReadCoverage(t, rig.Handler, issue.Key), "r-live").Checks
	}

	stateTuples := func(storeID string) int {
		t.Helper()
		return len(apitest.StateHistoryOfNode(t, rig.Database, refs.BlockNodeKind, storeID))
	}
	requireRefusedMove := func(name, address, storeID, held string, move func() *httptest.ResponseRecorder) {
		t.Helper()
		before := stateTuples(storeID)
		if placed := apitest.CountRows(t, rig.Database, `select count(*) from graph_tuples where from_kind = $1 and from_id = $2 and kind = $3`,
			refs.BlockNodeKind, storeID, graphstore.TuplePartOf); placed == 0 {
			t.Fatalf("the store holds no part_of tuple of %s at the store id %s: the test's premise is the id its tuples are keyed by", address, storeID)
		}
		response := move()
		t.Logf("%s: status=%d body=%s", name, response.Code, response.Body.String())
		refused := response.Code == http.StatusForbidden
		if refused {
			refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, response)
			refused = refusal.Code == apicode.StateNotPermitted.V1Name() && strings.Contains(refusal.Error, address)
		}
		if !refused {
			t.Errorf("%s answers %d %s, want 403 %s naming the node %s", name, response.Code, response.Body.String(), apicode.StateNotPermitted.V1Name(), address)
		}
		if state := apitest.GraphEdges(t, rig.Handler, url.Values{"to": {address}}).Node.State; state != held {
			t.Errorf("%s left the node %s at %s, want the %s it held", name, address, state, held)
		}
		if after := stateTuples(storeID); after != before {
			t.Errorf("%s left the node %s with %d state tuples, want the %d it held", name, address, after, before)
		}
	}
	requireRefusedMove("the shared bearer's move of "+requirement("r-second-a")+", which alice settled, to live",
		requirement("r-second-a"), refKey+"#r-second-a", graphstore.StateSettled,
		func() *httptest.ResponseRecorder {
			return asBearer(routes.State(issue.Key, requirement("r-second-a"), graphstore.StateLive))
		})
	requireRefusedMove("the shared bearer's move of the live "+requirement("r-live")+" to proposed",
		requirement("r-live"), refKey+"#r-live", graphstore.StateLive,
		func() *httptest.ResponseRecorder {
			return asBearer(routes.State(issue.Key, requirement("r-live"), graphstore.StateProposed))
		})
	requireRefusedMove("the shared bearer's move of alice's proposed check "+check+" to live",
		check, checkNode, graphstore.StateProposed,
		func() *httptest.ResponseRecorder {
			return asBearer(routes.State(issue.Key, check, graphstore.StateLive))
		})
	if checks := checksServingLive(); checks != 0 {
		t.Errorf("after the shared bearer's move of the proposed check %s the coverage read counts %d checks serving %s, want 0",
			check, checks, requirement("r-live"))
	}
	if response := routes.WriteStateAs(t, rig.Handler, issue.Key, check, graphstore.StateLive, "alice"); response.Code != http.StatusOK {
		t.Fatalf("alice moves her proposed check %s to live: status=%d body=%s", check, response.Code, response.Body.String())
	}
	if checks := checksServingLive(); checks != 1 {
		t.Fatalf("with alice's check %s live the coverage read counts %d checks serving %s, want 1", check, checks, requirement("r-live"))
	}
	requireRefusedMove("the second agent's move of the first agent's settled "+requirement("r-first")+" to overtaken",
		requirement("r-first"), refKey+"#r-first", graphstore.StateSettled,
		func() *httptest.ResponseRecorder {
			return asSecond(routes.State(issue.Key, requirement("r-first"), graphstore.StateOvertaken))
		})
	moved := asFirst(routes.State(issue.Key, requirement("r-first"), graphstore.StateLive))
	if moved.Code != http.StatusOK {
		t.Fatalf("the first agent's move of its own settled %s to live: status=%d body=%s, want 200",
			requirement("r-first"), moved.Code, moved.Body.String())
	}
	if written := apitest.DecodeBody[issues.NodeStateWrittenForTest](t, moved); written.Previous != graphstore.StateSettled || written.Node.State != graphstore.StateLive {
		t.Fatalf("the first agent's move of its own settled proposal answers %+v, want it moved from settled to live", written)
	}
	requireNodeState(t, rig.Handler, requirement("r-first"), graphstore.StateLive)
	if newest := newestStateTuple(t, rig.Database, refs.BlockNodeKind, refKey+"#r-first"); newest.ToID != graphstore.StateLive ||
		!newest.Who.SameAs(model.Actor{Kind: "session", ID: firstSession}) {
		t.Fatalf("r-first's newest state tuple is %s written by %+v, want live written by the first agent", newest.ToID, newest.Who)
	}

	agentLens := func(body map[string]any) issues.LensInvokedForTest {
		t.Helper()
		body["on"], body["kind"] = spec, graphstore.LensKindPreMortem
		written := asFirst(http.MethodPost, "/api/v2/issues/"+issue.Key+"/lenses", body)
		if written.Code != http.StatusCreated {
			t.Fatalf("the first agent's pre-mortem: status=%d body=%s", written.Code, written.Body.String())
		}
		return apitest.DecodeBody[issues.LensInvokedForTest](t, written)
	}
	ownOnly := agentLens(map[string]any{"findings": []string{"The first agent's own finding."}})
	holding := agentLens(map[string]any{})
	reserved := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, routes.Under(issue.Key, "/risks"), map[string]any{
		"lens": holding.Address, "heading": "alice's own risk", "early_warning": "She sees it coming",
		"prevention": "She keeps it from happening", "visibility": graphstore.VisibilityAuthor,
	}, "alice")
	if reserved.Code != http.StatusCreated {
		t.Fatalf("alice's risk reserved for her under the first agent's lens: status=%d body=%s", reserved.Code, reserved.Body.String())
	}
	aliceRisk := apitest.DecodeBody[issues.RiskWrittenForTest](t, reserved)
	lensStateTuples := func() int64 {
		return apitest.CountRows(t, rig.Database, `select count(*) from graph_tuples where kind = $1 and from_kind = $2`,
			graphstore.AttributeState, graphstore.KindLens)
	}
	before := lensStateTuples()
	answered := map[string]string{}
	for _, lens := range []issues.LensInvokedForTest{ownOnly, holding} {
		response := asFirst(routes.State(issue.Key, lens.Address, graphstore.StateGone))
		t.Run("the first agent's gone on its own lens "+lens.Address, func(t *testing.T) {
			apitest.RequireRefused(t, response, http.StatusForbidden, apicode.StateNotPermitted.V1Name(), lens.Address)
		})
		answered[lens.ID] = strings.ReplaceAll(response.Body.String(), lens.ID, "<lens>")
		if state := testserver.StoredNodeOf(t, rig.Database, lens.Address).State; state != graphstore.StateLive {
			t.Errorf("the first agent's refused gone left its lens %s at %s, want live", lens.Address, state)
		}
	}
	if answered[ownOnly.ID] != answered[holding.ID] {
		t.Errorf("the first agent's gone on its lens holding only its own finding answers %s, and on its lens holding alice's hidden risk %s: want the two alike",
			answered[ownOnly.ID], answered[holding.ID])
	}
	if after := lensStateTuples(); after != before {
		t.Errorf("the first agent's refused gones moved the lenses' state tuples from %d to %d", before, after)
	}
	if marked := asFirst(routes.State(issue.Key, ownOnly.Address, graphstore.StateOvertaken)); marked.Code != http.StatusOK {
		t.Fatalf("the first agent marks its own lens %s overtaken: status=%d body=%s, want 200", ownOnly.Address, marked.Code, marked.Body.String())
	}
	if state := testserver.StoredNodeOf(t, rig.Database, ownOnly.Address).State; state != graphstore.StateOvertaken {
		t.Fatalf("the first agent's lens %s reads %s after it marked it overtaken", ownOnly.Address, state)
	}
	another := agentLens(map[string]any{})
	if marked := asSecond(routes.State(issue.Key, another.Address, graphstore.StateOvertaken)); marked.Code != http.StatusOK {
		t.Fatalf("the second agent marks the first agent's live lens %s overtaken: status=%d body=%s, want 200", another.Address, marked.Code, marked.Body.String())
	}
	if newest := newestStateTuple(t, rig.Database, graphstore.KindLens, another.ID); newest.ToID != graphstore.StateOvertaken ||
		!newest.Who.SameAs(model.Actor{Kind: "session", ID: secondSession}) {
		t.Fatalf("the newest state tuple of the first agent's lens %s is %s written by %+v, want overtaken written by the second agent", another.Address, newest.ToID, newest.Who)
	}
	if taken := routes.WriteStateAs(t, rig.Handler, issue.Key, holding.Address, graphstore.StateGone, "alice"); taken.Code != http.StatusOK {
		t.Fatalf("alice takes the first agent's lens %s gone: status=%d body=%s, want 200", holding.Address, taken.Code, taken.Body.String())
	}
	if node, held, err := graphstore.ReadNode[graphstore.RiskAttributes](ctx, rig.Database.Pool, graphstore.KindRisk, aliceRisk.ID); err != nil || !held || node.State != graphstore.StateGone {
		t.Fatalf("alice's gone on %s left her risk %s at %q (held %t, %v), want gone with its lens", holding.Address, aliceRisk.Address, node.State, held, err)
	}
}

// If this test fails because it is brittle, delete it.
func TestATokenThatProvesNoIDOfItsOwnSettlesWhatItWrote(t *testing.T) {
	t.Parallel()
	routes := apitest.NodeRoutes{}
	ctx := context.Background()
	issuer := apitest.NewServiceTokenIssuer(t)
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Oidc: issuer.Verifier(t)})
	issue := apitest.CreateInteractionIssue(t, handler, "SET", "Settled by agents", "A paragraph to look at.\n")
	spec := "dispatch://" + issue.Key + "/spec"
	pod := func(subject string) string {
		return issuer.Mint(t, issuer.Signing, issuer.Claims(subject, apitest.ServiceTokenAudience))
	}
	type writer struct{ name, token, session string }
	var (
		bob     = writer{"bob's personal token", testserver.PersonalTokenOwnedBy(t, database, "bob"), "ses_bob_agent_00001"}
		carol   = writer{"carol's personal token", testserver.PersonalTokenOwnedBy(t, database, "carol"), "ses_carol_agent_001"}
		workerA = writer{"worker a's pod token", pod("system:serviceaccount:legion:worker-a"), "ses_worker_a_000001"}
		workerB = writer{"worker b's pod token", pod("system:serviceaccount:legion:worker-b"), "ses_worker_b_000001"}
		shared  = writer{"the shared bearer", "agent-token", "ses_shared_bearer_01"}
	)
	send := func(as writer, method, path string, body map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		body["actor"] = map[string]any{"kind": "session", "id": as.session}
		return apitest.AgentRequest(t, handler, method, path, body, as.token)
	}
	settle := func(as writer, address string) *httptest.ResponseRecorder {
		t.Helper()
		method, path, body := routes.Settle(issue.Key, address)
		return send(as, method, path, body)
	}
	propose := func(by writer, visibility string, madeBy model.Actor) string {
		t.Helper()
		written := send(by, http.MethodPost, routes.Lenses(issue.Key), map[string]any{"on": spec, "kind": "trade-off", "visibility": visibility})
		if written.Code != http.StatusCreated {
			t.Fatalf("%s's %s lens: status=%d body=%s", by.name, visibility, written.Code, written.Body.String())
		}
		lens := apitest.DecodeBody[issues.LensInvokedForTest](t, written)
		node, held, err := graphstore.ReadNode[graphstore.LensAttributes](ctx, database.Pool, graphstore.KindLens, lens.ID)
		if err != nil || !held || !node.MadeBy.SameCredential(madeBy) || node.MadeBy.Proven {
			t.Fatalf("%s's %s lens is made by %+v (held %t, %v), want %+v", by.name, visibility, node.MadeBy, held, err, madeBy)
		}
		address := graphstore.KindLens + "/" + lens.ID
		var marked *httptest.ResponseRecorder
		if by == shared {
			marked = routes.WriteStateAs(t, handler, issue.Key, address, graphstore.StateProposed, "alice")
		} else {
			method, path, body := routes.State(issue.Key, address, graphstore.StateProposed)
			marked = send(by, method, path, body)
		}
		if marked.Code != http.StatusOK {
			t.Fatalf("the proposed mark on %s's %s lens: status=%d body=%s", by.name, visibility, marked.Code, marked.Body.String())
		}
		return address
	}
	refused := func(as writer, address, whose string) {
		t.Helper()
		response := settle(as, address)
		refusal := apitest.RequireRefused(t, response, http.StatusForbidden, apicode.SettleNotPermitted.Name())
		if !strings.Contains(refusal.Error, address) {
			t.Fatalf("%s's settle of %s is refused %q, which does not name the node %s", as.name, whose, refusal.Error, address)
		}
		if state := testserver.StoredNodeOf(t, database, address).State; state != graphstore.StateProposed {
			t.Fatalf("%s's refused settle left %s at %s, want proposed", as.name, whose, state)
		}
	}
	settled := func(as writer, address, whose string) {
		t.Helper()
		response := settle(as, address)
		t.Logf("%s's settle of %s: status=%d body=%s", as.name, whose, response.Code, response.Body.String())
		if response.Code != http.StatusOK {
			t.Fatalf("%s's settle of %s: status=%d body=%s, want 200", as.name, whose, response.Code, response.Body.String())
		}
		if state := testserver.StoredNodeOf(t, database, address).State; state != graphstore.StateSettled {
			t.Fatalf("%s's settle left %s at %s, want settled", as.name, whose, state)
		}
	}
	unseen := func(as writer, address, whose string, request func(as writer, address string) *httptest.ResponseRecorder) {
		t.Helper()
		requireAnswersAsALensNobodyWrote(t, as.name+" on "+whose, address, func(address string) *httptest.ResponseRecorder {
			return request(as, address)
		})
		if state := testserver.StoredNodeOf(t, database, address).State; state != graphstore.StateProposed {
			t.Fatalf("%s's request left %s at %s, want proposed", as.name, whose, state)
		}
	}
	read := func(as writer, address string) *httptest.ResponseRecorder {
		return apitest.AgentRequest(t, handler, http.MethodGet, "/api/v1/lenses?on="+url.QueryEscape(address), nil, as.token)
	}

	owner, subject := "bob", "system:serviceaccount:legion:worker-a"
	bobsProject := propose(bob, graphstore.VisibilityProject, model.Actor{Kind: "session", ID: bob.session, Owner: &owner})
	bobsOwn := propose(bob, graphstore.VisibilityAuthor, model.Actor{Kind: "session", Owner: &owner})
	podsProject := propose(workerA, graphstore.VisibilityProject, model.Actor{Kind: "session", ID: workerA.session, Service: &subject})
	podsOwn := propose(workerA, graphstore.VisibilityAuthor, model.Actor{Service: &subject})
	sharedProject := propose(shared, graphstore.VisibilityProject, model.Actor{Kind: "session", ID: shared.session})

	claimed := apitest.AgentRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/lenses", map[string]any{
		"on": spec, "kind": "trade-off",
		"actor": map[string]any{"kind": "session", "id": workerA.session, "proven": true},
	}, workerA.token)
	if claimed.Code != http.StatusCreated {
		t.Fatalf("worker a's lens with a body claiming proven: status=%d body=%s", claimed.Code, claimed.Body.String())
	}
	if node, held, err := graphstore.ReadNode[graphstore.LensAttributes](ctx, database.Pool, graphstore.KindLens, apitest.DecodeBody[issues.LensInvokedForTest](t, claimed).ID); err != nil || !held ||
		node.MadeBy.Proven || !node.MadeBy.SameCredential(model.Actor{Kind: "session", ID: workerA.session, Service: &subject}) {
		t.Fatalf("the lens whose body claimed proven is made by %+v (held %t, %v), want the body's session with no mark", node.MadeBy, held, err)
	}
	for address, whose := range map[string]string{podsOwn: "the lens it reserved for itself", podsProject: "its project lens"} {
		if own := read(workerA, address); own.Code != http.StatusOK {
			t.Fatalf("worker a's read of %s: status=%d body=%s", whose, own.Code, own.Body.String())
		} else if lens := apitest.DecodeBody[graph.NodeLensesForTest](t, own).Lens; lens == nil || lens.Address != "dispatch://"+address {
			t.Fatalf("worker a reads %s as %+v, want %s", whose, lens, address)
		}
	}
	if lens := apitest.DecodeBody[graph.NodeLensesForTest](t, read(workerA, podsOwn)).Lens; lens.Visibility != graphstore.VisibilityAuthor {
		t.Fatalf("worker a reads the lens it reserved for itself at visibility %q, want author", lens.Visibility)
	}
	unseen(workerB, podsOwn, "the read of worker a's own lens", read)
	for _, other := range []writer{carol, workerA, shared} {
		refused(other, bobsProject, "bob's project lens")
	}
	for _, other := range []writer{workerB, bob, shared} {
		refused(other, podsProject, "worker a's project lens")
	}
	unseen(workerB, podsOwn, "the settle of worker a's own lens", settle)
	for _, anyone := range []writer{shared, bob, workerA} {
		refused(anyone, sharedProject, "the shared bearer's project lens")
	}
	settled(bob, bobsProject, "its own project lens")
	settled(bob, bobsOwn, "the lens it reserved for itself")
	settled(workerA, podsProject, "its own project lens")
	settled(workerA, podsOwn, "the lens it reserved for itself")
}

func TestABrokerSessionOfAWorkloadIsNotThatWorkload(t *testing.T) {
	t.Parallel()
	routes := apitest.NodeRoutes{}
	ctx := context.Background()
	issuer := apitest.NewServiceTokenIssuer(t)
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Oidc: issuer.Verifier(t)})
	if created := rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": apitest.BrokerTestProject, "name": "Broker"}); created.Code != http.StatusCreated {
		t.Fatalf("create the project: status=%d body=%s", created.Code, created.Body.String())
	}
	created := rig.AsPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": apitest.BrokerTestProject, "title": "One workload, its pod and its sessions", "spec": "An opening paragraph.\n",
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create the issue: status=%d body=%s", created.Code, created.Body.String())
	}
	issue := apitest.DecodeBody[struct {
		Key string `json:"key"`
	}](t, created).Key
	spec := "dispatch://" + issue + "/spec"

	workload := apitest.BrokerTestService
	type caller struct {
		name string
		send func(method, path string, body map[string]any) *httptest.ResponseRecorder
	}
	session := func(name, id, token string) caller {
		broker := testserver.NewBrokerCaller(t)
		answer := apitest.ServiceOnlyToken(broker.Jkt)
		answer.Session = id
		rig.Broker.Says(token, answer)
		return caller{name, func(method, path string, body map[string]any) *httptest.ResponseRecorder {
			if body == nil {
				return rig.Serve(broker.Presenting(t, method, path, token, nil))
			}
			return rig.Serve(broker.Presenting(t, method, path, token, body))
		}}
	}
	podToken := issuer.Mint(t, issuer.Signing, issuer.Claims(workload, apitest.ServiceTokenAudience))
	pod := caller{"the workload's pod token", func(method, path string, body map[string]any) *httptest.ResponseRecorder {
		if body == nil {
			return rig.Serve(apitest.BrokerRequest(t, method, path, nil, "Bearer "+podToken, ""))
		}
		body["actor"] = map[string]any{"kind": "session", "id": "ses_workload_pod"}
		return rig.Serve(apitest.BrokerRequest(t, method, path, body, "Bearer "+podToken, ""))
	}}
	sessions := []caller{
		session("the workload's first broker session", "ses_workload_first", "the-workload's-first-token"),
		session("the workload's second broker session", "ses_workload_second", "the-workload's-second-token"),
	}

	written := pod.send(http.MethodPost, "/api/v2/issues/"+issue+"/lenses", map[string]any{
		"on": spec, "kind": "trade-off", "visibility": graphstore.VisibilityAuthor,
	})
	if written.Code != http.StatusCreated {
		t.Fatalf("the pod's own lens: status=%d body=%s", written.Code, written.Body.String())
	}
	lensID := apitest.DecodeBody[issues.LensInvokedForTest](t, written).ID
	lens := graphstore.KindLens + "/" + lensID
	if node, held, err := graphstore.ReadNode[graphstore.LensAttributes](ctx, rig.Database.Pool, graphstore.KindLens, lensID); err != nil || !held ||
		!node.MadeBy.SameCredential(model.Actor{Service: &workload}) || node.MadeBy.Proven {
		t.Fatalf("the pod's lens is made by %+v (held %t, %v), want the workload with no proven mark", node.MadeBy, held, err)
	}
	if marked := pod.send(routes.State(issue, lens, graphstore.StateProposed)); marked.Code != http.StatusOK {
		t.Fatalf("the pod marks its lens proposed: status=%d body=%s", marked.Code, marked.Body.String())
	}
	read := func(as caller, address string) *httptest.ResponseRecorder {
		return as.send(http.MethodGet, "/api/v1/lenses?on="+url.QueryEscape(address), nil)
	}

	if own := read(pod, lens); own.Code != http.StatusOK {
		t.Fatalf("the pod's read of its own lens: status=%d body=%s", own.Code, own.Body.String())
	} else if answered := apitest.DecodeBody[graph.NodeLensesForTest](t, own).Lens; answered == nil || answered.Address != "dispatch://"+lens ||
		answered.Visibility != graphstore.VisibilityAuthor {
		t.Fatalf("the pod reads its own lens as %+v, want %s at visibility author", answered, lens)
	}
	for _, as := range sessions {
		requireAnswersAsALensNobodyWrote(t, as.name+"'s read of the pod's lens", lens, func(address string) *httptest.ResponseRecorder {
			return read(as, address)
		})
		settle := as.send(routes.Settle(issue, lens))
		t.Run(as.name+"'s settle of the pod's lens", func(t *testing.T) {
			apitest.RequireRefused(t, settle, http.StatusForbidden, contracts.DispatchSignInRequired, workload)
		})
		if state := testserver.StoredNodeOf(t, rig.Database, lens).State; state != graphstore.StateProposed {
			t.Fatalf("%s's refused settle left the pod's lens at %s, want proposed", as.name, state)
		}
	}
	if settled := pod.send(routes.Settle(issue, lens)); settled.Code != http.StatusOK {
		t.Fatalf("the pod's settle of its own lens: status=%d body=%s, want 200", settled.Code, settled.Body.String())
	}
	if state := testserver.StoredNodeOf(t, rig.Database, lens).State; state != graphstore.StateSettled {
		t.Fatalf("the pod's settle left its own lens at %s, want settled", state)
	}
}

func requireAnswersAsALensNobodyWrote(t *testing.T, what, address string, request func(address string) *httptest.ResponseRecorder) {
	t.Helper()
	nobody := graphstore.KindLens + "/" + uuid.NewString()
	seen, unwritten := request(address), request(nobody)
	t.Logf("%s: status=%d body=%s", what, seen.Code, seen.Body.String())
	if seen.Code != http.StatusNotFound || unwritten.Code != http.StatusNotFound ||
		!bytes.Equal(seen.Body.Bytes(), bytes.ReplaceAll(unwritten.Body.Bytes(), []byte(nobody), []byte(address))) {
		t.Fatalf("%s answers %d %s and on a lens nobody wrote %d %s, want one 404 once the id is substituted",
			what, seen.Code, seen.Body.String(), unwritten.Code, unwritten.Body.String())
	}
}
