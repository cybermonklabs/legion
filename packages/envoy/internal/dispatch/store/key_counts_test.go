//go:build testhooks

package store

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/testwait"
)

func testKeyCounter() KeyCounter {
	return NewKeyCounter(clock.Real(), slog.New(slog.DiscardHandler), 1)
}

func keyCountConn(t *testing.T, database *Store) *pgx.Conn {
	t.Helper()
	conn, err := database.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Release)
	return conn.Conn()
}

func TestTheKeyCountsNameEachTableThatHoldsAWrongKey(t *testing.T) {
	t.Parallel()
	const file = "50000000-0000-4000-8000-000000000001"
	copiesOfAComment := []string{"comment_block_state", "user_threads"}
	database := openTestStore(t)
	if err := database.NameKeyFillSteps(t.Context()); err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, `update key_fills set started_at = now(), done_at = now()`)
	seedIssuesUnderTheirProject(t, database)
	for _, statement := range []string{
		`insert into comments (issue_key, author, body) values ('KEYCASE-1', '{"kind":"user","id":"carol"}', 'counted')`,
		`insert into issue_links (issue_key, target_key, kind) values ('KEYCASE-1', 'KEYCASE-2', 'blocked_by')`,
		`insert into artifacts (id, session_id, slug, name, kind, created_by) values ('` + file + `', 'ses', 'notes', 'notes.md', 'doc', '{"kind":"session","id":"ses"}')`,
		`insert into artifact_versions (artifact_id, number, markdown, authors) values ('` + file + `', 1, '# Notes', '[{"kind":"session","id":"ses","project":"SEEDB"}]')`,
	} {
		contentExec(t, database, statement)
	}
	conn := keyCountConn(t, database)
	for _, fault := range []struct {
		name, table, change string
		want                [4]int64
		copies              []string
	}{
		{name: "no fault"},
		{"another project than the parent's", "comments", `update comments set project_key = 'SEEDB'`, [4]int64{0, 1, 0, 0}, copiesOfAComment},
		{"no key", "comments", `update comments set project_key = null`, [4]int64{0, 1, 0, 0}, copiesOfAComment},
		{"another second project than the target's", "issue_links", `update issue_links set target_project_key = 'ALPHA'`, [4]int64{0, 1, 0, 0}, nil},
		{"another project than its last writer names", "artifact_versions", `update artifact_versions set project_key = 'SEEDA'`, [4]int64{0, 0, 1, 0}, []string{"artifacts"}},
	} {
		tx, err := conn.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		want := map[string][4]int64{}
		if fault.table != "" {
			want[fault.table] = fault.want
			for _, table := range fault.copies {
				want[table] = [4]int64{0, 1, 0, 0}
			}
			for _, statement := range []string{
				`alter table ` + fault.table + ` drop constraint if exists ` + fault.table + `_row_security_key_check`,
				`set local session_replication_role = replica`, fault.change,
			} {
				if _, err := tx.Exec(t.Context(), statement); err != nil {
					t.Fatalf("%s: %s: %v", fault.name, statement, err)
				}
			}
		}
		found := map[string][4]int64{}
		for _, table := range KeyCountTables() {
			count, err := testKeyCounter().Count(t.Context(), conn, table)
			if err != nil {
				t.Fatalf("%s: %v", fault.name, err)
			}
			if count.Wrong() {
				found[table] = [4]int64{count.Unfinished, count.Differs, count.Elsewhere, count.Unjudged}
			}
		}
		if !maps.Equal(found, want) {
			t.Errorf("%s: the counts find %v, want %v", fault.name, found, want)
		}
		if err := tx.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}

type callingClock struct {
	clock.Clock
	readings int
	at       map[int]func()
}

func (c *callingClock) Now() time.Time {
	c.readings++
	if call := c.at[c.readings]; call != nil {
		call()
	}
	return c.Clock.Now()
}

func wrongRowThatMoves(t *testing.T) (database *Store, move func()) {
	t.Helper()
	database = openTestStore(t)
	seedContentProjects(t, database)
	comments := func(from, to int) {
		t.Helper()
		contentExec(t, database, `insert into comments (issue_key, author, body)
			select 'KEYCASE-1', '{"kind":"user","id":"carol"}', i || repeat('x', 1500) from generate_series($1::int, $2::int) i`, from, to)
	}
	withoutTriggers := func(statement string) {
		t.Helper()
		if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
				return err
			}
			_, err := tx.Exec(t.Context(), statement)
			return err
		}); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	block := func() (block int64) {
		t.Helper()
		if err := database.Pool.QueryRow(t.Context(), `select (ctid::text::point)[0]::bigint from comments where project_key = 'SEEDB'`).Scan(&block); err != nil {
			t.Fatal(err)
		}
		return block
	}
	changeRow(t, database, `alter table comments drop constraint if exists comments_row_security_key_check`)
	comments(1, 40)
	withoutTriggers(`update comments set project_key = 'SEEDB', id = 'ffffffff-ffff-4fff-bfff-ffffffffffff' where body like '20x%'`)
	comments(41, 60)
	withoutTriggers(`delete from comments where ctid < '(2,0)' or ctid >= (select format('(%s,0)', max((ctid::text::point)[0]))::tid from comments)`)
	changeRow(t, database, `vacuum comments`)
	return database, func() {
		t.Helper()
		from := block()
		withoutTriggers(`update comments set body = body || 'moved' where project_key = 'SEEDB'`)
		if to := block(); from < 2 || to >= 2 {
			t.Errorf("the update moved the wrong row from block %d to block %d, want it to move into the first two", from, to)
		}
	}
}

func TestTheKeyCountFindsAWrongRowThatMovesBehindIt(t *testing.T) {
	t.Parallel()
	database, move := wrongRowThatMoves(t)
	counter := testKeyCounter()
	counter.Clock, counter.Rows = &callingClock{Clock: clock.Real(), at: map[int]func(){4: move}}, 12
	count, err := counter.Count(t.Context(), keyCountConn(t, database), "comments")
	if err != nil {
		t.Fatal(err)
	}
	if count.Differs != 1 {
		t.Errorf("the count finds %d wrong rows, want the one that moved to the start of the table", count.Differs)
	}
}

func TestTheKeyCountAsksAStepAgainForARowThatMovedBehindIt(t *testing.T) {
	t.Parallel()
	database, move := wrongRowThatMoves(t)
	counter := testKeyCounter()
	counter.Clock, counter.Blocks = &callingClock{Clock: clock.Real(), at: map[int]func(){3: move}}, 2
	step := keyFill{table: "comments", picked: "wrong", picks: `with wrong as (
		select from public.comments t where t.ctid >= $1::tid and t.ctid < $2::tid and t.project_key = 'SEEDB')`}
	behind, _, err := counter.behind(t.Context(), keyCountConn(t, database), &KeyCount{Table: "comments"}, step)
	if err != nil {
		t.Fatal(err)
	}
	if behind != 1 {
		t.Errorf("the step would change %d rows, want the one that moved into blocks already read", behind)
	}
}

func TestACancelledRangeOfTheKeyCountIsReadAgain(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, lockTimeout string
		statement         time.Duration
	}{
		{"its time is up", "0", 500 * time.Millisecond},
		{"somebody holds the lock", "300ms", 10 * time.Second},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			testCancelledRange(t, c.lockTimeout, c.statement)
		})
	}
}

