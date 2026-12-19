package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// The reviewer of PRIV-1, a private project's role, and the live session that holds it.
const (
	privateReviewer    = "legion-priv-priv-1-reviewer"
	privateHeldSession = "priv-held-session"
	restrictedWriter   = "carol@example.com"
)

// agentListener is a stand-in Envoy listener whose sessions are each live and hold the roles it was
// given: it answers the list of them (GET /v1/sessions), which the route roster reads, and the
// record of one (GET /v1/registry/<id>), and counts each. While down is set it answers both 503,
// as a listener that cannot answer does.
type agentListener struct {
	url          string
	down         atomic.Bool
	listReads    atomic.Int64
	sessionReads atomic.Int64
}

// newAgentListener is an agentListener holding a live session of each id roles names, holding the
// roles it names.
func newAgentListener(t *testing.T, roles map[string][]string) *agentListener {
	t.Helper()
	listener := &agentListener{}
	row := func(id string) map[string]any {
		return map[string]any{
			"session_id": id, "title": "agent " + id, "machine_id": "m1", "host": "m1",
			"capabilities": []string{"aside", "btw", "steer"}, "topics": []string{}, "roles": append([]string{}, roles[id]...),
			"last_seen": time.Now().UnixMilli(), "state": "live",
		}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			listener.listReads.Add(1)
			if listener.down.Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			rows := []map[string]any{}
			for id := range roles {
				rows = append(rows, row(id))
			}
			_ = json.NewEncoder(w).Encode(rows)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/"):
			listener.sessionReads.Add(1)
			if listener.down.Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			id := strings.TrimPrefix(r.URL.Path, "/v1/registry/")
			if _, held := roles[id]; !held {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":"no live session ` + id + `","state":"gone"}`))
				return
			}
			_ = json.NewEncoder(w).Encode(row(id))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not found"}`))
		}
	}))
	testcleanup.Add(t, server.Close)
	listener.url = server.URL
	return listener
}

// privateAgentListener is an agentListener holding priv-held-session, live and holding the
// reviewer of PRIV-1, and no other session.
func privateAgentListener(t *testing.T) string {
	t.Helper()
	return newAgentListener(t, map[string][]string{privateHeldSession: {privateReviewer}}).url
}

// reachJudgment is the judge cmd/dispatch hands the outbox (api.Background.WriterJudge), of a
// Dispatch API server of its own on database and broker whose listener is listenerURL.
func reachJudgment(t *testing.T, database *store.Store, broker *events.Broker, listenerURL string) func(context.Context, model.Actor, *string, *string) func(model.Route) (bool, error) {
	t.Helper()
	documents := docs.New(docs.Deps{Store: database, Events: broker, Origins: text.NewOrigins("https://dispatch.example"), Settle: 20 * time.Millisecond})
	t.Cleanup(func() {
		if err := documents.Shutdown(context.Background()); err != nil {
			t.Errorf("shut down the document service: %v", err)
		}
	})
	tokens, err := auth.ParseSharedAgentTokens("agent-token")
	if err != nil {
		t.Fatalf("parse agent token: %v", err)
	}
	accountToken := filepath.Join(t.TempDir(), "envoy-account-token")
	if err := os.WriteFile(accountToken, []byte("dispatch-account-token"), 0o600); err != nil {
		t.Fatalf("write the listener account token: %v", err)
	}
	people := peoplestore.NewPgPeopleStore(database.Pool, auth.SingleSigningKey("signing-key"), nil)
	apiDeps, err := api.NewDeps(api.DepsInput{
		Store: database, Identity: identity.HeaderIdentity{People: people},
		AgentTokens: tokens, ServerURL: "https://dispatch.example", Docs: documents, Events: broker,
		EnvoyURL: listenerURL, EnvoyAccountTokenFile: accountToken,
	})
	if err != nil {
		t.Fatalf("API dependencies: %v", err)
	}
	background := api.Register(http.NewServeMux(), t.Context(), apiDeps)
	t.Cleanup(background.Wait)
	return background.WriterJudge
}

