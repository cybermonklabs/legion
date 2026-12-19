package events

import (
	"context"
	"log/slog"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/metrics"
)

// LiveDeliveryMetric is the histogram of the time from an event's commit to its delivery, by
// path: DeliveredSocket, a fresh frame of the event written to a live socket, and DeliveredBus,
// the event's publish acknowledged by Envoy's bus.
const LiveDeliveryMetric = "envoy_dispatch_live_delivery_seconds"

// DeliveryPath is where LiveDeliveryMetric observes a delivery.
type DeliveryPath string

const (
	// DeliveredSocket is a fresh frame of an event written to a live socket, a replayed or
	// caught-up frame never.
	DeliveredSocket DeliveryPath = "socket"
	// DeliveredBus is an event whose publish Envoy's bus acknowledged, once, after its retries.
	DeliveredBus DeliveryPath = "bus"
)

const (
	// stampKeep and stampKeepEvents bound the commit times a process keeps: an hour of them, or
	// the newest 262,144, whichever is fewer. A frame comes long before either.
	stampKeep       = time.Hour
	stampKeepEvents = 1 << 18
	// StampWait is how long a delivery waits for its event's commit time: one whose time has not
	// come by then is observed in the top bucket (unstampedSeconds), so a commit time that never
	// arrives can fail the live line and never pass it.
	StampWait = 60 * time.Second
	// stampPayloadBytes bounds one notification on store.CommitsChannel, below Postgres's 8,000.
	stampPayloadBytes = 7000
	// unstampedLogEvery is how often, at most, the unstamped total is logged.
	unstampedLogEvery = time.Second
	// stampSendRetry is how long the sender waits before it sends again stamps whose send failed.
	stampSendRetry = time.Second
)

// UnstampedMessage is the line that gives the running total of deliveries observed in the top
// bucket for want of their commit time, as total.
const UnstampedMessage = "dispatch: live delivery unstamped"

// unstampedSeconds is what a delivery whose commit time never came is observed as: the least value
// past the histogram's last bound, 60 s, so it lands in +Inf and keeps the sum finite.
var unstampedSeconds = math.Nextafter(StampWait.Seconds(), math.Inf(1))

// LiveDelivery times every live delivery this process makes, from the commit time of its event,
// which the committing process stamps (Broker.Committed, with the moment its commit returned) and
// sends to every process on store.CommitsChannel (SendCommits), so an event committed on one
// process is timed on each process that frames or publishes it, on the framing process's clock
// less the committing process's: the pods' clocks are assumed to agree. A delivery made before its
// stamp arrives waits for it, by event id, so a late notification changes nothing; one whose stamp
// has not come within StampWait is observed in the top bucket and counted in the UnstampedMessage
// line, written within a second of each change and at most once a second. It keeps each stamp an
// hour from its arrival, or the newest stampKeepEvents of them.
//
// Every method of a nil *LiveDelivery does nothing, so a Broker built without one times nothing.
type LiveDelivery struct {
	clock          clock.Clock
	socket, bus    *metrics.HistogramSeries
	mu             sync.Mutex
	stamps         map[int64]time.Time
	kept           []keptStamp
	keptFrom       int
	waiting        map[int64][]*waitingDelivery
	order          []*waitingDelivery
	orderFrom      int
	expiry         clock.Timer
	resolved       chan struct{}
	unstamped      int64
	logged         int64
	loggedAt       time.Time
	logArmed       bool
	outgoing       []commitStamp
	outgoingSignal chan struct{}
	// logger writes the UnstampedMessage line: the process's default logger, or a test's own.
	logger func() *slog.Logger
}

// keptStamp is one kept commit time, in the order it arrived, so the oldest is dropped first.
type keptStamp struct {
	id      int64
	arrived time.Time
}

// waitingDelivery is a delivery made before its event's commit time arrived, and the series it is
// observed on once it does.
type waitingDelivery struct {
	id     int64
	series *metrics.HistogramSeries
	at     time.Time
	done   bool
}

// commitStamp is one commit of this process, its events and when its Commit returned.
type commitStamp struct {
	at  time.Time
	ids []int64
}

