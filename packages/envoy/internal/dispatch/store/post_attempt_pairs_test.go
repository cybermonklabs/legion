package store_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	postAttemptPost  = "10000000-0000-4000-8000-000000000001"
	postAttemptOther = "20000000-0000-4000-8000-000000000002"
)

func newPostAttemptStore(t *testing.T) *store.Store {
	t.Helper()
	database := store.OpenLatestMigratedTestStore(t)
	_, err := database.Pool.Exec(context.Background(), `
		insert into public.projects (key, name, default_assignee) values ('PAIR', 'Attempt pairs', 'alice');
		insert into public.issues (key, project_key, number, title, created_by, rank)
		values ('PAIR-1', 'PAIR', 1, 'Attempt pairs', '{"kind":"user","id":"alice"}', 'U0001')`)
	if err != nil {
		t.Fatalf("seed the attempt-pair owner: %v", err)
	}
	return database
}

func postAttemptBegin(t *testing.T, database *store.Store) pgx.Tx {
	t.Helper()
	tx, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin an attempt-pair write: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	postAttemptExec(t, tx, `select pg_catalog.set_config('dispatch.mirroring', 'on', true)`)
	return tx
}

func postAttemptExec(t *testing.T, tx pgx.Tx, statement string, args ...any) {
	t.Helper()
	if _, err := tx.Exec(context.Background(), statement, args...); err != nil {
		t.Fatalf("execute %q: %v", statement, err)
	}
}

func postAttemptCommit(t *testing.T, tx pgx.Tx) {
	t.Helper()
	if err := tx.Commit(context.Background()); err != nil {
		t.Fatalf("commit an attempt-pair write: %v", err)
	}
}

func postAttemptComment(t *testing.T, database *store.Store, post string, target any, through int) {
	t.Helper()
	tx := postAttemptBegin(t, database)
	postAttemptExec(t, tx, `insert into public.comments
		(id, issue_key, author, body, moved, attempt_import_target, attempt_import_through)
		values ($1, 'PAIR-1', '{"kind":"user","id":"alice"}', 'A post.', $2::text is not null, $2, $3)`,
		post, target, through)
	postAttemptCommit(t, tx)
}

func postAttemptMessage(t *testing.T, tx pgx.Tx, post, target string) {
	t.Helper()
	postAttemptExec(t, tx, `insert into public.messages (id, issue_key, author, body, target)
		values ($1, 'PAIR-1', '{"kind":"user","id":"alice"}', 'A post.', $2)`, post, target)
}

// postAttemptUnarmed runs write with the mirror unarmed, as the release before this one wrote an
// attempt before the arm: with no alias and no witness.
func postAttemptUnarmed(t *testing.T, tx pgx.Tx, write func()) {
	t.Helper()
	postAttemptExec(t, tx, `update public.mirror_carry_armed set armed = false`)
	write()
	postAttemptExec(t, tx, `update public.mirror_carry_armed set armed = true`)
}

func postAttemptEntry(t *testing.T, tx pgx.Tx, posts ...string) {
	t.Helper()
	if active, err := store.EnterPostAttemptWrite(context.Background(), tx, posts); err != nil || !active {
		t.Fatalf("enter the attempts of %v: active %t, %v", posts, active, err)
	}
}

// postAttemptForgedState records posts as entered with no lock behind them, which
// store.EnterPostAttemptWrite never does.
func postAttemptForgedState(t *testing.T, tx pgx.Tx, posts ...string) {
	t.Helper()
	postAttemptExec(t, tx, `select pg_catalog.set_config('dispatch.post_attempt_active', 'on', true),
		pg_catalog.set_config('dispatch.post_attempt_posts', coalesce(
			(select pg_catalog.jsonb_agg(post::text)::text from pg_catalog.unnest($1::uuid[]) as ids(post)), '[]'), true)`, posts)
}

func postAttemptReserve(t *testing.T, tx pgx.Tx, post, target string, wantK, wantN int) {
	t.Helper()
	var k, n int
	if err := tx.QueryRow(context.Background(), `select post_attempt, comment_attempt from public.reserve_post_attempt($1, $2)`,
		post, target).Scan(&k, &n); err != nil {
		t.Fatalf("reserve (%s,%s): %v", post, target, err)
	}
	if k != wantK || n != wantN {
		t.Fatalf("reserve (%s,%s) = (k=%d,n=%d), want (k=%d,n=%d)", post, target, k, n, wantK, wantN)
	}
}

func postAttemptInsert(t *testing.T, tx pgx.Tx, post, target string, n int, suppliedK any, wantK int) {
	t.Helper()
	var k int
	err := tx.QueryRow(context.Background(), `insert into public.comment_deliveries
		(comment_id, target, attempt, post_attempt, delivery, state)
		values ($1, $2, $3, $4, 'steer', 'pending') returning post_attempt`, post, target, n, suppliedK).Scan(&k)
	if err != nil {
		t.Fatalf("insert comment address (%s,%s,%d): %v", post, target, n, err)
	}
	if k != wantK {
		t.Fatalf("comment address (%s,%s,%d) received k=%d, want %d", post, target, n, k, wantK)
	}
}

func postAttemptSQLState(t *testing.T, tx pgx.Tx, what, statement string, args ...any) string {
	t.Helper()
	ctx := context.Background()
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		t.Fatalf("begin refusal case %s: %v", what, err)
	}
	_, err = savepoint.Exec(ctx, statement, args...)
	if rollback := savepoint.Rollback(ctx); rollback != nil {
		t.Fatalf("roll back refusal case %s: %v", what, rollback)
	}
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		t.Fatalf("%s returned %v, want a PostgreSQL refusal", what, err)
	}
	return pgErr.Code
}

