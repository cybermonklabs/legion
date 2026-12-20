//go:build natslive

package replay_test

import (
	"slices"
	"testing"
)

func TestHeldForSpecV17HoldsOnlyTheTracesItsRuleNames(t *testing.T) {
	for _, tt := range []struct {
		name   string
		states []modelState
		want   []string
	}{
		{
			name: "late marker in a both-streams restore",
			states: []modelState{
				{action: "init", profile: "restoreDirect"},
				{action: "copyStep", profile: "restoreDirect", items: []modelItem{{ctx: "N", kind: "register", src: 3}, {ctx: "N", kind: "stream_replaced"}}},
			},
			want: []string{"12c3e183"},
		},
		{
			name:   "notifications restore before its restore action",
			states: []modelState{{action: "init", profile: "notificationsRestore"}},
			want:   []string{"12c3e183", "eebc16e3"},
		},
		{
			name: "restore with only an immediate marker",
			states: []modelState{
				{action: "init", profile: "restoreDirect"},
				{action: "restore", profile: "restoreDirect", items: []modelItem{{ctx: "O", kind: "stream_replaced"}}},
				{action: "copyStep", profile: "restoreDirect", items: []modelItem{{ctx: "O", kind: "stream_replaced"}, {ctx: "N", kind: "register", src: 3}}},
			},
		},
		{
			name: "forced restart without a late marker",
			states: []modelState{
				{action: "init", profile: "restartRestore"},
				{action: "restore", profile: "restartRestore"},
				{action: "restartOwner", profile: "restartRestore", items: []modelItem{{ctx: "O", kind: "stream_replaced"}}},
				{action: "rebuildStep", profile: "restartRestore", items: []modelItem{{ctx: "O", kind: "stream_replaced"}, {ctx: "O", kind: "rebuild_complete"}}},
			},
		},
		{
			name: "refused copy stores no late marker",
			states: []modelState{
				{action: "init", profile: "restartRestoreTopic"},
				{action: "copyStep", profile: "restartRestoreTopic"},
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := specV17Expectations(tt.states); !slices.Equal(got, tt.want) {
				t.Fatalf("held expectation commits = %q, want %q", got, tt.want)
			}
		})
	}
}

// heldTrace is a trace the replay does not drive, with the model commits that set its expectation:
// those expectations follow delivery spec v62's stream_replaced rule, which fan-out builds only
// once INFRA-8633's spec v17, which traces that rule, is approved.
type heldTrace struct {
	module, trace string
	commits       []string
}

// specV17Expectations are the model commits that set the expectation of a trace of the
// notificationsRestore profile, or of one in which a copy step stores a stream_replaced marker,
// which the model stores there only through lateReplacedMarker; nil for every other trace.
func specV17Expectations(states []modelState) []string {
	for i, state := range states {
		if state.profile == "notificationsRestore" {
			return []string{"12c3e183", "eebc16e3"}
		}
		if i == 0 || state.action != "copyStep" {
			continue
		}
		for _, item := range state.items[len(states[i-1].items):] {
			if item.kind == "stream_replaced" {
				return []string{"12c3e183"}
			}
		}
	}
	return nil
}
