//go:build testhooks

package access_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/routedrives"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const (
	reasonOpenAgent  = "session-of-SEEN-0001"
	reasonOtherAgent = "session-of-HIDDEN-0002"
	reasonTitle      = "the sealed rewrite"
	reasonOpenTitle  = "the open rewrite"
	reasonText       = "session " + apitest.SightHiddenSession + " (" + reasonTitle + ") does not advertise steer"
	reasonOpenText   = "session " + reasonOpenAgent + " (" + reasonOpenTitle + ") does not advertise steer"
	reasonHidden     = "the delivery failed"
	reasonRole       = "role:legion-hidden-tester"
)

type reasonState struct {
	state string
	seen  time.Time
}

type reasonListener struct {
	mu       sync.Mutex
	titles   map[string]string
	states   map[string]reasonState
	roles    map[string][]string
	steers   string
	down     bool
	onLookup func()
}

func (l *reasonListener) set(change func(*reasonListener)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	change(l)
}

func (l *reasonListener) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	l.mu.Lock()
	titles, steers, down, onLookup := maps.Clone(l.titles), l.steers, l.down, l.onLookup
	states, roles := maps.Clone(l.states), maps.Clone(l.roles)
	l.mu.Unlock()
	answer := func(status int, body any) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
	}
	record := func(session string) map[string]any {
		modes := []string{"btw"}
		if session == steers {
			modes = append(modes, "steer")
		}
		listed, set := states[session]
		if !set {
			listed = reasonState{state: envoy.StateLive, seen: time.Now()}
		}
		return map[string]any{"session_id": session, "title": titles[session], "dir": "/srv", "machine_id": "a-machine",
			"roles": append([]string{}, roles[session]...), "capabilities": modes, "state": listed.state, "last_seen": listed.seen.UnixMilli()}
	}
	session, lookup := strings.CutPrefix(r.URL.Path, "/v1/registry/")
	if lookup && onLookup != nil {
		onLookup()
	}
	switch {
	case down:
		answer(http.StatusServiceUnavailable, map[string]any{"error": "the listener cannot read its registry"})
	case lookup && titles[session] != "":
		answer(http.StatusOK, record(session))
	case lookup:
		answer(http.StatusNotFound, map[string]any{"error": "no live session " + session})
	case r.URL.Path == "/v1/sessions":
		sessions := []map[string]any{}
		for _, session := range slices.Sorted(maps.Keys(titles)) {
			sessions = append(sessions, record(session))
		}
		answer(http.StatusOK, sessions)
	case r.URL.Path == "/v1/interests/":
		answer(http.StatusOK, []any{})
	default:
		answer(http.StatusNotFound, map[string]any{"error": "not found"})
	}
}

type reasonReader struct {
	name, login, session, token string
	caller                      *testserver.BrokerCaller
	told                        bool
}

type reasonWorld struct {
	*routedrives.SightFixture
	listener                                         *reasonListener
	member, outsider, restricted, agent, inside, own reasonReader
}

func newReasonWorld(t *testing.T, tracer pgx.QueryTracer, whilePublic func(*reasonWorld)) *reasonWorld {
	t.Helper()
	own := uuid.NewString()
	w := &reasonWorld{listener: &reasonListener{titles: map[string]string{
		apitest.SightHiddenSession: reasonTitle, reasonOtherAgent: reasonTitle, own: reasonTitle, reasonOpenAgent: reasonOpenTitle,
	}}}
	server := httptest.NewServer(w.listener)
	testcleanup.Add(t, server.Close)
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{TestHooks: true, EnvoyURL: server.URL, NoAgentPublisher: true, Tracer: tracer, Register: apptest.RegisterModules})
	w.member = reasonReader{name: "a member of the agent's project", login: apitest.SightControl, told: true}
	w.outsider = reasonReader{name: "an outsider", login: apitest.SightOutsider}
	w.restricted = reasonReader{name: "a restricted member", login: apitest.SightRestricted}
	w.agent = newReasonAgent(t, rig, "a member's agent for another project", uuid.NewString(), apitest.SightSeen)
	w.inside = newReasonAgent(t, rig, "a member's agent for the agent's project", uuid.NewString(), apitest.SightHidden)
	w.inside.told = true
	w.own = newReasonAgent(t, rig, "the agent itself", own, apitest.SightSeen)
	routedrives.SightFixtureOn(t, rig, func(f *routedrives.SightFixture) {
		w.SightFixture = f
		apitest.SeedExec(t, rig.Database, "place the agents", `insert into session_projects (session_id, project_key) values ($1, $4), ($2, $5), ($3, $5)`,
			reasonOpenAgent, reasonOtherAgent, own, apitest.SightSeen, apitest.SightHidden)
		apitest.SeedExec(t, rig.Database, "the open agent is the limited member's own", `insert into agent_sessions (id, person) values ($1, $2)
			on conflict (id) do update set person = excluded.person`, reasonOpenAgent, apitest.SightRestricted)
		apitest.SeedExec(t, rig.Database, "the limited member signed in to the open agent", `insert into session_owners (session_id, login) values ($1, $2)`, reasonOpenAgent, apitest.SightRestricted)
		for _, person := range []string{apitest.SightControl, apitest.SightOutsider} {
			testserver.SeedMember(t, rig.Database, rig.Deps, person, "full", "")
		}
		testserver.SeedMember(t, rig.Database, rig.Deps, apitest.SightRestricted, "restricted", apitest.SightSeen)
		whilePublic(w)
	})
	return w
}

func newReasonAgent(t *testing.T, rig *testserver.BrokerTokenRig, name, session, project string) reasonReader {
	t.Helper()
	caller := testserver.NewBrokerCaller(t)
	answer := apitest.LiveNamedToken(caller.Jkt)
	answer.Session, answer.Person, answer.Projects = session, apitest.SightControl, []string{project}
	token := "token-of-" + session
	rig.Broker.Says(token, answer)
	return reasonReader{name: name, session: session, token: token, caller: caller}
}

func (w *reasonWorld) request(t *testing.T, reader reasonReader, method, path string, body any, key string) *http.Request {
	t.Helper()
	var request *http.Request
	if reader.caller != nil {
		request = reader.caller.Presenting(t, method, path, reader.token, body)
	} else {
		request = apitest.NewDispatchRequest(t, method, path, body, reader.login)
	}
	if method != http.MethodGet {
		if key == "" {
			key = uuid.NewString()
		}
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	return request
}

func (w *reasonWorld) send(t *testing.T, reader reasonReader, method, path string, body any, key string) *httptest.ResponseRecorder {
	t.Helper()
	return w.Rig.Serve(w.request(t, reader, method, path, body, key))
}

func (w *reasonWorld) posted(t *testing.T, reader reasonReader, path string, body any, key string) string {
	t.Helper()
	response := w.send(t, reader, http.MethodPost, path, body, key)
	if response.Code != http.StatusCreated {
		t.Fatalf("POST %s of %s: %d %s", path, reader.name, response.Code, response.Body)
	}
	return apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, response).ID
}

