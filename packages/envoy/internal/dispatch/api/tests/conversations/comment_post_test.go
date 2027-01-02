//go:build testhooks

package conversations_test

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const commentsAddress = "/api/v2/comments"

type postedComments struct {
	handler         http.Handler
	served          *api.ServerForTest
	database        *store.Store
	issue, document string
}

func newPostedComments(t *testing.T) postedComments {
	t.Helper()
	listener, _ := apitest.NewBroadcastListener(t, apitest.BroadcastSessions, func(w http.ResponseWriter, r *http.Request) bool {
		asked := r.Method == http.MethodGet && r.URL.Path == "/v1/interests/"
		if asked {
			_, _ = w.Write([]byte("[]"))
		}
		return asked
	})
	served, database, _, server := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		EnvoyURL: listener.URL, Relay: true, Clock: clocktest.Held(), Register: apptest.RegisterModules,
	})
	api.ServerDepsForTest(server).ResolveWriteDestinations = func(ctx context.Context, envoy func() context.Context, ids []int64) ([]model.WriteEventDestinations, error) {
		return outbox.SelectWriteDestinations(ctx, envoy, outbox.Deps{Store: database}, ids)
	}
	return postedComments{
		handler: served, served: server, database: database,
		issue:    apitest.CreateInteractionIssue(t, served, "TEST", "Comments at one address", "before").Key,
		document: testserver.CreateProjectDocument(t, served, "TEST", "notes.md", "# Notes\n\nTen words stand here.\n").ID,
	}
}

func (f postedComments) send(t *testing.T, body map[string]any, key string) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.KeyedRequest(t, f.handler, http.MethodPost, commentsAddress, body, "alice", key)
}

func (f postedComments) posted(t *testing.T, what string, body map[string]any) map[string]any {
	t.Helper()
	return apitest.DecodeBody[map[string]any](t, apitest.WantStatus(t, what, f.send(t, body, uuid.NewString()), http.StatusCreated))
}

func (f postedComments) id(t *testing.T, body map[string]any) string {
	t.Helper()
	return f.posted(t, "a comment", body)["id"].(string)
}

func (f postedComments) question(t *testing.T) string {
	t.Helper()
	return testserver.CreatedID(t, apitest.DispatchRequest(t, f.handler, http.MethodPost, "/api/v2/issues/"+f.issue+"/asks",
		map[string]any{"question": "Which colour?", "options": []map[string]any{{"label": "Green"}, {"label": "Blue"}}}, "alice"))
}

func rowsOfPosts(t *testing.T, database *store.Store) string {
	t.Helper()
	var held string
	if err := database.Pool.QueryRow(context.Background(), `
		select concat_ws(' ', (select count(*) from comments), (select count(*) from events where type = 'comment.created'),
			(select count(*) from comment_mentions), (select count(*) from comment_deliveries))
	`).Scan(&held); err != nil {
		t.Fatalf("count what the posts wrote: %v", err)
	}
	return held
}

type refusedPost struct {
	what   string
	body   map[string]any
	code   apicode.Code
	member string
}

func (f postedComments) requireRefused(t *testing.T, rows []refusedPost) {
	t.Helper()
	for _, row := range rows {
		before := rowsOfPosts(t, f.database)
		response := f.send(t, row.body, "")
		if code, text := testserver.RefusalOf(t, response); response.Code != row.code.Status() || code != row.code.Name() {
			t.Errorf("%s: %d %s %q, want %d %s", row.what, response.Code, code, text, row.code.Status(), row.code.Name())
		}
		if after := rowsOfPosts(t, f.database); after != before {
			t.Errorf("%s: the refused post moved the rows from %s to %s", row.what, before, after)
		}
		answer := apitest.DecodeBody[map[string]any](t, response)
		if text, _ := answer["error"].(string); answer["input"] != row.member && !strings.Contains(text, row.member) {
			t.Errorf("%s: the refusal %v names no %s", row.what, answer, row.member)
		}
	}
}

func with(body map[string]any, members ...any) map[string]any {
	whole := maps.Clone(body)
	for at := 0; at < len(members); at += 2 {
		whole[members[at].(string)] = members[at+1]
	}
	return whole
}

func wantMembers(t *testing.T, what string, answer, want map[string]any) {
	t.Helper()
	for name, value := range want {
		if got, held := answer[name]; !held || got != value {
			t.Errorf("%s has %s %v (held %v), want %v", what, name, got, held, value)
		}
	}
}

