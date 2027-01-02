package onesource_test

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/loadtest/onesource"
	"github.com/sjawhar/envoy/loadtest/signin"
)

const (
	keptComment  = "00000000-0000-4000-8000-0000000000c1"
	otherComment = "00000000-0000-4000-8000-0000000000c2"
	keptAsk      = "00000000-0000-4000-8000-0000000000a1"
	openAsk      = "00000000-0000-4000-8000-0000000000a2"
	keptRun      = "00000000-0000-4000-8000-0000000000e1"
	itsDocument  = "00000000-0000-4000-8000-0000000000d1"
	quotedOne    = "00000000-0000-4000-8000-0000000000d2"
	blockHolder  = "00000000-0000-4000-8000-0000000000d3"

	noRows   = "delete from comments; delete from asks; delete from artifacts; delete from ask_followers; delete from going_runs; delete from graph_nodes; delete from graph_tuples;"
	keptRows = `
		set session_replication_role = replica;
		insert into artifacts (id, name, slug, kind, created_by, ref_key, project_key) values
			('00000000-0000-4000-8000-0000000000d1', 'a', 'a', 'doc', '{}', 'ONE/a.md', 'ONE'), ('00000000-0000-4000-8000-0000000000d2', 'b', 'b', 'doc', '{}', 'ONE/b.md', 'ONE'), ('00000000-0000-4000-8000-0000000000d3', 'c', 'c', 'doc', '{}', 'ONE/c.md', 'ONE');
		insert into comments (id, author, body, issue_key, created_at, artifact_id, anchor) values
			('00000000-0000-4000-8000-0000000000c1', '{"kind": "user", "id": "a-planted-word"}', 'a-planted-word', null, '2026-01-01 00:00:00.12+00', '00000000-0000-4000-8000-0000000000d1', '{"artifact_id": "00000000-0000-4000-8000-0000000000d2"}'),
			('00000000-0000-4000-8000-0000000000c2', '{"kind": "session", "id": "s", "owner": null}', '', 'ONE-1', '2026-01-01', null, null);
		insert into asks (id, author, question, issue_key, created_at, artifact_id, block_artifact_id, state, answer, resolution) values
			('00000000-0000-4000-8000-0000000000a1', '{"kind": "session", "id": "s"}', '', null, '2026-01-01', '00000000-0000-4000-8000-0000000000d1', '00000000-0000-4000-8000-0000000000d3', 'answered', '{"user": " Answers@One.example", "at": "2026-01-02T03:04:05.12Z", "text": "a-planted-word", "selected": ["b", "a"], "act": {"session": "s", "scopes": ["person"]}}', null),
			('00000000-0000-4000-8000-0000000000a2', '{"kind": "session", "id": "s"}', '', 'ONE-1', '2026-01-01', null, null, 'resolved', null, '{"kind": "declined", "reason": "a-planted-word", "at": "2026-01-02T03:04:05Z", "actor": {"kind": "user", "id": "u"}}');
		insert into ask_followers (ask_id, session_id, since) values ('00000000-0000-4000-8000-0000000000a1', 'a session', '2026-01-02 03:04:05.000001+00');
		insert into going_runs (id, author_login, words, created_at, state, conversation_id) values ('00000000-0000-4000-8000-0000000000e1', 'u', 'a-planted-word', '2026-01-01', 'stopped', '00000000-0000-4000-8000-0000000000e0');
		insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event) values
			('comment', '00000000-0000-4000-8000-0000000000c1', 'comment', 'project', 'live', '{}', '2026-01-01 00:00:00.120000+00', '{"kind": "user", "id": "a-planted-word"}', 0),
			('comment', '00000000-0000-4000-8000-0000000000c2', 'comment', 'project', 'live', '{}', '2026-01-01', '{"kind": "session", "id": "s", "owner": null}', 0),
			('ask', '00000000-0000-4000-8000-0000000000a1', 'ask', 'project', 'live', '{}', '2026-01-01', '{"kind": "session", "id": "s"}', 0),
			('ask', '00000000-0000-4000-8000-0000000000a2', 'ask', 'project', 'live', '{}', '2026-01-01', '{"kind": "session", "id": "s"}', 0),
			('interaction', '00000000-0000-4000-8000-0000000000e1', 'interaction', 'project', 'live', '{"source": "going_runs", "conversation": "00000000-0000-4000-8000-0000000000e0"}', '2026-01-01', '{"kind": "user", "id": "u"}', 0);
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted) values
			('comment', '00000000-0000-4000-8000-0000000000c1', 'owned_by', 'artifact', 'ONE/b.md', '2026-01-01', '{}', 0, true),
			('comment', '00000000-0000-4000-8000-0000000000c1', 'owned_by', 'artifact', 'ONE/b.md', '2026-01-01', '{}', 0, false),
			('comment', '00000000-0000-4000-8000-0000000000c1', 'owned_by', 'artifact', 'ONE/a.md', '2026-01-01', '{}', 0, true),
			('comment', '00000000-0000-4000-8000-0000000000c1', 'anchored_to', 'artifact', 'ONE/b.md', '2026-01-01', '{}', 0, true),
			('ask', '00000000-0000-4000-8000-0000000000a1', 'owned_by', 'artifact', 'ONE/a.md', '2026-01-01', '{}', 0, true),
			('ask', '00000000-0000-4000-8000-0000000000a1', 'part_of', 'artifact', 'ONE/c.md', '2026-01-01', '{}', 0, true),
			('ask', '00000000-0000-4000-8000-0000000000a1', 'part_of', 'issue', 'ONE-1', '2026-01-01', '{}', 0, true),
			('ask', '00000000-0000-4000-8000-0000000000a1', 'anchored_to', 'artifact', 'ONE/c.md', '2026-01-01', '{}', 0, true),
			('ask', '00000000-0000-4000-8000-0000000000a1', 'answer_state', 'value', 'answered', '2026-01-01', '{}', 0, true),
			('ask', '00000000-0000-4000-8000-0000000000a1', 'answer', 'value', 'the answer before', '2026-01-01', '{}', 0, true),
			('ask', '00000000-0000-4000-8000-0000000000a1', 'answer', 'value', 'a-planted-word', '2026-01-02', '{}', 0, true),
			('ask', '00000000-0000-4000-8000-0000000000a1', 'selected', 'value', '["b","a"]', '2026-01-02', '{}', 0, true),
			('ask', '00000000-0000-4000-8000-0000000000a1', 'answered_at', 'value', '2026-01-02T03:04:05.12Z', '2026-01-02', '{}', 0, true),
			('ask', '00000000-0000-4000-8000-0000000000a1', 'answered_by', 'person', 'answers@one.example', '2026-01-02', '{}', 0, true),
			('ask', '00000000-0000-4000-8000-0000000000a1', 'answer_act', 'value', '{"scopes": ["person"], "session": "s"}', '2026-01-02', '{}', 0, true),
			('ask', '00000000-0000-4000-8000-0000000000a1', 'followed_by', 'session', 'a session', '2026-01-02 03:04:05.000001+00', '{}', 0, true),
			('ask', '00000000-0000-4000-8000-0000000000a1', 'followed_by', 'session', 'it left', '2026-01-02', '{}', 0, true),
			('ask', '00000000-0000-4000-8000-0000000000a1', 'followed_by', 'session', 'it left', '2026-01-03', '{}', 0, false),
			('ask', '00000000-0000-4000-8000-0000000000a2', 'answer_state', 'value', 'resolved', '2026-01-01', '{}', 0, true),
			('ask', '00000000-0000-4000-8000-0000000000a2', 'resolution', 'value', '{"kind": "declined", "reason": "a-planted-word", "at": "2026-01-02T03:04:05.000Z", "actor": {"kind": "user", "id": "u", "owner": null}}', '2026-01-01', '{}', 0, true),
			('interaction', '00000000-0000-4000-8000-0000000000e1', 'conversation', 'value', '00000000-0000-4000-8000-0000000000e0', '2026-01-01', '{}', 0, true);`
)

