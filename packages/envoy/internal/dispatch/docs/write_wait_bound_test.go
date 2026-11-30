package docs

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// joinedReplace runs one document edit and its version snapshot inside a transaction joined to
// request through Service.Join, committing on request as API edit handlers do.
func joinedReplace(request context.Context, service *Service, artifactID, find, replacement string) error {
	tx, err := service.store.Pool.Begin(request)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.Background())
	joined, ledger := service.Join(request, tx)
	defer ledger.Discard()
	writer := model.Actor{Kind: "user", ID: "alice"}
	if _, err := service.ApplyOps(joined, artifactID,
		[]model.EditOp{{Op: "replace", Find: find, With: replacement}}, writer, nil); err != nil {
		return err
	}
	if _, err := service.SnapshotVersion(joined, artifactID, writer); err != nil {
		return err
	}
	return ledger.Commit(request)
}

// documentWriteCounts is what a committed write adds to a document in the database: its stored
// updates and its version rows.
type documentWriteCounts struct {
	updates  int
	versions int
}

func readDocumentWriteCounts(t *testing.T, service *Service, artifactID string) documentWriteCounts {
	t.Helper()
	counts := documentWriteCounts{
		updates: storedUpdateCount(t, service.store, artifactID),
	}
	if err := service.store.Pool.QueryRow(context.Background(),
		`select count(*) from artifact_versions where artifact_id = $1`, artifactID).Scan(&counts.versions); err != nil {
		t.Fatalf("count artifact versions: %v", err)
	}
	return counts
}

// A caller's write that has spent the server's whole-write bound is refused by the server rather
// than by the caller's own context ending, and leaves the stored document untouched. Once a fresh
// caller request arrives, the same write commits once (WriteRequestBound).
func TestACallersWriteIsRefusedOnceItHasSpentTheServersWholeWriteBound(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "# Heading\n\nOriginal text.\n")

	beforeText, err := service.Text(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("read initial document text: %v", err)
	}
	beforeCounts := readDocumentWriteCounts(t, service, artifactID)

	request, cancel := context.WithCancel(context.Background())
	testcleanup.Add(t, cancel)

	past := CallerRequestSinceForTest(request, WriteRequestBound)
	if !WriteRequestBoundPassed(past) {
		t.Fatal("WriteRequestBoundPassed(past) = false, want true")
	}
	fresh := WithCallerRequest(request)
	if WriteRequestBoundPassed(fresh) {
		t.Fatal("WriteRequestBoundPassed(fresh) = true, want false")
	}

	err = joinedReplace(past, service, artifactID, "Original text.", "Written.")
	if err == nil {
		t.Fatal("the write committed after spending the server's whole-write bound")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("refusal = %v, want context.DeadlineExceeded", err)
	}

	afterRefusalText, err := service.Text(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("read document text after refusal: %v", err)
	}
	if afterRefusalText != beforeText {
		t.Fatalf("document text after refusal = %q, want %q", afterRefusalText, beforeText)
	}
	if afterRefusalCounts := readDocumentWriteCounts(t, service, artifactID); afterRefusalCounts != beforeCounts {
		t.Fatalf("refused write left %+v, want %+v", afterRefusalCounts, beforeCounts)
	}

	if err := joinedReplace(fresh, service, artifactID, "Original text.", "Written."); err != nil {
		t.Fatalf("fresh caller write: %v", err)
	}
	afterCommitText, err := service.Text(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("read document text after fresh write: %v", err)
	}
	const wantText = "# Heading\n\nWritten.\n"
	if afterCommitText != wantText {
		t.Fatalf("document text after fresh write = %q, want %q", afterCommitText, wantText)
	}
	wantCounts := documentWriteCounts{
		updates:  beforeCounts.updates + 1,
		versions: beforeCounts.versions + 1,
	}
	if afterCommitCounts := readDocumentWriteCounts(t, service, artifactID); afterCommitCounts != wantCounts {
		t.Fatalf("fresh write left %+v, want %+v", afterCommitCounts, wantCounts)
	}
}

