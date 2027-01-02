//go:build testhooks

package mergebotstore_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/puddle/v2"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/sendgate"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

var errReplyLost = fmt.Errorf("the database committed the save and the reply was lost: %w", io.ErrUnexpectedEOF)

func losing(fake *clocktest.Fake, what string, lost int32) mergebotstore.OperatorStopSendsForTest {
	var left atomic.Int32
	left.Store(lost)
	return mergebotstore.OperatorStopSendsForTest{Clock: fake, Saved: func(saved string) error {
		if saved == what && left.Add(-1) >= 0 {
			return errReplyLost
		}
		return nil
	}}
}

// TestASendsGateReadsTheStopRightBeforeEachAttempt commits a stop after SendUnlessStopped read
// the stop and called the send. The send's gate allows its first attempt, which came before the
// stop, and refuses its next one. SendUnlessStopped answers the stop and the refusal, removes its
// record, and the stop answers once the send returned. A context with no gate allows the send.
//
// Fails where the send's context carries no gate, or where the gate does not read the stop again at
// each attempt.
func TestASendsGateReadsTheStopRightBeforeEachAttempt(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	const repo = "acme/widgets"
	if err := sendgate.Check(t.Context()); err != nil {
		t.Fatalf("a context with no gate refused the send: %v", err)
	}
	stopper, waits, _ := stopProbe(s, clocktest.New(time.Time{}))
	var first, second error
	var stopped <-chan error
	stop, err := stopper.SendUnlessStopped(t.Context(), repo, func(ctx context.Context) error {
		first = sendgate.Check(ctx)
		stopped = setStopAside(t, stopper, repo, model.Actor{Kind: "user", ID: "octo"}, "main is red")
		if got := stopWaits(t, stopped, waits); got != 1 {
			t.Fatalf("the stop read %d sends, want 1", got)
		}
		second = sendgate.Check(ctx)
		return second
	})
	var refused *sendgate.Refused
	if first != nil || !errors.As(second, &refused) {
		t.Fatalf("the gate answered %v before the stop and %v after it; want nil and a refusal", first, second)
	}
	if !stop.Stopped || !errors.As(err, &refused) {
		t.Fatalf("the send answered the stop %+v and %v; want the stop that stands and the refusal", stop, err)
	}
	if err := testwait.Receive(t, "the stop to answer once the refused send returned", stopped); err != nil {
		t.Fatalf("the stop answered %v, want it confirmed", err)
	}
	if left := sendRecords(t, pool, repo); left != 0 {
		t.Fatalf("%d records remain, want the refused send's record removed", left)
	}
}

// TestALostReplyOfASendRecordIsSavedAgainAfterAWait loses the database's reply to the save of a
// send's record after the save committed. The sender waits 100 ms on its clock and saves the same
// record again, and only then sends; the send finds one record and its settle removes it. Where the
// caller ends during the wait, the sender sends nothing and removes the record.
//
// Fails where a failed save of the record is not tried again, or where a try saves a second record.
func TestALostReplyOfASendRecordIsSavedAgainAfterAWait(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		lost  int32
		sends bool
	}{
		{"one reply lost", 1, true},
		{"every reply lost until the caller ends", 1000, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s, pool := openStore(t)
			const repo = "acme/widgets"
			fake := clocktest.New(time.Time{})
			sender := s.WithOperatorStopSendsForTest(losing(fake, "record a merge bot send", row.lost))
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			seen, sent := make(chan int, 1), make(chan error, 1)
			go func() {
				_, err := sender.SendUnlessStopped(ctx, repo, func(ctx context.Context) error {
					var records int
					if err := pool.QueryRow(ctx, `select count(*) from merge_bot_operator_stop_sends where repo = $1`, repo).Scan(&records); err != nil {
						return err
					}
					seen <- records
					return nil
				})
				sent <- err
			}()
			again := fake.Now().Add(100 * time.Millisecond)
			testwait.UntilBeforeAnswer(t, "the sender to wait before it saves its record again", "SendUnlessStopped", sent, func() (bool, bool) {
				return true, slices.Contains(fake.Armed(), again)
			})
			if left := sendRecords(t, pool, repo); left != 1 {
				t.Fatalf("during the wait %d records exist, want the one the lost reply committed", left)
			}
			if row.sends {
				fake.Advance(100 * time.Millisecond)
			} else {
				cancel()
			}
			err := testwait.Receive(t, "the send to return", sent)
			var records int
			var ran bool
			select {
			case records = <-seen:
				ran = true
			default:
			}
			if ran != row.sends || (err == nil) != row.sends || row.sends && records != 1 {
				t.Fatalf("the send ran %t with %d records and answered %v; want it to run: %t, with one record", ran, records, err, row.sends)
			}
			if left := sendRecords(t, pool, repo); left != 0 {
				t.Fatalf("%d records remain, want none", left)
			}
		})
	}
}

