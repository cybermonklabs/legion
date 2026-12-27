package store_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestPostAttemptMirrorPreservesDistinctTargetLocalAddresses(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := newPostAttemptStore(t)
	tx := postAttemptBegin(t, database)
	postAttemptExec(t, tx, `insert into public.comments (id, issue_key, author, body, moved)
		values ($1, 'PAIR-1', '{"kind":"user","id":"alice"}', 'Two literal targets.', true)`, postAttemptPost)
	postAttemptExec(t, tx, `select public.mirror_comment_to_message($1)`, postAttemptPost)
	postAttemptCommit(t, tx)

	tx = postAttemptBegin(t, database)
	postAttemptEntry(t, tx, postAttemptPost)
	postAttemptExec(t, tx, `select pg_catalog.set_config('dispatch.mirroring', '', true)`)
	for _, address := range []struct {
		target string
		k, n   int
	}{
		{"role:A", 1, 1},
		{"role:B", 2, 1},
	} {
		postAttemptReserve(t, tx, postAttemptPost, address.target, address.k, address.n)
		var post, target string
		var k, n int
		err := tx.QueryRow(ctx, `insert into public.comment_deliveries
			(comment_id, target, attempt, post_attempt, delivery, session_id, state)
			values ($1, $2, $3, $4, 'steer', 'same-session', 'pending')
			returning comment_id::text, target, attempt, post_attempt`,
			postAttemptPost, address.target, address.n, address.k).Scan(&post, &target, &n, &k)
		if err != nil {
			t.Fatalf("insert originating address (%s,%s,%d) with alias %d: %v",
				postAttemptPost, address.target, address.n, address.k, err)
		}
		if post != postAttemptPost || target != address.target || n != address.n || k != address.k {
			t.Fatalf("originating write returned (%s,%s,%d) with alias %d, want (%s,%s,%d) with alias %d",
				post, target, n, k, postAttemptPost, address.target, address.n, address.k)
		}
	}
	postAttemptCommit(t, tx)

	current := queryOne[bool](t, ctx, database, "the untargeted message presentation", `
		select target is null from public.messages where id = $1`, postAttemptPost)
	if !current {
		t.Fatal("the message acquired a current target from historical attempts")
	}
	got := queryOne[string](t, ctx, database, "all physical twins and their independent witnesses", `
		select coalesce(string_agg(attempt || '=' || coalesce(comment_target, '<null>') || ':' ||
			coalesce(comment_attempt::text, '<null>') || ':' || delivery || ':' || session_id || ':' || state,
			',' order by attempt), '<none>')
		from public.message_deliveries where message_id = $1`, postAttemptPost)
	const want = "1=role:A:1:steer:same-session:pending,2=role:B:1:steer:same-session:pending"
	if got != want {
		t.Fatalf("physical twins = %q, want %q", got, want)
	}

	tx = postAttemptBegin(t, database)
	postAttemptEntry(t, tx)
	postAttemptExec(t, tx, `select pg_catalog.set_config('dispatch.mirroring', '', true)`)
	postAttemptExec(t, tx, `update public.message_deliveries set state = 'sent', envelope_id = 'role-b-envelope'
		where message_id = $1 and attempt = 2`, postAttemptPost)
	postAttemptCommit(t, tx)

	got = queryOne[string](t, ctx, database, "the exact comment address changed by the legacy callback", `
		select coalesce(string_agg(target || ':' || attempt || '=' || coalesce(post_attempt::text, '<null>') ||
			':' || state || ':' || coalesce(envelope_id, '<null>'), ',' order by target, attempt), '<none>')
		from public.comment_deliveries where comment_id = $1`, postAttemptPost)
	const afterCallback = "role:A:1=1:pending:<null>,role:B:1=2:sent:role-b-envelope"
	if got != afterCallback {
		t.Fatalf("comment addresses after legacy attempt 2 changed = %q, want %q", got, afterCallback)
	}
}

