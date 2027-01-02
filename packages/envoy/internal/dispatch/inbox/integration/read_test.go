package integration_test

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/inbox"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/model/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	alice = "alice@example.com"
	bob   = "bob@example.com"
)

// seeded is a reader's Inbox: two open asks waiting on alice and one waiting on bob, three of
// alice's threads (unread, read and dismissed) and one agent conversation of hers holding an
// unread reply.
type seeded struct {
	db                 *store.Store
	handler            http.Handler
	mine, others       []string
	unread, read, gone string
	agentRoot, project string
	issue              string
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
	if err := db.Pool.QueryRow(t.Context(), `insert into comments (direct_session_id, author, body) values ('s1', $1, 'Deploy is tonight.') returning id::text`,
		map[string]string{"kind": "user", "id": alice}).Scan(&s.agentRoot); err != nil {
		t.Fatal(err)
	}
	exec(t, db, `insert into comments (direct_session_id, author, body, reply_to, answers) values ('s1', '{"kind":"session","id":"s1"}', 'Noted.', $1::uuid, $1::uuid)`, s.agentRoot)
	return s
}

func request(t *testing.T, reader, waitingOn, state string) inbox.Request {
	t.Helper()
	return inbox.Request{
		Reader: reader, Who: model.Actor{Kind: "user", ID: reader}, State: state, WaitingOn: waitingOn,
		Credential: credentialFor(t, modeltest.BrowserActor(reader)), RewriteBound: time.Minute,
	}
}

func credentialFor(t *testing.T, actor model.Actor) []byte {
	t.Helper()
	credential, err := access.CredentialArgument(actor)
	if err != nil {
		t.Fatal(err)
	}
	return credential
}

func aliceCredential(t *testing.T, projects ...string) []byte {
	t.Helper()
	owner := alice
	return credentialFor(t, model.Actor{
		Kind: "session", ID: "session-alice", Owner: &owner,
		Credential: &model.Credential{Session: "session-alice", Scopes: []string{model.ScopePerson}, Projects: projects},
	})
}

// Alice is listed on SECRET but does not own it. Her browser can see it; a token that lists only
// CORE cannot.
func makeSecretPrivate(t *testing.T, db *store.Store) {
	t.Helper()
	exec(t, db, `update projects set visibility = 'private', owner = $1 where key = 'SECRET'`, bob)
	exec(t, db, `insert into project_access (project_key, principal_kind, principal, added_by)
		values ('SECRET', 'person', $1, '{"kind":"user","id":"bob@example.com"}')`, alice)
}

