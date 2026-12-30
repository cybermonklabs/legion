package api

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/privacyanswer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAnAccessChangeAppliesFromTheNextRelayedBatch(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedPeople(t, database, "alice", "bob")
	notices := newNoticeHub(database)
	rig := newLiveSocketRig(t, testServerOptions{
		store: database, notices: notices.hub, liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
	}, nil)
	public := createPlainIssue(t, rig.handler, "OPEN")
	hidden := createPlainIssue(t, rig.handler, "VAULT")
	client := rig.dialBuild(t, "dev", asUser("bob"))
	subscribeEvents(t, client, "events", nil)
	notices.run(t)
	first := seedEvents(t, database, hidden, 1, 0)
	if got := nextEventID(t, client, "events"); got != first {
		t.Fatalf("event while VAULT is public = %d, want %d", got, first)
	}
	epoch := rig.served.socketAccess.Epoch()
	hideSocketProject(t, rig)
	testwait.Receive(t, "the access notice", epoch)
	revokedID := seedEvents(t, database, hidden, 1, 0)
	publicID := seedEvents(t, database, public, 1, 0)
	for {
		_, event := nextEvent(t, client, "events")
		if event.ID == revokedID || event.IssueKey != nil && *event.IssueKey == hidden {
			t.Fatalf("next relayed batch leaked hidden event %d of %s", event.ID, hidden)
		}
		if event.ID == publicID {
			break
		}
	}
}

func TestAFeedWhoseReaderCannotBeReadOnceLosesNoEvent(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedPeople(t, database, "alice", "bob")
	notices := newNoticeHub(database)
	reads := &failedViewerReads{person: "bob"}
	rig := newLiveSocketRig(t, testServerOptions{
		store: database, notices: notices.hub, tracer: reads, liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
	}, nil)
	public := createPlainIssue(t, rig.handler, "OPEN")
	hidden := createPlainIssue(t, rig.handler, "VAULT")
	client := rig.dialBuild(t, "dev", asUser("bob"))
	subscribeEvents(t, client, "events", nil)
	notices.run(t)
	seen := seedEvents(t, database, public, 1, 0)
	if got := nextEventID(t, client, "events"); got != seen {
		t.Fatalf("event while VAULT is public = %d, want %d", got, seen)
	}
	reads.armed.Store(true)
	epoch := rig.served.socketAccess.Epoch()
	hideSocketProject(t, rig)
	testwait.Receive(t, "the access notice", epoch)
	hiddenID := seedEvents(t, database, hidden, 1, 0)
	unread := seedEvents(t, database, public, 1, 0)
	if reason := client.endedAs(t, "events"); reason != liveEndedBehind {
		t.Fatalf("the feed of an unread reader ended as %q, want %q", reason, liveEndedBehind)
	}
	if reads.reads.Load() == 0 {
		t.Fatal("control: no read of bob's access failed")
	}
	reads.armed.Store(false)
	if start := subscribeEventsStart(t, client, "events", &seen); !start.ReplayComplete {
		t.Fatalf("the replay after the feed ended is incomplete: %+v", start)
	}
	if got := nextEventID(t, client, "events"); got != unread {
		t.Fatalf("the first event of the new feed = %d, want %d; the hidden event is %d", got, unread, hiddenID)
	}
}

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

func sharedViewAcrossAPrivateTurn(t *testing.T, kind string, noticeLost bool) {
	t.Helper()
	database := storetest.Open(t)
	seedPeople(t, database, "alice", "bob")
	started := noonToday()
	fake := clocktest.New(started)
	server, uri := testnats.Start(t)
	createPrivacyAnswerBucket(t, uri)
	answer := privacyAnswerOn(t, server, fake)
	writes, notices := &heldWrites{}, newNoticeHub(database)
	rig := newLiveSocketRig(t, testServerOptions{
		store: database, notices: notices.hub, clock: fake, privacyAnswer: answer, privacyHubConfigured: true,
		liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
	}, writes.listen)
	resumed := make(chan struct{})
	resume := sync.OnceFunc(func() { close(resumed) })
	defer resume()
	// The relay ends the kept access too, once it reads an event beside a private project. Held, it leaves that to the
	// notice or to the refresh alone.
	var relayHeld atomic.Bool
	rig.served.eventRelay.aroundPage = func() func() {
		if relayHeld.Load() {
			<-resumed
		}
		return nil
	}
	hub := rig.hubOnClock(fake)
	issues := map[string][]string{}
	for _, project := range []string{"OPEN", "VAULT"} {
		issues[project] = []string{
			createPlainIssue(t, rig.handler, project),
			createProjectIssue(t, rig.handler, project, "Second", "Plan"),
			createProjectIssue(t, rig.handler, project, "Third", "Plan"),
		}
	}
	giveVaultItsOwner(t, rig)
	view := newSharedView(t, kind, rig, hub, issues["OPEN"][0])
	open, vault := issues["OPEN"][1:], issues["VAULT"]
	if !noticeLost {
		notices.runHeard(t)
	}
	requireHeldOpen(t, answer, database)

	alice := view.open(t, rig, "alice")
	hub.settleConnected(t)
	hub.settlePastQuiet(t)
	bob := view.open(t, rig, "bob")
	sockets := rig.sockets(t, 2)
	requireViewSubscribers(t, hub, view, "while everything is public", 2)
	neverHeld := httptest.NewServer(rig.handler)
	testcleanup.Add(t, neverHeld.Close)
	unheld := *rig
	unheld.url = "ws" + strings.TrimPrefix(neverHeld.URL, "http") + "/ws/live"
	bobUnheld := view.open(t, &unheld, "bob")
	bobUnheld.name = "the unheld bob"
	if view.judging != nil {
		judging := unheld.dialBuild(t, "dev", asUser("alice"))
		judging.send(t, deliverySubscribe("judging", *view.judging))
		judging.snapshot(t, "judging")
	}
	view.show(t, open[0])
	view.show(t, vault[0])
	hub.passQuiet(t)
	for _, page := range []*sharedViewPage{alice, bob, bobUnheld} {
		page.reach(t, shownThings{open: 1, vault: 1})
		page.requireStays(t)
	}
	requireViewSubscribers(t, hub, view, "while everything is public", 3)

	epoch, refresh := turnPrivateFromAnotherProcess(t, rig, fake, started, answer, privacyAnswerOn(t, server, fake), true, func() {
		writes.hold(t)
		for _, page := range []*sharedViewPage{alice, bob} {
			page.mark(t)
		}
		waitUntil(t, "each writer held in the answer to its page's mark", func() bool { return int(writes.waiting.Load()) == len(sockets) })
		view.show(t, vault[1])
		hub.settlePastQuiet(t)
		for _, socket := range sockets {
			if len(socket.queue) == 0 {
				t.Fatalf("no frame of the shared view is queued for %s behind the held write", socket.caller.ID)
			}
		}
		bobUnheld.reach(t, shownThings{open: 1, vault: 2})
		bobUnheld.requireStays(t)
		relayHeld.Store(true)
	})
	turned := fake.Now()
	if noticeLost {
		if epochEnded(epoch) {
			t.Fatal("the server heard of the change, whose notice is lost, before its refresh")
		}
		passAccessRefreshAt(t, fake, refresh)
		refresh = refresh.Add(socketAccessRefreshInterval)
	} else {
		testwait.Receive(t, "the notice to end the access that the sockets keep", epoch)
	}
	bob.outside, bobUnheld.outside = true, true
	writes.release()
	bob.reach(t, shownThings{open: 1})
	bobUnheld.reach(t, shownThings{open: 1})
	if took := fake.Now().Sub(turned); took > 10*time.Second {
		t.Errorf("bob's page lost VAULT %v after it turned private, want at most 10s", took)
	}
	alice.reach(t, shownThings{open: 1, vault: 2})
	bobLater := view.open(t, rig, "bob")
	bobLater.name, bobLater.outside = "the later bob", true
	bobLater.reach(t, shownThings{open: 1})
	requireViewSubscribers(t, hub, view, "once VAULT is private", 1, 3)

	resume()
	view.show(t, vault[2])
	hub.passQuiet(t)
	alice.reach(t, shownThings{open: 1, vault: 3})
	view.show(t, open[1])
	hub.passQuiet(t)
	alice.reach(t, shownThings{open: 2, vault: 3})
	for _, page := range []*sharedViewPage{bob, bobUnheld, bobLater} {
		page.reach(t, shownThings{open: 2})
	}

	// A body still on its way at the refresh is refused and sent again, and its snapshot brings the verdict along.
	verdicts := map[*sharedViewPage]int{}
	for page, want := range map[*sharedViewPage]shownThings{alice: {open: 2, vault: 3}, bob: {open: 2}, bobUnheld: {open: 2}, bobLater: {open: 2}} {
		page.settle(t, hub, want)
		verdicts[page] = len(page.verdicts)
	}
	passAccessRefreshAt(t, fake, refresh)
	waitUntil(t, "the hub to have read each reader and made each view again after a refresh", func() bool {
		hub.hub.mu.Lock()
		defer hub.hub.mu.Unlock()
		for _, view := range hub.hub.generation.views {
			if view.computing || view.dirty || view.staleEpoch() {
				return false
			}
			for sub := range view.subs {
				if epochEnded(sub.readerEpoch) {
					return false
				}
			}
		}
		return true
	})
	for page, sent := range verdicts {
		page.requireStays(t)
		for _, extra := range page.verdicts[sent:] {
			t.Errorf("a refresh that changed nothing sent %s's page a freshness frame with error %q and count %d, want none",
				page.name, deref(extra.Freshness.LastError), extra.Freshness.UnfetchableCount)
		}
	}
}

