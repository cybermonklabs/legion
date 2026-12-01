package api

import (
	"context"
	"fmt"
	"maps"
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

// TestAKeyedRepeatOfACutFinishWritesOnlyWhatTheFinishLeftOut: a keyed status change whose finish
// a bound of the server's ended after its steps committed is answered 200 with what they stored,
// naming the comment and the mark unwritten, and its key keeps that 200 beside a recovery point
// with no mark (answeredWithACutFinish, as
// TestAStatusChangeWhoseFinishTheBoundEndsIsAnsweredWithWhatWasStored makes it). A repeat under the
// key takes the key over and writes only those two parts: the comment on the named issue, once,
// listing the moves the point holds, and the mark. It answers the key's 200 again, the first
// answer's issue and its entries, with nothing unwritten, and the key then stores a 200. It plans
// no step again, so what another writer wrote between the 200 and the repeat changes nothing of
// what the repeat writes or answers. Each row is on a server of its own: two where another writer
// wrote between the 200 and the repeat, and one where a first repeat failed before it finished.
func TestAKeyedRepeatOfACutFinishWritesOnlyWhatTheFinishLeftOut(t *testing.T) {
	t.Parallel()

	// The call puts its issue and the child under it back on the backlog, fenced by
	// expected_sequence, and once it is answered another writer retitles the issue. A plan made
	// again would find the retitle on the named issue past expected_sequence, an event the point
	// does not hold, and refuse the call 409 ISSUE_CHANGED, which the key would store over its
	// 200. The row proves the repeat is answered that 200, with the issue as the first answer
	// read it, before the retitle, and leaves a 200 stored. Where a repeat plans the call again,
	// the row fails at the repeat's answer, a 409 ISSUE_CHANGED where it wants the 200.
	t.Run("a foreign event on the named issue after the 200", func(t *testing.T) {
		t.Parallel()
		rig := newStatusChangeRig(t, true)
		root := rig.file(t, "Root put back on the backlog", "in_progress", "")
		child := rig.file(t, "Child in work", "in_progress", root)
		seq := issueLastSeqs(t, rig.database, root, child)
		// The child's step comes first and appends its child.status on the root too.
		rootStep := wantChange{root, "backlog", "", seq[root] + 1, seq[root] + 2}
		want := wantAnswer(rootStep, wantChange{child, "backlog", root, seq[child], seq[child] + 2}, rootStep)
		write := statusChangeOf(root, map[string]any{"status": "backlog", "include_children": true, "expected_sequence": seq[root]})
		const key = "cut-finish-retitled"
		answeredWithACutFinish(t, rig, write, key, root, want)

		if retitled := rig.send(t, patchOf(root, map[string]any{"title": "Root retitled after the 200"})); retitled.Code != http.StatusOK {
			t.Fatalf("retitle %s: status=%d body=%s", root, retitled.Code, retitled.Body.String())
		}
		again := rig.keyedStatusChange(t, write, key)
		requireStatusChange(t, write.String()+" again under its key, after the retitle", again, http.StatusOK, want)
		if title := decodeBody[statusChangeAnswer](t, again).Issue.Title; title != "Root put back on the backlog" {
			t.Errorf("the repeat answered the issue titled %q, want the issue as the first answer read it, before the retitle", title)
		}
		requireComments(t, rig.database, []string{root, child}, movedComment(child, "in_progress", "backlog", root),
			namedComment(root, "alice", "`include_children`", movedLine(child, "in_progress", "backlog", optionIncludeChildren)))
		requireStoredOKAndMarked(t, rig.database, key)
	})

	// The call starts its issue and the child under it, and once it is answered a new child on
	// the backlog is filed under the issue, one that include_children would start too. A plan made
	// again would hold that child's step, which the 200 never named. The row proves the repeat is
	// answered exactly the 200's entries, leaves the new child on the backlog, and writes the
	// comment once, listing the first call's one move. Where a repeat plans the call again, the
	// row fails at the repeat's answer, whose entries end with the new child's.
	t.Run("a plan that would now differ", func(t *testing.T) {
		t.Parallel()
		rig := newStatusChangeRig(t, true)
		root := rig.file(t, "Root started", "backlog", "")
		child := rig.file(t, "Child started with it", "backlog", root)
		seq := issueLastSeqs(t, rig.database, root, child)
		// For a status in work the root's step comes first, and the child's appends its
		// child.status on the root after it.
		rootStep := wantChange{root, "in_progress", "", seq[root], seq[root] + 1}
		want := wantAnswer(rootStep, rootStep, wantChange{child, "in_progress", root, seq[child], seq[child] + 2})
		write := statusChangeOf(root, map[string]any{"status": "in_progress", "include_children": true})
		const key = "cut-finish-new-child"
		answeredWithACutFinish(t, rig, write, key, root, want)

		late := rig.file(t, "Child filed after the 200", "backlog", root)
		again := rig.keyedStatusChange(t, write, key)
		requireStatusChange(t, write.String()+" again under its key, after a new child", again, http.StatusOK, want)
		rig.requireIssue(t, late, "backlog", root)
		requireComments(t, rig.database, []string{root, child, late}, movedComment(child, "backlog", "in_progress", root),
			namedComment(root, "alice", "`include_children`", movedLine(child, "backlog", "in_progress", optionIncludeChildren)))
		requireStoredOKAndMarked(t, rig.database, key)
	})

	// The call puts its issue and the child under it back on the backlog, fenced by
	// expected_sequence, and once it is answered a first repeat takes the key over, and its finish
	// fails on an error that is no bound's: the comment on the named issue is refused
	// (refuseComments). It is answered 500, and the key is released with no answer and its point
	// still unfinished. Then another writer retitles the issue, and a later repeat takes the key
	// over from that holder, which answered nothing. The row proves the later repeat plans nothing
	// either: it is answered the first 200, writes the comment once and the mark, and leaves a 200
	// stored. Where a repeat plans the call again, the row fails at the later repeat's answer, a
	// 409 ISSUE_CHANGED where it wants the 200.
	t.Run("a take-over that failed before it finished", func(t *testing.T) {
		t.Parallel()
		rig := newStatusChangeRig(t, true)
		root := rig.file(t, "Root put back on the backlog", "in_progress", "")
		child := rig.file(t, "Child in work", "in_progress", root)
		seq := issueLastSeqs(t, rig.database, root, child)
		// The child's step comes first and appends its child.status on the root too.
		rootStep := wantChange{root, "backlog", "", seq[root] + 1, seq[root] + 2}
		want := wantAnswer(rootStep, wantChange{child, "backlog", root, seq[child], seq[child] + 2}, rootStep)
		write := statusChangeOf(root, map[string]any{"status": "backlog", "include_children": true, "expected_sequence": seq[root]})
		const key = "cut-finish-take-over-failed"
		answeredWithACutFinish(t, rig, write, key, root, want)

		allow := refuseComments(t, rig.database)
		failed := rig.keyedStatusChange(t, write, key)
		allow()
		if failed.Code != http.StatusInternalServerError {
			t.Fatalf("the first repeat, whose comment was refused, answered %d %s, want 500", failed.Code, failed.Body.String())
		}
		if status, _ := keyStatusAndMark(t, rig.database, key); status != 0 {
			t.Fatalf("after the 500 the key %s stores the status %d, want none", key, status)
		}
		if retitled := rig.send(t, patchOf(root, map[string]any{"title": "Root retitled after the 500"})); retitled.Code != http.StatusOK {
			t.Fatalf("retitle %s: status=%d body=%s", root, retitled.Code, retitled.Body.String())
		}
		again := rig.keyedStatusChange(t, write, key)
		requireStatusChange(t, write.String()+" again under its key, after a failed repeat and a retitle", again, http.StatusOK, want)
		requireComments(t, rig.database, []string{root, child}, movedComment(child, "in_progress", "backlog", root),
			namedComment(root, "alice", "`include_children`", movedLine(child, "in_progress", "backlog", optionIncludeChildren)))
		requireStoredOKAndMarked(t, rig.database, key)
	})
}

// answeredWithACutFinish sends write as alice under key, its status-change route's handler run on
// the request's context marked near its bound (markedSince), while another writer takes named's
// owner lock once the call's last step has committed (holdAfterLastStep), as
// TestAStatusChangeWhoseFinishTheBoundEndsIsAnsweredWithWhatWasStored does: the call's finish waits
// on that lock until the bound ends it. It fails t unless the call is answered want with the
// comment and the mark unwritten, then lets go of the lock, so the key keeps that 200 beside a
// point with no mark. left is the time the call's planning and its two steps have to commit inside
// the bound before its finish waits.
func answeredWithACutFinish(t *testing.T, rig statusChangeRig, write ruleWrite, key, named string, want map[string]any) {
	t.Helper()
	const left = 10 * time.Second
	holding := holdAfterLastStep(t, rig, named)
	changes := keyedRouteServed(t, rig.served, statusChangeRoute, markedSince(docs.WriteRequestBound-left))
	sent := newDispatchRequest(t, write.method, write.path, write.body, "alice")
	sent.Header.Set(contracts.IdempotencyKeyHeader, key)
	responses := make(chan *httptest.ResponseRecorder, 1)
	marking := time.Now()
	serveInBackground(t, changes, sent, responses)
	holder := testwait.Until(t, "the call's last step to commit and the named issue's owner lock to be taken", func() (pgx.Tx, bool) {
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
	cut := maps.Clone(want)
	cut["unwritten"] = []any{string(partComment), string(partRecoveryMark)}
	requireStatusChange(t, write.String()+" whose finish the bound ended", response, http.StatusOK, cut)
	if err := holder.Rollback(context.Background()); err != nil {
		t.Fatalf("let go of %s's owner lock: %v", named, err)
	}
}

// requireStoredOKAndMarked fails t unless key stores a 200 beside a recovery point that carries
// the mark.
func requireStoredOKAndMarked(t *testing.T, database *store.Store, key string) {
	t.Helper()
	if status, finished := keyStatusAndMark(t, database, key); status != http.StatusOK || !finished {
		t.Errorf("the key %s stores the status %d (0 for none) beside a point marked %t, want a stored 200 and the mark", key, status, finished)
	}
}

// keyStatusAndMark reads the status key stores, 0 for none, and whether its recovery point carries
// the mark.
func keyStatusAndMark(t *testing.T, database *store.Store, key string) (status int, finished bool) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(status, 0), coalesce((recovery->>'`+pointFinished+`')::boolean, false) from request_keys where idempotency_key = $1
	`, key).Scan(&status, &finished); err != nil {
		t.Fatalf("read the key %s: %v", key, err)
	}
	return status, finished
}

// refuseComments has database refuse every comment's insert, with an error of the database's that
// is no bound's, until the test calls the allow it answers. Every insert is refused while the
// refusal stands, so a test calls it on a database of its own, around the one write it fails.
func refuseComments(t *testing.T, database *store.Store) (allow func()) {
	t.Helper()
	for _, statement := range []string{
		`create function refuse_comment() returns trigger language plpgsql as $$
		begin
			raise exception 'the test refuses this comment';
		end
		$$`,
		`create trigger refuse_comment before insert on comments for each row execute function refuse_comment()`,
	} {
		if _, err := database.Pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("refuse every comment's insert: %v", err)
		}
	}
	return func() {
		t.Helper()
		for _, statement := range []string{`drop trigger refuse_comment on comments`, `drop function refuse_comment()`} {
			if _, err := database.Pool.Exec(context.Background(), statement); err != nil {
				t.Fatalf("take the refusal of comments off: %v", err)
			}
		}
	}
}

// holdAfterLastStep has another writer take named's owner lock once the status change's last step,
// the plan's second of two (the named issue's own after its child's for a status that is not
// started, the child's after the named issue's for a status in work), has committed, and answers
// that writer's transaction on the channel it returns, nil where it could not take the lock.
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
