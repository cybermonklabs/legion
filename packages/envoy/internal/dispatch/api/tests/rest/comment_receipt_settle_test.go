//go:build testhooks

package rest_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/testwait"
)

func promisedPost(t *testing.T, rig *testserver.DirectPostRig) string {
	t.Helper()
	post := rig.Post(t, apitest.DirectSession, apitest.DirectText("A Send S promises a receipt for"))
	took := rig.Take(t, post, 1, apitest.DirectSession, promised)
	if took.Code != http.StatusOK || receiptOf(apitest.DecodeBody[receiptAttempt](t, took)) != "pending" {
		t.Fatalf("a take that promises a receipt: status=%d body=%s, want 200 with write_receipt pending", took.Code, took.Body.String())
	}
	return post
}

func receiptDatedBack(t *testing.T, rig *testserver.DirectPostRig, post, age string) {
	t.Helper()
	tag, err := rig.Database.Pool.Exec(context.Background(), `
		update comment_deliveries
		set write_receipt_at = now() - $2::interval,
		    write_receipt_promised_at = least(write_receipt_promised_at, now() - $2::interval)
		where comment_id = $1 and attempt = 1 and write_receipt is not null
	`, post, age)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("date the receipt of %s %s back: %v, %d rows", post, age, err, tag.RowsAffected())
	}
}

func receiptServer(rig *testserver.DirectPostRig) *conversations.Server {
	return &conversations.Server{Server: rig.Served.Server}
}

func settleReceipts(t *testing.T, rig *testserver.DirectPostRig) {
	t.Helper()
	if err := receiptServer(rig).SettleOwedDeliveries(context.Background()); err != nil {
		t.Fatalf("settle owed deliveries: %v", err)
	}
}

func settleReceiptsAlone(t *testing.T, ctx context.Context, rig *testserver.DirectPostRig) {
	t.Helper()
	if err := conversations.SettleCommentReceiptsForTest(receiptServer(rig), ctx); err != nil {
		t.Fatalf("settle the write receipts: %v", err)
	}
}

// TestAPromiseStaysPendingWhileItsSessionMayStillAnswer: a promise an hour old stays pending while
// the listener answers its session running or unresponsive, or cannot be asked: the session may
// still send its receipt. The same pass settles it once the listener holds no entry of the session,
// which shows the pass reached the promise.
func TestAPromiseStaysPendingWhileItsSessionMayStillAnswer(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDirectPostRig(t)
	post := promisedPost(t, rig)
	receiptDatedBack(t, rig, post, "1 hour")
	for _, answer := range []struct{ name, registry string }{
		{"running", ""}, {"unresponsive", apitest.ReadAsBeforeUnresponsive}, {"down", apitest.ReadAsBeforeUnreadable},
	} {
		rig.Listener.AnswerRegistry(apitest.DirectSession, answer.registry)
		settleReceipts(t, rig)
		if got := readAttempt(t, rig, post); receiptOf(got) != "pending" {
			t.Fatalf("with the listener answering S %s the promise reads %s, want pending", answer.name, receiptOf(got))
		}
	}
	if events := receiptEvents(t, rig, post); events != "[]" {
		t.Fatalf("comment.written events = %s, want none while S may answer", events)
	}
	rig.Listener.AnswerRegistry(apitest.DirectSession, apitest.ReadAsBeforeGone)
	settleReceipts(t, rig)
	if got := readAttempt(t, rig, post); receiptOf(got) != "unconfirmed" {
		t.Fatalf("with the listener holding no entry of S the promise reads %s, want unconfirmed", receiptOf(got))
	}
}

