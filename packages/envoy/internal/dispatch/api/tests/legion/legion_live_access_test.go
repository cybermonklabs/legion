//go:build testhooks

package legion_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const issueViewGroup = "readers"

func (world *issueViewWorld) writeGroup(t *testing.T, members ...string) {
	t.Helper()
	apitest.AccessWrite(t, world.rig.Database, "write the group "+issueViewGroup, func(tx pgx.Tx) error {
		_, _, err := access.PutGroup(t.Context(), tx, world.hub.Deps.Events, issueViewGroup, issueViewAlice, members, model.Actor{Kind: "user", ID: issueViewAlice})
		return err
	})
}

func (world *issueViewWorld) hideBehindGroup(t *testing.T, members ...string) {
	t.Helper()
	world.hide(t, "LIVE")
	world.writeGroup(t, members...)
	apitest.AccessWrite(t, world.rig.Database, "name the group "+issueViewGroup+" on LIVE's access list", func(tx pgx.Tx) error {
		_, _, err := access.AddPrincipal(t.Context(), tx, world.hub.Deps.Events, "LIVE", access.PrincipalGroup, issueViewGroup, model.Actor{Kind: "user", ID: issueViewAlice})
		return err
	})
}

func visibilityReads(statements *storetest.StatementRecorder) int {
	n := 0
	for _, statement := range statements.Statements() {
		if statement == access.VisibleProjectsSQL {
			n++
		}
	}
	return n
}

// TestAReaderWhoLosesAnIssuesProjectByAnotherWriteIsRefusedAtOnce: alice and bob hold live views of
// LIVE-1. In two rows LIVE is private and names a group that holds bob, and the group is written again
// without him, which raises no event of LIVE, or is deleted. In the third LIVE is public, and bob
// becomes a restricted member, which raises no event at all. The hub's clock stands still, so no view is
// read again, and bob is refused NOT_FOUND all the same. LIVE-1 then changes its phase: alice is sent it,
// and bob's next frame is the refusal of a malformed frame of his own. Control: leave AccessWake nil and
// bob is refused in none of the three.
func TestAReaderWhoLosesAnIssuesProjectByAnotherWriteIsRefusedAtOnce(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		grouped bool
		lose    func(ctx context.Context, tx pgx.Tx, world *issueViewWorld) error
	}{
		{"the group is written without bob", true, func(ctx context.Context, tx pgx.Tx, world *issueViewWorld) error {
			_, _, err := access.PutGroup(ctx, tx, world.hub.Deps.Events, issueViewGroup, issueViewAlice, nil, model.Actor{Kind: "user", ID: issueViewAlice})
			return err
		}},
		{"the group is deleted", true, func(ctx context.Context, tx pgx.Tx, world *issueViewWorld) error {
			_, err := access.DeleteGroup(ctx, tx, world.hub.Deps.Events, issueViewGroup, model.Actor{Kind: "user", ID: issueViewAlice})
			return err
		}},
		{"bob becomes a restricted member", false, func(ctx context.Context, tx pgx.Tx, _ *issueViewWorld) error {
			_, err := access.SetMemberKind(ctx, tx, issueViewBob, model.MemberRestricted)
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			world := newIssueViewWorld(t)
			if row.grouped {
				world.hideBehindGroup(t, issueViewBob)
			}
			world.openBoth(t)
			world.hub.Settle(t)

			apitest.AccessWrite(t, world.rig.Database, row.name, func(tx pgx.Tx) error { return row.lose(t.Context(), tx, world) })
			world.bob.Refusal(t, "issue", "NOT_FOUND")

			world.recordPhase(t, "reviewing")
			requireIssueDelta(t, "alice's delta", world.alice, "reviewing", []string{"VAULT-1"})
			world.hub.Settle(t)
			world.bob.Send(t, api.LiveUnsubscribe{Type: "unsubscribe"})
			world.bob.Refusal(t, "", "INVALID_FRAME")
		})
	}
}

