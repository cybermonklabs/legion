//go:build testhooks

package legion_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	accessTurning = "full@example.com"
	accessBound   = 10 * time.Second
)

type liveLegionWorld struct {
	heldLegionIssue
	served  *testserver.LiveSocketRig
	notices *apitest.NoticeHub
	writes  *testserver.HeldWrites
	checks  *clocktest.Fake
}

func newLiveLegionWorld(t *testing.T) liveLegionWorld {
	t.Helper()
	database := storetest.Open(t)
	apitest.SeedPeople(t, database, "alice")
	notices, writes := apitest.NewNoticeHub(database), &testserver.HeldWrites{}
	noon := core.NextUTCMidnightForTest(time.Now()).Add(-12 * time.Hour)
	clock, checks := clocktest.New(noon), clocktest.New(noon)
	served := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{
		Store: database, Notices: notices.Hub, Clock: clock, SocketAccessClock: checks, LiveSocketPingClock: clocktest.Held(), LiveSocketClock: clocktest.Held(),
	}, writes.Listen)
	return liveLegionWorld{
		heldLegionIssue: seedHeldLegionIssue(t, served.HubOnClock(clock)), served: served, notices: notices, writes: writes, checks: checks,
	}
}

func (world liveLegionWorld) write(t *testing.T, what string, write func(tx pgx.Tx, by model.Actor) error) {
	t.Helper()
	apitest.AccessWrite(t, world.rig.Database, what, func(tx pgx.Tx) error { return write(tx, model.BrowserActor("alice")) })
}

func (world liveLegionWorld) hide(t *testing.T) {
	t.Helper()
	apitest.MakeProjectPrivateTo(t, world.rig.Database, world.rig.Deps.Events, "HIDE", "alice")
}

func (world liveLegionWorld) putCrew(t *testing.T, members ...string) {
	t.Helper()
	world.write(t, "write the group", func(tx pgx.Tx, by model.Actor) error {
		_, _, err := access.PutGroup(t.Context(), tx, world.rig.Deps.Events, "crew", "alice", members, by)
		return err
	})
}

func (world liveLegionWorld) takeOffHide(t *testing.T) {
	t.Helper()
	world.write(t, "take the reader off HIDE", func(tx pgx.Tx, by model.Actor) error {
		_, _, err := access.RemovePrincipal(t.Context(), tx, world.rig.Deps.Events, "HIDE", access.PrincipalPerson, accessTurning, by)
		return err
	})
}

func (world liveLegionWorld) epoch() <-chan struct{} {
	return api.ServerSocketAccessForTest(world.served.Served).Epoch()
}

func (world liveLegionWorld) passRegularCheck(t *testing.T) {
	t.Helper()
	due := world.checks.Now().Add(api.SocketAccessRefreshIntervalForTest)
	world.checks.AwaitArmedAt(t, "the regular check of what open sockets may see", due)
	world.checks.Set(due)
	world.rig.Clock.Advance(api.SocketAccessRefreshIntervalForTest)
}

type liveLegionPage struct {
	client  *testserver.SocketClient
	view    core.DeliveryLiveView
	body    string
	refused string
}

func (world liveLegionWorld) open(t *testing.T, login string, view core.DeliveryLiveView) *liveLegionPage {
	t.Helper()
	page := &liveLegionPage{client: world.served.DialBuild(t, "dev", apitest.AsUser(login)), view: view}
	page.client.Send(t, testserver.DeliverySubscribe(legionIssueSub, view))
	page.body = string(page.client.Snapshot(t, legionIssueSub).Body)
	return page
}

func (world liveLegionWorld) settleOpened(t *testing.T) {
	t.Helper()
	world.rig.WaitFor(t, 0, "the listener's first connection", testserver.ListenerConnected)
	settleLegionHub(t, world.rig)
}

func (page *liveLegionPage) take(t *testing.T, what string) (marked bool) {
	t.Helper()
	switch frame := page.client.Next(t, what).(type) {
	case dispatchwire.LiveError:
		if frame.Sub == "" {
			return true
		}
		page.body, page.refused = "", frame.Code
	case core.DeliveryLiveSnapshot:
		page.body, page.refused = string(frame.Body), ""
	case core.DeliveryLiveDelta:
		page.body = string(testserver.ApplyLiveDelta(t, page.view.Kind, json.RawMessage(page.body), frame))
	}
	return false
}

