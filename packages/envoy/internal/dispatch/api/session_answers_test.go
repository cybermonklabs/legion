package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/session"
	envoystore "github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The session whose list each test reads, and another session beside it.
const (
	answersSession = "session-answers"
	answersOther   = "session-other"
)

// answersFixture is a server with one issue, an Envoy listener that holds both sessions live (so
// targeted messages, broadcasts and mentions are delivered and recorded sent), and the store and
// document service the outbox runs on. The outbox runs beside the server, as cmd/dispatch runs
// it: it relays the delivery intents the writes commit and publishes their events, and every S1
// case waits for what it published (publishOutbox), so published_destinations is what the
// publisher recorded.
type answersFixture struct {
	handler  http.Handler
	database *store.Store
	deps     Deps
	// served is the server Register mounted, whose Background.RelayIntent the fixture's outbox
	// relays each delivery intent through (dispatch://INFRA-7343), as cmd/dispatch wires it.
	served *server
	issue  string
	title  string
}

func newAnswersFixture(t *testing.T) *answersFixture {
	t.Helper()
	return newAnswersFixtureWith(t, nil, nil)
}

// newAnswersFixtureOn is newAnswersFixture on a server whose clock (testServerOptions.clock) is c,
// for a test that reads a moment the server takes from its clock; a nil c is the real clock. Its
// listener runs intercepts first on every request (newBroadcastListener), for a test that answers
// some request itself.
func newAnswersFixtureOn(t *testing.T, c clock.Clock, intercepts ...func(http.ResponseWriter, *http.Request) bool) *answersFixture {
	t.Helper()
	return newAnswersFixtureWith(t, c, nil, intercepts...)
}

// newAnswersFixtureThrough is newAnswersFixture whose outbox hands every envelope it publishes to
// publisher, for a test that reads what each topic was handed: that outbox is the one outbox of
// the fixture's database, since a second would stand by while it holds the publisher hold
// (testServerOptions.outboxPublisher). A nil publisher is a recorder of its own that nothing
// reads.
func newAnswersFixtureThrough(t *testing.T, publisher outbox.Publisher) *answersFixture {
	t.Helper()
	return newAnswersFixtureWith(t, nil, publisher)
}

// newAnswersFixtureWith is the fixture the three build: a server on clock c with the outbox
// beside it relaying its delivery intents and publishing through publisher, whose listener runs
// intercepts first on every request.
func newAnswersFixtureWith(t *testing.T, c clock.Clock, publisher outbox.Publisher, intercepts ...func(http.ResponseWriter, *http.Request) bool) *answersFixture {
	t.Helper()
	listener, _ := newBroadcastListener(t, `[
		{"session_id":"`+answersSession+`","title":"Answers","capabilities":["aside","btw","steer"],"last_seen":200},
		{"session_id":"`+answersOther+`","title":"Other","capabilities":["aside","btw","steer"],"last_seen":100}
	]`, intercepts...)
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{
		envoyURL: listener.URL, clock: c, outboxPublisher: publisher, relay: true,
	})
	const title = "Session answers"
	issue := createInteractionIssue(t, handler, "ANS", title, "The issue's spec.")
	return &answersFixture{handler: handler, database: database, deps: deps, served: served, issue: issue.Key, title: title}
}

func answersActor(session string) map[string]any {
	return map[string]any{"kind": "session", "id": session}
}

// write posts body to target as actor, a session id or a person's login ("alice", "bob"), and
// returns the created row's id.
func (f *answersFixture) write(t *testing.T, method, target string, body map[string]any, actor string) string {
	t.Helper()
	var response *httptest.ResponseRecorder
	if strings.HasPrefix(actor, "session-") {
		body["actor"] = answersActor(actor)
		response = sessionRequest(t, f.handler, method, target, body)
	} else {
		response = dispatchRequest(t, f.handler, method, target, body, actor)
	}
	if response.Code != http.StatusCreated && response.Code != http.StatusOK {
		t.Fatalf("%s %s as %s: status=%d body=%s", method, target, actor, response.Code, response.Body.String())
	}
	return decodeBody[struct {
		ID string `json:"id"`
	}](t, response).ID
}

// ask opens a question on the fixture's issue as session and returns its id.
func (f *answersFixture) ask(t *testing.T, session, question string) string {
	t.Helper()
	return f.write(t, http.MethodPost, "/api/v1/issues/"+f.issue+"/asks", map[string]any{
		"question": question,
		"options":  []map[string]string{{"label": "Postgres"}, {"label": "SQLite"}},
	}, session)
}

// answer answers ask as alice, replacing the answer at replaces when it is set.
func (f *answersFixture) answer(t *testing.T, askID string, selected []string, text string, replaces *time.Time) model.Ask {
	t.Helper()
	body := map[string]any{"selected": selected, "text": text}
	if replaces != nil {
		body["expected_answer_at"] = replaces.UTC().Format(time.RFC3339Nano)
	}
	response := dispatchRequest(t, f.handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer", body, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("answer ask %s: status=%d body=%s", askID, response.Code, response.Body.String())
	}
	return decodeBody[model.Ask](t, response)
}

// decline declines ask as alice, with note when it is set, and answers the ask as the decline left
// it: its resolution holds the time the list places the item at.
func (f *answersFixture) decline(t *testing.T, askID string, note *string) model.Ask {
	t.Helper()
	body := map[string]any{}
	if note != nil {
		body["note"] = *note
	}
	response := dispatchRequest(t, f.handler, http.MethodPost, "/api/v1/asks/"+askID+"/decline", body, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("decline ask %s: status=%d body=%s", askID, response.Code, response.Body.String())
	}
	return decodeBody[model.Ask](t, response)
}

// comment posts a comment on the fixture's issue as actor and returns its id.
func (f *answersFixture) comment(t *testing.T, body map[string]any, actor string) string {
	t.Helper()
	id := f.write(t, http.MethodPost, "/api/v1/issues/"+f.issue+"/comments", body, actor)
	// A comment's mentions are sent after its answer (the outbox's relay): wait until none is pending, so
	// what a test reads of them is their outcome.
	if _, mentions := body["mentions"]; mentions {
		settledCommentDeliveries(t, f.database, id)
	}
	return id
}

// message posts a message on the fixture's issue as actor and returns its id. A message to a
// target is delivered by the relay after the create has answered (dispatch://INFRA-7343), so it
// waits for that delivery to settle: what a session's list holds of a message is its delivery.
func (f *answersFixture) message(t *testing.T, body map[string]any, actor string) string {
	t.Helper()
	id := f.write(t, http.MethodPost, "/api/v1/issues/"+f.issue+"/messages", body, actor)
	if _, targeted := body["target"]; targeted {
		awaitIntentsSettled(t, f.database, id)
	}
	return id
}

// direct posts a direct message to session as actor and returns its id, once the relay has
// settled its delivery, as message does for a message to a target.
func (f *answersFixture) direct(t *testing.T, session string, body map[string]any, actor string) string {
	t.Helper()
	id := f.write(t, http.MethodPost, "/api/v1/agents/"+session+"/messages", body, actor)
	awaitIntentsSettled(t, f.database, id)
	return id
}

// route sets the fixture issue's route.
func (f *answersFixture) route(t *testing.T, route string) {
	t.Helper()
	if response := dispatchRequest(t, f.handler, http.MethodPatch, "/api/v1/issues/"+f.issue, map[string]any{"route": route}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("route %s to %s: status=%d body=%s", f.issue, route, response.Code, response.Body.String())
	}
}

// follow puts session among ask's followers (PUT) or takes it out of them (DELETE), as session
// itself.
func (f *answersFixture) follow(t *testing.T, method, askID, session string) {
	t.Helper()
	response := sessionRequest(t, f.handler, method, "/api/v1/asks/"+askID+"/followers/"+session, map[string]any{
		"actor": answersActor(session),
	})
	if response.Code != http.StatusNoContent {
		t.Fatalf("%s %s as a follower of ask %s: status=%d body=%s", method, session, askID, response.Code, response.Body.String())
	}
}

// credit writes a version of the fixture issue's spec as actor, a session's actor body
// (answersActor, or claimActorBody to stamp the session's title), through the document edit route,
// so the issue's primary document credits that session (artifact_versions.authors): a person's
// comment on the issue, while it has no route and no claim, then reaches the session on its own
// topic (the outbox's addPrimaryDocumentAuthors).
func (f *answersFixture) credit(t *testing.T, actor map[string]any) {
	t.Helper()
	session := actor["id"].(string)
	response := sessionRequest(t, f.handler, http.MethodPost, "/api/v1/issues/"+f.issue+"/artifacts/spec/edits", map[string]any{
		"ops":     []map[string]string{{"op": "insert", "after": "end", "markdown": "A line " + session + " wrote."}},
		"summary": session + "'s line",
		"actor":   actor,
	})
	if response.Code != http.StatusOK {
		t.Fatalf("%s writes a version of %s's spec: status=%d body=%s", session, f.issue, response.Code, response.Body.String())
	}
}

// unclaimedRoles is the role reader the fixture's outbox resolves a role route through: no role
// is claimed here, so such a destination counts as reached with nothing sent and the role's topic
// is what the publisher records (outbox's roleForward). An outbox with no reader at all leaves
// every role route pending, which would leave a routed event unpublished.
type unclaimedRoles struct{ roles.Windows }

func (unclaimedRoles) RoleClaim(context.Context, string) (envoystore.RoleClaim, error) {
	return envoystore.RoleClaim{}, nil
}

// Holder is read only for a claimed role, so here it answers that no record stands.
func (unclaimedRoles) Holder(context.Context, string) (session.SessionEntry, error) {
	return session.SessionEntry{}, natsgo.ErrKeyNotFound
}

func (unclaimedRoles) LastSeen(string) int64 { return 0 }

// publishOutbox waits until the outbox running beside the server has published every event that
// can carry a person's words to a session, so each one's published_destinations holds every
// topic the publisher reached. The wait is the shared one (testwait.Until), whose one bound is
// the test's give-up.
func (f *answersFixture) publishOutbox(t *testing.T) {
	t.Helper()
	testwait.Until(t, "the outbox to publish every event that can carry a person's words to a session (those still unpublished)", func() (int, bool) {
		var unpublished int
		if err := f.database.Pool.QueryRow(context.Background(), `
			select count(*) from events
			where published_at is null
			  and type in ('ask.answered', 'comment.created', 'message.created', 'message.answered',
			               'ask.resolved')
		`).Scan(&unpublished); err != nil {
			t.Fatalf("count unpublished events: %v", err)
		}
		return unpublished, unpublished == 0
	})
}

// publishOutboxItself runs an outbox of its own until publishOutbox's wait is answered, for a
// test whose server has no relay beside it (newAsOfRig): it relays that server's
// delivery intents too, as cmd/dispatch wires Deps.Intents, and it stops before the test reads,
// so an event written after it stays unpublished. Its wait for that outbox to stop is the
// shared wait's (testwait.Receive).
func (f *answersFixture) publishOutboxItself(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		outbox.New(outbox.Deps{
			Store: f.database, Publisher: acceptingPublisher{}, Broker: f.deps.Events,
			Listen:     f.database.Pool.Listener,
			RoleClaims: unclaimedRoles{}, Sessions: unclaimedRoles{},
			Intents: f.served.background().RelayIntent,
		}).Run(ctx)
	}()
	defer func() {
		cancel()
		testwait.Receive(t, "the outbox to stop once cancelled", stopped)
	}()
	f.publishOutbox(t)
}

// destinations is the published_destinations of the one eventType event about id.
func (f *answersFixture) destinations(t *testing.T, eventType, id string) []string {
	t.Helper()
	var topics []string
	if err := f.database.Pool.QueryRow(context.Background(), `
		select published_destinations from events where type = $1 and payload->>'id' = $2
	`, eventType, id).Scan(&topics); err != nil {
		t.Fatalf("read %s destinations for %s: %v", eventType, id, err)
	}
	return topics
}

// sentCommentDelivery says whether a mention of comment was delivered to session.
func (f *answersFixture) sentCommentDelivery(t *testing.T, commentID, session string) bool {
	t.Helper()
	var sent bool
	if err := f.database.Pool.QueryRow(context.Background(), `
		select exists (select 1 from comment_deliveries where comment_id = $1 and session_id = $2 and state = 'sent')
	`, commentID, session).Scan(&sent); err != nil {
		t.Fatalf("read comment %s deliveries: %v", commentID, err)
	}
	return sent
}

// setCommentDelivery sets the state of every delivery of comment's mention to session, and of the
// delivery intent each of them was sent under: an attempt and its intent are written together
// (Decision 1), and what the outbox decides a session's copy by is the intent
// (dispatch://INFRA-7343, D4).
func (f *answersFixture) setCommentDelivery(t *testing.T, commentID, session, state string) {
	t.Helper()
	if _, err := f.database.Pool.Exec(context.Background(), `
		update comment_deliveries set state = $3 where comment_id = $1 and session_id = $2
	`, commentID, session, state); err != nil {
		t.Fatalf("set comment %s deliveries to %s: %v", commentID, state, err)
	}
	if _, err := f.database.Pool.Exec(context.Background(), `
		update delivery_intents i set state = $3
		where i.post_kind = 'comment' and i.post_id = $1
		  and exists (
		      select 1 from comment_deliveries d
		      where d.comment_id = i.post_id and d.target = i.target and d.attempt = i.attempt
		        and d.session_id = $2)
	`, commentID, session, state); err != nil {
		t.Fatalf("set the delivery intents of comment %s to %s: %v", commentID, state, err)
	}
}

// list reads session's list with query (a leading "?..." or "") as alice.
func (f *answersFixture) list(t *testing.T, session, query string) displaymodel.SessionAnswersResponse {
	t.Helper()
	response := dispatchRequest(t, f.handler, http.MethodGet, "/api/v1/agents/"+session+"/answers"+query, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("list %s answers%s: status=%d body=%s", session, query, response.Code, response.Body.String())
	}
	return decodeBody[displaymodel.SessionAnswersResponse](t, response)
}

// only is the one item of session's list, failing unless the list holds exactly one.
func (f *answersFixture) only(t *testing.T, session string) displaymodel.SessionAnswerWithTrees {
	t.Helper()
	listed := f.list(t, session, "")
	if listed.Total != 1 || len(listed.Items) != 1 {
		t.Fatalf("%s answers = %+v, want exactly one item", session, listed)
	}
	return listed.Items[0]
}

