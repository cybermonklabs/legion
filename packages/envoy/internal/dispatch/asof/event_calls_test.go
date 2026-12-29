package asof_test

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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

func TestAReadThatListsItsItemsFindsTheirStatesInOneCall(t *testing.T) {
	t.Parallel()
	w := openIndexedReads(t)
	w.exec(`update schema_migrations set applied_at = '2026-11-01T00:05:00Z' where version = 20261110224508`)
	w.exec(`
		insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		select 'IDX-' || n, 1000 + s, case s when 26 then 'ask.edited' else 'ask.answered' end, '{"kind":"user","id":"alice"}',
			jsonb_build_object('id', md5('ask-' || n)::uuid, 'question', 'Ship ' || n || '?', 'state', case s when 26 then 'open' else 'answered' end),
			false, timestamptz '2026-11-01T00:00:00Z' + make_interval(secs => n * 30 + s)
		from generate_series(1, 400) n, unnest(array[26, 28]) s
		where s = 26 or n % 2 = 0`)
	w.exec(`
		insert into asks (id, issue_key, author, kind, question, options, approval, created_at)
		select md5('approval-' || n)::uuid, 'IDX-' || n, '{"kind":"user","id":"alice"}', 'approval', 'Approve it?', '[]', $1, '2026-11-01T06:00:00Z'
		from generate_series(1, 10) n`, presentApproval)
	w.exec(`
		insert into comments (id, issue_key, ask_id, author, body, created_at)
		select md5('handed-back-' || n)::uuid, 'IDX-' || n, md5('approval-' || n)::uuid, '{"kind":"user","id":"alice"}', 'Not yet', '2026-11-01T06:10:00Z'
		from generate_series(1, 10) n`)
	w.exec(`
		insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		select 'IDX-' || n, 1100 + place, type, '{"kind":"user","id":"alice"}', jsonb_build_object('id', md5(item || n)::uuid), false, at::timestamptz
		from generate_series(1, 10) n, (values
			(1, 'ask.opened', 'approval-', '2026-11-01T06:00:00Z'),
			(2, 'comment.created', 'handed-back-', '2026-11-01T06:10:00Z'),
			(3, 'ask.handed_back', 'approval-', '2026-11-01T06:10:00Z')
		) written(place, type, item, at)
		order by n, place`)
	w.exec(`
		insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		select 'IDX-' || n, 1200 + s, 'comment.edited', '{"kind":"user","id":"alice"}',
			jsonb_build_object('id', md5('comment-' || n || '-' || s)::uuid, 'body', 'The second edit'), false,
			timestamptz '2026-11-01T00:01:23Z' + make_interval(secs => n * 30 + s)
		from generate_series(1, 40) n, generate_series(3, 8) s`)
	w.exec(`
		insert into post_body_history (comment_id, body, edited_by, edited_at)
		select md5('comment-' || n || '-' || s)::uuid, 'What edit ' || edit || ' of ' || n || '-' || s || ' replaced', '{"kind":"user","id":"alice"}',
			timestamptz '2026-11-01T00:00:23Z' + make_interval(mins => edit - 1, secs => n * 30 + s)
		from generate_series(10, 40) n, generate_series(3, 8) s, generate_series(1, 2) edit`)
	w.exec(`
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, envelope_id, state, reply_id, created_at)
		select md5('comment-' || n || '-3')::uuid, 'session:s-3', 1, 'btw', 's-3', 'envelope-' || n, 'sent', md5('comment-' || n || '-4')::uuid,
			case when n % 2 = 0 then timestamptz '2026-12-01T00:00:00Z' else timestamptz '2026-11-01T00:00:00Z' + make_interval(secs => n * 30 + 3) end
		from generate_series(1, 40) n`)
	const (
		firstForty = `split_part(c.issue_key, '-', 2)::int <= 40`
		asked      = `select k.id::text from public.asks k`
		posted     = `select c.id::text from public.comments c where ` + firstForty
	)

	for _, read := range []struct {
		function, statement, items string
		list                       func(string) string
		perItem                    int
		answers                    map[string]int
	}{
		{askStateKeys, `select to_jsonb(a)::text from asks a order by a.id`, asked, asof.ListAsks, 410, map[string]int{
			"2026-11-01T00:00:31Z": 0, "2026-11-01T01:40:27Z": 200, "2026-11-01T01:40:28Z": 200,
			"2026-11-01T06:05:00Z": 410, "2026-11-10T00:00:00Z": 410,
		}},
		{askStateKeys, `select a.handed_back_reply_id::text from asks a where a.handed_back_reply_id is not null order by 1`, asked, asof.ListAsks, 10, map[string]int{
			"2026-11-01T06:05:00Z": 0, "2026-11-10T00:00:00Z": 10,
		}},
		{commentStateKeys, `select to_jsonb(c)::text from comments c where ` + firstForty + ` order by c.id`, posted, asof.ListComments, 730, map[string]int{
			"2026-11-01T00:00:31Z": 0, "2026-11-01T00:04:00Z": 126, "2026-11-01T00:10:15Z": 355, "2026-11-01T00:20:50Z": 720, "2026-11-10T00:00:00Z": 730,
		}},
		{commentStateKeys, `select to_jsonb(d)::text from comment_deliveries d order by d.comment_id`, posted, asof.ListComments, 40, map[string]int{
			"2026-11-01T00:00:31Z": 0, "2026-11-01T00:10:04Z": 20, "2026-11-10T00:00:00Z": 40,
		}},
	} {
		all := read.statement + read.list(`array(`+read.items+`)`)
		some := read.statement + read.list(`array(select listed.id from (`+read.items+`) listed(id) where listed.id < '8'
			union all select null union all select '00000000-0000-4000-8000-00000000dead')`)
		for at, rows := range read.answers {
			want := linesAt(t, w, at, read.statement)
			if len(want) != rows {
				t.Errorf("%s at %s answers %d rows, want %d", read.statement, at, len(want), rows)
			}
			for listed, statement := range map[string]string{"every item": all, "some of the items, a null and an unknown id": some} {
				if got := linesAt(t, w, at, statement); !slices.Equal(got, want) {
					t.Errorf("%s at %s answers other rows where it lists %s: %d, want %d", read.statement, at, listed, len(got), len(want))
				}
			}
		}
		cut := mustCut(t, "2026-11-10T00:00:00Z")
		if calls := callsAt(t, w, cut, read.function, all); calls != 1 {
			t.Errorf("%s with its items listed calls %s %d times, want once", read.statement, read.function, calls)
		}
		if calls := callsAt(t, w, cut, read.function, read.statement); calls < read.perItem {
			t.Errorf("control: %s without a list calls %s %d times, want at least the %d of its items", read.statement, read.function, calls, read.perItem)
		}
	}
}