// NewLiveDelivery registers LiveDeliveryMetric on registry, with metrics.LimitBuckets, and answers
// the process's timer of live deliveries on c, nil being clock.Real().
func NewLiveDelivery(registry *metrics.Registry, c clock.Clock) *LiveDelivery {
	if c == nil {
		c = clock.Real()
	}
	histogram := registry.NewHistogram(LiveDeliveryMetric,
		"The time from an event's commit, on the process that committed it, to its delivery: a fresh frame of it written to a live socket (path socket), or its publish acknowledged by Envoy's bus (path bus). A delivery whose commit time did not arrive within 60 s is in the +Inf bucket.",
		metrics.LimitBuckets)
	return &LiveDelivery{
		clock:          c,
		socket:         histogram.Series([2]string{"path", string(DeliveredSocket)}),
		bus:            histogram.Series([2]string{"path", string(DeliveredBus)}),
		stamps:         map[int64]time.Time{},
		waiting:        map[int64][]*waitingDelivery{},
		resolved:       make(chan struct{}),
		outgoingSignal: make(chan struct{}, 1),
		logger:         slog.Default,
	}
}

// Now is the delivery clock's moment: when a caller that observes later (Delivered) took its
// delivery.
func (d *LiveDelivery) Now() time.Time {
	if d == nil {
		return time.Time{}
	}
	return d.clock.Now()
}

// committed stamps ids, the events of one write this process committed, with at, the moment its
// commit returned, and queues the stamp for every other process (SendCommits).
func (d *LiveDelivery) committed(at time.Time, ids []int64) {
	if d == nil || len(ids) == 0 {
		return
	}
	now := d.clock.Now()
	d.mu.Lock()
	for _, id := range ids {
		d.stampLocked(id, at, now)
	}
	d.outgoing = append(d.outgoing, commitStamp{at: at, ids: ids})
	d.mu.Unlock()
	select {
	case d.outgoingSignal <- struct{}{}:
	default:
	}
}

// Delivered observes the delivery of event id on path, made at at: from the event's commit when
// its stamp is here, or once the stamp comes, or in the top bucket when none comes within
// StampWait.
func (d *LiveDelivery) Delivered(path DeliveryPath, id int64, at time.Time) {
	if d == nil {
		return
	}
	d.DeliveredOn(d.series(path), id, at)
}

// DeliveredOn observes the delivery of event id, made at at, on series, a series of another
// histogram of the time from an event's commit, by Delivered's rule: from the event's commit when
// its stamp is here, once the stamp comes, or as unstampedSeconds, counted in the UnstampedMessage
// line, when none comes within StampWait. series's histogram has LimitBuckets' last bound, so that
// last case lands in its +Inf bucket alone, as it does in LiveDeliveryMetric.
func (d *LiveDelivery) DeliveredOn(series *metrics.HistogramSeries, id int64, at time.Time) {
	if d == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if commit, ok := d.stamps[id]; ok {
		observeFrom(series, at.Sub(commit))
		return
	}
	waiting := &waitingDelivery{id: id, series: series, at: at}
	d.waiting[id] = append(d.waiting[id], waiting)
	d.order = append(d.order, waiting)
	if d.expiry == nil {
		d.expiry = d.clock.AfterFunc(at.Add(StampWait).Sub(d.clock.Now()), d.expire)
	}
}

// series is the histogram series path's deliveries are observed on.
func (d *LiveDelivery) series(path DeliveryPath) *metrics.HistogramSeries {
	if path == DeliveredBus {
		return d.bus
	}
	return d.socket
}

// observeFrom observes on series one delivery that took took, a negative time (the two clocks a
// step apart) as none.
func observeFrom(series *metrics.HistogramSeries, took time.Duration) {
	series.Observe(max(took, 0).Seconds())
}

// stampLocked keeps commit as id's commit time, arrived at arrived, unless one is kept already,
// and observes every delivery that waited for it.
func (d *LiveDelivery) stampLocked(id int64, commit, arrived time.Time) {
	if _, ok := d.stamps[id]; ok {
		return
	}
	d.stamps[id] = commit
	d.kept = append(d.kept, keptStamp{id: id, arrived: arrived})
	for len(d.kept)-d.keptFrom > stampKeepEvents || arrived.Sub(d.kept[d.keptFrom].arrived) > stampKeep {
		delete(d.stamps, d.kept[d.keptFrom].id)
		d.keptFrom++
	}
	if d.keptFrom > len(d.kept)/2 {
		d.kept = append(d.kept[:0], d.kept[d.keptFrom:]...)
		d.keptFrom = 0
	}
	waited := d.waiting[id]
	if len(waited) == 0 {
		return
	}
	delete(d.waiting, id)
	for _, delivery := range waited {
		delivery.done = true
		observeFrom(delivery.series, delivery.at.Sub(commit))
	}
	close(d.resolved)
	d.resolved = make(chan struct{})
}