// TestReadKeepsTheViewersProjects: a viewer that does not see project SECRET gets none of its
// asks under waiting_on anyone or waiting_on the person they wait on, and none of the reader's
// threads of it, while CORE's ask and thread stay; a viewer that sees every project gets them.
func TestReadKeepsTheViewersProjects(t *testing.T) {
	t.Parallel()
	s := seedInbox(t)
	created(t, send(t, s.handler, http.MethodPost, "/api/v1/projects", map[string]any{"key": "SECRET", "name": "Secret"}, alice))
	secret := created(t, send(t, s.handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": "SECRET", "title": "Hidden"}, alice))
	secretKey, _ := secret["key"].(string)
	secretAsk := idOf(created(t, send(t, s.handler, http.MethodPost, "/api/v1/issues/"+secretKey+"/asks", map[string]any{
		"question": "Hidden?", "asked_of": bob, "actor": sessionActor,
	}, "")))
	created(t, send(t, s.handler, http.MethodPost, "/api/v1/issues/"+secretKey+"/asks", map[string]any{
		"question": "Hidden for you?", "asked_of": alice, "actor": sessionActor,
	}, ""))
	makeSecretPrivate(t, s.db)
	var secretThread string
	if err := s.db.Pool.QueryRow(t.Context(), `
		insert into user_threads (login, thread_id, kind, project_key, issue_key, replied_at, read_through)
		values ($1, gen_random_uuid(), 'comment', 'SECRET', $2, now(), now() - interval '1 day')
		returning thread_id::text`, alice, secretKey).Scan(&secretThread); err != nil {
		t.Fatal(err)
	}
	holdsAsk := func(page inbox.Page, id string) bool {
		return slices.ContainsFunc(page.Asks, func(row inbox.AskRow) bool { return row.ID == id })
	}
	coreOnly, browser := aliceCredential(t, "CORE"), credentialFor(t, modeltest.BrowserActor(alice))
	for _, waitingOn := range []string{inbox.WaitingOnAnyone, bob} {
		for _, test := range []struct {
			name       string
			credential []byte
			sees       bool
		}{{"a token that lists only CORE", coreOnly, false}, {"Alice's browser", browser, true}} {
			r := request(t, alice, waitingOn, inbox.StateInbox)
			r.Credential = test.credential
			page := read(t, s.db.Pool, r)
			if holdsAsk(page, secretAsk) != test.sees || holdsThread(page, secretThread) != test.sees {
				t.Fatalf("%s, waiting on %s: SECRET's ask held %t, its thread held %t; want %t", test.name, waitingOn,
					holdsAsk(page, secretAsk), holdsThread(page, secretThread), test.sees)
			}
			if !holdsThread(page, s.unread) || !holdsAsk(page, s.others[0]) {
				t.Fatalf("%s, waiting on %s: CORE's thread held %t, CORE's ask held %t; want both", test.name, waitingOn,
					holdsThread(page, s.unread), holdsAsk(page, s.others[0]))
			}
		}
	}
	// An ask of SECRET that waits on the reader is in no count of a viewer that does not see
	// SECRET, and in both shapes' counts of one that does: the counts alone and the list's counts
	// are one number for each viewer (R23).
	for _, test := range []struct {
		name        string
		credential  []byte
		asksWaiting int
	}{{"a token that lists only CORE", coreOnly, 2}, {"Alice's browser", browser, 3}} {
		for _, countsOnly := range []bool{false, true} {
			r := request(t, alice, inbox.WaitingOnMe, inbox.StateInbox)
			r.Credential, r.CountsOnly = test.credential, countsOnly
			if counts := read(t, s.db.Pool, r).Counts; counts.AsksWaiting != test.asksWaiting {
				t.Fatalf("%s, counts only %t: %d asks waiting, want %d (%+v)", test.name, countsOnly, counts.AsksWaiting, test.asksWaiting, counts)
			}
		}
	}
}

// TestReadLabelsOfThePagesIssues: the labels the read answers are those of the issues its asks and
// threads name, under state inbox and unread, one record an issue that carries any; an issue of a
// project the viewer does not read answers none, and an issue with no label has no record.
func TestReadLabelsOfThePagesIssues(t *testing.T) {
	t.Parallel()
	s := seedInbox(t)
	var threads string
	if err := s.db.Pool.QueryRow(t.Context(), `select issue_key from user_threads where login = $1 and thread_id = $2::uuid`, alice, s.unread).Scan(&threads); err != nil {
		t.Fatal(err)
	}
	unlabeled := issueKey(t, s.handler, "Unlabeled")
	created(t, send(t, s.handler, http.MethodPost, "/api/v1/issues/"+unlabeled+"/asks", map[string]any{
		"question": "No label here?", "asked_of": alice, "actor": sessionActor,
	}, ""))
	created(t, send(t, s.handler, http.MethodPost, "/api/v1/projects", map[string]any{"key": "SECRET", "name": "Secret"}, alice))
	secret, _ := created(t, send(t, s.handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": "SECRET", "title": "Hidden"}, alice))["key"].(string)
	created(t, send(t, s.handler, http.MethodPost, "/api/v1/issues/"+secret+"/asks", map[string]any{
		"question": "Hidden for you?", "asked_of": alice, "actor": sessionActor,
	}, ""))
	carried := map[string][]string{s.issue: {"Frontend", "ops"}, threads: {"Backend"}, secret: {"Secret"}}
	for key, labels := range carried {
		if response := send(t, s.handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"labels": labels}, alice); response.Code != http.StatusOK {
			t.Fatalf("label %s: status=%d body=%s", key, response.Code, response.Body.String())
		}
	}
	makeSecretPrivate(t, s.db)
	coreOnly, browser := aliceCredential(t, "CORE"), credentialFor(t, modeltest.BrowserActor(alice))
	for _, state := range []string{inbox.StateInbox, inbox.StateUnread} {
		for _, test := range []struct {
			name       string
			credential []byte
			sees       bool
		}{{"a token that lists only CORE", coreOnly, false}, {"Alice's browser", browser, true}} {
			r := request(t, alice, inbox.WaitingOnMe, state)
			r.Credential = test.credential
			want := map[string][]string{s.issue: carried[s.issue], threads: carried[threads]}
			if test.sees {
				want[secret] = carried[secret]
			}
			if got := pageLabels(t, read(t, s.db.Pool, r)); !reflect.DeepEqual(got, want) {
				t.Fatalf("%s, state %s: labels %v, want %v", test.name, state, got, want)
			}
		}
	}
}

// pageLabels is each issue's labels as the page's records give them; an issue whose records of the
// two halves disagree fails the test.
func pageLabels(t *testing.T, page inbox.Page) map[string][]string {
	t.Helper()
	got := map[string][]string{}
	for _, record := range page.Labels {
		var key string
		var labels []string
		if err := record.Scan(&key, &labels); err != nil {
			t.Fatal(err)
		}
		if _, twice := got[key]; twice && !slices.Equal(got[key], labels) {
			t.Fatalf("issue %s answers two sets of labels: %v and %v", key, got[key], labels)
		}
		got[key] = labels
	}
	return got
}

// TestTheCountsAreTheListsCounts: for each viewer, state and waiting_on the fixtures cover, a
// private project's ask and thread included, the counts alone (CountsOnly) answer the counts the
// list answers beside its entries: the two shapes read the counts by different statements, and
// the Inbox number is one number however it is read (R23). Each viewer's counts are also held to
// what the seed wrote, so two shapes that both read nothing do not pass.
func TestTheCountsAreTheListsCounts(t *testing.T) {
	t.Parallel()
	s := seedInbox(t)
	created(t, send(t, s.handler, http.MethodPost, "/api/v1/projects", map[string]any{"key": "SECRET", "name": "Secret"}, alice))
	secret := created(t, send(t, s.handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": "SECRET", "title": "Hidden"}, alice))
	secretKey, _ := secret["key"].(string)
	created(t, send(t, s.handler, http.MethodPost, "/api/v1/issues/"+secretKey+"/asks", map[string]any{
		"question": "Hidden for you?", "asked_of": alice, "actor": sessionActor,
	}, ""))
	makeSecretPrivate(t, s.db)
	exec(t, s.db, `
		insert into user_threads (login, thread_id, kind, project_key, issue_key, replied_at, read_through)
		values ($1, gen_random_uuid(), 'comment', 'SECRET', $2, now(), now() - interval '1 day')`, alice, secretKey)
	exec(t, s.db, `insert into session_owners (session_id, login) values ('s1', $1)`, alice)
	exec(t, s.db, `insert into session_projects (session_id, project_key) values ('s1', 'CORE'), ('s1', 'SECRET')`)
	exec(t, s.db, `insert into session_projects_filled default values`)
	for _, viewer := range []struct {
		name       string
		credential []byte
		want       inbox.Counts
	}{
		// Two asks of CORE wait on alice, and her CORE thread is unread. A viewer that sees SECRET has
		// one ask and one thread more, and alice's conversation with her own session, which worked in
		// SECRET too.
		{"a token that lists only CORE", aliceCredential(t, "CORE"),
			inbox.Counts{AsksWaiting: 2, ThreadsUnread: 1, NeedsYou: 3, ByType: map[string]int{"question": 2, "thread": 1}}},
		{"Alice's browser", credentialFor(t, modeltest.BrowserActor(alice)),
			inbox.Counts{AsksWaiting: 3, ThreadsUnread: 3, NeedsYou: 6, ByType: map[string]int{"question": 3, "thread": 3}}},
	} {
		for _, state := range []string{inbox.StateInbox, inbox.StateUnread} {
			for _, waitingOn := range []string{inbox.WaitingOnMe, inbox.WaitingOnAnyone} {
				r := request(t, alice, waitingOn, state)
				r.Credential = viewer.credential
				list := read(t, s.db.Pool, r).Counts
				r.CountsOnly = true
				counts := read(t, s.db.Pool, r).Counts
				if !reflect.DeepEqual(counts, list) {
					t.Fatalf("%s, state %s, waiting on %s: the counts alone are %+v, the list's counts %+v", viewer.name, state, waitingOn, counts, list)
				}
				if !reflect.DeepEqual(list, viewer.want) {
					t.Fatalf("%s, state %s, waiting on %s: the counts are %+v, want %+v", viewer.name, state, waitingOn, list, viewer.want)
				}
			}
		}
	}
}

// TestReadAsksOfAnAgentOnce: while a project is private, the Inbox and its counts hold each of the
// reader's conversations with an agent whose sessions they read and none with one of the private
// project, and each statement asks the rule once for each agent, however many conversations the
// reader has with it. A conversation that the reader has read stays in the Inbox and is not unread.
// While no project is private, no statement asks it. Of the agents in the dismissals that leave answers
// out, a statement asks one question of all of them (access.AskedSessions), and so it asks the rule of none
// by itself, however many there are.
func TestReadAsksOfAnAgentOnce(t *testing.T) {
	t.Parallel()
	s := seedInbox(t)
	created(t, send(t, s.handler, http.MethodPost, "/api/v1/projects", map[string]any{"key": "SECRET", "name": "Secret"}, bob))
	exec(t, s.db, `insert into session_projects_filled default values`)
	exec(t, s.db, `insert into session_owners (session_id, login) values ('s1', $1), ('core', $1), ('secret-1', $2), ('secret-2', $2)`, alice, bob)
	exec(t, s.db, `insert into session_projects (session_id, project_key)
		values ('s1', 'CORE'), ('core', 'CORE'), ('secret-1', 'SECRET'), ('secret-2', 'SECRET')`)
	const each, seen, agents = 5, 6, 4
	exec(t, s.db, `with asked as (
			insert into comments (direct_session_id, author, body)
			select agent, $1::jsonb, 'Deploy is tonight.'
			from unnest(array['core', 'secret-1', 'secret-2']) agent, generate_series(1, $2)
			returning id, direct_session_id
		)
		insert into comments (direct_session_id, author, body, reply_to, answers)
		select direct_session_id, jsonb_build_object('kind', 'session', 'id', direct_session_id), 'Noted.', id, id from asked`,
		map[string]string{"kind": "user", "id": alice}, each)
	exec(t, s.db, `with asked as (
			insert into comments (direct_session_id, author, body)
			select agent, $1::jsonb, 'Was the deploy fine?' from unnest(array['core', 'secret-1']) agent
			returning id, direct_session_id
		), replied as (
			insert into comments (direct_session_id, author, body, reply_to, answers)
			select direct_session_id, jsonb_build_object('kind', 'session', 'id', direct_session_id), 'It was.', id, id from asked
			returning id, direct_session_id
		)
		insert into user_agent_reply_read (login, session_id, reply_id) select $2, direct_session_id, id from replied`,
		map[string]string{"kind": "user", "id": alice}, alice)
	var dismissed string
	if err := s.db.Pool.QueryRow(t.Context(), `insert into comments (direct_session_id, author, body) values ('core', $1::jsonb, 'Which port is it?') returning id::text`,
		map[string]string{"kind": "user", "id": alice}).Scan(&dismissed); err != nil {
		t.Fatal(err)
	}
	dismissedBeside := func(writer string, answers int) {
		t.Helper()
		body := fmt.Sprintf("Port %d.", answers)
		exec(t, s.db, `insert into comments (direct_session_id, reply_to, answers, author, body)
			select 'core', $1::uuid, $1::uuid, jsonb_build_object('kind', 'session', 'id', $2::text), $3 from generate_series(1, $4)`, dismissed, writer, body, answers)
		exec(t, s.db, `insert into user_agent_comment_thread_dismissed (login, comment_id, dismissed_at, uncovered)
			select $1, $2::uuid, now(), array_agg(id) from comments where reply_to = $2::uuid and author->>'id' = $3 and body = $4
			on conflict (comment_id, login) do update set uncovered = excluded.uncovered`, alice, dismissed, writer, body)
	}
	dismissedBeside("secret-1", 1)
	sessions := map[string]string{}
	rows, err := s.db.Pool.Query(t.Context(), `select id::text, direct_session_id from comments where reply_to is null and direct_session_id is not null`)
	if err != nil {
		t.Fatal(err)
	}
	var root, session string
	if _, err := pgx.ForEachRow(rows, []any{&root, &session}, func() error { sessions[root] = session; return nil }); err != nil {
		t.Fatal(err)
	}
	asked := func(statement string, args []any) (times float64) {
		t.Helper()
		var explained []struct{ Plan map[string]any }
		if err := s.db.Pool.QueryRow(t.Context(), "explain (analyze, format json) "+statement, args...).Scan(&explained); err != nil {
			t.Fatal(err)
		}
		var walk func(node map[string]any)
		walk = func(node map[string]any) {
			if alias, _ := node["Alias"].(string); node["Node Type"] == "Function Scan" && strings.HasPrefix(alias, "party") {
				loops, _ := node["Actual Loops"].(float64)
				times += loops
			}
			under, _ := node["Plans"].([]any)
			for _, child := range under {
				walk(child.(map[string]any))
			}
		}
		walk(explained[0].Plan)
		return times
	}
	for _, private := range []bool{false, true} {
		ofCore, conversations, times := seen+1, seen+1+2*each, 0.0
		if private {
			exec(t, s.db, `update projects set visibility = 'private', owner = $1 where key = 'SECRET'`, bob)
			ofCore, conversations, times = seen, seen, agents
		}
		for _, state := range []string{inbox.StateInbox, inbox.StateUnread} {
			for _, countsOnly := range []bool{false, true} {
				r := request(t, alice, inbox.WaitingOnMe, state)
				r.CountsOnly = countsOnly
				sent := &statements{}
				page := read(t, storetest.Traced(t, s.db.Pool, sent, nil), r)
				if page.Counts.ThreadsUnread != conversations+1 {
					t.Errorf("SECRET private %t, state %s, counts only %t: %d unread threads, want %d conversations and one thread",
						private, state, countsOnly, page.Counts.ThreadsUnread, conversations)
				}
				listed := map[string]int{}
				for _, row := range page.Agents {
					listed[sessions[row.RootID]]++
				}
				wanted, hidden := ofCore, conversations-ofCore
				if state == inbox.StateInbox {
					wanted++
					if !private {
						hidden++
					}
				}
				if !countsOnly && (listed["core"]+listed["s1"] != wanted || listed["secret-1"]+listed["secret-2"] != hidden) {
					t.Errorf("SECRET private %t, state %s: the conversations listed are %v, want %d with CORE's agents and %d with SECRET's",
						private, state, listed, wanted, hidden)
				}
				judged := 0
				for at, statement := range sent.since(0) {
					if !strings.Contains(statement, "unread_agents") {
						continue
					}
					judged++
					if got := asked(statement, sent.argsOf(at)); got != times {
						t.Errorf("SECRET private %t, state %s, counts only %t: the rule is asked %v times, want %v", private, state, countsOnly, got, times)
					}
				}
				if judged == 0 {
					t.Errorf("SECRET private %t, state %s, counts only %t: no statement reads the conversations", private, state, countsOnly)
				}
			}
		}
	}

	viewer, err := access.Resolve(t.Context(), s.db.Pool, modeltest.BrowserActor(alice))
	if err != nil {
		t.Fatal(err)
	}
	for _, answers := range []int{1, 6} {
		dismissedBeside("s1", answers)
		if got := asked(`select comment_id from `+inboxsql.AgentDismissals("$2")+` d`, []any{alice, access.VisibilityArgument(viewer)}); got != 0 {
			t.Errorf("of a dismissal that leaves out %d answers of one agent, the rule is asked %v times by itself, want never", answers, got)
		}
	}
}

// TestSeenConversationsAreTheRulesOfAnAnswer: of each of a person's direct posts to agents,
// SeenConversations and access.ConversationClause answer what access.PostClause answers of an
// answer from the agent it is addressed to, for each kind of agent that a conversation can be with
// or begun by and each kind of reader, whether the first post is a moved post of an older build or
// one that this build stored. The first groups the conversations by their parties, the
// second judges one conversation and the third one post. A dismissal that leaves out an answer of any
// agent ends for exactly the readers that inboxsql.ReplyRead passes, so the question that
// inboxsql.AgentDismissals asks once for each writer refuses no answer that its reader may read. And
// inboxsql.MyAgentRootAnswered, which judges one answer of each writer, passes a conversation for
// exactly the readers that inboxsql.ReplyRead passes for one of its answers.
func TestSeenConversationsAreTheRulesOfAnAnswer(t *testing.T) {
	t.Parallel()
	s := seedInbox(t)
	created(t, send(t, s.handler, http.MethodPost, "/api/v1/projects", map[string]any{"key": "SECRET", "name": "Secret"}, bob))
	const carol, dan = "carol@example.com", "dan@example.com"
	exec(t, s.db, `insert into people (email, member_kind) values ($1, 'full'), ($2, 'restricted') on conflict (email) do update set member_kind = excluded.member_kind`, carol, dan)
	exec(t, s.db, `insert into session_projects_filled default values`)
	exec(t, s.db, `insert into agent_sessions (id, person, target_project_keys) values ('of-dan', $1, '{}'), ('listed', $2, '{CORE}')`, dan, alice)
	exec(t, s.db, `insert into session_owners (session_id, login) values ('core', $1), ('core-2', $1), ('secret', $2), ('both', $2), ('of-bob', $2), ('of-dan', $3), ('listed', $1)`, alice, bob, dan)
	exec(t, s.db, `insert into session_projects (session_id, project_key) values
		('core', 'CORE'), ('core-2', 'CORE'), ('secret', 'SECRET'), ('both', 'CORE'), ('both', 'SECRET'), ('of-bob', 'CORE'), ('of-dan', 'CORE')`)
	exec(t, s.db, `update projects set visibility = 'private', owner = $1 where key = 'SECRET'`, bob)
	exec(t, s.db, `insert into project_access (project_key, principal_kind, principal, added_by) values
		('SECRET', 'person', $1, '{"kind":"user","id":"bob@example.com"}'), ('CORE', 'person', $2, '{"kind":"user","id":"alice@example.com"}')`, carol, dan)
	names, began := map[string]string{s.agentRoot: "s1, that nothing is known of"}, map[string]int{alice: 1}
	for name, root := range map[string]struct{ person, session, writer string }{
		"core":                              {alice, "core", ""},
		"secret":                            {alice, "secret", ""},
		"an agent of both projects":         {alice, "both", ""},
		"an agent of who reads SECRET":      {alice, "of-bob", ""},
		"an agent of a restricted member":   {alice, "of-dan", ""},
		"an agent that nothing is known of": {alice, "unknown", ""},
		"core, by an agent of SECRET":       {alice, "core", "secret"},
		"core, by an agent of CORE":         {alice, "core", "core-2"},
		"secret, by an agent of CORE":       {alice, "secret", "core"},
		"dan's, with an agent held to CORE": {dan, "listed", ""},
		"dan's, with the agent of SECRET":   {dan, "secret", ""},
		"dan's, with an agent of their own": {dan, "of-dan", ""},
	} {
		author := map[string]any{"kind": "user", "id": root.person}
		if root.writer != "" {
			author["act"] = map[string]any{"session": root.writer}
		}
		for kept, statement := range map[string]string{
			"a moved post": `insert into comments (direct_session_id, author, body, moved) values ($1, $2, 'Deploy is tonight.', true) returning id::text`,
			"a comment":    `insert into comments (direct_session_id, author, body) values ($1, $2, 'Deploy is tonight.') returning id::text`,
		} {
			var id string
			if err := s.db.Pool.QueryRow(t.Context(), statement, root.session, author).Scan(&id); err != nil {
				t.Fatal(err)
			}
			names[id] = name + ", stored as " + kept
			began[root.person]++
		}
	}
	const answered = "It is at nine."
	exec(t, s.db, `insert into comments (direct_session_id, reply_to, answers, author, body)
		select direct_session_id, id, id, jsonb_build_object('kind', 'session', 'id', direct_session_id), $2
		from comments where id = any($1::uuid[])`, slices.Collect(maps.Keys(names)), answered)
	agent := func(session, owner string, projects ...string) model.Actor {
		return model.Actor{Kind: "session", ID: session, Owner: &owner,
			Credential: &model.Credential{Session: session, Scopes: []string{model.ScopePerson}, Projects: projects}}
	}
	seenOf := func(query, person, viewer string) []string {
		t.Helper()
		rows, err := s.db.Pool.Query(t.Context(), query, person, person, nil, viewer)
		if err != nil {
			t.Fatal(err)
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[pgtype.UUID])
		if err != nil {
			t.Fatal(err)
		}
		var seen []string
		for _, id := range ids {
			seen = append(seen, id.String())
		}
		slices.Sort(seen)
		return seen
	}
	named := func(ids []string) []string {
		var held []string
		for _, id := range ids {
			held = append(held, names[id]+" "+id[:8])
		}
		slices.Sort(held)
		return held
	}
	partly, beganAlone, viewers := 0, 0, map[string]struct{ person, viewer string }{}
	for _, reader := range []struct {
		name   string
		person string
		actor  model.Actor
	}{
		{"alice", alice, modeltest.BrowserActor(alice)},
		{"carol, who is listed on SECRET", alice, modeltest.BrowserActor(carol)},
		{"dan, a restricted member", alice, modeltest.BrowserActor(dan)},
		{"dan, a restricted member, of what they began", dan, modeltest.BrowserActor(dan)},
		{"alice's agent on CORE", alice, agent("elsewhere", alice, "CORE")},
		{"the agent core itself, which began one with secret", alice, agent("core", alice, "CORE")},
		{"the agent core-2, which began one with core", alice, agent("core-2", alice, "CORE")},
		{"the agent secret itself", alice, agent("secret", bob, "SECRET")},
		{"carol's agent that names CORE", alice, agent("of-carol", carol, "CORE")},
		{"the server", alice, model.ServerReader},
	} {
		resolved := *cmp.Or(reader.actor.Viewer, &model.Viewer{})
		if reader.actor.Viewer == nil {
			var err error
			if resolved, err = access.Resolve(t.Context(), s.db.Pool, reader.actor); err != nil {
				t.Fatal(err)
			}
		}
		viewer := string(access.VisibilityArgument(resolved))
		viewers[reader.name] = struct{ person, viewer string }{reader.person, viewer}
		grouped := seenOf(`with `+inboxsql.SeenConversations(inboxsql.MyAgentInboxRoots("$4"), "$4")+`
			select root_id from seen_conversations`, reader.person, viewer)
		among := seenOf(inboxsql.MyAgentInboxRoots("$4")+`, `+access.AskedSessions(`select root.direct_session_id from roots r join comments root on root.id = r.root_id`, "$4")+`
			select root.id from roots r join comments root on root.id = r.root_id where `+access.ConversationClauseAmongAsked("root", "$4"), reader.person, viewer)
		judged := seenOf(inboxsql.MyAgentInboxRoots("$4")+`
			select r.root_id from roots r join comments answer on answer.reply_to = r.root_id and answer.body = '`+answered+`' where `+access.PostClause("answer", "$4"), reader.person, viewer)
		of := func(clause func(alias, viewer string) string) []string {
			t.Helper()
			return seenOf(inboxsql.MyAgentInboxRoots("$4")+` select root.id from roots r join comments root on root.id = r.root_id where `+clause("root", "$4"), reader.person, viewer)
		}
		for by, seen := range map[string][]string{"SeenConversations": grouped, "ConversationClauseAmongAsked": among, "ConversationClause": of(access.ConversationClause)} {
			if !slices.Equal(seen, judged) {
				t.Errorf("%s reads %q by %s and %q by the rule of an answer", reader.name, named(seen), by, named(judged))
			}
		}
		beganAlone += len(of(access.PostClause)) - len(judged)
		switch held := len(judged); {
		case held == 0:
			t.Errorf("%s reads none of the conversations, want at least one", reader.name)
		case held < began[reader.person]:
			partly++
		}
	}
	if partly < 3 {
		t.Errorf("%d readers read some of the conversations and not others, want three or more", partly)
	}
	if beganAlone != 2 {
		t.Errorf("%d first posts are read by a reader who does not read an answer, want the two that core wrote to secret", beganAlone)
	}

	writers := []string{"core", "core-2", "secret", "both", "unknown", "core for secret"}
	exec(t, s.db, `insert into comments (direct_session_id, reply_to, answers, author, body)
		select root.direct_session_id, root.id, root.id, jsonb_build_object('kind', 'session', 'id', split_part(writer, ' for ', 1), 'act', jsonb_build_object('session', split_part(writer, ' for ', 2))), 'Ask ' || writer
		from comments root cross join unnest($2::text[]) writer where root.id = any($1::uuid[])`, slices.Collect(maps.Keys(names)), writers)
	for _, listed := range [][]string{{"core"}, {"core-2"}, {"secret"}, {"both"}, {"unknown"}, {"unknown", "secret"}, {"secret", "core-2"}, {"core for secret"}, writers} {
		exec(t, s.db, `insert into user_agent_comment_thread_dismissed (login, comment_id, dismissed_at, uncovered)
			select root.author->>'id', root.id, now(), array_agg(answer.id) from comments root join comments answer on answer.reply_to = root.id
			where root.id = any($1::uuid[]) and answer.body = any(array(select 'Ask ' || writer from unnest($2::text[]) writer)) group by root.id
			on conflict (comment_id, login) do update set uncovered = excluded.uncovered`, slices.Collect(maps.Keys(names)), listed)
		for reader, of := range viewers {
			ended := seenOf(inboxsql.MyAgentInboxRoots("$4")+` select root_id from roots`, of.person, of.viewer)
			readable := seenOf(inboxsql.MyAgentMarks+`
				roots as (select comment_id as root_id, uncovered from user_agent_comment_thread_dismissed where login = $1 and $3::text is null)
				select distinct r.root_id from roots r join comments root on root.id = r.root_id join comments answer on answer.id = any(r.uncovered)
				where `+inboxsql.ReplyRead("answer", "root.direct_session_id", "$4"), of.person, of.viewer)
			if !slices.Equal(ended, readable) {
				t.Errorf("for %s the dismissals of %q have ended beside answers of %s, want those of %q, where they may read one", reader, named(ended), listed, named(readable))
			}
		}
	}

	exec(t, s.db, `delete from user_agent_comment_thread_dismissed`)
	exec(t, s.db, `insert into comments (direct_session_id, reply_to, answers, author, body)
		select direct_session_id, reply_to, answers, author, body from comments where body like 'Ask %'`)
	for _, gone := range []string{"", answered, "Ask core", "Ask core-2", "Ask both", "Ask secret", "Ask unknown"} {
		exec(t, s.db, `delete from comments where reply_to is not null and body = $1`, gone)
		told := map[int]bool{}
		for reader, of := range viewers {
			rootsWhere := func(passes string) []string {
				t.Helper()
				return seenOf(inboxsql.MyAgentMarks+`
					roots as (select id from comments where reply_to is null and direct_session_id is not null and lower(author->>'id') = $1 and $3::text is null)
					select root.id from roots r join comments root on root.id = r.id where `+passes, of.person, of.viewer)
			}
			one := rootsWhere(inboxsql.MyAgentRootAnswered("root", "$4"))
			each := rootsWhere(`exists (select 1 from comments answer where answer.reply_to = root.id and answer.author->>'kind' = 'session' and ` +
				inboxsql.ReplyRead("answer", "root.direct_session_id", "$4") + `)`)
			told[len(each)] = true
			if !slices.Equal(one, each) {
				t.Errorf("without the answers %q, %s may read an answer in %q by one of each writer and in %q by every answer", gone, reader, named(one), named(each))
			}
		}
		if len(told) < 2 {
			t.Errorf("without the answers %q, every reader may read an answer in as many conversations (%v), want a difference", gone, told)
		}
	}
}

// TestALimitedMembersDismissalStandsUntilTheyMayReadAnAnswer: while no project is private, a limited member's dismissal of a
// conversation stands beside an answer that they may not read, and ends with one that they may read.
func TestALimitedMembersDismissalStandsUntilTheyMayReadAnAnswer(t *testing.T) {
	t.Parallel()
	s := seedInbox(t)
	const dan = "dan@example.com"
	created(t, send(t, s.handler, http.MethodPost, "/api/v1/projects", map[string]any{"key": "OTHER", "name": "Other"}, alice))
	exec(t, s.db, `insert into people (email, member_kind) values ($1, 'restricted')`, dan)
	exec(t, s.db, `insert into project_access (project_key, principal_kind, principal, added_by) values ('CORE', 'person', $1, '{"kind":"user","id":"alice@example.com"}')`, dan)
	exec(t, s.db, `insert into session_projects_filled default values`)
	exec(t, s.db, `insert into agent_sessions (id, person, target_project_keys) values ('core', $1, '{CORE}'), ('core-2', $1, '{CORE}'), ('other', $1, '{OTHER}')`, alice)
	exec(t, s.db, `insert into session_projects (session_id, project_key) values ('core', 'CORE'), ('core-2', 'CORE'), ('other', 'OTHER')`)
	var root string
	if err := s.db.Pool.QueryRow(t.Context(), `insert into comments (direct_session_id, author, body) values ('core', $1, 'When is it?') returning id::text`,
		map[string]any{"kind": "user", "id": dan}).Scan(&root); err != nil {
		t.Fatal(err)
	}
	answer := func(session string) {
		t.Helper()
		exec(t, s.db, `insert into comments (direct_session_id, reply_to, answers, author, body)
			values ('core', $1, $1, jsonb_build_object('kind', 'session', 'id', $2::text), 'It is at nine.')`, root, session)
	}
	wantListed := func(when string, want bool) {
		t.Helper()
		page := read(t, s.db.Pool, request(t, dan, inbox.WaitingOnMe, inbox.StateInbox))
		if listed := slices.ContainsFunc(page.Agents, func(row inbox.AgentRow) bool { return row.RootID == root }); listed != want {
			t.Errorf("%s, the Inbox of a limited member has the conversation: %t, want %t", when, listed, want)
		}
	}
	answer("core")
	wantListed("after an answer", true)
	exec(t, s.db, `insert into user_agent_comment_thread_dismissed (login, comment_id, dismissed_at) values ($1, $2, now())`, dan, root)
	wantListed("after a dismissal", false)
	answer("other")
	wantListed("after an answer that they may not read", false)
	answer("core-2")
	wantListed("after an answer that they may read", true)
}

func read(t *testing.T, pool *store.Pool, r inbox.Request) inbox.Page {
	t.Helper()
	page, err := inbox.Read(t.Context(), pool, r)
	if err != nil {
		var failed *pgconn.PgError
		if errors.As(err, &failed) && failed.Position > 0 {
			sent := &storetest.StatementRecorder{}
			_, _ = inbox.Read(t.Context(), storetest.Traced(t, pool, sent, nil), r)
			for _, statement := range sent.Statements() {
				if at := int(failed.Position) - 1; strings.HasPrefix(statement, "with recursive") && at < len(statement) {
					t.Logf("in a half's statement:\n%s<<HERE>>%s", statement[max(0, at-600):at], statement[at:min(len(statement), at+200)])
				}
			}
		}
		t.Fatalf("read %+v: %v", r, err)
	}
	return page
}

// statements records the text and the arguments of each statement a pool sends (a pgx.QueryTracer).
type statements struct {
	mu   sync.Mutex
	sent []string
	args [][]any
}

func (s *statements) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sent = append(s.sent, strings.TrimSpace(data.SQL))
	s.args = append(s.args, data.Args)
	return ctx
}

func (*statements) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (s *statements) since(from int) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.sent[from:])
}

func (s *statements) argsOf(at int) []any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.args[at]
}

// TestReadOnOneConnectionAnswersTheSharedPoolsPage reads the list on a pool of one connection,
// which the exporter holds while the importer asks for a second: the ask half reads the thread
// half itself on the exporter's transaction, and the page is the one the shared pool answers.
// Before the importer could be dropped, the exporter's rollback ended its snapshot before the
// import and the read failed with "invalid snapshot identifier".
func TestReadOnOneConnectionAnswersTheSharedPoolsPage(t *testing.T) {
	t.Parallel()
	s := seedInbox(t)
	single := storetest.SingleConnection(t, s.db).Pool
	for _, r := range []inbox.Request{
		request(t, alice, inbox.WaitingOnMe, inbox.StateInbox),
		request(t, alice, inbox.WaitingOnAnyone, inbox.StateUnread),
	} {
		want, got := read(t, s.db.Pool, r), read(t, single, r)
		if !reflect.DeepEqual(entryKeys(got), entryKeys(want)) || !reflect.DeepEqual(got.Counts, want.Counts) || got.Total != want.Total {
			t.Fatalf("waiting on %q, %s: on one connection %v, counts %+v, total %d; on the shared pool %v, %+v, %d",
				r.WaitingOn, r.State, entryKeys(got), got.Counts, got.Total, entryKeys(want), want.Counts, want.Total)
		}
	}
}

// entryKeys names each of page's entries by its kind and the id of its row, in the page's order.
func entryKeys(page inbox.Page) []string {
	keys := make([]string, 0, len(page.Entries))
	for _, entry := range page.Entries {
		switch entry.Kind {
		case inbox.KindAsk:
			keys = append(keys, "ask "+page.Asks[entry.Index].ID)
		case inbox.KindThread:
			keys = append(keys, "thread "+page.Threads[entry.Index].ThreadID)
		default:
			keys = append(keys, entry.Kind+" "+page.Agents[entry.Index].RootID)
		}
	}
	return keys
}

func TestReadRowsAreTheReadersOwn(t *testing.T) {
	t.Parallel()
	s := seedInbox(t)
	for _, test := range []struct {
		name                  string
		r                     inbox.Request
		asks, threads, agents int
	}{
		{"waiting on me", request(t, alice, inbox.WaitingOnMe, inbox.StateInbox), 2, 2, 1},
		{"waiting on anyone", request(t, alice, inbox.WaitingOnAnyone, inbox.StateInbox), 3, 2, 1},
		{"waiting on bob", request(t, alice, bob, inbox.StateInbox), 1, 2, 1},
		{"unread", request(t, alice, inbox.WaitingOnMe, inbox.StateUnread), 2, 1, 1},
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
	if page := read(t, s.db.Pool, request(t, alice, bob, inbox.StateInbox)); page.Asks[0].ID != s.others[0] {
		t.Fatalf("waiting on bob answered ask %s, want %s", page.Asks[0].ID, s.others[0])
	}
}

func TestReadCounts(t *testing.T) {
	t.Parallel()
	s := seedInbox(t)
	for _, waitingOn := range []string{inbox.WaitingOnMe, inbox.WaitingOnAnyone, bob} {
		for _, countsOnly := range []bool{false, true} {
			r := request(t, alice, waitingOn, inbox.StateInbox)
			r.CountsOnly = countsOnly
			counts := read(t, s.db.Pool, r).Counts
			if counts.AsksWaiting != 2 || counts.ThreadsUnread != 2 || counts.NeedsYou != 4 {
				t.Fatalf("waiting on %s, counts only %t: counts %+v, want 2 asks, 2 threads, 4", waitingOn, countsOnly, counts)
			}
		}
	}
	exec(t, s.db, `insert into user_ask_snooze (ask_id, login, snoozed_until) values ($1::uuid, $2, now() + interval '1 day')`, s.mine[0], alice)
	if counts := read(t, s.db.Pool, request(t, alice, inbox.WaitingOnMe, inbox.StateInbox)).Counts; counts.AsksWaiting != 1 || counts.NeedsYou != 3 {
		t.Fatalf("counts %+v after a snooze past now, want 1 ask waiting and 3 in all", counts)
	}
}

func TestAPageAnswersTheTreeOfARepeatedTextOnce(t *testing.T) {
	t.Parallel()
	s := seedInbox(t)
	question := "Which way, " + alice + "?"
	if err := texttrees.For(s.db).Store(t.Context(), pmdoc.DisplayLatest, question); err != nil {
		t.Fatal(err)
	}
	r := request(t, alice, inbox.WaitingOnMe, inbox.StateInbox)
	r.Trees, r.Schema = true, pmdoc.ServedSchema()
	trees := 0
	for _, record := range read(t, s.db.Pool, r).Trees {
		var held []byte
		if err := record.Scan(&held, nil, nil); err != nil {
			t.Fatal(err)
		}
		if sum := pmdoc.TextSum(question); bytes.Equal(held, sum[:]) {
			trees++
		}
	}
	if trees != 1 {
		t.Fatalf("a page with two asks of one question answers %d trees of it, want one", trees)
	}
}

// TestCountReadJoinsNoEntryColumns: the counts alone are plain counts: neither half's statement
// plans an entry, a table only an entry draws, or the thread and agent rows the entries rest on.
// comment_deliveries is read only under the alias delivered of inboxsql.MyAgentRootFilter, whose
// second scan in one plan is delivered_1, since
// an Agent count, as an Agent row, leaves out a command the session took as a turn; an entry reads
// its delivery attempts unaliased (inboxsql.CommentSideTables).
func TestCountReadJoinsNoEntryColumns(t *testing.T) {
	t.Parallel()
	s := seedInbox(t)
	r := request(t, alice, inbox.WaitingOnMe, inbox.StateInbox)
	r.CountsOnly, r.Trees = true, true
	counting := &statements{}
	read(t, storetest.Traced(t, s.db.Pool, counting, nil), r)
	halves := map[string]bool{}
	for at, statement := range counting.since(0) {
		if !strings.HasPrefix(statement, "with recursive") {
			continue
		}
		if halves[statement] {
			t.Fatalf("the count read sent the statement of one half twice:\n%s", statement)
		}
		halves[statement] = true
		rows, err := s.db.Pool.Query(t.Context(), "explain "+statement, counting.argsOf(at)...)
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
		for _, read := range []string{"text_trees", "priority_members", "artifact_reviews", "ask_followers",
			"ask_blocks", "CTE entries", "CTE thread_rows", "CTE agent_rows", "CTE paged"} {
			if strings.Contains(plan.String(), read) {
				t.Fatalf("a half's count statement reads %s, which only an entry draws:\n%s\n%s", read, plan.String(), statement)
			}
		}
		for _, scan := range deliveriesScan.FindAllStringSubmatch(plan.String(), -1) {
			if scan[1] != "delivered" && scan[1] != "delivered_1" {
				t.Fatalf("a half's count statement reads comment_deliveries as %q, where only the Agent root test's delivered may read it:\n%s\n%s",
					scan[1], plan.String(), statement)
			}
		}
	}
	if len(halves) != 2 {
		t.Fatalf("the count read sent %d count statements, want one for each half", len(halves))
	}
}

var deliveriesScan = regexp.MustCompile(`\bcomment_deliveries\b(?: (\w+))?`)

// TestReadClosedIssueAsk: an open ask on a closed issue is no ask row and in no ask count, and
// its thread is a thread row for the reader, who wrote in it.
func TestReadClosedIssueAsk(t *testing.T) {
	t.Parallel()
	s := seedInbox(t)
	closing := issueKey(t, s.handler, "Closing")
	ask := idOf(created(t, send(t, s.handler, http.MethodPost, "/api/v1/issues/"+closing+"/asks", map[string]any{
		"question": "Still?", "asked_of": alice, "actor": sessionActor,
	}, "")))
	created(t, send(t, s.handler, http.MethodPost, "/api/v1/issues/"+closing+"/comments", map[string]any{"body": "Thinking.", "ask_id": ask}, alice))
	created(t, send(t, s.handler, http.MethodPost, "/api/v1/issues/"+closing+"/comments", map[string]any{"body": "Any news?", "ask_id": ask}, bob))
	exec(t, s.db, `update issues set closed_at = now() where key = $1`, closing)
	page := read(t, s.db.Pool, request(t, alice, inbox.WaitingOnMe, inbox.StateInbox))
	if len(page.Asks) != 2 || page.Counts.AsksWaiting != 2 {
		t.Fatalf("an open ask on a closed issue: %d ask rows, %d waiting; want 2 and 2", len(page.Asks), page.Counts.AsksWaiting)
	}
	if !holdsThread(page, ask) {
		t.Fatalf("the closed issue's ask %s is no thread row of the reader who wrote in it: %+v", ask, page.Threads)
	}
}

// TestReadKeepsAnsweredOutAndRepliedIn: an ask the reader answered leaves their asks, their ask
// count and their Inbox's threads (R19); a thread of an ask waiting on someone else, which the
// reader replied in and somebody wrote in after, is one of their thread rows (R4).
func TestReadKeepsAnsweredOutAndRepliedIn(t *testing.T) {
	t.Parallel()
	s := seedInbox(t)
	if response := send(t, s.handler, http.MethodPost, "/api/v1/asks/"+s.mine[0]+"/answer", map[string]any{"text": "Left.", "expected_edited_at": nil}, alice); response.Code != http.StatusOK {
		t.Fatalf("answer: status=%d body=%s", response.Code, response.Body.String())
	}
	created(t, send(t, s.handler, http.MethodPost, "/api/v1/issues/"+s.issue+"/comments", map[string]any{"body": "Bob knows.", "ask_id": s.others[0]}, alice))
	created(t, send(t, s.handler, http.MethodPost, "/api/v1/issues/"+s.issue+"/comments", map[string]any{"body": "I do.", "ask_id": s.others[0]}, bob))
	page := read(t, s.db.Pool, request(t, alice, inbox.WaitingOnMe, inbox.StateInbox))
	if len(page.Asks) != 1 || page.Asks[0].ID != s.mine[1] || page.Counts.AsksWaiting != 1 {
		t.Fatalf("after an answer: asks %+v, %d waiting; want %s alone", page.Asks, page.Counts.AsksWaiting, s.mine[1])
	}
	if holdsThread(page, s.mine[0]) {
		t.Fatalf("the reader's own answer left the ask's thread %s in their Inbox", s.mine[0])
	}
	if !holdsThread(page, s.others[0]) {
		t.Fatalf("the thread of ask %s, which the reader replied in, is no thread row: %+v", s.others[0], page.Threads)
	}
}

// TestReadFollowsAHandOn: an ask the reader hands on to bob leaves the reader's asks and is
// bob's.
func TestReadFollowsAHandOn(t *testing.T) {
	t.Parallel()
	s := seedInbox(t)
	if response := send(t, s.handler, http.MethodPut, "/api/v1/asks/"+s.mine[0]+"/asked-of", map[string]any{"asked_of": bob}, alice); response.Code != http.StatusOK {
		t.Fatalf("hand on: status=%d body=%s", response.Code, response.Body.String())
	}
	mine := read(t, s.db.Pool, request(t, alice, inbox.WaitingOnMe, inbox.StateInbox))
	if len(mine.Asks) != 1 || mine.Asks[0].ID != s.mine[1] || mine.Counts.AsksWaiting != 1 {
		t.Fatalf("the reader's asks after a hand-on: %+v, %d waiting; want %s alone", mine.Asks, mine.Counts.AsksWaiting, s.mine[1])
	}
	bobs := read(t, s.db.Pool, request(t, bob, inbox.WaitingOnMe, inbox.StateInbox))
	if len(bobs.Asks) != 2 || bobs.Counts.AsksWaiting != 2 {
		t.Fatalf("bob's asks after a hand-on: %+v, %d waiting; want 2", bobs.Asks, bobs.Counts.AsksWaiting)
	}
}

// TestReadPriorityRank: each ask row carries the highest-ranked live priority its issue advances,
// its own or inherited from a parent, and none where it advances none.
func TestReadPriorityRank(t *testing.T) {
	t.Parallel()
	s := seedInbox(t)
	for _, priority := range []string{"first", "second"} {
		created(t, send(t, s.handler, http.MethodPost, "/api/v2/priorities", map[string]any{"id": priority, "title": "The " + priority}, alice))
	}
	issue := func(title string, fields map[string]any) string {
		fields["project"], fields["title"] = "CORE", title
		key, _ := created(t, send(t, s.handler, http.MethodPost, "/api/v1/issues", fields, alice))["key"].(string)
		return key
	}
	both := issue("Both", map[string]any{"advances": []string{"second", "first"}})
	second := issue("Second", map[string]any{"advances": []string{"second"}})
	inherited := issue("Inherited", map[string]any{"parent": both})
	want := map[string]string{}
	for key, rank := range map[string]string{both: "first", second: "second", inherited: "first", s.issue: ""} {
		if key != s.issue {
			want[idOf(created(t, send(t, s.handler, http.MethodPost, "/api/v1/issues/"+key+"/asks", map[string]any{
				"question": "Ranked?", "asked_of": alice, "actor": sessionActor,
			}, "")))] = rank
		}
	}
	want[s.mine[0]], want[s.mine[1]] = "", ""
	page := read(t, s.db.Pool, request(t, alice, inbox.WaitingOnMe, inbox.StateInbox))
	if len(page.Asks) != len(want) {
		t.Fatalf("%d ask rows, want %d", len(page.Asks), len(want))
	}
	for _, row := range page.Asks {
		id, err := textAt(row.Row, -4)
		if err != nil {
			t.Fatal(err)
		}
		got := ""
		if id != nil {
			got = *id
		}
		if got != want[row.ID] {
			t.Fatalf("ask %s carries the priority %q, want %q", row.ID, got, want[row.ID])
		}
	}
}

// TestReadPriorityRankOfAViewer: a priority that an issue inherits from a parent the viewer does not
// see, or through one, ranks no row for that viewer, and one that the issue advances itself or inherits
// through parents the viewer sees does. The same holds where the rows of priority_members that a row
// policy would leave out of the viewer's reads are not there.
func TestReadPriorityRankOfAViewer(t *testing.T) {
	t.Parallel()
	s := seedInbox(t)
	created(t, send(t, s.handler, http.MethodPost, "/api/v1/projects", map[string]any{"key": "SECRET", "name": "Secret"}, alice))
	for _, priority := range []string{"first", "second"} {
		created(t, send(t, s.handler, http.MethodPost, "/api/v2/priorities", map[string]any{"id": priority, "title": "The " + priority}, alice))
	}
	issue := func(project, parent string, advances ...string) string {
		fields := map[string]any{"project": project, "title": "Ranked", "force": true}
		if parent != "" {
			fields["parent"] = parent
		}
		if advances != nil {
			fields["advances"] = advances
		}
		key, _ := created(t, send(t, s.handler, http.MethodPost, "/api/v1/issues", fields, alice))["key"].(string)
		return key
	}
	seen, hidden := issue("CORE", "", "first"), issue("SECRET", "", "first")
	between := issue("SECRET", seen)
	type ranks struct{ outside, inside string }
	want, threads := map[string]ranks{}, map[string]ranks{}
	for key, rank := range map[string]ranks{
		issue("CORE", hidden, "second"):              {"second", "first"},
		issue("CORE", issue("CORE", seen)):           {"first", "first"},
		issue("CORE", hidden):                        {"", "first"},
		issue("CORE", between):                       {"", "first"},
		issue("CORE", issue("CORE", hidden)):         {"", "first"},
		issue("CORE", issue("SECRET", ""), "second"): {"second", "second"},
	} {
		want[idOf(created(t, send(t, s.handler, http.MethodPost, "/api/v1/issues/"+key+"/asks", map[string]any{
			"question": "Ranked?", "asked_of": alice, "actor": sessionActor,
		}, "")))] = rank
		thread := idOf(created(t, send(t, s.handler, http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]any{"body": "Ranked?"}, alice)))
		created(t, send(t, s.handler, http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]any{"body": "Ranked.", "reply_to": thread}, bob))
		threads[thread] = rank
	}
	want[s.mine[0]], want[s.mine[1]] = ranks{}, ranks{}
	threads[s.unread], threads[s.read] = ranks{}, ranks{}
	makeSecretPrivate(t, s.db)
	for _, reader := range []struct {
		name            string
		inside, without bool
	}{
		{"who sees SECRET", true, false},
		{"who does not see SECRET", false, false},
		{"who does not see SECRET, without the rows of its issues", false, true},
	} {
		r := request(t, alice, inbox.WaitingOnMe, inbox.StateInbox)
		if !reader.inside {
			r.Credential = aliceCredential(t, "CORE")
		}
		if reader.without {
			exec(t, s.db, `delete from priority_members where project_key = 'SECRET'`)
		}
		page := read(t, s.db.Pool, r)
		if len(page.Asks) != len(want) || len(page.Threads) != len(threads) {
			t.Fatalf("a viewer %s has %d asks and %d threads, want %d and %d", reader.name, len(page.Asks), len(page.Threads), len(want), len(threads))
		}
		carries := func(what string, record inbox.Record, at int, rank ranks) {
			t.Helper()
			id, err := textAt(record, at)
			if err != nil {
				t.Fatal(err)
			}
			got, wanted := "", rank.outside
			if id != nil {
				got = *id
			}
			if reader.inside {
				wanted = rank.inside
			}
			if got != wanted {
				t.Errorf("a viewer %s: %s carries the priority %q, want %q", reader.name, what, got, wanted)
			}
		}
		for _, row := range page.Asks {
			carries("ask "+row.ID, row.Row, -4, want[row.ID])
		}
		for _, row := range page.Threads {
			carries("thread "+row.ThreadID, row.Rank, 1, threads[row.ThreadID])
		}
	}
}