// seedPrivateProject makes PRIV, a private project bob owns, beside the issue's project TT, and
// lists carol, a restricted member, on TT alone: she sees TT and not PRIV.
func seedPrivateProject(t *testing.T, database *store.Store, broker *events.Broker) {
	t.Helper()
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('PRIV', 'Private', 'alice')`); err != nil {
		t.Fatalf("create PRIV: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into people (email, member_kind) values ('bob', 'full'), ($1, 'restricted')
		on conflict (email) do update set member_kind = excluded.member_kind`, restrictedWriter); err != nil {
		t.Fatalf("seed bob and carol: %v", err)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the access writes: %v", err)
	}
	defer tx.Rollback(ctx)
	by := model.Actor{Kind: "user", ID: "alice"}
	if _, _, err := access.SetOwner(ctx, tx, broker, "PRIV", "bob", by); err != nil {
		t.Fatalf("give PRIV to bob: %v", err)
	}
	if _, _, err := access.SetVisibility(ctx, tx, broker, "PRIV", model.ProjectPrivate, by); err != nil {
		t.Fatalf("make PRIV private: %v", err)
	}
	if _, _, err := access.AddPrincipal(ctx, tx, broker, "TT", access.PrincipalPerson, restrictedWriter, by); err != nil {
		t.Fatalf("list carol on TT: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the access writes: %v", err)
	}
}

// topicsOfEvent is the topics publisher published the event eventID to.
func topicsOfEvent(publisher *recordingPublisher, eventID int64) []string {
	var topics []string
	for _, item := range publisher.all() {
		var published struct {
			ID int64 `json:"id"`
		}
		if err := json.Unmarshal([]byte(item.Payload), &published); err == nil && published.ID == eventID {
			topics = append(topics, item.Topic)
		}
	}
	return topics
}

// toSession is whether topics holds a copy to sessionID's own subject (contracts.AgentSubject).
func toSession(topics []string, sessionID string) bool {
	return slices.ContainsFunc(topics, func(topic string) bool { return strings.HasSuffix(topic, "."+sessionID) })
}

// privateReviewerTopic is the topic a copy through the reviewer of PRIV-1's route goes to here.
const privateReviewerTopic = "notifications.role." + privateReviewer

