package routes

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const statementsHookPath = "/api/v1/statements/_test/read"

const statementsPerson = "alice@d.example"

type statementsAnswer struct {
	Method     string   `json:"method"`
	Path       string   `json:"path"`
	Status     int      `json:"status"`
	ErrorCode  string   `json:"error_code"`
	Statements []string `json:"statements"`
	Relations  []string `json:"relations"`
	Reasons    []string `json:"reasons"`
}

type statementsRig struct {
	database      *store.Store
	handler       http.Handler
	cookie        *http.Cookie
	replayThrough func(http.Handler)
}

func newStatementsRig(t *testing.T, configure func(*AppContextOptions)) statementsRig {
	t.Helper()
	database := storetest.Open(t)
	people := peoplestore.NewPgPeopleStore(database.Pool, testSigningKey, nil)
	sessions := peoplestore.NewPgSessionStore(database.Pool)
	options := AppContextOptions{
		SigningKey:       testSigningKey,
		People:           people,
		Sessions:         sessions,
		Identity:         identity.CookieIdentity{SigningKey: testSigningKey, Sessions: sessions},
		Store:            database,
		Lifetime:         t.Context(),
		TestHooksEnabled: true,
	}
	if configure != nil {
		configure(&options)
	}
	ctx, err := BuildAppContext(withDocuments(t, options))
	if err != nil {
		t.Fatalf("build context: %v", err)
	}
	handler, background := New(ctx)
	cleanupRouterBackground(t, background)
	generation, err := sessions.EnsureSession(context.Background(), statementsPerson)
	if err != nil {
		t.Fatalf("sign %s in: %v", statementsPerson, err)
	}
	if err := people.Record(context.Background(), statementsPerson); err != nil {
		t.Fatalf("record %s: %v", statementsPerson, err)
	}
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(statementsPerson, generation, testSigningKey, false))
	if err != nil {
		t.Fatalf("parse the session cookie: %v", err)
	}
	return statementsRig{database: database, handler: handler, cookie: cookie, replayThrough: background.ReplayThrough}
}

func (rig statementsRig) serve(ctx context.Context, method, target string, body any, header http.Header) *httptest.ResponseRecorder {
	var reader io.Reader = http.NoBody
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			panic(fmt.Sprintf("encode a test body: %v", err))
		}
		reader = bytes.NewReader(encoded)
	}
	request := httptest.NewRequestWithContext(ctx, method, "http://dispatch.test"+target, reader)
	if header.Get("Authorization") == "" {
		request.AddCookie(rig.cookie)
	}
	request.Header.Set("Origin", "http://dispatch.test")
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	for name, values := range header {
		request.Header[name] = values
	}
	response := httptest.NewRecorder()
	rig.handler.ServeHTTP(response, request)
	return response
}

func (rig statementsRig) created(t *testing.T, target string, body any) map[string]any {
	t.Helper()
	response := rig.serve(testwait.Context(t), http.MethodPost, target, body, nil)
	if response.Code < 200 || response.Code > 299 {
		t.Fatalf("POST %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	var answer map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode POST %s's answer %s: %v", target, response.Body.String(), err)
	}
	return answer
}

func (rig statementsRig) replay(t *testing.T, input map[string]any, header http.Header) statementsAnswer {
	t.Helper()
	return statementsAnswerOf(t, input, rig.serve(testwait.Context(t), http.MethodPost, statementsHookPath, input, header))
}

func statementsAnswerOf(t *testing.T, input map[string]any, response *httptest.ResponseRecorder) statementsAnswer {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("the statements hook for %v: status=%d body=%s", input, response.Code, response.Body.String())
	}
	var answer statementsAnswer
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode the statements hook's answer %s: %v", response.Body.String(), err)
	}
	return answer
}

func replayOf(target string) map[string]any {
	return map[string]any{"method": http.MethodGet, "path": target}
}

func requireRelations(t *testing.T, what string, answer statementsAnswer, want ...string) {
	t.Helper()
	if answer.Status != http.StatusOK {
		t.Errorf("%s replayed answered %d %s, want 200", what, answer.Status, answer.ErrorCode)
	}
	for _, relation := range want {
		if !slices.Contains(answer.Relations, relation) {
			t.Errorf("%s reads %v, want %s among them; its statements:\n%s", what, answer.Relations, relation, strings.Join(answer.Statements, "\n"))
		}
	}
}