func keptAnswers() map[string]string {
	return map[string]string{
		"/api/v1/comments/" + keptComment: `{"comment": {"id": "` + keptComment + `", "author": {"kind": "user", "id": "a-planted-word"}, "created_at": "2026-01-01T00:00:00.12Z",
			"artifact_id": "` + itsDocument + `", "anchor": {"artifact_id": "` + quotedOne + `", "quote": "a-planted-word"}, "body": "a-planted-word"}, "replies": []}`,
		"/api/v1/comments/" + otherComment: `{"comment": {"id": "` + otherComment + `", "author": {"kind": "session", "id": "s"}, "created_at": "2026-01-01T00:00:00Z", "artifact_id": null, "anchor": null, "body": ""}, "replies": []}`,
		"/api/v1/asks/" + keptAsk: `{"ask": {"id": "` + keptAsk + `", "author": {"kind": "session", "id": "s"}, "created_at": "2026-01-01T00:00:00Z", "state": "answered", "artifact_id": "` + itsDocument + `",
			"block_artifact": {"id": "` + blockHolder + `"}, "anchor": null, "answer": {"user": " Answers@One.example", "at": "2026-01-02T03:04:05.12Z", "text": "a-planted-word", "selected": ["b", "a"], "act": {"session": "s", "scopes": ["person"]}}},
			"followers": [{"session_id": "a session", "since": "2026-01-02T03:04:05.000001Z"}], "replies": []}`,
		"/api/v1/asks/" + openAsk: `{"ask": {"id": "` + openAsk + `", "author": {"kind": "session", "id": "s"}, "created_at": "2026-01-01T00:00:00Z", "state": "resolved", "artifact_id": null, "anchor": null, "answer": null,
			"resolution": {"kind": "declined", "reason": "a-planted-word", "at": "2026-01-02T03:04:05Z", "actor": {"kind": "user", "id": "u"}}}, "followers": [], "replies": []}`,
		"/api/v2/going-runs/" + keptRun: `{"id": "` + keptRun + `", "created_at": "2026-01-01T00:00:00Z", "conversation": "00000000-0000-4000-8000-0000000000e0"}`,
	}
}