// TestAReaderWhoLosesAnIssuesProjectWhileNothingListensIsRefusedOnTheReconnect: bob sees LIVE-1 through
// a group, and the process's shared connection to Postgres is lost. The group is written without him, and
// its notification reaches no one: the hub takes the event of the group's change and sends bob nothing.
// The connection comes back and he is refused NOT_FOUND. Control: leave AccessWake nil and he is sent
// nothing.
func TestAReaderWhoLosesAnIssuesProjectWhileNothingListensIsRefusedOnTheReconnect(t *testing.T) {
	t.Parallel()
	world := newIssueViewWorld(t)
	world.hideBehindGroup(t, issueViewBob)
	world.openBoth(t)
	world.hub.Settle(t)

	redial := world.notices.Drop(t)
	world.writeGroup(t)
	world.hub.WaitForEventCursor(t, apitest.EventHead(t, world.rig.Database), "the group's change")
	world.bob.SentNothingUnread(t, "the group lost bob while nothing listened")
	redial()
	world.bob.Refusal(t, "issue", "NOT_FOUND")
}

// TestABurstOfAccessChangesOwesTheHubOneMoreCheck: alice and bob hold live views of LIVE-1, and OTHER,
// which neither view shows, changes its owner. The hub is held as it begins the check that this change
// owes, and OTHER changes its owner ten times more. While it is held the hub still takes the event of
// each change. Released, it ends that check and runs one more for the ten, and each check reads the
// projects of its two callers once. Control: call recheckLegionViews from receive as well and the hub
// reads them once more for each event.
func TestABurstOfAccessChangesOwesTheHubOneMoreCheck(t *testing.T) {
	t.Parallel()
	statements := &storetest.StatementRecorder{}
	world := newTracedIssueViewWorld(t, statements)
	apitest.SeedLegionProjects(t, world.rig.Handler, "OTHER")
	held := holdHubAt(t, world.hub.Hub, "access check begin")
	const burstEnds = "access_burst_ends"
	heard := make(chan struct{}, 1)
	world.notices.Hub.Handle(burstEnds, func(string) { heard <- struct{}{} })
	world.openBoth(t)
	world.hub.WaitFor(t, 0, "the check that the first LISTEN owes", testserver.NoteIs("access checked"))
	world.hub.Settle(t)

	give := func(login string) {
		apitest.AccessWrite(t, world.rig.Database, "give OTHER to "+login, func(tx pgx.Tx) error {
			_, _, err := access.SetOwner(t.Context(), tx, world.hub.Deps.Events, "OTHER", login, model.Actor{Kind: "user", ID: issueViewAlice})
			return err
		})
	}
	before, mark := visibilityReads(statements), world.hub.Mark()
	held.armed.Store(true)
	give(issueViewBob)
	testwait.Receive(t, "the hub to begin the first change's check", held.reached)
	for range 5 {
		give(issueViewAlice)
		give(issueViewBob)
	}
	world.hub.WaitForEventCursor(t, apitest.EventHead(t, world.rig.Database), "the burst's last change, while the check is held")
	apitest.NotifyChannel(t, world.rig.Database, burstEnds, "")
	testwait.Receive(t, "the shared connection to have heard the whole burst", heard)
	held.release()

	checked := testserver.NoteIs("access checked")
	testwait.Until(t, "the held check and the burst's own to end (checks ended)", func() (int, bool) {
		n := world.hub.Count(mark, checked)
		return n, n >= 2
	})
	world.hub.Settle(t)
	if n := world.hub.Count(mark, checked); n != 2 {
		t.Errorf("the hub ran %d checks for the first change and a burst of ten, want 2", n)
	}
	if n := visibilityReads(statements) - before; n != 4 {
		t.Errorf("the hub read its callers' projects %d times, want once for alice and once for bob in each of two checks", n)
	}
}

