//go:build testhooks

package rest_test

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphseedtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// TestAReplyNamesOnlyADirectPostItsWriterReads: once a conversation is private, a person outside it
// who names its post in a reply is answered as for an id that no post holds, also on the repeat of
// the request's key and with a block or a quote of the post, and stores nothing. The person who began
// it still replies there.
func TestAReplyNamesOnlyADirectPostItsWriterReads(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDirectPostRig(t)
	rig.PrivateConversations(t)
	post := rig.Post(t, apitest.DirectSession, apitest.DirectText("A post of alice's private conversation"))
	var block string
	if err := rig.Database.Pool.QueryRow(t.Context(), `select block_id from comment_blocks where comment_id = $1`, post).Scan(&block); err != nil {
		t.Fatalf("read the post's block: %v", err)
	}
	for _, route := range []struct{ version, collection, field, blockField, refusal string }{
		{"v1", "messages", "in_reply_to", "in_reply_to_block", "MESSAGE_INPUT"},
		{"v2", "messages", "in_reply_to", "in_reply_to_block", "MESSAGE_INPUT"},
		{"v2", "comments", "reply_to", "reply_to_block", "INVALID_COMMENT"},
	} {
		for what, naming := range map[string]map[string]any{
			"the post": {}, "its block": {route.blockField: block}, "a quote of it": {route.blockField: block, "quote": "alice's private"},
			"a quote it lacks": {route.blockField: block, "quote": "no such words"},
		} {
			t.Run(route.version+" "+route.collection+" naming "+what, func(t *testing.T) {
				text := apitest.DirectText("A reply")
				reply := func(login, named, key string) *httptest.ResponseRecorder {
					body := map[string]any{"body": text, "delivery": "btw", route.field: named}
					maps.Copy(body, naming)
					request := apitest.UnreadableStateAtABrowser(login)(t, http.MethodPost, "/api/"+route.version+"/agents/"+apitest.DirectSession+"/"+route.collection, body)
					request.Header.Set(contracts.IdempotencyKeyHeader, key)
					response := httptest.NewRecorder()
					rig.Handler.ServeHTTP(response, request)
					return response
				}
				before, missing := directPostCount(t, rig), uuid.NewString()
				hiddenKey, unknownKey := uuid.NewString(), uuid.NewString()
				for _, turn := range []string{"first", "repeated"} {
					hidden, unknown := reply("mallory", post, hiddenKey), reply("mallory", missing, unknownKey)
					if code, _ := apitest.UnreadableRowRefusal(hidden); hidden.Code != http.StatusBadRequest || code != route.refusal {
						t.Errorf("the %s reply to a post its writer does not read: status=%d body=%s, want 400 %s", turn, hidden.Code, hidden.Body.String(), route.refusal)
					}
					if hidden.Code != unknown.Code || hidden.Body.String() != unknown.Body.String() || apitest.Replayed(hidden) != apitest.Replayed(unknown) {
						t.Errorf("the %s reply to a post its writer does not read answers %d %s (replayed %t), and one to an unknown id %d %s (replayed %t), want one answer", turn,
							hidden.Code, hidden.Body.String(), apitest.Replayed(hidden), unknown.Code, unknown.Body.String(), apitest.Replayed(unknown))
					}
				}
				if after := directPostCount(t, rig); after != before {
					t.Errorf("the refused replies stored rows: %s, then %s", before, after)
				}
				want := http.StatusCreated
				if naming["quote"] == "no such words" {
					want = http.StatusNotFound
				}
				if own := reply("alice", post, uuid.NewString()); own.Code != want {
					t.Errorf("the reply of the person who began the conversation: status=%d body=%s, want %d", own.Code, own.Body.String(), want)
				}
			})
		}
	}
}

