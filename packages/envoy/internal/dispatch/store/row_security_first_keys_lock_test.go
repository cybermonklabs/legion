package store

import (
	"context"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	firstKeysCarol = `{"kind":"user","id":"carol"}`
	firstKeysOne   = "95000000-0000-4000-8000-000000000001"
	firstKeysTwo   = "95000000-0000-4000-8000-000000000002"
	firstKeysThree = "95000000-0000-4000-8000-000000000003"
)

var firstKeysPassedOnlyToStartedFills = regexp.MustCompile(`(?m)^  if [^\n]* then\n    started := [^\n]*\n    if not [^\n]*\n  end if;\n`)

func passFirstKeysOnAtOnce(t *testing.T, database *Store, table string) {
	t.Helper()
	var installed string
	if err := database.Pool.QueryRow(t.Context(), `select pg_get_functiondef(('public.' || $1 || '_row_security_propagate()')::regprocedure)`, table).Scan(&installed); err != nil {
		t.Fatal(err)
	}
	atOnce := firstKeysPassedOnlyToStartedFills.ReplaceAllString(installed, "")
	if atOnce == installed || strings.Contains(atOnce, "started :=") {
		t.Fatalf("the installed propagation of %s holds no single condition on the fills that have begun", table)
	}
	changeRow(t, database, atOnce)
}

func requireFilled(t *testing.T, database *Store, table string, want int) {
	t.Helper()
	var filled int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) filter (where not (`+RowSecurityClasses.unfilledRow(table, "t")+`)) from `+table+` t`).Scan(&filled); err != nil {
		t.Fatal(err)
	}
	if filled != want {
		t.Fatalf("%d rows of %s have their keys, want %d", filled, table, want)
	}
}

func plantReplyToAnOldPost(t *testing.T, database *Store, beside func()) {
	t.Helper()
	placeSession(t, database, "reader", "SEEDA")
	plant(t, database, "comments", map[string]any{"id": firstKeysOne, "direct_session_id": "reader", "author": map[string]any{"kind": "user", "id": "carol"}, "body": "an old question",
		"created_at": "2026-01-01T00:01:00Z"})
	changeRow(t, database, `insert into comments (id, direct_session_id, author, body, reply_to, replies_to_quote)
		values ($1, 'reader', $2::jsonb, 'a reply', $3, 'old question')`, firstKeysTwo, firstKeysCarol, firstKeysOne)
	beside()
	changeRow(t, database, `update comments set body = 'an old question, edited', edited_at = now() where id = $1`, firstKeysOne)
	requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from comments t where id = $1`, firstKeysTwo),
		`{"project_key":"SEEDA", "target_project_keys":null}`)
}

type firstKeysStatement struct {
	sql  string
	args []any
}

type firstKeysPair struct {
	name, table string
	onTheWay    []string
	plant       func(*testing.T, *Store)
	filled      int
	rows        int
	change      firstKeysStatement
	changeNext  firstKeysStatement
	otherHolds  firstKeysStatement
	otherWrites firstKeysStatement
}

const (
	replyDeletionPair = "the deletion of a reply and the relay of its delivery"
	replyFramePair    = "a frame that shows a reply and the edit of that reply"
)

