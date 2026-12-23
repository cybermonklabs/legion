package session

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/eventline/eventlinetest"
	"github.com/sjawhar/envoy/internal/metrics"
)

// A write that creates a session's entry writes one start line, and a delete that takes a stored
// entry away writes one end line with how the session ended: a stop through the stop route's
// delete (StopWithin) with no condition and with one, and a reap at the gone horizon. A write over
// an entry that stands and a delete that finds no entry write none. The Log is the process's and
// the package's other tests write lines beside this one, so it reads only the lines that name its
// own sessions.
func TestEachSessionStartAndEndWritesOneLine(t *testing.T) {
	t.Parallel()
	lines := eventlinetest.Install(t, eventline.Listener, "session-lines", time.Hour)
	now := &clock{}
	r := reapingRegistry(t, setupNATS(t), now)
	ctx := t.Context()
	const stopped, conditional, reaped = "ses_lines_stopped", "ses_lines_conditional", "ses_lines_reaped"
	put := func(sessionID string) {
		t.Helper()
		if err := r.Put(sessionID, SessionEntry{Port: 1, MachineID: "m1"}); err != nil {
			t.Fatalf("register %s: %v", sessionID, err)
		}
	}

	put(stopped)
	put(stopped)
	for range 2 {
		if outcome, err := r.StopWithin(ctx, stopped, DeleteConditions{}, nil); err != nil || outcome != EntryDeleted {
			t.Fatalf("stop %s = %v, %v; want deleted", stopped, outcome, err)
		}
	}
	put(conditional)
	for range 2 {
		if outcome, err := r.StopWithin(ctx, conditional, DeleteConditions{ClientInstanceID: "4f1c2a9e8b7d6c5a"}, nil); err != nil || outcome != EntryDeleted {
			t.Fatalf("conditional stop of %s = %v, %v; want deleted", conditional, outcome, err)
		}
	}
	put(reaped)
	now.advance(3 * time.Minute)
	met := metrics.New()
	if got := r.ReapSessions(ctx, SessionReaper{Reaped: met.NewCounter("envoy_sessions_reaped_total", "Reaped sessions")}); got != 1 {
		t.Fatalf("the pass reaped %d records, want %s's alone", got, reaped)
	}
	if got := r.ReapSessions(ctx, SessionReaper{Reaped: met.NewCounter("envoy_sessions_reaped_again_total", "Reaped again")}); got != 0 {
		t.Fatalf("a second pass reaped %d records, want none", got)
	}

	var got []string
	for _, entry := range lines.Entries(t) {
		event, _ := entry["event"].(string)
		session, _ := entry["session"].(string)
		if (event == "envoy.session_start" || event == "envoy.session_end") && slices.Contains([]string{stopped, conditional, reaped}, session) {
			got = append(got, fmt.Sprintf("%s %s %v", event, session, entry["how"]))
		}
	}
	want := []string{
		"envoy.session_start " + stopped + " registered",
		"envoy.session_end " + stopped + " clean_stop",
		"envoy.session_start " + conditional + " registered",
		"envoy.session_end " + conditional + " clean_stop",
		"envoy.session_start " + reaped + " registered",
		"envoy.session_end " + reaped + " reaped",
	}
	if !slices.Equal(got, want) {
		t.Errorf("the session lines are\n%q\nwant\n%q", got, want)
	}
}