// empty fails unless session's list holds nothing.
func (f *answersFixture) empty(t *testing.T, session string) {
	t.Helper()
	if listed := f.list(t, session, ""); listed.Total != 0 || len(listed.Items) != 0 {
		t.Fatalf("%s answers = %+v, want none", session, listed)
	}
}

// issuePlace checks an item lives on the fixture's issue at its kind's issue address.
func (f *answersFixture) issuePlace(t *testing.T, item displaymodel.SessionAnswerWithTrees, segment string) {
	t.Helper()
	if item.Owner == nil || item.Owner.Issue == nil || item.Owner.Issue.Key != f.issue || item.Owner.Issue.Title != f.title || item.Owner.Document != nil {
		t.Fatalf("item owner = %+v, want issue %s %q", item.Owner, f.issue, f.title)
	}
	if want := "dispatch://" + f.issue + "/" + segment + "/" + item.ID; item.Ref == nil || *item.Ref != want {
		t.Fatalf("item ref = %v, want %s", item.Ref, want)
	}
	if want := "/issues/" + f.issue + "/" + segment + "s/" + item.ID; item.Href != want {
		t.Fatalf("item href = %q, want %s", item.Href, want)
	}
}

// answersAlice is alice, the person every test writes as, as an answer item's author: the list
// builds that author from the answer's login and act alone, which carry no Proven mark.
var answersAlice = model.Actor{Kind: "user", ID: "alice"}

// answersAliceProven is alice as the author of an item the list reads from a stored actor - a
// comment, a message or a decline - which keeps the Proven mark her cookie gave the write.
var answersAliceProven = model.Actor{Kind: "user", ID: "alice", Proven: true}

func TestSessionAnswersListsAPersonsAnswerToTheSessionsAsk(t *testing.T) {
	t.Parallel()
	// The server takes its now off a fake the test moves: the window starts 72 hours before the
	// moment the fake stands at when the read comes. The fake moves on just before the read, so a
	// now taken earlier, at the server's start or at a write, would start the window elsewhere.
	start := time.Now().UTC().Truncate(time.Microsecond)
	fake := clocktest.New(start)
	f := newAnswersFixtureOn(t, fake)
	askID := f.ask(t, answersSession, "Which database backs the queue?")
	answered := f.answer(t, askID, []string{"Postgres"}, "Postgres, for the pool.", nil)
	f.publishOutbox(t)

	now := start.Add(time.Minute)
	fake.Set(now)
	listed := f.list(t, answersSession, "")
	if listed.SessionID != answersSession || listed.Total != 1 || len(listed.Items) != 1 {
		t.Fatalf("answers = %+v, want one item for %s", listed, answersSession)
	}
	if want := now.Add(-72 * time.Hour); !listed.Since.Equal(want) {
		t.Fatalf("since = %s, want %s: 72 hours before the server's now at the read, %s", listed.Since, want, now)
	}
	item := listed.Items[0]
	if item.Kind != model.SessionAnswerKindAnswer || item.Relation != model.SessionAnswerRelationAnsweredYourAsk || item.ID != askID {
		t.Fatalf("item = %+v, want the answer to ask %s", item, askID)
	}
	if item.Author != answersAlice || item.Text != "Postgres, for the pool." || !slices.Equal(item.Selected, []string{"Postgres"}) || item.Replaced {
		t.Fatalf("item words = %+v, want alice's answer word for word", item)
	}
	if !item.At.Equal(answered.Answer.At) || item.EditedAt != nil {
		t.Fatalf("item at = %s edited %v, want the answer's time %s", item.At, item.EditedAt, answered.Answer.At)
	}
	if item.Ask == nil || item.Ask.ID != askID || item.Ask.Question != "Which database backs the queue?" {
		t.Fatalf("item ask = %+v, want the session's whole question", item.Ask)
	}
	f.issuePlace(t, item, "ask")

	// auth any: the session reads its own list with a bearer too.
	if bearer := sessionRequest(t, f.handler, http.MethodGet, "/api/v1/agents/"+answersSession+"/answers", nil); bearer.Code != http.StatusOK {
		t.Fatalf("bearer read: status=%d body=%s", bearer.Code, bearer.Body.String())
	}
}

func TestSessionAnswersListsAReplacedAnswerOnceAtItsLatestWords(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	askID := f.ask(t, answersSession, "Which database backs the queue?")
	first := f.answer(t, askID, []string{"SQLite"}, "SQLite for now.", nil)
	second := f.answer(t, askID, []string{"Postgres"}, "Postgres after all.", &first.Answer.At)
	f.publishOutbox(t)

	item := f.only(t, answersSession)
	if item.ID != askID || item.Text != "Postgres after all." || !slices.Equal(item.Selected, []string{"Postgres"}) || !item.Replaced {
		t.Fatalf("item = %+v, want the latest answer marked replaced", item)
	}
	if !item.At.Equal(second.Answer.At) {
		t.Fatalf("item at = %s, want the latest answer's time %s", item.At, second.Answer.At)
	}
}

// The answer listed is the one the ask's node holds, as every read of an answer reads it (R3). The
// row and the node differ only while a process of the release before has written the row and the
// decisions step's catch-up has not yet stated that write on the node; here the row alone is
// rewritten with other words and another selection, and the list reads alice's answer as the node
// holds it.
func TestSessionAnswersListsTheAnswerTheAsksNodeHolds(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	askID := f.ask(t, answersSession, "Which database backs the queue?")
	answered := f.answer(t, askID, []string{"Postgres"}, "Postgres, for the pool.", nil)
	f.publishOutbox(t)
	if tag, err := f.database.Pool.Exec(context.Background(), `
		update asks set answer = jsonb_set(jsonb_set(answer, '{text}', to_jsonb('SQLite, as the row alone says.'::text)), '{selected}', '["SQLite"]')
		where id = $1
	`, askID); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("rewrite the row's answer of ask %s alone, as the release before writes it: %v", askID, err)
	}

	item := f.only(t, answersSession)
	if item.ID != askID || item.Author != answersAlice || item.Text != "Postgres, for the pool." || !slices.Equal(item.Selected, []string{"Postgres"}) {
		t.Fatalf("item = %+v, want alice's answer as the ask's node holds it, not the row's words", item)
	}
	if !item.At.Equal(answered.Answer.At) {
		t.Fatalf("item at = %s, want the answer's time %s", item.At, answered.Answer.At)
	}
}

func TestSessionAnswersListsAPersonsReplyOnTheSessionsAsk(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	askID := f.ask(t, answersSession, "Which database backs the queue?")
	reply := f.comment(t, map[string]any{"body": "Which pool size do you need?", "ask_id": askID}, "alice")
	f.publishOutbox(t)

	item := f.only(t, answersSession)
	if item.Kind != model.SessionAnswerKindComment || item.Relation != model.SessionAnswerRelationRepliedOnYourAsk || item.ID != reply {
		t.Fatalf("item = %+v, want the reply %s on the session's ask", item, reply)
	}
	if item.Author != answersAliceProven || item.Text != "Which pool size do you need?" {
		t.Fatalf("item words = %+v", item)
	}
	if item.Ask == nil || item.Ask.ID != askID || item.Ask.Question != "Which database backs the queue?" {
		t.Fatalf("item ask = %+v, want the ask the reply is in", item.Ask)
	}
	f.issuePlace(t, item, "comment")
}

func TestSessionAnswersListsAReplyInTheSessionsCommentThread(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	root := f.comment(t, map[string]any{"body": "I will cut the release on Friday."}, answersSession)
	reply := f.comment(t, map[string]any{"body": "Friday works.", "reply_to": root}, "alice")
	f.publishOutbox(t)

	item := f.only(t, answersSession)
	if item.ID != reply || item.Relation != model.SessionAnswerRelationRepliedInCommentThread || item.Text != "Friday works." || item.Ask != nil {
		t.Fatalf("item = %+v, want alice's reply %s in the thread", item, reply)
	}
	f.issuePlace(t, item, "comment")
}

func TestSessionAnswersListsACommentOnADocumentTheSessionWrote(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	uploaded := sessionRequest(t, f.handler, http.MethodPost, "/api/v1/projects/ANS/artifacts", map[string]any{
		"name": "Rollout plan", "content": "# Rollout plan\n\nShip on Friday.\n", "actor": answersActor(answersSession),
	})
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload document: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	document := decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, uploaded).Artifact
	comment := f.write(t, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/comments", map[string]any{"body": "Friday is a freeze day."}, "alice")
	f.publishOutbox(t)

	item := f.only(t, answersSession)
	if item.ID != comment || item.Relation != model.SessionAnswerRelationCommentedOnDocument || item.Text != "Friday is a freeze day." {
		t.Fatalf("item = %+v, want alice's comment %s on the document", item, comment)
	}
	if item.Owner == nil || item.Owner.Document == nil || item.Owner.Issue != nil ||
		*item.Owner.Document != (model.OpenAskDocument{Project: "ANS", Slug: document.Slug, Name: document.Name}) {
		t.Fatalf("item owner = %+v, want the project document %s", item.Owner, document.Slug)
	}
	if want := "dispatch://ANS/artifact/" + document.Slug + "/comment/" + comment; item.Ref == nil || *item.Ref != want {
		t.Fatalf("item ref = %v, want %s", item.Ref, want)
	}
	if want := "/projects/ANS/documents/" + document.Slug + "?comment=" + comment; item.Href != want {
		t.Fatalf("item href = %q, want %s", item.Href, want)
	}
}