func firstKeysPairs() []firstKeysPair {
	question := func(id string) firstKeysStatement {
		return firstKeysStatement{`update asks set question = 'A reworded question?', edited_at = now() where id = $1`, []any{id}}
	}
	return []firstKeysPair{
		{
			name: "the deletion of a comment and the relay of its delivery", table: "comments", rows: 1,
			plant: func(t *testing.T, database *Store) {
				plant(t, database, "comments", map[string]any{"id": firstKeysOne, "issue_key": "KEYCASE-1", "author": map[string]any{"kind": "user", "id": "carol"}, "body": "an old comment"})
				plant(t, database, "comment_deliveries", map[string]any{"comment_id": firstKeysOne, "target": "session:reader", "attempt": 1, "delivery": "btw", "state": "pending"})
			},
			otherHolds: firstKeysStatement{`select 1 from comment_deliveries where comment_id = $1 and attempt = 1 for update`, []any{firstKeysOne}},
			change: firstKeysStatement{`update comments set body = '', suggestion = null, deleted_at = now(), deleted_by = $2 where id = $1`,
				[]any{firstKeysOne, firstKeysCarol}},
			otherWrites: firstKeysStatement{`update comment_deliveries set claimed_at = now() where comment_id = $1 and attempt = 1 and state = 'pending'`, []any{firstKeysOne}},
			changeNext:  firstKeysStatement{`update comment_deliveries set state = 'failed', error = 'deleted', claimed_at = now() where comment_id = $1 and state = 'pending'`, []any{firstKeysOne}},
		},
		{
			name: "a document that settles two questions and the search worker that indexes them", table: "asks", rows: 2,
			plant: func(t *testing.T, database *Store) {
				for _, id := range []string{firstKeysOne, firstKeysTwo} {
					plant(t, database, "asks", map[string]any{"id": id, "issue_key": "KEYCASE-1", "author": map[string]any{"kind": "user", "id": "carol"}, "question": "An old question?", "state": "open"})
				}
			},
			change: question(firstKeysOne),
			otherWrites: firstKeysStatement{upsertSearchItemsQuery, []any{
				[]string{"ask", "ask"}, []string{firstKeysTwo, firstKeysOne}, []string{"SEEDA", "SEEDA"}, []string{"KEYCASE-1", "KEYCASE-1"},
				[]string{firstKeysCarol, firstKeysCarol}, []time.Time{time.Unix(0, 0), time.Unix(0, 0)}, []string{"ask", "ask"},
				[]string{firstKeysTwo, firstKeysOne}, []string{"", ""}, []string{"An old question?", "An old question?"}, []string{"", ""},
			}},
			changeNext: question(firstKeysTwo),
		},
		{
			name: replyDeletionPair, table: "comments", filled: 1, rows: 2,
			plant: func(t *testing.T, database *Store) {
				plantReplyToAnOldPost(t, database, func() {
					changeRow(t, database, `insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state) values ($1, 'session:reader', 1, 'steer', 'reader', 'pending')`, firstKeysTwo)
				})
			},
			otherHolds: firstKeysStatement{`select 1 from comment_deliveries where comment_id = $1 and attempt = 1 for update`, []any{firstKeysTwo}},
			change: firstKeysStatement{`update comments set body = '', deleted_at = now(), deleted_by = $2 where id = $1`,
				[]any{firstKeysTwo, firstKeysCarol}},
			otherWrites: firstKeysStatement{`update comment_deliveries set claimed_at = now() where comment_id = $1 and attempt = 1`, []any{firstKeysTwo}},
			changeNext:  firstKeysStatement{`update comment_deliveries set state = 'failed', error = 'deleted', claimed_at = now() where comment_id = $1 and state = 'pending'`, []any{firstKeysTwo}},
		},
		{
			name: replyFramePair, table: "comments", onTheWay: []string{"going_request_posts", "going_request_sources"}, filled: 1, rows: 2,
			plant: func(t *testing.T, database *Store) {
				plantReplyToAnOldPost(t, database, func() {
					facts.Exec(t, database.Pool, `insert into going_requests (id, author, project, words, ends_at) values ($1, $2::jsonb, 'SEEDA', 'question', now() + interval '1 hour')`, firstKeysThree, firstKeysCarol)
					changeRow(t, database, `insert into going_request_sources (request_id, kind, item_id) values ($1, 'comment', $2)`, firstKeysThree, firstKeysTwo)
					changeRow(t, database, `insert into going_request_posts (request_id, comment_id) values ($1, $2)`, firstKeysThree, firstKeysTwo)
				})
			},
			change:      firstKeysStatement{`select 1 from going_requests where id = $1 for key share`, []any{firstKeysThree}},
			otherWrites: firstKeysStatement{`update comments set body = 'a reply, edited', edited_at = now() where id = $1`, []any{firstKeysTwo}},
			changeNext: firstKeysStatement{`insert into going_events (request_id, sequence, name, data) values ($1, 1, 'item', jsonb_build_object('kind', 'comment', 'id', $2::text))`,
				[]any{firstKeysThree, firstKeysTwo}},
		},
	}
}

func (pair firstKeysPair) meet(t *testing.T, ctx context.Context, database *Store) (requestErr, otherErr error) {
	t.Helper()
	other, otherPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	if pair.otherHolds.sql != "" {
		if _, err := other.Exec(ctx, pair.otherHolds.sql, pair.otherHolds.args...); err != nil {
			t.Fatal(err)
		}
	}
	request, requestPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	if _, err := request.Exec(ctx, pair.change.sql, pair.change.args...); err != nil {
		t.Fatal(err)
	}
	end := func(tx pgx.Tx, err error) error {
		if err != nil {
			_ = tx.Rollback(context.Background())
			return err
		}
		return tx.Commit(ctx)
	}
	written := startRowSecurityStatement(t, ctx, other, pair.otherWrites.sql, pair.otherWrites.args...)
	otherErr, free := awaitBlockedBy(t, database, requestPID, otherPID, written)
	if free {
		otherErr = end(other, otherErr)
	}
	_, requestErr = request.Exec(ctx, pair.changeNext.sql, pair.changeNext.args...)
	requestErr = end(request, requestErr)
	if !free {
		otherErr = end(other, testwait.Receive(t, "the other writer after the request ends", written))
	}
	return requestErr, otherErr
}

