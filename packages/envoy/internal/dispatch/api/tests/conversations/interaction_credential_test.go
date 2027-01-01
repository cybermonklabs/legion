//go:build testhooks

package conversations_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore/graphstoretest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/facts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

type interactionCredential struct {
	name  string
	token string
	login string
	actor model.Actor
}

func (c interactionCredential) newRequest(t *testing.T, method, target string, body any, run string) *http.Request {
	t.Helper()
	var reader io.Reader = http.NoBody
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encode the request body: %v", err)
		}
		reader = bytes.NewReader(data)
	}
	request := httptest.NewRequest(method, target, reader)
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		request.Header.Set("Authorization", "Bearer "+c.token)
	} else {
		request.Header.Set("X-Dispatch-User", c.login)
	}
	if run != "" {
		request.Header.Set(contracts.GoingRunHeader, run)
	}
	return request
}

func (c interactionCredential) Request(t *testing.T, handler http.Handler, method, target string, body any, run string) *httptest.ResponseRecorder {
	t.Helper()
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, c.newRequest(t, method, target, body, run))
	return response
}

func (c interactionCredential) references(t *testing.T, handler http.Handler, direction, address string) *httptest.ResponseRecorder {
	t.Helper()
	return c.Request(t, handler, http.MethodGet, "/api/v2/references?limit=200&"+direction+"="+url.QueryEscape(address), nil, "")
}

func TestInteractionNodesAreTuplesReadByTheirOwnCredential(t *testing.T) {
	t.Parallel()
	handler, database, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	server := testserver.DirectServer(deps)
	requireInteractionDeclared(t, database)
	run, comment := requireARunIsReadByTheCredentialThatRecordedIt(t, handler, server, database)
	requireTheViewAnswersTheRunsTuplesFromTheStoreAlone(t, database, run, comment)
	requireAProjectedRowIsWrittenInItsNodesTransaction(t, server, database)
	requireTwoFrameWritersQueueAtTheRunsNode(t, server, database)
}

func requireInteractionDeclared(t *testing.T, database *store.Store) {
	ctx := context.Background()
	counted, err := refs.BacklinkCounts(ctx, database.Pool, model.Actor{}, graphstore.KindInteraction, []string{uuid.NewString()}, nil)
	t.Logf("a count of an interaction answers %v, %v", counted, err)
	if err != nil {
		t.Errorf("a count of an interaction is refused: %v", err)
	}
	const undeclared = "no_such_node_kind"
	if _, err := refs.BacklinkCounts(ctx, database.Pool, model.Actor{}, undeclared, []string{"x"}, nil); err == nil ||
		!graphstoretest.NamesAsAWord(err.Error(), undeclared) {
		t.Errorf("a count of %s, which declares no arms, answers %v, want the refusal backlinkTargetArms makes, naming %s", undeclared, err, undeclared)
	}
}