type shownRows struct {
	*onesource.Saver
	conn           *pgx.Conn
	answers, asked map[string]string
	sessions       map[string]string
	status         map[string]int
}

func withRows(t *testing.T) *shownRows {
	t.Helper()
	ctx := context.Background()
	config := storetest.Open(t).Pool.Config().ConnConfig.Copy()
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(ctx) })
	mustExec(t, conn, keptRows)
	s := &shownRows{conn: conn, answers: keptAnswers()}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answer, there := s.answers[r.URL.Path]
		if by, only := s.asked[r.URL.Path]; !there || only && r.Header.Get("Authorization") != by {
			w.WriteHeader(http.StatusNotFound)
			answer = `{"code": "COMMENT_NOT_FOUND", "error": "a-planted-word"}`
		} else if r.URL.Query().Get("session") != s.sessions[r.URL.Path] {
			w.WriteHeader(http.StatusBadRequest)
			answer = `{"code": "SESSION_REQUIRED"}`
		} else if status := s.status[r.URL.Path]; status != 0 {
			w.WriteHeader(status)
			answer = `{"code": "A_CODE"}`
		}
		_, _ = w.Write([]byte(answer))
	}))
	t.Cleanup(server.Close)
	people, err := signin.FromEnv()
	if err != nil {
		t.Fatal(err)
	}
	s.Saver = &onesource.Saver{
		Client: onesource.NewClient(server.URL, "token", people), Database: config, Marks: onesource.NewMarks(), Log: onesource.NewLog(&bytes.Buffer{}, time.Now), Workers: 2, Batch: 1,
	}
	return s
}

func (s *shownRows) save(t *testing.T, kind onesource.Word, keep onesource.Rows) *onesource.Saving {
	t.Helper()
	saving, err := s.Save(context.Background(), kind, keep)
	if err != nil {
		t.Fatal(err)
	}
	return saving
}

func (s *shownRows) byColumns(t *testing.T) []onesource.Difference {
	t.Helper()
	k := &onesource.Keep{Station: &onesource.Station{Database: s.Database, Log: s.Log}, Saver: *s.Saver}
	var all []onesource.Difference
	for _, kind := range []onesource.Word{"comment", "question", "queued run"} {
		differ, err := onesource.AgainstGraph(context.Background(), k, s.conn, kind)
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, differ...)
	}
	return all
}

