//go:build testhooks

package conversations_test

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	wireevents "github.com/sjawhar/envoy/dispatchwire/events"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	apiMoveAccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	dave        = "dave@example.com"
	vaultWords  = "words that only VAULT may read"
	vaultAgent  = "01a0e090-4848-7473-acc5-0000000000aa"
	openAgent   = "01a0e090-4848-7473-acc5-0000000000bb"
	absentAgent = "01a0e090-4848-7473-acc5-0000000000cc"
	responding  = `{"v":1,"responding":true}`
	noResponder = `{"v":1,"responding":false}`
	vaultFrame  = `{"kind":"message","text":"` + vaultWords + `"}`
)

type privacyRig struct {
	*lostProjectRig
	source *historyTestSource
	asked  *atomic.Int32
	held   *testserver.HeldWrites
	tokens *ciphertokentest.StubBroker
}

func newPublicRig(t *testing.T, tracer pgx.QueryTracer, noticeLost bool) *privacyRig {
	t.Helper()
	return newPublicRigAt(t, tracer, noticeLost, nil)
}

func newPublicRigAt(t *testing.T, tracer pgx.QueryTracer, noticeLost bool, at clock.Clock) *privacyRig {
	t.Helper()
	memory := agentstream.NewMemory()
	rig := &privacyRig{asked: new(atomic.Int32), held: &testserver.HeldWrites{}, tokens: ciphertokentest.NewStubBroker(t)}
	rig.source = &historyTestSource{Memory: memory, history: func(ctx context.Context, session, before string) (agentstream.Frame, error) {
		rig.asked.Add(1)
		return memory.History(ctx, session, before)
	}}
	database := storetest.Open(t)
	if tracer != nil {
		database = apitest.TracePublicSocketStore(t, database, tracer)
	}
	rig.lostProjectRig = newLostProjectRigOn(t, database, noticeLost, testserver.TestServerOptions{
		AgentStream: rig.source, BrokerTokens: apitest.StubBrokerTokens(t, rig.tokens), Clock: at,
	}, rig.held.Listen)
	for _, login := range []string{bob, carol, dave} {
		testserver.SeedMember(t, rig.Database, *api.ServerDepsForTest(rig.Served), login, "full", "OPEN")
	}
	for agent, placed := range map[string][2]string{vaultAgent: {"VAULT", bob}, openAgent: {"OPEN", bob}} {
		apitest.SeedSession(t, rig.Database, agent, placed[0])
		apitest.SeedExec(t, rig.Database, "tie the agent to "+placed[1], `insert into session_owners (session_id, login) values ($1, $2)`, agent, placed[1])
		rig.source.SetReplay(agent, agentstream.Frame(vaultFrame))
		rig.source.SetHistory(agent, "cursor", agentstream.Frame(fmt.Sprintf(`{"v":1,"kind":"history","session_id":%q,"frames":[%s]}`, agent, vaultFrame)))
	}
	return rig
}

func newPrivacyRig(t *testing.T, tracer pgx.QueryTracer, noticeLost bool) *privacyRig {
	t.Helper()
	rig := newPublicRig(t, tracer, noticeLost)
	rig.list(t, access.PrincipalPerson, bob)
	rig.hideVault(t)
	return rig
}

func (rig *privacyRig) hideOpenAgent(t *testing.T) {
	t.Helper()
	apitest.SeedSession(t, rig.Database, openAgent, "VAULT")
	rig.passAccessRefresh(t)
}

func (rig *privacyRig) changeAccess(t *testing.T, change func(*testing.T, *privacyRig)) {
	t.Helper()
	epoch := api.ServerSocketAccessForTest(rig.Served).Epoch()
	change(t, rig)
	testwait.Receive(t, "the end of the access that the open sockets hold", epoch)
}

func (rig *privacyRig) append(t *testing.T, event model.Event) int64 {
	t.Helper()
	event.Actor = model.Actor{Kind: "user", ID: "alice"}
	rig.write(t, "append "+event.Type, func(tx pgx.Tx, broker *events.Broker, _ model.Actor) error {
		written, err := broker.Append(t.Context(), tx, event)
		event = written
		return err
	})
	return event.ID
}

func (rig *privacyRig) appendUndecodable(t *testing.T, name string, event model.Event, payload string) int64 {
	t.Helper()
	if _, err := model.DecodeEventPayload(event.Type, []byte(payload)); err == nil {
		t.Fatalf("%s decodes: %s", name, payload)
	}
	rig.write(t, "store "+name, func(tx pgx.Tx, broker *events.Broker, by model.Actor) error {
		event.Actor = by
		written, err := broker.Append(t.Context(), tx, event)
		if err != nil {
			return err
		}
		event = written
		_, err = tx.Exec(t.Context(), `update events set payload = $2 where id = $1`, event.ID, payload)
		return err
	})
	return event.ID
}

func (rig *privacyRig) history(t *testing.T, login, version, agent, before string, header ...string) *httptest.ResponseRecorder {
	t.Helper()
	request := apitest.NewDispatchRequest(t, http.MethodGet, version+"/agents/"+agent+"/stream/history?before="+before, nil, login)
	for _, value := range header {
		request.Header.Add(contracts.DispatchAgentHistoryProbeHeader, value)
	}
	response := httptest.NewRecorder()
	rig.Handler.ServeHTTP(response, request)
	return response
}

func (rig *privacyRig) awaitQueued(t *testing.T, frames int) {
	t.Helper()
	socket := rig.Sockets(t, 1)[0]
	apitest.WaitUntil(t, fmt.Sprintf("%d frames queued behind the one that is being written", frames), func() bool {
		return rig.held.Waiting.Load() > 0 && len((*core.LiveSocketStreamForTest(socket))) == frames
	})
}

func (rig *privacyRig) openAgentView(t *testing.T, client *testserver.SocketClient, agent string) {
	t.Helper()
	client.SubscribeAgent(t, "agent", agent)
	if got := client.AgentFrame(t, "agent", apiMoveAccess.AgentEventResponderForTest); got != responding {
		t.Fatalf("the view opened with %s, want %s", got, responding)
	}
	client.AgentFrame(t, "agent", apiMoveAccess.AgentEventReplayForTest)
}

func (rig *privacyRig) passQuietCheck(t *testing.T) {
	t.Helper()
	due := rig.fake.Now().Add(apiMoveAccess.SocketAccessRefreshIntervalForTest)
	rig.fake.AwaitArmedAt(t, "the check of open sockets' access", due)
	readers, limitAndNextCheck := api.ServerSocketAccessForTest(rig.Served).Epoch(), rig.fake.Arms()+2
	rig.fake.Set(due)
	apitest.WaitUntil(t, "the end of the check", func() bool { return rig.fake.Arms() >= limitAndNextCheck })
	select {
	case <-readers:
		t.Error("a check after two answers that nothing is restricted made each open page read again what its reader sees")
	default:
	}
}

func readsRestriction(query pgx.TraceQueryStartData) bool {
	return strings.Contains(query.SQL, "select exists (select 1 from projects where visibility = 'private')")
}

func readsReader(sql string) bool { return strings.Contains(sql, "VisibleProjectsSQL") }

type brokenDatabase struct{ broken atomic.Bool }

func (database *brokenDatabase) TraceQueryStart(ctx context.Context, conn *pgx.Conn, query pgx.TraceQueryStartData) context.Context {
	if database.broken.Load() && (readsRestriction(query) || readsReader(query.SQL)) {
		_ = conn.Close(ctx)
	}
	return ctx
}

func (*brokenDatabase) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

type silentDatabase struct{ silent atomic.Bool }

func (database *silentDatabase) TraceQueryStart(ctx context.Context, _ *pgx.Conn, query pgx.TraceQueryStartData) context.Context {
	if database.silent.Load() && (readsRestriction(query) || strings.Contains(query.SQL, "SessionContentClause")) {
		<-ctx.Done()
	}
	return ctx
}

func (*silentDatabase) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

type sightQuestions struct{ answered atomic.Int32 }

type sightQuestion struct{}

func (*sightQuestions) TraceQueryStart(ctx context.Context, _ *pgx.Conn, query pgx.TraceQueryStartData) context.Context {
	if strings.Contains(query.SQL, "SessionContentClause") {
		return context.WithValue(ctx, sightQuestion{}, true)
	}
	return ctx
}

func (questions *sightQuestions) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if ctx.Value(sightQuestion{}) != nil {
		questions.answered.Add(1)
	}
}

func issueMark(login string) model.Event {
	project := "OPEN"
	return model.Event{ProjectKey: &project, Type: model.UserStateUpdatedEventType, Payload: model.UserStateEventPayload{Login: login, Changed: []string{"pinned"}}}
}

func threadMark(login string) model.Event {
	project := "OPEN"
	return model.Event{ProjectKey: &project, Type: model.UserThreadStateUpdatedEventType, Payload: model.UserThreadStateEventPayload{Login: login}}
}

func commentPayload(body string) model.CommentEventPayload {
	return model.CommentEventPayload{Comment: model.Comment{Body: body}}
}

func (rig *privacyRig) storeDirectPost(t *testing.T, author model.Actor, agent string) string {
	t.Helper()
	id := uuid.NewString()
	apitest.SeedExec(t, rig.Database, "store a direct post", `insert into comments (id, direct_session_id, author, body) values ($1, $2, $3, 'stored')`, id, agent, author)
	return id
}