func postAttemptRefused(t *testing.T, tx pgx.Tx, what, statement string, args ...any) {
	t.Helper()
	switch code := postAttemptSQLState(t, tx, what, statement, args...); code {
	case pgerrcode.CheckViolation, pgerrcode.ObjectNotInPrerequisiteState, pgerrcode.NoDataFound:
	default:
		t.Fatalf("%s returned SQLSTATE %s, not a pair-contract refusal", what, code)
	}
}

func postAttemptOutstanding(t *testing.T, tx pgx.Tx, post string, want bool) {
	t.Helper()
	var outstanding bool
	err := tx.QueryRow(context.Background(), `select coalesce(
		nullif(pg_catalog.current_setting('dispatch.post_attempt_reservations', true), ''), '{}')::jsonb ? $1::text`,
		post).Scan(&outstanding)
	if err != nil || outstanding != want {
		t.Fatalf("outstanding reservation for %s = %t, %v; want %t", post, outstanding, err, want)
	}
}

func TestPostAttemptReservationKeepsTargetLocalNumbers(t *testing.T) {
	t.Parallel()
	database := newPostAttemptStore(t)
	postAttemptComment(t, database, postAttemptPost, nil, 0)
	postAttemptComment(t, database, postAttemptOther, nil, 0)
	tx := postAttemptBegin(t, database)
	postAttemptEntry(t, tx, postAttemptPost, postAttemptOther)
	postAttemptReserve(t, tx, postAttemptPost, "session:A", 1, 1)
	postAttemptReserve(t, tx, postAttemptOther, "session:other", 1, 1)
	postAttemptRefused(t, tx, "a second reservation before insertion", `select * from public.reserve_post_attempt($1, 'role:B')`, postAttemptPost)
	postAttemptInsert(t, tx, postAttemptPost, "session:A", 1, nil, 1)
	postAttemptOutstanding(t, tx, postAttemptPost, false)
	postAttemptOutstanding(t, tx, postAttemptOther, true)
	for _, pair := range []struct {
		target string
		k, n   int
	}{
		{"role:B", 2, 1},
		{"session:A", 3, 2},
		{"seed-target", 4, 1},
	} {
		postAttemptReserve(t, tx, postAttemptPost, pair.target, pair.k, pair.n)
		postAttemptInsert(t, tx, postAttemptPost, pair.target, pair.n, pair.k, pair.k)
		postAttemptOutstanding(t, tx, postAttemptPost, false)
		postAttemptOutstanding(t, tx, postAttemptOther, true)
	}
	postAttemptRefused(t, tx, "the other post still has its unconsumed reservation", `select * from public.reserve_post_attempt($1, 'role:other')`, postAttemptOther)
	postAttemptInsert(t, tx, postAttemptOther, "session:other", 1, nil, 1)
	postAttemptOutstanding(t, tx, postAttemptOther, false)
	postAttemptCommit(t, tx)
	got := queryOne[string](t, context.Background(), database, "the committed originating addresses", `
		select string_agg(target || ':' || attempt || '=' || post_attempt, ',' order by post_attempt)
		from public.comment_deliveries where comment_id = $1`, postAttemptPost)
	if got != "session:A:1=1,role:B:1=2,session:A:2=3,seed-target:1=4" {
		t.Fatalf("committed addresses = %q", got)
	}
}

func TestPostAttemptReservationProtectsBothOriginalRanges(t *testing.T) {
	t.Parallel()
	database := newPostAttemptStore(t)
	postAttemptComment(t, database, postAttemptPost, "seed-target", 3)
	tx := postAttemptBegin(t, database)
	postAttemptUnarmed(t, tx, func() {
		postAttemptExec(t, tx, `insert into public.comment_deliveries
			(comment_id, target, attempt, post_attempt, delivery, state) values ($1, 'retained', 2, 9, 'steer', 'sent')`, postAttemptPost)
	})
	postAttemptCommit(t, tx)
	tx = postAttemptBegin(t, database)
	postAttemptEntry(t, tx, postAttemptPost)
	postAttemptReserve(t, tx, postAttemptPost, "seed-target", 10, 4)
	postAttemptInsert(t, tx, postAttemptPost, "seed-target", 4, nil, 10)
	postAttemptReserve(t, tx, postAttemptPost, "role:new", 11, 1)
	postAttemptInsert(t, tx, postAttemptPost, "role:new", 1, nil, 11)
	postAttemptReserve(t, tx, postAttemptPost, "retained", 12, 3)
	postAttemptInsert(t, tx, postAttemptPost, "retained", 3, nil, 12)
	postAttemptRefused(t, tx, "a non-import insert in the reserved original local range", `insert into public.comment_deliveries
		(comment_id, target, attempt, post_attempt, delivery, state) values ($1, 'seed-target', 2, 2, 'steer', 'pending')`, postAttemptPost)
	postAttemptCommit(t, tx)
}