func (w *reasonWorld) plantOnComment(t *testing.T, comment string) {
	t.Helper()
	apitest.SeedExec(t, w.Rig.Database, "fail a comment's deliveries", `
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, error, resolve_error) values
			($1::uuid, 'session:' || $2::text, 100, 'steer', $2::text, 'failed', $4::text, $4::text),
			($1::uuid, $6::text, 100, 'steer', null, 'failed', null, $4::text),
			($1::uuid, 'session:' || $3::text, 100, 'steer', $3::text, 'failed', $5::text, null),
			($1::uuid, 'role:reviewer', 100, 'steer', null, 'failed', '', null)`,
		comment, apitest.SightHiddenSession, reasonOpenAgent, reasonText, reasonOpenText, reasonRole)
}

func (w *reasonWorld) plantOnMessage(t *testing.T, message string) {
	t.Helper()
	apitest.SeedExec(t, w.Rig.Database, "fail a message's deliveries", `
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, error, queues_unknown_session)
		select mention.comment_id, mention.target, planted.attempt, 'steer', planted.session, 'failed', planted.error, true
		from comment_mentions mention, (values (100, $2::text, $4::text), (101, $3::text, $5::text)) as planted (attempt, session, error)
		where mention.comment_id = $1::uuid`,
		message, apitest.SightHiddenSession, reasonOpenAgent, reasonText, reasonOpenText)
}

func (w *reasonWorld) plantOnRoleMessage(t *testing.T, message string) {
	t.Helper()
	w.addressToRole(t, message)
	w.plantOnMessage(t, message)
	apitest.SeedExec(t, w.Rig.Database, "fail a message's delivery to no session", `
		insert into comment_deliveries (comment_id, target, attempt, delivery, state, error, queues_unknown_session)
		values ($1::uuid, $3, 102, 'steer', 'failed', $2, true)`,
		message, reasonText, reasonRole)
}

func (w *reasonWorld) addressToRole(t *testing.T, message string) {
	t.Helper()
	apitest.SeedExec(t, w.Rig.Database, "take away the message's own recipient", `delete from comment_mentions where comment_id = $1::uuid`, message)
	apitest.SeedExec(t, w.Rig.Database, "address the message to a role", `insert into comment_mentions (comment_id, target, delivery) values ($1::uuid, $2, 'steer')`, message, reasonRole)
	apitest.SeedExec(t, w.Rig.Database, "address its attempts to the role", `update comment_deliveries set target = $2 where comment_id = $1::uuid`, message, reasonRole)
}

func (w *reasonWorld) plantOnBroadcast(t *testing.T, broadcast string) {
	t.Helper()
	apitest.SeedExec(t, w.Rig.Database, "fail a broadcast's deliveries", `
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, error, queues_unknown_session)
		select id, 'session:' || direct_session_id, planted.attempt, 'steer', planted.session, 'failed', planted.error, true
		from comments, (values (100, $2::text, $4::text), (101, $3::text, $5::text)) as planted (attempt, session, error)
		where broadcast_id = $1::uuid`,
		broadcast, apitest.SightHiddenSession, reasonOpenAgent, reasonText, reasonOpenText)
}

func (w *reasonWorld) mentioned(t *testing.T, session string) string {
	t.Helper()
	return testserver.SeededID(t, w.Rig, "comment", "/api/v1/issues/"+w.SeenWaiting+"/comments", map[string]any{
		"body": "Can this ship?", "mentions": []map[string]any{{"target": "session:" + session}}, "delivery": "btw",
	})
}

func (w *reasonWorld) addressed(t *testing.T, session string) string {
	t.Helper()
	return testserver.SeededID(t, w.Rig, "message", "/api/v1/issues/"+w.SeenWaiting+"/messages", map[string]any{
		"body": "Can this ship?", "target": "session:" + session, "delivery": "btw",
	})
}

type reasonsOf func(told bool) []string

// answered is an agent's answer to a message. It mentions nobody, so that only the attempt that it answers names its recipient.
func (w *reasonWorld) answered(t *testing.T) string {
	t.Helper()
	return w.posted(t, w.own, "/api/v2/messages/"+w.addressed(t, w.own.session)+"/replies", map[string]any{"attempt": 1, "body": "It can."}, "")
}

func (w *reasonWorld) failedRoleMessage(t *testing.T) string {
	t.Helper()
	id := w.addressed(t, apitest.SightHiddenSession)
	w.addressToRole(t, id)
	apitest.SeedExec(t, w.Rig.Database, "fail the message to the role", `update comment_deliveries set state = 'failed', session_id = null where comment_id = $1::uuid`, id)
	return id
}

func reasonLine(target, session, state, reason, resolve any) string {
	return fmt.Sprintf("target=%v session=%v state=%v error=%v resolve_error=%v", target, session, state, reason, resolve)
}

func reasonShown(told bool) string {
	if told {
		return reasonText
	}
	return reasonHidden
}

func reasonsOnFailedMentions(told bool) []string {
	failed := []string{
		reasonLine("session:"+apitest.SightHiddenSession, apitest.SightHiddenSession, "failed", reasonShown(told), reasonShown(told)),
		reasonLine("session:"+reasonOpenAgent, reasonOpenAgent, "failed", reasonOpenText, nil),
		reasonLine("role:reviewer", nil, "failed", "", nil),
	}
	if told {
		return append(failed, reasonLine(reasonRole, nil, "failed", nil, reasonText))
	}
	return failed
}

func reasonsOnComment(told bool) []string {
	if told {
		return reasonsOnFailedMentions(true)
	}
	return append(reasonsOnFailedMentions(false), reasonLine(reasonRole, nil, "queued", nil, nil))
}

func reasonsOnIssueComments(told bool) []string {
	if !told {
		return reasonsOnComment(false)
	}
	return append(reasonsOnComment(true),
		reasonLine(reasonRole, apitest.SightHiddenSession, "failed", reasonText, nil),
		reasonLine(reasonRole, reasonOpenAgent, "failed", reasonOpenText, nil),
		reasonLine(reasonRole, nil, "failed", reasonText, nil))
}

