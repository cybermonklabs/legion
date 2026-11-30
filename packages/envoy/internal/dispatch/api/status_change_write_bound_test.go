package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// An unkeyed close settles the issue's documents before its own transaction opens
// (settleIssueBeforeClose), on its request's context with the client's cancellation taken off
// (outlivingTheClient), which has no Done. The close waits for that settlement before it answers,
// so the settlement is still the caller's write: it keeps the caller's mark, and the issue's
// owner lock each settlement takes (docs' lockArtifactOwner, through store.LockOwnerAndRead) ends
// its wait at the caller's write-request bound, from its request's arrival, and not when the
// lock's holder lets the lock go. Here another writer holds the issue's owner lock from before the
// close until past the bound, and the issue's spec owes a settlement (an edit on a server whose
// settlement waits an hour): the close is answered 503 DOC_SERVICE_UNAVAILABLE while that lock is
// still held, no earlier than the bound, and nothing changes, the issue still open.
//
// The issue PATCH's own handler runs on the request's context marked near its bound
// (markedSince), where routeContext would mark it begun now. left is the time the close has to
// reach the settlement's lock inside the bound.
func TestAnUnkeyedCloseWhoseSettlementWaitsOnItsOwnersLockIsAnsweredAtTheWriteRequestBound(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{settle: time.Hour})
	issueKey, artifactID := seedCancelledWriteIssue(t, handler, served)
	if edit := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", map[string]any{
		"ops": []map[string]string{{"op": "replace", "find": "before", "with": "after"}},
	}, "alice"); edit.Code != http.StatusOK {
		t.Fatalf("edit the issue's spec: status=%d body=%s", edit.Code, edit.Body.String())
	}
	awaitBackgroundWrites(t, served)
	var owed bool
	if err := database.Pool.QueryRow(context.Background(),
		`select exists (select 1 from doc_settlements_pending where artifact_id = $1)`, artifactID).Scan(&owed); err != nil {
		t.Fatalf("read the settlement the spec owes: %v", err)
	}
	if !owed {
		t.Fatal("the issue's spec owes no settlement, so the close below settles nothing and tests nothing")
	}
	before := databaseFingerprint(t, database)

	const left = 10 * time.Second
	closes := routeServed(t, served, "PATCH /api/v1/issues/{key}", markedSince(docs.WriteRequestBound-left))
	holder := holdIssueOwnerLock(t, database, issueKey)
	responses := make(chan *httptest.ResponseRecorder, 1)
	marking := time.Now()
	serveInBackground(t, closes, newDispatchRequest(t, http.MethodPatch, "/api/v1/issues/"+issueKey, map[string]any{"status": "done"}, "alice"), responses)
	response := answerWhileTheLockIsHeld(t, database, "the close's settlement", responses, marking, left)
	requireDocServiceUnavailable(t, "an unkeyed close whose settlement waited on its owner's lock past its write-request bound", response)
	if err := holder.Rollback(context.Background()); err != nil {
		t.Fatalf("let go of %s's owner lock: %v", issueKey, err)
	}
	awaitBackgroundWrites(t, served)
	assertUnchanged(t, "an unkeyed close whose settlement waited on its owner's lock past its write-request bound", before, databaseFingerprint(t, database))
	var status string
	if err := database.Pool.QueryRow(context.Background(), `select status from issues where key = $1`, issueKey).Scan(&status); err != nil {
		t.Fatalf("read %s: %v", issueKey, err)
	}
	if status == "done" {
		t.Errorf("%s is %s after the refused close, want it still open", issueKey, status)
	}
}

