package store

import (
	"errors"
	"slices"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
)

func TestInterestScopeReservationAtDeleteMarkerRacesFirstRegistration(t *testing.T) {
	ctx := t.Context()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	racing := &racingEachUpdateKeyValue{}
	affiliation, err := openOnScanClock(t, ctx, conn, WithReplicas(1), WithBucketWrap(func(kv bus.KeyValue) bus.KeyValue {
		racing.KeyValue = kv.Legacy()
		return withTwin(racing, kv)
	}))
	if err != nil {
		t.Fatal(err)
	}
	registration, err := openOnScanClock(t, ctx, conn, WithReplicas(1))
	if err != nil {
		t.Fatal(err)
	}
	const sessionID = "ses_scope_after_delete"
	const topic = "notifications.dispatch.issue.KEY-1.>"
	if _, err := registration.UpsertWithin(ctx, Interest{SessionID: sessionID, MachineID: "old-machine"}, []string{topic}, nil); err != nil {
		t.Fatal(err)
	}
	old, oldRevision, err := registration.readRow(ctx, sessionID, readLeader)
	if err != nil || oldRevision == 0 {
		t.Fatalf("original interest revision = %d, error %v", oldRevision, err)
	}
	if deleted, err := registration.deleteInterestAt(ctx, sessionID, oldRevision, old.layout, nil); !deleted || err != nil {
		t.Fatalf("write interest delete marker: deleted %t, error %v", deleted, err)
	}
	_, markerRevision, err := affiliation.FromLeader(ctx, sessionID)
	if !errors.Is(err, nats.ErrKeyNotFound) || markerRevision <= oldRevision {
		t.Fatalf("leader delete marker = %d after row revision %d, error %v", markerRevision, oldRevision, err)
	}

	var token string
	var reservedRevision uint64
	var reserveErr, readErr, armErr error
	racing.beforeUpdate = func() {
		token, reserveErr = registration.BeginInterestScope(ctx, sessionID, nil)
		if reserveErr == nil && token != "" {
			_, reservedRevision, readErr = registration.FromLeader(ctx, sessionID)
			armErr = registration.ArmInterestScope(ctx, sessionID, token, nil)
		}
	}
	racing.racedUpdates = 1
	if stale, err := affiliation.BeginLegionInterestScope(ctx, sessionID, nil); stale != "" || !errors.Is(err, ErrInterestScopeChanged) {
		t.Errorf("old reservation racing the registration: generation %q, error %v", stale, err)
	}
	if racing.races != 1 || token == "" || reservedRevision <= markerRevision || reserveErr != nil || readErr != nil || armErr != nil {
		t.Fatalf("registration did not reserve the exact deleted key and arm before the affiliation write: races %d, token %q, revision %d after marker %d, reserve %v, read %v, arm %v",
			racing.races, token, reservedRevision, markerRevision, reserveErr, readErr, armErr)
	}
	placeholder, armedRevision, err := affiliation.FromLeader(ctx, sessionID)
	if err != nil || armedRevision <= reservedRevision || !placeholder.ScopeOnly() || placeholder.Owner() != "" || len(placeholder.Topics) != 0 {
		t.Fatalf("leader placeholder at %d after %d = %+v, error %v", armedRevision, reservedRevision, placeholder, err)
	}
	pending, err := affiliation.PendingInterestScope(ctx, sessionID)
	if want := (PendingInterestScope{Generation: token, Kind: InterestScopeRegistration, Phase: InterestScopeArmed}); err != nil || pending != want {
		t.Fatalf("current pending scope = %+v, error %v, want %+v", pending, err, want)
	}
	if row, _, err := affiliation.RefreshAt(ctx, sessionID); !errors.Is(err, nats.ErrKeyNotFound) || row.SessionID != "" {
		t.Fatalf("filter read saw the placeholder: row %+v, error %v", row, err)
	}
	if row, _, err := affiliation.RefreshAtLeader(ctx, sessionID); !errors.Is(err, nats.ErrKeyNotFound) || row.SessionID != "" {
		t.Fatalf("leader filter read saw the placeholder: row %+v, error %v", row, err)
	}
	if deleted, err := registration.reapInterest(ctx, sessionID, placeholder.UpdatedAt, true); deleted || err != nil {
		t.Fatalf("reaper deleted the armed placeholder: deleted %t, error %v", deleted, err)
	}

	plan, err := registration.PlanInterestAfterConflict(ctx, sessionID, []string{topic})
	if err != nil || plan.Revision != armedRevision || plan.WasStopped || !slices.Equal(plan.Topics, []string{topic}) {
		t.Fatalf("first registration plan = %+v, error %v, want fresh start on exact revision %d", plan, err, armedRevision)
	}
	item := Interest{SessionID: sessionID, MachineID: "new-machine"}
	if _, _, err := affiliation.UpsertPlanned(ctx, item, plan, nil); !errors.Is(err, ErrInterestScopeChanged) {
		t.Fatalf("registration without the token could materialize the placeholder: %v", err)
	}
	row, materialized, err := registration.UpsertPlanned(ctx, item, plan.WithInterestScope(token), nil)
	if err != nil || materialized <= armedRevision || row.ScopeOnly() || row.Owner() != item.MachineID || !slices.Equal(row.Topics, []string{topic}) {
		t.Fatalf("materialized row at %d after %d = %+v, error %v", materialized, armedRevision, row, err)
	}
	if generation, ready := row.ReachScope(); generation != token || ready {
		t.Fatalf("materialization lost its pending fence: generation %q, ready %t", generation, ready)
	}
	if err := registration.SettleInterestScope(ctx, sessionID, token, nil); err != nil {
		t.Fatalf("settle materialized registration: %v", err)
	}
	row, revision, err := affiliation.RefreshAtLeader(ctx, sessionID)
	if err != nil || revision <= materialized || row.Owner() != item.MachineID || !slices.Equal(row.Topics, []string{topic}) {
		t.Fatalf("leader registered interest at %d after %d = %+v, error %v", revision, materialized, row, err)
	}
	if generation, ready := row.ReachScope(); generation != token || !ready {
		t.Fatalf("registered scope = %q, ready %t, want %q ready", generation, ready, token)
	}
	if legacy, err := affiliation.BeginLegacyRoleInterestScope(ctx, sessionID, nil); legacy != "" || !errors.Is(err, ErrInterestScopeChanged) {
		t.Fatalf("legacy role writer reserved over a settled registration: generation %q, error %v", legacy, err)
	}
	if _, current, err := affiliation.FromLeader(ctx, sessionID); err != nil || current != revision {
		t.Fatalf("the refused legacy role reservation changed revision %d to %d: %v", revision, current, err)
	}
}