func reasonsOnDirectPost(told bool) []string {
	return []string{
		reasonLine("session:"+reasonOpenAgent, apitest.SightHiddenSession, "failed", reasonShown(told), nil),
		reasonLine("session:"+reasonOpenAgent, reasonOpenAgent, "failed", reasonOpenText, nil),
	}
}

func reasonsOnRetriedMessage(told bool) []string {
	return []string{reasonLine(nil, apitest.SightHiddenSession, "failed", reasonShown(told), nil)}
}

func reasonsOnRetriedRoleMessage(told bool) []string {
	if told {
		return []string{reasonLine(nil, "", "failed", reasonText, nil)}
	}
	return []string{reasonLine(nil, "", "queued", nil, nil)}
}

func reasonsOnMessage(told bool) []string {
	return append(reasonsOnRetriedMessage(told), reasonLine(nil, reasonOpenAgent, "failed", reasonOpenText, nil))
}

func reasonsOnRoleMessage(told bool) []string {
	if told {
		return append(reasonsOnMessage(true), reasonsOnRetriedRoleMessage(true)...)
	}
	return reasonsOnRetriedRoleMessage(false)
}

// reasonsOnMessagesOfAnAgent is what an agent's list shows: a message that came to the agent through a role is in the list of who
// reads what became of the role's deliveries.
func reasonsOnMessagesOfAnAgent(told bool) []string {
	if !told {
		return reasonsOnMessage(false)
	}
	return append(reasonsOnRoleMessage(true), reasonsOnMessage(true)...)
}

func reasonsOnRetriedComment(told bool) []string {
	return []string{reasonLine("session:"+apitest.SightHiddenSession, apitest.SightHiddenSession, "failed", reasonShown(told), nil)}
}

func reasonsIn(t *testing.T, body []byte) []string {
	t.Helper()
	var answer any
	if err := json.Unmarshal(body, &answer); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	var lines []string
	var walk func(any)
	walk = func(value any) {
		switch value := value.(type) {
		case []any:
			for _, item := range value {
				walk(item)
			}
		case map[string]any:
			if tries, grouped := value["attempts"].([]any); grouped {
				for _, each := range tries {
					if try, held := each.(map[string]any); held {
						if agent, names := try["agent"]; names {
							try["target"], try["session_id"] = value["target"], agent
						}
					}
				}
			}
			_, attempt := value["attempt"]
			_, envelope := value["envelope_id"]
			if attempt && envelope && (value["state"] != "pending" || value["error"] != nil) {
				lines = append(lines, reasonLine(value["target"], value["session_id"], value["state"], value["error"], value["resolve_error"]))
			}
			for _, item := range value {
				walk(item)
			}
		}
	}
	walk(answer)
	slices.Sort(lines)
	return slices.Compact(lines)
}