// TestASharedViewIsReadWithTheAccessInItsKey: a browser and a token that lists no project have one view open while their
// person is let into a private project, and nobody tells the server. The browser may see the project from then on, and the
// token never may. Control: take access.CallerKey out of liveReaderKey, so that the two share the view.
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

func newSilentAccessRig(t *testing.T, kind string, tracers ...pgx.QueryTracer) *silentAccessRig {
	t.Helper()
	r := &silentAccessRig{started: noonToday(), person: "bob@example.com"}
	database := storetest.Open(t)
	seedPeople(t, database, "alice", r.person)
	for _, tracer := range tracers {
		database = tracePublicSocketStore(t, database, tracer)
	}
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

// pagesReadAgain runs change once, at the next read of person's access that no snapshot makes.
type pagesReadAgain struct {
	person string
	change atomic.Pointer[func()]
}

func (p *pagesReadAgain) TraceQueryStart(ctx context.Context, conn *pgx.Conn, query pgx.TraceQueryStartData) context.Context {
	if query.SQL != access.VisibleProjectsSQL || conn.PgConn().TxStatus() != 'I' {
		return ctx
	}
	if person, ok := query.Args[0].(*string); !ok || person == nil || *person != p.person {
		return ctx
	}
	if change := p.change.Swap(nil); change != nil {
		(*change)()
	}
	return ctx
}

func (*pagesReadAgain) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// TestALegionViewIsNotSentWithTheAccessOfItsSnapshotAlone: a person's access changes before a view is read and changes
// back before the hub reads what its pages see, and nobody tells the server. The key of the view and the pages agree, and
// the snapshot differs. Control: have readLegionBoardView report the access that the view was subscribed with.
func TestALegionViewIsNotSentWithTheAccessOfItsSnapshotAlone(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{legionBoardView, legionIssueView, hiddenLegionIssue} {
		for name, sees := range map[string]bool{"let in for a moment": false, "taken out for a moment": true} {
			t.Run(kind+", "+name, func(t *testing.T) {
				t.Parallel()
				again := &pagesReadAgain{person: "bob@example.com"}
				rig := newSilentAccessRig(t, kind, again)
				shown, before, after := shownThings{open: 1}, rig.letIn, rig.takeOut
				if sees {
					shown.vault, before, after = 1, rig.takeOut, rig.letIn
					rig.letIn(t)
					rig.view.refused = false
				}
				if kind == hiddenLegionIssue {
					shown.open = 0
				}
				page := rig.view.openAs(t, rig.liveSocketRig, "the browser", asUser(rig.person))
				page.outside = !sees
				rig.hub.settleConnected(t)
				rig.showThings(t)
				page.reach(t, shown)
				page.requireStays(t)

				before(t)
				again.change.Store(new(func() { after(t) }))
				rig.hub.makeAgain(t, rig.view.view.Kind)
				rig.hub.settlePastQuiet(t)
				if again.change.Load() != nil {
					t.Fatal("control: the hub did not read again what the page's reader sees")
				}
				page.requireStays(t)
				later := rig.view.openAs(t, rig.liveSocketRig, "a later page", asUser(rig.person))
				if got := rig.view.shown(t, later); got != shown {
					t.Errorf("a later page shows %+v, want %+v", got, shown)
				}
			})
		}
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
	requireViewSubscribers(t, hub, view, "before the grant", 1, 1)

	browser.outside = false
	r.letIn(t)
	for range 20 {
		hub.makeAgain(t, view.view.Kind)
		token.requireStays(t)
	}
	later := view.openAs(t, rig, "the later token", credentials["later token"])
	later.outside = true
	if shown, names := view.shown(t, later), hiddenTextOf(t, later.body); shown != held || len(names) != 0 {
		t.Fatalf("a token that opens the view after the grant gets %+v and the names %v, want %+v and none", shown, names, held)
	}
	requireViewSubscribers(t, hub, view, "before the server hears of the grant", 1, 2)

	epoch := rig.served.socketAccess.Epoch()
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
	t.Helper()
	hub.hub.mu.Lock()
	defer hub.hub.mu.Unlock()
	var got []int
	for _, view := range hub.hub.generation.views {
		if view.spec.kind == shared.view.Kind {
			got = append(got, len(view.subs))
		}
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("%s the hub holds views of %v subscribers, want %v", when, got, want)
	}
}

type shownThings struct{ open, vault int }

func thingsOf(keys []string) (shown shownThings) {
	for _, key := range keys {
		if strings.HasPrefix(key, "VAULT-") {
			shown.vault++
		} else {
			shown.open++
		}
	}
	return shown
}

type sharedView struct {
	view DeliveryLiveView
	// judging is the delivery view that the hub needs for a verdict, where view is of another kind.
	judging *DeliveryLiveView
	// show makes the view show one thing more, which belongs to issue.
	show  func(t *testing.T, issue string)
	shown func(t *testing.T, page *sharedViewPage) shownThings
	// refused says that a page without VAULT gets no such view.
	refused bool
}

func newSharedView(t *testing.T, kind string, rig *liveSocketRig, hub *hubRig, watched string) *sharedView {
	t.Helper()
	database, opened := rig.database, hub.clock.Now()
	seedHubSettings(t, database)
	openHubRepository(t, database)
	nameLegionDaemon(t, rig.handler, "OPEN", "http://legion-open.internal:13370")
	seedLegionRead(t, database, "OPEN", opened.Add(-time.Hour), "")
	seedLegionObservation(t, database, "OPEN", watched, legion.FieldPhase, `"implementing"`, opened.Add(-time.Hour))
	made := 0
	pull := func(t *testing.T, issue string, partial bool) delivery.DeliveryPullRequest {
		t.Helper()
		made++
		merged := opened.Add(-3 * time.Hour)
		if strings.HasPrefix(issue, "VAULT-") {
			merged = opened.AddDate(0, 0, -1)
		}
		pr := hubPR(made, merged)
		pr.IssueKey, pr.Partial = &issue, partial
		upsertPR(t, database, pr)
		return pr
	}
	report := func(t *testing.T, issue, field string, value any) {
		t.Helper()
		made++
		encoded, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		heard := hub.mark()
		seedLegionObservation(t, database, "OPEN", issue, field, string(encoded), opened.Add(time.Duration(made)*time.Minute-time.Hour))
		notifyChannel(t, database, legion.StateChannel, "OPEN")
		hub.waitFor(t, heard, "the hub to hear of the daemon's report", notified(legion.StateChannel, "OPEN"))
	}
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
	}
	return view
}

func decodeSharedBody[T any](t *testing.T, page *sharedViewPage) (body T) {
	t.Helper()
	if err := json.Unmarshal(page.body, &body); err != nil {
		t.Fatalf("decode %s's page: %v", page.name, err)
	}
	return body
}

type sharedViewPage struct {
	view      *sharedView
	name      string
	client    *socketClient
	body      json.RawMessage
	freshness delivery.DeliveryFreshnessView
	verdicts  []DeliveryLiveFreshness
	outside   bool
}

func (view *sharedView) open(t *testing.T, rig *liveSocketRig, login string) *sharedViewPage {
	t.Helper()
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
}

func (page *sharedViewPage) hold(t *testing.T, snapshot DeliveryLiveSnapshot) {
	t.Helper()
	page.body = snapshot.Body
	if held := decodeSharedBody[struct {
		Freshness *delivery.DeliveryFreshnessView `json:"freshness"`
	}](t, page).Freshness; held != nil {
		page.freshness = *held
	}
}

// take folds the next frame into what the page holds, and reports whether it was the answer to a mark.
func (page *sharedViewPage) take(t *testing.T, until string) (marked bool) {
	t.Helper()
	held := hiddenTextOf(t, page.body, page.freshness)
	next := page.client.next(t, page.name+"'s page "+until)
	var kept []string
	switch frame := next.(type) {
	case DeliveryLiveSnapshot:
		page.hold(t, frame)
		kept = hiddenTextOf(t, page.body)
	case DeliveryLiveDelta:
		page.body = applyLiveDelta(t, page.view.view.Kind, page.body, frame)
		kept = hiddenTextOf(t, page.body)
	case DeliveryLiveFreshness:
		page.freshness = frame.Freshness
		page.verdicts = append(page.verdicts, frame)
		kept = hiddenTextOf(t, page.freshness)
	case LiveError:
		if frame.Sub != "" {
			t.Fatalf("%s's page %s was refused: %+v", page.name, until, frame)
		}
		return true
	default:
		t.Fatalf("%s's page %s got %+v", page.name, until, frame)
	}
	if !page.outside {
		return false
	}
	if len(kept) != 0 {
		t.Fatalf("%s's page %s names %v after a %T", page.name, until, kept, next)
	}
	// A delta names what the page has to delete, so it may name what the page already holds.
	for _, text := range hiddenTextOf(t, next) {
		if !slices.Contains(held, text) {
			t.Fatalf("%s's page %s was told of %s by a %T", page.name, until, text, next)
		}
	}
	return false
}

var hiddenText = regexp.MustCompile(`VAULT-\d+|GitHub 502`)

func hiddenTextOf(t *testing.T, parts ...any) []string {
	t.Helper()
	raw, err := json.Marshal(parts)
	if err != nil {
		t.Fatal(err)
	}
	return slices.Compact(slices.Sorted(slices.Values(hiddenText.FindAllString(string(raw), -1))))
}

func (page *sharedViewPage) reach(t *testing.T, want shownThings) {
	t.Helper()
	before := page.view.shown(t, page)
	for now := before; now != want; now = page.view.shown(t, page) {
		if page.outside && now != before {
			t.Fatalf("%s's page went from %+v to %+v, want %+v at once", page.name, before, now, want)
		}
		page.take(t, fmt.Sprintf("on its way from %+v to %+v", before, want))
	}
}

func (page *sharedViewPage) mark(t *testing.T) {
	t.Helper()
	page.client.send(t, LiveUnsubscribe{Type: "unsubscribe"})
}

// settle takes what is still on its way to the page, until two turns in a row bring nothing. An answer to a refused frame
// is a snapshot and then its verdict, so between the two the page can show an older count.
func (page *sharedViewPage) settle(t *testing.T, hub *hubRig, want shownThings) {
	t.Helper()
	for empty := 0; empty < 2; empty++ {
		hub.settle(t)
		page.mark(t)
		for !page.take(t, fmt.Sprintf("as it settles on %+v", want)) {
			empty = -1
		}
	}
	if now := page.view.shown(t, page); now != want {
		t.Fatalf("%s's page settles on %+v, want %+v", page.name, now, want)
	}
}

func (page *sharedViewPage) requireStays(t *testing.T) {
	t.Helper()
	want := page.view.shown(t, page)
	page.mark(t)
	for !page.take(t, fmt.Sprintf("while it shows %+v", want)) {
		if now := page.view.shown(t, page); now != want {
			t.Fatalf("%s's page went from %+v to %+v, want it to stay", page.name, want, now)
		}
	}
}

func newPrivacyAnswer(t *testing.T, fake *clocktest.Fake) *privacyanswer.Guard {
	t.Helper()
	server, uri := testnats.Start(t)
	createPrivacyAnswerBucket(t, uri)
	return privacyAnswerOn(t, server, fake)
}

func createPrivacyAnswerBucket(t *testing.T, uri string) {
	t.Helper()
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	testnats.CreateKeyValueOn(t, conn, &natsgo.KeyValueConfig{Bucket: bus.PrivacyAnswerBucket, Storage: natsgo.MemoryStorage})
}

func privacyAnswerOn(t *testing.T, server *testnats.Server, fake *clocktest.Fake) *privacyanswer.Guard {
	t.Helper()
	uri := server.URL()
	client, err := envoybus.ConnectPrivacyAnswer("socket-access-test", []string{uri}, testnats.SeedOnly(""))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { testwait.Returns(t, "the privacy-answer connection to close", client.Close) })
	testwait.Eventually(t, "the privacy-answer connection to connect", client.Connected)
	return &privacyanswer.Guard{Client: client, Clock: clocktest.TimeoutsAtGiveUp(t, fake)}
}

