//go:build testhooks

package checks_test

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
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
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestScopedDeliveryRecomputeRenewsSocketViewerAfterAnAccessNotice(t *testing.T) {
	t.Parallel()
	const bob = "bob@example.com"
	const sub = "timeline"
	database := storetest.Open(t)
	apitest.SeedPeople(t, database, bob)
	gate := storetest.NewStatementGate()
	database = apitest.TracePublicSocketStore(t, database, gate)
	notices := apitest.NewNoticeHub(database)
	now := time.Now().UTC()
	clock := clocktest.New(now)
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{Store: database, Notices: notices.Hub, Clock: clock}, nil)
	hub := rig.HubOnClock(clock)
	issue := testserver.CreatePlainIssue(t, rig.Handler, "OPEN")
	testserver.CreatePlainIssue(t, rig.Handler, "VAULT")
	testserver.MakeMessageProjectPrivate(t, (*api.ServerDepsForTest(rig.Served)))
	apitest.SeedHubSettings(t, database)
	first := apitest.HubPR(1, now.Add(-3*time.Hour))
	first.IssueKey = &issue
	apitest.UpsertPR(t, database, first)
	notices.Run(t)

	watchTimeline := func() <-chan model.Actor {
		seen := make(chan model.Actor, 1)
		gate.Arm(func(query pgx.TraceQueryStartData) bool {
			return strings.Contains(query.SQL, "pr.merged_at < $2 and (ship.ship_at is null or ship.ship_at >= $2)")
		}, func(ctx context.Context, _ *pgx.Conn) {
			reader, _ := model.SocketReader(ctx)
			seen <- reader
		})
		return seen
	}
	assertViewer := func(phase string, viewer *model.Viewer, canSeeVault bool) {
		t.Helper()
		if viewer == nil || viewer.Person != bob || !viewer.AnyPrivate ||
			!slices.Contains(viewer.Sees, "OPEN") || slices.Contains(viewer.Sees, "VAULT") != canSeeVault {
			t.Fatalf("%s viewer = %+v; want Bob with OPEN, a private project in the deployment, and VAULT access = %t", phase, viewer, canSeeVault)
		}
	}
	assertRead := func(phase string, seen <-chan model.Actor, canSeeVault bool) {
		t.Helper()
		select {
		case reader := <-seen:
			if reader.Kind != "user" || reader.ID != bob {
				t.Fatalf("%s timeline SQL reader = %q %q; want user %q", phase, reader.Kind, reader.ID, bob)
			}
			assertViewer(phase, reader.Viewer, canSeeVault)
		default:
			t.Fatalf("%s timeline frame arrived without an observed waiting-list query", phase)
		}
	}

	client := rig.DialBuild(t, "dev", apitest.AsUser(bob))
	initial := watchTimeline()
	client.Send(t, testserver.DeliverySubscribe(sub, testserver.TimelineRange(now.Add(-48*time.Hour), now, "")))
	snapshot := client.Snapshot(t, sub)
	if _, ok := snapshot.Revs.Items["prs"]["acme/widgets#1"]; !ok {
		t.Fatalf("initial timeline snapshot revisions %v omit acme/widgets#1", snapshot.Revs.Items)
	}
	assertRead("initial", initial, false)
	hub.Settle(t)

	epoch := api.ServerSocketAccessForTest(rig.Served).Epoch()
	apitest.AccessWrite(t, database, "grant Bob access to VAULT", func(tx pgx.Tx) error {
		_, _, err := access.AddPrincipal(t.Context(), tx, api.ServerDepsForTest(rig.Served).Events, "VAULT", access.PrincipalPerson, bob, model.BrowserActor("alice"))
		return err
	})
	testwait.Receive(t, "the access notice to invalidate the socket epoch", epoch)
	viewer, err := access.Resolve(t.Context(), database.Pool, model.BrowserActor(bob))
	if err != nil {
		t.Fatalf("resolve Bob's grants after the access write: %v", err)
	}
	assertViewer("committed grant", &viewer, true)

	updated := watchTimeline()
	second := apitest.HubPR(2, now.Add(-2*time.Hour))
	second.IssueKey = &issue
	apitest.UpsertPR(t, database, second)
	hub.PassQuiet(t)
	for {
		frame := client.Next(t, "the timeline delta after the access notice")
		if _, ok := frame.(core.DeliveryLiveFreshness); ok {
			continue
		}
		delta, ok := frame.(core.DeliveryLiveDelta)
		if !ok || delta.Sub != sub {
			t.Fatalf("frame = %+v; want a delta of %s", frame, sub)
		}
		if got := testserver.LiveUpsertIDs(t, delta, "prs"); !slices.Equal(got, []string{"acme/widgets#2"}) {
			t.Fatalf("timeline delta upserts %v; want acme/widgets#2", got)
		}
		break
	}
	assertRead("post-notice recompute", updated, true)
}

const (
	epochBob         = "bob@example.com"
	epochCarol       = "carol@example.com"
	epochAliceView   = `"Person":"alice"`
	accessCheckEvery = 5 * time.Second
	accessBound      = 10 * time.Second
)

func epochNoon() time.Time { return core.NextUTCMidnightForTest(time.Now()).Add(-12 * time.Hour) }

type deliveryEpochRig struct {
	*testserver.LiveSocketRig
	hub       *testserver.HubRig
	clock     *clocktest.Fake
	noon      time.Time
	open      string
	vault     string
	clients   map[string]*testserver.SocketClient
	held      map[string]json.RawMessage
	frames    map[string][]string
	snapshots map[string]int
	atNote    atomic.Pointer[func(core.DeliveryHubNoteForTest)]
}