func requireReasons(t *testing.T, what string, response *httptest.ResponseRecorder, want []string) {
	t.Helper()
	if response.Code/100 != 2 {
		t.Errorf("%s: %d %s, want an answer", what, response.Code, response.Body)
		return
	}
	want = slices.Compact(slices.Sorted(slices.Values(want)))
	if got := reasonsIn(t, response.Body.Bytes()); !slices.Equal(got, want) {
		t.Errorf("%s shows the deliveries\n%s\nwant\n%s", what, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

type reasonRow struct {
	route   string
	readers []reasonReader
	answer  func(t *testing.T, reader reasonReader) *httptest.ResponseRecorder
	reasons reasonsOf
}

type reasonRows struct {
	*reasonWorld
	rows []reasonRow
}

func (r *reasonRows) read(route string, readers []reasonReader, path string, reasons reasonsOf) {
	r.rows = append(r.rows, reasonRow{"GET " + route, readers, func(t *testing.T, reader reasonReader) *httptest.ResponseRecorder {
		return r.send(t, reader, http.MethodGet, path, nil, "")
	}, reasons})
}

func (r *reasonRows) write(route string, readers []reasonReader, post func(*testing.T, reasonReader) string, body any, reasons reasonsOf) {
	method, pattern, _ := strings.Cut(route, " ")
	r.rows = append(r.rows, reasonRow{route, readers, func(t *testing.T, reader reasonReader) *httptest.ResponseRecorder {
		return r.send(t, reader, method, strings.NewReplacer("{id}", post(t, reader), "{attempt}", "1").Replace(pattern), body, "")
	}, reasons})
}

func (r *reasonRows) create(
	route string, readers []reasonReader, path func(*testing.T) string, body any, plant func(*testing.T, string), reasons reasonsOf,
) {
	r.rows = append(r.rows, reasonRow{route, readers, func(t *testing.T, reader reasonReader) *httptest.ResponseRecorder {
		to, key := path(t), uuid.NewString()
		plant(t, r.posted(t, reader, to, body, key))
		repeat := r.send(t, reader, http.MethodPost, to, body, key)
		if !apitest.Replayed(repeat) {
			t.Errorf("the repeat of %s by %s: %d %v, want a replay", route, reader.name, repeat.Code, repeat.Header())
		}
		return repeat
	}, reasons})
}

func (r *reasonRows) retry(route, post, session string, reasons reasonsOf, readers ...reasonReader) {
	pattern := strings.TrimPrefix(route, "POST ")
	r.rows = append(r.rows, reasonRow{route, readers, func(t *testing.T, reader reasonReader) *httptest.ResponseRecorder {
		committed := api.ServerAfterDeliveryCommitForTest(r.Rig.Served)
		*committed = func(_ context.Context, write core.DeliveryWriteForTest) {
			apitest.SeedExec(t, r.Rig.Database, "fail the retry", `
				update comment_deliveries set state = 'failed', session_id = nullif($2, ''), error = $3 where comment_id = $1::uuid and state = 'pending'`,
				write.PostID, session, reasonText)
		}
		r.Rig.Served.SettleNotices = &core.SettleNotices{Waiting: map[string]map[uint64]chan struct{}{}}
		defer func() { *committed, r.Rig.Served.SettleNotices = nil, nil }()
		return r.send(t, reader, http.MethodPost, strings.Replace(pattern, "{id}", post, 1), map[string]any{"delivery": "steer"}, "")
	}, reasons})
}

func (r *reasonRows) check(t *testing.T, version2 bool) {
	t.Helper()
	for _, route := range core.RoutesAndEntries(apptest.Table(api.ServerDepsForTest(r.Rig.Served).TestHooks.Enabled)) {
		name := route.Method + " " + route.Pattern
		if !route.AtSecondAddress() && strings.HasPrefix(route.Pattern, "/api/v2/") == version2 && api.AnswersDeliveriesForTest(route) &&
			!slices.ContainsFunc(r.rows, func(row reasonRow) bool { return row.route == name }) {
			t.Errorf("no row reads the deliveries that %s answers", name)
		}
	}
	for _, row := range r.rows {
		for _, reader := range row.readers {
			requireReasons(t, row.route+" by "+reader.name, row.answer(t, reader), row.reasons(reader.told))
		}
	}
}

func reasonAnswers(t *testing.T, version string, more func(*testing.T, *reasonRows, []reasonReader, []reasonReader)) {
	t.Helper()
	at := "/api/" + version
	var retriedComment, retriedMessage, retriedRole, retriedAnswer, retriedRoleAnswer string
	var retriedDeliveries [3][2]string
	w := newReasonWorld(t, nil, func(w *reasonWorld) {
		issue, document := "/api/v1/issues/"+w.Seen.Issue, "/api/v1/artifacts/"+w.Seen.Document
		w.plantOnComment(t, w.Seen.Comment)
		w.plantOnRoleMessage(t, w.Seen.Message)
		w.plantOnComment(t, testserver.SeededID(t, w.Rig, "comment", document+"/comments", map[string]any{"body": "On the document."}))
		w.plantOnComment(t, testserver.SeededID(t, w.Rig, "comment", issue+"/comments", map[string]any{"body": "Under the issue.", "under": "dispatch://" + w.Seen.Issue}))
		documentAsk := testserver.SeededID(t, w.Rig, "ask", document+"/asks", map[string]any{"question": "Which way for the document?"})
		w.plantOnComment(t, testserver.SeededID(t, w.Rig, "comment", document+"/comments", map[string]any{"body": "The left.", "ask_id": documentAsk}))
		asks := []string{w.Seen.Ask}
		for _, person := range []string{apitest.SightControl, apitest.SightOutsider} {
			asks = append(asks, testserver.SeededID(t, w.Rig, "ask", issue+"/asks", map[string]any{"question": "Is this yours?", "asked_of": person}))
		}
		for _, ask := range asks {
			w.plantOnComment(t, testserver.SeededID(t, w.Rig, "comment", issue+"/comments", map[string]any{"body": "The right.", "ask_id": ask}))
		}
		w.plantOnMessage(t, testserver.SeededID(t, w.Rig, "message", "/api/v1/agents/"+reasonOpenAgent+"/messages", map[string]any{
			"body": "Where do you go next?", "delivery": "btw",
		}))
		retriedComment, retriedMessage, retriedRole = w.mentioned(t, apitest.SightHiddenSession), w.addressed(t, apitest.SightHiddenSession), w.failedRoleMessage(t)
		retriedAnswer, retriedRoleAnswer = w.answered(t), w.answered(t)
		for reader := range retriedDeliveries {
			retriedDeliveries[reader] = [2]string{w.mentioned(t, apitest.SightHiddenSession), w.addressed(t, apitest.SightHiddenSession)}
			for _, post := range retriedDeliveries[reader] {
				apitest.SeedExec(t, w.Rig.Database, "fail the delivery to retry", `update comment_deliveries set state = 'failed', session_id = $2, error = $3 where comment_id = $1::uuid`,
					post, apitest.SightHiddenSession, reasonText)
			}
		}
		apitest.SeedExec(t, w.Rig.Database, "let an answer come from the holder of a role", `update comments set answer_target = $2 where id = $1::uuid`, retriedRoleAnswer, reasonRole)
		apitest.SeedExec(t, w.Rig.Database, "fail the mention to retry", `update comment_deliveries set state = 'failed' where comment_id = $1::uuid`, retriedComment)
		apitest.SeedExec(t, w.Rig.Database, "fail the message to retry", `update comment_deliveries set state = 'failed' where comment_id = $1::uuid`, retriedMessage)
	})
	r := &reasonRows{reasonWorld: w}
	people, everyone := []reasonReader{w.member, w.outsider}, []reasonReader{w.member, w.outsider, w.agent}
	to := func(path string) func(*testing.T) string { return func(*testing.T) string { return at + path } }
	note := map[string]any{"body": "A note."}
	message := func(t *testing.T, reader reasonReader) string {
		id := w.posted(t, reader, "/api/v1/issues/"+w.SeenWaiting+"/messages", note, "")
		w.plantOnRoleMessage(t, id)
		return id
	}

	r.read(at+"/agents/{session_id}/messages", people, at+"/agents/"+reasonOpenAgent+"/messages", reasonsOnMessagesOfAnAgent)
	r.read(at+"/artifacts/{id}/comments", everyone, at+"/artifacts/"+w.Seen.Document+"/comments", reasonsOnComment)
	r.read(at+"/comments/{id}", everyone, at+"/comments/"+w.Seen.Comment, reasonsOnComment)
	r.read(at+"/issues/{key}/comments", everyone, at+"/issues/"+w.Seen.Issue+"/comments", reasonsOnIssueComments)
	r.read(at+"/issues/{key}/decisions", everyone, at+"/issues/"+w.Seen.Issue+"/decisions", func(bool) []string { return nil })
	r.read(at+"/issues/{key}/messages", everyone, at+"/issues/"+w.Seen.Issue+"/messages", reasonsOnRoleMessage)
	r.read(at+"/messages/{id}", everyone, at+"/messages/"+w.Seen.Message, reasonsOnRoleMessage)

	r.create("POST "+at+"/agents/{session_id}/messages", people, to("/agents/"+reasonOpenAgent+"/messages"),
		map[string]any{"body": "And after that?", "delivery": "btw"}, w.plantOnMessage, reasonsOnMessage)
	r.create("POST "+at+"/artifacts/{id}/comments", everyone, to("/artifacts/"+w.Seen.Document+"/comments"), note, w.plantOnComment, reasonsOnComment)
	r.create("POST "+at+"/issues/{key}/comments", everyone, to("/issues/"+w.SeenWaiting+"/comments"), note, w.plantOnComment, reasonsOnComment)
	r.create("POST "+at+"/issues/{key}/messages", everyone, to("/issues/"+w.SeenWaiting+"/messages"), note, w.plantOnRoleMessage, reasonsOnRoleMessage)

	r.write("PATCH "+at+"/comments/{id}", everyone, w.failedComment, map[string]any{"body": "A note, edited."}, reasonsOnComment)
	r.write("DELETE "+at+"/comments/{id}", everyone, w.failedComment, map[string]any{}, reasonsOnComment)
	r.write("PATCH "+at+"/messages/{id}", everyone, message, map[string]any{"body": "A note, edited."}, reasonsOnRoleMessage)
	r.write("DELETE "+at+"/messages/{id}", everyone, message, map[string]any{}, reasonsOnRoleMessage)
	r.retry("POST "+at+"/comments/{id}/deliveries", retriedComment, apitest.SightHiddenSession, reasonsOnRetriedComment, everyone...)
	r.retry("POST "+at+"/messages/{id}/deliveries", retriedMessage, apitest.SightHiddenSession, reasonsOnRetriedMessage, everyone...)
	r.retry("POST "+at+"/messages/{id}/deliveries", retriedRole, "", reasonsOnRetriedRoleMessage, everyone...)
	r.retry("POST "+at+"/messages/{id}/deliveries", retriedAnswer, apitest.SightHiddenSession, reasonsOnRetriedMessage, everyone...)
	r.retry("POST "+at+"/messages/{id}/deliveries", retriedRoleAnswer, "", reasonsOnRetriedRoleMessage, everyone...)
	if version == "v2" {
		for index, reader := range everyone {
			for _, post := range retriedDeliveries[index] {
				r.retry("POST /api/v2/deliveries/{id}/attempts", displaymodel.DeliveryID(post, "session:"+apitest.SightHiddenSession), apitest.SightHiddenSession,
					func(told bool) []string {
						return append(reasonsOnRetriedComment(told), reasonsOnRetriedComment(told)...)
					}, reader)
			}
		}
	}

	replies, own := map[string]string{"v1": "/reply", "v2": "/replies"}[version], []reasonReader{w.own}
	itself := func(target any) reasonsOf {
		return func(bool) []string { return []string{reasonLine(target, w.own.session, "failed", reasonText, nil)} }
	}
	for _, reply := range []struct {
		pattern string
		post    func(*testing.T, string) string
		plant   func(*testing.T, string)
		itself  reasonsOf
		reasons reasonsOf
	}{
		{at + "/comments/{id}" + replies, w.mentioned, w.plantOnComment, itself("session:" + w.own.session), reasonsOnComment},
		{at + "/messages/{id}" + replies, w.addressed, w.plantOnRoleMessage, itself(nil), reasonsOnRoleMessage},
		{at + "/comments/{id}/direct-replies", func(t *testing.T, session string) string {
			return w.posted(t, w.member, "/api/v2/agents/"+session+"/comments", map[string]any{"body": "Can this ship?", "delivery": "btw"}, "")
		}, w.plantOnComment, itself("session:" + w.own.session), reasonsOnComment},
	} {
		r.write("POST "+reply.pattern, own, func(t *testing.T, _ reasonReader) string { return reply.post(t, w.own.session) },
			map[string]any{"attempt": 1, "error": reasonText}, reply.itself)
		r.create("POST "+reply.pattern, own, func(t *testing.T) string {
			return strings.Replace(reply.pattern, "{id}", reply.post(t, w.own.session), 1)
		}, map[string]any{"attempt": 1, "body": "It can."}, reply.plant, reply.reasons)
	}
	type acceptRoute struct {
		route  string
		target any
	}
	accepts, accepted := []acceptRoute{{"POST /api/v1/messages/{id}/deliveries/{attempt}/accept", nil}}, map[string]any{}
	if version == "v2" {
		accepts = []acceptRoute{
			{"PUT /api/v2/messages/{id}/deliveries/{attempt}/state", nil},
			{"PUT /api/v2/comments/{id}/deliveries/{attempt}/state", "session:" + w.own.session},
		}
		accepted["state"] = "accepted"
	}
	direct := func(t *testing.T) string {
		id := w.posted(t, w.member, "/api/v1/agents/"+w.own.session+"/messages", map[string]any{"body": "Take this.", "delivery": "steer"}, "")
		apitest.SeedExec(t, w.Rig.Database, "note a reason on a pending delivery", `update comment_deliveries set error = $2 where comment_id = $1::uuid`, id, reasonText)
		return id
	}
	for _, accept := range accepts {
		r.write(accept.route, own, func(t *testing.T, _ reasonReader) string {
			return direct(t)
		}, accepted, func(bool) []string {
			return []string{reasonLine(accept.target, w.own.session, "pending", reasonText, nil)}
		})
	}
	if version == "v2" {
		target := "session:" + w.own.session
		for state, body := range map[string]map[string]any{
			"pending": {"state": "accepted", "attempt": 1},
			"failed":  {"state": "failed", "attempt": 1, "error": reasonText},
		} {
			r.write("PATCH /api/v2/deliveries/{id}", own, func(t *testing.T, _ reasonReader) string { return displaymodel.DeliveryID(direct(t), target) },
				body, func(bool) []string { return []string{reasonLine(target, w.own.session, state, reasonText, nil)} })
		}
	}

	more(t, r, people, everyone)
	r.check(t, version == "v2")
}

var reasonBroadcast = map[string]any{"body": "To each of you.", "delivery": "btw", "session_ids": []string{reasonOpenAgent}}

func (w *reasonWorld) failedComment(t *testing.T, reader reasonReader) string {
	t.Helper()
	id := w.posted(t, reader, "/api/v1/issues/"+w.SeenWaiting+"/comments", map[string]any{"body": "A note."}, "")
	w.plantOnComment(t, id)
	return id
}

func (w *reasonWorld) resolvedComment(t *testing.T, reader reasonReader) string {
	t.Helper()
	id := w.failedComment(t, reader)
	if resolved := w.send(t, reader, http.MethodPost, "/api/v1/comments/"+id+"/resolve", map[string]any{}, ""); resolved.Code != http.StatusOK {
		t.Fatalf("resolve a comment as %s: %d %s", reader.name, resolved.Code, resolved.Body)
	}
	return id
}

func (w *reasonWorld) unanchoredSuggestion(t *testing.T, reader reasonReader) string {
	t.Helper()
	id := w.posted(t, reader, "/api/v1/issues/"+w.SeenWaiting+"/comments", map[string]any{
		"body": "Say it plainer.", "suggestion": map[string]any{"replace_with": "A paragraph"},
	}, "")
	w.plantOnComment(t, id)
	return id
}

func (w *reasonWorld) anchoredSuggestions(t *testing.T) func(*testing.T, reasonReader) string {
	t.Helper()
	issue := apitest.CreatedIssue(t, "file an issue to suggest on", w.Rig.AsPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": apitest.SightSeen, "title": "Suggested on", "spec": "Passage 1 stands.\n\nPassage 2 stands.\n\nPassage 3 stands.", "force": true,
	}))
	document := w.Lookup(`select id::text from artifacts where issue_key = $1 order by created_at limit 1`, issue.Key)
	passage := 0
	return func(t *testing.T, reader reasonReader) string {
		passage++
		id := w.posted(t, reader, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
			"body": "Say it plainer.", "suggestion": map[string]any{"replace_with": "A paragraph"},
			"anchor": map[string]any{"artifact": "spec", "quote": fmt.Sprintf("Passage %d", passage)},
		}, "")
		testserver.AwaitSettled(t, w.Rig.Database, document)
		w.plantOnComment(t, id)
		return id
	}
}