func requireHeldOpen(t *testing.T, answer *privacyanswer.Guard, database *store.Store) {
	t.Helper()
	if err := answer.Check(t.Context(), database); err != nil || !answer.HeldOpen() {
		t.Fatalf("the check with nothing restricted: held open=%t, %v", answer.HeldOpen(), err)
	}
}

func passAccessRefresh(t *testing.T, fake *clocktest.Fake) {
	t.Helper()
	passAccessRefreshAt(t, fake, fake.Now().Add(socketAccessRefreshInterval))
}

func passAccessRefreshAt(t *testing.T, fake *clocktest.Fake, due time.Time) {
	t.Helper()
	awaitArmedAt(t, fake, "the socket access refresh", due)
	fake.Set(due)
	awaitArmedAt(t, fake, "the socket access refresh after this one", due.Add(socketAccessRefreshInterval))
}

func TestAnOpenSocketReadsNothingOfItsOwnWhileNothingIsPrivate(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		testAnOpenLiveSocketReadsNoViewer(t, func(t *testing.T, fake *clocktest.Fake) (*privacyanswer.Guard, func(*store.Store) *store.Store) {
			return newPrivacyAnswer(t, fake), keepStore
		})
	})
	t.Run("live, before the hub has a bucket for the answer", func(t *testing.T) {
		t.Parallel()
		testAnOpenLiveSocketReadsNoViewer(t, func(t *testing.T, fake *clocktest.Fake) (*privacyanswer.Guard, func(*store.Store) *store.Store) {
			server, _ := testnats.Start(t)
			return privacyAnswerOn(t, server, fake), keepStore
		})
	})
	t.Run("live, while the hub is away for longer than an answer is held", func(t *testing.T) {
		t.Parallel()
		testAnOpenLiveSocketReadsNoViewer(t, func(t *testing.T, fake *clocktest.Fake) (*privacyanswer.Guard, func(*store.Store) *store.Store) {
			answer := newPrivacyAnswer(t, fake)
			return answer, func(database *store.Store) *store.Store {
				answer.Client.Close()
				return database
			}
		})
	})
	t.Run("live, while the check of another server keeps its lock", func(t *testing.T) {
		t.Parallel()
		testAnOpenLiveSocketReadsNoViewer(t, func(t *testing.T, fake *clocktest.Fake) (*privacyanswer.Guard, func(*store.Store) *store.Store) {
			server, uri := testnats.Start(t)
			createPrivacyAnswerBucket(t, uri)
			other := privacyAnswerOn(t, server, clocktest.New(fake.Now()))
			return privacyAnswerOn(t, server, fake), func(database *store.Store) *store.Store {
				holdPrivacyCheckUnderItsLock(t, other, database)
				return database
			}
		})
	})
	t.Run("document", testAnOpenDocumentSocketReadsItsRoomAtTheOpenPace)
	for _, notice := range []struct {
		name string
		send func(*testing.T, *noticeHub)
	}{
		{"a change of access", func(t *testing.T, notices *noticeHub) {
			notifyChannel(t, notices.database, store.AccessChangedChannel, "")
		}},
		{"the first use of a session", func(t *testing.T, notices *noticeHub) {
			notifyChannel(t, notices.database, events.SessionAccessChannel, "")
		}},
		{"a new connection of the notice hub", func(t *testing.T, notices *noticeHub) { notices.drop(t)() }},
	} {
		t.Run("live and document, after "+notice.name, func(t *testing.T) {
			t.Parallel()
			testOpenSocketsKeepTheirViewer(t, notice.send)
		})
	}
	t.Run("live, until something is restricted while a read is held", testARestrictionDuringAHeldReadEndsTheKeptViewer)
}