func (f postedComments) wantUrgency(t *testing.T, what string, answer map[string]any, want string) {
	t.Helper()
	var kept *string
	if err := f.database.Pool.QueryRow(context.Background(), `select urgency from comment_deliveries where comment_id = $1`, answer["id"]).Scan(&kept); err != nil {
		t.Fatalf("read the urgency of %s: %v", what, err)
	}
	if kept == nil || *kept != want {
		t.Errorf("%s has not kept the urgency %s for its send", what, want)
	}
}

func wantOneDelivery(t *testing.T, what string, answer map[string]any, agent string) {
	t.Helper()
	deliveries, _ := answer["deliveries"].([]any)
	if len(deliveries) != 1 {
		t.Errorf("%s has the deliveries %v, want the one to %s", what, answer["deliveries"], agent)
		return
	}
	delivery := deliveries[0].(map[string]any)
	attempts, _ := delivery["attempts"].([]any)
	if delivery["id"] != answer["id"].(string)+":session:"+agent || delivery["target"] != "session:"+agent || len(attempts) != 1 {
		t.Errorf("%s has the delivery %v, want the first try to %s under the comment's id", what, delivery, agent)
		return
	}
	if first := attempts[0].(map[string]any); first["delivery"] != "steer" || first["attempt"] != float64(1) {
		t.Errorf("%s has the try %v, want the first one, a steer", what, first)
	}
}

func wantWriteRecipients(t *testing.T, what string, answer map[string]any, agents ...string) {
	t.Helper()
	recipients, _ := answer["write_recipients"].(map[string]any)
	items, _ := recipients["items"].([]any)
	var reached []string
	for _, item := range items {
		if one := item.(map[string]any); one["kind"] == "session" {
			reached = append(reached, one["id"].(string))
		}
	}
	if events, _ := recipients["event_ids"].([]any); recipients["known"] != true || len(events) != 1 || !slices.Equal(reached, agents) {
		t.Errorf("%s has the recipients %v, want %v by one known event", what, answer["write_recipients"], agents)
	}
}

func membersOf(answer map[string]any) []string { return slices.Sorted(maps.Keys(answer)) }

var membersOfAComment = []string{
	"anchor", "answers", "artifact_id", "ask_id", "author", "body", "created_at", "deleted_at", "deleted_by", "deliveries",
	"edited_at", "id", "issue_key", "mentions", "reply_block", "reply_to", "resolved_at", "resolved_by", "state", "suggestion", "turn", "words_revision",
}

func TestACommentIsPostedToAnIssue(t *testing.T) {
	t.Parallel()
	f := newPostedComments(t)
	answer := f.posted(t, "the comment", map[string]any{
		"issue": f.issue, "body": "Look here.", "mentions": []map[string]any{{"target": "session:planner"}}, "delivery": "steer", "urgency": "high",
	})
	wantMembers(t, "the comment", answer, map[string]any{
		"issue_key": f.issue, "artifact_id": nil, "ask_id": nil, "reply_to": nil, "body": "Look here.",
		"state": "open", "resolved_by": nil, "edited_at": nil, "deleted_at": nil, "words_revision": "1",
	})
	wantOneDelivery(t, "the comment", answer, "planner")
	f.wantUrgency(t, "the comment", answer, "high")
	wantWriteRecipients(t, "the comment", answer, "planner")
	beside := []string{"write_recipients", "advice", "ask_waiting_on", "people", "joined_thread", "under"}
	if got := slices.DeleteFunc(membersOf(answer), func(name string) bool { return slices.Contains(beside, name) }); !slices.Equal(got, membersOfAComment) {
		t.Errorf("the comment has the members\n%v\nwant\n%v", got, membersOfAComment)
	}

	reply := f.posted(t, "the reply", map[string]any{"reply_to": answer["id"], "body": "I did.", "reply_to_block": "b1"})
	wantMembers(t, "the reply", reply, map[string]any{"issue_key": f.issue, "reply_to": answer["id"], "answers": answer["id"], "state": nil})
	if block, _ := reply["reply_block"].(map[string]any); block == nil {
		t.Errorf("the reply has the block %v, want the one that it names", reply["reply_block"])
	}
	wantMembers(t, "the answer to the reply", f.posted(t, "the answer to the reply", map[string]any{"reply_to": reply["id"], "body": "Good."}),
		map[string]any{"issue_key": f.issue, "reply_to": answer["id"], "answers": reply["id"]})
	question := f.question(t)
	under := f.posted(t, "under the question", map[string]any{"ask": question, "body": "Green, I think."})
	wantMembers(t, "the comment under the question", under, map[string]any{"issue_key": f.issue, "ask_id": question, "state": nil, "ask_waiting_on": "agent"})
	wantMembers(t, "the reply under the question", f.posted(t, "a reply under the question", map[string]any{"reply_to": under["id"], "body": "Or blue."}),
		map[string]any{"issue_key": f.issue, "ask_id": question, "answers": under["id"]})
}

