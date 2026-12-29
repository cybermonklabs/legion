package events

import (
	"context"
	"fmt"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

func commitNotice(at time.Time, id int64) string { return fmt.Sprintf("[[%d,%d]]", at.UnixMicro(), id) }

// A group is reported once, and only after the last of its events' commit times came, though the others
// came before their deliveries or since. Its slowest is timed from the commit and not from created_at.
// The listener that hears the last commit time does not report it: the job that Run is does.
func TestAGroupIsReportedOnceItsLastCommitTimeCame(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	registry := metrics.New()
	delivery := NewLiveDelivery(registry, fake)
	committed := fake.Now()
	created := committed.Add(-time.Hour)
	group := delivery.Group()
	delivery.Heard(commitNotice(committed, 1))
	group.Delivered(DeliveredBus, 1, created, committed.Add(300*time.Millisecond))
	group.Delivered(DeliveredBus, 2, created, committed.Add(700*time.Millisecond))
	group.Delivered(DeliveredBus, 3, created, committed.Add(500*time.Millisecond))
	var reported []GroupTimes
	if !group.Then(func(times GroupTimes) { reported = append(reported, times) }) {
		t.Fatal("the group is not to be reported")
	}
	delivery.Heard(commitNotice(committed, 3))
	delivery.reportFinished()
	if len(reported) != 0 {
		t.Fatalf("the group was reported as %+v before event 2's commit time came", reported)
	}
	delivery.Heard(commitNotice(committed, 2))
	if len(reported) != 0 {
		t.Fatal("the group was reported by the listener that heard its last commit time")
	}
	delivery.reportFinished()
	delivery.reportFinished()
	if want := []GroupTimes{{Timed: 3, Slowest: 700 * time.Millisecond, SlowestID: 2}}; !reflect.DeepEqual(reported, want) {
		t.Errorf("the group was reported as %+v, want %+v", reported, want)
	}
	if all := delivered(t, registry, DeliveredBus, "+Inf"); all != 3 {
		t.Errorf("%g deliveries are observed, want each of the group's 3 once", all)
	}
}

// A group whose events' commit times do not all come is reported at the end of their minute, and names
// each event it has no time for: one whose commit time was lost, one that the histogram times from
// created_at, and one whose commit time is later than its delivery.
func TestAGroupNamesTheEventsItHasNoTimeFor(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	registry := metrics.New()
	delivery := NewLiveDelivery(registry, fake)
	delivery.Listening()
	began := fake.Now()
	group := delivery.Group()
	for id, created := range map[int64]time.Time{1: began, 4: began} {
		group.Delivered(DeliveredBus, id, created, began.Add(200*time.Millisecond))
	}
	group.Delivered(DeliveredBus, 2, began, began.Add(9*time.Second))
	group.Delivered(DeliveredBus, 3, began.Add(-8*time.Second), began.Add(time.Second))
	delivery.Heard(commitNotice(began, 1))
	delivery.Heard(commitNotice(began.Add(time.Second), 4))
	var reported []GroupTimes
	group.Then(func(times GroupTimes) { reported = append(reported, times) })
	fake.Advance(stampWait - time.Nanosecond)
	delivery.giveUpOverdue()
	delivery.reportFinished()
	if len(reported) != 0 {
		t.Fatalf("the group was reported as %+v within the minute its commit times have", reported)
	}
	fake.Advance(time.Nanosecond)
	delivery.giveUpOverdue()
	delivery.reportFinished()
	want := []GroupTimes{{Timed: 1, Slowest: 200 * time.Millisecond, SlowestID: 1, Unstamped: []int64{2, 3}, BeforeCommit: []int64{4}}}
	if !reflect.DeepEqual(reported, want) {
		t.Errorf("the group was reported as %+v, want %+v", reported, want)
	}
	if got := deliverySample(t, registry, LiveDeliveryBeforeStartMetric+`{path="bus"}`); got != 1 {
		t.Errorf("%g deliveries are timed from created_at in the histogram, want event 3's", got)
	}
}

// At the bound of unreported groups Then answers false at once, and it takes groups again once some
// were reported. A process that times nothing reports no group.
func TestTheUnreportedGroupsStayBounded(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	delivery := NewLiveDelivery(metrics.New(), fake)
	delivery.bound = 1
	reported := 0
	then := func() bool { return delivery.Group().Then(func(GroupTimes) { reported++ }) }
	if first, second := then(), then(); !first || second {
		t.Fatalf("two groups at a bound of 1 are taken %v and %v, want the first alone", first, second)
	}
	delivery.reportFinished()
	if reported != 1 || !then() {
		t.Errorf("%d groups were reported, want 1 and room for another", reported)
	}
	var none *LiveDelivery
	if none.Group().Then(func(GroupTimes) { t.Error("a group of no LiveDelivery was reported") }) {
		t.Error("a group of no LiveDelivery is to be reported")
	}
}

// The job that sends the commit times reports the groups: a finished one after its next send, and at the
// shutdown one that still waits, which names the event whose commit time it lacks.
func TestTheCommitStampsJobReportsTheGroups(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	delivery, broker := NewLiveDelivery(metrics.New(), fake), NewBroker()
	broker.TimeDeliveries(delivery)
	line := &stampLine{heard: []*LiveDelivery{delivery}, sends: make(chan int, 10)}
	process, stop := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() { defer close(stopped); delivery.Run(process, line) }()
	defer func() { stop(); <-stopped }()

	reports := make(chan GroupTimes, 2)
	report := func(times GroupTimes) { reports <- times }
	committed := fake.Now()
	broker.Publish(model.Event{ID: 1, Type: "issue.created"})
	first, second := delivery.Group(), delivery.Group()
	first.Delivered(DeliveredBus, 1, committed, committed.Add(40*time.Millisecond))
	second.Delivered(DeliveredBus, 2, committed, committed.Add(50*time.Millisecond))
	first.Then(report)
	second.Then(report)
	next := committed.Add(stampSendEvery)
	fake.AwaitArmedAt(t, "the first send", next)
	fake.Set(next)
	if got, want := testwait.Receive(t, "the finished group's report", reports), (GroupTimes{Timed: 1, Slowest: 40 * time.Millisecond, SlowestID: 1}); !reflect.DeepEqual(got, want) {
		t.Errorf("the finished group is reported as %+v, want %+v", got, want)
	}
	stop()
	testwait.Receive(t, "the job to end with its process", stopped)
	if len(reports) != 0 {
		t.Fatalf("the waiting group was reported as %+v before the shutdown's last send", <-reports)
	}
	delivery.SendLast(context.Background(), line)
	if got, want := testwait.Receive(t, "the waiting group's report", reports), (GroupTimes{Unstamped: []int64{2}}); !reflect.DeepEqual(got, want) {
		t.Errorf("the waiting group is reported as %+v at the shutdown, want %+v", got, want)
	}
}

// Every event of one Publish has the one commit time that the call began with, on a clock that moves a
// second at each reading, and is counted and handed to the subscribers once, in the write's order.
func TestTheEventsOfOneWriteShareOneCommitTime(t *testing.T) {
	t.Parallel()
	began := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	var readings atomic.Int64
	ticking := clocktest.WithNow(clocktest.New(began), func() time.Time {
		return began.Add(time.Duration(readings.Add(1)) * time.Second)
	})
	registry, broker := metrics.New(), NewBroker()
	delivery := NewLiveDelivery(metrics.New(), ticking)
	broker.Count(registry)
	broker.TimeDeliveries(delivery)
	published, unsubscribe := broker.Subscribe()
	defer unsubscribe()
	order := []int64{3, 1, 2}
	var committed []model.Event
	var want [][2]int64
	for _, id := range order {
		committed = append(committed, model.Event{ID: id, Type: "issue.created"})
		want = append(want, [2]int64{began.Add(time.Second).UnixMicro(), id})
	}
	broker.Publish(committed...)
	broker.Publish()
	if !reflect.DeepEqual(delivery.unsent, want) {
		t.Errorf("the write's commit times are %v, want %v", delivery.unsent, want)
	}
	if counts := committedCounts(t, registry); counts["issue.created"] != 3 {
		t.Errorf("the write counts %v, want its 3 events", counts)
	}
	for _, id := range order {
		if event := testwait.Receive(t, "a published event", published); event.ID != id {
			t.Errorf("a subscriber got event %d, want %d", event.ID, id)
		}
	}
	var none *Broker
	none.Publish()
}
