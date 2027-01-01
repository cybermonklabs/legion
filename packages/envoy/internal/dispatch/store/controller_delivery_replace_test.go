package store_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/listenerwire"
)

var errCensusMoved = errors.New("the census moved")

type censusCheck struct {
	calls int
	err   error
}

func (c *censusCheck) stillCurrent(context.Context) error {
	c.calls++
	return c.err
}

type outboxRelease struct {
	Recorded        bool
	Worker, Session string
}

func readOutboxRelease(t *testing.T, db *store.Store) outboxRelease {
	t.Helper()
	var release outboxRelease
	require.NoError(t, db.Pool.QueryRow(t.Context(), `
		select outbox_released_at is not null, coalesce(outbox_released_worker, ''), coalesce(outbox_released_session, '')
		from public.controller_delivery_projection where singleton
	`).Scan(&release.Recorded, &release.Worker, &release.Session))
	return release
}

func releaseOutbox(t *testing.T, gate *store.ControllerDeliveryGate, worker, session string) {
	t.Helper()
	require.NoError(t, gate.RecordOutboxRelease(t.Context(), worker, bus.WorkerOutboxReleaseRequest{
		SessionID: session, Expected: controllerState(t, gate, session),
	}))
}

func TestRecordOutboxReleaseIsDurable(t *testing.T) {
	ctx := t.Context()
	db := store.OpenLatestMigratedTestStore(t)
	gate := store.NewControllerDeliveryGate(db.Pool)
	const role = "legion-test-controller"
	require.NoError(t, gate.Initialize(ctx, map[string]string{role: "session-a"}))
	require.Equal(t, outboxRelease{}, readOutboxRelease(t, db))

	state := controllerState(t, gate, "session-a")
	stale := state
	stale.Epoch++
	err := gate.RecordOutboxRelease(ctx, "worker-1", bus.WorkerOutboxReleaseRequest{SessionID: "session-a", Expected: stale})
	require.ErrorContains(t, err, "controller delivery state changed to epoch")
	require.Equal(t, outboxRelease{}, readOutboxRelease(t, db), "a refused witness must record no release")

	require.NoError(t, gate.RecordOutboxRelease(ctx, "worker-1", bus.WorkerOutboxReleaseRequest{SessionID: "session-a", Expected: state}))
	first := outboxRelease{Recorded: true, Worker: "worker-1", Session: "session-a"}
	require.Equal(t, first, readOutboxRelease(t, db))

	other := store.NewControllerDeliveryGate(storetest.SecondProcess(t, db).Pool)
	releaseOutbox(t, other, "worker-2", "session-b")
	require.Equal(t, first, readOutboxRelease(t, db), "a later release by another worker keeps the first")
}

func TestReplaceRefusesOnceAReleaseIsRecorded(t *testing.T) {
	ctx := t.Context()
	db := store.OpenLatestMigratedTestStore(t)
	gate := store.NewControllerDeliveryGate(db.Pool)
	const role = "legion-test-controller"
	require.NoError(t, gate.Initialize(ctx, map[string]string{role: "session-a"}))
	releaseOutbox(t, gate, "worker-1", "session-a")
	before := controllerState(t, gate, "session-a")
	digest, err := gate.MembershipDigest(ctx)
	require.NoError(t, err)

	other := store.NewControllerDeliveryGate(storetest.SecondProcess(t, db).Pool)
	check := &censusCheck{}
	_, err = other.Replace(ctx, map[string]string{role: "session-b"}, false, check.stillCurrent)
	require.ErrorIs(t, err, store.ErrControllerProjectionReleased)
	require.Zero(t, check.calls)
	require.Equal(t, before, controllerState(t, gate, "session-a"))
	require.False(t, controllerState(t, gate, "session-b").Controller)
	after, err := gate.MembershipDigest(ctx)
	require.NoError(t, err)
	require.Equal(t, digest, after)
}