func statementWith(statements []string, text string) (string, bool) {
	for _, statement := range statements {
		if strings.Contains(statement, text) {
			return statement, true
		}
	}
	return "", false
}

// The hook replays one GET request alone, through the router that served it, and answers the SQL
// that request sent and the relations it read: the Inbox's own tables and the session the cookie
// is read against. Two replays served side by side, beside a request no replay serves, each hold
// their own statements alone: each is held to what it sent when it was replayed alone. The
// replayed answer's status and refusal are the request's own, a target that is not a GET of a path
// on this server is refused, and an Idempotency-Key keeps none of the hook's answers.
func TestTheStatementsHookAnswersOneRequestsRelations(t *testing.T) {
	t.Parallel()
	rig := newStatementsRig(t, nil)
	rig.created(t, "/api/v1/projects", map[string]string{"key": "PAGE", "name": "Page"})

	inboxAlone := rig.replay(t, replayOf("/api/v1/inbox"), nil)
	requireRelations(t, "GET /api/v1/inbox", inboxAlone, "asks", "issues", "artifacts", "user_ask_snooze", "user_sessions")
	projectsAlone := rig.replay(t, replayOf("/api/v1/projects"), nil)
	requireRelations(t, "GET /api/v1/projects", projectsAlone, "projects", "user_sessions")
	if statement, found := statementWith(projectsAlone.Statements, "user_ask_snooze"); found {
		t.Errorf("GET /api/v1/projects replayed alone sent the Inbox's %q", statement)
	}

	t.Run("side_by_side", func(t *testing.T) {
		ctx := testwait.Context(t)
		start := make(chan struct{})
		var served sync.WaitGroup
		var inbox, projects, direct *httptest.ResponseRecorder
		for _, run := range []func(){
			func() { inbox = rig.serve(ctx, http.MethodPost, statementsHookPath, replayOf("/api/v1/inbox"), nil) },
			func() {
				projects = rig.serve(ctx, http.MethodPost, statementsHookPath, replayOf("/api/v1/projects"), nil)
			},
			func() { direct = rig.serve(ctx, http.MethodGet, "/api/v1/priorities", nil, nil) },
		} {
			served.Go(func() {
				<-start
				run()
			})
		}
		close(start)
		testwait.Returns(t, "the two replays and the request beside them to be answered", served.Wait)
		if direct.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/priorities beside the replays: status=%d body=%s", direct.Code, direct.Body.String())
		}
		for _, row := range []struct {
			what   string
			answer statementsAnswer
			alone  statementsAnswer
		}{
			{"GET /api/v1/inbox", statementsAnswerOf(t, replayOf("/api/v1/inbox"), inbox), inboxAlone},
			{"GET /api/v1/projects", statementsAnswerOf(t, replayOf("/api/v1/projects"), projects), projectsAlone},
		} {
			if len(row.answer.Statements) == 0 {
				t.Errorf("%s replayed side by side recorded no statement", row.what)
			}
			for _, statement := range row.answer.Statements {
				if !slices.Contains(row.alone.Statements, statement) {
					t.Errorf("%s replayed side by side recorded %q, which it did not send alone: another request's statement", row.what, statement)
				}
			}
			if !slices.Equal(row.answer.Relations, row.alone.Relations) {
				t.Errorf("%s replayed side by side reads %v, and alone %v", row.what, row.answer.Relations, row.alone.Relations)
			}
		}
	})

	t.Run("the_replayed_answer_is_the_requests_own", func(t *testing.T) {
		const target = "/api/v1/issues/PAGE-404"
		direct := rig.serve(testwait.Context(t), http.MethodGet, target, nil, nil)
		var refusal struct {
			Code string `json:"code"`
		}
		if err := json.Unmarshal(direct.Body.Bytes(), &refusal); err != nil || direct.Code < 400 || refusal.Code == "" {
			t.Fatalf("GET %s: status=%d body=%s, want a refusal with a code", target, direct.Code, direct.Body.String())
		}
		answer := rig.replay(t, replayOf(target), nil)
		if answer.Status != direct.Code || answer.ErrorCode != refusal.Code {
			t.Errorf("the replay of GET %s answered %d %q, and the request itself %d %q", target, answer.Status, answer.ErrorCode, direct.Code, refusal.Code)
		}
		if answer.Method != http.MethodGet || answer.Path != target {
			t.Errorf("the replay names itself %s %s, want GET %s", answer.Method, answer.Path, target)
		}
		if !slices.Contains(answer.Relations, "issues") {
			t.Errorf("the replay of GET %s reads %v, want the issue it looked for", target, answer.Relations)
		}
	})

	t.Run("refusals", func(t *testing.T) {
		live := `{"type":"subscribe","sub":"feed","view":{"kind":"events"}}`
		for _, row := range []struct {
			name  string
			input map[string]any
		}{
			{"a_write", map[string]any{"method": http.MethodPost, "path": "/api/v1/projects"}},
			{"a_url", replayOf("https://elsewhere.example/api/v1/inbox")},
			{"a_scheme_relative_host", replayOf("//elsewhere.example/api/v1/inbox")},
			{"a_relative_path", replayOf("api/v1/inbox")},
			{"the_hook_at_v1", replayOf(statementsHookPath)},
			{"the_hook_at_v2", replayOf("/api/v2/_test/statements/read")},
			{"the_hook_unclean", replayOf("/api/v1/statements/./_test/read")},
			{"frames_beside_a_read", map[string]any{"method": http.MethodGet, "path": "/api/v1/inbox", "frames": []string{live}}},
			{"another_socket", replayOf("/ws/doc/room")},
			{"an_agent_view", map[string]any{"method": http.MethodGet, "path": "/ws/live", "frames": []string{
				`{"type":"subscribe","sub":"agent","view":{"kind":"agent","session_id":"00000000-0000-4000-8000-000000000000"}}`}}},
			{"a_sub_twice", map[string]any{"method": http.MethodGet, "path": "/ws/live", "frames": []string{live, live}}},
		} {
			t.Run(row.name, func(t *testing.T) {
				response := rig.serve(testwait.Context(t), http.MethodPost, statementsHookPath, row.input, nil)
				var refusal struct {
					Code string `json:"code"`
				}
				if err := json.Unmarshal(response.Body.Bytes(), &refusal); err != nil || response.Code != http.StatusBadRequest || refusal.Code != "INVALID_BODY" {
					t.Errorf("the hook for %v: status=%d body=%s, want 400 INVALID_BODY", row.input, response.Code, response.Body.String())
				}
			})
		}
	})

	t.Run("an_idempotency_key_keeps_nothing", func(t *testing.T) {
		keys := func() int {
			var count int
			if err := rig.database.Pool.QueryRow(context.Background(), `select count(*) from request_keys`).Scan(&count); err != nil {
				t.Fatalf("count the request keys: %v", err)
			}
			return count
		}
		before := keys()
		header := http.Header{"Idempotency-Key": {"statements-hook-key"}}
		first := rig.replay(t, replayOf("/api/v1/inbox"), header)
		second := rig.replay(t, replayOf("/api/v1/projects"), header)
		if first.Path != "/api/v1/inbox" || second.Path != "/api/v1/projects" || len(second.Statements) == 0 {
			t.Errorf("two calls under one key answered %s and %s (%d statements), want each its own replay", first.Path, second.Path, len(second.Statements))
		}
		if after := keys(); after != before {
			t.Errorf("request_keys holds %d rows after two keyed calls of the hook, and %d before: a key kept an answer", after, before)
		}
	})

	t.Run("nonempty_inbox_timeout_save_stays_precise", func(t *testing.T) {
		issue, _ := rig.created(t, "/api/v1/issues", map[string]any{"project": "PAGE", "title": "Nonempty Inbox"})["key"].(string)
		if issue == "" {
			t.Fatal("the issue's create answered no key")
		}
		ask, _ := rig.created(t, "/api/v1/issues/"+issue+"/asks", map[string]any{
			"question": "Does the Inbox backlink timeout wrapper keep relation attribution exact?",
			"asked_of": statementsPerson,
		})["id"].(string)
		if ask == "" {
			t.Fatal("the ask's create answered no id")
		}
		reply, _ := rig.created(t, "/api/v1/issues/"+issue+"/comments", map[string]any{
			"ask_id": ask,
			"body":   "Initial reply.",
		})["id"].(string)
		if reply == "" {
			t.Fatal("the reply's create answered no id")
		}
		unseen := "Unseen Inbox reply: **" + rand.Text() + "**"
		if _, err := rig.database.Pool.Exec(context.Background(), `update comments set body = $2 where id = $1::uuid`, reply, unseen); err != nil {
			t.Fatalf("update the ask reply: %v", err)
		}
		cold := rig.replay(t, replayOf("/api/v1/inbox"), http.Header{"Dispatch-Trees": {"1"}})
		warm := rig.replay(t, replayOf("/api/v1/inbox"), http.Header{"Dispatch-Trees": {"1"}})
		for _, row := range []struct {
			phase  string
			answer statementsAnswer
		}{{"cold", cold}, {"warm", warm}} {
			requireRelations(t, row.phase+" GET /api/v1/inbox", row.answer, "asks", "backlink_counts", "issues")
			if len(row.answer.Reasons) != 0 {
				t.Errorf("%s GET /api/v1/inbox fell back to every table: %v", row.phase, row.answer.Reasons)
			}
			for _, wanted := range []string{store.SaveStatementTimeout, store.RestoreStatementTimeout} {
				if _, found := statementWith(row.answer.Statements, wanted); !found {
					t.Errorf("%s GET /api/v1/inbox sent no %q; statements:\n%s", row.phase, wanted, strings.Join(row.answer.Statements, "\n"))
				}
			}
		}
		requireRelations(t, "cold GET /api/v1/inbox", cold, "text_trees")
		if _, found := statementWith(cold.Statements, "from text_trees"); !found {
			t.Errorf("cold GET /api/v1/inbox made no text_trees SELECT:\n%s", strings.Join(cold.Statements, "\n"))
		}
		if statement, found := statementWith(warm.Statements, "from text_trees"); found {
			t.Errorf("warm GET /api/v1/inbox still queried text_trees: %q", statement)
		}
	})
}