func directMessage(id, agent, body string) model.Event {
	target := "session:" + agent
	return model.Event{Type: "message.created", Payload: model.MessageEventPayload{Message: model.Message{
		ID: id, Body: body, Target: &target, Deliveries: []model.MessageDelivery{},
	}}}
}

func directDelivery(id, agent, title string) model.Event {
	return model.Event{Type: "message.delivery", Payload: model.MessageDeliveryEventPayload{
		MessageID: id, Attempt: 1, Delivery: "btw", SessionID: agent, Target: "session:" + agent, Title: title, State: "sent", Error: title,
	}}
}

func directComment(id, agent, body string) model.Event {
	payload := commentPayload(body)
	payload.ID, payload.DirectSessionID = id, &agent
	return model.Event{Type: "comment.created", Payload: payload}
}

func directCommentDelivery(id, agent, failure string) model.Event {
	return model.Event{Type: "comment.delivery", Payload: model.CommentDeliveryEventPayload{
		CommentID: id, Attempt: 1, Delivery: "btw", SessionID: &agent, Target: "session:" + agent, State: "failed", Error: failure, DirectSessionID: &agent,
	}}
}

type writtenEvent struct {
	name          string
	event         model.Event
	full, limited bool
}

func (rig *privacyRig) everyKind(t *testing.T) []writtenEvent {
	t.Helper()
	open, vault := &rig.public, &rig.vault
	const id = "8d0f3f1e-6b8e-4a53-9a5b-0d6b3c1f2a11"
	mark := func(login, agent string) model.Event {
		return model.Event{Type: "user_agent_state.updated", Payload: model.UserAgentStateEventPayload{Login: login, SessionID: agent}}
	}
	alice := model.Actor{Kind: "user", ID: "alice"}
	toHiddenAgent, toOpenAgent := rig.storeDirectPost(t, alice, vaultAgent), rig.storeDirectPost(t, alice, openAgent)
	fromHiddenAgent := rig.storeDirectPost(t, model.Actor{Kind: "user", ID: "alice", Act: &model.ActorAct{Session: vaultAgent}}, openAgent)
	return []writtenEvent{
		{"a comment on a public issue", model.Event{IssueKey: open, Type: "comment.created", Payload: commentPayload("hello")}, true, true},
		{"a comment on a hidden issue", model.Event{IssueKey: vault, Type: "comment.created", Payload: commentPayload(vaultWords)}, false, false},
		{"a hidden child of a public issue", model.Event{IssueKey: open, Type: contracts.DispatchChildStatus, Payload: model.ChildStatusEventPayload{ChildKey: *vault, To: vaultWords}}, false, false},
		{"a public child of a hidden issue", model.Event{IssueKey: vault, Type: contracts.DispatchChildStatus, Payload: model.ChildStatusEventPayload{ChildKey: *open, To: vaultWords}}, false, false},
		{"a public child of a public issue", model.Event{IssueKey: open, Type: contracts.DispatchChildStatus, Payload: model.ChildStatusEventPayload{ChildKey: *open, To: "done"}}, true, true},
		{"a child event that names no child", model.Event{IssueKey: open, Type: contracts.DispatchChildStatus, Payload: model.ChildStatusEventPayload{To: vaultWords}}, false, false},
		{"a result of a public check on a hidden issue", model.Event{IssueKey: open, Type: "result.recorded", Payload: model.CheckResultEventPayload{Issue: *vault, CheckIssue: *open, Role: vaultWords}}, false, false},
		{"a result of a public check on a public issue", model.Event{IssueKey: open, Type: "result.recorded", Payload: model.CheckResultEventPayload{Issue: *open, CheckIssue: *open}}, true, true},
		{"a result of a public check that another one supersedes", model.Event{IssueKey: open, Type: model.ResultSuperseded.Type(), Payload: model.CheckResultSupersededEventPayload{ResultID: id, Supersedes: vaultWords}}, false, false},
		{"an event of a public issue that reached no session", model.Event{IssueKey: open, Type: model.RoleUndeliveredEventType, Payload: model.RoleUndeliveredEventPayload{EventID: 1, EventType: contracts.DispatchChildStatus, Role: vaultWords}}, false, false},
		{"a message to a hidden agent", directMessage(toHiddenAgent, vaultAgent, vaultWords), false, false},
		{"a message to a public agent", directMessage(toOpenAgent, openAgent, "hello"), true, false},
		{"a delivery of a message to a public agent", directDelivery(toOpenAgent, openAgent, "hello"), true, false},
		{"a hidden agent's message to a public agent", directMessage(fromHiddenAgent, openAgent, vaultWords), false, false},
		{"a delivery of a hidden agent's message to a public agent", directDelivery(fromHiddenAgent, openAgent, vaultWords), false, false},
		{"a direct post to a hidden agent", directComment(toHiddenAgent, vaultAgent, vaultWords), false, false},
		{"a direct post to a public agent", directComment(toOpenAgent, openAgent, "hello"), true, false},
		{"a delivery of a direct post to a public agent", directCommentDelivery(toOpenAgent, openAgent, "hello"), true, false},
		{"a hidden agent's direct post to a public agent", directComment(fromHiddenAgent, openAgent, vaultWords), false, false},
		{"a delivery of a hidden agent's direct post to a public agent", directCommentDelivery(fromHiddenAgent, openAgent, vaultWords), false, false},
		{"another person's mark on a hidden agent", mark(bob, vaultAgent), false, false},
		{"a full member's own mark on a hidden agent", mark(carol, vaultAgent), true, false},
		{"a limited member's own mark on a hidden agent", mark(dave, vaultAgent), false, true},
		{"a mark on a public agent", mark(carol, openAgent), true, true},
		{"another person's mark on a public issue", issueMark(carol), true, false},
		{"a limited member's own mark on a public issue", issueMark(dave), true, true},
		{"another person's read of a thread", threadMark(carol), true, false},
		{"a limited member's own read of a thread", threadMark(dave), true, true},
		{"a change of a priority", model.Event{Type: "priority.updated", Payload: model.PriorityEventPayload{ID: id, Change: "created"}}, true, false},
		{"a repository that GitHub took away", model.Event{Type: wireevents.GitHubRepositoryInvalidatedEvent, Payload: wireevents.GitHubRepositoryInvalidatedEventPayload{RepositoryIDs: []string{"1"}}}, true, true},
		{"the references of a document", model.Event{Type: "references.published", Payload: model.ReferencesPublishedEventPayload{ArtifactID: id, Version: 1}}, false, false},
		{"a change of a group", model.Event{Type: "access_group.changed", Payload: model.AccessGroupEventPayload{Name: vaultWords, Change: model.AccessGroupCreated}}, false, false},
	}
}

func (rig *privacyRig) putVaultUnderPublic(t *testing.T) {
	t.Helper()
	apitest.RequireTaken(t, "put VAULT's issue under the public one", apitest.DispatchRequest(t, rig.Handler, http.MethodPatch,
		"/api/v1/issues/"+rig.vault, map[string]any{"parent": rig.public}, "alice"), http.StatusOK)
}

func (rig *privacyRig) retitleVault(t *testing.T) int64 {
	t.Helper()
	before := apitest.EventHead(t, rig.Database)
	apitest.RenameIssue(t, rig.Handler, rig.vault, vaultWords)
	rows, err := rig.Database.Pool.Query(t.Context(), `select id, issue_key || ' ' || type from events where id > $1`, before)
	if err != nil {
		t.Fatalf("read what the new title wrote: %v", err)
	}
	var id int64
	var written string
	read, err := pgx.ForEachRow(rows, []any{&id, &written}, func() error { return nil })
	if err != nil || read.RowsAffected() != 1 || written != rig.vault+" issue.updated" {
		t.Fatalf("the new title wrote %d events, the last %q (%v), want the child's own issue.updated alone", read.RowsAffected(), written, err)
	}
	return id
}

func TestAPageGetsOnlyTheEventsThatItsReaderMaySee(t *testing.T) {
	t.Parallel()
	for name, replayed := range map[string]bool{"live": false, "replayed": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			statements := &apitest.PoolStatements{}
			rig := newPrivacyRig(t, statements, false)
			rig.putVaultUnderPublic(t)
			pages := map[string]*feedPage{bob: rig.open(t, bob), carol: rig.open(t, carol), dave: rig.open(t, dave)}
			rig.changeAccess(t, func(t *testing.T, rig *privacyRig) { rig.setMemberKind(t, dave, model.MemberRestricted) })
			since := apitest.EventHead(t, rig.Database)
			if !replayed {
				for _, page := range pages {
					page.subscribe(t, nil)
				}
			}
			names := map[int64]string{}
			want := map[string][]int64{}
			for _, written := range rig.everyKind(t) {
				id := rig.append(t, written.event)
				names[id] = written.name
				for login, gets := range map[string]bool{bob: true, carol: written.full, dave: written.limited} {
					if gets {
						want[login] = append(want[login], id)
					}
				}
			}
			retitled := rig.retitleVault(t)
			names[retitled] = "the new title of a hidden child of a public issue"
			want[bob] = append(want[bob], retitled)
			names[rig.append(t, directMessage(uuid.NewString(), openAgent, "hello"))] = "a message that no row holds"
			names[rig.append(t, directComment(uuid.NewString(), openAgent, "hello"))] = "a direct post that no row holds"
			from := statements.Count()
			if replayed {
				for login, page := range pages {
					page.subscribe(t, &since)
					if again := page.rereads != 0; again != (login == dave) {
						t.Errorf("%s's page was told to read again: %t, want that for the limited member alone, whatever the newest event is", login, again)
					}
				}
			}
			last := apitest.SeedEvents(t, rig.Database, rig.public, 1, 0)
			for login, page := range pages {
				got := page.through(t, last)
				for id, name := range names {
					if gets, may := slices.Contains(got, id), slices.Contains(want[login], id); gets != may {
						t.Errorf("%s got %s: %t, want %t", login, name, gets, may)
					}
				}
				if whole := append(want[login], last); !slices.Equal(got, whole) {
					t.Errorf("%s got the events %v, want %v in the order of the log", login, got, whole)
				}
				if page.ends != 0 || page.names(vaultWords) != (login == bob) {
					t.Errorf("%s's subscription ended %d times and got VAULT's words: %t, want no end and them for bob alone", login, page.ends, page.names(vaultWords))
				}
			}
			if asked := asksOfReaders(statements.Since(from)); replayed && len(asked) > 2*len(pages) {
				t.Errorf("%d replays asked %d times what their readers may see, want one statement for a page of events", len(pages), len(asked))
			}
		})
	}
}