func TestACommentIsPostedToADocument(t *testing.T) {
	t.Parallel()
	f := newPostedComments(t)
	answer := f.posted(t, "the comment", map[string]any{
		"artifact": f.document, "body": "Why ten?", "anchor": map[string]any{"artifact": f.document, "quote": "Ten words"},
	})
	wantMembers(t, "the comment", answer, map[string]any{
		"issue_key": nil, "artifact_id": f.document, "body": "Why ten?", "state": "open", "words_revision": "1",
	})
	if anchor, _ := answer["anchor"].(map[string]any); anchor["quote"] != "Ten words" {
		t.Errorf("the comment has the anchor %v, want the quoted words", answer["anchor"])
	}
	if deliveries, held := answer["deliveries"].([]any); !held || len(deliveries) != 0 {
		t.Errorf("the comment has the deliveries %v, want an empty list", answer["deliveries"])
	}
	wantMembers(t, "the reply", f.posted(t, "the reply", map[string]any{"reply_to": answer["id"], "body": "It was nine."}),
		map[string]any{"issue_key": nil, "artifact_id": f.document, "reply_to": answer["id"]})
	suggested := f.posted(t, "the suggestion", map[string]any{
		"artifact": f.document, "anchor": map[string]any{"artifact": f.document, "quote": "stand"}, "suggestion": map[string]any{"replace_with": "stood"},
	})
	if suggestion, _ := suggested["suggestion"].(map[string]any); suggestion["replace_with"] != "stood" {
		t.Errorf("the suggestion is %v, want the text that it proposes", suggested["suggestion"])
	}
}

func TestATextIsPostedToAnAgent(t *testing.T) {
	t.Parallel()
	f := newPostedComments(t)
	answer := f.posted(t, "the text", map[string]any{"agent": "planner", "body": "Stop.", "delivery": "steer", "urgency": "high"})
	wantMembers(t, "the text", answer, map[string]any{
		"issue_key": nil, "artifact_id": nil, "direct_session_id": "planner", "body": "Stop.", "state": nil, "words_revision": "1",
	})
	wantOneDelivery(t, "the text", answer, "planner")
	f.wantUrgency(t, "the text", answer, "high")
	wantMembers(t, "the next text", f.posted(t, "the next text", map[string]any{"body": "Go on.", "reply_to": answer["id"]}),
		map[string]any{"direct_session_id": "planner", "reply_to": answer["id"], "answers": answer["id"]})
}

// TestEachKindOfPostAnswersWithItsDeliveries sends what a session's plugin writes, with the session as its actor, and what the page writes
// for a person. None of them asks for the deliveries, and each answer has them: an empty list where the post is sent to nobody.
func TestEachKindOfPostAnswersWithItsDeliveries(t *testing.T) {
	t.Parallel()
	f := newPostedComments(t)
	planner := apitest.SessionActorOf("planner")
	remark := f.id(t, map[string]any{"issue": f.issue, "body": "A comment."})
	text := f.id(t, map[string]any{"agent": "planner", "body": "Are you there?", "delivery": "btw"})
	for _, row := range []struct {
		what, target string
		body         map[string]any
	}{
		{"a session's comment on an issue", "", map[string]any{"issue": f.issue, "body": "Done.", "actor": planner}},
		{"a session's comment under a question", "", map[string]any{"ask": f.question(t), "body": "Green.", "actor": planner}},
		{"a session's reply that names a session", "session:tester", map[string]any{
			"reply_to": remark, "body": "Look here.", "mentions": []map[string]any{{"target": "session:tester"}}, "delivery": "steer", "actor": planner,
		}},
		{"a person's text to an agent", "session:planner", map[string]any{"agent": "planner", "body": "Stop.", "delivery": "steer"}},
		{"a person's reply in an agent's conversation", "session:planner", map[string]any{"reply_to": text, "body": "Go on.", "delivery": "steer"}},
	} {
		var response *httptest.ResponseRecorder
		if row.body["actor"] != nil {
			response = apitest.BearerRequest(t, f.handler, http.MethodPost, commentsAddress, row.body)
		} else {
			response = f.send(t, row.body, "")
		}
		answer := apitest.DecodeBody[map[string]any](t, apitest.WantStatus(t, row.what, response, http.StatusCreated))
		if agent, sent := strings.CutPrefix(row.target, "session:"); sent {
			wantOneDelivery(t, row.what, answer, agent)
			if got := membersOf(answer["deliveries"].([]any)[0].(map[string]any)); !slices.Equal(got, []string{"attempts", "id", "target"}) {
				t.Errorf("%s has a delivery with the members %v, want id, target and attempts", row.what, got)
			}
			continue
		}
		if deliveries, held := answer["deliveries"].([]any); !held || len(deliveries) != 0 {
			t.Errorf("%s has the deliveries %v, want an empty list", row.what, answer["deliveries"])
		}
	}
}