func newDeliveryEpochRig(t *testing.T, tracer pgx.QueryTracer, listen func(net.Listener) net.Listener) *deliveryEpochRig {
	t.Helper()
	database := storetest.Open(t)
	apitest.SeedPeople(t, database, "alice", epochBob, epochCarol)
	if tracer != nil {
		database = apitest.TracePublicSocketStore(t, database, tracer)
	}
	noon := epochNoon()
	clock := clocktest.New(noon)
	served := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{
		Store: database, Clock: clock, LiveSocketPingClock: clocktest.Held(), LiveSocketClock: clocktest.Held(),
	}, listen)
	rig := &deliveryEpochRig{
		LiveSocketRig: served, hub: served.HubOnClock(clock), clock: clock, noon: noon,
		clients: map[string]*testserver.SocketClient{}, held: map[string]json.RawMessage{},
		frames: map[string][]string{}, snapshots: map[string]int{},
	}
	observe := core.DeliveryHubObserveForTest(rig.hub.Hub)
	record := *observe
	*observe = func(note core.DeliveryHubNoteForTest) {
		record(note)
		if at := rig.atNote.Load(); at != nil {
			(*at)(note)
		}
	}
	rig.open = testserver.CreatePlainIssue(t, rig.Handler, "OPEN")
	rig.vault = testserver.CreatePlainIssue(t, rig.Handler, "VAULT")
	testserver.MakeMessageProjectPrivate(t, *api.ServerDepsForTest(rig.Served))
	testserver.SeedMember(t, database, *api.ServerDepsForTest(rig.Served), epochBob, "full", "VAULT")
	apitest.SeedHubSettings(t, database)
	apitest.SeedExec(t, database, "let OPEN open the repository", `update projects set default_repo = 'acme/widgets' where key = 'OPEN'`)
	rig.merge(t, 1, rig.open)
	rig.merge(t, 2, rig.vault)
	rig.subscribe(t, "alice", "near")
	rig.hub.SettleConnected(t)
	rig.subscribe(t, "bob", "near", "far")
	rig.settleAtMost(t, 0, 100, "")
	rig.hub.SettlePastQuiet(t)
	rig.settleAtMost(t, 0, 100, "")
	rig.requireTitles(t, "at first", map[string][]int{"alice near": {1, 2}, "bob near": {1, 2}, "bob far": {1, 2}})
	return rig
}

func (rig *deliveryEpochRig) subscribe(t *testing.T, person string, subs ...string) {
	t.Helper()
	login, _, _ := strings.Cut(person, " ")
	switch login {
	case "bob":
		login = epochBob
	case "carol":
		login = epochCarol
	}
	rig.clients[person] = rig.DialBuild(t, "dev", apitest.AsUser(login))
	rig.follow(t, person, subs...)
}

func (rig *deliveryEpochRig) follow(t *testing.T, person string, subs ...string) {
	t.Helper()
	for _, sub := range subs {
		rig.clients[person].Send(t, testserver.DeliverySubscribe(sub, rig.view(sub)))
	}
}

func (rig *deliveryEpochRig) view(sub string) core.DeliveryLiveView {
	from := rig.noon.Add(-2 * 24 * time.Hour)
	switch sub {
	case "board":
		return testserver.LegionView("OPEN")
	case "far":
		from = from.Add(-24 * time.Hour)
	case "measures":
		return testserver.MeasuresRange(from, rig.noon, "")
	case "pipeline":
		return testserver.LivePipelineView(&rig.noon)
	}
	return testserver.TimelineRange(from, rig.noon, "")
}

func (rig *deliveryEpochRig) awaitAlicesPages(t *testing.T, n int) {
	t.Helper()
	testwait.Until(t, "the subscribers of alice's view", func() (int, bool) {
		core.DeliveryHubMuForTest(rig.hub.Hub).Lock()
		defer core.DeliveryHubMuForTest(rig.hub.Hub).Unlock()
		held := 0
		for key, view := range core.HubGenerationViewsForTest(core.DeliveryHubGenerationForTest(rig.hub.Hub)) {
			if strings.Contains(key, epochAliceView) {
				held += core.DeliveryViewSubscribersForTest(view)
			}
		}
		return held, held == n
	})
}

func prNaming(number int, merged time.Time, issue string) delivery.DeliveryPullRequest {
	pr := apitest.HubPR(number, merged)
	pr.IssueKey = &issue
	return pr
}

func (rig *deliveryEpochRig) merge(t *testing.T, number int, issue string, sessions ...string) {
	t.Helper()
	pr := prNaming(number, rig.noon.Add(-time.Duration(number)*time.Hour), issue)
	pr.Sessions = sessions
	apitest.UpsertPR(t, rig.Database, pr)
}

func (rig *deliveryEpochRig) takeBobOff(t *testing.T, project string) {
	t.Helper()
	rig.takeOff(t, epochBob, project)
}

func (rig *deliveryEpochRig) takeOff(t *testing.T, person, project string) {
	t.Helper()
	apitest.AccessWrite(t, rig.Database, "take "+person+" off "+project, func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(t.Context(), tx, api.ServerDepsForTest(rig.Served).Events, project, access.PrincipalPerson, person, model.BrowserActor("alice"))
		return err
	})
}

func (rig *deliveryEpochRig) changeAccess() { api.ServerSocketAccessForTest(rig.Served).Invalidate() }

func (rig *deliveryEpochRig) passAccessCheck() {
	rig.hub.Clock.Advance(accessCheckEvery)
	rig.changeAccess()
}

func (rig *deliveryEpochRig) holdAt(t *testing.T, matches func(core.DeliveryHubNoteForTest) bool, then func()) (<-chan struct{}, func()) {
	t.Helper()
	reached, resume := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	testcleanup.Add(t, release)
	var first sync.Once
	at := func(note core.DeliveryHubNoteForTest) {
		if matches(note) {
			first.Do(func() {
				then()
				close(reached)
				<-resume
			})
		}
	}
	rig.atNote.Store(&at)
	return reached, release
}

func recomputeOf(view string) func(core.DeliveryHubNoteForTest) bool {
	return func(note core.DeliveryHubNoteForTest) bool {
		return core.DeliveryHubNoteWhatForTest(&note) == "recompute begin" && strings.Contains(core.DeliveryHubNoteViewForTest(&note), view)
	}
}