func TestReplaceMakesEarlierPermitsStale(t *testing.T) {
	ctx := t.Context()
	gate := store.NewControllerDeliveryGate(store.OpenLatestMigratedTestStore(t).Pool)
	const role = "legion-test-controller"
	require.NoError(t, gate.Initialize(ctx, map[string]string{role: "session-a"}))
	oldHolder := controllerState(t, gate, "session-a")
	newHolder := controllerState(t, gate, "session-b")
	unchanged := controllerState(t, gate, "session-c")
	settled := bus.DeliveryPermit{ID: "settled-before-replace", Sequence: 11}
	require.NoError(t, gate.Reserve(ctx, "session-b", newHolder.Epoch, settled))
	require.NoError(t, gate.FinishReservation(ctx, settled, bus.DeliveryPermitCommitted))

	check := &censusCheck{}
	result, err := gate.Replace(ctx, map[string]string{role: "session-b"}, false, check.stillCurrent)
	require.NoError(t, err)
	require.Equal(t, 1, check.calls)
	require.Equal(t, []string{"session-a", "session-b"}, result.ChangedSessions)
	require.Equal(t, store.ControllerMembershipDigest(map[string]string{role: "session-b"}), result.MembershipDigest)

	oldNow := controllerState(t, gate, "session-a")
	newNow := controllerState(t, gate, "session-b")
	require.False(t, oldNow.Controller)
	require.True(t, newNow.Controller)
	require.Greater(t, oldNow.Epoch, oldHolder.Epoch)
	require.Greater(t, newNow.Epoch, newHolder.Epoch)
	require.Equal(t, unchanged, controllerState(t, gate, "session-c"))
	require.ErrorIs(t, gate.Reserve(ctx, "session-b", newHolder.Epoch, bus.DeliveryPermit{ID: "new-holder-after", Sequence: 12}), store.ErrControllerDeliveryStale)
	require.ErrorIs(t, gate.Reserve(ctx, "session-a", oldHolder.Epoch, bus.DeliveryPermit{ID: "old-holder-after", Sequence: 13}), store.ErrControllerDeliveryStale)
	require.NoError(t, gate.Reserve(ctx, "session-a", oldNow.Epoch, bus.DeliveryPermit{ID: "old-holder-current", Sequence: 14}))
}

func TestReplaceRefusesWhileAClaimChangeIsPending(t *testing.T) {
	ctx := t.Context()
	gate := store.NewControllerDeliveryGate(store.OpenLatestMigratedTestStore(t).Pool)
	const role = "legion-test-controller"
	require.NoError(t, gate.Initialize(ctx, map[string]string{role: "session-a"}))
	before := controllerState(t, gate, "session-a")
	change := listenerwire.ControllerClaimChange{
		ID: "pending-change", Role: role, Key: role, OldHolder: "session-a", NewHolder: "session-b", Revision: 3,
		Value: []byte(`{"holder_session_id":"session-b"}`),
	}
	_, err := gate.BeginClaimChange(ctx, change)
	require.NoError(t, err)
	pendingA := controllerState(t, gate, "session-a")

	for _, holders := range []map[string]string{{role: "session-b"}, {role: "session-a"}} {
		check := &censusCheck{}
		_, err = gate.Replace(ctx, holders, false, check.stillCurrent)
		require.ErrorIs(t, err, store.ErrControllerProjectionBusy, "replace %v", holders)
		require.Zero(t, check.calls)
	}
	require.Equal(t, pendingA, controllerState(t, gate, "session-a"))
	require.Equal(t, before.Epoch, pendingA.Epoch)
	require.False(t, controllerState(t, gate, "session-b").Controller)

	require.NoError(t, gate.CompleteClaimChange(ctx, role, change.ID, "session-b"))
	_, err = gate.Replace(ctx, map[string]string{role: "session-b"}, false, (&censusCheck{}).stillCurrent)
	require.NoError(t, err, "a completed claim change must not refuse the replacement")
}

