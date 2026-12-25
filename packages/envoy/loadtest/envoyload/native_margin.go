package envoyload

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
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

// marginIdle is the longest the ladder's publisher waits before it reads its rate again.
const marginIdle = 100 * time.Millisecond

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

// storedCopy is one copy ENVOY_MAILBOXES stored: its session and the session's partition, its
// source's sequence in ENVOY_NOTIFICATIONS, when the stream stored it, and its stored size
// (storedSize).
type storedCopy struct {
	session   string
	partition uint32
	source    uint64
	at        time.Time
	bytes     uint64
}

// mailboxCopies reads, through conn, ENVOY_MAILBOXES' owning account's connection, every copy the
// stream stored at or after from, up to the last sequence it held when the read started: each
// message of a session mailbox with no marker, with its session's partition among partitions, its
// source's sequence (Envoy-Source-Seq) and its stored size.
func mailboxCopies(conn *nats.Conn, partitions uint32) func(ctx context.Context, from time.Time) ([]storedCopy, error) {
	return func(ctx context.Context, from time.Time) ([]storedCopy, error) {
		ctx, cancel := context.WithTimeout(ctx, storedKindsReadBound)
		defer cancel()
		var copies []storedCopy
		read := StoredKindStore{Stream: native.MailboxStream, Filter: []string{native.SessionMailboxPrefix + ">"}}
		err := readStoredStore(ctx, conn, &read, from, func(subject string, header nats.Header, at time.Time) error {
			if header.Get(native.HeaderMarker) != "" || at.Before(from) {
				return nil
			}
			source, err := strconv.ParseUint(header.Get(native.HeaderSourceSeq), 10, 64)
			if err != nil {
				return fmt.Errorf("a copy on %s names no source: %w", subject, err)
			}
			size, err := storedSize(subject, header)
			if err != nil {
				return err
			}
			sid := mailboxSession(subject)
			copies = append(copies, storedCopy{session: sid, partition: native.FanoutPartition(sid, partitions), source: source, at: at, bytes: size})
			return nil
		})
		return copies, err
	}
}

// streamLastStored answers, through conn, each stream's owning-account connection, when a stream
// stored its last message, as its leader answers STREAM.INFO: the zero time where it holds none.
func streamLastStored(conn func(stream string) *nats.Conn) func(ctx context.Context, stream string) (time.Time, error) {
	return func(ctx context.Context, stream string) (time.Time, error) {
		ctx, cancel := context.WithTimeout(ctx, storedKindsReadBound)
		defer cancel()
		var info struct {
			State struct {
				LastTime time.Time `json:"last_ts"`
			} `json:"state"`
		}
		if err := nativeAPI(ctx, conn(stream), "$JS.API.STREAM.INFO."+stream, nil, &info); err != nil {
			return time.Time{}, err
		}
		return info.State.LastTime, nil
	}
}

