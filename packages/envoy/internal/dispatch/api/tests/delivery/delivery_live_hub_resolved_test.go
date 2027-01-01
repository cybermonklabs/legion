//go:build testhooks

package delivery_test

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

type hubDeliverySeed struct {
	r2, c1, r0, m2, m2c, r1, m0, m0c string
	names                            testserver.IssueNames
}

func seedHubDelivery(t *testing.T, rig *testserver.HubRig) hubDeliverySeed {
	t.Helper()
	apitest.SeedHubSettings(t, rig.Database)
	file := func(fields map[string]any) string {
		t.Helper()
		return testserver.CreateHubIssue(t, rig.Handler, fields)
	}
	var seed hubDeliverySeed
	seed.r2 = file(map[string]any{"title": "Retire the old billing jobs", "priority": 2})
	seed.c1 = file(map[string]any{"title": "Drain the nightly invoice queue", "parent": seed.r2})
	seed.r0 = file(map[string]any{"title": "Checkout fails for every cart", "priority": 0})
	seed.m2 = file(map[string]any{"title": "Audit the retry budget", "priority": 2, "parent": seed.r0})
	seed.m2c = file(map[string]any{"title": "Graph the retry counts", "parent": seed.m2})
	seed.r1 = file(map[string]any{"title": "Move search to the new cluster", "priority": 1})
	seed.m0 = file(map[string]any{"title": "Search answers nothing", "priority": 0, "parent": seed.r1})
	seed.m0c = file(map[string]any{"title": "Roll back the index build", "parent": seed.m0})
	now := rig.Clock.Now()
	for n, child := range []string{seed.c1, seed.m2c, seed.m0c} {
		apitest.UpsertPR(t, rig.Database, prNaming(n+1, now.Add(-time.Duration(3-n)*time.Hour), child))
	}
	seed.names = testserver.IssueNames{
		seed.r2: "R2", seed.c1: "C1", seed.r0: "R0", seed.m2: "M2", seed.m2c: "M2c",
		seed.r1: "R1", seed.m0: "M0", seed.m0c: "M0c",
	}
	return seed
}

func subscribeDeliveryViews(t *testing.T, rig *testserver.HubRig, conn *testserver.FakeLiveConn) (held map[string]json.RawMessage, kinds map[string]string) {
	t.Helper()
	kinds = map[string]string{"t": core.DeliveryLiveTimelineForTest, "m": core.DeliveryLiveMeasuresForTest}
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("t", testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, "")))
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("m", testserver.PresetView(core.DeliveryLiveMeasuresForTest, 28, "")))
	held = map[string]json.RawMessage{}
	for sub, snapshot := range conn.FirstSnapshots(t, "t", "m") {
		held[sub] = snapshot.Body
	}
	return held, kinds
}

type p0Want struct {
	key string
	p0  bool
}

func TestTheDeliveryViewsCountAnInheritedP0(t *testing.T) {
	t.Parallel()
	rig := testserver.NewHubRig(t, nil)
	seed := seedHubDelivery(t, rig)
	conn := testserver.NewFakeLiveConn()
	held, kinds := subscribeDeliveryViews(t, rig, conn)
	rig.Settle(t)
	fresh := freshUnownedP0(t, rig, held["m"])
	for _, want := range []p0Want{{seed.m0c, true}, {seed.m2c, false}} {
		name := seed.names.Name(want.key)
		if got := rig.IsP0(want.key); got != want.p0 {
			t.Errorf("the hub's open-P0 set holds %s: %t, want %t", name, got, want.p0)
		}
		for _, sub := range []string{"t", "m"} {
			if got := unownedP0Keys(t, held[sub], kinds[sub])[want.key]; got != want.p0 {
				t.Errorf("the %s view's snapshot lists %s on unowned_p0: %t, want %t", kinds[sub], name, got, want.p0)
			}
		}
		if got := fresh[want.key]; got != want.p0 {
			t.Errorf("a fresh measures read lists %s on unowned_p0: %t, want %t", name, got, want.p0)
		}
	}
}

