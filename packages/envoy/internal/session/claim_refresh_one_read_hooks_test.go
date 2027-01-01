//go:build testhooks

package session

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// A role claim's refresh through a listener that relays no session (PutClearingGapKeepingMachine)
// keeps the machine the session's own record names, and answers it as the machine it left
// (ClaimRegistration.MachineID), which the claim's interest write names too. It refreshes the rest
// as PutClearingGap does: the self-subscription set, the port cleared, the delivery kept. A key the
// bucket holds no record of is written bare, naming the machine it was given, since no record names
// another. Control: PutClearingGap over the same record names the machine it was given.
func TestAClaimRefreshThatKeepsTheMachineLeavesTheSessionsOwn(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	r := openBindingRegistry(t, client, WithSessionScanIdleTimeout(untilGiveUp(t)))
	ctx := testwait.Context(t)
	for _, test := range []struct {
		sessionID string
		refresh   func(context.Context, string, string, bool, ...EntryCheck) (SessionEntry, bool, ClaimRegistration, error)
		want      string
	}{
		{"ses_refresh_keeps_machine", r.PutClearingGapKeepingMachine, "own-hub"},
		{"ses_refresh_names_machine", r.PutClearingGap, "dispatch"},
	} {
		if _, _, err := r.PutWithin(ctx, test.sessionID, SessionEntry{MachineID: "own-hub", Projects: []string{"PUB"}, Delivery: DeliveryConsumer, Epoch: "e1", Port: 7}, nil); err != nil {
			t.Fatalf("register %s: %v", test.sessionID, err)
		}
		prior, own, registration, err := test.refresh(ctx, test.sessionID, "dispatch", true)
		if err != nil || !own || prior.MachineID != "own-hub" {
			t.Fatalf("the refresh of %s = %+v, %t, %v; want its own record on own-hub", test.sessionID, prior, own, err)
		}
		after, writer, err := r.StoredByWriter(ctx, test.sessionID)
		if err != nil || !writer {
			t.Fatalf("StoredByWriter(%s) = %+v, %t, %v; want a writer's record", test.sessionID, after, writer, err)
		}
		if after.MachineID != test.want || registration.MachineID != test.want {
			t.Errorf("the refresh of %s left the record on %q and answered %q; want %q", test.sessionID, after.MachineID, registration.MachineID, test.want)
		}
		if !after.SelfSubscribed || after.Port != 0 || after.Delivery != DeliveryConsumer || after.Epoch != "e1" {
			t.Errorf("the refresh of %s wrote %+v; want it self-subscribed, with no port and its consumer delivery at e1", test.sessionID, after)
		}
	}

	const none = "ses_refresh_keeps_no_record"
	prior, own, registration, err := r.PutClearingGapKeepingMachine(ctx, none, "dispatch", true)
	if err != nil {
		t.Fatalf("the refresh of %s: %v", none, err)
	}
	requireNoOwnRecord(t, prior, own, "over a key with no record")
	if after, _, err := r.StoredByWriter(ctx, none); err != nil || after.MachineID != "dispatch" || registration.MachineID != "dispatch" {
		t.Errorf("the refresh of %s left %+v (%v) and answered %q; want the bare record on dispatch", none, after, err, registration.MachineID)
	}

	const noKey = "ses_refresh_keeps_no_key"
	if _, _, err := r.PutWithin(ctx, noKey, SessionEntry{MachineID: "own-hub", Projects: []string{"PUB"}}, nil); err != nil {
		t.Fatalf("register %s: %v", noKey, err)
	}
	restore := r.SetStoredByWriterSeamForTest(noKey, SessionEntry{MachineID: "own-hub", Projects: []string{"PUB"}}, true, nil)
	prior, own, registration, err = r.PutClearingGapKeepingMachine(ctx, noKey, "dispatch", true)
	restore()
	if err != nil {
		t.Fatalf("the refresh of %s: %v", noKey, err)
	}
	requireNoOwnRecord(t, prior, own, "over a record that names no session")
	if after, _, err := r.StoredByWriter(ctx, noKey); err != nil || after.MachineID != "own-hub" || len(after.Projects) != 0 || registration.MachineID != "own-hub" {
		t.Errorf("the refresh of %s left %+v (%v) and answered %q; want the bare record on own-hub, with no projects", noKey, after, err, registration.MachineID)
	}
}