func (page *liveLegionPage) mark(t *testing.T) {
	t.Helper()
	page.client.Send(t, api.LiveUnsubscribe{Type: "unsubscribe"})
}

func (page *liveLegionPage) drain(t *testing.T) {
	t.Helper()
	page.mark(t)
	for !page.take(t, "the page's frames before its marker") {
	}
}

func openLegionViews(world liveLegionWorld) map[string]core.DeliveryLiveView {
	return map[string]core.DeliveryLiveView{"an issue": legionIssueSubscription(world.held), "a board": testserver.LegionView("SEEN")}
}

func TestAnOpenLegionViewLosesAProjectWhenItsReaderDoes(t *testing.T) {
	t.Parallel()
	for name, loss := range map[string]struct {
		before, lose func(t *testing.T, world liveLegionWorld)
	}{
		"a blocker's project turns private": {
			before: func(*testing.T, liveLegionWorld) {},
			lose:   func(t *testing.T, world liveLegionWorld) { world.hide(t) },
		},
		"the reader is taken out of a group": {
			before: func(t *testing.T, world liveLegionWorld) {
				world.hide(t)
				world.putCrew(t, accessTurning)
				world.write(t, "name the group on HIDE's list", func(tx pgx.Tx, by model.Actor) error {
					_, _, err := access.AddPrincipal(t.Context(), tx, world.rig.Deps.Events, "HIDE", access.PrincipalGroup, "crew", by)
					return err
				})
			},
			lose: func(t *testing.T, world liveLegionWorld) { world.putCrew(t) },
		},
		"the reader is made a limited member": {
			before: func(t *testing.T, world liveLegionWorld) {
				testserver.SeedMember(t, world.rig.Database, world.rig.Deps, accessTurning, "full", "SEEN")
			},
			lose: func(t *testing.T, world liveLegionWorld) {
				world.write(t, "make the reader a limited member", func(tx pgx.Tx, _ model.Actor) error {
					_, err := access.SetMemberKind(t.Context(), tx, accessTurning, model.MemberRestricted)
					return err
				})
			},
		},
	} {
		for _, what := range []string{"an issue", "a board"} {
			for notice, lost := range map[string]bool{"with the notice": false, "with the notice lost": true} {
				t.Run(what+", "+name+", "+notice, func(t *testing.T) {
					t.Parallel()
					world := newLiveLegionWorld(t)
					loss.before(t, world)
					if lost {
						api.ServerBackgroundForTest(world.served.Served).StartSocketAccessRefresh()
					} else {
						world.notices.Run(t)
					}
					view := openLegionViews(world)[what]
					page := world.open(t, accessTurning, view)
					world.settleOpened(t)
					stays := world.open(t, "alice", view)
					world.settleOpened(t)
					page.drain(t)
					stays.drain(t)
					world.loseWhileAFrameIsQueued(t, page, lost, func() { loss.lose(t, world) })
					for !strings.Contains(stays.body, `"architect"`) {
						stays.take(t, "the change of the page whose reader lost nothing")
					}
					if !strings.Contains(stays.body, world.blocker) {
						t.Errorf("the page whose reader lost nothing no longer names %s: %s", world.blocker, stays.body)
					}
				})
			}
		}
	}
}