func TestAnInheritedP0ChangeReachesTheViewsLiveFromQuietEvents(t *testing.T) {
	t.Parallel()
	var pause *notePause
	rig := testserver.NewHubRig(t, func(hub *core.DeliveryHubForTest) { pause = pauseNotes(hub) })
	seed := seedHubDelivery(t, rig)
	y := testserver.CreateHubIssue(t, rig.Handler, map[string]any{"title": "Page the search on-call"})
	yc := testserver.CreateHubIssue(t, rig.Handler, map[string]any{"title": "Write the incident timeline", "parent": y})
	seed.names[y], seed.names[yc] = "Y", "Yc"
	conn := testserver.NewFakeLiveConn()
	held, kinds := subscribeDeliveryViews(t, rig, conn)
	rig.Settle(t)

	for _, step := range []struct {
		name  string
		write func()
		wants []p0Want
	}{
		{"R2's priority raised to 0", func() {
			patchHubIssue(t, rig.Handler, seed.r2, map[string]any{"priority": 0})
		}, []p0Want{{seed.c1, true}}},
		{"Y moved under R0", func() {
			patchHubIssue(t, rig.Handler, y, map[string]any{"parent": seed.r0})
		}, []p0Want{{y, true}, {yc, true}}},
		{"M0's own priority cleared", func() {
			patchHubIssue(t, rig.Handler, seed.m0, map[string]any{"priority": nil})
		}, []p0Want{{seed.m0, false}, {seed.m0c, false}}},
	} {
		point := holdRecomputes(t, pause)
		step.write()
		fresh := freshUnownedP0(t, rig, held["m"])
		for _, want := range step.wants {
			if got := fresh[want.key]; got != want.p0 {
				t.Fatalf("after %s, a fresh measures read lists %s on unowned_p0: %t, want %t", step.name, seed.names.Name(want.key), got, want.p0)
			}
		}
		rig.WaitForEventCursor(t, apitest.EventHead(t, rig.Database), "the events of "+step.name)
		for _, want := range step.wants {
			if got := rig.IsP0(want.key); got != want.p0 {
				t.Errorf("after %s, with the views' recompute held, the hub's open-P0 set holds %s: %t, want %t, which the write's events tell it", step.name, seed.names.Name(want.key), got, want.p0)
			}
		}
		point.proceed()

		rig.Settle(t)
		deltas := conn.DeltasQueued(t)
		for _, sub := range []string{"t", "m"} {
			kind := kinds[sub]
			if len(deltas[sub]) == 0 {
				t.Fatalf("after %s, the %s view was sent no delta; want the change live", step.name, kind)
			}
			for _, delta := range deltas[sub] {
				held[sub] = testserver.ApplyLiveDelta(t, kind, held[sub], delta)
			}
			live := unownedP0Keys(t, held[sub], kind)
			for _, want := range step.wants {
				if got := live[want.key]; got != want.p0 {
					t.Errorf("after %s, the %s view's live body lists %s on unowned_p0: %t, want %t", step.name, kind, seed.names.Name(want.key), got, want.p0)
				}
			}
			want := unownedP0Fields(t, testserver.FreshViewBody(t, rig.Handler, rig.Database, core.DeliveryLiveMeasuresForTest, held[sub], ""), core.DeliveryLiveMeasuresForTest)
			if got := unownedP0Fields(t, held[sub], kind); !reflect.DeepEqual(got, want) {
				t.Fatalf("after %s, the %s view's measures hold %v; a fresh read answers %v", step.name, kind, got, want)
			}
		}
		for _, want := range step.wants {
			if got := rig.IsP0(want.key); got != want.p0 {
				t.Errorf("after %s and the views' recompute, the hub's open-P0 set holds %s: %t, want %t", step.name, seed.names.Name(want.key), got, want.p0)
			}
		}
	}
}

