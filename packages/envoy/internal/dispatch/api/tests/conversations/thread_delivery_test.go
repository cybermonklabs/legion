//go:build testhooks

package conversations_test

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestACallerFindsTheRecipientOfAThreadThroughItsIndexes(t *testing.T) {
	t.Parallel()
	const (
		root     = "00000000-0000-4000-8000-000000000001"
		reply    = "00000000-0000-4000-8000-000000000002"
		unread   = "00000000-0000-4000-8000-000000000003"
		worker   = "session:worker"
		delivery = "aside"
	)
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into projects (key, name, default_assignee) values ('THREAD', 'Threads', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank) values
			('THREAD-1', 'THREAD', 1, 'The thread', '{"kind":"user","id":"alice"}', 'n');
		insert into comments (id, issue_key, author, body, reply_to) values
			('`+root+`', 'THREAD-1', '{"kind":"user","id":"alice"}', 'Is it done?', null),
			('`+reply+`', 'THREAD-1', '{"kind":"session","id":"worker"}', 'Nearly.', '`+root+`'),
			('`+unread+`', 'THREAD-1', '{"kind":"user","id":"alice"}', 'A note.', null);
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, queues_unknown_session) values
			('`+root+`', '`+worker+`', 1, 'steer', 'worker', 'sent', true),
			('`+root+`', '`+worker+`', 2, '`+delivery+`', 'worker', 'sent', true);
		update comment_deliveries set created_at = created_at + attempt * interval '1 minute'
	`); err != nil {
		t.Fatalf("seed the thread: %v", err)
	}

	type recipient struct{ Target, Delivery string }
	read := func(ctx context.Context, pool *store.Pool) map[string]recipient {
		t.Helper()
		found := map[string]recipient{}
		for name, recipientOf := range map[string]func(string) string{"mention": core.MessageMentionSQL, "address": core.AddressedToSQL} {
			for _, post := range []string{root, reply, unread} {
				target, how, err := conversationkit.ThreadDelivery(ctx, pool, "THREAD-1", post, recipientOf)
				if err != nil {
					t.Fatalf("read the recipient of %s by its %s: %v", post, name, err)
				}
				found[name+" of "+post] = recipient{core.Deref(target), how}
			}
		}
		return found
	}
	got := read(t.Context(), database.Pool)
	for _, post := range []string{root, reply} {
		for _, name := range []string{"mention", "address"} {
			if want := (recipient{worker, delivery}); got[name+" of "+post] != want {
				t.Errorf("the %s of %s is %+v, want %+v", name, post, got[name+" of "+post], want)
			}
		}
	}
	storetest.RequireSameReadByIndex(t, database, store.Viewer{Person: "alice", Sees: []string{"THREAD"}}, read)
}