func TestReplaceRefusesAnUnresolvedReservationOfAChangedSession(t *testing.T) {
	ctx := t.Context()
	gate := store.NewControllerDeliveryGate(store.OpenLatestMigratedTestStore(t).Pool)
	const role = "legion-test-controller"
	require.NoError(t, gate.Initialize(ctx, map[string]string{role: "session-a"}))
	newHolder := controllerState(t, gate, "session-b")
	permit := bus.DeliveryPermit{ID: "unresolved-for-new-holder", Sequence: 21}
	require.NoError(t, gate.Reserve(ctx, "session-b", newHolder.Epoch, permit))

	check := &censusCheck{}
	_, err := gate.Replace(ctx, map[string]string{role: "session-b"}, false, check.stillCurrent)
	require.ErrorIs(t, err, store.ErrControllerProjectionBusy)
	require.Zero(t, check.calls)
	require.Equal(t, newHolder, controllerState(t, gate, "session-b"))
	require.True(t, controllerState(t, gate, "session-a").Controller)

	require.NoError(t, gate.FinishReservation(ctx, permit, bus.DeliveryPermitCanceled))
	_, err = gate.Replace(ctx, map[string]string{role: "session-b"}, false, check.stillCurrent)
	require.NoError(t, err, "a resolved reservation must not refuse the replacement")
	require.True(t, controllerState(t, gate, "session-b").Controller)
}

func TestReplaceIgnoresAnUnresolvedReservationOfAnUnchangedSession(t *testing.T) {
	ctx := t.Context()
	gate := store.NewControllerDeliveryGate(store.OpenLatestMigratedTestStore(t).Pool)
	const moved, kept = "legion-moved-controller", "legion-kept-controller"
	require.NoError(t, gate.Initialize(ctx, map[string]string{moved: "session-a", kept: "session-k"}))
	bystander := controllerState(t, gate, "session-c")
	keptHolder := controllerState(t, gate, "session-k")
	permit := bus.DeliveryPermit{ID: "unresolved-for-bystander", Sequence: 31}
	require.NoError(t, gate.Reserve(ctx, "session-c", bystander.Epoch, permit))

	result, err := gate.Replace(ctx, map[string]string{moved: "session-b", kept: "session-k"}, false, (&censusCheck{}).stillCurrent)
	require.NoError(t, err)
	require.Equal(t, []string{"session-a", "session-b"}, result.ChangedSessions)
	require.Equal(t, bystander, controllerState(t, gate, "session-c"))
	require.Equal(t, keptHolder, controllerState(t, gate, "session-k"))
	require.NoError(t, gate.FinishReservation(ctx, permit, bus.DeliveryPermitCanceled), "the bystander's reservation must stay open")
}

func TestReplaceRefusesWhenTheCensusIsNoLongerCurrent(t *testing.T) {
	ctx := t.Context()
	const role = "legion-test-controller"
	t.Run("nothing installed", func(t *testing.T) {
		db := store.OpenLatestMigratedTestStore(t)
		gate := store.NewControllerDeliveryGate(db.Pool)
		check := &censusCheck{err: errCensusMoved}
		_, err := gate.Replace(ctx, map[string]string{role: "session-a"}, false, check.stillCurrent)
		require.ErrorIs(t, err, errCensusMoved)
		require.Equal(t, 1, check.calls)
		_, err = gate.State(ctx, "session-a")
		require.ErrorIs(t, err, store.ErrControllerDeliveryUninitialized)
		var memberships int
		require.NoError(t, db.Pool.QueryRow(ctx, `select count(*) from public.controller_delivery_memberships`).Scan(&memberships))
		require.Zero(t, memberships)
	})
	t.Run("installed", func(t *testing.T) {
		gate := store.NewControllerDeliveryGate(store.OpenLatestMigratedTestStore(t).Pool)
		require.NoError(t, gate.Initialize(ctx, map[string]string{role: "session-a"}))
		oldHolder := controllerState(t, gate, "session-a")
		newHolder := controllerState(t, gate, "session-b")
		check := &censusCheck{err: errCensusMoved}
		_, err := gate.Replace(ctx, map[string]string{role: "session-b"}, false, check.stillCurrent)
		require.ErrorIs(t, err, errCensusMoved)
		require.Equal(t, 1, check.calls)
		require.Equal(t, oldHolder, controllerState(t, gate, "session-a"))
		require.Equal(t, newHolder, controllerState(t, gate, "session-b"))
	})
}

