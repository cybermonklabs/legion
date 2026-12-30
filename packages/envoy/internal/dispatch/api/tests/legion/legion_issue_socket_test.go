//go:build testhooks

package legion_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestAnIssuesLegionLiveViewAloneRefusesAnIssueThatIsNotAString(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{}, nil)
	apitest.SeedHubSettings(t, rig.Database)
	subscribe := func(t *testing.T, sub, view string) *testserver.SocketClient {
		t.Helper()
		client := rig.DialBuild(t, "dev", apitest.AsUser("alice"))
		client.SendText(t, []byte(`{"type":"subscribe","sub":"`+sub+`","view":`+view+`}`))
		return client
	}
	for _, issue := range []struct{ what, member string }{
		{"no issue", ``},
		{"a string issue", `,"issue":"INFRA-7"`},
		{"the issue 7", `,"issue":7`},
		{"an issue that is an object", `,"issue":{"key":"INFRA-7"}`},
	} {
		t.Run("an events view with "+issue.what+" starts the feed", func(t *testing.T) {
			testserver.EventsStart(t, subscribe(t, "e", `{"kind":"events"`+issue.member+`}`), "e")
		})
		t.Run("a pipeline view with "+issue.what+" is answered its snapshot", func(t *testing.T) {
			subscribe(t, "p", `{"kind":"pipeline"`+issue.member+`}`).Snapshot(t, "p")
		})
	}
	for _, issue := range []struct{ what, member string }{
		{"the issue 7", `7`},
		{"an issue that is an object", `{"key":"INFRA-7"}`},
	} {
		t.Run("a legion_issue view of "+issue.what+" is refused in its own words", func(t *testing.T) {
			refusal := subscribe(t, "i", `{"kind":"legion_issue","issue":`+issue.member+`}`).Refusal(t, "i", "INVALID_FRAME")
			if !strings.HasPrefix(refusal.Message, "a legion_issue view") {
				t.Errorf("the refusal says %q, want the legion_issue kind's own words, not the decode's", refusal.Message)
			}
		})
	}
}

const issueViewBob = "bob@example.com"

type issueViewWorld struct {
	rig        *testserver.LiveSocketRig
	hub        *testserver.HubRig
	alice, bob *testserver.SocketClient
}

func newIssueViewWorld(t *testing.T) *issueViewWorld {
	t.Helper()
	clock := clocktest.New(time.Now().UTC())
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{Clock: clock}, nil)
	world := &issueViewWorld{rig: rig, hub: rig.HubOnClock(clock)}
	apitest.SeedLegionProjects(t, rig.Handler, "LIVE", "VAULT")
	apitest.NameLegionDaemon(t, rig.Handler, "LIVE", "http://legion-live.invalid:13370")
	apitest.SeedLegionIssue(t, rig.Database, "LIVE", 1, "The issue the pages show", "a", nil, "")
	apitest.SeedLegionIssue(t, rig.Database, "VAULT", 1, "The issue that blocks it", "a", nil, "")
	now := clock.Now()
	apitest.SeedLegionObservation(t, rig.Database, "LIVE", "LIVE-1", legion.FieldPhase, `"planning"`, now)
	apitest.SeedLegionObservation(t, rig.Database, "LIVE", legion.AdmissionKey, legion.FieldAdmission,
		`{"cap": 2, "active": [], "waiting": [], "blocked": [{"issue": "LIVE-1", "blockedBy": ["VAULT-1"]}]}`, now)
	apitest.SeedLegionRead(t, rig.Database, "LIVE", now, "")
	testserver.SeedMember(t, rig.Database, world.hub.Deps, issueViewBob, "full", "")
	return world
}