func TestRefusedInterestScopeReservesNeverWrittenKey(t *testing.T) {
	ctx := t.Context()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	registry, err := openOnScanClock(t, ctx, conn, WithReplicas(1))
	if err != nil {
		t.Fatal(err)
	}
	if err := registry.WaitForCacheReady(ctx); err != nil {
		t.Fatal(err)
	}
	const sessionID = "ses_scope_before_interest"
	if _, revision, err := registry.FromLeader(ctx, sessionID); revision != 0 || !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("initial leader snapshot: revision %d, error %v", revision, err)
	}
	generation, err := registry.BeginRefusedInterestScope(ctx, sessionID, nil)
	if err != nil || generation == "" {
		t.Fatalf("reserve never-written interest: generation %q, error %v", generation, err)
	}
	row, revision, err := registry.FromLeader(ctx, sessionID)
	if err != nil || revision == 0 || !row.ScopeOnly() || row.Owner() != "" {
		t.Fatalf("raw row after reservation = %+v at revision %d, error %v", row, revision, err)
	}
	pending, err := row.PendingInterestScope()
	if want := (PendingInterestScope{Generation: generation, Kind: InterestScopeRefused, Phase: InterestScopeReserved}); err != nil || pending != want {
		t.Fatalf("pending refused scope = %+v, error %v, want %+v", pending, err, want)
	}
	if listed, err := registry.List(); err != nil || len(listed) != 0 {
		t.Fatalf("listed scope-only row = %+v, error %v", listed, err)
	}
	if err := registry.CancelInterestScope(ctx, sessionID, generation, nil); err != nil {
		t.Fatalf("cancel unused reservation: %v", err)
	}
	if pending, err := registry.PendingInterestScope(ctx, sessionID); err != nil || pending.Generation != "" {
		t.Fatalf("cancel left scope %+v, error %v", pending, err)
	}
	legacy, err := registry.BeginLegacyRoleInterestScope(ctx, sessionID, nil)
	if err != nil || legacy == "" {
		t.Fatalf("reserve legacy role over an unproved row: generation %q, error %v", legacy, err)
	}
	if err := registry.ArmInterestScope(ctx, sessionID, legacy, nil); err != nil {
		t.Fatalf("arm the unproved role reservation: %v", err)
	}
	if err := registry.CancelInterestScope(ctx, sessionID, legacy, nil); err != nil {
		t.Fatalf("clear the concluded unproved role reservation: %v", err)
	}
	if deleted, err := registry.reapInterest(ctx, sessionID, row.UpdatedAt, true); !deleted || err != nil {
		t.Fatalf("reap resolved placeholder at its eligibility boundary: deleted %t, error %v", deleted, err)
	}
	if _, marker, err := registry.FromLeader(ctx, sessionID); marker <= revision || !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("resolved placeholder delete marker = %d after reservation %d, error %v", marker, revision, err)
	}
}