// TestASessionsTokenWritesToAnAgentUnderItsPersonsScopeAlone sends the broker token of a session, as dispatch proxy does.
func TestASessionsTokenWritesToAnAgentUnderItsPersonsScopeAlone(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDirectPostRig(t)
	const ofThePerson = "a session's token under its person's scope"
	answer := apitest.PersonScopedTokenAnswer(rig.Caller.Jkt)
	answer.Session = apitest.DirectSession
	rig.Broker.Says(ofThePerson, answer)
	text := map[string]any{"agent": apitest.StrangerSession, "body": "Stop.", "delivery": "steer"}

	written := apitest.DecodeBody[map[string]any](t, apitest.WantStatus(t, "under the person's scope",
		rig.AsSession(t, ofThePerson, http.MethodPost, commentsAddress, text), http.StatusCreated))
	wantMembers(t, "the text", written, map[string]any{"direct_session_id": apitest.StrangerSession, "body": "Stop."})
	author, _ := written["author"].(map[string]any)
	act, _ := author["act"].(map[string]any)
	if author["kind"] != "user" || author["id"] != apitest.BrokerTestPerson || act["session"] != apitest.DirectSession {
		t.Errorf("the author is %v, want %s through the session %s", author, apitest.BrokerTestPerson, apitest.DirectSession)
	}

	for what, body := range map[string]map[string]any{"a text": text, "a reply": {"reply_to": written["id"], "body": "Go on."}} {
		before := rowsOfPosts(t, rig.Database)
		refused := rig.AsSession(t, rig.SessionToken(apitest.DirectSession, false), http.MethodPost, commentsAddress, body)
		if code, said := testserver.RefusalOf(t, refused); refused.Code != http.StatusForbidden || code != apicode.OAuthScopeRequired.Name() {
			t.Errorf("%s under the scope of one project: %d %s %q, want 403 %s", what, refused.Code, code, said, apicode.OAuthScopeRequired.Name())
		}
		if after := rowsOfPosts(t, rig.Database); after != before {
			t.Errorf("%s: the refused text moved the rows from %s to %s", what, before, after)
		}
	}
}

func (f postedComments) repeated(t *testing.T, body map[string]any, key string, first map[string]any) map[string]any {
	t.Helper()
	response := apitest.WantStatus(t, "the repeat", f.send(t, body, key), http.StatusCreated)
	again := apitest.DecodeBody[map[string]any](t, response)
	if !apitest.Replayed(response) || again["id"] != first["id"] {
		t.Errorf("the repeat answers %v (replayed %v), want the text %v again", again["id"], apitest.Replayed(response), first["id"])
	}
	return again
}

func (f postedComments) requireWrittenOnce(t *testing.T, body map[string]any, between func(id string)) map[string]any {
	t.Helper()
	key := uuid.NewString()
	first := apitest.DecodeBody[map[string]any](t, apitest.WantStatus(t, "the post", f.send(t, body, key), http.StatusCreated))
	if between != nil {
		between(first["id"].(string))
	}
	before := rowsOfPosts(t, f.database)
	again := f.repeated(t, body, key, first)
	if got, want := membersOf(again), membersOf(first); !slices.Equal(got, want) {
		t.Errorf("the repeat has the members\n%v\nand the post had\n%v", got, want)
	}
	if after := rowsOfPosts(t, f.database); after != before {
		t.Errorf("the repeat moved the rows from %s to %s", before, after)
	}
	reused := f.send(t, with(body, "body", "Look there."), key)
	if code, _ := testserver.RefusalOf(t, reused); reused.Code != http.StatusUnprocessableEntity || code != contracts.IdempotencyKeyReused {
		t.Errorf("the key with another body answers %d %s, want 422 %s", reused.Code, reused.Body, contracts.IdempotencyKeyReused)
	}
	second := f.posted(t, "the post under another key", body)
	if second["id"] == first["id"] || rowsOfPosts(t, f.database) == before {
		t.Errorf("the post under another key answers %v, want a text of its own beside %v", second["id"], first["id"])
	}
	return again
}