// TestAClosedP0LeavesAViewThoughAnotherViewReadItsCloseFirst: a P0 closes while the hub's reading of
// the log is held, and a second view reads the open P0s without it. The hub then takes the close,
// which its own set shows already, and the first view drops the issue all the same.
func TestAClosedP0LeavesAViewThoughAnotherViewReadItsCloseFirst(t *testing.T) {
	t.Parallel()
	var pause *notePause
	rig := testserver.NewHubRig(t, func(hub *core.DeliveryHubForTest) { pause = pauseNotes(hub) })
	apitest.SeedHubSettings(t, rig.Database)
	apitest.UpsertPR(t, rig.Database, apitest.HubPR(1, rig.Clock.Now().Add(-3*time.Hour)))
	closed := testserver.CreateHubIssue(t, rig.Handler, map[string]any{"title": "Production is down", "priority": 0})
	conn := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("t", testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, "")))
	held := conn.Snapshot(t, "t").Body
	rig.Settle(t)
	if !unownedP0Keys(t, held, core.DeliveryLiveTimelineForTest)[closed] {
		t.Fatalf("the first view does not list the open P0 %s", closed)
	}

	point := pause.At(testserver.NoteIs("event"))
	testcleanup.Add(t, point.proceed)
	testserver.AppendHubEvent(t, rig, core.OwnerEventForTest(issuekit.ProjectOwnerForTest("HUB"), "user_state.updated", model.Actor{Kind: "user", ID: "alice"}, model.UserStateEventPayload{}))
	point.Wait(t, "event")
	patchHubIssue(t, rig.Handler, closed, map[string]any{"status": "done"})
	later := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(later, testserver.SubscribeFrame("m", testserver.PresetView(core.DeliveryLiveMeasuresForTest, 28, "")))
	if unownedP0Keys(t, later.Snapshot(t, "m").Body, core.DeliveryLiveMeasuresForTest)[closed] {
		t.Fatalf("the second view's first read lists %s, which had closed", closed)
	}
	if rig.IsP0(closed) {
		t.Fatalf("the hub's set still holds %s after the second view's read", closed)
	}
	point.proceed()

	rig.Settle(t)
	for _, delta := range conn.DeltasQueued(t)["t"] {
		held = testserver.ApplyLiveDelta(t, core.DeliveryLiveTimelineForTest, held, delta)
	}
	if unownedP0Keys(t, held, core.DeliveryLiveTimelineForTest)[closed] {
		t.Errorf("the first view still lists %s, which closed", closed)
	}
}

func TestAPriorityChangeWithNoEventShowsAtTheNextFreshRead(t *testing.T) {
	t.Parallel()
	rig := testserver.NewHubRig(t, nil)
	seed := seedHubDelivery(t, rig)
	conn := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("t", testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, "")))
	conn.Snapshot(t, "t")
	rig.Settle(t)

	setOwnPriority(t, rig, seed.r2, new(0))
	later := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(later, testserver.SubscribeFrame("m", testserver.PresetView(core.DeliveryLiveMeasuresForTest, 28, "")))
	snapshot := later.Snapshot(t, "m")
	c1 := seed.names.Name(seed.c1)
	if !unownedP0Keys(t, snapshot.Body, core.DeliveryLiveMeasuresForTest)[seed.c1] {
		t.Errorf("a new subscription's snapshot does not list %s on unowned_p0, though it takes P0 from R2", c1)
	}
	if !freshUnownedP0(t, rig, snapshot.Body)[seed.c1] {
		t.Errorf("a fresh measures read does not list %s on unowned_p0, though it takes P0 from R2", c1)
	}
	rig.Settle(t)
	if !rig.IsP0(seed.c1) {
		t.Errorf("after the new subscription's recompute, the hub's open-P0 set does not hold %s", c1)
	}
}

type p0SetSeed struct {
	root, mid, child, other, low string
	names                        testserver.IssueNames
}

