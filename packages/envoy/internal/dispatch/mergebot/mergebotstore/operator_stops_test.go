package mergebotstore_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
