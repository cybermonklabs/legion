//go:build testhooks

package delivery_test

import (
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	limitedAlice = "alice@example.com"
	limitedBob   = "bob@example.com"
)

type limitedReaderRig struct {
	*testserver.LiveSocketRig
	hub     *testserver.HubRig
	notices *apitest.NoticeHub
	issue   string
}

func newLimitedReaderRig(t *testing.T) *limitedReaderRig {
	t.Helper()
	database := storetest.Open(t)
	apitest.SeedPeople(t, database, limitedAlice, limitedBob)
	notices := apitest.NewNoticeHub(database)
	clock := clocktest.New(core.NextUTCMidnightForTest(time.Now()).Add(-12 * time.Hour))
	served := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{
		Store: database, Notices: notices.Hub, Clock: clock, LiveSocketPingClock: clocktest.Held(), LiveSocketClock: clocktest.Held(),
	}, nil)
	rig := &limitedReaderRig{LiveSocketRig: served, hub: served.HubOnClock(clock), notices: notices}
	rig.issue = testserver.CreatePlainIssue(t, rig.Handler, "OPEN")
	testserver.SeedMember(t, database, *api.ServerDepsForTest(rig.Served), limitedBob, "full", "OPEN")
	apitest.SeedHubSettings(t, database)
	apitest.NameLegionDaemon(t, rig.Handler, "OPEN", "http://legion-open.internal:13370")
	apitest.SeedLegionObservation(t, database, "OPEN", rig.issue, legion.FieldPhase, `"admitted"`, clock.Now().Add(-time.Hour))
	apitest.UpsertPR(t, database, prNaming(1, clock.Now().Add(-2*time.Hour), rig.issue))
	return rig
}

func (rig *limitedReaderRig) views() map[string]core.DeliveryLiveView {
	now := rig.hub.Clock.Now()
	return map[string]core.DeliveryLiveView{
		"timeline": testserver.TimelineRange(now.Add(-48*time.Hour), now, ""),
		"measures": testserver.MeasuresRange(now.Add(-48*time.Hour), now, ""),
		"pipeline": testserver.LivePipelineView(&now),
	}
}

func (rig *limitedReaderRig) reconcileFails(t *testing.T, failure string) {
	t.Helper()
	if err := delivery.RecordReconcileError(t.Context(), rig.Database.Pool, failure); err != nil {
		t.Fatalf("record a reconcile error: %v", err)
	}
	rig.hub.WaitFreshnessHeard(t, "the hub to hear of the reconcile error", func(heard core.DeliveryFreshnessHeardForTest) bool {
		last := core.DeliveryFreshnessHeardLastErrorForTest(&heard)
		return last != nil && *last == failure
	})
	rig.hub.SettlePastQuiet(t)
}

func (rig *limitedReaderRig) limitBob(t *testing.T) {
	t.Helper()
	epoch := api.ServerSocketAccessForTest(rig.Served).Epoch()
	apitest.AccessWrite(t, rig.Database, "make bob a limited member", func(tx pgx.Tx) error {
		_, err := access.SetMemberKind(t.Context(), tx, limitedBob, model.MemberRestricted)
		return err
	})
	testwait.Receive(t, "the notice that bob is a limited member", epoch)
}

func requireNoFreshnessBeforeMarker(t *testing.T, client *testserver.SocketClient) {
	t.Helper()
	client.Send(t, api.LiveUnsubscribe{Type: "unsubscribe"})
	client.Refusal(t, "", "INVALID_FRAME")
}

