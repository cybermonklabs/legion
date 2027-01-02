package graphcensus

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Three of the eight rows are owed: a new comment's unpublished event where an attempt has no
// delivery intent, and each unsettled fallback copy, the copy of a comment whose attempts all have
// intents included. The other comment's unpublished event, a copy that was sent, and an edit, a
// resolution and a moved anchor of the older comment are owed by nobody.
func TestTheCopiesAnOlderBuildOwesAreCounted(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	requireOwed := func(when string, want CopiesOwed) {
		t.Helper()
		owed, err := CopiesOwedBeforeIntents(t.Context(), database)
		if err != nil {
			t.Fatalf("count the copies owed %s: %v", when, err)
		}
		if owed != want {
			t.Fatalf("the copies owed %s = %+v, want %+v", when, owed, want)
		}
	}
	requireOwed("on an empty database", CopiesOwed{})

	if _, err := database.Pool.Exec(t.Context(), `
		insert into projects (key, name, default_assignee) values ('OWED', 'Owed', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('OWED-1', 'OWED', 1, 'One', '{"kind":"user","id":"alice"}', 'U');
		insert into comments (id, issue_key, author, body) values
			('00000000-0000-0000-0000-00000000000a', 'OWED-1', '{"kind":"user","id":"alice"}', 'Before the intents.'),
			('00000000-0000-0000-0000-00000000000b', 'OWED-1', '{"kind":"user","id":"alice"}', 'With its intents.');
		insert into comment_mentions (comment_id, target, delivery)
		select id, target, 'steer' from comments cross join (values ('session:s1'), ('session:s2')) named (target);
		insert into comment_deliveries (comment_id, target, attempt, delivery, state)
		select comment_id, target, 1, delivery, 'failed' from comment_mentions;
		insert into delivery_intents (post_kind, post_id, target, attempt, addressee, reason, delivery, dedupe_id, state)
		select 'comment', comment_id, target, attempt, target, 'mention', delivery, target, 'failed' from comment_deliveries
		where comment_id = '00000000-0000-0000-0000-00000000000b';
		insert into events (issue_key, seq, type, actor, payload, notify)
		select 'OWED-1', row_number() over (order by id), 'comment.created', author, jsonb_build_object('id', id), true
		from comments;
		insert into events (issue_key, seq, type, actor, payload, notify)
		select 'OWED-1', 2 + n, type, '{"kind":"user","id":"alice"}', '{"id":"00000000-0000-0000-0000-00000000000a"}', true
		from unnest(array['comment.edited', 'comment.resolved', 'comment.anchor_refreshed']) with ordinality later (type, n);
		insert into comment_fallback_copies (comment_id, destination, event_id, session_id, settled_at, published) values
			('00000000-0000-0000-0000-00000000000a', 'notifications.agent.s1', 1, 's1', null, false),
			('00000000-0000-0000-0000-00000000000b', 'notifications.agent.s1', 2, 's1', null, false),
			('00000000-0000-0000-0000-00000000000a', 'notifications.agent.s2', 1, 's2', now(), true);
	`); err != nil {
		t.Fatalf("seed the eight rows: %v", err)
	}
	requireOwed("over the eight rows", CopiesOwed{FallbackCopies: 2, CommentEvents: 1})
	if _, err := database.Pool.Exec(t.Context(), `alter table delivery_intents rename to copied_queue`); err != nil {
		t.Fatal(err)
	}
	requireOwed("by the attempts alone", CopiesOwed{FallbackCopies: 2, CommentEvents: 1})
}

func TestRoleTryEndsComeFromTheAttempt(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	for _, row := range []struct {
		name, target, opened, first string
		owed                        bool
	}{
		{"an old attempt tried recently", "role:worker", "80 hours", "1 hour", true},
		{"a recent attempt whose first try expired", "role:worker", "1 hour", "80 hours", false},
		{"a session uses the attempt age", "session:reader", "1 hour", "80 hours", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			var owed bool
			if err := pool.QueryRow(t.Context(), `select `+model.MentionAttemptIsTheMentionsSQL("d")+`
				from (select gen_random_uuid() as comment_id, $1::text as target, 1 as attempt,
					now() - $2::interval as created_at, now() - $3::interval as send_first_tried_at) d`,
				row.target, row.opened, row.first).Scan(&owed); err != nil {
				t.Fatal(err)
			}
			if owed != row.owed {
				t.Errorf("owed = %t, want %t", owed, row.owed)
			}
		})
	}
}