func testCancelledRange(t *testing.T, lockTimeout string, statement time.Duration) {
	t.Helper()
	database := openTestStore(t)
	seedContentProjects(t, database)
	contentExec(t, database, `insert into comments (issue_key, author, body) values ('KEYCASE-1', '{"kind":"user","id":"carol"}', 'counted')`)
	holder, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	holding := &callingClock{Clock: clock.Real()}
	holding.at = map[int]func(){
		2: func() {
			if _, err := holder.Exec(context.Background(), `lock table comments in access exclusive mode`); err != nil {
				t.Error(err)
			}
		},
		3: func() {
			if err := holder.Rollback(context.Background()); err != nil {
				t.Error(err)
			}
		},
	}
	counter := testKeyCounter()
	counter.Clock, counter.Statement = holding, statement
	conn := keyCountConn(t, database)
	if _, err := conn.Exec(t.Context(), `select set_config('lock_timeout', $1, false)`, lockTimeout); err != nil {
		t.Fatal(err)
	}
	count, err := counter.Count(t.Context(), conn, "comments")
	if err != nil {
		t.Fatal(err)
	}
	if count.Repeated == 0 || count.Rows != 1 || count.Wrong() {
		t.Errorf("after a cancelled range the count is %+v, want its one row, no wrong key, and the range sent again", count)
	}
}

// TestTheKeyCountLeavesAMessageWhereItsAgentWroteIt: the message stays with an agent that had no project when it wrote,
// also once the agent has one.
func TestTheKeyCountLeavesAMessageWhereItsAgentWroteIt(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedIssuesUnderTheirProject(t, database)
	messagesAlone(t, database)
	changeRow(t, database, `insert into key_fills (table_name, started_at) values ('messages', now()) on conflict (table_name) do update set started_at = excluded.started_at`)
	contentExec(t, database, `insert into agent_sessions (id, target_project_keys) values ('placed-later', '{}')`)
	contentExec(t, database, `insert into messages (author, body, target) values ('{"kind":"session","id":"placed-later"}', 'before', 'person:alice')`)
	contentExec(t, database, `update agent_sessions set project_key = 'SEEDA', placed_by_broker = true where id = 'placed-later'`)
	contentExec(t, database, `insert into messages (author, body, target) values ('{"kind":"session","id":"placed-later"}', 'after', 'person:alice')`)
	contentWant(t, database, `select string_agg(body || ' ' || coalesce(project_key, owner), ', ' order by body) from messages`, "after SEEDA, before session:placed-later")
	conn := keyCountConn(t, database)
	for _, table := range KeyCountTables() {
		count, err := testKeyCounter().Count(t.Context(), conn, table)
		if err != nil {
			t.Fatal(err)
		}
		if count.Wrong() || table == "messages" && count.Rows != 2 {
			t.Errorf("the count is %+v, want no wrong key, and both messages read", count)
		}
	}
}

// TestTheKeyCountTakesAClosedAnswerForRight: the fill closes the rows of an answer that nobody can place, so that only a
// reader of every project sees them, and such a row is finished.
func TestTheKeyCountTakesAClosedAnswerForRight(t *testing.T) {
	t.Parallel()
	const request = "9e000000-0000-4000-8000-000000000001"
	database := openTestStore(t)
	plant(t, database, "projects", map[string]any{"key": "HOME"})
	plant(t, database, "issues", map[string]any{"key": "HOME-1", "project_key": "HOME", "number": 1, "claimed_by": map[string]any{"kind": "session", "id": "holder"}, "claimed_at": "2001-01-01T00:00:00Z"})
	plant(t, database, "going_requests", map[string]any{"id": request, "author": map[string]any{"kind": "user", "id": "carol"}, "project": "HOME", "words": "who holds it?"})
	plant(t, database, "going_request_sources", map[string]any{"request_id": request, "kind": "issue", "item_id": "HOME-1"})
	plant(t, database, "going_events", map[string]any{"request_id": request, "sequence": 1, "name": "text", "data": map[string]any{"text": "the holder"}})
	conn := keyCountConn(t, database)
	wrong := func() map[string]string {
		t.Helper()
		found := map[string]string{}
		for _, table := range KeyCountTables() {
			count, err := testKeyCounter().Count(t.Context(), conn, table)
			if err != nil {
				t.Fatal(err)
			}
			if count.Wrong() {
				found[table] = count.Found()
			}
		}
		return found
	}
	before := wrong()
	for _, table := range []string{"going_events", "going_request_sources", "going_requests"} {
		if !strings.Contains(before[table], ", 1 with other keys than the fill would give, ") {
			t.Errorf("%s before the fill: the count says %q, want the row that the fill has still to close", table, before[table])
		}
	}
	if err := database.fillKeys(testwait.Context(t), discardLog, RowSecurityClasses, rowSecurityKeyFills()); err != nil {
		t.Fatal(err)
	}
	if found := wrong(); len(found) != 0 {
		t.Errorf("once the fill has closed what nobody can place, the count says %v, want nothing wrong", found)
	}
}

type tickingClock struct {
	clock.Clock
	now   time.Time
	slept []time.Duration
}

func (c *tickingClock) Now() time.Time {
	c.now = c.now.Add(time.Second)
	return c.now
}

func (c *tickingClock) Sleep(_ context.Context, d time.Duration) error {
	c.slept = append(c.slept, d)
	return nil
}

func TestTheKeyCountKeepsToItsShareOfTheTime(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	conn := keyCountConn(t, database)
	for _, c := range []struct {
		duty float64
		want []time.Duration
	}{{1, nil}, {0.25, []time.Duration{3 * time.Second}}} {
		ticking := &tickingClock{Clock: clock.Real()}
		if _, err := NewKeyCounter(ticking, slog.New(slog.DiscardHandler), c.duty).Count(t.Context(), conn, "issues"); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(ticking.slept, c.want) {
			t.Errorf("with a duty of %v the counter sleeps %v after a range of one second, want %v", c.duty, ticking.slept, c.want)
		}
	}
}

// TestTheKeyCountReadsEveryRow: a table without partitions stands in no list of partitions, and its rows are read all the same.
func TestTheKeyCountReadsEveryRow(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	contentExec(t, database, `insert into comments (issue_key, author, body)
		select 'KEYCASE-1', '{"kind":"user","id":"carol"}', i || repeat('x', 1500) from generate_series(1, 60) i`)
	changeRow(t, database, `vacuum analyze comments`)
	conn := keyCountConn(t, database)
	for table, want := range map[string]int64{"comments": 60, "issues": 2} {
		count, err := testKeyCounter().Count(t.Context(), conn, table)
		if err != nil || count.Rows != want || table == "comments" && count.Expected != want {
			t.Errorf("the count is %+v (%v), want %d rows", count, err, want)
		}
	}
	changeRow(t, database, `alter table comments rename to comments_plain`)
	changeRow(t, database, `create table comments (like comments_plain) partition by hash (id)`)
	changeRow(t, database, `create table comments_0 partition of comments for values with (modulus 2, remainder 0)`)
	changeRow(t, database, `create table comments_1 partition of comments for values with (modulus 2, remainder 1)`)
	changeRow(t, database, `insert into comments select * from comments_plain`)
	changeRow(t, database, `update comments_1 set project_key = 'SEEDB' where id = (select min(id::text)::uuid from comments_1)`)
	if count, err := testKeyCounter().Count(t.Context(), conn, "comments"); err != nil || count.Rows != 60 || count.Differs != 1 {
		t.Errorf("the count of a table with two partitions is %+v (%v), want 60 rows of both and the wrong key in one", count, err)
	}
}