// A person's reply under another person's comment on a document the session wrote reaches the
// session through the document's author route, so its list carries the reply. A reply carries
// replied_in_a_comment_thread, which sessionanswers.List ranks above commented_on_a_document.
func TestSessionAnswersListsAPersonsReplyInAThreadOnADocumentTheSessionWrote(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	uploaded := sessionRequest(t, f.handler, http.MethodPost, "/api/v1/projects/ANS/artifacts", map[string]any{
		"name": "Rollout plan", "content": "# Rollout plan\n\nShip on Friday.\n", "actor": answersActor(answersSession),
	})
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload document: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	document := decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, uploaded).Artifact
	root := f.write(t, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/comments", map[string]any{"body": "Friday is a freeze day."}, "bob")
	reply := f.write(t, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/comments", map[string]any{"body": "Then Monday.", "reply_to": root}, "alice")
	f.publishOutbox(t)

	if topics := f.destinations(t, "comment.created", reply); !slices.Contains(topics, contracts.LegacyAgentSubject(answersSession)) {
		t.Fatalf("reply destinations = %v, want the session that wrote the document", topics)
	}
	listed := f.list(t, answersSession, "")
	if listed.Total != 2 || len(listed.Items) != 2 {
		t.Fatalf("answers = %+v, want bob's comment and alice's reply", listed)
	}
	item := listed.Items[0]
	if item.ID != reply || item.Kind != model.SessionAnswerKindComment || item.Relation != model.SessionAnswerRelationRepliedInCommentThread ||
		item.Author != answersAliceProven || item.Text != "Then Monday." || item.Ask != nil {
		t.Fatalf("newest item = %+v, want alice's reply %s in the thread", item, reply)
	}
	if item.Owner == nil || item.Owner.Document == nil || item.Owner.Issue != nil ||
		*item.Owner.Document != (model.OpenAskDocument{Project: "ANS", Slug: document.Slug, Name: document.Name}) {
		t.Fatalf("item owner = %+v, want the project document %s", item.Owner, document.Slug)
	}
	if want := "dispatch://ANS/artifact/" + document.Slug + "/comment/" + reply; item.Ref == nil || *item.Ref != want {
		t.Fatalf("item ref = %v, want %s", item.Ref, want)
	}
	if rootItem := listed.Items[1]; rootItem.ID != root || rootItem.Relation != model.SessionAnswerRelationCommentedOnDocument {
		t.Fatalf("older item = %+v, want bob's comment %s on the document", rootItem, root)
	}
	f.empty(t, answersOther)
}

func TestSessionAnswersListsACommentOnAnIssueRoutedToTheSession(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	f.route(t, "session:"+answersSession)
	comment := f.comment(t, map[string]any{"body": "Please take the flaky test next."}, "alice")
	f.publishOutbox(t)

	item := f.only(t, answersSession)
	if item.ID != comment || item.Relation != model.SessionAnswerRelationCommentedOnIssue || item.Text != "Please take the flaky test next." {
		t.Fatalf("item = %+v, want alice's comment %s on the routed issue", item, comment)
	}
	f.issuePlace(t, item, "comment")
}

// The outbox can reach the session after the cut without appending any event. The route then
// cannot distinguish that delivery from one reached before the cut and settled after it.
func TestSessionAnswersAtACutRequiresPublicationByTheCut(t *testing.T) {
	t.Parallel()
	rig := newAsOfRig(t)
	issue := createInteractionIssue(t, rig.handler, "ANS", "Publication at a cut", "The issue's spec.")
	f := &answersFixture{handler: rig.handler, database: rig.database, deps: rig.deps, served: rig.served, issue: issue.Key}
	f.route(t, "session:"+answersSession)
	confirmed := f.comment(t, map[string]any{"body": "Delivered before the cut."}, "alice")
	f.publishOutboxItself(t)
	settledCut := databaseCut(t, f.database)

	const lateWords = "Written before the cut, delivered after."
	late := f.comment(t, map[string]any{"body": lateWords}, "alice")
	rig.settle(t)
	cut := databaseCut(t, f.database)
	ctx := t.Context()
	topic := contracts.LegacyAgentSubject(answersSession)
	publication := func(id string) (created time.Time, published *time.Time, topics []string) {
		t.Helper()
		if err := f.database.Pool.QueryRow(ctx, `
			select created_at, published_at, published_destinations from events
			where issue_key = $1 and type = 'comment.created' and payload->>'id' = $2
		`, f.issue, id).Scan(&created, &published, &topics); err != nil {
			t.Fatalf("read the comment %s event: %v", id, err)
		}
		return
	}
	_, confirmedAt, topics := publication(confirmed)
	if confirmedAt == nil || confirmedAt.After(settledCut.Time()) || !slices.Contains(topics, topic) {
		t.Fatalf("control publication = %v on %v, want publication to %s by %s", confirmedAt, topics, topic, settledCut)
	}
	created, published, topics := publication(late)
	if !created.After(settledCut.Time()) || created.After(cut.Time()) || published != nil || slices.Contains(topics, topic) {
		t.Fatalf("late event created %s, published %v on %v, want an unpublished event written between %s and %s",
			created, published, topics, settledCut, cut)
	}
	eventCount := func() int {
		t.Helper()
		var count int
		if err := f.database.Pool.QueryRow(ctx, `select count(*) from events where issue_key = $1`, f.issue).Scan(&count); err != nil {
			t.Fatalf("count issue events: %v", err)
		}
		return count
	}
	eventsBefore := eventCount()
	target := "/api/v1/agents/" + answersSession + "/answers"
	sinceQuery := func(since time.Time) string {
		return "?" + url.Values{"since": {since.Format(time.RFC3339Nano)}}.Encode()
	}
	read := func(target string, at asof.Cut) *httptest.ResponseRecorder {
		t.Helper()
		response := dispatchRequest(t, f.handler, http.MethodGet, withAsOf(t, target, at), nil, "alice")
		if response.Code != http.StatusOK || response.Header().Get(contracts.DispatchAsOfHeader) != at.String() {
			t.Fatalf("GET %s at %s = %d %v %s", target, at, response.Code, response.Header(), response.Body)
		}
		return response
	}
	expectItems := func(response *httptest.ResponseRecorder, want ...string) {
		t.Helper()
		list := decodeBody[displaymodel.SessionAnswersResponse](t, response)
		var ids []string
		for _, item := range list.Items {
			ids = append(ids, item.ID)
		}
		if absent := response.Header().Get(contracts.DispatchAsOfAbsentHeader); absent != "" ||
			list.Items == nil || list.Total != len(want) || !slices.Equal(ids, want) {
			t.Fatalf("items = %v (total %d, absent %q), want %v as an array and nothing absent: %s",
				ids, list.Total, absent, want, response.Body)
		}
		if len(want) == 0 && string(decodeBody[map[string]json.RawMessage](t, response)["total"]) != "0" {
			t.Fatalf("empty list must give total: %s", response.Body)
		}
	}
	expectOmitted := func(header http.Header, body []byte, wantSince time.Time) {
		t.Helper()
		var got map[string]json.RawMessage
		if err := json.Unmarshal(body, &got); err != nil {
			t.Fatalf("decode omitted answer: %v", err)
		}
		var since time.Time
		if err := json.Unmarshal(got["since"], &since); err != nil || !since.Equal(wantSince) {
			t.Fatalf("the omitted answer should keep since %s: %s", wantSince, body)
		}
		if absent := header.Get(contracts.DispatchAsOfAbsentHeader); absent != "/items,/total" ||
			len(got) != 2 || string(got["session_id"]) != `"`+answersSession+`"` {
			t.Fatalf("expected only session_id and since, with exactly /items,/total absent: %v %s", header, body)
		}
	}

	// Until the exact topic is recorded, an unsettled event is not a reason to omit the list.
	expectItems(read(target, cut), confirmed)
	f.publishOutboxItself(t)
	_, published, topics = publication(late)
	if published == nil || !published.After(cut.Time()) || !slices.Contains(topics, topic) {
		t.Fatalf("late event publication = %v on %v, want publication to %s after %s", published, topics, topic, cut)
	}
	if count := eventCount(); count != eventsBefore {
		t.Fatalf("outbox changed the issue event count from %d to %d", eventsBefore, count)
	}
	if got := f.list(t, answersSession, ""); got.Total != 2 || len(got.Items) != 2 || got.Items[0].ID != late || got.Items[0].Text != lateWords {
		t.Fatalf("present list = %+v, want the late comment followed by the confirmed comment", got)
	}
	atPublication := asof.CutAt(*published)
	expectItems(read(target, atPublication), late, confirmed) // published_at == cut counts.
	expectItems(read(target, settledCut), confirmed)          // The late event did not exist yet.
	expectItems(read(target+sinceQuery(created.Add(time.Microsecond)), cut))
	expectItems(read(target+sinceQuery(cut.Time().Add(time.Microsecond)), cut))
	expectItems(read("/api/v1/agents/"+answersOther+"/answers", cut))

	// Test the inclusive lower bound, and a window also containing the confirmed item. The
	// answer must never give a partial list, even when max_chars would stop it early.
	targetSince := target + sinceQuery(created)
	response := read(targetSince, cut)
	expectOmitted(response.Header(), response.Body.Bytes(), created)
	partial := read(target+"?max_chars=1", cut)
	expectOmitted(partial.Header(), partial.Body.Bytes(), cut.Time().Add(-sessionAnswersWindow))
	token := rig.cutCaller(t, cut)
	answered := rig.read(t, token, withAsOf(t, targetSince, atPublication), false)
	if answered.status != http.StatusOK || answered.header.Get(contracts.DispatchAsOfHeader) != cut.String() {
		t.Fatalf("token should answer at %s, not %s: %d %v %s", cut, atPublication, answered.status, answered.header, answered.body)
	}
	expectOmitted(answered.header, answered.body, created)

	// A partial outbox attempt can record the destination without settling the event. Keep
	// the real destination and simulate that state by removing only the settlement stamp.
	if tag, err := f.database.Pool.Exec(ctx, `
		update events set published_at = null
		where issue_key = $1 and type = 'comment.created' and payload->>'id' = $2
	`, f.issue, late); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("clear the late comment's settlement: %s %v", tag, err)
	}
	response = read(targetSince, cut)
	expectOmitted(response.Header(), response.Body.Bytes(), created)
	expectItems(read("/api/v1/agents/"+answersOther+"/answers", cut))
	// The older and newer servers can share these rows. The present feed still includes a
	// reached destination even if the event has not settled.
	if got := f.list(t, answersSession, ""); got.Total != 2 || len(got.Items) != 2 || got.Items[0].ID != late {
		t.Fatalf("present list after recording only the destination = %+v, want both comments", got)
	}
}

func TestSessionAnswersListsAMention(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	comment := f.comment(t, map[string]any{
		"body": "@answers, can you look at the queue?", "mentions": []map[string]any{{"target": "session:" + answersSession}},
	}, "alice")
	f.publishOutbox(t)
	if !f.sentCommentDelivery(t, comment, answersSession) {
		t.Fatal("the mention was not delivered to the session")
	}
	if slices.Contains(f.destinations(t, "comment.created", comment), contracts.LegacyAgentSubject(answersSession)) {
		t.Fatal("the comment also reached the session's own topic; this case is the mention alone (S3)")
	}

	item := f.only(t, answersSession)
	if item.ID != comment || item.Relation != model.SessionAnswerRelationMentionedYou || item.Text != "@answers, can you look at the queue?" {
		t.Fatalf("item = %+v, want the mention %s", item, comment)
	}
	f.issuePlace(t, item, "comment")
	f.empty(t, answersOther)
}

// A message route's post is a comment: the issue message is an issue comment whose one mention
// delivered it, and the direct message is a post of the session's direct conversation, which the
// list marks targeted and reads as the message the session was sent.
func TestSessionAnswersListsATargetedMessage(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	direct := f.direct(t, answersSession, map[string]any{"body": "Status, please.", "delivery": "btw"}, "alice")
	onIssue := f.message(t, map[string]any{"body": "Pick this up.", "target": "session:" + answersSession, "delivery": "btw"}, "alice")

	listed := f.list(t, answersSession, "")
	if listed.Total != 2 || len(listed.Items) != 2 || listed.Items[0].ID != onIssue || listed.Items[1].ID != direct {
		t.Fatalf("answers = %+v, want the issue message then the direct one", listed)
	}
	for _, item := range listed.Items {
		if item.Kind != model.SessionAnswerKindComment || item.Author != answersAliceProven {
			t.Fatalf("item = %+v, want a comment alice wrote", item)
		}
	}
	if item := listed.Items[0]; item.Relation != model.SessionAnswerRelationMentionedYou || item.Targeted || item.Text != "Pick this up." {
		t.Fatalf("issue message item = %+v, want the issue comment that mentioned the session, not targeted", item)
	}
	f.issuePlace(t, listed.Items[0], "comment")
	if item := listed.Items[1]; item.Relation != model.SessionAnswerRelationSentYouMessage || !item.Targeted || item.Text != "Status, please." ||
		item.Owner != nil || item.Ref != nil || item.Href != "/agents/"+answersSession+"/live" {
		t.Fatalf("direct message item = %+v, want the targeted message alice sent, with no owner, no ref and the session's conversation link", item)
	}
	f.empty(t, answersOther)
}