type heldAccessReads struct {
	armed                  atomic.Bool
	viewers, rooms, inputs atomic.Int32
	reached                chan struct{}
	released               chan struct{}
	let                    func()
}

func newHeldAccessReads() *heldAccessReads {
	released := make(chan struct{})
	return &heldAccessReads{
		reached: make(chan struct{}, 1), released: released, let: sync.OnceFunc(func() { close(released) }),
	}
}

func (h *heldAccessReads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, query pgx.TraceQueryStartData) context.Context {
	if query.SQL == deliveryInputsSQL {
		h.inputs.Add(1)
	}
	if !h.armed.Load() {
		return ctx
	}
	switch query.SQL {
	case access.VisibleProjectsSQL:
		if person, ok := query.Args[0].(*string); !ok || person == nil || *person != "bob" {
			return ctx
		}
		h.viewers.Add(1)
	case socketProjectAccessSQL:
		if credential, ok := query.Args[1].([]byte); !ok || !strings.Contains(string(credential), `"bob"`) {
			return ctx
		}
		h.rooms.Add(1)
	default:
		return ctx
	}
	signalOnce(h.reached)
	select {
	case <-h.released:
	case <-ctx.Done():
	}
	return ctx
}

func (*heldAccessReads) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func awaitTimelinePR(t *testing.T, client *socketClient, pr string) {
	t.Helper()
	for {
		switch frame := client.next(t, "the timeline with "+pr).(type) {
		case DeliveryLiveFreshness:
		case DeliveryLiveDelta:
			if slices.Contains(liveUpsertIDs(t, frame, "prs"), pr) {
				return
			}
		case DeliveryLiveSnapshot:
			if _, ok := frame.Revs.Items["prs"][pr]; ok {
				return
			}
		default:
			t.Fatalf("frame = %+v, want the timeline with %s", frame, pr)
		}
	}
}

func testOpenSocketsKeepTheirViewer(t *testing.T, notice func(*testing.T, *noticeHub)) {
	t.Helper()
	const (
		turn   = `{"v":1,"kind":"turn","text":"after the notice"}`
		marker = "A paragraph after the notice."
	)
	database := storetest.Open(t)
	seedPeople(t, database, "alice", "bob")
	reads := newHeldAccessReads()
	defer reads.let()
	notices := newNoticeHub(database)
	now := time.Now().UTC()
	fake := clocktest.New(now)
	answer := newPrivacyAnswer(t, fake)
	source := agentstream.NewMemory()
	source.SetReplay(plannerSessionID, agentstream.Frame(`{"v":1,"kind":"replay"}`))
	rig := newLiveSocketRig(t, testServerOptions{
		store: tracePublicSocketStore(t, database, reads), notices: notices.hub, clock: fake, privacyAnswer: answer, privacyHubConfigured: true,
		agentStream: source, documentSocket: true, credentialCheck: time.Hour,
		liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
	}, nil)
	rig.served.socketCheckBound = 50 * time.Millisecond
	hub := rig.hubOnClock(fake)
	issue := createPlainIssue(t, rig.handler, "OPEN")
	document := createIssueDocument(t, rig.handler, issue, "notes", "# Notes\n")
	seedHubSettings(t, database)
	notices.runHeard(t)
	requireHeldOpen(t, answer, database)

	feed := rig.dialBuild(t, "dev", asUser("bob"))
	subscribeEvents(t, feed, "events", nil)
	chart := rig.dialBuild(t, "dev", asUser("bob"))
	chart.send(t, deliverySubscribe("timeline", timelineRange(now.Add(-48*time.Hour), now, "")))
	chart.snapshot(t, "timeline")
	talk := rig.dialBuild(t, "dev", asUser("bob"))
	talk.subscribeAgent(t, "agent", plannerSessionID)
	talk.agentFrame(t, "agent", "responder")
	talk.agentFrame(t, "agent", "replay")
	server := httptest.NewServer(rig.handler)
	testcleanup.Add(t, server.Close)
	writer := openRigRoom(t, server, document.ID, asUser("alice"), "the room's writer")
	reader := openRigRoom(t, server, document.ID, asUser("bob"), "the room's reader")
	testwait.Receive(t, "the writer's initial room state", writer.Answers)
	testwait.Receive(t, "the reader's initial room state", reader.Answers)
	hub.settle(t)

	reads.armed.Store(true)
	epoch := rig.served.socketAccess.Epoch()
	notice(t, notices)
	testwait.Receive(t, "the notice to end the kept access of every socket", epoch)

	last := seedEvents(t, database, issue, 1, 0)
	if got := nextEventID(t, feed, "events"); got != last {
		t.Fatalf("event after the notice = %d, want %d", got, last)
	}
	source.Publish(plannerSessionID, agentstream.Frame(turn))
	if got := talk.agentFrame(t, "agent", "frame"); got != turn {
		t.Fatalf("agent frame after the notice = %s, want %s", got, turn)
	}
	first := hubPR(1, now.Add(-3*time.Hour))
	first.IssueKey = &issue
	upsertPR(t, database, first)
	hub.passQuiet(t)
	awaitTimelinePR(t, chart, "acme/widgets#1")
	(&syncedPeer{conn: writer, doc: writer.Doc}).appendParagraph(t, marker)
	if err := reader.AwaitText(t, func(peer *docstest.Peer) string {
		if strings.Contains(renderDocument(t, peer.Doc), marker) {
			return marker
		}
		return ""
	}, marker); err != nil {
		t.Fatalf("the document update after the notice: %v", err)
	}

	epoch = rig.served.socketAccess.Epoch()
	later := createPlainIssue(t, rig.handler, "LATER")
	testwait.Receive(t, "the new project's notice", epoch)
	talk.send(t, deliverySubscribe("board", legionView("LATER")))
	talk.refusal(t, "board", "INTERNAL")
	second := hubPR(2, now.Add(-2*time.Hour))
	second.IssueKey = &later
	upsertPR(t, database, second)
	hub.settlePastQuiet(t)
	for name, client := range map[string]*socketClient{"events": feed, "timeline": chart, "agent": talk} {
		if !client.open() {
			t.Errorf("the %s socket closed while the read of its viewer was held: %v", name, client.err)
		}
	}
	requireRoomOpen(t, "the document socket behind the held reads", reader)
	if reads.viewers.Load() == 0 {
		t.Error("no read of bob's viewer was held, so the sockets had nothing to go on without")
	}
	if n := reads.inputs.Load(); n != 0 {
		t.Errorf("the hub read the inputs of a body %d times while nothing was private, want never", n)
	}
	if n := reads.rooms.Load(); n != 0 {
		t.Errorf("the document socket read its room %d times after the notices, want none", n)
	}

	retry := fake.Now().Add(deliveryLiveRetry)
	hub.clock.AwaitArmedAt(t, "the hub's next read of the older viewers", retry)
	reads.let()
	socket := rig.sockets(t, 3)[0]
	testwait.Eventually(t, "bob's viewer to list LATER once its read answers", func() bool {
		current, _, err := rig.served.liveSocketReader(t.Context(), socket)
		return err == nil && slices.Contains(current.Viewer.Sees, "LATER")
	})
	hub.clock.Set(retry)
	awaitTimelinePR(t, chart, "acme/widgets#2")
	talk.send(t, deliverySubscribe("board", legionView("LATER")))
	talk.refusal(t, "board", "LEGION_NOT_CONFIGURED")
}