// TestALegionViewChecksItsOwnReadersWhereTheCheckOfAnAccessChangeFails: bob sees LIVE-1 through a group
// that is written without him, and the check that this change owes loses its database connection. No
// event marks his view, so only the failed check can have it read again: once the view's quiet period has
// passed, its own check refuses him NOT_FOUND. Control: drop recheckLegionViews's call of
// dirtyLegionViews and he is sent nothing.
func TestALegionViewChecksItsOwnReadersWhereTheCheckOfAnAccessChangeFails(t *testing.T) {
	t.Parallel()
	gate := storetest.NewStatementGate()
	world := newTracedIssueViewWorld(t, gate)
	world.hideBehindGroup(t, issueViewBob)
	world.openBoth(t)
	world.hub.WaitFor(t, 0, "the check that the first LISTEN owes", testserver.NoteIs("access checked"))
	world.hub.Settle(t)

	lost := make(chan struct{})
	gate.Arm(func(query pgx.TraceQueryStartData) bool { return query.SQL == access.VisibleProjectsSQL }, func(ctx context.Context, conn *pgx.Conn) {
		_ = conn.Close(ctx)
		close(lost)
	})
	mark := world.hub.Mark()
	world.writeGroup(t)
	testwait.Receive(t, "the check to lose its connection", lost)
	world.hub.WaitFor(t, mark, "the check that failed", testserver.NoteIs("access checked"))
	world.bob.SentNothingUnread(t, "the check of bob's access failed")
	world.hub.PassQuiet(t)
	world.bob.Refusal(t, "issue", "NOT_FOUND")
}

// TestABoardsReaderToldThatItsDaemonIsMissingIsToldTheLossOfItsProject: bob's live view of VAULT's board
// is refused LEGION_NOT_CONFIGURED, since VAULT names no daemon, and stays subscribed. The board is read
// again with the same answer, which he is not told twice. VAULT becomes private, and his next frame is
// PROJECT_NOT_FOUND. Control: have holdLegionSubsLocked send a refusal only to a subscriber who was told
// none and he is sent nothing.
func TestABoardsReaderToldThatItsDaemonIsMissingIsToldTheLossOfItsProject(t *testing.T) {
	t.Parallel()
	world := newIssueViewWorld(t)
	world.notices.Run(t)
	bob := world.rig.DialBuild(t, "dev", apitest.AsUser(issueViewBob))
	bob.Send(t, testserver.DeliverySubscribe("board", testserver.LegionView("VAULT")))
	bob.Refusal(t, "board", "LEGION_NOT_CONFIGURED")
	world.hub.SettleConnected(t)
	world.hub.SettlePastQuiet(t)

	world.hide(t, "VAULT")
	bob.Refusal(t, "board", "PROJECT_NOT_FOUND")
}

// TestABrowserAndATokenThatSeeAlikeHoldALegionViewEach: VAULT is private and hidden from bob, so his
// browser and his personal token that lists no project see the same projects. Each opens LIVE-1, and the
// hub holds a view for each: a grant can come between a view's check and its read, and what the browser
// then sees the token does not. Control: drop access.CallerKey from the key that forReader makes and the
// two share one view.
func TestABrowserAndATokenThatSeeAlikeHoldALegionViewEach(t *testing.T) {
	t.Parallel()
	world := newIssueViewWorld(t)
	world.hide(t, "VAULT")
	for who, credential := range map[string]http.Header{
		"browser": apitest.AsUser(issueViewBob),
		"token":   apitest.WithBearer(apitest.MintPersonalToken(t, world.rig.Handler, issueViewBob, "lists no project", nil).Token),
	} {
		client := world.rig.DialBuild(t, "dev", credential)
		client.Send(t, testserver.DeliverySubscribe("issue", legionIssueSubscription("LIVE-1")))
		requireIssueBlockers(t, "the snapshot of bob's "+who, client, "issue", []string{})
	}
	core.DeliveryHubMuForTest(world.hub.Hub).Lock()
	defer core.DeliveryHubMuForTest(world.hub.Hub).Unlock()
	if n := len(core.HubGenerationViewsForTest(core.DeliveryHubGenerationForTest(world.hub.Hub))); n != 2 {
		t.Errorf("the hub holds %d views of LIVE-1 for bob's browser and his token, want one for each", n)
	}
}