func TestOrdinaryRemovalReadsPastCachedScopeReservation(t *testing.T) {
	ctx := t.Context()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	registration, err := openOnScanClock(t, ctx, conn, WithReplicas(1))
	if err != nil {
		t.Fatal(err)
	}
	removal, err := openOnScanClock(t, ctx, conn, WithReplicas(1))
	if err != nil {
		t.Fatal(err)
	}
	if err := removal.WaitForCacheReady(ctx); err != nil {
		t.Fatal(err)
	}
	const sessionID = "ses_remove_after_scope_reservation"
	const removed = "notifications.team.scope-old"
	const kept = "notifications.team.scope-kept"
	generation, err := registration.BeginInterestScope(ctx, sessionID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := registration.ArmInterestScope(ctx, sessionID, generation, nil); err != nil {
		t.Fatal(err)
	}
	_, markerRevision, err := removal.FromLeader(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	removal.StopWatch()
	plan, err := registration.PlanInterestAfterConflict(ctx, sessionID, []string{removed, kept})
	if err != nil {
		t.Fatal(err)
	}
	item := Interest{SessionID: sessionID, MachineID: "new-machine"}
	if _, _, err := registration.UpsertPlanned(ctx, item, plan.WithInterestScope(generation), nil); err != nil {
		t.Fatal(err)
	}
	if err := registration.SettleInterestScope(ctx, sessionID, generation, nil); err != nil {
		t.Fatal(err)
	}
	row, revision, err := removal.readRow(ctx, sessionID, readCache)
	if err != nil || !row.ScopeOnly() || revision != markerRevision {
		t.Fatalf("removal cache = %+v at %d (%v), want scope-only row at %d", row, revision, err, markerRevision)
	}
	result, err := removal.Remove(ctx, sessionID, []string{removed}, RoleReleaseAuthority{}, nil)
	if err != nil || !slices.Equal(result.Removed, []string{removed}) {
		t.Fatalf("remove from the materialized interest: %+v (%v)", result, err)
	}
	after, _, err := registration.FromLeader(ctx, sessionID)
	if err != nil || !slices.Equal(after.Topics, []string{kept}) {
		t.Fatalf("materialized interest after removal = %v (%v), want only %s", after.Topics, err, kept)
	}
}