// The outbox sends an event's copy through the issue's route and an ask's follower only where the
// event's writer may reach that route, judged when it publishes by the API server's own rule
// (Deps.WriterJudge, which cmd/dispatch passes as api.Background.WriterJudge). T-1 is routed
// to the reviewer of PRIV-1, a role of a private project bob owns, and priv-held-session, the live
// session that holds that role, follows an ask of T-1. Carol, a restricted member listed on T-1's
// project alone, and bob each reply in the ask's thread, and each takes priv-held-session off the
// ask's followers (an ask.follower_removed of theirs, as one written before the follower routes
// judged an unfollow). The outbox publishes all four. Carol's reply goes neither to the role nor
// to priv-held-session, and her unfollow does not reach priv-held-session; bob's reply goes to
// both, and his unfollow reaches it, the controls. With the judgment taken out of the send
// (eventDestinations' copyReach), carol's reply and unfollow reach them too.
func TestThePublishedCopiesOfAWritersEventGoToNoRouteTheWriterMayNotReach(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	route := "role:" + privateReviewer
	seedIssue(t, database, "T-1", &route)
	seedPrivateProject(t, database, broker)
	askID := seedAsk(t, database, "T-1", model.Actor{Kind: "session", ID: "session-asker"}, "Which region goes first?")
	seedFollower(t, database, askID, privateHeldSession)
	judgment := reachJudgment(t, database, broker, privateAgentListener(t))
	reply := func(writer, commentID string) int64 {
		t.Helper()
		return appendEvent(t, database, broker, model.Event{
			IssueKey: new("T-1"), Type: "comment.created", Notify: true, Actor: model.Actor{Kind: "user", ID: writer},
			Payload: map[string]any{"id": commentID, "ask_id": askID, "body": writer + "'s words."},
		}).ID
	}
	unfollow := func(writer string) int64 {
		t.Helper()
		by := model.Actor{Kind: "user", ID: writer}
		return appendEvent(t, database, broker, model.Event{
			IssueKey: new("T-1"), Type: "ask.follower_removed", Notify: true, Actor: by,
			Payload: map[string]any{"ask_id": askID, "session_id": privateHeldSession, "by": by},
		}).ID
	}
	carols := reply(restrictedWriter, "00000000-0000-4000-8000-00000000000c")
	bobs := reply("bob", "00000000-0000-4000-8000-00000000000b")
	carolsUnfollow, bobsUnfollow := unfollow(restrictedWriter), unfollow("bob")
	publisher := &recordingPublisher{}
	stop := runDeps(t, withHeldRoles(Deps{
		Store: database, Publisher: publisher, Broker: broker, Listen: database.Pool.Listener, WriterJudge: judgment,
	}))
	defer stop()
	waitFor(t, "the four events' publication", func() bool {
		for _, id := range []int64{carols, bobs, carolsUnfollow, bobsUnfollow} {
			if publishedAt(t, database, id) == nil {
				return false
			}
		}
		return true
	})
	if topics := topicsOfEvent(publisher, bobs); !slices.Contains(topics, privateReviewerTopic) || !toSession(topics, privateHeldSession) {
		t.Errorf("bob's reply went to %v, want %s and %s's subject among them", topics, privateReviewerTopic, privateHeldSession)
	}
	if topics := topicsOfEvent(publisher, carols); slices.Contains(topics, privateReviewerTopic) || toSession(topics, privateHeldSession) {
		t.Errorf("carol's reply went to %v, want neither %s nor %s's subject", topics, privateReviewerTopic, privateHeldSession)
	}
	if topics := topicsOfEvent(publisher, bobsUnfollow); !toSession(topics, privateHeldSession) {
		t.Errorf("bob's unfollow went to %v, want %s's subject among them", topics, privateHeldSession)
	}
	if topics := topicsOfEvent(publisher, carolsUnfollow); toSession(topics, privateHeldSession) {
		t.Errorf("carol's unfollow went to %v, want no copy to %s's subject", topics, privateHeldSession)
	}
}

// A comment's copy to a session its thread or its document names - a session that wrote in the
// thread, one the comment's document credits, the thread's first writer told of its resolution -
// goes only where the comment's writer may reach that session, as a copy through a follow does:
// a private project's agent that wrote in a public issue's thread, or wrote its document, is no
// way for a writer who may not reach it. priv-held-session, the live holder of the reviewer of
// PRIV-1, starts a thread on T-1 and writes T-1's document. Carol, a restricted member listed on
// T-1's project alone, replies in the thread, comments on the document and resolves the thread:
// none of the three reaches priv-held-session. Bob, PRIV's owner, does the same three, the
// control: each reaches it.
func TestACommentReachesNoThreadWriterOrDocumentAuthorItsWriterMayNotReach(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	seedPrivateProject(t, database, broker)
	agent := model.Actor{Kind: "session", ID: privateHeldSession}
	root := seedComment(t, database, "T-1", agent, "Which region goes first?", nil)
	document := seedDocument(t, database, new("T-1"), "notes", agent, []model.Actor{agent})
	judgment := reachJudgment(t, database, broker, privateAgentListener(t))
	writes := func(writer string) map[string]int64 {
		t.Helper()
		by := model.Actor{Kind: "user", ID: writer}
		reply := seedComment(t, database, "T-1", by, writer+"'s reply.", &root)
		onDocument := seedComment(t, database, "T-1", by, writer+"'s comment.", nil)
		return map[string]int64{
			"reply in the thread": appendEvent(t, database, broker, model.Event{
				IssueKey: new("T-1"), Type: "comment.created", Notify: true, Actor: by,
				Payload: map[string]any{"id": reply, "reply_to": root, "body": writer + "'s reply."},
			}).ID,
			"comment on the document": appendEvent(t, database, broker, model.Event{
				IssueKey: new("T-1"), Type: "comment.created", Notify: true, Actor: by,
				Payload: map[string]any{"id": onDocument, "anchor": anchorOn(document), "body": writer + "'s comment."},
			}).ID,
			"resolution of the thread": appendEvent(t, database, broker, model.Event{
				IssueKey: new("T-1"), Type: "comment.resolved", Notify: true, Actor: by,
				Payload: map[string]any{"id": root},
			}).ID,
		}
	}
	carols, bobs := writes(restrictedWriter), writes("bob")
	publisher := &recordingPublisher{}
	stop := runDeps(t, withHeldRoles(Deps{
		Store: database, Publisher: publisher, Broker: broker, Listen: database.Pool.Listener, WriterJudge: judgment,
	}))
	defer stop()
	waitFor(t, "the six events' publication", func() bool {
		for _, written := range []map[string]int64{carols, bobs} {
			for _, id := range written {
				if publishedAt(t, database, id) == nil {
					return false
				}
			}
		}
		return true
	})
	for what, id := range bobs {
		if topics := topicsOfEvent(publisher, id); !toSession(topics, privateHeldSession) {
			t.Errorf("bob's %s went to %v, want %s's subject among them", what, topics, privateHeldSession)
		}
	}
	for what, id := range carols {
		if topics := topicsOfEvent(publisher, id); toSession(topics, privateHeldSession) {
			t.Errorf("carol's %s went to %v, want no copy to %s's subject", what, topics, privateHeldSession)
		}
	}
}