// TestAPromiseInsideTheGraceStaysPendingThoughItsSessionIsGone: a promise younger than five minutes
// stays pending though its session is gone: the session may have saved the row and its receipt
// still be on its way. Past the five minutes the same pass settles it.
func TestAPromiseInsideTheGraceStaysPendingThoughItsSessionIsGone(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDirectPostRig(t)
	post := promisedPost(t, rig)
	rig.Listener.AnswerRegistry(apitest.DirectSession, apitest.ReadAsBeforeEnded)
	for _, age := range []string{"0 seconds", "4 minutes"} {
		receiptDatedBack(t, rig, post, age)
		settleReceipts(t, rig)
		if got := readAttempt(t, rig, post); receiptOf(got) != "pending" {
			t.Fatalf("a promise %s old of a gone session reads %s, want pending", age, receiptOf(got))
		}
	}
	receiptDatedBack(t, rig, post, "6 minutes")
	settleReceipts(t, rig)
	if got := readAttempt(t, rig, post); receiptOf(got) != "unconfirmed" {
		t.Fatalf("a promise 6 minutes old of a gone session reads %s, want unconfirmed", receiptOf(got))
	}
}

// TestAPromiseOfAGoneSessionPastTheGraceReadsUnconfirmed: a promise of a gone session reads
// unconfirmed once five minutes have passed: the session may have saved the row and ended before
// its receipt was stored, so unconfirmed never says the post is not in its conversation. Dispatch
// appends one comment.written of it, as its own, in the conversation; the pass reads the open
// promises a page at a time, and a second pass writes nothing.
func TestAPromiseOfAGoneSessionPastTheGraceReadsUnconfirmed(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDirectPostRig(t)
	rig.Served.SweepBatch = 1
	posts := []string{promisedPost(t, rig), promisedPost(t, rig)}
	for _, post := range posts {
		receiptDatedBack(t, rig, post, "1 hour")
	}
	rig.Listener.AnswerRegistry(apitest.DirectSession, apitest.ReadAsBeforeEnded)
	settleReceipts(t, rig)
	for _, post := range posts {
		got := readAttempt(t, rig, post)
		if receiptOf(got) != "unconfirmed" || got.WriteReceiptAt == nil || got.AcceptedAt == nil || !got.WriteReceiptAt.After(*got.AcceptedAt) {
			t.Fatalf("alice reads the promise of %s as %+v, want unconfirmed at a time after the take", post, got)
		}
		events := commentEvents(t, rig.Database, "comment.written", post)
		if len(events) != 1 {
			t.Fatalf("comment.written events of %s = %+v, want one", post, events)
		}
		if event := events[0]; event.actorKind != "system" || event.actorID != conversations.WriteReceiptSettleActorForTest.ID || event.issue != nil ||
			event.payload["write_receipt"] != "unconfirmed" || event.payload["session_id"] != apitest.DirectSession ||
			event.payload["target"] != "session:"+apitest.DirectSession || event.payload["direct_session_id"] != apitest.DirectSession ||
			event.payload["attempt"] != float64(1) || event.payload["write_receipt_at"] == nil {
			t.Fatalf("comment.written of %s = %+v, want Dispatch's unconfirmed of attempt 1 of S, in S's conversation", post, event)
		}
	}
	settleReceipts(t, rig)
	for _, post := range posts {
		if events := receiptEvents(t, rig, post); events != "[unconfirmed]" {
			t.Fatalf("after a second pass the comment.written events of %s = %s, want the one unconfirmed", post, events)
		}
	}
}

