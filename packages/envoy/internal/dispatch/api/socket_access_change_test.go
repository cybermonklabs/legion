package api

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
<<<<<<< OURS
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
||||||| BASE
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
=======
>>>>>>> THEIRS
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/privacyanswer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// accessReads counts the reads of what a caller sees. While down is set, each of them fails, and so does each read of
// whether anything is restricted.
type accessReads struct {
	viewers atomic.Int32
	down    atomic.Bool
}

func (r *accessReads) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	viewer := data.SQL == access.VisibleProjectsSQL
	if viewer {
		r.viewers.Add(1)
	}
	if r.down.Load() && (viewer || strings.Contains(data.SQL, privacyanswer.RequiredSQL)) {
		_ = conn.Close(ctx)
	}
	return ctx
}

<<<<<<< OURS
const (
	hiddenLegionIssue = "legion issue of a hidden project"
	sharedFreshness   = "freshness"
	// A verdict belongs to the connection, so one that shows no delivery view holds it as well.
	sharedFreshnessBesideLegion = "freshness beside a legion board"
)

func TestAnAccessChangeRecomputesAViewerSpecificView(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{
		deliveryLiveTimeline, deliveryLiveMeasures, deliveryLivePipeline, legionBoardView, legionIssueView,
		sharedFreshness, sharedFreshnessBesideLegion,
	} {
		for notice, lost := range map[string]bool{"with the notice": false, "with the notice lost": true} {
			t.Run(kind+", "+notice, func(t *testing.T) {
				t.Parallel()
				sharedViewAcrossAPrivateTurn(t, kind, lost)
			})
		}
	}
}
||||||| BASE
const (
	sharedFreshness = "freshness"
	// A verdict belongs to the connection, so one that shows no delivery view holds it as well.
	sharedFreshnessBesideLegion = "freshness beside a legion board"
)

func TestAnAccessChangeRecomputesAViewerSpecificView(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{
		deliveryLiveTimeline, deliveryLiveMeasures, deliveryLivePipeline, legionBoardView, legionIssueView,
		sharedFreshness, sharedFreshnessBesideLegion,
	} {
		for notice, lost := range map[string]bool{"with the notice": false, "with the notice lost": true} {
			t.Run(kind+", "+notice, func(t *testing.T) {
				t.Parallel()
				sharedViewAcrossAPrivateTurn(t, kind, lost)
			})
		}
	}
}
=======
func (*accessReads) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}
>>>>>>> THEIRS

func newPrivacyAnswer(t *testing.T, fake *clocktest.Fake) *privacyanswer.Guard {
	t.Helper()
	return &privacyanswer.Guard{Clock: clocktest.TimeoutsAtGiveUp(t, fake)}
}

<<<<<<< OURS
// TestASharedViewIsReadWithTheAccessInItsKey: a browser and a token that lists no project share each view until their
// person is let into a private project. The grant tells nobody, so for a while the hub makes the shared view for either of
// them, as likely for the browser, which may see the project already, as for the token, which never may.
func TestASharedViewIsReadWithTheAccessInItsKey(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{deliveryLiveTimeline, legionBoardView, legionIssueView, hiddenLegionIssue} {
		for _, order := range [][]string{{"browser", "token"}, {"token", "browser"}} {
			for notice, lost := range map[string]bool{"with the notice late": false, "with the notice lost": true} {
				t.Run(kind+", "+order[0]+" first, "+notice, func(t *testing.T) {
					t.Parallel()
					sharedViewAcrossAGrant(t, kind, order, lost)
				})
			}
		}
	}
}

// silentAccessRig shows one issue of OPEN and one of VAULT, which is private, to pages of one person. Access changes that
// it writes send no notice.
type silentAccessRig struct {
	*liveSocketRig
	hub     *hubRig
	fake    *clocktest.Fake
	view    *sharedView
	started time.Time
	person  string
	watched string
	things  []string
}

func newSilentAccessRig(t *testing.T, kind string) *silentAccessRig {
	t.Helper()
	r := &silentAccessRig{started: noonToday(), person: "bob@example.com"}
	database := storetest.Open(t)
	seedPeople(t, database, "alice", r.person)
	notices := newNoticeHub(database)
	r.fake = clocktest.New(r.started)
	r.liveSocketRig = newLiveSocketRig(t, testServerOptions{
		store: database, notices: notices.hub, clock: r.fake,
		liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
	}, nil)
	r.hub = r.hubOnClock(r.fake)
	r.watched = createPlainIssue(t, r.handler, "OPEN")
	r.things = []string{createProjectIssue(t, r.handler, "OPEN", "Second", "Plan"), createPlainIssue(t, r.handler, "VAULT")}
	hideSocketProject(t, r.liveSocketRig)
	notices.runHeard(t)
	r.view = newSharedView(t, kind, r.liveSocketRig, r.hub, r.watched)
	return r
}