// The issue's session claimant, the author of the message a message replies to, and the sessions
// a document credits when a person's edit of it ends are judged by the event's writer like every
// other session copy (destinations.addDestination, copyReach). priv-held-session, the live holder
// of the reviewer of PRIV-1, claims T-1, writes a message on it and writes T-1's document. Carol,
// a restricted member listed on T-1's project alone, comments on T-1, replies to the agent's
// message and edits the document: none of the three reaches priv-held-session. Bob, PRIV's owner,
// does the same three, the control: each reaches it.
func TestTheClaimantTheRepliedToAuthorAndADocumentsCreditsAreJudgedByTheWriter(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	seedPrivateProject(t, database, broker)
	agent := model.Actor{Kind: "session", ID: privateHeldSession}
	if _, err := database.Pool.Exec(context.Background(),
		`update issues set claimed_by = jsonb_build_object('kind', 'session', 'id', $2::text), claimed_at = now() where key = $1`,
		"T-1", privateHeldSession); err != nil {
		t.Fatalf("claim T-1 for %s: %v", privateHeldSession, err)
	}
	message := seedMessage(t, database, "T-1", agent, "Which region goes first?", nil)
	document := seedDocument(t, database, new("T-1"), "notes", agent, []model.Actor{agent})
	judgment := reachJudgment(t, database, broker, privateAgentListener(t))
	writes := func(writer, commentID, replyID string) map[string]int64 {
		t.Helper()
		by := model.Actor{Kind: "user", ID: writer}
		return map[string]int64{
			"comment on the claimed issue": appendEvent(t, database, broker, model.Event{
				IssueKey: new("T-1"), Type: "comment.created", Notify: true, Actor: by,
				Payload: map[string]any{"id": commentID, "body": writer + "'s comment."},
			}).ID,
			"reply to the agent's message": appendEvent(t, database, broker, model.Event{
				IssueKey: new("T-1"), Type: "message.created", Notify: true, Actor: by,
				Payload: map[string]any{"id": replyID, "in_reply_to": message, "body": writer + "'s reply."},
			}).ID,
			"edit of the agent's document": appendEvent(t, database, broker, model.Event{
				IssueKey: new("T-1"), Type: "artifact.human_edited", Notify: true, Actor: by,
				Payload: map[string]any{"artifact_id": document, "name": "notes.md", "from_version": 1, "to_version": 2, "editors": []any{writer}},
			}).ID,
		}
	}
	carols := writes(restrictedWriter, "00000000-0000-4000-8000-0000000000c1", "00000000-0000-4000-8000-0000000000c2")
	bobs := writes("bob", "00000000-0000-4000-8000-0000000000b1", "00000000-0000-4000-8000-0000000000b2")
	publisher := &recordingPublisher{}
	stop := runDeps(t, withHeldRoles(Deps{
		Store: database, Publisher: publisher, Broker: broker, Listen: database.Pool.Listener, WriterJudge: judgment,
	}))
	defer stop()
	waitFor(t, "the six events' publication", func() bool {
		for _, written := range []map[string]int64{carols, bobs} {
			for _, id := range written {
				if publishedAt(t, database, id) == nil {
					return false
				}
			}
		}
		return true
	})
	for what, id := range bobs {
		if topics := topicsOfEvent(publisher, id); !toSession(topics, privateHeldSession) {
			t.Errorf("bob's %s went to %v, want %s's subject among them", what, topics, privateHeldSession)
		}
	}
	for what, id := range carols {
		if topics := topicsOfEvent(publisher, id); toSession(topics, privateHeldSession) {
			t.Errorf("carol's %s went to %v, want no copy to %s's subject", what, topics, privateHeldSession)
		}
	}
}

