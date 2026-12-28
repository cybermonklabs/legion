package session

import (
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
)

func TestSessionRegistryListByIDsSelectsOnlyNamedSessions(t *testing.T) {
	t.Parallel()
	clock := clocktest.New(time.Now())
	registry := openBindingRegistry(t, setupNATS(t), WithSessionClock(clock.Now), WithSessionTTL(time.Hour),
		WithSessionLiveWindow(time.Minute), WithSessionGoneHorizon(2*time.Minute))
	put := func(id string) {
		t.Helper()
		if err := registry.Put(id, SessionEntry{MachineID: "test-machine", Dir: "/test/" + id}); err != nil {
			t.Fatalf("put %s: %v", id, err)
		}
	}
	put("gone")
	clock.Advance(90 * time.Second)
	put("m_stalled")
	clock.Advance(90 * time.Second)
	put("z_live")
	put("a_live")
	put("not_requested")

	ids := []string{"z_live", "unknown", "m_stalled", "gone", "a_live"}
	for _, test := range []struct {
		name    string
		include []ListOption
		wantIDs []string
		states  []State
	}{
		{"live only", nil, []string{"a_live", "z_live"}, []State{Live, Live}},
		{"with unresponsive", []ListOption{IncludeUnresponsive()}, []string{"a_live", "m_stalled", "z_live"}, []State{Live, Unresponsive, Live}},
	} {
		t.Run(test.name, func(t *testing.T) {
			rows, err := registry.ListByIDs(ids, test.include...)
			if err != nil {
				t.Fatalf("list %v: %v", ids, err)
			}
			gotIDs := make([]string, 0, len(rows))
			for _, row := range rows {
				gotIDs = append(gotIDs, row.SessionID)
			}
			if !slices.Equal(gotIDs, test.wantIDs) {
				t.Fatalf("listed ids %v, want %v", gotIDs, test.wantIDs)
			}
			for i, row := range rows {
				if row.State != test.states[i] || row.Dir != "/test/"+row.SessionID || row.UpdatedAt == 0 {
					t.Errorf("row = %+v, want cached registration and state %s", row, test.states[i])
				}
			}
		})
	}
}