type liveCaller func(t *testing.T, method, path string, body any) *http.Request

func personCaller(login string) liveCaller {
	return func(t *testing.T, method, path string, body any) *http.Request {
		return apitest.NewDispatchRequest(t, method, path, body, login)
	}
}

func (rig *privacyRig) agentCaller(t *testing.T, agent, person, project string) liveCaller {
	t.Helper()
	caller, token := testserver.NewBrokerCaller(t), "token-of-"+agent
	answer := apitest.PersonScopedTokenAnswer(caller.Jkt)
	answer.Session, answer.Person, answer.Projects = agent, person, []string{project}
	rig.tokens.Says(token, answer)
	return func(t *testing.T, method, path string, body any) *http.Request {
		return caller.Presenting(t, method, path, token, body)
	}
}

func (rig *privacyRig) postEvents(t *testing.T, post string) map[int64]string {
	t.Helper()
	rows, err := rig.Database.Pool.Query(t.Context(), `
		select id, type from events where type like 'comment.%' and coalesce(payload->>'comment_id', payload->>'id') = $1
	`, post)
	if err != nil {
		t.Fatalf("read the events of direct post %s: %v", post, err)
	}
	written := map[int64]string{}
	var id int64
	var kind string
	if _, err := pgx.ForEachRow(rows, []any{&id, &kind}, func() error {
		written[id] = kind
		return nil
	}); err != nil {
		t.Fatalf("read the events of direct post %s: %v", post, err)
	}
	return written
}

func (rig *privacyRig) appendAsMessage(t *testing.T, post string) int64 {
	t.Helper()
	var event int64
	if err := rig.Database.Pool.QueryRow(t.Context(), `
		insert into events (seq, type, actor, payload, notify)
		select 0, 'message.created', author, jsonb_build_object('id', id, 'target', 'session:' || direct_session_id, 'body', body), false from comments
		where id = $1 returning id`, post).Scan(&event); err != nil {
		t.Fatalf("write the message event of direct post %s: %v", post, err)
	}
	return event
}

func TestAnOpenPageHidesADirectMessageWithTheAgentThatWroteIt(t *testing.T) {
	t.Parallel()
	rig := newPrivacyRig(t, nil, false)
	hidden, visible := rig.agentCaller(t, vaultAgent, bob, "VAULT"), rig.agentCaller(t, openAgent, carol, "OPEN")
	pages := map[string]*feedPage{bob: rig.open(t, bob), carol: rig.open(t, carol), openAgent: {
		client: rig.DialBuild(t, "dev", apitest.PresentedHeaders(visible(t, http.MethodGet, core.LiveSocketPatternForTest, nil))), rig: rig.lostProjectRig,
	}}
	limit := time.AfterFunc(time.Minute, func() {
		for _, page := range pages {
			_ = page.client.Conn.Close()
		}
	})
	defer limit.Stop()
	for _, page := range pages {
		page.subscribe(t, nil)
	}
	names, readers := map[int64]string{}, map[int64][]string{}
	post := func(what string, by liveCaller, to, answers string, may ...string) string {
		t.Helper()
		input := map[string]any{"body": vaultWords, "delivery": "btw"}
		if slices.Contains(may, carol) {
			input["body"] = "hello"
		}
		if answers != "" {
			input["in_reply_to"] = answers
		}
		request := by(t, http.MethodPost, "/api/v1/agents/"+to+"/messages", input)
		request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
		response := httptest.NewRecorder()
		rig.Handler.ServeHTTP(response, request)
		id := apitest.DecodeBody[struct {
			ID string `json:"id"`
		}](t, apitest.WantStatus(t, what, response, http.StatusCreated)).ID
		for event, kind := range rig.postEvents(t, id) {
			names[event], readers[event] = "the "+kind+" of "+what, may
		}
		event := rig.appendAsMessage(t, id)
		names[event], readers[event] = "an older build's event of "+what, may
		return id
	}
	became := func(what, post, to string, may ...string) {
		t.Helper()
		stored, err := rig.Database.Pool.Exec(t.Context(), `
			insert into events (seq, type, actor, payload, notify)
			select seq, became.type, actor, jsonb_build_object('comment_id', $1::text, 'attempt', 1, 'delivery', 'btw', 'state', 'sent',
				'session_id', $2::text, 'direct_session_id', $2::text, 'target', 'session:' || $2::text, 'accepted_as', 'user_turn', 'turn_id', 'turn'), false
			from events cross join (values ('comment.delivery'), ('comment.accepted'), ('comment.withdrawn')) became(type)
			where events.type = 'comment.created' and events.payload->>'id' = $1`, post, to)
		if err != nil || stored.RowsAffected() != 3 {
			t.Fatalf("write what became of %s: %s, %v, want three events", what, stored, err)
		}
		for event, kind := range rig.postEvents(t, post) {
			if kind != model.CommentCreated.Type() {
				names[event], readers[event] = "the "+kind+" of "+what, may
			}
		}
	}
	asked := post("a person's message to the visible agent", personCaller("alice"), openAgent, "", bob, carol, openAgent)
	begun := post("the hidden agent's first message", hidden, openAgent, "", bob, openAgent)
	post("a reply to the hidden agent's first message", personCaller(bob), openAgent, begun, bob, openAgent)
	joined := post("the hidden agent's message in the visible agent's conversation", hidden, openAgent, asked, bob, openAgent)
	question := post("the visible agent's message to the hidden agent", visible, vaultAgent, "", bob, openAgent)
	const hiddenTitle = "The hidden agent's title"
	for what, delivery := range map[string]model.Event{
		"the failed delivery of the visible agent's message to the hidden agent": directCommentDelivery(question, vaultAgent, hiddenTitle),
		"an older build's event of the delivery":                                 directDelivery(question, vaultAgent, hiddenTitle),
	} {
		delivered := rig.append(t, delivery)
		names[delivered], readers[delivered] = what, []string{bob}
	}
	post("the hidden agent's answer to the visible agent", hidden, vaultAgent, question, bob)
	became("a person's message to the visible agent", asked, openAgent, bob, carol, openAgent)
	became("the hidden agent's first message", begun, openAgent, bob, openAgent)
	became("the hidden agent's message in the visible agent's conversation", joined, openAgent, bob, openAgent)
	became("the visible agent's message to the hidden agent", question, vaultAgent, bob)
	last := apitest.SeedEvents(t, rig.Database, rig.public, 1, 0)
	for reader, page := range pages {
		got := page.through(t, last)
		for id, name := range names {
			if gets, may := slices.Contains(got, id), slices.Contains(readers[id], reader); gets != may {
				t.Errorf("%s got %s: %t, want %t", reader, name, gets, may)
			}
		}
		if page.names(vaultWords) != (reader != carol) {
			t.Errorf("%s got the hidden agent's words: %t, want them for all but carol", reader, page.names(vaultWords))
		}
	}
	for reader, page := range pages {
		if page.names(hiddenTitle) != (reader == bob) {
			t.Errorf("%s got the hidden agent's title: %t, want it for bob alone", reader, page.names(hiddenTitle))
		}
	}
	if pages[carol].names(vaultAgent) {
		t.Error("carol's page names the hidden agent")
	}
}