func postAttemptMirrorExpect(t *testing.T, tx pgx.Tx, what, statement, want string, args ...any) {
	t.Helper()
	var got string
	if err := tx.QueryRow(context.Background(), statement, args...).Scan(&got); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	if got != want {
		t.Errorf("%s = %q, want %q", what, got, want)
	}
}

func postAttemptMirrorPairedHistory(t *testing.T) *store.Store {
	t.Helper()
	database := newPostAttemptStore(t)
	tx := postAttemptBegin(t, database)
	postAttemptExec(t, tx, `insert into public.comments (id, issue_key, author, body, moved)
		values ($1, 'PAIR-1', '{"kind":"user","id":"alice"}', 'Retained target history.', true)`, postAttemptPost)
	postAttemptExec(t, tx, `insert into public.comment_mentions (comment_id, target, delivery)
		values ($1, 'role:A', 'btw')`, postAttemptPost)
	postAttemptExec(t, tx, `insert into public.events (issue_key, seq, type, actor, payload, notify)
		values ('PAIR-1', 1, 'comment.created', '{"kind":"user","id":"alice"}',
			pg_catalog.jsonb_build_object('id', $1::text), false)`, postAttemptPost)
	postAttemptExec(t, tx, `select public.mirror_comment_to_message($1)`, postAttemptPost)
	postAttemptCommit(t, tx)

	tx = postAttemptBegin(t, database)
	postAttemptEntry(t, tx, postAttemptPost)
	for _, address := range []struct {
		target, mode string
		k            int
	}{
		{"role:A", "btw", 1},
		{"role:B", "steer", 2},
	} {
		postAttemptReserve(t, tx, postAttemptPost, address.target, address.k, 1)
		postAttemptExec(t, tx, `insert into public.comment_deliveries
			(comment_id, target, attempt, post_attempt, delivery, session_id, state)
			values ($1, $2, 1, $3, $4, 'same-session', 'pending')`,
			postAttemptPost, address.target, address.k, address.mode)
		postAttemptExec(t, tx, `insert into public.message_deliveries
			(message_id, attempt, comment_target, comment_attempt, delivery, session_id, state)
			values ($1, $2, $3, 1, $4, 'same-session', 'pending')`,
			postAttemptPost, address.k, address.target, address.mode)
	}
	postAttemptCommit(t, tx)
	return database
}