func TestAV1AnswerGivesAFailedDeliverysReasonOnlyToWhoMaySeeItsAgent(t *testing.T) {
	t.Parallel()
	reasonAnswers(t, "v1", func(t *testing.T, r *reasonRows, people, everyone []reasonReader) {
		issue := "/api/v1/issues/" + r.Seen.Issue
		r.read("/api/v1/asks/{id}", everyone, "/api/v1/asks/"+r.Seen.Ask, reasonsOnComment)
		r.read("/api/v1/inbox", people, "/api/v1/inbox", reasonsOnComment)
		r.read("/api/v1/issues/{key}/asks", everyone, issue+"/asks?thread=1", reasonsOnComment)
		r.read("/api/v1/issues/{key}/asks", everyone, issue+"/asks?thread=1&order=activity&limit=20", reasonsOnComment)
		r.read("/api/v1/issues/{key}/comments", everyone, issue+"/comments?order=activity&limit=20", reasonsOnIssueComments)
		r.read("/api/v1/issues/{key}/messages", everyone, issue+"/messages?order=activity&limit=20", reasonsOnRoleMessage)
		r.read("/api/v1/issues/{key}/messages/{id}", everyone, issue+"/messages/"+r.Seen.Message, reasonsOnRoleMessage)
		r.write("POST /api/v1/comments/{id}/resolve", everyone, r.failedComment, map[string]any{}, reasonsOnComment)
		r.write("POST /api/v1/comments/{id}/reopen", everyone, r.resolvedComment, map[string]any{}, reasonsOnComment)
		r.write("POST /api/v1/comments/{id}/reject", everyone, r.unanchoredSuggestion, map[string]any{}, reasonsOnComment)
		r.write("POST /api/v1/comments/{id}/accept", everyone, r.anchoredSuggestions(t), map[string]any{}, reasonsOnComment)

		reported := r.mentioned(t, r.own.session)
		if report := r.send(t, r.own, http.MethodPost, "/api/v1/comments/"+reported+"/reply",
			map[string]any{"attempt": 1, "error": reasonText}, ""); report.Code != http.StatusOK {
			t.Fatalf("an agent reports its failure: %d %s", report.Code, report.Body)
		}
		cut := url.QueryEscape(apitest.DatabaseClock(t, r.Rig.Database).UTC().Format(time.RFC3339Nano))
		r.read("/api/v1/comments/{id}", everyone, "/api/v1/comments/"+reported+"?as_of="+cut, func(told bool) []string {
			return []string{reasonLine("session:"+r.own.session, r.own.session, "failed", reasonShown(told), nil)}
		})
	})
}

