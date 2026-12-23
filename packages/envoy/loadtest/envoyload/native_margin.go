package envoyload

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// raisePartition is the native event of the margin run (README "The native run files").
const raisePartition = "raise_partition"

func init() { RegisterEventMaker(raisePartition, "event", makeRaisePartition) }

// The ladder: the partition it raises, the step from one rung's intended rate to the next, the
// share of its offered copies under which a rung's partition 0 is behind, and the share of its
// intended rate under which a rung is driver-limited. Partition 0 is the one raised because it
// carries the authority writer and the control fence besides its copies.
const (
	marginRaised         uint32 = 0
	marginStep                  = 1.25
	marginBehindShare           = 0.9
	marginLimitedShare          = 0.95
	marginDefaultCeiling        = 29
)

// The stops of a ladder (MarginRecord.Stop).
const (
	marginStopBehind        = "behind"
	marginStopCeiling       = "ceiling"
	marginStopDriverLimited = "driver_limited"
)

// sourceMaker stores sources on a step plan's routed subjects: publish stores one on a subject in
// ENVOY_NOTIFICATIONS and answers its sequence, and reach is the contexts of each partition a
// source on a subject reaches. The full-store burst and the margin ladder both draw from one.
type sourceMaker struct {
	publish  func(ctx context.Context, subject string) (uint64, error)
	reach    func(subject string) map[uint32]int
	subjects []string
}

// sourceRoute is a routed subject and the contexts of each partition a source on it reaches.
type sourceRoute struct {
	subject string
	reach   map[uint32]int
}

// routes is each subject, in the maker's order and as often as it names it, whose source reaches
// a context, and where keep is set, reaches none of a partition keep refuses: the partition filter.
// It reads each subject's reach once.
func (m sourceMaker) routes(keep func(partition uint32) bool) []sourceRoute {
	var routes []sourceRoute
	reaches := map[string]map[uint32]int{}
	for _, subject := range m.subjects {
		reach, read := reaches[subject]
		if !read {
			reach = m.reach(subject)
			reaches[subject] = reach
		}
		if len(reach) == 0 || keep != nil && slices.ContainsFunc(slices.Collect(maps.Keys(reach)), func(p uint32) bool { return !keep(p) }) {
			continue
		}
		routes = append(routes, sourceRoute{subject: subject, reach: reach})
	}
	return routes
}

// nativeReach is the contexts of each of partitions a source on a subject reaches, by the contexts
// e gives a source stored on it now.
func nativeReach(e eligibility, partitions uint32) func(subject string) map[uint32]int {
	return func(subject string) map[uint32]int {
		reach := map[uint32]int{}
		for _, r := range e.EligibleRecipients(StoredMessage{Subject: subject, StreamSeq: math.MaxUint64, StoredAt: time.Now()}).Recipients {
			if sid, _, ok := strings.Cut(r.ID, "/"); ok && r.Kind == RecipientSession {
				reach[native.FanoutPartition(sid, partitions)]++
			}
		}
		return reach
	}
}

// offeredCopies is the copies the publication log messages offered each of partitions from from
// to to: for each message stored in that window, each context e gives it, by its session's
// partition.
func offeredCopies(messages []StoredMessage, e eligibility, partitions uint32, from, to time.Time) map[uint32]uint64 {
	copies := map[uint32]uint64{}
	for _, m := range messages {
		if m.StoredAt.Before(from) || !m.StoredAt.Before(to) {
			continue
		}
		for _, r := range e.EligibleRecipients(m).Recipients {
			if sid, _, ok := strings.Cut(r.ID, "/"); ok && r.Kind == RecipientSession {
				copies[native.FanoutPartition(sid, partitions)]++
			}
		}
	}
	return copies
}

// copyTally is how many copies a partition stored in a window and their stored bytes.
type copyTally struct {
	copies, bytes uint64
}

