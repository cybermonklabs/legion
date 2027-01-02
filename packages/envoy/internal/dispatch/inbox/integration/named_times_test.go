package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/threads"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

const (
	carol = "carol@example.com"

	commentTime = `select created_at from comments where id = $1::uuid`
	askTime     = `select created_at from asks where id = $1::uuid`
	messageTime = `select created_at from messages where id = $1::uuid`
	answerTime  = `select (answer->>'at')::timestamptz from ask_answers where ask_id = $1::uuid`

	olderReleasesRow = `
		insert into user_threads (login, thread_id, kind, project_key, issue_key, read_through, replied_at, last_reply_id)
		values ($1, $2::uuid, $3, 'CORE', $4, $5::timestamptz - interval '1 microsecond', $5::timestamptz, nullif($6, '')::uuid)
		on conflict (login, thread_id) do nothing`
)

type namedRow struct {
	ReadThrough, RepliedAt, LastReply string
	Version                           int64
}

func rowOf(t *testing.T, q store.Queryer, login, thread string) namedRow {
	t.Helper()
	var row namedRow
	if err := q.QueryRow(t.Context(), `
		select read_through::text, coalesce(replied_at::text, ''), coalesce(last_reply_id::text, ''), version
		from user_threads where login = $1 and thread_id = $2::uuid`, login, thread,
	).Scan(&row.ReadThrough, &row.RepliedAt, &row.LastReply, &row.Version); err != nil {
		t.Fatalf("read the row of %s in thread %s: %v", login, thread, err)
	}
	return row
}

func timeOf(t *testing.T, q store.Queryer, timeSQL, item string) (at, before string) {
	t.Helper()
	if err := q.QueryRow(t.Context(), `select at::text, (at - interval '1 microsecond')::text from (`+timeSQL+`) item (at)`, item).Scan(&at, &before); err != nil {
		t.Fatalf("read the time of %s: %v", item, err)
	}
	return at, before
}

func words(people ...string) string {
	text := "Please look"
	for _, login := range people {
		text += ", [@Reader](dispatch://person/" + login + ")"
	}
	return text + "."
}

type namingServer struct {
	db      *store.Store
	handler http.Handler
	issue   string
}

func newNamingServer(t *testing.T) namingServer {
	t.Helper()
	db := storetest.Open(t)
	s := namingServer{db: db, handler: serveDispatch(t, db)}
	if known := send(t, s.handler, http.MethodGet, "/api/v1/whoami", nil, carol); known.Code != http.StatusOK {
		t.Fatalf("carol's first request: status=%d body=%s", known.Code, known.Body.String())
	}
	created(t, send(t, s.handler, http.MethodPost, "/api/v1/projects", map[string]any{"key": "CORE", "name": "Core"}, alice))
	s.issue = issueKey(t, s.handler, "Names")
	return s
}

func (s namingServer) post(t *testing.T, kind string, body map[string]any) string {
	t.Helper()
	return idOf(created(t, send(t, s.handler, http.MethodPost, "/api/v1/issues/"+s.issue+"/"+kind, body, alice)))
}

func (s namingServer) ask(t *testing.T, question string) string {
	t.Helper()
	return s.post(t, "asks", map[string]any{"question": question, "asked_of": alice})
}

func (s namingServer) answer(t *testing.T, ask, text string) {
	t.Helper()
	var held struct {
		Ask struct {
			EditedAt *string `json:"edited_at"`
			Answer   *struct {
				At string `json:"at"`
			} `json:"answer"`
		} `json:"ask"`
	}
	shown := send(t, s.handler, http.MethodGet, "/api/v1/asks/"+ask, nil, alice)
	if err := json.Unmarshal(shown.Body.Bytes(), &held); err != nil || shown.Code != http.StatusOK {
		t.Fatalf("read ask %s: status=%d err=%v body=%s", ask, shown.Code, err, shown.Body.String())
	}
	body := map[string]any{"text": text, "expected_edited_at": held.Ask.EditedAt}
	if held.Ask.Answer != nil {
		body["expected_answer_at"] = held.Ask.Answer.At
	}
	if answered := send(t, s.handler, http.MethodPost, "/api/v1/asks/"+ask+"/answer", body, alice); answered.Code != http.StatusOK {
		t.Fatalf("answer ask %s: status=%d body=%s", ask, answered.Code, answered.Body.String())
	}
}

// answerAgain gives a question a later answer with its facts. Every release names the people of an
// answer before it writes those, and they give the people its time.
func answerAgain(t *testing.T, q facts.Execer, ask string) {
	t.Helper()
	facts.Settle(t, q, ask, "answered", map[string]any{
		"user": alice, "selected": []string{}, "text": "Another way.", "at": time.Now().UTC().Format(time.RFC3339Nano),
	}, nil)
}

