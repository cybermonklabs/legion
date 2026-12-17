package inbox_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/inbox"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const (
	alice = "alice@example.com"
	bob   = "bob@example.com"
)

// seeded is a reader's Inbox: two open asks waiting on alice and one waiting on bob, three of
// alice's threads (unread, read and dismissed) and one agent conversation of hers holding an
// unread reply.
type seeded struct {
	db                  *store.Store
	handler             http.Handler
	mine, others        []string
	unread, read, gone  string
	agentRoot, project  string
	issue, closingIssue string
}

func seedInbox(t *testing.T) seeded {
	t.Helper()
	db := storetest.Open(t)
	handler := serveDispatch(t, db)
	s := seeded{db: db, handler: handler, project: "CORE"}
	created(t, send(t, handler, http.MethodPost, "/api/v1/projects", map[string]any{"key": "CORE", "name": "Core"}, alice))
	s.issue = issueKey(t, handler, "Asks")
	for _, asked := range []string{alice, alice, bob} {
		ask := created(t, send(t, handler, http.MethodPost, "/api/v1/issues/"+s.issue+"/asks", map[string]any{
			"question": "Which way, " + asked + "?", "asked_of": asked, "actor": sessionActor,
		}, ""))
		id, _ := ask["id"].(string)
		if asked == alice {
			s.mine = append(s.mine, id)
		} else {
			s.others = append(s.others, id)
		}
	}
	threads := issueKey(t, handler, "Threads")
	thread := func() string {
		root := created(t, send(t, handler, http.MethodPost, "/api/v1/issues/"+threads+"/comments", map[string]any{"body": "Alice writes."}, alice))
		id, _ := root["id"].(string)
		created(t, send(t, handler, http.MethodPost, "/api/v1/issues/"+threads+"/comments", map[string]any{"body": "Bob answers.", "reply_to": id}, bob))
		return id
	}
	s.unread, s.read, s.gone = thread(), thread(), thread()
	exec(t, db, `update user_threads set read_through = now() where login = $1 and thread_id = $2`, alice, s.read)
	exec(t, db, `update user_threads set read_through = now(), dismissed_at = now() where login = $1 and thread_id = $2`, alice, s.gone)
	if err := db.Pool.QueryRow(t.Context(), `insert into messages (target, author, body) values ('session:s1', $1, 'Deploy is tonight.') returning id::text`,
		map[string]string{"kind": "user", "id": alice}).Scan(&s.agentRoot); err != nil {
		t.Fatal(err)
	}
	exec(t, db, `insert into messages (target, author, body, in_reply_to) values ('session:s1', '{"kind":"session","id":"s1"}', 'Noted.', $1::uuid)`, s.agentRoot)
	return s
}

func request(reader, waitingOn, state string) inbox.Request {
	return inbox.Request{
		Reader: reader, Who: model.Actor{Kind: "user", ID: reader}, State: state, WaitingOn: waitingOn,
		RewriteBound: time.Minute,
	}
}

func read(t *testing.T, q store.Queryer, r inbox.Request) inbox.Page {
	t.Helper()
	page, err := inbox.Read(t.Context(), q, r)
	if err != nil {
		var failed *pgconn.PgError
		if errors.As(err, &failed) && failed.Position > 0 {
			statement, _, _ := inbox.StatementForTest(t.Context(), r)
			at := int(failed.Position) - 1
			t.Fatalf("read %+v: %v at:\n%s<<HERE>>%s", r, err, statement[max(0, at-600):at], statement[at:min(len(statement), at+200)])
		}
		t.Fatalf("read %+v: %v", r, err)
	}
	return page
}