func TestPostAttemptReservationRequiresActiveEntryAndOwnedPATT(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"inactive capability", "no entry state", "active off", "active empty", "object posts", "scalar posts", "non-string posts", "noncanonical posts", "no allocation posts", "no PATT", "another post's PATT", "shared PATT", "another backend's PATT", "missing comment"} {
		t.Run(name, func(t *testing.T) {
			database := newPostAttemptStore(t)
			postAttemptComment(t, database, postAttemptPost, nil, 0)
			tx := postAttemptBegin(t, database)
			postAttemptExec(t, tx, `set local lock_timeout = '50ms'`)
			post := postAttemptPost
			switch name {
			case "inactive capability":
				postAttemptEntry(t, tx, postAttemptPost)
				postAttemptExec(t, tx, `update public.mirror_carry_armed set armed = false`)
			case "no entry state":
				postAttemptExec(t, tx, `select pg_catalog.pg_advisory_xact_lock(x'50415454'::int, pg_catalog.hashtext($1::uuid::text))`, postAttemptPost)
			case "active off":
				postAttemptEntry(t, tx, postAttemptPost)
				postAttemptExec(t, tx, `select pg_catalog.set_config('dispatch.post_attempt_active', 'off', true)`)
			case "active empty":
				postAttemptEntry(t, tx, postAttemptPost)
				postAttemptExec(t, tx, `select pg_catalog.set_config('dispatch.post_attempt_active', '', true)`)
			case "object posts":
				postAttemptEntry(t, tx, postAttemptPost)
				postAttemptExec(t, tx, `select pg_catalog.set_config('dispatch.post_attempt_posts',
					pg_catalog.jsonb_build_object($1::uuid::text, true)::text, true)`, postAttemptPost)
			case "scalar posts":
				postAttemptEntry(t, tx, postAttemptPost)
				postAttemptExec(t, tx, `select pg_catalog.set_config('dispatch.post_attempt_posts',
					pg_catalog.to_jsonb($1::uuid::text)::text, true)`, postAttemptPost)
			case "non-string posts":
				postAttemptEntry(t, tx, postAttemptPost)
				postAttemptExec(t, tx, `select pg_catalog.set_config('dispatch.post_attempt_posts',
					pg_catalog.jsonb_build_array($1::uuid::text, 1)::text, true)`, postAttemptPost)
			case "noncanonical posts":
				postAttemptEntry(t, tx, postAttemptPost)
				postAttemptExec(t, tx, `select pg_catalog.set_config('dispatch.post_attempt_posts',
					pg_catalog.jsonb_build_array($1::uuid::text, 'AAAAAAAA-AAAA-AAAA-AAAA-AAAAAAAAAAAA')::text, true)`, postAttemptPost)
			case "no allocation posts":
				postAttemptEntry(t, tx, postAttemptPost)
				postAttemptForgedState(t, tx)
			case "no PATT":
				postAttemptForgedState(t, tx, postAttemptPost)
			case "another post's PATT":
				postAttemptEntry(t, tx, postAttemptOther)
				postAttemptForgedState(t, tx, postAttemptPost)
			case "shared PATT":
				postAttemptForgedState(t, tx, postAttemptPost)
				postAttemptExec(t, tx, `select pg_catalog.pg_advisory_xact_lock_shared(x'50415454'::int, pg_catalog.hashtext($1::uuid::text))`, postAttemptPost)
			case "another backend's PATT":
				holder := postAttemptBegin(t, database)
				postAttemptEntry(t, holder, postAttemptPost)
				postAttemptForgedState(t, tx, postAttemptPost)
			case "missing comment":
				post = postAttemptOther
				postAttemptEntry(t, tx, post)
			}
			postAttemptRefused(t, tx, name, `select * from public.reserve_post_attempt($1, 'session:A')`, post)
		})
	}
}

func TestPostAttemptAliasAssignmentPreservesLocalNumbers(t *testing.T) {
	t.Parallel()
	database := newPostAttemptStore(t)
	postAttemptComment(t, database, postAttemptPost, nil, 0)
	tx := postAttemptBegin(t, database)
	postAttemptUnarmed(t, tx, func() {
		postAttemptExec(t, tx, `insert into public.comment_deliveries (comment_id, target, attempt, delivery, state)
			values ($1, 'session:A', 1, 'btw', 'sent'), ($1, 'role:B', 1, 'steer', 'pending'), ($1, 'session:A', 2, 'steer', 'pending')`, postAttemptPost)
	})
	postAttemptCommit(t, tx)
	tx = postAttemptBegin(t, database)
	postAttemptRefused(t, tx, "alias assignment without PATT", `select public.assign_comment_attempt_alias($1, 'role:B', 1)`, postAttemptPost)
	postAttemptEntry(t, tx, postAttemptPost)
	postAttemptReserve(t, tx, postAttemptPost, "role:C", 1, 1)
	postAttemptRefused(t, tx, "alias assignment beside an open reservation", `select public.assign_comment_attempt_alias($1, 'role:B', 1)`, postAttemptPost)
	postAttemptInsert(t, tx, postAttemptPost, "role:C", 1, nil, 1)
	postAttemptOutstanding(t, tx, postAttemptPost, false)
	for _, pair := range []struct {
		target string
		n, k   int
	}{
		{"role:B", 1, 2},
		{"session:A", 1, 3},
		{"session:A", 2, 4},
		{"role:B", 1, 2},
	} {
		var k int
		if err := tx.QueryRow(context.Background(), `select public.assign_comment_attempt_alias($1, $2, $3)`,
			postAttemptPost, pair.target, pair.n).Scan(&k); err != nil || k != pair.k {
			t.Fatalf("assign (%s,%d) = %d, %v; want %d", pair.target, pair.n, k, err, pair.k)
		}
		postAttemptOutstanding(t, tx, postAttemptPost, false)
	}
	postAttemptRefused(t, tx, "missing exact comment address", `select public.assign_comment_attempt_alias($1, 'missing', 1)`, postAttemptPost)
	postAttemptCommit(t, tx)
	got := queryOne[string](t, context.Background(), database, "the aliases without renumbering", `
		select string_agg(target || ':' || attempt || '=' || post_attempt, ',' order by post_attempt)
		from public.comment_deliveries where comment_id = $1`, postAttemptPost)
	if got != "role:C:1=1,role:B:1=2,session:A:1=3,session:A:2=4" {
		t.Fatalf("assigned addresses = %q", got)
	}
}