func (rig *deliveryEpochRig) awaitNothingOwed(t *testing.T, since, limit int, without string) int {
	t.Helper()
	var n int
	testwait.Until(t, "each view made for the present access, or more recomputes than it may cost", func() ([]string, bool) {
		owing := rig.hub.Owing(without)
		n = rig.hub.Count(since, recomputeOf(""))
		return owing, n > limit || len(owing) == 0
	})
	if n > limit {
		t.Fatalf("%d recomputes, want at most %d; the views still owed: %q", n, limit, rig.hub.Owing(without))
	}
	return n
}

func (rig *deliveryEpochRig) settleAtMost(t *testing.T, since, limit int, without string) int {
	t.Helper()
	for empty := 0; ; {
		n := rig.awaitNothingOwed(t, since, limit, without)
		frames := rig.drain(t)
		if frames > 0 || rig.hub.Count(since, recomputeOf("")) != n || len(rig.hub.Owing(without)) > 0 {
			empty = 0
			continue
		}
		if empty++; empty == 2 {
			return n
		}
	}
}

func (rig *deliveryEpochRig) drain(t *testing.T) int {
	t.Helper()
	frames := 0
	for person, client := range rig.clients {
		client.Send(t, api.LiveUnsubscribe{Type: "unsubscribe"})
		note := func(sub string, frame any) string {
			raw, err := json.Marshal(frame)
			if err != nil {
				t.Fatal(err)
			}
			page := person + " " + sub
			rig.frames[page] = append(rig.frames[page], string(raw))
			return page
		}
		for marked := false; !marked; {
			switch frame := client.Next(t, person+"'s frames before the marker").(type) {
			case dispatchwire.LiveError:
				if frame.Sub != "" {
					t.Fatalf("%s was refused: %+v", person, frame)
				}
				marked = true
			case core.DeliveryLiveFreshness:
				page := note("freshness", frame)
				rig.held[page] = json.RawMessage(rig.frames[page][len(rig.frames[page])-1])
			case core.DeliveryLiveSnapshot:
				frames++
				page := note(frame.Sub, frame)
				rig.held[page] = frame.Body
				rig.snapshots[page]++
			case core.DeliveryLiveDelta:
				frames++
				page := note(frame.Sub, frame)
				if rig.held[page] == nil {
					t.Fatalf("%s got a delta before any snapshot: %+v", page, frame)
				}
				rig.held[page] = testserver.ApplyLiveDelta(t, rig.view(frame.Sub).Kind, rig.held[page], frame)
			default:
				t.Fatalf("%s got %+v", person, frame)
			}
		}
	}
	return frames
}

func (rig *deliveryEpochRig) titled(t *testing.T, page string) []int {
	t.Helper()
	var timeline struct {
		PRs []delivery.DeliveryPRView `json:"prs"`
	}
	if err := json.Unmarshal(rig.held[page], &timeline); err != nil {
		t.Fatalf("decode the page of %s: %v", page, err)
	}
	var titled []int
	for _, pr := range timeline.PRs {
		if pr.IssueTitle != nil {
			titled = append(titled, pr.Number)
		}
	}
	slices.Sort(titled)
	return titled
}

func (rig *deliveryEpochRig) requireTitles(t *testing.T, when string, want map[string][]int) {
	t.Helper()
	for page, numbers := range want {
		if titled := rig.titled(t, page); !slices.Equal(titled, numbers) {
			t.Errorf("%s, %s shows the titles of the issues of pull requests %v, want %v", when, page, titled, numbers)
		}
	}
}

func TestAnAccessChangeCostsEachScopedDeliveryViewOneRecompute(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, at string
		changes  int64
	}{
		{name: "one change between the readers' refresh and a view's read", at: "recompute begin", changes: 1},
		{name: "one change in a view's read", at: "recompute position", changes: 1},
		{name: "a change in each of twelve reads", at: "recompute position", changes: 12},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newDeliveryEpochRig(t, nil, nil)
			rig.takeBobOff(t, "VAULT")
			rig.merge(t, 3, rig.open)
			var changes atomic.Int64
			change := func(note core.DeliveryHubNoteForTest) {
				if core.DeliveryHubNoteWhatForTest(&note) != tc.at || changes.Load() == tc.changes {
					return
				}
				changes.Add(1)
				rig.changeAccess()
			}
			rig.hub.Settle(t)
			due := rig.hub.Mark()
			rig.atNote.Store(&change)
			rig.hub.Clock.Advance(core.ViewQuietForTest)

			rig.settleAtMost(t, due, int(tc.changes)+3, "")
			if n := changes.Load(); n != tc.changes {
				t.Fatalf("access changed %d times, want %d", n, tc.changes)
			}
			rig.requireTitles(t, "after the change", map[string][]int{"alice near": {1, 2, 3}, "bob near": {1, 3}, "bob far": {1, 3}})
		})
	}
}

func TestAnEndedEpochMakesNoDeliveryViewAgainForAnUnchangedReader(t *testing.T) {
	t.Parallel()
	rig := newDeliveryEpochRig(t, nil, nil)
	ended := rig.hub.Mark()
	for range 3 {
		rig.changeAccess()
		rig.settleAtMost(t, ended, 0, "")
	}
	rig.takeBobOff(t, "VAULT")
	rig.changeAccess()
	n, alices := rig.settleAtMost(t, ended, 2, ""), rig.hub.Count(ended, recomputeOf(epochAliceView))
	if n != 2 || alices != 0 {
		t.Errorf("bob's loss of VAULT cost %d recomputes, %d of them alice's; want his two views alone", n, alices)
	}
	rig.requireTitles(t, "after bob's loss", map[string][]int{"alice near": {1, 2}, "bob near": {1}, "bob far": {1}})
}