// The hook's replay authenticates as the replayed request does, and records what that costs: a
// session cookie's read of its session, on an API route and on GET /auth/whoami, and a personal
// token's read of its row. The hook's own request resolved the same credential first, and a replay
// that took the hook's resolved caller would read none of it.
func TestTheStatementsHookIncludesAuthenticationReads(t *testing.T) {
	t.Parallel()
	entries := clocktest.New(time.Now())
	cache := identity.NewCache(entries)
	rig := newStatementsRig(t, func(options *AppContextOptions) {
		options.IdentityCache = cache
		options.Identity = identity.CookieIdentity{SigningKey: testSigningKey, Sessions: options.Sessions, Cache: cache}
	})
	router := rig.handler
	rig.replayThrough(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		entries.Advance(identity.IdentityCacheTTL)
		router.ServeHTTP(w, r)
	}))

	t.Run("a_session_cookie", func(t *testing.T) {
		requireRelations(t, "GET /api/v1/inbox", rig.replay(t, replayOf("/api/v1/inbox"), nil), "user_sessions")
		requireRelations(t, "GET /auth/whoami", rig.replay(t, replayOf("/auth/whoami"), nil), "user_sessions")
	})

	t.Run("a_personal_token", func(t *testing.T) {
		minted := rig.created(t, "/api/v1/me/agent-tokens", map[string]string{"name": "statements hook"})
		token, _ := minted["token"].(string)
		if token == "" {
			t.Fatalf("the minted token's answer %v carries no token", minted)
		}
		answer := rig.replay(t, replayOf("/api/v1/inbox"), http.Header{"Authorization": {"Bearer " + token}})
		requireRelations(t, "GET /api/v1/inbox with a personal token", answer, "agent_tokens")
		if slices.Contains(answer.Relations, "user_sessions") {
			t.Errorf("GET /api/v1/inbox with a personal token and no cookie reads user_sessions: %v", answer.Relations)
		}
		for _, statement := range answer.Statements {
			if strings.Contains(statement, token) {
				t.Errorf("a recorded statement carries the token: %q", statement)
			}
		}
	})
}