func testARestrictionDuringAHeldReadEndsTheKeptViewer(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedPeople(t, database, "alice", "bob")
	reads := newHeldAccessReads()
	defer reads.let()
	fake := clocktest.New(time.Now())
	answer := newPrivacyAnswer(t, fake)
	rig := newLiveSocketRig(t, testServerOptions{
		store: tracePublicSocketStore(t, database, reads), clock: fake, privacyAnswer: answer, privacyHubConfigured: true,
		liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
	}, nil)
	rig.served.socketCheckBound = 200 * time.Millisecond
	hidden := createPlainIssue(t, rig.handler, "VAULT")
	requireHeldOpen(t, answer, database)
	client := rig.dialBuild(t, "dev", asUser("bob"))
	subscribeEvents(t, client, "events", nil)
	reads.armed.Store(true)
	rig.served.socketAccess.Invalidate()
	testwait.Receive(t, "the read of bob's viewer after the notice", reads.reached)
	seedExec(t, database, "make VAULT private with no event and no notice", `update projects set visibility = 'private' where key = 'VAULT'`)
	if err := answer.Check(t.Context(), database); err != nil || answer.HeldOpen() {
		t.Fatalf("the check with VAULT private: held open=%t, %v", answer.HeldOpen(), err)
	}
	revoked := seedEvents(t, database, hidden, 1, 0)
	frame := eventFeedFrame(t, client, "the end of the events subscription once something is restricted")
	if live, ok := frame.(LiveEventFrame); ok {
		t.Fatalf("the socket sent event %s under the viewer it kept; the hidden one is %d", live.ID, revoked)
	}
	endedReasonOf(t, frame, "events")
}

func testAnOpenDocumentSocketReadsItsRoomAtTheOpenPace(t *testing.T) {
	t.Parallel()
	const check = time.Second
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	answer := newPrivacyAnswer(t, fake)
	rig := newPrivateDocumentRig(t, testServerOptions{documentSocket: true, clock: fake, credentialCheck: check, privacyAnswer: answer, privacyHubConfigured: true})
	seedExec(t, rig.database, "leave no project private", `update projects set visibility = 'public'`)
	requireHeldOpen(t, answer, rig.database)
	server := httptest.NewServer(rig.handler)
	testcleanup.Add(t, server.Close)
	version := strconv.Itoa(pmdoc.SchemaVersion())
	peer := docstest.Dial(t, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/doc/"+rig.private.document+"?schema_version="+version,
		http.Header{"X-Dispatch-User": {listedPerson}}, rig.private.document, crdt.New())
	if _, err := peer.AwaitAuthentication(t, version); err != nil {
		t.Fatalf("authenticate the socket: %v", err)
	}
	started := rig.served.roomReadsStarted.Load()
	reaching := checkedThrough(t, rig.served, fake, opened.Add(check), int(openRoomReadInterval/check)-1, check, 1)
	if reads := rig.served.roomReadsStarted.Load() - started; reads != 0 {
		t.Fatalf("the checks before %s had passed since the upgrade started %d project reads, want none", openRoomReadInterval, reads)
	}
	fake.Set(reaching)
	testwait.Eventually(t, "the project read at the open pace", func() bool { return rig.served.roomReadsStarted.Load()-started == 1 })
	select {
	case <-peer.Ended:
		t.Fatal("the socket closed with nothing private")
	default:
	}
}

func TestAnOpenSocketStaysWhileOnlyTheMessageServerAnswers(t *testing.T) {
	t.Parallel()
	testAnOpenLiveSocketReadsNoViewer(t, func(t *testing.T, fake *clocktest.Fake) (*privacyanswer.Guard, func(*store.Store) *store.Store) {
		return newPrivacyAnswer(t, fake), func(database *store.Store) *store.Store {
			pool := storetest.Traced(t, database.Pool, storetest.NewStatementGate(), nil)
			pool.Close()
			return &store.Store{Pool: pool}
		}
	})
}

func keepStore(database *store.Store) *store.Store { return database }

// holdPrivacyCheckUnderItsLock leaves a check of guard in progress, with its lock, until the test ends.
func holdPrivacyCheckUnderItsLock(t *testing.T, guard *privacyanswer.Guard, database *store.Store) {
	t.Helper()
	gate := storetest.NewStatementGate()
	reached, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	gate.Arm(func(query pgx.TraceQueryStartData) bool {
		return strings.Contains(query.SQL, "pg_catalog.pg_locks")
	}, func(context.Context, *pgx.Conn) {
		close(reached)
		<-release
	})
	held := tracePublicSocketStore(t, database, gate)
	go func() { done <- guard.Check(context.WithoutCancel(t.Context()), held) }()
	testcleanup.Add(t, func() {
		close(release)
		if err := testwait.Receive(t, "the other server's check to end", done); err != nil {
			t.Errorf("the other server's check, whose answer a newer one has replaced: %v", err)
		}
	})
	testwait.Receive(t, "the other server's check to hold its lock", reached)
}

// testAnOpenLiveSocketReadsNoViewer checks the answer at each tick, as Guard.Run does, for a minute. From the first tick
// on, the checks read the store that lose answers.
func testAnOpenLiveSocketReadsNoViewer(t *testing.T, newAnswer func(*testing.T, *clocktest.Fake) (*privacyanswer.Guard, func(*store.Store) *store.Store)) {
	t.Helper()
	database := storetest.Open(t)
	seedPeople(t, database, "alice", "bob")
	gate := storetest.NewStatementGate()
	fake := clocktest.New(time.Now())
	answer, lose := newAnswer(t, fake)
	checked := database
	rig := newLiveSocketRig(t, testServerOptions{
		store: tracePublicSocketStore(t, database, gate), clock: fake, privacyAnswer: answer, privacyHubConfigured: true,
		liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
	}, nil)
	issue := createPlainIssue(t, rig.handler, "OPEN")
	check := func() {
		t.Helper()
		if err := answer.Check(t.Context(), checked); !answer.HeldOpen() {
			t.Fatalf("the check with nothing restricted holds nothing open: %v", err)
		}
	}
	check()
	client := rig.dialBuild(t, "dev", asUser("bob"))
	subscribeEvents(t, client, "events", nil)
	first := seedEvents(t, database, issue, 1, 0)
	if got := nextEventID(t, client, "events"); got != first {
		t.Fatalf("baseline event = %d, want %d", got, first)
	}
	var reads atomic.Int32
	release := make(chan struct{})
	defer close(release)
	gate.Arm(func(query pgx.TraceQueryStartData) bool {
		return query.SQL == access.VisibleProjectsSQL
	}, func(ctx context.Context, _ *pgx.Conn) {
		reads.Add(1)
		select {
		case <-release:
		case <-ctx.Done():
		}
	})
	epoch := rig.served.socketAccess.Epoch()
	checked = lose(database)
	for range int(time.Minute / socketAccessRefreshInterval) {
		passAccessRefresh(t, fake)
		check()
	}
	if epochEnded(epoch) {
		t.Error("a minute with nothing restricted ended the socket's kept access")
	}
	last := seedEvents(t, database, issue, 1, 0)
	if got := nextEventID(t, client, "events"); got != last {
		t.Fatalf("event after a minute behind a held viewer read = %d, want %d", got, last)
	}
	if n := reads.Load(); n != 0 {
		t.Errorf("the open socket read its viewer %d times, want none", n)
	}
}