func TestPostAttemptMirrorFreezesOriginalTargetAndRangeBeforeLaterWork(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := mirrorBeforeTheCopy(t)
	base := noPathBodies(t, ctx, database)
	for _, statement := range []string{
		`insert into public.messages (id, issue_key, author, body, target)
			values ($1, 'MOVED-1', '{"kind":"user","id":"alice"}', 'Original history.', 'seed-target')`,
		`insert into public.message_deliveries (message_id, attempt, delivery, session_id, state)
			values ($1, 1, 'btw', 'same-session', 'pending'), ($1, 3, 'steer', 'same-session', 'pending')`,
	} {
		if _, err := database.Pool.Exec(ctx, statement, postAttemptPost); err != nil {
			t.Fatalf("seed original legacy history: %v", err)
		}
	}
	if err := database.MigrateThrough(ctx, mirrorTriggersMigration); err != nil {
		t.Fatalf("apply the mirror migrations without the copy: %v", err)
	}
	noPathPin(t, ctx, database, base)
	tx := postAttemptBegin(t, database)
	postAttemptEntry(t, tx)
	postAttemptExec(t, tx, `set local search_path = ''`)
	postAttemptExec(t, tx, `select public.mirror_message_to_comment($1)`, postAttemptPost)
	postAttemptMirrorExpect(t, tx, "the original INSERT's frozen metadata", `
		select coalesce(attempt_import_target, '<null>') || ':' || attempt_import_through
		from public.comments where id = $1`, "seed-target:3", postAttemptPost)
	postAttemptMirrorExpect(t, tx, "attempts still awaiting the copy", `
		select count(*)::text from public.comment_deliveries where comment_id = $1`, "0", postAttemptPost)
	postAttemptCommit(t, tx)

	tx = postAttemptBegin(t, database)
	postAttemptEntry(t, tx, postAttemptPost)
	postAttemptExec(t, tx, `update public.messages set target = 'role:later' where id = $1`, postAttemptPost)
	postAttemptExec(t, tx, `select pg_catalog.set_config('dispatch.mirroring', '', true)`)
	postAttemptReserve(t, tx, postAttemptPost, "role:later", 4, 1)
	var k, n int
	var target string
	err := tx.QueryRow(ctx, `insert into public.message_deliveries
		(message_id, attempt, comment_target, comment_attempt, delivery, session_id, state)
		values ($1, 4, 'role:later', 1, 'steer', 'same-session', 'pending')
		returning attempt, comment_target, comment_attempt`, postAttemptPost).Scan(&k, &target, &n)
	if err != nil || k != 4 || target != "role:later" || n != 1 {
		t.Fatalf("later originating address = (k=%d,%q,%d), %v; want (k=4,role:later,1)", k, target, n, err)
	}
	postAttemptCommit(t, tx)

	tx = postAttemptBegin(t, database)
	postAttemptEntry(t, tx)
	postAttemptExec(t, tx, `set local search_path = ''`)
	postAttemptExec(t, tx, `select pg_catalog.set_config('dispatch.mirroring', '', true)`)
	postAttemptExec(t, tx, `update public.message_deliveries set state = 'sent', envelope_id = 'original-three'
		where message_id = $1 and attempt = 3`, postAttemptPost)
	postAttemptMirrorExpect(t, tx, "the original callback's fixed comment address", `
		select target || ':' || attempt || '=' || post_attempt || ':' || state || ':' || envelope_id
		from public.comment_deliveries where comment_id = $1 and post_attempt = 3`,
		"seed-target:3=3:sent:original-three", postAttemptPost)
	postAttemptMirrorExpect(t, tx, "the original callback's independent witness", `
		select comment_target || ':' || comment_attempt from public.message_deliveries
		where message_id = $1 and attempt = 3`, "seed-target:3", postAttemptPost)
	postAttemptMirrorExpect(t, tx, "the later target's unchanged address", `
		select target || ':' || attempt || '=' || post_attempt || ':' || state
		from public.comment_deliveries where comment_id = $1 and post_attempt = 4`,
		"role:later:1=4:pending", postAttemptPost)
	postAttemptMirrorExpect(t, tx, "metadata after a later target and original callback", `
		select attempt_import_target || ':' || attempt_import_through
		from public.comments where id = $1`, "seed-target:3", postAttemptPost)
	postAttemptMirrorExpect(t, tx, "PATT locks taken by an original callback", `
		select count(*)::text from pg_catalog.pg_locks where pid = pg_catalog.pg_backend_pid()
		and locktype = 'advisory' and classid = x'50415454'::int::oid`, "0")
	postAttemptCommit(t, tx)
}