func TestAPostIsWrittenOnceUnderItsKey(t *testing.T) {
	t.Parallel()
	for target, body := range map[string]func(t *testing.T, f postedComments) map[string]any{
		"issue":    func(_ *testing.T, f postedComments) map[string]any { return map[string]any{"issue": f.issue} },
		"artifact": func(_ *testing.T, f postedComments) map[string]any { return map[string]any{"artifact": f.document} },
		"agent":    func(*testing.T, postedComments) map[string]any { return map[string]any{"agent": "planner"} },
		"reply_to": func(t *testing.T, f postedComments) map[string]any {
			return map[string]any{"reply_to": f.id(t, map[string]any{"issue": f.issue, "body": "A comment."})}
		},
		"ask": func(t *testing.T, f postedComments) map[string]any { return map[string]any{"ask": f.question(t)} },
	} {
		t.Run(target, func(t *testing.T) {
			t.Parallel()
			f := newPostedComments(t)
			post := with(body(t, f), "body", "Look here.")
			if target == "agent" {
				f.requireWrittenOnce(t, post, nil)
				return
			}
			again := f.requireWrittenOnce(t, post, func(id string) {
				apitest.WantStatus(t, "an edit", apitest.DispatchRequest(t, f.handler, http.MethodPatch, commentsAddress+"/"+id,
					map[string]any{"body": "Look again."}, "alice"), http.StatusOK)
			})
			wantMembers(t, "the repeat after an edit", again, map[string]any{"body": "Look again.", "words_revision": "2"})
		})
	}
}

func TestARepeatNamesItsRecipientsWhereTheKeptAnswerHasNone(t *testing.T) {
	t.Parallel()
	f := newPostedComments(t)
	key, post := uuid.NewString(), map[string]any{"issue": f.issue, "body": "Look here.", "mentions": []map[string]any{{"target": "session:planner"}}, "delivery": "steer"}
	first := apitest.DecodeBody[map[string]any](t, apitest.WantStatus(t, "the post", f.send(t, post, key), http.StatusCreated))
	kept := maps.Clone(first)
	delete(kept, "write_recipients")
	encoded, err := json.Marshal(kept)
	if err != nil {
		t.Fatal(err)
	}
	apitest.SeedExec(t, f.database, "keep the answer without its recipients", `update request_keys set response = $2 where idempotency_key = $1`, key, encoded)
	again := apitest.DecodeBody[map[string]any](t, apitest.WantStatus(t, "the repeat", f.send(t, post, key), http.StatusCreated))
	wantMembers(t, "the repeat", again, map[string]any{"id": first["id"]})
	wantWriteRecipients(t, "the repeat", again, "planner")
}

func TestARepeatAnswersACommentThatWasDeletedSince(t *testing.T) {
	t.Parallel()
	f := newPostedComments(t)
	key, post := uuid.NewString(), map[string]any{"issue": f.issue, "body": "Never mind."}
	id := apitest.DecodeBody[map[string]any](t, apitest.WantStatus(t, "the post", f.send(t, post, key), http.StatusCreated))["id"].(string)
	apitest.DeleteThreadComment(t, f.handler, id, "alice")
	before := rowsOfPosts(t, f.database)
	again := apitest.DecodeBody[map[string]any](t, apitest.WantStatus(t, "the repeat", f.send(t, post, key), http.StatusCreated))
	wantMembers(t, "the repeat", again, map[string]any{"id": id, "body": ""})
	if again["deleted_at"] == nil {
		t.Error("the repeat answers a comment that is not deleted")
	}
	if after := rowsOfPosts(t, f.database); after != before {
		t.Errorf("the repeat moved the rows from %s to %s", before, after)
	}
}