// TestReadApprovalGate: an approval request on a gated issue is an ask row of type approval, and
// the statement reads its issue's gate: the issue's documents and the open request on them.
func TestReadApprovalGate(t *testing.T) {
	t.Parallel()
	s := seedInbox(t)
	issue := created(t, send(t, s.handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "CORE", "title": "Gated", "spec": "The spec.\n", "assignee": alice,
	}, alice))
	key, _ := issue["key"].(string)
	document, _ := issue["primary_artifact_id"].(string)
	requested := send(t, s.handler, http.MethodPost, "/api/v1/artifacts/"+document+"/approval-requests", map[string]any{"actor": sessionActor}, "")
	if requested.Code != http.StatusCreated {
		t.Fatalf("request approval: status=%d body=%s", requested.Code, requested.Body.String())
	}
	page := read(t, s.db.Pool, request(t, alice, inbox.WaitingOnMe, inbox.StateInbox))
	approval := ""
	for _, entry := range page.Entries {
		if entry.Kind == inbox.KindAsk && entry.Type == inbox.TypeApproval {
			approval = page.Asks[entry.Index].ID
		}
	}
	if approval == "" {
		t.Fatalf("no ask entry of type approval: %+v", page.Entries)
	}
	if !keyedBy(t, page.Gates.Versions, 0, key) || !keyedBy(t, page.Gates.Versions, 2, document) {
		t.Fatalf("the gate's documents name no row of issue %s and document %s", key, document)
	}
	if !keyedBy(t, page.Gates.Requests, 0, approval) {
		t.Fatalf("the gate's open requests hold no row of the approval request %s", approval)
	}
}

