package events

import (
	"context"
	"encoding/json"
	"log/slog"
	"math"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/metrics"
)

// LiveDeliveryMetric is the histogram of the time from an event's commit to its live delivery, by
// DeliveryPath.
const LiveDeliveryMetric = "envoy_dispatch_live_delivery_seconds"

// LiveDeliveryBeforeStartMetric counts, by path, the deliveries that LiveDeliveryMetric times from
// their event's created_at, because the event is older than this process's first LISTEN for commit
// stamps.
const LiveDeliveryBeforeStartMetric = "envoy_dispatch_live_delivery_before_start_total"

// LiveDeliveryUnstampedMetric counts, by path, the deliveries that LiveDeliveryMetric holds above every
// bucket because their event's commit time did not come.
const LiveDeliveryUnstampedMetric = "envoy_dispatch_live_delivery_unstamped_total"

// LiveDeliveryUntimedMetric counts, by path and UntimedReason, the deliveries that LiveDeliveryMetric
// lacks.
const LiveDeliveryUntimedMetric = "envoy_dispatch_live_delivery_untimed_total"

const abandonedStampsMetric = "envoy_dispatch_live_delivery_commit_stamps_abandoned_total"

// CommitStampsChannel is the Postgres channel on which each process tells every process when the
// events it wrote were committed. The notice that wakes the readers of the event log cannot carry
// that time: Postgres takes its payload before the commit.
const CommitStampsChannel = "dispatch_event_commits"

// DeliveryPath is where LiveDeliveryMetric observes a delivery.
type DeliveryPath string

// DeliveredBus is an event recorded as published, timed to the last answer of Envoy's bus.
const DeliveredBus DeliveryPath = "bus"

// DeliveryPaths is every path of LiveDeliveryMetric.
var DeliveryPaths = []DeliveryPath{DeliveredBus}

// UntimedReason is why LiveDeliveryMetric lacks a delivery.
type UntimedReason string

const (
	// UntimedReplay is a delivery of an event that committed before its reader subscribed. The bus reads
	// every event, so it has none.
	UntimedReplay UntimedReason = "replay"
	// UntimedNoBusAnswer is an event that the outbox recorded as published in a batch that sent nothing of
	// it, that has no acknowledgement time for one of its sends, that has an intent the batch omitted or
	// that settled without a send, or that is an accepted report, whose notice's intent the batch does not
	// read.
	UntimedNoBusAnswer UntimedReason = "no_bus_answer"
	// UntimedBeforeCommit is a delivery earlier than its event's commit time by more than two clocks
	// that agree can differ.
	UntimedBeforeCommit UntimedReason = "before_commit"
)

const (
	stampWait         = 60 * time.Second
	stampSendEvery    = 100 * time.Millisecond
	stampSendRetry    = time.Second
	stampSendTimeout  = 5 * time.Second
	stampsPerNotice   = 140
	liveDeliveryBound = 1 << 18
	clockAllowance    = 10 * time.Millisecond
)

var unstampedSeconds = math.Nextafter(stampWait.Seconds(), math.Inf(1))

const notifyCommitStampsSQL = `select pg_notify('` + CommitStampsChannel + `', stamps) from unnest($1::text[]) as stamps`

// LiveDelivery times this process's live deliveries of events that any process committed. The
// committing process stamps each event with its clock (Broker.Committed) and Run sends the stamps on
// CommitStampsChannel, each with its event's id and created_at, since a reset log reuses ids. So a
// delivery is timed across two processes' clocks, which must agree. A commit also reaches its readers
// before its writer has stamped it. So a delivery up to 10 ms before its event's stamp counts as one
// that took no time, and LiveDeliveryUntimedMetric counts an earlier one.
//
// A delivery waits for its event's stamp. When none comes within a minute, the delivery of an event
// created before the process first listened is timed from created_at, and any other is observed above
// every limit: a lost stamp can fail a limit and never pass one. A process holds at most 262144 unsent
// stamps, as many events, as many waiting deliveries and as many unreported groups.
//
// A nil LiveDelivery times nothing.
type LiveDelivery struct {
	clock       clock.Clock
	seconds     map[DeliveryPath]*metrics.HistogramSeries
	beforeStart *metrics.Counter
	unstamped   *metrics.Counter
	untimed     *metrics.Counter
	abandoned   *metrics.Counter
	bound       int

	mu        sync.Mutex
	listening time.Time
	unsent    [][3]int64
	events    map[eventKey]*timedEvent
	mentioned []eventKey
	waiting   int
	groups    int
	finished  []*DeliveryGroup
}

type eventKey struct{ id, created int64 }

func keyOf(id int64, created time.Time) eventKey {
	return eventKey{id: id, created: created.UnixMicro()}
}

type timedEvent struct {
	mentioned time.Time
	committed time.Time
	waiting   []liveDelivery
}

type liveDelivery struct {
	path                    DeliveryPath
	id                      int64
	created, subscribed, at time.Time
	group                   *DeliveryGroup
}