func TestTheFeedKeepsBackWhatTheRowRuleKeepsForReadersOfEveryProject(t *testing.T) {
	t.Parallel()
	rig := newPrivacyRig(t, nil, false)
	const ask = "8d0f3f1e-6b8e-4a53-9a5b-0d6b3c1f2a12"
	apitest.SeedAsk(t, rig.Database, rig.public, ask, "Which one?")
	since := apitest.EventHead(t, rig.Database)
	unjudged := []string{"issue.unjudged", "message.unjudged"}
	rows, err := rig.Database.Pool.Query(t.Context(), `
		insert into events (issue_key, seq, type, actor, payload, notify)
		select $1, 1000 + n, kind, '{"kind": "user", "id": "alice"}'::jsonb,
			case when kind like 'ask.%' then jsonb_build_object('id', $6::text) else '{}' end, false
		from unnest($2::text[]) with ordinality as named(kind, n)
		union all
		select null, 1000, $3, '{"kind": "user", "id": "alice"}', jsonb_build_object('target', $4::text), false
		returning id, type, coalesce($5 = any(target_project_keys), true)
	`, rig.public, append(slices.Clone(contracts.DispatchEventTypes), unjudged[0]), unjudged[1], "session:"+openAgent, store.EveryProjectTarget, ask)
	if err != nil {
		t.Fatal(err)
	}
	kept := map[int64]string{}
	var id int64
	var kind string
	var everyProject bool
	if _, err := pgx.ForEachRow(rows, []any{&id, &kind, &everyProject}, func() error {
		if everyProject {
			kept[id] = kind
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if stored := slices.Collect(maps.Values(kept)); !slices.Contains(stored, unjudged[0]) || !slices.Contains(stored, unjudged[1]) {
		t.Fatalf("the row rule keeps events of the types %v for readers of every project, want %v among them", stored, unjudged)
	}
	pages := map[string]*feedPage{bob: rig.open(t, bob), carol: rig.open(t, carol)}
	for _, page := range pages {
		page.subscribe(t, &since)
	}
	last := apitest.SeedEvents(t, rig.Database, rig.public, 1, 0)
	for login, page := range pages {
		got := page.through(t, last)
		for id, kind := range kept {
			if gets := slices.Contains(got, id); gets != (login == bob) {
				t.Errorf("%s got the %s that the row rule keeps for readers of every project: %t, want that for bob alone", login, kind, gets)
			}
		}
	}
}

func TestAnEventThatDoesNotDecodeReachesOnlyTheReadersOfWhatItNames(t *testing.T) {
	t.Parallel()
	rig := newPrivacyRig(t, nil, false)
	child := func(key string) model.Event {
		return model.Event{IssueKey: &rig.public, Type: contracts.DispatchChildStatus, Payload: model.ChildStatusEventPayload{ChildKey: key}}
	}
	result := func(key string) model.Event {
		return model.Event{IssueKey: &rig.public, Type: "result.recorded", Payload: model.CheckResultEventPayload{Issue: key, CheckIssue: rig.public}}
	}
	agentMark := func(login string) model.Event {
		return model.Event{Type: model.UserAgentStateUpdatedEventType, Payload: model.UserAgentStateEventPayload{Login: login, SessionID: vaultAgent}}
	}
	const agentMarkPayload = `{"login":%q,"session_id":%q,"SESSION_ID":7}`
	readers := map[string][]*feedPage{}
	for _, login := range []string{bob, carol, dave} {
		readers[login] = []*feedPage{rig.open(t, login), rig.open(t, login)}
	}
	rig.changeAccess(t, func(t *testing.T, rig *privacyRig) { rig.setMemberKind(t, dave, model.MemberRestricted) })
	since := apitest.EventHead(t, rig.Database)
	for _, pages := range readers {
		pages[0].subscribe(t, nil)
	}
	stored := map[int64]writtenEvent{}
	for _, broken := range []struct {
		writtenEvent
		payload string
	}{
		{writtenEvent{"a hidden child", child(rig.vault), false, false}, fmt.Sprintf(`{"child_key":%q,"to":[%q]}`, rig.vault, vaultWords)},
		{writtenEvent{"a result on a hidden issue", result(rig.vault), false, false}, fmt.Sprintf(`{"issue":%q,"role":[%q]}`, rig.vault, vaultWords)},
		{writtenEvent{"a child whose key is no text", child(rig.vault), false, false}, fmt.Sprintf(`{"child_key":[%q],"to":%q}`, rig.vault, vaultWords)},
		{writtenEvent{"a result that names no issue", result(rig.vault), false, false}, fmt.Sprintf(`{"role":[%q]}`, vaultWords)},
		{writtenEvent{"a public child", child(rig.public), true, true}, fmt.Sprintf(`{"child_key":%q,"to":[]}`, rig.public)},
		{writtenEvent{"a result on a public issue", result(rig.public), true, true}, fmt.Sprintf(`{"issue":%q,"role":[]}`, rig.public)},
		{writtenEvent{"a limited member's own mark", issueMark(dave), true, true}, fmt.Sprintf(`{"login":%q,"changed":7}`, dave)},
		{writtenEvent{"another person's mark", issueMark(carol), true, false}, fmt.Sprintf(`{"login":%q,"changed":7}`, carol)},
		{writtenEvent{"a limited member's own read of a thread", threadMark(dave), true, true}, fmt.Sprintf(`{"login":%q,"thread_id":7}`, dave)},
		{writtenEvent{"another person's read of a thread", threadMark(carol), true, false}, fmt.Sprintf(`{"login":%q,"thread_id":7}`, carol)},
		{writtenEvent{"a limited member's own mark on a hidden agent", agentMark(dave), false, true}, fmt.Sprintf(agentMarkPayload, dave, vaultAgent)},
		{writtenEvent{"a full member's own mark on a hidden agent", agentMark(carol), true, false}, fmt.Sprintf(agentMarkPayload, carol, vaultAgent)},
	} {
		stored[rig.appendUndecodable(t, broken.name, broken.event, broken.payload)] = broken.writtenEvent
	}
	last := apitest.SeedEvents(t, rig.Database, rig.public, 1, 0)
	for login, pages := range readers {
		pages[1].subscribe(t, &since)
		for at, page := range pages {
			got := page.through(t, last)
			for id, broken := range stored {
				may := map[string]bool{bob: true, carol: broken.full, dave: broken.limited}[login]
				if gets := slices.Contains(got, id); gets != may {
					t.Errorf("%s, replayed %t, got %s that does not decode: %t, want %t", login, at == 1, broken.name, gets, may)
				}
			}
			if page.names(vaultWords) != (login == bob) {
				t.Errorf("%s, replayed %t, got VAULT's words: %t, want them for bob alone", login, at == 1, page.names(vaultWords))
			}
		}
	}
}

func TestQueuedEventsAreReadAgainAsTheReaderNowSeesThem(t *testing.T) {
	t.Parallel()
	comment := func(_ *testing.T, rig *privacyRig) model.Event {
		return model.Event{IssueKey: &rig.vault, Type: "comment.created", Payload: commentPayload(vaultWords)}
	}
	conversation := func(t *testing.T, rig *privacyRig) model.Event {
		t.Helper()
		return directComment(rig.storeDirectPost(t, model.Actor{Kind: "user", ID: "alice"}, openAgent), openAgent, vaultWords)
	}
	for _, tc := range []struct {
		name, login string
		event       func(*testing.T, *privacyRig) model.Event
		change      func(*testing.T, *privacyRig)
		keeps       bool
		ends        int
	}{
		{name: "the reader is taken off the project", login: bob, event: comment, ends: 1,
			change: func(t *testing.T, rig *privacyRig) { rig.unlist(t, access.PrincipalPerson, bob) }},
		{name: "the agent begins to work on a hidden project", login: carol, event: conversation,
			change: func(t *testing.T, rig *privacyRig) { rig.hideOpenAgent(t) }},
		{name: "the agent begins to work on a project of the reader", login: bob, event: conversation, keeps: true,
			change: func(t *testing.T, rig *privacyRig) { rig.hideOpenAgent(t) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newPrivacyRig(t, nil, false)
			page := rig.open(t, tc.login)
			page.subscribe(t, nil)
			page.forget()
			rig.held.Hold(t)
			want := []int64{apitest.SeedEvents(t, rig.Database, rig.public, 1, 0)}
			queued := rig.append(t, tc.event(t, rig))
			rig.awaitQueued(t, 1)
			rig.changeAccess(t, tc.change)
			rig.held.Release()
			last := apitest.SeedEvents(t, rig.Database, rig.public, 1, 0)
			if tc.keeps {
				want = append(want, queued)
			}
			want = append(want, last)
			if got := page.through(t, last); !slices.Equal(got, want) || page.names(vaultWords) != tc.keeps {
				t.Errorf("%s got the events %v and the queued words: %t, want %v and %t", tc.login, got, page.names(vaultWords), want, tc.keeps)
			}
			if page.ends != tc.ends || page.rereads != tc.ends {
				t.Errorf("the subscription ended %d times and told the page %d times to read again, want %d of each", page.ends, page.rereads, tc.ends)
			}
		})
	}
}

var plansReachAFeed = []string{"live", "replayed", "queued before a project was hidden"}

func (rig *privacyRig) feedPlan(t *testing.T, page *feedPage, how string, storePlan func() int64) (plan int64, others []int64) {
	t.Helper()
	switch how {
	case "live":
		rig.hideVault(t)
		page.subscribe(t, nil)
		plan = storePlan()
	case "replayed":
		rig.hideVault(t)
		since := apitest.EventHead(t, rig.Database)
		plan = storePlan()
		page.subscribe(t, &since)
	default:
		page.subscribe(t, nil)
		rig.held.Hold(t)
		others = append(others, apitest.SeedEvents(t, rig.Database, rig.public, 1, 0))
		plan = storePlan()
		rig.awaitQueued(t, 1)
		rig.changeAccess(t, func(t *testing.T, rig *privacyRig) { rig.hideVault(t) })
		others = append(others, apitest.EventHead(t, rig.Database))
		rig.held.Release()
	}
	last := apitest.SeedEvents(t, rig.Database, rig.public, 1, 0)
	for page.cursor < last && page.ends == 0 {
		page.step(t)
	}
	return plan, append(others, last)
}

type unreadReferences struct{ unread atomic.Bool }

func (database *unreadReferences) TraceQueryStart(ctx context.Context, _ *pgx.Conn, query pgx.TraceQueryStartData) context.Context {
	if !database.unread.Load() || !strings.Contains(query.SQL, "with ordinality k(key, ordinality)") {
		return ctx
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	return cancelled
}

func (*unreadReferences) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestAFeedEndsBeforeARecordedPlanWhoseReferencesItCannotRead(t *testing.T) {
	t.Parallel()
	for _, how := range plansReachAFeed {
		t.Run(how, func(t *testing.T) {
			t.Parallel()
			database := &unreadReferences{}
			rig := newPublicRig(t, database, false)
			rig.list(t, access.PrincipalPerson, bob)
			page := rig.open(t, bob)
			plan, others := rig.feedPlan(t, page, how, func() int64 {
				database.unread.Store(true)
				return rig.append(t, model.Event{Type: model.PlanRecordedEventType, Payload: model.PlanRecordedEventPayload{
					Issue: rig.public, Tasks: []model.PlanTask{{ID: "a", ChildIssue: rig.public}},
				}})
			})
			if page.ends == 0 || page.cursor >= plan {
				t.Fatalf("bob's page is at the event %d after %d ends, want an end before the plan %d", page.cursor, page.ends, plan)
			}
			database.unread.Store(false)
			want := slices.Sorted(slices.Values(append(others, plan)))
			if got := page.through(t, others[len(others)-1]); !slices.Equal(got, want) {
				t.Errorf("once the references could be read, bob had got the events %v, want %v with the plan %d", got, want, plan)
			}
		})
	}
}

func TestAFeedGoesOnPastARecordedPlanThatDoesNotDecode(t *testing.T) {
	t.Parallel()
	for _, how := range plansReachAFeed {
		t.Run(how, func(t *testing.T) {
			t.Parallel()
			logs := &logtest.Recorder{}
			rig := &privacyRig{held: &testserver.HeldWrites{}}
			rig.lostProjectRig = newLostProjectRigOn(t, storetest.Open(t), false, testserver.TestServerOptions{Logger: slog.New(logs)}, rig.held.Listen)
			rig.list(t, access.PrincipalPerson, bob)
			storePlan := func() int64 {
				return rig.appendUndecodable(t, "a recorded plan",
					model.Event{Type: model.PlanRecordedEventType, Payload: model.PlanRecordedEventPayload{Issue: rig.public}},
					fmt.Sprintf(`{"issue":%q,"tasks":[{"id":7}]}`, rig.public))
			}
			page := rig.open(t, bob)
			plan, want := rig.feedPlan(t, page, how, storePlan)
			if got := page.through(t, page.cursor); !slices.Equal(got, want) || page.ends != 0 {
				t.Errorf("bob got the events %v and %d ends, want %v, without the plan %d, and no end", got, page.ends, want, plan)
			}
			if !warnsOfEvent(logs, "dispatch: an events subscription leaves out a recorded plan that does not decode", plan, model.PlanRecordedEventType) {
				t.Errorf("no warning of the log names the plan %d that does not decode", plan)
			}
		})
	}
}

func TestAnEventKeepsWhatAHiddenAgentWroteWithoutItsOrigin(t *testing.T) {
	t.Parallel()
	const (
		vaultTitle, openTitle      = "quarry survey", "lighthouse repair"
		sourceTitle, deliveryTitle = "granary repaint", "harbour watch"
	)
	comment := func(rig *privacyRig, agent, title string, project *string) model.Event {
		payload := commentPayload("The quay is dry.")
		payload.Comment.Author = model.Actor{Kind: "session", ID: agent, Project: project, Origin: &model.ActorOrigin{SessionTitle: title}}
		return model.Event{IssueKey: &rig.public, Type: "comment.created", Payload: payload}
	}
	source := func(agent, title string) model.Event {
		return model.Event{ProjectKey: new("OPEN"), Type: model.SpecSourceUpdated.Type(), Payload: model.SpecSourceEventPayload{Source: model.SpecSource{
			Project: "OPEN", Repo: "acme/quay", Branch: "main", CreatedBy: model.Actor{Kind: "session", ID: agent, Origin: &model.ActorOrigin{SessionTitle: title}},
		}}}
	}
	t.Run("as it is written", func(t *testing.T) {
		t.Parallel()
		rig := newPrivacyRig(t, nil, false)
		token := apitest.MintListingToken(t, rig.Handler, bob, "lists OPEN", []string{"OPEN"})
		pages := map[string]*feedPage{
			bob: rig.open(t, bob), carol: rig.open(t, carol),
			"bob's token that lists OPEN": {client: rig.DialBuild(t, "dev", apitest.WithBearer(token)), rig: rig.lostProjectRig},
		}
		for _, page := range pages {
			page.subscribe(t, nil)
		}
		want := []int64{
			rig.append(t, comment(rig, vaultAgent, vaultTitle, nil)),
			rig.append(t, comment(rig, vaultAgent, vaultTitle, new("VAULT"))),
			rig.append(t, comment(rig, vaultAgent, vaultTitle, new("OPEN"))),
			rig.append(t, comment(rig, openAgent, openTitle, nil)),
			rig.append(t, source(vaultAgent, sourceTitle)),
		}
		for login, page := range pages {
			if got := page.through(t, want[len(want)-1]); !slices.Equal(got, want) || !page.names(vaultAgent) {
				t.Errorf("%s got the events %v, by the agent of VAULT: %t, want %v with its id", login, got, page.names(vaultAgent), want)
			}
			if page.names(vaultTitle) != (login == bob) || !page.names(openTitle) {
				t.Errorf("%s got the title of the agent of VAULT: %t, and of the agent of OPEN: %t, want the first for bob alone, and the second",
					login, page.names(vaultTitle), page.names(openTitle))
			}
			if page.names(sourceTitle) != (login == bob) {
				t.Errorf("%s got the title of the agent that named a spec source: %t, want it for bob alone", login, page.names(sourceTitle))
			}
		}
	})
	t.Run("queued while its agent begins to work on a hidden project", func(t *testing.T) {
		t.Parallel()
		rig := newPrivacyRig(t, nil, false)
		page := rig.open(t, carol)
		page.subscribe(t, nil)
		page.forget()
		rig.held.Hold(t)
		want := []int64{
			apitest.SeedEvents(t, rig.Database, rig.public, 1, 0),
			rig.append(t, comment(rig, openAgent, openTitle, nil)),
			rig.append(t, model.Event{IssueKey: &rig.public, Type: "message.delivery", Payload: model.MessageDeliveryEventPayload{
				MessageID: "2b1f6f0e-4d0c-4b7e-9a55-0c9b7d6e5f4a", Attempt: 1, Delivery: "steer", SessionID: openAgent, Target: "session:" + openAgent, Title: deliveryTitle, State: "delivered",
			}}),
		}
		rig.awaitQueued(t, 2)
		rig.changeAccess(t, func(t *testing.T, rig *privacyRig) { rig.hideOpenAgent(t) })
		rig.held.Release()
		want = append(want, apitest.SeedEvents(t, rig.Database, rig.public, 1, 0))
		if got := page.through(t, want[len(want)-1]); !slices.Equal(got, want) || !page.names(openAgent) || page.names(openTitle) || page.names(deliveryTitle) {
			t.Errorf("carol got the events %v, the agent's id: %t, its title as an author: %t, and as the target of a delivery: %t, want %v with the id alone",
				got, page.names(openAgent), page.names(openTitle), page.names(deliveryTitle), want)
		}
	})
}

// TestAPageAsksOnceForAllTheAgentsThatItsEventsName writes a hundred deliveries to an agent of a hidden project, two answers in a
// conversation with a visible agent, one of them as an older build wrote it, that each cite a question on a document, two states of a
// check with their results and a comment that the hidden agent wrote. A page that reads them all at once asks one question about agents,
// as many as for the comment alone, one about the posts that are answered, one about the cited questions and one about the results, and
// shows the deliveries without the agent's title. Controls: while every project is public it asks nothing, and shows the title.
func TestAPageAsksOnceForAllTheAgentsThatItsEventsName(t *testing.T) {
	t.Parallel()
	const title = "quarry survey"
	comment := func(rig *privacyRig) model.Event {
		payload := commentPayload("The quay is dry.")
		payload.Comment.Author = model.Actor{Kind: "session", ID: vaultAgent, Origin: &model.ActorOrigin{SessionTitle: "lighthouse repair"}}
		return model.Event{IssueKey: &rig.public, Type: "comment.created", Payload: payload}
	}
	delivery := model.MessageDeliveryEventPayload{
		MessageID: "2b1f6f0e-4d0c-4b7e-9a55-0c9b7d6e5f4a", Attempt: 1, Delivery: "steer", SessionID: vaultAgent, Target: "session:" + vaultAgent, Title: title, State: "delivered",
	}
	cited := []model.ChangedReference{{Kind: "ask", ID: "1f7b2c90-6a3e-4d18-8c55-7e2a9d0b4c63", ArtifactID: new("6c9d0e41-3b7a-4f25-9e10-2a8c5b7d1f34")}}
	const answered = "5d1c7a52-0b57-4a5e-8a43-5b8f6d1f7c20"
	messageAnswer := model.MessageEventPayload{ReplyBody: "The quay floods.", ThreadTarget: "session:" + openAgent, ReferenceChangesPayload: model.ReferenceChangesPayload{ReferencesChanged: cited}, Message: model.Message{
		Body: "Not today.", Target: new("session:" + openAgent), InReplyTo: new(answered), Deliveries: []model.MessageDelivery{},
	}}
	commentAnswer := model.CommentEventPayload{ReplyBlockProjects: &[]string{}, ReferenceChangesPayload: model.ReferenceChangesPayload{ReferencesChanged: cited}, Comment: model.Comment{
		Body: "Not today.", DirectSessionID: new(openAgent), ReplyTo: new(answered), Answers: new(answered),
		ReplyBlock: &model.ReplyBlock{Node: "comment/" + answered, BlockID: "b1", Text: "The quay floods."},
	}}
	for name, row := range map[string]struct {
		open                                               func(*testing.T, pgx.QueryTracer, bool) *privacyRig
		deliveries, answers, states                        int
		aboutAgents, aboutAnswer, aboutResults, aboutCited int
	}{
		"a hundred deliveries, two answers, two states and a comment": {newPrivacyRig, 100, 2, 2, 1, 1, 1, 1},
		"the comment alone":    {newPrivacyRig, 0, 0, 0, 1, 0, 0, 0},
		"everything is public": {newPublicRig, 100, 2, 2, 0, 0, 0, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			statements := &apitest.PoolStatements{}
			rig := row.open(t, statements, false)
			page := rig.open(t, carol)
			messageAnswer, commentAnswer := messageAnswer, commentAnswer
			messageAnswer.ID = rig.storeDirectPost(t, model.Actor{Kind: "user", ID: "alice"}, openAgent)
			commentAnswer.ID = messageAnswer.ID
			answers := []model.Event{{Type: "message.answered", Payload: messageAnswer}, {Type: "comment.created", Payload: commentAnswer}}[:row.answers]
			since := apitest.EventHead(t, rig.Database)
			state := model.CheckStateChangedEventPayload{Issue: rig.public, PullRequests: []int{}, Checks: []string{}, Roles: []string{"tester"},
				Results: []string{"3c7e1d64-2f0b-4d5c-8a19-6e4f0b7c9d21"}}
			rig.write(t, "the deliveries, the answers and the states", func(tx pgx.Tx, broker *events.Broker, by model.Actor) error {
				planted := slices.Concat(
					slices.Repeat([]model.Event{{IssueKey: &rig.public, Type: "message.delivery", Payload: delivery}}, row.deliveries),
					answers,
					slices.Repeat([]model.Event{{IssueKey: &rig.public, Type: model.CheckStateChangedEventType, Payload: state}}, row.states),
				)
				for _, event := range planted {
					event.Actor = by
					if _, err := broker.Append(t.Context(), tx, event); err != nil {
						return err
					}
				}
				return nil
			})
			last := rig.append(t, comment(rig))
			from := statements.Count()
			page.subscribe(t, &since)
			if got, want := len(page.through(t, last)), row.deliveries+row.answers+row.states+1; got != want {
				t.Fatalf("carol got %d events, want %d", got, want)
			}
			aboutAgents, aboutAnswer, aboutResults, aboutCited := 0, 0, 0, 0
			for _, statement := range statements.Since(from) {
				switch {
				case strings.Contains(statement.Sql, "as roster(id)"):
					aboutAgents++
				case strings.Contains(statement.Sql, "select c.id::text from comments c where c.id = any"):
					aboutAnswer++
				case strings.Contains(statement.Sql, "r.role from check_results r"):
					aboutResults++
				case strings.Contains(statement.Sql, "select d.id::text from artifacts d where d.id = any"):
					aboutCited++
				}
			}
			if aboutAgents != row.aboutAgents || aboutAnswer != row.aboutAnswer || aboutResults != row.aboutResults || aboutCited != row.aboutCited {
				t.Errorf("the page asked %d questions about agents, %d about answered posts, %d about check results and %d about cited items, want %d, %d, %d and %d",
					aboutAgents, aboutAnswer, aboutResults, aboutCited, row.aboutAgents, row.aboutAnswer, row.aboutResults, row.aboutCited)
			}
			if public := row.aboutAgents == 0; row.deliveries > 0 && page.names(title) != public {
				t.Errorf("carol got the title of the agent of VAULT: %t, want %t", page.names(title), public)
			}
		})
	}
}

func TestAPageGetsAPublicProjectMadeAfterItsSocketOpened(t *testing.T) {
	t.Parallel()
	rig := newLostProjectRig(t, true)
	rig.hideVault(t)
	page := rig.open(t, bob)
	later := testserver.CreatePlainIssue(t, rig.Handler, "LATER")
	page.subscribe(t, nil)
	want := apitest.SeedEvents(t, rig.Database, later, 1, 0)
	last := apitest.SeedEvents(t, rig.Database, rig.public, 1, 0)
	if got := page.through(t, last); !slices.Equal(got, []int64{want, last}) {
		t.Errorf("bob got the events %v, want LATER's %d and OPEN's %d", got, want, last)
	}
}

func TestAHiddenAgentAnswersAsOneThatDoesNotExist(t *testing.T) {
	t.Parallel()
	rig := newPrivacyRig(t, nil, false)
	answers := func(login, agent string) []string {
		t.Helper()
		client := rig.DialBuild(t, "dev", apitest.AsUser(login))
		client.SubscribeAgent(t, "agent", agent)
		got := []string{client.AgentFrame(t, "agent", apiMoveAccess.AgentEventResponderForTest)}
		if got[0] == responding {
			got = append(got, client.AgentFrame(t, "agent", apiMoveAccess.AgentEventReplayForTest))
		}
		rig.source.Publish(agent, agentstream.Frame(vaultFrame))
		if got[0] == responding {
			got = append(got, client.AgentFrame(t, "agent", apiMoveAccess.AgentEventFrameForTest))
		}
		for _, version := range []string{"/api/v1", "/api/v2"} {
			for _, read := range [][]string{{"cursor"}, {"probe"}, {"probe", "true"}} {
				response := rig.history(t, login, version, agent, read[0], read[1:]...)
				got = append(got, strings.ReplaceAll(fmt.Sprintf("%d %v %s", response.Code, response.Header(), response.Body), agent, "the agent"))
			}
		}
		client.SubscribeAgent(t, "next", absentAgent)
		return append(got, client.AgentFrame(t, "next", apiMoveAccess.AgentEventResponderForTest))
	}

	hidden, absent := answers(carol, vaultAgent), answers(carol, absentAgent)
	if !slices.Equal(hidden, absent) || hidden[0] != noResponder {
		t.Errorf("a hidden agent answered\n%s\nwant what an absent agent answers\n%s", strings.Join(hidden, "\n"), strings.Join(absent, "\n"))
	}
	if asked, watches := rig.asked.Load(), rig.source.Watches(vaultAgent); asked != 0 || watches != 0 {
		t.Errorf("%d history requests and %d watches reached the agents that carol may not see, want none", asked, watches)
	}
	if seen := strings.Join(answers(bob, vaultAgent), "\n"); strings.Count(seen, vaultWords) != 4 {
		t.Errorf("bob, whom the project lists, got\n%s\nwant the replay, the frame and two pages of history", seen)
	}
}

func TestAPersonalTokenReadsItsPersonsAgentOnlyWhereItListsTheProject(t *testing.T) {
	t.Parallel()
	rig := newPrivacyRig(t, nil, false)
	for _, tc := range []struct {
		name     string
		projects []string
		opens    bool
	}{
		{"lists VAULT", []string{"VAULT"}, true},
		{"lists OPEN", []string{"OPEN"}, false},
		{"lists no project", []string{}, false},
	} {
		token := apitest.MintListingToken(t, rig.Handler, bob, tc.name, tc.projects)
		answers := map[string][]string{}
		for _, agent := range []string{absentAgent, vaultAgent, openAgent} {
			client := rig.DialBuild(t, "dev", apitest.WithBearer(token))
			client.SubscribeAgent(t, agent, agent)
			got := []string{client.AgentFrame(t, agent, apiMoveAccess.AgentEventResponderForTest)}
			for _, version := range []string{"/api/v1", "/api/v2"} {
				for _, before := range []string{"cursor", "probe"} {
					response := apitest.AgentRequest(t, rig.Handler, http.MethodGet, version+"/agents/"+agent+"/stream/history?before="+before, nil, token)
					got = append(got, strings.ReplaceAll(fmt.Sprintf("%d %v %s", response.Code, response.Header(), response.Body), agent, "the agent"))
				}
			}
			answers[agent] = got
		}
		seen, absent := answers[vaultAgent], answers[absentAgent]
		for agent, want := range map[string]bool{vaultAgent: tc.opens, openAgent: true} {
			got := answers[agent]
			if opens := got[0] == responding && strings.Count(strings.Join(got, "\n"), vaultWords) == 2; opens != want {
				t.Errorf("bob's agent %s opened for his token that %s: %t, want %t:\n%s", agent, tc.name, opens, want, strings.Join(got, "\n"))
			}
		}
		if !tc.opens && !slices.Equal(seen, absent) {
			t.Errorf("bob's token that %s got\n%s\nwant what an absent agent answers\n%s", tc.name, strings.Join(seen, "\n"), strings.Join(absent, "\n"))
		}
	}
}

func TestAnOpenAgentViewEndsWhenItsReaderLosesTheAgent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, login, agent string
		change             func(*testing.T, *privacyRig)
		public, keeps      bool
	}{
		{name: "the reader is taken off the project", login: bob, agent: vaultAgent,
			change: func(t *testing.T, rig *privacyRig) { rig.unlist(t, access.PrincipalPerson, bob) }},
		{name: "the agent begins to work on a hidden project", login: carol, agent: openAgent,
			change: func(t *testing.T, rig *privacyRig) { rig.hideOpenAgent(t) }},
		{name: "the agent begins to work on a project of the reader", login: bob, agent: openAgent, keeps: true,
			change: func(t *testing.T, rig *privacyRig) { rig.hideOpenAgent(t) }},
		{name: "the agent's project becomes private", login: carol, agent: vaultAgent, public: true,
			change: func(t *testing.T, rig *privacyRig) { rig.hideVault(t) }},
		{name: "the agent's project becomes private and lists the reader", login: bob, agent: vaultAgent, public: true, keeps: true,
			change: func(t *testing.T, rig *privacyRig) { rig.hideVault(t) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const first, last = `{"kind":"status","n":1}`, `{"kind":"status","n":2}`
			questions := &sightQuestions{}
			rig := newPublicRig(t, questions, false)
			rig.list(t, access.PrincipalPerson, bob)
			if !tc.public {
				rig.hideVault(t)
			}
			client := rig.DialBuild(t, "dev", apitest.AsUser(tc.login))
			rig.openAgentView(t, client, tc.agent)
			if response := rig.history(t, tc.login, "/api/v2", tc.agent, "cursor"); response.Code != http.StatusOK {
				t.Fatalf("the history answered %d %s before the change, want a page", response.Code, response.Body)
			}
			rig.held.Hold(t)
			rig.source.Publish(tc.agent, agentstream.Frame(first))
			rig.source.Publish(tc.agent, agentstream.Frame(vaultFrame))
			rig.awaitQueued(t, 1)
			answered := questions.answered.Load()
			rig.changeAccess(t, tc.change)
			if tc.keeps {
				apitest.WaitUntil(t, "the view to ask again whether its reader sees the agent", func() bool { return questions.answered.Load() > answered })
				rig.source.Publish(tc.agent, agentstream.Frame(last))
				rig.awaitQueued(t, 2)
			} else {
				apitest.WaitUntil(t, "the view to leave the agent's frames", func() bool { return rig.source.Viewers(tc.agent) == 0 })
			}
			asked, watches := rig.asked.Load(), rig.source.Watches(tc.agent)
			rig.held.Release()
			if got := client.AgentFrame(t, "agent", apiMoveAccess.AgentEventFrameForTest); got != first {
				t.Fatalf("the frame that was being written = %s, want %s", got, first)
			}
			if tc.keeps {
				for _, want := range []string{vaultFrame, last} {
					if got := client.AgentFrame(t, "agent", apiMoveAccess.AgentEventFrameForTest); got != want {
						t.Fatalf("the next frame = %s, want %s", got, want)
					}
				}
				return
			}
			if reason := client.EndedAs(t, "agent"); reason != apiMoveAccess.LiveEndedBehindForTest {
				t.Fatalf("the view ended as %q, want %q", reason, apiMoveAccess.LiveEndedBehindForTest)
			}
			client.SubscribeAgent(t, "agent", tc.agent)
			if got := client.AgentFrame(t, "agent", apiMoveAccess.AgentEventResponderForTest); got != noResponder {
				t.Errorf("the view opened again with %s, want %s", got, noResponder)
			}
			if response := rig.history(t, tc.login, "/api/v2", tc.agent, "cursor"); response.Code != http.StatusConflict {
				t.Errorf("the history answered %d %s after the change, want the 409 of an absent agent", response.Code, response.Body)
			}
			if rig.asked.Load() != asked || rig.source.Watches(tc.agent) != watches {
				t.Error("a history request or a watch reached the agent after the change")
			}
		})
	}
}

func TestAnAgentViewThatLostItsReaderIsCountedUntilItsRelayReturned(t *testing.T) {
	t.Parallel()
	rig := newPrivacyRig(t, nil, false)
	leaving, held := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(held) })
	t.Cleanup(release)
	rig.source.leaving = func() {
		close(leaving)
		<-held
	}
	client := rig.DialBuild(t, "dev", apitest.AsUser(bob))
	rig.openAgentView(t, client, vaultAgent)
	rig.changeAccess(t, func(t *testing.T, rig *privacyRig) { rig.unlist(t, access.PrincipalPerson, bob) })
	testwait.Receive(t, "the relay to begin to leave the agent's frames", leaving)
	if reason := client.EndedAs(t, "agent"); reason != apiMoveAccess.LiveEndedBehindForTest {
		t.Fatalf("the view ended as %q, want %q", reason, apiMoveAccess.LiveEndedBehindForTest)
	}
	uncounted := make(chan struct{})
	go func() {
		rig.Served.AgentSubscriptions.Wait()
		close(uncounted)
	}()
	testwait.Quiet(t, "the end of the view's count while its relay is held", uncounted, 500*time.Millisecond,
		"the page has heard the view's end, and no state shows whether the view still waits for the relay that the test holds")
	release()
	testwait.Receive(t, "the end of the view's count once its relay returned", uncounted)
}

