package prclose

import (
	"context"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A close's record beside an earlier build (protocol 0), whose writer holds the issue's row from
// its first statement and takes no owner lock. The record's owner call only tries the row, rolls
// the record back and waits for the row holding nothing (store.RetryHeld), so while the row is held
// past several session-level tries every sample of the record's backend shows the row wait's own
// statement and no transaction older than one try, and once the row is let go the record writes
// under the issue's owner lock in another transaction than the one it waited in, once. A build that
// waits for the row inside the record's transaction keeps that transaction open for as long as the
// row is held.
func TestACloseRecordBesideAnEarlierBuildWaitsForTheIssuesRowOutsideItsTransaction(t *testing.T) {
	// Not parallel: checks storetest.HeldWaitTransactionBound over the 5.5 s HeldWaitSpan.
	r := newRulesRig(t)
	key := r.seedClose(1, "done", r.now)
	registerEarlierBuild(t, r.pool)
	closing, release := make(chan struct{}, 1), make(chan struct{})
	var released sync.Once
	releaseClose := func() { released.Do(func() { close(release) }) }
	defer releaseClose()
	r.github.mu.Lock()
	r.github.beforeClose = func() {
		closing <- struct{}{}
		<-release
	}
	r.github.mu.Unlock()
	passed := make(chan error, 1)
	go func() { passed <- r.closePass() }()
	testwait.Receive(t, "the pass to send the pull request's close", closing)
	database := &store.Store{Pool: r.pool}
	held := storetest.HeldOwnerRow(t, database, store.IssueOwner(key), issueRowWait)
	err, samples := storetest.HoldPastTries(t, database, 0, held, func() error {
		releaseClose()
		return <-passed
	})
	samples.RequireOutside(t, issueRowWait)
	if err != nil {
		t.Fatalf("the close pass once the row was released: %v", err)
	}
	r.assertGitHubState(1, "closed")
	r.assertCloseCounts(1, key, 1, 1, 1)
}

// issueRowWait is the row lock a writer of an issue takes beside an earlier build, `for no key
// update`: the statement a wait for that row runs, outside its transaction
// (store.WaitForOwnerRows), or, in a build that waits inside, in its owner call.
const issueRowWait = `select key from issues where key = any($1::text[]) order by key collate "C" for no key update`

// registerEarlierBuild writes a server_processes row as a live process of a build before the owner
// lock protocol writes it, so every owner lock reads an earlier build in the fleet.
func registerEarlierBuild(t *testing.T, pool *store.Pool) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `
		insert into server_processes (instance, signing_keys, heartbeat_at)
		values (gen_random_uuid(), '{fingerprint}', now())`); err != nil {
		t.Fatalf("register a process of an earlier build: %v", err)
	}
}