func requireARunIsReadByTheCredentialThatRecordedIt(t *testing.T, handler http.Handler, server *api.ServerForTest, database *store.Store) (string, string) {
	ctx := context.Background()
	pool := database.Pool
	const words = "Which credential reads the run that wrote this comment?"
	issue := testserver.CreateTestIssue(t, handler, "ICR", "The issue a token's run writes on")
	resolved := func(credential interactionCredential) interactionCredential {
		t.Helper()
		actor, _, err := api.ServerOptionalActorForTest(server, credential.newRequest(t, http.MethodGet, "/api/v2/references", nil, ""))
		if err != nil {
			t.Fatalf("resolve %s: %v", credential.name, err)
		}
		credential.actor = actor
		return credential
	}
	alice := resolved(interactionCredential{name: "alice's personal token", token: testserver.PersonalTokenOwnedBy(t, database, "alice", model.ScopePerson)})
	bob := resolved(interactionCredential{name: "bob's personal token", token: testserver.PersonalTokenOwnedBy(t, database, "bob", model.ScopePerson)})
	cookie := resolved(interactionCredential{name: "alice's cookie", login: "alice"})
	shared := resolved(interactionCredential{name: "the shared bearer", token: "agent-token"})
	if cookie.actor.Kind != "user" || cookie.actor.ID != "alice" || shared.actor.Kind != "" || shared.actor.ID != "" || shared.actor.Owner != nil {
		t.Fatalf("alice's cookie resolves as %+v and the shared bearer as %+v: want alice, and nobody", cookie.actor, shared.actor)
	}
	if !alice.actor.SameAs(bob.actor) || alice.actor.SameCredential(bob.actor) {
		t.Fatalf("alice's token resolves as %+v and bob's as %+v: want two credentials SameAs calls one writer and SameCredential two",
			alice.actor, bob.actor)
	}

	personNode := func(who interactionCredential) (int, []string) {
		t.Helper()
		counts, err := refs.BacklinkCounts(ctx, pool, who.actor, graphstore.KindPerson, []string{"alice"}, nil)
		if err != nil {
			t.Fatalf("count the backlinks of alice's person node as %s: %v", who.name, err)
		}
		edges, err := refs.Edges(ctx, pool, apitest.RecordedReader(t, pool, who.actor), refs.Query{Direction: "in", Kind: graphstore.KindPerson, ID: "alice"})
		if err != nil {
			t.Fatalf("read the tuples into alice's person node as %s: %v", who.name, err)
		}
		ends := apitest.EdgeEnds(apitest.GraphEdgesOf(edges))
		t.Logf("%s reads alice's person node: count %d, tuples %v", who.name, counts["alice"], ends)
		return counts["alice"], ends
	}
	countBefore := map[string]int{}
	for _, who := range []interactionCredential{alice, bob, cookie} {
		countBefore[who.name], _ = personNode(who)
	}

	asked := alice.Request(t, handler, http.MethodPost, "/api/v2/going-requests", map[string]any{"words": words}, "")
	if asked.Code != http.StatusCreated {
		t.Fatalf("ask under alice's personal token: status=%d body=%s", asked.Code, asked.Body.String())
	}
	run := apitest.DecodeBody[apitest.AskedRun](t, asked).ID
	testserver.GoingRoutesRig{Handler: handler, Server: server, Database: database}.AwaitTerminal(t, run)
	apitest.RunWindowAhead(t, database, run)
	requireTheRowProjectsTheNode(t, database, "the run alice's token recorded", run, alice.actor)
	written := alice.Request(t, handler, http.MethodPost, "/api/v2/issues/"+issue+"/comments", map[string]any{
		"body": "The comment alice's token wrote for its run.", "actor": map[string]any{"kind": "session", "id": "alice-agent"},
	}, run)
	if written.Code != http.StatusCreated {
		t.Fatalf("write the comment under the run with alice's personal token: status=%d body=%s", written.Code, written.Body.String())
	}
	comment := apitest.DecodeBody[apitest.WrittenRecord](t, written).ID
	interactionRef := "dispatch://" + graphstore.KindInteraction + "/" + run
	commentRef := "dispatch://" + issue + "/comment/" + comment
	if held := apitest.ChangedByRunCount(t, database, graphstore.KindComment, comment, run); held != 1 {
		t.Fatalf("comment %s holds %d changed_by_run tuples to run %s, want the one its write appended", comment, held, run)
	}

	own := alice.references(t, handler, "from", interactionRef)
	t.Logf("%s's ?from=%s: status=%d body=%s", alice.name, interactionRef, own.Code, own.Body.String())
	if own.Code != http.StatusOK || apitest.DecodeBody[model.GraphReferences](t, own).Node.Ref != interactionRef {
		t.Fatalf("%s reads its own run at %s: status=%d body=%s, want the interaction node", alice.name, interactionRef, own.Code, own.Body.String())
	}
	byRun := func(who interactionCredential) ([]model.GraphEdge, string) {
		t.Helper()
		response := who.references(t, handler, "from", commentRef)
		t.Logf("%s's ?from=%s: status=%d body=%s", who.name, commentRef, response.Code, response.Body.String())
		if response.Code != http.StatusOK {
			t.Fatalf("%s reads the comment's references: status=%d body=%s", who.name, response.Code, response.Body.String())
		}
		edges := slices.DeleteFunc(apitest.DecodeBody[core.Page[model.GraphEdge]](t, response).Items, func(edge model.GraphEdge) bool {
			return edge.Kind != graphstore.TupleChangedByRun && edge.Node.Kind != graphstore.KindInteraction
		})
		return edges, response.Body.String()
	}
	aliceEdges, _ := byRun(alice)
	if len(aliceEdges) != 1 || aliceEdges[0].Kind != graphstore.TupleChangedByRun || aliceEdges[0].Node.Ref != interactionRef ||
		aliceEdges[0].Excerpt == nil || aliceEdges[0].Excerpt.Text != words {
		t.Fatalf("%s reads the comment's run edges %+v, want its one changed_by_run to %s with the run's words", alice.name, aliceEdges, interactionRef)
	}

	var bodies []string
	for _, reader := range []interactionCredential{bob, cookie} {
		edges, body := byRun(reader)
		if len(edges) != 0 {
			t.Errorf("%s reads the comment's run edges %+v, want no changed_by_run and no interaction", reader.name, edges)
		}
		bodies = append(bodies, body)
	}
	nobodysID := uuid.NewString()
	nobodys := "dispatch://" + graphstore.KindInteraction + "/" + nobodysID
	for _, reader := range []interactionCredential{bob, cookie} {
		for _, direction := range []string{"to", "from"} {
			hidden := reader.references(t, handler, direction, interactionRef)
			apitest.RequireNobodysAnswer(t, reader.name+"'s ?"+direction+"= of alice's token's run", hidden,
				reader.references(t, handler, direction, nobodys), run, nobodysID)
			bodies = append(bodies, hidden.Body.String())
		}
	}
	for _, body := range bodies {
		if strings.Contains(body, words) {
			t.Errorf("a credential other than alice's personal token read the run's words %q in %s", words, body)
		}
	}
	for _, reader := range []interactionCredential{bob, cookie, shared} {
		if node, found, err := refs.Node(ctx, pool, apitest.RecordedReader(t, pool, reader.actor), graphstore.KindInteraction, run, true); err != nil || found {
			t.Errorf("%s reads the run alice's token recorded: found %t (%+v), %v; want what an address nobody holds answers", reader.name, found, node, err)
		}
	}
	target := refs.Target{Kind: graphstore.KindInteraction, ID: run}
	for _, reader := range []interactionCredential{alice, bob, cookie, shared} {
		excerpted, err := refs.ExcerptedNodes(ctx, pool, apitest.RecordedReader(t, pool, reader.actor), []refs.Target{target}, text.Origins{})
		if err != nil {
			t.Fatalf("read the run's words as %s: %v", reader.name, err)
		}
		node, found := excerpted[target]
		var read string
		if found && node.Excerpt != nil {
			read = node.Excerpt.Text
		}
		t.Logf("%s reads the run through refs.ExcerptedNodes: found %t, its words %q", reader.name, found, read)
		switch own := reader.name == alice.name; {
		case own && read != words:
			t.Fatalf("%s reads its own run's words as %q (found %t), want %q", reader.name, read, found, words)
		case !own && (found || read != ""):
			t.Errorf("%s reads the run's words %q through refs.ExcerptedNodes (found %t): the run is alice's token's alone", reader.name, read, found)
		}
	}
	if counts, err := refs.BacklinkCounts(ctx, pool, alice.actor, graphstore.KindInteraction, []string{run}, nil); err != nil || counts[run] != 1 {
		t.Errorf("%s counts the backlinks of its run as %v (%v), want the comment's one changed_by_run", alice.name, counts, err)
	}

	if count, tuples := personNode(alice); count != countBefore[alice.name]+1 || count != len(tuples) {
		t.Errorf("%s reads a backlink count of %d on alice's person node, %d before the run, over the tuples %v: want one more, the run's authored_by",
			alice.name, count, countBefore[alice.name], tuples)
	}
	for _, reader := range []interactionCredential{bob, cookie} {
		count, tuples := personNode(reader)
		if count != len(tuples) {
			t.Errorf("%s reads a backlink count of %d on alice's person node, %d higher than the %d tuples into it the same credential is given (%v)",
				reader.name, count, count-len(tuples), len(tuples), tuples)
		}
		if count != countBefore[reader.name] {
			t.Errorf("%s reads a backlink count of %d on alice's person node, %d before alice's token recorded its run: want it unmoved",
				reader.name, count, countBefore[reader.name])
		}
	}

	comments := func() int {
		t.Helper()
		var count int
		if err := pool.QueryRow(ctx, `select count(*) from comments where issue_key = $1`, issue).Scan(&count); err != nil {
			t.Fatalf("count the issue's comments: %v", err)
		}
		return count
	}
	heldComments, heldTuples := comments(), apitest.TuplesIntoRun(t, database, run)
	refused := bob.Request(t, handler, http.MethodPost, "/api/v2/issues/"+issue+"/comments", map[string]any{
		"body": "Bob's comment for alice's run.", "actor": map[string]any{"kind": "session", "id": "bob-agent"},
	}, run)
	streams := map[string]*httptest.ResponseRecorder{
		"a run nobody holds": bob.Request(t, handler, http.MethodGet, "/api/v2/going-requests/"+nobodysID+"/stream", nil, ""),
		"alice's run":        bob.Request(t, handler, http.MethodGet, "/api/v2/going-requests/"+run+"/stream", nil, ""),
	}
	if nobodys, alices := streams["a run nobody holds"], streams["alice's run"]; nobodys.Code != alices.Code ||
		nobodys.Body.String() != alices.Body.String() || nobodys.Header().Get("Content-Type") != alices.Header().Get("Content-Type") {
		t.Errorf("the stream answers %s %d %s for alice's run and %d %s for a run nobody holds",
			bob.name, alices.Code, alices.Body.String(), nobodys.Code, nobodys.Body.String())
	}
	refusedCode, refusedText := testserver.RefusalOf(t, refused)
	for name, stream := range streams {
		t.Logf("%s's comment under alice's run: status=%d body=%s; the stream of %s to him: status=%d body=%s",
			bob.name, refused.Code, refused.Body.String(), name, stream.Code, stream.Body.String())
		if code, text := testserver.RefusalOf(t, stream); refused.Code != stream.Code || refusedCode != code || refusedText != text {
			t.Errorf("%s's comment under alice's run answers %d %s, and the stream answers him %d %s for %s",
				bob.name, refused.Code, refused.Body.String(), stream.Code, stream.Body.String(), name)
		}
	}
	if refused.Code != http.StatusNotFound || apitest.DecodeBody[core.ErrorBodyForTest](t, refused).Code != apicode.GoingRequestNotFound.Name() {
		t.Errorf("%s's comment under alice's run answers %d %s, want 404 %s", bob.name, refused.Code, refused.Body.String(), apicode.GoingRequestNotFound.Name())
	}
	if count := comments(); count != heldComments {
		t.Errorf("%s's refused comment left the issue with %d comments, want the %d it held", bob.name, count, heldComments)
	}
	if tuples := apitest.TuplesIntoRun(t, database, run); tuples != heldTuples {
		t.Errorf("%s's refused comment left %d tuples into alice's run, want the %d it held", bob.name, tuples, heldTuples)
	}

	changed := alice.Request(t, handler, http.MethodPost, apitest.StatePath(issue, graphstore.KindComment+"/"+comment, "state"), map[string]any{
		"state": graphstore.StateProposed, "actor": map[string]any{"kind": "session", "id": "alice-agent"},
	}, run)
	t.Logf("%s's second write of the comment under the run: status=%d body=%s", alice.name, changed.Code, changed.Body.String())
	if changed.Code != http.StatusOK {
		t.Fatalf("write the comment's state under the run with alice's personal token: status=%d body=%s", changed.Code, changed.Body.String())
	}
	if moved := apitest.DecodeBody[issues.NodeStateWrittenForTest](t, changed); moved.Previous != graphstore.StateLive || moved.Node.State != graphstore.StateProposed {
		t.Fatalf("the second write of the comment answers %+v, want it moved from live to proposed", moved)
	}
	if held := apitest.ChangedByRunCount(t, database, graphstore.KindComment, comment, run); held != 1 {
		t.Errorf("comment %s holds %d changed_by_run tuples to run %s after a second write under it, want the one", comment, held, run)
	}
	requireARunOfNobodyIsReadByNobody(t, handler, server, database, []interactionCredential{alice, bob, cookie, shared})
	requireARepeatAfterItsRunEndedReadsTheWrite(t, handler, server, database, alice, issue, run)
	return run, comment
}