func (rig *deliveryEpochRig) queueDeliveryFrames(t *testing.T, held *testserver.HeldWrites) {
	t.Helper()
	clear(rig.snapshots)
	held.Hold(t)
	for _, number := range []int{3, 4, 5} {
		rig.merge(t, number, rig.open)
		rig.hub.SettlePastQuiet(t)
	}
	apitest.WaitUntil(t, "a write of each socket held", func() bool { return held.Waiting.Load() == 2 })
	for _, socket := range rig.Sockets(t, 2) {
		if waiting := len(core.LiveSocketQueueForTest(socket)); waiting < 2 {
			t.Fatalf("%d frames wait behind %s's held write, want at least two", waiting, socket.Caller.ID)
		}
	}
}

func TestADeliveryFrameDiscardedAfterItsViewWasMadeAgainCostsNoRecompute(t *testing.T) {
	t.Parallel()
	held := &testserver.HeldWrites{}
	rig := newDeliveryEpochRig(t, nil, held.Listen)
	rig.queueDeliveryFrames(t, held)
	rig.takeBobOff(t, "VAULT")
	changed := rig.hub.Mark()
	rig.changeAccess()
	made := rig.awaitNothingOwed(t, changed, 2, "")
	held.Release()
	if n := rig.settleAtMost(t, changed, 2, ""); n != made {
		t.Errorf("the discarded frames cost %d recomputes, want none", n-made)
	}
	rig.requireTitles(t, "after the change", map[string][]int{"alice near": {1, 2, 3, 4, 5}, "bob near": {1, 3, 4, 5}, "bob far": {1, 3, 4, 5}})
	for _, page := range []string{"alice near", "bob near", "bob far"} {
		if n := rig.snapshots[page]; n != 1 {
			t.Errorf("%s got %d snapshots for the frames that its socket discarded, want 1", page, n)
		}
	}
}

func TestADeliverySubscriberWhoseAccessEndsAsItJoinsIsAnsweredFromTheViewAlreadyMade(t *testing.T) {
	t.Parallel()
	rig := newDeliveryEpochRig(t, nil, nil)
	sockets := rig.Sockets(t, 2)
	bob := sockets[slices.IndexFunc(sockets, func(socket *core.LiveSocketForTest) bool { return socket.Caller.ID == epochBob })]
	reader, epoch, err := api.DeliveryHubServerForTest(rig.hub.Hub).LiveSocketReader(t.Context(), bob)
	if err != nil {
		t.Fatal(err)
	}
	rig.takeBobOff(t, "VAULT")
	changed := rig.hub.Mark()
	rig.changeAccess()
	rig.settleAtMost(t, changed, 3, "")
	late := core.DeliverySubscriptionForTest{Sub: "late", View: rig.view("near"), Caller: reader, ReaderEpoch: epoch}
	if !rig.hub.Hub.Subscribe(bob, late) {
		t.Fatal("the late subscription was refused")
	}
	rig.settleAtMost(t, changed, 3, "")
	rig.requireTitles(t, "after the change", map[string][]int{"bob near": {1}, "bob late": {1}})
}

func TestADeliverySubscriptionResumedAfterItsFrameWasDiscardedIsAnswered(t *testing.T) {
	t.Parallel()
	held := &testserver.HeldWrites{}
	rig := newDeliveryEpochRig(t, nil, held.Listen)
	rig.clients["alice"].Send(t, testserver.DeliverySubscribe("near", rig.view("near")))
	page := rig.clients["alice"].Snapshot(t, "near")
	rig.settleAtMost(t, 0, 100, "")
	held.Hold(t)
	for _, number := range []int{3, 4} {
		rig.merge(t, number, rig.open)
		rig.hub.SettlePastQuiet(t)
	}
	apitest.WaitUntil(t, "a write of each socket held", func() bool { return held.Waiting.Load() == 2 })
	rig.clients["alice"].Send(t, api.LiveUnsubscribe{Type: "unsubscribe", Sub: "near"})
	rig.awaitAlicesPages(t, 0)
	changed := rig.hub.Mark()
	rig.changeAccess()
	held.Release()
	rig.settleAtMost(t, changed, 100, "")

	resume, err := json.Marshal(core.DeliveryLiveResume{Seq: page.Seq, Revs: page.Revs})
	if err != nil {
		t.Fatal(err)
	}
	again := testserver.DeliverySubscribe("near", rig.view("near"))
	again.Resume = resume
	rig.clients["alice"].Send(t, again)
	rig.settleAtMost(t, changed, 100, "")
	rig.requireTitles(t, "once it resumed", map[string][]int{"alice near": {1, 2, 3, 4}})
}

func TestAScopedDeliveryViewIsMadeForTheReaderWhoStaysAcrossAnAccessChange(t *testing.T) {
	t.Parallel()
	rig := newDeliveryEpochRig(t, nil, nil)
	rig.merge(t, 3, rig.open)
	rig.hub.Settle(t)
	changed := 0
	reached, release := rig.holdAt(t, recomputeOf(epochAliceView), func() {
		changed = rig.hub.Mark()
		rig.changeAccess()
	})
	rig.hub.Clock.Advance(core.ViewQuietForTest)
	testwait.Receive(t, "alice's view under way as access changes", reached)

	leaving := rig.clients["alice"]
	rig.subscribe(t, "alice", "near")
	rig.awaitAlicesPages(t, 2)
	if err := leaving.Conn.Close(); err != nil {
		t.Fatal(err)
	}
	rig.awaitAlicesPages(t, 1)
	release()

	rig.settleAtMost(t, changed, 3, "")
	rig.requireTitles(t, "after the change", map[string][]int{"alice near": {1, 2, 3}, "bob near": {1, 2, 3}, "bob far": {1, 2, 3}})
}

type failedViewerReads struct {
	person string
	once   bool
	armed  atomic.Bool
	reads  atomic.Int32
}

