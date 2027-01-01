package mergebotstore_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAnOperatorStopStandsUntilResumedAndKeepsItsRecord stops, repeats, reads and resumes. A repeat
// of the state that stands, or a second operator's stop, changes and records nothing; a resume ends
// only the stop of its own repository; and each stop stays as the record of who stopped and resumed
// the landings, when and why.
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
}

// TestASendUnderTheStopFenceKeepsAStopWaitingUntilItReturns sets a stop while a send that
// SendUnlessStopped let through runs. The stop commits only once the send has returned, and the send's
// own error comes back. Under the stop that then stands, SendUnlessStopped runs no send.
//
// Fails where a send and a change of the stop do not take one repository's fence, so that a stop can
// commit while a send runs.
func TestASendUnderTheStopFenceKeepsAStopWaitingUntilItReturns(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	const repo = "acme/widgets"
	octo := model.Actor{Kind: "user", ID: "octo"}
	fenceWaits := func() int {
		var waits int
		if err := pool.QueryRow(t.Context(), `select count(*) from pg_stat_activity where datname = current_database()
			and wait_event_type = 'Lock' and query like '%merge_bot_operator_stop_fences%for update%'`).Scan(&waits); err != nil {
			t.Fatal(err)
		}
		return waits
	}
	errSent := errors.New("the send's own answer")
	stopped := make(chan error, 1)
	var committedFirst bool
	stop, err := s.SendUnlessStopped(t.Context(), repo, func(context.Context) error {
		go func() {
			_, _, err := s.SetOperatorStop(context.WithoutCancel(t.Context()), repo, octo, "main is red", true)
			stopped <- err
		}()
		committedFirst = testwait.Until(t, "the stop to wait for the send's fence, or to commit", func() (bool, bool) {
			select {
			case err := <-stopped:
				stopped <- err
				return true, true
			default:
			}
			return false, fenceWaits() > 0
		})
		return errSent
	})
	if committedFirst || !errors.Is(err, errSent) || stop.Stopped {
		t.Fatalf("the send answered %+v, %v, and the stop committed while it ran: %t; want no stop read, the send's error, and the stop waiting", stop, err, committedFirst)
	}
	if err := testwait.Receive(t, "the stop to commit once the send returned", stopped); err != nil {
		t.Fatalf("the stop set during the send failed: %v", err)
	}
	var ran bool
	stop, err = s.SendUnlessStopped(t.Context(), repo, func(context.Context) error {
		ran = true
		return nil
	})
	if err != nil || ran || !stop.Stopped || stop.Reason != "main is red" || stop.By != octo {
		t.Fatalf("under the stop SendUnlessStopped answered %+v, %v, and ran the send: %t; want the stop and no send", stop, err, ran)
	}
}

// TestTheStopThatStandsIsTheStateWhateverTheOrderOfItsTimes reads a repository whose cleared stop
// names a later time than the stop that stands, as two writers' clocks can. The stop that stands is
// the state.
//
// Fails where the state is the row of the latest time rather than the row that stands.
func TestTheStopThatStandsIsTheStateWhateverTheOrderOfItsTimes(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	const repo = "acme/skewed"
	if _, err := pool.Exec(t.Context(), `insert into merge_bot_operator_stops (repo, stopped_by, reason, stopped_at, cleared_by, cleared_at, cleared_reason)
		values ($1, '{"kind":"user","id":"octo"}', 'older', now() + interval '1 hour', '{"kind":"user","id":"octo"}', now() + interval '2 hours', 'cleared'),
			($1, '{"kind":"user","id":"hubot"}', 'standing', now(), null, null, null)`, repo); err != nil {
		t.Fatal(err)
	}
	if stop, err := s.OperatorStop(t.Context(), repo); err != nil || !stop.Stopped || stop.Reason != "standing" || stop.By.ID != "hubot" {
		t.Fatalf("the state of %s = %+v error=%v, want the stop that stands", repo, stop, err)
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