// MarginRung is one rung of the ladder (results-v1.schema.json, margin_rung): its index; its
// measured window, the last part of its span; its intended rate for partition 0, in copies and in
// bytes a second; the copies and copy bytes a second the publication log offered partition 0 in the
// window, and the copies and stored copy bytes a second partition 0 stored there, a backlog of an
// earlier rung's sources among them, each counted once its stream closed the window (closeWindow),
// and the streams whose window closed quiet (closed_quiet); the same over every partition,
// undivided; how many sources it
// added and how many of those had a recipient count the plan capped; how long its added sources'
// open loop was at its bound in the window (at_bound_s); whether it was driver-limited, at its
// bound in the window and offering partition 0 under marginLimitedShare of its intended rate; and
// whether partition 0 was behind, storing under 90% of the copies it was offered. Bytes offered are
// copies times rung 0's mean stored copy size, since a copy's stored size is fan-out's rebuild, not
// the driver's. Its window's steady
// measures, read after the ladder's drain, are the copy lag of its window's sources, their receipt
// latency, its hot recipient, each replica's and each NATS server's container window, the
// JetStream API requests the replicas' proxies read in it, and the sender latency, the answer
// times of the harness's publishes answered in it (publishSpans); and fan-out's streams as their
// leaders answered STREAM.INFO, read as its window ends.
type MarginRung struct {
	Rung                 int                         `json:"rung"`
	From                 time.Time                   `json:"window_from"`
	To                   time.Time                   `json:"window_to"`
	IntendedCopiesPerS   float64                     `json:"intended_copies_per_s"`
	IntendedBytesPerS    float64                     `json:"intended_bytes_per_s"`
	OfferedCopiesPerS    float64                     `json:"offered_copies_per_s"`
	OfferedBytesPerS     float64                     `json:"offered_bytes_per_s"`
	StoredCopiesPerS     float64                     `json:"stored_copies_per_s"`
	StoredBytesPerS      float64                     `json:"stored_bytes_per_s"`
	AllOfferedCopiesPerS float64                     `json:"all_offered_copies_per_s"`
	AllStoredCopiesPerS  float64                     `json:"all_stored_copies_per_s"`
	AllStoredBytesPerS   float64                     `json:"all_stored_bytes_per_s"`
	ClosedQuiet          []string                    `json:"closed_quiet,omitempty"`
	AddedSources         int                         `json:"added_sources"`
	CappedSources        int                         `json:"capped_sources"`
	AtBoundS             float64                     `json:"at_bound_s"`
	DriverLimited        bool                        `json:"driver_limited"`
	Behind               bool                        `json:"behind"`
	CopyLag              *LatencySummary             `json:"copy_lag,omitempty"`
	HotRecipient         *HotRecipient               `json:"hot_recipient,omitempty"`
	ReceiptLatency       *LatencySummary             `json:"receipt_latency,omitempty"`
	ReplicaWindows       map[string]ReplicaWindow    `json:"replica_windows,omitempty"`
	NATSWindows          map[string]ReplicaWindow    `json:"nats_windows,omitempty"`
	APIRequests          *PhaseAPIRequests           `json:"jetstream_api_requests,omitempty"`
	Publish              *AnswerSummary              `json:"publish,omitempty"`
	FanoutStreams        map[string]FanoutStreamRead `json:"fanout_streams,omitempty"`
}

// MarginCorrectness is the whole ladder's correctness, read once after its drain over every source
// stored from rung 0's start: its lost, owed and twice-delivered deliveries. Any of them above zero
// fails the whole ladder, and no margin is read from it.
type MarginCorrectness struct {
	Lost           int  `json:"lost"`
	Owed           int  `json:"owed"`
	DeliveredTwice int  `json:"delivered_twice"`
	Failed         bool `json:"failed"`
}

// MarginRecord is the margin record of results.json (results-v1.schema.json, margin_record): the
// margin phase it climbed, the partition it raised, its count of partitions, the step between
// rungs, its last rung's index, each rung's length and measured window, and its drain bound; o, the
// offered per-partition rate, in copies a second, rung 0's offered copies over every partition by
// the count, and in bytes a second, that rate times rung 0's mean stored copy size, which it keeps;
// each rung; the ladder's stop, nil while it climbs; the drain after its last rung: the last source
// ENVOY_NOTIFICATIONS held when it began, the checkpoints as it ended, whether partition 0's passed
// that source within the drain bound, and how many sources it had not passed then; the whole
// ladder's correctness, nil before it was read; and its added sources' offered load (OfferedLoad)
// over its climb, nil before the climb ends.
type MarginRecord struct {
	Phase         string             `json:"phase"`
	Partition     uint32             `json:"partition"`
	Partitions    uint32             `json:"partitions"`
	Step          float64            `json:"step"`
	Ceiling       int                `json:"ceiling"`
	RungS         float64            `json:"rung_s"`
	WindowS       float64            `json:"window_s"`
	DrainBoundS   float64            `json:"drain_bound_s"`
	OCopiesPerS   *float64           `json:"o_copies_per_s"`
	OBytesPerS    *float64           `json:"o_bytes_per_s"`
	MeanCopyBytes *float64           `json:"mean_copy_bytes"`
	Rungs         []MarginRung       `json:"rungs"`
	Stop          *string            `json:"stop"`
	LastSource    uint64             `json:"last_source"`
	Drain         *FullStoreDrain    `json:"drain"`
	DrainFinished bool               `json:"drain_finished"`
	SourcesAbove  uint64             `json:"sources_above_checkpoint"`
	Correctness   *MarginCorrectness `json:"correctness"`
	OfferedLoad   *OfferedLoad       `json:"offered_load"`
}