func (world *issueViewWorld) openBoth(t *testing.T) {
	t.Helper()
	open := func(login string) *testserver.SocketClient {
		client := world.rig.DialBuild(t, "dev", apitest.AsUser(login))
		client.Send(t, testserver.DeliverySubscribe("issue", legionIssueSubscription("LIVE-1")))
		requireIssueBlockers(t, login+"'s first snapshot", client, "issue", []string{"VAULT-1"})
		return client
	}
	world.alice = open("alice")
	world.hub.SettleConnected(t)
	world.hub.SettlePastQuiet(t)
	world.bob = open(issueViewBob)
}

func requireIssueBlockers(t *testing.T, what string, client *testserver.SocketClient, sub string, want []string) {
	t.Helper()
	body := client.Snapshot(t, sub).Body
	if state := apitest.DecodeLegionIssue(t, body).State; state == nil || !slices.Equal(state.BlockedBy, want) {
		t.Fatalf("%s of LIVE-1 is %s, want it blocked by %v", what, body, want)
	}
}

func (world *issueViewWorld) recordPhase(t *testing.T, phase string) {
	t.Helper()
	mark, now := world.hub.Mark(), world.hub.Clock.Now()
	apitest.SeedLegionObservation(t, world.rig.Database, "LIVE", "LIVE-1", legion.FieldPhase, `"`+phase+`"`, now)
	apitest.SeedLegionRead(t, world.rig.Database, "LIVE", now, "")
	apitest.NotifyChannel(t, world.rig.Database, legion.StateChannel, "LIVE")
	world.hub.WaitFor(t, mark, "the hub to route the notification of LIVE's state", notified(legion.StateChannel, "LIVE"))
	world.hub.PassQuiet(t)
}

// TestAnOpenIssuesLegionViewIsRefusedToAReaderWhoLosesItsProject: alice and bob, two full members,
// hold live legion_issue views of LIVE-1 over real sockets, and bob holds one of LIVE-2, an issue
// that does not exist, which is refused NOT_FOUND. Bob then loses LIVE: the public project becomes
// private, or bob is taken off the private project's access list, or the project he owns gets
// another owner. Nothing else changes and the hub owes nothing before it, so the change alone starts
// the recompute that refuses bob NOT_FOUND, in the words of the missing issue's refusal. LIVE-2 is
// then created and LIVE-1 changes its phase: alice, who still sees LIVE, is sent the phase, and
// bob's next frame is the refusal of his new subscription to LIVE-1, so he is sent nothing between
// the two, not even a second refusal of LIVE-2. Alice's view is made again as her own, with a new
// snapshot, only where LIVE was public before. Controls: mark only the change of visibility in
// applyEventLocked and bob is not refused in the two cases of a private project; drop recompute's
// call of holdLegionSubsLocked and he is refused in none; drop the condition on told there and he is
// told of LIVE-2's creation.
func TestAnOpenIssuesLegionViewIsRefusedToAReaderWhoLosesItsProject(t *testing.T) {
	t.Parallel()
	type step func(t *testing.T, world *issueViewWorld)
	hide := func(t *testing.T, world *issueViewWorld) {
		testserver.MakeProjectPrivate(t, world.rig.Database, world.hub.Deps, "LIVE")
	}
	list := func(login string) step {
		return func(t *testing.T, world *issueViewWorld) {
			testserver.SeedMember(t, world.rig.Database, world.hub.Deps, login, "full", "LIVE")
		}
	}
	give := func(login string) step {
		return func(t *testing.T, world *issueViewWorld) {
			apitest.AccessWrite(t, world.rig.Database, "give LIVE to "+login, func(tx pgx.Tx) error {
				_, _, err := access.SetOwner(t.Context(), tx, world.hub.Deps.Events, "LIVE", login, model.Actor{Kind: "user", ID: "alice"})
				return err
			})
		}
	}
	for _, tc := range []struct {
		name   string
		before []step
		lose   step
		moved  bool
	}{
		{name: "the public project becomes private", lose: hide, moved: true},
		{name: "bob is taken off the access list", before: []step{hide, list(issueViewBob)}, lose: func(t *testing.T, world *issueViewWorld) {
			apitest.AccessWrite(t, world.rig.Database, "take bob off LIVE's access list", func(tx pgx.Tx) error {
				_, _, err := access.RemovePrincipal(t.Context(), tx, world.hub.Deps.Events, "LIVE", access.PrincipalPerson, issueViewBob, model.Actor{Kind: "user", ID: "alice"})
				return err
			})
		}},
		{name: "bob's project gets another owner", before: []step{hide, list("alice"), give(issueViewBob)}, lose: give("alice")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			world := newIssueViewWorld(t)
			for _, prepare := range tc.before {
				prepare(t, world)
			}
			world.openBoth(t)
			world.bob.Send(t, testserver.DeliverySubscribe("missing", legionIssueSubscription("LIVE-2")))
			missing := world.bob.Refusal(t, "missing", "NOT_FOUND")
			world.hub.Settle(t)

			tc.lose(t, world)
			world.hub.PassQuiet(t)
			if lost := world.bob.Refusal(t, "issue", "NOT_FOUND"); lost.Message != missing.Message {
				t.Errorf("bob's view of the hidden LIVE-1 is refused with %q, want the missing LIVE-2's %q", lost.Message, missing.Message)
			}
			if tc.moved {
				requireIssueBlockers(t, "alice's snapshot after the loss", world.alice, "issue", []string{"VAULT-1"})
			}

			apitest.SeedLegionIssue(t, world.rig.Database, "LIVE", 2, "An issue bob asked for before it was made", "b", nil, "")
			world.recordPhase(t, "reviewing")
			delta := world.alice.Delta(t, "issue")
			var state apitest.WireLegionIssueState
			if err := json.Unmarshal(delta.Set["state"], &state); err != nil || state.Phase != "reviewing" {
				t.Fatalf("alice's delta sets %s (%v), want the phase reviewing", delta.Set, err)
			}
			world.hub.Settle(t)
			world.bob.Send(t, testserver.DeliverySubscribe("again", legionIssueSubscription("LIVE-1")))
			world.bob.Refusal(t, "again", "NOT_FOUND")
		})
	}
}