func TestPostAttemptMirrorKeepsCommentFirstMovedImportRangeEmpty(t *testing.T) {
	t.Parallel()
	database := newPostAttemptStore(t)
	tx := postAttemptBegin(t, database)
	postAttemptExec(t, tx, `insert into public.comments (id, issue_key, author, body, moved)
		values ($1, 'PAIR-1', '{"kind":"user","id":"alice"}', 'A moved thread.', true)`, postAttemptPost)
	postAttemptExec(t, tx, `select public.mirror_comment_to_message($1)`, postAttemptPost)
	postAttemptExec(t, tx, `select pg_catalog.set_config('dispatch.mirroring', '', true)`)
	postAttemptExec(t, tx, `insert into public.comments (id, issue_key, author, body, reply_to, answers)
		values ($1, 'PAIR-1', '{"kind":"user","id":"alice"}', 'A comment-first reply.', $2, $2)`,
		postAttemptOther, postAttemptPost)
	postAttemptMirrorExpect(t, tx, "the reply's moved mark and empty import range", `
		select moved::text || ':' || coalesce(attempt_import_target, '<null>') || ':' || attempt_import_through
		from public.comments where id = $1`, "true:<null>:0", postAttemptOther)
	postAttemptCommit(t, tx)

	tx = postAttemptBegin(t, database)
	postAttemptEntry(t, tx, postAttemptOther)
	postAttemptExec(t, tx, `update public.messages set target = 'role:later-twin' where id = $1`, postAttemptOther)
	postAttemptReserve(t, tx, postAttemptOther, "role:later-twin", 1, 1)
	postAttemptExec(t, tx, `select pg_catalog.set_config('dispatch.mirroring', '', true)`)
	postAttemptExec(t, tx, `insert into public.message_deliveries
		(message_id, attempt, comment_target, comment_attempt, delivery, session_id, state)
		values ($1, 1, 'role:later-twin', 1, 'steer', 'same-session', 'pending')`, postAttemptOther)
	postAttemptExec(t, tx, `update public.messages set body = 'The message twin now has history.' where id = $1`, postAttemptOther)
	postAttemptMirrorExpect(t, tx, "comment-first metadata after message-side work", `
		select moved::text || ':' || coalesce(attempt_import_target, '<null>') || ':' || attempt_import_through
		from public.comments where id = $1`, "true:<null>:0", postAttemptOther)
	postAttemptMirrorExpect(t, tx, "the comment-first originating pair", `
		select target || ':' || attempt || '=' || post_attempt
		from public.comment_deliveries where comment_id = $1`, "role:later-twin:1=1", postAttemptOther)
	postAttemptCommit(t, tx)
}

func TestPostAttemptMirrorMentionTransitionsRetainEveryAddress(t *testing.T) {
	t.Parallel()
	database := postAttemptMirrorPairedHistory(t)
	tx := postAttemptBegin(t, database)
	postAttemptEntry(t, tx)
	postAttemptExec(t, tx, `select pg_catalog.set_config('dispatch.mirroring', '', true)`)
	for _, transition := range []struct {
		name, statement, target string
	}{
		{"several mentions", `insert into public.comment_mentions (comment_id, target, delivery)
			values ($1, 'role:B', 'steer')`, "<null>"},
		{"only the second mention", `delete from public.comment_mentions where comment_id = $1 and target = 'role:A'`, "role:B"},
		{"several mentions again", `insert into public.comment_mentions (comment_id, target, delivery)
			values ($1, 'role:A', 'btw')`, "<null>"},
		{"only the first mention", `delete from public.comment_mentions where comment_id = $1 and target = 'role:B'`, "role:A"},
	} {
		postAttemptExec(t, tx, transition.statement, postAttemptPost)
		postAttemptMirrorExpect(t, tx, transition.name+" current target", `
			select coalesce(target, '<null>') from public.messages where id = $1`, transition.target, postAttemptPost)
		postAttemptMirrorExpect(t, tx, transition.name+" retained comment addresses", `
			select coalesce(string_agg(target || ':' || attempt || '=' || post_attempt || ':' || delivery,
				',' order by post_attempt), '<none>')
			from public.comment_deliveries where comment_id = $1`,
			"role:A:1=1:btw,role:B:1=2:steer", postAttemptPost)
		postAttemptMirrorExpect(t, tx, transition.name+" retained physical witnesses", `
			select coalesce(string_agg(attempt || '=' || coalesce(comment_target, '<null>') || ':' ||
				coalesce(comment_attempt::text, '<null>') || ':' || delivery, ',' order by attempt), '<none>')
			from public.message_deliveries where message_id = $1`,
			"1=role:A:1:btw,2=role:B:1:steer", postAttemptPost)
		postAttemptMirrorExpect(t, tx, transition.name+" frozen import metadata", `
			select coalesce(attempt_import_target, '<null>') || ':' || attempt_import_through
			from public.comments where id = $1`, "<null>:0", postAttemptPost)
	}
	postAttemptExec(t, tx, `update public.comments set deleted_at = pg_catalog.now(),
		deleted_by = '{"kind":"user","id":"alice"}' where id = $1`, postAttemptPost)
	postAttemptMirrorExpect(t, tx, "soft deletion retains both attempt histories", `
		select (select count(*) from public.comment_deliveries where comment_id = $1)::text || ':' ||
			(select count(*) from public.message_deliveries where message_id = $1)::text`, "2:2", postAttemptPost)
	postAttemptMirrorExpect(t, tx, "PATT locks taken by mention transitions and soft deletion", `
		select count(*)::text from pg_catalog.pg_locks where pid = pg_catalog.pg_backend_pid()
		and locktype = 'advisory' and classid = x'50415454'::int::oid`, "0")
	postAttemptCommit(t, tx)
}

