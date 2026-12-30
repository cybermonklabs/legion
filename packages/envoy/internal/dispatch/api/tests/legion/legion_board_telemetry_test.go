//go:build testhooks

package legion_test

import (
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestABoardWithoutTheEventStoreShowsCurrentStateAndSaysTelemetryIsNotConfigured: a deployment
// with no telemetry reader answers the board from what Dispatch recorded alone. Each card shows its
// issue's phase, its holder (the slot and the roles in a turn) and when it entered its phase,
// which is legion_current.changed_at: INFRA-1 moved from planning to implementing at hour 2, and a
// later row repeating implementing at hour 3 moved its observed_at and not its changed_at, so the
// card's phase_since is hour 2. Where the numbers would be, the telemetry member says
// not_configured and "telemetry not configured", every list of it empty and not null, over the
// seven days up to the read.
func TestABoardWithoutTheEventStoreShowsCurrentStateAndSaysTelemetryIsNotConfigured(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.SeedLegionProjects(t, handler, "INFRA")
	apitest.NameLegionDaemon(t, handler, "INFRA", "http://legion-infra.invalid:13370")
	hour := func(hours int) time.Time { return time.Date(2026, 12, 21, hours, 0, 0, 0, time.UTC) }
	key := apitest.SeedLegionIssue(t, database, "INFRA", 1, "The implementer's root", "a", nil, "")
	apitest.SeedLegionObservation(t, database, "INFRA", key, legion.FieldPhase, `"planning"`, hour(1))
	apitest.SeedLegionObservation(t, database, "INFRA", key, legion.FieldPhase, `"implementing"`, hour(2))
	apitest.SeedLegionObservation(t, database, "INFRA", key, legion.FieldSlot, `0`, hour(2))
	apitest.SeedLegionObservation(t, database, "INFRA", key, legion.ClaimFieldPrefix+"implementer", `"working"`, hour(2))
	apitest.SeedLegionObservation(t, database, "INFRA", legion.AdmissionKey, legion.FieldAdmission, `{"cap": 2, "active": ["INFRA-1"], "waiting": [], "blocked": []}`, hour(2))
	apitest.SeedLegionObservation(t, database, "INFRA", key, legion.FieldPhase, `"implementing"`, hour(3))
	apitest.SeedLegionRead(t, database, "INFRA", hour(3), "")
	var observedAt, changedAt time.Time
	if err := database.Pool.QueryRow(t.Context(), `
		select observed_at, changed_at from legion_current where project = 'INFRA' and issue_key = $1 and field = $2
	`, key, legion.FieldPhase).Scan(&observedAt, &changedAt); err != nil {
		t.Fatalf("read INFRA-1's phase row: %v", err)
	}
	if !observedAt.Equal(hour(3)) || !changedAt.Equal(hour(2)) {
		t.Fatalf("INFRA-1's phase row observed at %s, changed at %s, want hour 3 and hour 2", observedAt, changedAt)
	}

	for _, version := range []string{"/api/v1", "/api/v2"} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, version+"/projects/INFRA/legion/board", nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s board: status=%d body=%s", version, response.Code, response.Body.String())
		}
		for _, empty := range []string{`"segments":[]`, `"stages":[]`, `"stage_stats":[]`, `"type_summaries":[]`} {
			if !strings.Contains(response.Body.String(), empty) {
				t.Errorf("%s board: the body holds no %s: %s", version, empty, response.Body.String())
			}
		}
		board := apitest.DecodeBody[core.LegionBoardResponseForTest](t, response)
		card := testserver.LegionCard(t, board, key)
		if card.Phase != legion.PhaseImplementing || card.Slot == nil || *card.Slot != 0 ||
			strings.Join(card.Roles, ",") != "implementer" || card.PhaseSince == nil || !card.PhaseSince.Equal(changedAt) {
			t.Errorf("%s board: card %+v, want implementing, slot 0, the implementer in a turn and phase_since %s (changed_at)", version, card, changedAt)
		}
		if keys := legionColumnKeys(t, board, legion.ColumnImplementing); strings.Join(keys, ",") != key {
			t.Errorf("%s board: the implementing column holds %v, want %s", version, keys, key)
		}
		numbers := board.Telemetry
		if numbers.State != core.TelemetryNotConfiguredForTest || numbers.Note == nil || *numbers.Note != "telemetry not configured" {
			t.Errorf("%s board: telemetry state %q note %v, want not_configured and \"telemetry not configured\"", version, numbers.State, numbers.Note)
		}
		if len(numbers.Segments)+len(numbers.Stages)+len(numbers.StageStats)+len(numbers.TypeSummaries) != 0 {
			t.Errorf("%s board: telemetry holds numbers %+v, want none without a reader", version, numbers)
		}
		if !numbers.Window.To.Equal(board.ComputedAt) || !numbers.Window.From.Equal(board.ComputedAt.AddDate(0, 0, -core.LegionBoardTelemetryDaysForTest)) {
			t.Errorf("%s board: window %+v, want the seven days up to computed_at %s", version, numbers.Window, board.ComputedAt)
		}
	}
}