// NewLiveDelivery registers the live delivery series on registry.
func NewLiveDelivery(registry *metrics.Registry, c clock.Clock) *LiveDelivery {
	histogram := registry.NewHistogram(LiveDeliveryMetric,
		"Time from an event's commit to its live delivery, by path: bus, the last answer of Envoy's bus for an event recorded as published. A delivery whose event's commit time did not come within 60 s is above every bucket, and "+LiveDeliveryUnstampedMetric+" counts it, unless "+LiveDeliveryBeforeStartMetric+" does. "+LiveDeliveryUntimedMetric+" counts the deliveries that are not here.",
		metrics.LimitBuckets)
	d := &LiveDelivery{
		clock:   c,
		seconds: map[DeliveryPath]*metrics.HistogramSeries{},
		beforeStart: registry.NewCounter(LiveDeliveryBeforeStartMetric,
			"Live deliveries, by path, of events older than this process's first LISTEN for commit times, whose commit time did not come: "+LiveDeliveryMetric+" times each from the event's created_at."),
		unstamped: registry.NewCounter(LiveDeliveryUnstampedMetric,
			"Live deliveries, by path, that "+LiveDeliveryMetric+" holds above every bucket because their event's commit time did not come within 60 s: they can have been fast."),
		untimed: registry.NewCounter(LiveDeliveryUntimedMetric,
			"Live deliveries that "+LiveDeliveryMetric+" lacks, by path and reason: no_bus_answer, an event recorded as published with no acknowledged send, an unknown answer time, an intent omitted or settled without a send, or an accepted report whose notice's intent the batch does not read; or before_commit, a delivery more than 10 ms earlier than its event's commit time."),
		abandoned: registry.NewCounter(abandonedStampsMetric,
			"Commit times of events that this process did not send to the others, by reason: backlog_full, too many were unsent, or shutdown, the last send failed. Their deliveries are above every bucket of "+LiveDeliveryMetric+"."),
		bound:  liveDeliveryBound,
		events: map[eventKey]*timedEvent{},
	}
	for _, path := range DeliveryPaths {
		d.seconds[path] = histogram.Series([2]string{"path", string(path)})
		d.beforeStart.Declare([2]string{"path", string(path)})
		d.unstamped.Declare([2]string{"path", string(path)})
		d.untimed.Declare([2]string{"path", string(path)}, [2]string{"reason", string(UntimedBeforeCommit)})
	}
	d.untimed.Declare([2]string{"path", string(DeliveredBus)}, [2]string{"reason", string(UntimedNoBusAnswer)})
	d.abandoned.Declare([2]string{"reason", "backlog_full"})
	d.abandoned.Declare([2]string{"reason", "shutdown"})
	return d
}

func (d *LiveDelivery) committed(at time.Time, committed []model.Event) {
	if d == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, event := range committed {
		if len(d.unsent) == d.bound {
			d.abandoned.Inc([2]string{"reason", "backlog_full"})
			continue
		}
		d.unsent = append(d.unsent, [3]int64{at.UnixMicro(), event.ID, event.CreatedAt.UnixMicro()})
	}
}

// Listening tells d that the process's LISTEN on CommitStampsChannel was answered.
func (d *LiveDelivery) Listening() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.listening.IsZero() {
		d.listening = d.clock.Now()
	}
}