// TestANamedPersonsRowTakesItsTimeFromTheItem: whatever the statement that names a person sends, the
// person's row has the time that the item is stored with, and the writer's own row keeps its read mark.
func TestANamedPersonsRowTakesItsTimeFromTheItem(t *testing.T) {
	t.Parallel()
	s := newNamingServer(t)
	for _, test := range []struct {
		name, person, kind, timeSQL string
		write                       func(t *testing.T) (thread, lastReply string)
	}{
		{"a comment", bob, "comment", commentTime, func(t *testing.T) (string, string) {
			comment := s.post(t, "comments", map[string]any{"body": words(bob)})
			return comment, comment
		}},
		{"a comment on a question", bob, "ask", commentTime, func(t *testing.T) (string, string) {
			ask := s.ask(t, "Which way?")
			return ask, s.post(t, "comments", map[string]any{"body": words(bob), "ask_id": ask})
		}},
		{"a question", bob, "ask", askTime, func(t *testing.T) (string, string) {
			return s.ask(t, words(bob)), ""
		}},
		{"a message", bob, "message", messageTime, func(t *testing.T) (string, string) {
			message := s.post(t, "messages", map[string]any{"body": words(bob)})
			return message, message
		}},
		{"an answer", bob, "ask", answerTime, func(t *testing.T) (string, string) {
			ask := s.ask(t, "Which way?")
			s.answer(t, ask, words(bob))
			return ask, ask
		}},
		{"a changed answer that names one more person", carol, "ask", answerTime, func(t *testing.T) (string, string) {
			ask := s.ask(t, "Which way?")
			s.answer(t, ask, words(bob))
			s.answer(t, ask, words(bob, carol))
			return ask, ask
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			thread, lastReply := test.write(t)
			item := lastReply
			if item == "" {
				item = thread
			}
			at, before := timeOf(t, s.db.Pool, test.timeSQL, item)
			want := namedRow{ReadThrough: before, RepliedAt: at, LastReply: lastReply}
			if got := rowOf(t, s.db.Pool, test.person, thread); got != want {
				t.Errorf("the server's own row is %+v, want %+v", got, want)
			}
			if got, own := rowOf(t, s.db.Pool, alice, thread), (namedRow{ReadThrough: at}); got != own {
				t.Errorf("the writer's own row is %+v, want %+v", got, own)
			}
			for _, wrong := range []string{"2020-02-02T02:02:02Z", "2040-04-04T04:04:04Z"} {
				exec(t, s.db, `delete from user_threads where login = $1 and thread_id = $2::uuid`, test.person, thread)
				exec(t, s.db, olderReleasesRow, test.person, thread, test.kind, s.issue, wrong, lastReply)
				if test.timeSQL == answerTime {
					answerAgain(t, s.db.Pool, thread)
					want.RepliedAt, want.ReadThrough = timeOf(t, s.db.Pool, test.timeSQL, item)
				}
				if got := rowOf(t, s.db.Pool, test.person, thread); got != want {
					t.Errorf("after the older release sent %s the row is %+v, want %+v", wrong, got, want)
				}
			}
		})
	}
}

// TestASecondMentionLeavesTheReadMark: a person whom a second comment of the thread names again keeps
// the row of the first one, so both comments stay unread.
func TestASecondMentionLeavesTheReadMark(t *testing.T) {
	t.Parallel()
	s := newNamingServer(t)
	first := s.post(t, "comments", map[string]any{"body": words(bob)})
	second := s.post(t, "comments", map[string]any{"body": words(bob), "reply_to": first})
	_, before := timeOf(t, s.db.Pool, commentTime, first)
	at, _ := timeOf(t, s.db.Pool, commentTime, second)
	want := namedRow{ReadThrough: before, RepliedAt: at, LastReply: second, Version: 1}
	if got := rowOf(t, s.db.Pool, bob, first); got != want {
		t.Errorf("the row is %+v, want %+v", got, want)
	}
}

// TestARowWithAReadMarkOfItsOwnKeepsItsTimes: a row that says how far its person has read, as a seed
// writes it, is stored as it is.
func TestARowWithAReadMarkOfItsOwnKeepsItsTimes(t *testing.T) {
	t.Parallel()
	s := newNamingServer(t)
	comment := s.post(t, "comments", map[string]any{"body": "Nobody is named."})
	for _, read := range []string{"-1 hour", "0", "1 minute"} {
		exec(t, s.db, `delete from user_threads where login = $1`, bob)
		var want namedRow
		if err := s.db.Pool.QueryRow(t.Context(), `
			with planted as (select now() - interval '1 day' as at), stored as (
				insert into user_threads (login, thread_id, kind, project_key, issue_key, read_through, replied_at, last_reply_id)
				select $1, $2::uuid, 'comment', 'CORE', $3, at + $4::interval, at, $2::uuid from planted
			)
			select (at + $4::interval)::text, at::text, $2 from planted`, bob, comment, s.issue, read,
		).Scan(&want.ReadThrough, &want.RepliedAt, &want.LastReply); err != nil {
			t.Fatal(err)
		}
		if got := rowOf(t, s.db.Pool, bob, comment); got != want {
			t.Errorf("a row read to %s after its reply is %+v, want %+v", read, got, want)
		}
	}
}

