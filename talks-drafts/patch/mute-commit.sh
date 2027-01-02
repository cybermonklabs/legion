# mute-commit.sh <base>: a commit with a test of a muted conversation, never to merge
set -e
cd /legion/scratch/tmp/join
B=$1; W=$(mktemp -d -p /legion/scratch/tmp/talks); export GIT_INDEX_FILE=$W/index
F=packages/envoy/internal/dispatch/store/conversations_in_threads_test.go
git read-tree "$B"; git show "$B:$F" > $W/f
cat >> $W/f <<'GO'

func TestAMutedConversationKeepsItsDismissal(t *testing.T) {
	t.Parallel()
	database := store.OpenMigratedTestStoreForTest(t, store.LatestMigrationVersionForTest())
	seedConversationAgent(t, database)
	root := firstPostOf(t, database, "alice")
	replyAt(t, database, root, "2026-12-01 10:00Z")
	writeConversation(t, database, newerDismiss, "alice", "2026-12-02Z", []string{root})
	writeConversation(t, database, `update user_threads set muted = true where thread_id = $1`, root)
	muted := func() (held bool) {
		if err := database.Pool.QueryRow(t.Context(), `select muted from user_threads where thread_id = $1`, root).Scan(&held); err != nil {
			t.Fatal(err)
		}
		return held
	}
	say := func(name string) {
		t.Logf("after %s: %s; muted %v; the two sides differ for %q", name, conversationHeld(t, database, root), muted(), storetest.ConversationsApart(t, database))
	}
	say("the mute")
	writeConversation(t, database, olderDismiss, "alice", "2026-12-05Z", []string{root})
	say("a later dismissal by the older build")
	writeConversation(t, database, newerDismiss, "alice", "2026-12-06Z", []string{root})
	say("a later dismissal by the newer build")
	replyAt(t, database, root, "2026-12-07 10:00Z")
	say("a reply of the agent")
	writeConversation(t, database, newerDismiss, "alice", "2026-12-08Z", []string{root})
	writeConversation(t, database, `update user_threads set muted = true where thread_id = $1`, root)
	writeConversation(t, database, olderRestore, "alice", nil, []string{root})
	say("a second mute and a restore by the older build")
}
GO
gofmt -l $W/f
git update-index --cacheinfo 100644,$(git hash-object -w $W/f),$F
git commit-tree "$(git write-tree)" -p "$B" -m "scratch, never to merge: what a muted conversation does

INFRA-10516"
rm -r $W
