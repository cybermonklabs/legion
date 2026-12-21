package processes

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// commentPostsRegistered reports whether server_process_comment_posts holds instance's row.
func commentPostsRegistered(t *testing.T, database *store.Store, instance string) bool {
	t.Helper()
	var registered bool
	if err := database.Pool.QueryRow(context.Background(),
		`select exists (select from server_process_comment_posts where instance = $1)`, instance).Scan(&registered); err != nil {
		t.Fatalf("read process %s's comment posts registration: %v", instance, err)
	}
	return registered
}

// A process of this build registers that it writes every plain-text post as a comment, so a fleet
// of this build alone holds no earlier one. A process of the build before writes only its
// server_processes row: EarlierCommentPosts counts it while its heartbeat is within LiveWindow of
// the database's now(), as Live counts a process, and not once it lapses. Deregistering and the
// prune delete the registration row with the process's row.
//
// Production change that fails it: admit writing no server_process_comment_posts row (this build's
// own process reads as earlier), EarlierCommentPosts reading no heartbeat window (the lapsed row
// counts) or reading the registration table not at all (the earlier row is missed), or
// deregistration or the prune leaving the registration row behind.
func TestEarlierCommentPostsNamesALiveProcessOfAnEarlierBuild(t *testing.T) {
	// Not parallel: it writes the package variable HeartbeatInterval (setInterval), which every
	// registration's heartbeat reads.
	setInterval(t, &HeartbeatInterval, time.Hour)
	database := storetest.Open(t)
	ctx := context.Background()
	earlier := func(what string) bool {
		t.Helper()
		found, err := EarlierCommentPosts(ctx, database.Pool)
		if err != nil {
			t.Fatalf("%s: read whether a live process of an earlier build writes messages: %v", what, err)
		}
		return found
	}

	registration := mustRegister(t, database, "c1", "K0")
	if !commentPostsRegistered(t, database, registration.ID) {
		t.Errorf("the registered process of this build has no server_process_comment_posts row, want one")
	}
	if earlier("a fleet of this build alone") {
		t.Error("a fleet of this build alone holds a live process of an earlier build, want none")
	}

	id := insertEarlierBuildProcess(t, database, 0)
	if !earlier("a live row of an earlier build") {
		t.Error("a live row of an earlier build, with no comment posts registration, is not counted, want it counted")
	}
	ageHeartbeat(t, database, id, LiveWindow+time.Second)
	if earlier("a row of an earlier build silent past LiveWindow") {
		t.Errorf("a row of an earlier build silent for %s is counted, want none past LiveWindow (%s)", LiveWindow+time.Second, LiveWindow)
	}

	pruned := mustRegister(t, database, "c1", "K0")
	ageHeartbeat(t, database, pruned.ID, PruneAge+time.Second)
	if _, err := prune(ctx, database.Pool); err != nil {
		t.Fatalf("prune the registry: %v", err)
	}
	if commentPostsRegistered(t, database, pruned.ID) {
		t.Error("the prune left a pruned process's server_process_comment_posts row, want it deleted")
	}
	if err := registration.Deregister(ctx); err != nil {
		t.Fatalf("deregister the process of this build: %v", err)
	}
	if commentPostsRegistered(t, database, registration.ID) {
		t.Error("deregistering left the process's server_process_comment_posts row, want it deleted")
	}
}