// TestAReaderWhoOpensAChangedLegionViewIsSentItAtOnce: alice holds a live view of LIVE-1, whose phase
// changes, so the view waits for its quiet time before it is read again. The hub's clock stands still,
// so that time never passes. Bob opens the same view: he is sent a snapshot with the new phase, and the
// same read sends alice the phase. Control: have answerJoinedLocked leave a dirty view as it is and bob
// is sent nothing.
func TestAReaderWhoOpensAChangedLegionViewIsSentItAtOnce(t *testing.T) {
	t.Parallel()
	world := newIssueViewWorld(t)
	open := func(login string) *testserver.SocketClient {
		client := world.rig.DialBuild(t, "dev", apitest.AsUser(login))
		client.Send(t, testserver.DeliverySubscribe("issue", legionIssueSubscription("LIVE-1")))
		return client
	}
	alice := open(issueViewAlice)
	alice.Snapshot(t, "issue")
	world.hub.SettleConnected(t)
	world.hub.SettlePastQuiet(t)

	world.markPhase(t, "reviewing")
	alice.SentNothingUnread(t, "the phase changed and the quiet time has not passed")
	bob := open(issueViewBob)
	body := bob.Snapshot(t, "issue").Body
	if state := apitest.DecodeLegionIssue(t, body).State; state == nil || state.Phase != "reviewing" {
		t.Errorf("bob's first snapshot of LIVE-1 is %s, want the phase reviewing", body)
	}
	requireIssueDelta(t, "alice's delta", alice, "reviewing", []string{"VAULT-1"})
}

// TestAReaderWhoIsGivenAnIssuesProjectHearsOfItAndIsServed: LIVE is private and bob's live view of
// LIVE-1 is refused NOT_FOUND. His event feed is open, and he is given LIVE: its access list names him, or
// a group that it names gets him as a member. The feed sends him the event of that change, which is all
// that tells his page to ask again, and the same subscription, sent again, is answered a snapshot. Control:
// have eventVisible withhold the event and he hears nothing.
func TestAReaderWhoIsGivenAnIssuesProjectHearsOfItAndIsServed(t *testing.T) {
	t.Parallel()
	for event, give := range map[string]func(t *testing.T, world *issueViewWorld){
		"project.access_changed": func(t *testing.T, world *issueViewWorld) {
			testserver.SeedMember(t, world.rig.Database, world.hub.Deps, issueViewBob, "full", "LIVE")
		},
		"access_group.changed": func(t *testing.T, world *issueViewWorld) { world.writeGroup(t, issueViewBob) },
	} {
		t.Run(event, func(t *testing.T) {
			t.Parallel()
			world := newIssueViewWorld(t)
			world.hideBehindGroup(t)
			world.notices.Run(t)
			bob := world.rig.DialBuild(t, "dev", apitest.AsUser(issueViewBob))
			bob.Send(t, testserver.DeliverySubscribe("issue", legionIssueSubscription("LIVE-1")))
			bob.Refusal(t, "issue", "NOT_FOUND")
			testserver.SubscribeEvents(t, bob, "feed", nil)

			give(t, world)
			testserver.EventOfType(t, bob, "feed", event)
			bob.Send(t, testserver.DeliverySubscribe("issue", legionIssueSubscription("LIVE-1")))
			requireIssueBlockers(t, "bob's snapshot once LIVE is his to see", bob, "issue", []string{"VAULT-1"})
		})
	}
}