// TestASaveThatAnotherTryWouldFailTheSameWayIsNotTriedAgain fails the save of a send's record with an
// error that another try would meet again: one that is neither PostgreSQL's nor the connection's, and
// the error of a pool that is closed, which the store marks as a statement that was never sent. The
// sender answers the error at once, sends nothing, and keeps no record; it arms no wait to try again.
// TestALostReplyOfASendRecordIsSavedAgainAfterAWait is the control: a lost reply is tried again.
//
// Fails where every error that PostgreSQL did not answer, or every statement that was never sent,
// counts as one that another try can pass, so that the sender waits and tries again for as long as
// its caller lets it.
func TestASaveThatAnotherTryWouldFailTheSameWayIsNotTriedAgain(t *testing.T) {
	t.Parallel()
	closed := storetest.Open(t).Pool
	closed.Close()
	_, closedPool := closed.Exec(t.Context(), `select 1`)
	if !errors.Is(closedPool, puddle.ErrClosedPool) || !pgconn.SafeToRetry(closedPool) {
		t.Fatalf("a closed pool answered %v, want its closed-pool error, which the store marks as a statement never sent", closedPool)
	}
	for _, row := range []struct {
		name      string
		permanent error
	}{
		{"an error that is neither PostgreSQL's nor the connection's", errors.New("the save failed here")},
		{"a closed pool", closedPool},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s, pool := openStore(t)
			const repo = "acme/widgets"
			fake := clocktest.New(time.Time{})
			sender := s.WithOperatorStopSendsForTest(mergebotstore.OperatorStopSendsForTest{Clock: fake, Saved: func(string) error { return row.permanent }})
			var ran atomic.Bool
			sent := make(chan error, 1)
			go func() {
				_, err := sender.SendUnlessStopped(t.Context(), repo, func(context.Context) error {
					ran.Store(true)
					return nil
				})
				sent <- err
			}()
			again := fake.Now().Add(100 * time.Millisecond)
			var err error
			answered := testwait.Until(t, "the sender to answer, or to arm a wait before it saves again", func() (string, bool) {
				select {
				case err = <-sent:
					return "answered", true
				default:
				}
				if slices.Contains(fake.Armed(), again) {
					return "waits to save again", true
				}
				return "", false
			})
			if answered != "answered" || !errors.Is(err, row.permanent) || ran.Load() {
				t.Fatalf("the sender %s with %v and ran the send: %t; want an answer of the failure at once and no send", answered, err, ran.Load())
			}
			if left := sendRecords(t, pool, repo); left != 0 {
				t.Fatalf("%d records remain, want none", left)
			}
		})
	}
}

// TestAFailedStopChangeAnswersItsErrorAndChangesNothing fails the transaction of a stop with an
// error that another try could pass. The change answers the error at once and saves nothing: a
// try again is the caller's, under its request's key, whose mark commits with the change, so a
// change whose reply was lost cannot run twice or undo a newer change. Once the failure is gone,
// the same change saves once.
//
// Fails where the store runs a failed change again by itself.
func TestAFailedStopChangeAnswersItsErrorAndChangesNothing(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	const repo = "acme/widgets"
	if _, err := pool.Exec(t.Context(), `create function refuse_stop_change() returns trigger language plpgsql as $$
		begin raise exception 'the change fails here' using errcode = 'serialization_failure'; end $$;
		create trigger refuse_stop_change before insert on merge_bot_operator_stops
		for each row execute function refuse_stop_change()`); err != nil {
		t.Fatal(err)
	}
	changer := s.WithOperatorStopSendsForTest(mergebotstore.OperatorStopSendsForTest{Clock: clocktest.New(time.Time{})})
	change := func() <-chan error {
		answered := make(chan error, 1)
		go func() {
			_, _, err := changer.SetOperatorStop(t.Context(), repo, model.Actor{Kind: "user", ID: "octo"}, "main is red", true)
			answered <- err
		}()
		return answered
	}
	counts := func() (changes, rows int) {
		t.Helper()
		if err := pool.QueryRow(t.Context(), `select coalesce((select changes from merge_bot_operator_stop_fences where repo = $1), 0)::int,
			(select count(*) from merge_bot_operator_stops where repo = $1)::int`, repo).Scan(&changes, &rows); err != nil {
			t.Fatal(err)
		}
		return changes, rows
	}
	if err := testwait.Receive(t, "the failed change to answer", change()); err == nil {
		t.Fatal("the change answered no error while its transaction failed")
	}
	if changes, rows := counts(); changes != 0 || rows != 0 {
		t.Fatalf("after the failed change the fence counts %d changes and the repository has %d stop rows, want none", changes, rows)
	}
	if _, err := pool.Exec(t.Context(), `drop trigger refuse_stop_change on merge_bot_operator_stops`); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the change to answer once nothing fails it", change()); err != nil {
		t.Fatalf("the change answered %v once nothing failed it", err)
	}
	if changes, rows := counts(); changes != 1 || rows != 1 {
		t.Fatalf("after the change the fence counts %d changes and the repository has %d stop rows, want 1 and 1", changes, rows)
	}
}