func TestAnAgentViewThatEndsByItselfKeepsItsQueuedFramesBack(t *testing.T) {
	t.Parallel()
	const first, queued = `{"kind":"status","n":1}`, 10
	rig := newPrivacyRig(t, nil, false)
	client := rig.DialBuild(t, "dev", apitest.AsUser(bob))
	rig.openAgentView(t, client, vaultAgent)
	rig.held.Hold(t)
	rig.source.Publish(vaultAgent, agentstream.Frame(first))
	for range queued {
		rig.source.Publish(vaultAgent, agentstream.Frame(vaultFrame))
	}
	rig.awaitQueued(t, queued)
	rig.source.Publish(vaultAgent, paddedFrame(0, apiMoveAccess.AgentStreamBufferBytesForTest+1))
	rig.awaitQueued(t, queued+1)
	rig.changeAccess(t, func(t *testing.T, rig *privacyRig) { rig.unlist(t, access.PrincipalPerson, bob) })
	rig.held.Release()
	if got := client.AgentFrame(t, "agent", apiMoveAccess.AgentEventFrameForTest); got != first {
		t.Fatalf("the frame that was being written = %s, want %s", got, first)
	}
	if reason := client.EndedAs(t, "agent"); reason != apiMoveAccess.LiveEndedBehindForTest {
		t.Errorf("the view ended as %q, want %q", reason, apiMoveAccess.LiveEndedBehindForTest)
	}
}