// marginLadderConfig is one ladder's work on a native cluster, apart from the run that makes it, so a
// test climbs it on a cluster of its own. sources is the step plan's source maker, which the ladder
// draws from with its partition filter; log is the publication log's sources stored in a window,
// whose recipients eligible gives; copies is every copy ENVOY_MAILBOXES stored from a time on
// (mailboxCopies); last is when a stream stored its last message, as its leader answers
// (streamLastStored); conn is each stream's owning-account connection. rung is each rung's span,
// window its measured last part, ceiling the last rung's index, and drainBound how long the drain
// after the last rung may take. busiest is the step's busiest second's publishes, whose
// offeredBound bounds the added sources' open loop, the step's own bound. opened, nil for none, is
// told each rung's window as it opens.
type marginLadderConfig struct {
	sources    sourceMaker
	log        func(ctx context.Context, from, to time.Time) ([]StoredMessage, error)
	eligible   eligibility
	copies     func(ctx context.Context, from time.Time) ([]storedCopy, error)
	last       func(ctx context.Context, stream string) (time.Time, error)
	conn       func(stream string) *nats.Conn
	partitions uint32
	router     bool
	rung       time.Duration
	window     time.Duration
	ceiling    int
	drainBound time.Duration
	busiest    int
	opened     func(k int, from, to time.Time)
}

// marginLadder is one raise_partition event's ladder: its record, partition 0's own offered rate in
// rung 0's window, which the added sources bring up to each rung's intended rate, the subjects
// whose recipient count the plan capped at what partition 0 holds (nativePlan.capped), and the open
// loop its added sources are issued through. Under mu are the publisher's rate, in copies a second,
// since it was set, and the copies it has issued since; the rung being climbed; every added source
// by its sequence, with its subject; and the publisher's error.
type marginLadder struct {
	marginLadderConfig
	record  MarginRecord
	base    float64
	capped  map[string]bool
	offered *offeredLoop

	mu         sync.Mutex
	rate       float64
	since      time.Time
	copied     int
	next       MarginRung
	added      map[uint64]string
	publishErr error
}

func newMarginLadder(config marginLadderConfig) *marginLadder {
	return &marginLadder{marginLadderConfig: config, added: map[uint64]string{}, offered: newOfferedLoop(offeredBound(config.busiest)), record: MarginRecord{
		Partition: marginRaised, Partitions: config.partitions, Step: marginStep, Ceiling: config.ceiling,
		RungS: config.rung.Seconds(), WindowS: config.window.Seconds(), DrainBoundS: config.drainBound.Seconds(), Rungs: []MarginRung{},
	}}
}

// routes is what the ladder draws its added sources from, in turn: its maker's subjects whose every
// eligible recipient is a session of partition 0.
func (l *marginLadder) routes() []sourceRoute {
	return l.sources.routes(func(p uint32) bool { return p == marginRaised })
}