// mailboxCopies reads, through conn, ENVOY_MAILBOXES' owning account's connection, the copies each
// of partitions stored from from to to: each message of a session mailbox with no marker that the
// stream stored in that window, by its session's partition, with its stored size (storedSize). It
// reads from from on, up to the last sequence the stream held when the read started.
func mailboxCopies(conn *nats.Conn, partitions uint32) func(ctx context.Context, from, to time.Time) (map[uint32]copyTally, error) {
	return func(ctx context.Context, from, to time.Time) (map[uint32]copyTally, error) {
		ctx, cancel := context.WithTimeout(ctx, storedKindsReadBound)
		defer cancel()
		tallies := map[uint32]copyTally{}
		read := StoredKindStore{Stream: native.MailboxStream, Filter: []string{native.SessionMailboxPrefix + ">"}}
		err := readStoredStore(ctx, conn, &read, from, func(subject string, header nats.Header, at time.Time) error {
			if header.Get(native.HeaderMarker) != "" || at.Before(from) || !at.Before(to) {
				return nil
			}
			size, err := storedSize(subject, header)
			if err != nil {
				return err
			}
			sid, _, _ := strings.Cut(strings.TrimPrefix(subject, native.SessionMailboxPrefix), ".")
			p := native.FanoutPartition(sid, partitions)
			tally := tallies[p]
			tally.copies, tally.bytes = tally.copies+1, tally.bytes+size
			tallies[p] = tally
			return nil
		})
		return tallies, err
	}
}

// MarginRung is one rung of the ladder (results-v1.schema.json, margin_rung): its index, which is
// the step of the margin phase that climbed it, so that each per-step measure of that step is the
// rung's; its measured window; its intended rate for partition 0, in copies and in bytes a second;
// the copies and copy bytes a second the publication log offered partition 0 in the window, and the
// copies and stored copy bytes a second partition 0 stored there; the same over every partition,
// undivided; how many sources it added; whether it was driver-limited, offering partition 0 under
// 95% of its intended rate; and whether partition 0 was behind, storing under 90% of the copies it
// was offered. Bytes offered are copies times rung 0's mean stored copy size, since a copy's
// stored size is fan-out's rebuild, not the driver's.
type MarginRung struct {
	Rung                 int       `json:"rung"`
	From                 time.Time `json:"window_from"`
	To                   time.Time `json:"window_to"`
	IntendedCopiesPerS   float64   `json:"intended_copies_per_s"`
	IntendedBytesPerS    float64   `json:"intended_bytes_per_s"`
	OfferedCopiesPerS    float64   `json:"offered_copies_per_s"`
	OfferedBytesPerS     float64   `json:"offered_bytes_per_s"`
	StoredCopiesPerS     float64   `json:"stored_copies_per_s"`
	StoredBytesPerS      float64   `json:"stored_bytes_per_s"`
	AllOfferedCopiesPerS float64   `json:"all_offered_copies_per_s"`
	AllStoredCopiesPerS  float64   `json:"all_stored_copies_per_s"`
	AllStoredBytesPerS   float64   `json:"all_stored_bytes_per_s"`
	AddedSources         int       `json:"added_sources"`
	CappedSources        int       `json:"capped_sources"`
	DriverLimited        bool      `json:"driver_limited"`
	Behind               bool      `json:"behind"`
}

