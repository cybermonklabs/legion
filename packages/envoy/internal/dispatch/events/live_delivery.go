package events

import (
	"container/heap"
	"context"
	"log/slog"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

// LiveDeliveryMetric is the histogram of the time from an event's commit to its delivery, by
// path: DeliveredSocket, a fresh frame of the event written to a live socket, and DeliveredBus,
// the event's publish acknowledged by Envoy's bus.
const LiveDeliveryMetric = "envoy_dispatch_live_delivery_seconds"

// LiveDeliveryBeforeStartMetric counts, by path, the deliveries LiveDeliveryMetric observes from
// their event's created_at rather than its commit time: of an event committed before this
// process's stamp listener first listened (HearFrom), whose stamp was sent before the process could
// hear it and has not come within StampWait. Each is also in LiveDeliveryMetric; this count is a
// diagnostic beside it.
const LiveDeliveryBeforeStartMetric = "envoy_dispatch_live_delivery_before_start_total"

// DeliveryPath is where LiveDeliveryMetric observes a delivery.
type DeliveryPath string

const (
	// DeliveredSocket is a fresh frame of an event written to a live socket, a replayed or
	// caught-up frame never.
	DeliveredSocket DeliveryPath = "socket"
	// DeliveredBus is an event whose publish Envoy's bus acknowledged, once, after its retries.
	DeliveredBus DeliveryPath = "bus"
)

// DeliveryPaths is every path LiveDeliveryMetric observes a delivery on, each its own series.
var DeliveryPaths = []DeliveryPath{DeliveredSocket, DeliveredBus}

const (
	stampKeep       = time.Hour
	stampKeepEvents = 1 << 18
	// StampWait is how long a delivery waits for its event's commit time: one whose time has not
	// come by then is observed in the top bucket (unstampedSeconds), so a commit time that never
	// arrives can fail the live line and never pass it.
	StampWait         = 60 * time.Second
	stampPayloadBytes = 7000
	unstampedLogEvery = time.Second
	stampSendRetry    = time.Second
	stampSendTimeout  = 5 * time.Second
)

// UnstampedMessage is the line that gives the running total of deliveries observed in the top
// bucket for want of their commit time, as total.
const UnstampedMessage = "dispatch: live delivery unstamped"

var unstampedSeconds = math.Nextafter(StampWait.Seconds(), math.Inf(1))

const newestEventSQL = `select coalesce(max(id), 0) from public.events`

// LiveDelivery times every live delivery this process makes, from the commit time of its event,
// which the committing process stamps as the event's COMMIT is answered (stampCommit) and sends to
// every process on store.CommitsChannel, so an event committed on one process is timed on
// each process that frames or publishes it, on the framing process's clock less the committing
// process's clock: the pods' clocks are assumed to agree. A delivery made before its stamp arrives waits
// for it, by event id, so a late notification changes nothing. One whose stamp has not come within
// StampWait is observed from its event's created_at when its event was committed before the
// process's stamp listener first listened (HearFrom) and the caller gave a created_at, and counted
// in LiveDeliveryBeforeStartMetric: the event row's created_at is the database's now(), the start
// of its transaction, so the time is high by the transaction's length and read on the database's
// clock, which the pods' clocks are assumed to agree with. Any other is observed in the top
// bucket and counted in the UnstampedMessage line, written within a second of each change and at
// most once a second. It keeps each stamp an hour, or the newest stampKeepEvents of them.
//
// Every method of a nil *LiveDelivery does nothing, so a Broker built without one times nothing.
type LiveDelivery struct {
	clock          clock.Clock
	paths          map[DeliveryPath]*metrics.HistogramSeries
	beforeStart    *metrics.Counter
	mu             sync.Mutex
	stamps         map[int64]keptStamp
	kept           []int64
	keptFrom       int
	waiting        map[int64][]*waitingDelivery
	order          waitingDeliveries
	expiry         clock.Timer
	expiryAt       time.Time
	resolved       chan struct{}
	unstamped      int64
	hearsFrom      int64
	hearing        bool
	logged         int64
	loggedAt       time.Time
	logArmed       bool
	outgoing       []commitStamp
	outgoingSignal chan struct{}
	logger         func() *slog.Logger
}

type keptStamp struct {
	commit  time.Time
	arrived time.Time
}

type waitingDelivery struct {
	id      int64
	path    DeliveryPath
	series  *metrics.HistogramSeries
	created time.Time
	at      time.Time
	done    bool
}

type waitingDeliveries []*waitingDelivery

func (q waitingDeliveries) Len() int { return len(q) }

func (q waitingDeliveries) Less(i, j int) bool { return q[i].at.Before(q[j].at) }

func (q waitingDeliveries) Swap(i, j int) { q[i], q[j] = q[j], q[i] }

func (q *waitingDeliveries) Push(delivery any) {
	*q = append(*q, delivery.(*waitingDelivery))
}

func (q *waitingDeliveries) Pop() any {
	last := len(*q) - 1
	delivery := (*q)[last]
	(*q)[last] = nil
	*q = (*q)[:last]
	return delivery
}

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
		"The time from an event's commit, on the process that committed it, to its delivery: a fresh frame of it written to a live socket (path socket), or its publish acknowledged by Envoy's bus (path bus). A delivery whose commit time did not arrive within 60 s is in the +Inf bucket, unless its event was committed before this process's commit-time listener first listened: that one is timed from the event's created_at, no later than its commit, and counted in "+LiveDeliveryBeforeStartMetric+".",
		metrics.LimitBuckets)
	beforeStart := registry.NewCounter(LiveDeliveryBeforeStartMetric,
		"Deliveries, by path, of events committed before this process's commit-time listener first listened, whose commit time did not arrive within 60 s: each is in "+LiveDeliveryMetric+", timed from the event's created_at.")
	for _, path := range DeliveryPaths {
		beforeStart.Declare([2]string{"path", string(path)})
	}
	return &LiveDelivery{
		clock:          c,
		paths:          pathSeries(histogram),
		beforeStart:    beforeStart,
		stamps:         map[int64]keptStamp{},
		waiting:        map[int64][]*waitingDelivery{},
		resolved:       make(chan struct{}),
		outgoingSignal: make(chan struct{}, 1),
		logger:         slog.Default,
	}
}

type rowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// HearFrom reads on db the newest committed event, once the process's stamp listener's first
// LISTEN has been answered: cmd/dispatch calls it from the listener's OnConnected. Every event
// committed before that LISTEN is at or below it, so a delivery of an id at or below it whose stamp
// has not come within StampWait was most likely stamped before the process could hear it, and is
// timed from its event's created_at (giveUpLocked). Only the first read that succeeds counts: a
// stamp lost while the listener later had no connection stays unstamped.
func (d *LiveDelivery) HearFrom(ctx context.Context, db rowQuerier) error {
	if d == nil {
		return nil
	}
	d.mu.Lock()
	hearing := d.hearing
	d.mu.Unlock()
	if hearing {
		return nil
	}
	var newest int64
	if err := db.QueryRow(ctx, newestEventSQL).Scan(&newest); err != nil {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.hearing {
		d.hearsFrom, d.hearing = newest, true
	}
	return nil
}

// Now is the delivery clock's moment: when a caller that observes later (Delivered) took its
// delivery.
func (d *LiveDelivery) Now() time.Time {
	if d == nil {
		return time.Time{}
	}
	return d.clock.Now()
}

var commitStamps = store.NewCommitHook("events: commit stamps", stampCommit)

type appendedEvent struct {
	id       int64
	delivery *LiveDelivery
}

func stampCommit(ctx context.Context, conn *pgx.Conn, appended []appendedEvent) error {
	var unsent []int64
	for len(appended) > 0 {
		delivery := appended[0].delivery
		run := 1
		for run < len(appended) && appended[run].delivery == delivery {
			run++
		}
		if delivery == nil {
			for _, event := range appended[:run] {
				unsent = append(unsent, event.id)
			}
		} else {
			ids := make([]int64, run)
			for index, event := range appended[:run] {
				ids[index] = event.id
			}
			delivery.committed(ids)
		}
		appended = appended[run:]
	}
	if len(unsent) == 0 {
		return nil
	}
	bounded, cancel := context.WithTimeout(ctx, stampSendTimeout)
	defer cancel()
	return store.NotifyCommits(bounded, conn, encodeStamps([]commitStamp{{at: time.Now(), ids: unsent}}))
}

func (d *LiveDelivery) committed(ids []int64) {
	if d == nil || len(ids) == 0 {
		return
	}
	now := d.clock.Now()
	d.mu.Lock()
	for _, id := range ids {
		d.stampLocked(id, now, now)
	}
	d.outgoing = append(d.outgoing, commitStamp{at: now, ids: ids})
	d.mu.Unlock()
	select {
	case d.outgoingSignal <- struct{}{}:
	default:
	}
}

// Delivered observes the delivery of event id, whose created_at is created (zero when the caller
// has none), on path, made at at. A stamp must arrive strictly before at+StampWait to time the
// delivery from its commit, even when this call is made later. A missing or late stamp uses
// giveUpLocked's fallback. It answers the nonnegative time from commit to at and true only when
// a timely stamp is already here; otherwise it answers zero and false.
func (d *LiveDelivery) Delivered(path DeliveryPath, id int64, created, at time.Time) (time.Duration, bool) {
	if d == nil {
		return 0, false
	}
	return d.deliver(d.series(path), path, id, created, at)
}

// DeliveredOn observes a delivery on another histogram, waiting for its commit stamp.
// A stamp arriving at or after at+StampWait is missing, regardless of when this call is made.
// A missing stamp is observed in the +Inf bucket, without a created_at fallback.
func (d *LiveDelivery) DeliveredOn(series *metrics.HistogramSeries, id int64, at time.Time) {
	if d == nil {
		return
	}
	d.deliver(series, "", id, time.Time{}, at)
}

func (d *LiveDelivery) deliver(series *metrics.HistogramSeries, path DeliveryPath, id int64, created, at time.Time) (time.Duration, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if stamp, ok := d.stamps[id]; ok {
		if stamp.arrived.Sub(at) >= StampWait {
			d.observeMissingStampLocked(series, path, id, created, at)
			return 0, false
		}
		took := max(at.Sub(stamp.commit), 0)
		observeFrom(series, took)
		return took, true
	}
	waiting := &waitingDelivery{id: id, path: path, series: series, created: created, at: at}
	d.waiting[id] = append(d.waiting[id], waiting)
	heap.Push(&d.order, waiting)
	deadline := at.Add(StampWait)
	if d.expiryAt.IsZero() || deadline.Before(d.expiryAt) {
		d.expiryAt = deadline
		if d.expiry == nil {
			d.expiry = d.clock.AfterFunc(deadline.Sub(d.clock.Now()), d.expire)
		} else {
			d.expiry.Reset(deadline.Sub(d.clock.Now()))
		}
	}
	return 0, false
}

func (d *LiveDelivery) series(path DeliveryPath) *metrics.HistogramSeries {
	return d.paths[path]
}

func pathSeries(histogram *metrics.Histogram) map[DeliveryPath]*metrics.HistogramSeries {
	out := make(map[DeliveryPath]*metrics.HistogramSeries, len(DeliveryPaths))
	for _, path := range DeliveryPaths {
		out[path] = histogram.Series([2]string{"path", string(path)})
	}
	return out
}

func observeFrom(series *metrics.HistogramSeries, took time.Duration) {
	series.Observe(max(took, 0).Seconds())
}

func (d *LiveDelivery) stampLocked(id int64, commit, arrived time.Time) {
	if _, ok := d.stamps[id]; ok {
		return
	}
	d.stamps[id] = keptStamp{commit: commit, arrived: arrived}
	d.kept = append(d.kept, id)
	for len(d.kept)-d.keptFrom > stampKeepEvents || arrived.Sub(d.stamps[d.kept[d.keptFrom]].arrived) > stampKeep {
		delete(d.stamps, d.kept[d.keptFrom])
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
		if arrived.Sub(delivery.at) >= StampWait {
			d.giveUpLocked(delivery)
			continue
		}
		delivery.done = true
		observeFrom(delivery.series, delivery.at.Sub(commit))
	}
	close(d.resolved)
	d.resolved = make(chan struct{})
}

func (d *LiveDelivery) expire() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.expiryAt = time.Time{}
	now := d.clock.Now()
	for len(d.order) > 0 {
		next := d.order[0]
		if !next.done && now.Sub(next.at) < StampWait {
			d.expiryAt = next.at.Add(StampWait)
			d.expiry.Reset(d.expiryAt.Sub(now))
			return
		}
		heap.Pop(&d.order)
		d.giveUpLocked(next)
	}
	d.expiry.Stop()
}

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
	d.observeMissingStampLocked(delivery.series, delivery.path, delivery.id, delivery.created, delivery.at)
}