func citeAsk(t *testing.T, s seeded, ask string) {
	t.Helper()
	created(t, send(t, s.handler, http.MethodPost, "/api/v1/issues/"+s.issue+"/comments", map[string]any{
		"body": "Waiting on dispatch://" + s.issue + "/ask/" + ask + ".",
	}, alice))
}

func TestReadTakesAnExactStoredCountWithoutReadingTheAsksLinks(t *testing.T) {
	t.Parallel()
	s := seedInbox(t)
	for _, ask := range s.mine {
		citeAsk(t, s, ask)
	}
	worker := &refs.KeptCounts{Pool: s.db.Pool}
	for worked := true; worked; {
		var err error
		if worked, err = worker.Pass(t.Context()); err != nil {
			t.Fatalf("a worker's unit: %v", err)
		}
	}
	recorded := &statements{}
	read(t, storetest.Traced(t, s.db.Pool, recorded, nil), request(t, alice, inbox.WaitingOnMe, inbox.StateInbox))
	at := slices.IndexFunc(recorded.since(0), func(statement string) bool { return strings.Contains(statement, "page_asks") })
	if at < 0 {
		t.Fatal("the read sent no statement over its page's asks")
	}
	asks := explaintest.Statement{SQL: recorded.since(0)[at], Args: recorded.argsOf(at)}
	linksRead := func(mode string) (rows float64, scans []explaintest.ScanRead) {
		for _, scan := range explaintest.ScanReads(t, explaintest.ExplainBuffered(t, t.Context(), s.db.Pool, asks, mode, "json")) {
			switch scan.Relation {
			case "refs", "block_refs", "ask_block_refs", "comment_block_refs":
				rows, scans = rows+scan.RowsRead, append(scans, scan)
			}
		}
		return rows, scans
	}
	for _, mode := range explaintest.PlanCacheModes {
		if rows, scans := linksRead(mode); rows > 0 {
			t.Fatalf("under %s, with every count of the page stored, the read reads %.0f rows of links: %v", mode, rows, scans)
		}
	}
	if err := storetest.RunScript(t.Context(), s.db.Pool, `begin; set local dispatch.backlink_counts_worker = 'on'; delete from backlink_counts; commit`); err != nil {
		t.Fatalf("take the stored counts away: %v", err)
	}
	for _, mode := range explaintest.PlanCacheModes {
		if rows, _ := linksRead(mode); rows == 0 {
			t.Fatalf("under %s, with no count stored, the read reads no row of links: the check above shows nothing", mode)
		}
	}
}