// before the run is checked (WithinGoingRun, answerRefusedRun), and the issue holds that one
func requireARepeatAfterItsRunEndedReadsTheWrite(t *testing.T, handler http.Handler, server *api.ServerForTest, database *store.Store, alice interactionCredential, issue, run string) {
	ctx := context.Background()
	const key = "a-comment-repeated-after-its-run-ended"
	const words = "The comment alice's token wrote under a key for its run."
	body := map[string]any{"body": words, "actor": map[string]any{"kind": "session", "id": "alice-agent"}}
	keyed := func(run string) *httptest.ResponseRecorder {
		t.Helper()
		request := alice.newRequest(t, http.MethodPost, "/api/v2/issues/"+issue+"/comments", body, run)
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	held := func() int {
		t.Helper()
		var count int
		if err := database.Pool.QueryRow(ctx, `select count(*) from comments where issue_key = $1 and body = $2`, issue, words).Scan(&count); err != nil {
			t.Fatalf("count the issue's comments of the keyed words: %v", err)
		}
		return count
	}

	first := keyed(run)
	t.Logf("%s's keyed comment under its live run: status=%d body=%s", alice.name, first.Code, first.Body.String())
	if first.Code != http.StatusCreated {
		t.Fatalf("write the keyed comment under the run with %s: status=%d body=%s", alice.name, first.Code, first.Body.String())
	}
	comment := apitest.DecodeBody[apitest.WrittenRecord](t, first).ID
	const editKey = "a-comment-edit-repeated-once-its-reader-lost-the-row"
	agent := map[string]any{"kind": "session", "id": "alice-agent"}
	toEdit := alice.Request(t, handler, http.MethodPost, "/api/v2/issues/"+issue+"/comments", map[string]any{
		"body": "A comment alice's run edits under a key.", "actor": agent,
	}, run)
	if toEdit.Code != http.StatusCreated {
		t.Fatalf("write the comment the run edits with %s: status=%d body=%s", alice.name, toEdit.Code, toEdit.Body.String())
	}
	edited := apitest.DecodeBody[apitest.WrittenRecord](t, toEdit).ID
	editKeyed := func(id string) *httptest.ResponseRecorder {
		t.Helper()
		request := alice.newRequest(t, http.MethodPatch, "/api/v2/comments/"+id, map[string]any{"body": "Edited under the run.", "actor": agent}, run)
		request.Header.Set(contracts.IdempotencyKeyHeader, editKey)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	if firstEdit := editKeyed(edited); firstEdit.Code != http.StatusOK {
		t.Fatalf("edit the comment under the run with %s and a key: status=%d body=%s", alice.name, firstEdit.Code, firstEdit.Body.String())
	}
	facts.Exec(t, database.Pool, `update going_requests set ends_at = now() - interval '1 second' where id = $1::uuid`, run)
	fresh := alice.Request(t, handler, http.MethodPost, "/api/v2/issues/"+issue+"/comments", map[string]any{
		"body": "A comment written for the run once it ended.", "actor": map[string]any{"kind": "session", "id": "alice-agent"},
	}, run)
	if fresh.Code != http.StatusNotFound || apitest.DecodeBody[core.ErrorBodyForTest](t, fresh).Code != apicode.GoingRequestNotFound.Name() {
		t.Fatalf("a fresh comment under the ended run answers %d %s, want 404 %s: the run check must refuse the run before its replay is read",
			fresh.Code, fresh.Body.String(), apicode.GoingRequestNotFound.Name())
	}

	repeated := keyed(run)
	t.Logf("the same keyed comment under the ended run: status=%d replayed=%q body=%s",
		repeated.Code, repeated.Header().Get(contracts.IdempotencyReplayedHeader), repeated.Body.String())
	if repeated.Code != http.StatusCreated || repeated.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" ||
		apitest.DecodeBody[apitest.WrittenRecord](t, repeated).ID != comment {
		t.Errorf("the same keyed comment sent again under %s's run once it ended answers %d (Idempotency-Replayed %q) %s, want the stored 201 replayed with comment %s",
			alice.name, repeated.Code, repeated.Header().Get(contracts.IdempotencyReplayedHeader), repeated.Body.String(), comment)
	}
	if count := held(); count != 1 {
		t.Errorf("after the repeat the issue holds %d comments of the keyed words, want the one its first request wrote", count)
	}
	if tuples := apitest.ChangedByRunCount(t, database, graphstore.KindComment, comment, run); tuples != 1 {
		t.Errorf("after the repeat comment %s holds %d changed_by_run tuples to run %s, want the one its first request appended", comment, tuples, run)
	}

	unnamed := keyed("")
	t.Logf("the same keyed comment with no run header: status=%d body=%s", unnamed.Code, unnamed.Body.String())
	if unnamed.Code != http.StatusUnprocessableEntity || apitest.DecodeBody[core.ErrorBodyForTest](t, unnamed).Code != contracts.IdempotencyKeyReused {
		t.Errorf("the same key sent with no run header answers %d %s, want 422 %s: the key's comparison holds the run header",
			unnamed.Code, unnamed.Body.String(), contracts.IdempotencyKeyReused)
	}
	if count := held(); count != 1 {
		t.Errorf("after the key was sent with no run header the issue holds %d comments of the keyed words, want the one", count)
	}

	project := issue[:strings.LastIndex(issue, "-")]
	const carol = "carol-owns-the-run-project@example.com"
	apitest.SeedExec(t, database, "carol, a full member", `insert into people (email, member_kind) values ($1, 'full') on conflict (email) do nothing`, carol)
	apitest.AccessWrite(t, database, "give "+project+" to carol and make it private", func(tx pgx.Tx) error {
		by := model.Actor{Kind: "user", ID: "alice"}
		if _, _, err := access.SetOwner(ctx, tx, api.ServerDepsForTest(server).Events, project, carol, by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(ctx, tx, api.ServerDepsForTest(server).Events, project, model.ProjectPrivate, by)
		return err
	})
	hidden := editKeyed(edited)
	absent := uuid.NewString()
	missing := alice.Request(t, handler, http.MethodPatch, "/api/v2/comments/"+absent, map[string]any{"body": "Edited under the run.", "actor": agent}, "")
	t.Logf("the keyed edit under the ended run once alice no longer reads the comment: status=%d replayed=%q body=%s; an edit of an id no comment holds: status=%d body=%s",
		hidden.Code, hidden.Header().Get(contracts.IdempotencyReplayedHeader), hidden.Body.String(), missing.Code, missing.Body.String())
	if want := strings.ReplaceAll(missing.Body.String(), absent, edited); hidden.Code != http.StatusNotFound ||
		hidden.Code != missing.Code || hidden.Body.String() != want {
		t.Errorf("the keyed edit sent again under the ended run once %s no longer reads the comment answers %d %s, and an edit of an id no comment holds answers %d %s: want the missing id's answer, not the stored 200",
			alice.name, hidden.Code, hidden.Body.String(), missing.Code, missing.Body.String())
	}
	apitest.AccessWrite(t, database, "make "+project+" public again", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(ctx, tx, api.ServerDepsForTest(server).Events, project, model.ProjectPublic, model.Actor{Kind: "user", ID: "alice"})
		return err
	})
}

func requireARunOfNobodyIsReadByNobody(t *testing.T, handler http.Handler, server *api.ServerForTest, database *store.Store, readers []interactionCredential) {
	ctx := context.Background()
	nobodys, err := api.ServerRecordGoingRequestForTest(server, ctx, model.Actor{}, "", "Whose run is this one?")
	if err != nil {
		t.Fatalf("record a run for model.Actor{}: %v", err)
	}
	if node, held, err := graphstore.ReadNode[graphstore.InteractionAttributes](ctx, database.Pool, graphstore.KindInteraction, nobodys.ID); err != nil || !held {
		t.Fatalf("the store holds the node of the run of model.Actor{}: %t (%v), want it written like any run", held, err)
	} else {
		t.Logf("the store holds the run of model.Actor{} as %s/%s at %s", node.Kind, node.ID, node.Visibility)
	}
	requireTheRowProjectsTheNode(t, database, "the run of model.Actor{}", nobodys.ID, model.Actor{})
	address := "dispatch://" + graphstore.KindInteraction + "/" + nobodys.ID
	nobodysID := uuid.NewString()
	for _, reader := range readers {
		if node, found, err := refs.Node(ctx, database.Pool, apitest.RecordedReader(t, database.Pool, reader.actor), graphstore.KindInteraction, nobodys.ID, true); err != nil || found {
			t.Errorf("%s reads the run of model.Actor{}: found %t (%+v), %v; want nobody to", reader.name, found, node, err)
		}
		apitest.RequireNobodysAnswer(t, reader.name+"'s ?from= of the run of model.Actor{}", reader.references(t, handler, "from", address),
			reader.references(t, handler, "from", "dispatch://"+graphstore.KindInteraction+"/"+nobodysID), nobodys.ID, nobodysID)
	}
}

func requireTheRowProjectsTheNode(t *testing.T, database *store.Store, name, run string, recorder model.Actor) {
	t.Helper()
	var madeBy, author []byte
	var same bool
	if err := database.Pool.QueryRow(context.Background(), `
		select held.made_by, projected.author, held.made_by = projected.author
		from graph_nodes held join going_requests projected on projected.id::text = held.id
		where held.kind = $1 and held.id = $2`, graphstore.KindInteraction, run).Scan(&madeBy, &author, &same); err != nil {
		t.Fatalf("read the node and the going_requests row of %s: %v", name, err)
	}
	t.Logf("%s: its node's made_by %s, its going_requests.author %s", name, madeBy, author)
	var recorded model.Actor
	if err := json.Unmarshal(madeBy, &recorded); err != nil {
		t.Fatalf("decode the made_by of %s: %v", name, err)
	}
	if !same || !recorded.SameCredential(recorder) {
		t.Errorf("%s: going_requests.author is %s and its node's made_by %s, want the one recorded actor of the credential %+v, the row a projection of the node",
			name, author, madeBy, recorder)
	}
}

func requireTheViewAnswersTheRunsTuplesFromTheStoreAlone(t *testing.T, database *store.Store, run, comment string) {
	ctx := context.Background()
	for _, edge := range []struct {
		what                                 string
		fromKind, fromID, kind, toKind, toID string
	}{
		{"the comment's changed_by_run", graphstore.KindComment, comment, graphstore.TupleChangedByRun, graphstore.KindInteraction, run},
		{"the run's authored_by", graphstore.KindInteraction, run, graphstore.TupleAuthoredBy, graphstore.KindPerson, "alice"},
	} {
		var rows int
		if err := database.Pool.QueryRow(ctx, `
			select count(*) from graph_edges
			where from_kind = $1 and from_id = $2 and kind = $3 and to_kind = $4 and to_id = $5
		`, edge.fromKind, edge.fromID, edge.kind, edge.toKind, edge.toID).Scan(&rows); err != nil {
			t.Fatalf("read %s out of graph_edges: %v", edge.what, err)
		}
		t.Logf("graph_edges answers %s %d time(s)", edge.what, rows)
		if rows != 1 {
			t.Errorf("graph_edges answers %s %d times, want once, from its tuple", edge.what, rows)
		}
	}
}