func TestALimitedMemberIsRefusedEachDeliveryViewAndGetsNoFreshness(t *testing.T) {
	t.Parallel()
	rig := newLimitedReaderRig(t)
	rig.notices.Run(t)
	full, limited := rig.DialBuild(t, "dev", apitest.AsUser(limitedAlice)), rig.DialBuild(t, "dev", apitest.AsUser(limitedBob))
	rig.limitBob(t)
	for sub, view := range rig.views() {
		full.Send(t, testserver.DeliverySubscribe(sub, view))
		for answered := false; !answered; {
			_, answered = full.Next(t, "the full member's "+sub).(core.DeliveryLiveSnapshot)
		}
		rig.hub.SettleConnected(t)
		limited.Send(t, testserver.DeliverySubscribe(sub, view))
		limited.Refusal(t, sub, apicode.RestrictedMember.V1Name())
	}
	limited.Send(t, testserver.DeliverySubscribe("board", testserver.LegionView("OPEN")))
	limited.Snapshot(t, "board")
	limited.Send(t, testserver.DeliverySubscribe("issue", core.DeliveryLiveView{Kind: core.LegionIssueViewForTest, Issue: apitest.IssueMember(rig.issue)}))
	limited.Snapshot(t, "issue")
	rig.hub.SettlePastQuiet(t)
	rig.reconcileFails(t, "GitHub answered 502")
	requireNoFreshnessBeforeMarker(t, limited)
}

func TestOpenDeliveryViewsEndWhenTheirReaderBecomesALimitedMember(t *testing.T) {
	t.Parallel()
	rig := newLimitedReaderRig(t)
	rig.notices.Run(t)
	full, turning := rig.DialBuild(t, "dev", apitest.AsUser(limitedAlice)), rig.DialBuild(t, "dev", apitest.AsUser(limitedBob))
	views := rig.views()
	for sub, view := range views {
		for _, client := range []*testserver.SocketClient{full, turning} {
			client.Send(t, testserver.DeliverySubscribe(sub, view))
			for answered := false; !answered; {
				_, answered = client.Next(t, "the snapshot of "+sub).(core.DeliveryLiveSnapshot)
			}
			rig.hub.SettleConnected(t)
			rig.hub.SettlePastQuiet(t)
		}
	}
	turning.Send(t, testserver.DeliverySubscribe("board", testserver.LegionView("OPEN")))
	for answered := false; !answered; {
		_, answered = turning.Next(t, "the snapshot of the board").(core.DeliveryLiveSnapshot)
	}
	turning.Freshness(t, "bob's verdict beside the board")
	rig.hub.SettlePastQuiet(t)

	rig.limitBob(t)
	refused, moved := map[string]string{}, false
	for !moved || len(refused) < len(views) {
		switch frame := turning.Next(t, "the end of bob's Delivery views and the board of a limited member").(type) {
		case dispatchwire.LiveError:
			refused[frame.Sub] = frame.Code
		case core.DeliveryLiveSnapshot:
			moved = frame.Sub == "board"
		default:
			t.Fatalf("frame = %+v, want the end of a Delivery view or the board", frame)
		}
	}
	for sub := range views {
		if refused[sub] != apicode.RestrictedMember.V1Name() {
			t.Errorf("bob's %s is refused %q, want %s", sub, refused[sub], apicode.RestrictedMember.V1Name())
		}
	}

	apitest.UpsertPR(t, rig.Database, prNaming(2, rig.hub.Clock.Now().Add(-time.Hour), rig.issue))
	rig.hub.PassQuiet(t)
	for sent := false; !sent; {
		delta, ok := full.Next(t, "the full member's timeline after bob became a limited member").(core.DeliveryLiveDelta)
		sent = ok && delta.Sub == "timeline" && slices.Contains(testserver.LiveUpsertIDs(t, delta, "prs"), "acme/widgets#2")
	}
	rig.reconcileFails(t, "GitHub answered 503")

	now := rig.hub.Clock.Now()
	apitest.SeedLegionObservation(t, rig.Database, "OPEN", rig.issue, legion.FieldPhase, `"implementing"`, now)
	apitest.NotifyChannel(t, rig.Database, legion.StateChannel, "OPEN")
	rig.hub.Clock.AwaitArmedAt(t, "the board's recompute, due a quiet after the notification", now.Add(core.ViewQuietForTest))
	rig.hub.Clock.Advance(core.ViewQuietForTest)
	turning.Delta(t, "board")
	requireNoFreshnessBeforeMarker(t, turning)
}