// Every copy the publisher sends to a session's or a role's own subject passes the one judgment of
// its writer's reach (destinations.addDestination), whichever route named it. The judgment here
// answers "not reached" for every route and records each it is asked: an event of every route kind
// the publisher has - the issue's route to a session and to a role, the issue's claimant, an ask's
// follower, a thread's writer, a document's credit under a comment, the thread's first writer of
// its resolution, the session a follow event names, the author of a replied-to message and the
// credits of an edited document - publishes to no session's or role's subject, and the judgment
// was asked of every one of those routes. A route added later that sends around the judgment
// publishes to a session here (TestOnlyAddDestinationAppendsADestination holds the code to one
// door).
func TestEverySessionAndRoleCopyPassesTheOneJudgment(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", new("session:routed-session"))
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		update issues set claimed_by = '{"kind": "session", "id": "claimant-session"}', claimed_at = now() where key = 'T-1';
		insert into issues (key, project_key, number, title, created_by, rank, route)
		values ('T-2', 'TT', 2, 'Second', '{"kind":"user","id":"alice"}', 'V', 'role:legion-tt-t-2-reviewer')
	`); err != nil {
		t.Fatalf("claim T-1 and route T-2: %v", err)
	}
	askID := seedAsk(t, database, "T-1", model.Actor{Kind: "session", ID: "asker-session"}, "Which region goes first?")
	root := seedComment(t, database, "T-1", model.Actor{Kind: "session", ID: "writer-session"}, "Root.", nil)
	document := seedDocument(t, database, new("T-2"), "notes", model.Actor{Kind: "session", ID: "author-session"},
		[]model.Actor{{Kind: "session", ID: "author-session"}})
	message := seedMessage(t, database, "T-1", model.Actor{Kind: "session", ID: "messenger-session"}, "Status?", nil)
	var asked sync.Map
	judgment := func(context.Context, model.Actor, *string, *string) func(model.Route) (bool, error) {
		return func(route model.Route) (bool, error) {
			asked.Store(route.Kind+":"+route.ID, true)
			return false, nil
		}
	}
	by := model.Actor{Kind: "user", ID: "bob"}
	var ids []int64
	for _, event := range []model.Event{
		{IssueKey: new("T-1"), Type: "comment.created", Payload: map[string]any{"id": "00000000-0000-4000-8000-000000000001", "body": "On T-1."}},
		{IssueKey: new("T-2"), Type: "comment.created", Payload: map[string]any{"id": "00000000-0000-4000-8000-000000000002", "body": "On T-2."}},
		{IssueKey: new("T-1"), Type: "comment.created", Payload: map[string]any{"id": "00000000-0000-4000-8000-000000000003", "ask_id": askID, "body": "To the ask."}},
		{IssueKey: new("T-1"), Type: "comment.created", Payload: map[string]any{"id": "00000000-0000-4000-8000-000000000004", "reply_to": root, "body": "In the thread."}},
		{IssueKey: new("T-2"), Type: "comment.created", Payload: map[string]any{"id": "00000000-0000-4000-8000-000000000005", "anchor": anchorOn(document), "body": "On the document."}},
		{IssueKey: new("T-1"), Type: "comment.resolved", Payload: map[string]any{"id": root}},
		{IssueKey: new("T-1"), Type: "thread.follower_added", Payload: map[string]any{"comment_id": root, "session_id": "follower-session", "by": by}},
		{IssueKey: new("T-1"), Type: "message.created", Payload: map[string]any{"id": "00000000-0000-4000-8000-000000000006", "in_reply_to": message, "body": "A reply."}},
		{IssueKey: new("T-2"), Type: "artifact.human_edited", Payload: map[string]any{"artifact_id": document, "name": "notes.md", "from_version": 1, "to_version": 2, "editors": []any{"bob"}}},
	} {
		event.Actor, event.Notify = by, true
		ids = append(ids, appendEvent(t, database, broker, event).ID)
	}
	publisher := &recordingPublisher{}
	stop := runDeps(t, withHeldRoles(Deps{
		Store: database, Publisher: publisher, Broker: broker, Listen: database.Pool.Listener, WriterJudge: judgment,
	}))
	defer stop()
	waitFor(t, "every event's publication", func() bool {
		for _, id := range ids {
			if publishedAt(t, database, id) == nil {
				return false
			}
		}
		return true
	})
	for _, item := range publisher.all() {
		if strings.HasPrefix(item.Topic, contracts.AgentTopicPrefix) || strings.HasPrefix(item.Topic, contracts.RoleTopicPrefix) {
			t.Errorf("a copy went to %s though the judgment reached no route", item.Topic)
		}
	}
	for _, route := range []string{
		"session:routed-session", "role:legion-tt-t-2-reviewer", "session:claimant-session", "session:asker-session",
		"session:writer-session", "session:author-session", "session:follower-session", "session:messenger-session",
	} {
		if _, judged := asked.Load(route); !judged {
			t.Errorf("the judgment was never asked of %s", route)
		}
	}
}

// Every destination of an event enters its list through destinations.addDestination, the door the
// judgment of the writer's reach stands at: no other code of the package appends to a
// destinations' list, so no route can send a session or a role a copy around that judgment.
func TestOnlyAddDestinationAppendsADestination(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatalf("list the package's files: %v", err)
	}
	var appends []string
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, declared := range file.Decls {
			function, ok := declared.(*ast.FuncDecl)
			if !ok || function.Body == nil {
				continue
			}
			ast.Inspect(function.Body, func(node ast.Node) bool {
				assign, ok := node.(*ast.AssignStmt)
				if !ok {
					return true
				}
				for _, target := range assign.Lhs {
					if selector, ok := target.(*ast.SelectorExpr); ok && selector.Sel.Name == "list" {
						appends = append(appends, name+":"+function.Name.Name)
					}
				}
				return true
			})
		}
	}
	if !slices.Equal(appends, []string{"publisher.go:addDestination"}) {
		t.Fatalf("a destinations' list is assigned in %v, want in publisher.go:addDestination alone", appends)
	}
}

// The three sessions of the outage case: an agent whose id reads as an agent's, one whose id holds
// an '=' - a key the listener's registry takes and a session id Legion's own fixed consumer names
// carry - and a person's own session, whose id holds an '@'. The first two hold the reviewer of
// PRIV-1; the person's session holds no role.
const (
	agentSession    = "agent-session"
	oddAgentSession = "priv=held"
	personSession   = "carol@desk"
)

// While the listener does not answer, no copy of a writer who does not see every project goes to a
// session: the roster cannot clear one, and the id alone says nothing - the listener's registry
// takes a session id of any key of its bucket, '=' among them, and a Legion agent's id may hold
// one - so each session copy waits and the event backs off with it still owed. agent-session and
// priv=held, both live holders of PRIV-1's reviewer, and carol@desk wrote in a thread of T-1.
// Carol, a restricted member listed on T-1's project alone, replies there. In the outage, the
// listener answers 503 until her reply has backed off: it reached none of the three and is
// unpublished; once the listener answers, the reply is published to carol@desk, and to neither
// holder of the private role, which carol may not reach. The control, with the listener answering
// throughout: the reply is published at its first attempt, to carol@desk alone.
func TestAListenerOutageHoldsBackEverySessionCopyOfAWriterWhoSeesNotEveryProject(t *testing.T) {
	t.Parallel()
	for _, outage := range []bool{true, false} {
		t.Run(map[bool]string{true: "a listener outage", false: "the listener answering"}[outage], func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			broker := events.NewBroker()
			seedIssue(t, database, "T-1", nil)
			seedPrivateProject(t, database, broker)
			listener := newAgentListener(t, map[string][]string{
				agentSession:    {privateReviewer},
				oddAgentSession: {privateReviewer},
			})
			listener.down.Store(outage)
			root := seedComment(t, database, "T-1", model.Actor{Kind: "session", ID: personSession}, "Root.", nil)
			for _, writer := range []string{agentSession, oddAgentSession} {
				seedComment(t, database, "T-1", model.Actor{Kind: "session", ID: writer}, writer+"'s reply.", &root)
			}
			carol := model.Actor{Kind: "user", ID: restrictedWriter}
			reply := seedComment(t, database, "T-1", carol, "Carol's reply.", &root)
			comment := appendEvent(t, database, broker, model.Event{
				IssueKey: new("T-1"), Type: "comment.created", Notify: true, Actor: carol,
				Payload: map[string]any{"id": reply, "reply_to": root, "body": "Carol's reply."},
			}).ID
			judgment := reachJudgment(t, database, broker, listener.url)
			publisher := &recordingPublisher{}
			stop := runDeps(t, withHeldRoles(Deps{
				Store: database, Publisher: publisher, Broker: broker, Listen: database.Pool.Listener, WriterJudge: judgment,
			}))
			defer stop()
			if outage {
				waitFor(t, "the reply's first attempt", func() bool {
					var attempts int
					var published bool
					if err := database.Pool.QueryRow(context.Background(),
						`select attempt_count, published_at is not null from events where id = $1`, comment).Scan(&attempts, &published); err != nil {
						t.Fatalf("read the reply's attempts: %v", err)
					}
					return attempts > 0 || published
				})
				topics := topicsOfEvent(publisher, comment)
				reached := slices.DeleteFunc([]string{agentSession, oddAgentSession, personSession},
					func(session string) bool { return !toSession(topics, session) })
				if published := publishedAt(t, database, comment); published != nil || len(reached) != 0 {
					t.Fatalf("in the outage the reply was published at %v to %v, reaching %v; want it backed off with no session copy", published, topics, reached)
				}
				listener.down.Store(false)
			}
			waitFor(t, "the reply's publication", func() bool { return publishedAt(t, database, comment) != nil })
			topics := topicsOfEvent(publisher, comment)
			if !toSession(topics, personSession) {
				t.Errorf("the reply went to %v, want %s's subject among them", topics, personSession)
			}
			for _, held := range []string{agentSession, oddAgentSession} {
				if toSession(topics, held) {
					t.Errorf("the reply went to %v, want no copy to %s, which holds a role carol may not reach", topics, held)
				}
			}
		})
	}
}

// The judgment of an event's copies reads the listener once, however many sessions they go to:
// bob's reply in a thread four sessions wrote in, each live in the listener's list, reaches all
// four, and the listener was read once for them - its list of sessions (GET /v1/sessions), which the
// route roster keeps - with no read of any one session's record (GET /v1/registry/<id>).
func TestAnEventsSessionCopiesCostOneListenerRead(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	seedPrivateProject(t, database, broker)
	writers := []string{"writer-a", "writer-b", "writer-c", "writer-d"}
	roles := map[string][]string{}
	for _, writer := range writers {
		roles[writer] = nil
	}
	listener := newAgentListener(t, roles)
	root := seedComment(t, database, "T-1", model.Actor{Kind: "session", ID: writers[0]}, "Root.", nil)
	for _, writer := range writers[1:] {
		seedComment(t, database, "T-1", model.Actor{Kind: "session", ID: writer}, writer+"'s reply.", &root)
	}
	bob := model.Actor{Kind: "user", ID: "bob"}
	reply := seedComment(t, database, "T-1", bob, "Bob's reply.", &root)
	comment := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "comment.created", Notify: true, Actor: bob,
		Payload: map[string]any{"id": reply, "reply_to": root, "body": "Bob's reply."},
	}).ID
	judgment := reachJudgment(t, database, broker, listener.url)
	listReads, sessionReads := listener.listReads.Load(), listener.sessionReads.Load()
	publisher := &recordingPublisher{}
	stop := runDeps(t, withHeldRoles(Deps{
		Store: database, Publisher: publisher, Broker: broker, Listen: database.Pool.Listener, WriterJudge: judgment,
	}))
	defer stop()
	waitFor(t, "the reply's publication", func() bool { return publishedAt(t, database, comment) != nil })
	topics := topicsOfEvent(publisher, comment)
	for _, writer := range writers {
		if !toSession(topics, writer) {
			t.Errorf("bob's reply went to %v, want %s's subject among them", topics, writer)
		}
	}
	if reads := listener.sessionReads.Load() - sessionReads; reads != 0 {
		t.Errorf("the judgment read %d sessions' records one by one, want none", reads)
	}
	if reads := listener.listReads.Load() - listReads; reads > 1 {
		t.Errorf("the judgment read the listener's list %d times for one event, want at most once", reads)
	}
}

// A judgment of a writer's reach that fails holds the event back with its copy through the route
// still owed, as a failed read does, and the copy goes once a later attempt's judgment answers: it
// is never read as "not reached", which would drop the copy for good. T-1 is routed to the
// reviewer of PRIV-1, and the judgment answers an error until the test lets it answer that bob
// reaches the role. The outbox backs bob's comment off unpublished, with no copy to the role, and
// once the judgment answers, publishes it to the role. With the judgment taken out of the send
// (eventDestinations' copyReach), the comment is published to the role at its first attempt.
func TestAJudgmentThatFailsHoldsTheEventWithItsCopyStillOwed(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	route := "role:" + privateReviewer
	seedIssue(t, database, "T-1", &route)
	var answers atomic.Bool
	judgment := func(context.Context, model.Actor, *string, *string) func(model.Route) (bool, error) {
		return func(model.Route) (bool, error) {
			if !answers.Load() {
				return false, errors.New("the listener did not answer")
			}
			return true, nil
		}
	}
	comment := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "comment.created", Notify: true, Actor: model.Actor{Kind: "user", ID: "bob"},
		Payload: map[string]any{"id": "00000000-0000-4000-8000-0000000000b0", "body": "bob's words."},
	}).ID
	publisher := &recordingPublisher{}
	stop := runDeps(t, withHeldRoles(Deps{
		Store: database, Publisher: publisher, Broker: broker, Listen: database.Pool.Listener, WriterJudge: judgment,
	}))
	defer stop()
	waitFor(t, "the comment's first attempt", func() bool {
		var attempts int
		var published bool
		if err := database.Pool.QueryRow(context.Background(),
			`select attempt_count, published_at is not null from events where id = $1`, comment).Scan(&attempts, &published); err != nil {
			t.Fatalf("read the comment's attempts: %v", err)
		}
		return attempts > 0 || published
	})
	if published, topics := publishedAt(t, database, comment), topicsOfEvent(publisher, comment); published != nil || slices.Contains(topics, privateReviewerTopic) {
		t.Fatalf("the comment whose judgment failed was published at %v to %v, want it backed off with no copy to %s", published, topics, privateReviewerTopic)
	}
	answers.Store(true)
	waitFor(t, "the comment's publication once the judgment answers", func() bool { return publishedAt(t, database, comment) != nil })
	if topics := topicsOfEvent(publisher, comment); !slices.Contains(topics, privateReviewerTopic) {
		t.Fatalf("the comment went to %v once the judgment answered, want %s among them", topics, privateReviewerTopic)
	}
}