// showThings makes the view show both issues to the pages that are open. The relay ends the kept access once, at the
// first event that it reads beside a private project, so one event goes with them.
func (r *silentAccessRig) showThings(t *testing.T) {
	t.Helper()
	for _, issue := range r.things {
		r.view.show(t, issue)
	}
	setIssuePriority(t, r.handler, r.watched, 2)
	r.hub.settlePastQuiet(t)
}

func (r *silentAccessRig) letIn(t *testing.T) {
	t.Helper()
	seedExec(t, r.database, "let the person into VAULT and tell nobody", `
		insert into project_access (project_key, principal_kind, principal, added_by) values ('VAULT', 'person', $1, '{"kind":"user","id":"alice"}')
	`, r.person)
}

func (r *silentAccessRig) takeOut(t *testing.T) {
	t.Helper()
	seedExec(t, r.database, "take the person out of VAULT and tell nobody",
		`delete from project_access where project_key = 'VAULT' and principal_kind = 'person' and principal = $1`, r.person)
}

// TestAViewCutShortShowsAgainWhatItsReaderGetsBack: a person loses VAULT and gets it back before the server hears of
// either. A view that is made in between leaves VAULT out under a key that holds it, and no row of the view changes after.
func TestAViewCutShortShowsAgainWhatItsReaderGetsBack(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{legionBoardView, legionIssueView, hiddenLegionIssue} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			rig := newSilentAccessRig(t, kind)
			rig.letIn(t)
			refused := rig.view.refused
			rig.view.refused = false
			page := rig.view.openAs(t, rig.liveSocketRig, "the browser", asUser(rig.person))
			rig.hub.settleConnected(t)
			rig.showThings(t)
			whole, short := shownThings{open: 1, vault: 1}, shownThings{open: 1}
			if kind == hiddenLegionIssue {
				whole, short = shownThings{vault: 1}, shownThings{}
			}
			page.reach(t, whole)
			page.requireStays(t)

			epoch := rig.served.socketAccess.Epoch()
			rig.takeOut(t)
			rig.hub.makeAgain(t, rig.view.view.Kind)
			if refused {
				page.client.refusal(t, "view", apicode.NotFound.V1Name())
				page.body = nil
			}
			page.reach(t, short)
			rig.letIn(t)
			if epochEnded(epoch) {
				t.Fatal("the server heard of the loss before its notice")
			}
			notifyChannel(t, rig.database, store.AccessChangedChannel, "")
			testwait.Receive(t, "the end of the access that the sockets keep", epoch)
			page.reach(t, whole)
			page.requireStays(t)
		})
	}
}

func sharedViewAcrossAGrant(t *testing.T, kind string, order []string, noticeLost bool) {
	t.Helper()
	r := newSilentAccessRig(t, kind)
	rig, hub, view := r.liveSocketRig, r.hub, r.view
	held, gained := shownThings{open: 1}, shownThings{open: 1, vault: 1}
	if kind == hiddenLegionIssue {
		held, gained = shownThings{}, shownThings{vault: 1}
	}
	credentials := map[string]http.Header{"browser": asUser(r.person)}
	for _, name := range []string{"token", "later token"} {
		credentials[name] = withBearer(mintTokenAt(t, rig.handler, "/api/v1/me/agent-tokens", r.person, name, []string{model.ScopePerson}, nil).Token)
	}
	pages := map[string]*sharedViewPage{}
	for _, name := range order {
		pages[name] = view.openAs(t, rig, "the "+name, credentials[name])
		hub.settleConnected(t)
		hub.settlePastQuiet(t)
	}
	browser, token := pages["browser"], pages["token"]
	r.showThings(t)
	for _, page := range pages {
		page.outside = true
		page.reach(t, held)
		page.requireStays(t)
	}
	requireViewSubscribers(t, hub, view, "before the grant", 2)

	epoch := rig.served.socketAccess.Epoch()
	r.letIn(t)
	for range 20 {
		hub.makeAgain(t, view.view.Kind)
		token.requireStays(t)
		browser.requireStays(t)
	}
	later := view.openAs(t, rig, "the later token", credentials["later token"])
	later.outside = true
	if shown, names := view.shown(t, later), hiddenTextOf(t, later.body); shown != held || len(names) != 0 {
		t.Fatalf("a token that joins the shared view gets %+v and the names %v, want %+v and none", shown, names, held)
	}
	requireViewSubscribers(t, hub, view, "before the server hears of the grant", 3)
	if epochEnded(epoch) {
		t.Fatal("the server heard of the grant before its notice")
	}

	browser.outside = false
	if noticeLost {
		passAccessRefreshAt(t, r.fake, r.started.Add(socketAccessRefreshInterval))
	} else {
		notifyChannel(t, rig.database, store.AccessChangedChannel, "")
	}
	testwait.Receive(t, "the end of the access that the sockets keep", epoch)
	browser.reach(t, gained)
	hub.makeAgain(t, view.view.Kind)
	for _, page := range []*sharedViewPage{token, later} {
		page.requireStays(t)
	}
	requireViewSubscribers(t, hub, view, "after the server heard of the grant", 1, 2)
}

