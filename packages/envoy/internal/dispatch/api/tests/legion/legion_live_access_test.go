//go:build testhooks

package legion_test

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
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
			world.bob.Send(t, apiaccess.LiveUnsubscribe{Type: "unsubscribe"})
			world.bob.Refusal(t, "", "INVALID_FRAME")
		})
	}
}

// TestAReaderWhoLosesAnIssuesProjectWhileNothingListensIsRefusedOnTheReconnect: bob sees LIVE-1 through
// a group, and the process's shared connection to Postgres is lost. The group is written without him, and
// its notification reaches no one. The process's own read of the event log, which needs no such
// connection, wakes the hub: it takes the event of the group's change and sends bob nothing.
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
	world.notices.Hub.Signal(events.EventsChannel)
	world.hub.WaitForEventCursor(t, apitest.EventHead(t, world.rig.Database), "the group's change")
	world.bob.SentNothingUnread(t, "the group lost bob while nothing listened")
	redial()
	world.bob.Refusal(t, "issue", "NOT_FOUND")
}

// TestABurstOfAccessChangesOwesTheHubOneMoreCheck: alice and bob hold live views of LIVE-1, and OTHER,
// which neither view shows, changes its owner. The hub is held as it begins the check that this change
// owes, and OTHER changes its owner ten times more. While it is held the hub still takes the event of
// each change. Released, it ends that check and runs one more for the ten, and each check reads the
// projects of its two callers once. Control: call recheckViews from receive as well and the hub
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
// passed, its own check refuses him NOT_FOUND. Control: drop recheckViews's call of
// dirtyAllLocked and he is sent nothing.
func TestALegionViewChecksItsOwnReadersWhereTheCheckOfAnAccessChangeFails(t *testing.T) {
	t.Parallel()
	gate := storetest.NewStatementGate()
	world := newTracedIssueViewWorld(t, gate)
	world.hideBehindGroup(t, issueViewBob)
	world.openBoth(t)
	world.hub.WaitFor(t, 0, "the check that the first LISTEN owes", testserver.NoteIs("access checked"))
	world.hub.Settle(t)

	lost := testserver.LoseNextAccessCheck(gate)
	mark := world.hub.Mark()
	world.writeGroup(t)
	testwait.Receive(t, "the check to lose its connection", lost)
	world.hub.WaitFor(t, mark, "the check that failed", testserver.NoteIs("access checked"))
	world.bob.SentNothingUnread(t, "the check of bob's access failed")
	world.hub.PassQuiet(t)
	world.bob.Refusal(t, "issue", "NOT_FOUND")
}

// TestALegionIssuesSubscriberWhoLosesItsProjectIsSentNothingMoreOfIt: bob, a restricted member named on
// the private VAULT, holds a live view of VAULT-4. His name is taken off VAULT's access list by a
// statement that raises no event, and VAULT's daemon records a new phase of VAULT-4, which marks the
// view. Its recompute reads his projects again and refuses him NOT_FOUND, with no frame of the new phase.
func TestALegionIssuesSubscriberWhoLosesItsProjectIsSentNothingMoreOfIt(t *testing.T) {
	t.Parallel()
	rig := testserver.NewStillHubRig(t, nil)
	key := seedVaultIssue(t, rig)
	testserver.SeedMember(t, rig.Database, rig.Deps, issueViewBob, "restricted", "VAULT")
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, "VAULT")
	conn := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(conn, readerFrame(t, rig, issueViewBob, legionIssueSub, key))
	if state := apitest.DecodeLegionIssue(t, conn.Snapshot(t, legionIssueSub).Body).State; state == nil || state.Phase != "planning" {
		t.Fatalf("bob's snapshot of %s holds the state %+v, want the phase planning while VAULT lists him", key, state)
	}
	rig.SettlePastQuiet(t)

	takeOffUnheard(t, rig.Database, "VAULT", issueViewBob)
	recordVaultPhase(t, rig, key, "reviewing")
	conn.Refusal(t, legionIssueSub, "NOT_FOUND")
	conn.Empty(t, "the refusal of a subscriber who lost VAULT")
}