func newP0SetRig(t *testing.T) (*testserver.HubRig, *notePause, p0SetSeed) {
	t.Helper()
	var pause *notePause
	rig := testserver.NewHubRig(t, func(hub *core.DeliveryHubForTest) { pause = pauseNotes(hub) })
	apitest.SeedHubSettings(t, rig.Database)
	var seed p0SetSeed
	seed.root = testserver.CreateHubIssue(t, rig.Handler, map[string]any{"title": "Payments are down", "priority": 0})
	seed.mid = testserver.CreateHubIssue(t, rig.Handler, map[string]any{"title": "Find the failing deploy", "parent": seed.root})
	seed.child = testserver.CreateHubIssue(t, rig.Handler, map[string]any{"title": "Revert the bad config", "parent": seed.mid})
	seed.other = testserver.CreateHubIssue(t, rig.Handler, map[string]any{"title": "Tidy the onboarding guide", "priority": 1})
	seed.low = testserver.CreateHubIssue(t, rig.Handler, map[string]any{"title": "Fix a broken link", "parent": seed.other})
	seed.names = testserver.IssueNames{seed.root: "root", seed.mid: "mid", seed.child: "child", seed.other: "other", seed.low: "low"}
	conn := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("m", testserver.PresetView(core.DeliveryLiveMeasuresForTest, 28, "")))
	conn.Snapshot(t, "m")
	rig.Settle(t)
	return rig, pause, seed
}

func (s p0SetSeed) require(t *testing.T, rig *testserver.HubRig, when, key string, want bool) {
	t.Helper()
	if got := rig.IsP0(key); got != want {
		t.Fatalf("%s, the hub's P0 set holds %s: %t, want %t", when, s.names.Name(key), got, want)
	}
}

func setOwnPriority(t *testing.T, rig *testserver.HubRig, key string, priority *int) {
	t.Helper()
	if _, err := rig.Database.Pool.Exec(t.Context(), `update issues set priority = $2 where key = $1`, key, priority); err != nil {
		t.Fatalf("set %s's own priority by direct SQL: %v", key, err)
	}
}

func holdRecomputes(t *testing.T, pause *notePause) *pausePoint {
	t.Helper()
	point := pause.AtEach(testserver.RecomputeBegin(""))
	testcleanup.Add(t, point.proceed)
	return point
}

func resolvedPayload(key, status string, own, resolved *int, from *string) model.IssueEventPayload {
	return model.IssueEventPayload{Issue: model.Issue{Key: key, Status: status, Priority: own, ResolvedPriority: resolved, PriorityFrom: from}}
}