// GET /ws/live is replayed on a real socket: the upgrade through the live socket's chain, the
// page's subscribe frame, and the subscription's own reads up to its events_start, with the
// upgrade's reads of the caller's session and of the page's build. The event stream relay the
// subscription joins runs on the server's lifetime, and its LISTEN is no statement of the
// replay's. The socket is closed and its handler has returned, writing its access-log line, before
// the hook answers. A subscription the socket refuses is the replay's refusal.
func TestTheStatementsHookRecordsLiveSocketReplay(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault).
	logged := &logtest.Buffer{}
	logtest.SetDefault(t, slog.NewTextHandler(logged, nil))
	rig := newStatementsRig(t, nil)
	rig.created(t, "/api/v1/projects", map[string]string{"key": "LIVE", "name": "Live"})
	whoami := rig.serve(testwait.Context(t), http.MethodGet, "/auth/whoami", nil, nil)
	head := whoamiAnswerOf(t, whoami).EventHead

	const build = "/assets/index-statements-replay.js"
	const dashboardBuild = "build-statements-replay"
	if _, err := rig.database.Pool.Exec(context.Background(),
		`insert into dashboard_builds (build, entry, owner_lock_protocol) values ($1, $2, $3)`, dashboardBuild, build, store.OwnerLockProtocol); err != nil {
		t.Fatalf("publish the replay's dashboard build: %v", err)
	}
	if _, err := rig.database.Pool.Exec(context.Background(), `
		insert into server_processes (instance, dashboard_build, signing_keys, heartbeat_at, schema_version, schema_creatable, owner_lock_protocol)
		values (gen_random_uuid(), $1, '{fingerprint}', now(), $2, $3, $4)`,
		dashboardBuild, pmdoc.SchemaVersion(), pmdoc.SchemaCreatable(), store.OwnerLockProtocol); err != nil {
		t.Fatalf("register the replay's live dashboard process: %v", err)
	}

	socket := "/ws/live?web_build=" + build
	frame := fmt.Sprintf(`{"type":"subscribe","sub":"feed","view":{"kind":"events"},"resume":{"since":%q}}`, head)
	answer := rig.replay(t, map[string]any{"method": http.MethodGet, "path": socket, "frames": []string{frame}}, nil)
	if answer.Status != http.StatusSwitchingProtocols || answer.ErrorCode != "" {
		t.Fatalf("the socket's replay answered %d %q, want 101 with no refusal", answer.Status, answer.ErrorCode)
	}
	for _, relation := range []string{"events", "user_sessions", "dashboard_builds"} {
		if !slices.Contains(answer.Relations, relation) {
			t.Errorf("the socket's replay reads %v, want %s among them; its statements:\n%s", answer.Relations, relation, strings.Join(answer.Statements, "\n"))
		}
	}
	for _, statement := range answer.Statements {
		if strings.HasPrefix(strings.TrimSpace(statement), "listen ") {
			t.Errorf("the socket's replay recorded %q, the event stream relay's own LISTEN on the server's lifetime", statement)
		}
	}
	closed := false
	for _, line := range accesslogtest.Lines(logged.String()) {
		if strings.Contains(line, " route=/ws/live ") && strings.Contains(line, "web_build="+build) {
			closed = true
		}
	}
	if !closed {
		t.Errorf("the hook answered before the replayed socket's handler returned: no access-log line of its GET /ws/live yet")
	}

	t.Run("a_refused_subscription", func(t *testing.T) {
		refused := `{"type":"subscribe","sub":"feed","view":{"kind":"events"},"resume":{"since":"not an id"}}`
		answer := rig.replay(t, map[string]any{"method": http.MethodGet, "path": socket, "frames": []string{refused}}, nil)
		if answer.Status != http.StatusSwitchingProtocols || answer.ErrorCode != "INVALID_FRAME" {
			t.Errorf("a refused subscription's replay answered %d %q, want 101 INVALID_FRAME", answer.Status, answer.ErrorCode)
		}
	})
}