func (s *shownRows) differ(t *testing.T) []onesource.Difference {
	t.Helper()
	return slices.Concat(s.save(t, "comment", nil).Differ, s.save(t, "question", nil).Differ, s.save(t, "queued run", nil).Differ)
}

func TestTheFactsOfTheGraphAreThoseThatTheServerShows(t *testing.T) {
	t.Parallel()
	s := withRows(t)
	if differ := s.differ(t); len(differ) != 0 {
		t.Fatalf("rows that are the same differ: %+v", differ)
	}
	if differ := s.byColumns(t); len(differ) != 0 {
		t.Fatalf("columns that are the same differ: %+v", differ)
	}
	const of, fact = `update graph_tuples set %s where from_id = '%s' and kind = '%s' and asserted`, `delete from graph_tuples where from_id = '%s' and kind = '%s'`
	set := func(id, kind, what string) string { return fmt.Sprintf(of, what, id, kind) }
	without := func(id, kind string) string { return fmt.Sprintf(fact, id, kind) }
	node := func(id, what string) string {
		return fmt.Sprintf(`update graph_nodes set %s where id = '%s'`, what, id)
	}
	for _, c := range []struct{ change, id, field string }{
		{node(keptComment, `made_by = '{"kind": "user", "id": "another"}'`), keptComment, "author"},
		{node(keptComment, `made_by = made_by || '{"owner": "o"}'`), keptComment, "author"},
		{node(keptComment, `made_at = made_at + interval '1 microsecond'`), keptComment, "created_at"},
		{without(keptComment, "owned_by"), keptComment, "document"},
		{set(keptComment, "anchored_to", "to_id = 'ONE/c.md'"), keptComment, "anchor"},
		{`delete from graph_tuples where from_id = '` + keptComment + `' and not asserted`, keptComment, "document"},
		{`delete from graph_nodes where id = '` + otherComment + `'`, otherComment, "node"},
		{node(keptComment, `state = 'gone'`), keptComment, "node"},
		{node(keptRun, `attributes = attributes || '{"source": "going_requests"}'`), keptRun, "node"},
		{node(keptAsk, `made_by = '{"kind": "session", "id": "another"}'`), keptAsk, "author"},
		{node(keptAsk, `made_at = made_at - interval '1 microsecond'`), keptAsk, "created_at"},
		{without(keptAsk, "answer_state"), keptAsk, "state"},
		{set(openAsk, "answer_state", "asserted = false"), openAsk, "state"},
		{without(keptAsk, "owned_by"), keptAsk, "document"},
		{without(keptAsk, "anchored_to"), keptAsk, "anchor"},
		{`delete from graph_tuples where from_id = '` + keptAsk + `' and kind = 'part_of' and to_kind = 'artifact'`, keptAsk, "block"},
		{`delete from graph_tuples where from_id = '` + keptAsk + `' and to_id = 'a-planted-word'`, keptAsk, "answer.text"},
		{set(keptAsk, "selected", `to_id = '["a","b"]'`), keptAsk, "answer.selected"},
		{set(keptAsk, "answered_at", "to_id = '2026-01-02T03:04:05.120001Z'"), keptAsk, "answer.at"},
		{set(keptAsk, "answered_by", "to_id = 'other@one.example'"), keptAsk, "answer.user"},
		{set(keptAsk, "answer_act", "asserted = false"), keptAsk, "answer.act"},
		{set(keptAsk, "answer_act", `to_id = '{"session": "s"}'`), keptAsk, "answer.act"},
		{set(keptAsk, "followed_by", "at = at + interval '1 microsecond'") + ` and to_id = 'a session'`, keptAsk, "followers"},
		{`delete from graph_tuples where from_id = '` + keptAsk + `' and kind = 'followed_by' and not asserted`, keptAsk, "followers"},
		{node(keptRun, `made_at = made_at + interval '1 microsecond'`), keptRun, "created_at"},
		{without(keptRun, "conversation"), keptRun, "conversation"},
		{node(keptRun, `attributes = attributes - 'conversation'`), keptRun, "conversation"},
		{set(openAsk, "resolution", `to_id = replace(to_id, 'planted', 'other')`), openAsk, "resolution"},
	} {
		mustExec(t, s.conn, c.change)
		if differ := s.differ(t); len(differ) != 1 || differ[0].ID != c.id || !slices.Equal(differ[0].Fields, []string{c.field}) {
			t.Errorf("%s: %+v; want the %s of %s", c.change, differ, c.field, c.id)
		}
		if differ := s.byColumns(t); len(differ) != 1 || differ[0].ID != c.id || !slices.Equal(differ[0].Fields, []string{c.field}) {
			t.Errorf("%s: by the columns %+v; want the %s of %s", c.change, differ, c.field, c.id)
		}
		mustExec(t, s.conn, noRows+keptRows)
	}
}

