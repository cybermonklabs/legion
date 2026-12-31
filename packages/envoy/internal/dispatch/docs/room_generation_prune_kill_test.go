package docs

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/persistence"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/lockwaittest"
)

const (
	pruneCopyDatabaseEnv = "DOCS_PRUNE_COPY_DATABASE_URL"
	pruneCopyRoomEnv     = "DOCS_PRUNE_COPY_ROOM"
	pruneCopyTargetEnv   = "DOCS_PRUNE_COPY_TARGET"
)

func pruneCopyWork(t *testing.T) (databaseURL, room string, target int64, isCopy bool) {
	t.Helper()
	databaseURL = os.Getenv(pruneCopyDatabaseEnv)
	if databaseURL == "" {
		return "", "", 0, false
	}
	room = os.Getenv(pruneCopyRoomEnv)
	if room == "" {
		t.Fatalf("%s is set and %s is not: the copy has no document to prune", pruneCopyDatabaseEnv, pruneCopyRoomEnv)
	}
	target, err := strconv.ParseInt(os.Getenv(pruneCopyTargetEnv), 10, 64)
	if err != nil {
		t.Fatalf("read %s: %v", pruneCopyTargetEnv, err)
	}
	return databaseURL, room, target, true
}

// TestPruneInACopyOfThisProcess is the prune
// TestAPruneKilledInItsSecondTransactionLeavesTheNewGeneration kills: in a copy of this test
// binary, it runs PruneAfter on the document that test names, which commits the checkpoint's
// transaction and then parks in its second, waiting on a row the test holds, until the test kills
// this process.
//
// The copy is started with -test.run=^TestPruneInACopyOfThisProcess$ and reads its marker here
// (docs/testing/a-go-test-that-starts-a-copy-of-its-own-test-binary.md): a copy of that shape
// still runs this one test in a build without the package's TestMain, so it starts nothing more
// and needs no copy-refusal function. Without the marker this test prunes nothing.
func TestPruneInACopyOfThisProcess(t *testing.T) {
	t.Parallel()
	databaseURL, room, target, isCopy := pruneCopyWork(t)
	if !isCopy {
		t.Skip(pruneCopyDatabaseEnv + " is set only in the copy TestAPruneKilledInItsSecondTransactionLeavesTheNewGeneration starts")
	}
	ctx := context.Background()
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		t.Fatalf("open the database the prune runs on: %v", err)
	}
	defer database.Pool.Close()
	if err := NewPgVersioned(database).PruneAfter(ctx, room, persistence.Version(target), nil); err != nil {
		t.Fatalf("prune %s down to %d: %v", room, target, err)
	}
	t.Fatalf("the prune of %s down to %d returned: the test was to kill this copy inside its second transaction", room, target)
}