func TestARepeatToAnAgentTellsNothingOnceItsWriterLostTheAgent(t *testing.T) {
	t.Parallel()
	f := newAgentRoutesFixture(t)
	api.ServerDepsForTest(f.Rig.Served).ResolveWriteDestinations = func(ctx context.Context, envoy func() context.Context, ids []int64) ([]model.WriteEventDestinations, error) {
		return outbox.SelectWriteDestinations(ctx, envoy, outbox.Deps{Store: f.Rig.Database}, ids)
	}
	send := func(agent, login string) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.WantStatus(t, login+"'s text to "+agent, f.post(t, commentsAddress, login, keyFor("one-address", login, agent),
			map[string]any{"agent": agent, "body": "Are you there?", "delivery": "btw"}), http.StatusCreated)
	}
	again := func(agent, login string) *httptest.ResponseRecorder {
		t.Helper()
		repeated := send(agent, login)
		if !apitest.Replayed(repeated) {
			t.Fatalf("%s's repeat to %s is no replay: %v", login, agent, repeated.Header())
		}
		return repeated
	}
	const sent = `"envelope_id":"envelope-1"`
	private, unknown := send(privateAgent, apitest.SightOutsider), send(unknownAgent, apitest.SightOutsider)
	requireAnswersAsUnknown(t, "the first text", private, unknown)
	before := send(publicAgent, apitest.SightOutsider)
	if !strings.Contains(before.Body.String(), sent) {
		t.Fatalf("the text to an agent that its writer sees answers %s, want its envelope", before.Body)
	}
	send(publicAgent, apitest.SightControl)
	var written []string
	for _, answer := range []*httptest.ResponseRecorder{private, unknown, before} {
		written = append(written, apitest.DecodeBody[struct {
			ID string `json:"id"`
		}](t, answer).ID)
	}
	testserver.AwaitIntentsSettled(t, f.Rig.Database, written...)
	requireAnswersAsUnknown(t, "the repeated text", again(privateAgent, apitest.SightOutsider), again(unknownAgent, apitest.SightOutsider))

	apitest.SeedExec(t, f.Rig.Database, "place the public agent in the private project",
		`insert into session_projects (session_id, project_key) values ($1, $2)`, publicAgent, apitest.SightHidden)
	requireAnswersAsUnknown(t, "the text repeated after the agent turned private", again(publicAgent, apitest.SightOutsider), again(unknownAgent, apitest.SightOutsider))
	if member := again(publicAgent, apitest.SightControl).Body.String(); !strings.Contains(member, sent) {
		t.Errorf("the repeat of somebody who still sees the agent answers %s, want its envelope", member)
	}
}

// TestAPostNamesExactlyOneTarget sends none of the five members, each of them without a value, and each two of them together.
func TestAPostNamesExactlyOneTarget(t *testing.T) {
	t.Parallel()
	f := newPostedComments(t)
	names := []string{"issue", "artifact", "agent", "reply_to", "ask"}
	targets := map[string]any{
		"issue": f.issue, "artifact": f.document, "agent": "planner", "ask": f.question(t),
		"reply_to": f.id(t, map[string]any{"issue": f.issue, "body": "A comment."}),
	}
	rows := []refusedPost{{"no target", map[string]any{"body": "A comment."}, apicode.InvalidInput, "issue"}}
	missing := map[string]apicode.Code{
		"issue": apicode.IssueNotFound, "artifact": apicode.ArtifactNotFound, "agent": apicode.InvalidInput, "reply_to": apicode.CommentNotFound, "ask": apicode.AskNotFound,
	}
	says := map[string]string{"issue": "issue", "artifact": "artifact", "agent": "agent", "reply_to": "no comment", "ask": "ask"}
	for at, name := range names {
		one := map[string]any{name: targets[name], "body": "A comment."}
		rows = append(rows,
			refusedPost{name + " of null", with(one, name, nil), apicode.InvalidInput, "issue"},
			refusedPost{name + " of no text", with(one, name, ""), missing[name], says[name]})
		for _, second := range names[at+1:] {
			rows = append(rows, refusedPost{name + " and " + second, with(one, second, targets[second]), apicode.InvalidInput, second})
		}
	}
	if len(rows) != 21 {
		t.Fatalf("%d requests, want 21", len(rows))
	}
	f.requireRefused(t, rows)
}

func TestAReplyIsRefused(t *testing.T) {
	t.Parallel()
	f := newPostedComments(t)
	question := f.question(t)
	rows := []refusedPost{
		{"a malformed comment", map[string]any{"reply_to": "not-an-id", "body": "A reply."}, apicode.CommentNotFound, "no comment"},
		{"a comment that is not there", map[string]any{"reply_to": uuid.NewString(), "body": "A reply."}, apicode.CommentNotFound, "no comment"},
		{"a malformed question", map[string]any{"ask": "not-an-id", "body": "A reply."}, apicode.AskNotFound, "ask"},
		{"a question that is not there", map[string]any{"ask": uuid.NewString(), "body": "A reply."}, apicode.AskNotFound, "ask"},
		{"a part that the question does not have", map[string]any{"ask": question, "body": "A reply.", "reply_to_block": "b9"}, apicode.BlockNotFound, "reply_to_block"},
		{"a turn that is none", map[string]any{"ask": question, "body": "A reply.", "turn": "nobody"}, apicode.InvalidInput, "turn"},
	}
	for where, body := range map[string]map[string]any{
		"an issue": {"issue": f.issue, "body": "A comment."}, "a document": {"artifact": f.document, "body": "A comment."}, "an agent": {"agent": "planner", "body": "A comment."},
	} {
		standing, deleted := f.id(t, body), f.id(t, body)
		apitest.SeedExec(t, f.database, "delete the comment", `update comments set deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}' where id = $1`, deleted)
		here := map[string]any{"reply_to": standing, "body": "A reply."}
		rows = append(rows,
			refusedPost{"a deleted comment of " + where, with(here, "reply_to", deleted), apicode.CommentDeleted, "reply_to"},
			refusedPost{"a block that the comment of " + where + " does not have", with(here, "reply_to_block", "b9"), apicode.BlockNotFound, "reply_to_block"},
			refusedPost{"an answer to a delivery to " + where, with(here, "attempt", 1), apicode.InvalidInput, "attempt"},
			refusedPost{"an empty reply to " + where, with(here, "body", " \n"), apicode.InvalidInput, "body"},
			refusedPost{"a reply with a mark to " + where, with(here, "anchor", map[string]any{"artifact": f.document, "quote": "Ten words"}), apicode.InvalidInput, "anchor"},
		)
	}
	f.requireRefused(t, rows)
}