func TestACommentFromAMessageMayLackItsNodeUntilTheGuardOfComments(t *testing.T) {
	t.Parallel()
	s := withRows(t)
	mustExec(t, s.conn, `delete from graph_nodes where id = '`+otherComment+`'; alter table comments add column moved boolean not null default false`)
	both := func(step string, want []onesource.Difference, owed int) {
		t.Helper()
		if one := s.save(t, "comment", nil); !reflect.DeepEqual(one.Differ, want) || one.Owed != owed {
			t.Errorf("%s: the server shows %+v, and %d comments wait; want %+v and %d", step, one.Differ, one.Owed, want, owed)
		}
		if differ := s.byColumns(t); !reflect.DeepEqual(differ, want) {
			t.Errorf("%s: by the columns %+v; want %+v", step, differ, want)
		}
	}
	named := []onesource.Difference{{Kind: "comment", ID: otherComment, Fields: []string{"node"}}}
	both("a comment that somebody wrote", named, 0)
	mustExec(t, s.conn, `update comments set moved = true where id = '`+otherComment+`'`)
	both("a comment from a message", nil, 1)
	mustExec(t, s.conn, `update graph_nodes set state = 'gone' where id = '`+keptComment+`'; update comments set moved = true`)
	both("a comment from a message whose node is gone", []onesource.Difference{{Kind: "comment", ID: keptComment, Fields: []string{"node"}}}, 1)
	mustExec(t, s.conn, `update graph_nodes set state = 'live' where id = '`+keptComment+`';
		create function planted() returns trigger language plpgsql as $f$ begin raise check_violation using constraint = 'comments_follow_graph'; end $f$;
		create constraint trigger planted after insert on comments deferrable initially deferred for each row execute function planted()`)
	both("the same with the guard", named, 0)
}

func TestTheSecondSetNamesEachRowThatChanged(t *testing.T) {
	t.Parallel()
	s := withRows(t)
	first := s.save(t, "comment", nil)
	if differ := s.Marks.Compare("comment", first.Rows, s.save(t, "comment", first.Rows).Rows); len(first.Rows) != 2 || len(differ) != 0 {
		t.Fatalf("%d rows, of which differ %+v", len(first.Rows), differ)
	}
	path := "/api/v1/comments/" + keptComment
	s.answers[path] = strings.Replace(s.answers[path], `"id": "a-planted-word"`, `"id": "another"`, 1)
	delete(s.answers, "/api/v1/comments/"+otherComment)
	second := s.save(t, "comment", first.Rows)
	differ := s.Marks.Compare("comment", first.Rows, second.Rows)
	if len(differ) != 2 || differ[0].ID != keptComment || !slices.Equal(differ[0].Fields, []string{"comment.author.id"}) || differ[1].ID != otherComment || !slices.Contains(differ[1].Fields, "(refused)") {
		t.Errorf("the rows that changed are %+v", differ)
	}
	if second.Read != 1 || second.Refused["HTTP 404 COMMENT_NOT_FOUND"] != 1 {
		t.Errorf("read %d, refused %v", second.Read, second.Refused)
	}
	if only := s.save(t, "comment", onesource.Rows{keptComment: nil}); len(only.Rows) != 1 || only.Read != 1 {
		t.Errorf("a save of one row keeps %d", len(only.Rows))
	}
}