// MarginRecord is the margin record of results.json (results-v1.schema.json, margin_record): the
// margin phase it climbed, the partition it raised, its count of partitions, the step between
// rungs, its last rung's index, each rung's length and measured window, and its drain bound; o, the
// offered per-partition rate, in copies a second, rung 0's offered copies over every partition by
// the count, and in bytes a second, that rate times rung 0's mean stored copy size, which it keeps;
// each rung; the ladder's stop, nil while it climbs; and the drain after its last rung: the last
// source ENVOY_NOTIFICATIONS held when it began, the checkpoints as it ended, whether partition 0's
// passed that source within the drain bound, and how many sources it had not passed then.
type MarginRecord struct {
	Phase         string          `json:"phase"`
	Partition     uint32          `json:"partition"`
	Partitions    uint32          `json:"partitions"`
	Step          float64         `json:"step"`
	Ceiling       int             `json:"ceiling"`
	RungS         float64         `json:"rung_s"`
	WindowS       float64         `json:"window_s"`
	DrainBoundS   float64         `json:"drain_bound_s"`
	OCopiesPerS   *float64        `json:"o_copies_per_s"`
	OBytesPerS    *float64        `json:"o_bytes_per_s"`
	MeanCopyBytes *float64        `json:"mean_copy_bytes"`
	Rungs         []MarginRung    `json:"rungs"`
	Stop          *string         `json:"stop"`
	LastSource    uint64          `json:"last_source"`
	Drain         *FullStoreDrain `json:"drain"`
	DrainFinished bool            `json:"drain_finished"`
	SourcesAbove  uint64          `json:"sources_above_checkpoint"`
}

// marginLadderConfig is one ladder's work on a native cluster, apart from the run that makes it, so a
// test climbs it on a cluster of its own. sources is the step plan's source maker, which the ladder
// draws from with its partition filter; offered is the copies the publication log offered each
// partition in a window (offeredCopies), and stored the copies each stored there (mailboxCopies);
// conn is each stream's owning-account connection. rung is each rung's length, window its measured
// last part, ceiling the last rung's index, and drainBound how long the drain after the last rung
// may take.
type marginLadderConfig struct {
	sources    sourceMaker
	offered    func(from, to time.Time) map[uint32]uint64
	stored     func(ctx context.Context, from, to time.Time) (map[uint32]copyTally, error)
	conn       func(stream string) *nats.Conn
	partitions uint32
	router     bool
	rung       time.Duration
	window     time.Duration
	ceiling    int
	drainBound time.Duration
}

// marginLadder is one raise_partition event's ladder: its record, partition 0's own offered rate in
// rung 0's window, which the added sources bring up to each rung's intended rate, the rung being
// climbed, every added source by its sequence, with its subject, and the subjects whose recipient
// count the plan capped at what partition 0 holds (nativePlan.capped).
type marginLadder struct {
	marginLadderConfig
	record MarginRecord
	base   float64
	next   MarginRung
	added  map[uint64]string
	capped map[string]bool
}

func newMarginLadder(config marginLadderConfig) *marginLadder {
	return &marginLadder{marginLadderConfig: config, added: map[uint64]string{}, record: MarginRecord{
		Partition: marginRaised, Partitions: config.partitions, Step: marginStep, Ceiling: config.ceiling,
		RungS: config.rung.Seconds(), WindowS: config.window.Seconds(), DrainBoundS: config.drainBound.Seconds(), Rungs: []MarginRung{},
	}}
}

// acts is rung k's added sources over a schedule of length, each an act at its offset: none at
// rung 0, the load alone; from rung 1 on, sources on the routes that reach partition 0 alone, taken
// in turn, at the rate in copies a second that brings partition 0's offered copies from its own
// rung-0 rate to o × 1.25^k.
func (l *marginLadder) acts(k int, length time.Duration) ([]ScheduleAct, error) {
	l.next = MarginRung{Rung: k}
	if k == 0 {
		return nil, nil
	}
	if l.record.OCopiesPerS == nil {
		return nil, fmt.Errorf("raise_partition: rung %d climbs before rung 0 set o", k)
	}
	l.next.IntendedCopiesPerS = *l.record.OCopiesPerS * math.Pow(marginStep, float64(k))
	l.next.IntendedBytesPerS = l.next.IntendedCopiesPerS * *l.record.MeanCopyBytes
	rate := l.next.IntendedCopiesPerS - l.base
	if rate <= 0 {
		return nil, nil
	}
	routes := l.routes()
	if len(routes) == 0 {
		return nil, fmt.Errorf("raise_partition: no routed subject of the step reaches partition %d alone", marginRaised)
	}
	var acts []ScheduleAct
	copies := 0
	for i := 0; ; i++ {
		at := time.Duration(float64(copies) / rate * float64(time.Second))
		if at >= length {
			return acts, nil
		}
		route := routes[i%len(routes)]
		acts = append(acts, ScheduleAct{At: at, Run: func(ctx context.Context) error {
			seq, err := l.sources.publish(ctx, route.subject)
			if err != nil {
				return fmt.Errorf("raise_partition: rung %d's source on %s: %w", k, route.subject, err)
			}
			l.added[seq] = route.subject
			l.next.AddedSources++
			if l.capped[route.subject] {
				l.next.CappedSources++
			}
			return nil
		}})
		copies += route.reach[marginRaised]
	}
}