func seedVaultIssue(t *testing.T, rig *testserver.HubRig) string {
	t.Helper()
	apitest.SeedLegionProjects(t, rig.Handler, "VAULT")
	apitest.NameLegionDaemon(t, rig.Handler, "VAULT", "http://legion-vault.invalid:13370")
	key := apitest.SeedLegionIssue(t, rig.Database, "VAULT", 4, "The issue that bob opens", "a", nil, "")
	now := rig.Clock.Now()
	apitest.SeedLegionObservation(t, rig.Database, "VAULT", key, legion.FieldPhase, `"planning"`, now)
	apitest.SeedLegionRead(t, rig.Database, "VAULT", now, "")
	return key
}

func recordVaultPhase(t *testing.T, rig *testserver.HubRig, key, phase string) {
	t.Helper()
	now := rig.Clock.Now()
	apitest.SeedLegionObservation(t, rig.Database, "VAULT", key, legion.FieldPhase, `"`+phase+`"`, now)
	apitest.SeedLegionRead(t, rig.Database, "VAULT", now, "")
	apitest.NotifyChannel(t, rig.Database, legion.StateChannel, "VAULT")
	rig.Clock.AwaitArmedAt(t, "the hub's timer for the view's recompute, due a quiet after the notification's mark", now.Add(core.ViewQuietForTest))
	rig.Clock.Advance(core.ViewQuietForTest)
}

// TestASubscriberWhoJoinsALegionViewWhileItRecomputesIsAnsweredOnlyOnceItsAccessIsRead: alice's live
// view of VAULT-4 recomputes after a new phase, and the recompute is held once it has read the body, as it
// reads the projects of the callers it is about to answer, which are alice's alone. Bob, a full member,
// joins the same view while it is held, and then becomes a restricted member whom no project lists.
// Released, the recompute answers alice its delta, and bob is refused NOT_FOUND with no frame of VAULT-4.
// Control: have joinedUncheckedLocked answer false and bob is sent a snapshot before his refusal.
func TestASubscriberWhoJoinsALegionViewWhileItRecomputesIsAnsweredOnlyOnceItsAccessIsRead(t *testing.T) {
	t.Parallel()
	reached, released := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(released) })
	var armed atomic.Bool
	gate := storetest.NewStatementGate()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Tracer: gate})
	rig := testserver.HubOn(t, handler, database, deps, testserver.NewStillHubClock(), func(hub *core.DeliveryHubForTest) {
		observe := (*core.DeliveryHubObserveForTest(hub))
		(*core.DeliveryHubObserveForTest(hub)) = func(note core.DeliveryHubNoteForTest) {
			observe(note)
			if core.DeliveryHubNoteWhatForTest(&note) == "recompute read" && armed.CompareAndSwap(true, false) {
				gate.Arm(func(query pgx.TraceQueryStartData) bool { return query.SQL == access.VisibleProjectsSQL }, func(context.Context, *pgx.Conn) {
					close(reached)
					<-released
				})
			}
		}
	})
	testcleanup.Add(t, release)
	key := seedVaultIssue(t, rig)
	testserver.SeedMember(t, rig.Database, rig.Deps, issueViewBob, "full", "")
	held := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(held, readerFrame(t, rig, "alice", "a", key))
	held.Snapshot(t, "a")
	rig.SettlePastQuiet(t)

	frame := readerFrame(t, rig, issueViewBob, "b", key)
	armed.Store(true)
	recordVaultPhase(t, rig, key, "reviewing")
	testwait.Receive(t, "the view's recompute to read whom it may answer", reached)
	joined := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(joined, frame)
	core.DeliveryHubMuForTest(rig.Hub).Lock()
	views := len(core.HubGenerationViewsForTest(core.DeliveryHubGenerationForTest(rig.Hub)))
	core.DeliveryHubMuForTest(rig.Hub).Unlock()
	if views != 1 {
		t.Fatalf("the hub holds %d views of %s, want bob to have joined alice's", views, key)
	}
	testserver.SeedMember(t, rig.Database, rig.Deps, issueViewBob, "restricted", "")
	release()

	held.Delta(t, "a")
	joined.Refusal(t, "b", "NOT_FOUND")
	joined.Empty(t, "the refusal of a subscriber who lost VAULT while the view recomputed")
}