func TestAPostToASessionIsReadAsThatSession(t *testing.T) {
	t.Parallel()
	const post, to = "00000000-0000-4000-8000-0000000000c3", "a session & more"
	s := withRows(t)
	mustExec(t, s.conn, `insert into comments (id, author, body, created_at, direct_session_id) values ('`+post+`', '{"kind": "session", "id": "s"}', '', '2026-01-01', '`+to+`');
		insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event) values ('comment', '`+post+`', 'comment', 'project', 'live', '{}', '2026-01-01', '{"kind": "session", "id": "s"}', 0)`)
	path := "/api/v1/comments/" + post
	s.answers[path] = strings.ReplaceAll(s.answers["/api/v1/comments/"+otherComment], otherComment, post)
	s.sessions = map[string]string{path: to}
	if saving := s.save(t, "comment", nil); saving.Read != 3 || len(saving.Failed) != 0 || len(saving.Differ) != 0 {
		t.Errorf("read %d of 3, refused %v, failed %+v, differ %+v", saving.Read, saving.Refused, saving.Failed, saving.Differ)
	}
}

func TestOnlyAnAnswerThatHidesARowIsNoFailureOfTheServer(t *testing.T) {
	t.Parallel()
	s := withRows(t)
	for status, failed := range map[int]int{http.StatusForbidden: 0, http.StatusNotFound: 0, http.StatusGone: 0, http.StatusBadRequest: 1, http.StatusConflict: 1, http.StatusUnprocessableEntity: 1} {
		s.status = map[string]int{"/api/v1/comments/" + keptComment: status}
		first, second := s.save(t, "comment", nil), s.save(t, "comment", nil)
		if differ := s.Marks.Compare("comment", first.Rows, second.Rows); len(differ) != 0 || first.Read != 1 || first.Refused[fmt.Sprintf("HTTP %d A_CODE", status)] != 1 {
			t.Errorf("HTTP %d: %d rows read, refused %v, differ %v", status, first.Read, first.Refused, differ)
		}
		if len(first.Failed) != failed || failed > 0 && first.Failed[0].ID != keptComment {
			t.Errorf("HTTP %d: the server failed to show %+v; want %d rows", status, first.Failed, failed)
		}
	}
}

func TestARowWhoseAnswerCannotBeReadEndsTheSave(t *testing.T) {
	t.Parallel()
	s := withRows(t)
	s.answers["/api/v1/comments/"+keptComment] = "a-planted-word"
	if _, err := s.Save(context.Background(), "comment", nil); err == nil || !strings.Contains(err.Error(), "an answer is no object") || strings.Contains(err.Error(), "planted") {
		t.Errorf("the save ends with %v", err)
	}
}

func TestEachPartOfAShortAnswerIsInTheGraph(t *testing.T) {
	t.Parallel()
	const (
		kind   = "short answer"
		stream = "/api/v2/going-requests/" + keptShort + "/stream"
		parts  = `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted) values
			('interaction', '` + keptShort + `', 'frame', 'value', '{"sequence": 2, "name": "ended", "data": {"a": "a-planted-word", "b": 1}}', '2026-01-01', '{}', 0, true),
			('interaction', '` + keptShort + `', 'frame', 'value', '{"sequence": 1, "name": "step", "data": {}}', '2026-01-02', '{}', 0, true);`
		whole = "id: 1\nevent: step\ndata: {}\n\nevent: beat\ndata: {}\n\nid: 2\nevent: ended\ndata: {\"b\": 1, \"a\": \"a-planted-word\"}\n\n"
	)
	s := withRows(t)
	s.asked = map[string]string{stream: "Bearer the token of a person"}
	s.Tokens = map[string]string{"Owner@one.example": "the token of a person"}
	for _, c := range []struct {
		name, shown string
		want        []string
	}{
		{"the same parts, which the graph holds in another order", whole, nil},
		{"a part is another one", strings.Replace(whole, "a-planted-word", "another", 1), []string{"parts"}},
		{"the last part is missing", whole[:strings.Index(whole, "id: 2")], []string{"parts"}},
	} {
		mustExec(t, s.conn, noRows+shortRows+parts)
		s.answers[stream] = c.shown
		saving := s.save(t, kind, nil)
		if saving.Read != 1 || len(saving.Refused) != 0 {
			t.Fatalf("%s: read %d, refused %v", c.name, saving.Read, saving.Refused)
		}
		var fields []string
		for _, one := range saving.Differ {
			fields = append(fields, one.Fields...)
		}
		if !slices.Equal(fields, c.want) {
			t.Errorf("%s: the graph differs in %q; want %q", c.name, fields, c.want)
		}
	}
}