// TestAPromiseOfASessionThatCameBackDuringThePassStaysPending: a session the listener answers gone
// can start again while the pass is at work, and begin to report on its conversation. The pass asks
// the listener again before it settles each promise, so a promise it reaches after the session came
// back stays pending, on a later page or on the same one. The pass reads the promises of one session
// in the order of their comment ids.
func TestAPromiseOfASessionThatCameBackDuringThePassStaysPending(t *testing.T) {
	t.Parallel()
	for _, onePage := range []bool{false, true} {
		t.Run(fmt.Sprintf("all on one page %t", onePage), func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewDirectPostRig(t)
			if !onePage {
				rig.Served.SweepBatch = 1
			}
			posts := []string{promisedPost(t, rig), promisedPost(t, rig)}
			slices.Sort(posts)
			for _, post := range posts {
				receiptDatedBack(t, rig, post, "1 hour")
			}
			rig.Listener.AnswerNextReads(apitest.DirectSession, apitest.ReadAsBeforeEnded)
			settleReceiptsAlone(t, context.Background(), rig)
			if got := receiptOf(readAttempt(t, rig, posts[0])); got != "unconfirmed" {
				t.Fatalf("the promise the pass reached while S was gone reads %s, want unconfirmed", got)
			}
			if got := receiptOf(readAttempt(t, rig, posts[1])); got != "pending" {
				t.Fatalf("the promise the pass reached after S came back reads %s, want pending", got)
			}
			if events := receiptEvents(t, rig, posts[1]); events != "[]" {
				t.Fatalf("comment.written events of the promise reached after S came back = %s, want none", events)
			}
		})
	}
}

// TestAGoneAnswerOlderThanTheBoundIsAskedAgainBeforeTheSettle: the settle acts on a gone answer only
// while it is fresh. The pass notes when it asked the listener, and where that answer is older than
// WriteReceiptSettleLockWait once the settle holds the post's lock, the settle asks again there: a
// session that came back in that time leaves its promise pending. Here the listener takes longer
// than the bound to answer that S is gone, and answers that S is running after.
func TestAGoneAnswerOlderThanTheBoundIsAskedAgainBeforeTheSettle(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDirectPostRig(t)
	post := promisedPost(t, rig)
	receiptDatedBack(t, rig, post, "1 hour")
	rig.Listener.AnswerNextReadAfter(apitest.DirectSession, apitest.ReadAsBeforeEnded, conversations.WriteReceiptSettleLockWait+200*time.Millisecond)
	settleReceiptsAlone(t, context.Background(), rig)
	if got := receiptOf(readAttempt(t, rig, post)); got != "pending" {
		t.Fatalf("the promise of S, which came back while the answer that it was gone grew older than %s, reads %s, want pending",
			conversations.WriteReceiptSettleLockWait, got)
	}
	if events := receiptEvents(t, rig, post); events != "[]" {
		t.Fatalf("comment.written events = %s, want none", events)
	}
}

// TestTheSessionsNotWrittenReportReadsNotWritten: the session's own report that the post is not in
// its conversation reads not_written. Only the session that took the attempt reports it, and it only
// goes forward: a written report after it answers not_written as stored and writes nothing, and no
// settling pass replaces it.
func TestTheSessionsNotWrittenReportReadsNotWritten(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDirectPostRig(t)
	post := promisedPost(t, rig)

	refused := reportReceipt(t, rig, post, 1, "not_written", apitest.StrangerSession)
	if refused.Code != http.StatusForbidden || apitest.RefusalCode(refused.Body.Bytes()) != "ACCEPT_FORBIDDEN" {
		t.Fatalf("not_written from T: status=%d body=%s, want 403 ACCEPT_FORBIDDEN", refused.Code, refused.Body.String())
	}
	reported := reportReceipt(t, rig, post, 1, "not_written", apitest.DirectSession)
	if reported.Code != http.StatusOK {
		t.Fatalf("S's not_written report: status=%d body=%s, want 200", reported.Code, reported.Body.String())
	}
	stored := apitest.DecodeBody[receiptAttempt](t, reported)
	if receiptOf(stored) != "not_written" || stored.WriteReceiptAt == nil {
		t.Fatalf("S's not_written report answered %+v, want not_written with its time", stored)
	}
	events := commentEvents(t, rig.Database, "comment.written", post)
	if len(events) != 1 || events[0].payload["write_receipt"] != "not_written" || events[0].actorID != apitest.DirectSession {
		t.Fatalf("comment.written events = %+v, want S's one not_written", events)
	}

	later := reportReceipt(t, rig, post, 1, "written", apitest.DirectSession)
	if got := apitest.DecodeBody[receiptAttempt](t, later); later.Code != http.StatusOK || receiptOf(got) != "not_written" ||
		got.WriteReceiptAt == nil || !got.WriteReceiptAt.Equal(*stored.WriteReceiptAt) {
		t.Fatalf("a written report after not_written: status=%d body=%s, want 200 not_written at %v", later.Code, later.Body.String(), stored.WriteReceiptAt)
	}
	rig.Listener.AnswerRegistry(apitest.DirectSession, apitest.ReadAsBeforeEnded)
	receiptDatedBack(t, rig, post, "1 hour")
	settleReceipts(t, rig)
	if got := readAttempt(t, rig, post); receiptOf(got) != "not_written" {
		t.Fatalf("alice reads the post as %s, want not_written", receiptOf(got))
	}
	if events := receiptEvents(t, rig, post); events != "[not_written]" {
		t.Fatalf("comment.written events = %s, want the one not_written", events)
	}
}