// Heard takes the payload of one notice on CommitStampsChannel, this process's own included.
func (d *LiveDelivery) Heard(payload string) {
	var stamps [][3]int64
	if err := json.Unmarshal([]byte(payload), &stamps); err != nil {
		slog.Warn("dispatch: a notice of commit times is not readable", "error", err)
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, stamp := range stamps {
		event := d.eventLocked(eventKey{id: stamp[1], created: stamp[2]})
		if !event.committed.IsZero() {
			continue
		}
		event.committed = time.UnixMicro(stamp[0])
		for _, delivery := range event.waiting {
			d.stampedLocked(delivery, event.committed)
		}
		d.waiting -= len(event.waiting)
		event.waiting = nil
	}
}

// Delivered observes the delivery at at, on path, of the event id that was created at created. The
// delivery of an event that committed before subscribed is a replay (UntimedReplay). The bus, which
// reads every event, passes zero.
func (d *LiveDelivery) Delivered(path DeliveryPath, id int64, created, subscribed, at time.Time) {
	if d == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.deliveredLocked(liveDelivery{path: path, id: id, created: created, subscribed: subscribed, at: at})
}

func (d *LiveDelivery) deliveredLocked(delivery liveDelivery) {
	event := d.eventLocked(keyOf(delivery.id, delivery.created))
	switch {
	case !event.committed.IsZero():
		d.stampedLocked(delivery, event.committed)
	case d.waiting == d.bound:
		d.giveUpLocked(delivery)
	default:
		event.waiting = append(event.waiting, delivery)
		d.waiting++
	}
}

// Untimed counts a delivery on path that is not observed, for reason.
func (d *LiveDelivery) Untimed(path DeliveryPath, reason UntimedReason) {
	if d == nil {
		return
	}
	d.untimed.Inc([2]string{"path", string(path)}, [2]string{"reason", string(reason)})
}

func (d *LiveDelivery) eventLocked(key eventKey) *timedEvent {
	event := d.events[key]
	if event == nil {
		if len(d.mentioned) == d.bound {
			d.forgetOldestLocked()
		}
		event = &timedEvent{mentioned: d.clock.Now()}
		d.events[key] = event
		d.mentioned = append(d.mentioned, key)
	}
	return event
}

func (d *LiveDelivery) forgetOldestLocked() {
	key := d.mentioned[0]
	event := d.events[key]
	d.mentioned = d.mentioned[1:]
	delete(d.events, key)
	for _, delivery := range event.waiting {
		d.giveUpLocked(delivery)
	}
	d.waiting -= len(event.waiting)
}

func (d *LiveDelivery) stampedLocked(delivery liveDelivery, committed time.Time) {
	group := delivery.group
	if committed.Before(delivery.subscribed) {
		d.Untimed(delivery.path, UntimedReplay)
		if group != nil {
			d.answeredLocked(group)
		}
		return
	}
	gap := delivery.at.Sub(committed)
	took, timed := d.observe(delivery.path, gap)
	if group == nil {
		return
	}
	if timed {
		if group.times.Timed == 0 || took > group.times.Slowest {
			group.times.Slowest, group.times.SlowestID = took, delivery.id
		}
		group.times.Timed++
		group.times.TimedIDs = append(group.times.TimedIDs, delivery.id)
	} else {
		group.times.BeforeCommit = append(group.times.BeforeCommit, delivery.id)
		group.times.BeforeCommitGap = max(group.times.BeforeCommitGap, -gap)
	}
	d.answeredLocked(group)
}

func (d *LiveDelivery) giveUpLocked(delivery liveDelivery) {
	if group := delivery.group; group != nil {
		group.times.Unstamped = append(group.times.Unstamped, delivery.id)
		d.answeredLocked(group)
	}
	if delivery.created.Before(d.listening) {
		d.observe(delivery.path, delivery.at.Sub(delivery.created))
		d.beforeStart.Inc([2]string{"path", string(delivery.path)})
		return
	}
	d.seconds[delivery.path].Observe(unstampedSeconds)
	d.unstamped.Inc([2]string{"path", string(delivery.path)})
}

func (d *LiveDelivery) observe(path DeliveryPath, took time.Duration) (time.Duration, bool) {
	if took < -clockAllowance {
		d.Untimed(path, UntimedBeforeCommit)
		return 0, false
	}
	took = max(took, 0)
	d.seconds[path].Observe(took.Seconds())
	return took, true
}

type execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// Run sends the process's commit stamps on db, gives up on the deliveries whose stamps did not come,
// and reports each group whose deliveries all have their answer (DeliveryGroup.Then), until ctx ends. A
// send in flight ends with ctx.
func (d *LiveDelivery) Run(ctx context.Context, db execer) {
	for wait := stampSendEvery; ; {
		select {
		case <-ctx.Done():
			return
		case <-d.clock.After(wait):
		}
		err := d.send(ctx, db)
		if err != nil && ctx.Err() == nil && wait == stampSendEvery {
			slog.Warn("dispatch: could not send commit times; trying again each second", "error", err)
		}
		wait = stampSendEvery
		if err != nil {
			wait = stampSendRetry
		}
		d.giveUpOverdue()
		d.reportFinished()
	}
}

// SendLast sends the stamps that are unsent, once and within ctx, then gives up on every delivery that
// still waits for a stamp and reports the groups that are left. The caller makes it after Run returned
// and after the process's last commit.
func (d *LiveDelivery) SendLast(ctx context.Context, db execer) {
	err := d.send(ctx, db)
	d.mu.Lock()
	unsent := len(d.unsent)
	for len(d.mentioned) > 0 {
		d.forgetOldestLocked()
	}
	d.mu.Unlock()
	if err != nil {
		d.abandoned.Add(int64(unsent), [2]string{"reason", "shutdown"})
		slog.Warn("dispatch: stopped with commit times unsent", "events", unsent, "error", err)
	}
	d.reportFinished()
}

func (d *LiveDelivery) giveUpOverdue() {
	d.mu.Lock()
	defer d.mu.Unlock()
	overdue := d.clock.Now().Add(-stampWait)
	for len(d.mentioned) > 0 && !d.events[d.mentioned[0]].mentioned.After(overdue) {
		d.forgetOldestLocked()
	}
}

func (d *LiveDelivery) send(ctx context.Context, db execer) error {
	d.mu.Lock()
	stamps := d.unsent
	d.mu.Unlock()
	if len(stamps) == 0 {
		return nil
	}
	var payloads []string
	for from := 0; from < len(stamps); from += stampsPerNotice {
		payload, err := json.Marshal(stamps[from:min(from+stampsPerNotice, len(stamps))])
		if err != nil {
			return err
		}
		payloads = append(payloads, string(payload))
	}
	ctx, cancel := d.clock.WithTimeout(ctx, stampSendTimeout)
	defer cancel()
	if _, err := db.Exec(ctx, notifyCommitStampsSQL, payloads); err != nil {
		return err
	}
	d.mu.Lock()
	d.unsent = d.unsent[len(stamps):]
	d.mu.Unlock()
	return nil
}