func (f *failedViewerReads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, query pgx.TraceQueryStartData) context.Context {
	if !f.armed.Load() || query.SQL != access.VisibleProjectsSQL {
		return ctx
	}
	if person, ok := query.Args[0].(*string); !ok || person == nil || *person != f.person {
		return ctx
	}
	if f.once && !f.armed.CompareAndSwap(true, false) {
		return ctx
	}
	f.reads.Add(1)
	failed, cancel := context.WithCancel(ctx)
	cancel()
	return failed
}

func (*failedViewerReads) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestAReaderWhoseAccessCannotBeReadHoldsUpNoOtherDeliveryView(t *testing.T) {
	t.Parallel()
	open := func(t *testing.T) (rig *deliveryEpochRig, reads *failedViewerReads, changed int, retry time.Time) {
		t.Helper()
		reads = &failedViewerReads{person: "alice"}
		rig = newDeliveryEpochRig(t, reads, nil)
		rig.takeBobOff(t, "VAULT")
		reads.armed.Store(true)
		changed, retry = rig.hub.Mark(), rig.hub.Clock.Now().Add(core.DeliveryLiveRetryForTest)
		rig.changeAccess()

		rig.settleAtMost(t, changed, 2, epochAliceView)
		rig.requireTitles(t, "with alice's access unread", map[string][]int{"alice near": {1, 2}, "bob near": {1}, "bob far": {1}})
		for _, number := range []int{3, 4} {
			rig.merge(t, number, rig.open)
			rig.hub.PassQuiet(t)
			rig.settleAtMost(t, changed, 2*(number-1), epochAliceView)
		}
		rig.requireTitles(t, "with alice's access unread", map[string][]int{"alice near": {1, 2}, "bob near": {1, 3, 4}, "bob far": {1, 3, 4}})
		if n := reads.reads.Load(); n != 1 {
			t.Errorf("alice's access was read %d times before its retry, want once", n)
		}
		if n := rig.hub.Count(changed, recomputeOf(epochAliceView)); n != 0 {
			t.Errorf("alice's view was made %d times while her access could not be read, want never", n)
		}
		return rig, reads, changed, retry
	}
	t.Run("until its retry reads it", func(t *testing.T) {
		t.Parallel()
		rig, reads, changed, retry := open(t)
		rig.hub.Clock.AwaitArmedAt(t, "the retry of alice's access", retry)
		rig.hub.Clock.Set(retry)
		testwait.Eventually(t, "alice's access read again at its retry", func() bool { return reads.reads.Load() == 2 })
		again := retry.Add(core.DeliveryLiveRetryForTest)
		rig.hub.Clock.AwaitArmedAt(t, "the second retry of alice's access", again)
		if n := rig.hub.Count(changed, recomputeOf(epochAliceView)); n != 0 {
			t.Errorf("alice's view was made %d times before her access was read, want never", n)
		}
		reads.armed.Store(false)
		rig.hub.Clock.Set(again)
		rig.settleAtMost(t, changed, 100, "")
		rig.requireTitles(t, "once alice's access was read", map[string][]int{"alice near": {1, 2, 3, 4}, "bob near": {1, 3, 4}, "bob far": {1, 3, 4}})
		if n := reads.reads.Load(); n != 2 {
			t.Errorf("alice's access failed %d times, want at the change and at the first retry", n)
		}
	})
	t.Run("until another page of the reader's opens", func(t *testing.T) {
		t.Parallel()
		rig, reads, changed, _ := open(t)
		reads.armed.Store(false)
		rig.subscribe(t, "alice again", "near")
		rig.settleAtMost(t, changed, 7, "")
		rig.requireTitles(t, "once another page was open", map[string][]int{"alice near": {1, 2, 3, 4}, "alice again near": {1, 2, 3, 4}})
	})
}

type epochBoardRig struct {
	*deliveryEpochRig
	writes *testserver.HeldWrites
	cellar string
}

func newEpochBoardRig(t *testing.T) *epochBoardRig {
	t.Helper()
	held := &testserver.HeldWrites{}
	rig := &epochBoardRig{deliveryEpochRig: newDeliveryEpochRig(t, nil, held.Listen), writes: held}
	rig.cellar = testserver.CreatePlainIssue(t, rig.Handler, "CELLAR")
	testserver.MakeProjectPrivate(t, rig.Database, *api.ServerDepsForTest(rig.Served), "CELLAR")
	testserver.SeedMember(t, rig.Database, *api.ServerDepsForTest(rig.Served), epochBob, "full", "CELLAR")
	apitest.NameLegionDaemon(t, rig.Handler, "OPEN", "http://legion-open.example:13370")
	apitest.SeedLegionRead(t, rig.Database, "OPEN", rig.noon.Add(-time.Minute), "")
	rig.enter(t, "admitted", 3*time.Hour)
	rig.changeAccess()
	rig.clients["bob"].Send(t, testserver.DeliverySubscribe("board", rig.view("board")))
	rig.settleAtMost(t, 0, 100, "")
	rig.hub.SettlePastQuiet(t)
	rig.settleAtMost(t, 0, 100, "")
	rig.requireBoard(t, "at first", "admitted", true)
	clear(rig.snapshots)

	held.Hold(t)
	rig.enter(t, "implementing", 2*time.Hour)
	rig.enter(t, "testing", time.Hour)
	apitest.WaitUntil(t, "a frame of the board queued behind the held write of another", func() bool {
		queued := 0
		for _, socket := range core.LiveSocketSetAllForTest(api.ServerLiveSocketsForTest(rig.Served)) {
			queued += len(core.LiveSocketQueueForTest(socket))
		}
		return held.Waiting.Load() == 1 && queued > 0
	})
	return rig
}