// An outer host fence can admit the hook but refuse the socket it replays. That refusal must
// precede the live socket's authentication and subscription reads.
func TestTheStatementsHookReplaysTheLiveSocketThroughTheHostFence(t *testing.T) {
	t.Parallel()
	rig := newStatementsRig(t, nil)
	router := rig.handler
	rig.handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == statementsHookPath {
			router.ServeHTTP(w, r)
			return
		}
		requireHost("another.test", router).ServeHTTP(w, r)
	})
	rig.replayThrough(rig.handler)
	const target = "/ws/live?web_build=/assets/index-statements-fence.js"
	direct := rig.serve(testwait.Context(t), http.MethodGet, target, nil, nil)
	if direct.Code != http.StatusMisdirectedRequest || errorCodeOf(t, direct) != "HOST_MISMATCH" {
		t.Fatalf("the outer host fence answered %d %s, want 421 HOST_MISMATCH", direct.Code, direct.Body.String())
	}
	answer := rig.replay(t, replayOf(target), nil)
	if answer.Status != http.StatusMisdirectedRequest || answer.ErrorCode != "HOST_MISMATCH" {
		t.Fatalf("the socket's replay answered %d %q, want 421 HOST_MISMATCH", answer.Status, answer.ErrorCode)
	}
	if len(answer.Statements) != 0 || len(answer.Relations) != 0 || len(answer.Reasons) != 0 {
		t.Errorf("the refused socket recorded SQL: statements=%v relations=%v reasons=%v", answer.Statements, answer.Relations, answer.Reasons)
	}
}