func TestAPrivateProjectsLegionViewOpensForAMemberItListsAndNotForAnother(t *testing.T) {
	t.Parallel()
	const carol = "carol@example.com"
	world := newIssueViewWorld(t)
	apitest.NameLegionDaemon(t, world.rig.Handler, "VAULT", "http://legion-vault.invalid:13370")
	apitest.SeedLegionObservation(t, world.rig.Database, "VAULT", "VAULT-1", legion.FieldPhase, `"planning"`, world.hub.Clock.Now())
	testserver.SeedMember(t, world.rig.Database, world.hub.Deps, carol, "full", "VAULT")
	world.hide(t, "VAULT")
	world.notices.Run(t)

	bob := world.rig.DialBuild(t, "dev", apitest.AsUser(issueViewBob))
	bob.Send(t, testserver.DeliverySubscribe("missing", legionIssueSubscription("VAULT-99")))
	missing := bob.Refusal(t, "missing", "NOT_FOUND")
	bob.Send(t, testserver.DeliverySubscribe("issue", legionIssueSubscription("VAULT-1")))
	if hidden := bob.Refusal(t, "issue", "NOT_FOUND"); hidden.Message != missing.Message {
		t.Errorf("bob's view of the hidden VAULT-1 is refused with %q, want the missing VAULT-99's %q", hidden.Message, missing.Message)
	}

	listed := world.rig.DialBuild(t, "dev", apitest.AsUser(carol))
	listed.Send(t, testserver.DeliverySubscribe("issue", legionIssueSubscription("VAULT-1")))
	body := listed.Snapshot(t, "issue").Body
	if shown := apitest.DecodeLegionIssue(t, body); shown.Issue != "VAULT-1" || shown.State == nil || shown.State.Phase != "planning" {
		t.Errorf("carol's snapshot of VAULT-1 is %s, want the phase planning", body)
	}
	bob.Send(t, testserver.DeliverySubscribe("next", legionIssueSubscription("VAULT-99")))
	bob.Refusal(t, "next", "NOT_FOUND")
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
	world.notices.Run(t)
	open := func(login string) *testserver.SocketClient {
		client := world.rig.DialBuild(t, "dev", apitest.AsUser(login))
		client.Send(t, testserver.DeliverySubscribe("issue", legionIssueSubscription("LIVE-1")))
		return client
	}
	alice := open(issueViewAlice)
	alice.Snapshot(t, "issue")
	world.hub.Settle(t)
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

func readerFrame(t *testing.T, hub *testserver.HubRig, login, sub, key string) core.DeliverySubscriptionForTest {
	t.Helper()
	server, caller := api.DeliveryHubServerForTest(hub.Hub), model.BrowserActor(login)
	epoch := api.ServerSocketAccessForTest(server).Epoch()
	viewer, err := api.ServerViewerOfForTest(server, t.Context(), caller)
	if err != nil {
		t.Fatalf("read the projects %s sees: %v", login, err)
	}
	caller.Viewer = &viewer
	return core.DeliverySubscriptionForTest{Sub: sub, View: legionIssueSubscription(key), Caller: caller, ReaderEpoch: epoch}
}

// TestAnIssuesViewOpenedAfterALossIsReadWithThePresentAccess: the private VAULT lists bob, and its issue
// VAULT-1 blocks LIVE-1. A live view of LIVE-1 on bob's socket names the blocker. He is then taken off
// VAULT's access list by a statement that is not announced, as where the process's shared connection to
// Postgres is lost, and the same socket opens LIVE-1 once more. The snapshot of that view names no
// blocker. Control: have subscribeLive read an issue's caller with liveSocketReader, which keeps what the
// socket read before the loss, and the new view joins the first and is sent VAULT-1.
func TestAnIssuesViewOpenedAfterALossIsReadWithThePresentAccess(t *testing.T) {
	t.Parallel()
	world := newIssueViewWorld(t)
	world.hide(t, "VAULT")
	testserver.SeedMember(t, world.rig.Database, world.hub.Deps, issueViewBob, "full", "VAULT")
	bob := world.open(t, issueViewBob)
	world.hub.Settle(t)
	world.hub.SettlePastQuiet(t)

	takeOffUnheard(t, world.rig.Database, "VAULT", issueViewBob)
	bob.Send(t, testserver.DeliverySubscribe("again", legionIssueSubscription("LIVE-1")))
	requireIssueBlockers(t, "bob's snapshot after he lost VAULT", bob, "again", []string{})
}

// TestASubscriptionThatMissedTheCheckOfALossIsRefused: alice holds a live view of LIVE-1 and every
// project is public, so bob would share it. His access is read for a subscription, and before the hub
// takes it he becomes a restricted member and the check that this change owes ends without him. The hub
// then takes the subscription and refuses it NOT_FOUND. Control: have Subscribe answer it whatever its
// epoch and he is sent alice's snapshot.
func TestASubscriptionThatMissedTheCheckOfALossIsRefused(t *testing.T) {
	t.Parallel()
	world := newIssueViewWorld(t)
	world.notices.Run(t)
	world.open(t, issueViewAlice)
	world.hub.WaitFor(t, 0, "the check that the first LISTEN owes", testserver.NoteIs("access checked"))
	world.hub.Settle(t)
	world.hub.SettlePastQuiet(t)

	frame, mark := readerFrame(t, world.hub, issueViewBob, "issue", "LIVE-1"), world.hub.Mark()
	apitest.AccessWrite(t, world.rig.Database, "make bob a restricted member", func(tx pgx.Tx) error {
		_, err := access.SetMemberKind(t.Context(), tx, issueViewBob, model.MemberRestricted)
		return err
	})
	world.hub.WaitFor(t, mark, "the check of bob's loss, which does not know him", testserver.NoteIs("access checked"))
	bob := testserver.NewFakeLiveConn()
	world.hub.Hub.Subscribe(bob, frame)
	bob.Refusal(t, "issue", "NOT_FOUND")
}

// TestASubscriptionThatMissedARunningCheckIsReadWithItsPresentAccess: alice holds a live view of LIVE-1,
// which VAULT-1 blocks, and every project is public. Bob's access is read for a subscription, VAULT
// becomes private without him, and the check that this change owes is held once it has listed its
// callers, alice alone. The hub takes the subscription, and bob's first snapshot names no blocker.
// Control: have Subscribe answer it whatever its epoch and that snapshot names VAULT-1.
func TestASubscriptionThatMissedARunningCheckIsReadWithItsPresentAccess(t *testing.T) {
	t.Parallel()
	gate := storetest.NewStatementGate()
	world := newTracedIssueViewWorld(t, gate)
	world.notices.Run(t)
	world.open(t, issueViewAlice)
	world.hub.WaitFor(t, 0, "the check that the first LISTEN owes", testserver.NoteIs("access checked"))
	world.hub.Settle(t)
	world.hub.SettlePastQuiet(t)

	frame := readerFrame(t, world.hub, issueViewBob, "issue", "LIVE-1")
	reached, released := make(chan struct{}), make(chan struct{})
	testcleanup.Add(t, sync.OnceFunc(func() { close(released) }))
	gate.Arm(func(query pgx.TraceQueryStartData) bool { return query.SQL == access.VisibleProjectsSQL }, func(context.Context, *pgx.Conn) {
		close(reached)
		<-released
	})
	world.hide(t, "VAULT")
	testwait.Receive(t, "the check to read what alice sees", reached)
	bob := testserver.NewFakeLiveConn()
	world.hub.Hub.Subscribe(bob, frame)
	requireIssueBlockers(t, "bob's first snapshot once VAULT is private", bob, "issue", []string{})
}

// TestASlowCheckKeepsAReaderWhoHasTheProjectAgain: bob and carol see LIVE-1 through a group. The group is
// written without them, and the check that this change owes is held once it has read that the first of
// the two sees LIVE no more. The group is written with both again. Released, the check refuses neither:
// LIVE-1 changes its phase and each is sent it. Control: have subViewers return its first answer and
// the one who was read first is refused NOT_FOUND.
func TestASlowCheckKeepsAReaderWhoHasTheProjectAgain(t *testing.T) {
	t.Parallel()
	const carol = "carol@example.com"
	gate := storetest.NewStatementGate()
	world := newTracedIssueViewWorld(t, gate)
	testserver.SeedMember(t, world.rig.Database, world.hub.Deps, carol, "full", "")
	world.hideBehindGroup(t, issueViewBob, carol)
	world.notices.Run(t)
	readers := map[string]*testserver.SocketClient{"bob": world.open(t, issueViewBob), "carol": world.open(t, carol)}
	world.hub.WaitFor(t, 0, "the check that the first LISTEN owes", testserver.NoteIs("access checked"))
	world.hub.Settle(t)
	world.hub.SettlePastQuiet(t)

	reads, reached, released := 0, make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(released) })
	testcleanup.Add(t, release)
	gate.Arm(func(query pgx.TraceQueryStartData) bool {
		if query.SQL == access.VisibleProjectsSQL {
			reads++
		}
		return reads == 2
	}, func(context.Context, *pgx.Conn) {
		close(reached)
		<-released
	})
	mark := world.hub.Mark()
	world.writeGroup(t)
	testwait.Receive(t, "the check to have read one of the two", reached)
	epoch := api.ServerSocketAccessForTest(api.DeliveryHubServerForTest(world.hub.Hub)).Epoch()
	world.writeGroup(t, issueViewBob, carol)
	testwait.Receive(t, "the notification that both see LIVE again", epoch)
	release()
	testwait.Until(t, "the held check and the second change's own to end (checks ended)", func() (int, bool) {
		n := world.hub.Count(mark, testserver.NoteIs("access checked"))
		return n, n >= 2
	})

	world.recordPhase(t, "reviewing")
	for who, reader := range readers {
		requireIssueDelta(t, who+"'s delta", reader, "reviewing", []string{"VAULT-1"})
	}
}