func TestPostAttemptMirrorMentionModeUsesItsLiteralTarget(t *testing.T) {
	t.Parallel()
	for _, existingMode := range []string{"", "steer", "btw"} {
		name := "missing mention"
		if existingMode != "" {
			name = "existing " + existingMode + " mention"
		}
		t.Run(name, func(t *testing.T) {
			database := postAttemptMirrorPairedHistory(t)
			tx := postAttemptBegin(t, database)
			postAttemptEntry(t, tx)
			postAttemptExec(t, tx, `update public.messages set target = 'role:B' where id = $1`, postAttemptPost)
			if existingMode != "" {
				postAttemptExec(t, tx, `insert into public.comment_mentions (comment_id, target, delivery)
					values ($1, 'role:B', $2)`, postAttemptPost, existingMode)
			}
			postAttemptExec(t, tx, `set local search_path = ''`)
			postAttemptExec(t, tx, `select public.mirror_message_mention($1)`, postAttemptPost)
			postAttemptMirrorExpect(t, tx, name+" mode", `
				select string_agg(target || ':' || delivery, ',' order by target)
				from public.comment_mentions where comment_id = $1`, "role:A:btw,role:B:steer", postAttemptPost)
			postAttemptCommit(t, tx)
		})
	}
}

func TestPostAttemptMirrorRecursiveOriginalCarryNeedsNoPATT(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := mirrorBeforeTheCopy(t)
	base := noPathBodies(t, ctx, database)
	for _, row := range []struct {
		statement string
		args      []any
	}{
		{`insert into public.messages (id, issue_key, author, body, target)
			values ($1, 'MOVED-1', '{"kind":"user","id":"alice"}', 'Original parent.', 'seed-target')`, []any{postAttemptPost}},
		{`insert into public.message_deliveries (message_id, attempt, delivery, session_id, state)
			values ($1, 1, 'btw', 'same-session', 'sent')`, []any{postAttemptPost}},
		{`insert into public.messages (id, issue_key, author, body, target, in_reply_to)
			values ($1, 'MOVED-1', '{"kind":"user","id":"alice"}', 'Original child.', 'role:child', $2)`,
			[]any{postAttemptOther, postAttemptPost}},
	} {
		if _, err := database.Pool.Exec(ctx, row.statement, row.args...); err != nil {
			t.Fatalf("seed the original recursive thread: %v", err)
		}
	}
	if err := database.MigrateThrough(ctx, mirrorTriggersMigration); err != nil {
		t.Fatalf("apply the mirror migrations without the copy: %v", err)
	}
	noPathPin(t, ctx, database, base)
	holder := postAttemptBegin(t, database)
	postAttemptEntry(t, holder, postAttemptPost, postAttemptOther)
	tx := postAttemptBegin(t, database)
	postAttemptEntry(t, tx)
	postAttemptExec(t, tx, `set local lock_timeout = '50ms'`)
	postAttemptExec(t, tx, `set local search_path = ''`)
	postAttemptExec(t, tx, `select public.mirror_carry_message($1)`, postAttemptOther)
	postAttemptMirrorExpect(t, tx, "the recursively imported original pair", `
		select target || ':' || attempt || '=' || post_attempt from public.comment_deliveries
		where comment_id = $1`, "seed-target:1=1", postAttemptPost)
	postAttemptMirrorExpect(t, tx, "the recursive original witness", `
		select comment_target || ':' || comment_attempt from public.message_deliveries
		where message_id = $1 and attempt = 1`, "seed-target:1", postAttemptPost)
	postAttemptMirrorExpect(t, tx, "the recursively carried child", `
		select reply_to::text || ':' || answers::text from public.comments where id = $1`,
		postAttemptPost+":"+postAttemptPost, postAttemptOther)
	postAttemptMirrorExpect(t, tx, "PATT locks taken by recursive original carry", `
		select count(*)::text from pg_catalog.pg_locks where pid = pg_catalog.pg_backend_pid()
		and locktype = 'advisory' and classid = x'50415454'::int::oid`, "0")
	postAttemptCommit(t, tx)
}