// TestAReceiptAfterTheSettleMovesTheUnconfirmedPromiseToWritten: a session that saved the row and
// ended before its receipt was stored sends the receipt when it starts again, after Dispatch settled
// the promise unconfirmed: the receipt still moves it forward to written, and a later pass leaves it
// so.
func TestAReceiptAfterTheSettleMovesTheUnconfirmedPromiseToWritten(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDirectPostRig(t)
	post := promisedPost(t, rig)
	receiptDatedBack(t, rig, post, "1 hour")
	rig.Listener.AnswerRegistry(apitest.DirectSession, apitest.ReadAsBeforeEnded)
	settleReceipts(t, rig)
	settled := readAttempt(t, rig, post)
	if receiptOf(settled) != "unconfirmed" {
		t.Fatalf("the promise of a gone session reads %s, want unconfirmed", receiptOf(settled))
	}

	rig.Listener.AnswerRegistry(apitest.DirectSession, "")
	reported := reportReceipt(t, rig, post, 1, "written", apitest.DirectSession)
	if got := apitest.DecodeBody[receiptAttempt](t, reported); reported.Code != http.StatusOK || receiptOf(got) != "written" ||
		got.WriteReceiptAt == nil || got.WriteReceiptAt.Before(*settled.WriteReceiptAt) {
		t.Fatalf("S's receipt after the settle: status=%d body=%s, want 200 written at or after %v", reported.Code, reported.Body.String(), settled.WriteReceiptAt)
	}
	rig.Listener.AnswerRegistry(apitest.DirectSession, apitest.ReadAsBeforeEnded)
	settleReceipts(t, rig)
	if got := readAttempt(t, rig, post); receiptOf(got) != "written" {
		t.Fatalf("alice reads the post as %s, want written", receiptOf(got))
	}
	if events := receiptEvents(t, rig, post); events != "[unconfirmed written]" {
		t.Fatalf("comment.written events = %s, want unconfirmed then written", events)
	}
}

// TestTheSessionsReportAfterTheSettleReplacesUnconfirmedEitherWay: the session's own report after
// Dispatch settled its promise unconfirmed replaces unconfirmed, whichever it says: written and
// not_written both go forward from unconfirmed, and the database lets both through.
func TestTheSessionsReportAfterTheSettleReplacesUnconfirmedEitherWay(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDirectPostRig(t)
	type report struct{ state, post string }
	reports := []report{{"written", ""}, {"not_written", ""}}
	for i := range reports {
		reports[i].post = promisedPost(t, rig)
		receiptDatedBack(t, rig, reports[i].post, "1 hour")
	}
	rig.Listener.AnswerRegistry(apitest.DirectSession, apitest.ReadAsBeforeEnded)
	settleReceipts(t, rig)
	rig.Listener.AnswerRegistry(apitest.DirectSession, "")
	for _, sent := range reports {
		settled := readAttempt(t, rig, sent.post)
		if receiptOf(settled) != "unconfirmed" {
			t.Fatalf("before S's %s report the promise reads %s, want unconfirmed", sent.state, receiptOf(settled))
		}
		reported := reportReceipt(t, rig, sent.post, 1, sent.state, apitest.DirectSession)
		if got := apitest.DecodeBody[receiptAttempt](t, reported); reported.Code != http.StatusOK || receiptOf(got) != sent.state ||
			got.WriteReceiptAt == nil || got.WriteReceiptAt.Before(*settled.WriteReceiptAt) {
			t.Fatalf("S's %s report after the settle: status=%d body=%s, want 200 %s at or after %v",
				sent.state, reported.Code, reported.Body.String(), sent.state, settled.WriteReceiptAt)
		}
		if got := receiptOf(readAttempt(t, rig, sent.post)); got != sent.state {
			t.Fatalf("after S's %s report alice reads the post as %s", sent.state, got)
		}
		if events, want := receiptEvents(t, rig, sent.post), "[unconfirmed "+sent.state+"]"; events != want {
			t.Fatalf("after S's %s report the comment.written events = %s, want %s", sent.state, events, want)
		}
	}
}

