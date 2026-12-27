package store_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	commentSendStateVersion    = 20261227093000
	deliverySendRecordsVersion = 20261227093001
)

func TestCommentSendStateMigrationKeepsOldAttemptWrites(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.WithTestDeadline(t, enterPostAttemptDatabase(t))
	if _, err := database.Pool.Exec(ctx, `
		create table public.comment_deliveries (
			comment_id uuid not null, target text not null, attempt integer not null,
			delivery text not null check (delivery in ('btw', 'aside', 'steer')),
			session_id text, envelope_id text,
			state text not null check (state in ('pending', 'sent', 'queued', 'failed')),
			error text, resolve_error text, reply_id uuid,
			created_at timestamptz not null default now(), claimed_at timestamptz,
			duplicate boolean not null default false, requested_by jsonb,
			primary key (comment_id, target, attempt)
		);
		insert into public.comment_deliveries (comment_id, target, attempt, delivery, state)
		values ('abcdefab-1234-4567-89ab-abcdefabcdef', 'role:reviewer', 1, 'aside', 'queued')
	`); err != nil {
		t.Fatalf("prepare an earlier writer's attempt: %v", err)
	}
	var before string
	var heap uint32
	if err := database.Pool.QueryRow(ctx, `select to_jsonb(d)::text,
		pg_relation_filenode('public.comment_deliveries'::regclass)
		from public.comment_deliveries d`).Scan(&before, &heap); err != nil {
		t.Fatalf("read the earlier attempt and heap: %v", err)
	}
	if _, err := database.MigrateVersions(ctx, nil, []int{commentSendStateVersion}); err != nil {
		t.Fatalf("apply the nullable attempt facts: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into public.comment_deliveries (comment_id, target, attempt, delivery, state)
		values ('abcdefab-1234-4567-89ab-abcdefabcdef', 'role:reviewer', 2, 'steer', 'pending')
	`); err != nil {
		t.Fatalf("insert with the earlier writer's columns after migration: %v", err)
	}
	var after string
	var sameHeap, unknownFacts bool
	if err := database.Pool.QueryRow(ctx, `select
		(select (to_jsonb(d) - array['text_version', 'text_version_set', 'person_retry',
			'error_session_id', 'shown_as_comment', 'kept_sequence', 'unknown_result', 'retry_number'])::text
		 from public.comment_deliveries d where attempt = 1),
		pg_relation_filenode('public.comment_deliveries'::regclass) = $1,
		bool_and(text_version is null and text_version_set is null and person_retry is null
			and error_session_id is null and shown_as_comment is null and kept_sequence is null
			and unknown_result is null and retry_number is null)
		from public.comment_deliveries`, heap).Scan(&after, &sameHeap, &unknownFacts); err != nil {
		t.Fatalf("read the old and new attempts after migration: %v", err)
	}
	if after != before || !sameHeap || !unknownFacts {
		t.Fatalf("earlier attempts changed: before=%s after=%s same_heap=%t unknown_facts=%t", before, after, sameHeap, unknownFacts)
	}
	var defaults int
	if err := database.Pool.QueryRow(ctx, `select count(*) from pg_catalog.pg_attrdef d
		join pg_catalog.pg_attribute a on a.attrelid = d.adrelid and a.attnum = d.adnum
		where a.attrelid = 'public.comment_deliveries'::regclass
		  and a.attname = any(array['text_version', 'text_version_set', 'person_retry',
			'error_session_id', 'shown_as_comment', 'kept_sequence', 'unknown_result', 'retry_number'])
	`).Scan(&defaults); err != nil {
		t.Fatalf("read defaults on the optional attempt facts: %v", err)
	}
	if defaults != 0 {
		t.Fatalf("optional attempt facts have %d defaults, want none", defaults)
	}
	if _, err := database.Pool.Exec(ctx, `update public.comment_deliveries set
		text_version = '2026-12-27 09:30:00.123456+00', text_version_set = true, person_retry = false,
		error_session_id = 's-unconfirmed', shown_as_comment = true, kept_sequence = 9007199254740993,
		unknown_result = false, retry_number = 9007199254740994 where attempt = 2`); err != nil {
		t.Fatalf("store explicit attempt facts: %v", err)
	}
	var stored bool
	if err := database.Pool.QueryRow(ctx, `select
		text_version = '2026-12-27 09:30:00.123456+00'::timestamptz
		and text_version_set and not person_retry and error_session_id = 's-unconfirmed'
		and shown_as_comment and kept_sequence = 9007199254740993
		and not unknown_result and retry_number = 9007199254740994
		from public.comment_deliveries where attempt = 2`).Scan(&stored); err != nil || !stored {
		t.Fatalf("explicit attempt facts did not round-trip: stored=%t error=%v", stored, err)
	}
	if _, err := database.Pool.Exec(ctx, `
		create table public.comments (id uuid primary key, issue_key text, artifact_id uuid);
		create table public.events (id bigint primary key, type text, created_at timestamptz,
			payload jsonb, actor jsonb, issue_key text, artifact_id uuid);
		insert into public.comments (id, issue_key) values ('abcdefab-1234-4567-89ab-abcdefabcdef', 'TEST-1');
		update public.comment_deliveries set created_at = '2026-12-27 09:00:00+00';
		insert into public.events (id, type, created_at, payload, issue_key)
		values (1, 'comment.delivery', '2026-12-27 09:30:00+00',
			'{"comment_id":"abcdefab-1234-4567-89ab-abcdefabcdef","target":"role:reviewer","attempt":2,"state":"queued","delivery":"steer"}',
			'TEST-1')
	`); err != nil {
		t.Fatalf("prepare a dated attempt with undated send facts: %v", err)
	}
	cut, err := asof.ParseCut("2026-12-27T10:00:00Z")
	if err != nil {
		t.Fatal(err)
	}
	var hidden bool
	if err := database.Pool.QueryRow(asof.WithCut(ctx, cut), `select
		text_version is null and text_version_set is null and person_retry is null
		and error_session_id is null and shown_as_comment is null and kept_sequence is null
		and unknown_result is null and retry_number is null and state = 'queued'
		from comment_deliveries where attempt = 2`).Scan(&hidden); err != nil || !hidden {
		t.Fatalf("the cut exposed undated send facts or lost the dated state: hidden=%t error=%v", hidden, err)
	}
}

func TestDeliverySendRecordsMigrationSeparatesKeptCopies(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.WithTestDeadline(t, enterPostAttemptDatabase(t))
	if _, err := database.MigrateVersions(ctx, nil, []int{20261127073000}); err != nil {
		t.Fatalf("prepare the earlier expiry table: %v", err)
	}
	tx := enterPostAttemptBegin(t, ctx, database)
	if err := store.RecordKeptDeliveryExpiry(ctx, tx, store.KeptDeliveryExpiry{
		EnvelopeID: "repeated-event", Role: "reviewer", PostKind: "comment", PostID: enterPostAttemptTestA,
	}, true); err != nil {
		t.Fatalf("record an earlier expiry: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the earlier expiry: %v", err)
	}
	var before string
	if err := database.Pool.QueryRow(ctx, `select to_jsonb(e)::text from public.kept_delivery_expiries e`).Scan(&before); err != nil {
		t.Fatalf("read the earlier expiry: %v", err)
	}
	if _, err := database.MigrateVersions(ctx, nil, []int{deliverySendRecordsVersion}); err != nil {
		t.Fatalf("apply delivery send records: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into public.kept_delivery_copy_expiries (envelope_id, role, post_kind, post_id, copy_sequence)
		values ('repeated-event', 'reviewer', 'comment', $1, 1),
		       ('repeated-event', 'reviewer', 'comment', $1, 2),
		       ('repeated-event', 'other-role', 'comment', $1, 1),
		       ('repeated-event', 'reviewer', 'message', $1, 1),
		       ('repeated-event', 'reviewer', 'comment', $2, 1)
	`, enterPostAttemptTestA, enterPostAttemptTestB); err != nil {
		t.Fatalf("record distinct copies without post-table parents: %v", err)
	}
	var sequences []int64
	var defaulted bool
	if err := database.Pool.QueryRow(ctx, `select array_agg(copy_sequence order by copy_sequence),
		bool_and(not forward_unconfirmed and recorded_at is not null)
		from public.kept_delivery_copy_expiries
		where envelope_id = 'repeated-event' and role = 'reviewer' and post_kind = 'comment' and post_id = $1
	`, enterPostAttemptTestA).Scan(&sequences, &defaulted); err != nil {
		t.Fatalf("read the repeated keep's distinct sequences: %v", err)
	}
	if !slices.Equal(sequences, []int64{1, 2}) || !defaulted {
		t.Fatalf("kept copies = %v, defaults=%t; want sequences [1 2] with false forward status and a recorded time", sequences, defaulted)
	}
	for _, row := range []struct {
		name     string
		kind     string
		sequence int64
		code     string
	}{
		{"duplicate copy", "comment", 1, "23505"},
		{"zero sequence", "comment", 0, "23514"},
		{"negative sequence", "comment", -1, "23514"},
		{"invalid post kind", "other", 3, "23514"},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, err := database.Pool.Exec(ctx, `insert into public.kept_delivery_copy_expiries
				(envelope_id, role, post_kind, post_id, copy_sequence)
				values ('repeated-event', 'reviewer', $1, $2, $3)`, row.kind, enterPostAttemptTestA, row.sequence)
			enterPostAttemptRequirePgError(t, err, row.code)
		})
	}
	var after string
	if err := database.Pool.QueryRow(ctx, `select to_jsonb(e)::text from public.kept_delivery_expiries e`).Scan(&after); err != nil {
		t.Fatalf("read the earlier expiry after copy records: %v", err)
	}
	if after != before {
		t.Fatalf("sequence-specific records changed an earlier expiry: before=%s after=%s", before, after)
	}
	if _, err := database.Pool.Exec(ctx, `insert into public.kept_delivery_expiries
		(envelope_id, role, post_kind, post_id) values ('old-writer', 'reviewer', 'message', $1)
	`, enterPostAttemptTestB); err != nil {
		t.Fatalf("write an earlier expiry after migration: %v", err)
	}
}