// A status change ends in a transaction of its own after its last step (statusChangeRun.finish):
// the comment on the issue it names and, for a keyed call, its recovery point's mark. That
// transaction is still the caller's write, so its wait for the named issue's owner lock ends at
// the caller's write-request bound, from its request's arrival. Every step has committed by then,
// so the call is answered with what they stored, 200 with the issue and each change, as an uncut
// call is, and names what the finish did not write (unwritten): the comment, and for a keyed call
// the mark. Here another writer takes the named issue's owner lock once the call's last step has
// committed and keeps it past the bound: the answer comes while that lock is still held, no
// earlier than the bound, and after the holder lets go the named issue has no comment of the call,
// while what each step committed stands. A keyed call's repeat under the same key then finds no
// mark and takes the key over (resumedState): it writes the comment once, and the mark.
//
// One row each for a call with no Idempotency-Key and a call sent through the keyed layer with
// one, each on a server of its own, its status-change route's handler run on the request's
// context marked near its bound (markedSince). The call puts the issue back on the backlog, no
// close, so no ask sweep follows it. left is the time the call's planning and its two steps have
// to commit inside the bound before finish waits.
func TestAStatusChangeWhoseFinishTheBoundEndsIsAnsweredWithWhatWasStored(t *testing.T) {
	t.Parallel()
	const left = 10 * time.Second
	for _, row := range []struct {
		name string
		key  string
		want []any
	}{
		{"with no key", "", []any{string(partComment)}},
		{"under a key", "finish-cut", []any{string(partComment), string(partRecoveryMark)}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newStatusChangeRig(t, true)
			root := rig.file(t, "Root put back on the backlog", "in_progress", "")
			child := rig.file(t, "Child in work", "in_progress", root)
			seq := issueLastSeqs(t, rig.database, root, child)
			// The child's step comes first and appends its child.status on the root too.
			rootStep := wantChange{root, "backlog", "", seq[root] + 1, seq[root] + 2}
			want := wantAnswer(rootStep, wantChange{child, "backlog", root, seq[child], seq[child] + 2}, rootStep)
			childComment := optionComment(child, fmt.Sprintf(
				"Dispatch moved this issue from `in_progress` to `backlog` with %s, because alice's status change of %s passed `include_children`.", root, root))
			holding := holdAfterLastStep(t, rig, root)
			changes := keyedRouteServed(t, rig.served, statusChangeRoute, markedSince(docs.WriteRequestBound-left))

			write := statusChangeOf(root, map[string]any{"status": "backlog", "include_children": true})
			sent := newDispatchRequest(t, write.method, write.path, write.body, "alice")
			if row.key != "" {
				sent.Header.Set(contracts.IdempotencyKeyHeader, row.key)
			}
			responses := make(chan *httptest.ResponseRecorder, 1)
			marking := time.Now()
			serveInBackground(t, changes, sent, responses)
			holder := testwait.Until(t, "the call's last step to commit and the root's owner lock to be taken", func() (pgx.Tx, bool) {
				select {
				case early := <-responses:
					t.Fatalf("the status change was answered %d %s before its last step committed", early.Code, early.Body.String())
				case held := <-holding:
					return held, true
				default:
				}
				return nil, false
			})
			if holder == nil {
				t.FailNow()
			}
			defer holder.Rollback(context.Background())
			response := answerWhileTheLockIsHeld(t, rig.database, "the status change's finish", responses, marking, left)
			want["unwritten"] = row.want
			requireStatusChange(t, write.String()+" whose finish the bound ended", response, http.StatusOK, want)
			if err := holder.Rollback(context.Background()); err != nil {
				t.Fatalf("let go of %s's owner lock: %v", root, err)
			}

			// The steps committed before finish began: both issues are on the backlog, and the
			// child has its step's comment. The root has no comment: finish's transaction, the one
			// that waited, rolled back.
			rig.requireIssue(t, root, "backlog", "")
			rig.requireIssue(t, child, "backlog", root)
			requireComments(t, rig.database, []string{root, child}, childComment)
			if row.key == "" {
				return
			}

			// The repeat takes the key over and finishes the call, answering what the steps
			// stored: the comment on the root once, and the mark that every step ran.
			delete(want, "unwritten")
			again := rig.keyedStatusChange(t, write, row.key)
			requireStatusChange(t, write.String()+" again under its key", again, http.StatusOK, want)
			requireComments(t, rig.database, []string{root, child}, childComment,
				namedComment(root, "alice", "`include_children`", movedLine(child, "in_progress", "backlog", optionIncludeChildren)))
			var finished bool
			if err := rig.database.Pool.QueryRow(context.Background(), `
				select coalesce((recovery->>'`+pointFinished+`')::boolean, false) from request_keys where idempotency_key = $1
			`, row.key).Scan(&finished); err != nil {
				t.Fatalf("read the key's recovery point: %v", err)
			}
			if !finished {
				t.Errorf("the repeat left the key's recovery point without its mark")
			}
		})
	}
}

// holdAfterLastStep has another writer take named's owner lock once the status change's last step,
// the named issue's own (the plan's second, after its child's), has committed, and answers that
// writer's transaction on the channel it returns, nil where it could not take the lock.
func holdAfterLastStep(t *testing.T, rig statusChangeRig, named string) <-chan pgx.Tx {
	t.Helper()
	const lastStep = 1
	holding := make(chan pgx.Tx, 1)
	rig.afterStep(t, func(_ context.Context, step int) {
		if step != lastStep {
			return
		}
		holder, err := rig.database.Pool.Begin(context.Background())
		if err != nil {
			t.Errorf("open the transaction holding %s's owner lock: %v", named, err)
			holding <- nil
			return
		}
		if err := store.LockOwner(context.Background(), holder, store.IssueOwner(named)); err != nil {
			_ = holder.Rollback(context.Background())
			t.Errorf("hold %s's owner lock: %v", named, err)
			holding <- nil
			return
		}
		holding <- holder
	})
	return holding
}