func (rig *epochBoardRig) enter(t *testing.T, phase string, ago time.Duration) {
	t.Helper()
	for _, issue := range []string{rig.open, rig.cellar} {
		apitest.SeedLegionObservation(t, rig.Database, "OPEN", issue, legion.FieldPhase, `"`+phase+`"`, rig.noon.Add(-ago))
	}
	heard := rig.hub.Mark()
	apitest.NotifyChannel(t, rig.Database, legion.StateChannel, "OPEN")
	rig.hub.WaitFor(t, heard, "the notice that the issues entered "+phase, func(note core.DeliveryHubNoteForTest) bool {
		return core.DeliveryHubNoteWhatForTest(&note) == "notified" && core.DeliveryHubNoteChannelForTest(&note) == legion.StateChannel
	})
	rig.hub.SettlePastQuiet(t)
}

func (rig *epochBoardRig) requireBoard(t *testing.T, when, phase string, showsCellar bool) {
	t.Helper()
	var board core.LegionBoardResponseForTest
	if err := json.Unmarshal(rig.held["bob board"], &board); err != nil {
		t.Fatal(err)
	}
	if card, held := testserver.LegionCardHeld(board, rig.open); !held || card.Phase != phase {
		t.Errorf("%s, bob's board shows %s as %+v (held %t), want it in %s", when, rig.open, card, held, phase)
	}
	if card, held := testserver.LegionCardHeld(board, rig.cellar); held != showsCellar {
		t.Errorf("%s, bob's board shows %s as %+v (held %t), want held %t", when, rig.cellar, card, held, showsCellar)
	}
}

func (rig *epochBoardRig) requireBoardCost(t *testing.T, since, recomputes int) {
	t.Helper()
	if n := rig.hub.Count(since, recomputeOf(core.LegionBoardViewForTest+"|OPEN|")); n != recomputes {
		t.Errorf("the changes of access cost the board %d recomputes, want %d", n, recomputes)
	}
	if n := rig.snapshots["bob board"]; n != 1 {
		t.Errorf("bob's board got %d snapshots, want 1", n)
	}
}

func TestALegionBoardIsMadeOnceForEachOfTwoAccessChangesUnderOneNotice(t *testing.T) {
	t.Parallel()
	const changes, views = 2, 4
	rig := newEpochBoardRig(t)
	rig.takeBobOff(t, "VAULT")
	reached, release := rig.holdAt(t, recomputeOf(core.LegionBoardViewForTest+"|"), func() {})
	changed := rig.hub.Mark()
	rig.changeAccess()
	testwait.Receive(t, "the board under way for the first change", reached)
	rig.takeBobOff(t, "CELLAR")
	release()
	rig.awaitNothingOwed(t, changed, changes*views, "")
	rig.writes.Release()
	rig.settleAtMost(t, changed, changes*views, "")
	rig.requireBoardCost(t, changed, changes)
	rig.requireBoard(t, "after both changes", "testing", false)
}

func TestALegionBoardIsAnsweredWhereItsReaderRegainsAProjectBeforeTheHubReadsThem(t *testing.T) {
	t.Parallel()
	rig := newEpochBoardRig(t)
	rig.merge(t, 3, rig.open)
	rig.hub.Settle(t)
	reached, release := rig.holdAt(t, recomputeOf(""), func() {})
	rig.hub.Clock.Advance(core.ViewQuietForTest)
	testwait.Receive(t, "the hub held in a recompute", reached)
	changed := rig.hub.Mark()
	rig.takeBobOff(t, "VAULT")
	rig.changeAccess()
	rig.writes.Release()
	rig.drain(t)
	testserver.SeedMember(t, rig.Database, *api.ServerDepsForTest(rig.Served), epochBob, "full", "VAULT")
	rig.changeAccess()
	release()
	rig.settleAtMost(t, changed, 6, "")
	rig.requireBoardCost(t, changed, 0)
	rig.requireBoard(t, "after both changes", "testing", true)
}

func retitle(t *testing.T, handler http.Handler, issue, title string) {
	t.Helper()
	if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"title": title}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("retitle %s: status = %d, body = %s", issue, response.Code, response.Body.String())
	}
}

func TestASharedDeliveryViewSplitsWhenAProjectTurnsPrivate(t *testing.T) {
	t.Parallel()
	for notice, lost := range map[string]bool{"with the notice": false, "with the notice lost": true} {
		t.Run(notice, func(t *testing.T) {
			t.Parallel()
			sharedDeliveryViewAcrossAPrivateTurn(t, lost)
		})
	}
}