// expire observes in the top bucket every delivery that has waited StampWait for its stamp, and
// arms the expiry of the next.
func (d *LiveDelivery) expire() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.expiry = nil
	now := d.clock.Now()
	for d.orderFrom < len(d.order) {
		next := d.order[d.orderFrom]
		if !next.done && now.Sub(next.at) < StampWait {
			d.expiry = d.clock.AfterFunc(next.at.Add(StampWait).Sub(now), d.expire)
			break
		}
		d.orderFrom++
		d.giveUpLocked(next)
	}
	d.compactOrderLocked()
}

// giveUpLocked observes delivery in the top bucket, unless its stamp came, and counts it.
func (d *LiveDelivery) giveUpLocked(delivery *waitingDelivery) {
	if delivery.done {
		return
	}
	delivery.done = true
	remaining := d.waiting[delivery.id][:0]
	for _, other := range d.waiting[delivery.id] {
		if other != delivery {
			remaining = append(remaining, other)
		}
	}
	if len(remaining) == 0 {
		delete(d.waiting, delivery.id)
	} else {
		d.waiting[delivery.id] = remaining
	}
	delivery.series.Observe(unstampedSeconds)
	d.unstamped++
	d.logUnstampedLocked()
}

func (d *LiveDelivery) compactOrderLocked() {
	if d.orderFrom == len(d.order) {
		d.order, d.orderFrom = d.order[:0], 0
	} else if d.orderFrom > len(d.order)/2 {
		d.order = append(d.order[:0], d.order[d.orderFrom:]...)
		d.orderFrom = 0
	}
}

// logUnstampedLocked writes the unstamped total now, or once a second has passed since the last
// line, whichever is later.
func (d *LiveDelivery) logUnstampedLocked() {
	if d.logArmed {
		return
	}
	wait := d.loggedAt.Add(unstampedLogEvery).Sub(d.clock.Now())
	if d.loggedAt.IsZero() || wait <= 0 {
		d.writeUnstampedLocked()
		return
	}
	d.logArmed = true
	d.clock.AfterFunc(wait, func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		d.logArmed = false
		d.writeUnstampedLocked()
	})
}

func (d *LiveDelivery) writeUnstampedLocked() {
	if d.unstamped == d.logged && !d.loggedAt.IsZero() {
		return
	}
	d.logged, d.loggedAt = d.unstamped, d.clock.Now()
	d.logger().Info(UnstampedMessage, "total", d.unstamped)
}