// TestARowWithoutAReadMarkTakesNoTimes: a snooze alone gives its person no part in the thread.
func TestARowWithoutAReadMarkTakesNoTimes(t *testing.T) {
	t.Parallel()
	s := newNamingServer(t)
	comment := s.post(t, "comments", map[string]any{"body": "Nobody is named."})
	storetest.LetThreadRowsLackAPart(t, s.db)
	exec(t, s.db, `insert into user_threads (login, thread_id, kind, project_key, issue_key) values ($1, $2::uuid, 'comment', 'CORE', $3)`, bob, comment, s.issue)
	var timed int
	if err := s.db.Pool.QueryRow(t.Context(), `select num_nonnulls(read_through, replied_at) from user_threads where login = $1`, bob).Scan(&timed); err != nil || timed != 0 {
		t.Errorf("a row stored without a read mark holds %d times (%v), want none", timed, err)
	}
}

// TestANamedPersonsRowFindsAnItemThatARowRuleHides: the request role stores the row of a named person
// also where a row rule shows it neither the item's node nor the question.
func TestANamedPersonsRowFindsAnItemThatARowRuleHides(t *testing.T) {
	t.Parallel()
	s := newNamingServer(t)
	created(t, send(t, s.handler, http.MethodPost, "/api/v1/projects", map[string]any{"key": "SECRET", "name": "Secret"}, alice))
	secret := created(t, send(t, s.handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": "SECRET", "title": "Hidden"}, alice))
	s.issue, _ = secret["key"].(string)
	exec(t, s.db, `update projects set visibility = 'private', owner = $1 where key = 'SECRET'`, alice)
	exec(t, s.db, `insert into project_access (project_key, principal_kind, principal, added_by)
		values ('SECRET', 'person', $1, '{"kind":"user","id":"alice@example.com"}')`, bob)
	comment := s.post(t, "comments", map[string]any{"body": words(bob)})
	ask := s.ask(t, "Which way?")
	s.answer(t, ask, words(bob))
	for _, test := range []struct{ name, kind, item, timeSQL string }{
		{"a comment", "comment", comment, commentTime},
		{"an answer", "ask", ask, answerTime},
	} {
		t.Run(test.name, func(t *testing.T) {
			at, before := timeOf(t, s.db.Pool, test.timeSQL, test.item)
			want := namedRow{ReadThrough: before, RepliedAt: at, LastReply: test.item}
			if got := rowOf(t, s.db.Pool, bob, test.item); got != want {
				t.Errorf("the server's own login stored %+v, want %+v", got, want)
			}
			tx, err := s.db.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
			for _, statement := range []string{
				`delete from user_threads where login = '` + bob + `'`,
				`alter table graph_nodes enable row level security`,
				`create policy hides_every_question on asks as restrictive to dispatch_app using (false)`,
				`select set_config('dispatch.viewer_sees', 'SECRET', true), set_config('dispatch.viewer_open', 'true', true)`,
				`set local role dispatch_app`,
			} {
				if _, err := tx.Exec(t.Context(), statement); err != nil {
					t.Fatalf("%s: %v", statement, err)
				}
			}
			var shown int
			if err := tx.QueryRow(t.Context(), `select (select count(*) from graph_nodes) + (select count(*) from asks)`).Scan(&shown); err != nil || shown != 0 {
				t.Fatalf("the request role sees %d nodes and questions (%v), so no row rule hides them", shown, err)
			}
			if err := store.RunWrite(t.Context(), tx, func(b *store.WriteBatch) error {
				threads.Record(b, threads.Write{
					ThreadID: test.item, Kind: test.kind, ItemKind: test.kind, IssueKey: &s.issue, ID: test.item,
					Author: model.Actor{Kind: "user", ID: alice},
				}, []string{bob}, nil, func([]string, *string) error { return nil })
				return nil
			}); err != nil {
				t.Fatalf("name bob as the request role: %v", err)
			}
			if test.timeSQL == answerTime {
				if _, err := tx.Exec(t.Context(), `reset role`); err != nil {
					t.Fatal(err)
				}
				answerAgain(t, tx, test.item)
				want.RepliedAt, want.ReadThrough = timeOf(t, tx, test.timeSQL, test.item)
			}
			if got := rowOf(t, tx, bob, test.item); got != want {
				t.Errorf("the request role stored %+v, want %+v", got, want)
			}
		})
	}
}

// TestANamedPersonsRowWithoutItsItemIsRefused: no time is made up for an item that is not stored.
func TestANamedPersonsRowWithoutItsItemIsRefused(t *testing.T) {
	t.Parallel()
	s := newNamingServer(t)
	for _, kind := range []string{"ask", "comment", "message"} {
		_, err := s.db.Pool.Exec(t.Context(), `
			insert into user_threads (login, thread_id, kind, project_key, issue_key, read_through, replied_at, last_reply_id)
			select $1, id, $2, 'CORE', $3, '-infinity', '-infinity', id from gen_random_uuid() id`, bob, kind, s.issue)
		if !store.ReadSQLState(err).Is(pgerrcode.ObjectNotInPrerequisiteState) {
			t.Errorf("a row of a %s that is not stored: %v, want SQLSTATE %s", kind, err, pgerrcode.ObjectNotInPrerequisiteState)
		}
	}
}
