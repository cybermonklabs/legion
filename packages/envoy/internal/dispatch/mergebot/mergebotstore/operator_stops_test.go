package mergebotstore_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func sameStop(a, b mergebot.OperatorStop) bool {
	return a.Repo == b.Repo && a.By == b.By && a.Reason == b.Reason && a.StoppedAt.Equal(b.StoppedAt)
}

// TestAnOperatorStopStandsUntilClearedAndKeepsItsRecord sets, repeats, lists and clears stops. A
// repeat or a second operator's stop keeps the first one; a clear ends only the stop of its own
// repository, and a cleared stop stays as the record of who stopped and resumed the landings.
func TestAnOperatorStopStandsUntilClearedAndKeepsItsRecord(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	const repo, other = "acme/widgets", "acme/gadgets"
	if _, stands, err := s.OperatorStop(t.Context(), repo); err != nil || stands {
		t.Fatalf("before any stop: stands=%t error=%v", stands, err)
	}
	first, set, err := s.StopLandings(t.Context(), repo, "person:ops@example.com", "main is red")
	if err != nil || !set || first.Repo != repo || first.By != "person:ops@example.com" || first.Reason != "main is red" || first.StoppedAt.IsZero() {
		t.Fatalf("first stop = %+v set=%t error=%v", first, set, err)
	}
	again, set, err := s.StopLandings(t.Context(), repo, "person:other@example.com", "a second reason")
	if err != nil || set || !sameStop(again, first) {
		t.Fatalf("a second stop = %+v set=%t error=%v, want the first %+v kept", again, set, err, first)
	}
	if _, _, err := s.StopLandings(t.Context(), other, "person:ops@example.com", "a release rolls"); err != nil {
		t.Fatal(err)
	}
	stops, err := s.OperatorStops(t.Context())
	if err != nil || len(stops) != 2 || stops[0].Repo != other || !sameStop(stops[1], first) {
		t.Fatalf("standing stops = %+v error=%v", stops, err)
	}
	cleared, was, err := s.ResumeLandings(t.Context(), repo, "person:other@example.com")
	if err != nil || !was || !sameStop(cleared, first) {
		t.Fatalf("resume = %+v was=%t error=%v, want the first stop %+v", cleared, was, err, first)
	}
	if _, stands, err := s.OperatorStop(t.Context(), repo); err != nil || stands {
		t.Fatalf("after the resume: stands=%t error=%v", stands, err)
	}
	if _, stands, err := s.OperatorStop(t.Context(), other); err != nil || !stands {
		t.Fatalf("the resume of %s cleared the stop of %s: stands=%t error=%v", repo, other, stands, err)
	}
	if _, was, err := s.ResumeLandings(t.Context(), repo, "person:other@example.com"); err != nil || was {
		t.Fatalf("a second resume: was=%t error=%v", was, err)
	}
	next, set, err := s.StopLandings(t.Context(), repo, "person:other@example.com", "main is red again")
	if err != nil || !set || next.Reason != "main is red again" {
		t.Fatalf("a stop after the resume = %+v set=%t error=%v", next, set, err)
	}
	rows, err := pool.Query(t.Context(), `select stopped_by || ' ' || reason || ' ' || coalesce(cleared_by, 'standing')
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
	want := []string{"person:ops@example.com main is red person:other@example.com", "person:other@example.com main is red again standing"}
	if !slices.Equal(record, want) {
		t.Fatalf("record = %q, want %q", record, want)
	}
}