func TestAV2AnswerGivesAFailedDeliverysReasonOnlyToWhoMaySeeItsAgent(t *testing.T) {
	t.Parallel()
	reasonAnswers(t, "v2", func(t *testing.T, r *reasonRows, people, everyone []reasonReader) {
		issue := "/api/v2/issues/" + r.Seen.Issue
		r.plantOnComment(t, testserver.SeededID(t, r.Rig, "comment", "/api/v1/issues/"+r.Seen.Issue+"/comments", map[string]any{
			"body": "In the issue's conversation.", "under": "dispatch://" + r.Seen.Issue,
		}))
		r.read("/api/v2/artifacts/{id}/asks", everyone, "/api/v2/artifacts/"+r.Seen.Document+"/asks?include=thread", reasonsOnComment)
		r.read("/api/v2/asks", everyone, "/api/v2/asks?include=thread", reasonsOnComment)
		r.read("/api/v2/asks/{id}", everyone, "/api/v2/asks/"+r.Seen.Ask+"?include=thread", reasonsOnComment)
		r.read("/api/v2/issues/{key}", everyone, issue, func(bool) []string { return nil })
		r.read("/api/v2/issues/{key}/ask-threads", everyone, issue+"/ask-threads?include=thread", reasonsOnComment)
		r.read("/api/v2/issues/{key}/comment-threads", everyone, issue+"/comment-threads", reasonsOnIssueComments)
		r.read("/api/v2/agents/{session_id}/comments", people, "/api/v2/agents/"+reasonOpenAgent+"/comments", func(told bool) []string {
			return append(reasonsOnIssueComments(told), reasonsOnDirectPost(told)...)
		})
		r.create("POST /api/v2/agents/{session_id}/comments", people, func(*testing.T) string { return "/api/v2/agents/" + reasonOpenAgent + "/comments" },
			map[string]any{"body": "And then?", "delivery": "btw"}, r.plantOnMessage, reasonsOnDirectPost)
		r.read("/api/v2/issues/{key}/message-threads", everyone, issue+"/message-threads", reasonsOnRoleMessage)
		r.read("/api/v2/issues/{key}/asks", everyone, issue+"/asks?include=thread", reasonsOnComment)
		r.read("/api/v2/issues/{key}/tree", everyone, issue+"/tree?view=conversation", reasonsOnFailedMentions)
		r.write("GET /api/v2/broadcasts/{id}", people, func(t *testing.T, reader reasonReader) string {
			id := r.posted(t, reader, "/api/v2/broadcasts", reasonBroadcast, "")
			r.plantOnBroadcast(t, id)
			return id
		}, nil, reasonsOnMessage)
		r.create("POST /api/v2/broadcasts", people, func(*testing.T) string { return "/api/v2/broadcasts" }, reasonBroadcast, r.plantOnBroadcast, reasonsOnMessage)
		r.read("/api/v2/me/inbox", people, "/api/v2/me/inbox", reasonsOnComment)
		r.read("/api/v2/reference-reads", everyone,
			"/api/v2/reference-reads?"+url.Values{"read": {"/api/v1/comments/" + r.Seen.Comment}}.Encode(), reasonsOnComment)
		state := "PUT /api/v2/comments/{id}/state"
		r.write(state, everyone, r.failedComment, map[string]any{"state": "resolved"}, reasonsOnComment)
		r.write(state, everyone, r.resolvedComment, map[string]any{"state": "open"}, reasonsOnComment)
		r.write(state, everyone, r.unanchoredSuggestion, map[string]any{"state": "rejected"}, reasonsOnComment)
		r.write(state, everyone, r.anchoredSuggestions(t), map[string]any{"state": "accepted"}, reasonsOnComment)

		caller := testserver.NewBrokerCaller(t)
		daemon := testserver.LiveDaemonTokenOf(caller.Jkt, apitest.SightSeen)
		r.Rig.Broker.Says("token-of-the-daemon", daemon)
		r.create("POST /api/v2/issues/{key}/notice-comments",
			[]reasonReader{{name: "the project's daemon", session: daemon.Session, token: "token-of-the-daemon", caller: caller}},
			func(*testing.T) string { return "/api/v2/issues/" + r.SeenWaiting + "/notice-comments" }, map[string]any{
				"body": "A notice.\n\n<!-- legion-outbox:7 -->", "actor": map[string]any{"kind": "session", "id": daemon.Session},
			}, r.plantOnComment, reasonsOnComment)
	})
}