func TestAnOpenSocketFindsANewProjectAtOnce(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedPeople(t, database, "alice", "bob")
	notices := newNoticeHub(database)
	fake := clocktest.New(time.Now())
	answer := newPrivacyAnswer(t, fake)
	rig := newLiveSocketRig(t, testServerOptions{
		store: database, notices: notices.hub, clock: fake, privacyAnswer: answer, privacyHubConfigured: true,
		liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
	}, nil)
	createPlainIssue(t, rig.handler, "OPEN")
	notices.run(t)
	requireHeldOpen(t, answer, database)
	client := rig.dialBuild(t, "dev", asUser("bob"))
	subscribeEvents(t, client, "events", nil)
	socket := rig.sockets(t, 1)[0]
	sees := func() ([]string, <-chan struct{}) {
		t.Helper()
		reader, epoch, err := rig.served.liveSocketReader(t.Context(), socket)
		if err != nil {
			t.Fatal(err)
		}
		return reader.Viewer.Sees, epoch
	}
	before, epoch := sees()
	if !slices.Contains(before, "OPEN") || slices.Contains(before, "LATER") {
		t.Fatalf("the socket sees %v before LATER is made, want OPEN alone", before)
	}
	requireTaken(t, "make a project beside the open socket", dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": "LATER", "name": "Later"}, "alice"), http.StatusCreated)
	testwait.Receive(t, "the new project's notice to end the kept access", epoch)
	if after, _ := sees(); !slices.Contains(after, "LATER") {
		t.Errorf("the socket sees %v once LATER is made, want it there with no refresh", after)
	}
}

func TestABoardOfAProjectThatNoNoticeNamedIsServed(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedPeople(t, database, "alice", "bob")
	fake := clocktest.New(time.Now())
	answer := newPrivacyAnswer(t, fake)
	rig := newLiveSocketRig(t, testServerOptions{
		store: database, clock: fake, privacyAnswer: answer, privacyHubConfigured: true,
		liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
	}, nil)
	createPlainIssue(t, rig.handler, "OPEN")
	requireHeldOpen(t, answer, database)
	client := rig.dialBuild(t, "dev", asUser("bob"))
	subscribeEvents(t, client, "events", nil)
	createTestProject(t, rig.handler, "LATER")
	if _, made := nextEvent(t, client, "events"); made.Type != "project.created" {
		t.Fatalf("the socket got %+v, want the event of the new project", made)
	}
	nameLegionDaemon(t, rig.handler, "LATER", "http://legion-later.internal:13370")
	reader, epoch, err := rig.served.liveSocketReader(t.Context(), rig.sockets(t, 1)[0])
	if err != nil || slices.Contains(reader.Viewer.Sees, "LATER") {
		t.Fatalf("the kept access sees %v (%v), so the board does not show that its subscription reads again", reader.Viewer.Sees, err)
	}
	client.send(t, deliverySubscribe("board", legionView("LATER")))
	if project := legionBodyProject(t, client.snapshot(t, "board").Body); project != "LATER" {
		t.Errorf("the board is of %q, want LATER", project)
	}
	client.send(t, deliverySubscribe("none", legionView("NOWHERE")))
	client.refusal(t, "none", "PROJECT_NOT_FOUND")
	if epochEnded(epoch) {
		t.Error("a subscription to one board ended the kept access of every socket")
	}
}

func TestARestrictionThatACheckFindsEndsTheKeptAccess(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedPeople(t, database, "alice", "bob")
	fake := clocktest.New(time.Now())
	answer := newPrivacyAnswer(t, fake)
	rig := newLiveSocketRig(t, testServerOptions{
		store: database, clock: fake, privacyAnswer: answer, privacyHubConfigured: true,
		liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
	}, nil)
	public := createPlainIssue(t, rig.handler, "OPEN")
	hidden := createPlainIssue(t, rig.handler, "VAULT")
	requireHeldOpen(t, answer, database)
	client := rig.dialBuild(t, "dev", asUser("bob"))
	subscribeEvents(t, client, "events", nil)
	first := seedEvents(t, database, hidden, 1, 0)
	if got := nextEventID(t, client, "events"); got != first {
		t.Fatalf("all-public baseline event = %d, want %d", got, first)
	}
	epoch := rig.served.socketAccess.Epoch()
	seedExec(t, database, "make VAULT private with no event and no notice", `update projects set visibility = 'private' where key = 'VAULT'`)
	if err := answer.Check(t.Context(), database); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the check's restriction to end the kept access", epoch)
	epoch = rig.served.socketAccess.Epoch()
	passAccessRefresh(t, fake)
	testwait.Receive(t, "the refresh to end the kept access again once something is restricted", epoch)
	revoked := seedEvents(t, database, hidden, 1, 0)
	last := seedEvents(t, database, public, 1, 0)
	if got := nextEventID(t, client, "events"); got != last {
		t.Fatalf("the next event for bob = %d, want %d of OPEN and not %d of VAULT", got, last, revoked)
	}
}

func TestASocketFollowsAnAccessChangeWhenTheNoticeIsLost(t *testing.T) {
	t.Parallel()
	t.Run("events_opened_all_public_then_private_without_notice", func(t *testing.T) {
		database := storetest.Open(t)
		seedPeople(t, database, "alice", "bob")
		fake := clocktest.New(time.Now())
		rig := newLiveSocketRig(t, testServerOptions{
			store: database, clock: fake, liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
		}, nil)
		public := createPlainIssue(t, rig.handler, "OPEN")
		hidden := createPlainIssue(t, rig.handler, "VAULT")
		client := rig.dialBuild(t, "dev", asUser("bob"))
		subscribeEvents(t, client, "events", nil)
		first := seedEvents(t, database, hidden, 1, 0)
		if got := nextEventID(t, client, "events"); got != first {
			t.Fatalf("all-public baseline event = %d, want %d", got, first)
		}
		epoch := rig.served.socketAccess.Epoch()
		hideSocketProject(t, rig)
		fake.Set(fake.Now().Add(5 * time.Second))
		testwait.Receive(t, "the independent access refresh at five seconds", epoch)
		revokedID := seedEvents(t, database, hidden, 1, 0)
		publicID := seedEvents(t, database, public, 1, 0)
		for {
			_, event := nextEvent(t, client, "events")
			if event.ID == revokedID || event.IssueKey != nil && *event.IssueKey == hidden {
				t.Fatalf("lost-notice socket leaked hidden event %d after five seconds", event.ID)
			}
			if event.ID == publicID {
				break
			}
		}
	})
	t.Run("document_socket_closes_within_10s_without_notice", func(t *testing.T) {
		database := storetest.Open(t)
		seedPeople(t, database, "alice", "bob")
		fake := clocktest.New(time.Now())
		opened := fake.Now()
		rig := newLiveSocketRig(t, testServerOptions{
			store: database, documentSocket: true, clock: fake, credentialCheck: time.Second,
		}, nil)
		issue := createPlainIssue(t, rig.handler, "VAULT")
		document := createIssueDocument(t, rig.handler, issue, "notes", "# Notes\n")
		server := httptest.NewServer(rig.handler)
		testcleanup.Add(t, server.Close)
		peer := openRigRoom(t, server, document.ID, asUser("bob"), "the lost-notice room reader")
		testwait.Receive(t, "initial room state", peer.Answers)
		hideSocketProject(t, rig)
		next := checkedThrough(t, rig.served, fake, opened.Add(time.Second), 4, time.Second, 1)
		fake.Set(next)
		awaitRoomDropped(t, "the lost-notice document socket within five seconds", peer)
	})
	t.Run("hung_viewer_refresh_stops_sending_within_10s", func(t *testing.T) {
		database := storetest.Open(t)
		seedPeople(t, database, "alice", "bob")
		gate := storetest.NewStatementGate()
		fake := clocktest.New(time.Now())
		rig := newLiveSocketRig(t, testServerOptions{
			store: tracePublicSocketStore(t, database, gate), clock: fake,
			liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
		}, nil)
		rig.served.socketCheckBound = 50 * time.Millisecond
		public := createPlainIssue(t, rig.handler, "OPEN")
		hidden := createPlainIssue(t, rig.handler, "VAULT")
		client := rig.dialBuild(t, "dev", asUser("bob"))
		subscribeEvents(t, client, "events", nil)
		first := seedEvents(t, database, public, 1, 0)
		if got := nextEventID(t, client, "events"); got != first {
			t.Fatalf("baseline event = %d, want %d", got, first)
		}
		hideSocketProject(t, rig)
		release := make(chan struct{})
		defer close(release)
		gate.Arm(func(query pgx.TraceQueryStartData) bool {
			return query.SQL == access.VisibleProjectsSQL
		}, func(ctx context.Context, _ *pgx.Conn) {
			select {
			case <-release:
			case <-ctx.Done():
			}
		})
		rig.served.socketAccess.Invalidate()
		revokedID := seedEvents(t, database, hidden, 1, 0)
		frame := eventFeedFrame(t, client, "the end of the events subscription when viewer refresh hangs")
		if live, ok := frame.(LiveEventFrame); ok {
			t.Fatalf("socket sent event %s under stale viewer instead of failing closed; hidden=%d", live.ID, revokedID)
		}
		endedReasonOf(t, frame, "events")
	})
}

type accessChangesInReads struct {
	match  func(pgx.TraceQueryStartData) bool
	change func()
	left   atomic.Int32
	reads  atomic.Int32
}

func (c *accessChangesInReads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, query pgx.TraceQueryStartData) context.Context {
	if c.match(query) {
		c.reads.Add(1)
		if c.left.Add(-1) >= 0 {
			c.change()
		}
	}
	return ctx
}

func (*accessChangesInReads) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestASocketsReadsEndAfterTheLastOfManyAccessChanges(t *testing.T) {
	t.Parallel()
	const changes = 6
	open := func(t *testing.T, options testServerOptions, match func(pgx.TraceQueryStartData) bool) (*liveSocketRig, *accessChangesInReads, string) {
		t.Helper()
		database := storetest.Open(t)
		seedPeople(t, database, "alice", "bob")
		reads := &accessChangesInReads{match: match}
		options.store, options.clock = tracePublicSocketStore(t, database, reads), clocktest.New(time.Now())
		options.liveSocketPingClock, options.liveSocketClock = clocktest.Held(), clocktest.Held()
		rig := newLiveSocketRig(t, options, nil)
		rig.served.socketCheckBound = time.Hour
		reads.change = rig.served.socketAccess.Invalidate
		issue := createPlainIssue(t, rig.handler, "OPEN")
		createPlainIssue(t, rig.handler, "VAULT")
		hideSocketProject(t, rig)
		return rig, reads, issue
	}
	requireReads := func(t *testing.T, reads *accessChangesInReads, most int32) {
		t.Helper()
		if left := reads.left.Load(); left > 0 {
			t.Fatalf("%d of %d changes of access fell in no read", left, changes)
		}
		n := reads.reads.Load()
		t.Logf("%d reads across %d changes of access, at most %d wanted", n, changes, most)
		if n > most {
			t.Errorf("%d reads across %d changes of access, want at most %d", n, changes, most)
		}
	}
	t.Run("events", func(t *testing.T) {
		t.Parallel()
		rig, reads, issue := open(t, testServerOptions{}, func(query pgx.TraceQueryStartData) bool {
			return strings.Contains(query.SQL, "where e.id = any($1::bigint[]) and ")
		})
		client := rig.dialBuild(t, "dev", asUser("bob"))
		subscribeEvents(t, client, "events", nil)
		first := seedEvents(t, rig.database, issue, 1, 0)
		if got := nextEventID(t, client, "events"); got != first {
			t.Fatalf("event before the changes = %d, want %d", got, first)
		}
		reads.reads.Store(0)
		reads.left.Store(changes)
		const events = 4
		last := seedEvents(t, rig.database, issue, events, 0)
		for id := last - events + 1; id <= last; id++ {
			if got := nextEventID(t, client, "events"); got != id {
				t.Fatalf("event across the changes = %d, want %d", got, id)
			}
		}
		requireReads(t, reads, changes+events)
	})
	t.Run("agent", func(t *testing.T) {
		t.Parallel()
		source := agentstream.NewMemory()
		source.SetReplay(plannerSessionID, agentstream.Frame(`{"v":1,"kind":"replay"}`))
		content := access.SessionContentClause("$1::text", "$2")
		rig, reads, _ := open(t, testServerOptions{agentStream: source}, func(query pgx.TraceQueryStartData) bool {
			return strings.Contains(query.SQL, content)
		})
		if _, err := store.RecordSessionUse(t.Context(), rig.database.Pool, store.SessionUse{
			Session: plannerSessionID, Person: "bob", Project: "OPEN", Projects: []string{"OPEN"}, Broker: true,
		}); err != nil {
			t.Fatal(err)
		}
		client := rig.dialBuild(t, "dev", asUser("bob"))
		client.subscribeAgent(t, "agent", plannerSessionID)
		client.agentFrame(t, "agent", "responder")
		client.agentFrame(t, "agent", "replay")
		turn := func(n int) {
			t.Helper()
			want := `{"v":1,"kind":"turn","text":"` + strconv.Itoa(n) + `"}`
			source.Publish(plannerSessionID, agentstream.Frame(want))
			if got := client.agentFrame(t, "agent", "frame"); got != want {
				t.Fatalf("agent frame = %s, want %s", got, want)
			}
		}
		turn(0)
		reads.reads.Store(0)
		reads.left.Store(changes)
		turn(1)
		turn(2)
		requireReads(t, reads, 2*changes+4)
		// The frame's relay and its writer each read once where no access changes.
		settled := reads.reads.Load()
		turn(3)
		if n := reads.reads.Load() - settled; n != 2 {
			t.Errorf("a frame after the last change cost %d reads, want 2", n)
		}
	})
	t.Run("document", func(t *testing.T) {
		t.Parallel()
		rig, reads, issue := open(t, testServerOptions{documentSocket: true, credentialCheck: time.Hour}, func(query pgx.TraceQueryStartData) bool {
			if query.SQL != socketProjectAccessSQL {
				return false
			}
			credential, ok := query.Args[1].([]byte)
			return ok && strings.Contains(string(credential), `"bob"`)
		})
		document := createIssueDocument(t, rig.handler, issue, "notes", "# Notes\n")
		server := httptest.NewServer(rig.handler)
		testcleanup.Add(t, server.Close)
		writer := openRigRoom(t, server, document.ID, asUser("alice"), "the room's writer")
		reader := openRigRoom(t, server, document.ID, asUser("bob"), "the room's reader")
		testwait.Receive(t, "the writer's initial room state", writer.Answers)
		testwait.Receive(t, "the reader's initial room state", reader.Answers)
		paragraph := func(marker string) {
			t.Helper()
			(&syncedPeer{conn: writer, doc: writer.Doc}).appendParagraph(t, marker)
			if err := reader.AwaitText(t, func(peer *docstest.Peer) string {
				if strings.Contains(renderDocument(t, peer.Doc), marker) {
					return marker
				}
				return ""
			}, marker); err != nil {
				t.Fatalf("the paragraph %q: %v", marker, err)
			}
		}
		reads.reads.Store(0)
		paragraph("Before the changes.")
		paragraph("Still before the changes.")
		both := reads.reads.Load()
		reads.reads.Store(0)
		reads.left.Store(changes)
		paragraph("Across the changes.")
		paragraph("After the changes.")
		requireRoomOpen(t, "the reader's document socket", reader)
		// Each change can cost one more read in the socket's writer and one in its check of the room. A frame of the
		// paragraph before the changes can be read after them, and one paragraph costs no more than both did.
		requireReads(t, reads, 2*both+2*changes)
	})
}

// openStream is a route that streams the rows of bob's own run on an issue of VAULT, each as it is written.
type openStream struct {
	name string
	open func(t *testing.T, rig *liveSocketRig, issue string) (target string, write func(text string))
}

var openStreams = []openStream{
	{"a definition", func(t *testing.T, rig *liveSocketRig, issue string) (string, func(string)) {
		id := uuid.NewString()
		seedExec(t, rig.database, "bob's definition", `insert into definitions (id, person, ask_id, project, words, attempts, started_at, heartbeat_at)
			values ($1, 'bob@example.com', $2::uuid, 'VAULT', '{handbook}', 1, now(), now())`, id, openStreamAsk(t, rig, issue))
		return "/api/v1/definitions/" + id + "/stream", func(text string) {
			seedExec(t, rig.database, "a draft of bob's definition", `update definitions set heartbeat_at = now(),
				draft = jsonb_build_object('definitions', jsonb_build_array(jsonb_build_object('words', 'handbook', 'meaning', $2::text)))
				where id = $1`, id, text)
		}
	}},
	{"a going request", func(t *testing.T, rig *liveSocketRig, _ string) (string, func(string)) {
		id := uuid.NewString()
		seedExec(t, rig.database, "bob's going request", `insert into going_requests (id, author, project, words, ends_at)
			values ($1, '{"kind":"user","id":"bob@example.com"}', 'VAULT', 'What changed?', now() + interval '1 hour')`, id)
		return "/api/v2/going-requests/" + id + "/stream", func(text string) {
			// The server's worker writes frames of the request too, each under the request's row.
			if err := pgx.BeginFunc(t.Context(), rig.database.Pool, func(tx pgx.Tx) error {
				if _, err := tx.Exec(t.Context(), `select from going_requests where id = $1::uuid for update`, id); err != nil {
					return err
				}
				_, err := tx.Exec(t.Context(), `insert into going_events (request_id, sequence, name, data)
					select $1::uuid, coalesce(max(sequence), 0) + 1, 'text', jsonb_build_object('text', $2::text)
					from going_events where request_id = $1::uuid`, id, text)
				return err
			}); err != nil {
				t.Fatalf("seed a frame of bob's going request: %v", err)
			}
		}
	}},
	{"a going run", func(t *testing.T, rig *liveSocketRig, issue string) (string, func(string)) {
		id := uuid.NewString()
		seedExec(t, rig.database, "bob's going run", `insert into going_runs
			(id, author_login, words, context, conversation_id, level, mode, state, shape)
			values ($1, 'bob@example.com', 'What changed?', jsonb_build_object('project', 'VAULT', 'issue', $2::text), $1, 'fast', 'ask', 'working', 1)`,
			id, issue)
		return commandBarRuns + "/" + id + "/events", func(text string) {
			seedExec(t, rig.database, "a frame of bob's going run", `insert into going_run_events (run_id, sequence, name, data)
				select $1::uuid, coalesce(max(sequence), 0) + 1, 'text', jsonb_build_object('delta', $2::text)
				from going_run_events where run_id = $1::uuid`, id, text)
			rig.served.goingRunEvents.NotifyRunChanged(id)
		}
	}},
	{"a rewrite", func(t *testing.T, rig *liveSocketRig, issue string) (string, func(string)) {
		id := openStreamAsk(t, rig, issue)
		seedExec(t, rig.database, "bob's rewrite", `insert into ask_rewrites (ask_id, run, state, asked_by, original)
			values ($1, gen_random_uuid(), 'rewriting', '{"kind":"user","id":"bob@example.com"}', '{"body":"Which one?"}')`, id)
		return "/api/v2/asks/" + id + "/rewrites/stream", func(text string) {
			seedExec(t, rig.database, "a draft of bob's rewrite", `update ask_rewrites set heartbeat_at = now(), draft = $2 where ask_id = $1`, id, text)
		}
	}},
}

func openStreamAsk(t *testing.T, rig *liveSocketRig, issue string) string {
	t.Helper()
	asked := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{
		"question": "Which one?", "options": []map[string]string{{"label": "This"}, {"label": "That"}},
	}, "alice")
	if asked.Code != http.StatusCreated {
		t.Fatalf("ask on %s: status=%d body=%s", issue, asked.Code, asked.Body.String())
	}
	return decodeBody[struct{ ID string }](t, asked).ID
}

