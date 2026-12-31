package natslayout

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// In each of the two orders one kind stands before the others: the sessions before each listener and
// Dispatch, and the readers before the provisioning job. Every other kind is free.
func TestTheKindsChangeOverInTwoOrdersAndTheRestAreFree(t *testing.T) {
	t.Parallel()
	senders := []string{"dispatch", "dispatch-listener", "edge-listener", "listener", "webhook-listener"}
	before := map[string][]string{"topology": {"jsread"}}
	for _, sender := range senders {
		before[sender] = []string{"session"}
	}
	after := map[string][]string{"session": senders, "jsread": {"topology"}}
	for _, kind := range ChangingKinds() {
		require.Equal(t, before[kind], KindsBefore(kind), kind)
		require.ElementsMatch(t, after[kind], KindsAfter(kind), kind)
		require.Equal(t, kind == "session" || len(before[kind]) > 0 && kind != "topology", NativeNeeds(kind), kind)
	}
	require.Subset(t, ChangingKinds(), append(senders, "session", "jsread", "topology", "daemon"))
}

// A program places a login of a kind in an account until its own end, or until the moment at which its
// setting took the kind out of that account. A moment that brought the kind in shortens nothing.
func TestTheLastMomentAtWhichAProgramPlacedAKind(t *testing.T) {
	t.Parallel()
	moment := time.Date(2027, 1, 20, 12, 0, 0, 0, time.UTC)
	early, start, end, late := moment.Add(-2*time.Hour), moment.Add(-time.Hour), moment.Add(time.Hour), moment.Add(2*time.Hour)
	never := time.Time{}
	for _, row := range []struct {
		setting         string
		started, ended  time.Time
		global, account time.Time
	}{
		{"", start, end, end, never},
		{"daemon", start, end, never, end},
		{"daemon@2027-01-20T12:00:00Z", start, end, moment, end},
		{"daemon@2027-01-20T12:00:00Z", early, start, start, never},
		{"daemon@2027-01-20T12:00:00Z", end, late, never, late},
		{"daemon@2027-01-20T12:00:00Z", start, moment, moment, moment},
		{"daemon@until:2027-01-20T12:00:00Z", start, end, end, moment},
		{"daemon@until:2027-01-20T12:00:00Z", early, start, never, start},
		{"daemon@until:2027-01-20T12:00:00Z", end, late, late, never},
	} {
		kinds, err := ParseKinds(row.setting)
		require.NoError(t, err)
		for own, last := range map[bool]time.Time{false: row.global, true: row.account} {
			at, ever := kinds.LastPlaced("daemon", own, row.started, row.ended)
			require.Equal(t, last, at, "%q from %s to %s, own %t", row.setting, row.started, row.ended, own)
			require.Equal(t, last != never, ever)
		}
	}
}