func (d *LiveDelivery) observeMissingStampLocked(series *metrics.HistogramSeries, path DeliveryPath, id int64, created, at time.Time) {
	if d.hearing && id <= d.hearsFrom && !created.IsZero() {
		observeFrom(series, at.Sub(created))
		d.beforeStart.Inc([2]string{"path", string(path)})
		return
	}
	series.Observe(unstampedSeconds)
	d.unstamped++
	d.logUnstampedLocked()
}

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

// GiveUpWaiting gives up on every delivery still waiting for its stamp (giveUpLocked), and writes
// the unstamped total at once when it moved: what the shutdown's final lines hold of a frame whose
// stamp never came.
func (d *LiveDelivery) GiveUpWaiting() {
	if d == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	before := d.unstamped
	for _, delivery := range d.order {
		d.giveUpLocked(delivery)
	}
	clear(d.order)
	d.order = d.order[:0]
	if d.expiry != nil {
		d.expiry.Stop()
	}
	d.expiryAt = time.Time{}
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

// SendCommits sends every stamp this process queues (committed) to every process, its own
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

func (d *LiveDelivery) sendQueued(ctx context.Context, exec func(ctx context.Context, payloads []string) error, log bool) bool {
	d.mu.Lock()
	queued := d.outgoing
	d.outgoing = nil
	d.mu.Unlock()
	if len(queued) == 0 {
		return true
	}
	bounded, cancel := context.WithTimeout(ctx, stampSendTimeout)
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