// TestAShortIDOfADirectPostIsUnknownToACallerWhoDoesNotReadIt: once a conversation is private, a
// prefix that two of its posts share, and one that a single post carries, is answered to a session
// and to a person outside it as a prefix no post carries, wherever a read takes a comment's short id.
// The person who began the conversation is the control: the shared prefix lists both posts for them.
func TestAShortIDOfADirectPostIsUnknownToACallerWhoDoesNotReadIt(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDirectPostRig(t)
	rig.PrivateConversations(t)
	const two, one, none = "dc000002", "dc000001", "dc000009"
	first, second := apitest.ChosenID(two, 1), apitest.ChosenID(two, 2)
	text := apitest.DirectText("A post of alice's private conversation")
	for _, id := range []string{first, second, apitest.ChosenID(one, 1)} {
		apitest.SeedExec(t, rig.Database, "the direct post "+id,
			`insert into comments (id, direct_session_id, author, body) values ($1::uuid, $2, '{"kind":"user","id":"alice"}', $3)`, id, apitest.DirectSession, text)
	}
	asPerson := func(login string) func(string) *httptest.ResponseRecorder {
		return func(path string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, login)
		}
	}
	outside := map[string]func(string) *httptest.ResponseRecorder{
		"mallory": asPerson("mallory"),
		"a session outside it": func(path string) *httptest.ResponseRecorder {
			return rig.AsSession(t, rig.SessionToken(apitest.StrangerSession, false), http.MethodGet, path, nil)
		},
	}
	for _, path := range []string{
		"/api/v2/asks?source=comment:", "/api/v1/references/questions?kind=comment&id=", "/api/v1/comments/", "/api/v2/comments/", "/api/v1/messages/", "/api/v2/messages/",
	} {
		for caller, read := range outside {
			for _, held := range []string{two, one} {
				hidden, missing := read(path+held), read(path+none)
				if differences := apitest.AnswerDifferences(hidden, missing, strings.NewReplacer(none, held)); len(differences) > 0 {
					t.Errorf("GET %s%s, %s: %s; want the answer of the prefix %s, which no post carries", path, held, caller, strings.Join(differences, "; "), none)
				}
				if strings.Contains(hidden.Body.String(), text) {
					t.Errorf("GET %s%s, %s: the answer holds the post's text: %s", path, held, caller, hidden.Body.String())
				}
			}
		}
		if listed := asPerson("alice")(path + two); listed.Code != http.StatusConflict || !strings.Contains(listed.Body.String(), first) || !strings.Contains(listed.Body.String(), second) {
			t.Errorf("GET %s%s, the person who began the conversation: status=%d body=%s, want 409 listing %s and %s", path, two, listed.Code, listed.Body.String(), first, second)
		}
	}
}

// TestADirectPostNamesNoOwnedItem: a direct post names no item an issue or a document owns. At
// POST /agents/{session_id}/comments, a reply_to naming an issue's comment, a document's comment or
// a post of another session's direct conversation is refused 400 INVALID_COMMENT, and a body that
// carries ask_id, naming an ask of the issue, stores a post whose ask_id is null; at POST
// /comments/{id}/direct-replies, at each version, an issue's comment and a document's comment are
// refused 400 COMMENT_NOT_DIRECT. Each refusal stores no row. A create that took a reply_to of any
// comment stores the post the issue comment's row names; one that stored the body's ask_id fails the
// ask_id row.
func TestADirectPostNamesNoOwnedItem(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDirectPostRig(t)
	issueComment := testserver.PostID(t, rig.AnsweredComment(t, "/api/v1/issues/"+rig.Issue+"/comments", map[string]any{"body": apitest.DirectText("An issue's comment")}))
	document := testserver.CreateProjectDocument(t, rig.Handler, "REL", "Owned notes", "# Owned notes\n").ID
	documentComment := testserver.PostID(t, rig.AnsweredComment(t, "/api/v1/artifacts/"+document+"/comments", map[string]any{"body": apitest.DirectText("A document's comment")}))
	otherConversation := rig.Post(t, apitest.StrangerSession, apitest.DirectText("A post of T's direct conversation"))
	ask := apitest.CreateAnswerListAsk(t, rig.Handler, rig.Issue, "Which store keeps the drafts?").ID
	const create = "/api/v2/agents/" + apitest.DirectSession + "/comments"
	for _, row := range []struct{ what, replyTo string }{
		{"an issue's comment", issueComment},
		{"a document's comment", documentComment},
		{"a post of another session's direct conversation", otherConversation},
	} {
		t.Run("reply_to "+row.what, func(t *testing.T) {
			text := apitest.DirectText("A direct post answering " + row.what)
			before := directPostCount(t, rig)
			response := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, create,
				map[string]any{"body": text, "delivery": "steer", "reply_to": row.replyTo}, "alice")
			apitest.RequireDirectRefusal(t, "a direct post whose reply_to names "+row.what, response, http.StatusBadRequest, "INVALID_COMMENT", text)
			if after := directPostCount(t, rig); after != before {
				t.Errorf("the refused direct post stored rows: %s, then %s", before, after)
			}
		})
	}
	t.Run("ask_id", func(t *testing.T) {
		response := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, create,
			map[string]any{"body": apitest.DirectText("A direct post carrying an ask's id"), "delivery": "steer", "ask_id": ask}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("a direct post carrying ask_id: status=%d body=%s, want 201", response.Code, response.Body.String())
		}
		post := testserver.PostID(t, response)
		testserver.AwaitIntentsSettled(t, rig.Database, post)
		var stored *string
		if err := rig.Database.Pool.QueryRow(context.Background(), `select ask_id::text from comments where id = $1`, post).Scan(&stored); err != nil {
			t.Fatalf("read the stored ask_id of %s: %v", post, err)
		}
		if stored != nil {
			t.Errorf("the direct post %s is stored with ask_id %s, the body's ask; want none", post, *stored)
		}
	})
	for _, version := range []string{"v1", "v2"} {
		for _, row := range []struct{ what, id string }{
			{"an issue's comment", issueComment},
			{"a document's comment", documentComment},
		} {
			t.Run(version+" direct-replies to "+row.what, func(t *testing.T) {
				before := directPostCount(t, rig)
				response := apitest.BearerRequest(t, rig.Handler, http.MethodPost, "/api/"+version+"/comments/"+row.id+"/direct-replies",
					map[string]any{"actor": apitest.SessionActorOf(apitest.DirectSession), "attempt": 1, "body": "An answer."})
				apitest.RequireDirectRefusal(t, "an answer at direct-replies to "+row.what, response, http.StatusBadRequest, "COMMENT_NOT_DIRECT", "")
				if after := directPostCount(t, rig); after != before {
					t.Errorf("the refused answer stored rows: %s, then %s", before, after)
				}
			})
		}
	}
}