// TestAPruneKilledInItsSecondTransactionLeavesTheNewGeneration: a prune raises the document's
// history generation once, in the transaction that
// commits its checkpoint, and the second transaction - the one that deletes the rows above the
// target - writes no row. So a prune killed between the two leaves a stored history that reads
// at the target (headVersion takes the checkpoint's ceiling), a room state row at (g+1, target),
// and a checkpoint for the next writer to finish. The recovery that finishes it writes no row
// either, and the first append after it leaves (g+1, target+1).
//
// The prune runs in a copy of this test binary so that it can be killed outright, with no
// rollback and no deferred cleanup: this test holds `for update` on a stored row above the
// target, which the copy's second transaction has to lock, waits until that backend queues on it
// (lockwaittest.WaitingOn, read from pg_locks as
// docs/testing/a-test-reads-a-lock-wait-from-pg_locks.md requires), and sends SIGKILL.
func TestAPruneKilledInItsSecondTransactionLeavesTheNewGeneration(t *testing.T) {
	t.Parallel()
	if _, _, _, isCopy := pruneCopyWork(t); isCopy {
		t.Skip("the copy runs the prune, not this test")
	}
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "Line 1.\n")
	versioned := NewPgVersioned(database)
	writer := newProofHistory(t, 990)
	first := writer.write("Line 1.\n")
	appendUpdates(t, versioned, artifactID,
		first,
		writer.write("Line 1.\n\nLine 2.\n"),
		writer.write("Line 1.\n\nLine 2.\n\nLine 3.\n"))
	const target = int64(1)
	beforeGeneration, beforeHead := prunedRoomStateRow(t, database, artifactID)
	if beforeGeneration != 0 || beforeHead != 3 {
		t.Fatalf("the seeded appends left the row (%d, %d), want (0, 3)", beforeGeneration, beforeHead)
	}

	holder, err := database.Pool.Listener(ctx)
	if err != nil {
		t.Fatalf("open the connection that holds a row above the target: %v", err)
	}
	testcleanup.Add(t, func() { _ = holder.Close(context.Background()) })
	holding, err := holder.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the hold on a row above the target: %v", err)
	}
	testcleanup.Add(t, func() { _ = holding.Rollback(context.Background()) })
	if err := storetest.LetSitIdle(ctx, holding); err != nil {
		t.Fatal(err)
	}
	var held int64
	if err := holding.QueryRow(ctx, `
		select version from doc_updates where artifact_id = $1 and version > $2 order by version limit 1 for update
	`, artifactID, target).Scan(&held); err != nil {
		t.Fatalf("hold a stored row above the target: %v", err)
	}
	holderPID := int32(holder.PgConn().PID())

	const copyDeadline = 5 * time.Minute
	var output bytes.Buffer
	copied := exec.Command(os.Args[0],
		"-test.run=^TestPruneInACopyOfThisProcess$",
		"-test.timeout="+copyDeadline.String())
	copied.Env = append(os.Environ(),
		"TEST_TOTAL_SHARDS=",
		pruneCopyDatabaseEnv+"="+database.Pool.Config().ConnString(),
		pruneCopyRoomEnv+"="+artifactID,
		pruneCopyTargetEnv+"="+strconv.FormatInt(target, 10))
	copied.Stdout, copied.Stderr = &output, &output
	copied.WaitDelay = 10 * time.Second
	if err := copied.Start(); err != nil {
		t.Fatalf("start the copy that prunes: %v", err)
	}
	killed := false
	var killErr, waitErr error
	kill := func() {
		if killed {
			return
		}
		killed = true
		killErr = copied.Process.Kill()
		waitErr = copied.Wait()
		if output.Len() > 0 {
			t.Logf("the killed copy's output:\n%s", output.String())
		}
	}
	testcleanup.Add(t, kill)

	testwait.Until(t, "the copy's prune to wait on the held row inside its second transaction", func() (int, bool) {
		var waiting int
		if err := database.Pool.QueryRow(ctx, `
			select count(*) from pg_stat_activity
			where datname = current_database()
			  and `+lockwaittest.WaitingOn("transactionid")+`
			  and array_position(pg_blocking_pids(pid), $1) is not null
			  and query ilike '%delete from doc_updates%'
		`, holderPID).Scan(&waiting); err != nil {
			t.Fatalf("read the backends waiting on the held row: %v", err)
		}
		return waiting, waiting >= 1
	})
	kill()
	if killErr != nil {
		t.Fatalf("send SIGKILL to the pruning copy: %v", killErr)
	}
	var exitErr *exec.ExitError
	if !errors.As(waitErr, &exitErr) {
		t.Fatalf("wait for the SIGKILLed pruning copy = %v, want a signaled process exit", waitErr)
	}
	if status, ok := exitErr.Sys().(syscall.WaitStatus); !ok || !status.Signaled() || status.Signal() != syscall.SIGKILL {
		t.Fatalf("the pruning copy's exit status = %v, want SIGKILL", exitErr.Sys())
	}
	if _, err := database.Pool.Exec(ctx, `
		select pg_terminate_backend(pid) from pg_stat_activity
		where datname = current_database() and application_name like 'dispatch-prune %'
	`); err != nil {
		t.Fatalf("end the killed copy's prune session: %v", err)
	}
	testwait.Until(t, "the killed copy's prune session to be gone from pg_stat_activity", func() (int, bool) {
		var sessions int
		if err := database.Pool.QueryRow(ctx, `
			select count(*) from pg_stat_activity
			where datname = current_database() and application_name like 'dispatch-prune %'
		`).Scan(&sessions); err != nil {
			t.Fatalf("read the prune sessions: %v", err)
		}
		return sessions, sessions == 0
	})

	if generation, head := prunedRoomStateRow(t, database, artifactID); generation != beforeGeneration+1 || head != target {
		t.Fatalf("the killed prune left the row (%d, %d), want (%d, %d): the checkpoint's transaction writes it, and the second writes none",
			generation, head, beforeGeneration+1, target)
	}
	if ceiling, standing := pruneCheckpointCeiling(t, database, artifactID); !standing || ceiling != target {
		t.Fatalf("the killed prune left checkpoint ceiling %d (standing %t), want %d standing", ceiling, standing, target)
	}
	if head, err := versioned.Head(ctx, artifactID); err != nil || head != persistence.Version(target) {
		t.Fatalf("the document's head after the killed prune = %d, %v, want %d: the checkpoint's ceiling is the head", head, err, target)
	}
	if stored := storedHead(t, database, artifactID); stored != beforeHead {
		t.Fatalf("the killed prune left the stored rows at %d, want the %d it never deleted", stored, beforeHead)
	}

	if err := holding.Rollback(ctx); err != nil {
		t.Fatalf("let the held row go: %v", err)
	}
	snapshot := newProofHistory(t, 991).write("Line 1.\n")
	captured, err := versioned.CaptureSnapshot(ctx, artifactID, "snap", snapshot)
	if err != nil {
		t.Fatalf("capture a snapshot over the stranded prune: %v", err)
	}
	if captured != persistence.Version(target) {
		t.Fatalf("the recovering snapshot was taken at %d, want the target %d the prune left", captured, target)
	}
	if generation, head := prunedRoomStateRow(t, database, artifactID); generation != beforeGeneration+1 || head != target {
		t.Fatalf("the recovery left the row (%d, %d), want the (%d, %d) the prune wrote: a recovery writes no row",
			generation, head, beforeGeneration+1, target)
	}
	if ceiling, standing := pruneCheckpointCeiling(t, database, artifactID); standing {
		t.Fatalf("the recovery left a checkpoint standing at %d, want none", ceiling)
	}
	if stored := storedHead(t, database, artifactID); stored != target {
		t.Fatalf("the recovery left the stored rows at %d, want the rows past the target %d gone", stored, target)
	}

	after := newProofHistory(t, 992, first)
	appendUpdates(t, versioned, artifactID, after.write("Line 1.\n\nWritten after the prune.\n"))
	if generation, head := prunedRoomStateRow(t, database, artifactID); generation != beforeGeneration+1 || head != target+1 {
		t.Fatalf("the append after the recovered prune left the row (%d, %d), want (%d, %d)",
			generation, head, beforeGeneration+1, target+1)
	}
}

func pruneCheckpointCeiling(t *testing.T, database *store.Store, artifactID string) (ceiling int64, standing bool) {
	t.Helper()
	err := database.Pool.QueryRow(testwait.Context(t),
		`select ceiling from doc_checkpoints where artifact_id = $1`, artifactID).Scan(&ceiling)
	switch {
	case err == pgx.ErrNoRows:
		return 0, false
	case err != nil:
		t.Fatalf("read the document's prune checkpoint: %v", err)
	}
	return ceiling, true
}

func prunedRoomStateRow(t *testing.T, database *store.Store, artifactID string) (generation, head int64) {
	t.Helper()
	if err := database.Pool.QueryRow(testwait.Context(t), `
		select generation, head from doc_room_state where artifact_id = $1
	`, artifactID).Scan(&generation, &head); err != nil {
		t.Fatalf("read the document's room state row: %v", err)
	}
	return generation, head
}