func TestTheKeyCountRestsAfterACancelledStatementToo(t *testing.T) {
	t.Parallel()
	ticking := &tickingClock{Clock: clock.Real()}
	reads, count := 0, KeyCount{Table: "issues"}
	err := NewKeyCounter(ticking, slog.New(slog.DiscardHandler), 0.25).paced(t.Context(), &count, 4, 8, func() string { return "from the start" }, func(int64) (bool, error) {
		if reads++; reads == 1 {
			return false, &pgconn.PgError{Code: pgerrcode.QueryCanceled}
		}
		return true, nil
	})
	if want := []time.Duration{3 * time.Second, 3 * time.Second}; err != nil || count.Repeated != 1 || !slices.Equal(ticking.slept, want) {
		t.Errorf("with a duty of a quarter, a cancelled statement and its repetition of one second each: slept %v, %d repeated (%v), want %v and 1", ticking.slept, count.Repeated, err, want)
	}
}

func TestTheKeyCountLooksAtTheServersBetweenTwoPagesOfSessions(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	contentExec(t, database, `insert into agent_sessions (id, target_project_keys) values ('long', '{SEEDA}')`)
	contentExec(t, database, `insert into events (type, actor, payload, notify, seq) select 'agent.note', '{"kind":"session","id":"long"}', '{}', false, i from generate_series(1, $1::bigint) i`, sessionPageEntries+1)
	conn := keyCountConn(t, database)
	step := keyFill{table: "agent_sessions", places: sessionsToPlace}
	looks, seen := 0, errors.New("an older server")
	look := func(context.Context) error { looks++; return nil }
	if rows, _, err := step.leftBehind(t.Context(), conn, look, "(0,0)", "(1024,0)"); err != nil || rows != 0 || looks != 1 {
		t.Errorf("a session with one entry more than a page: %d rows and %d looks (%v), want none and one look between both pages", rows, looks, err)
	}
	if _, _, err := step.leftBehind(t.Context(), conn, func(context.Context) error { return seen }, "(0,0)", "(1024,0)"); !errors.Is(err, seen) {
		t.Errorf("an older server between two pages: %v, want it to end the count", err)
	}
}

func TestARowThatNoStepKnowsHoldsTheCountUpOnlyUntilItIsFinished(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	if err := database.NameKeyFillSteps(t.Context()); err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, `with ended as (update key_fills set started_at = now(), done_at = now()) update key_fill_control set paused = false`)
	for _, c := range []struct {
		done string
		want []string
	}{
		{"null", []string{"the key fill of going_tables_closed, a step of another release, has not ended"}},
		{"now()", []string{}},
	} {
		changeRow(t, database, `insert into key_fills (table_name, done_at) values ('going_tables_closed', `+c.done+`) on conflict (table_name) do update set done_at = excluded.done_at`)
		if left, err := KeyFillsLeft(t.Context(), database.Pool); err != nil || !slices.Equal(left, c.want) {
			t.Errorf("with going_tables_closed done at %s the fill has left %q (%v), want %q", c.done, left, err, c.want)
		}
	}
}

// TestTheKeyCountReadsATableInPages: every page begins behind the last row of the one before, with a key of one column and of
// several, and a cancelled page is halved and begins at the same row.
func TestTheKeyCountReadsATableInPages(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	contentExec(t, database, `insert into comments (issue_key, author, body) select 'KEYCASE-1', '{"kind":"user","id":"carol"}', i::text from generate_series(1, 23) i`)
	contentExec(t, database, `insert into comment_mentions (comment_id, target, delivery) select id, target, 'steer' from comments, unnest(array['role:a', 'role:b', 'role:c']) target`)
	conn := keyCountConn(t, database)
	for table, want := range map[string]int64{"comments": 23, "comment_mentions": 69} {
		for _, rows := range []int64{1, 2, 5, want - 1, want, want + 1} {
			counter := testKeyCounter()
			counter.Rows = rows
			if count, err := counter.Count(t.Context(), conn, table); err != nil || count.Rows != want || count.Wrong() {
				t.Errorf("%s in pages of %d rows at first: the count is %+v (%v), want %d right rows", table, rows, count, err, want)
			}
		}
	}
}

type steppingClock struct {
	clock.Clock
	now time.Time
}

func (c *steppingClock) Now() time.Time { return c.now }

func (c *steppingClock) Sleep(_ context.Context, d time.Duration) error {
	c.now = c.now.Add(d)
	return nil
}

func TestTheCountWaitsUntilTheReplicaShowsItsStart(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 30, 16, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name     string
		replica  bool
		replayed func(waited time.Duration) *time.Time
		waits    time.Duration
		says     string
	}{
		{"a primary", false, func(time.Duration) *time.Time { return nil }, 0, ""},
		{"a replica that has replayed the start", true, func(time.Duration) *time.Time { return new(start.Add(replayMargin)) }, 0, ""},
		{"a replica that comes up to it", true, func(waited time.Duration) *time.Time { return new(start.Add(waited - 3*time.Second)) }, 3*time.Second + replayMargin, ""},
		{"a replica that stands still", true, func(time.Duration) *time.Time { return new(start.Add(-time.Minute)) }, time.Minute, "after 1m0s it shows commits up to 2026-12-30T15:59:00Z, and the start was 2026-12-30T16:00:00Z"},
		{"a replica that shows no commit", true, func(time.Duration) *time.Time { return nil }, time.Minute, "after 1m0s it shows nothing yet"},
	} {
		stepping := &steppingClock{now: start}
		err := awaitReplay(t.Context(), stepping, time.Minute, start, func() (bool, *time.Time, error) {
			return c.replica, c.replayed(stepping.now.Sub(start)), nil
		})
		if waited := stepping.now.Sub(start); waited != c.waits || (c.says == "") != (err == nil) || err != nil && (!errors.Is(err, ErrReplicaBehind) || !strings.Contains(err.Error(), c.says)) {
			t.Errorf("%s: the count waits %s and gets %v, want %s and %q", c.name, waited, err, c.waits, c.says)
		}
	}
}

