//go:build testhooks

package rest_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func turnFamily(t *testing.T, process *turnProcess) (parent, child string) {
	t.Helper()
	turnProject(t, process.handler, "TEST")
	parent = turnIssue(t, process.handler, "TEST", "The whole work", "").Key
	child = turnIssue(t, process.handler, "TEST", "A part of it", "").Key
	requireTurnsSucceed(t, process.send(t, turnPatch(child, "the parent of the issue", map[string]any{"parent": parent})))
	return parent, child
}

func TestAWriteThatWaitedLongMeetsTheChangesThatItLetGoBeforeIt(t *testing.T) {
	t.Parallel()
	process := newTurnProcess(t, storetest.Open(t), "turn-long", turnPoolSize)
	parent, child := turnFamily(t, process)
	limits := process.store.Pool.TurnLimits()
	limits.Release = 200 * time.Millisecond
	process.store.Pool.SetTurnLimitsForTest(limits)
	read := apitest.ReadIssue(t, process.handler, child, "alice")

	release := holdIssueInTheProcessOf(t, process.store.Pool, parent)
	status := process.send(t, turnPatch(child, "the status write", map[string]any{"status": "in_progress", "expected_sequence": read.LastSeq}))
	if place := process.awaitPlaces(t, "the status write to wait for the parent", status); place.InMemory != 1 {
		t.Fatalf("while the parent is busy, the status write has the place %s", place)
	}
	comment := process.send(t, turnComment(child, "the later comment"))
	requireTurnsSucceed(t, comment)
	if status.answered() {
		t.Fatalf("the status write answered while the parent was busy: %s", status.answer())
	}
	release()

	testwait.Receive(t, "the status write to answer once the parent is free", status.done)
	apitest.RequireRefused(t, status.response, http.StatusConflict, "ISSUE_CHANGED")
	if after := apitest.ReadIssue(t, process.handler, child, "alice"); after.Status != read.Status {
		t.Errorf("the refused write changed the status from %s to %s", read.Status, after.Status)
	}
}

func TestAWriteThatPostgresEndsForADeadlockTriesAgain(t *testing.T) {
	t.Parallel()
	apitest.ExpectConflict(t)
	ctx := testwait.Context(t)
	process := newTurnProcess(t, storetest.Open(t), "turn-deadlock", turnPoolSize)
	first, second := turnFamily(t, process)
	child := second
	var inOrder bool
	if err := process.seen.Pool.QueryRow(ctx, `select hashtext($1) < hashtext($2)`,
		store.IssueOwner(first).LockKey(), store.IssueOwner(second).LockKey()).Scan(&inOrder); err != nil {
		t.Fatalf("read which of the two issues a write locks first: %v", err)
	}
	if !inOrder {
		first, second = second, first
	}

	before := apitest.HoldIssueElsewhere(t, process.seen, first)
	crossed := apitest.HoldIssueElsewhere(t, process.seen, second)
	if _, err := crossed.Tx.Exec(ctx, `set local deadlock_timeout = '1h'`); err != nil {
		t.Fatalf("leave the deadlock to the status write: %v", err)
	}
	status := process.send(t, turnPatch(child, "the status write", map[string]any{"status": "in_progress"}))
	storetest.WaitForLockWaiters(t, before.Tx, 1)
	locked := make(chan error, 1)
	go func() { locked <- store.LockOwner(ctx, crossed.Tx, store.IssueOwner(first)) }()
	storetest.WaitForLockWaiters(t, before.Tx, 2)
	before.Release()
	if err := testwait.Receive(t, "the write of the other process to have both issues", locked); err != nil {
		t.Fatalf("lock the first issue in the other process: %v", err)
	}
	crossed.Release()

	requireTurnsSucceed(t, status)
	if after := apitest.ReadIssue(t, process.handler, child, "alice"); after.Status != "in_progress" {
		t.Errorf("the status after the write = %s, want in_progress", after.Status)
	}
}