func TestPostAttemptImportUsesFrozenOriginalAddress(t *testing.T) {
	t.Parallel()
	database := newPostAttemptStore(t)
	postAttemptComment(t, database, postAttemptPost, "seed-target", 3)
	tx := postAttemptBegin(t, database)
	postAttemptMessage(t, tx, postAttemptPost, "session:current")
	postAttemptUnarmed(t, tx, func() {
		postAttemptExec(t, tx, `insert into public.message_deliveries (message_id, attempt, delivery, session_id, state, envelope_id)
			values ($1, 1, 'btw', 'reached-session', 'sent', 'original-one'), ($1, 3, 'steer', '', 'pending', null)`, postAttemptPost)
	})
	postAttemptCommit(t, tx)
	tx = postAttemptBegin(t, database)
	for _, k := range []int{3, 1, 3} {
		var target string
		var n int
		if err := tx.QueryRow(context.Background(), `select target, comment_attempt from public.import_post_attempt($1, $2)`,
			postAttemptPost, k).Scan(&target, &n); err != nil || target != "seed-target" || n != k {
			t.Fatalf("import k=%d = (%q,%d), %v; want (seed-target,%d)", k, target, n, err, k)
		}
	}
	var aliases, witnesses, payload string
	var patt int
	if err := tx.QueryRow(context.Background(), `select
		(select string_agg(target || ':' || attempt || '=' || post_attempt, ',' order by attempt) from public.comment_deliveries where comment_id = $1),
		(select string_agg(attempt || '=' || comment_target || ':' || comment_attempt, ',' order by attempt) from public.message_deliveries where message_id = $1),
		(select concat_ws(' ', delivery, session_id, state, envelope_id) from public.comment_deliveries where comment_id = $1 and attempt = 1),
		(select count(*) from pg_catalog.pg_locks where pid = pg_catalog.pg_backend_pid() and locktype = 'advisory' and classid = x'50415454'::int::oid)`,
		postAttemptPost).Scan(&aliases, &witnesses, &payload, &patt); err != nil {
		t.Fatal(err)
	}
	if aliases != "seed-target:1=1,seed-target:3=3" || witnesses != "1=seed-target:1,3=seed-target:3" || patt != 0 {
		t.Fatalf("imported aliases=%q witnesses=%q PATT locks=%d", aliases, witnesses, patt)
	}
	if payload != "btw reached-session sent original-one" {
		t.Fatalf("imported delivery data = %q", payload)
	}
	postAttemptCommit(t, tx)
}

func TestPostAttemptImportRejectsMissingAndConflictingPairs(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"missing exact message row", "outside original range", "zero attempt", "conflicting alias", "conflicting witness", "no frozen original target"} {
		t.Run(name, func(t *testing.T) {
			database := newPostAttemptStore(t)
			if name == "no frozen original target" {
				postAttemptComment(t, database, postAttemptPost, nil, 0)
			} else {
				postAttemptComment(t, database, postAttemptPost, "seed-target", 2)
			}
			tx := postAttemptBegin(t, database)
			postAttemptMessage(t, tx, postAttemptPost, "session:current")
			k := 1
			postAttemptUnarmed(t, tx, func() {
				postAttemptExec(t, tx, `insert into public.message_deliveries (message_id, attempt, delivery, session_id, state)
					values ($1, 1, 'steer', 'same-session', 'pending'), ($1, 3, 'steer', 'same-session', 'pending')`, postAttemptPost)
				switch name {
				case "missing exact message row":
					k = 2
				case "outside original range":
					k = 3
				case "zero attempt":
					k = 0
				case "conflicting alias":
					postAttemptExec(t, tx, `insert into public.comment_deliveries
						(comment_id, target, attempt, post_attempt, delivery, state) values ($1, 'seed-target', 1, 9, 'steer', 'pending')`, postAttemptPost)
				case "conflicting witness":
					postAttemptExec(t, tx, `update public.message_deliveries set comment_target = 'other-target', comment_attempt = 1
						where message_id = $1 and attempt = 1`, postAttemptPost)
				}
			})
			postAttemptCommit(t, tx)
			tx = postAttemptBegin(t, database)
			postAttemptRefused(t, tx, name, `select * from public.import_post_attempt($1, $2)`, postAttemptPost, k)
		})
	}
}