// TestTheFirstKeysOfOldRowsDeadlockWithNoOtherWriter: before any fill has begun, a request that gives rows their first
// keys, or the first second projects of a reply whose quoted post was an old row, and a writer that takes the same rows
// in the opposite order both commit. The control passes first keys on at once, in each table on the way from the changed row
// to the one that the other writer holds.
func TestTheFirstKeysOfOldRowsDeadlockWithNoOtherWriter(t *testing.T) {
	t.Parallel()
	for _, pair := range firstKeysPairs() {
		for _, atOnce := range []bool{false, true} {
			t.Run(pair.name+map[bool]string{false: "", true: ", first keys passed on at once"}[atOnce], func(t *testing.T) {
				t.Parallel()
				ctx := testwait.Context(t)
				database := openTestStore(t)
				seedContentProjects(t, database)
				if atOnce {
					for _, table := range append([]string{pair.table}, pair.onTheWay...) {
						passFirstKeysOnAtOnce(t, database, table)
					}
				}
				pair.plant(t, database)
				requireFilled(t, database, pair.table, pair.filled)

				requestErr, otherErr := pair.meet(t, ctx, database)
				if atOnce {
					if !ReadSQLState(requestErr).Is(pgerrcode.DeadlockDetected) && !ReadSQLState(otherErr).Is(pgerrcode.DeadlockDetected) {
						t.Fatalf("control: the request ended with %v and the other writer with %v, want SQLSTATE %s for one of them", requestErr, otherErr, pgerrcode.DeadlockDetected)
					}
					return
				}
				if requestErr != nil || otherErr != nil {
					t.Fatalf("the request ended with %v and the other writer with %v, want both to commit", requestErr, otherErr)
				}
				requireFilled(t, database, pair.table, pair.rows)
			})
		}
	}
}

var rowsWithSecondProjects = map[string]map[string]any{
	"check_results":        {"commit_sha": strings.Repeat("0", 40), "verdict": "pass", "role": ""},
	"comments":             {"direct_session_id": "worker", "author": map[string]any{"kind": "user", "id": "carol"}},
	"definitions":          {"ask_id": firstKeysOne},
	"events":               {"type": "issue.updated", "issue_key": "KEYCASE-1", "actor": map[string]any{"kind": "user", "id": "carol"}},
	"going_plan_rows":      {"state": "waiting"},
	"going_plans":          {"plan": 1, "step": 1, "state": "waiting"},
	"going_request_posts":  {"comment_id": firstKeysOne},
	"going_runs":           {"kind": "new_issue", "level": "fast", "line": "ask", "mode": "ask", "state": "queued"},
	"search_text_versions": {"kind": "issue", "project_key": "ALPHA", "body_from": "row"},
}