// climb runs the ladder unbroken from from, rung 0's start, beside the load, which neither stops nor
// settles between rungs: rung k spans [from + k·rung, from + (k+1)·rung) and is measured over its
// last window. Rung 0 adds no source; once a rung is measured, during the next one's first part,
// which the next rung's window leaves out, the publisher adds sources at the next rung's rate, or
// stops where the ladder stops, and climb answers. A rung's backlog is the next rung's: the copies
// partition 0 stores in a window count whatever source they copy.
func (l *marginLadder) climb(ctx context.Context, from time.Time, sleep func(context.Context, time.Duration) error) (err error) {
	routes := l.routes()
	if len(routes) == 0 {
		return fmt.Errorf("raise_partition: no routed subject of the step reaches partition %d alone", marginRaised)
	}
	publishing, stop := context.WithCancel(ctx)
	var publisher sync.WaitGroup
	publisher.Go(func() { l.publish(publishing, routes, sleep) })
	defer func() {
		stop()
		publisher.Wait()
		err = errors.Join(err, l.offered.wait())
		var to time.Time
		if n := len(l.record.Rungs); n > 0 {
			to = l.record.Rungs[n-1].To
		}
		load := l.offered.record(l.busiest, from, to)
		l.record.OfferedLoad = &load
	}()
	for k := 0; ; k++ {
		start := from.Add(time.Duration(k) * l.rung)
		windowFrom, windowTo := start.Add(l.rung-l.window), start.Add(l.rung)
		if err := sleep(ctx, time.Until(windowFrom)); err != nil {
			return err
		}
		if l.opened != nil {
			l.opened(k, windowFrom, windowTo)
		}
		if err := sleep(ctx, time.Until(windowTo)); err != nil {
			return err
		}
		l.mu.Lock()
		err := l.publishErr
		l.mu.Unlock()
		if err != nil {
			return err
		}
		more, err := l.end(ctx, k, windowFrom, windowTo)
		if err != nil || !more {
			return err
		}
		l.raise(k + 1)
	}
}

// raise sets rung k's intended rate, o × 1.25^k, and the publisher's rate from now: the copies a
// second that bring partition 0's offered copies from its own rung-0 rate to it.
func (l *marginLadder) raise(k int) {
	intended := *l.record.OCopiesPerS * math.Pow(marginStep, float64(k))
	l.mu.Lock()
	defer l.mu.Unlock()
	l.next = MarginRung{Rung: k, IntendedCopiesPerS: intended, IntendedBytesPerS: intended * *l.record.MeanCopyBytes}
	l.rate, l.since, l.copied = intended-l.base, time.Now(), 0
}

// publish issues sources on routes in turn through the ladder's open loop (offeredLoop), each at the
// instant the copies issued to partition 0 since its rate was set fall behind that rate, until ctx
// ends or the loop refuses an offer for a publish's error, which it keeps. Only the loop's bound
// leaves a rung short of its rate: driver-limited.
func (l *marginLadder) publish(ctx context.Context, routes []sourceRoute, sleep func(context.Context, time.Duration) error) {
	for i := 0; ctx.Err() == nil; {
		l.mu.Lock()
		rate, since, copied := l.rate, l.since, l.copied
		l.mu.Unlock()
		if rate <= 0 {
			if sleep(ctx, marginIdle) != nil {
				return
			}
			continue
		}
		due := since.Add(time.Duration(float64(copied) / rate * float64(time.Second)))
		if wait := time.Until(due); wait > 0 {
			if sleep(ctx, min(wait, marginIdle)) != nil {
				return
			}
			continue
		}
		route := routes[i%len(routes)]
		i++
		l.mu.Lock()
		if l.since.Equal(since) {
			l.copied += route.reach[marginRaised]
		}
		rung := l.next.Rung
		l.next.AddedSources++
		if l.capped[route.subject] {
			l.next.CappedSources++
		}
		l.mu.Unlock()
		err := l.offered.offer(ctx, due, func(ctx context.Context) error {
			seq, err := l.sources.publish(ctx, route.subject)
			if err != nil {
				return fmt.Errorf("raise_partition: rung %d's source on %s: %w", rung, route.subject, err)
			}
			l.mu.Lock()
			l.added[seq] = route.subject
			l.mu.Unlock()
			return nil
		})
		if err != nil {
			if ctx.Err() == nil {
				l.mu.Lock()
				l.publishErr = err
				l.mu.Unlock()
			}
			return
		}
	}
}

// windowStreams are the streams a rung's count reads, each of which closes its window first
// (closeWindow): ENVOY_NOTIFICATIONS, whose publication log gives the offered copies, and
// ENVOY_MAILBOXES, which holds the stored ones.
var windowStreams = []string{bus.Stream, native.MailboxStream}