// TestReadAtACut: a read at a cut answers the asks open at the cut and their count, no thread and
// no agent conversation, and names what it leaves out.
func TestReadAtACut(t *testing.T) {
	t.Parallel()
	s := seedInbox(t)
	citeAsk(t, s, s.mine[1])
	if response := send(t, s.handler, http.MethodPatch, "/api/v1/issues/"+s.issue, map[string]any{"labels": []string{"Before"}}, alice); response.Code != http.StatusOK {
		t.Fatalf("label the issue before the cut: status=%d body=%s", response.Code, response.Body.String())
	}
	var at time.Time
	if err := s.db.Pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&at); err != nil {
		t.Fatal(err)
	}
	// The answer and the new ask must come after the cut: wait for the database's clock, which
	// stamps them, to read past it.
	testwait.Until(t, "the database clock to read past the cut", func() (time.Time, bool) {
		var now time.Time
		if err := s.db.Pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&now); err != nil {
			t.Fatal(err)
		}
		return now, now.After(at)
	})
	if response := send(t, s.handler, http.MethodPost, "/api/v1/asks/"+s.mine[0]+"/answer", map[string]any{"text": "Later.", "expected_edited_at": nil}, alice); response.Code != http.StatusOK {
		t.Fatalf("answer: status=%d body=%s", response.Code, response.Body.String())
	}
	later := idOf(created(t, send(t, s.handler, http.MethodPost, "/api/v1/issues/"+s.issue+"/asks", map[string]any{
		"question": "After the cut?", "asked_of": alice, "actor": sessionActor,
	}, "")))
	if response := send(t, s.handler, http.MethodPatch, "/api/v1/issues/"+s.issue, map[string]any{"labels": []string{"After"}}, alice); response.Code != http.StatusOK {
		t.Fatalf("label the issue after the cut: status=%d body=%s", response.Code, response.Body.String())
	}
	ctx := asof.WithCut(t.Context(), asof.CutAt(at))
	r := request(t, alice, inbox.WaitingOnMe, inbox.StateInbox)
	r.Credential = aliceCredential(t)
	page, err := inbox.Read(ctx, s.db.Pool, r)
	if err != nil {
		t.Fatalf("read at the cut: %v", err)
	}
	ids := map[string]bool{}
	for _, row := range page.Asks {
		ids[row.ID] = true
		if row.Backlinks.Held() {
			t.Fatalf("at the cut: the read answers a reference count of ask %s; want none", row.ID)
		}
	}
	if len(page.Asks) != 2 || !ids[s.mine[0]] || !ids[s.mine[1]] || ids[later] || page.Counts.AsksWaiting != 2 {
		t.Fatalf("at the cut: asks %v, %d waiting; want %s and %s", ids, page.Counts.AsksWaiting, s.mine[0], s.mine[1])
	}
	if len(page.Threads) != 0 || len(page.Agents) != 0 || page.Counts.ThreadsUnread != 0 {
		t.Fatalf("at the cut: %d threads, %d agents, %d unread; want none", len(page.Threads), len(page.Agents), page.Counts.ThreadsUnread)
	}
	if strings.Join(page.Absent, ",") != strings.Join(inbox.AbsentAtACut, ",") || !page.AsOf.Equal(asof.CutAt(at).Time()) {
		t.Fatalf("at the cut: absent %v as of %s; want %v as of the cut", page.Absent, page.AsOf, inbox.AbsentAtACut)
	}
	if got := pageLabels(t, page); !reflect.DeepEqual(got, map[string][]string{s.issue: {"Before"}}) {
		t.Fatalf("at the cut: labels %v; want the issue's labels then, Before", got)
	}
	present := read(t, s.db.Pool, r)
	if len(present.Asks) != 2 || present.Absent != nil {
		t.Fatalf("at the present: %d asks, absent %v; want 2 and none", len(present.Asks), present.Absent)
	}
	if !slices.ContainsFunc(present.Asks, func(row inbox.AskRow) bool { return row.ID == s.mine[1] && row.Backlinks.Held() }) {
		t.Fatalf("at the present: the read answers no reference count of ask %s, which a comment cites", s.mine[1])
	}
	if got := pageLabels(t, present); !reflect.DeepEqual(got, map[string][]string{s.issue: {"After"}}) {
		t.Fatalf("at the present: labels %v; want the issue's labels now, After", got)
	}
	countRequest := r
	countRequest.CountsOnly = true
	counted, err := inbox.Read(ctx, s.db.Pool, countRequest)
	if err != nil {
		t.Fatalf("count at the cut: %v", err)
	}
	if len(counted.Asks) != 0 || counted.Counts.AsksWaiting != 2 {
		t.Fatalf("count at the cut: %d ask rows, %d waiting; want 0 rows and 2 waiting", len(counted.Asks), counted.Counts.AsksWaiting)
	}
	// Reuse the same credential and cut. Old ask rows are still there, but the project is
	// private now and the token does not list it.
	exec(t, s.db, `update projects set visibility = 'private', owner = $1 where key = 'CORE'`, alice)
	for _, countsOnly := range []bool{false, true} {
		r.CountsOnly = countsOnly
		hidden, err := inbox.Read(ctx, s.db.Pool, r)
		if err != nil {
			t.Fatalf("read at the cut after CORE became private: %v", err)
		}
		if len(hidden.Asks) != 0 || hidden.Counts.AsksWaiting != 0 {
			t.Fatalf("counts only %t: historical read returned %d asks and counted %d now-private asks", countsOnly, len(hidden.Asks), hidden.Counts.AsksWaiting)
		}
	}
}