// TestTheKeyCountFindsWhatAnOlderServerLeftAndAReceiptOnceItsDeliveryIsRight: after the fill has ended, a server that records no session's use writes. The
// control is each table's other numbers, which are 0: nothing else in the count sees these rows.
func TestTheKeyCountFindsWhatAnOlderServerLeftAndAReceiptOnceItsDeliveryIsRight(t *testing.T) {
	t.Parallel()
	const id = "9f000000-0000-4000-8000-000000000005"
	database := openTestStore(t)
	seedIssuesUnderTheirProject(t, database)
	messagesAlone(t, database)
	fillClock(t, database)
	fill := func() {
		t.Helper()
		if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, rowSecurityKeyFills()); err != nil {
			t.Fatal(err)
		}
	}
	record := func(use SessionUse) {
		t.Helper()
		use.Person, use.Broker = "carol", true
		if _, err := RecordSessionUse(t.Context(), database.Pool, use); err != nil {
			t.Fatal(err)
		}
	}
	conn := keyCountConn(t, database)
	counts := func(when string, want map[string]int64) {
		t.Helper()
		behind := map[string]int64{}
		for _, table := range KeyCountTables() {
			count, err := testKeyCounter().Count(t.Context(), conn, table)
			if err != nil {
				t.Fatalf("%s: %v", when, err)
			}
			if count.Behind != 0 {
				behind[table] = count.Behind
			}
			if count.Wrong() != (count.Behind != 0) {
				t.Errorf("%s: the count of %s is %+v, want no other wrong key", when, table, count)
			}
		}
		if !maps.Equal(behind, want) {
			t.Errorf("%s: the steps would still change %v, want %v", when, behind, want)
		}
	}
	fill()
	counts("after the fill", map[string]int64{})

	record(SessionUse{Session: "unplaced", Projects: []string{"ALPHA", "SEEDB"}})
	for _, statement := range []string{
		`insert into messages (id, author, body, target) values ($1, '{"kind":"user","id":"carol"}', 'Can this ship?', 'person:dave')`,
		`insert into message_deliveries (message_id, attempt, delivery, session_id, state, error) values ($1, 1, 'steer', 'the addressee', 'failed', 'Words of the agent')`,
		`insert into comments (id, issue_key, author, body) values ($1, 'KEYCASE-1', '{"kind":"user","id":"carol"}', 'A note')`,
		`insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, error) values ($1, 'role:tester', 1, 'steer', 'the addressee', 'failed', 'Words of the agent')`,
		`insert into events (type, issue_key, seq, actor, payload, notify)
			select kind || '.delivery', case kind when 'comment' then 'KEYCASE-1' end, 1000 + row_number() over (), '{"kind":"session","id":"late"}',
				jsonb_build_object(kind || '_id', $1::text, 'target', 'role:tester', 'attempt', 1, 'state', 'failed', 'error', 'Words of the agent'), false
			from unnest(array['message', 'comment']) kind`,
		`insert into asks (id, issue_key, author, question) values ($1, 'KEYCASE-1', '{"kind":"user","id":"carol"}', 'Which store?')`,
		`insert into definitions (id, person, ask_id, words, writer, agent_question, agent_answer, agent_answered_at)
			values ($1, 'carol', $1, '{store}', 'late', 'What is the store?', 'Words of the agent', now())`,
		`insert into session_titles (session_id, title, titled_at) select 'late', 'A title ' || left($1::text, 2), '2026-12-30'`,
		`insert into events (type, issue_key, seq, actor, payload, notify, created_at)
			select 'issue.updated', 'KEYCASE-1', 1100 + place, actor::jsonb || jsonb_build_object('written', left($1::text, 2)), '{}', false, at::timestamptz
			from (values (1, '{"kind":"session","id":"late","origin":{"session_title":"A title 9f"}}', '2026-12-30'),
				(2, '{"kind":"session","id":"unplaced","project":"SEEDB"}', now()::text),
				(3, '{"kind":"session","id":"unrecorded"}', now()::text)) entry (place, actor, at)`,
	} {
		contentExec(t, database, statement, id)
	}
	record(SessionUse{Session: "late", Project: "SEEDB", Projects: []string{"SEEDB"}})
	counts("after the older server", map[string]int64{"agent_sessions": 2, "comment_deliveries": 1, "definitions": 1, "message_deliveries": 1, "session_titles": 1})
	changeRow(t, database, `update key_fills set next_block = 0, stale = 0, done_at = null where table_name in ('comment_deliveries_error_author', 'message_deliveries_error_author')`)
	fill()
	counts("after the deliveries were repaired", map[string]int64{"agent_sessions": 2, "definitions": 1, "events": 2, "session_titles": 1})
	answer := faultCount(t, conn, "definitions")
	if err := runScript(t.Context(), database, KeyRepair("definitions", answer.Some)); err != nil || len(answer.Some) != 1 {
		t.Errorf("repair the answer that the count shows as %q: %v", answer.Some, err)
	}
	counts("after the printed repair of the answer alone", map[string]int64{"agent_sessions": 2, "events": 2, "session_titles": 1})
	beginStepsAgain(t, database)
	fill()
	counts("after the steps ran again", map[string]int64{})
}

// TestTheKeyCountFindsALaterProjectOfASession: a request goes on although the use of its session could not be recorded, so
// its entry names a project that the session's list lacks. Whoever sees the list's projects could read what it wrote there.
func TestTheKeyCountFindsALaterProjectOfASession(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	fillClock(t, database)
	fill := func() {
		t.Helper()
		if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, rowSecurityKeyFills()); err != nil {
			t.Fatal(err)
		}
	}
	fill()
	if _, err := RecordSessionUse(t.Context(), database.Pool, SessionUse{Session: "known", Person: "carol", Project: "ALPHA", Projects: []string{"ALPHA"}, Broker: true}); err != nil {
		t.Fatal(err)
	}
	conn := keyCountConn(t, database)
	behind := func(when string, want int64) {
		t.Helper()
		if count, err := testKeyCounter().Count(t.Context(), conn, "agent_sessions"); err != nil || count.Behind != want || count.Wrong() != (want != 0) {
			t.Errorf("%s: the count is %+v (%v), want %d sessions whose list lacks a project", when, count, err, want)
		}
	}
	contentExec(t, database, `insert into events (type, issue_key, seq, actor, payload, notify) values ('issue.updated', 'KEYCASE-1', 2001, '{"kind":"session","id":"known","project":"ALPHA"}', '{}', false)`)
	behind("after an entry of the session's own project", 0)
	contentExec(t, database, `insert into events (type, issue_key, seq, actor, payload, notify) values ('issue.updated', 'KEYCASE-1', 2002, '{"kind":"session","id":"known","project":"BETA"}', '{}', false)`)
	behind("after an entry of another project", 1)
	beginStepsAgain(t, database)
	fill()
	behind("after the steps ran again", 0)
	contentWant(t, database, `select person || ' ' || array_to_string(target_project_keys, ',') from agent_sessions where id = 'known'`, "carol ALPHA,BETA")
}