func sharedDeliveryViewAcrossAPrivateTurn(t *testing.T, noticeLost bool) {
	t.Helper()
	const title, renamed = "The merger nobody has announced", "The takeover under its second name"
	database := storetest.Open(t)
	apitest.SeedPeople(t, database, "alice", epochBob)
	notices, writes := apitest.NewNoticeHub(database), &testserver.HeldWrites{}
	noon := epochNoon()
	clock := clocktest.New(noon)
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{
		Store: database, Notices: notices.Hub, Clock: clock, LiveSocketPingClock: clocktest.Held(), LiveSocketClock: clocktest.Held(),
	}, writes.Listen)
	hub := rig.HubOnClock(clock)
	issue := testserver.CreatePlainIssue(t, rig.Handler, "VAULT")
	retitle(t, rig.Handler, issue, title)
	apitest.SeedHubSettings(t, database)
	apitest.UpsertPR(t, database, prNaming(1, noon.Add(-time.Hour), issue))
	if !noticeLost {
		notices.Run(t)
	}

	clients, held := map[string]*testserver.SocketClient{}, map[string]string{}
	for _, login := range []string{"alice", epochBob} {
		clients[login] = rig.DialBuild(t, "dev", apitest.AsUser(login))
		clients[login].Send(t, testserver.DeliverySubscribe("timeline", testserver.TimelineRange(noon.Add(-48*time.Hour), noon, "")))
		held[login] = string(clients[login].Snapshot(t, "timeline").Body)
		if !strings.Contains(held[login], title) {
			t.Fatalf("%s's timeline lacks the title while VAULT is public: %s", login, held[login])
		}
		hub.SettleConnected(t)
		hub.SettlePastQuiet(t)
	}
	sockets := rig.Sockets(t, 2)
	writes.Hold(t)
	for _, client := range clients {
		client.Send(t, api.LiveUnsubscribe{Type: "unsubscribe"})
	}
	apitest.WaitUntil(t, "each writer held in the answer to its page's marker", func() bool { return writes.Waiting.Load() == 2 })
	retitle(t, rig.Handler, issue, renamed)
	hub.SettlePastQuiet(t)
	for _, socket := range sockets {
		if len(core.LiveSocketQueueForTest(socket)) == 0 {
			t.Fatalf("no frame of the shared view is queued for %s behind the held write", socket.Caller.ID)
		}
	}

	epoch, turned := api.ServerSocketAccessForTest(rig.Served).Epoch(), hub.Clock.Now()
	testserver.MakeMessageProjectPrivate(t, *api.ServerDepsForTest(rig.Served))
	if noticeLost {
		requireNoNotice(t, epoch)
		hub.Clock.Advance(accessCheckEvery)
		api.ServerSocketAccessForTest(rig.Served).Invalidate()
	} else {
		testwait.Receive(t, "the notice that VAULT turned private", epoch)
	}
	writes.Release()
	next := func(login string) {
		t.Helper()
		switch frame := clients[login].Next(t, login+"'s changed timeline").(type) {
		case core.DeliveryLiveSnapshot:
			held[login] = string(frame.Body)
		case core.DeliveryLiveDelta:
			held[login] = string(testserver.ApplyLiveDelta(t, core.DeliveryLiveTimelineForTest, json.RawMessage(held[login]), frame))
		}
	}
	for strings.Contains(held[epochBob], title) {
		next(epochBob)
		if strings.Contains(held[epochBob], renamed) {
			t.Fatalf("bob is sent the title that VAULT's issue got before the project turned private: %s", held[epochBob])
		}
	}
	if took := hub.Clock.Now().Sub(turned); took > accessBound {
		t.Errorf("bob's page lost the title %v after VAULT turned private, want at most %v", took, accessBound)
	}
	for !strings.Contains(held["alice"], renamed) {
		next("alice")
	}
}

func requireNoNotice(t *testing.T, epoch <-chan struct{}) {
	t.Helper()
	select {
	case <-epoch:
		t.Fatal("the server heard of the change of access, so this does not show what happens without a notice")
	default:
	}
}

func TestASharedDeliveryViewIsNotSentPastAnAccessChangeThatNoNoticeTold(t *testing.T) {
	t.Parallel()
	const hiddenTitle = "The merger nobody has announced"
	noon := epochNoon()
	for kind, tc := range map[string]struct {
		view core.DeliveryLiveView
		show func(t *testing.T, rig *testserver.LiveSocketRig, hidden string)
	}{
		core.DeliveryLiveTimelineForTest: {
			view: testserver.TimelineRange(noon.Add(-48*time.Hour), noon, ""),
			show: func(t *testing.T, rig *testserver.LiveSocketRig, hidden string) {
				apitest.UpsertPR(t, rig.Database, prNaming(3, noon.Add(-3*time.Hour), hidden))
			},
		},
		core.DeliveryLiveMeasuresForTest: {
			view: testserver.MeasuresRange(noon.Add(-48*time.Hour), noon, ""),
			show: func(t *testing.T, rig *testserver.LiveSocketRig, hidden string) {
				apitest.SetIssuePriority(t, rig.Handler, hidden, 0)
			},
		},
	} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			apitest.SeedPeople(t, database, "alice", epochBob)
			clock := clocktest.New(noon)
			rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{
				Store: database, Clock: clock, LiveSocketPingClock: clocktest.Held(), LiveSocketClock: clocktest.Held(),
			}, nil)
			hub := rig.HubOnClock(clock)
			pause := testserver.PauseNotes(hub.Hub)
			open, hidden := testserver.CreatePlainIssue(t, rig.Handler, "OPEN"), testserver.CreatePlainIssue(t, rig.Handler, "VAULT")
			retitle(t, rig.Handler, hidden, hiddenTitle)
			apitest.SeedHubSettings(t, database)
			apitest.UpsertPR(t, database, prNaming(1, noon.Add(-time.Hour), open))
			clients := map[string]*testserver.SocketClient{}
			for _, login := range []string{"alice", epochBob} {
				clients[login] = rig.DialBuild(t, "dev", apitest.AsUser(login))
				clients[login].Send(t, testserver.DeliverySubscribe("view", tc.view))
				clients[login].Snapshot(t, "view")
				hub.SettleConnected(t)
				hub.SettlePastQuiet(t)
			}
			sent := func(login string) string {
				t.Helper()
				clients[login].Send(t, api.LiveUnsubscribe{Type: "unsubscribe"})
				var frames []byte
				for {
					frame := clients[login].Next(t, login+"'s frames before the marker")
					switch frame := frame.(type) {
					case dispatchwire.LiveError:
						if frame.Sub != "" {
							t.Fatalf("%s's page was refused: %+v", login, frame)
						}
						return string(frames)
					case core.DeliveryLiveSnapshot, core.DeliveryLiveDelta:
						raw, err := json.Marshal(frame)
						if err != nil {
							t.Fatal(err)
						}
						frames = append(frames, raw...)
					}
				}
			}
			sent("alice")
			sent(epochBob)

			reading := pause.At(testserver.RecomputeBegin(core.DeliveryCauseChangeForTest))
			testcleanup.Add(t, reading.Proceed)
			apitest.UpsertPR(t, database, prNaming(2, noon.Add(-2*time.Hour), open))
			hub.PassQuiet(t)
			reading.Wait(t, "that the shared view's read begins")
			epoch := api.ServerSocketAccessForTest(rig.Served).Epoch()
			testserver.MakeMessageProjectPrivate(t, *api.ServerDepsForTest(rig.Served))
			tc.show(t, rig, hidden)
			requireNoNotice(t, epoch)
			reading.Proceed()
			hub.SettlePastQuiet(t)

			if frames := sent(epochBob); frames == "" || strings.Contains(frames, hiddenTitle) {
				t.Errorf("bob's page is sent %q, want the public change without the title of VAULT's issue", frames)
			}
			if frames := sent("alice"); !strings.Contains(frames, hiddenTitle) {
				t.Errorf("alice's page is sent %q, want the title of VAULT's issue in it", frames)
			}
		})
	}
}