func TestPostAttemptOriginalUpdateTakesOnlyItsFixedPair(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := newPostAttemptStore(t)
	postAttemptComment(t, database, postAttemptPost, "seed-target", 2)
	tx := postAttemptBegin(t, database)
	postAttemptMessage(t, tx, postAttemptPost, "session:current")
	postAttemptUnarmed(t, tx, func() {
		postAttemptExec(t, tx, `insert into public.message_deliveries (message_id, attempt, delivery, session_id, state, envelope_id)
			values ($1, 1, 'steer', 'A', 'pending', null), ($1, 2, 'btw', 'reached-session', 'pending', 'original-two'),
			($1, 3, 'steer', 'A', 'pending', null)`, postAttemptPost)
		postAttemptExec(t, tx, `insert into public.comment_deliveries (comment_id, target, attempt, delivery, state)
			values ($1, 'seed-target', 1, 'steer', 'pending')`, postAttemptPost)
	})
	postAttemptCommit(t, tx)

	allocator := postAttemptBegin(t, database)
	postAttemptEntry(t, allocator, postAttemptPost)
	postAttemptRefused(t, allocator, "a fresh alias for an original attempt", `select public.assign_comment_attempt_alias($1, 'seed-target', 1)`, postAttemptPost)

	tx = postAttemptBegin(t, database)
	postAttemptEntry(t, tx)
	postAttemptExec(t, tx, `set local lock_timeout = '50ms'`)
	postAttemptRefused(t, tx, "an original attempt's alias other than its number", `update public.comment_deliveries set post_attempt = 8
		where comment_id = $1 and target = 'seed-target' and attempt = 1`, postAttemptPost)
	postAttemptRefused(t, tx, "a witness from the current target", `update public.message_deliveries
		set comment_target = 'session:current', comment_attempt = 2 where message_id = $1 and attempt = 2`, postAttemptPost)
	postAttemptRefused(t, tx, "a witness with another original local number under the echo guard", `update public.message_deliveries
		set comment_target = 'seed-target', comment_attempt = 1 where message_id = $1 and attempt = 2`, postAttemptPost)
	postAttemptRefused(t, tx, "a null-to-assigned witness outside the frozen range under the echo guard", `update public.message_deliveries
		set comment_target = 'seed-target', comment_attempt = 3 where message_id = $1 and attempt = 3`, postAttemptPost)
	var k, n int
	var target string
	if err := tx.QueryRow(ctx, `update public.comment_deliveries set state = 'sent'
		where comment_id = $1 and target = 'seed-target' and attempt = 1 returning post_attempt`, postAttemptPost).Scan(&k); err != nil || k != 1 {
		t.Fatalf("original comment update assigned k=%d, %v; want 1", k, err)
	}
	postAttemptExec(t, tx, `select pg_catalog.set_config('dispatch.mirroring', 'off', true)`)
	if err := tx.QueryRow(ctx, `update public.message_deliveries set state = 'sent'
		where message_id = $1 and attempt = 2 returning comment_target, comment_attempt`, postAttemptPost).Scan(&target, &n); err != nil || target != "seed-target" || n != 2 {
		t.Fatalf("original message update assigned (%q,%d), %v; want (seed-target,2)", target, n, err)
	}
	postAttemptExec(t, tx, `select pg_catalog.set_config('dispatch.mirroring', 'on', true)`)
	var payload string
	var patt int
	if err := tx.QueryRow(ctx, `select
		(select concat_ws(' ', target, attempt, post_attempt, delivery, session_id, state, envelope_id)
		 from public.comment_deliveries where comment_id = $1 and target = 'seed-target' and attempt = 2),
		(select count(*) from pg_catalog.pg_locks where pid = pg_catalog.pg_backend_pid()
		 and locktype = 'advisory' and classid = x'50415454'::int::oid)`, postAttemptPost).Scan(&payload, &patt); err != nil {
		t.Fatalf("read the original pair inside its updating transaction: %v", err)
	}
	if payload != "seed-target 2 2 btw reached-session sent original-two" || patt != 0 {
		t.Fatalf("original UPDATE materialized %q with %d PATT locks", payload, patt)
	}
	postAttemptCommit(t, tx)
}

func TestPostAttemptStorageRefusesInvalidAndDuplicateAddresses(t *testing.T) {
	t.Parallel()
	database := newPostAttemptStore(t)
	postAttemptComment(t, database, postAttemptPost, nil, 0)
	postAttemptComment(t, database, postAttemptOther, nil, 0)
	tx := postAttemptBegin(t, database)
	postAttemptExec(t, tx, `update public.mirror_carry_armed set armed = false`)
	postAttemptMessage(t, tx, postAttemptPost, "session:A")
	postAttemptExec(t, tx, `insert into public.comment_deliveries (comment_id, target, attempt, post_attempt, delivery, state)
		values ($1, 'session:A', 1, 1, 'steer', 'sent'), ($1, 'session:A', 2, null, 'steer', 'sent'),
		($1, 'role:B', 1, null, 'steer', 'sent'), ($2, 'session:A', 1, 1, 'steer', 'sent')`, postAttemptPost, postAttemptOther)
	postAttemptExec(t, tx, `insert into public.message_deliveries
		(message_id, attempt, comment_target, comment_attempt, delivery, session_id, state)
		values ($1, 1, 'session:A', 1, 'steer', 'A', 'sent'), ($1, 2, null, null, 'steer', 'A', 'sent'),
		($1, 3, null, null, 'steer', 'A', 'sent')`, postAttemptPost)
	for _, row := range []struct {
		name, statement, code string
	}{
		{"a zero alias", `update public.comment_deliveries set post_attempt = 0
			where comment_id = $1 and target = 'role:B'`, pgerrcode.CheckViolation},
		{"a repeated alias", `update public.comment_deliveries set post_attempt = 1
			where comment_id = $1 and target = 'role:B'`, pgerrcode.UniqueViolation},
		{"a witness target alone", `update public.message_deliveries set comment_target = 'role:B'
			where message_id = $1 and attempt = 2`, pgerrcode.CheckViolation},
		{"a witness number alone", `update public.message_deliveries set comment_attempt = 1
			where message_id = $1 and attempt = 2`, pgerrcode.CheckViolation},
		{"a zero witness number", `update public.message_deliveries set comment_target = 'role:B', comment_attempt = 0
			where message_id = $1 and attempt = 2`, pgerrcode.CheckViolation},
		{"a repeated witness", `update public.message_deliveries set comment_target = 'session:A', comment_attempt = 1
			where message_id = $1 and attempt = 2`, pgerrcode.UniqueViolation},
		{"a negative import bound", `insert into public.comments (issue_key, author, body, attempt_import_through)
			select issue_key, author, body, -1 from public.comments where id = $1`, pgerrcode.CheckViolation},
	} {
		if code := postAttemptSQLState(t, tx, row.name, row.statement, postAttemptPost); code != row.code {
			t.Errorf("%s returned SQLSTATE %s, want %s", row.name, code, row.code)
		}
	}
}

