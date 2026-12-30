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

func commitNotice(at time.Time, id int64, created time.Time) string {
	return fmt.Sprintf("[[%d,%d,%d]]", at.UnixMicro(), id, created.UnixMicro())
}

func TestAGroupIsReportedOnceItsLastCommitTimeCame(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	registry := metrics.New()
	delivery := NewLiveDelivery(registry, fake)
	committed := fake.Now()
	created := committed.Add(-time.Hour)
	group := delivery.Group()
	delivery.Heard(commitNotice(committed, 1, created))
	group.Delivered(DeliveredBus, 1, created, time.Time{}, committed.Add(-clockAllowance))
	group.Delivered(DeliveredBus, 2, created, time.Time{}, committed.Add(700*time.Millisecond))
	group.Delivered(DeliveredBus, 3, created, time.Time{}, committed.Add(500*time.Millisecond))
	var reported []GroupTimes
	if !group.Then(func(times GroupTimes) {
		delivery.Listening()
		reported = append(reported, times)
	}) {
		t.Fatal("the group is not to be reported")
	}
	delivery.Heard(commitNotice(committed, 3, created))
	delivery.reportFinished()
	if len(reported) != 0 {
		t.Fatalf("the group was reported as %+v before event 2's commit time came", reported)
	}
	delivery.Heard(commitNotice(committed, 2, created))
	if len(reported) != 0 {
		t.Fatal("the group was reported by the listener that heard its last commit time")
	}
	delivery.reportFinished()
	delivery.reportFinished()
	if want := []GroupTimes{{Timed: 3, TimedIDs: []int64{1, 3, 2}, Slowest: 700 * time.Millisecond, SlowestID: 2}}; !reflect.DeepEqual(reported, want) {
		t.Errorf("the group was reported as %+v, want %+v", reported, want)
	}
	if all := delivered(t, registry, DeliveredBus, "+Inf"); all != 3 {
		t.Errorf("%g deliveries are observed, want each of the group's 3 once", all)
	}
	if fast := delivered(t, registry, DeliveredBus, "0.005"); fast != 1 {
		t.Errorf("%g deliveries are within 5 ms, want the one within the clock allowance", fast)
	}
}

func TestAGroupNamesTheEventsItHasNoTimeFor(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	registry := metrics.New()
	delivery := NewLiveDelivery(registry, fake)
	delivery.Listening()
	began := fake.Now()
	group := delivery.Group()
	for id, created := range map[int64]time.Time{1: began, 4: began, 5: began} {
		group.Delivered(DeliveredBus, id, created, time.Time{}, began.Add(200*time.Millisecond))
	}
	group.Delivered(DeliveredBus, 2, began, time.Time{}, began.Add(9*time.Second))
	group.Delivered(DeliveredBus, 3, began.Add(-8*time.Second), time.Time{}, began.Add(time.Second))
	delivery.Heard(commitNotice(began, 1, began))
	delivery.Heard(commitNotice(began.Add(time.Second), 4, began))
	delivery.Heard(commitNotice(began.Add(500*time.Millisecond), 5, began))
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
	want := []GroupTimes{{Timed: 1, TimedIDs: []int64{1}, Slowest: 200 * time.Millisecond, SlowestID: 1, Unstamped: []int64{2, 3}, BeforeCommit: []int64{4, 5}, BeforeCommitGap: 800 * time.Millisecond}}
	if !reflect.DeepEqual(reported, want) {
		t.Errorf("the group was reported as %+v, want %+v", reported, want)
	}
	if got := deliverySample(t, registry, LiveDeliveryBeforeStartMetric+`{path="bus"}`); got != 1 {
		t.Errorf("%g deliveries are timed from created_at in the histogram, want event 3's", got)
	}
}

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
	broker.Publish(model.Event{ID: 1, Type: "issue.created", CreatedAt: committed})
	first, second := delivery.Group(), delivery.Group()
	first.Delivered(DeliveredBus, 1, committed, time.Time{}, committed.Add(40*time.Millisecond))
	second.Delivered(DeliveredBus, 2, committed, time.Time{}, committed.Add(50*time.Millisecond))
	first.Then(report)
	second.Then(report)
	next := committed.Add(stampSendEvery)
	fake.AwaitArmedAt(t, "the first send", next)
	fake.Set(next)
	if got, want := testwait.Receive(t, "the finished group's report", reports), (GroupTimes{Timed: 1, TimedIDs: []int64{1}, Slowest: 40 * time.Millisecond, SlowestID: 1}); !reflect.DeepEqual(got, want) {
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
	var want [][3]int64
	for _, id := range order {
		committed = append(committed, model.Event{ID: id, Type: "issue.created", CreatedAt: began})
		want = append(want, [3]int64{began.Add(time.Second).UnixMicro(), id, began.UnixMicro()})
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