var listedReads = []string{
	`select to_jsonb(a)::text from asks a` + asof.ListAsks(`array(select k.id::text from public.asks k)`),
	`select to_jsonb(c)::text from comments c` + asof.ListComments(`array(select k.id::text from public.comments k)`),
}

func TestAReadThatListsItsAsksGroupsNoEventAfterTheCut(t *testing.T) {
	t.Parallel()
	w := openIndexedReads(t)
	const asks = 400
	grouped := func(at string) int {
		t.Helper()
		bound, err := asof.Bind(listedReads[0], mustCut(t, at))
		if err != nil {
			t.Fatalf("Bind(%q): %v", listedReads[0], err)
		}
		rows := 0.0
		for _, node := range explaintest.Nodes(t, explainAsRequest(t, w, "analyze, timing off, format json", bound)) {
			if node.Type == "Append" {
				rows = max(rows, node.Loops*node.Rows)
			}
		}
		return int(rows)
	}
	if rows := grouped("2026-11-01T00:00:00Z"); rows != asks {
		t.Errorf("a read of %d asks from before their first event groups %d rows, want the %d ids alone", asks, rows, asks)
	}
	if rows := grouped("2026-11-10T00:00:00Z"); rows < 2*asks {
		t.Errorf("control: a read of %d asks from after their events groups %d rows, want an event of each beside its id", asks, rows)
	}
}

// Holds from PostgreSQL 18.7 on. An older server also searches an index past a policy with a value that a leaky
// function takes from an outer row, so there this test passes whatever form the shadows have.
func TestAReadThatListsItsItemsReadsTheirEventsByID(t *testing.T) {
	t.Parallel()
	w := openIndexedReads(t)
	cut := mustCut(t, "2026-11-10T00:00:00Z")
	for _, statement := range listedReads {
		bound, err := asof.Bind(statement, cut)
		if err != nil {
			t.Fatalf("Bind(%q): %v", statement, err)
		}
		requireEventsReadByID(t, planAsRequest(t, w, bound), statement)
	}
}

// Holds from PostgreSQL 18.7 on, as the test above. What an owner function reads cannot be told from the counters here,
// since the statement reads events too: storetest's catalogue of owner functions proves that by calls of their own.
func TestAReadThatListsItsItemsLosesNoIndexSearchAsARequest(t *testing.T) {
	t.Parallel()
	w := openIndexedReads(t)
	request := storetest.Request(t, w.database)
	const at = "2026-11-10T00:00:00Z"
	ctx, sent := storetest.WithOwnRequestStatements(store.WithViewer(atCut(t, at),
		store.Viewer{Sees: []string{"IDX"}, Person: "alice", Open: true}))
	const asked = `array(select k.id from public.asks k)`
	for _, statement := range append(slices.Clone(listedReads),
		`select f.session_id from (`+asof.AskFollowersAt(asked, mustCut(t, at).Literal())+`) f`,
		`select f.session_id from ask_followers f where f.ask_id = any(`+asked+`)`,
	) {
		rows, err := request.Pool.Query(ctx, statement)
		if err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
		if lines, err := pgx.CollectRows(rows, pgx.RowTo[string]); err != nil || len(lines) == 0 {
			t.Fatalf("%s answers %d rows (%v), want some", statement, len(lines), err)
		}
	}
	for _, fault := range sent.LostIndexes(t) {
		if fault.Function != "" && fault.Refused != nil {
			continue
		}
		t.Errorf("a request loses an index search: %v", fault)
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