func TestPostAttemptMirrorRecursiveAssignedCarryNeedsNoPATT(t *testing.T) {
	t.Parallel()
	database := newPostAttemptStore(t)
	noPathPin(t, t.Context(), database, noPathBodies(t, t.Context(), mirrorBeforeTheCopy(t)))
	tx := postAttemptBegin(t, database)
	postAttemptExec(t, tx, `insert into public.comments (id, issue_key, author, body, moved)
		values ($1, 'PAIR-1', '{"kind":"user","id":"alice"}', 'Assigned parent.', true)`, postAttemptPost)
	postAttemptExec(t, tx, `insert into public.comments (id, issue_key, author, body, moved, reply_to, answers)
		values ($1, 'PAIR-1', '{"kind":"user","id":"alice"}', 'Assigned child.', true, $2, $2)`,
		postAttemptOther, postAttemptPost)
	postAttemptCommit(t, tx)
	tx = postAttemptBegin(t, database)
	postAttemptEntry(t, tx, postAttemptPost)
	postAttemptReserve(t, tx, postAttemptPost, "role:A", 1, 1)
	postAttemptInsert(t, tx, postAttemptPost, "role:A", 1, 1, 1)
	postAttemptReserve(t, tx, postAttemptPost, "role:B", 2, 1)
	postAttemptInsert(t, tx, postAttemptPost, "role:B", 1, 2, 2)
	postAttemptCommit(t, tx)

	holder := postAttemptBegin(t, database)
	postAttemptEntry(t, holder, postAttemptPost, postAttemptOther)
	tx = postAttemptBegin(t, database)
	postAttemptEntry(t, tx)
	postAttemptExec(t, tx, `set local lock_timeout = '50ms'`)
	postAttemptExec(t, tx, `set local search_path = ''`)
	postAttemptExec(t, tx, `select public.mirror_carry_comment($1)`, postAttemptOther)
	postAttemptMirrorExpect(t, tx, "all recursively carried assigned witnesses", `
		select coalesce(string_agg(attempt || '=' || coalesce(comment_target, '<null>') || ':' ||
			coalesce(comment_attempt::text, '<null>'), ',' order by attempt), '<none>')
		from public.message_deliveries where message_id = $1`, "1=role:A:1,2=role:B:1", postAttemptPost)
	postAttemptMirrorExpect(t, tx, "the recursively carried message child", `
		select in_reply_to::text from public.messages where id = $1`, postAttemptPost, postAttemptOther)
	postAttemptMirrorExpect(t, tx, "PATT locks taken by recursive assigned carry", `
		select count(*)::text from pg_catalog.pg_locks where pid = pg_catalog.pg_backend_pid()
		and locktype = 'advisory' and classid = x'50415454'::int::oid`, "0")
	postAttemptCommit(t, tx)
}