func idOf(body map[string]any) string {
	if ask, nested := body["ask"].(map[string]any); nested {
		body = ask
	}
	id, _ := body["id"].(string)
	return id
}

func holdsThread(page inbox.Page, id string) bool {
	for _, row := range page.Threads {
		if row.ThreadID == id {
			return true
		}
	}
	return false
}

// keyedBy says whether one of records holds want in its field at.
func keyedBy(t *testing.T, records []inbox.Record, at int, want string) bool {
	t.Helper()
	for _, record := range records {
		got, err := textAt(record, at)
		if err != nil {
			t.Fatal(err)
		}
		if got != nil && *got == want {
			return true
		}
	}
	return false
}

const mostPostgresColumns = 1664

func textAt(record inbox.Record, at int) (*string, error) {
	fields := []any{}
	for err := record.Scan(fields...); err != nil; err = record.Scan(fields...) {
		if len(fields) == mostPostgresColumns {
			return nil, err
		}
		fields = append(fields, nil)
	}
	if at < 0 {
		at += len(fields)
	}
	if at < 0 || at >= len(fields) {
		return nil, fmt.Errorf("a record of %d fields has no field %d", len(fields), at)
	}
	var value pgtype.Text
	fields[at] = &value
	if err := record.Scan(fields...); err != nil || !value.Valid {
		return nil, err
	}
	return &value.String, nil
}

// serveDispatch is Dispatch's API on db, as a deployment registers it, for alice, bob and the
// shared agent token.
func serveDispatch(t *testing.T, db *store.Store) http.Handler {
	t.Helper()
	people := peoplestore.NewPgPeopleStore(db.Pool, auth.SingleSigningKey("inbox-tests"), nil)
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