func TestPostAttemptMetadataIsFrozenAtCommentInsertion(t *testing.T) {
	t.Parallel()
	database := newPostAttemptStore(t)
	postAttemptComment(t, database, postAttemptPost, nil, 0)
	postAttemptComment(t, database, postAttemptOther, "seed-target", 3)
	tx := postAttemptBegin(t, database)
	postAttemptMessage(t, tx, postAttemptPost, "session:later-twin")
	for _, armed := range []bool{false, true} {
		postAttemptExec(t, tx, `update public.mirror_carry_armed set armed = $1`, armed)
		for _, change := range []struct {
			post, assignment string
		}{
			{postAttemptPost, "attempt_import_target = 'session:later-twin', attempt_import_through = 9"},
			{postAttemptOther, "attempt_import_target = 'different-original'"},
			{postAttemptOther, "attempt_import_through = 4"},
			{postAttemptOther, "attempt_import_target = null, attempt_import_through = 0"},
		} {
			postAttemptRefused(t, tx, fmt.Sprintf("changing frozen metadata with armed=%t", armed),
				`update public.comments set `+change.assignment+` where id = $1`, change.post)
		}
	}
	postAttemptEntry(t, tx, postAttemptPost)
	postAttemptReserve(t, tx, postAttemptPost, "session:later-twin", 1, 1)
	postAttemptExec(t, tx, `update public.comments set body = 'An ordinary edit.' where id = $1`, postAttemptPost)
	var target *string
	var through int
	if err := tx.QueryRow(context.Background(), `select attempt_import_target, attempt_import_through from public.comments where id = $1`,
		postAttemptPost).Scan(&target, &through); err != nil || target != nil || through != 0 {
		t.Fatalf("comment-first metadata after a message twin and reservation = (%v,%d), %v", target, through, err)
	}
}

func TestPostAttemptInactiveValidatorsPreserveLegacyWrites(t *testing.T) {
	t.Parallel()
	database := newPostAttemptStore(t)
	postAttemptComment(t, database, postAttemptPost, nil, 0)
	tx := postAttemptBegin(t, database)
	postAttemptMessage(t, tx, postAttemptPost, "session:A")
	postAttemptCommit(t, tx)
	tx = postAttemptBegin(t, database)
	postAttemptExec(t, tx, `update public.mirror_carry_armed set armed = false`)
	postAttemptForgedState(t, tx, postAttemptPost)
	postAttemptExec(t, tx, `insert into public.comment_deliveries (comment_id, target, attempt, delivery, state)
		values ($1, 'session:A', 1, 'steer', 'pending')`, postAttemptPost)
	postAttemptExec(t, tx, `insert into public.message_deliveries (message_id, attempt, delivery, session_id, state)
		values ($1, 1, 'steer', 'A', 'pending')`, postAttemptPost)
	postAttemptExec(t, tx, `update public.comment_deliveries set state = 'sent', session_id = 'A' where comment_id = $1`, postAttemptPost)
	postAttemptExec(t, tx, `update public.message_deliveries set state = 'sent' where message_id = $1`, postAttemptPost)
	var untouched bool
	if err := tx.QueryRow(context.Background(), `select
		(select state = 'sent' and post_attempt is null from public.comment_deliveries where comment_id = $1)
		and (select state = 'sent' and comment_target is null and comment_attempt is null from public.message_deliveries where message_id = $1)`,
		postAttemptPost).Scan(&untouched); err != nil || !untouched {
		t.Fatalf("inactive validators preserved legacy delivery writes = %t, %v", untouched, err)
	}
	postAttemptCommit(t, tx)
}

func TestPostAttemptUnmappedDeliveryUpdateDoesNotWaitForPATT(t *testing.T) {
	t.Parallel()
	database := newPostAttemptStore(t)
	postAttemptComment(t, database, postAttemptPost, nil, 0)
	tx := postAttemptBegin(t, database)
	postAttemptUnarmed(t, tx, func() {
		postAttemptExec(t, tx, `insert into public.comment_deliveries (comment_id, target, attempt, delivery, state)
			values ($1, 'role:B', 1, 'steer', 'pending')`, postAttemptPost)
	})
	postAttemptCommit(t, tx)
	holder := postAttemptBegin(t, database)
	postAttemptEntry(t, holder, postAttemptPost)
	tx = postAttemptBegin(t, database)
	postAttemptEntry(t, tx)
	postAttemptExec(t, tx, `set local lock_timeout = '50ms'`)
	var k *int
	if err := tx.QueryRow(context.Background(), `update public.comment_deliveries set state = 'sent', session_id = 'A'
		where comment_id = $1 and target = 'role:B' and attempt = 1 returning post_attempt`, postAttemptPost).Scan(&k); err != nil || k != nil {
		t.Fatalf("unmapped delivery-only update received alias %v or waited for PATT: %v", k, err)
	}
	postAttemptCommit(t, tx)
}