func TestTwoRowsOfFactsDifferInEachFactThatOneOfThemLacks(t *testing.T) {
	t.Parallel()
	a, b := map[string]string{"both": "1", "other": "1", "first": "1", "later": "1"}, map[string]string{"both": "1", "other": "2", "second": "1", "another": "1"}
	if got, want := onesource.Apart(a, b, "later", "another"), []string{"first", "other", "second"}; !slices.Equal(got, want) {
		t.Errorf("they differ in %q; want %q", got, want)
	}
}

func TestAKeyOfAnAnswerThatNobodyKnowsIsLost(t *testing.T) {
	t.Parallel()
	s := withRows(t)
	k := &onesource.Keep{Station: &onesource.Station{Database: s.Database, Log: s.Log}, Saver: *s.Saver, Builds: []onesource.Build{"older", "head"}}
	for more, want := range map[string]int{`{"more": "a-planted-word"}`: 1, `{"user": 4}`: 1, `{"more": null}`: 0, `{"more": []}`: 0} {
		mustExec(t, s.conn, noRows+keptRows+`update asks set answer = answer || '`+more+`' where id = '`+keptAsk+`'`)
		lost, err := onesource.Lost(context.Background(), k, func() {})
		if err != nil || len(lost) != want || want > 0 && (lost[0].ID != keptAsk || !slices.Equal(lost[0].Fields, []string{"answer.(a key that this program does not know)"})) {
			t.Errorf("an answer with %s: %+v, %v; want %d lost", more, lost, err, want)
		}
	}
}

func TestAnAnswerThatIsNoObjectIsLost(t *testing.T) {
	t.Parallel()
	s := withRows(t)
	k := &onesource.Keep{Station: &onesource.Station{Database: s.Database, Log: s.Log}, Saver: *s.Saver, Builds: []onesource.Build{"older", "head"}}
	const unknown = ".(a key that this program does not know)"
	for _, c := range []struct{ column, id, value, field string }{
		{"answer", keptAsk, `"a-planted-word"`, "answer" + unknown},
		{"answer", keptAsk, `["a-planted-word"]`, "answer" + unknown},
		{"resolution", openAsk, `"a-planted-word"`, "resolution" + unknown},
	} {
		mustExec(t, s.conn, noRows+keptRows+`update asks set `+c.column+` = '`+c.value+`' where id = '`+c.id+`'; delete from graph_tuples where from_id = '`+c.id+`' and kind <> 'followed_by'`)
		lost, err := onesource.Lost(t.Context(), k, func() {})
		if err != nil || len(lost) != 1 || lost[0].ID != c.id || !slices.Equal(lost[0].Fields, []string{c.field}) {
			t.Errorf("%s with %s: %+v, %v; want %s of one row lost", c.column, c.value, lost, err, c.field)
		}
	}
}

func TestEachColumnOfATableThatGoesIsComparedOrMadeFromOthers(t *testing.T) {
	t.Parallel()
	s := withRows(t)
	rows, err := s.conn.Query(t.Context(), `select table_name::text, column_name::text from information_schema.columns where table_schema = 'public' and table_name in ('ask_followers', 'going_events')`)
	if err != nil {
		t.Fatal(err)
	}
	type name struct{ Table, Column string }
	columns, err := pgx.CollectRows(rows, pgx.RowToStructByPos[name])
	if err != nil || len(columns) < 10 {
		t.Fatalf("%d columns, %v", len(columns), err)
	}
	for _, one := range append(columns, name{"asks", "answer"}) {
		if why := onesource.WhyGone(one.Table, one.Column); why == "nothing" {
			t.Errorf("the run would fail at %s.%s, which nobody compares", one.Table, one.Column)
		}
	}
	for _, one := range []name{{"ask_followers", "more"}, {"going_events", "node_kind"}, {"asks", "project_key"}} {
		if why := onesource.WhyGone(one.Table, one.Column); why != "nothing" {
			t.Errorf("%s.%s passes with %q; want it named", one.Table, one.Column, why)
		}
	}
}