func TestAHiddenAgentOpensOnceItsReaderMaySeeIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, agent string
		change      func(*testing.T, *privacyRig)
	}{
		{"the project lists the reader", vaultAgent, func(t *testing.T, rig *privacyRig) { rig.list(t, access.PrincipalPerson, carol) }},
		{"a new agent proves its person", absentAgent, func(t *testing.T, rig *privacyRig) {
			apitest.SeedSession(t, rig.Database, absentAgent, "")
			if _, err := access.TieSession(t.Context(), rig.Database.Pool, absentAgent, carol, access.ProofHeld); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newPrivacyRig(t, nil, false)
			rig.source.SetReplay(tc.agent, agentstream.Frame(vaultFrame))
			client := rig.DialBuild(t, "dev", apitest.AsUser(carol))
			client.SubscribeAgent(t, "agent", tc.agent)
			if got := client.AgentFrame(t, "agent", apiMoveAccess.AgentEventResponderForTest); got != noResponder {
				t.Fatalf("the view opened with %s, want %s", got, noResponder)
			}
			tc.change(t, rig)
			if reason := client.EndedAs(t, "agent"); reason != apiMoveAccess.LiveEndedBehindForTest {
				t.Fatalf("the view ended as %q, want %q", reason, apiMoveAccess.LiveEndedBehindForTest)
			}
			client.SubscribeAgent(t, "agent", tc.agent)
			if got := client.AgentFrame(t, "agent", apiMoveAccess.AgentEventResponderForTest); got != responding {
				t.Errorf("the view opened again with %s, want %s", got, responding)
			}
		})
	}
}

