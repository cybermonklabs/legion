package mergewindow

import (
	"testing"
	"time"
)

// CoverageOf is enforced only for a known read of the window's exact trunk that requires
// merge-window, binds it to the App the active writer posts as, names that writer's build, and is
// at most 15 minutes old; anything else is unavailable with the first failing reason, in the
// contract's order (dispatch://INFRA-6597/artifact/plan-md, "Rules observation contract").
func TestCoverageOf(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 30, 3, 0, 0, 0, time.UTC)
	const trunk = "refs/heads/main"
	enforced := func() RulesObservation {
		return RulesObservation{
			Repo: "acme/widgets", Trunk: trunk, Known: true, RequiredCheck: true,
			IntegrationID: 42, WriterAppID: 42, WriterRevision: "0123456789abcdef0123456789abcdef01234567",
			ObservedAt: now.Add(-15 * time.Minute),
		}
	}
	for _, row := range []struct {
		name   string
		change func(*RulesObservation)
		want   Coverage
	}{
		{name: "enforced at the freshness bound", change: func(*RulesObservation) {}, want: Coverage{Enforced: true}},
		{name: "a failed read", change: func(o *RulesObservation) { o.Known = false; o.Unread = "rules" }, want: Coverage{Reason: CoverageUnread}},
		{name: "a read of another trunk", change: func(o *RulesObservation) { o.Trunk = "refs/heads/release" }, want: Coverage{Reason: CoverageWrongTrunk}},
		{name: "a branch name rather than the exact ref", change: func(o *RulesObservation) { o.Trunk = "main" }, want: Coverage{Reason: CoverageWrongTrunk}},
		{name: "configured but not required", change: func(o *RulesObservation) { o.RequiredCheck = false }, want: Coverage{Reason: CoverageNotRequired}},
		{name: "bound to another App", change: func(o *RulesObservation) { o.IntegrationID = 7 }, want: Coverage{Reason: CoverageWrongApp}},
		{name: "bound to no App", change: func(o *RulesObservation) { o.IntegrationID = 0 }, want: Coverage{Reason: CoverageWrongApp}},
		{name: "no writer App", change: func(o *RulesObservation) { o.IntegrationID, o.WriterAppID = 0, 0 }, want: Coverage{Reason: CoverageWrongApp}},
		{name: "no writer build", change: func(o *RulesObservation) { o.WriterRevision = "" }, want: Coverage{Reason: CoverageNoWriter}},
		{name: "older than 15 minutes", change: func(o *RulesObservation) { o.ObservedAt = now.Add(-15*time.Minute - time.Second) }, want: Coverage{Reason: CoverageStale}},
		{name: "the first failing reason of several", change: func(o *RulesObservation) {
			o.RequiredCheck, o.IntegrationID, o.ObservedAt = false, 7, time.Time{}
		}, want: Coverage{Reason: CoverageNotRequired}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			observation := enforced()
			row.change(&observation)
			if got := CoverageOf(observation, trunk, now); got != row.want {
				t.Fatalf("CoverageOf(%+v) = %+v, want %+v", observation, got, row.want)
			}
		})
	}
	// The zero observation is what no source and a source's error give the reader: unread.
	if got := CoverageOf(RulesObservation{}, trunk, now); got != (Coverage{Reason: CoverageUnread}) {
		t.Fatalf("CoverageOf of no observation = %+v, want unread", got)
	}
}