// A delivery view's subscription reads its snapshot, the body GET /api/v1/issues/{key}/legion
// reads for a legion_issue view. The hook answers the socket's replay of that subscription with
// every relation the route's own replay reads, or refuses the replay, as it refuses a view whose
// first answer it cannot mark: a 101 with no refusal that leaves the snapshot's relations out
// would let the browser suite's list of the tables every page reads miss them.
func TestTheStatementsHookAnswersNoDeliveryViewWithoutItsReads(t *testing.T) {
	t.Parallel()
	rig := newStatementsRig(t, nil)
	rig.created(t, "/api/v1/projects", map[string]string{"key": "CAP", "name": "Cap"})
	rig.created(t, "/api/v1/issues", map[string]string{"project": "CAP", "title": "A delivery view's reads"})
	route := rig.replay(t, replayOf("/api/v1/issues/CAP-1/legion"), nil)
	requireRelations(t, "GET /api/v1/issues/CAP-1/legion", route, "issues", "legion_settings")

	frame := `{"type":"subscribe","sub":"issue","view":{"kind":"legion_issue","issue":"CAP-1"}}`
	input := map[string]any{"method": http.MethodGet, "path": "/ws/live", "frames": []string{frame}}
	response := rig.serve(testwait.Context(t), http.MethodPost, statementsHookPath, input, nil)
	if response.Code == http.StatusBadRequest {
		return
	}
	answer := statementsAnswerOf(t, input, response)
	if answer.Status != http.StatusSwitchingProtocols {
		t.Fatalf("the legion_issue view's replay answered %d %q, want 101 or a refusal of the replay", answer.Status, answer.ErrorCode)
	}
	if answer.ErrorCode != "" {
		return
	}
	for _, relation := range route.Relations {
		if !slices.Contains(answer.Relations, relation) {
			t.Errorf("the legion_issue view's replay answered 101 with no refusal and reads %v, which leaves out %s, a relation of the snapshot's body that GET /api/v1/issues/CAP-1/legion reads (%v); its statements:\n%s",
				answer.Relations, relation, route.Relations, strings.Join(answer.Statements, "\n"))
		}
	}
}

// A request's work that runs on past its answer on a context the request handed it keeps the
// request's recorder, and the hook waits for it before it answers: a priorities list with
// Dispatch-Trees reads a description whose display tree no row and no cache holds, reads it for
// display and stores it on a goroutine of the server's background work, and the replay holds that
// store's statement, its table among the relations, and the row stored by the time it answers.
func TestTheRecorderKeepsADetachedFollowUp(t *testing.T) {
	t.Parallel()
	rig := newStatementsRig(t, nil)
	description := "A description no reader has seen: **" + rand.Text() + "**"
	rig.created(t, "/api/v1/priorities", map[string]string{"title": "A follow-up's priority", "description": description})
	sum := pmdoc.TextSum(description)
	testwait.Eventually(t, "the priority's write to store its description's display tree", func() bool {
		var stored bool
		if err := rig.database.Pool.QueryRow(context.Background(), `select exists (select from text_trees where sum = $1)`, sum[:]).Scan(&stored); err != nil {
			t.Fatalf("read whether the description's tree is stored: %v", err)
		}
		return stored
	})
	if _, err := rig.database.Pool.Exec(context.Background(), `delete from text_trees`); err != nil {
		t.Fatalf("clear the stored display trees: %v", err)
	}

	answer := rig.replay(t, replayOf("/api/v1/priorities"), http.Header{"Dispatch-Trees": {"1"}})
	requireRelations(t, "GET /api/v1/priorities with Dispatch-Trees", answer, "text_trees")
	if _, stored := statementWith(answer.Statements, "insert into text_trees"); !stored {
		t.Errorf("the replay holds no store of the tree it read; its statements:\n%s", strings.Join(answer.Statements, "\n"))
	}
	var rows int
	if err := rig.database.Pool.QueryRow(context.Background(), `select count(*) from text_trees`).Scan(&rows); err != nil {
		t.Fatalf("count the stored display trees: %v", err)
	}
	if rows == 0 {
		t.Error("the hook answered before the replayed request's store of its display tree had stored it")
	}
}

