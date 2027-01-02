//go:build testhooks

package mergebotstore_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/processes/processestest"
	"github.com/sjawhar/envoy/internal/dispatch/sendgate"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAnOperatorStopStandsUntilResumedAndKeepsItsRecord stops, repeats, reads and resumes. A repeat
// of the state that stands, or a second operator's stop, changes, counts and records nothing; a
// resume ends only the stop of its own repository; and each stop stays as the record of who stopped
// and resumed the landings, when and why.
func TestAnOperatorStopStandsUntilResumedAndKeepsItsRecord(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	const repo, other, never = "acme/widgets", "acme/gadgets", "acme/never"
	octo, hubot := model.Actor{Kind: "user", ID: "octo"}, model.Actor{Kind: "session", ID: "ses-hubot"}
	if stop, err := s.OperatorStop(t.Context(), repo); err != nil || stop != (mergebot.OperatorStop{Repo: repo}) {
		t.Fatalf("before any stop = %+v error=%v", stop, err)
	}
	if stop, changed, err := s.SetOperatorStop(t.Context(), repo, octo, "nothing stands", false); err != nil || changed || stop.Stopped {
		t.Fatalf("a resume where nothing stands = %+v changed=%t error=%v", stop, changed, err)
	}
	first, changed, err := s.SetOperatorStop(t.Context(), repo, octo, "main is red", true)
	if err != nil || !changed || !first.Stopped || first.Repo != repo || first.By != octo || first.Reason != "main is red" || first.At.IsZero() {
		t.Fatalf("first stop = %+v changed=%t error=%v", first, changed, err)
	}
	again, changed, err := s.SetOperatorStop(t.Context(), repo, hubot, "a second reason", true)
	if err != nil || changed || !sameStop(again, first) {
		t.Fatalf("a second stop = %+v changed=%t error=%v, want the first %+v kept", again, changed, err, first)
	}
	if _, _, err := s.SetOperatorStop(t.Context(), other, octo, "a release rolls", true); err != nil {
		t.Fatal(err)
	}
	stops, err := s.OperatorStops(t.Context(), []string{other, repo, never})
	if err != nil || len(stops) != 3 || stops[0].Repo != other || !stops[0].Stopped || !sameStop(stops[1], first) ||
		stops[2] != (mergebot.OperatorStop{Repo: never}) {
		t.Fatalf("stops = %+v error=%v", stops, err)
	}
	resumed, changed, err := s.SetOperatorStop(t.Context(), repo, hubot, "main is green", false)
	if err != nil || !changed || resumed.Stopped || resumed.By != hubot || resumed.Reason != "main is green" || !resumed.At.After(first.At) {
		t.Fatalf("resume = %+v changed=%t error=%v", resumed, changed, err)
	}
	if stop, err := s.OperatorStop(t.Context(), repo); err != nil || !sameStop(stop, resumed) {
		t.Fatalf("after the resume = %+v error=%v, want %+v", stop, err, resumed)
	}
	if stop, err := s.OperatorStop(t.Context(), other); err != nil || !stop.Stopped {
		t.Fatalf("the resume of %s cleared the stop of %s: %+v error=%v", repo, other, stop, err)
	}
	if stop, changed, err := s.SetOperatorStop(t.Context(), repo, octo, "again", false); err != nil || changed || !sameStop(stop, resumed) {
		t.Fatalf("a second resume = %+v changed=%t error=%v", stop, changed, err)
	}
	if next, changed, err := s.SetOperatorStop(t.Context(), repo, hubot, "main is red again", true); err != nil || !changed || next.Reason != "main is red again" {
		t.Fatalf("a stop after the resume = %+v changed=%t error=%v", next, changed, err)
	}
	rows, err := pool.Query(t.Context(), `select (stopped_by->>'id') || ' ' || reason || ' / ' || coalesce((cleared_by->>'id') || ' ' || cleared_reason, 'standing')
		from merge_bot_operator_stops where repo = $1 order by stopped_at`, repo)
	if err != nil {
		t.Fatal(err)
	}
	var record []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		record = append(record, line)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := []string{"octo main is red / ses-hubot main is green", "ses-hubot main is red again / standing"}
	if !slices.Equal(record, want) {
		t.Fatalf("record = %q, want %q", record, want)
	}
	var counted int64
	if err := pool.QueryRow(t.Context(), `select changes from merge_bot_operator_stop_fences where repo = $1`, repo).Scan(&counted); err != nil {
		t.Fatal(err)
	}
	if counted != 3 {
		t.Fatalf("the fence of %s counts %d changes, want the 3 that changed its stop and none of the repeats", repo, counted)
	}
}

// TestAStopSetWhileASendRunsAnswersOnlyOnceTheSendReturns fails if an unrelated notice proves a
// held send complete, or if a returned send cannot wake a stop without advancing its clock.
func TestAStopSetWhileASendRunsAnswersOnlyOnceTheSendReturns(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	const repo = "acme/widgets"
	octo := model.Actor{Kind: "user", ID: "octo"}
	fake := clocktest.New(time.Time{})
	stopper, waits, rechecked := stopProbe(s, fake)
	release, sent := holdStopSend(t, stopper, repo, errors.New("the send's own answer"))
	stopped := setStopAside(t, stopper, repo, octo, "main is red")
	if got := stopWaits(t, stopped, waits); got != 1 {
		t.Fatalf("the stop read %d sends, want 1", got)
	}
	requirePending(t, stopped, rechecked, 1)
	notifyStopSend(t, pool, "acme/unrelated")
	requirePending(t, stopped, rechecked, 1)
	release()
	if err := testwait.Receive(t, "the held send to settle", sent); err == nil || err.Error() != "the send's own answer" {
		t.Fatalf("the send returned %v, want its own error", err)
	}
	if err := testwait.Receive(t, "the stop to answer once the send returned", stopped); err != nil {
		t.Fatalf("the stop set during the send failed: %v", err)
	}
	var ran bool
	stop, err := stopper.SendUnlessStopped(t.Context(), repo, func(context.Context) error {
		ran = true
		return nil
	})
	if err != nil || ran || !stop.Stopped || stop.Reason != "main is red" || stop.By != octo {
		t.Fatalf("under the stop SendUnlessStopped answered %+v, %v, and ran the send: %t; want the stop and no send", stop, err, ran)
	}
	if left := sendRecords(t, pool, repo); left != 0 {
		t.Fatalf("%d records of sends are left after each send returned, want none", left)
	}
}

// TestAStopCommittedBetweenTheRecordOfASendAndItsReadRunsNoSend commits a stop after
// SendUnlessStopped has recorded its send and before it reads the stop. The stop reads the record and
// waits it out; SendUnlessStopped reads the stop, runs no send and deletes its record, and the stop
// then answers.
//
// Fails where SendUnlessStopped reads the stop before it records the send, or runs the send without
// reading the stop after the record.
func TestAStopCommittedBetweenTheRecordOfASendAndItsReadRunsNoSend(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	const repo = "acme/widgets"
	octo := model.Actor{Kind: "user", ID: "octo"}
	fake := clocktest.New(time.Time{})
	stopper, waits, _ := stopProbe(s, fake)
	var stopped <-chan error
	var sends int
	sender := s.WithOperatorStopSendsForTest(mergebotstore.OperatorStopSendsForTest{Clock: fake, Recorded: func(string) {
		stopped = setStopAside(t, stopper, repo, octo, "main is red")
		sends = stopWaits(t, stopped, waits)
	}})
	var ran bool
	stop, err := sender.SendUnlessStopped(t.Context(), repo, func(context.Context) error {
		ran = true
		return nil
	})
	if err != nil || ran || !stop.Stopped || stop.Reason != "main is red" || sends != 1 {
		t.Fatalf("with the stop committed after the record, SendUnlessStopped answered %+v, %v, and ran the send: %t, and the stop waited out %d sends; want the stop, no send, and the stop waiting out the one", stop, err, ran, sends)
	}
	if err := testwait.Receive(t, "the stop to answer once the send deleted its record", stopped); err != nil {
		t.Fatalf("the stop failed: %v", err)
	}
	if left := sendRecords(t, pool, repo); left != 0 {
		t.Fatalf("%d records of sends are left, want none", left)
	}
}