func TestTheStepsAfterAnOlderServerBeginAgain(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	if err := database.NameKeyFillSteps(t.Context()); err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, `update key_fills set started_at = '2026-12-29', done_at = '2026-12-30', next_block = 7, stale = 3`)
	begin := func() (steps []string, err error) {
		err = pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
			steps, err = BeginKeyFillsAgain(t.Context(), tx)
			return err
		})
		return steps, err
	}
	pass, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer pass.Rollback(context.WithoutCancel(t.Context()))
	if held, err := duty.TryTransactionLease(t.Context(), pass, KeyFillLease); err != nil || !held {
		t.Fatalf("hold the lease of the key fill: %t (%v)", held, err)
	}
	if begun, err := begin(); !errors.Is(err, ErrKeyFillRuns) || len(begun) != 0 {
		t.Errorf("beside a pass of the fill %v begin again (%v), want a refusal", begun, err)
	}
	if err := pass.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	begun, err := begin()
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(begun)
	var again, kept []string
	var rows int
	if err := database.Pool.QueryRow(t.Context(), `select
			array(select table_name from key_fills where done_at is null and next_block = 0 and stale = 0 and started_at = '2026-12-29' order by table_name collate "C"),
			array(select table_name from key_fills where done_at = '2026-12-30' and next_block = 7 and stale = 3 order by table_name collate "C"),
			(select count(*) from key_fills)`).Scan(&again, &kept, &rows); err != nil {
		t.Fatal(err)
	}
	if want := slices.Sorted(slices.Values(KeyFillStepsToBeginAgain())); !slices.Equal(again, want) || !slices.Equal(begun, want) || len(again)+len(kept) != rows {
		t.Errorf("%d steps begin again (%v, and the function says %v), and %d stay as they were, want %v and the rest", len(again), again, begun, len(kept), want)
	}
	changeRow(t, database, `update key_fills set done_at = '2026-12-30'`)
	changeRow(t, database, `delete from key_fills where table_name = 'session_titles_writer'`)
	if _, err := begin(); err == nil || !strings.Contains(err.Error(), "key_fills does not name session_titles_writer") {
		t.Errorf("with a step without its row the answer is %v, want a refusal that names it", err)
	}
	var left int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from key_fills where done_at is null`).Scan(&left); err != nil || left != 0 {
		t.Errorf("after the refusal %d steps are left (%v), want none begun", left, err)
	}
}

func TestTheKeyCountComparesARowWithWhatPlacedIt(t *testing.T) {
	t.Parallel()
	const (
		file = `insert into artifacts (id, session_id, slug, name, kind, created_by) values ($1, 'host', $2, $2, 'file', $3::jsonb)`
		late = `{"kind":"user","id":"carol","act":{"session":"late"}}`
	)
	database := openTestStore(t)
	seedContentProjects(t, database)
	messagesAlone(t, database)
	changeRow(t, database, `insert into key_fills (table_name, started_at) values ('messages', now()), ('artifacts', now()) on conflict (table_name) do update set started_at = excluded.started_at`)
	contentExec(t, database, `insert into agent_sessions (id, project_key, placed_by_broker, target_project_keys) values ('host', 'SEEDA', true, '{SEEDA}')`)
	contentExec(t, database, `insert into agent_sessions (id, target_project_keys) values ('late', '{}')`)
	contentExec(t, database, `insert into messages (author, body, target) values
		('{"kind":"user","id":"carol"}', 'to an agent', 'session:host'),
		('{"kind":"session","id":"host"}', 'from an agent', 'person:alice'),
		('{"kind":"session","id":"late"}', 'from an agent without a project', 'person:alice'),
		('{"kind":"session","id":"stray","project":"NOWHERE"}', 'from a project that is not there', 'person:alice'),
		('{"kind":"user","id":"carol","project":"SEEDA"}', 'by an older server', 'person:alice')`)
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if err := SetViewer(t.Context(), tx, Viewer{Person: "dave", HeldTo: "SEEDB", Open: true, Sees: []string{"SEEDA", "SEEDB"}}); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), `insert into messages (author, body, target) values ('{"kind":"user","id":"dave"}', 'by a credential', 'person:alice')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	contentExec(t, database, file, "20000000-0000-4000-8000-0000000000a1", "by a person", `{"kind":"user","id":"carol"}`)
	contentExec(t, database, file, "20000000-0000-4000-8000-0000000000a2", "through an agent without a project", late)
	if _, err := RecordSessionUse(t.Context(), database.Pool, SessionUse{Session: "late", Person: "carol", Project: "SEEDB", Projects: []string{"SEEDB"}, Broker: true}); err != nil {
		t.Fatal(err)
	}
	contentExec(t, database, `insert into messages (author, body, target) values ('`+late+`', 'through an agent', 'person:alice')`)
	contentWant(t, database, `select string_agg(body || ': ' || writer_origin || ' ' || coalesce(project_key, 'none'), ', ' order by body collate "C") from messages`,
		"by a credential: credential SEEDB, by an older server: legacy-actor SEEDA, from a project that is not there: missing-project none, from an agent: broker-session SEEDA, from an agent without a project: owner none, through an agent: broker-session SEEDB, to an agent: recipient SEEDA")
	contentWant(t, database, `select string_agg(slug || ': ' || writer_origin || ' ' || coalesce(subject_project, 'none'), ', ' order by slug collate "C") from artifacts`,
		"by a person: conversation SEEDA, through an agent without a project: conversation SEEDA")
	changeRow(t, database, `alter table messages drop constraint if exists messages_row_security_key_check`)
	changeRow(t, database, `alter table artifacts drop constraint if exists artifacts_row_security_key_check`)
	conn := keyCountConn(t, database)
	for _, c := range []struct {
		name, table, move string
		rows, elsewhere   int64
	}{
		{"every message is right, one from before its agent had a project among them", "messages", "", 7, 0},
		{"every file is right, one whose writer got another project later among them", "artifacts", "", 2, 0},
		{"in another project than its writer's credential", "messages", `project_key = 'SEEDA', owner = null, parties = null where body = 'by a credential'`, 7, 1},
		{"in another project than its writer named", "messages", `project_key = 'SEEDB', owner = null, parties = null where body = 'by an older server'`, 7, 1},
		{"in another project than its recipient's", "messages", `project_key = 'SEEDB', owner = null, parties = null where body = 'to an agent'`, 7, 1},
		{"in another project than its agent's", "messages", `project_key = 'SEEDB', owner = null, parties = null where body = 'from an agent'`, 7, 1},
		{"in another project than the agent's through whom a person wrote", "messages", `project_key = 'SEEDA', owner = null, parties = null where body = 'through an agent'`, 7, 1},
		{"in another project than its conversation's", "artifacts", `subject_project = 'SEEDB', owner = null, parties = null where slug = 'by a person'`, 2, 1},
		{"in its writer's project and not in its conversation's", "artifacts", `subject_project = 'SEEDB', owner = null, parties = null where slug = 'through an agent without a project'`, 2, 1},
		{"in a project that its writer did not name", "messages", `project_key = 'SEEDB', owner = null, parties = null where body = 'from a project that is not there'`, 7, 1},
		{"in a project although it belongs to its agent alone", "messages", `project_key = 'SEEDB', owner = null, parties = null where body = 'from an agent without a project'`, 7, 1},
	} {
		tx, err := conn.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
			t.Fatal(err)
		}
		if c.move != "" {
			if tag, err := tx.Exec(t.Context(), `update `+c.table+` set `+c.move); err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("%s: %d rows moved (%v), want one", c.name, tag.RowsAffected(), err)
			}
		}
		count, err := testKeyCounter().Count(t.Context(), conn, c.table)
		if err != nil {
			t.Fatal(err)
		}
		if count.Rows != c.rows || count.Elsewhere != c.elsewhere || count.Wrong() != (c.elsewhere != 0) {
			t.Errorf("%s: the count is %+v, want %d rows, %d of them in another project", c.name, count, c.rows, c.elsewhere)
		}
		if err := tx.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}