func (r *hubRig) makeAgain(t *testing.T, kind string) {
	t.Helper()
	r.hub.mu.Lock()
	g := r.hub.generation
	for _, view := range g.views {
		if view.spec.kind == kind {
			r.hub.markDirtyLocked(g, view, r.clock.Now(), deliveryCauseSubscribe)
		}
	}
	r.hub.mu.Unlock()
	r.settle(t)
}

func requireViewSubscribers(t *testing.T, hub *hubRig, shared *sharedView, when string, want ...int) {
||||||| BASE
func requireViewSubscribers(t *testing.T, hub *hubRig, shared *sharedView, when string, want ...int) {
=======
func requireHeldOpen(t *testing.T, answer *privacyanswer.Guard, database *store.Store) {
>>>>>>> THEIRS
	t.Helper()
	if err := answer.Check(t.Context(), database); err != nil || !answer.HeldOpen() {
		t.Fatalf("the check with nothing restricted: held open=%t, %v", answer.HeldOpen(), err)
	}
}

func passAccessRefresh(t *testing.T, fake *clocktest.Fake) {
	t.Helper()
	due := fake.Now().Add(socketAccessRefreshInterval)
	awaitArmedAt(t, fake, "the socket access refresh", due)
	fake.Set(due)
	awaitArmedAt(t, fake, "the socket access refresh after this one", due.Add(socketAccessRefreshInterval))
}

<<<<<<< OURS
type sharedView struct {
	view DeliveryLiveView
	// judging is the delivery view that the hub needs for a verdict, where view is of another kind.
	judging *DeliveryLiveView
	// show makes the view show one thing more, which belongs to issue.
	show  func(t *testing.T, issue string)
	shown func(t *testing.T, page *sharedViewPage) shownThings
	// refused says that a page without VAULT gets no such view.
	refused bool
||||||| BASE
type sharedView struct {
	view DeliveryLiveView
	// judging is the delivery view that the hub needs for a verdict, where view is of another kind.
	judging *DeliveryLiveView
	// show makes the view show one thing more, which belongs to issue.
	show  func(t *testing.T, issue string)
	shown func(t *testing.T, page *sharedViewPage) shownThings
=======
// accessRig is a live socket server with the public projects OPEN and VAULT, on a clock that the test moves.
type accessRig struct {
	*liveSocketRig
	reads  *accessReads
	fake   *clocktest.Fake
	answer *privacyanswer.Guard
	issue  string
>>>>>>> THEIRS
}

// newAccessRig is an accessRig whose process checks whether anything is restricted, or does not where checked is false.
func newAccessRig(t *testing.T, checked bool) *accessRig {
	t.Helper()
	reads, fake := &accessReads{}, clocktest.New(time.Now())
	options := testServerOptions{
		store: tracePublicSocketStore(t, storetest.Open(t), reads), clock: fake,
		liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
	}
<<<<<<< OURS
	from := opened.Add(-48 * time.Hour)
	view := &sharedView{}
	switch kind {
	case deliveryLiveTimeline:
		view.view = timelineRange(from, opened, "")
		view.show = func(t *testing.T, issue string) { pull(t, issue, false) }
		view.shown = func(t *testing.T, page *sharedViewPage) shownThings {
			var keys []string
			for _, pr := range decodeSharedBody[deliveryTimelineWithMeasures](t, page).PRs {
				keys = append(keys, *pr.Issue)
			}
			return thingsOf(keys)
		}
	case deliveryLiveMeasures:
		view.view = measuresRange(from, opened, "")
		view.show = func(t *testing.T, issue string) { setIssuePriority(t, rig.handler, issue, 0) }
		view.shown = func(t *testing.T, page *sharedViewPage) shownThings {
			return thingsOf(slices.Collect(maps.Keys(unownedP0Keys(t, page.body, kind))))
		}
	case deliveryLivePipeline:
		view.view = livePipelineView(&opened)
		view.show = func(t *testing.T, issue string) { pull(t, issue, false) }
		view.shown = func(t *testing.T, page *sharedViewPage) (shown shownThings) {
			for _, day := range decodeSharedBody[deliveryPipelineResponse](t, page).OpenedToMerge.Days {
				if day.Day == opened.Format(time.DateOnly) {
					shown.open += day.N
				} else {
					shown.vault += day.N
				}
			}
			return shown
		}
	case legionBoardView:
		view.view = legionView("OPEN")
		view.show = func(t *testing.T, issue string) { report(t, issue, legion.FieldPhase, "implementing") }
		view.shown = func(t *testing.T, page *sharedViewPage) shownThings {
			var keys []string
			for _, column := range decodeSharedBody[legionBoardResponse](t, page).Columns {
				for _, card := range column.Cards {
					if card.Key != watched {
						keys = append(keys, card.Key)
					}
				}
			}
			return thingsOf(keys)
		}
	case legionIssueView:
		view.view = legionIssueSubscription(watched)
		var blockers []string
		view.show = func(t *testing.T, issue string) {
			blockers = append(blockers, issue)
			report(t, legion.AdmissionKey, legion.FieldAdmission, map[string]any{
				"cap": 2, "active": []string{}, "waiting": []string{},
				"blocked": []map[string]any{{"issue": watched, "blockedBy": blockers}},
			})
		}
		view.shown = func(t *testing.T, page *sharedViewPage) shownThings {
			state := decodeSharedBody[legionIssueResponse](t, page).State
			if state == nil {
				return shownThings{}
			}
			return thingsOf(state.BlockedBy)
		}
	case hiddenLegionIssue:
		const hidden = "VAULT-1"
		nameLegionDaemon(t, rig.handler, "VAULT", "http://legion-vault.internal:13370")
		seedLegionRead(t, database, "VAULT", opened.Add(-time.Hour), "")
		view.view, view.refused = legionIssueSubscription(hidden), true
		view.show = func(t *testing.T, issue string) {
			if issue != hidden {
				return
			}
			heard := hub.mark()
			seedLegionObservation(t, database, "VAULT", hidden, legion.FieldPhase, `"implementing"`, opened.Add(-time.Hour))
			notifyChannel(t, database, legion.StateChannel, "VAULT")
			hub.waitFor(t, heard, "the hub to hear of the daemon's report", notified(legion.StateChannel, "VAULT"))
		}
		view.shown = func(t *testing.T, page *sharedViewPage) shownThings {
			if page.body == nil || decodeSharedBody[legionIssueResponse](t, page).State == nil {
				return shownThings{}
			}
			return shownThings{vault: 1}
		}
	case sharedFreshness, sharedFreshnessBesideLegion:
		view.view = measuresRange(from, opened, "")
		if kind == sharedFreshnessBesideLegion {
			view.judging = new(view.view)
			view.view = legionView("OPEN")
		}
		failure := "GitHub 502 while reading"
		view.show = func(t *testing.T, issue string) {
			pr := pull(t, issue, true)
			if err := delivery.MarkPullRequestUnfetchable(t.Context(), database.Pool, pr.Repo, pr.Number, "gone"); err != nil {
				t.Fatal(err)
			}
			failure += " " + issue
			if err := delivery.RecordReconcileError(t.Context(), database.Pool, failure); err != nil {
				t.Fatal(err)
			}
			hub.waitFreshnessHeard(t, "the hub to hear of the reconcile error", func(heard deliveryFreshnessHeard) bool {
				return heard.lastError != nil && *heard.lastError == failure
			})
		}
		view.shown = func(_ *testing.T, page *sharedViewPage) shownThings {
			named := strings.Count(deref(page.freshness.LastError), "VAULT-")
			return shownThings{open: page.freshness.UnfetchableCount - named, vault: named}
		}
	default:
		t.Fatalf("no live view of kind %q", kind)
||||||| BASE
	from := opened.Add(-48 * time.Hour)
	view := &sharedView{}
	switch kind {
	case deliveryLiveTimeline:
		view.view = timelineRange(from, opened, "")
		view.show = func(t *testing.T, issue string) { pull(t, issue, false) }
		view.shown = func(t *testing.T, page *sharedViewPage) shownThings {
			var keys []string
			for _, pr := range decodeSharedBody[deliveryTimelineWithMeasures](t, page).PRs {
				keys = append(keys, *pr.Issue)
			}
			return thingsOf(keys)
		}
	case deliveryLiveMeasures:
		view.view = measuresRange(from, opened, "")
		view.show = func(t *testing.T, issue string) { setIssuePriority(t, rig.handler, issue, 0) }
		view.shown = func(t *testing.T, page *sharedViewPage) shownThings {
			return thingsOf(slices.Collect(maps.Keys(unownedP0Keys(t, page.body, kind))))
		}
	case deliveryLivePipeline:
		view.view = livePipelineView(&opened)
		view.show = func(t *testing.T, issue string) { pull(t, issue, false) }
		view.shown = func(t *testing.T, page *sharedViewPage) (shown shownThings) {
			for _, day := range decodeSharedBody[deliveryPipelineResponse](t, page).OpenedToMerge.Days {
				if day.Day == opened.Format(time.DateOnly) {
					shown.open += day.N
				} else {
					shown.vault += day.N
				}
			}
			return shown
		}
	case legionBoardView:
		view.view = legionView("OPEN")
		view.show = func(t *testing.T, issue string) { report(t, issue, legion.FieldPhase, "implementing") }
		view.shown = func(t *testing.T, page *sharedViewPage) shownThings {
			var keys []string
			for _, column := range decodeSharedBody[legionBoardResponse](t, page).Columns {
				for _, card := range column.Cards {
					if card.Key != watched {
						keys = append(keys, card.Key)
					}
				}
			}
			return thingsOf(keys)
		}
	case legionIssueView:
		view.view = legionIssueSubscription(watched)
		var blockers []string
		view.show = func(t *testing.T, issue string) {
			blockers = append(blockers, issue)
			report(t, legion.AdmissionKey, legion.FieldAdmission, map[string]any{
				"cap": 2, "active": []string{}, "waiting": []string{},
				"blocked": []map[string]any{{"issue": watched, "blockedBy": blockers}},
			})
		}
		view.shown = func(t *testing.T, page *sharedViewPage) shownThings {
			state := decodeSharedBody[legionIssueResponse](t, page).State
			if state == nil {
				return shownThings{}
			}
			return thingsOf(state.BlockedBy)
		}
	case sharedFreshness, sharedFreshnessBesideLegion:
		view.view = measuresRange(from, opened, "")
		if kind == sharedFreshnessBesideLegion {
			view.judging = new(view.view)
			view.view = legionView("OPEN")
		}
		failure := "GitHub 502 while reading"
		view.show = func(t *testing.T, issue string) {
			pr := pull(t, issue, true)
			if err := delivery.MarkPullRequestUnfetchable(t.Context(), database.Pool, pr.Repo, pr.Number, "gone"); err != nil {
				t.Fatal(err)
			}
			failure += " " + issue
			if err := delivery.RecordReconcileError(t.Context(), database.Pool, failure); err != nil {
				t.Fatal(err)
			}
			hub.waitFreshnessHeard(t, "the hub to hear of the reconcile error", func(heard deliveryFreshnessHeard) bool {
				return heard.lastError != nil && *heard.lastError == failure
			})
		}
		view.shown = func(_ *testing.T, page *sharedViewPage) shownThings {
			named := strings.Count(deref(page.freshness.LastError), "VAULT-")
			return shownThings{open: page.freshness.UnfetchableCount - named, vault: named}
		}
	default:
		t.Fatalf("no live view of kind %q", kind)
=======
	if checked {
		options.privacyAnswer = newPrivacyAnswer(t, fake)
>>>>>>> THEIRS
	}
	rig := &accessRig{liveSocketRig: newLiveSocketRig(t, options, nil), reads: reads, fake: fake, answer: options.privacyAnswer}
	rig.issue = createPlainIssue(t, rig.handler, "OPEN")
	createTestProject(t, rig.handler, "VAULT")
	if checked {
		requireHeldOpen(t, rig.answer, rig.database)
	}
	return rig
}

func (rig *accessRig) watchEvents(t *testing.T) *socketClient {
	t.Helper()
<<<<<<< OURS
	return view.openAs(t, rig, login, asUser(login))
}

func (view *sharedView) openAs(t *testing.T, rig *liveSocketRig, name string, credential http.Header) *sharedViewPage {
	t.Helper()
	page := &sharedViewPage{view: view, name: name, client: rig.dialBuild(t, "dev", credential)}
	page.client.send(t, deliverySubscribe("view", view.view))
	if view.refused {
		page.client.refusal(t, "view", apicode.NotFound.V1Name())
		return page
	}
	page.hold(t, page.client.snapshot(t, "view"))
	return page
||||||| BASE
	page := &sharedViewPage{view: view, name: login, client: rig.dialBuild(t, "dev", asUser(login))}
	page.client.send(t, deliverySubscribe("view", view.view))
	page.hold(t, page.client.snapshot(t, "view"))
	return page
=======
	client := rig.dialBuild(t, "dev", asUser("bob"))
	subscribeEvents(t, client, "events", nil)
	rig.requireNextEvent(t, client, "with every read answered")
	return client
>>>>>>> THEIRS
}

func (rig *accessRig) requireNextEvent(t *testing.T, client *socketClient, when string) {
	t.Helper()
	want := seedEvents(t, rig.database, rig.issue, 1, 0)
	if got := nextEventID(t, client, "events"); got != want {
		t.Fatalf("the event %s = %d, want %d", when, got, want)
	}
}

// outlastTheAnswer moves the clock 40 seconds on, past the 30 for which an open answer stands, and fails each check.
func (rig *accessRig) outlastTheAnswer(t *testing.T) {
	t.Helper()
	rig.reads.down.Store(true)
	for range 8 {
		if err := rig.answer.Check(t.Context(), rig.database); err == nil {
			t.Fatal("the check answered while its reads fail")
		}
		passAccessRefresh(t, rig.fake)
	}
	if rig.answer.HeldOpen() {
		t.Fatal("the open answer still stands after 40 seconds of failed checks")
	}
}

func (rig *accessRig) viewer(t *testing.T) model.Viewer {
	t.Helper()
	reader, _, err := rig.served.liveSocketReader(t.Context(), rig.sockets(t, 1)[0])
	if err != nil {
		t.Fatalf("read what the open socket sees: %v", err)
	}
	return *reader.Viewer
}

func (rig *accessRig) hideVault(t *testing.T) {
	t.Helper()
	seedExec(t, rig.database, "make VAULT private with no event and no notice", `update projects set visibility = 'private' where key = 'VAULT'`)
}

func (rig *accessRig) requireVaultHidden(t *testing.T) {
	t.Helper()
	if viewer := rig.viewer(t); !viewer.AnyPrivate || slices.Contains(viewer.Sees, "VAULT") || !slices.Contains(viewer.Sees, "OPEN") {
		t.Fatalf("the open socket sees %v (any private: %t), want OPEN alone beside the private VAULT", viewer.Sees, viewer.AnyPrivate)
	}
}

func TestAnOpenSocketReadsNoAccessWhileNothingIsRestricted(t *testing.T) {
	t.Parallel()
	for _, process := range []struct {
		name    string
		checked bool
	}{{"a process that checks", true}, {"control: a process that does not", false}} {
		t.Run(process.name, func(t *testing.T) {
			t.Parallel()
			rig := newAccessRig(t, process.checked)
			client := rig.watchEvents(t)
			epoch, before := rig.served.socketAccess.Epoch(), rig.reads.viewers.Load()
			for range 4 {
				passAccessRefresh(t, rig.fake)
				rig.requireNextEvent(t, client, "after a refresh fell due")
			}
			reads, ended := rig.reads.viewers.Load()-before, epochEnded(epoch)
			if process.checked && (reads != 0 || ended) {
				t.Errorf("20 seconds of one open socket read its access %d times (kept access ended: %t), want none", reads, ended)
			}
			if !process.checked && (reads == 0 || !ended) {
				t.Errorf("the control read its access %d times (kept access ended: %t), so the counter shows nothing", reads, ended)
			}
		})
	}
}

func TestAnOpenSocketOutlivesFailedAccessReads(t *testing.T) {
	t.Parallel()
	t.Run("longer than an open answer stands", func(t *testing.T) {
		t.Parallel()
		rig := newAccessRig(t, true)
		client := rig.watchEvents(t)
		epoch := rig.served.socketAccess.Epoch()
		rig.outlastTheAnswer(t)
		if epochEnded(epoch) {
			t.Error("the refresh ended the kept access though no read of whether anything is restricted answered")
		}
		rig.requireNextEvent(t, client, "after 40 seconds of failed reads")
		rig.served.socketAccess.Invalidate()
		rig.requireNextEvent(t, client, "after the kept access ended and its read failed")

		rig.reads.down.Store(false)
		rig.hideVault(t)
		epoch = rig.served.socketAccess.Epoch()
		if err := rig.answer.Check(t.Context(), rig.database); err != nil {
			t.Fatal(err)
		}
		testwait.Receive(t, "the first check that answers to end the kept access", epoch)
		rig.requireVaultHidden(t)

		rig.reads.down.Store(true)
		rig.served.socketAccess.Invalidate()
		if reason := client.endedAs(t, "events"); reason != "behind" {
			t.Errorf("a failed read once VAULT is private ended the view as %q, want behind", reason)
		}
	})
	t.Run("control: with no check, the first failed read ends the view", func(t *testing.T) {
		t.Parallel()
		rig := newAccessRig(t, false)
		client := rig.watchEvents(t)
		rig.reads.down.Store(true)
		passAccessRefresh(t, rig.fake)
		if reason := client.endedAs(t, "events"); reason != "behind" {
			t.Errorf("the view ended as %q, want behind", reason)
		}
	})
}

func TestADeliveryFrameOutlivesAFailedAccessRead(t *testing.T) {
	t.Parallel()
	for _, process := range []struct {
		name    string
		checked bool
	}{{"a process that checks", true}, {"control: a process that does not", false}} {
		t.Run(process.name, func(t *testing.T) {
			t.Parallel()
			rig := newAccessRig(t, process.checked)
			seedHubSettings(t, rig.database)
			writer := newIdleWriterHold(t)
			rig.served.liveWriterBeforePick = writer.beforePick
			writer.holdNext()
			client := rig.dialBuild(t, "dev", asUser("bob"))
			writer.waitHeld(t)
			socket := rig.sockets(t, 1)[0]
			now := rig.fake.Now()
			client.send(t, deliverySubscribe("timeline", timelineRange(now.Add(-48*time.Hour), now, "")))
			waitUntil(t, "the timeline's snapshot to queue behind the held writer", func() bool { return len(socket.queue) > 0 })
			rig.reads.down.Store(true)
			rig.served.socketAccess.Invalidate()
			writer.release()
			if process.checked {
				client.snapshot(t, "timeline")
				return
			}
			if code, _ := client.closeCode(t); code != gws.CloseTryAgainLater {
				t.Errorf("the control closed its socket with %d, want %d", code, gws.CloseTryAgainLater)
			}
		})
	}
}

// A restriction commits only after every open answer has ended, so the notice that finds one ended can be the
// restriction's own.
func TestANoticeMustBeReadOnceTheOpenAnswerHasEnded(t *testing.T) {
	t.Parallel()
	t.Run("ended", func(t *testing.T) {
		t.Parallel()
		rig := newAccessRig(t, true)
		client := rig.watchEvents(t)
		rig.outlastTheAnswer(t)
		rig.served.hearAccessChange("")
		if reason := client.endedAs(t, "events"); reason != "behind" {
			t.Errorf("the view ended as %q, want behind", reason)
		}
	})
	t.Run("control: standing", func(t *testing.T) {
		t.Parallel()
		rig := newAccessRig(t, true)
		client := rig.watchEvents(t)
		rig.reads.down.Store(true)
		epoch := rig.served.socketAccess.Epoch()
		rig.served.hearAccessChange("")
		testwait.Receive(t, "the notice to end the kept access", epoch)
		rig.requireNextEvent(t, client, "after a notice whose read failed")
	})
}

func TestTheRefreshReadsAgainOnceTheOpenAnswerHasEnded(t *testing.T) {
	t.Parallel()
	rig := newAccessRig(t, true)
	rig.watchEvents(t)
	epoch := rig.served.socketAccess.Epoch()
	for range 5 {
		passAccessRefresh(t, rig.fake)
	}
	if epochEnded(epoch) {
		t.Fatal("a refresh ended the kept access while the open answer stood")
	}
	passAccessRefresh(t, rig.fake)
	if !epochEnded(epoch) {
		t.Fatal("the refresh after 30 seconds with no check left the kept access alone")
	}
	rig.hideVault(t)
	passAccessRefresh(t, rig.fake)
	rig.requireVaultHidden(t)
}

func TestAProjectMadeBesideAnOpenSocketIsServedOnIt(t *testing.T) {
	t.Parallel()
	t.Run("its board, with no notice heard", newProjectsBoardIsServed)
	t.Run("its first issue in timeline and measures", newProjectsFirstIssueIsServed)
	t.Run("a project that the release before makes, which gives no notice", silentProjectRenewsTheViewer)
}

func newProjectsBoardIsServed(t *testing.T) {
	t.Parallel()
	rig := newAccessRig(t, true)
	client := rig.dialBuild(t, "dev", asUser("bob"))
	createTestProject(t, rig.handler, "NEXT")
	nameLegionDaemon(t, rig.handler, "NEXT", "http://legion-next.internal:13370")
	if sees := rig.viewer(t).Sees; slices.Contains(sees, "NEXT") {
		t.Fatalf("the kept access sees %v, so the board does not show that its subscription reads afresh", sees)
	}
	client.send(t, deliverySubscribe("board", legionView("NEXT")))
	if project := legionBodyProject(t, client.snapshot(t, "board").Body); project != "NEXT" {
		t.Errorf("the board is of %q, want NEXT", project)
	}
}

func newProjectsFirstIssueIsServed(t *testing.T) {
	t.Parallel()
	const title = "The first issue of a new project"
	database := storetest.Open(t)
	notices := newNoticeHub(database)
	fake := clocktest.New(noonToday())
	answer := newPrivacyAnswer(t, fake)
	rig := newLiveSocketRig(t, testServerOptions{
		store: database, notices: notices.hub, clock: fake, privacyAnswer: answer,
		liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
	}, nil)
	hub := rig.hubOnClock(fake)
	createPlainIssue(t, rig.handler, "OPEN")
	seedHubSettings(t, database)
	now := fake.Now()
	upsertPR(t, database, hubPR(1, now.Add(-3*time.Hour)))
	notices.run(t)
	requireHeldOpen(t, answer, database)

	client := rig.dialBuild(t, "dev", asUser("bob"))
	from, to := now.Add(-48*time.Hour), now.Add(time.Hour)
	client.send(t, deliverySubscribe(deliveryLiveTimeline, timelineRange(from, to, "")))
	client.send(t, deliverySubscribe(deliveryLiveMeasures, measuresRange(from, to, "")))
	held := map[string]json.RawMessage{}
	takeUntil := func(what string, arrived func() bool) {
		t.Helper()
		for !arrived() {
			switch frame := client.next(t, what).(type) {
			case DeliveryLiveSnapshot:
				held[frame.Sub] = frame.Body
			case DeliveryLiveDelta:
				held[frame.Sub] = applyLiveDelta(t, frame.Sub, held[frame.Sub], frame)
			case DeliveryLiveFreshness:
			default:
				t.Fatalf("frame %+v while waiting for %s", frame, what)
			}
		}
	}
	requireAsRead := func(kind string) {
		t.Helper()
		got := liveComparable(t, mustEncodeLive(t, kind, held[kind]))
		want := liveComparable(t, mustEncodeLive(t, kind, freshViewBody(t, rig.handler, database, kind, held[kind], "")))
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("the %s view on the open socket differs from its route:\nsocket: %v\nroute:  %v", kind, got, want)
		}
	}
	shows := func(kind, text string) bool { return strings.Contains(string(held[kind]), text) }
	takeUntil("both first snapshots", func() bool { return len(held) == 2 })
	hub.settleConnected(t)
	hub.settlePastQuiet(t)

	epoch := rig.served.socketAccess.Epoch()
	createTestProject(t, rig.handler, "NEXT")
	issue := createdIssue(t, "file the new project's first issue", dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "NEXT", "title": title, "priority": 0}, "alice")).Key
	testwait.Receive(t, "the new project's notice to end the kept access", epoch)
	hub.passQuiet(t)
	takeUntil("the first issue among the unowned P0 issues of both views", func() bool {
		return shows(deliveryLiveTimeline, title) && shows(deliveryLiveMeasures, title)
	})
	requireAsRead(deliveryLiveTimeline)
	requireAsRead(deliveryLiveMeasures)

	pr := hubPR(2, now.Add(-time.Hour))
	pr.IssueKey = &issue
	upsertPR(t, database, pr)
	hub.passQuiet(t)
	takeUntil("the title and priority on the first issue's pull request", func() bool {
		return shows(deliveryLiveTimeline, `"issue_title":"`+title+`"`) && shows(deliveryLiveTimeline, `"priority":"P0"`)
	})
	requireAsRead(deliveryLiveTimeline)
}

func silentProjectRenewsTheViewer(t *testing.T) {
	t.Parallel()
	rig := newAccessRig(t, true)
	client := rig.watchEvents(t)
	if sees := rig.viewer(t).Sees; slices.Contains(sees, "NEXT") {
		t.Fatalf("the socket sees %v before NEXT is made", sees)
	}
	createTestProject(t, rig.handler, "NEXT")
	if _, event := nextEvent(t, client, "events"); event.Type != "project.created" {
		t.Fatalf("the event after NEXT is made = %+v, want its project.created", event)
	}
	if sees := rig.viewer(t).Sees; !slices.Contains(sees, "NEXT") {
		t.Errorf("the socket sees %v once it was sent NEXT's project.created, want NEXT there", sees)
	}
}