func (world liveLegionWorld) loseWhileAFrameIsQueued(t *testing.T, page *liveLegionPage, noticeLost bool, lose func()) {
	t.Helper()
	if !strings.Contains(page.body, world.blocker) || strings.Contains(page.body, `"architect"`) {
		t.Fatalf("the page does not name %s alone before the loss: %s", world.blocker, page.body)
	}
	world.writes.Hold(t)
	page.mark(t)
	apitest.WaitUntil(t, "the writer held in the answer to the page's marker", func() bool { return world.writes.Waiting.Load() == 1 })
	world.touch(t, 7)
	sockets := world.served.Sockets(t, 2)
	reader := sockets[slices.IndexFunc(sockets, func(socket *core.LiveSocketForTest) bool { return socket.Caller.ID == accessTurning })]
	if len(core.LiveSocketQueueForTest(reader)) == 0 {
		t.Fatal("no frame of the view is queued behind the held write")
	}

	epoch, lostAt := world.epoch(), world.rig.Clock.Now()
	lose()
	if noticeLost {
		select {
		case <-epoch:
			t.Fatal("the server heard of the loss, so this does not show what happens without a notice")
		default:
		}
		world.passRegularCheck(t)
	} else {
		testwait.Receive(t, "the notice of the loss", epoch)
	}
	world.writes.Release()
	for strings.Contains(page.body, world.blocker) {
		page.take(t, "the page to lose "+world.blocker)
		if strings.Contains(page.body, world.blocker) && strings.Contains(page.body, `"architect"`) {
			t.Fatalf("the page is sent what was read for the access that its reader lost: %s", page.body)
		}
	}
	if took := world.rig.Clock.Now().Sub(lostAt); took > accessBound {
		t.Errorf("the page lost %s %v after its reader did, want at most %v", world.blocker, took, accessBound)
	}
	if page.refused != "" || !strings.Contains(page.body, world.held) || strings.Contains(page.body, world.ask) {
		t.Errorf("after the loss the page is refused %q and shows %s, want %s without the ask of %s", page.refused, page.body, world.held, world.blocker)
	}
}

func TestALossThatOnlyAReadFindsReachesTheOtherPageOfItsReader(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		view, lostAt string
		noBoard      bool
	}{
		"a loss before the read of an issue":          {view: "an issue", lostAt: "recompute begin"},
		"a loss during the read of an issue":          {view: "an issue", lostAt: "recompute position"},
		"the loss of a whole board before it is read": {view: "a board", lostAt: "recompute begin", noBoard: true},
		"the loss of a whole board while it is read":  {view: "a board", lostAt: "recompute position", noBoard: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			world := newLiveLegionWorld(t)
			rig := world.rig
			world.hide(t)
			testserver.SeedMember(t, rig.Database, rig.Deps, accessTurning, "full", "HIDE")
			pause := testserver.PauseNotes(rig.Hub)
			client := world.served.DialBuild(t, "dev", apitest.AsUser(accessTurning))
			read := openLegionViews(world)[row.view]
			views := map[string]core.DeliveryLiveView{"read": read, "other": legionIssueSubscription(world.blocker)}
			bodies, refused := map[string]string{}, map[string]string{}
			take := func(what string) {
				t.Helper()
				switch frame := client.Next(t, what).(type) {
				case dispatchwire.LiveError:
					bodies[frame.Sub], refused[frame.Sub] = "", frame.Code
				case core.DeliveryLiveSnapshot:
					bodies[frame.Sub] = string(frame.Body)
				case core.DeliveryLiveDelta:
					bodies[frame.Sub] = string(testserver.ApplyLiveDelta(t, views[frame.Sub].Kind, json.RawMessage(bodies[frame.Sub]), frame))
				}
			}
			for _, sub := range []string{"read", "other"} {
				client.Send(t, testserver.DeliverySubscribe(sub, views[sub]))
				for bodies[sub] == "" {
					take("the first answer of the " + sub + " page")
				}
				world.settleOpened(t)
			}

			reading := pause.At(testserver.NoteIs(row.lostAt))
			testcleanup.Add(t, reading.Proceed)
			apitest.SeedLegionObservation(t, rig.Database, "SEEN", world.held, legion.ClaimFieldPrefix+"architect", `"working 5"`, time.Date(2026, 12, 20, 9, 5, 0, 0, time.UTC))
			from := rig.Mark()
			announce(t, rig, "SEEN")
			rig.WaitFor(t, from, "the notice of SEEN's change", notified(legion.StateChannel, "SEEN"))
			rig.PassQuiet(t)
			reading.Wait(t, row.lostAt)
			epoch := world.epoch()
			world.takeOffHide(t)
			if row.noBoard {
				apitest.MakeProjectPrivateTo(t, rig.Database, rig.Deps.Events, "SEEN", "alice")
			}
			select {
			case <-epoch:
				t.Fatal("the server heard of the loss, so this does not show what happens without a notice")
			default:
			}
			reading.Proceed()

			for refused["other"] == "" || refused["read"] == "" && (bodies["read"] == "" || strings.Contains(bodies["read"], world.blocker)) {
				take("both pages to follow the loss, with the clock standing still")
				if strings.Contains(bodies["read"], world.blocker) && strings.Contains(bodies["read"], `"architect"`) {
					t.Fatalf("the page is sent what was read for the access that its reader lost: %s", bodies["read"])
				}
			}
			if refused["other"] != "NOT_FOUND" {
				t.Errorf("the page of %s is refused %q, want NOT_FOUND", world.blocker, refused["other"])
			}
			if row.noBoard != (refused["read"] == "PROJECT_NOT_FOUND") || !row.noBoard && !strings.Contains(bodies["read"], world.held) {
				t.Errorf("the page whose view was read is refused %q and shows %s", refused["read"], bodies["read"])
			}
		})
	}
}

