package asof_test

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/explaintest"
)

const (
	askStateKeys     = "dispatch_ask_state_event_keys"
	askFollowerKeys  = "dispatch_ask_follower_event_keys"
	commentStateKeys = "dispatch_comment_state_event_keys"
	messageStateKeys = "dispatch_message_state_event_keys"
)

// callsAt is how often one run of statement as a request at the cut called function.
func callsAt(t *testing.T, w world, cut asof.Cut, function, statement string, arguments ...any) int {
	t.Helper()
	bound, err := asof.Bind(statement, cut)
	if err != nil {
		t.Fatalf("Bind(%q): %v", statement, err)
	}
	calls := 0
	for _, node := range explaintest.Nodes(t, explainAsRequest(t, w, "analyze, timing off, format json", bound, arguments...)) {
		if node.FunctionName == function {
			calls += int(node.Loops)
		}
	}
	return calls
}

func linesAt(t *testing.T, w world, at, statement string, arguments ...any) []string {
	t.Helper()
	rows, err := w.database.Pool.Query(atCut(t, at), statement, arguments...)
	if err != nil {
		t.Fatalf("%s at %s: %v", statement, at, err)
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("%s at %s: %v", statement, at, err)
	}
	return lines
}

func TestAReadOfEveryAskFindsTheirStatesInOneCall(t *testing.T) {
	t.Parallel()
	w := openIndexedReads(t)
	w.exec(`
		insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		select 'IDX-' || n, 1000 + s, case s when 26 then 'ask.edited' else 'ask.answered' end, '{"kind":"user","id":"alice"}',
			jsonb_build_object('id', md5('ask-' || n)::uuid, 'question', 'Ship ' || n || '?', 'state', case s when 26 then 'open' else 'answered' end),
			false, timestamptz '2026-11-01T00:00:00Z' + make_interval(secs => n * 30 + s)
		from generate_series(1, 400) n, unnest(array[26, 28]) s
		where s = 26 or n % 2 = 0`)
	const each = `select to_jsonb(a)::text from asks a order by a.id`
	const every = `select to_jsonb(a)::text from asks a` + asof.EveryAsk + ` order by a.id`

	for _, row := range []struct {
		at   string
		asks int
	}{
		{"2026-11-01T00:00:31Z", 0},
		{"2026-11-01T01:40:27Z", 200},
		{"2026-11-01T01:40:28Z", 200},
		{"2026-11-10T00:00:00Z", 400},
	} {
		want, got := linesAt(t, w, row.at, each), linesAt(t, w, row.at, every)
		if len(want) != row.asks || !slices.Equal(got, want) {
			t.Errorf("at %s one call answers %d asks and a call for each answers %d, want the same %d", row.at, len(got), len(want), row.asks)
		}
	}

	cut := mustCut(t, "2026-11-10T00:00:00Z")
	if calls := callsAt(t, w, cut, askStateKeys, every); calls != 1 {
		t.Errorf("a read of 400 asks calls %s %d times, want once", askStateKeys, calls)
	}
	if calls := callsAt(t, w, cut, askStateKeys, each); calls != 400 {
		t.Errorf("control: without EveryAsk a read of 400 asks calls %s %d times, want once for each", askStateKeys, calls)
	}
}

func TestAReadOfAPostFindsItsEventsInOneCall(t *testing.T) {
	t.Parallel()
	w := openIndexedReads(t)
	cut := mustCut(t, "2026-11-10T00:00:00Z")
	for _, row := range []struct {
		function, statement string
		posts               int
	}{
		{commentStateKeys, `select c.body, c.resolved, c.edited_at from comments c where c.issue_key = 'IDX-7'`, 18},
		{messageStateKeys, `select m.body, m.edited_at from messages m where m.issue_key = 'IDX-7'`, 1},
	} {
		if calls := callsAt(t, w, cut, row.function, row.statement); calls != row.posts {
			t.Errorf("a read of %d posts calls %s %d times, want once for each", row.posts, row.function, calls)
		}
	}
}

func TestTheFollowersOfManyAsksAreReadInOneCallAsTheirShadowAnswersThem(t *testing.T) {
	t.Parallel()
	w := openIndexedReads(t)
	w.exec(`
		insert into comments (id, issue_key, ask_id, author, body, created_at)
		values (md5('reply-5')::uuid, 'IDX-5', md5('ask-5')::uuid, '{"kind":"session","id":"writer"}', 'A reply', '2026-11-01T04:00:00Z')`)
	w.exec(`
		insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		select 'IDX-' || n, seq, type, '{"kind":"user","id":"alice"}', payload || jsonb_build_object('ask_id', md5('ask-' || n)::uuid), false, at::timestamptz
		from (values
			(5, 1000, 'comment.created', jsonb_build_object('id', md5('reply-5')::uuid, 'author', '{"kind":"session","id":"writer"}'::jsonb), '2026-11-01T04:00:00Z'),
			(6, 1000, 'ask.follower_removed', '{"session_id":"session-6"}', '2026-11-01T04:00:00Z'),
			(7, 1000, 'ask.follower_removed', '{"session_id":"session-7"}', '2026-11-01T04:00:00Z'),
			(7, 1001, 'ask.follower_added', '{"session_id":"session-7"}', '2026-11-01T05:00:00Z')
		) written(n, seq, type, payload, at)`)
	const asked = `select md5('ask-' || n)::uuid from generate_series(1, 400) n`
	const shown = `select concat_ws(' ', f.ask_id, f.session_id, f.since) from `

	for _, row := range []struct {
		at      string
		follows int
	}{
		{"2026-11-01T00:00:31Z", 0},
		{"2026-11-01T01:40:27Z", 200},
		{"2026-11-01T04:30:00Z", 399},
		{"2026-11-10T00:00:00Z", 400},
	} {
		want := linesAt(t, w, row.at, shown+`ask_followers f where f.ask_id = any(array(`+asked+`)) order by 1`)
		got := linesAt(t, w, row.at, shown+`(`+asof.AskFollowersAt(`array(`+asked+`)`, mustCut(t, row.at).Literal())+`) f order by 1`)
		if len(want) != row.follows || !slices.Equal(got, want) {
			t.Errorf("at %s one call answers %d follows and the shadow %d, want the same %d", row.at, len(got), len(want), row.follows)
		}
	}

	cut := mustCut(t, "2026-11-10T00:00:00Z")
	read := asof.AskFollowersAt(`array(`+asked+`)`, cut.Literal())
	for _, function := range []string{askStateKeys, askFollowerKeys, commentStateKeys} {
		if calls := callsAt(t, w, cut, function, read); calls != 1 {
			t.Errorf("a read of the followers of 400 asks calls %s %d times, want once", function, calls)
		}
	}
}
