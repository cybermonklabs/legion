package store

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

// The two migrations that add the Inbox's mute: user_threads.muted with the trigger that ends a
// mute with its dismissal, and user_agent_thread_dismissed.muted.
const (
	userThreadsMutedVersion              = 20261216230250
	userAgentThreadDismissedMutedVersion = 20261216230251
)

// TestADismissalStoredBeforeTheMuteIsNoMuteAndEveryRestoreEndsOne: a dismissal of either kind
// stored before the two migrations reads, after them, as no mute, and keeps its mark. A Reply row
// in the Inbox never carries a mute, whatever a write sets, and a restore ends one with its mark
// even when it is the release before's, which sends its statement with no word of a mute while
// both releases serve the database: user_threads_unmute ends it there.
func TestADismissalStoredBeforeTheMuteIsNoMuteAndEveryRestoreEndsOne(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, userThreadsMutedVersion-1)
	dismissed, inInbox, root := uuid.NewString(), uuid.NewString(), uuid.NewString()
	if _, err := store.Pool.Exec(ctx, `
		insert into user_threads (login, thread_id, kind, project_key, read_through, replied_at, dismissed_at)
		values ('alice', $1, 'comment', 'TEST', now(), now(), now()),
		       ('alice', $2, 'comment', 'TEST', now(), now(), null)
	`, dismissed, inInbox); err != nil {
		t.Fatalf("store two Reply rows before the migrations: %v", err)
	}
	if _, err := store.Pool.Exec(ctx, `
		insert into user_agent_thread_dismissed (login, message_id, dismissed_at) values ('alice', $1, now())
	`, root); err != nil {
		t.Fatalf("store an Agent mark before the migrations: %v", err)
	}
	if err := store.migrate(ctx, migrationsThrough(t, userAgentThreadDismissedMutedVersion)); err != nil {
		t.Fatalf("migrate to %d: %v", userAgentThreadDismissedMutedVersion, err)
	}

	thread := func(id string) (bool, bool) {
		t.Helper()
		var marked, muted bool
		if err := store.Pool.QueryRow(ctx, `
			select dismissed_at is not null, muted from user_threads where login = 'alice' and thread_id = $1
		`, id).Scan(&marked, &muted); err != nil {
			t.Fatalf("read alice's row of %s: %v", id, err)
		}
		return marked, muted
	}
	if marked, muted := thread(dismissed); !marked || muted {
		t.Fatalf("the dismissed Reply row reads marked %t, muted %t after the migrations, want its mark and no mute", marked, muted)
	}
	var agentMuted bool
	if err := store.Pool.QueryRow(ctx, `
		select muted from user_agent_thread_dismissed where login = 'alice' and message_id = $1
	`, root).Scan(&agentMuted); err != nil || agentMuted {
		t.Fatalf("the Agent mark reads muted %t (%v) after the migrations, want no mute", agentMuted, err)
	}

	if _, err := store.Pool.Exec(ctx, `update user_threads set muted = true where login = 'alice'`); err != nil {
		t.Fatalf("mute both Reply rows: %v", err)
	}
	if marked, muted := thread(inInbox); marked || muted {
		t.Fatalf("the Reply row in the Inbox reads marked %t, muted %t, want no mute on a row with no mark", marked, muted)
	}
	if marked, muted := thread(dismissed); !marked || !muted {
		t.Fatalf("the dismissed Reply row reads marked %t, muted %t, want it muted", marked, muted)
	}
	// The release before's restore, word for word.
	if _, err := store.Pool.Exec(ctx, `
		update user_threads set dismissed_at = null
		where login = $1 and thread_id = any($2::uuid[]) and dismissed_at is not null
		returning project_key
	`, "alice", []string{dismissed}); err != nil {
		t.Fatalf("restore as the release before restores: %v", err)
	}
	if marked, muted := thread(dismissed); marked || muted {
		t.Fatalf("the restored Reply row reads marked %t, muted %t, want neither", marked, muted)
	}
}
