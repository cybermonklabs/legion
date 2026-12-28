package api

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

const scratchFailedPosts = `
	with post as (
		select gen_random_uuid() as id, gen_random_uuid() as message_id, g, $4 || case when $5 then '-' || g else '' end as session,
			$3::timestamptz + g * interval '1 millisecond' as at, '{"kind":"user","id":"alice"}'::jsonb as author
		from generate_series(1, $2::int) g
	), commented as (
		insert into comments (id, issue_key, author, body, created_at) select id, $1, author, 'A mention.', at from post
	), mentioned as (
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, error, created_at)
		select id, 'session:' || session, 1, 'btw', session, 'failed', 'no answer', at from post
	), sent as (
		insert into messages (id, issue_key, author, body, target, created_at)
		select message_id, $1, author, 'A message.', 'session:' || session, at from post
	), attempted as (
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, error, created_at)
		select message_id, 1, 'btw', session, 'failed', 'no answer', at from post
	), intended as (
		insert into delivery_intents (post_kind, post_id, target, attempt, addressee, reason, delivery, dedupe_id, state,
			attempt_count, first_tried_at, last_error, created_at, settled_at)
		select k.kind, k.post, 'session:' || session, 1, session, k.reason, 'btw', k.post || ':btw', 'failed', 1, at, 'no answer', at, at
		from post cross join lateral (values ('comment', id, 'mention'), ('message', message_id, 'direct')) k(kind, post, reason)
	)
	insert into events (issue_key, seq, type, actor, payload, notify, created_at, published_at)
	select $1, coalesce((select max(seq) from events where issue_key = $1), 0) + row_number() over (order by g, e.n), e.type, author, e.payload, false, at, at
	from post cross join lateral (values
		(1, 'comment.created', jsonb_build_object('id', id, 'issue_key', $1, 'author', author, 'body', 'A mention.', 'created_at', at)),
		(2, 'comment.delivery', jsonb_build_object('comment_id', id, 'target', 'session:' || session, 'attempt', 1, 'delivery', 'btw',
			'session_id', session, 'state', 'failed', 'error', 'no answer')),
		(3, 'message.created', jsonb_build_object('id', message_id, 'issue_key', $1, 'author', author, 'body', 'A message.',
			'target', 'session:' || session, 'created_at', at)),
		(4, 'message.delivery', jsonb_build_object('message_id', message_id, 'target', 'session:' || session, 'attempt', 1, 'delivery', 'btw',
			'session_id', session, 'state', 'failed', 'error', 'no answer'))) e(n, type, payload)`

func TestScratchTheTimesOfFailedAttemptsAtACutReadNoMoreOfALongerTable(t *testing.T) {
	t.Parallel()
	recorder := &eventReads{}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: newAsOfListener(t), tracer: recorder, clock: clock.Real()})
	asOfWrite(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "ASOL", "name": "A long log"}, "alice")
	world := &asOfThreadWorld{handler: handler, served: served}
	world.issue = asOfIssue(t, handler, map[string]any{"project": "ASOL", "title": "The issue read"}).Key
	other := asOfIssue(t, handler, map[string]any{"project": "ASOL", "title": "Another issue"}).Key
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(t.Context(), statement, args...); err != nil {
			t.Fatalf("%v", err)
		}
	}
	exec(scratchFailedPosts, world.issue, 40, databaseClock(t, database).Add(-time.Minute), asOfListenerSession, false)
	world.settle(t)
	cut := databaseCut(t, database)
	awaitDatabasePast(t, database, cut.Time().Add(time.Millisecond))
	targets := []string{commentListOf(world.issue), "/api/v1/issues/" + world.issue + "/messages"}
	read := func(target string) rowsRead {
		t.Helper()
		took := recorder.readAtTheCut(t, handler, database, target, cut, "delivery_intents")
		if n, m := strings.Count(took.answer, `"first_tried_at":"`), strings.Count(took.answer, `"stopped_at":"`); n != 40 || m != 40 {
			t.Fatalf("GET %s as of the cut gives %d first tries and %d stops, want 40 of each: %s", target, n, m, abbreviateAnswer([]byte(took.answer)))
		}
		t.Logf("SCRATCH %s: %.0f rows of delivery_intents: %s", target, took.rows, strings.Join(took.scans, "; "))
		return took
	}
	lengthen := func() {
		t.Helper()
		for _, from := range []time.Time{cut.Time().Add(-10 * time.Minute), cut.Time().Add(time.Millisecond)} {
			exec(scratchFailedPosts, other, 1000, from, "another-agent", true)
		}
		if err := testdb.ExecSetupMaintenance(t.Context(), database.Pool, `vacuum (analyze)`); err != nil {
			t.Fatal(err)
		}
	}
	requireNoMoreWork(t, targets, 0, read, lengthen)
}