func TestSessionAnswersListsABroadcastCopy(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	response := postBroadcast(t, f.handler, map[string]any{
		"body": "Stand down and report status.", "delivery": "btw", "session_ids": []string{answersSession, answersOther},
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("broadcast: status=%d body=%s", response.Code, response.Body.String())
	}
	// A broadcast delivers behind its create response; a copy is listed once its delivery is sent.
	copies := map[string]string{}
	for _, recipient := range awaitBroadcastDeliveries(t, f.handler, decodeBody[broadcastResponse](t, response).ID).Recipients {
		if len(recipient.Message.Deliveries) != 1 || recipient.Message.Deliveries[0].State != "sent" {
			t.Fatalf("recipient %s deliveries = %+v, want one sent attempt", recipient.SessionID, recipient.Message.Deliveries)
		}
		copies[recipient.SessionID] = recipient.Message.ID
	}

	item := f.only(t, answersSession)
	if item.ID != copies[answersSession] || item.Relation != model.SessionAnswerRelationSentYouMessage || item.Text != "Stand down and report status." {
		t.Fatalf("item = %+v, want the session's own copy %s", item, copies[answersSession])
	}
	if item.Owner != nil || item.Ref != nil || item.Href != "/agents/"+answersSession+"/live" {
		t.Fatalf("broadcast copy place = %+v", item)
	}
	if other := f.only(t, answersOther); other.ID != copies[answersOther] {
		t.Fatalf("the other session's item = %+v, want its own copy %s", other, copies[answersOther])
	}
}

// The list marks a post targeted (model.SessionAnswer.Targeted) where it has no issue and no
// document and the session's own delivery reached it, read as a host reads it, through both
// answers routes with command_outcomes=true, over what the API and the real outbox recorded: a
// person's direct Send, the session's broadcast copy, a Send to a role the session holds on no
// issue and a person's reply in its thread, and the session's commands. A message route's post on
// an issue is an issue comment, whose comment.created routes as every comment's does, so none is
// marked however it reached the session: a message on the issue routed to the session that names
// the session as its target, one both sources hold, and a Send to the session's role on the issue
// and a person's reply in its thread, which takes its root's mention. The stand-in listener's role
// lookup names the session as the role's live holder, so each send to the role resolves to it. No
// route stores a post on no issue for a role, so those two are a base build's messages, written in
// SQL with their attempts. Each command keeps the outcome main lists: the one the session posted
// where it posted a final one (ran and refused by a reply, not_sent by a failed receipt alone), and
// not_known for one still running whose only reply is the notice that it runs, one accepted with no
// reply, and one the listener only stored (queued) and the session never accepted. A message on
// the routed issue that names no target, one on an issue the session claims, a person's reply to a
// message the session wrote on an issue with neither, and a person's reply on an ask the session
// follows each reach the session through that route alone, and none is marked. Each list lists
// every item once. The cases and each route's answer, whole, are kept as evidence
// (answersEvidence).
func TestSessionAnswersMarksTheMessagesTargetedAtTheSession(t *testing.T) {
	t.Parallel()
	// storeOnly makes the stand-in listener answer a send as one it only stored for a session that
	// is not running (envoy.SendStateStopped), which Dispatch records queued.
	var storeOnly atomic.Bool
	const role = "reviewer"
	f := newAnswersFixtureOn(t, nil, func(w http.ResponseWriter, r *http.Request) bool {
		if !storeOnly.Load() || r.Method != http.MethodPost || r.URL.Path != "/v1/messages/send" {
			return false
		}
		_, _ = w.Write([]byte(`{"event_id":"envelope-stored","recipient":"` + answersSession + `","state":"stopped","last_seen":1700000000000}`))
		return true
	}, func(w http.ResponseWriter, r *http.Request) bool {
		// The listener's role lookup (GET /v1/roles/<role>, Client.Role) names the session as the
		// role's live holder.
		if r.Method != http.MethodGet || r.URL.Path != "/v1/roles/"+role {
			return false
		}
		_, _ = w.Write([]byte(`{"role":"` + role + `","holder":"` + answersSession + `","title":"Answers","capabilities":["aside","btw","steer"]}`))
		return true
	})
	f.route(t, "session:"+answersSession)
	// targetedCase is what the list must hold of one item: its mark, and its command outcome.
	type targetedCase struct {
		ID       string                            `json:"id"`
		Targeted bool                              `json:"targeted"`
		Outcome  model.SessionAnswerCommandOutcome `json:"command_outcome,omitempty"`
	}
	cases := map[string]targetedCase{}
	newIssue := func(title string) string {
		t.Helper()
		response := dispatchRequest(t, f.handler, http.MethodPost, "/api/v1/issues", map[string]string{
			"project": "ANS", "title": title, "spec": "The issue's spec.",
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create issue %q: status=%d body=%s", title, response.Code, response.Body.String())
		}
		return decodeBody[struct {
			Key string `json:"key"`
		}](t, response).Key
	}
	direct := func(body, delivery string) string {
		t.Helper()
		return f.write(t, http.MethodPost, "/api/v1/agents/"+answersSession+"/messages",
			map[string]any{"body": body, "delivery": delivery}, "alice")
	}
	// command sends line to the session as a Send, which the session accepts as its turn, and then
	// posts reply, its answer, as the session's reply to that attempt, answered status; a nil reply
	// posts nothing, as for a command still running.
	command := func(line string, reply map[string]any, status int) string {
		t.Helper()
		id := direct(line, "steer")
		if response := acceptDelivery(t, f.handler, id, 1, answersSession); response.Code != http.StatusOK {
			t.Fatalf("accept %q: status=%d body=%s", line, response.Code, response.Body.String())
		}
		if reply != nil {
			reply["attempt"] = 1
			reply["actor"] = answersActor(answersSession)
			if response := bearerRequest(t, f.handler, http.MethodPost, "/api/v1/messages/"+id+"/reply", reply); response.Code != status {
				t.Fatalf("reply to %q: status=%d body=%s, want %d", line, response.Code, response.Body.String(), status)
			}
		}
		return id
	}

	cases["a direct Send"] = targetedCase{ID: direct("Status, please.", "steer"), Targeted: true}
	cases["a message on the routed issue sent to the session"] = targetedCase{ID: f.message(t, map[string]any{
		"body": "Pick this up.", "target": "session:" + answersSession, "delivery": "btw",
	}, "alice")}
	bothSources := f.message(t, map[string]any{
		"body": "Read the queue's notes.", "target": "session:" + answersSession, "delivery": "btw",
	}, "alice")
	cases["a message sent to the session that both sources hold"] = targetedCase{ID: bothSources}
	broadcast := postBroadcast(t, f.handler, map[string]any{
		"body": "Stand down and report status.", "delivery": "btw", "session_ids": []string{answersSession, answersOther},
	}, "alice")
	if broadcast.Code != http.StatusCreated {
		t.Fatalf("broadcast: status=%d body=%s", broadcast.Code, broadcast.Body.String())
	}
	copies := map[string]string{}
	for _, recipient := range awaitBroadcastDeliveries(t, f.handler, decodeBody[broadcastResponse](t, broadcast).ID).Recipients {
		copies[recipient.SessionID] = recipient.Message.ID
	}
	cases["the session's broadcast copy"] = targetedCase{ID: copies[answersSession], Targeted: true}
	// sentToSession fails unless the newest attempt of post id was sent to the session.
	sentToSession := func(id string) {
		t.Helper()
		var session, state string
		if err := f.database.Pool.QueryRow(context.Background(), `
			select session_id, state from comment_deliveries where comment_id = $1 order by attempt desc limit 1
		`, id).Scan(&session, &state); err != nil || session != answersSession || state != model.DeliveryStateSent {
			t.Fatalf("post %s's newest attempt went to %q in state %q (%v), want sent to %s", id, session, state, err, answersSession)
		}
	}
	toRole := "role:" + role
	roleRoot := f.message(t, map[string]any{"body": "Review the pool change.", "target": toRole, "delivery": "btw"}, "alice")
	sentToSession(roleRoot)
	cases["a Send to the session's role on the issue"] = targetedCase{ID: roleRoot}
	// A person's reply that names no target takes its thread root's mention and mode
	// (threadDelivery), so the role's holder is sent it too.
	roleReply := f.message(t, map[string]any{"body": "The diff is up.", "in_reply_to": roleRoot}, "alice")
	sentToSession(roleReply)
	cases["a person's reply in the role's thread on the issue"] = targetedCase{ID: roleReply}
	// No route creates an issue-less role target, and events.agentEventSessionID cannot assign
	// its events to an owner. Seed each message and its delivery directly to test classification
	// of these rows without claiming an HTTP create or delivery path. The on-issue role cases
	// above exercise role resolution and delivery through the real routes.
	issueless := func(statement, from string) string {
		t.Helper()
		var id string
		if err := f.database.Pool.QueryRow(context.Background(), statement, from).Scan(&id); err != nil {
			t.Fatalf("write a message on no issue to %s: %v", toRole, err)
		}
		if _, err := f.database.Pool.Exec(context.Background(), `
			insert into message_deliveries (message_id, attempt, delivery, session_id, state, requested_by)
			select id, 1, 'btw', $2, 'sent', author from messages where id = $1
		`, id, answersSession); err != nil {
			t.Fatalf("write message %s's attempt sent to %s: %v", id, answersSession, err)
		}
		return id
	}
	issuelessRoot := issueless(`
		insert into messages (author, body, target)
		select c.author, 'Review the queue.', m.target
		from comments c join comment_mentions m on m.comment_id = c.id
		where c.id = $1
		returning id::text
	`, roleRoot)
	cases["an issue-less Send to the session's role"] = targetedCase{ID: issuelessRoot, Targeted: true}
	cases["a person's reply in the issue-less role thread"] = targetedCase{ID: issueless(`
		insert into messages (author, body, target, in_reply_to)
		select author, 'Any news on the queue?', target, id from messages where id = $1
		returning id::text
	`, issuelessRoot), Targeted: true}
	cases["a command that ran"] = targetedCase{ID: command("/effort high", map[string]any{
		"body": "Thinking set to high.", "command_outcome": "ran",
	}, http.StatusCreated), Targeted: true, Outcome: model.SessionAnswerCommandRan}
	cases["a command the session refused"] = targetedCase{ID: command("/new", map[string]any{
		"body": "/new runs only in the session's own terminal; nothing was sent.", "command_outcome": "refused",
	}, http.StatusCreated), Targeted: true, Outcome: model.SessionAnswerCommandRefused}
	cases["a command the session did not send"] = targetedCase{ID: command("!echo hello", map[string]any{
		"error": "Canceled before handoff.", "command_outcome": "not_sent",
	}, http.StatusOK), Targeted: true, Outcome: model.SessionAnswerCommandNotSent}
	cases["a command still running, its notice posted"] = targetedCase{ID: command("/cost", map[string]any{
		"body": waitingForCost,
	}, http.StatusCreated), Targeted: true, Outcome: model.SessionAnswerCommandNotKnown}
	cases["a command accepted with no reply"] = targetedCase{ID: command("/silent", nil, 0), Targeted: true, Outcome: model.SessionAnswerCommandNotKnown}
	storeOnly.Store(true)
	stored := direct("/usage", "steer")
	storeOnly.Store(false)
	var storedState string
	if err := f.database.Pool.QueryRow(context.Background(), `
		select state from comment_deliveries where comment_id = $1 and attempt = 1
	`, stored).Scan(&storedState); err != nil || storedState != model.DeliveryStateQueued {
		t.Fatalf("the command the listener only stored has attempt 1 in state %q (%v), want %s", storedState, err, model.DeliveryStateQueued)
	}
	cases["a command the listener only stored"] = targetedCase{ID: stored, Targeted: true, Outcome: model.SessionAnswerCommandNotKnown}

	routed := f.message(t, map[string]any{"body": "Ship it today."}, "alice")
	cases["a message on the routed issue with no target"] = targetedCase{ID: routed}
	claimed := newIssue("Claimed by the session")
	if response := sessionRequest(t, f.handler, http.MethodPost, "/api/v1/issues/"+claimed+"/claim", map[string]any{
		"actor": claimActorBody(answersSession, "Answers"),
	}); response.Code != http.StatusOK {
		t.Fatalf("claim %s as %s: status=%d body=%s", claimed, answersSession, response.Code, response.Body.String())
	}
	onClaimed := f.write(t, http.MethodPost, "/api/v1/issues/"+claimed+"/messages", map[string]any{"body": "The claim is yours."}, "alice")
	cases["a message on the issue the session claims"] = targetedCase{ID: onClaimed}
	followed := newIssue("An ask the session follows")
	askID := f.write(t, http.MethodPost, "/api/v1/issues/"+followed+"/asks", map[string]any{
		"question": "Which queue drains first?", "options": []map[string]string{{"label": "Retry"}, {"label": "Dead letter"}},
	}, answersOther)
	f.follow(t, http.MethodPut, askID, answersSession)
	onFollowed := f.write(t, http.MethodPost, "/api/v1/issues/"+followed+"/comments", map[string]any{
		"body": "The retry queue drains first.", "ask_id": askID,
	}, "alice")
	cases["a reply on an ask the session follows"] = targetedCase{ID: onFollowed}
	authored := newIssue("Where the session wrote")
	root := f.write(t, http.MethodPost, "/api/v1/issues/"+authored+"/messages", map[string]any{"body": "The deploy is blocked on review."}, answersSession)
	authorReply := f.write(t, http.MethodPost, "/api/v1/issues/"+authored+"/messages", map[string]any{
		"body": "I will review it now.", "in_reply_to": root,
	}, "alice")
	cases["a reply to a message the session wrote"] = targetedCase{ID: authorReply}
	f.publishOutbox(t)

	topic := contracts.LegacyAgentSubject(answersSession)
	for _, reached := range []struct{ eventType, id string }{
		{"comment.created", routed}, {"comment.created", onClaimed}, {"comment.created", onFollowed}, {"comment.created", authorReply},
	} {
		if topics := f.destinations(t, reached.eventType, reached.id); !slices.Contains(topics, topic) {
			t.Fatalf("the %s of %s reached %v, want the session's own topic", reached.eventType, reached.id, topics)
		}
	}
	// A copy of an issue comment's event to a session its own session: mention reached is sent to
	// nobody (the outbox's decidePostIntentCopy), so the message sent to the session reached no
	// copy on the session's topic. The session's topic is put among that event's destinations
	// here: the list then reads that post by its delivery and by its event alike, and lists it
	// once. A post to the role reaches the session's topic or not as the outbox's own role claims
	// decide its copy (copyWaitsForIntentAttempt), and the list lists it once either way.
	if topics := f.destinations(t, "comment.created", bothSources); slices.Contains(topics, topic) {
		t.Fatalf("the message sent to the session reached %v, want no copy on the session's own topic", topics)
	}
	if tag, err := f.database.Pool.Exec(context.Background(), `
		update events set published_destinations = published_destinations || $2::text
		where type = 'comment.created' and payload->>'id' = $1
	`, bothSources, topic); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("add the session's topic to post %s's destinations: %v %v", bothSources, tag, err)
	}

	evidence := newAnswersEvidence(t)
	kept, err := json.MarshalIndent(cases, "", "  ")
	if err != nil {
		t.Fatalf("encode the cases: %v", err)
	}
	evidence.keep(t, "cases.json", kept)
	for _, version := range []int{1, 2} {
		path := fmt.Sprintf("/api/v%d/agents/%s/answers?command_outcomes=true", version, answersSession)
		response := dispatchRequest(t, f.handler, http.MethodGet, path, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", path, response.Code, response.Body.String())
		}
		evidence.keep(t, fmt.Sprintf("v%d-answers.json", version), response.Body.Bytes())
		listed := decodeBody[struct {
			Items []json.RawMessage `json:"items"`
		}](t, response).Items
		items := map[string]model.SessionAnswer{}
		members := map[string]map[string]json.RawMessage{}
		for _, raw := range listed {
			var item model.SessionAnswer
			var wire map[string]json.RawMessage
			if err := json.Unmarshal(raw, &item); err != nil {
				t.Fatalf("GET %s: decode item %s: %v", path, raw, err)
			}
			if err := json.Unmarshal(raw, &wire); err != nil {
				t.Fatalf("GET %s: decode item %s: %v", path, raw, err)
			}
			items[item.ID], members[item.ID] = item, wire
		}
		if len(listed) != len(cases) || len(items) != len(cases) {
			t.Errorf("GET %s listed %d items, %d of them distinct, want each of the %d cases once: %s",
				path, len(listed), len(items), len(cases), response.Body)
		}
		for name, want := range cases {
			item, ok := items[want.ID]
			if !ok {
				t.Errorf("GET %s: %s (%s) is not listed", path, name, want.ID)
				continue
			}
			if item.Targeted != want.Targeted || item.CommandOutcome != want.Outcome {
				t.Errorf("GET %s: %s is targeted %t with outcome %q, want targeted %t with outcome %q",
					path, name, item.Targeted, item.CommandOutcome, want.Targeted, want.Outcome)
			}
			// The mark is sent as true where it holds and left out of the item otherwise.
			if value, sent := members[want.ID]["targeted"]; sent != want.Targeted || (sent && string(value) != "true") {
				t.Errorf("GET %s: %s sends targeted %s (present %t), want it present only as true", path, name, value, sent)
			}
		}
	}
	// The other recipient's list marks its own copy alone, and holds no message sent to the session.
	other := f.list(t, answersOther, "").Items
	if !slices.ContainsFunc(other, func(item displaymodel.SessionAnswerWithTrees) bool {
		return item.ID == copies[answersOther] && item.Targeted
	}) {
		t.Errorf("%s's list %+v does not hold its broadcast copy %s marked targeted", answersOther, other, copies[answersOther])
	}
	for _, item := range other {
		if item.ID != copies[answersOther] && item.Targeted {
			t.Errorf("%s's list marks %s targeted, want only its broadcast copy %s marked", answersOther, item.ID, copies[answersOther])
		}
		for name, sent := range cases {
			if sent.Targeted && sent.ID == item.ID {
				t.Errorf("%s's list holds %s (%s), which was sent to %s", answersOther, name, item.ID, answersSession)
			}
		}
	}
}

// answersEvidence is the directory a test keeps each answer it read whole in: a directory of the
// test's own under EVIDENCE_DIR, as cmd/dispatch's named-build tests keep theirs, or none where
// EVIDENCE_DIR is unset, when keep logs the answer instead.
type answersEvidence string

// newAnswersEvidence makes t's directory under EVIDENCE_DIR, named after the test and made anew by
// each run, or answers none where EVIDENCE_DIR is unset.
func newAnswersEvidence(t *testing.T) answersEvidence {
	t.Helper()
	root := os.Getenv("EVIDENCE_DIR")
	if root == "" {
		return ""
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatalf("EVIDENCE_DIR=%s cannot be made: %v", root, err)
	}
	dir, err := os.MkdirTemp(root, strings.ReplaceAll(t.Name(), "/", "_")+"-")
	if err != nil {
		t.Fatalf("EVIDENCE_DIR=%s takes no directory of this test's own: %v", root, err)
	}
	t.Logf("the test keeps its evidence under %s", dir)
	return answersEvidence(dir)
}

// keep writes data to name in the evidence directory, or logs it where there is none.
func (e answersEvidence) keep(t *testing.T, name string, data []byte) {
	t.Helper()
	if e == "" {
		t.Logf("evidence %s: %s", name, data)
		return
	}
	if err := os.WriteFile(filepath.Join(string(e), name), data, 0o644); err != nil {
		t.Fatalf("keep evidence %s: %v", name, err)
	}
}

// A message route's post on an issue is an issue comment, so a person's reply to the session's
// issue message is a reply in that comment's thread, which reaches the session as the thread's
// writer and is never marked targeted.
func TestSessionAnswersListsAPersonsReplyToTheSessionsMessage(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	root := f.message(t, map[string]any{"body": "The deploy is blocked on review."}, answersSession)
	reply := f.message(t, map[string]any{"body": "I will review it now.", "in_reply_to": root}, "alice")
	f.publishOutbox(t)
	if topics := f.destinations(t, "comment.created", reply); !slices.Contains(topics, contracts.LegacyAgentSubject(answersSession)) {
		t.Fatalf("the reply reached %v, want the session's own topic", topics)
	}

	item := f.only(t, answersSession)
	if item.ID != reply || item.Kind != model.SessionAnswerKindComment || item.Relation != model.SessionAnswerRelationRepliedInCommentThread ||
		item.Targeted || item.Text != "I will review it now." {
		t.Fatalf("item = %+v, want alice's reply %s in the thread of the session's comment", item, reply)
	}
	f.issuePlace(t, item, "comment")
}

func TestSessionAnswersLeavesOutAnAgentsCommentToTheSession(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	askID := f.ask(t, answersSession, "Which database backs the queue?")
	reply := f.comment(t, map[string]any{"body": "Postgres, I would say.", "ask_id": askID}, answersOther)
	f.publishOutbox(t)
	// The ask's follower route ignores Notify, so the agent's reply did reach the session's topic.
	if topics := f.destinations(t, "comment.created", reply); !slices.Contains(topics, contracts.LegacyAgentSubject(answersSession)) {
		t.Fatalf("the agent's reply reached %v, want the session's own topic", topics)
	}
	f.empty(t, answersSession)
}

func TestSessionAnswersLeavesOutAnEventDeliveredToAnotherSession(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	askID := f.ask(t, answersOther, "Which database backs the queue?")
	f.answer(t, askID, []string{"Postgres"}, "Postgres.", nil)
	f.publishOutbox(t)

	f.empty(t, answersSession)
	if item := f.only(t, answersOther); item.ID != askID {
		t.Fatalf("the other session's item = %+v, want the answer to its ask %s", item, askID)
	}
}

func TestSessionAnswersLeavesOutADeliveryToARoleRoute(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	f.route(t, "role:reviewer")
	comment := f.comment(t, map[string]any{"body": "Reviewers, please look."}, "alice")
	f.publishOutbox(t)
	topics := f.destinations(t, "comment.created", comment)
	if !slices.Contains(topics, contracts.RoleTopicPrefix+"reviewer") {
		t.Fatalf("the comment reached %v, want the role's topic", topics)
	}
	for _, topic := range topics {
		if strings.HasPrefix(topic, contracts.AgentTopicPrefix) {
			t.Fatalf("the comment reached a session's own topic %s", topic)
		}
	}
	f.empty(t, answersSession)
	f.empty(t, answersOther)
}

func TestSessionAnswersLeavesOutAnAnswer73HoursOld(t *testing.T) {
	t.Parallel()
	// The server takes its now off a fake standing at now, so the default window starts exactly
	// 72 hours before it, and each answer's age is counted from that same moment.
	now := time.Now().UTC().Truncate(time.Microsecond)
	f := newAnswersFixtureOn(t, clocktest.New(now))
	old := f.ask(t, answersSession, "Old question?")
	recent := f.ask(t, answersSession, "Recent question?")
	f.answer(t, old, nil, "Old answer.", nil)
	f.answer(t, recent, nil, "Recent answer.", nil)
	f.publishOutbox(t)
	// Move each answer, and its event, back in time: 73 hours is outside the default window, and
	// 71 hours, the negative control, inside it.
	for askID, age := range map[string]time.Duration{old: 73 * time.Hour, recent: 71 * time.Hour} {
		at := now.Add(-age)
		stamp := at.Format(time.RFC3339Nano)
		if _, err := f.database.Pool.Exec(context.Background(), `
			update asks set answer = jsonb_set(answer, '{at}', to_jsonb($2::text)) where id = $1
		`, askID, stamp); err != nil {
			t.Fatalf("age ask %s: %v", askID, err)
		}
		if _, err := f.database.Pool.Exec(context.Background(), `
			update events set created_at = $2, payload = jsonb_set(payload, '{answer,at}', to_jsonb($3::text))
			where type = 'ask.answered' and payload->>'id' = $1
		`, askID, at, stamp); err != nil {
			t.Fatalf("age ask %s's answer event: %v", askID, err)
		}
	}

	item := f.only(t, answersSession)
	if item.ID != recent || item.Text != "Recent answer." {
		t.Fatalf("item = %+v, want the 71-hour-old answer alone", item)
	}
}

func TestSessionAnswersListsAnEditedCommentAtItsCurrentBody(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	askID := f.ask(t, answersSession, "Which database backs the queue?")
	reply := f.comment(t, map[string]any{"body": "Use SQLite.", "ask_id": askID}, "alice")
	f.publishOutbox(t)
	if edited := dispatchRequest(t, f.handler, http.MethodPatch, "/api/v1/comments/"+reply, map[string]any{"body": "Use Postgres."}, "alice"); edited.Code != http.StatusOK {
		t.Fatalf("edit comment: status=%d body=%s", edited.Code, edited.Body.String())
	}

	item := f.only(t, answersSession)
	if item.ID != reply || item.Text != "Use Postgres." {
		t.Fatalf("item = %+v, want the comment's current body", item)
	}
	if item.EditedAt == nil || item.EditedAt.Before(item.At) {
		t.Fatalf("item edited_at = %v, want the edit's time, after %s", item.EditedAt, item.At)
	}
}

// A reply in the session's ask's thread that mentions the session would reach it twice, by the
// mention and as the ask's follower; the outbox leaves the follower copy to the delivered mention,
// and the list holds the reply once, as a reply on the session's own ask, which outranks the
// mention.
func TestSessionAnswersLeavesAFollowersReplyToTheDeliveredMentionAndListsItOnce(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	askID := f.ask(t, answersSession, "Which database backs the queue?")
	reply := f.comment(t, map[string]any{
		"body": "@answers, Postgres.", "ask_id": askID, "mentions": []map[string]any{{"target": "session:" + answersSession}},
	}, "alice")
	f.publishOutbox(t)
	if !f.sentCommentDelivery(t, reply, answersSession) {
		t.Fatal("the mention was not delivered to the session")
	}
	if topics := f.destinations(t, "comment.created", reply); slices.Contains(topics, contracts.LegacyAgentSubject(answersSession)) {
		t.Fatalf("the reply reached %v, want the follower copy left to the delivered mention", topics)
	}

	item := f.only(t, answersSession)
	if item.ID != reply || item.Relation != model.SessionAnswerRelationRepliedOnYourAsk || item.Ask == nil || item.Ask.ID != askID {
		t.Fatalf("item = %+v, want the reply once, as a reply on the session's own ask", item)
	}
}

// One comment both sources hold, the session's topic among its event's destinations (the route)
// and a sent mention delivery to the session (the mention), is listed once. It happens when the
// mention's send was not known to be delivered at publish time, so the outbox published the route
// copy, and a retry delivered the mention after.
func TestSessionAnswersListsACommentBothTheRouteAndAMentionHoldOnce(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	f.route(t, "session:"+answersSession)
	comment := f.comment(t, map[string]any{
		"body": "@answers, the queue is yours.", "mentions": []map[string]any{{"target": "session:" + answersSession}},
	}, "alice")
	if !f.sentCommentDelivery(t, comment, answersSession) {
		t.Fatal("the mention was not delivered to the session")
	}
	// The relay settles the mention's attempt sent inside the batch that publishes the comment's
	// event, and that batch records the event published only after it: the event is put back
	// below once that record stands, or the batch's record would land on the event put back.
	f.publishOutbox(t)
	// At publish time the send is not known to have landed (a receipt timeout records it failed),
	// so the outbox publishes the route copy to the session's topic. The relay beside the server
	// published the event already, with that copy skipped behind a mention that read sent (D4),
	// so the event is put back as it stood before that publish and decided again against the
	// failed mention (dispatch://INFRA-7343). An update of events wakes no outbox: only an insert's
	// trigger notifies EventsChannel, and the outbox armed no retry for an event it had published.
	// So the put-back sends the notice an insert sends, and the outbox beside the server reads the
	// event again.
	f.setCommentDelivery(t, comment, answersSession, "failed")
	putBack, err := f.database.Pool.Exec(context.Background(), `
		update events set published_at = null, published_destinations = '{}', next_attempt_at = now()
		where type = 'comment.created' and payload->>'id' = $1
	`, comment)
	if err != nil || putBack.RowsAffected() != 1 {
		t.Fatalf("put the comment's event back as it stood before its publish: %d rows (%v), want 1", putBack.RowsAffected(), err)
	}
	if _, err := f.database.Pool.Exec(context.Background(), `select pg_notify($1, '')`, EventsChannel); err != nil {
		t.Fatalf("wake the outbox for the event put back: %v", err)
	}
	f.publishOutbox(t)
	if !slices.Contains(f.destinations(t, "comment.created", comment), contracts.LegacyAgentSubject(answersSession)) {
		t.Fatal("the route copy did not reach the session's topic")
	}
	// A retry delivers the mention: both sources now hold the comment.
	f.setCommentDelivery(t, comment, answersSession, "sent")

	item := f.only(t, answersSession)
	if item.ID != comment || item.Relation != model.SessionAnswerRelationMentionedYou || item.Text != "@answers, the queue is yours." {
		t.Fatalf("item = %+v, want the comment %s once, as a mention", item, comment)
	}
}

func TestSessionAnswersListsNewestFirst(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	askID := f.ask(t, answersSession, "Which database backs the queue?")
	f.answer(t, askID, []string{"Postgres"}, "", nil)
	reply := f.comment(t, map[string]any{"body": "And the pool size is 4.", "ask_id": askID}, "alice")
	message := f.direct(t, answersSession, map[string]any{"body": "Ship it.", "delivery": "btw"}, "alice")
	f.publishOutbox(t)

	listed := f.list(t, answersSession, "")
	ids := []string{}
	for _, item := range listed.Items {
		ids = append(ids, item.ID)
	}
	if want := []string{message, reply, askID}; !slices.Equal(ids, want) {
		t.Fatalf("order = %v, want %v (newest first)", ids, want)
	}
	for index := 1; index < len(listed.Items); index++ {
		if !listed.Items[index-1].At.After(listed.Items[index].At) {
			t.Fatalf("items %d and %d are not newest first: %s, %s", index-1, index, listed.Items[index-1].At, listed.Items[index].At)
		}
	}
	if answer := listed.Items[2]; answer.Text != "" || !slices.Equal(answer.Selected, []string{"Postgres"}) {
		t.Fatalf("an answer that chose options only = %+v, want empty text and its option", answer)
	}
}

func TestSessionAnswersMaxCharsStopsAfterTheCrossingItem(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	bodies := []string{"0123456789", "abcdefghij", "😀😀😀😀😀"} // 10 UTF-16 units each, oldest first
	ids := make([]string, len(bodies))
	for index, body := range bodies {
		ids[index] = f.direct(t, answersSession, map[string]any{"body": body, "delivery": "btw"}, "alice")
	}
	newest := []string{ids[2], ids[1], ids[0]}
	for _, test := range []struct {
		maxChars string
		want     []string
	}{
		{"5", newest[:1]},  // the newest item alone passes 5
		{"10", newest[:2]}, // 10 is not past 10; the second item takes the sum to 20
		{"15", newest[:2]}, // the second item takes the sum past 15
		{"20", newest},     // 20 is not past 20; the third takes it to 30
		{"100000", newest}, // never passed
	} {
		listed := f.list(t, answersSession, "?max_chars="+test.maxChars)
		ids := []string{}
		for _, item := range listed.Items {
			ids = append(ids, item.ID)
		}
		if listed.Total != 3 || !slices.Equal(ids, test.want) {
			t.Fatalf("max_chars=%s: total=%d items=%v, want total 3 and %v", test.maxChars, listed.Total, ids, test.want)
		}
	}
	for _, query := range []string{"?max_chars=0", "?max_chars=100001", "?max_chars=ten", "?max_chars=5&max_chars=6"} {
		response := dispatchRequest(t, f.handler, http.MethodGet, "/api/v1/agents/"+answersSession+"/answers"+query, nil, "alice")
		if response.Code != http.StatusBadRequest || responseCode(t, response) != "INVALID_QUERY" {
			t.Fatalf("%s: status=%d body=%s, want 400 INVALID_QUERY", query, response.Code, response.Body.String())
		}
	}
}

// max_chars bounds every word the list serves, and a decline serves two: the person's note and
// the sentences Dispatch wrote beside it, which are about 200 units and the whole of a decline
// written with no note. A window that holds less than those sentences stops after the decline,
// so a caller asking for a few hundred characters of declines is answered with what it asked
// for and not with thousands.
func TestSessionAnswersMaxCharsCountsTheWordsADeclineServes(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	older := f.direct(t, answersSession, map[string]any{"body": "0123456789", "delivery": "btw"}, "alice") // 10 UTF-16 units
	askID := f.ask(t, answersSession, "Which database backs the queue?")
	note := "No."
	f.decline(t, askID, &note)
	f.publishOutbox(t)

	words := text.Units16(model.DeclineDispatchWords)
	// The decline's own note is three units, so counting it alone would leave room for the
	// message under it; the sentences take the sum past this window on the decline itself.
	stopped := f.list(t, answersSession, "?max_chars="+strconv.Itoa(words-1))
	if stopped.Total != 2 || len(stopped.Items) != 1 || stopped.Items[0].ID != askID {
		t.Fatalf("max_chars just under Dispatch's sentences = %+v, want the decline of %s alone out of 2", stopped, askID)
	}
	// A window that holds the decline whole is not past it, and takes the message under it too.
	roomy := f.list(t, answersSession, "?max_chars="+strconv.Itoa(words+text.Units16(note)))
	ids := []string{}
	for _, item := range roomy.Items {
		ids = append(ids, item.ID)
	}
	if !slices.Equal(ids, []string{askID, older}) {
		t.Fatalf("max_chars at the decline's own length = %v, want the decline and the message under it", ids)
	}
}

func TestSessionAnswersRefusesASinceOlderThanSevenDays(t *testing.T) {
	t.Parallel()
	// The server takes its now off a fake. Once both messages are written, the test sets it to the
	// database's clock, the one that stamps them (each message's created_at is its transaction's
	// now()), so it stands past both and past between, and the edges below are read off the same
	// moment the server judges them by.
	fake := clocktest.New(time.Now().UTC().Truncate(time.Microsecond))
	f := newAnswersFixtureOn(t, fake)
	first := f.direct(t, answersSession, map[string]any{"body": "First.", "delivery": "btw"}, "alice")
	between := databaseNow(t, f.database.Pool).UTC()
	second := f.direct(t, answersSession, map[string]any{"body": "Second.", "delivery": "btw"}, "alice")

	now := databaseNow(t, f.database.Pool).UTC()
	fake.Set(now)
	for _, since := range []string{
		now.Add(-7*24*time.Hour - time.Minute).Format(time.RFC3339), // older than 7 days
		now.Add(time.Hour).Format(time.RFC3339),                     // in the future
		"yesterday",
	} {
		response := dispatchRequest(t, f.handler, http.MethodGet, "/api/v1/agents/"+answersSession+"/answers?since="+since, nil, "alice")
		if response.Code != http.StatusBadRequest || responseCode(t, response) != "INVALID_QUERY" {
			t.Fatalf("since=%s: status=%d body=%s, want 400 INVALID_QUERY", since, response.Code, response.Body.String())
		}
	}
	if all := f.list(t, answersSession, "?since="+now.Add(-7*24*time.Hour+time.Minute).Format(time.RFC3339)); all.Total != 2 {
		t.Fatalf("a since just inside 7 days = %+v, want both messages", all)
	}
	stamp := between.Format(time.RFC3339Nano)
	narrowed := f.list(t, answersSession, "?since="+stamp)
	if !narrowed.Since.Equal(between) || narrowed.Total != 1 || narrowed.Items[0].ID != second {
		t.Fatalf("since=%s = %+v, want the second message alone (not %s)", stamp, narrowed, first)
	}
}

func TestSessionAnswersRefusesABadSessionID(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	for _, session := range []string{"bad%20id", "%3Cx%3E", "a%7Cb"} {
		response := dispatchRequest(t, f.handler, http.MethodGet, "/api/v1/agents/"+session+"/answers", nil, "alice")
		if response.Code != http.StatusBadRequest || responseCode(t, response) != "INVALID_SESSION_ID" {
			t.Fatalf("session %s: status=%d body=%s, want 400 INVALID_SESSION_ID", session, response.Code, response.Body.String())
		}
	}
}

// declineIndex is the partial btree index of a person's events of the five types by time
// (20261111002444). The read of the release before this one finds a session's events in its window
// through it, by time alone, and tests the session's topic with = any on each row. This release
// keeps it for two reasons: its own read takes it where the window holds far fewer of a person's
// events, reading them all by time and keeping the session's, and a pod of the release before
// still serves through it while this release rolls out.
const declineIndex = "events_person_words_with_declines"

// destinationsIndex is the partial GIN index of the same events by (published_destinations,
// created_at) (20261125131000), which this release's read finds a session's events in its window
// through on a window that holds many of a person's events, as production's does and as
// seedEvents makes this fixture's: its test of the topic is published_destinations @>
// array[...], which GIN serves.
const destinationsIndex = "events_person_words_destinations"

// A person who declines an ask closes it with no answer, and every session the decline reached -
// the asker and every follower - reads it on its own list: an item of its own kind, under a
// relation of its own, at the resolution's own time, carrying the four sentences Dispatch wrote
// and the person's note in parts of their own. No other resolution is listed at all. The plans at
// the end hold the rolling update: this release's read, the five types by @>, reads
// destinationsIndex over this fixture's window, which seedEvents fills with other sessions'
// events, as a window of production's size and shape is filled, and the read of the release
// before it, the five types by = any, still reads declineIndex, which this release keeps. The
// read of the releases before 20261111002444, which names four types, reads declineIndex too,
// since 20261111002445 dropped the four-type index.
func TestTheAnswersListHoldsADeclineForEachSessionItReached(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	const question = "Which database backs the queue?"
	askID := f.ask(t, answersSession, question)
	// The other session replies on the ask, which makes it a follower: the decline reaches it as
	// it reaches the session that asked.
	f.comment(t, map[string]any{"body": "Postgres, I would say.", "ask_id": askID}, answersOther)
	const note = "The vendor owns that date; I do not."
	written := note
	declined := f.decline(t, askID, &written)
	f.publishOutbox(t)
	topics := f.destinations(t, "ask.resolved", askID)
	for _, session := range []string{answersSession, answersOther} {
		if !slices.Contains(topics, contracts.LegacyAgentSubject(session)) {
			t.Fatalf("the decline reached %v, want %s's own topic", topics, session)
		}
	}

	item := f.only(t, answersSession)
	if item.Kind != model.SessionAnswerKindDeclined || item.Relation != model.SessionAnswerRelationDeclinedYourAsk || item.ID != askID {
		t.Fatalf("item = %+v, want the decline of ask %s under a kind and a relation of its own", item, askID)
	}
	if item.Author != answersAliceProven || item.Text != note || item.DispatchWords != model.DeclineDispatchWords {
		t.Fatalf("item words = %+v, want alice's note and Dispatch's sentences apart", item)
	}
	// Nobody chose an option, so the item carries none: a reader drawing an answer's options under
	// it would draw an empty list under a question nobody answered.
	if item.Selected != nil || item.Replaced || item.EditedAt != nil {
		t.Fatalf("item = %+v, want no chosen option, no replacement and no edit", item)
	}
	// The list reads the resolution's time out of the event's JSON as a timestamptz, which keeps
	// microseconds, so the item sits at the resolution's own time to the microsecond and not to
	// the nanosecond Go wrote into that text.
	if declined.Resolution == nil || item.At.Sub(declined.Resolution.At).Abs() >= time.Microsecond {
		t.Fatalf("item at = %s, want the resolution's own time %+v", item.At, declined.Resolution)
	}
	if item.Ask == nil || item.Ask.ID != askID || item.Ask.Question != question {
		t.Fatalf("item ask = %+v, want the session's whole question", item.Ask)
	}
	f.issuePlace(t, item, "ask")

	// The session that replied on the ask follows it, and reads the same line.
	follower := f.only(t, answersOther)
	if follower.ID != askID || follower.Kind != model.SessionAnswerKindDeclined ||
		follower.Relation != model.SessionAnswerRelationDeclinedYourAsk ||
		follower.Text != note || follower.DispatchWords != model.DeclineDispatchWords {
		t.Fatalf("the follower's item = %+v, want the same decline of ask %s", follower, askID)
	}
	// A session the decline never reached reads nothing.
	f.empty(t, "session-untouched")
	// A window that opens after the resolution leaves the decline out.
	after := declined.Resolution.At.Add(time.Millisecond).Format(time.RFC3339Nano)
	if later := f.list(t, answersSession, "?since="+after); later.Total != 0 || len(later.Items) != 0 {
		t.Fatalf("since=%s = %+v, want the decline left out", after, later)
	}

	// A person who writes no note declines all the same: the sentences Dispatch wrote stand alone.
	quiet := f.ask(t, answersSession, "Which region do we ship to first?")
	quietly := f.decline(t, quiet, nil)
	f.publishOutbox(t)
	listed := f.list(t, answersSession, "")
	if listed.Total != 2 || len(listed.Items) != 2 {
		t.Fatalf("answers = %+v, want both declines", listed)
	}
	// Newest first by the resolution's time: the second decline heads the list.
	if listed.Items[0].ID != quiet || listed.Items[1].ID != askID {
		t.Fatalf("order = %s, %s, want %s before %s", listed.Items[0].ID, listed.Items[1].ID, quiet, askID)
	}
	silent := listed.Items[0]
	if silent.Text != "" || silent.DispatchWords != model.DeclineDispatchWords {
		t.Fatalf("a decline with no note = %+v, want Dispatch's sentences and no note", silent)
	}
	if quietly.Resolution == nil || silent.At.Sub(quietly.Resolution.At).Abs() >= time.Microsecond {
		t.Fatalf("item at = %s, want the resolution's own time %+v", silent.At, quietly.Resolution)
	}

	// A retraction and the withdrawal an issue's close writes close an ask these sessions follow
	// as well, and the list holds neither: it takes the declined kind alone.
	retracted := f.ask(t, answersSession, "Shall we pause the rollout?")
	f.comment(t, map[string]any{"body": "I am on it.", "ask_id": retracted}, answersOther)
	if resolved := dispatchRequest(t, f.handler, http.MethodPost, "/api/v1/asks/"+retracted+"/resolve", map[string]any{
		"kind": "retracted", "reason": "I asked it in the room instead.",
	}, "alice"); resolved.Code != http.StatusOK {
		t.Fatalf("retract ask %s: status=%d body=%s", retracted, resolved.Code, resolved.Body.String())
	}
	withdrawn := f.ask(t, answersSession, "Which region do we close first?")
	f.comment(t, map[string]any{"body": "Mine too.", "ask_id": withdrawn}, answersOther)
	if closed := dispatchRequest(t, f.handler, http.MethodPatch, "/api/v1/issues/"+f.issue, map[string]any{
		"status": "done",
	}, "alice"); closed.Code != http.StatusOK {
		t.Fatalf("close %s: status=%d body=%s", f.issue, closed.Code, closed.Body.String())
	}
	f.publishOutbox(t)
	for _, ask := range []string{retracted, withdrawn} {
		if reached := f.destinations(t, "ask.resolved", ask); !slices.Contains(reached, contracts.LegacyAgentSubject(answersSession)) {
			t.Fatalf("the resolution of ask %s reached %v, want the session's own topic", ask, reached)
		}
	}
	// The session that asked follows both declined asks, the one that replied follows the first
	// alone, and neither list holds the retraction or the withdrawal.
	for _, follows := range []struct {
		session string
		want    []string
	}{
		{answersSession, []string{quiet, askID}},
		{answersOther, []string{askID}},
	} {
		listed := f.list(t, follows.session, "")
		ids := []string{}
		for _, item := range listed.Items {
			if item.Kind != model.SessionAnswerKindDeclined {
				t.Fatalf("%s answers hold %+v, want declines alone", follows.session, item)
			}
			ids = append(ids, item.ID)
		}
		if listed.Total != len(follows.want) || !slices.Equal(ids, follows.want) {
			t.Fatalf("%s answers = %v (total %d), want the declines %v and neither the retraction %s nor the withdrawal %s",
				follows.session, ids, listed.Total, follows.want, retracted, withdrawn)
		}
	}

	f.seedEvents(t, 2000)
	const personWords = `'ask.answered', 'comment.created', 'message.created', 'message.answered'`
	for _, read := range []struct{ name, types, topic, index string }{
		{"the five types by @>, which this release reads", personWords + `, 'ask.resolved'`, `e.published_destinations @> array[$2::text]`, destinationsIndex},
		{"the five types by = any, which the release before it reads", personWords + `, 'ask.resolved'`, `$2 = any(e.published_destinations)`, declineIndex},
		{"the four types by = any, which the releases before 20261111002444 read", personWords, `$2 = any(e.published_destinations)`, declineIndex},
	} {
		statement := `
			select e.type, e.payload->>'id' as id
			from events e
			where e.actor->>'kind' = 'user'
			  and e.type in (` + read.types + `)
			  and e.created_at >= $1
			  and ` + read.topic
		plan := planWithoutSeqScans(t, f.database, statement,
			time.Now().UTC().Add(-72*time.Hour), contracts.LegacyAgentSubject(answersSession))
		if explaintest.SeqScansRelation(t, plan, "events") {
			t.Fatalf("%s scans events sequentially; want %s:\n%s", read.name, read.index, plan)
		}
		scans := explaintest.IndexScans(t, plan)
		if !slices.ContainsFunc(scans, func(scan explaintest.IndexScan) bool { return scan.Index == read.index }) {
			t.Fatalf("%s reads %v, want an index scan of %s:\n%s", read.name, scans, read.index, plan)
		}
	}
}

// seedEvents fills events with rows no list of this test reads, so the plans above are costed over
// a table worth an index rather than over the handful of rows this fixture writes: rows of a type
// no partial index of this read holds, and as many events of the five types that a person wrote in
// the window to the topics of 20 other sessions, which both partial indexes hold. Without the
// second kind, the window holds this fixture's own events alone, and a read of them by time alone
// costs less than a read by the session's topic, whatever the statement tests. It analyzes after,
// without which the planner costs every index off the same default estimate. The seeded rows are
// published and notify nobody, so no outbox run of this test has anything to do with them.
func (f *answersFixture) seedEvents(t *testing.T, rows int) {
	t.Helper()
	if _, err := f.database.Pool.Exec(context.Background(), `
		insert into events (issue_key, seq, type, actor, payload, notify, published_at, created_at)
		select $1::text, 100000 + n, 'issue.updated', '{"kind":"session","id":"session-seed"}'::jsonb,
		       jsonb_build_object('key', $1::text), false, now(), now() - make_interval(mins => n)
		from generate_series(1, $2::int) n
	`, f.issue, rows); err != nil {
		t.Fatalf("seed %d events: %v", rows, err)
	}
	if _, err := f.database.Pool.Exec(context.Background(), `
		insert into events (issue_key, seq, type, actor, payload, notify, published_at, created_at, published_destinations)
		select $1::text, 100000 + $2::int + n,
		       (array['ask.answered', 'comment.created', 'message.created', 'message.answered', 'ask.resolved'])[1 + n % 5],
		       '{"kind":"user","id":"alice"}'::jsonb, jsonb_build_object('id', gen_random_uuid()::text), false, now(),
		       now() - make_interval(mins => n), array[$3::text || (n % 20)]
		from generate_series(1, $2::int) n
	`, f.issue, rows, contracts.LegacyAgentSubject("session-seed-")); err != nil {
		t.Fatalf("seed %d events of other sessions: %v", rows, err)
	}
	if _, err := f.database.Pool.Exec(context.Background(), "analyze events"); err != nil {
		t.Fatalf("analyze the seeded events: %v", err)
	}
}

// The sessions of the ask-ownership cases, each by the part it plays: A asks, B hears of the ask
// for a reason of its own (the issue's primary document credits it, or the issue is routed to it),
// C follows the ask, and D has no reason to hear of it at all. Being constants, they stand as they
// are in the fixture the reply case writes.
const (
	askSessionA = "session-a"
	askSessionB = "session-b"
	askSessionC = "session-c"
	askSessionD = "session-d"
)

// copiesOf is each envelope of the eventType event about id (its payload's id) that the outbox
// handed p, by the topic it was handed on, failing when one topic was handed it twice.
func (p *recordingOutboxPublisher) copiesOf(t *testing.T, eventType, id string) map[string]contracts.Envelope {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	copies := map[string]contracts.Envelope{}
	for _, item := range p.items {
		var event struct {
			Type    string `json:"type"`
			Payload struct {
				ID any `json:"id"`
			} `json:"payload"`
		}
		if err := json.Unmarshal([]byte(item.Payload), &event); err != nil {
			t.Fatalf("decode the envelope handed on %s: %v", item.Topic, err)
		}
		if event.Type != eventType || event.Payload.ID != id {
			continue
		}
		if _, twice := copies[item.Topic]; twice {
			t.Fatalf("the %s about %s was handed on %s twice", eventType, id, item.Topic)
		}
		copies[item.Topic] = item
	}
	return copies
}

// handedOn is every envelope the outbox handed p on topic, of whichever event.
func (p *recordingOutboxPublisher) handedOn(topic string) []contracts.Envelope {
	p.mu.Lock()
	defer p.mu.Unlock()
	var handed []contracts.Envelope
	for _, item := range p.items {
		if item.Topic == topic {
			handed = append(handed, item)
		}
	}
	return handed
}

// copyAskSessions is the ask_sessions the event an envelope carries holds in its payload, failing
// when it holds none.
func copyAskSessions(t *testing.T, item contracts.Envelope) []string {
	t.Helper()
	var event struct {
		Payload map[string]any `json:"payload"`
	}
	if err := json.Unmarshal([]byte(item.Payload), &event); err != nil {
		t.Fatalf("decode the envelope handed on %s: %v", item.Topic, err)
	}
	sessions, present := askSessionsOf(t, event.Payload)
	if !present {
		t.Fatalf("the copy handed on %s carries no ask_sessions: %s", item.Topic, item.Payload)
	}
	return sessions
}

// refusingOutboxPublisher is a recordingOutboxPublisher behind a server whose maximum payload is
// refusedPast bytes: it refuses every envelope whose payload is longer, with bus.ErrTooLarge (an
// ErrRefused), as the bus refuses one past the server's max payload, and records each envelope it
// accepts. The outbox then sends the refused event's stand-in in its place (outbox's
// standInEnvelope), which it accepts and records.
type refusingOutboxPublisher struct {
	*recordingOutboxPublisher
	refusedPast int
}

func (p *refusingOutboxPublisher) WindowUntil(func() time.Time) bus.Sender { return p }

func (p *refusingOutboxPublisher) PublishAsync(item contracts.Envelope) <-chan error {
	if len(item.Payload) <= p.refusedPast {
		return p.recordingOutboxPublisher.PublishAsync(item)
	}
	refused := make(chan error, 1)
	refused <- fmt.Errorf("%w: a payload of %d bytes against a maximum of %d", bus.ErrTooLarge, len(item.Payload), p.refusedPast)
	return refused
}

func (p *refusingOutboxPublisher) Request(_ string, item contracts.Envelope, _ bus.RequestOptions) <-chan error {
	return p.PublishAsync(item)
}

func (p *refusingOutboxPublisher) PublishStoredAsync(_ string, item contracts.Envelope, _ string) <-chan error {
	return p.PublishAsync(item)
}

// askReplyFixture is packages/contracts/fixtures/ask-reply-recipients.json, which
// TestAnAskReplyIsTheSessionsOwnOnlyForItsAskerAndFollowers writes; that test's doc says what each
// field holds.
type askReplyFixture struct {
	IssueKey string            `json:"issue_key"`
	AskID    string            `json:"ask_id"`
	Sessions map[string]string `json:"sessions"`
	Copies   []askReplyCopy    `json:"copies"`
	StandIn  askReplyStandIn   `json:"stand_in"`
}

// askReplyCopy is one copy of a reply the fixture holds.
type askReplyCopy struct {
	Reply    string             `json:"reply"`
	Reader   *string            `json:"reader"`
	Topic    string             `json:"topic"`
	Relation *string            `json:"relation"`
	Envelope contracts.Envelope `json:"envelope"`
}

// askReplyStandIn is the fixture's stand_in section: a reply on an ask of many owners, too large
// for the bus, as the stand-ins the outbox sent in its place.
type askReplyStandIn struct {
	AskID  string                `json:"ask_id"`
	Owners []string              `json:"owners"`
	Copies []askReplyStandInCopy `json:"copies"`
}

// askReplyStandInCopy is one stand-in of that reply the fixture holds.
type askReplyStandInCopy struct {
	Reader   string             `json:"reader"`
	Topic    string             `json:"topic"`
	Relation string             `json:"relation"`
	Envelope contracts.Envelope `json:"envelope"`
}

// askReplyRecipientsFixture is where that fixture is committed, from this package's directory.
var askReplyRecipientsFixture = filepath.Join("..", "..", "..", "..", "contracts", "fixtures", "ask-reply-recipients.json")

// askReplyVarying matches, in the encoded fixture, each value that differs from one run of the
// case to the next, the value alone being the one group that matched: a uuid; a time, in RFC 3339
// or as an envelope's issued_at in Unix milliseconds; an event's id, which an envelope carries in
// dispatch-<id> (event_id, dedupe_key, trace_id), in source_event_id and in its payload (the event
// as a JSON string, whose quotes the fixture escapes) as id; and the event's seq on its issue.
var askReplyVarying = regexp.MustCompile(`([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})` +
	`|(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2}))` +
	`|"issued_at": (\d+)` +
	`|dispatch-(\d+)|"source_event_id": "(\d+)"|\\"id\\":(\d+)` +
	`|\\"seq\\":(\d+)`)

// askReplyVaryingKinds is the kind of value each group of askReplyVarying matches, by group.
var askReplyVaryingKinds = []string{1: "uuid", 2: "time", 3: "millis", 4: "event", 5: "event", 6: "event", 7: "seq"}

// normalizeAskReplyFixture replaces each value of encoded that askReplyVarying matches with a
// placeholder of the same form, numbered within its kind in order of first appearance, so a value
// that recurs gets the same placeholder each time and every run writes the same bytes: the nth
// uuid is 00000000-0000-4000-8000-<n in 12 digits>, the nth time n seconds past
// 2026-01-01T00:00:00Z (an RFC 3339 time and an issued_at counting on together), and the nth event
// id, or seq, n.
func normalizeAskReplyFixture(encoded []byte) []byte {
	epoch := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	placeholders := map[string]string{}
	counts := map[string]int{}
	placeholder := func(kind, value string) string {
		if known, ok := placeholders[kind+" "+value]; ok {
			return known
		}
		counter := kind
		if kind == "millis" {
			counter = "time"
		}
		counts[counter]++
		n := counts[counter]
		var stand string
		switch kind {
		case "uuid":
			stand = fmt.Sprintf("00000000-0000-4000-8000-%012d", n)
		case "time":
			stand = epoch.Add(time.Duration(n) * time.Second).Format(time.RFC3339)
		case "millis":
			stand = strconv.FormatInt(epoch.Add(time.Duration(n)*time.Second).UnixMilli(), 10)
		default:
			stand = strconv.Itoa(n)
		}
		placeholders[kind+" "+value] = stand
		return stand
	}
	var normalized []byte
	last := 0
	for _, match := range askReplyVarying.FindAllSubmatchIndex(encoded, -1) {
		for group := 1; group < len(askReplyVaryingKinds); group++ {
			start, end := match[2*group], match[2*group+1]
			if start < 0 {
				continue
			}
			normalized = append(normalized, encoded[last:start]...)
			normalized = append(normalized, placeholder(askReplyVaryingKinds[group], string(encoded[start:end]))...)
			last = end
			break
		}
	}
	return append(normalized, encoded[last:]...)
}

// The report's case (dispatch://INFRA-4344): a person's reply in the thread of A's ask, on an issue
// with no route and no claim whose spec B wrote a version of, reaches B by that credit, as it
// reaches A, which asked, and C, which follows the ask, and never D. Every copy names A and C as
// the sessions that own the ask (ask_sessions), and the answers read tells A and C that the reply
// is on their own ask and B only that a person commented on an issue. An asker that left its ask
// is no longer sent a reply as a follower; once it has a reason of its own again (it writes a
// version of the spec too), the reply reaches it and still reads as a reply on its own ask, since
// it wrote the ask.
//
// The same holds for a reply too large for the bus, which the outbox sends each destination as a
// stand-in (payload_omitted) in its place. On a second ask, which seven sessions own, each named
// by a 36-character id, ask_sessions encodes past the 256 bytes a stand-in keeps of any other
// field; every stand-in of a person's reply in its thread still names all seven, and the answers
// read tells each of them that the reply is on its own ask and B, which the reply reaches by its
// credit, that a person commented on an issue.
//
// The test writes the copies it read into packages/contracts/fixtures/ask-reply-recipients.json,
// which envoy-client's ask-reply-recipients.test.ts renders, so the live card is held to the same
// bytes the outbox published. Its shape:
//
//	{
//	  "issue_key": the fixture's issue,
//	  "ask_id":    A's ask,
//	  "sessions":  {"A": ..., "B": ..., "C": ..., "D": ...}, each session's id,
//	  "copies": [{
//	    "reply":    "first" or "third", the reply the copy is of,
//	    "reader":   "A", "B" or "C", the session whose own topic the copy was handed on, or null
//	                on the issue's own topic,
//	    "topic":    the topic the copy was handed on,
//	    "relation": what the reader's answers read calls that reply, or null on the issue's topic,
//	    "envelope": the contracts.Envelope as the outbox handed it to the bus, which is the JSON
//	                renderInbound takes as its raw argument
//	  }, ...],
//	  "stand_in": {
//	    "ask_id": the ask the seven sessions own,
//	    "owners": their ids, as its ask_sessions names them: the asker, then each follower in
//	              the order it joined,
//	    "copies": [{
//	      "reader":   the id of the session whose own topic the stand-in was handed on: each
//	                  owner's, then B's,
//	      "topic":    that topic,
//	      "relation": what the reader's answers read calls the reply,
//	      "envelope": the stand-in as the outbox handed it to the bus, as above
//	    }, ...]
//	  }
//	}
//
// The copies are the first reply's on A's, B's, C's and the issue's topics, then the third
// reply's on A's. Every value that differs between runs is a placeholder of its own form
// (normalizeAskReplyFixture), the same one wherever the value recurs, so each ask_id is the id the
// envelopes carry; the session ids are constants and stand as they are, which is why no owner's
// id has a uuid's shape.
// `go test ./internal/dispatch/api -run '^TestAnAskReplyIsTheSessionsOwnOnlyForItsAskerAndFollowers$' -update`
// rewrites it.
func TestAnAskReplyIsTheSessionsOwnOnlyForItsAskerAndFollowers(t *testing.T) {
	t.Parallel()
	// The one publisher of the fixture's outbox, refusing an event longer than refusedPast as
	// the bus refuses one past the server's maximum payload: every reply below but the long one
	// at the end fits, so it records them as a plain recorder would.
	published := &refusingOutboxPublisher{recordingOutboxPublisher: &recordingOutboxPublisher{}, refusedPast: 4096}
	f := newAnswersFixtureThrough(t, published)
	f.credit(t, answersActor(askSessionB))
	const question = "Which database backs the queue?"
	askID := f.ask(t, askSessionA, question)
	f.follow(t, http.MethodPut, askID, askSessionC)
	owners := []string{askSessionA, askSessionC}
	topicOf := contracts.LegacyAgentSubject
	issueTopic := contracts.LegacyDispatchIssueSubject(f.issue, "comment.created")

	first := f.comment(t, map[string]any{"body": "Which pool size do you need?", "ask_id": askID}, "alice")
	f.publishOutbox(t)
	reached := f.destinations(t, "comment.created", first)
	for _, session := range []string{askSessionA, askSessionB, askSessionC} {
		if !slices.Contains(reached, topicOf(session)) {
			t.Fatalf("the first reply reached %v, want %s's own topic", reached, session)
		}
	}
	if slices.Contains(reached, topicOf(askSessionD)) {
		t.Fatalf("the first reply reached %v, want nothing of %s, which has no reason to hear of it", reached, askSessionD)
	}
	firstCopies := published.copiesOf(t, "comment.created", first)
	for _, topic := range []string{topicOf(askSessionA), topicOf(askSessionB), topicOf(askSessionC), issueTopic} {
		handed, ok := firstCopies[topic]
		if !ok {
			t.Fatalf("the first reply was handed on no copy of %s", topic)
		}
		if got := copyAskSessions(t, handed); !slices.Equal(got, owners) {
			t.Fatalf("the first reply's copy on %s names %v as the ask's own sessions, want %v", topic, got, owners)
		}
	}
	relations := map[string]string{}
	for _, session := range []string{askSessionA, askSessionC} {
		item := f.only(t, session)
		if item.ID != first || item.Relation != model.SessionAnswerRelationRepliedOnYourAsk ||
			item.Ask == nil || item.Ask.ID != askID || item.Ask.Question != question {
			t.Fatalf("%s's item = %+v, want the first reply %s on its own ask %s", session, item, first, askID)
		}
		relations[session] = item.Relation
	}
	// B neither asked nor follows: it reads the reason that delivered the reply, a person's comment
	// on an issue whose spec credits it, and still the ask the reply is in.
	credited := f.only(t, askSessionB)
	if credited.ID != first || credited.Relation != model.SessionAnswerRelationCommentedOnIssue ||
		credited.Ask == nil || credited.Ask.ID != askID || credited.Ask.Question != question {
		t.Fatalf("%s's item = %+v, want the first reply %s as a comment on the issue, in ask %s", askSessionB, credited, first, askID)
	}
	relations[askSessionB] = credited.Relation
	f.empty(t, askSessionD)

	// A leaves its own ask: the next reply is not sent to it as a follower, and its list does not
	// gain the reply, while B and C hear it as they heard the first.
	f.follow(t, http.MethodDelete, askID, askSessionA)
	second := f.comment(t, map[string]any{"body": "Or is the default enough?", "ask_id": askID}, "alice")
	f.publishOutbox(t)
	reached = f.destinations(t, "comment.created", second)
	if slices.Contains(reached, topicOf(askSessionA)) {
		t.Fatalf("the second reply reached %v, want nothing of %s, which left its ask", reached, askSessionA)
	}
	if _, handed := published.copiesOf(t, "comment.created", second)[topicOf(askSessionA)]; handed {
		t.Fatalf("the second reply was handed on %s's own topic after it left its ask", askSessionA)
	}
	if item := f.only(t, askSessionA); item.ID != first {
		t.Fatalf("%s's item = %+v, want the first reply %s alone", askSessionA, item, first)
	}
	for _, reader := range []struct{ session, relation string }{
		{askSessionB, model.SessionAnswerRelationCommentedOnIssue},
		{askSessionC, model.SessionAnswerRelationRepliedOnYourAsk},
	} {
		if !slices.Contains(reached, topicOf(reader.session)) {
			t.Fatalf("the second reply reached %v, want %s's own topic", reached, reader.session)
		}
		listed := f.listInBoth(t, reader.session)
		if listed.Total != 2 || len(listed.Items) != 2 || listed.Items[0].ID != second || listed.Items[1].ID != first {
			t.Fatalf("%s's answers = %+v, want the second reply then the first", reader.session, listed)
		}
		if item := listed.Items[0]; item.Relation != reader.relation || item.Ask == nil || item.Ask.ID != askID {
			t.Fatalf("%s's item = %+v, want the second reply as %s, in ask %s", reader.session, item, reader.relation, askID)
		}
	}

	// A gets a reason of its own, a version of the spec, and the third reply reaches it by that
	// credit. A wrote the ask, so the copy still names it first, and its list reads the reply as
	// one on its own ask.
	f.credit(t, answersActor(askSessionA))
	third := f.comment(t, map[string]any{"body": "Four connections will do.", "ask_id": askID}, "alice")
	f.publishOutbox(t)
	if reached := f.destinations(t, "comment.created", third); !slices.Contains(reached, topicOf(askSessionA)) {
		t.Fatalf("the third reply reached %v, want %s's own topic by its credit on the spec", reached, askSessionA)
	}
	thirdCopy, handed := published.copiesOf(t, "comment.created", third)[topicOf(askSessionA)]
	if !handed {
		t.Fatalf("the third reply was handed on no copy of %s's own topic", askSessionA)
	}
	if got := copyAskSessions(t, thirdCopy); !slices.Equal(got, owners) {
		t.Fatalf("the third reply's copy names %v as the ask's own sessions, want %v: %s wrote the ask", got, owners, askSessionA)
	}
	listed := f.listInBoth(t, askSessionA)
	if listed.Total != 2 || len(listed.Items) != 2 || listed.Items[0].ID != third || listed.Items[1].ID != first {
		t.Fatalf("%s's answers = %+v, want the third reply then the first", askSessionA, listed)
	}
	returned := listed.Items[0]
	if returned.Relation != model.SessionAnswerRelationRepliedOnYourAsk || returned.Ask == nil || returned.Ask.ID != askID {
		t.Fatalf("%s's item = %+v, want the third reply on its own ask %s", askSessionA, returned, askID)
	}

	// D heard of none of it.
	f.empty(t, askSessionD)
	if handed := published.handedOn(topicOf(askSessionD)); len(handed) != 0 {
		t.Fatalf("%s's own topic was handed %d envelopes, want none", askSessionD, len(handed))
	}

	// The reply as a stand-in. A second ask has seven owners, the asker and six followers, each
	// named by a 36-character id with no uuid's shape, so the fixture keeps it as it is. Their
	// ask_sessions encodes past the 256 bytes a stand-in keeps of any other field (outbox's
	// standInPayloadFieldBytes).
	standInOwners := make([]string, 7)
	for i := range standInOwners {
		standInOwners[i] = fmt.Sprintf("session-owner-of-the-stand-in-ask-%02d", i+1)
		if len(standInOwners[i]) != 36 {
			t.Fatalf("owner %q is %d characters, want 36", standInOwners[i], len(standInOwners[i]))
		}
	}
	if encoded, err := json.Marshal(standInOwners); err != nil || len(encoded) <= 256 {
		t.Fatalf("the %d owners' ids encode to %d bytes (%v), want more than the 256 a stand-in keeps of another field",
			len(standInOwners), len(encoded), err)
	}
	const standInQuestion = "Which region do we ship to first?"
	standInAskID := f.ask(t, standInOwners[0], standInQuestion)
	for _, follower := range standInOwners[1:] {
		f.follow(t, http.MethodPut, standInAskID, follower)
	}
	// The fixture's publisher refuses an event longer than refusedPast, as the bus refuses one
	// past the server's maximum payload, and alice's reply is longer: every destination refuses
	// its event, and the outbox sends each the stand-in instead, which the publisher takes.
	standInBody := strings.Repeat("Ship to the region whose queue is nearest. ", 150)
	if len(standInBody) <= published.refusedPast {
		t.Fatalf("a body of %d bytes fits the publisher's %d, so its event is not refused", len(standInBody), published.refusedPast)
	}
	standInReply := f.comment(t, map[string]any{"body": standInBody, "ask_id": standInAskID}, "alice")
	f.publishOutbox(t)
	standInHanded := published.copiesOf(t, "comment.created", standInReply)
	var standInCopies []askReplyStandInCopy
	for _, reader := range append(slices.Clone(standInOwners), askSessionB) {
		want := model.SessionAnswerRelationRepliedOnYourAsk
		if reader == askSessionB {
			want = model.SessionAnswerRelationCommentedOnIssue
		}
		topic := topicOf(reader)
		handed, ok := standInHanded[topic]
		if !ok {
			t.Fatalf("the long reply was handed on no copy of %s's own topic", reader)
		}
		var event struct {
			Payload map[string]any `json:"payload"`
		}
		if err := json.Unmarshal([]byte(handed.Payload), &event); err != nil {
			t.Fatalf("decode the envelope handed on %s: %v", topic, err)
		}
		if _, body := event.Payload["body"]; event.Payload["payload_omitted"] != true || body {
			t.Fatalf("the long reply's copy on %s is no stand-in: payload_omitted %v, body kept %t",
				topic, event.Payload["payload_omitted"], body)
		}
		if got := copyAskSessions(t, handed); !slices.Equal(got, standInOwners) {
			t.Fatalf("the stand-in on %s names %v as the ask's own sessions, want all %d: %v", topic, got, len(standInOwners), standInOwners)
		}
		listed := f.list(t, reader, "")
		index := slices.IndexFunc(listed.Items, func(item displaymodel.SessionAnswerWithTrees) bool { return item.ID == standInReply })
		if index < 0 {
			t.Fatalf("%s's answers = %+v, want the long reply %s among them", reader, listed, standInReply)
		}
		if item := listed.Items[index]; item.Relation != want || item.Ask == nil || item.Ask.ID != standInAskID || item.Ask.Question != standInQuestion {
			t.Fatalf("%s's item = %+v, want the long reply as %s, in ask %s", reader, item, want, standInAskID)
		}
		standInCopies = append(standInCopies, askReplyStandInCopy{Reader: reader, Topic: topic, Relation: want, Envelope: handed})
	}

	fixture := askReplyFixture{
		IssueKey: f.issue,
		AskID:    askID,
		Sessions: map[string]string{"A": askSessionA, "B": askSessionB, "C": askSessionC, "D": askSessionD},
		StandIn:  askReplyStandIn{AskID: standInAskID, Owners: standInOwners, Copies: standInCopies},
	}
	for _, reader := range []struct{ name, session string }{{"A", askSessionA}, {"B", askSessionB}, {"C", askSessionC}} {
		topic := topicOf(reader.session)
		fixture.Copies = append(fixture.Copies, askReplyCopy{
			Reply: "first", Reader: new(reader.name), Topic: topic, Relation: new(relations[reader.session]), Envelope: firstCopies[topic],
		})
	}
	fixture.Copies = append(fixture.Copies,
		askReplyCopy{Reply: "first", Topic: issueTopic, Envelope: firstCopies[issueTopic]},
		askReplyCopy{Reply: "third", Reader: new("A"), Topic: topicOf(askSessionA), Relation: new(returned.Relation), Envelope: thirdCopy},
	)
	encoded, err := json.MarshalIndent(fixture, "", "  ")
	if err != nil {
		t.Fatalf("encode the fixture: %v", err)
	}
	got := normalizeAskReplyFixture(append(encoded, '\n'))
	if *updateFixtures {
		if err := os.WriteFile(askReplyRecipientsFixture, got, 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("wrote %s", askReplyRecipientsFixture)
		return
	}
	const rewrite = "go test ./internal/dispatch/api -run '^TestAnAskReplyIsTheSessionsOwnOnlyForItsAskerAndFollowers$' -update"
	want, err := os.ReadFile(askReplyRecipientsFixture)
	if err != nil {
		t.Fatalf("read %s (%s writes it): %v", askReplyRecipientsFixture, rewrite, err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("%s differs from the copies this run published; when the change is meant, rewrite it with %s:\n%s",
			askReplyRecipientsFixture, rewrite, got)
	}
}

// An answer and a decline of A's asks reach B too, by the issue's route, but only A, which asked,
// and C, which follows both asks, read them as their own: answered_your_ask, and declined_your_ask
// with the words Dispatch wrote for the asking agent beside the person's note. B reads
// answered_an_ask, and declined_an_ask with the person's note alone: those words tell the asker
// to decide its next step, and B asked nothing.
func TestAnAnswerAndADeclineAreTheSessionsOwnOnlyForItsAskerAndFollowers(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	f.route(t, "session:"+askSessionB)
	answeredID := f.ask(t, askSessionA, "Which database backs the queue?")
	declinedID := f.ask(t, askSessionA, "Which region do we ship to first?")
	for _, askID := range []string{answeredID, declinedID} {
		f.follow(t, http.MethodPut, askID, askSessionC)
	}
	f.answer(t, answeredID, []string{"Postgres"}, "Postgres, for the pool.", nil)
	const note = "The vendor owns that date; I do not."
	written := note
	f.decline(t, declinedID, &written)
	f.publishOutbox(t)
	if reached := f.destinations(t, "ask.answered", answeredID); !slices.Contains(reached, contracts.LegacyAgentSubject(askSessionB)) {
		t.Fatalf("the answer reached %v, want %s's own topic by the issue's route", reached, askSessionB)
	}
	if reached := f.destinations(t, "ask.resolved", declinedID); !slices.Contains(reached, contracts.LegacyAgentSubject(askSessionB)) {
		t.Fatalf("the decline reached %v, want %s's own topic by the issue's route", reached, askSessionB)
	}

	for _, reader := range []struct {
		session, answered, declined, words string
	}{
		{askSessionA, model.SessionAnswerRelationAnsweredYourAsk, model.SessionAnswerRelationDeclinedYourAsk, model.DeclineDispatchWords},
		{askSessionC, model.SessionAnswerRelationAnsweredYourAsk, model.SessionAnswerRelationDeclinedYourAsk, model.DeclineDispatchWords},
		{askSessionB, model.SessionAnswerRelationAnsweredAnAsk, model.SessionAnswerRelationDeclinedAnAsk, ""},
	} {
		listed := f.listInBoth(t, reader.session)
		// Newest first: the decline, then the answer.
		if listed.Total != 2 || len(listed.Items) != 2 || listed.Items[0].ID != declinedID || listed.Items[1].ID != answeredID {
			t.Fatalf("%s's answers = %+v, want the decline of %s then the answer to %s", reader.session, listed, declinedID, answeredID)
		}
		// Each item is checked on its own, so a session that reads both wrongly is told both.
		declined, answered := listed.Items[0], listed.Items[1]
		if answered.Kind != model.SessionAnswerKindAnswer || answered.Relation != reader.answered ||
			answered.Text != "Postgres, for the pool." || answered.DispatchWords != "" || answered.Ask == nil || answered.Ask.ID != answeredID {
			t.Errorf("%s's answer item = kind %s, relation %s, text %q, dispatch_words %q, ask %+v; want the answer to %s as %s, with no dispatch_words",
				reader.session, answered.Kind, answered.Relation, answered.Text, answered.DispatchWords, answered.Ask, answeredID, reader.answered)
		}
		if declined.Kind != model.SessionAnswerKindDeclined || declined.Relation != reader.declined ||
			declined.Text != note || declined.DispatchWords != reader.words || declined.Ask == nil || declined.Ask.ID != declinedID {
			t.Errorf("%s's decline item = kind %s, relation %s, text %q, dispatch_words %q, ask %+v; want the decline of %s as %s, with the note and dispatch_words %q",
				reader.session, declined.Kind, declined.Relation, declined.Text, declined.DispatchWords, declined.Ask, declinedID, reader.declined, reader.words)
		}
	}
}

// listInBoth is session's list as f.list reads it with no query, failing unless GET
// /api/v2/agents/{session_id}/answers, with its own defaults, answers the same items and total:
// both read sessionanswers.List, so each tells the session the same thing about whose ask an
// item is on.
func (f *answersFixture) listInBoth(t *testing.T, session string) displaymodel.SessionAnswersResponse {
	t.Helper()
	listed := f.list(t, session, "")
	response := dispatchRequest(t, f.handler, http.MethodGet, "/api/v2/agents/"+session+"/answers", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("list %s answers on /api/v2: status=%d body=%s", session, response.Code, response.Body.String())
	}
	paged := decodeBody[sessionAnswersV2](t, response)
	v1Items, err := json.Marshal(listed.Items)
	if err != nil {
		t.Fatalf("encode %s's /api/v1 items: %v", session, err)
	}
	v2Items, err := json.Marshal(paged.Items)
	if err != nil {
		t.Fatalf("encode %s's /api/v2 items: %v", session, err)
	}
	if paged.Total != listed.Total || !bytes.Equal(v2Items, v1Items) {
		t.Fatalf("%s's /api/v2 answers = total %d, items %s; want the /api/v1 total %d and items %s",
			session, paged.Total, v2Items, listed.Total, v1Items)
	}
	return listed
}