func TestAFailedDeliverysReasonIsJudgedByNoStatementWhileNothingIsPrivate(t *testing.T) {
	t.Parallel()
	trace := &apitest.ListReadStatements{}
	var w *reasonWorld
	reads := map[string]string{}
	sent := func(path string) []string {
		t.Helper()
		request := w.request(t, w.outsider, http.MethodGet, path, nil, "")
		trace.Take()
		response := w.Rig.Serve(request.WithContext(context.WithValue(request.Context(), apitest.CountedRead{}, true)))
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: %d %s", path, response.Code, response.Body)
		}
		reads[path] = response.Body.String()
		var statements []string
		for _, statement := range trace.Take() {
			statements = append(statements, statement.Sql)
		}
		slices.Sort(statements)
		return statements
	}
	reasoned := func(reason string) {
		t.Helper()
		apitest.SeedExec(t, w.Rig.Database, "give a comment's failures a reason", `
			update comment_deliveries set error = null, resolve_error = case when target in ('session:' || $2::text, $3::text) then nullif($4::text, '') end
			where comment_id = $1::uuid`, w.Seen.Comment, apitest.SightHiddenSession, reasonRole, reason)
		apitest.SeedExec(t, w.Rig.Database, "give a message's failures a reason", `
			update comment_deliveries set error = case when session_id is distinct from $2 then nullif($3::text, '') end where comment_id = $1::uuid`,
			w.Seen.Message, reasonOpenAgent, reason)
	}
	added := func(path string) []string {
		t.Helper()
		reasoned("")
		sent(path)
		without := sent(path)
		reasoned(reasonText)
		with := sent(path)
		for _, statement := range without {
			if at := slices.Index(with, statement); at >= 0 {
				with = slices.Delete(with, at, at+1)
			} else {
				t.Errorf("GET %s sends %s only for an answer that holds no reason", path, statement)
			}
		}
		return with
	}
	var paths []string
	newReasonWorld(t, trace, func(public *reasonWorld) {
		w = public
		w.plantOnComment(t, w.Seen.Comment)
		w.plantOnRoleMessage(t, w.Seen.Message)
		paths = []string{"/api/v2/comments/" + w.Seen.Comment, "/api/v2/messages/" + w.Seen.Message}
		for index, reasons := range []reasonsOf{reasonsOnComment, reasonsOnRoleMessage} {
			requireReasons(t, "GET "+paths[index]+" by a restricted member while nothing is private",
				w.send(t, w.restricted, http.MethodGet, paths[index], nil, ""), reasons(false))
		}
		for _, path := range paths {
			if more := added(path); len(more) != 0 || !strings.Contains(reads[path], reasonTitle) {
				t.Errorf("GET %s while nothing is private answers %s after the statements %q more, want the reason and none", path, reads[path], more)
			}
		}
	})
	for index, path := range paths {
		more, want := added(path), [][]string{{access.RosterSessionsSQL}, {}}[index]
		if !slices.Equal(more, want) {
			t.Errorf("GET %s while a project is private sends %q more, want %q: the agents of a post to the project's role are not asked for", path, more, want)
		}
		if strings.Contains(reads[path], reasonTitle) {
			t.Errorf("GET %s by an outsider: %s, want no title", path, reads[path])
		}
	}
}

func (w *reasonWorld) readByTag(t *testing.T, reader reasonReader, path, tag string) *httptest.ResponseRecorder {
	t.Helper()
	request := w.request(t, reader, http.MethodGet, path, nil, "")
	if tag != "" {
		request.Header.Set("If-None-Match", tag)
	}
	return w.Rig.Serve(request)
}

func TestATagEndsWhenOnlyTheAgentsProjectsChange(t *testing.T) {
	t.Parallel()
	w := newReasonWorld(t, nil, func(w *reasonWorld) { w.plantOnComment(t, w.Seen.Comment) })
	paths := []string{"/api/v1/issues/" + w.Seen.Issue + "/comments", "/api/v2/issues/" + w.Seen.Issue + "/comments"}
	tags := map[string]string{}
	for _, path := range paths {
		open := w.readByTag(t, w.outsider, path, "")
		tags[path] = open.Header().Get("ETag")
		if open.Code != http.StatusOK || tags[path] == "" || !strings.Contains(open.Body.String(), reasonOpenTitle) {
			t.Fatalf("GET %s while its agent works in no hidden project: %d %q %s, want its title and a tag", path, open.Code, tags[path], open.Body)
		}
		if again := w.readByTag(t, w.outsider, path, tags[path]); again.Code != http.StatusNotModified {
			t.Errorf("GET %s by its own tag: %d %s, want 304", path, again.Code, again.Body)
		}
	}
	apitest.SeedExec(t, w.Rig.Database, "the open agent begins to work in the hidden project",
		`insert into session_projects (session_id, project_key) values ($1, $2)`, reasonOpenAgent, apitest.SightHidden)
	for _, path := range paths {
		hidden := w.readByTag(t, w.outsider, path, tags[path])
		if hidden.Code != http.StatusOK || strings.Contains(hidden.Body.String(), reasonOpenTitle) {
			t.Fatalf("GET %s by the tag of the answer that held the title: %d %s, want 200 without it", path, hidden.Code, hidden.Body)
		}
		if again := w.readByTag(t, w.outsider, path, hidden.Header().Get("ETag")); again.Code != http.StatusNotModified {
			t.Errorf("GET %s by the tag %q of the cut answer: %d %s, want 304", path, hidden.Header().Get("ETag"), again.Code, again.Body)
		}
	}
}