// TestTheDatabaseMovesNoReceiptBack: the database holds the forward rule of a receipt for every
// writer, not only for this release's step. Each update that takes a receipt back or sideways, or
// clears it, is refused with check_violation and the receipt stays as stored; an update that moves
// unconfirmed forward to written stands.
func TestTheDatabaseMovesNoReceiptBack(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDirectPostRig(t)
	ctx := t.Context()
	written, notWritten := promisedPost(t, rig), promisedPost(t, rig)
	if reported := reportReceipt(t, rig, written, 1, "written", apitest.DirectSession); reported.Code != http.StatusOK {
		t.Fatalf("S's written report: status=%d body=%s, want 200", reported.Code, reported.Body.String())
	}
	if reported := reportReceipt(t, rig, notWritten, 1, "not_written", apitest.DirectSession); reported.Code != http.StatusOK {
		t.Fatalf("S's not_written report: status=%d body=%s, want 200", reported.Code, reported.Body.String())
	}
	unconfirmed := []string{promisedPost(t, rig), promisedPost(t, rig)}
	for _, post := range unconfirmed {
		receiptDatedBack(t, rig, post, "1 hour")
	}
	rig.Listener.AnswerRegistry(apitest.DirectSession, apitest.ReadAsBeforeEnded)
	settleReceipts(t, rig)

	for _, refused := range []struct{ name, post, set, stored string }{
		{"written over not_written", notWritten, "write_receipt = 'written', write_receipt_at = now()", "not_written"},
		{"not_written over written", written, "write_receipt = 'not_written', write_receipt_at = now()", "written"},
		{"pending over written", written, "write_receipt = 'pending', write_receipt_at = now()", "written"},
		{"pending over unconfirmed", unconfirmed[0], "write_receipt = 'pending', write_receipt_at = now()", "unconfirmed"},
		{"null over written", written, "write_receipt = null, write_receipt_at = null, write_receipt_promised_at = null", "written"},
	} {
		before := readAttempt(t, rig, refused.post)
		if receiptOf(before) != refused.stored {
			t.Fatalf("before %s the receipt reads %s, want %s", refused.name, receiptOf(before), refused.stored)
		}
		_, err := rig.Database.Pool.Exec(ctx, `update comment_deliveries set `+refused.set+` where comment_id = $1 and attempt = 1`, refused.post)
		if pgErr := (*pgconn.PgError)(nil); !errors.As(err, &pgErr) || pgErr.Code != pgerrcode.CheckViolation {
			t.Fatalf("%s: %v, want the database's check_violation", refused.name, err)
		}
		after := readAttempt(t, rig, refused.post)
		if receiptOf(after) != refused.stored || after.WriteReceiptAt == nil || !after.WriteReceiptAt.Equal(*before.WriteReceiptAt) {
			t.Fatalf("after %s the receipt reads %+v, want %s at %v", refused.name, after, refused.stored, before.WriteReceiptAt)
		}
	}
	if _, err := rig.Database.Pool.Exec(ctx, `update comment_deliveries set write_receipt = 'written', write_receipt_at = now()
		where comment_id = $1 and attempt = 1`, unconfirmed[1]); err != nil {
		t.Fatalf("written over unconfirmed: %v", err)
	}
	if got := receiptOf(readAttempt(t, rig, unconfirmed[1])); got != "written" {
		t.Fatalf("after written over unconfirmed the receipt reads %s, want written", got)
	}
}