func TestPostAttemptAssignedAddressesAndWitnessesAreImmutable(t *testing.T) {
	t.Parallel()
	database := newPostAttemptStore(t)
	postAttemptComment(t, database, postAttemptPost, nil, 0)
	postAttemptComment(t, database, postAttemptOther, nil, 0)
	tx := postAttemptBegin(t, database)
	postAttemptMessage(t, tx, postAttemptPost, "session:current")
	postAttemptCommit(t, tx)
	tx = postAttemptBegin(t, database)
	postAttemptEntry(t, tx, postAttemptPost)
	postAttemptReserve(t, tx, postAttemptPost, "session:A", 1, 1)
	postAttemptInsert(t, tx, postAttemptPost, "session:A", 1, nil, 1)
	postAttemptReserve(t, tx, postAttemptPost, "role:B", 2, 1)
	postAttemptInsert(t, tx, postAttemptPost, "role:B", 1, nil, 2)
	postAttemptCommit(t, tx)
	tx = postAttemptBegin(t, database)
	postAttemptEntry(t, tx)
	postAttemptExec(t, tx, `insert into public.message_deliveries
		(message_id, attempt, comment_target, comment_attempt, delivery, session_id, state)
		values ($1, 2, 'role:B', 1, 'steer', 'A', 'pending')`, postAttemptPost)
	for _, assignment := range []string{"post_attempt = 8", "post_attempt = null", "target = 'session:other'", "attempt = 2", "comment_id = '" + postAttemptOther + "'"} {
		postAttemptRefused(t, tx, "reassigning a comment address: "+assignment, `update public.comment_deliveries set `+assignment+
			` where comment_id = $1 and target = 'role:B' and attempt = 1`, postAttemptPost)
	}
	for _, assignment := range []string{"comment_target = 'session:A'", "comment_attempt = 2", "comment_target = null, comment_attempt = null", "attempt = 3", "message_id = '" + postAttemptOther + "'"} {
		postAttemptRefused(t, tx, "reassigning a message witness: "+assignment, `update public.message_deliveries set `+assignment+
			` where message_id = $1 and attempt = 2`, postAttemptPost)
	}
	postAttemptExec(t, tx, `update public.comment_deliveries set state = 'sent', session_id = 'A', delivery = 'btw'
		where comment_id = $1 and target = 'role:B' and attempt = 1`, postAttemptPost)
	postAttemptExec(t, tx, `update public.message_deliveries set state = 'sent', session_id = 'A', delivery = 'btw' where message_id = $1 and attempt = 2`, postAttemptPost)
	postAttemptCommit(t, tx)
}

func TestPostAttemptValidatorsRequireExactReservationOrSource(t *testing.T) {
	t.Parallel()
	database := newPostAttemptStore(t)
	postAttemptComment(t, database, postAttemptPost, nil, 0)
	postAttemptComment(t, database, postAttemptOther, nil, 0)
	tx := postAttemptBegin(t, database)
	postAttemptMessage(t, tx, postAttemptPost, "session:current")
	postAttemptCommit(t, tx)
	tx = postAttemptBegin(t, database)
	postAttemptEntry(t, tx, postAttemptPost, postAttemptOther)
	postAttemptRefused(t, tx, "echo guard without a reservation", `insert into public.comment_deliveries
		(comment_id, target, attempt, post_attempt, delivery, state) values ($1, 'session:A', 1, 1, 'steer', 'pending')`, postAttemptPost)
	postAttemptRefused(t, tx, "an omitted alias without a reservation", `insert into public.comment_deliveries
		(comment_id, target, attempt, delivery, state) values ($1, 'session:A', 1, 'steer', 'pending')`, postAttemptPost)
	postAttemptReserve(t, tx, postAttemptPost, "role:B", 1, 1)
	for _, pair := range []struct {
		post, target string
		n, k         int
	}{
		{postAttemptPost, "role:B", 2, 1},
		{postAttemptPost, "role:B", 1, 2},
		{postAttemptPost, "session:A", 1, 1},
		{postAttemptOther, "role:B", 1, 1},
	} {
		postAttemptRefused(t, tx, "a different full comment address", `insert into public.comment_deliveries
			(comment_id, target, attempt, post_attempt, delivery, state) values ($1, $2, $3, $4, 'steer', 'pending')`,
			pair.post, pair.target, pair.n, pair.k)
	}
	for _, witness := range []struct {
		target any
		n      any
		k      int
	}{
		{nil, nil, 1},
		{"session:A", 1, 1},
		{"role:B", 2, 1},
		{"role:B", 1, 2},
	} {
		postAttemptRefused(t, tx, "a missing or different message witness", `insert into public.message_deliveries
			(message_id, attempt, comment_target, comment_attempt, delivery, session_id, state)
			values ($1, $2, $3, $4, 'steer', '', 'pending')`, postAttemptPost, witness.k, witness.target, witness.n)
	}
	postAttemptOutstanding(t, tx, postAttemptPost, true)
	postAttemptExec(t, tx, `insert into public.message_deliveries
		(message_id, attempt, comment_target, comment_attempt, delivery, session_id, state)
		values ($1, 1, 'role:B', 1, 'steer', '', 'pending')`, postAttemptPost)
	postAttemptOutstanding(t, tx, postAttemptPost, true)
	var savedSources string
	if err := tx.QueryRow(context.Background(), `select coalesce(
		pg_catalog.current_setting('dispatch.post_attempt_sources', true), '')`).Scan(&savedSources); err != nil {
		t.Fatal(err)
	}
	postAttemptExec(t, tx, `select pg_catalog.set_config('dispatch.post_attempt_sources',
		(coalesce(nullif(pg_catalog.current_setting('dispatch.post_attempt_sources', true), ''), '{}')::jsonb
		|| pg_catalog.jsonb_build_object(d.message_id::text, pg_catalog.jsonb_build_object(
			'target', d.comment_target, 'post_attempt', d.attempt, 'comment_attempt', d.comment_attempt)))::text, true)
		from public.message_deliveries d where d.message_id = $1 and d.attempt = 1`, postAttemptPost)
	postAttemptInsert(t, tx, postAttemptPost, "role:B", 1, 1, 1)
	postAttemptOutstanding(t, tx, postAttemptPost, false)
	postAttemptExec(t, tx, `select pg_catalog.set_config('dispatch.post_attempt_sources', $1, true)`, savedSources)
	postAttemptReserve(t, tx, postAttemptPost, "session:A", 2, 1)
	postAttemptInsert(t, tx, postAttemptPost, "session:A", 1, nil, 2)
	postAttemptOutstanding(t, tx, postAttemptPost, false)
	postAttemptRefused(t, tx, "equal local number but another alias", `insert into public.message_deliveries
		(message_id, attempt, comment_target, comment_attempt, delivery, session_id, state)
		values ($1, 3, 'session:A', 1, 'steer', '', 'pending')`, postAttemptPost)
	postAttemptCommit(t, tx)
}