// If this test fails because it is brittle, delete it.
func TestTheHubsP0SetFollowsEachEventAndRead(t *testing.T) {
	t.Parallel()
	alice := model.Actor{Kind: "user", ID: "alice"}
	updated := func(key string, payload model.IssueEventPayload) model.Event {
		return model.IssueUpdated.New(model.Event{IssueKey: &key}, alice, payload)
	}
	heardWithoutResolved := func(t *testing.T, rig *testserver.HubRig, key string, own *int) {
		t.Helper()
		rig.HeardEventWithout(t, updated(key, resolvedPayload(key, "todo", own, nil, nil)), "resolved_priority")
	}
	for _, row := range []struct {
		name string
		run  func(t *testing.T)
	}{
		{"out, then an issue event with resolved_priority 0 and a status not done: in", func(t *testing.T) {
			rig, pause, seed := newP0SetRig(t)
			seed.require(t, rig, "before the event", seed.low, false)
			setOwnPriority(t, rig, seed.other, new(0))
			holdRecomputes(t, pause)
			rig.HeardEvent(t, updated(seed.low, resolvedPayload(seed.low, "todo", nil, new(0), &seed.other)))
			seed.require(t, rig, "after the event", seed.low, true)
		}},
		{"in, then an issue event with resolved_priority 1 to 3 or null: out", func(t *testing.T) {
			for _, resolved := range []*int{new(1), new(2), new(3), nil} {
				level := "null"
				if resolved != nil {
					level = fmt.Sprint(*resolved)
				}
				t.Run("resolved_priority "+level, func(t *testing.T) {
					t.Parallel()
					rig, pause, seed := newP0SetRig(t)
					seed.require(t, rig, "before the event", seed.child, true)
					setOwnPriority(t, rig, seed.root, resolved)
					var from *string
					if resolved != nil {
						from = &seed.root
					}
					holdRecomputes(t, pause)
					rig.HeardEvent(t, updated(seed.child, resolvedPayload(seed.child, "todo", nil, resolved, from)))
					seed.require(t, rig, "after the event", seed.child, false)
				})
			}
		}},
		{"in, then an issue event with resolved_priority 0 and status done: out", func(t *testing.T) {
			rig, pause, seed := newP0SetRig(t)
			seed.require(t, rig, "before the close", seed.child, true)
			if _, err := rig.Database.Pool.Exec(t.Context(), `update issues set status = 'done', closed_at = now() where key = $1`, seed.child); err != nil {
				t.Fatalf("close child by direct SQL: %v", err)
			}
			holdRecomputes(t, pause)
			rig.HeardEvent(t, core.OwnerEventForTest(core.IssueOwnerForTest(seed.child), "issue.closed", alice, resolvedPayload(seed.child, "done", nil, new(0), &seed.root)))
			seed.require(t, rig, "after the close", seed.child, false)
		}},
		{"in, then a quiet event of the resolved fields alone with resolved_priority 0: in, and the views that show it marked", func(t *testing.T) {
			rig, pause, seed := newP0SetRig(t)
			seed.require(t, rig, "before the quiet event", seed.child, true)
			setOwnPriority(t, rig, seed.mid, new(0))
			point := holdRecomputes(t, pause)
			quiet := resolvedPayload(seed.child, "todo", nil, new(0), &seed.mid)
			quiet.Changed = []string{"priority_from"}
			rig.HeardEvent(t, updated(seed.child, quiet))
			seed.require(t, rig, "after the quiet event", seed.child, true)
			point.Wait(t, "the measures view's recompute, which the quiet event on child, in the set, marks")
		}},
		{"out, then a payload with no resolved_priority key and its own priority 0, not done: in", func(t *testing.T) {
			rig, pause, seed := newP0SetRig(t)
			seed.require(t, rig, "before the event", seed.low, false)
			setOwnPriority(t, rig, seed.low, new(0))
			holdRecomputes(t, pause)
			heardWithoutResolved(t, rig, seed.low, new(0))
			seed.require(t, rig, "after the event", seed.low, true)
		}},
		{"in, then a payload with no resolved_priority key and its own priority 2: out", func(t *testing.T) {
			rig, pause, seed := newP0SetRig(t)
			seed.require(t, rig, "before the event", seed.child, true)
			setOwnPriority(t, rig, seed.child, new(2))
			holdRecomputes(t, pause)
			heardWithoutResolved(t, rig, seed.child, new(2))
			seed.require(t, rig, "after the event", seed.child, false)
		}},
		{"in, then a payload with no resolved_priority key and its own priority null: in", func(t *testing.T) {
			rig, pause, seed := newP0SetRig(t)
			seed.require(t, rig, "before the event", seed.child, true)
			holdRecomputes(t, pause)
			heardWithoutResolved(t, rig, seed.child, nil)
			seed.require(t, rig, "after the event", seed.child, true)
		}},
		{"out, then a payload with no resolved_priority key and its own priority null: out", func(t *testing.T) {
			rig, pause, seed := newP0SetRig(t)
			seed.require(t, rig, "before the event", seed.low, false)
			holdRecomputes(t, pause)
			heardWithoutResolved(t, rig, seed.low, nil)
			seed.require(t, rig, "after the event", seed.low, false)
		}},
		{"in or out, then a claim or a release: unchanged, and the views marked by the state", func(t *testing.T) {
			rig, pause, seed := newP0SetRig(t)
			seed.require(t, rig, "before the claims", seed.child, true)
			seed.require(t, rig, "before the claims", seed.low, false)
			start := rig.Mark()
			for _, eventType := range []string{"issue.claimed", "issue.released"} {
				rig.HeardEvent(t, core.OwnerEventForTest(core.IssueOwnerForTest(seed.low), eventType, alice, model.IssueClaimEventPayload{Key: seed.low}))
				seed.require(t, rig, "after "+eventType+" on low", seed.low, false)
			}
			rig.Settle(t)
			if n := rig.Count(start, testserver.RecomputeBegin("")); n != 0 {
				t.Fatalf("a claim and a release of low, which is out of the set, recomputed the measures view %d times, want none", n)
			}
			for _, eventType := range []string{"issue.claimed", "issue.released"} {
				point := holdRecomputes(t, pause)
				rig.HeardEvent(t, core.OwnerEventForTest(core.IssueOwnerForTest(seed.child), eventType, alice, model.IssueClaimEventPayload{Key: seed.child}))
				seed.require(t, rig, "after "+eventType+" on child", seed.child, true)
				point.Wait(t, "the measures view's recompute, which "+eventType+" on child, in the set, marks")
				point.proceed()
				rig.Settle(t)
			}
		}},
		{"out, then a recompute's read that finds it in OpenP0Keys, with no event on it heard since: in", func(t *testing.T) {
			rig, _, seed := newP0SetRig(t)
			seed.require(t, rig, "before the read", seed.low, false)
			setOwnPriority(t, rig, seed.other, new(0))
			start := rig.Mark()
			apitest.UpsertPR(t, rig.Database, apitest.HubPR(1, rig.Clock.Now().Add(-2*time.Hour)))
			rig.Settle(t)
			if n := rig.RecomputesSince(start); n == 0 {
				t.Fatal("the merge recomputed no view, so no read ran")
			}
			seed.require(t, rig, "after the recompute", seed.low, true)
		}},
		{"in, then a recompute's read that does not find it, with no event on it heard since: out", func(t *testing.T) {
			rig, _, seed := newP0SetRig(t)
			seed.require(t, rig, "before the read", seed.child, true)
			setOwnPriority(t, rig, seed.root, new(2))
			start := rig.Mark()
			apitest.UpsertPR(t, rig.Database, apitest.HubPR(1, rig.Clock.Now().Add(-2*time.Hour)))
			rig.Settle(t)
			if n := rig.RecomputesSince(start); n == 0 {
				t.Fatal("the merge recomputed no view, so no read ran")
			}
			seed.require(t, rig, "after the recompute", seed.child, false)
			seed.require(t, rig, "after the recompute", seed.root, false)
		}},
		{"out, then an event with resolved_priority 0 heard while a read from before it, which does not find it, is under way: in, the event winning", func(t *testing.T) {
			rig, pause, seed := newP0SetRig(t)
			seed.require(t, rig, "before the read", seed.low, false)
			start := rig.Mark()
			point := pause.At(testserver.NoteIs("recompute read"))
			testcleanup.Add(t, point.proceed)
			apitest.UpsertPR(t, rig.Database, apitest.HubPR(1, rig.Clock.Now().Add(-2*time.Hour)))
			point.Wait(t, "recompute read")
			setOwnPriority(t, rig, seed.other, new(0))
			rig.HeardEvent(t, updated(seed.low, resolvedPayload(seed.low, "todo", nil, new(0), &seed.other)))
			seed.require(t, rig, "once the event is heard, while the read from before it is held", seed.low, true)
			point.proceed()
			rig.WaitFor(t, start, "the held recompute's end", testserver.NoteIs("recompute end"))
			seed.require(t, rig, "once the read from before the event, which does not find it, is installed", seed.low, true)
		}},
		{"in, then the event log reset, with OpenP0Keys not finding it: out", func(t *testing.T) {
			rig, _, seed := newP0SetRig(t)
			seed.require(t, rig, "before the reset", seed.child, true)
			setOwnPriority(t, rig, seed.root, new(2))
			start := rig.Mark()
			if _, err := rig.Database.Pool.Exec(t.Context(), `truncate events restart identity cascade`); err != nil {
				t.Fatalf("truncate events: %v", err)
			}
			apitest.NotifyChannel(t, rig.Database, events.EventsChannel, "")
			rig.WaitForEvent(t, start, "the hub's start in the reset log", testserver.NoteIs("events seeded"))
			seed.require(t, rig, "once the hub started again", seed.child, false)
			seed.require(t, rig, "once the hub started again", seed.root, false)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			row.run(t)
		})
	}
}