// TestAReplyInAThreadThatStandsElsewhereIsRefusedAndRunsAgain answers a comment whose thread begins on another issue, which the write
// alone finds. The refusal is not kept under the request's key.
func TestAReplyInAThreadThatStandsElsewhereIsRefusedAndRunsAgain(t *testing.T) {
	t.Parallel()
	f := newPostedComments(t)
	first := f.id(t, map[string]any{"issue": f.issue, "body": "Look here."})
	answered := f.id(t, map[string]any{"reply_to": first, "body": "I did."})
	elsewhere := apitest.CreateIssue(t, f.handler, map[string]any{"project": "TEST", "title": "Where the thread begins"}, "alice").Key
	move := func(issue string) {
		t.Helper()
		apitest.SeedExec(t, f.database, "move the first comment of the thread", `update comments set issue_key = $2 where id = $1`, first, issue)
	}
	reply, key := map[string]any{"reply_to": answered, "body": "Good."}, uuid.NewString()
	move(elsewhere)
	for who, response := range map[string]*httptest.ResponseRecorder{
		"a person":  f.send(t, reply, key),
		"a session": apitest.BearerRequest(t, f.handler, http.MethodPost, commentsAddress, with(reply, "actor", apitest.SessionActorOf("planner"))),
	} {
		if code, text := testserver.RefusalOf(t, response); response.Code != http.StatusNotFound || code != apicode.CommentNotFound.Name() {
			t.Errorf("the reply of %s: %d %s %q, want %s", who, response.Code, code, text, apicode.CommentNotFound.Name())
		}
	}
	move(f.issue)
	wantMembers(t, "the same request once the thread is back",
		apitest.DecodeBody[map[string]any](t, apitest.WantStatus(t, "the same request", f.send(t, reply, key), http.StatusCreated)),
		map[string]any{"issue_key": f.issue, "reply_to": first, "answers": answered})
}

func tooManyTargets() []map[string]any {
	mentions := make([]map[string]any, contracts.MaxCommentMentions+1)
	for index := range mentions {
		mentions[index] = map[string]any{"target": "session:agent-" + strconv.Itoa(index)}
	}
	return mentions
}

func TestAPostToAnIssueOrADocumentIsRefused(t *testing.T) {
	t.Parallel()
	for _, target := range []string{"issue", "artifact"} {
		t.Run(target, func(t *testing.T) {
			t.Parallel()
			f := newPostedComments(t)
			here := map[string]any{"issue": f.issue, "body": "A comment."}
			if target == "artifact" {
				here = map[string]any{"artifact": f.document, "body": "A comment."}
			}
			f.requireRefused(t, []refusedPost{
				{"a try that is null", with(here, "attempt", nil), apicode.InvalidInput, "POST /api/v2/deliveries/{id}/replies"},
				{"an empty text", with(here, "body", " \n"), apicode.InvalidInput, "body"},
				{"no text", map[string]any{target: here[target]}, apicode.InvalidInput, "body"},
				{"a receiver that is none", with(here, "mentions", []map[string]any{{"target": "nobody"}}), apicode.InvalidInput, "mention"},
				{"a receiver named twice", with(here, "mentions", []map[string]any{{"target": "session:planner"}, {"target": "session:planner"}}), apicode.InvalidInput, "mentions"},
				{"too many receivers", with(here, "mentions", tooManyTargets()), apicode.CapExceeded, "mentions"},
				{"an urgency for nobody", with(here, "urgency", "high"), apicode.InvalidInput, "urgency"},
				{"a condition of a text to an agent", with(here, "connected_only", true), apicode.InvalidInput, "connected_only"},
				{"a block of no text", with(here, "reply_to_block", "b1"), apicode.InvalidInput, "reply_to_block"},
				{"a turn without a question", with(here, "turn", "human"), apicode.InvalidInput, "turn"},
				{"a text past its bound", with(here, "body", strings.Repeat("a", contracts.DispatchBlockUnits+1)), apicode.CapExceeded, "body"},
				{"a question in the text", with(here, "body", apitest.TheDecisionBlock), apicode.InvalidInput, "body"},
				{"a mark that names no words", with(here, "anchor", map[string]any{"artifact": f.document}), apicode.InvalidInput, "anchor"},
				{"a reader that no comment has", with(here, "visibility", "nobody"), apicode.InvalidInput, "visibility"},
			})
		})
	}
}