func TestAPublicPageGetsTheReadThatAnAccessChangeOvertook(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	apitest.SeedPeople(t, database, "alice")
	gate := storetest.NewStatementGate()
	database = apitest.TracePublicSocketStore(t, database, gate)
	noon := epochNoon()
	clock := clocktest.New(noon)
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{Store: database, Clock: clock}, nil)
	hub := rig.HubOnClock(clock)
	testserver.CreatePlainIssue(t, rig.Handler, "OPEN")
	apitest.SeedHubSettings(t, database)
	apitest.UpsertPR(t, database, apitest.HubPR(1, noon.Add(-time.Hour)))

	overtaken := make(chan struct{})
	gate.Arm(func(query pgx.TraceQueryStartData) bool {
		return strings.Contains(query.SQL, "pr.merged_at < $2 and (ship.ship_at is null or ship.ship_at >= $2)")
	}, func(context.Context, *pgx.Conn) {
		api.ServerSocketAccessForTest(rig.Served).Invalidate()
		core.DeliveryHubDirtyAllForTest(hub.Hub, noon)
		close(overtaken)
	})
	client := rig.DialBuild(t, "dev", apitest.AsUser("alice"))
	client.Send(t, testserver.DeliverySubscribe("timeline", testserver.TimelineRange(noon.Add(-48*time.Hour), noon, "")))
	client.Snapshot(t, "timeline")
	select {
	case <-overtaken:
	default:
		t.Fatal("the page was sent its snapshot before the access change, so this proves nothing")
	}
}

func TestAPublicPageThatWaitsForAFreshReadIsSentNoOlderOne(t *testing.T) {
	t.Parallel()
	const title, renamed = "The first name of the issue", "The issue under its second name"
	database := storetest.Open(t)
	apitest.SeedPeople(t, database, "alice", epochBob)
	noon := epochNoon()
	clock := clocktest.New(noon)
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{Store: database, Clock: clock}, nil)
	hub := rig.HubOnClock(clock)
	issue := testserver.CreatePlainIssue(t, rig.Handler, "OPEN")
	retitle(t, rig.Handler, issue, title)
	apitest.SeedHubSettings(t, database)
	apitest.UpsertPR(t, database, prNaming(1, noon.Add(-time.Hour), issue))
	open := func(login string) *testserver.SocketClient {
		t.Helper()
		client := rig.DialBuild(t, "dev", apitest.AsUser(login))
		client.Send(t, testserver.DeliverySubscribe("timeline", testserver.TimelineRange(noon.Add(-48*time.Hour), noon, "")))
		return client
	}
	awaitBothCurrent := func(when string) {
		t.Helper()
		testwait.Until(t, "two pages of one view, each with a current reader, "+when+" (how many pages the view has)", func() (int, bool) {
			core.DeliveryHubMuForTest(hub.Hub).Lock()
			defer core.DeliveryHubMuForTest(hub.Hub).Unlock()
			pages, current := 0, true
			for _, view := range core.HubGenerationViewsForTest(core.DeliveryHubGenerationForTest(hub.Hub)) {
				pages += core.DeliveryViewSubscribersForTest(view)
				current = current && !core.DeliveryViewOwesReaderForTest(view, noon)
			}
			return pages, pages == 2 && current
		})
	}

	if body := string(open("alice").Snapshot(t, "timeline").Body); !strings.Contains(body, title) {
		t.Fatalf("the first page lacks the issue's title: %s", body)
	}
	hub.SettleConnected(t)
	hub.SettlePastQuiet(t)
	retitle(t, rig.Handler, issue, renamed)
	hub.Settle(t)
	waiting := open(epochBob)
	awaitBothCurrent("once the second page subscribed")
	api.ServerSocketAccessForTest(rig.Served).Invalidate()
	awaitBothCurrent("after the access change")
	hub.PassQuiet(t)
	if body := string(waiting.Snapshot(t, "timeline").Body); !strings.Contains(body, renamed) {
		t.Fatalf("the first answer of a page that waited for a fresh read is an older one: %s", body)
	}
}

func TestAnOpenDeliveryViewNamesAnIssueOfALaterProject(t *testing.T) {
	t.Parallel()
	const title = "The first issue of a new project"
	database := storetest.Open(t)
	apitest.SeedPeople(t, database, "alice", epochBob)
	noon := epochNoon()
	clock := clocktest.New(noon)
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{Store: database, Clock: clock}, nil)
	hub := rig.HubOnClock(clock)
	testserver.CreatePlainIssue(t, rig.Handler, "OPEN")
	apitest.SeedHubSettings(t, database)
	client := rig.DialBuild(t, "dev", apitest.AsUser(epochBob))
	client.Send(t, testserver.DeliverySubscribe("timeline", testserver.TimelineRange(noon.Add(-48*time.Hour), noon, "")))
	body := client.Snapshot(t, "timeline").Body
	hub.SettleConnected(t)
	hub.SettlePastQuiet(t)

	issue := testserver.CreatePlainIssue(t, rig.Handler, "LATER")
	retitle(t, rig.Handler, issue, title)
	apitest.UpsertPR(t, database, prNaming(1, noon.Add(-time.Hour), issue))
	hub.PassQuiet(t)
	for !strings.Contains(string(body), title) {
		if delta, ok := client.Next(t, "the open timeline to name the new project's issue").(core.DeliveryLiveDelta); ok {
			body = testserver.ApplyLiveDelta(t, core.DeliveryLiveTimelineForTest, body, delta)
		}
	}
}