// TestAStopReportsAndRemovesASendWhoseSenderIsGone fails if a missing process proves a send
// complete or its record remains after the stop reports it.
func TestAStopReportsAndRemovesASendWhoseSenderIsGone(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	const repo = "acme/widgets"
	if _, err := pool.Exec(t.Context(), `insert into merge_bot_operator_stop_sends (repo, instance) values ($1, gen_random_uuid())`, repo); err != nil {
		t.Fatal(err)
	}
	stopper, _, _ := stopProbe(s, clocktest.New(time.Time{}))
	stopped := setStopAside(t, stopper, repo, model.Actor{Kind: "user", ID: "octo"}, "main is red")
	failure := unconfirmedStop(t, testwait.Receive(t, "the stop to report the gone sender", stopped))
	if failure.Gone != 1 || failure.Pending != 0 || failure.Unanswered != 0 || failure.Unread {
		t.Fatalf("the stop reported %+v, want one gone sender", failure)
	}
	if left := sendRecords(t, pool, repo); left != 0 {
		t.Fatalf("%d records remain, want the gone send removed", left)
	}
	requireRemoved(t, s, repo, 0, 1)
}

// TestAStopReportsAProcessThatLeavesDuringItsWait fails if a send omits its process instance
// or if the stop misses the registry's notification that the sender left.
func TestAStopReportsAProcessThatLeavesDuringItsWait(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	var instance string
	if err := pool.QueryRow(t.Context(), `with registered as (
		insert into server_processes (instance, commit, owner_lock_protocol, legion_state_intake)
			values (gen_random_uuid(), 'sender', $1, 1) returning instance
	) insert into server_process_merge_bot_stop_protocols (instance, stop_protocol)
		select instance, 1 from registered returning instance::text`, store.OwnerLockProtocol).Scan(&instance); err != nil {
		t.Fatal(err)
	}
	const repo = "acme/widgets"
	stopper, waits, rechecked := stopProbe(s, clocktest.New(time.Time{}))
	release, sent := holdStopSend(t, stopper.WithProcess(instance), repo, nil)
	stopped := setStopAside(t, stopper, repo, model.Actor{Kind: "user", ID: "octo"}, "main is red")
	if got := stopWaits(t, stopped, waits); got != 1 {
		t.Fatalf("the stop read %d sends, want 1", got)
	}
	requirePending(t, stopped, rechecked, 1)
	if _, err := pool.Exec(t.Context(), `delete from server_processes where instance = $1`, instance); err != nil {
		t.Fatal(err)
	}
	failure := unconfirmedStop(t, testwait.Receive(t, "membership to wake the stop", stopped))
	if failure.Gone != 1 || failure.Unread {
		t.Fatalf("the stop reported %+v, want one gone sender", failure)
	}
	release()
	if err := testwait.Receive(t, "the former member's send to return", sent); err != nil {
		t.Fatal(err)
	}
}