type sightReader struct {
	name string
	read func(t *testing.T, path string) *httptest.ResponseRecorder
}

type directPostRead struct{ path, holds, notFound string }

func directPostReads(post, text, reply, replyText string) []directPostRead {
	return []directPostRead{
		{"/api/v1/comments/" + post, text, "NOT_FOUND"},
		{"/api/v1/comments/" + post + "/blocks", "", "NOT_FOUND"},
		{"/api/v1/comments/" + post + "/history", "", "NOT_FOUND"},
		{"/api/v2/comments/" + post, text, "COMMENT_NOT_FOUND"},
		{"/api/v2/comments/" + post + "/body", text, "COMMENT_NOT_FOUND"},
		{"/api/v2/comments/" + post + "/corrections", "", "COMMENT_NOT_FOUND"},
		{"/api/v2/comments/" + post + "/followers", "", "COMMENT_NOT_FOUND"},
		{"/api/v1/comments/" + reply, replyText, "NOT_FOUND"},
		{"/api/v2/comments/" + reply, replyText, "COMMENT_NOT_FOUND"},
		{"/api/v1/comments/" + post[:13], text, "NOT_FOUND"},
		{"/api/v2/comments/" + post[:13], text, "COMMENT_NOT_FOUND"},
		{"/api/v1/messages/" + post, text, "NOT_FOUND"},
		{"/api/v1/messages/" + post + "/blocks", "", "NOT_FOUND"},
		{"/api/v1/messages/" + post + "/history", "", "NOT_FOUND"},
		{"/api/v2/messages/" + post, text, "MESSAGE_NOT_FOUND"},
		{"/api/v2/messages/" + post + "/corrections", "", "MESSAGE_NOT_FOUND"},
		{"/api/v1/messages/" + reply, replyText, "NOT_FOUND"},
		{"/api/v2/messages/" + reply, replyText, "MESSAGE_NOT_FOUND"},
		{"/api/v1/messages/" + post[:13], text, "NOT_FOUND"},
		{"/api/v2/messages/" + post[:13], text, "MESSAGE_NOT_FOUND"},
	}
}

func requireDirectPostReads(t *testing.T, reader sightReader, reads []directPostRead, want apitest.DirectAnswer, secrets ...string) {
	t.Helper()
	for _, read := range reads {
		expected := want
		if want.Status == http.StatusNotFound {
			expected.Code = read.notFound
		}
		response := reader.read(t, read.path)
		if !expected.Holds(response) {
			t.Errorf("GET %s as %s: status=%d body=%s, want %d %s", read.path, reader.name, response.Code, response.Body.String(), expected.Status, expected.Code)
		}
		if response.Code >= 400 {
			for _, secret := range secrets {
				if strings.Contains(response.Body.String(), secret) {
					t.Errorf("GET %s as %s: the refusal holds the conversation's text: %s", read.path, reader.name, response.Body.String())
				}
			}
		}
		if response.Code == http.StatusOK && read.holds != "" && !strings.Contains(response.Body.String(), read.holds) {
			t.Errorf("GET %s as %s: the read answers 200 without the post's text: %s", read.path, reader.name, response.Body.String())
		}
	}
}