// TestAnOldCheckLeavesASubscriptionThatItDidNotList: bob's first tab shows LIVE-1, which he sees through a
// group. The group is written without him, and the check that this change owes is held once it has read
// that he sees LIVE no more. He is then named on LIVE by a statement that is not announced, as where the
// notification is still on its way, and his second tab opens the same view with the access that he has
// now. Released, the check says nothing to the second tab and has the view read again for it, and the
// tab is sent LIVE-1's next phase. Controls: have holdSubsLocked take the answer of any listed
// subscription of the same caller and the second tab is refused NOT_FOUND; drop holdSubs's call of
// joinedUncheckedLocked and the view is not read again.
func TestAnOldCheckLeavesASubscriptionThatItDidNotList(t *testing.T) {
	t.Parallel()
	held := apitest.NewHeldStatement(t, access.VisibleProjectsSQL)
	world := newTracedIssueViewWorld(t, held)
	world.hideBehindGroup(t, issueViewBob)
	world.notices.Run(t)
	world.open(t, issueViewBob)
	world.hub.WaitFor(t, 0, "the check that the first LISTEN owes", testserver.NoteIs("access checked"))
	world.hub.Settle(t)
	world.hub.SettlePastQuiet(t)

	held.Armed.Store(true)
	world.writeGroup(t)
	testwait.Receive(t, "the check to have read that bob sees LIVE no more", held.Reached)
	if _, err := world.rig.Database.Pool.Exec(t.Context(), `
		insert into project_access (project_key, principal_kind, principal, added_by)
		values ('LIVE', 'person', $1, '{"kind":"user","id":"alice@example.com"}')
	`, issueViewBob); err != nil {
		t.Fatalf("name bob on LIVE's access list with no notification: %v", err)
	}
	second := world.open(t, issueViewBob)
	mark := world.hub.Mark()
	held.Let()
	world.hub.WaitFor(t, mark, "the held check to end", testserver.NoteIs("access checked"))
	second.Send(t, apiaccess.LiveUnsubscribe{Type: "unsubscribe"})
	second.Refusal(t, "", "INVALID_FRAME")

	world.recordPhase(t, "reviewing")
	requireIssueDelta(t, "the second tab's delta", second, "reviewing", []string{"VAULT-1"})
	if world.hub.Count(mark, testserver.RecomputeBegin("subscribe")) == 0 {
		t.Error("the view was not read again for the subscription that the check had not listed")
	}
}