// TestALimitedMemberIsRefusedAHiddenProjectsBoardAtBothDoors: a restricted member named on INFRA
// alone reads INFRA's board and is answered 404 PROJECT_NOT_FOUND for VAULT's, a private project
// that names them nowhere, at both versions of the route, as every other read of a hidden project
// is answered; and a live legion view of VAULT, held to the projects the same resolution reads
// (subscribeLive's viewerOf), is refused with the same code, while one of INFRA is answered its
// snapshot. VAULT's owner reads its board.
func TestALimitedMemberIsRefusedAHiddenProjectsBoardAtBothDoors(t *testing.T) {
	t.Parallel()
	rig := testserver.NewHubRig(t, nil)
	now := rig.Clock.Now()
	apitest.SeedLegionProjects(t, rig.Handler, "INFRA", "VAULT")
	for _, project := range []string{"INFRA", "VAULT"} {
		apitest.NameLegionDaemon(t, rig.Handler, project, "http://legion-"+strings.ToLower(project)+".invalid:13370")
		apitest.SeedLegionBoard(t, rig.Database, project, now)
	}
	const bob = "bob@example.com"
	testserver.SeedMember(t, rig.Database, rig.Deps, bob, "restricted", "INFRA")
	by := model.Actor{Kind: "user", ID: "alice"}
	apitest.AccessWrite(t, rig.Database, "make VAULT private", func(tx pgx.Tx) error {
		if _, _, err := access.SetOwner(t.Context(), tx, rig.Deps.Events, "VAULT", by.ID, by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(t.Context(), tx, rig.Deps.Events, "VAULT", model.ProjectPrivate, by)
		return err
	})

	for _, version := range []string{"/api/v1", "/api/v2"} {
		hidden := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, version+"/projects/VAULT/legion/board", nil, bob)
		if answer := apitest.DecodeBody[apitest.RefusalAnswer](t, hidden); hidden.Code != http.StatusNotFound || answer.Code != "PROJECT_NOT_FOUND" {
			t.Errorf("bob's GET %s VAULT board: status=%d body=%s, want 404 PROJECT_NOT_FOUND", version, hidden.Code, hidden.Body.String())
		}
		for _, read := range []struct{ login, project string }{{bob, "INFRA"}, {"alice", "VAULT"}} {
			seen := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, version+"/projects/"+read.project+"/legion/board", nil, read.login)
			if seen.Code != http.StatusOK {
				t.Errorf("%s's GET %s %s board: status=%d body=%s, want 200", read.login, version, read.project, seen.Code, seen.Body.String())
			}
		}
	}

	caller := model.BrowserActor(bob)
	viewer, err := api.ServerViewerOfForTest(api.DeliveryHubServerForTest(rig.Hub), t.Context(), caller)
	if err != nil {
		t.Fatalf("read the projects bob sees: %v", err)
	}
	conn := testserver.NewFakeLiveConn()
	if rig.Hub.Subscribe(conn, core.DeliverySubscriptionForTest{Sub: "vault", View: testserver.LegionView("VAULT"), Visible: viewer.Sees, Caller: caller}) {
		t.Fatal("bob's live view of VAULT's board was subscribed")
	}
	conn.Refusal(t, "vault", "PROJECT_NOT_FOUND")
	if !rig.Hub.Subscribe(conn, core.DeliverySubscriptionForTest{Sub: "infra", View: testserver.LegionView("INFRA"), Visible: viewer.Sees, Caller: caller}) {
		t.Fatal("bob's live view of INFRA's board was refused")
	}
	if snapshot := conn.Snapshot(t, "infra"); snapshot.Sub != "infra" {
		t.Fatalf("bob's live view of INFRA's board answered %+v, want its snapshot", snapshot)
	}
}