func requireReferenceRead(t *testing.T, reader sightReader, reference string, resolves bool) {
	t.Helper()
	want := http.StatusNotFound
	if resolves {
		want = http.StatusOK
	}
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/references?" + url.Values{"to": {reference}}.Encode()
		if response := reader.read(t, path); response.Code != want {
			t.Errorf("GET %s as %s: status=%d body=%s, want %d", path, reader.name, response.Code, response.Body.String(), want)
		}
	}
	member := "/api/v1/references?" + url.Values{"to": {reference}}.Encode()
	path := "/api/v2/reference-reads?" + url.Values{"read": {member}}.Encode()
	response := reader.read(t, path)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s as %s: status=%d body=%s, want 200", path, reader.name, response.Code, response.Body.String())
	}
	var page struct {
		Items []graph.ReferenceReadForTest `json:"items"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil {
		t.Fatalf("decode the read of several records: %v: %s", err, response.Body.String())
	}
	if len(page.Items) != 1 || page.Items[0].Status != want {
		t.Errorf("GET %s as %s answers the member %+v, want one member of status %d", path, reader.name, page.Items, want)
	}
}

func requireNoReferenceTarget(t *testing.T, reader sightReader, references ...string) {
	t.Helper()
	targeted := url.Values{"ref": references}.Encode()
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/reference-targets?" + targeted
		response := reader.read(t, path)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s as %s: status=%d body=%s, want 200", path, reader.name, response.Code, response.Body.String())
		}
		var answer struct {
			Targets []struct {
				Gone bool   `json:"gone"`
				Name string `json:"name"`
			} `json:"targets"`
			Items []struct {
				Gone bool   `json:"gone"`
				Name string `json:"name"`
			} `json:"items"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
			t.Fatalf("decode GET %s: %v", path, err)
		}
		targets := answer.Targets
		if version == "v2" {
			targets = answer.Items
		}
		if len(targets) != len(references) {
			t.Fatalf("GET %s as %s answers %d targets, want one for each ref: %+v", path, reader.name, len(targets), targets)
		}
		for _, target := range targets {
			if !target.Gone || strings.TrimSpace(target.Name) != "" {
				t.Errorf("GET %s as %s names the direct post %+v, want it gone", path, reader.name, targets)
			}
		}
	}
}

func frozenMessagePartiesSQL(idExpr string) string {
	return `(select message_node.parties from graph_nodes message_node
		where message_node.kind = 'message' and message_node.id = ` + idExpr + `)::text[]`
}

func frozenMessageClause(alias, viewerParam string) string {
	return `coalesce((case when ` + alias + `.issue_key is not null then ` + access.IssueProjectClause(alias+`.issue_key`, viewerParam) + `
		else ` + access.PartyClause(frozenMessagePartiesSQL(alias+`.id::text`), viewerParam) + ` end), false)`
}

