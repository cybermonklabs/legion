//go:build testhooks

package session

import (
	"slices"
	"testing"
	"time"
)

// TestSessionRegistryListByIDsSelectsOnlyNamedSessions checks cache lookup and state filtering
// against a clock the test advances across both windows while the bucket still holds the rows.
func TestSessionRegistryListByIDsSelectsOnlyNamedSessions(t *testing.T) {
	t.Parallel()
	clock := &heldClock{now: time.Now()}
	registry := followingRegistry(t, WithSessionClock(clock.Now), WithSessionTTL(time.Hour),
		WithSessionLiveWindow(time.Minute), WithSessionGoneHorizon(2*time.Minute))
	put := func(id string) {
		t.Helper()
		if err := registry.Put(id, SessionEntry{MachineID: "test-machine", Dir: "/test/" + id}); err != nil {
			t.Fatalf("put %s: %v", id, err)
		}
	}
	put("gone")
	clock.advance(90 * time.Second)
	put("m_stalled")
	clock.advance(90 * time.Second)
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