// openStreamFrames opens target as bob and answers its frames, on a channel that closes where the stream ends.
func openStreamFrames(t *testing.T, rig *liveSocketRig, target string) <-chan string {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+rig.host+target, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("X-Dispatch-User", "bob@example.com")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("open %s: %v", target, err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("open %s: status=%d", target, response.StatusCode)
	}
	frames := make(chan string, 16)
	read := make(chan struct{})
	go func() {
		defer close(read)
		defer close(frames)
		var frame strings.Builder
		for lines := bufio.NewScanner(response.Body); lines.Scan(); {
			if line := lines.Text(); line != "" {
				frame.WriteString(line + "\n")
				continue
			}
			frames <- frame.String()
			frame.Reset()
		}
	}()
	testcleanup.Add(t, func() {
		_ = response.Body.Close()
		<-read
	})
	return frames
}

// openStreamSends polls the stream until it sends text, or ends without it.
func openStreamSends(t *testing.T, fake *clocktest.Fake, name string, frames <-chan string, text string) bool {
	t.Helper()
	return testwait.Until(t, "the stream of "+name+" to send "+strconv.Quote(text)+" or to end", func() (sent, settled bool) {
		select {
		case frame, open := <-frames:
			sent = strings.Contains(frame, text)
			return sent, sent || !open
		default:
			fake.Advance(draftStreamPoll)
			return false, false
		}
	})
}