// A write of the server's own is not bounded by the server's caller bounds: one that carries no
// caller's mark, and work a caller's request hands on, which takes the caller's mark off where it
// starts (store.WithoutCallerWriteDeadline), as it is and under a deadline of its own. Each
// commits even when it comes from a past-the-bound request, and BoundWriteWait leaves it without
// a deadline. What decides is the role of the work and not its context's Done: a live caller's
// marked context gets WriteWaitBound after its mark, and a caller's write on its request's context
// with the client's cancellation taken off (context.WithoutCancel, whose Done is nil) is still
// held to its bound from its request's start.
func TestAWriteOfTheServersOwnIsNotRefusedByTheWaitBound(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "# Heading\n\nOriginal text.\n")

	request, cancel := context.WithCancel(context.Background())
	testcleanup.Add(t, cancel)

	serverCtx := context.Background()
	serverWait, releaseServerWait := BoundWriteWait(serverCtx)
	testcleanup.Add(t, releaseServerWait)
	if deadline, ok := serverWait.Deadline(); ok {
		t.Fatalf("BoundWriteWait(server context) set deadline %v, want none", deadline)
	}
	if WriteRequestBoundPassed(serverCtx) {
		t.Fatal("WriteRequestBoundPassed(server context) = true, want false")
	}
	if err := joinedReplace(serverCtx, service, artifactID, "Original text.", "Server write."); err != nil {
		t.Fatalf("server's own write: %v", err)
	}
	if got, err := service.Text(context.Background(), artifactID); err != nil || got != "# Heading\n\nServer write.\n" {
		t.Fatalf("document after server's own write = %q (%v), want %q", got, err, "# Heading\n\nServer write.\n")
	}

	past := CallerRequestSinceForTest(request, WriteRequestBound)
	own := store.WithoutCallerWriteDeadline(context.WithoutCancel(past))
	ownWait, releaseOwnWait := BoundWriteWait(own)
	testcleanup.Add(t, releaseOwnWait)
	if deadline, ok := ownWait.Deadline(); ok {
		t.Fatalf("BoundWriteWait(the server's own work a request handed on) set deadline %v, want none", deadline)
	}
	if WriteRequestBoundPassed(own) {
		t.Fatal("WriteRequestBoundPassed(the server's own work a request handed on) = true, want false")
	}
	if err := joinedReplace(own, service, artifactID, "Server write.", "Handed-on write."); err != nil {
		t.Fatalf("the server's own work a request handed on: %v", err)
	}
	if got, err := service.Text(context.Background(), artifactID); err != nil || got != "# Heading\n\nHanded-on write.\n" {
		t.Fatalf("document after the server's own work a request handed on = %q (%v), want %q", got, err, "# Heading\n\nHanded-on write.\n")
	}

	// A live caller's marked context gets the deadline WriteWaitBound after the mark.
	beforeMark := time.Now()
	marked := WithCallerRequest(request)
	afterMark := time.Now()
	markedWait, releaseMarkedWait := BoundWriteWait(marked)
	testcleanup.Add(t, releaseMarkedWait)
	deadline, ok := markedWait.Deadline()
	if !ok {
		t.Fatal("BoundWriteWait(live caller context) set no deadline, want WriteWaitBound after the mark")
	}
	if deadline.Before(beforeMark.Add(WriteWaitBound)) || deadline.After(afterMark.Add(WriteWaitBound)) {
		t.Fatalf("BoundWriteWait(live caller context) deadline = %v, want within [%v, %v]",
			deadline, beforeMark.Add(WriteWaitBound), afterMark.Add(WriteWaitBound))
	}

	// The server's own work that takes a deadline of its own is held to that deadline alone
	// (api's sweepClosedIssueAsksTx).
	ownWithDeadline, releaseOwnWithDeadline := context.WithTimeout(own, time.Hour)
	testcleanup.Add(t, releaseOwnWithDeadline)
	if WriteRequestBoundPassed(ownWithDeadline) {
		t.Fatal("WriteRequestBoundPassed(the server's own work with a deadline of its own) = true, want false")
	}

	// A caller's write on its request's context with the client's cancellation taken off (api's
	// outlivingTheClient) is still the caller's, held to its bounds from its request's start.
	outliving := context.WithoutCancel(past)
	if !WriteRequestBoundPassed(outliving) {
		t.Fatal("WriteRequestBoundPassed(a caller's write past its bound, its client's cancellation taken off) = false, want true")
	}
	outlivingWait, releaseOutlivingWait := BoundWriteWait(outliving)
	testcleanup.Add(t, releaseOutlivingWait)
	if deadline, ok := outlivingWait.Deadline(); !ok || deadline.After(time.Now()) {
		t.Fatalf("BoundWriteWait(a caller's write past its bound, its client's cancellation taken off) set deadline %v (set: %t), want one already passed", deadline, ok)
	}
}

// A caller's wait for its project's documents' lock (LockProjectArtifacts), which a project
// document's upload, rename and removal take before their document work, ends at the caller's
// write-request bound, from its request's start - the deadline its owner locks and its document
// work meet too - and not when the lock's holder lets the lock go. Another transaction holds the
// project's lock, and the caller's request is marked as begun the bound less a few seconds ago
// (CallerRequestSinceForTest) on a context that stays live, so only that bound can end the wait.
// The wait is seen queued on the lock, then answered with the deadline in its chain while the lock
// is still held, no earlier than the bound (a lower bound alone: load only moves the answer
// later), and WriteRequestBoundPassed reads the call's bound spent, which the API answers 503
// DOC_SERVICE_UNAVAILABLE (api's endedWithACancelledContext).
func TestAWriteThatWaitsOnItsProjectsDocumentLockEndsAtTheWriteRequestBound(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	// The lock is an advisory key on the project's key, which needs no row. The holder takes it
	// through LockProjectArtifacts on a context with no caller's mark, which no bound ends.
	const project = "CORE"
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("open the transaction holding the project's documents' lock: %v", err)
	}
	defer holder.Rollback(context.Background())
	if err := LockProjectArtifacts(ctx, holder, project); err != nil {
		t.Fatalf("hold the project's documents' lock: %v", err)
	}

	// What is left of the bound when the request is marked: time for the wait to reach the lock
	// and queue on it, which the test then waits out.
	const left = 3 * time.Second
	request, endRequest := context.WithCancel(ctx)
	defer endRequest()
	marking := time.Now()
	caller := CallerRequestSinceForTest(request, WriteRequestBound-left)
	answered := make(chan error, 1)
	go func() {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			answered <- err
			return
		}
		defer tx.Rollback(context.Background())
		answered <- LockProjectArtifacts(caller, tx, project)
	}()
	waitForLockWait(t, ctx, database, "%project-artifacts:%", answered)
	err = testwait.Receive(t, "the caller's wait for its project's documents' lock to be answered while the lock is held", answered)
	since := time.Since(marking)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the caller's wait for its project's documents' lock answered %v, want its write-request bound's deadline (context.DeadlineExceeded) in the chain", err)
	}
	if since < left {
		t.Fatalf("the wait was answered %s after its request was marked, before the %s of its write-request bound left then: something other than that bound ended it", since, left)
	}
	if !WriteRequestBoundPassed(caller) {
		t.Fatal("WriteRequestBoundPassed(the caller's context) = false once its wait ended at the bound, want true")
	}
}