// Work a request starts on the server's own context is the server's, not the request's: an issue
// read whose route's listener answer is stale starts the one listener fetch every read of the
// process shares on the server's lifetime, and waits for it. The replay records the read's own
// reading of the stored answer, and none of the fetch's store of the listener's answer, which ran
// while the replay waited.
func TestWorkOnTheServersContextIsNotRecorded(t *testing.T) {
	t.Parallel()
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/sessions" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("[]"))
	}))
	t.Cleanup(func() { testwait.Returns(t, "the stand-in listener to close", listener.Close) })
	rig := newStatementsRig(t, func(options *AppContextOptions) { options.EnvoyURL = listener.URL })
	rig.created(t, "/api/v1/projects", map[string]string{"key": "ROUTE", "name": "Route"})
	key, _ := rig.created(t, "/api/v1/issues", map[string]string{"project": "ROUTE", "title": "A routed issue"})["key"].(string)
	if key == "" {
		t.Fatal("the issue's create answered no key")
	}
	if _, err := rig.database.Pool.Exec(context.Background(), `update issues set route = $2 where key = $1`, key, "role:statements-reviewer"); err != nil {
		t.Fatalf("route the issue: %v", err)
	}

	answer := rig.replay(t, replayOf("/api/v1/issues/"+key), nil)
	requireRelations(t, "GET /api/v1/issues/"+key, answer, "issues", "route_roster")
	if statement, found := statementWith(answer.Statements, "insert into route_roster"); found {
		t.Errorf("the replay recorded the listener fetch's store, which runs on the server's lifetime: %q", statement)
	}
	var stored int
	if err := rig.database.Pool.QueryRow(context.Background(), `select count(*) from route_roster`).Scan(&stored); err != nil {
		t.Fatalf("read the stored listener answer: %v", err)
	}
	if stored != 1 {
		t.Errorf("route_roster holds %d rows after the replay, want the one the fetch it waited for stored", stored)
	}
}

// Without the test hooks the hook is not mounted at either of its paths, and the route index does
// not list it; with them it is mounted at both, and refuses a body that names no request.
func TestTheStatementsHookIsAbsentWithoutTestHooks(t *testing.T) {
	t.Parallel()
	for _, hooks := range []bool{false, true} {
		t.Run(fmt.Sprintf("test_hooks_%t", hooks), func(t *testing.T) {
			handler, _ := newTestRouterWith(t, func(options *AppContextOptions) { options.TestHooksEnabled = hooks })
			for _, target := range []string{statementsHookPath, "/api/v2/_test/statements/read"} {
				request := httptest.NewRequestWithContext(testwait.Context(t), http.MethodPost, "http://dispatch.test"+target, strings.NewReader(`{}`))
				request.Header.Set("X-Dispatch-User", statementsPerson)
				request.Header.Set("Content-Type", "application/json")
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, request)
				want := http.StatusNotFound
				if hooks {
					want = http.StatusBadRequest
				}
				if response.Code != want {
					t.Errorf("POST %s with test hooks %t: status=%d body=%s, want %d", target, hooks, response.Code, response.Body.String(), want)
				}
			}
			index := httptest.NewRecorder()
			request := httptest.NewRequestWithContext(testwait.Context(t), http.MethodGet, "http://dispatch.test/api/v1", nil)
			request.Header.Set("X-Dispatch-User", statementsPerson)
			handler.ServeHTTP(index, request)
			if index.Code != http.StatusOK {
				t.Fatalf("GET /api/v1: status=%d body=%s", index.Code, index.Body.String())
			}
			if listed := strings.Contains(index.Body.String(), statementsHookPath); listed != hooks {
				t.Errorf("GET /api/v1 with test hooks %t lists the hook: %t", hooks, listed)
			}
		})
	}
}