func TestReadIsOneStatement(t *testing.T) {
	t.Parallel()
	s := seedInbox(t)
	for range 497 {
		created(t, send(t, s.handler, http.MethodPost, "/api/v1/issues/"+s.issue+"/asks", map[string]any{
			"question": "Another?", "asked_of": alice, "actor": sessionActor,
		}, ""))
	}
	exec(t, s.db, `
		insert into user_threads (login, thread_id, kind, project_key, issue_key, replied_at, read_through)
		select $1, gen_random_uuid(), 'comment', 'CORE', $2, now() - (n || ' seconds')::interval,
		       case when n % 4 = 0 then now() - interval '1 day' else now() end
		from generate_series(1, 2000) n`, alice, s.issue)
	counter := &storetest.StatementCounter{}
	pool := storetest.Traced(t, s.db.Pool, counter, nil)
	zero := 0
	for _, limit := range []*int{nil, &zero} {
		for _, trees := range []bool{false, true} {
			r := request(alice, inbox.WaitingOnMe, inbox.StateInbox)
			r.Limit, r.Trees = limit, trees
			before := counter.Count()
			page := read(t, pool, r)
			if sent := counter.Count() - before; sent != 1 {
				t.Fatalf("Read with limit %v and trees %t sent %d statements, want 1", limit, trees, sent)
			}
			if limit == nil && (len(page.Asks) != 499 || len(page.Threads) < 2002) {
				t.Fatalf("Read answered %d asks and %d threads, want 499 and at least 2,002", len(page.Asks), len(page.Threads))
			}
		}
	}
}

func TestReadRowsAreTheReadersOwn(t *testing.T) {
	t.Parallel()
	s := seedInbox(t)
	for _, test := range []struct {
		name                  string
		r                     inbox.Request
		asks, threads, agents int
	}{
		{"waiting on me", request(alice, inbox.WaitingOnMe, inbox.StateInbox), 2, 2, 1},
		{"waiting on anyone", request(alice, inbox.WaitingOnAnyone, inbox.StateInbox), 3, 2, 1},
		{"waiting on bob", request(alice, bob, inbox.StateInbox), 1, 2, 1},
		{"unread", request(alice, inbox.WaitingOnMe, inbox.StateUnread), 2, 1, 1},
	} {
		page := read(t, s.db.Pool, test.r)
		if len(page.Asks) != test.asks || len(page.Threads) != test.threads || len(page.Agents) != test.agents {
			t.Fatalf("%s: %d asks, %d threads, %d agents; want %d, %d, %d", test.name,
				len(page.Asks), len(page.Threads), len(page.Agents), test.asks, test.threads, test.agents)
		}
		if len(page.Entries) != test.asks+test.threads+test.agents || page.Total != len(page.Entries) {
			t.Fatalf("%s: %d entries, total %d; want every row once", test.name, len(page.Entries), page.Total)
		}
		for index := 1; index < len(page.Entries); index++ {
			if page.Entries[index].At.After(page.Entries[index-1].At) {
				t.Fatalf("%s: entry %d is newer than the one before it: %+v", test.name, index, page.Entries)
			}
		}
		for _, row := range page.Asks {
			if !row.Row.Held() || !row.Reach.Held() {
				t.Fatalf("%s: ask %s holds no row or no reach", test.name, row.ID)
			}
		}
		for _, row := range page.Threads {
			if row.ThreadID == s.gone || !row.Row.Held() {
				t.Fatalf("%s: thread %s is the dismissed thread or holds no row", test.name, row.ThreadID)
			}
		}
		if test.agents == 1 && (page.Agents[0].RootID != s.agentRoot || !page.Agents[0].Row.Held()) {
			t.Fatalf("%s: agent row %+v, want the conversation %s with its row", test.name, page.Agents[0], s.agentRoot)
		}
	}
	if page := read(t, s.db.Pool, request(alice, bob, inbox.StateInbox)); page.Asks[0].ID != s.others[0] {
		t.Fatalf("waiting on bob answered ask %s, want %s", page.Asks[0].ID, s.others[0])
	}
}

func TestReadCounts(t *testing.T) {
	t.Parallel()
	s := seedInbox(t)
	zero := 0
	for _, waitingOn := range []string{inbox.WaitingOnMe, inbox.WaitingOnAnyone, bob} {
		for _, limit := range []*int{nil, &zero} {
			r := request(alice, waitingOn, inbox.StateInbox)
			r.Limit = limit
			counts := read(t, s.db.Pool, r).Counts
			if counts.AsksWaiting != 2 || counts.ThreadsUnread != 2 || counts.NeedsYou != 4 {
				t.Fatalf("waiting on %s, limit %v: counts %+v, want 2 asks, 2 threads, 4", waitingOn, limit, counts)
			}
		}
	}
	exec(t, s.db, `insert into user_ask_snooze (ask_id, login, snoozed_until) values ($1::uuid, $2, now() + interval '1 day')`, s.mine[0], alice)
	if counts := read(t, s.db.Pool, request(alice, inbox.WaitingOnMe, inbox.StateInbox)).Counts; counts.AsksWaiting != 1 || counts.NeedsYou != 3 {
		t.Fatalf("counts %+v after a snooze past now, want 1 ask waiting and 3 in all", counts)
	}
}