func TestALegionReadOfAHiddenProjectIsToldToNoReaderWhoMissesIt(t *testing.T) {
	t.Parallel()
	world := newHeldLegionIssue(t)
	rig := world.rig
	apitest.MakeProjectPrivateTo(t, rig.Database, rig.Deps.Events, "HIDE", "alice")
	requireRead := func(when, login string, at time.Time, failure *string) {
		t.Helper()
		issue := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v1/issues/"+world.held+"/legion", nil, login)
		apitest.RequireTaken(t, login+"'s read of the issue", issue, http.StatusOK)
		read := apitest.DecodeLegionIssue(t, issue.Body.Bytes()).Read
		if read == nil || !read.At.Equal(at) || read.OK != (failure == nil) || core.Deref(read.Error) != core.Deref(failure) {
			t.Errorf("%s, %s's issue tells of the read %+v, want one at %v that failed with %q", when, login, read, at, core.Deref(failure))
		}
		board := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v1/projects/SEEN/legion/board", nil, login)
		apitest.RequireTaken(t, login+"'s read of the board", board, http.StatusOK)
		header := apitest.DecodeBody[core.LegionBoardResponseForTest](t, board).Header
		if header.ReadAt == nil || !header.ReadAt.Equal(at) || header.ReadOK != (failure == nil) || core.Deref(header.ReadError) != core.Deref(failure) {
			t.Errorf("%s, %s's board tells of a read at %v, ok %t, error %q, want one at %v that failed with %q",
				when, login, header.ReadAt, header.ReadOK, core.Deref(header.ReadError), at, core.Deref(failure))
		}
	}
	batch := func(at time.Time, projects []string) {
		t.Helper()
		apitest.LegionExec(t, rig.Database, `insert into legion_reads (project, read_at, ok, bytes, kind, projects) values ('SEEN', $1, true, 512, 'events', $2)`, at, projects)
	}
	whole := time.Date(2026, 12, 20, 9, 10, 0, 0, time.UTC)
	failure := "decode the tree of " + world.blocker
	apitest.SeedLegionRead(t, rig.Database, "SEEN", whole, failure)
	requireRead("after a failed whole read", "alice", whole, &failure)
	requireRead("after a failed whole read", accessTurning, whole, new("daemon state read failed"))

	seen := whole.Add(time.Minute)
	batch(seen, []string{"SEEN"})
	requireRead("after a batch about SEEN", "alice", seen, nil)
	requireRead("after a batch about SEEN", accessTurning, seen, nil)
	for minute, projects := range [][]string{{"HIDE"}, {"HIDE", "SEEN"}, nil, {}} {
		at := seen.Add(time.Duration(minute+1) * time.Minute)
		batch(at, projects)
		requireRead("after a batch that tells of a hidden project or of none", "alice", at, nil)
		requireRead("after a batch that tells of a hidden project or of none", accessTurning, seen, nil)
	}
}