// TestTheSessionRuleReadsADirectPostPastTheSightGate: every read of a direct post to S first
// passes main's sight rule for its conversation held as a message (access.PartyClause over the
// parties its root row gives, access.CommentPartiesSQL), then the session rule. A direct post to
// S is read by id (v1 GET /comments/{id}, its blocks and its history; v2 GET /comments/{id}, its
// body, its corrections and its followers; the thread read by its reply's id), through the
// id-prefix answer (GET /comments/{prefix} at each version), and by reference (v1 and v2 GET
// /references, and v2 GET /reference-reads naming the v1 read).
//
// (a) With no private project: S, W (a session that wrote in the conversation), S's successor the
// listener confirms and a person read it by id and through the id-prefix answer, S and the
// successor also as the shared agent token names them, and the person also through a token of theirs
// that holds the person scope, one that proves T among them; T is refused 403 THREAD_FORBIDDEN and a
// credential without the person scope that names no session, a person's own among them, 400
// SESSION_REQUIRED, and bob's credential that names S, which alice's token proved, 403
// ACTOR_SESSION_MISMATCH where alice's is taken, each refusal holding none of the conversation's
// text. By reference it resolves
// for the person and those tokens, S, W and the successor, and for neither T nor a credential
// without the person scope that proves no session. Where a prefix S's post shares with another post
// is ambiguous, the answer names the post's first line to the same readers, and not to T, nor to the
// successor while the listener cannot answer, whose 409 then lists the post with its line left out;
// T that names S in its session parameter is 403 ACTOR_SESSION_MISMATCH. A prefix that a post of the
// conversation shares with an ordinary comment of an issue is ambiguous in the same way, and names
// the comment's first line to every reader. No read by the person scope asks the listener.
//
// (b) With a private project, in c-direct-post's fixture: the session pairs are filled, S is tied
// to alice alone, S acted in the private project, which alice owns, and main's message rule admits
// alice and refuses bob for a message between the same parties (the precheck). S and alice's
// person scope read the post by id, through the id-prefix answer and by reference; bob's person
// scope, W, the successor, T, the shared agent token and alice's tokens, which list no private
// project, each get the route's not-found answer, as main's gate gives each of them for the message;
// W reads by id the one answer that it wrote, with nothing of the post it answered.
// A prefix that a post of the conversation shares with an ordinary comment of an issue is ambiguous
// to S, to alice's person scope and to W, whose answer that post is, and to each of the others it is
// the ordinary comment's alone, with nothing of the post.
// In the same fixture a direct post to S whose node
// has the base's shape (no project and no parties) is read, before the comment pass restates it,
// by S and alice by id, by its reply's id, through the id-prefix answer and by reference.
//
// In both, GET /reference-targets at each version names the post gone to every reader.
//
// Controls: the gate reading a direct post by access.ItemOwnerClause answers S 404 in (b); the
// person scope passing every direct post answers bob 200 in (b); a session credential passing the
// gate answers W and the successor 200 in (b); a reference rule that drops the confirmed successor
// refuses the successor by reference in (a), and one that knows the person scope on a browser alone
// refuses alice's tokens; a prefix read that drops the credential leaves the line out for them; one
// that passes every direct post by the private project's rule lists the post beside the ordinary
// comment to bob in (b), which a prefix of the post alone does not show, since the gate then refuses
// its whole id; the rule over the parties the node stores refuses S the base-shaped post in (b).
func TestTheSessionRuleReadsADirectPostPastTheSightGate(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDirectPostRig(t)
	ctx := context.Background()
	const writer = "s-delta"
	text := apitest.DirectText("A direct post past the sight gate")
	post := rig.Post(t, apitest.DirectSession, text)
	rig.Listener.NameSuccessors(apitest.DirectSession, apitest.ReadAsBeforeSuccessors{Successors: []string{writer}})
	replyText := apitest.DirectText("W answers while the listener names it S's successor")
	answered := apitest.BearerRequest(t, rig.Handler, http.MethodPost, "/api/v1/comments/"+post+"/direct-replies",
		map[string]any{"actor": apitest.SessionActorOf(writer), "attempt": 1, "body": replyText})
	if answered.Code != http.StatusCreated {
		t.Fatalf("W's answer in the conversation: status=%d body=%s, want 201", answered.Code, answered.Body.String())
	}
	reply := apitest.DecodeBody[model.Comment](t, answered).ID
	named := ciphertoken.Caller{Person: apitest.BrokerTestPerson, ProjectScope: cipheroauth.ProjectScopeNamed, Projects: []string{apitest.BrokerTestProject}}.Principal()
	rig.Listener.NameSuccessors(apitest.DirectSession, apitest.ReadAsBeforeSuccessors{Successors: []string{apitest.SuccessorSession}, Principal: named})

	byToken := func(session string) func(t *testing.T, path string) *httptest.ResponseRecorder {
		return func(t *testing.T, path string) *httptest.ResponseRecorder {
			return rig.AsSession(t, rig.SessionToken(session, false), http.MethodGet, path, nil)
		}
	}
	bySharedToken := func(session string) func(t *testing.T, path string) *httptest.ResponseRecorder {
		return func(t *testing.T, path string) *httptest.ResponseRecorder {
			if session != "" {
				path += "?session=" + session
			}
			return apitest.BearerRequest(t, rig.Handler, http.MethodGet, path, nil)
		}
	}
	byBrowser := func(login string) func(t *testing.T, path string) *httptest.ResponseRecorder {
		return func(t *testing.T, path string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, login)
		}
	}
	byPersonalToken := func(name string, scopes []string) func(t *testing.T, path string) *httptest.ResponseRecorder {
		token := apitest.MintPersonalToken(t, rig.Handler, "alice", name, scopes).Token
		return func(t *testing.T, path string) *httptest.ResponseRecorder {
			return apitest.BearerTokenRequest(t, rig.Handler, http.MethodGet, path, token, nil)
		}
	}
	const agentToken = "a-person-scoped-token-that-proves-t"
	agentAnswer := apitest.PersonScopedTokenAnswer(rig.Caller.Jkt)
	agentAnswer.Session = apitest.StrangerSession
	rig.Broker.Says(agentToken, agentAnswer)
	alice := sightReader{"alice's person scope", byBrowser("alice")}
	bob := sightReader{"bob's person scope", byBrowser("bob")}
	s := sightReader{"S by its own token", byToken(apitest.DirectSession)}
	sShared := sightReader{"S as the shared agent token names it", bySharedToken(apitest.DirectSession)}
	w := sightReader{"W, a session that wrote in the conversation, by its own token", byToken(writer)}
	successor := sightReader{"S's successor the listener confirms by its own token", byToken(apitest.SuccessorSession)}
	successorShared := sightReader{"S's successor the listener confirms as the shared agent token names it", bySharedToken(apitest.SuccessorSession)}
	outside := sightReader{"T by its own token", byToken(apitest.StrangerSession)}
	outsideShared := sightReader{"T as the shared agent token names it", bySharedToken(apitest.StrangerSession)}
	shared := sightReader{"a credential without the person scope that names no session", bySharedToken("")}
	aliceToken := sightReader{"alice's personal token that holds the person scope", byPersonalToken("direct-post-person", nil)}
	aliceAgent := sightReader{"alice's person-scoped token that proves T", func(t *testing.T, path string) *httptest.ResponseRecorder {
		return rig.AsSession(t, agentToken, http.MethodGet, path, nil)
	}}
	unscoped := sightReader{"alice's personal token without the person scope", byPersonalToken("direct-post-settings", []string{model.ScopeSettings})}
	namingS := func(login string) func(t *testing.T, path string) *httptest.ResponseRecorder {
		token := apitest.MintPersonalToken(t, rig.Handler, login, "direct-post-naming-s", []string{model.ScopeSettings}).Token
		return func(t *testing.T, path string) *httptest.ResponseRecorder {
			return apitest.BearerTokenRequest(t, rig.Handler, http.MethodGet, path+"?session="+apitest.DirectSession, token, nil)
		}
	}
	aliceAsS := sightReader{"alice's personal token without the person scope that names S, her session", namingS("alice")}
	bobAsS := sightReader{"bob's personal token without the person scope that names S, alice's session", namingS("bob")}
	referenceReaders := []sightReader{alice, bob, aliceToken, aliceAgent, unscoped, s, w, successor, outside, shared}

	reads := directPostReads(post, text, reply, replyText)
	reference := "dispatch://" + rig.Issue + "/comment/" + post
	targeted := []string{reference, "dispatch://" + rig.Issue + "/comment/" + post[:13]}
	ok := apitest.DirectAnswer{Status: http.StatusOK, Code: ""}
	notFound := apitest.DirectAnswer{Status: http.StatusNotFound, Code: ""}

	mixed := reply[:13]
	ordinary, ordinaryText := mixed+"-4000-8000-000000000000", apitest.DirectText("An ordinary comment on the issue")
	apitest.SeedExec(t, rig.Database, "write an ordinary comment whose id starts as W's answer's",
		`insert into comments (id, issue_key, author, body) values ($1, $2, '{"kind":"user","id":"alice"}', $3)`,
		ordinary, rig.Issue, ordinaryText)
	requireMixedPrefixLists := func(t *testing.T, reader sightReader, named bool) {
		t.Helper()
		for _, version := range []string{"v1", "v2"} {
			path := "/api/" + version + "/comments/" + mixed
			response := reader.read(t, path)
			if response.Code != http.StatusConflict || apitest.RefusalCode(response.Body.Bytes()) != "ID_AMBIGUOUS" {
				t.Errorf("GET %s as %s: status=%d body=%s, want 409 ID_AMBIGUOUS", path, reader.name, response.Code, response.Body.String())
				continue
			}
			lines := map[string]bool{}
			for _, candidate := range apitest.DecodeBody[core.AmbiguousIDErrorForTest](t, response).Candidates {
				lines[candidate.ID] = candidate.FirstLine != ""
			}
			if want := map[string]bool{ordinary: true, reply: named}; !maps.Equal(lines, want) {
				t.Errorf("GET %s as %s lists %v (true with a first line), want %v", path, reader.name, lines, want)
			}
			if !named && strings.Contains(response.Body.String(), replyText) {
				t.Errorf("GET %s as %s: the refusal holds the conversation's text: %s", path, reader.name, response.Body.String())
			}
		}
	}
	requireMixedPrefixIsOrdinary := func(t *testing.T, reader sightReader) {
		t.Helper()
		for _, version := range []string{"v1", "v2"} {
			path := "/api/" + version + "/comments/" + mixed
			response := reader.read(t, path)
			body := response.Body.String()
			if response.Code != http.StatusOK || !strings.Contains(body, ordinary) || !strings.Contains(body, ordinaryText) {
				t.Errorf("GET %s as %s: status=%d body=%s, want 200 the ordinary comment %s", path, reader.name, response.Code, body, ordinary)
			}
			if strings.Contains(body, reply) || strings.Contains(body, replyText) {
				t.Errorf("GET %s as %s names the direct post %s: %s", path, reader.name, reply, body)
			}
		}
	}

	t.Run("(a) with no private project", func(t *testing.T) {
		for _, row := range []struct {
			reader sightReader
			want   apitest.DirectAnswer
		}{
			{bob, ok},
			{aliceToken, ok},
			{aliceAgent, ok},
			{unscoped, apitest.DirectAnswer{Status: http.StatusBadRequest, Code: "SESSION_REQUIRED"}},
			{s, ok},
			{sShared, ok},
			{w, ok},
			{successor, ok},
			{successorShared, ok},
			{outside, apitest.DirectAnswer{Status: http.StatusForbidden, Code: "THREAD_FORBIDDEN"}},
			{outsideShared, apitest.DirectAnswer{Status: http.StatusForbidden, Code: "THREAD_FORBIDDEN"}},
			{shared, apitest.DirectAnswer{Status: http.StatusBadRequest, Code: "SESSION_REQUIRED"}},
			{aliceAsS, ok},
			{bobAsS, apitest.DirectAnswer{Status: http.StatusForbidden, Code: "ACTOR_SESSION_MISMATCH"}},
		} {
			t.Run("by id/"+row.reader.name, func(t *testing.T) {
				requireDirectPostReads(t, row.reader, reads, row.want, text, replyText)
			})
		}
		for _, row := range []struct {
			reader   sightReader
			resolves bool
		}{
			{bob, true}, {aliceToken, true}, {aliceAgent, true}, {s, true}, {w, true}, {successor, true},
			{outside, false}, {shared, false}, {unscoped, false},
		} {
			t.Run("by reference/"+row.reader.name, func(t *testing.T) {
				requireReferenceRead(t, row.reader, reference, row.resolves)
			})
		}
		t.Run("by reference while the listener cannot answer/"+aliceAgent.name, func(t *testing.T) {
			rig.Listener.NameSuccessors(apitest.DirectSession, apitest.ReadAsBeforeSuccessors{Unavailable: true})
			defer rig.Listener.NameSuccessors(apitest.DirectSession, apitest.ReadAsBeforeSuccessors{Successors: []string{apitest.SuccessorSession}, Principal: named})
			requireReferenceRead(t, aliceAgent, reference, true)
		})
		t.Run("an ambiguous id-prefix answer", func(t *testing.T) {
			digits := "0000"
			if post[9:13] == digits {
				digits = "ffff"
			}
			twin := post[:8] + "-" + digits + "-4000-8000-000000000000"
			if _, err := rig.Database.Pool.Exec(ctx, `
				insert into comments (id, direct_session_id, author, body) values ($1, $2, '{"kind":"user","id":"alice"}', $3)`,
				twin, apitest.DirectSession, apitest.DirectText("Another direct post to S")); err != nil {
				t.Fatalf("write the post %s beside %s: %v", twin, post, err)
			}
			for _, row := range []struct {
				reader sightReader
				down   bool
				named  bool
			}{
				{s, false, true}, {w, false, true}, {successor, false, true}, {outside, false, false}, {successor, true, false},
				{aliceToken, false, true}, {aliceAgent, true, true}, {unscoped, false, false},
			} {
				path := "/api/v1/comments/" + post[:8]
				if row.down {
					rig.Listener.NameSuccessors(apitest.DirectSession, apitest.ReadAsBeforeSuccessors{Unavailable: true})
				}
				response := row.reader.read(t, path)
				if row.down {
					rig.Listener.NameSuccessors(apitest.DirectSession, apitest.ReadAsBeforeSuccessors{Successors: []string{apitest.SuccessorSession}, Principal: named})
				}
				if response.Code != http.StatusConflict || apitest.RefusalCode(response.Body.Bytes()) != "ID_AMBIGUOUS" {
					t.Fatalf("GET %s as %s: status=%d body=%s, want 409 ID_AMBIGUOUS", path, row.reader.name, response.Code, response.Body.String())
				}
				var answer struct {
					Candidates []refs.Candidate `json:"candidates"`
				}
				if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
					t.Fatalf("decode GET %s: %v", path, err)
				}
				listed := false
				for _, candidate := range answer.Candidates {
					if candidate.ID != post {
						continue
					}
					listed = true
					if named := candidate.FirstLine != ""; named != row.named {
						t.Errorf("GET %s as %s lists the post with the first line %q, want it named: %t", path, row.reader.name, candidate.FirstLine, row.named)
					}
				}
				if !listed {
					t.Errorf("GET %s as %s lists %+v, want the post %s among them", path, row.reader.name, answer.Candidates, post)
				}
			}
			for _, version := range []string{"v1", "v2"} {
				path := "/api/" + version + "/comments/" + post[:8] + "?session=" + apitest.DirectSession
				apitest.RequireDirectRefusal(t, "GET "+path+" by T's own token", outside.read(t, path), http.StatusForbidden, "ACTOR_SESSION_MISMATCH", text)
			}
		})
		for _, row := range []struct {
			reader sightReader
			down   bool
			named  bool
		}{
			{s, false, true}, {sShared, false, true}, {w, false, true}, {successor, false, true}, {successorShared, false, true},
			{alice, true, true}, {aliceToken, true, true}, {aliceAgent, true, true},
			{outside, false, false}, {outsideShared, false, false}, {unscoped, false, false}, {shared, false, false}, {successor, true, false},
		} {
			name := "a prefix an ordinary comment shares/" + row.reader.name
			if row.down {
				name += ", while the listener cannot answer"
			}
			t.Run(name, func(t *testing.T) {
				if row.down {
					rig.Listener.NameSuccessors(apitest.DirectSession, apitest.ReadAsBeforeSuccessors{Unavailable: true})
					defer rig.Listener.NameSuccessors(apitest.DirectSession, apitest.ReadAsBeforeSuccessors{Successors: []string{apitest.SuccessorSession}, Principal: named})
				}
				requireMixedPrefixLists(t, row.reader, row.named)
			})
		}
		for _, version := range []string{"v1", "v2"} {
			path := "/api/" + version + "/comments/" + mixed + "?session=" + apitest.DirectSession
			apitest.RequireDirectRefusal(t, "GET "+path+" by T's own token", outside.read(t, path), http.StatusForbidden, "ACTOR_SESSION_MISMATCH", replyText)
		}
		for _, reader := range referenceReaders {
			t.Run("reference-targets/"+reader.name, func(t *testing.T) {
				requireNoReferenceTarget(t, reader, targeted...)
			})
		}
	})

	private := rig.PrivateConversations(t)
	var root []byte
	if err := rig.Database.Pool.QueryRow(ctx, `select author from comments where id = $1`, post).Scan(&root); err != nil {
		t.Fatalf("read the post's author: %v", err)
	}
	var author model.Actor
	if err := json.Unmarshal(root, &author); err != nil {
		t.Fatalf("decode the post's author: %v", err)
	}
	parties := graphstore.ThreadParties(author, new(graphstore.PartySession(apitest.DirectSession)))
	message := uuid.NewString()
	if err := pgx.BeginFunc(ctx, rig.Database.Pool, func(tx pgx.Tx) error {
		return graphstore.Write(ctx, tx, []graphstore.Node{graphseedtest.MessageNode(message, "", parties, author, time.Now())}, nil)
	}); err != nil {
		t.Fatalf("write the node of a message between %q: %v", parties, err)
	}
	for _, row := range []struct {
		login  string
		admits bool
	}{
		{"alice", true}, {"bob", false},
	} {
		viewer, err := access.Resolve(ctx, rig.Database.Pool, model.BrowserActor(row.login))
		if err != nil {
			t.Fatalf("resolve %s: %v", row.login, err)
		}
		var admits bool
		if err := rig.Database.Pool.QueryRow(ctx, `select `+frozenMessageClause("m", "$2")+` from (values ($1::uuid, null::text)) as m (id, issue_key)`,
			message, access.VisibilityArgument(viewer)).Scan(&admits); err != nil {
			t.Fatalf("read main's message rule for %s: %v", row.login, err)
		}
		if admits != row.admits {
			t.Fatalf("precheck: main's message rule admits %s to a message between %q: %t, want %t", row.login, parties, admits, row.admits)
		}
	}
	base, baseText, baseReply, baseReplyText := rig.BaseShapedPost(t)
	baseReference := "dispatch://" + rig.Issue + "/comment/" + base

	t.Run("(b) with a private project", func(t *testing.T) {
		t.Run("the gate holds the private project's comment", func(t *testing.T) {
			for _, reader := range []sightReader{bob, shared} {
				apitest.RequireDirectRefusal(t, reader.name+" reading the private project's comment", reader.read(t, "/api/v2/comments/"+private), http.StatusNotFound, "COMMENT_NOT_FOUND", "")
			}
		})
		for _, row := range []struct {
			reader    sightReader
			reads     bool
			reference bool
		}{
			{s, true, true},
			{alice, true, true},
			{bob, false, true},
			{aliceToken, false, true},
			{aliceAgent, false, true},
			{unscoped, false, true},
			{w, false, true},
			{successor, false, true},
			{outside, false, true},
			{shared, false, true},
			{sShared, false, false},
			{successorShared, false, false},
			{outsideShared, false, false},
		} {
			want := notFound
			if row.reads {
				want = ok
			}
			wrote := row.reader.name == w.name
			t.Run("by id/"+row.reader.name, func(t *testing.T) {
				others := slices.Clone(reads)
				if wrote {
					others = slices.DeleteFunc(others, func(read directPostRead) bool { return strings.HasSuffix(read.path, "/comments/"+reply) })
					for _, version := range []string{"v1", "v2"} {
						path := "/api/" + version + "/comments/" + reply
						if response := row.reader.read(t, path); response.Code != http.StatusOK || !strings.Contains(response.Body.String(), replyText) || strings.Contains(response.Body.String(), text) {
							t.Errorf("GET %s as %s: status=%d body=%s, want 200 with its own answer and none of the post's text", path, row.reader.name, response.Code, response.Body.String())
						}
					}
				}
				requireDirectPostReads(t, row.reader, others, want, text, replyText)
			})
			t.Run("by a prefix an ordinary comment shares/"+row.reader.name, func(t *testing.T) {
				if row.reads || wrote {
					requireMixedPrefixLists(t, row.reader, true)
					return
				}
				requireMixedPrefixIsOrdinary(t, row.reader)
			})
			if row.reference {
				t.Run("by reference/"+row.reader.name, func(t *testing.T) {
					requireReferenceRead(t, row.reader, reference, row.reads)
				})
			}
		}
		for _, reader := range []sightReader{s, alice} {
			t.Run("the base-shaped post/"+reader.name, func(t *testing.T) {
				requireDirectPostReads(t, reader, directPostReads(base, baseText, baseReply, baseReplyText), ok)
				requireReferenceRead(t, reader, baseReference, true)
			})
		}
		testserver.RequireBaseShapedNode(t, rig, base)
		for _, reader := range referenceReaders {
			t.Run("reference-targets/"+reader.name, func(t *testing.T) {
				requireNoReferenceTarget(t, reader, append(targeted, baseReference, "dispatch://"+rig.Issue+"/comment/"+base[:13])...)
			})
		}
	})
}
