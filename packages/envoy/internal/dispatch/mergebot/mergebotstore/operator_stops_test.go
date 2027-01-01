package mergebotstore_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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

// TestAStopSetWhileASendRunsAnswersOnlyOnceTheSendReturns sets a stop while a send that
// SendUnlessStopped let through runs. SetOperatorStop commits, reads the record of the send and
// begins to wait it out, and answers once the send has returned and deleted its record, well before
// the minute that the send could run. The send's own error comes back, and the send ran on a deadline
// a minute away at most. Under the stop that then stands, SendUnlessStopped runs no send, and no
// record of a send is left.
//
// Fails where SendUnlessStopped records no send before it reads the stop, where SetOperatorStop
// answers without waiting out the sends that it reads, or where it waits out a send that has returned.
func TestAStopSetWhileASendRunsAnswersOnlyOnceTheSendReturns(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	const repo = "acme/widgets"
	octo := model.Actor{Kind: "user", ID: "octo"}
	errSent := errors.New("the send's own answer")
	waits := make(chan int, 1)
	stopper := s.WithOperatorStopSendsForTest(mergebotstore.OperatorStopSendsForTest{Waits: func(_ []string, sends int) { waits <- sends }})
	var stopped <-chan error
	var sends int
	var deadline time.Time
	began := time.Now()
	stop, err := s.SendUnlessStopped(t.Context(), repo, func(ctx context.Context) error {
		deadline, _ = ctx.Deadline()
		stopped = setStopAside(t, stopper, repo, octo, "main is red")
		sends = stopWaits(t, stopped, waits)
		return errSent
	})
	returned := time.Now()
	if !errors.Is(err, errSent) || stop.Stopped || sends != 1 {
		t.Fatalf("the send answered %+v, %v, and the stop waited out %d sends; want no stop read, the send's error, and the stop waiting out the one send", stop, err, sends)
	}
	if deadline.Before(began) || deadline.After(returned.Add(time.Minute)) {
		t.Fatalf("the send ran on the deadline %v, want one a minute away at most", deadline)
	}
	if err := testwait.Receive(t, "the stop to answer once the send returned", stopped); err != nil {
		t.Fatalf("the stop set during the send failed: %v", err)
	}
	if waited := time.Since(began); waited >= time.Minute {
		t.Fatalf("the stop answered %v after the send began, want it to answer once the send returned, before the minute that the send could run", waited)
	}
	var ran bool
	stop, err = s.SendUnlessStopped(t.Context(), repo, func(context.Context) error {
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
	waits := make(chan int, 1)
	stopper := s.WithOperatorStopSendsForTest(mergebotstore.OperatorStopSendsForTest{Waits: func(_ []string, sends int) { waits <- sends }})
	var stopped <-chan error
	var sends int
	sender := s.WithOperatorStopSendsForTest(mergebotstore.OperatorStopSendsForTest{Recorded: func(string) {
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

// TestAStopWaitsOutTheRecordOfASendWhoseSenderIsGone leaves the record of a send that no sender
// deletes, as a sender that lost its process or its connection leaves it. The record holds no time.
// SetOperatorStop reads it, waits on its own clock for the limit of a send and the margin after it,
// and no less, then deletes the record and answers.
//
// Fails where a stop answers before the limit and the margin have passed, waits on a sender's
// connection or transaction, or leaves the record.
func TestAStopWaitsOutTheRecordOfASendWhoseSenderIsGone(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	const repo = "acme/widgets"
	const limit, margin = time.Second, 500 * time.Millisecond
	if _, err := pool.Exec(t.Context(), `insert into merge_bot_operator_stop_sends (repo) values ($1)`, repo); err != nil {
		t.Fatal(err)
	}
	waits := make(chan int, 1)
	stopper := s.WithOperatorStopSendsForTest(mergebotstore.OperatorStopSendsForTest{Limit: limit, Margin: margin,
		Waits: func(_ []string, sends int) { waits <- sends }})
	began := time.Now()
	stopped := setStopAside(t, stopper, repo, model.Actor{Kind: "user", ID: "octo"}, "main is red")
	if sends := stopWaits(t, stopped, waits); sends != 1 {
		t.Fatalf("the stop waits out %d sends, want the gone one", sends)
	}
	if err := testwait.Receive(t, "the stop to answer once the limit and the margin passed", stopped); err != nil {
		t.Fatalf("the stop failed: %v", err)
	}
	if waited := time.Since(began); waited < limit+margin {
		t.Fatalf("the stop answered %v after it began, want %v at least, the limit of a send and its margin", waited, limit+margin)
	}
	if left := sendRecords(t, pool, repo); left != 0 {
		t.Fatalf("%d records of sends are left after the stop answered, want the gone send's deleted", left)
	}
	var ran bool
	stop, err := s.SendUnlessStopped(t.Context(), repo, func(context.Context) error {
		ran = true
		return nil
	})
	if err != nil || ran || !stop.Stopped {
		t.Fatalf("under the stop SendUnlessStopped answered %+v, %v, and ran the send: %t; want the stop and no send", stop, err, ran)
	}
}

func setStopAside(t *testing.T, s *mergebotstore.Store, repo string, by model.Actor, reason string) <-chan error {
	t.Helper()
	stopped, done := make(chan error, 1), make(chan struct{})
	t.Cleanup(func() { testwait.Receive(t, "the stop set aside to end", done) })
	go func() {
		defer close(done)
		_, _, err := s.SetOperatorStop(t.Context(), repo, by, reason, true)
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
// acme/a and acme/b queues behind it, and then a stop of the two, named in the other order. Once the
// fence is let go, one change runs whole before the other: both answer, and the two repositories end
// in one state.
//
// Fails where a change takes its repositories' fences in the order that it names them, so that the two
// changes deadlock.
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