// routes is what the ladder draws its added sources from, in turn: its maker's subjects whose every
// eligible recipient is a session of partition 0.
func (l *marginLadder) routes() []sourceRoute {
	return l.sources.routes(func(p uint32) bool { return p == marginRaised })
}

// end measures rung k over its window from to to and answers whether the ladder climbs on. At rung
// 0 it sets o, once, from the copies the window offered every partition over the count, and in bytes
// with rung 0's mean stored copy size. The ladder stops after the first rung whose partition 0 is
// behind; else after one that is driver-limited, since a later rung cannot offer more; else after
// its ceiling.
func (l *marginLadder) end(ctx context.Context, k int, from, to time.Time) (bool, error) {
	secs := to.Sub(from).Seconds()
	if secs <= 0 {
		return false, fmt.Errorf("raise_partition: rung %d's window from %s to %s is empty", k, from, to)
	}
	offered := l.offered(from, to)
	stored, err := l.stored(ctx, from, to)
	if err != nil {
		return false, fmt.Errorf("raise_partition: rung %d's stored copies: %w", k, err)
	}
	rung := l.next
	rung.Rung, rung.From, rung.To = k, from, to
	var allOffered, allStored, allBytes uint64
	for _, n := range offered {
		allOffered += n
	}
	for _, s := range stored {
		allStored, allBytes = allStored+s.copies, allBytes+s.bytes
	}
	if k == 0 {
		if allOffered == 0 || allStored == 0 {
			return false, fmt.Errorf("raise_partition: rung 0 offered %d copies and stored %d in its window, so it sets no o", allOffered, allStored)
		}
		o := float64(allOffered) / float64(l.partitions) / secs
		mean := float64(allBytes) / float64(allStored)
		l.record.OCopiesPerS, l.record.OBytesPerS, l.record.MeanCopyBytes = &o, new(o*mean), &mean
		l.base = float64(offered[marginRaised]) / secs
		rung.IntendedCopiesPerS, rung.IntendedBytesPerS = o, o*mean
	}
	rung.OfferedCopiesPerS = float64(offered[marginRaised]) / secs
	rung.OfferedBytesPerS = rung.OfferedCopiesPerS * *l.record.MeanCopyBytes
	rung.StoredCopiesPerS = float64(stored[marginRaised].copies) / secs
	rung.StoredBytesPerS = float64(stored[marginRaised].bytes) / secs
	rung.AllOfferedCopiesPerS = float64(allOffered) / secs
	rung.AllStoredCopiesPerS, rung.AllStoredBytesPerS = float64(allStored)/secs, float64(allBytes)/secs
	rung.Behind = float64(stored[marginRaised].copies) < marginBehindShare*float64(offered[marginRaised])
	rung.DriverLimited = k > 0 && rung.OfferedCopiesPerS < marginLimitedShare*rung.IntendedCopiesPerS
	l.record.Rungs = append(l.record.Rungs, rung)
	var stop string
	switch {
	case rung.Behind:
		stop = marginStopBehind
	case rung.DriverLimited:
		stop = marginStopDriverLimited
	case k >= l.ceiling:
		stop = marginStopCeiling
	default:
		return true, nil
	}
	l.record.Stop = &stop
	return false, nil
}