// TestALegionBoardsSubscriberWhoLosesItsProjectIsSentNothingMoreOfIt: a restricted member named on
// INFRA and on VAULT, a private project, holds a live view of VAULT's board. Their name is taken
// off VAULT's access list, which sends the page no frame of its own; the next record of VAULT's
// daemon moves the board, and its recompute reads the member's projects again before it answers
// them (recheckLegionSubs), so they are refused PROJECT_NOT_FOUND, as a fresh subscribe is, and
// sent no frame of the board's new state. Control: drop holdLegionSubsLocked's call from recompute
// and the member is sent the board's delta in place of the refusal.
func TestALegionBoardsSubscriberWhoLosesItsProjectIsSentNothingMoreOfIt(t *testing.T) {
	t.Parallel()
	rig := testserver.NewStillHubRig(t, nil)
	apitest.SeedLegionProjects(t, rig.Handler, "INFRA", "VAULT")
	for _, project := range []string{"INFRA", "VAULT"} {
		apitest.NameLegionDaemon(t, rig.Handler, project, "http://legion-"+strings.ToLower(project)+".invalid:13370")
		apitest.SeedLegionBoard(t, rig.Database, project, rig.Clock.Now())
	}
	const bob = "bob@example.com"
	testserver.SeedMember(t, rig.Database, rig.Deps, bob, "restricted", "INFRA")
	testserver.SeedMember(t, rig.Database, rig.Deps, bob, "restricted", "VAULT")
	by := model.Actor{Kind: "user", ID: "alice"}
	apitest.AccessWrite(t, rig.Database, "make VAULT private", func(tx pgx.Tx) error {
		if _, _, err := access.SetOwner(t.Context(), tx, rig.Deps.Events, "VAULT", by.ID, by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(t.Context(), tx, rig.Deps.Events, "VAULT", model.ProjectPrivate, by)
		return err
	})
	caller := model.BrowserActor(bob)
	viewer, err := api.ServerViewerOfForTest(api.DeliveryHubServerForTest(rig.Hub), t.Context(), caller)
	if err != nil {
		t.Fatalf("read the projects bob sees: %v", err)
	}
	if !slices.Contains(viewer.Sees, "VAULT") {
		t.Fatalf("bob sees %v, want VAULT among them before the removal", viewer.Sees)
	}
	conn := testserver.NewFakeLiveConn()
	if !rig.Hub.Subscribe(conn, core.DeliverySubscriptionForTest{Sub: "vault", View: testserver.LegionView("VAULT"), Visible: viewer.Sees, Caller: caller}) {
		t.Fatal("bob's live view of VAULT's board was refused while bob sees VAULT")
	}
	conn.Snapshot(t, "vault")
	rig.WaitFor(t, 0, "the listener's first connection", testserver.NoteIs("connected"))
	rig.SettlePastQuiet(t)

	apitest.AccessWrite(t, rig.Database, "take bob off VAULT's access list", func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(t.Context(), tx, rig.Deps.Events, "VAULT", access.PrincipalPerson, bob, by)
		return err
	})
	now := rig.Clock.Now()
	apitest.SeedLegionObservation(t, rig.Database, "VAULT", "VAULT-4", legion.FieldPhase, `"reviewing"`, now)
	apitest.SeedLegionRead(t, rig.Database, "VAULT", now, "")
	apitest.NotifyChannel(t, rig.Database, legion.StateChannel, "VAULT")
	rig.Clock.AwaitArmedAt(t, "the hub's timer for the board's recompute, due a quiet after the notification's mark", now.Add(core.ViewQuietForTest))
	rig.Clock.Advance(core.ViewQuietForTest)
	conn.Refusal(t, "vault", "PROJECT_NOT_FOUND")
	conn.Empty(t, "the refusal of a subscriber who lost VAULT")
}