func TestDeliverySendRecordsMigrationKeepsEventRoleSnapshots(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.WithTestDeadline(t, enterPostAttemptDatabase(t))
	if _, err := database.MigrateVersions(ctx, nil, []int{deliverySendRecordsVersion}); err != nil {
		t.Fatalf("apply delivery send records without old tables: %v", err)
	}
	const sends = `[{"comment_id":"abcdefab-1234-4567-89ab-abcdefabcdef","text_version":null,"retry_number":9007199254740993}]`
	if _, err := database.Pool.Exec(ctx, `insert into public.outbox_role_comment_sends (event_id, role, comment_sends)
		values (9007199254740993, 'reviewer', $1::jsonb),
		       (9007199254740993, 'other-role', '[]'),
		       (9007199254740994, 'reviewer', '[]')`, sends); err != nil {
		t.Fatalf("store independent event and role snapshots without event-table parents: %v", err)
	}
	_, duplicate := database.Pool.Exec(ctx, `insert into public.outbox_role_comment_sends (event_id, role, comment_sends)
		values (9007199254740993, 'reviewer', '[]')`)
	enterPostAttemptRequirePgError(t, duplicate, "23505")
	var kept bool
	var count int
	if err := database.Pool.QueryRow(ctx, `select
		(select comment_sends = $1::jsonb and created_at is not null from public.outbox_role_comment_sends
		 where event_id = 9007199254740993 and role = 'reviewer'),
		(select count(*) from public.outbox_role_comment_sends)`, sends).Scan(&kept, &count); err != nil {
		t.Fatalf("read the event and role's frozen snapshot: %v", err)
	}
	if !kept || count != 3 {
		t.Fatalf("event and role snapshots changed or collided: first_kept=%t count=%d, want true and 3", kept, count)
	}
	_, missing := database.Pool.Exec(ctx, `insert into public.outbox_role_comment_sends (event_id, role, comment_sends)
		values (9007199254740995, 'reviewer', null)`)
	enterPostAttemptRequirePgError(t, missing, "23502")
}