func TestReplaceInstallsWhenNothingIsInstalled(t *testing.T) {
	ctx := t.Context()
	gate := store.NewControllerDeliveryGate(store.OpenLatestMigratedTestStore(t).Pool)
	const role, vacant = "legion-test-controller", "legion-vacant-controller"
	check := &censusCheck{}
	result, err := gate.Replace(ctx, map[string]string{role: "session-a", vacant: ""}, false, check.stillCurrent)
	require.NoError(t, err)
	require.Equal(t, 1, check.calls)
	want := store.ControllerMembershipDigest(map[string]string{role: "session-a"})
	require.Equal(t, want, result.MembershipDigest)
	stored, err := gate.MembershipDigest(ctx)
	require.NoError(t, err)
	require.Equal(t, want, stored)
	installed := controllerState(t, gate, "session-a")
	require.True(t, installed.Controller)
	require.False(t, installed.Pending)
	require.NoError(t, gate.Reserve(ctx, "session-b", controllerState(t, gate, "session-b").Epoch, bus.DeliveryPermit{ID: "after-install", Sequence: 41}))
}

func TestReplaceRefusesASecondInstallWhenFirstInstallOnly(t *testing.T) {
	ctx := t.Context()
	gate := store.NewControllerDeliveryGate(store.OpenLatestMigratedTestStore(t).Pool)
	const role = "legion-test-controller"
	_, err := gate.Replace(ctx, map[string]string{role: "session-a"}, true, (&censusCheck{}).stillCurrent)
	require.NoError(t, err)
	installed := controllerState(t, gate, "session-a")

	check := &censusCheck{}
	_, err = gate.Replace(ctx, map[string]string{role: "session-b"}, true, check.stillCurrent)
	require.ErrorIs(t, err, store.ErrControllerProjectionInstalled)
	require.Zero(t, check.calls)
	require.Equal(t, installed, controllerState(t, gate, "session-a"))
	require.False(t, controllerState(t, gate, "session-b").Controller)
}

func TestMembershipDigestIsOrderFree(t *testing.T) {
	ctx := t.Context()
	sum := sha256.Sum256([]byte("role-a=session-1\nrole-b=session-2\n"))
	want := hex.EncodeToString(sum[:])
	require.Equal(t, want, store.ControllerMembershipDigest(map[string]string{"role-b": "session-2", "role-a": "session-1"}))
	require.Equal(t, want, store.ControllerMembershipDigest(map[string]string{"role-a": "session-1", "role-b": "session-2", "role-c": ""}))
	require.NotEqual(t, want, store.ControllerMembershipDigest(map[string]string{"role-a": "session-2", "role-b": "session-1"}))

	first := store.NewControllerDeliveryGate(store.OpenLatestMigratedTestStore(t).Pool)
	require.NoError(t, first.Initialize(ctx, map[string]string{"role-b": "session-2", "role-a": "session-1"}))
	second := store.NewControllerDeliveryGate(store.OpenLatestMigratedTestStore(t).Pool)
	require.NoError(t, second.Initialize(ctx, map[string]string{"role-a": "session-1"}))
	_, err := second.Replace(ctx, map[string]string{"role-a": "session-1", "role-b": "session-2"}, false, (&censusCheck{}).stillCurrent)
	require.NoError(t, err)
	for _, gate := range []*store.ControllerDeliveryGate{first, second} {
		digest, err := gate.MembershipDigest(ctx)
		require.NoError(t, err)
		require.Equal(t, want, digest)
	}
}