// TestAStopWithAnUnreadSnapshotFailsAtItsReadBound fails if a blocked read can hold the
// request beyond the first phase or if a stop can confirm without reading the sends.
func TestAStopWithAnUnreadSnapshotFailsAtItsReadBound(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	holder, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.WithoutCancel(t.Context())) }()
	if _, err := holder.Exec(t.Context(), `lock table merge_bot_operator_stop_sends in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	fake := clocktest.New(time.Time{})
	stopper, _, _ := stopProbe(s, fake)
	stopped := setStopAside(t, stopper, "acme/widgets", model.Actor{Kind: "user", ID: "octo"}, "main is red")
	storetest.WaitForLockWaiters(t, holder, 1)
	fake.Advance(time.Minute + 5*time.Second)
	failure := unconfirmedStop(t, testwait.Receive(t, "the stop to report its unread snapshot", stopped))
	if !failure.Unread || failure.Ended || failure.Pending != 0 {
		t.Fatalf("the stop reported %+v, want unread only", failure)
	}
}

// TestAStopTimesOutWithAPendingRecordIntact fails if elapsed time can confirm a stop or
// authorize deleting a send whose sender could still act.
func TestAStopTimesOutWithAPendingRecordIntact(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	const repo = "acme/widgets"
	if _, err := pool.Exec(t.Context(), `insert into merge_bot_operator_stop_sends (repo, instance) select $1, instance from server_processes`, repo); err != nil {
		t.Fatal(err)
	}
	fake := clocktest.New(time.Time{})
	stopper, waits, rechecked := stopProbe(s, fake)
	stopped := setStopAside(t, stopper, repo, model.Actor{Kind: "user", ID: "octo"}, "main is red")
	if got := stopWaits(t, stopped, waits); got != 1 {
		t.Fatalf("the stop read %d sends, want 1", got)
	}
	requirePending(t, stopped, rechecked, 1)
	fake.Advance(time.Minute)
	notifyStopSend(t, pool, repo)
	requirePending(t, stopped, rechecked, 1)
	fake.Advance(5 * time.Second)
	failure := unconfirmedStop(t, testwait.Receive(t, "the stop to report the pending send at its bound", stopped))
	if failure.Pending != 1 || failure.Gone != 0 || failure.Unanswered != 0 || failure.Unread || failure.Ended {
		t.Fatalf("the stop reported %+v, want one pending send", failure)
	}
	if left := sendRecords(t, pool, repo); left != 1 {
		t.Fatalf("%d records remain, want the pending send kept", left)
	}
}

// TestAStopWaitsForBothSendsOfItsOwnRepository fails if another repository holds a stop or
// if the first of two settlements confirms it.
func TestAStopWaitsForBothSendsOfItsOwnRepository(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	const repo, other = "acme/widgets", "acme/gadgets"
	stopper, waits, rechecked := stopProbe(s, clocktest.New(time.Time{}))
	first, firstSent := holdStopSend(t, stopper, repo, nil)
	second, secondSent := holdStopSend(t, stopper, repo, nil)
	third, thirdSent := holdStopSend(t, stopper, other, nil)
	stopped := setStopAside(t, stopper, repo, model.Actor{Kind: "user", ID: "octo"}, "main is red")
	if got := stopWaits(t, stopped, waits); got != 2 {
		t.Fatalf("the stop read %d sends, want 2", got)
	}
	requirePending(t, stopped, rechecked, 2)
	if stop, err := stopper.SendUnlessStopped(t.Context(), other, func(context.Context) error { return nil }); err != nil || stop.Stopped {
		t.Fatalf("another send in %s read %+v, error=%v", other, stop, err)
	}
	requirePending(t, stopped, rechecked, 2)
	first()
	if err := testwait.Receive(t, "the first send to settle", firstSent); err != nil {
		t.Fatal(err)
	}
	requirePending(t, stopped, rechecked, 1)
	second()
	if err := testwait.Receive(t, "the second send to settle", secondSent); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the stop to confirm with the other repository still sending", stopped); err != nil {
		t.Fatal(err)
	}
	if left := sendRecords(t, pool, other); left != 1 {
		t.Fatalf("%d sends in %s remain, want the one still held", left, other)
	}
	third()
	if err := testwait.Receive(t, "the other repository's send to settle", thirdSent); err != nil {
		t.Fatal(err)
	}
}

// TestAStopWithAnUnansweredRecordStillWaitsForALiveSend seeds an unanswered send record and holds a
// live send of the same repository while a stop runs. The stop answers only once the live send
// returns, and then reports the unanswered record and removes it.
//
// Fails where a reported record ends the stop's wait while another send of the repository is still
// live, so that the stop answers before that send could reach GitHub.
func TestAStopWithAnUnansweredRecordStillWaitsForALiveSend(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	const repo = "acme/widgets"
	if _, err := pool.Exec(t.Context(), `insert into merge_bot_operator_stop_sends (repo, instance, unanswered) select $1, instance, true from server_processes`, repo); err != nil {
		t.Fatal(err)
	}
	stopper, waits, rechecked := stopProbe(s, clocktest.New(time.Time{}))
	release, sent := holdStopSend(t, stopper, repo, nil)
	stopped := setStopAside(t, stopper, repo, model.Actor{Kind: "user", ID: "octo"}, "main is red")
	if got := stopWaits(t, stopped, waits); got != 2 {
		t.Fatalf("the stop read %d sends, want 2", got)
	}
	requirePending(t, stopped, rechecked, 1)
	notifyStopSend(t, pool, repo)
	requirePending(t, stopped, rechecked, 1)
	release()
	if err := testwait.Receive(t, "the live send to settle", sent); err != nil {
		t.Fatal(err)
	}
	failure := unconfirmedStop(t, testwait.Receive(t, "the stop to report the unanswered record", stopped))
	if failure.Unanswered != 1 || failure.Pending != 0 || failure.Gone != 0 || failure.Unread || failure.Removed || failure.Ended {
		t.Fatalf("the stop reported %+v, want one unanswered record", failure)
	}
	if left := sendRecords(t, pool, repo); left != 0 {
		t.Fatalf("%d records remain, want the live send's record settled and the reported record removed", left)
	}
	requireRemoved(t, s, repo, 1, 0)
}

// TestAStopWhoseRequestEndsRemovesTheRecordsItReported seeds an unanswered send record and holds a
// live send of the same repository while a stop runs, then ends the stop's request. The stop reports
// the unanswered record and the end, removes that record, counts the removal in the stop's history,
// and keeps the live send's record.
//
// Fails where a stop whose wait ends with its request reports a record and leaves it in place, so
// that the next stop reports it again and the history of the stop that reported it omits it.
func TestAStopWhoseRequestEndsRemovesTheRecordsItReported(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	const repo = "acme/widgets"
	if _, err := pool.Exec(t.Context(), `insert into merge_bot_operator_stop_sends (repo, instance, unanswered) select $1, instance, true from server_processes`, repo); err != nil {
		t.Fatal(err)
	}
	stopper, waits, rechecked := stopProbe(s, clocktest.New(time.Time{}))
	release, sent := holdStopSend(t, stopper, repo, nil)
	request, end := context.WithCancel(t.Context())
	defer end()
	stopped := make(chan error, 1)
	go func() {
		_, _, err := stopper.SetOperatorStop(request, repo, model.Actor{Kind: "user", ID: "octo"}, "main is red", true)
		stopped <- err
	}()
	if got := stopWaits(t, stopped, waits); got != 2 {
		t.Fatalf("the stop read %d sends, want 2", got)
	}
	requirePending(t, stopped, rechecked, 1)
	end()
	failure := unconfirmedStop(t, testwait.Receive(t, "the stop to report its end", stopped))
	if failure.Unanswered != 1 || !failure.Ended || failure.Gone != 0 || failure.Unread || failure.Removed {
		t.Fatalf("the stop reported %+v, want one unanswered record and the request's end", failure)
	}
	if left := sendRecords(t, pool, repo); left != 1 {
		t.Fatalf("%d records remain, want the reported record removed and the live send's record kept", left)
	}
	requireRemoved(t, s, repo, 1, 0)
	release()
	if err := testwait.Receive(t, "the live send to settle", sent); err != nil {
		t.Fatal(err)
	}
}

// TestAStopThatSeesARemovalStillWaitsForALiveSend holds a live send while a stop runs, and counts a
// removal on the repository's fence as another stop that removes records at that moment leaves it.
// The stop keeps waiting for the live send. It reports the removal alone once the send returns, and
// the removal with the send still pending where its wait reaches its bound first.
//
// Fails where a removal by another stop ends the wait while a send of the repository is still live,
// so that the stop answers before that send could reach GitHub and leaves it out of its answer.
func TestAStopThatSeesARemovalStillWaitsForALiveSend(t *testing.T) {
	t.Parallel()
	for _, returns := range []bool{true, false} {
		name := "the live send returns"
		if !returns {
			name = "the wait reaches its bound with the live send still held"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, pool := openStore(t)
			const repo = "acme/widgets"
			fake := clocktest.New(time.Time{})
			stopper, waits, rechecked := stopProbe(s, fake)
			release, sent := holdStopSend(t, stopper, repo, nil)
			stopped := setStopAside(t, stopper, repo, model.Actor{Kind: "user", ID: "octo"}, "main is red")
			if got := stopWaits(t, stopped, waits); got != 1 {
				t.Fatalf("the stop read %d sends, want 1", got)
			}
			requirePending(t, stopped, rechecked, 1)
			if _, err := pool.Exec(t.Context(), `update merge_bot_operator_stop_fences set discarded_sends = discarded_sends + 1 where repo = $1`, repo); err != nil {
				t.Fatal(err)
			}
			notifyStopSend(t, pool, repo)
			requirePending(t, stopped, rechecked, 1)
			notifyStopSend(t, pool, repo)
			requirePending(t, stopped, rechecked, 1)
			pending := 0
			if returns {
				release()
				if err := testwait.Receive(t, "the live send to settle", sent); err != nil {
					t.Fatal(err)
				}
			} else {
				pending = 1
				fake.Advance(time.Minute)
				notifyStopSend(t, pool, repo)
				requirePending(t, stopped, rechecked, 1)
				fake.Advance(5 * time.Second)
			}
			failure := unconfirmedStop(t, testwait.Receive(t, "the stop to report the removal", stopped))
			if !failure.Removed || failure.Pending != pending || failure.Unanswered != 0 || failure.Gone != 0 || failure.Unread || failure.Ended {
				t.Fatalf("the stop reported %+v, want the removal and %d pending sends", failure, pending)
			}
			if left := sendRecords(t, pool, repo); left != pending {
				t.Fatalf("%d records remain, want %d", left, pending)
			}
		})
	}
}

// TestAStopReportsAnUnansweredSend fails if expiry of either the sender's context or an
// earlier transport deadline is taken as settlement, or if the stop waits for its own deadline.
func TestAStopReportsAnUnansweredSend(t *testing.T) {
	t.Parallel()
	for _, child := range []bool{false, true} {
		name := "sender_deadline"
		if child {
			name = "transport_deadline"
		}
		t.Run(name, func(t *testing.T) {
			s, pool := openStore(t)
			const repo = "acme/widgets"
			fake := clocktest.New(time.Time{})
			stopper, waits, rechecked := stopProbe(s, fake)
			entered, sent := make(chan struct{}), make(chan error, 1)
			var senderErr error
			go func() {
				_, err := stopper.SendUnlessStopped(t.Context(), repo, func(ctx context.Context) error {
					if err := sendgate.Check(ctx); err != nil {
						close(entered)
						return err
					}
					transport := ctx
					if child {
						var cancel context.CancelFunc
						transport, cancel = fake.WithTimeout(ctx, time.Second)
						defer cancel()
					}
					close(entered)
					<-transport.Done()
					senderErr = ctx.Err()
					return transport.Err()
				})
				sent <- err
			}()
			testwait.Receive(t, "the send to begin", entered)
			stopped := setStopAside(t, stopper, repo, model.Actor{Kind: "user", ID: "octo"}, "main is red")
			if got := stopWaits(t, stopped, waits); got != 1 {
				t.Fatalf("the stop read %d sends, want 1", got)
			}
			requirePending(t, stopped, rechecked, 1)
			if child {
				fake.Advance(time.Second)
			} else {
				fake.Advance(time.Minute)
			}
			if err := testwait.Receive(t, "the send's deadline to end it", sent); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("the send returned %v, want deadline exceeded", err)
			}
			if child && senderErr != nil {
				t.Fatalf("the transport's deadline ended the sender's own context: %v", senderErr)
			}
			failure := unconfirmedStop(t, testwait.Receive(t, "the stop to report the unanswered send", stopped))
			if failure.Unanswered != 1 || failure.Pending != 0 || failure.Gone != 0 || failure.Unread {
				t.Fatalf("the stop reported %+v, want one unanswered send", failure)
			}
			if left := sendRecords(t, pool, repo); left != 0 {
				t.Fatalf("%d records remain, want the reported record removed", left)
			}
			requireRemoved(t, s, repo, 1, 0)
		})
	}
}

// TestASendThatEndsBeforeItsCheckKeepsNoRecord lets the time of a send run out before the send runs
// the stop's check, as a guard or a journal mark that waits past the deadline leaves it. The control
// send runs the check first and then meets the same deadline.
//
// Fails where the store keeps the record of a send whose check never allowed an attempt as
// unanswered, which a later stop reports as a send that may have reached GitHub.
func TestASendThatEndsBeforeItsCheckKeepsNoRecord(t *testing.T) {
	t.Parallel()
	for _, checked := range []bool{false, true} {
		name := "ends_before_the_check"
		if checked {
			name = "control_ends_after_the_check_allowed_it"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, pool := openStore(t)
			const repo = "acme/widgets"
			fake := clocktest.New(time.Time{})
			sender := s.WithOperatorStopSendsForTest(mergebotstore.OperatorStopSendsForTest{Clock: fake})
			entered, sent := make(chan struct{}), make(chan error, 1)
			go func() {
				_, err := sender.SendUnlessStopped(t.Context(), repo, func(ctx context.Context) error {
					if checked {
						if err := sendgate.Check(ctx); err != nil {
							close(entered)
							return err
						}
					}
					close(entered)
					<-ctx.Done()
					return ctx.Err()
				})
				sent <- err
			}()
			testwait.Receive(t, "the send to begin", entered)
			fake.Advance(time.Minute)
			if err := testwait.Receive(t, "the send's deadline to end it", sent); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("the send returned %v, want deadline exceeded", err)
			}
			var unanswered int
			if err := pool.QueryRow(t.Context(), `select count(*) from merge_bot_operator_stop_sends where repo = $1 and unanswered`, repo).Scan(&unanswered); err != nil {
				t.Fatal(err)
			}
			want := 0
			if checked {
				want = 1
			}
			if left := sendRecords(t, pool, repo); left != want || unanswered != want {
				t.Fatalf("%d records remain, %d of them unanswered; want %d of each", left, unanswered, want)
			}
		})
	}
}

// TestASendThatReturnsAnAnswerAfterItsBoundKeepsNoRecord lets a send that the stop's check allowed
// return after its time ran out with an answer that settles it: GitHub's success, GitHub's refusal
// of the merge (*mergebot.MergeRefusal), or the writer's word that the call never reached GitHub
// (*mergebot.MergeNotSent). The control send returns the deadline instead.
//
// Fails where the store keeps the record of a send that returned such an answer as unanswered,
// which a later stop reports as a send that may have reached GitHub and answers 503.
func TestASendThatReturnsAnAnswerAfterItsBoundKeepsNoRecord(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		answer error
	}{
		{"returns_an_answer", nil},
		{"returns_a_refusal", &mergebot.MergeRefusal{Reason: "405 Method Not Allowed: Pull Request is not mergeable"}},
		{"returns_not_sent", &mergebot.MergeNotSent{Reason: "the proxy did not forward the request"}},
		{"control_returns_the_deadline", context.DeadlineExceeded},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s, pool := openStore(t)
			const repo = "acme/widgets"
			fake := clocktest.New(time.Time{})
			sender := s.WithOperatorStopSendsForTest(mergebotstore.OperatorStopSendsForTest{Clock: fake})
			entered, sent := make(chan struct{}), make(chan error, 1)
			go func() {
				_, err := sender.SendUnlessStopped(t.Context(), repo, func(ctx context.Context) error {
					if err := sendgate.Check(ctx); err != nil {
						close(entered)
						return err
					}
					close(entered)
					<-ctx.Done()
					if row.answer == context.DeadlineExceeded {
						return ctx.Err()
					}
					return row.answer
				})
				sent <- err
			}()
			testwait.Receive(t, "the send to begin", entered)
			fake.Advance(time.Minute)
			err := testwait.Receive(t, "the send to return after its deadline", sent)
			want := 0
			if row.answer == context.DeadlineExceeded {
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("the send returned %v, want deadline exceeded", err)
				}
				want = 1
			} else if err != row.answer {
				t.Fatalf("the send returned %v, want its answer %v", err, row.answer)
			}
			var unanswered int
			if err := pool.QueryRow(t.Context(), `select count(*) from merge_bot_operator_stop_sends where repo = $1 and unanswered`, repo).Scan(&unanswered); err != nil {
				t.Fatal(err)
			}
			if left := sendRecords(t, pool, repo); left != want || unanswered != want {
				t.Fatalf("%d records remain, %d of them unanswered; want %d of each", left, unanswered, want)
			}
		})
	}
}

// TestAnotherStopsCleanupIsNotProof fails if one stop takes the removal of a record reported
// unanswered by a concurrent stop as proof that the sender returned in time.
func TestAnotherStopsCleanupIsNotProof(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	const repo = "acme/widgets"
	operator := model.Actor{Kind: "user", ID: "octo"}
	fake := clocktest.New(time.Time{})
	stopper, waits, rechecked := stopProbe(s, fake)
	release, sent := holdStopSend(t, stopper, repo, context.DeadlineExceeded)
	first := setStopAside(t, stopper, repo, operator, "first reason")
	if got := stopWaits(t, first, waits); got != 1 {
		t.Fatalf("the first stop read %d sends, want 1", got)
	}
	requirePending(t, first, rechecked, 1)
	captured, held := make(chan int, 1), make(chan struct{})
	allowRead := sync.OnceFunc(func() { close(held) })
	secondStopper := s.WithOperatorStopSendsForTest(mergebotstore.OperatorStopSendsForTest{Clock: fake, Waits: func(_ []string, sends int) {
		captured <- sends
		<-held
	}})
	second := setStopAside(t, secondStopper, repo, operator, "second reason")
	t.Cleanup(allowRead)
	if got := stopWaits(t, second, captured); got != 1 {
		t.Fatalf("the second stop read %d sends, want 1", got)
	}
	fake.Advance(time.Minute)
	release()
	if err := testwait.Receive(t, "the send to return after its deadline", sent); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the send returned %v, want deadline exceeded", err)
	}
	firstFailure := unconfirmedStop(t, testwait.Receive(t, "the first stop to report the unanswered send", first))
	if firstFailure.Unanswered != 1 || sendRecords(t, pool, repo) != 0 {
		t.Fatalf("first stop reported %+v, want one unanswered record removed", firstFailure)
	}
	allowRead()
	unconfirmedStop(t, testwait.Receive(t, "the second stop to report its lack of proof", second))
}

// TestARepeatStopStillWaitsForItsSends fails if a no-op change skips confirmation or
// increments last_change.
func TestARepeatStopStillWaitsForItsSends(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	const repo = "acme/widgets"
	operator := model.Actor{Kind: "user", ID: "octo"}
	stopper, waits, rechecked := stopProbe(s, clocktest.New(time.Time{}))
	release, sent := holdStopSend(t, stopper, repo, nil)
	first := setStopAside(t, stopper, repo, operator, "initial reason")
	if got := stopWaits(t, first, waits); got != 1 {
		t.Fatalf("the first stop read %d sends, want 1", got)
	}
	requirePending(t, first, rechecked, 1)
	repeat := setStopAside(t, stopper, repo, operator, "repeat reason")
	if got := stopWaits(t, repeat, waits); got != 1 {
		t.Fatalf("the repeat read %d sends, want 1", got)
	}
	requirePending(t, repeat, rechecked, 1)
	var changes int
	if err := pool.QueryRow(t.Context(), `select changes from merge_bot_operator_stop_fences where repo = $1`, repo).Scan(&changes); err != nil || changes != 1 {
		t.Fatalf("the fence counted %d changes, error=%v, want 1", changes, err)
	}
	release()
	if err := testwait.Receive(t, "the send to settle", sent); err != nil {
		t.Fatal(err)
	}
	for _, answer := range []<-chan error{first, repeat} {
		if err := testwait.Receive(t, "the stop to confirm", answer); err != nil {
			t.Fatal(err)
		}
	}
}

// TestAStopRequiresEveryBuildToRegisterItsProtocol fails if a process without the stop
// protocol can coexist with a confirmed stop, or a higher protocol is refused.
func TestAStopRequiresEveryBuildToRegisterItsProtocol(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	var instance string
	if err := pool.QueryRow(t.Context(), `insert into server_processes (instance, commit, owner_lock_protocol, legion_state_intake)
		values (gen_random_uuid(), 'older', $1, 1) returning instance::text`, store.OwnerLockProtocol).Scan(&instance); err != nil {
		t.Fatal(err)
	}
	const repo = "acme/widgets"
	operator := model.Actor{Kind: "user", ID: "octo"}
	stopper, _, _ := stopProbe(s, clocktest.New(time.Time{}))
	stopped := setStopAside(t, stopper, repo, operator, "initial reason")
	failure := unconfirmedStop(t, testwait.Receive(t, "the stop to report the earlier build", stopped))
	if failure.EarlierBuilds != 1 || failure.Unread || !slices.Equal(failure.Changed, []bool{true}) {
		t.Fatalf("the stop reported %+v, want one earlier build and a saved change", failure)
	}
	if _, err := pool.Exec(t.Context(), `insert into server_process_merge_bot_stop_protocols (instance, stop_protocol) values ($1, 2)`, instance); err != nil {
		t.Fatal(err)
	}
	repeat := setStopAside(t, stopper, repo, operator, "repeat reason")
	if err := testwait.Receive(t, "the same stop to confirm after the process registers the protocol", repeat); err != nil {
		t.Fatal(err)
	}
}

// TestAStopCountsAnEarlierBuildThatLeavesTheRegistryDuringItsWait registers a process of an
// earlier build, which neither records its sends nor reads the stop, when the stop commits, and
// removes it from the registry right after the commit, before the stop's last read of the
// registry. The stop answers 503 with that earlier build. The control runs the same stop with no
// earlier build and confirms.
//
// Fails where the stop reads the builds of the registered processes only at its last read, so an
// earlier build that left during the wait, whose unrecorded call can still be out, leaves a 200.
func TestAStopCountsAnEarlierBuildThatLeavesTheRegistryDuringItsWait(t *testing.T) {
	t.Parallel()
	for _, earlier := range []bool{true, false} {
		name := "an_earlier_build_leaves"
		if !earlier {
			name = "control_with_no_earlier_build"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, pool := openStore(t)
			var instance string
			if earlier {
				if err := pool.QueryRow(t.Context(), `insert into server_processes (instance, commit, owner_lock_protocol, legion_state_intake)
					values (gen_random_uuid(), 'older', $1, 1) returning instance::text`, store.OwnerLockProtocol).Scan(&instance); err != nil {
					t.Fatal(err)
				}
			}
			left := make(chan error, 1)
			stopper := s.WithOperatorStopSendsForTest(mergebotstore.OperatorStopSendsForTest{
				Clock: clocktest.New(time.Time{}),
				Committed: func([]string) {
					if !earlier {
						left <- nil
						return
					}
					_, err := pool.Exec(context.WithoutCancel(t.Context()), `delete from server_processes where instance = $1::uuid`, instance)
					left <- err
				},
			})
			stopped := setStopAside(t, stopper, "acme/widgets", model.Actor{Kind: "user", ID: "octo"}, "a bad change landed")
			if err := testwait.Receive(t, "the earlier build to leave the registry after the commit", left); err != nil {
				t.Fatal(err)
			}
			err := testwait.Receive(t, "the stop to answer", stopped)
			if !earlier {
				if err != nil {
					t.Fatalf("with no earlier build the stop answered %v, want it confirmed", err)
				}
				return
			}
			if failure := unconfirmedStop(t, err); failure.EarlierBuilds != 1 || failure.Unread || !slices.Equal(failure.Changed, []bool{true}) {
				t.Fatalf("the stop reported %+v, want the earlier build registered at its commit and a saved change", failure)
			}
		})
	}
}

// TestOperatorStopChangesWakeTheBot fails if a stop or resume misses its wake, or if a
// repeat that changes nothing wakes the bot.
func TestOperatorStopChangesWakeTheBot(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	ctx := testwait.Context(t)
	listener, err := pool.Listener(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close(ctx) }()
	if _, err := listener.Exec(ctx, `listen dispatch_merge_bot_operator_stops`); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct{ stop, changed bool }{{true, true}, {true, false}, {false, true}, {false, false}} {
		if _, changed, err := s.SetOperatorStop(ctx, "acme/widgets", model.Actor{Kind: "user", ID: "octo"}, "main changed", step.stop); err != nil || changed != step.changed {
			t.Fatalf("stopped=%t changed=%t error=%v, want changed=%t", step.stop, changed, err, step.changed)
		}
		if _, err := pool.Exec(ctx, `select pg_notify('dispatch_merge_bot_operator_stops', 'marker')`); err != nil {
			t.Fatal(err)
		}
		n, err := listener.WaitForNotification(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if woke := n.Payload != "marker"; woke != step.changed {
			t.Fatalf("stopped=%t, received wake=%t, want %t", step.stop, woke, step.changed)
		}
		if step.changed {
			n, err = listener.WaitForNotification(ctx)
			if err != nil || n.Payload != "marker" {
				t.Fatalf("after the change received %v, error=%v, want marker", n, err)
			}
		}
	}
}

// TestARecordedSendHasABoundedDeadline fails if SendUnlessStopped hands a send a context
// with no deadline or more than one minute remaining.
func TestARecordedSendHasABoundedDeadline(t *testing.T) {
	t.Parallel()
	s, _ := openStore(t)
	called := false
	_, err := s.SendUnlessStopped(t.Context(), "acme/widgets", func(ctx context.Context) error {
		called = true
		now := time.Now()
		deadline, ok := ctx.Deadline()
		if !ok || !deadline.After(now) || deadline.After(now.Add(time.Minute)) {
			t.Fatalf("the send's deadline = %v (present=%t) at %v", deadline, ok, now)
		}
		return nil
	})
	if err != nil || !called {
		t.Fatalf("send called=%t, error=%v", called, err)
	}
}

func stopProbe(s *mergebotstore.Store, fake *clocktest.Fake) (*mergebotstore.Store, <-chan int, <-chan int) {
	waits, rechecked := make(chan int, 16), make(chan int, 16)
	return s.WithOperatorStopSendsForTest(mergebotstore.OperatorStopSendsForTest{
		Clock: fake, Waits: func(_ []string, sends int) { waits <- sends },
		Rechecked: func(pending int) { rechecked <- pending },
	}), waits, rechecked
}

func holdStopSend(t *testing.T, s *mergebotstore.Store, repo string, answer error) (func(), <-chan error) {
	t.Helper()
	entered, held, sent := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	release := sync.OnceFunc(func() { close(held) })
	t.Cleanup(release)
	go func() {
		_, err := s.SendUnlessStopped(t.Context(), repo, func(ctx context.Context) error {
			checked := sendgate.Check(ctx)
			close(entered)
			if checked != nil {
				return checked
			}
			<-held
			return answer
		})
		sent <- err
	}()
	testwait.Receive(t, "a send in "+repo+" to begin", entered)
	return release, sent
}

func requirePending(t *testing.T, stopped <-chan error, rechecked <-chan int, want int) {
	t.Helper()
	got := testwait.UntilBeforeAnswer(t, "the records to be classified", "SetOperatorStop", stopped, func() (int, bool) {
		select {
		case count := <-rechecked:
			return count, true
		default:
			return 0, false
		}
	})
	if got != want {
		t.Fatalf("the stop found %d pending sends, want %d", got, want)
	}
	select {
	case err := <-stopped:
		t.Fatalf("the stop answered with %d sends still pending: %v", want, err)
	default:
	}
}

func notifyStopSend(t *testing.T, pool *store.Pool, repo string) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `select pg_notify($1, $2)`, mergebotstore.OperatorStopSendsChannel, repo); err != nil {
		t.Fatal(err)
	}
}

func unconfirmedStop(t *testing.T, err error) *mergebotstore.OperatorStopsUnconfirmed {
	t.Helper()
	var failure *mergebotstore.OperatorStopsUnconfirmed
	if !errors.As(err, &failure) {
		t.Fatalf("the stop answered %v, want an unconfirmed stop", err)
	}
	return failure
}

func setStopAside(t *testing.T, s *mergebotstore.Store, repo string, by model.Actor, reason string) <-chan error {
	t.Helper()
	stopped, done := make(chan error, 1), make(chan struct{})
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the stop set aside to end", done)
	})
	go func() {
		defer close(done)
		_, _, err := s.SetOperatorStop(ctx, repo, by, reason, true)
		stopped <- err
	}()
	return stopped
}

func stopWaits(t *testing.T, stopped <-chan error, waits <-chan int) int {
	t.Helper()
	return testwait.UntilBeforeAnswer(t, "the stop to begin waiting out the sends that it read", "SetOperatorStop", stopped, func() (int, bool) {
		select {
		case sends := <-waits:
			return sends, true
		default:
			return 0, false
		}
	})
}

func sendRecords(t *testing.T, pool *store.Pool, repo string) int {
	t.Helper()
	var records int
	if err := pool.QueryRow(t.Context(), `select count(*) from merge_bot_operator_stop_sends where repo = $1`, repo).Scan(&records); err != nil {
		t.Fatal(err)
	}
	return records
}

// TestTheLastChangeIsTheStateWhateverTheClockSaid stops and resumes a repository twice, and then
// moves the times of its first stop and resume later than the second's, as a clock that went back
// leaves them. The second resume is the state. A third stop, at a time before all of them, is the
// state after it.
//
// Fails where the state is the row of the latest time rather than that of the last change.
func TestTheLastChangeIsTheStateWhateverTheClockSaid(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	const repo = "acme/skewed"
	octo := model.Actor{Kind: "user", ID: "octo"}
	for _, change := range []struct {
		stopped bool
		reason  string
	}{{true, "first stop"}, {false, "first resume"}, {true, "second stop"}, {false, "second resume"}} {
		if _, changed, err := s.SetOperatorStop(t.Context(), repo, octo, change.reason, change.stopped); err != nil || !changed {
			t.Fatalf("%s: changed=%t error=%v", change.reason, changed, err)
		}
	}
	if _, err := pool.Exec(t.Context(), `update merge_bot_operator_stops set stopped_at = stopped_at + interval '2 hours',
		cleared_at = cleared_at + interval '2 hours' where repo = $1 and reason = 'first stop'`, repo); err != nil {
		t.Fatal(err)
	}
	if stop, err := s.OperatorStop(t.Context(), repo); err != nil || stop.Stopped || stop.Reason != "second resume" {
		t.Fatalf("the state of %s = %+v error=%v, want the second resume", repo, stop, err)
	}
	if _, _, err := s.SetOperatorStop(t.Context(), repo, octo, "third stop", true); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `update merge_bot_operator_stops set stopped_at = stopped_at - interval '1 day'
		where repo = $1 and reason = 'third stop'`, repo); err != nil {
		t.Fatal(err)
	}
	if stop, err := s.OperatorStop(t.Context(), repo); err != nil || !stop.Stopped || stop.Reason != "third stop" {
		t.Fatalf("the state of %s = %+v error=%v, want the third stop", repo, stop, err)
	}
}

// TestTwoChangesOfTheSameRepositoriesTakeTheirTurns holds the fence of acme/a while a resume of
// acme/a and acme/b queues behind it, and then a stop of the two, named in the other order. While
// both wait, neither holds the fence of acme/b: a third transaction takes it with no wait. Once the
// fence of acme/a is let go, one change runs whole before the other: both answer, and the two
// repositories end in one state.
//
// Fails where a change takes its repositories' fences in the order that it names them, so that the
// stop holds the fence of acme/b while it waits for acme/a, and the two changes deadlock.
func TestTwoChangesOfTheSameRepositoriesTakeTheirTurns(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	const a, b = "acme/a", "acme/b"
	octo := model.Actor{Kind: "user", ID: "octo"}
	if _, _, err := s.SetOperatorStops(t.Context(), octo, []mergebotstore.OperatorStopChange{{Repo: a, Stopped: true, Reason: "before"}, {Repo: b, Stopped: true, Reason: "before"}}); err != nil {
		t.Fatal(err)
	}
	holder, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.WithoutCancel(t.Context())) }()
	if _, err := holder.Exec(t.Context(), `select from merge_bot_operator_stop_fences where repo = $1 for update`, a); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 2)
	change := func(stopped bool, reason string, repos ...string) {
		changes := make([]mergebotstore.OperatorStopChange, 0, len(repos))
		for _, repo := range repos {
			changes = append(changes, mergebotstore.OperatorStopChange{Repo: repo, Stopped: stopped, Reason: reason})
		}
		go func() {
			_, _, err := s.SetOperatorStops(context.WithoutCancel(t.Context()), octo, changes)
			done <- err
		}()
	}
	change(false, "resume", a, b)
	storetest.WaitForLockWaiters(t, holder, 1)
	change(true, "again", b, a)
	storetest.WaitForLockWaiters(t, holder, 2)
	third, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := third.Exec(t.Context(), `select from merge_bot_operator_stop_fences where repo = $1 for update nowait`, b); err != nil {
		t.Fatalf("while both changes wait for the fence of %s, a third transaction could not take the fence of %s: %v", a, b, err)
	}
	if err := third.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := testwait.Receive(t, "a change to answer once the fence was let go", done); err != nil {
			t.Fatalf("a change failed: %v", err)
		}
	}
	stops, err := s.OperatorStops(t.Context(), []string{a, b})
	if err != nil || stops[0].Stopped != stops[1].Stopped || stops[0].Reason != stops[1].Reason {
		t.Fatalf("after both changes the stops are %+v, error=%v; want the two repositories in one state", stops, err)
	}
}

// TestOperatorStopsChangeTogetherAndPageNewestFirst writes the stops of two repositories in one
// change, with a repeat beside them, and pages the record one stop at a time: newest first, each
// record once, the total read with each page, and limit 0 answering the total with no record.
func TestOperatorStopsChangeTogetherAndPageNewestFirst(t *testing.T) {
	t.Parallel()
	s, _ := openStore(t)
	const repo, other = "acme/widgets", "acme/gadgets"
	octo := model.Actor{Kind: "user", ID: "octo"}
	if _, _, err := s.SetOperatorStop(t.Context(), repo, octo, "first", true); err != nil {
		t.Fatal(err)
	}
	stops, changed, err := s.SetOperatorStops(t.Context(), octo, []mergebotstore.OperatorStopChange{
		{Repo: repo, Stopped: true, Reason: "again"}, {Repo: other, Stopped: true, Reason: "gadgets"},
	})
	if err != nil || !slices.Equal(changed, []bool{false, true}) || len(stops) != 2 || stops[0].Reason != "first" || stops[1].Reason != "gadgets" {
		t.Fatalf("the change of both = %+v changed=%v error=%v, want the first stop kept and gadgets stopped", stops, changed, err)
	}
	if _, _, err := s.SetOperatorStops(t.Context(), octo, []mergebotstore.OperatorStopChange{
		{Repo: other, Stopped: false, Reason: "green"}, {Repo: repo, Stopped: false, Reason: "green"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.SetOperatorStop(t.Context(), repo, octo, "third", true); err != nil {
		t.Fatal(err)
	}
	var reasons []string
	var after *mergebotstore.OperatorStopPlace
	for range 4 {
		records, total, err := s.OperatorStopRecords(t.Context(), "", after, 1)
		if err != nil || total != 3 {
			t.Fatalf("page after %+v = %+v total=%d error=%v, want a total of 3", after, records, total, err)
		}
		if len(records) == 0 {
			break
		}
		reasons = append(reasons, records[0].Reason)
		after = &mergebotstore.OperatorStopPlace{StoppedAt: records[0].StoppedAt, ID: records[0].ID}
	}
	if !slices.Equal(reasons, []string{"third", "gadgets", "first"}) {
		t.Fatalf("the pages read %q, want third, gadgets, first", reasons)
	}
	records, total, err := s.OperatorStopRecords(t.Context(), repo, nil, 10)
	if err != nil || total != 2 || len(records) != 2 || records[1].ClearedReason == nil || *records[1].ClearedReason != "green" || records[0].ClearedBy != nil {
		t.Fatalf("the record of %s = %+v total=%d error=%v, want the cleared first stop after the standing third", repo, records, total, err)
	}
	if records, total, err := s.OperatorStopRecords(t.Context(), other, nil, 0); err != nil || total != 1 || len(records) != 0 {
		t.Fatalf("limit 0 = %+v total=%d error=%v, want the total 1 alone", records, total, err)
	}
}

func sameStop(a, b mergebot.OperatorStop) bool {
	return a.Repo == b.Repo && a.Stopped == b.Stopped && a.By == b.By && a.Reason == b.Reason && a.At.Equal(b.At)
}

// TestAStopTakesARemovalAfterItsCommitAsNoProof holds a stop between its commit and its first read
// while another stop reports and removes an unanswered send record of the same repository. The held
// stop then reads no record.
//
// Fails where the held stop takes its count of removals after its commit rather than inside its
// transaction, and so confirms although a send that may reach GitHub stood at its commit.
func TestAStopTakesARemovalAfterItsCommitAsNoProof(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	const repo = "acme/widgets"
	operator := model.Actor{Kind: "user", ID: "octo"}
	fake := clocktest.New(time.Time{})
	reporter, waits, rechecked := stopProbe(s, fake)
	release, sent := holdStopSend(t, reporter, repo, context.DeadlineExceeded)
	reported := setStopAside(t, reporter, repo, operator, "first reason")
	if got := stopWaits(t, reported, waits); got != 1 {
		t.Fatalf("the reporting stop read %d sends, want 1", got)
	}
	requirePending(t, reported, rechecked, 1)
	committed, held := make(chan struct{}, 1), make(chan struct{})
	allowRead := sync.OnceFunc(func() { close(held) })
	late := s.WithOperatorStopSendsForTest(mergebotstore.OperatorStopSendsForTest{Clock: clocktest.New(time.Time{}), Committed: func([]string) {
		committed <- struct{}{}
		<-held
	}})
	stopped := setStopAside(t, late, repo, operator, "second reason")
	t.Cleanup(allowRead)
	testwait.UntilBeforeAnswer(t, "the second stop to commit", "SetOperatorStop", stopped, func() (struct{}, bool) {
		select {
		case <-committed:
			return struct{}{}, true
		default:
			return struct{}{}, false
		}
	})
	fake.Advance(time.Minute)
	release()
	if err := testwait.Receive(t, "the send to return after its deadline", sent); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the send returned %v, want deadline exceeded", err)
	}
	if failure := unconfirmedStop(t, testwait.Receive(t, "the first stop to report the unanswered send", reported)); failure.Unanswered != 1 || sendRecords(t, pool, repo) != 0 {
		t.Fatalf("the first stop reported %+v, want one unanswered record removed", failure)
	}
	allowRead()
	failure := unconfirmedStop(t, testwait.Receive(t, "the second stop to answer", stopped))
	if !failure.Removed || failure.Unanswered != 0 || failure.Pending != 0 {
		t.Fatalf("the second stop reported %+v, want the removal after its commit reported", failure)
	}
}

// TestAStopTakesARemovalAfterItsLastReadAsNoProof lets the one send of a stop settle, and counts a
// removal on the repository's fence after the stop's last read of its send records and before its
// answer, as another stop that removes records at that moment leaves it.
//
// Fails where the stop checks for removals only at its reads of the send records, and so confirms
// although another stop removed records of the repository during its confirmation.
func TestAStopTakesARemovalAfterItsLastReadAsNoProof(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	const repo = "acme/widgets"
	waits, removed := make(chan int, 16), make(chan error, 1)
	stopper := s.WithOperatorStopSendsForTest(mergebotstore.OperatorStopSendsForTest{
		Clock: clocktest.New(time.Time{}), Waits: func(_ []string, sends int) { waits <- sends },
		Rechecked: func(pending int) {
			if pending == 0 {
				_, err := pool.Exec(t.Context(), `update merge_bot_operator_stop_fences set discarded_sends = discarded_sends + 1 where repo = $1`, repo)
				removed <- err
			}
		},
	})
	release, sent := holdStopSend(t, stopper, repo, nil)
	stopped := setStopAside(t, stopper, repo, model.Actor{Kind: "user", ID: "octo"}, "main is red")
	if got := stopWaits(t, stopped, waits); got != 1 {
		t.Fatalf("the stop read %d sends, want 1", got)
	}
	release()
	if err := testwait.Receive(t, "the send to settle", sent); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the removal after the stop's last read", removed); err != nil {
		t.Fatal(err)
	}
	failure := unconfirmedStop(t, testwait.Receive(t, "the stop to answer", stopped))
	if !failure.Removed || failure.Pending != 0 || failure.Unanswered != 0 || failure.Gone != 0 || failure.Unread || failure.Ended {
		t.Fatalf("the stop reported %+v, want the removal after its last read reported", failure)
	}
}

// TestASendOfAProcessOutsideTheRegistryRecordsAndSendsNothing sends from a process instance that the
// registry does not hold, and then from one that it holds.
//
// Fails where a send records an instance outside the registry, which a stop reports as gone at once
// while the send goes on.
func TestASendOfAProcessOutsideTheRegistryRecordsAndSendsNothing(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	const repo = "acme/widgets"
	var registered, outside string
	if err := pool.QueryRow(t.Context(), `insert into server_processes (instance, commit, owner_lock_protocol, legion_state_intake)
		values (gen_random_uuid(), 'sender', $1, 1) returning instance::text, gen_random_uuid()::text`, store.OwnerLockProtocol).Scan(&registered, &outside); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name, instance string
		sends          bool
	}{
		{"outside the registry", outside, false},
		{"in the registry", registered, true},
	} {
		ran := false
		_, err := s.WithProcess(row.instance).SendUnlessStopped(t.Context(), repo, func(context.Context) error {
			ran = true
			return nil
		})
		if left := sendRecords(t, pool, repo); ran != row.sends || (err == nil) != row.sends || left != 0 {
			t.Fatalf("a send %s ran %t and answered %v, leaving %d records; want it to run: %t", row.name, ran, err, left, row.sends)
		}
	}
}

// TestASendRecordsTheInstanceItsProcessHoldsWhenItSends sends from one store before its process
// registers and after. Before, the store records nothing and sends nothing; after, it records the
// send under the instance that its process holds at that send.
//
// Fails where the store reads its process instance once, rather than at each send, or where a store
// with no process records a send that no stop could ever report as gone.
func TestASendRecordsTheInstanceItsProcessHoldsWhenItSends(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	const repo = "acme/widgets"
	registered := processestest.RegisterProcess(t, pool, processes.MergeBotStopProtocol)
	var instance string
	sender := s.WithProcessOf(nil, func() string { return instance })
	for _, want := range []string{"", registered} {
		instance = want
		var recorded *string
		var ran bool
		_, err := sender.SendUnlessStopped(t.Context(), repo, func(ctx context.Context) error {
			ran = true
			return pool.QueryRow(ctx, `select instance::text from merge_bot_operator_stop_sends where repo = $1`, repo).Scan(&recorded)
		})
		if want == "" {
			if err == nil || ran || sendRecords(t, pool, repo) != 0 {
				t.Fatalf("a store with no process answered %v, ran the send: %t, and left %d records; want an error, no send and no record", err, ran, sendRecords(t, pool, repo))
			}
			continue
		}
		if err != nil || recorded == nil || *recorded != want {
			t.Fatalf("the send answered %v and recorded the instance %v, want %q", err, recorded, want)
		}
	}
}

// TestASettleThatFailsIsTriedAgainAfterAWait holds the row of a send record while its sender settles
// it, so the first delete runs out of its time, and frees the row once the sender waits to try again.
//
// Fails where a failed settle is not tried again, which leaves the record to hold every later stop
// until the process leaves the registry.
func TestASettleThatFailsIsTriedAgainAfterAWait(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	const repo = "acme/widgets"
	fake := clocktest.New(time.Time{})
	release, sent := holdStopSend(t, s.WithOperatorStopSendsForTest(mergebotstore.OperatorStopSendsForTest{Clock: fake}), repo, nil)
	holder, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.WithoutCancel(t.Context())) }()
	if _, err := holder.Exec(t.Context(), `select from merge_bot_operator_stop_sends where repo = $1 for update`, repo); err != nil {
		t.Fatal(err)
	}
	release()
	storetest.WaitForLockWaiters(t, holder, 1)
	fake.Advance(10 * time.Second)
	again := fake.Now().Add(time.Second)
	testwait.UntilBeforeAnswer(t, "the sender to wait before it settles again", "SendUnlessStopped", sent, func() (bool, bool) {
		return true, slices.Contains(fake.Armed(), again)
	})
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	fake.Advance(time.Second)
	if err := testwait.Receive(t, "the send to settle at its second try", sent); err != nil {
		t.Fatal(err)
	}
	if left := sendRecords(t, pool, repo); left != 0 {
		t.Fatalf("%d records remain, want the settled record deleted", left)
	}
}

func TestASettleTriesAgainOnlyWhereAnotherTryCanSucceed(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, code string
		again      bool
	}{
		{"a failure that another try repeats", "feature_not_supported", false},
		{"control: a failure that another try can pass", "serialization_failure", true},
		{"a transaction that ran past its timeout, which another try on a new session can pass", "25P04", true},
		{"a session that sat idle in its transaction past its timeout, which another try on a new session can pass", "25P03", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s, pool := openStore(t)
			const repo = "acme/widgets"
			fake := clocktest.New(time.Time{})
			if _, err := pool.Exec(t.Context(), `create function refuse_send_settle() returns trigger language plpgsql as $$
				begin raise exception 'the settle fails here' using errcode = '`+row.code+`'; end $$;
				create trigger refuse_send_settle before delete on merge_bot_operator_stop_sends
				for each row execute function refuse_send_settle()`); err != nil {
				t.Fatal(err)
			}
			sent := make(chan error, 1)
			go func() {
				_, err := s.WithOperatorStopSendsForTest(mergebotstore.OperatorStopSendsForTest{Clock: fake}).
					SendUnlessStopped(t.Context(), repo, func(context.Context) error { return nil })
				sent <- err
			}()
			if !row.again {
				if err := testwait.Receive(t, "the send to return once its settle failed in a way another try repeats", sent); err != nil {
					t.Fatal(err)
				}
				if left := sendRecords(t, pool, repo); left != 1 {
					t.Fatalf("%d records remain, want the record left for a stop to report", left)
				}
				return
			}
			again := fake.Now().Add(time.Second)
			testwait.UntilBeforeAnswer(t, "the sender to wait before it settles again", "SendUnlessStopped", sent, func() (bool, bool) {
				return true, slices.Contains(fake.Armed(), again)
			})
			if _, err := pool.Exec(t.Context(), `drop trigger refuse_send_settle on merge_bot_operator_stop_sends`); err != nil {
				t.Fatal(err)
			}
			fake.Advance(time.Second)
			if err := testwait.Receive(t, "the send to settle at its second try", sent); err != nil {
				t.Fatal(err)
			}
			if left := sendRecords(t, pool, repo); left != 0 {
				t.Fatalf("%d records remain, want the settled record deleted", left)
			}
		})
	}
}

func TestAClearOfAnUnsentMarkTriesAgainOnlyWhereAnotherTryCanSucceed(t *testing.T) {
	t.Parallel()
	for _, mark := range []struct {
		name   string
		posted bool
		set    func(*mergebotstore.Store, context.Context, int64, bool) error
		marked func(mergebot.MergeAction) bool
	}{
		{"direct", true, (*mergebotstore.Store).SetDirectMergePending, func(a mergebot.MergeAction) bool { return a.Layers[0].DirectPending }},
		{"stack", false, (*mergebotstore.Store).MarkStackCall, func(a mergebot.MergeAction) bool { return a.StackCall }},
	} {
		for _, row := range []struct {
			name, code string
			again      bool
		}{
			{"a failure that another try repeats", "feature_not_supported", false},
			{"control: a failure that another try can pass", "serialization_failure", true},
		} {
			t.Run(mark.name+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				s, p, g := passedStaging(t)
				id, err := s.IntendMerge(t.Context(), g.Repo, g.ID, g.Members[:1], "main-1")
				if err != nil {
					t.Fatal(err)
				}
				if mark.posted {
					if err := s.PostedSuccess(t.Context(), id); err != nil {
						t.Fatal(err)
					}
				}
				if err := mark.set(s, t.Context(), id, true); err != nil {
					t.Fatal(err)
				}
				if _, err := p.Exec(t.Context(), `create function refuse_mark_clear() returns trigger language plpgsql as $$
					begin raise exception 'the clear fails here' using errcode = '`+row.code+`'; end $$;
					create trigger refuse_mark_clear before update on merge_bot_merges
					for each row execute function refuse_mark_clear()`); err != nil {
					t.Fatal(err)
				}
				still := func(want bool) {
					t.Helper()
					rows, err := s.Merges(t.Context(), g.Repo, g.ID)
					if err != nil || len(rows) != 1 || mark.marked(rows[0]) != want {
						t.Fatalf("the journal holds %+v, %v; want the mark set %t", rows, err, want)
					}
				}
				fake := clocktest.New(time.Time{})
				cleared := make(chan error, 1)
				go func() {
					cleared <- mark.set(s.WithOperatorStopSendsForTest(mergebotstore.OperatorStopSendsForTest{Clock: fake}), t.Context(), id, false)
				}()
				if !row.again {
					if err := testwait.Receive(t, "the clear to answer a failure that another try repeats", cleared); err == nil {
						t.Fatal("the clear answered no error, want the trigger's failure")
					}
					still(true)
					return
				}
				again := fake.Now().Add(100 * time.Millisecond)
				testwait.UntilBeforeAnswer(t, "the clear to wait before it tries again", "the clear", cleared, func() (bool, bool) {
					return true, slices.Contains(fake.Armed(), again)
				})
				if _, err := p.Exec(t.Context(), `drop trigger refuse_mark_clear on merge_bot_merges`); err != nil {
					t.Fatal(err)
				}
				fake.Advance(100 * time.Millisecond)
				if err := testwait.Receive(t, "the clear to land at its second try", cleared); err != nil {
					t.Fatal(err)
				}
				still(false)
			})
		}
	}
}

func requireRemoved(t *testing.T, s *mergebotstore.Store, repo string, unanswered, gone int) {
	t.Helper()
	stop, err := s.OperatorStop(t.Context(), repo)
	if err != nil {
		t.Fatal(err)
	}
	records, _, err := s.OperatorStopRecords(t.Context(), repo, nil, 1)
	if err != nil || len(records) != 1 {
		t.Fatalf("read %d records of the stop of %s: %v", len(records), repo, err)
	}
	for _, removed := range []mergebot.OperatorStopRemoval{stop.Removed, records[0].Removed} {
		if removed.Unanswered != unanswered || removed.Gone != gone || removed.At.IsZero() {
			t.Fatalf("the stop of %s records the removal %+v, want %d unanswered and %d gone at a time", repo, removed, unanswered, gone)
		}
	}
}