// TestASettleThatMeetsALockedAttemptLetsThePostGoSoon: a settle locks the post before it updates the
// attempt and appends its event, and an edit, a delete or a receipt of the post waits for that lock.
// So the settle waits no more than half a second for any other lock, in a sweep pass of a minute as
// with no cutoff: where another transaction holds the attempt, the settle gives up with a lock
// timeout and lets the post go, the pass goes on, and the promise stays pending until a later pass
// settles it.
func TestASettleThatMeetsALockedAttemptLetsThePostGoSoon(t *testing.T) {
	t.Parallel()
	for _, pass := range []struct {
		name   string
		cutoff bool
	}{{"in a sweep pass of a minute", true}, {"with no cutoff", false}} {
		t.Run(pass.name, func(t *testing.T) {
			t.Parallel()
			passContext := func() context.Context {
				if !pass.cutoff {
					return t.Context()
				}
				ctx, stop := core.WithSweepCutoffForTest(t.Context(), clock.Real(), usecases.MaintenanceSweepInterval)
				t.Cleanup(stop)
				return ctx
			}
			rig := testserver.NewDirectPostRig(t)
			post := promisedPost(t, rig)
			receiptDatedBack(t, rig, post, "1 hour")
			rig.Listener.AnswerRegistry(apitest.DirectSession, apitest.ReadAsBeforeEnded)
			holder, err := rig.Database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatalf("begin the transaction that holds the attempt: %v", err)
			}
			release := sync.OnceFunc(func() { _ = holder.Rollback(context.Background()) })
			t.Cleanup(release)
			if _, err := holder.Exec(t.Context(), `select 1 from comment_deliveries where comment_id = $1 for update`, post); err != nil {
				t.Fatalf("lock the attempt: %v", err)
			}
			within := func(what string, call func() error) error {
				t.Helper()
				answered := make(chan error, 1)
				go func() { answered <- call() }()
				err, ok := testwait.Within(answered, 10*time.Second)
				if !ok {
					release()
					<-answered
					t.Fatalf("%s held S's post 10 seconds behind the locked attempt, want it to let the post go within half a second", what)
				}
				return err
			}

			err = within("the settle", func() error {
				_, err := conversations.SettleCommentReceiptForTest(receiptServer(rig), passContext(), conversationkit.OpenWriteReceipt{
					ReceiptTry: conversationkit.ReceiptTry{PostID: post, Target: "session:" + apitest.DirectSession, Attempt: 1},
					SessionID:  apitest.DirectSession,
				}, time.Now())
				return err
			})
			if pgErr := (*pgconn.PgError)(nil); !errors.As(err, &pgErr) || pgErr.Code != pgerrcode.LockNotAvailable {
				t.Fatalf("the settle behind the locked attempt answered %v, want a lock timeout (55P03)", err)
			}
			if err := within("the pass", func() error { return conversations.SettleCommentReceiptsForTest(receiptServer(rig), passContext()) }); err != nil {
				t.Fatalf("the pass behind the locked attempt: %v", err)
			}
			if got := receiptOf(readAttempt(t, rig, post)); got != "pending" {
				t.Fatalf("behind the locked attempt the promise reads %s, want pending", got)
			}
			release()
			settleReceiptsAlone(t, passContext(), rig)
			if got := receiptOf(readAttempt(t, rig, post)); got != "unconfirmed" {
				t.Fatalf("once the attempt is free the promise reads %s, want unconfirmed", got)
			}
		})
	}
}