// closeWindow waits for each of windowStreams to show a message stored at or after to, its leader's
// last, read every marginIdle, at most for the next rung's first part, rung − window, past to, which
// that rung's window leaves out, and answers the streams whose window closed quiet, with none by
// then. A leader stamps each message as it takes it and stores messages in sequence order, so a
// message stamped just before to can be readable only after it, and once a message stored after to
// is readable every message stored before it is too. A quiet window's count reads up to the
// stream's last sequence at its leader after the bound, as every count does (log, mailboxCopies).
func (l *marginLadder) closeWindow(ctx context.Context, to time.Time) ([]string, error) {
	bound := to.Add(l.rung - l.window)
	quiet := []string{}
	for _, stream := range windowStreams {
		for {
			last, err := l.last(ctx, stream)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", stream, err)
			}
			if !last.Before(to) {
				break
			}
			wait := time.Until(bound)
			if wait <= 0 {
				quiet = append(quiet, stream)
				break
			}
			if err := workloadSleep(ctx, min(wait, marginIdle)); err != nil {
				return nil, err
			}
		}
	}
	return quiet, nil
}

// end measures rung k over its window from to to, once each of its streams closed the window
// (closeWindow), and answers whether the ladder climbs on. At rung
// 0 it sets o, once, from the copies the window offered every partition over the count, and in bytes
// with rung 0's mean stored copy size. The ladder stops after the first rung where partition 0 is
// behind; else after one that is driver-limited, since a later rung cannot offer more; else after
// its ceiling.
func (l *marginLadder) end(ctx context.Context, k int, from, to time.Time) (bool, error) {
	secs := to.Sub(from).Seconds()
	if secs <= 0 {
		return false, fmt.Errorf("raise_partition: rung %d's window from %s to %s is empty", k, from, to)
	}
	l.mu.Lock()
	rung := l.next
	l.mu.Unlock()
	rung.Rung, rung.From, rung.To = k, from, to
	rung.FanoutStreams = readFanoutStreams(ctx, l.conn)
	quiet, err := l.closeWindow(ctx, to)
	if err != nil {
		return false, fmt.Errorf("raise_partition: rung %d's window's close: %w", k, err)
	}
	rung.ClosedQuiet = quiet
	messages, err := l.log(ctx, from, to)
	if err != nil {
		return false, fmt.Errorf("raise_partition: rung %d's offered copies: %w", k, err)
	}
	offered := offeredCopies(messages, l.eligible, l.partitions, from, to)
	copies, err := l.copies(ctx, from)
	if err != nil {
		return false, fmt.Errorf("raise_partition: rung %d's stored copies: %w", k, err)
	}
	stored := map[uint32]copyTally{}
	for _, c := range copies {
		if c.at.Before(to) {
			tally := stored[c.partition]
			tally.copies, tally.bytes = tally.copies+1, tally.bytes+c.bytes
			stored[c.partition] = tally
		}
	}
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
	rung.AtBoundS = l.offered.atBoundIn(from, to)
	rung.DriverLimited = k > 0 && driverLimited(rung.AtBoundS, rung.OfferedCopiesPerS, rung.IntendedCopiesPerS)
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

// copyTally is how many copies a partition stored in a window and their stored bytes.
type copyTally struct {
	copies, bytes uint64
}

// drain is the settle after the last rung, which adds no more sources: it reads
// ENVOY_NOTIFICATIONS' last source, then the committed checkpoints every fullStoreDrainPoll until
// partition 0's passes it or drainBound has passed. A delivery still without a frame whose source is
// above its partition's checkpoint as the drain ended, or the router's, is owed, not lost
// (FullStoreDrain.owes).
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

// judge records the whole ladder's correctness from counts, its deliveries counted once after the
// drain: any lost, owed or twice-delivered delivery fails the whole ladder.
func (l *marginLadder) judge(counts StorageToReceiptSummary) {
	c := MarginCorrectness{Lost: counts.Lost, DeliveredTwice: counts.DeliveredTwice}
	if counts.Owed != nil {
		c.Owed = *counts.Owed
	}
	c.Failed = c.Lost > 0 || c.Owed > 0 || c.DeliveredTwice > 0
	l.record.Correctness = &c
}

// readRungs reads, once after the drain, each rung's copy lag, each copy's stored time less its
// source's over the copies of the sources stored in its window, from rung 0's window on; the
// storage-to-receipt time of those sources' deliveries against frames, the step's transcripts,
// absent's contexts left out as the step's count leaves them; and its hot recipient.
func (l *marginLadder) readRungs(ctx context.Context, frames []FrameTranscript, absent map[string]bool) error {
	if len(l.record.Rungs) == 0 {
		return nil
	}
	copies, err := l.copies(ctx, l.record.Rungs[0].From)
	if err != nil {
		return fmt.Errorf("raise_partition: the rungs' copy lag: %w", err)
	}
	var errs []error
	for i := range l.record.Rungs {
		r := &l.record.Rungs[i]
		messages, err := l.log(ctx, r.From, r.To)
		if err != nil {
			errs = append(errs, fmt.Errorf("raise_partition: rung %d's sources: %w", r.Rung, err))
			continue
		}
		sources := map[uint64]time.Time{}
		for _, m := range messages {
			sources[m.StreamSeq] = m.StoredAt
		}
		lags := copyLags{}
		for _, c := range copies {
			if at, ok := sources[c.source]; ok {
				lags[c.session] = append(lags[c.session], float64(c.at.Sub(at))/float64(time.Millisecond))
			}
		}
		r.CopyLag = new(lags.summary())
		r.ReceiptLatency = new(DeliveryAccounting{}.CountStorageToReceipt(messages, l.eligible, frames, absent).StorageToReceipt)
		r.HotRecipient = readHotRecipient(messages, l.eligible, r.To.Sub(r.From).Seconds(), lags, frames, absent)
	}
	return errors.Join(errs...)
}

// publishSpans gives each rung an empty publish summary and answers the spans that writeAnswers
// fills them from: each rung's measured window.
func (l *marginLadder) publishSpans() []answerSpan {
	spans := make([]answerSpan, len(l.record.Rungs))
	for i := range l.record.Rungs {
		r := &l.record.Rungs[i]
		r.Publish = &AnswerSummary{ByStatus: map[string]int{}}
		spans[i] = answerSpan{from: r.From, to: r.To, publish: r.Publish}
	}
	return spans
}

// marginSpec is a raise_partition event's parameters: each rung's span, its measured last part, the
// last rung's index, and the drain bound after the last rung.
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

// nativeMargin is a margin phase's ladder on a native run, which its raise_partition event makes and
// starts climbing at the step's start, beside the step's load: stop ends the climb early, as a
// failed step does, done closes once the climb has ended, with its error, and tallies are each
// rung's JetStream API requests, opened with its window.
type nativeMargin struct {
	ladder  *marginLadder
	stop    context.CancelFunc
	done    chan struct{}
	err     error
	tallies map[int]*traceTally
}

// raisePartition is raise_partition on a native run: it makes the phase's ladder, whose sources go
// through publishOffered, which the step's measures time, onto the step plan's margin subjects, whose
// offered copies are the publication log's from the phase's start and whose stored copies are
// ENVOY_MAILBOXES', and starts its climb at the step's ramp's end, which ends the step's schedule
// when it stops (runStep).
func (n *nativeEventContext) raisePartition(event ScheduledEvent) error {
	w := n.work
	spec, err := marginParams(event.Params)
	if err != nil {
		return err
	}
	partitions := w.native.run.Setup.Partitions
	since := w.tracker.LastObservedSeq()
	w.native.mu.Lock()
	plan, busiest := w.native.plan, w.native.offeredBusiest
	w.native.mu.Unlock()
	m := &nativeMargin{done: make(chan struct{}), tallies: map[int]*traceTally{}}
	m.ladder = newMarginLadder(marginLadderConfig{
		sources: sourceMaker{
			publish: func(ctx context.Context, subject string) (uint64, error) {
				id := fmt.Sprintf("load-margin-%d", w.readID.Add(1))
				source, err := w.native.source(id, subject, "margin rung")
				if err != nil {
					return 0, err
				}
				return w.publishOfferedSeq(ctx, subject, source)
			},
			reach:    nativeReach(w.native.ledger, partitions),
			subjects: plan.marginSubjects(),
		},
		log: func(ctx context.Context, from, to time.Time) ([]StoredMessage, error) {
			info, err := w.legacy.StreamInfo(bus.Stream, nats.Context(ctx))
			if err != nil {
				return nil, err
			}
			if err := w.tracker.DrainTo(ctx, info.State.LastSeq); err != nil {
				return nil, err
			}
			return slices.DeleteFunc(w.tracker.StoredAfter(since), func(m StoredMessage) bool { return m.StoredAt.Before(from) || !m.StoredAt.Before(to) }), nil
		},
		eligible: w.native.ledger,
		copies:   mailboxCopies(w.native.storeConnection(native.MailboxStream), partitions),
		last:     streamLastStored(w.native.storeConnection),
		conn:     w.native.storeConnection, partitions: partitions, router: w.native.run.Setup.Layout == NativeLayoutRouter,
		rung: spec.Rung, window: spec.Window, ceiling: spec.Ceiling, drainBound: spec.DrainBound, busiest: busiest,
		opened: func(k int, from, to time.Time) {
			if w.native.trace != nil {
				tally := w.native.trace.tally(from)
				w.native.trace.cutTally(tally, to)
				m.tallies[k] = tally
			}
		},
	})
	m.ladder.capped = plan.capped
	m.ladder.record.Phase = event.Phase
	climbing, stop := context.WithCancel(n.stepCtx)
	m.stop = stop
	w.native.mu.Lock()
	w.native.margin = m
	w.native.mu.Unlock()
	go func() {
		defer close(m.done)
		m.err = m.ladder.climb(climbing, n.rampEnd, workloadSleep)
		n.endSchedule()
	}()
	return nil
}

// marginOf is phase's ladder on a native run, nil for a phase that climbs none or before its event
// made it.
func (w *loadWorkload) marginOf(phase EffectivePhase) *nativeMargin {
	if w.native == nil || phase.Margin == nil {
		return nil
	}
	w.native.mu.Lock()
	defer w.native.mu.Unlock()
	return w.native.margin
}

// finishMargin reads, after the margin step's drain and settle, the whole ladder's correctness from
// counts, the step's own over every source from rung 0's start, and each rung's window measures:
// the copy lag, receipt latency and hot recipient of its window's sources, each replica's and NATS
// server's container window, and its JetStream API requests, whose tallies close once the
// replicas' requests are taken.
func (w *loadWorkload) finishMargin(ctx context.Context, m *nativeMargin, counts StorageToReceiptSummary, frames []FrameTranscript, absent map[string]bool, step int) error {
	l := m.ladder
	l.judge(counts)
	errs := []error{l.readRungs(ctx, frames, absent)}
	for k, tally := range m.tallies {
		requests := w.native.trace.closeTally(tally)
		if k < len(l.record.Rungs) {
			l.record.Rungs[k].APIRequests = &requests
		}
	}
	replicas := w.startedReplicas()
	w.sampleMu.Lock()
	defer w.sampleMu.Unlock()
	for i := range l.record.Rungs {
		r := &l.record.Rungs[i]
		r.ReplicaWindows, r.NATSWindows = map[string]ReplicaWindow{}, map[string]ReplicaWindow{}
		for _, id := range replicas {
			r.ReplicaWindows[id] = replicaWindow(l.record.Phase, step, replicaWindowSteady, nil, r.From, r.To, w.replicaSamples[id])
		}
		for name, samples := range w.natsSamples {
			r.NATSWindows[name] = replicaWindow(l.record.Phase, step, replicaWindowSteady, nil, r.From, r.To, samples)
		}
	}
	return errors.Join(errs...)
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