func TestPostAttemptRollbackClearsRowsAndReservationEvidence(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := newPostAttemptStore(t)
	postAttemptComment(t, database, postAttemptPost, nil, 0)
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	postAttemptExec(t, tx, `select pg_catalog.set_config('dispatch.mirroring', 'on', true)`)
	postAttemptEntry(t, tx, postAttemptPost)
	postAttemptReserve(t, tx, postAttemptPost, "session:A", 1, 1)
	postAttemptInsert(t, tx, postAttemptPost, "session:A", 1, nil, 1)
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	tx, err = conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	postAttemptExec(t, tx, `select pg_catalog.set_config('dispatch.mirroring', 'on', true)`)
	postAttemptRefused(t, tx, "a reservation from the rolled-back transaction", `insert into public.comment_deliveries
		(comment_id, target, attempt, post_attempt, delivery, state) values ($1, 'session:A', 1, 1, 'steer', 'pending')`, postAttemptPost)
	postAttemptEntry(t, tx, postAttemptPost)
	postAttemptReserve(t, tx, postAttemptPost, "session:A", 1, 1)
	postAttemptInsert(t, tx, postAttemptPost, "session:A", 1, nil, 1)
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	postAttemptReserve(t, savepoint, postAttemptPost, "role:B", 2, 1)
	postAttemptInsert(t, savepoint, postAttemptPost, "role:B", 1, nil, 2)
	if err := savepoint.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	postAttemptRefused(t, tx, "a reservation from the rolled-back savepoint", `insert into public.comment_deliveries
		(comment_id, target, attempt, post_attempt, delivery, state) values ($1, 'role:B', 1, 2, 'steer', 'pending')`, postAttemptPost)
	postAttemptReserve(t, tx, postAttemptPost, "role:B", 2, 1)
	postAttemptInsert(t, tx, postAttemptPost, "role:B", 1, nil, 2)
	postAttemptReserve(t, tx, postAttemptPost, "role:C", 3, 1)
	postAttemptOutstanding(t, tx, postAttemptPost, true)
	savepoint, err = tx.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	postAttemptInsert(t, savepoint, postAttemptPost, "role:C", 1, nil, 3)
	postAttemptOutstanding(t, savepoint, postAttemptPost, false)
	if err := savepoint.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	postAttemptOutstanding(t, tx, postAttemptPost, true)
	var inserted bool
	if err := tx.QueryRow(ctx, `select exists (select from public.comment_deliveries
		where comment_id = $1 and target = 'role:C' and attempt = 1)`, postAttemptPost).Scan(&inserted); err != nil || inserted {
		t.Fatalf("rolled-back insertion remains present = %t, %v; want false", inserted, err)
	}
	postAttemptRefused(t, tx, "the restored reservation still requires its insertion", `select * from public.reserve_post_attempt($1, 'session:A')`, postAttemptPost)
	postAttemptInsert(t, tx, postAttemptPost, "role:C", 1, nil, 3)
	postAttemptOutstanding(t, tx, postAttemptPost, false)
	postAttemptReserve(t, tx, postAttemptPost, "session:A", 4, 2)
	postAttemptInsert(t, tx, postAttemptPost, "session:A", 2, nil, 4)
	postAttemptOutstanding(t, tx, postAttemptPost, false)
	postAttemptCommit(t, tx)
}

func TestPostAttemptRetainedFunctionsReadNoMessageTables(t *testing.T) {
	t.Parallel()
	database := newPostAttemptStore(t)
	postAttemptComment(t, database, postAttemptPost, nil, 0)
	tx := postAttemptBegin(t, database)
	postAttemptUnarmed(t, tx, func() {
		postAttemptExec(t, tx, `insert into public.comment_deliveries (comment_id, target, attempt, delivery, state)
			values ($1, 'retained-target', 1, 'steer', 'sent')`, postAttemptPost)
	})
	postAttemptCommit(t, tx)
	if _, err := database.Pool.Exec(context.Background(), `drop table public.message_deliveries cascade; drop table public.messages cascade`); err != nil {
		t.Fatalf("remove message storage from the isolated fixture: %v", err)
	}
	tx = postAttemptBegin(t, database)
	postAttemptEntry(t, tx, postAttemptPost)
	postAttemptReserve(t, tx, postAttemptPost, "role:new", 1, 1)
	postAttemptInsert(t, tx, postAttemptPost, "role:new", 1, nil, 1)
	var k int
	if err := tx.QueryRow(context.Background(), `select public.assign_comment_attempt_alias($1, 'retained-target', 1)`,
		postAttemptPost).Scan(&k); err != nil || k != 2 {
		t.Fatalf("assign after contraction = %d, %v; want 2", k, err)
	}
	postAttemptExec(t, tx, `update public.comment_deliveries set session_id = 'A' where comment_id = $1 and target = 'role:new'`, postAttemptPost)
	postAttemptCommit(t, tx)
}
