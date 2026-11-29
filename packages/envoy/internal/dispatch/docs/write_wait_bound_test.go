package docs

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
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
// caller request arrives, the same write commits once (WriteRequestBound, dispatch://INFRA-179).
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
	if request.Err() != nil {
		t.Fatalf("the caller's request ended too (%v): the refusal must be the server's own", request.Err())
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

// A write of the server's own (no caller mark) and a continuation detached from a caller's request
// (context.WithoutCancel, whose Done is nil) are not bounded by the server's caller bounds: they
// commit even when detached from a past-the-bound request, and BoundWriteWait leaves them without
// a deadline, whereas a live caller's marked context gets WriteWaitBound after its mark.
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

	detached := context.WithoutCancel(CallerRequestSinceForTest(request, WriteRequestBound))
	detachedWait, releaseDetachedWait := BoundWriteWait(detached)
	testcleanup.Add(t, releaseDetachedWait)
	if deadline, ok := detachedWait.Deadline(); ok {
		t.Fatalf("BoundWriteWait(detached continuation) set deadline %v, want none", deadline)
	}
	if WriteRequestBoundPassed(detached) {
		t.Fatal("WriteRequestBoundPassed(detached continuation) = true, want false")
	}
	if err := joinedReplace(detached, service, artifactID, "Server write.", "Detached write."); err != nil {
		t.Fatalf("detached continuation write: %v", err)
	}
	if got, err := service.Text(context.Background(), artifactID); err != nil || got != "# Heading\n\nDetached write.\n" {
		t.Fatalf("document after detached continuation write = %q (%v), want %q", got, err, "# Heading\n\nDetached write.\n")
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

	// A detached continuation that takes a deadline of its own again is held to the caller's bound
	// from its request's start (sweepClosedIssueAsksTx).
	rebound, releaseRebound := context.WithTimeout(detached, time.Hour)
	testcleanup.Add(t, releaseRebound)
	if !WriteRequestBoundPassed(rebound) {
		t.Fatal("WriteRequestBoundPassed(detached continuation with its own deadline) = false, want true")
	}
}