func TestAnAgentViewEndsWhenItsQuestionGetsNoAnswer(t *testing.T) {
	t.Parallel()
	database := &silentDatabase{}
	rig := newPrivacyRig(t, database, true)
	client := rig.DialBuild(t, "dev", apitest.AsUser(bob))
	rig.Sockets(t, 1)
	rig.passAccessRefresh(t)
	rig.openAgentView(t, client, vaultAgent)
	lost := rig.fake.Now()
	rig.unlist(t, access.PrincipalPerson, bob)
	database.silent.Store(true)
	for _, step := range []struct {
		what  string
		after time.Duration
	}{
		{"the check of open sockets' access", apiMoveAccess.SocketAccessRefreshIntervalForTest},
		{"the limit of that check", 2 * apiMoveAccess.SocketAccessRefreshIntervalForTest},
		{"the limit of the view's question", 2*apiMoveAccess.SocketAccessRefreshIntervalForTest + apiMoveAccess.AgentStreamSightTimeoutForTest},
	} {
		due := lost.Add(step.after)
		rig.fake.AwaitArmedAt(t, step.what, due)
		client.SentNothingUnread(t, "before "+step.what)
		rig.fake.Set(due)
	}
	if reason := client.EndedAs(t, "agent"); reason != apiMoveAccess.LiveEndedDroppedForTest {
		t.Errorf("the view ended as %q, want %q", reason, apiMoveAccess.LiveEndedDroppedForTest)
	}
}