// drain is the settle after the last rung, which adds no more sources: it reads
// ENVOY_NOTIFICATIONS' last source, then the committed checkpoints every fullStoreDrainPoll until
// partition 0's passes it or drainBound has passed. A delivery still without a frame whose source is
// above its partition's checkpoint as the drain ended, or the router's, is owed, not lost
// (FullStoreDrain.owes), so a rung past the owner's limit makes no correctness failure in a rung
// below it.
func (l *marginLadder) drain(ctx context.Context, sleep func(context.Context, time.Duration) error) (FullStoreDrain, error) {
	var info struct {
		State struct {
			LastSeq uint64 `json:"last_seq"`
		} `json:"state"`
	}
	if err := nativeAPI(ctx, l.conn(bus.Stream), "$JS.API.STREAM.INFO."+bus.Stream, nil, &info); err != nil {
		return FullStoreDrain{}, fmt.Errorf("raise_partition: read %s's last source: %w", bus.Stream, err)
	}
	l.record.LastSource = info.State.LastSeq
	deadline := time.Now().Add(l.drainBound)
	for {
		checkpoints, router, err := readCheckpoints(ctx, l.conn, l.partitions, l.router)
		if err != nil {
			return FullStoreDrain{}, fmt.Errorf("raise_partition: the drain's checkpoints: %w", err)
		}
		d := FullStoreDrain{EndedAt: time.Now().UTC(), Finished: checkpoints[marginRaised] >= l.record.LastSource, Checkpoints: checkpoints, Router: router}
		if d.Finished || !d.EndedAt.Before(deadline) {
			l.record.Drain, l.record.DrainFinished = &d, d.Finished
			if !d.Finished {
				l.record.SourcesAbove = l.record.LastSource - checkpoints[marginRaised]
			}
			return d, nil
		}
		if err := sleep(ctx, min(fullStoreDrainPoll, time.Until(deadline))); err != nil {
			return d, err
		}
	}
}

// marginSpec is a raise_partition event's parameters: each rung's length, its measured last part,
// the last rung's index, and the drain bound after the last rung.
type marginSpec struct {
	Rung, Window, DrainBound time.Duration
	Ceiling                  int
}

// marginParams reads a raise_partition event's parameters: rung and window positive durations,
// window no longer than rung, ceiling a count of at most 29 (29 where left out), since rung 29
// already offers about 646 times o, and drain_bound a positive duration.
func marginParams(params map[string]any) (marginSpec, error) {
	var spec marginSpec
	var errs []error
	for key, d := range map[string]*time.Duration{"rung": &spec.Rung, "window": &spec.Window, "drain_bound": &spec.DrainBound} {
		v, err := time.ParseDuration(eventString(params, key))
		if err != nil || v <= 0 {
			errs = append(errs, fmt.Errorf("raise_partition's %s %v is not a positive duration", key, params[key]))
		}
		*d = v
	}
	ceiling, err := eventCount(params, "ceiling", marginDefaultCeiling)
	switch {
	case err != nil:
		errs = append(errs, fmt.Errorf("raise_partition's %w", err))
	case ceiling > marginDefaultCeiling:
		errs = append(errs, fmt.Errorf("raise_partition's ceiling %d is past rung %d", ceiling, marginDefaultCeiling))
	}
	spec.Ceiling = ceiling
	if spec.Window > spec.Rung && spec.Rung > 0 {
		errs = append(errs, fmt.Errorf("raise_partition's window %s is longer than its rung %s", spec.Window, spec.Rung))
	}
	slices.SortFunc(errs, func(a, b error) int { return strings.Compare(a.Error(), b.Error()) })
	return spec, errors.Join(errs...)
}

// makeRaisePartition is raise_partition's maker, a native run's alone (nativeEventContext.raisePartition).
func makeRaisePartition(ctx context.Context, e *EventContext, event ScheduledEvent) (record EventRecord, err error) {
	record = beginEvent(e, event)
	defer func() { record, err = finishEvent(e, record, err) }()
	if e.Native == nil {
		return record, errors.New("raise_partition is a native run's event: it raises one partition of fan-out's")
	}
	return record, e.Native.raisePartition(event)
}

