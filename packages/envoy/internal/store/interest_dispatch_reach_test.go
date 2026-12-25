package store

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
)

func TestPendingInterestScopeBlocksAnotherWriterAndStaleRemoval(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	first, err := openOnScanClock(t, ctx, conn, WithReplicas(1))
	if err != nil {
		t.Fatal(err)
	}
	second, err := openOnScanClock(t, ctx, conn, WithReplicas(1))
	if err != nil {
		t.Fatal(err)
	}
	const (
		sessionID = "ses_dispatch_guard_race"
		legacy    = "notifications.dispatch.issue.KEY-1.>"
		canonical = "notifications.dispatch.issue.KEY.KEY-1.>"
		other     = "notifications.dispatch.issue.KEY-2.>"
	)
	if _, err := first.UpsertWithin(ctx, Interest{SessionID: sessionID, MachineID: "old-machine"}, []string{legacy, canonical, other}, nil); err != nil {
		t.Fatal(err)
	}
	original, err := first.BeginInterestScope(ctx, sessionID, nil)
	if err != nil || original == "" {
		t.Fatalf("begin initial scope: generation %q, error %v", original, err)
	}
	if err := first.ArmInterestScope(ctx, sessionID, original, nil); err != nil {
		t.Fatal(err)
	}
	if err := first.SettleInterestScope(ctx, sessionID, original, nil); err != nil {
		t.Fatal(err)
	}

	changing, err := first.BeginInterestScope(ctx, sessionID, nil)
	if err != nil || changing == "" || changing == original {
		t.Fatalf("begin replacement scope: generation %q, error %v", changing, err)
	}
	if generation, err := second.BeginInterestScope(ctx, sessionID, nil); generation != "" || !errors.Is(err, ErrInterestScopeChanged) {
		t.Fatalf("begin another replacement while the first can still write: generation %q, error %v", generation, err)
	}
	if err := second.SettleInterestScope(ctx, sessionID, original, nil); !errors.Is(err, ErrInterestScopeChanged) {
		t.Fatalf("settle using old scope: %v", err)
	}
	row, revision, err := second.RefreshAtLeader(ctx, sessionID)
	if err != nil || revision == 0 {
		t.Fatalf("read pending row: revision %d, error %v", revision, err)
	}
	if generation, ready := row.ReachScope(); generation != changing || ready {
		t.Fatalf("scope after the competing writer: generation %q, ready %v", generation, ready)
	}
	removal := DispatchInterestRemoval{OperationID: 42, SessionID: sessionID, Topics: []string{legacy}, ScopeRevision: "previous-scope", InterestRevision: revision}
	if applied, err := second.ApplyDispatchInterestRemoval(ctx, removal, original, nil); applied || err != nil {
		t.Fatalf("remove with stale authority and the current interest revision: applied %v, error %v", applied, err)
	}
	if err := first.ArmInterestScope(ctx, sessionID, changing, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := first.UpsertWithin(ctx, Interest{SessionID: sessionID, MachineID: "new-machine"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := first.SettleInterestScope(ctx, sessionID, changing, nil); err != nil {
		t.Fatal(err)
	}
	row, revision, err = second.RefreshAtLeader(ctx, sessionID)
	if err != nil || row.MachineID != "new-machine" || !slices.Contains(row.Topics, legacy) || !slices.Contains(row.Topics, canonical) {
		t.Fatalf("settled replacement row = %+v, error %v", row, err)
	}
	removal.InterestRevision = revision
	if applied, err := second.ApplyDispatchInterestRemoval(ctx, removal, original, nil); applied || err != nil {
		t.Fatalf("remove with stale authority after the replacement settles: applied %v, error %v", applied, err)
	}

	removal.ScopeRevision = "replacement-scope"
	if applied, err := second.ApplyDispatchInterestRemoval(ctx, removal, changing, nil); !applied || err != nil {
		t.Fatalf("remove with the new scope and same row revision: applied %v, error %v", applied, err)
	}
	row, _, err = first.RefreshAtLeader(ctx, sessionID)
	if err != nil || !slices.Equal(row.Topics, []string{other}) {
		t.Fatalf("stored subscriptions = %q, want only %q, error %v", row.Topics, other, err)
	}

	if _, err := first.UpsertWithin(ctx, Interest{SessionID: sessionID, MachineID: "new-machine"}, []string{legacy}, nil); err != nil {
		t.Fatal(err)
	}
	if applied, err := second.ApplyDispatchInterestRemoval(ctx, removal, changing, nil); !applied || err != nil {
		t.Fatalf("replay the applied operation after refollowing the topic: applied %v, error %v", applied, err)
	}
	row, _, err = first.RefreshAtLeader(ctx, sessionID)
	if err != nil || !slices.Equal(row.Topics, []string{legacy, other}) {
		t.Fatalf("the replay changed the refollowed subscriptions: topics %q, error %v", row.Topics, err)
	}
	removal.Topics = []string{other}
	if applied, err := second.ApplyDispatchInterestRemoval(ctx, removal, changing, nil); applied || err != nil {
		t.Fatalf("replay the same operation with other topics: applied %v, error %v", applied, err)
	}
	row, _, err = first.RefreshAtLeader(ctx, sessionID)
	if err != nil || !slices.Equal(row.Topics, []string{legacy, other}) {
		t.Fatalf("the mismatched replay changed subscriptions: topics %q, error %v", row.Topics, err)
	}
}

func TestReclaimInterestScopeOnlyWhileReserved(t *testing.T) {
	ctx := t.Context()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	racing := &racingEachUpdateKeyValue{}
	first, err := openOnScanClock(t, ctx, conn, WithReplicas(1), WithBucketWrap(func(kv bus.KeyValue) bus.KeyValue {
		racing.KeyValue = kv.Legacy()
		return withTwin(racing, kv)
	}))
	if err != nil {
		t.Fatal(err)
	}
	second, err := openOnScanClock(t, ctx, conn, WithReplicas(1))
	if err != nil {
		t.Fatal(err)
	}
	const (
		sessionID = "ses_dispatch_reclaim_scope"
		topic     = "notifications.dispatch.issue.KEY-1.>"
		role      = "legion-key-key-1-reviewer"
	)
	if _, err := first.UpsertWithin(ctx, Interest{SessionID: sessionID, MachineID: "machine"}, []string{topic}, nil); err != nil {
		t.Fatal(err)
	}
	original, err := first.BeginInterestScope(ctx, sessionID, nil)
	if err != nil || original == "" {
		t.Fatalf("reserve initial registration: generation %q, error %v", original, err)
	}
	if err := first.ArmInterestScope(ctx, sessionID, original, nil); err != nil {
		t.Fatal(err)
	}
	if err := first.SettleInterestScope(ctx, sessionID, original, nil); err != nil {
		t.Fatal(err)
	}

	abandoned, err := first.BeginStopInterestScope(ctx, sessionID, nil)
	if err != nil || abandoned == "" {
		t.Fatalf("reserve stop: generation %q, error %v", abandoned, err)
	}
	want := PendingInterestScope{Generation: abandoned, Kind: InterestScopeStop, Phase: InterestScopeReserved}
	if pending, err := second.PendingInterestScope(ctx, sessionID); err != nil || pending != want {
		t.Fatalf("stop seen by second registry = %+v, error %v, want %+v", pending, err, want)
	}
	var restored Interest
	var replacement string
	var reclaimErr, readErr, reserveErr error
	racing.racedUpdates = 1
	racing.beforeUpdate = func() {
		reclaimErr = second.ReclaimUnarmedInterestScope(ctx, sessionID, abandoned, nil)
		if reclaimErr == nil {
			restored, _, readErr = second.RefreshAtLeader(ctx, sessionID)
			replacement, reserveErr = second.BeginRoleInterestScope(ctx, sessionID, "KEY."+role, nil)
		}
	}
	if err := first.ArmInterestScope(ctx, sessionID, abandoned, nil); !errors.Is(err, ErrInterestScopeChanged) {
		t.Errorf("first registry armed a reclaimed reservation: %v", err)
	}
	if racing.races != 1 || reclaimErr != nil || readErr != nil {
		t.Fatalf("reclaim before the in-flight arm was sent: updates raced %d, reclaim error %v, read error %v", racing.races, reclaimErr, readErr)
	}
	if generation, ready := restored.ReachScope(); generation != original || !ready {
		t.Fatalf("reclaimed scope = %q, ready %t, want previous generation %q ready", generation, ready, original)
	}
	if reserveErr != nil || replacement == "" || replacement == abandoned {
		t.Fatalf("reserve replacement role change: generation %q, error %v", replacement, reserveErr)
	}
	if err := second.SettleInterestScope(ctx, sessionID, replacement, nil); !errors.Is(err, ErrInterestScopeChanged) {
		t.Fatalf("settled role change before arming: %v", err)
	}
	if err := second.ArmInterestScope(ctx, sessionID, replacement, nil); err != nil {
		t.Fatalf("arm replacement role change: %v", err)
	}
	row, armedRevision, err := first.RefreshAtLeader(ctx, sessionID)
	if err != nil || armedRevision == 0 {
		t.Fatalf("read armed row at the leader: revision %d, error %v", armedRevision, err)
	}
	want = PendingInterestScope{Generation: replacement, Kind: InterestScopeRole, RoleKey: role, Phase: InterestScopeArmed}
	if pending, err := row.PendingInterestScope(); err != nil || pending != want {
		t.Fatalf("armed role change = %+v, error %v, want %+v", pending, err, want)
	}
	if generation, ready := row.ReachScope(); generation != replacement || ready {
		t.Fatalf("armed generation %q, ready %t, want unsettled %q", generation, ready, replacement)
	}
	if err := first.ReclaimUnarmedInterestScope(ctx, sessionID, replacement, nil); !errors.Is(err, ErrInterestScopeChanged) {
		t.Fatalf("reclaim armed operation %q read at revision %d: %v", replacement, armedRevision, err)
	}
	if _, revision, err := second.RefreshAtLeader(ctx, sessionID); err != nil || revision != armedRevision {
		t.Fatalf("refused reclaim changed the current revision from %d to %d: %v", armedRevision, revision, err)
	}
	if err := second.SettleInterestScope(ctx, sessionID, replacement, nil); err != nil {
		t.Fatalf("settle replacement role change: %v", err)
	}
	row, _, err = first.RefreshAtLeader(ctx, sessionID)
	if err != nil || !slices.Equal(row.Topics, []string{topic}) {
		t.Fatalf("scope transitions changed topics to %q: %v", row.Topics, err)
	}
	if generation, ready := row.ReachScope(); generation != replacement || !ready {
		t.Fatalf("settled generation %q, ready %t, want %q ready", generation, ready, replacement)
	}

	for _, tc := range []struct {
		name  string
		value json.RawMessage
	}{
		{"legacy_pending", json.RawMessage(`{"generation":"older","ready":false}`)},
		{"unknown_phase", json.RawMessage(`{"generation":"older","kind":"role","role_key":"legion-key-key-1-reviewer","phase":"unknown","ready":false}`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stored, revision, err := first.readRow(ctx, sessionID, readLeader)
			if err != nil {
				t.Fatal(err)
			}
			planted, err := withInterestField(stored.Interest, interestScopeKey, tc.value)
			if err != nil {
				t.Fatal(err)
			}
			if written, err := first.writeInterestValueAt(ctx, stored, planted, revision, nil); err != nil || !written {
				t.Fatalf("plant scope metadata: written %t, error %v", written, err)
			}
			row, plantedRevision, err := second.RefreshAtLeader(ctx, sessionID)
			if err != nil || plantedRevision <= revision {
				t.Fatalf("read planted scope at the leader: revision %d after %d, error %v", plantedRevision, revision, err)
			}
			if _, ready := row.ReachScope(); ready {
				t.Fatal("planted scope is ready")
			}
			pending, err := second.PendingInterestScope(ctx, sessionID)
			if tc.name == "legacy_pending" {
				if pending.Generation != "older" || pending.Phase != InterestScopeArmed || err != nil {
					t.Fatalf("legacy pending scope = %+v, error %v, want armed", pending, err)
				}
			} else {
				if pending != (PendingInterestScope{}) || !errors.Is(err, ErrMalformedInterest) {
					t.Fatalf("unknown phase produced scope evidence %+v (%v)", pending, err)
				}
				if err := second.ArmInterestScope(ctx, sessionID, "older", nil); !errors.Is(err, ErrMalformedInterest) {
					t.Fatalf("arm unknown phase: %v", err)
				}
				if err := second.SettleInterestScope(ctx, sessionID, "older", nil); !errors.Is(err, ErrMalformedInterest) {
					t.Fatalf("settle unknown phase: %v", err)
				}
			}
			if err := second.ReclaimUnarmedInterestScope(ctx, sessionID, "older", nil); err == nil {
				t.Fatal("reclaimed a scope without a proved reserved phase")
			}
			if _, revision, err := first.RefreshAtLeader(ctx, sessionID); err != nil || revision != plantedRevision {
				t.Fatalf("an unproved phase changed the row from revision %d to %d: %v", plantedRevision, revision, err)
			}
		})
	}
}
