package session

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/eventline"
	"github.com/cybermonklabs/legion/packages/envoy/eventline/eventlinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

// A write that creates a session's entry writes one start line, and a write over an entry that
// stands writes none; a reap at the gone horizon writes one end line, and a second pass that finds
// no entry writes none. A stop's end line is TestADeleteOfAWritersRegistrationWritesOneEnd's.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestEachSessionStartAndEndWritesOneLine(t *testing.T) {
	lines := eventlinetest.Install(t, eventline.Listener, "session-lines", time.Hour)
	now := clocktest.New(time.Now())
	r := reapingRegistry(t, setupNATS(t), now.Now)
	ctx := t.Context()
	const reaped = "ses_lines_reaped"
	for range 2 {
		if err := r.Put(reaped, SessionEntry{Port: 1, MachineID: "m1"}); err != nil {
			t.Fatalf("register %s: %v", reaped, err)
		}
	}
	now.Advance(3 * time.Minute)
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
		if (event == "envoy.session_start" || event == "envoy.session_end") && session == reaped {
			got = append(got, fmt.Sprintf("%s %s %v", event, session, entry["how"]))
		}
	}
	want := []string{
		"envoy.session_start " + reaped + " registered",
		"envoy.session_end " + reaped + " reaped",
	}
	if !slices.Equal(got, want) {
		t.Errorf("the session lines are\n%q\nwant\n%q", got, want)
	}
}