func TestAnOpenStreamFollowsAnAccessChange(t *testing.T) {
	t.Parallel()
	by := model.Actor{Kind: "user", ID: "alice"}
	for _, change := range []struct {
		name          string
		listed        []string
		private, sees bool
		make          func(*testing.T, *liveSocketRig)
	}{
		{name: "bob is taken off the list", listed: []string{"bob@example.com", "carol@example.com"}, private: true, make: func(t *testing.T, rig *liveSocketRig) {
			unlistFromVault(t, rig, "bob@example.com", by)
		}},
		{name: "carol is taken off the list", listed: []string{"bob@example.com", "carol@example.com"}, private: true, sees: true, make: func(t *testing.T, rig *liveSocketRig) {
			unlistFromVault(t, rig, "carol@example.com", by)
		}},
		{name: "VAULT turns private", make: hideSocketProject},
		{name: "VAULT turns private with bob on its list", listed: []string{"bob@example.com"}, sees: true, make: hideSocketProject},
	} {
		for _, lost := range []bool{false, true} {
			name := change.name
			if lost {
				name += ", and its notice is lost"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				database := storetest.Open(t)
				seedPeople(t, database, "alice", "bob@example.com", "carol@example.com")
				notices := newNoticeHub(database)
				fake := clocktest.New(time.Now())
				rig := newLiveSocketRig(t, testServerOptions{store: database, notices: notices.hub, clock: fake, goingStreamPollClock: fake}, nil)
				issue := createPlainIssue(t, rig.handler, "VAULT")
				deps := rig.served.deps
				deps.Store = database
				for _, person := range change.listed {
					seedMember(t, database, deps, person, "full", "VAULT")
				}
				if change.private {
					hideSocketProject(t, rig)
				}
				if !lost {
					notices.run(t)
				}
				writes, frames := map[string]func(string){}, map[string]<-chan string{}
				for _, stream := range openStreams {
					target, write := stream.open(t, rig, issue)
					write("before the change")
					writes[stream.name], frames[stream.name] = write, openStreamFrames(t, rig, target)
					if !openStreamSends(t, fake, stream.name, frames[stream.name], "before the change") {
						t.Fatalf("the stream of %s ended before the change", stream.name)
					}
				}
				epoch := rig.served.socketAccess.Epoch()
				change.make(t, rig)
				if lost {
					fake.Advance(socketAccessRefreshInterval)
				}
				testwait.Receive(t, "the end of the access that the streams opened with", epoch)
				for _, stream := range openStreams {
					writes[stream.name]("after the change")
					if sent := openStreamSends(t, fake, stream.name, frames[stream.name], "after the change"); sent != change.sees {
						t.Errorf("the open stream of %s sent bob what was written after the change = %t, want %t", stream.name, sent, change.sees)
					}
				}
			})
		}
	}
}

func unlistFromVault(t *testing.T, rig *liveSocketRig, person string, by model.Actor) {
	t.Helper()
	accessWrite(t, rig.database, "take "+person+" off VAULT's list", func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(t.Context(), tx, rig.served.deps.Events, "VAULT", access.PrincipalPerson, person, by)
		return err
	})
}

func TestAnOpenRunStreamReadsNoViewerWhileNothingIsPrivate(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedPeople(t, database, "alice", "bob@example.com")
	notices := newNoticeHub(database)
	reads := &failedViewerReads{person: "bob@example.com"}
	fake := clocktest.New(time.Now())
	answer := newPrivacyAnswer(t, fake)
	rig := newLiveSocketRig(t, testServerOptions{store: database, notices: notices.hub, clock: fake, tracer: reads, privacyAnswer: answer, privacyHubConfigured: true}, nil)
	issue := createPlainIssue(t, rig.handler, "VAULT")
	requireHeldOpen(t, answer, database)
	notices.run(t)
	for _, stream := range openStreams {
		if stream.name != "a going run" && stream.name != "a rewrite" {
			continue
		}
		reads.armed.Store(false)
		target, write := stream.open(t, rig, issue)
		write("before the notice")
		frames := openStreamFrames(t, rig, target)
		if !openStreamSends(t, fake, stream.name, frames, "before the notice") {
			t.Fatalf("the stream of %s ended before the notice", stream.name)
		}
		reads.armed.Store(true)
		epoch := rig.served.socketAccess.Epoch()
		notifyChannel(t, database, store.AccessChangedChannel, "")
		testwait.Receive(t, "the notice of an access change", epoch)
		write("after the notice")
		if !openStreamSends(t, fake, stream.name, frames, "after the notice") {
			t.Errorf("the open stream of %s ended at a notice while nothing is private", stream.name)
		}
	}
	if n := reads.reads.Load(); n != 0 {
		t.Errorf("the open streams read bob's access %d times while nothing is private, want never", n)
	}
}