func TestPostAttemptMirrorMissingSourceDoesNotDeleteItsTwin(t *testing.T) {
	t.Parallel()
	for _, side := range []string{"comment", "message"} {
		t.Run(side, func(t *testing.T) {
			database := postAttemptMirrorPairedHistory(t)
			tx := postAttemptBegin(t, database)
			postAttemptEntry(t, tx)
			postAttemptExec(t, tx, `set local search_path = ''`)
			if side == "comment" {
				postAttemptExec(t, tx, `delete from public.comment_deliveries
					where comment_id = $1 and target = 'role:A' and attempt = 1`, postAttemptPost)
				postAttemptExec(t, tx, `select public.mirror_comment_delivery_to_message($1, 'role:A', 1)`, postAttemptPost)
				postAttemptMirrorExpect(t, tx, "the message twin after injected comment loss", `
					select coalesce(string_agg(attempt || '=' || coalesce(comment_target, '<null>') || ':' ||
						coalesce(comment_attempt::text, '<null>'), ',' order by attempt), '<none>')
					from public.message_deliveries where message_id = $1`, "1=role:A:1,2=role:B:1", postAttemptPost)
				postAttemptMirrorExpect(t, tx, "the injected comment loss remains visible", `
					select count(*)::text from public.comment_deliveries
					where comment_id = $1 and target = 'role:A' and attempt = 1`, "0", postAttemptPost)
			} else {
				postAttemptExec(t, tx, `delete from public.message_deliveries where message_id = $1 and attempt = 1`, postAttemptPost)
				postAttemptExec(t, tx, `select public.mirror_message_delivery_to_comment($1, 1)`, postAttemptPost)
				postAttemptMirrorExpect(t, tx, "the comment twin after injected message loss", `
					select coalesce(string_agg(target || ':' || attempt || '=' || post_attempt,
						',' order by post_attempt), '<none>')
					from public.comment_deliveries where comment_id = $1`, "role:A:1=1,role:B:1=2", postAttemptPost)
				postAttemptMirrorExpect(t, tx, "the injected message loss remains visible", `
					select count(*)::text from public.message_deliveries where message_id = $1 and attempt = 1`, "0", postAttemptPost)
			}
			postAttemptCommit(t, tx)
		})
	}
}

func TestPostAttemptMirrorRefusesUnassignedMovedCarryWithoutAllocating(t *testing.T) {
	t.Parallel()
	database := newPostAttemptStore(t)
	tx := postAttemptBegin(t, database)
	postAttemptUnarmed(t, tx, func() {
		postAttemptExec(t, tx, `insert into public.comments (id, issue_key, author, body, moved)
			values ($1, 'PAIR-1', '{"kind":"user","id":"alice"}', 'An unassigned moved attempt.', true)`, postAttemptPost)
		postAttemptExec(t, tx, `insert into public.comment_deliveries (comment_id, target, attempt, delivery, state)
			values ($1, 'role:A', 1, 'steer', 'pending')`, postAttemptPost)
	})
	postAttemptCommit(t, tx)
	tx = postAttemptBegin(t, database)
	postAttemptEntry(t, tx)
	postAttemptRefused(t, tx, "recursive carry of an unassigned non-original moved attempt",
		`select public.mirror_carry_comment($1)`, postAttemptPost)
	postAttemptMirrorExpect(t, tx, "no alias allocated by the refused carry", `
		select coalesce(post_attempt::text, '<null>') from public.comment_deliveries
		where comment_id = $1 and target = 'role:A' and attempt = 1`, "<null>", postAttemptPost)
	postAttemptMirrorExpect(t, tx, "no partial message committed by the refused carry", `
		select count(*)::text from public.messages where id = $1`, "0", postAttemptPost)
	postAttemptMirrorExpect(t, tx, "PATT locks taken by the refused carry", `
		select count(*)::text from pg_catalog.pg_locks where pid = pg_catalog.pg_backend_pid()
		and locktype = 'advisory' and classid = x'50415454'::int::oid`, "0")
	postAttemptCommit(t, tx)
}

