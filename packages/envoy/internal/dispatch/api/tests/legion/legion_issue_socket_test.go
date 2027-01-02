//go:build testhooks

package legion_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAnIssuesLegionLiveViewAloneRefusesAnIssueThatIsNotAString(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{}, nil)
	apitest.SeedLegionBoards(t, rig.Handler, rig.Database, time.Now(), "HUB")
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
		t.Run("a legion view with "+issue.what+" is answered its snapshot", func(t *testing.T) {
			subscribe(t, "b", `{"kind":"legion","project":"HUB"`+issue.member+`}`).Snapshot(t, "b")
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

const (
	issueViewAlice        = "alice@example.com"
	issueViewBob          = "bob@example.com"
	issueViewBlockerTitle = "The issue that blocks it"
)

type issueViewWorld struct {
	rig        *testserver.LiveSocketRig
	hub        *testserver.HubRig
	notices    *apitest.NoticeHub
	alice, bob *testserver.SocketClient
}

func newIssueViewWorld(t *testing.T) *issueViewWorld {
	t.Helper()
	return newTracedIssueViewWorld(t, nil)
}

func newTracedIssueViewWorld(t *testing.T, tracer pgx.QueryTracer) *issueViewWorld {
	t.Helper()
	clock := clocktest.New(time.Now().UTC())
	database := storetest.Open(t)
	notices := apitest.NewNoticeHub(database)
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{Store: database, Notices: notices.Hub, Clock: clock, Tracer: tracer}, nil)
	world := &issueViewWorld{rig: rig, hub: rig.HubOnClock(clock), notices: notices}
	apitest.SeedLegionProjects(t, rig.Handler, "LIVE", "VAULT")
	apitest.NameLegionDaemon(t, rig.Handler, "LIVE", "http://legion-live.invalid:13370")
	apitest.SeedLegionIssue(t, rig.Database, "LIVE", 1, "The issue the pages show", "a", nil, "")
	apitest.SeedLegionIssue(t, rig.Database, "VAULT", 1, issueViewBlockerTitle, "a", nil, "")
	now := clock.Now()
	apitest.SeedLegionObservation(t, rig.Database, "LIVE", "LIVE-1", legion.FieldPhase, `"planning"`, now)
	apitest.SeedLegionObservation(t, rig.Database, "LIVE", legion.AdmissionKey, legion.FieldAdmission,
		`{"cap": 2, "active": [], "waiting": [], "blocked": [{"issue": "LIVE-1", "blockedBy": ["VAULT-1"]}]}`, now)
	apitest.SeedLegionRead(t, rig.Database, "LIVE", now, "")
	testserver.SeedMember(t, rig.Database, world.hub.Deps, issueViewAlice, "full", "")
	testserver.SeedMember(t, rig.Database, world.hub.Deps, issueViewBob, "full", "")
	return world
}

func (world *issueViewWorld) hide(t *testing.T, project string) {
	t.Helper()
	by := model.Actor{Kind: "user", ID: issueViewAlice}
	apitest.AccessWrite(t, world.rig.Database, "make "+project+" private to "+issueViewAlice, func(tx pgx.Tx) error {
		if _, _, err := access.SetOwner(t.Context(), tx, world.hub.Deps.Events, project, issueViewAlice, by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(t.Context(), tx, world.hub.Deps.Events, project, model.ProjectPrivate, by)
		return err
	})
}

func (world *issueViewWorld) open(t *testing.T, login string) *testserver.SocketClient {
	t.Helper()
	client := world.rig.DialBuild(t, "dev", apitest.AsUser(login))
	client.Send(t, testserver.DeliverySubscribe("issue", legionIssueSubscription("LIVE-1")))
	requireIssueBlockers(t, login+"'s first snapshot", client, "issue", []string{"VAULT-1"})
	return client
}

func (world *issueViewWorld) openBoth(t *testing.T) {
	t.Helper()
	world.notices.Run(t)
	world.alice = world.open(t, issueViewAlice)
	world.hub.Settle(t)
	world.hub.SettlePastQuiet(t)
	world.bob = world.open(t, issueViewBob)
}

type snapshotReader interface {
	Snapshot(t *testing.T, sub string) core.DeliveryLiveSnapshot
}

func requireNoHiddenBlocker(t *testing.T, what string, frame any, blockers []string) {
	t.Helper()
	if len(blockers) > 0 {
		return
	}
	sent, err := json.Marshal(frame)
	if err != nil {
		t.Fatal(err)
	}
	for _, word := range []string{"VAULT", issueViewBlockerTitle} {
		if strings.Contains(string(sent), word) {
			t.Fatalf("%s of LIVE-1 holds %q of a blocker that its reader does not see: %s", what, word, sent)
		}
	}
}

func requireIssueBlockers(t *testing.T, what string, client snapshotReader, sub string, want []string) {
	t.Helper()
	snapshot := client.Snapshot(t, sub)
	requireNoHiddenBlocker(t, what, snapshot, want)
	body := snapshot.Body
	if state := apitest.DecodeLegionIssue(t, body).State; state == nil || !slices.Equal(state.BlockedBy, want) {
		t.Fatalf("%s of LIVE-1 is %s, want it blocked by %v", what, body, want)
	}
}

func requireIssueDelta(t *testing.T, what string, client *testserver.SocketClient, phase string, blockers []string) {
	t.Helper()
	delta := client.Delta(t, "issue")
	requireNoHiddenBlocker(t, what, delta, blockers)
	var state apitest.WireLegionIssueState
	if err := json.Unmarshal(delta.Set["state"], &state); err != nil || state.Phase != phase || !slices.Equal(state.BlockedBy, blockers) {
		t.Fatalf("%s of LIVE-1 sets %s (%v), want the phase %s and the blockers %v", what, delta.Set, err, phase, blockers)
	}
}

func (world *issueViewWorld) recordPhase(t *testing.T, phase string) {
	t.Helper()
	world.markPhase(t, phase)
	world.hub.PassQuiet(t)
}

func (world *issueViewWorld) markPhase(t *testing.T, phase string) {
	t.Helper()
	mark, now := world.hub.Mark(), world.hub.Clock.Now()
	apitest.SeedLegionObservation(t, world.rig.Database, "LIVE", "LIVE-1", legion.FieldPhase, `"`+phase+`"`, now)
	apitest.SeedLegionRead(t, world.rig.Database, "LIVE", now, "")
	apitest.NotifyChannel(t, world.rig.Database, legion.StateChannel, "LIVE")
	world.hub.WaitFor(t, mark, "the hub to route the notification of LIVE's state", notified(legion.StateChannel, "LIVE"))
}

// TestAnOpenIssuesLegionViewIsRefusedToAReaderWhoLosesItsProject: alice and bob, two full members,
// hold live legion_issue views of LIVE-1 over real sockets, and bob holds one of LIVE-2, an issue
// that does not exist, which is refused NOT_FOUND. Bob then loses LIVE: the public project becomes
// private, or bob is taken off the private project's access list, or the project he owns gets
// another owner. Nothing else changes and the hub owes nothing before it, so the change alone has
// bob's access read again, which refuses him NOT_FOUND, in the words of the missing issue's refusal.
// LIVE-2 is then created and LIVE-1 changes its phase: alice, who still sees LIVE, is sent the phase,
// and bob's next frame is the refusal of his new subscription to LIVE-1, so he is sent nothing
// between the two, not even a second refusal of LIVE-2. Alice's view is made again as her own, with a
// new snapshot, only where LIVE was public before. Controls: have holdSubsLocked hold no
// subscriber and bob is refused in none of the three; drop the condition on told there and he is
// refused LIVE-2 a second time.
func TestAnOpenIssuesLegionViewIsRefusedToAReaderWhoLosesItsProject(t *testing.T) {
	t.Parallel()
	type step func(t *testing.T, world *issueViewWorld)
	hide := func(t *testing.T, world *issueViewWorld) { world.hide(t, "LIVE") }
	list := func(login string) step {
		return func(t *testing.T, world *issueViewWorld) {
			testserver.SeedMember(t, world.rig.Database, world.hub.Deps, login, "full", "LIVE")
		}
	}
	give := func(login string) step {
		return func(t *testing.T, world *issueViewWorld) {
			apitest.AccessWrite(t, world.rig.Database, "give LIVE to "+login, func(tx pgx.Tx) error {
				_, _, err := access.SetOwner(t.Context(), tx, world.hub.Deps.Events, "LIVE", login, model.Actor{Kind: "user", ID: issueViewAlice})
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
				_, _, err := access.RemovePrincipal(t.Context(), tx, world.hub.Deps.Events, "LIVE", access.PrincipalPerson, issueViewBob, model.Actor{Kind: "user", ID: issueViewAlice})
				return err
			})
		}},
		{name: "bob's project gets another owner", before: []step{hide, list(issueViewAlice), give(issueViewBob)}, lose: give(issueViewAlice)},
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

// TestAnOpenIssuesLegionViewWithholdsABlockerItsReaderLost: alice and bob share one live legion_issue
// view of LIVE-1, whose blocker is VAULT-1, while every project is public, and both snapshots name the
// blocker. VAULT becomes private with alice as its owner, and nothing of LIVE changes: each is sent a
// snapshot of a view of their own, and alice's names VAULT-1 and bob's names no blocker. A second view
// that bob then opens names no blocker either. LIVE-1 changes its phase, and each is sent it in a
// delta of their own view, with the blockers that they see. Control: drop followAccess's call of
// recheckViews and neither is sent a snapshot when VAULT becomes private.
func TestAnOpenIssuesLegionViewWithholdsABlockerItsReaderLost(t *testing.T) {
	t.Parallel()
	world := newIssueViewWorld(t)
	world.openBoth(t)
	world.hub.Settle(t)
	world.hide(t, "VAULT")
	world.hub.Settle(t)
	requireIssueBlockers(t, "alice's snapshot after VAULT became private", world.alice, "issue", []string{"VAULT-1"})
	requireIssueBlockers(t, "bob's snapshot after VAULT became private", world.bob, "issue", []string{})
	world.bob.Send(t, testserver.DeliverySubscribe("second", legionIssueSubscription("LIVE-1")))
	requireIssueBlockers(t, "bob's second view, opened after VAULT became private,", world.bob, "second", []string{})
	world.bob.Send(t, apiaccess.LiveUnsubscribe{Type: "unsubscribe", Sub: "second"})
	world.bob.Send(t, apiaccess.LiveUnsubscribe{Type: "unsubscribe"})
	world.bob.Refusal(t, "", "INVALID_FRAME")

	world.recordPhase(t, "reviewing")
	requireIssueDelta(t, "alice's delta", world.alice, "reviewing", []string{"VAULT-1"})
	requireIssueDelta(t, "bob's delta", world.bob, "reviewing", []string{})
}

// TestAHiddenRunSendsAnOutsiderOfItsProjectNothing: alice and bob hold live views of LIVE-1, and VAULT is private and
// hidden from bob. VAULT's daemon records a run on LIVE-1: both views are read again, alice is sent the new number of the
// runs, and bob is sent nothing. LIVE's own daemon then records a run, and each is sent a number that equals the one that
// the issue's route answers them.
func TestAHiddenRunSendsAnOutsiderOfItsProjectNothing(t *testing.T) {
	t.Parallel()
	world := newIssueViewWorld(t)
	world.openBoth(t)
	world.hub.Settle(t)
	world.hide(t, "VAULT")
	world.hub.Settle(t)
	requireIssueBlockers(t, "alice's snapshot after VAULT became private", world.alice, "issue", []string{"VAULT-1"})
	requireIssueBlockers(t, "bob's snapshot after VAULT became private", world.bob, "issue", []string{})
	run := func(project string) {
		t.Helper()
		mark := world.hub.Mark()
		apitest.AccessWrite(t, world.rig.Database, "write a run of "+project+" on LIVE-1", func(tx pgx.Tx) error {
			if err := store.LockOwnersShared(t.Context(), tx, store.IssueOwner("LIVE-1")); err != nil {
				return err
			}
			_, _, err := workflowstore.PutStep(t.Context(), tx, workflowstore.StepWrite{
				ID: uuid.NewString(), Issue: "LIVE-1", Project: new("LIVE"), Task: new("default"), Place: new(3),
				Kind: new(workflowstore.StepKindStep), Role: new("tester"), Type: new("testing"),
				Agent: new("legion-live-live-1-tester"), Generation: new(int64(1)), StartedAt: new(apitest.StepStart),
			}, model.Actor{Kind: "session", ID: core.LegionDaemonSessionPrefixForTest + project}, world.hub.Clock.Now())
			return err
		})
		world.hub.WaitFor(t, mark, "the hub to route the notification of "+project+"'s run", func(note core.DeliveryHubNoteForTest) bool {
			return core.DeliveryHubNoteWhatForTest(&note) == "notified" && core.DeliveryHubNoteChannelForTest(&note) == workflowstore.RunsChannel
		})
		world.hub.SettlePastQuiet(t)
		if read := world.hub.Count(mark, testserver.NoteIs("recompute end")); read != 2 {
			t.Fatalf("after %s's run the hub read %d views again, want alice's and bob's", project, read)
		}
	}
	requireRuns := func(login string, client *testserver.SocketClient) {
		t.Helper()
		delta := client.Delta(t, "issue")
		routed := apitest.DispatchRequest(t, world.rig.Handler, http.MethodGet, "/api/v2/issues/LIVE-1?include=legion", nil, login)
		want := apitest.DecodeLegionIssue(t, apitest.LegionOfIssue(t, login+"'s read", routed.Body.Bytes())).RunsRevision
		if got := string(delta.Set["runs_revision"]); len(delta.Set) != 1 || got != strconv.FormatInt(want, 10) {
			t.Errorf("%s's delta sets %s, want runs_revision alone, at the %d that the route answers", login, delta.Set, want)
		}
	}
	run("VAULT")
	requireRuns(issueViewAlice, world.alice)
	world.bob.SentNothingUnread(t, "VAULT's daemon recorded a run that bob does not see")
	run("LIVE")
	requireRuns(issueViewAlice, world.alice)
	requireRuns(issueViewBob, world.bob)
}

// TestABrowserAndATokenOfOnePersonAreEachReadTheirOwnLegionView: VAULT-1 blocks the public LIVE-1, and
// VAULT is private and hidden from bob. Bob's browser and his personal token, which lists no project,
// see the same projects and subscribe to LIVE-1, in both orders, and neither is named the blocker.
// VAULT then lists bob, which his browser sees and his token does not. The browser is sent a snapshot
// that names VAULT-1. A second token view, opened after it, is answered none of it, and a second
// browser view is. LIVE-1 changes its phase: the browser's delta names VAULT-1, and the token's next
// frame since its first snapshot is a delta that names no blocker. Control: have access.CallerKey
// answer one text for every caller and the two are given one access, so the browser is not sent the
// blocker or the token is.
func TestABrowserAndATokenOfOnePersonAreEachReadTheirOwnLegionView(t *testing.T) {
	t.Parallel()
	for _, order := range [][]string{{"browser", "token"}, {"token", "browser"}} {
		t.Run("the "+order[0]+" subscribes first", func(t *testing.T) {
			t.Parallel()
			world := newIssueViewWorld(t)
			world.hide(t, "VAULT")
			credentials := map[string]http.Header{
				"browser": apitest.AsUser(issueViewBob),
				"token":   apitest.WithBearer(apitest.MintPersonalToken(t, world.rig.Handler, issueViewBob, "lists no project", nil).Token),
			}
			open := func(who string, blockers []string) *testserver.SocketClient {
				client := world.rig.DialBuild(t, "dev", credentials[who])
				client.Send(t, testserver.DeliverySubscribe("issue", legionIssueSubscription("LIVE-1")))
				requireIssueBlockers(t, "a snapshot of bob's "+who, client, "issue", blockers)
				return client
			}
			world.notices.Run(t)
			first := map[string]*testserver.SocketClient{}
			for _, who := range order {
				first[who] = open(who, []string{})
				world.hub.Settle(t)
				world.hub.SettlePastQuiet(t)
			}

			testserver.SeedMember(t, world.rig.Database, world.hub.Deps, issueViewBob, "full", "VAULT")
			world.hub.Settle(t)
			requireIssueBlockers(t, "the browser's snapshot after VAULT lists bob", first["browser"], "issue", []string{"VAULT-1"})
			open("token", []string{})
			open("browser", []string{"VAULT-1"})

			world.recordPhase(t, "reviewing")
			requireIssueDelta(t, "the browser's delta", first["browser"], "reviewing", []string{"VAULT-1"})
			requireIssueDelta(t, "the token's delta", first["token"], "reviewing", []string{})
		})
	}
}

type heldHubNote struct {
	armed   atomic.Bool
	reached chan struct{}
	release func()
}

func holdHubAt(t *testing.T, hub *core.DeliveryHubForTest, what string) *heldHubNote {
	t.Helper()
	released := make(chan struct{})
	held := &heldHubNote{reached: make(chan struct{}), release: sync.OnceFunc(func() { close(released) })}
	observe := (*core.DeliveryHubObserveForTest(hub))
	(*core.DeliveryHubObserveForTest(hub)) = func(note core.DeliveryHubNoteForTest) {
		observe(note)
		if core.DeliveryHubNoteWhatForTest(&note) == what && held.armed.CompareAndSwap(true, false) {
			close(held.reached)
			<-released
		}
	}
	testcleanup.Add(t, held.release)
	return held
}

func takeOffUnheard(t *testing.T, database *store.Store, project, login string) {
	t.Helper()
	tag, err := database.Pool.Exec(t.Context(), `delete from project_access where project_key = $1 and principal_kind = 'person' and principal = $2`, project, login)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("take %s off %s's access list with no event: %d rows, %v, want 1", login, project, tag.RowsAffected(), err)
	}
}

// TestALegionBodyReadBeforeItsReaderLostAProjectIsNotSent: the private VAULT lists bob, and its issue
// VAULT-1 blocks LIVE-1 and has a card on LIVE's board. Bob opens the live view of LIVE-1, or of the
// board, and the hub is held once it has read the body for him. He is then taken off VAULT's access
// list by a statement that raises no event, so only the check before the send can find it. Released,
// the hub sends him nothing of the body: his first frame is a snapshot of a view that is read again,
// which does not name VAULT-1, and so is that of a second view he opens after it. The HTTP route names
// VAULT-1 to him while the hub is held, so the body did hold it. Control: drop recompute's call of
// holdSubsLocked and his first frame names VAULT-1.
func TestALegionBodyReadBeforeItsReaderLostAProjectIsNotSent(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		view  core.DeliveryLiveView
		route string
	}{
		"one issue": {legionIssueSubscription("LIVE-1"), "/api/v2/issues/LIVE-1?include=legion"},
		"the board": {testserver.LegionView("LIVE"), "/api/v1/projects/LIVE/legion/board"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			world := newIssueViewWorld(t)
			held := holdHubAt(t, world.hub.Hub, "recompute read")
			apitest.SeedLegionObservation(t, world.rig.Database, "LIVE", "VAULT-1", legion.FieldPhase, `"implementing"`, world.hub.Clock.Now())
			world.hide(t, "VAULT")
			testserver.SeedMember(t, world.rig.Database, world.hub.Deps, issueViewBob, "full", "VAULT")

			held.armed.Store(true)
			bob := world.rig.DialBuild(t, "dev", apitest.AsUser(issueViewBob))
			bob.Send(t, testserver.DeliverySubscribe("first", row.view))
			testwait.Receive(t, "the hub to have read "+name+" for bob", held.reached)
			routed := apitest.DispatchRequest(t, world.rig.Handler, http.MethodGet, row.route, nil, issueViewBob)
			if routed.Code != http.StatusOK || !strings.Contains(routed.Body.String(), "VAULT-1") {
				t.Fatalf("GET %s as bob while VAULT lists him: status=%d body=%s, want 200 and VAULT-1", row.route, routed.Code, routed.Body.String())
			}
			takeOffUnheard(t, world.rig.Database, "VAULT", issueViewBob)
			held.release()

			for _, sub := range []string{"first", "second"} {
				if sub == "second" {
					bob.Send(t, testserver.DeliverySubscribe(sub, row.view))
				}
				if body := string(bob.Snapshot(t, sub).Body); strings.Contains(body, "VAULT-1") {
					t.Errorf("bob's %s view of %s is sent VAULT-1 after he lost VAULT: %s", sub, name, body)
				}
			}
		})
	}
}