func TestCountReadJoinsNoEntryColumns(t *testing.T) {
	t.Parallel()
	s := seedInbox(t)
	zero := 0
	r := request(alice, inbox.WaitingOnMe, inbox.StateInbox)
	r.Limit, r.Trees = &zero, true
	statement, args, err := inbox.StatementForTest(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := s.db.Pool.Query(t.Context(), "explain "+statement, args...)
	if err != nil {
		t.Fatal(err)
	}
	var plan strings.Builder
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		plan.WriteString(line + "\n")
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"text_trees", "priority_members", "artifact_reviews", "ask_followers", "comment_deliveries", "ask_blocks"} {
		if strings.Contains(plan.String(), table) {
			t.Fatalf("the count statement reads %s, which only an entry draws:\n%s", table, plan.String())
		}
	}
}

func TestReadClosedIssueAsk(t *testing.T) {
	t.Parallel()
	s := seedInbox(t)
	closing := issueKey(t, s.handler, "Closing")
	created(t, send(t, s.handler, http.MethodPost, "/api/v1/issues/"+closing+"/asks", map[string]any{
		"question": "Still?", "asked_of": alice, "actor": sessionActor,
	}, ""))
	exec(t, s.db, `update issues set closed_at = now() where key = $1`, closing)
	page := read(t, s.db.Pool, request(alice, inbox.WaitingOnMe, inbox.StateInbox))
	if len(page.Asks) != 2 || page.Counts.AsksWaiting != 2 {
		t.Fatalf("an open ask on a closed issue: %d ask rows, %d waiting; want 2 and 2", len(page.Asks), page.Counts.AsksWaiting)
	}
}

// serveDispatch is Dispatch's API on db, as a deployment registers it, for alice, bob and the
// shared agent token.
func serveDispatch(t *testing.T, db *store.Store) http.Handler {
	t.Helper()
	people := store.NewPgPeopleStore(db.Pool, auth.SingleSigningKey("inbox-tests"), nil)
	for _, login := range []string{alice, bob} {
		if err := people.Record(t.Context(), login); err != nil {
			t.Fatal(err)
		}
	}
	broker := events.NewBroker()
	documents := docs.New(docs.Deps{Store: db, Events: broker, Origins: text.NewOrigins("https://dispatch.example"), Settle: 20 * time.Millisecond})
	testcleanup.Add(t, func() {
		if err := documents.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	})
	tokens, err := auth.ParseSharedAgentTokens("agent-token")
	if err != nil {
		t.Fatal(err)
	}
	deps, err := api.NewDeps(api.DepsInput{
		Store: db, Docs: documents, Events: broker, Identity: identity.HeaderIdentity{People: people},
		AgentTokens: tokens, ServerURL: "https://dispatch.example",
	})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	testcleanup.Add(t, api.Register(mux, t.Context(), deps).Wait)
	return mux
}

var sessionActor = map[string]any{"kind": "session", "id": "session-0123456789abcdef"}

// send serves one JSON request: as login, or from the shared agent token where login is empty.
func send(t *testing.T, handler http.Handler, method, target string, body any, login string) *httptest.ResponseRecorder {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(method, target, bytes.NewReader(data))
	r.Header.Set("Content-Type", "application/json")
	if login == "" {
		r.Header.Set("Authorization", "Bearer agent-token")
	} else {
		r.Header.Set("X-Dispatch-User", login)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, r)
	return response
}

func created(t *testing.T, response *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	if response.Code != http.StatusCreated {
		t.Fatalf("status=%d body=%s, want 201", response.Code, response.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	return body
}

func issueKey(t *testing.T, handler http.Handler, title string) string {
	t.Helper()
	issue := created(t, send(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": "CORE", "title": title}, alice))
	key, _ := issue["key"].(string)
	return key
}

func exec(t *testing.T, db *store.Store, statement string, args ...any) {
	t.Helper()
	if _, err := db.Pool.Exec(t.Context(), statement, args...); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}