func TestPostAttemptMirrorRoleOwnerUsesTheHeadTargetWitness(t *testing.T) {
	t.Parallel()
	database := newPostAttemptStore(t)
	tx := postAttemptBegin(t, database)
	postAttemptExec(t, tx, `update public.mirror_carry_armed set armed = false`)
	postAttemptExec(t, tx, `insert into public.messages (id, author, body, target)
		values ($1, '{"kind":"user","id":"alice"}', 'A direct role thread.', 'role:head')`, postAttemptPost)
	postAttemptExec(t, tx, `insert into public.comments (id, author, body, moved, carried_role, send_key_form)
		values ($1, '{"kind":"user","id":"alice"}', 'A direct role thread.', true, 'role:head', 'message')`, postAttemptPost)
	postAttemptExec(t, tx, `insert into public.message_deliveries
		(message_id, attempt, comment_target, comment_attempt, delivery, session_id, state)
		values ($1, 1, 'role:other', 1, 'steer', 'wrong-owner', 'sent'),
			($1, 2, 'role:head', 1, 'steer', 'head-owner', 'sent')`, postAttemptPost)
	postAttemptExec(t, tx, `update public.mirror_carry_armed set armed = true`)
	postAttemptExec(t, tx, `set local search_path = ''`)
	postAttemptMirrorExpect(t, tx, "the head's witness-matched owner", `
		select public.mirror_message_owner($1)`, "head-owner", postAttemptPost)
	postAttemptCommit(t, tx)
}

func TestPostAttemptMirrorUsesTheWinningConcurrentCapture(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	database := newPostAttemptStore(t)
	tx := postAttemptBegin(t, database)
	postAttemptExec(t, tx, `insert into public.messages (id, issue_key, author, body, target)
		values ($1, 'PAIR-1', '{"kind":"user","id":"alice"}', 'A concurrent capture.', 'role:losing-proposal')`, postAttemptPost)
	postAttemptCommit(t, tx)
	winner := postAttemptBegin(t, database)
	postAttemptExec(t, winner, `insert into public.comments
		(id, issue_key, author, body, moved, attempt_import_target, attempt_import_through)
		values ($1, 'PAIR-1', '{"kind":"user","id":"alice"}', 'The winning capture.', true, 'seed-target', 3)`, postAttemptPost)

	tx = postAttemptBegin(t, database)
	postAttemptEntry(t, tx)
	type captureResult struct {
		target  string
		through int
		err     error
	}
	results := make(chan captureResult, 1)
	done := make(chan struct{})
	var pid int
	if err := tx.QueryRow(ctx, `select pg_catalog.pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	go func() {
		defer close(done)
		_, err := tx.Exec(ctx, `select public.mirror_message_to_comment($1)`, postAttemptPost)
		result := captureResult{err: err}
		if err == nil {
			result.err = tx.QueryRow(ctx, `select attempt_import_target, attempt_import_through
				from public.comments where id = $1`, postAttemptPost).Scan(&result.target, &result.through)
		}
		results <- result
	}()
	defer func() {
		cancel()
		_ = winner.Rollback(context.Background())
		<-done
	}()
	testwait.Until(t, "the losing capture to wait on the winning INSERT", func() (bool, bool) {
		select {
		case result := <-results:
			t.Fatalf("the losing capture ended before its INSERT waited: %v", result.err)
		default:
		}
		var blocked bool
		if err := database.Pool.QueryRow(ctx, `select cardinality(pg_catalog.pg_blocking_pids($1)) > 0`, pid).Scan(&blocked); err != nil {
			t.Fatalf("read the losing capture's lock wait: %v", err)
		}
		return blocked, blocked
	})
	postAttemptCommit(t, winner)
	select {
	case result := <-results:
		if result.err != nil || result.target != "seed-target" || result.through != 3 {
			t.Fatalf("losing capture read (%q,%d), %v; want the winner's (seed-target,3)",
				result.target, result.through, result.err)
		}
	case <-ctx.Done():
		t.Fatalf("the losing capture did not finish: %v", ctx.Err())
	}
	postAttemptCommit(t, tx)
}