// TestAnOpenIssuesLegionViewWithholdsABlockerItsReaderLost: alice and bob hold live legion_issue
// views of LIVE-1, whose blocker is VAULT-1, while every project is public, and both snapshots name
// the blocker. VAULT becomes private with alice as its owner. A second view that bob opens on the
// same socket names no blocker, though the shared view still holds the body that names it. LIVE-1,
// which both still see, then changes its phase, and each is sent a snapshot of a view of their own:
// alice's names VAULT-1 and bob's names no blocker. Controls: have subscribeLive take the reader of
// an issue's view from liveSocketReader, which keeps what it read before the change, or drop
// WithHeldViewer in readLegionIssueView, and bob's second view names VAULT-1; drop the legion_issue
// condition of holdLegionSubsLocked's move and both are sent a delta of the shared view.
func TestAnOpenIssuesLegionViewWithholdsABlockerItsReaderLost(t *testing.T) {
	t.Parallel()
	world := newIssueViewWorld(t)
	world.openBoth(t)
	testserver.MakeProjectPrivate(t, world.rig.Database, world.hub.Deps, "VAULT")
	world.bob.Send(t, testserver.DeliverySubscribe("second", legionIssueSubscription("LIVE-1")))
	requireIssueBlockers(t, "bob's second view, opened after VAULT became private,", world.bob, "second", []string{})
	world.bob.Send(t, api.LiveUnsubscribe{Type: "unsubscribe", Sub: "second"})
	world.bob.Send(t, api.LiveUnsubscribe{Type: "unsubscribe"})
	world.bob.Refusal(t, "", "INVALID_FRAME")

	world.recordPhase(t, "reviewing")
	requireIssueBlockers(t, "alice's snapshot after VAULT became private", world.alice, "issue", []string{"VAULT-1"})
	requireIssueBlockers(t, "bob's snapshot after VAULT became private", world.bob, "issue", []string{})
}