// TestASubscriberWhoJoinsALegionBoardWhileItRecomputesIsAnsweredOnlyOnceItsAccessIsRead: alice's
// live view of VAULT's board recomputes after a record of VAULT's daemon; the recompute is held at
// its begin, after it took the subs whose callers' projects it reads. Bob, a restricted member
// named on VAULT, subscribes to the same view while it is held, and is then taken off VAULT's
// access list. Released, the recompute answers alice its delta and Bob nothing, since it read
// nothing of his projects, and marks the view again; the next recompute reads them and refuses him
// PROJECT_NOT_FOUND, so he is sent no frame of VAULT's board. Control: answer every sub of the view
// from the recompute (sendLocked in place of sendCheckedLocked) and Bob is sent the board's snapshot
// before his refusal.
func TestASubscriberWhoJoinsALegionBoardWhileItRecomputesIsAnsweredOnlyOnceItsAccessIsRead(t *testing.T) {
	t.Parallel()
	spec, refusal := core.ParseDeliveryLiveViewForTest(testserver.LegionView("VAULT"))
	if refusal == nil {
		refusal = core.DeliveryLiveSpecSeenByForTest(&spec, []string{"VAULT"})
	}
	if refusal != nil {
		t.Fatalf("read the legion view of VAULT: %+v", refusal)
	}
	reached, release := make(chan struct{}), make(chan struct{})
	var armed atomic.Bool
	rig := testserver.NewStillHubRig(t, func(hub *core.DeliveryHubForTest) {
		observe := (*core.DeliveryHubObserveForTest(hub))
		(*core.DeliveryHubObserveForTest(hub)) = func(note core.DeliveryHubNoteForTest) {
			observe(note)
			if core.DeliveryHubNoteWhatForTest(&note) == "recompute begin" && core.DeliveryHubNoteViewForTest(&note) == core.DeliveryLiveSpecKeyForTest(&spec) && armed.CompareAndSwap(true, false) {
				close(reached)
				<-release
			}
		}
	})
	apitest.SeedLegionProjects(t, rig.Handler, "VAULT")
	apitest.NameLegionDaemon(t, rig.Handler, "VAULT", "http://legion-vault.invalid:13370")
	apitest.SeedLegionBoard(t, rig.Database, "VAULT", rig.Clock.Now())
	const bob = "bob@example.com"
	testserver.SeedMember(t, rig.Database, rig.Deps, bob, "restricted", "VAULT")
	by := model.Actor{Kind: "user", ID: "alice"}
	apitest.AccessWrite(t, rig.Database, "make VAULT private", func(tx pgx.Tx) error {
		if _, _, err := access.SetOwner(t.Context(), tx, rig.Deps.Events, "VAULT", by.ID, by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(t.Context(), tx, rig.Deps.Events, "VAULT", model.ProjectPrivate, by)
		return err
	})
	caller := model.BrowserActor(bob)
	viewer, err := api.ServerViewerOfForTest(api.DeliveryHubServerForTest(rig.Hub), t.Context(), caller)
	if err != nil {
		t.Fatalf("read the projects bob sees: %v", err)
	}
	if !slices.Equal(viewer.Sees, []string{"VAULT"}) {
		t.Fatalf("bob sees %v, want VAULT alone, so his view is alice's", viewer.Sees)
	}

	held := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(held, testserver.SubscribeFrame("a", testserver.LegionView("VAULT")))
	held.Snapshot(t, "a")
	rig.WaitFor(t, 0, "the listener's first connection", testserver.NoteIs("connected"))
	rig.SettlePastQuiet(t)

	armed.Store(true)
	now := rig.Clock.Now()
	apitest.SeedLegionObservation(t, rig.Database, "VAULT", "VAULT-4", legion.FieldPhase, `"reviewing"`, now)
	apitest.SeedLegionRead(t, rig.Database, "VAULT", now, "")
	apitest.NotifyChannel(t, rig.Database, legion.StateChannel, "VAULT")
	rig.Clock.AwaitArmedAt(t, "the hub's timer for the board's recompute, due a quiet after the notification's mark", now.Add(core.ViewQuietForTest))
	rig.Clock.Advance(core.ViewQuietForTest)
	select {
	case <-reached:
	case <-time.After(time.Minute):
		t.Fatal("the board's recompute never began")
	}

	joined := testserver.NewFakeLiveConn()
	if !rig.Hub.Subscribe(joined, core.DeliverySubscriptionForTest{Sub: "b", View: testserver.LegionView("VAULT"), Visible: viewer.Sees, Caller: caller}) {
		t.Fatal("bob's live view of VAULT's board was refused while bob sees VAULT")
	}
	apitest.AccessWrite(t, rig.Database, "take bob off VAULT's access list", func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(t.Context(), tx, rig.Deps.Events, "VAULT", access.PrincipalPerson, bob, by)
		return err
	})
	close(release)

	held.Delta(t, "a")
	joined.Refusal(t, "b", "PROJECT_NOT_FOUND")
	joined.Empty(t, "the refusal of a subscriber who lost VAULT while the board recomputed")
}
