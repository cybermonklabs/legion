package events

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
)

// newestEvent stands in for the database HearFrom reads the newest committed event on.
type newestEvent int64

func (n newestEvent) QueryRow(context.Context, string, ...any) pgx.Row { return n }

func (n newestEvent) Scan(dest ...any) error {
	*dest[0].(*int64) = int64(n)
	return nil
}

// beforeStartOf reads path's count of LiveDeliveryBeforeStartMetric off registry's exposition text,
// failing when the series is absent.
func beforeStartOf(t *testing.T, registry *metrics.Registry, path DeliveryPath) int64 {
	t.Helper()
	prefix := LiveDeliveryBeforeStartMetric + `{path="` + string(path) + `"} `
	for line := range strings.SplitSeq(string(registry.Text(LiveDeliveryBeforeStartMetric)), "\n") {
		if value, ok := strings.CutPrefix(line, prefix); ok {
			n, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				t.Fatalf("the line %q: %v", line, err)
			}
			return n
		}
	}
	t.Fatalf("no %s series for path %s", LiveDeliveryBeforeStartMetric, path)
	return 0
}

// A delivery of an event at or below the newest one committed once the stamp listener first
// listened, whose stamp never comes, is observed in its path's histogram from its event's
// created_at, not in +Inf and not dropped, and counted in LiveDeliveryBeforeStartMetric. A stamp
// that does come still times its delivery from the commit; an event above the newest, or one given
// no created_at, is still observed in +Inf and counted unstamped; and a second HearFrom changes
// nothing.
func TestADeliveryOfAnEventCommittedBeforeTheListenerIsTimedFromItsCreatedAt(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 1, 4, 0, 0, 0, time.UTC)
	fake := clocktest.New(at)
	registry := metrics.New()
	d := NewLiveDelivery(registry, fake)
	for _, path := range DeliveryPaths {
		if n := beforeStartOf(t, registry, path); n != 0 {
			t.Fatalf("a new process counts %d deliveries before its start on %s, want the series at 0", n, path)
		}
	}
	if err := d.HearFrom(context.Background(), newestEvent(100)); err != nil {
		t.Fatal(err)
	}

	d.Delivered(DeliveredBus, 90, at.Add(-3*time.Second), at)
	d.Delivered(DeliveredSocket, 100, at.Add(-500*time.Millisecond), at)
	d.Delivered(DeliveredSocket, 95, at.Add(-10*time.Second), at)
	d.Heard(store.CommitsChannel, fmt.Sprintf("%d:95", at.Add(-100*time.Millisecond).UnixMicro()))
	d.Delivered(DeliveredBus, 101, at.Add(-time.Second), at)
	d.Delivered(DeliveredBus, 80, time.Time{}, at)
	fake.Advance(StampWait)

	bus := deliverySeriesOf(t, registry, DeliveredBus)
	if bus.count != 3 || bus.buckets["2.5"] != 0 || bus.buckets["3"] != 1 || bus.buckets["60"] != 1 || bus.buckets["+Inf"] != 3 ||
		math.Abs(bus.sum-(3+2*unstampedSeconds)) > 1e-9 {
		t.Errorf("the bus path holds %+v, want event 90 at 3 s from its created_at and events 101 and 80 in +Inf", bus)
	}
	socket := deliverySeriesOf(t, registry, DeliveredSocket)
	if socket.count != 2 || socket.buckets["0.1"] != 1 || socket.buckets["0.5"] != 2 || socket.buckets["+Inf"] != 2 || math.Abs(socket.sum-0.6) > 1e-9 {
		t.Errorf("the socket path holds %+v, want event 95 at 0.1 s from its stamp and event 100 at 0.5 s from its created_at", socket)
	}
	if b, s := beforeStartOf(t, registry, DeliveredBus), beforeStartOf(t, registry, DeliveredSocket); b != 1 || s != 1 {
		t.Errorf("%s counts %d on the bus and %d on the socket, want 1 and 1", LiveDeliveryBeforeStartMetric, b, s)
	}
	if n := d.Unstamped(); n != 2 {
		t.Errorf("Unstamped = %d, want 2: events 101 and 80", n)
	}

	if err := d.HearFrom(context.Background(), newestEvent(200)); err != nil {
		t.Fatal(err)
	}
	d.Delivered(DeliveredBus, 150, fake.Now().Add(-time.Second), fake.Now())
	fake.Advance(StampWait)
	if bus := deliverySeriesOf(t, registry, DeliveredBus); bus.buckets["+Inf"] != 4 || bus.buckets["60"] != 1 || beforeStartOf(t, registry, DeliveredBus) != 1 {
		t.Errorf("after a second HearFrom of 200, event 150: the bus path holds %+v, want it in +Inf, as the first read of 100 stands", bus)
	}
}

// HearFrom reads the newest committed event's id.
func TestHearFromReadsTheNewestCommittedEvent(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	appended := commitEvents(t, database, NewBroker(), priorityUpdated("first"), priorityUpdated("newest"))
	d := NewLiveDelivery(metrics.New(), clocktest.New(time.Date(2026, 12, 1, 4, 0, 0, 0, time.UTC)))
	if err := d.HearFrom(context.Background(), database.Pool); err != nil {
		t.Fatal(err)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.hearing || d.hearsFrom != appended[1].ID {
		t.Fatalf("HearFrom read %d (set %t), want the newest committed event, %d", d.hearsFrom, d.hearing, appended[1].ID)
	}
}