// TestOnlyTheFirstSecondProjectsOfARowLeaveItFreeForTheRowsThatNameIt asks each table that passes its second projects on.
// A stamp of a row below takes a key share lock on the row that it names, so that lock, asked for beside the open change,
// says whether the change holds such a writer up.
func TestOnlyTheFirstSecondProjectsOfARowLeaveItFreeForTheRowsThatNameIt(t *testing.T) {
	t.Parallel()
	const known = `target_owner_required = false, target_parties = '{}', target_project_keys = `
	classes := contentNewestRegistry()
	installed := activePropagationTables(classes)
	database := openTestStore(t)
	seedContentProjects(t, database)
	asked := 0
	for _, name := range installed {
		steps := slices.DeleteFunc(classes.propagationSteps(name, installed), func(step propagationStep) bool { return !step.above && classes[name].FixedKeys != "" })
		if slices.Contains(messageTables, name) || classes[name].TargetOnly || !classes[name].HasTargets() || len(steps) == 0 {
			continue
		}
		asked++
		t.Run(name, func(t *testing.T) {
			ctx := testwait.Context(t)
			home := classes[name].KeyColumn()
			row := map[string]any{home: "ALPHA"}
			maps.Copy(row, rowsWithSecondProjects[name])
			plant(t, database, name, row)
			stamps := readNames(t, database.Pool, `select tgname::text from pg_trigger where tgrelid = 'public.`+name+`'::regclass and tgname like 'zz\_row\_security\_stamp%'`)
			if len(stamps) < 2 {
				t.Fatalf("%s has the stamps %v, want one for a write and one for a row without keys", name, stamps)
			}
			for _, trigger := range stamps {
				changeRow(t, database, `alter table `+name+` disable trigger `+trigger)
			}
			type lockedChange struct {
				name, stored string
				begun        bool
				update       string
				free         bool
			}
			changes := []lockedChange{
				{"the first second projects", `null`, false, known + `'{}'`, true},
				{"the first second projects once the fill below has begun", `null`, true, known + `'{}'`, false},
				{"the first second projects and another home", `null`, false, known + `'{}', ` + home + ` = 'BETA'`, false},
				{"other second projects", `'{ALPHA}'`, false, known + `'{BETA}'`, false},
			}
			if classes.HoldsOwner(name) {
				changes = append(changes,
					lockedChange{"the first second projects and another owner", `null`, false, known + `'{}', owner = 'person:dave'`, false},
					lockedChange{"the first second projects and other parties", `null`, false, known + `'{}', ` + classes[name].PartiesColumn() + ` = '{person:dave}'`, false})
			}
			for _, change := range changes {
				changeRow(t, database, `update `+name+` set `+known+change.stored)
				changing, changingPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
				if change.begun {
					if _, err := changing.Exec(ctx, `insert into key_fills (table_name, started_at) values ($1, now())`, steps[0].table); err != nil {
						t.Fatal(err)
					}
				}
				if _, err := changing.Exec(ctx, `update `+name+` set `+change.update); err != nil {
					t.Fatalf("%s: %v", change.name, err)
				}
				below, belowPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
				locked := startRowSecurityStatement(t, ctx, below, `select 1 from `+name+` for key share`)
				err, free := awaitBlockedBy(t, database, changingPID, belowPID, locked)
				if free != change.free {
					t.Errorf("%s: a row below finds its source free: %t, want %t", change.name, free, change.free)
				}
				if ended := changing.Rollback(ctx); ended != nil {
					t.Fatal(ended)
				}
				if !free {
					err = testwait.Receive(t, "the lock of a row below after the change is undone", locked)
				}
				if err != nil {
					t.Fatalf("%s: %v", change.name, err)
				}
				if err := below.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
	if asked == 0 {
		t.Fatal("no table passes its second projects on")
	}
}

// TestAnEditOfAnOldPostUnderManyRepliesGoesThrough: the first post of a conversation is an old row, and each of its
// replies answers the one before and has its keys. Its author is a party of all of them, which the fill of comments tells
// each reply. The control passes the author on from reply to reply inside the edit, and exceeds PostgreSQL's stack.
func TestAnEditOfAnOldPostUnderManyRepliesGoesThrough(t *testing.T) {
	t.Parallel()
	const length = 800
	for _, atOnce := range []bool{false, true} {
		t.Run(map[bool]string{false: "before the fill", true: "first keys passed on at once"}[atOnce], func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			seedContentProjects(t, database)
			contentExec(t, database, `insert into agent_sessions (id, project_key) values ('reader', 'SEEDA')`)
			if atOnce {
				passFirstKeysOnAtOnce(t, database, "comments")
			}
			plant(t, database, "comments", map[string]any{"id": firstKeysOne, "author": map[string]any{"kind": "user", "id": "dave"}, "body": "post 1",
				"direct_session_id": "reader", "created_at": "2026-01-01T00:01:00Z"})
			changeRow(t, database, `insert into comments (id, author, body, direct_session_id, created_at, reply_to)
				select md5('reply-' || n)::uuid, $1::jsonb, 'post ' || n, 'reader', '2026-01-01'::timestamptz + n * interval '1 minute',
					case when n = 2 then $2::uuid else md5('reply-' || n - 1)::uuid end
				from generate_series(2, $3::int) n order by n`, firstKeysCarol, firstKeysOne, length)
			requireFilled(t, database, "comments", length-1)

			_, err := database.Pool.Exec(t.Context(), `update comments set body = 'edited', edited_at = now() where id = $1`, firstKeysOne)
			if atOnce {
				if !ReadSQLState(err).Is(pgerrcode.StatementTooComplex) {
					t.Fatalf("control: the edit ended with %v, want SQLSTATE %s", err, pgerrcode.StatementTooComplex)
				}
				return
			}
			if err != nil {
				t.Fatalf("edit the first post of %d: %v", length, err)
			}
			requireFilled(t, database, "comments", length)
		})
	}
}