// nativeMargin is a margin phase's ladder on a native run, which its raise_partition event makes at
// the start of the phase's first step, and from which each step of the phase climbs a rung
// (runStep).
type nativeMargin struct {
	ladder *marginLadder
}

// raisePartition is raise_partition on a native run: it makes the phase's ladder, whose sources go
// through publishOffered, which the step's measures time, onto the step plan's routed subjects,
// whose offered copies are the publication log's from the phase's start and whose stored copies
// are ENVOY_MAILBOXES'.
func (n *nativeEventContext) raisePartition(event ScheduledEvent) error {
	w := n.work
	spec, err := marginParams(event.Params)
	if err != nil {
		return err
	}
	partitions := w.native.run.Setup.Partitions
	since := w.tracker.LastObservedSeq()
	ladder := newMarginLadder(marginLadderConfig{
		sources: sourceMaker{
			publish: func(ctx context.Context, subject string) (uint64, error) {
				id := fmt.Sprintf("load-margin-%d", w.readID.Add(1))
				return w.publishOfferedSeq(ctx, subject, nativeSource(id, subject, "margin rung"))
			},
			reach: nativeReach(w.native.ledger, partitions),
		},
		offered: func(from, to time.Time) map[uint32]uint64 {
			return offeredCopies(w.tracker.StoredAfter(since), w.native.ledger, partitions, from, to)
		},
		stored: mailboxCopies(w.native.storeConnection(native.MailboxStream), partitions),
		conn:   w.native.storeConnection, partitions: partitions, router: w.native.run.Setup.Layout == NativeLayoutRouter,
		rung: spec.Rung, window: spec.Window, ceiling: spec.Ceiling, drainBound: spec.DrainBound,
	})
	ladder.record.Phase = event.Phase
	w.native.mu.Lock()
	w.native.margin = &nativeMargin{ladder: ladder}
	w.native.mu.Unlock()
	return nil
}

// marginOf is phase's ladder, nil for a phase that climbs none or before its event made it.
func (w *loadWorkload) marginOf(phase EffectivePhase) *marginLadder {
	if w.native == nil || phase.Margin == nil {
		return nil
	}
	w.native.mu.Lock()
	defer w.native.mu.Unlock()
	if w.native.margin == nil {
		return nil
	}
	return w.native.margin.ladder
}

// marginStopped reports whether phase's ladder climbs no further: it stopped, or none was made.
func (w *loadWorkload) marginStopped(phase EffectivePhase) bool {
	l := w.marginOf(phase)
	return l == nil || l.record.Stop != nil
}

// marginActs is the added sources of step index of a margin phase, its rung, over a schedule of
// length, drawn from the step plan's routed subjects: none at rung 0 or on another phase.
func (w *loadWorkload) marginActs(phase EffectivePhase, index int, length time.Duration) ([]ScheduleAct, error) {
	l := w.marginOf(phase)
	if l == nil || index == 0 {
		return nil, nil
	}
	w.native.mu.Lock()
	l.sources.subjects, l.capped = w.native.plan.marginSubjects(), w.native.plan.capped
	w.native.mu.Unlock()
	return l.acts(index, length)
}

// marginRecord is the run's margin record, nil where no phase climbed a ladder.
func (n *nativeWorkload) marginRecord() *MarginRecord {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.margin == nil {
		return nil
	}
	record := n.margin.ladder.record
	return &record
}

// marginRung is rung k of p, a margin phase, as the step that climbs it runs: its window after the
// rest of its rung, rung 0's after the phase's ramp too, and the phase's event in rung 0 alone.
func (p EffectivePhase) marginRung(k int) EffectivePhase {
	rung := p
	rung.Ramp, rung.Duration = p.Margin.Rung-p.Margin.Window, p.Margin.Window
	if k == 0 {
		rung.Ramp += p.Ramp
	} else {
		rung.Events = nil
	}
	return rung
}