func TestATextToAnAgentIsRefused(t *testing.T) {
	t.Parallel()
	f := newPostedComments(t)
	here := map[string]any{"agent": "planner", "body": "A text.", "delivery": "steer"}
	f.requireRefused(t, []refusedPost{
		{"a try that is null", with(here, "attempt", nil), apicode.InvalidInput, "POST /api/v2/deliveries/{id}/replies"},
		{"an empty text", with(here, "body", " \n"), apicode.InvalidInput, "body"},
		{"a receiver beside the agent", with(here, "mentions", []map[string]any{{"target": "session:tester"}}), apicode.InvalidInput, "mentions"},
		{"a delivery that is none", with(here, "delivery", "later"), apicode.InvalidInput, "delivery"},
		{"an urgency that is none", with(here, "urgency", "soon"), apicode.InvalidInput, "urgency"},
		{"a mark", with(here, "anchor", map[string]any{"artifact": f.document, "quote": "Ten words"}), apicode.InvalidInput, "anchor"},
		{"a suggestion", with(here, "suggestion", map[string]any{"replace_with": "ten"}), apicode.InvalidInput, "suggestion"},
		{"a turn", with(here, "turn", "human"), apicode.InvalidInput, "turn"},
		{"a place in a tree", with(here, "under", "dispatch://"+f.issue), apicode.InvalidInput, "under"},
		{"a reader", with(here, "visibility", "author"), apicode.InvalidInput, "visibility"},
	})
}

func TestAClosedIssueTakesACommentAndNoSuggestion(t *testing.T) {
	t.Parallel()
	f := newPostedComments(t)
	artifact := testserver.CreateIssueDocument(t, f.handler, f.issue, "plan.md", "# Plan\n\nTen words stand here.\n")
	apitest.WantStatus(t, "close the issue", apitest.DispatchRequest(t, f.handler, http.MethodPatch, "/api/v2/issues/"+f.issue, map[string]any{"status": "done"}, "alice"), http.StatusOK)
	f.posted(t, "a comment on a closed issue", map[string]any{"issue": f.issue, "body": "Why?"})
	f.requireRefused(t, []refusedPost{{"a suggestion on a closed issue", map[string]any{
		"issue": f.issue, "anchor": map[string]any{"artifact": artifact.ID, "quote": "Ten words"}, "suggestion": map[string]any{"replace_with": "Nine words"},
	}, apicode.IssueClosed, "closed"}})
}

func TestACommentOnWordsOfADocumentThatCannotBeReadIsRefused(t *testing.T) {
	t.Parallel()
	f := newPostedComments(t)
	for what, fault := range map[string]struct {
		put  func(ctx context.Context, database *store.Store, document string) error
		code apicode.Code
	}{
		"a block pointer that breaks a rule": {docs.AppendTaskWithNoRoleForTest, apicode.DocSchema},
		"a block outside the schema":         {docs.OutsideSchemaCorruptionsForTest[0].Corrupt, apicode.DocSchema},
		"a block of a newer build":           {docs.AppendUnknownElementForTest, apicode.DocNewerContent},
	} {
		document := testserver.CreateProjectDocument(t, f.handler, "TEST", uuid.NewString()+".md", "# Notes\n\nTen words stand here.\n").ID
		if err := api.ServerDepsForTest(f.served).Docs.Evict(t.Context(), document); err != nil {
			t.Fatalf("close the room of the document with %s: %v", what, err)
		}
		if err := fault.put(t.Context(), f.database, document); err != nil {
			t.Fatalf("put %s: %v", what, err)
		}
		f.requireRefused(t, []refusedPost{{what, map[string]any{
			"artifact": document, "body": "Why ten?", "anchor": map[string]any{"artifact": document, "quote": "Ten words"},
		}, fault.code, "document"}})
		f.posted(t, "a comment on the whole document with "+what, map[string]any{"artifact": document, "body": "This cannot be read."})
	}
}