// TestALossIsToldWhileAccessKeepsChanging: bob sees LIVE-1 through a group that is written without him,
// and access changes again during each read of a caller's projects, so no answer of the check is still
// the present one when it ends. Bob is refused NOT_FOUND all the same. Control: drop the bound of
// subViewers and the check never ends, so he is sent nothing.
func TestALossIsToldWhileAccessKeepsChanging(t *testing.T) {
	t.Parallel()
	gate := storetest.NewStatementGate()
	world := newTracedIssueViewWorld(t, gate)
	world.hideBehindGroup(t, issueViewBob)
	world.openBoth(t)
	world.hub.WaitFor(t, 0, "the check that the first LISTEN owes", testserver.NoteIs("access checked"))
	world.hub.Settle(t)

	changes := api.ServerSocketAccessForTest(api.DeliveryHubServerForTest(world.hub.Hub))
	gate.Arm(func(query pgx.TraceQueryStartData) bool {
		if query.SQL == access.VisibleProjectsSQL {
			changes.Invalidate()
		}
		return false
	}, func(context.Context, *pgx.Conn) {})
	world.writeGroup(t)
	world.bob.Refusal(t, "issue", "NOT_FOUND")
}

// TestAReaderWhoLeavesAPrivateProjectWhileACheckMovesThemIsSentNothingOfIt: VAULT is private, and its
// issue VAULT-1 blocks LIVE-1, which bob's live view does not name. Bob comes onto VAULT's access list, and
// the check that this owes has read what he sees when he opens a second page, whose view names VAULT-1, and
// is taken off the list again. That check then moves his first page into the view of the second, and its next
// frame is a snapshot that does not name VAULT-1. Control: have moveSubLocked pass the epoch of that moment
// and the first page is sent the body kept there, which does.
func TestAReaderWhoLeavesAPrivateProjectWhileACheckMovesThemIsSentNothingOfIt(t *testing.T) {
	t.Parallel()
	view := legionIssueSubscription("LIVE-1")
	world := newIssueViewWorld(t)
	check := holdHubAt(t, world.hub.Hub, "readers read")
	world.hide(t, "VAULT")
	world.notices.Run(t)
	open := func(names bool) *testserver.SocketClient {
		page := world.rig.DialBuild(t, "dev", apitest.AsUser(issueViewBob))
		page.Send(t, testserver.DeliverySubscribe("view", view))
		if body := string(page.Snapshot(t, "view").Body); strings.Contains(body, "VAULT-1") != names {
			t.Fatalf("the first snapshot on bob's page names VAULT-1: %t, want %t: %s", !names, names, body)
		}
		return page
	}
	page := open(false)
	world.hub.WaitFor(t, 0, "the check that the first LISTEN owes", testserver.NoteIs("access checked"))
	world.hub.Settle(t)
	world.hub.SettlePastQuiet(t)

	by := model.Actor{Kind: "user", ID: issueViewAlice}
	check.armed.Store(true)
	apitest.AccessWrite(t, world.rig.Database, "list bob for VAULT", func(tx pgx.Tx) error {
		_, _, err := access.AddPrincipal(t.Context(), tx, world.hub.Deps.Events, "VAULT", access.PrincipalPerson, issueViewBob, by)
		return err
	})
	testwait.Receive(t, "the check that bob's place on VAULT's list owes", check.reached)
	open(true)
	epoch := api.ServerSocketAccessForTest(world.rig.Served).Epoch()
	apitest.AccessWrite(t, world.rig.Database, "take bob off VAULT's list", func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(t.Context(), tx, world.hub.Deps.Events, "VAULT", access.PrincipalPerson, issueViewBob, by)
		return err
	})
	testwait.Receive(t, "the sockets to hear that bob's access changed again", epoch)
	check.release()

	world.hub.Settle(t)
	world.hub.SettlePastQuiet(t)
	if body := string(page.Snapshot(t, "view").Body); strings.Contains(body, "VAULT-1") {
		t.Errorf("bob's first page is sent VAULT-1 after he left VAULT's list: %s", body)
	}
}

// TestAReaderWhoIsGivenAnIssuesProjectHearsOfItAndIsServed: LIVE is private and bob's live view of
// LIVE-1 is refused NOT_FOUND. His event feed is open, and he is given LIVE: its access list names him, or
// a group that it names gets him as a member. The feed sends him the event of that change, which is all
// that tells his page to ask again, and the same subscription, sent again, is answered a snapshot. Control:
// have seesEvent withhold the event and he hears nothing.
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