func TestAnAgentViewComesBackAfterAnOutageOfTheDatabase(t *testing.T) {
	t.Parallel()
	database := &brokenDatabase{}
	rig := newPrivacyRig(t, database, true)
	client := rig.DialBuild(t, "dev", apitest.AsUser(bob))
	rig.Sockets(t, 1)
	rig.passAccessRefresh(t)
	rig.openAgentView(t, client, vaultAgent)
	database.broken.Store(true)
	rig.passAccessRefresh(t)
	for again, view := range []string{"the open view", "the view that the page opened again"} {
		if again > 0 {
			client.SubscribeAgent(t, "agent", vaultAgent)
		}
		if reason := client.EndedAs(t, "agent"); reason != apiMoveAccess.LiveEndedDroppedForTest {
			t.Fatalf("%s ended as %q, want %q", view, reason, apiMoveAccess.LiveEndedDroppedForTest)
		}
	}
	database.broken.Store(false)
	rig.openAgentView(t, client, vaultAgent)
}

func TestAnAgentViewEndsInTimeWhileAnotherViewReadsTheirReader(t *testing.T) {
	t.Parallel()
	gate := storetest.NewStatementGate()
	rig := newPrivacyRig(t, gate, true)
	page := rig.open(t, bob)
	page.subscribe(t, nil)
	rig.openAgentView(t, page.client, vaultAgent)
	reading := make(chan struct{})
	gate.Arm(func(query pgx.TraceQueryStartData) bool { return readsReader(query.SQL) },
		func(ctx context.Context, _ *pgx.Conn) {
			close(reading)
			<-ctx.Done()
		})
	rig.list(t, access.PrincipalPerson, carol)
	testwait.Receive(t, "the events view's read of its reader", reading)
	rig.passAccessRefresh(t)
	limit := rig.fake.Now().Add(apiMoveAccess.AgentStreamSightTimeoutForTest)
	rig.fake.AwaitArmedAt(t, "the limit of the agent view's question", limit)
	rig.fake.Set(limit)
	if reason := page.client.EndedAs(t, "agent"); reason != apiMoveAccess.LiveEndedDroppedForTest {
		t.Errorf("the view ended as %q, want %q", reason, apiMoveAccess.LiveEndedDroppedForTest)
	}
	apitest.WaitUntil(t, "the view to leave the agent's frames", func() bool { return rig.source.Viewers(vaultAgent) == 0 })
}

func TestOpenPagesHearThatTheLastRestrictionEnded(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		login          string
		restrict, free func(*testing.T, *privacyRig)
	}{
		"the last private project turns public": {
			login:    carol,
			restrict: func(t *testing.T, rig *privacyRig) { rig.hideVault(t) },
			free:     func(t *testing.T, rig *privacyRig) { rig.setVisibility(t, "VAULT", model.ProjectPublic) },
		},
		"the last limited member becomes a full one": {
			login:    dave,
			restrict: func(t *testing.T, rig *privacyRig) { rig.setMemberKind(t, dave, model.MemberRestricted) },
			free:     func(t *testing.T, rig *privacyRig) { rig.setMemberKind(t, dave, model.MemberFull) },
		},
	} {
		for between, fails := range map[string]bool{"": false, ", after a check that failed": true} {
			t.Run(name+between, func(t *testing.T) {
				t.Parallel()
				gate := storetest.NewStatementGate()
				rig := newPublicRig(t, gate, true)
				page, watcher := rig.open(t, tc.login), rig.DialBuild(t, "dev", apitest.AsUser(tc.login))
				rig.Sockets(t, 2)
				tc.restrict(t, rig)
				rig.passAccessRefresh(t)
				if fails {
					gate.Arm(readsRestriction, func(ctx context.Context, conn *pgx.Conn) { _ = conn.Close(ctx) })
					rig.passAccessRefresh(t)
				}
				page.subscribe(t, nil)
				page.forget()
				watcher.SubscribeAgent(t, "agent", vaultAgent)
				if got := watcher.AgentFrame(t, "agent", apiMoveAccess.AgentEventResponderForTest); got != noResponder {
					t.Fatalf("the view opened with %s, want %s", got, noResponder)
				}
				tc.free(t, rig)
				rig.passAccessRefresh(t)
				if reason := watcher.EndedAs(t, "agent"); reason != apiMoveAccess.LiveEndedBehindForTest {
					t.Fatalf("the view ended as %q, want %q", reason, apiMoveAccess.LiveEndedBehindForTest)
				}
				rig.openAgentView(t, watcher, vaultAgent)
				want := apitest.SeedEvents(t, rig.Database, rig.vault, 1, 0)
				last := apitest.SeedEvents(t, rig.Database, rig.public, 1, 0)
				if got := page.through(t, last); !slices.Contains(got, want) || page.ends != 0 {
					t.Errorf("%s got the events %v and the view ended %d times, want VAULT's %d among them and no end", tc.login, got, page.ends, want)
				}
				rig.passQuietCheck(t)
			})
		}
	}
}

func TestAMemberLimitedOnAnOpenPageGetsNobodyElsesMarks(t *testing.T) {
	t.Parallel()
	for how, noticeLost := range map[string]bool{"told": false, "found by the check alone": true} {
		for where, replayed := range map[string]bool{"live": false, "replayed": true} {
			t.Run(how+"/"+where, func(t *testing.T) {
				t.Parallel()
				rig := newPublicRig(t, nil, noticeLost)
				limited, full := rig.open(t, dave), rig.open(t, carol)
				for _, page := range []*feedPage{limited, full} {
					page.subscribe(t, nil)
					page.forget()
				}
				rig.changeAccess(t, func(t *testing.T, rig *privacyRig) {
					rig.setMemberKind(t, dave, model.MemberRestricted)
					if noticeLost {
						rig.passAccessRefresh(t)
					}
				})
				if !replayed {
					limited.step(t)
				}
				var own, every []int64
				for _, mark := range []func(string) model.Event{issueMark, threadMark} {
					others, mine := rig.append(t, mark(carol)), rig.append(t, mark(dave))
					own, every = append(own, mine), append(every, others, mine)
				}
				last := apitest.SeedEvents(t, rig.Database, rig.public, 1, 0)
				if got, want := limited.through(t, last), append(own, last); !slices.Equal(got, want) || limited.ends != 1 || limited.rereads != 1 {
					t.Errorf("the limited member got the events %v after %d ends and was told %d times to read again, want %v, once and once",
						got, limited.ends, limited.rereads, want)
				}
				if got, want := full.through(t, last), append(every, last); !slices.Equal(got, want) || full.ends != 0 {
					t.Errorf("the full member got the events %v after %d ends, want %v and none", got, full.ends, want)
				}
			})
		}
	}
}

func asksOfReaders(statements []apitest.DrivenStatement) []apitest.DrivenStatement {
	return slices.DeleteFunc(statements, func(statement apitest.DrivenStatement) bool {
		return !strings.Contains(statement.Sql, "record_visibility as materialized") && !strings.Contains(statement.Sql, "SessionContentClause")
	})
}

func TestAPageAsksNothingMoreWhileEverythingIsPublic(t *testing.T) {
	t.Parallel()
	statements := &apitest.PoolStatements{}
	rig := newPublicRig(t, statements, true)
	page := rig.open(t, carol)
	from := statements.Count()
	page.subscribe(t, nil)
	var want []int64
	for _, written := range rig.everyKind(t) {
		want = append(want, rig.append(t, written.event))
	}
	if got := page.through(t, want[len(want)-1]); !slices.Equal(got, want) {
		t.Errorf("carol got the events %v, want each of %v", got, want)
	}
	if asked := asksOfReaders(statements.Since(from)); len(asked) != 0 {
		t.Errorf("the page asked what its reader may see: %+v", asked)
	}
	from = statements.Count()
	rig.append(t, model.Event{Type: model.AccessGroupChangedEventType, Payload: model.AccessGroupEventPayload{Name: "crew", Change: model.AccessGroupCreated}})
	page.through(t, rig.storeEvent(t, "OPEN", model.ProjectCreatedEventType, `{"visibility": "public"}`))
	if slices.ContainsFunc(statements.Since(from), func(statement apitest.DrivenStatement) bool { return readsReader(statement.Sql) }) {
		t.Error("a change of a group or a new public project made the page read again which projects its reader sees")
	}
	from = statements.Count()
	rig.openAgentView(t, page.client, vaultAgent)
	if response := rig.history(t, carol, "/api/v2", vaultAgent, "cursor"); response.Code != http.StatusOK {
		t.Errorf("the history answered %d %s, want a page", response.Code, response.Body)
	}
	if asked := asksOfReaders(statements.Since(from)); len(asked) != 0 {
		t.Errorf("the agent view and the history asked whether their reader may see the agent: %+v", asked)
	}
}