// TestOneAccessEventReadsEachCallersProjectsOnce: alice and bob each hold six live Legion
// subscriptions over two sockets: twice LIVE-1, LIVE's board and VAULT's board. SEALED is private to
// alice, so each of the two has their own three views. OTHER, which none of the views shows, gets
// another owner. The hub reads the projects of the two callers once each for that change, not once for
// each of the twelve subscriptions or the six views, and reads no view again, since nobody's access
// changed. Control: have readSubViewers read each subscription and it reads them twelve
// times.
func TestOneAccessEventReadsEachCallersProjectsOnce(t *testing.T) {
	t.Parallel()
	statements := &storetest.StatementRecorder{}
	clock := clocktest.New(time.Now().UTC())
	database := storetest.Open(t)
	notices := apitest.NewNoticeHub(database)
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{Store: database, Notices: notices.Hub, Clock: clock, Tracer: statements}, nil)
	hub := rig.HubOnClock(clock)
	apitest.SeedLegionProjects(t, rig.Handler, "LIVE", "VAULT", "OTHER", "SEALED")
	testserver.MakeProjectPrivate(t, rig.Database, hub.Deps, "SEALED")
	for _, project := range []string{"LIVE", "VAULT"} {
		apitest.NameLegionDaemon(t, rig.Handler, project, "http://legion-"+strings.ToLower(project)+".invalid:13370")
		apitest.SeedLegionIssue(t, rig.Database, project, 1, "An open issue", "a", nil, "")
	}
	testserver.SeedMember(t, rig.Database, hub.Deps, issueViewBob, "full", "")
	notices.Run(t)
	for _, login := range []string{"alice", issueViewBob} {
		for range 2 {
			client := rig.DialBuild(t, "dev", apitest.AsUser(login))
			for sub, view := range map[string]core.DeliveryLiveView{
				"issue": legionIssueSubscription("LIVE-1"), "live": testserver.LegionView("LIVE"), "vault": testserver.LegionView("VAULT"),
			} {
				client.Send(t, testserver.DeliverySubscribe(sub, view))
				client.Snapshot(t, sub)
			}
		}
	}
	hub.WaitFor(t, 0, "the check that the first LISTEN owes", testserver.NoteIs("access checked"))
	hub.Settle(t)
	hub.SettlePastQuiet(t)

	before, mark := visibilityReads(statements), hub.Mark()
	apitest.AccessWrite(t, rig.Database, "give OTHER to bob", func(tx pgx.Tx) error {
		_, _, err := access.SetOwner(t.Context(), tx, hub.Deps.Events, "OTHER", issueViewBob, model.Actor{Kind: "user", ID: "alice"})
		return err
	})
	hub.WaitFor(t, mark, "the check that OTHER's new owner owes", testserver.NoteIs("access checked"))
	hub.SettlePastQuiet(t)
	if n := visibilityReads(statements) - before; n != 2 {
		t.Errorf("the hub read its callers' projects %d times for one access change, want once for alice and once for bob", n)
	}
	if n := hub.Count(mark, testserver.RecomputeBegin("")); n != 0 {
		t.Errorf("the hub read %d views again for a change of nobody's access, want none", n)
	}
}