func TestTheKeyCountNamesARowWhoseWriterNobodyKnows(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	messagesAlone(t, database)
	beginKeyFills(t, database)
	contentExec(t, database, `insert into agent_sessions (id, project_key, placed_by_broker, target_project_keys) values ('host', 'SEEDA', true, '{SEEDA}')`)
	contentExec(t, database, `insert into session_titles (session_id, title, titled_at) values ('host', 'a title of no entry', now())`)
	contentExec(t, database, `insert into messages (author, body, target) values ('null', 'to a person', 'person:alice'), ('null', 'to an agent', 'session:host')`)
	contentExec(t, database, `insert into artifacts (id, session_id, slug, name, kind, created_by) values ('20000000-0000-4000-8000-0000000000c1', 'host', 'file', 'file', 'file', '{"kind":"user","id":"carol"}')`)
	contentExec(t, database, `insert into artifact_versions (artifact_id, number, content, mime, size, authors) values ('20000000-0000-4000-8000-0000000000c1', 1, '\x61', 'text/plain', 1, '[]')`)
	contentWant(t, database, `select string_agg(origin || ' ' || coalesce(project, 'none'), ', ' order by place) from (
		select 1 as place, writer_origin as origin, project_key as project from session_titles
		union all select 2, writer_origin, project_key from messages where body = 'to a person'
		union all select 3, writer_origin, project_key from messages where body = 'to an agent'
		union all select 4, writer_origin, project_key from artifact_versions) stored`, "unknown none, unknown none, recipient SEEDA, conversation SEEDA")
	conn := keyCountConn(t, database)
	for table, unjudged := range map[string]int64{"session_titles": 1, "messages": 1, "artifact_versions": 0} {
		if count, err := testKeyCounter().Count(t.Context(), conn, table); err != nil || count.Unjudged != unjudged || int64(len(count.SomeUnjudged)) != unjudged || count.Wrong() {
			t.Errorf("rows without a known writer: the count is %+v (%v), want %d of them named and none wrong", count, err, unjudged)
		}
	}
	changeRow(t, database, `alter table messages drop constraint if exists messages_row_security_key_check`)
	for name, change := range map[string]string{
		"in a project":                                    `project_key = 'SEEDB', owner = null, parties = null`,
		"without a word on who decides":                   `writer_decides = null`,
		"in a project, of an origin that nobody has read": `project_key = 'SEEDB', owner = null, parties = null, writer_origin = 'another'`,
	} {
		tx, err := conn.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica; update messages set `+change+` where body = 'to a person'`); err != nil {
			t.Fatal(err)
		}
		if count, err := testKeyCounter().Count(t.Context(), conn, "messages"); err != nil || count.Unjudged != 0 || count.Elsewhere+count.Unfinished != 1 || !count.Wrong() {
			t.Errorf("a row whose writer nobody knows, %s: the count is %+v (%v), want one wrong row", name, count, err)
		}
		if err := tx.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}

func TestARowThatBelongsToItsWriterAloneChangesItsOriginWithItsProject(t *testing.T) {
	t.Parallel()
	const (
		file    = "20000000-0000-4000-8000-0000000000b1"
		late    = `{"kind":"session","id":"late"}`
		version = `insert into artifact_versions (artifact_id, number, content, mime, size, authors) values ($1, $2, '\x61', 'text/plain', 1, jsonb_build_array($3::jsonb))`
	)
	database := openTestStore(t)
	seedContentProjects(t, database)
	messagesAlone(t, database)
	if err := database.NameKeyFillSteps(t.Context()); err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, `update key_fills set started_at = now()`)
	contentExec(t, database, `insert into agent_sessions (id, project_key, placed_by_broker, target_project_keys) values ('host', 'SEEDA', true, '{SEEDA}')`)
	contentExec(t, database, `insert into agent_sessions (id, target_project_keys) values ('late', '{}')`)
	contentExec(t, database, `insert into messages (author, body, target) select '`+late+`', body, 'person:alice' from unnest(array['kept', 'edited', 'on an issue']) body`)
	contentExec(t, database, `insert into artifacts (id, session_id, slug, name, kind, created_by) values ($1, 'late', 'file', 'file', 'file', '`+late+`')`, file)
	contentExec(t, database, version, file, 1, late)
	contentExec(t, database, `insert into session_titles (session_id, title, titled_at) values ('late', 'a title', now())`)
	contentExec(t, database, `insert into events (type, actor, payload, notify, seq) values ('agent.note', '`+late+`', '{}', false, 1), ('user_agent_state.updated', '{"kind":"user","id":"carol"}', '{"session_id":"late"}', false, 2)`)
	contentWant(t, database, `select string_agg(distinct coalesce(writer_origin, 'null') || ' ' || coalesce(project_key, 'none'), ', ') from messages`, "owner none")
	if _, err := RecordSessionUse(t.Context(), database.Pool, SessionUse{Session: "late", Person: "carol", Project: "GAMMA", Projects: []string{"GAMMA"}, Broker: true}); err != nil {
		t.Fatal(err)
	}
	contentExec(t, database, `update messages set body = 'edited later' where body = 'edited'`)
	contentExec(t, database, `update messages set issue_key = 'KEYCASE-1' where body = 'on an issue'`)
	contentExec(t, database, `update artifacts set name = 'renamed' where id = $1`, file)
	contentExec(t, database, version, file, 2, `{"kind":"session","id":"host"}`)
	contentExec(t, database, `update session_titles set writer_actor = '`+late+`' where session_id = 'late'`)
	contentExec(t, database, `update events set payload = '{"edited":true}' where type = 'agent.note'`)
	contentExec(t, database, `update issues set claimed_by = '`+late+`', claimed_at = now() where key = 'KEYCASE-1'`)
	beginStepsAgain(t, database)
	if err := database.fillKeys(testwait.Context(t), discardLog, RowSecurityClasses, rowSecurityKeyFills()); err != nil {
		t.Fatal(err)
	}
	contentWant(t, database, `select string_agg(body || ': ' || writer_origin || ' ' || coalesce(project_key, 'none'), ', ' order by body collate "C") from messages`,
		"edited later: broker-session GAMMA, kept: owner none, on an issue: parent SEEDA")
	contentWant(t, database, `select a.writer_origin || ' ' || coalesce(a.subject_project, 'none') || ', ' || t.writer_origin || ' ' || coalesce(t.project_key, 'none') from artifacts a, session_titles t`, "parent SEEDA, broker-session GAMMA")
	contentWant(t, database, `select string_agg(type || ': ' || writer_origin || ' ' || coalesce(subject_project, 'none'), ', ' order by seq) from events where seq in (1, 2) and issue_key is null`,
		"agent.note: broker-session GAMMA, user_agent_state.updated: owner none")
	conn := keyCountConn(t, database)
	for _, table := range KeyCountTables() {
		if !RowSecurityClasses[table].Writer {
			continue
		}
		if count, err := testKeyCounter().Count(t.Context(), conn, table); err != nil || count.Elsewhere != 0 {
			t.Errorf("after each way into a project the count is %+v (%v), want no row in another project than the one of whoever placed it", count, err)
		}
	}
}

func TestTheKeyCountJudgesARowWhoseWriterNamedNoProjectThatExists(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	messagesAlone(t, database)
	changeRow(t, database, `insert into key_fills (table_name, started_at) values ('messages', now()), ('artifacts', now()) on conflict (table_name) do update set started_at = excluded.started_at`)
	contentExec(t, database, `insert into agent_sessions (id, project_key, placed_by_broker, target_project_keys) values ('host', 'SEEDA', true, '{SEEDA}'), ('other', 'SEEDB', true, '{SEEDB}')`)
	contentExec(t, database, `insert into agent_sessions (id, target_project_keys) values ('late', '{}')`)
	contentExec(t, database, `insert into messages (author, body, target) values
		('{"kind":"session","id":"host","project":"NOWHERE"}', 'agent', 'session:other'),
		('{"kind":"session","id":"late","project":"NOWHERE"}', 'recipient', 'session:other'),
		('{"kind":"session","id":"late","project":"NOWHERE"}', 'none', 'person:alice')`)
	changeRow(t, database, `update projects set visibility = 'private' where key = 'SEEDA'`)
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if err := SetViewer(t.Context(), tx, Viewer{Person: "dave", Open: true, Sees: []string{"SEEDB"}}); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), `insert into artifacts (session_id, slug, name, kind, created_by) values
			('host', 'unseen', 'unseen', 'file', '{"kind":"user","id":"dave"}'),
			('host', 'unseen through an agent', 'unseen through an agent', 'file', '{"kind":"user","id":"dave","act":{"session":"other"}}'),
			('gone', 'absent', 'absent', 'file', '{"kind":"user","id":"dave"}')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := RecordSessionUse(t.Context(), database.Pool, SessionUse{Session: "late", Person: "carol", Project: "GAMMA", Projects: []string{"GAMMA"}, Broker: true}); err != nil {
		t.Fatal(err)
	}
	contentWant(t, database, `select string_agg(body || ': ' || writer_origin || ' ' || coalesce(project_key, 'none'), ', ' order by body collate "C") from messages`,
		"agent: missing-project SEEDA, none: missing-project none, recipient: missing-project SEEDB")
	contentWant(t, database, `select string_agg(slug || ': ' || writer_origin || ' ' || coalesce(subject_project, 'none'), ', ' order by slug collate "C") from artifacts`,
		"absent: absent-session none, unseen: unseen-session none, unseen through an agent: unseen-session SEEDB")
	changeRow(t, database, `alter table messages drop constraint if exists messages_row_security_key_check`)
	changeRow(t, database, `alter table artifacts drop constraint if exists artifacts_row_security_key_check`)
	conn := keyCountConn(t, database)
	counts := func(name, table, prepare, move string, elsewhere int64) {
		t.Helper()
		tx, err := conn.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(context.WithoutCancel(t.Context()))
		for _, statement := range []string{`set local session_replication_role = replica`, prepare, move} {
			if tag, err := tx.Exec(t.Context(), statement); err != nil || statement == move && move != "" && tag.RowsAffected() != 1 {
				t.Fatalf("%s: %s changes %d rows (%v)", name, statement, tag.RowsAffected(), err)
			}
		}
		if count, err := testKeyCounter().Count(t.Context(), conn, table); err != nil || count.Rows != 3 || count.Elsewhere != elsewhere || count.Wrong() != (elsewhere != 0) {
			t.Errorf("%s: the count is %+v (%v), want 3 rows, %d of them in another project", name, count, err, elsewhere)
		}
	}
	const named = `; insert into projects (key, name, default_assignee) values ('NOWHERE', 'nowhere', 'carol')`
	for _, origin := range []string{"missing-project", UnseenSessionOrigin, AbsentSessionOrigin} {
		prepare := `update messages set writer_origin = '` + origin + `'`
		counts(origin+", each row where it belongs", "messages", prepare, "", 0)
		counts(origin+", after a project of that name exists", "messages", prepare+named, "", 0)
		for _, row := range []string{"agent", "recipient", "none"} {
			counts(origin+", the row "+row+" elsewhere", "messages", prepare, `update messages set project_key = 'ALPHA', owner = null, parties = null where body = '`+row+`'`, 1)
		}
	}
	const move = `update artifacts set subject_project = 'SEEDA', owner = null, parties = null where slug = `
	counts("files, each where it belongs", "artifacts", "", "", 0)
	counts("a file in the project of a conversation that its writer may not see", "artifacts", "", move+`'unseen'`, 1)
	counts("such a file through an agent", "artifacts", "", move+`'unseen through an agent'`, 1)
	counts("a file in a project although Dispatch knew no session of its conversation", "artifacts", "", move+`'absent'`, 1)
}

func TestTheKeyCountTellsATableThatIsGoneFromOneThatItCannotRead(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	conn := keyCountConn(t, database)
	changeRow(t, database, `drop table issue_links cascade`)
	if _, err := testKeyCounter().Count(t.Context(), conn, "issue_links"); !errors.Is(err, ErrKeyTableGone) {
		t.Errorf("for a table that is gone the count gives %v, want ErrKeyTableGone", err)
	}
	changeRow(t, database, `drop table issues cascade`)
	if _, err := testKeyCounter().Count(t.Context(), conn, "comments"); err == nil || errors.Is(err, ErrKeyTableGone) || !strings.Contains(err.Error(), "count the keys of comments") {
		t.Errorf("for a table whose source is gone the count gives %v, want an error that names comments, since nobody has judged its rows", err)
	}
}

// TestTheKeyCountNamesATableThatItDoesNotKnow: a table that gets a column for a key is named until the list has it, or until
// its class says that no policy reads a key there.
func TestTheKeyCountNamesATableThatItDoesNotKnow(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	named := func() []string {
		t.Helper()
		names, err := KeyTablesNotCounted(t.Context(), database.Pool)
		if err != nil {
			t.Fatal(err)
		}
		return names
	}
	before := named()
	for _, name := range before {
		if table, found := RowSecurityClasses[name]; !found || !table.Keyed() || slices.Contains(KeyCountTables(), name) {
			t.Errorf("%s is named, although the count reads it or its class says that it holds no key", name)
		}
	}
	changeRow(t, database, `create table new_and_keyed (id bigint primary key, project_key text)`)
	changeRow(t, database, `create table new_and_plain (id bigint primary key, note text)`)
	if got, want := named(), slices.Sorted(slices.Values(append(slices.Clone(before), "new_and_keyed"))); !slices.Equal(slices.Sorted(slices.Values(got)), want) {
		t.Errorf("with a new table the count names %q, want also new_and_keyed and not new_and_plain", got)
	}
}

// TestANamedTableIsCountedOnceItsKeysStay takes the keys from every row and fills them step by step. As soon as
// KeyFillsLeftOf lets a table be counted, its rows have the keys that they have after the whole fill. The count itself is asked
// where another table's step was the last that the table waited for.
func TestANamedTableIsCountedOnceItsKeysStay(t *testing.T) {
	t.Parallel()
	catalog := openOldCatalog(t)
	if err := pgx.BeginFunc(t.Context(), catalog.database.Pool, func(tx pgx.Tx) error {
		return inReplicaRole(t.Context(), tx, append(catalog.takeEveryKey(), `delete from public.key_fills`)...)
	}); err != nil {
		t.Fatal(err)
	}
	conn := keyCountConn(t, catalog.database)
	keysOf := func(name string) string {
		t.Helper()
		var keys []json.RawMessage
		if read := catalog.read(t, conn, name).keys; read != "" {
			if err := json.Unmarshal([]byte(read), &keys); err != nil {
				t.Fatal(err)
			}
		}
		slices.SortFunc(keys, func(a, b json.RawMessage) int { return bytes.Compare(a, b) })
		return fmt.Sprintf("%s", keys)
	}
	type judgement struct {
		after, keys string
		count       *KeyCount
	}
	early, waits := map[string]judgement{}, map[string][]string{}
	for _, name := range catalog.tables {
		waits[name] = nil
	}
	for _, fill := range rowSecurityKeyFills() {
		step := cmp.Or(fill.progress, fill.table)
		if err := catalog.database.fillKeys(t.Context(), discardLog, RowSecurityClasses, []keyFill{fill}); err != nil {
			t.Fatal(err)
		}
		for name, left := range waits {
			if left != nil && !slices.Contains(left, "the key fill of "+step+" has not ended") {
				continue
			}
			left, err := KeyFillsLeftOf(t.Context(), conn, []string{name})
			if err != nil {
				t.Fatal(err)
			}
			if waits[name] = left; len(left) == 0 {
				first := judgement{after: step, keys: keysOf(name)}
				if fill.table != name {
					count := faultCount(t, conn, name)
					first.count = &count
				}
				early[name] = first
				delete(waits, name)
			}
		}
	}
	for name, left := range waits {
		t.Errorf("%s cannot be counted after the whole fill, because of %q", name, left)
	}
	asked := 0
	for name, first := range early {
		if last := keysOf(name); last != first.keys {
			t.Errorf("%s could be counted after the step %s, and the fill has changed its keys since:\n%s\nthen\n%s", name, first.after, first.keys, last)
		}
		if first.count == nil {
			continue
		}
		asked++
		if last := faultCount(t, conn, name).Found(); last != first.count.Found() {
			t.Errorf("%s was counted after the step %s with %s, and after the whole fill with %s", name, first.after, first.count.Found(), last)
		}
	}
	if asked == 0 {
		t.Error("no table waits for another table's step, so nothing shows that the count is right then")
	}
}

func TestANamedTableWaitsForTheStepsOfItsKeys(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	changeRow(t, database, `delete from key_fills`)
	for _, c := range []struct {
		name, left string
		tables     []string
		want       []string
	}{
		{"every step", "table_name is not null", []string{"projects"}, []string{"the key fill of projects has not ended", "the key fill of a_later_step, a step of another release, has not ended"}},
		{"another table's step", "table_name = 'comments'", []string{"issues", "issue_links"}, nil},
		{"its own step", "table_name = 'issue_links'", []string{"issues", "issue_links"}, []string{"the key fill of issue_links has not ended"}},
		{"the step of its source", "table_name = 'issues'", []string{"issue_links"}, []string{"the key fill of issues has not ended"}},
		{"the release pass of the moved posts", "table_name = 'moved_post_writers'", []string{"issue_links"}, nil},
		{"the release pass that writes to its source", "table_name = 'moved_post_writers'", []string{"comment_blocks", "issue_links"}, []string{"the release pass moved-post-writers-copy left something open (moved_post_writers in key_fills), and the next release runs it again"}},
		{"a step that only another release knows", "table_name = 'a_later_step'", []string{"issue_links"}, []string{"the key fill of a_later_step, a step of another release, has not ended"}},
	} {
		if err := database.NameKeyFillSteps(t.Context()); err != nil {
			t.Fatal(err)
		}
		changeRow(t, database, `update key_fill_control set paused = true`)
		changeRow(t, database, `insert into key_fills (table_name) values ('a_later_step'), ('moved_post_writers') on conflict (table_name) do nothing`)
		changeRow(t, database, `update key_fills set started_at = now(), done_at = case when `+c.left+` then null else now() end`)
		if left, err := KeyFillsLeftOf(t.Context(), database.Pool, c.tables); err != nil || !slices.Equal(left, c.want) {
			t.Errorf("before %s has ended, %q wait for %q (%v), want %q", c.name, c.tables, left, err, c.want)
		}
	}
}

// withoutRuleYet names the tables that need keys by their class and have no active rule, by what ends that.
// It stops further ones: a name only ever leaves it.
var withoutRuleYet = map[string][]string{
	"https://github.com/cybermonklabs/legion/pull/17900 brings their keys": {
		"graph_nodes", "graph_tuples", "issue_resolved", "merge_window_stack_lending", "message_block_refs",
		"priority_members", "pull_request_heads", "repo_projects",
	},
	"they become views": {
		"priority_nodes", "priority_tuples", "workflow_nodes", "workflow_tuples",
	},
	"they are deleted": {
		"ask_block_refs", "block_refs", "comment_block_refs", "delivery_changes",
		"delivery_pull_requests", "delivery_run_jobs", "delivery_run_warnings", "delivery_runs",
		"delivery_session_group_members", "merge_bot_pull_request_claims", "pull_request_former_heads", "refs",
	},
	"they become the server's own, closed to requests": {
		"branch_commits", "ci_check_map_heads", "ci_check_maps", "ci_check_runs", "ci_check_suites",
		"ci_commit_statuses", "ci_workflow_jobs", "ci_workflow_runs", "commit_holds", "commit_pull_reads", "deploys",
		"merge_bot_build_journal", "merge_bot_first_readiness", "merge_bot_groups", "merge_bot_merges",
		"merge_bot_outcomes", "merge_bot_queue_reads", "merge_bot_run_causes", "merge_bot_staging_cancels",
		"merge_bot_staging_left", "merge_bot_staging_pushes", "merge_bot_stagings", "merge_bot_target_report_chunks",
		"merge_bot_tells", "merge_bot_tree_checks", "merge_window_code_owners", "merge_window_events",
		"merge_window_label_writes", "merge_window_merge_groups", "merge_window_repositories",
		"pull_request_event_window_checks", "pull_request_link_reads", "pull_request_reviews",
		"pull_request_window_check_first_reads", "pull_request_window_checks", "pull_request_window_facts",
		"pull_request_window_files",
	},
}

// TestANewTableBringsTheRuleOfItsKeys: beside a table whose keys nobody can judge the key count ends with 1, and row security
// stays off.
func TestANewTableBringsTheRuleOfItsKeys(t *testing.T) {
	t.Parallel()
	judged := KeyCountTables()
	var without, waiting []string
	for _, name := range slices.Sorted(maps.Keys(RowSecurityClasses)) {
		if table := RowSecurityClasses[name]; table.Keyed() && !table.View && table.PartitionOf == "" && !slices.Contains(judged, name) {
			without = append(without, name)
		}
	}
	for end, tables := range withoutRuleYet {
		waiting = append(waiting, tables...)
		for _, table := range tables {
			if !slices.Contains(without, table) {
				t.Errorf("%s has its rule now, or its class needs none any more: take its name off withoutRuleYet in this same change (it stands there because %s)", table, end)
			}
		}
	}
	for _, table := range without {
		if !slices.Contains(waiting, table) {
			t.Errorf("%s needs keys and has no active rule. Either bring its keys: their columns, a step of the key fill and its triggers. Or say in its class why the table is the server's own: RowSecurityServer, with Holds", table)
		}
	}
}