func TestEachDeletedValueIsLookedForInTheGraph(t *testing.T) {
	t.Parallel()
	const (
		answer = "alter table asks rename column answer to gone;"
		both   = answer + "alter table asks rename column resolution to gone_too; alter table ask_followers rename to followers_gone;"
	)
	back := map[string]string{answer: "alter table asks rename column gone to answer;", "": ""}
	back[both] = back[answer] + "alter table asks rename column gone_too to resolution; alter table followers_gone rename to ask_followers;"
	s := withRows(t)
	k := &onesource.Keep{Station: &onesource.Station{Database: s.Database, Log: s.Log}, Saver: *s.Saver, Builds: []onesource.Build{"older", "head"}}
	for _, c := range []struct {
		change, deletes, id string
		fields              []string
		later               []string
	}{
		{"select 1", both, "", nil, nil},
		{`delete from graph_tuples where kind = 'answer_act'`, "", keptAsk, []string{"answer.act"}, nil},
		{`delete from graph_tuples where kind = 'answer_act'`, "", "", nil, []string{"answer.act"}},
		{`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted) select from_kind, from_id, kind, to_kind, to_id, at, who, 0, false from graph_tuples where asserted`, both, "", nil, nil},
		{`delete from graph_tuples where kind = 'answer_act'`, answer, keptAsk, []string{"answer.act"}, nil},
		{`update graph_tuples set asserted = false where kind = 'answer_act'`, answer, keptAsk, []string{"answer.act"}, nil},
		{`delete from graph_tuples where to_id = 'a-planted-word'`, answer, keptAsk, []string{"answer.text"}, nil},
		{`update graph_tuples set to_id = '2026-01-02T03:04:05.1Z' where kind = 'answered_at'`, answer, keptAsk, []string{"answer.at"}, nil},
		{`delete from graph_tuples where kind in ('answered_by', 'selected')`, answer, keptAsk, []string{"answer.user", "answer.selected"}, nil},
		{`delete from graph_tuples where kind = 'resolution'`, both, openAsk, []string{"resolution"}, nil},
		{`update graph_tuples set at = at + interval '1 microsecond' where kind = 'followed_by'`, both, keptAsk, []string{"follower"}, nil},
		{`delete from graph_nodes where id = '` + openAsk + `'`, both, openAsk, []string{"resolution"}, nil},
		{`update graph_nodes set state = 'gone' where id = '` + openAsk + `'`, both, openAsk, []string{"resolution"}, nil},
		{`update graph_tuples set to_kind = 'person' where kind = 'followed_by'`, both, keptAsk, []string{"follower"}, nil},
		{`update graph_tuples set to_kind = 'session' where kind = 'answered_by'`, both, keptAsk, []string{"answer.user"}, nil},
		{`delete from graph_tuples where kind = 'answer_act'`, answer, keptAsk, []string{"answer.act"}, []string{"answer.act"}},
	} {
		k.Saver.Later = c.later
		lost, err := onesource.Lost(context.Background(), k, func() { mustExec(t, s.conn, c.change+";"+c.deletes) })
		if err != nil {
			t.Fatal(err)
		}
		mustExec(t, s.conn, back[c.deletes]+noRows+keptRows)
		var ids, fields []string
		for _, one := range lost {
			ids, fields = append(ids, one.ID), append(fields, one.Fields...)
		}
		slices.Sort(fields)
		slices.Sort(c.fields)
		if want := strings.Fields(c.id); !slices.Equal(ids, want) || !slices.Equal(fields, c.fields) {
			t.Errorf("%s, then %s: lost %q of %q; want %q of %q", c.change, c.deletes, fields, ids, c.fields, want)
		}
	}
}