// Unstamped is how many deliveries have been observed in the top bucket for want of their stamp.
func (d *LiveDelivery) Unstamped() int64 {
	if d == nil {
		return 0
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.unstamped
}

// Waiting is how many deliveries wait for their stamp now.
func (d *LiveDelivery) Waiting() int {
	if d == nil {
		return 0
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	waiting := 0
	for _, deliveries := range d.waiting {
		waiting += len(deliveries)
	}
	return waiting
}

// AwaitStamps waits, for at most within on the delivery's clock, until no delivery waits for its
// stamp, and reports whether none does. The shutdown's final lines wait so for the stamps its
// last frames still need.
func (d *LiveDelivery) AwaitStamps(within time.Duration) bool {
	if d == nil {
		return true
	}
	timer := d.clock.NewTimer(within)
	defer timer.Stop()
	for {
		d.mu.Lock()
		waiting, resolved := len(d.waiting), d.resolved
		d.mu.Unlock()
		if waiting == 0 {
			return true
		}
		select {
		case <-resolved:
		case <-timer.C():
			return false
		}
	}
}

// GiveUpWaiting observes in the top bucket every delivery still waiting for its stamp, counts each,
// and writes the unstamped total at once when it moved: what the shutdown's final lines hold of a
// frame whose stamp never came.
func (d *LiveDelivery) GiveUpWaiting() {
	if d == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	before := d.unstamped
	for ; d.orderFrom < len(d.order); d.orderFrom++ {
		d.giveUpLocked(d.order[d.orderFrom])
	}
	d.compactOrderLocked()
	if d.expiry != nil {
		d.expiry.Stop()
		d.expiry = nil
	}
	if d.unstamped != before {
		d.writeUnstampedLocked()
	}
}

// Heard keeps the stamps one notification on store.CommitsChannel carries (encodeStamps), from any
// process, this one's own included: the OnNotify of the process's stamp listener, which
// cmd/dispatch holds on store.CommitsChannel from its start until its final metrics lines, past the
// shutdown's wait for the live sockets, so a frame written then still finds its stamp.
func (d *LiveDelivery) Heard(_, payload string) {
	if d == nil {
		return
	}
	now := d.clock.Now()
	d.mu.Lock()
	defer d.mu.Unlock()
	for group := range strings.SplitSeq(payload, ";") {
		micros, ids, ok := strings.Cut(group, ":")
		if !ok {
			continue
		}
		at, err := strconv.ParseInt(micros, 10, 64)
		if err != nil {
			continue
		}
		commit := time.UnixMicro(at)
		for text := range strings.SplitSeq(ids, ",") {
			if id, err := strconv.ParseInt(text, 10, 64); err == nil {
				d.stampLocked(id, commit, now)
			}
		}
	}
}

// SendCommits sends every stamp this process makes (Broker.Committed) to every process, its own
// included, with exec, which runs store.NotifyCommits with the payloads (encodeStamps): one statement
// for every stamp queued since the last, so a burst of commits costs one statement, and an idle
// process sends none. A send that fails is logged and made again a second later. Once ctx ends it
// sends what is still queued, once, and returns.
func (d *LiveDelivery) SendCommits(ctx context.Context, exec func(ctx context.Context, payloads []string) error) {
	if d == nil {
		return
	}
	failing := false
	for {
		select {
		case <-ctx.Done():
			d.sendQueued(context.WithoutCancel(ctx), exec, true)
			return
		case <-d.outgoingSignal:
		}
		if d.sendQueued(ctx, exec, !failing) {
			failing = false
			continue
		}
		failing = true
		select {
		case <-ctx.Done():
			d.sendQueued(context.WithoutCancel(ctx), exec, true)
			return
		case <-time.After(stampSendRetry):
			select {
			case d.outgoingSignal <- struct{}{}:
			default:
			}
		}
	}
}

// sendQueued sends every queued stamp and reports whether it did; a failed send puts them back,
// ahead of what was queued meanwhile, and logs the failure when log is set.
func (d *LiveDelivery) sendQueued(ctx context.Context, exec func(ctx context.Context, payloads []string) error, log bool) bool {
	d.mu.Lock()
	queued := d.outgoing
	d.outgoing = nil
	d.mu.Unlock()
	if len(queued) == 0 {
		return true
	}
	bounded, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := exec(bounded, encodeStamps(queued)); err != nil {
		if log {
			slog.Warn("dispatch: live delivery could not send its commit stamps; retrying", "commits", len(queued), "error", err)
		}
		d.mu.Lock()
		d.outgoing = append(queued, d.outgoing...)
		d.mu.Unlock()
		return false
	}
	return true
}

// encodeStamps writes stamps as store.CommitsChannel payloads of at most stampPayloadBytes each: groups
// `<commit time in Unix microseconds>:<id>,<id>…` joined by `;`, one commit's ids split over
// several groups where a payload fills.
func encodeStamps(stamps []commitStamp) []string {
	var payloads []string
	var payload strings.Builder
	for _, stamp := range stamps {
		prefix := strconv.FormatInt(stamp.at.UnixMicro(), 10) + ":"
		open := false
		for _, id := range stamp.ids {
			text := strconv.FormatInt(id, 10)
			need := len(text) + 1
			if !open {
				need += len(prefix)
			}
			if payload.Len()+need > stampPayloadBytes {
				payloads = append(payloads, payload.String())
				payload.Reset()
				open = false
			}
			switch {
			case !open && payload.Len() > 0:
				payload.WriteByte(';')
				fallthrough
			case !open:
				payload.WriteString(prefix)
				open = true
			default:
				payload.WriteByte(',')
			}
			payload.WriteString(text)
		}
	}
	if payload.Len() > 0 {
		payloads = append(payloads, payload.String())
	}
	return payloads
}