func TestATagSaysNothingOfAHiddenReason(t *testing.T) {
	t.Parallel()
	var paths []string
	w := newReasonWorld(t, nil, func(w *reasonWorld) {
		w.plantOnComment(t, w.Seen.Comment)
		issue := "/api/v1/issues/" + w.Seen.Issue
		for _, person := range []string{apitest.SightControl, apitest.SightOutsider} {
			ask := testserver.SeededID(t, w.Rig, "ask", issue+"/asks", map[string]any{"question": "Is this yours?", "asked_of": person})
			w.plantOnComment(t, testserver.SeededID(t, w.Rig, "comment", issue+"/comments", map[string]any{"body": "The right.", "ask_id": ask}))
		}
		paths = []string{"/api/v2/me/inbox", "/api/v1/issues/" + w.Seen.Issue + "/comments", "/api/v2/issues/" + w.Seen.Issue + "/comments"}
	})
	tagsOf := func(reader reasonReader) map[string]string {
		tags := map[string]string{}
		for _, path := range paths {
			answer := w.readByTag(t, reader, path, "")
			tags[path] = answer.Header().Get("ETag")
			if answer.Code != http.StatusOK || tags[path] == "" || !strings.Contains(answer.Body.String(), reasonOpenTitle) {
				t.Fatalf("GET %s by %s: %d %q %s, want the failed deliveries and a tag", path, reader.name, answer.Code, tags[path], answer.Body)
			}
		}
		return tags
	}
	outsider, member := tagsOf(w.outsider), tagsOf(w.member)
	apitest.SeedExec(t, w.Rig.Database, "the hidden agent's title was another", `
		update comment_deliveries set error = replace(error, $1, 'another title'), resolve_error = replace(resolve_error, $1, 'another title')`, reasonTitle)
	if again := tagsOf(w.outsider); !maps.Equal(again, outsider) {
		t.Errorf("the outsider's tags once a title that they don't see changed: %q, want the same %q", again, outsider)
	}
	if again := tagsOf(w.member); again["/api/v2/me/inbox"] == member["/api/v2/me/inbox"] {
		t.Errorf("control: the member's tag of the inbox stays %q once the title that they see changed", member["/api/v2/me/inbox"])
	}
}

func TestATagOfAnAnswerWithAReasonEndsWhenItsAgentIsHidden(t *testing.T) {
	t.Parallel()
	var list string
	var open *httptest.ResponseRecorder
	w := newReasonWorld(t, nil, func(w *reasonWorld) {
		w.plantOnComment(t, testserver.SeededID(t, w.Rig, "comment", "/api/v1/artifacts/"+w.Seen.Document+"/comments", map[string]any{"body": "On the document."}))
		list = "/api/v2/artifacts/" + w.Seen.Document + "/comments"
		open = w.readByTag(t, w.outsider, list, "")
		requireReasons(t, "the list while its agent is public", open, reasonsOnComment(true))
	})
	hidden := w.readByTag(t, w.outsider, list, open.Header().Get("ETag"))
	if open.Header().Get("ETag") == "" || hidden.Code != http.StatusOK {
		t.Fatalf("the list by the tag %q of the reason it showed: %d %s, want 200", open.Header().Get("ETag"), hidden.Code, hidden.Body)
	}
	requireReasons(t, "the list once its agent is hidden", hidden, reasonsOnComment(false))
	if again := w.readByTag(t, w.outsider, list, hidden.Header().Get("ETag")); again.Code != http.StatusNotModified {
		t.Errorf("the list by its own tag %q: %d %s, want 304", hidden.Header().Get("ETag"), again.Code, again.Body)
	}
	for what, path := range map[string]string{"the list": list, "a list without a failed delivery": "/api/v2/issues/" + w.SeenWaiting + "/comments"} {
		if present := w.readByTag(t, w.outsider, path, "*"); present.Code != http.StatusNotModified {
			t.Errorf("%s by any tag: %d %s, want 304", what, present.Code, present.Body)
		}
	}
	if told := w.readByTag(t, w.member, list, hidden.Header().Get("ETag")); told.Code != http.StatusOK {
		t.Errorf("a member's list by the outsider's tag: %d %s, want 200", told.Code, told.Body)
	}
}

type lateFault struct {
	apitest.FailingStatement
	begun atomic.Bool
}

func (f *lateFault) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !f.begun.Load() {
		return ctx
	}
	return f.FailingStatement.TraceQueryStart(ctx, conn, data)
}

func TestAReasonThatCannotBeJudgedIsHidden(t *testing.T) {
	t.Parallel()
	for _, unread := range []struct{ name, statement, instead string }{
		{"the agents that the reader sees", access.RosterSessionsSQL, reasonHidden},
		{"the target of a message", "from unnest($1::text[]::uuid[]) as post(id)", `"state":"queued"`},
	} {
		t.Run(unread.name, func(t *testing.T) {
			t.Parallel()
			fault := &lateFault{FailingStatement: apitest.FailingStatement{Marker: unread.statement}}
			var role string
			w := newReasonWorld(t, fault, func(w *reasonWorld) {
				w.plantOnComment(t, w.Seen.Comment)
				apitest.SeedExec(t, w.Rig.Database, "keep the deliveries judged by a session", `delete from comment_deliveries where session_id is null`)
				w.heldBy(t, apitest.SightHiddenSession)
				role = w.failedRoleMessage(t)
			})
			r := &reasonRows{reasonWorld: w}
			if unread.statement == access.RosterSessionsSQL {
				r.read("/api/v2/comments/{id}", []reasonReader{w.member, w.outsider}, "/api/v2/comments/"+w.Seen.Comment, nil)
				r.write("PUT /api/v2/issues/{id}/claim", []reasonReader{w.member, w.outsider}, func(*testing.T, reasonReader) string { return w.Seen.Issue }, map[string]any{}, nil)
			} else {
				r.retry("POST /api/v2/messages/{id}/deliveries", role, "", nil, w.member, w.outsider)
			}
			fault.begun.Store(true)
			for _, row := range r.rows {
				for _, reader := range row.readers {
					failed := fault.Failed.Load()
					answer := row.answer(t, reader)
					refusedClaim := strings.HasSuffix(row.route, "/claim")
					if fault.Failed.Load() == failed || answer.Code >= http.StatusInternalServerError || strings.Contains(answer.Body.String(), reasonTitle) ||
						refusedClaim != (answer.Code == http.StatusConflict) || !refusedClaim && !strings.Contains(answer.Body.String(), unread.instead) {
						t.Errorf("%s by %s while %s cannot be read: %d %s, want its answer without the title", row.route, reader.name, unread.name, answer.Code, answer.Body)
					}
				}
			}
		})
	}
}