// TestALostReplyOfARemovalCountsItOnce loses the reply to the removal of a gone sender's record.
// The stop waits 100 ms and removes again, which removes nothing, and the stop counts the removal
// once.
//
// Fails where a failed removal is not tried again, or where its repeat counts the removal twice.
func TestALostReplyOfARemovalCountsItOnce(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	const repo = "acme/widgets"
	if _, err := pool.Exec(t.Context(), `insert into merge_bot_operator_stop_sends (repo, instance) values ($1, gen_random_uuid())`, repo); err != nil {
		t.Fatal(err)
	}
	fake := clocktest.New(time.Time{})
	stopper := s.WithOperatorStopSendsForTest(losing(fake, "remove reported merge bot send records", 1))
	stopped := setStopAside(t, stopper, repo, model.Actor{Kind: "user", ID: "octo"}, "main is red")
	again := fake.Now().Add(100 * time.Millisecond)
	testwait.UntilBeforeAnswer(t, "the stop to wait before it removes again", "SetOperatorStop", stopped, func() (bool, bool) {
		return true, slices.Contains(fake.Armed(), again)
	})
	fake.Advance(100 * time.Millisecond)
	failure := unconfirmedStop(t, testwait.Receive(t, "the stop to report the gone sender", stopped))
	if failure.Gone != 1 || failure.Pending != 0 || failure.Unanswered != 0 || failure.Unread {
		t.Fatalf("the stop reported %+v, want one gone sender", failure)
	}
	if left := sendRecords(t, pool, repo); left != 0 {
		t.Fatalf("%d records remain, want the gone send removed", left)
	}
	requireRemoved(t, s, repo, 0, 1)
}

// TestAResumeMakesTheNextStagingStepDueAtOnce claims a repository's staging step, which the next
// claim may take only after mergebot.StagingInterval, as today. A stop leaves that claim standing. A
// resume that changes the stop makes the next claim due at once; only one of two claims at once takes
// it, and the claim after it waits the interval again. A resume that changes nothing leaves the claim
// standing.
//
// Fails where a resume leaves the claim that the bot made under the stop, so that the landings wait
// up to the interval after the resume, or where it lets two claims take one step.
func TestAResumeMakesTheNextStagingStepDueAtOnce(t *testing.T) {
	t.Parallel()
	s, _ := openStore(t)
	const repo = "acme/widgets"
	octo := model.Actor{Kind: "user", ID: "octo"}
	claim := func(what string, want bool) {
		t.Helper()
		if got, err := s.ClaimStagingStep(t.Context(), repo, mergebot.StagingInterval); err != nil || got != want {
			t.Fatalf("%s: the claim answered %t, %v; want %t", what, got, err, want)
		}
	}
	change := func(stopped, want bool) {
		t.Helper()
		if _, changed, err := s.SetOperatorStop(t.Context(), repo, octo, "main is red", stopped); err != nil || changed != want {
			t.Fatalf("the change to stopped=%t answered changed=%t, %v; want changed=%t", stopped, changed, err, want)
		}
	}
	claim("the first claim", true)
	claim("a claim within the interval, as today", false)
	change(true, true)
	claim("a claim under the stop", false)
	change(false, true)
	claim("the first claim after the resume", true)
	claim("the next claim after the resume", false)
	change(false, false)
	claim("a claim after a resume that changed nothing", false)
	change(true, true)
	change(false, true)
	won := make(chan bool, 2)
	for range 2 {
		go func() {
			got, err := s.ClaimStagingStep(t.Context(), repo, mergebot.StagingInterval)
			won <- got && err == nil
		}()
	}
	winners := 0
	for range 2 {
		if testwait.Receive(t, "a claim after the resume to answer", won) {
			winners++
		}
	}
	if winners != 1 {
		t.Fatalf("%d of two claims at once after a resume took the staging step, want exactly one", winners)
	}
}

// TestAStopCountsAnUnansweredSendOfAGoneProcessOnce holds the record of a send that its sender
// marked unanswered before its process left the registry. The stop reports it once, as unanswered,
// and counts its removal once.
//
// Fails where one record counts both as unanswered and as gone.
func TestAStopCountsAnUnansweredSendOfAGoneProcessOnce(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	const repo = "acme/widgets"
	if _, err := pool.Exec(t.Context(), `insert into merge_bot_operator_stop_sends (repo, instance, unanswered) values ($1, gen_random_uuid(), true)`, repo); err != nil {
		t.Fatal(err)
	}
	stopper, _, _ := stopProbe(s, clocktest.New(time.Time{}))
	stopped := setStopAside(t, stopper, repo, model.Actor{Kind: "user", ID: "octo"}, "main is red")
	failure := unconfirmedStop(t, testwait.Receive(t, "the stop to report the unanswered send", stopped))
	if failure.Unanswered != 1 || failure.Gone != 0 || failure.Pending != 0 || failure.Unread {
		t.Fatalf("the stop reported %+v, want one unanswered send and no gone sender", failure)
	}
	if left := sendRecords(t, pool, repo); left != 0 {
		t.Fatalf("%d records remain, want the unanswered send removed", left)
	}
	requireRemoved(t, s, repo, 1, 0)
}
