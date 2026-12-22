package envoyload

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// fillMailboxes is the native event of the full-store phase (README "The full-store phase").
const fillMailboxes = "fill_mailboxes"

func init() { RegisterEventMaker(fillMailboxes, "event", makeFillMailboxes) }

// fullStoreBurstWindows is how many of fan-out's Batch windows of sources the burst gives each
// partition: at one-times load a partition getting under about 4.3 sources a second never fills a
// window of 256 in the hold's minute, so its M would stay at the tick rate.
const fullStoreBurstWindows = 4

// fullStoreDrainPoll is how often the drain reads the committed checkpoints.
const fullStoreDrainPoll = 500 * time.Millisecond

// fullStoreStateStream is envoy_fanout's stream, whose checkpoint keys the drain reads.
const fullStoreStateStream = "KV_" + topology.FanoutStateBucket

// fullStoreCheckpoints is the subject prefix of every checkpoint key in envoy_fanout, each
// partition's and the router's, which a key's token ends.
var fullStoreCheckpoints = "$KV." + topology.FanoutStateBucket + "." + strings.TrimSuffix(store.CheckpointKey(0), "0")

// fanoutBatchSetting is fan-out's setting of how many deliveries one pull asks for, Batch.
const fanoutBatchSetting = "ENVOY_FANOUT_BATCH"

// fanoutWindowCounts is the message of fanoutproto's log line of each window's counts, which
// gives each partition's largest count above its committed checkpoint inside the window, from its
// window_start to the line's time.
const fanoutWindowCounts = "fan-out prototype window counts"

// fanoutBatch is the Batch the run's replicas run with: the fanoutproto build's setting
// ENVOY_FANOUT_BATCH, which the driver passes to the program with the build's other settings, where
// it sets one, and fanoutproto's own default, scan.DefaultBatch, where it does not.
func fanoutBatch(builds []BuildSpec) (int, error) {
	for _, b := range builds {
		if b.Program != programFanout {
			continue
		}
		value, ok := b.Settings[fanoutBatchSetting]
		if !ok {
			break
		}
		n, err := strconv.Atoi(value)
		if err != nil || n <= 0 {
			return 0, fmt.Errorf("fanoutproto's %s %q is no count above 0", fanoutBatchSetting, value)
		}
		return n, nil
	}
	return scan.DefaultBatch, nil
}

// FullStoreStreamRead is one of fan-out's streams as the full-store guard reads it, its STREAM.INFO
// with deleted_details, before the phase's lowering edit and after the phase's settle: its first
// and last sequence and the sequences between them it no longer holds.
type FullStoreStreamRead struct {
	Stream   string    `json:"stream"`
	ReadAt   time.Time `json:"read_at"`
	FirstSeq uint64    `json:"first_seq"`
	LastSeq  uint64    `json:"last_seq"`
	Deleted  []uint64  `json:"deleted"`
}

// FullStoreGone is a stream's sequences gone during the full-store phase, and those of them a
// replica's request trace deleted, which the guard excuses on ENVOY_MAILBOXES alone.
type FullStoreGone struct {
	Stream  string   `json:"stream"`
	Gone    []uint64 `json:"gone"`
	Excused []uint64 `json:"excused"`
}

// fullStoreGuard is each stream's sequences gone between before and after: the deleted entries
// after lists and before did not, and every sequence below after's first that before still held,
// since a delete of a stream's oldest message moves its first sequence rather than listing it. It
// refuses, naming each, a gone sequence of ENVOY_MAILBOXES that traced, the sequences the replicas'
// traces deleted there, does not hold, and any gone sequence of ENVOY_NOTIFICATIONS, from which
// nothing may go.
func fullStoreGuard(before, after []FullStoreStreamRead, traced map[uint64]bool) ([]FullStoreGone, error) {
	var errs []error
	gone := make([]FullStoreGone, 0, len(after))
	for _, a := range after {
		i := slices.IndexFunc(before, func(b FullStoreStreamRead) bool { return b.Stream == a.Stream })
		if i < 0 {
			errs = append(errs, fmt.Errorf("the full-store guard read %s after the phase and not before it", a.Stream))
			continue
		}
		b := before[i]
		held := map[uint64]bool{}
		for _, seq := range b.Deleted {
			held[seq] = true
		}
		g := FullStoreGone{Stream: a.Stream, Gone: []uint64{}, Excused: []uint64{}}
		for seq := max(b.FirstSeq, 1); seq < a.FirstSeq; seq++ {
			if !held[seq] {
				g.Gone = append(g.Gone, seq)
			}
		}
		for _, seq := range a.Deleted {
			if !held[seq] {
				g.Gone = append(g.Gone, seq)
			}
		}
		slices.Sort(g.Gone)
		g.Gone = slices.Compact(g.Gone)
		for _, seq := range g.Gone {
			switch {
			case a.Stream == native.MailboxStream && traced[seq]:
				g.Excused = append(g.Excused, seq)
			case a.Stream == native.MailboxStream:
				errs = append(errs, fmt.Errorf("%s lost sequence %d during the full-store phase, which no replica's trace deleted", a.Stream, seq))
			default:
				errs = append(errs, fmt.Errorf("%s lost sequence %d during the full-store phase, and nothing may leave it", a.Stream, seq))
			}
		}
		gone = append(gone, g)
	}
	return gone, errors.Join(errs...)
}

// FullStoreDrain is the full-store phase's drain: when it ended, whether every partition's
// committed checkpoint, and on the read-once arm the router's, passed the last source stored
// before the raise, and the checkpoints read when it ended, the router's nil on the scan arm.
type FullStoreDrain struct {
	EndedAt     time.Time         `json:"ended_at"`
	Finished    bool              `json:"finished"`
	Checkpoints map[uint32]uint64 `json:"checkpoints"`
	Router      *uint64           `json:"router"`
}

// owes reports whether a delivery l that the phase's settle found with no frame is owed rather
// than lost: only where the drain did not finish, and its source is above the committed checkpoint
// of its recipient's partition of partitions, or above the router's, past which a source has no
// partition yet.
func (d FullStoreDrain) owes(l LostDelivery, partitions uint32) bool {
	if d.Finished {
		return false
	}
	if d.Router != nil && l.StreamSeq > *d.Router {
		return true
	}
	sid, _, _ := strings.Cut(l.SessionID, "/")
	return l.StreamSeq > d.Checkpoints[native.FanoutPartition(sid, partitions)]
}

// fullStoreSettleUntil is when the full-store phase's settle ends: the later of its drain's end and
// bound after the phase ended at ended.
func fullStoreSettleUntil(drain FullStoreDrain, ended time.Time, bound time.Duration) time.Time {
	if until := ended.Add(bound); until.After(drain.EndedAt) {
		return until
	}
	return drain.EndedAt
}

// fullStoreWindowMaxima is each partition's largest count of decided sources above its committed
// checkpoint inside the full-store phase from from to to, by its number, and the router's own
// count as router: the largest any replica's log reported for it on a "fan-out prototype window
// counts" line whose window lies inside the phase, from its window_start at or after from to the
// line's time at or before to. nil where no line's window lies inside the phase.
func fullStoreWindowMaxima(from, to time.Time, logs ...[]byte) map[string]int {
	router := strconv.FormatUint(uint64(store.RouterSlot), 10)
	var largest map[string]int
	for _, log := range logs {
		for line := range bytes.SplitSeq(log, []byte("\n")) {
			var window struct {
				Time   time.Time      `json:"time"`
				Msg    string         `json:"msg"`
				Start  time.Time      `json:"window_start"`
				Counts map[string]int `json:"window_max_above_checkpoint"`
			}
			if json.Unmarshal(line, &window) != nil || window.Msg != fanoutWindowCounts || window.Start.Before(from) || window.Time.After(to) {
				continue
			}
			if largest == nil {
				largest = map[string]int{}
			}
			for slot, n := range window.Counts {
				if slot == router {
					slot = "router"
				}
				largest[slot] = max(largest[slot], n)
			}
		}
	}
	return largest
}

// FullStoreRecord is a fill_mailboxes event's own fields (results-v1.schema.json,
// fill_mailboxes_event), beside its parameters hold and drain_bound. Batch is the Batch the burst
// filled windows of (fanoutBatch). Before and After are both of fan-out's streams read before the
// lowering edit and after the phase's settle; Discard and MaxBytes are ENVOY_MAILBOXES' discard
// policy and provisioned byte limit, read before the edit, and LoweredTo the limit the edit set, its
// stored bytes then, at LoweredAt. Burst is how many of the burst's sources reached each partition,
// a source once for each partition it reaches, of BurstSources stored. RaisedAt is when the limit
// went back to MaxBytes, LastSource the last source ENVOY_NOTIFICATIONS held then, and Backlog each
// partition's burst sources above the checkpoint that gates its copies at that moment: its own on
// the scan arm, and the router's on the read-once arm, where a source above it has no partition
// yet. Drain is the drain as it ended; DrainFinished whether every checkpoint passed LastSource
// within drain_bound after the raise, and SourcesAbove how many sources at or below LastSource the
// lowest of them had not passed then. Commits is each partition's and the router's most checkpoint
// commits in one second from the raise to the drain's end, by its key's token, and M the one the
// drain is read by: the router's on the read-once arm, else the most of the partitions'. WindowMax
// is each partition's largest count of decided sources above its committed checkpoint inside the
// phase, and the router's own as router, from the replicas' window counts (fullStoreWindowMaxima),
// nil where no window lay inside the phase. Deletes are the sequences of ENVOY_MAILBOXES the
// replicas' traced requests deleted during the phase, Gone each stream's sequences gone during it
// (fullStoreGuard), and Guard "passed" or the guard's refusal, nil before it ran.
type FullStoreRecord struct {
	Batch         int                   `json:"batch"`
	Before        []FullStoreStreamRead `json:"streams_before"`
	Discard       string                `json:"discard"`
	MaxBytes      int64                 `json:"max_bytes"`
	LoweredTo     uint64                `json:"lowered_to"`
	LoweredAt     *time.Time            `json:"lowered_at"`
	Burst         map[string]int        `json:"burst"`
	BurstSources  int                   `json:"burst_sources"`
	RaisedAt      *time.Time            `json:"raised_at"`
	LastSource    uint64                `json:"last_source"`
	Backlog       map[string]int        `json:"backlog_at_drain"`
	Drain         *FullStoreDrain       `json:"drain"`
	DrainFinished bool                  `json:"drain_finished"`
	SourcesAbove  uint64                `json:"sources_above_checkpoints"`
	Commits       map[string]int        `json:"checkpoint_commits_per_s"`
	M             *int                  `json:"m"`
	WindowMax     map[string]int        `json:"window_max_above_checkpoint"`
	After         []FullStoreStreamRead `json:"streams_after"`
	Deletes       []uint64              `json:"traced_deletes"`
	Gone          []FullStoreGone       `json:"gone"`
	Guard         *string               `json:"guard"`
}

// fullStore is one fill_mailboxes event's work on a native cluster, apart from the run that makes
// it, so a test drives it on a cluster of its own. conn is the connection of each stream's owning
// account; publish stores a source on a subject in ENVOY_NOTIFICATIONS and answers its sequence;
// reach is the partitions a source on a subject reaches; subjects are the step plan's routed
// subjects, which the burst takes in turn. hold is how long the stream stays full from the lowering
// edit, and drainBound how long after the raise the drain may take. burst is each of the burst's
// sources by its sequence, with the partitions it reaches.
type fullStore struct {
	conn       func(stream string) *nats.Conn
	publish    func(ctx context.Context, subject string) (uint64, error)
	reach      func(subject string) []uint32
	subjects   []string
	partitions uint32
	router     bool
	batch      int
	hold       time.Duration
	drainBound time.Duration
	record     FullStoreRecord
	burst      map[uint64][]uint32
}

// readFullStoreStream is stream's STREAM.INFO with deleted_details, read through conn: the guard's
// read of it, its configuration as the server answers it, whole, and its stored bytes.
func readFullStoreStream(ctx context.Context, conn *nats.Conn, stream string) (FullStoreStreamRead, map[string]json.RawMessage, uint64, error) {
	var info struct {
		Config map[string]json.RawMessage `json:"config"`
		State  struct {
			Bytes    uint64   `json:"bytes"`
			FirstSeq uint64   `json:"first_seq"`
			LastSeq  uint64   `json:"last_seq"`
			Deleted  []uint64 `json:"deleted"`
		} `json:"state"`
	}
	if err := nativeAPI(ctx, conn, "$JS.API.STREAM.INFO."+stream, map[string]any{"deleted_details": true}, &info); err != nil {
		return FullStoreStreamRead{}, nil, 0, fmt.Errorf("full store: read %s: %w", stream, err)
	}
	read := FullStoreStreamRead{Stream: stream, ReadAt: time.Now().UTC(), FirstSeq: info.State.FirstSeq, LastSeq: info.State.LastSeq, Deleted: nonNilSlice(info.State.Deleted)}
	return read, info.Config, info.State.Bytes, nil
}

// readStreams reads both of fan-out's streams for the guard.
func (f *fullStore) readStreams(ctx context.Context) ([]FullStoreStreamRead, error) {
	var reads []FullStoreStreamRead
	for _, stream := range []string{native.MailboxStream, bus.Stream} {
		read, _, _, err := readFullStoreStream(ctx, f.conn(stream), stream)
		if err != nil {
			return reads, err
		}
		reads = append(reads, read)
	}
	return reads, nil
}

// setMailboxesLimit sends config, ENVOY_MAILBOXES' configuration as the server answered it, back by
// STREAM.UPDATE with only max_bytes changed: the raw configuration keeps metadata, from which the
// copy writer reads the stream's identity, and allow_atomic, which nats.StreamConfig drops, and
// topology.Apply never sends it, since that never lowers a byte limit.
func (f *fullStore) setMailboxesLimit(ctx context.Context, config map[string]json.RawMessage, maxBytes int64) error {
	config["max_bytes"] = json.RawMessage(strconv.FormatInt(maxBytes, 10))
	if err := nativeAPI(ctx, f.conn(native.MailboxStream), "$JS.API.STREAM.UPDATE."+native.MailboxStream, config, nil); err != nil {
		return fmt.Errorf("full store: set %s's max_bytes to %d: %w", native.MailboxStream, maxBytes, err)
	}
	return nil
}

// fill reads both streams for the guard, lowers ENVOY_MAILBOXES' byte limit to its stored bytes, so
// the stream is full at once and refuses every copy, and stores the burst (burstSources). The edit
// deletes nothing only because the stream discards new writes at its limit, so a stream that
// discards old ones is refused before it, as is an empty one, since a max_bytes of 0 is no limit.
func (f *fullStore) fill(ctx context.Context) error {
	f.record.Batch = f.batch
	before, err := f.readStreams(ctx)
	f.record.Before = before
	if err != nil {
		return err
	}
	_, config, stored, err := readFullStoreStream(ctx, f.conn(native.MailboxStream), native.MailboxStream)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(config["discard"], &f.record.Discard); err != nil || f.record.Discard != "new" {
		return fmt.Errorf("full store: %s discards %q at its limit, not new: the lowering edit would delete its oldest copies", native.MailboxStream, f.record.Discard)
	}
	if err := json.Unmarshal(config["max_bytes"], &f.record.MaxBytes); err != nil || f.record.MaxBytes <= 0 {
		return fmt.Errorf("full store: %s has no byte limit to lower (max_bytes %s)", native.MailboxStream, config["max_bytes"])
	}
	if stored == 0 {
		return fmt.Errorf("full store: %s stores no bytes, and a max_bytes of 0 is no limit", native.MailboxStream)
	}
	if err := f.setMailboxesLimit(ctx, config, int64(stored)); err != nil {
		return err
	}
	f.record.LoweredTo, f.record.LoweredAt = stored, new(time.Now().UTC())
	return f.burstSources(ctx)
}

// burstSources stores sources on the step plan's routed subjects in turn, each subject only while a
// partition it reaches has had fewer than fullStoreBurstWindows × Batch of the burst's sources,
// until every partition has had that many; a source counts once for each partition it reaches. It
// refuses a partition that no subject reaches, which the burst could never fill.
func (f *fullStore) burstSources(ctx context.Context) error {
	want := fullStoreBurstWindows * f.batch
	counts := make([]int, f.partitions)
	reaches := make([][]uint32, len(f.subjects))
	reached := make([]bool, f.partitions)
	for i, subject := range f.subjects {
		reaches[i] = f.reach(subject)
		for _, p := range reaches[i] {
			reached[p] = true
		}
	}
	for p, ok := range reached {
		if !ok {
			return fmt.Errorf("full store: no routed subject of the step reaches partition %d, so the burst cannot fill its window", p)
		}
	}
	f.burst, f.record.Burst = map[uint64][]uint32{}, map[string]int{}
	defer func() {
		for p, n := range counts {
			f.record.Burst[strconv.Itoa(p)] = n
		}
		f.record.BurstSources = len(f.burst)
	}()
	short := func(partitions []uint32) bool {
		return slices.ContainsFunc(partitions, func(p uint32) bool { return counts[p] < want })
	}
	for slices.ContainsFunc(counts, func(n int) bool { return n < want }) {
		for i, subject := range f.subjects {
			if !short(reaches[i]) {
				continue
			}
			seq, err := f.publish(ctx, subject)
			if err != nil {
				return fmt.Errorf("full store: the burst's source on %s: %w", subject, err)
			}
			f.burst[seq] = reaches[i]
			for _, p := range reaches[i] {
				counts[p]++
			}
		}
	}
	return nil
}

// checkpoints reads each partition's committed checkpoint, and on the read-once arm the router's
// (readCheckpoints).
func (f *fullStore) checkpoints(ctx context.Context) (map[uint32]uint64, *uint64, error) {
	return readCheckpoints(ctx, f.conn, f.partitions, f.router)
}

// readCheckpoints reads each of partitions' committed checkpoint, and with router the router's, at
// envoy_fanout's leader through conn's connection of its account: the last source each passed, 0
// before any.
func readCheckpoints(ctx context.Context, conn func(stream string) *nats.Conn, partitions uint32, router bool) (map[uint32]uint64, *uint64, error) {
	client := &bus.Client{Conn: conn(fullStoreStateStream)}
	read := func(slot uint32) (uint64, error) {
		msg, err := client.LastBySubject(ctx, fullStoreStateStream, "$KV."+topology.FanoutStateBucket+"."+store.CheckpointKey(slot))
		if errors.Is(err, bus.ErrNoMessage) {
			return 0, nil
		}
		if err != nil {
			return 0, err
		}
		if nats.Header(msg.Header).Get("KV-Operation") != "" {
			return 0, nil
		}
		checkpoint, err := listenerwire.DecodeFanout[listenerwire.FanoutCheckpoint](msg.Data)
		if err != nil {
			return 0, fmt.Errorf("%s at %d: %w", store.CheckpointKey(slot), msg.Sequence, err)
		}
		return checkpoint.SourceSeq, nil
	}
	checkpoints := make(map[uint32]uint64, partitions)
	for p := range partitions {
		seq, err := read(p)
		if err != nil {
			return nil, nil, err
		}
		checkpoints[p] = seq
	}
	if !router {
		return checkpoints, nil, nil
	}
	seq, err := read(store.RouterSlot)
	if err != nil {
		return nil, nil, err
	}
	return checkpoints, &seq, nil
}

// lowestCheckpoint is the lowest of checkpoints and router, where router is set.
func lowestCheckpoint(checkpoints map[uint32]uint64, router *uint64) uint64 {
	low := uint64(math.MaxUint64)
	for _, seq := range checkpoints {
		low = min(low, seq)
	}
	if router != nil {
		low = min(low, *router)
	}
	return low
}

// countCommits counts, from now until the stop it answers, each checkpoint commit of each slot by
// the second envoy_fanout stored it in, through an ordered consumer of the checkpoint keys; stop
// answers each slot's most commits in one second, by its key's token.
func (f *fullStore) countCommits(ctx context.Context) (func() map[string]int, error) {
	js, err := jetstream.New(f.conn(fullStoreStateStream))
	if err != nil {
		return nil, err
	}
	consumer, err := js.OrderedConsumer(ctx, fullStoreStateStream, jetstream.OrderedConsumerConfig{
		FilterSubjects: []string{fullStoreCheckpoints + ">"}, DeliverPolicy: jetstream.DeliverNewPolicy})
	if err != nil {
		return nil, fmt.Errorf("full store: count the checkpoint commits: %w", err)
	}
	var mu sync.Mutex
	bySecond := map[string]map[int64]int{}
	consuming, err := consumer.Consume(func(msg jetstream.Msg) {
		meta, err := msg.Metadata()
		if err != nil {
			return
		}
		slot := strings.TrimPrefix(msg.Subject(), fullStoreCheckpoints)
		mu.Lock()
		defer mu.Unlock()
		if bySecond[slot] == nil {
			bySecond[slot] = map[int64]int{}
		}
		bySecond[slot][meta.Timestamp.Unix()]++
	})
	if err != nil {
		return nil, fmt.Errorf("full store: count the checkpoint commits: %w", err)
	}
	return func() map[string]int {
		consuming.Stop()
		mu.Lock()
		defer mu.Unlock()
		most := map[string]int{}
		for slot, seconds := range bySecond {
			for _, n := range seconds {
				most[slot] = max(most[slot], n)
			}
		}
		return most
	}, nil
}

// drain waits until hold has passed since the lowering edit and the burst is stored, sends
// ENVOY_MAILBOXES' provisioned limit back, and reads, as the raise left them, ENVOY_NOTIFICATIONS'
// last source and each partition's burst sources above the checkpoint that gates its copies. It
// then reads the committed checkpoints every fullStoreDrainPoll until each has passed that last
// source, or drainBound has passed since the raise, counting their commits meanwhile. The raise
// goes out even once ctx has ended (raise), so no run leaves the stream full.
func (f *fullStore) drain(ctx context.Context, sleep func(context.Context, time.Duration) error) (FullStoreDrain, error) {
	if err := sleep(ctx, time.Until(f.record.LoweredAt.Add(f.hold))); err != nil {
		return FullStoreDrain{}, errors.Join(err, f.raise(ctx))
	}
	commits, err := f.countCommits(ctx)
	if err != nil {
		return FullStoreDrain{}, errors.Join(err, f.raise(ctx))
	}
	defer func() {
		f.record.Commits = commits()
		m := 0
		for slot, n := range f.record.Commits {
			if (slot == "router") == f.router {
				m = max(m, n)
			}
		}
		f.record.M = &m
	}()
	if err := f.raise(ctx); err != nil {
		return FullStoreDrain{}, err
	}
	last, _, _, err := readFullStoreStream(ctx, f.conn(bus.Stream), bus.Stream)
	if err != nil {
		return FullStoreDrain{}, err
	}
	f.record.LastSource = last.LastSeq
	checkpoints, router, err := f.checkpoints(ctx)
	if err != nil {
		return FullStoreDrain{}, err
	}
	f.record.Backlog = map[string]int{}
	for p := range f.partitions {
		f.record.Backlog[strconv.FormatUint(uint64(p), 10)] = 0
	}
	for seq, partitions := range f.burst {
		for _, p := range partitions {
			gate := checkpoints[p]
			if router != nil {
				gate = *router
			}
			if seq > gate {
				f.record.Backlog[strconv.FormatUint(uint64(p), 10)]++
			}
		}
	}
	deadline := f.record.RaisedAt.Add(f.drainBound)
	for {
		d := FullStoreDrain{EndedAt: time.Now().UTC(), Checkpoints: checkpoints, Router: router}
		low := lowestCheckpoint(checkpoints, router)
		d.Finished = low >= f.record.LastSource
		if d.Finished || !d.EndedAt.Before(deadline) {
			f.record.Drain, f.record.DrainFinished = &d, d.Finished
			if !d.Finished {
				f.record.SourcesAbove = f.record.LastSource - low
			}
			return d, nil
		}
		if err := sleep(ctx, min(fullStoreDrainPoll, time.Until(deadline))); err != nil {
			return d, err
		}
		if checkpoints, router, err = f.checkpoints(ctx); err != nil {
			return d, err
		}
	}
}

// raise sends ENVOY_MAILBOXES' provisioned byte limit back, its configuration as the server answers
// it now otherwise unchanged, bounded on its own where ctx has ended.
func (f *fullStore) raise(ctx context.Context) error {
	if ctx.Err() != nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
	}
	_, config, _, err := readFullStoreStream(ctx, f.conn(native.MailboxStream), native.MailboxStream)
	if err != nil {
		return err
	}
	if err := f.setMailboxesLimit(ctx, config, f.record.MaxBytes); err != nil {
		return err
	}
	f.record.RaisedAt = new(time.Now().UTC())
	return nil
}

// guard reads both streams after the phase's settle, then traced, the sequences of ENVOY_MAILBOXES
// the replicas' traced requests deleted during the phase, and holds every sequence gone from the
// streams during it to them (fullStoreGuard), keeping the reads, the gone sequences and the
// verdict. traced is read after the streams, so a delete that took a sequence the read misses is in
// it.
func (f *fullStore) guard(ctx context.Context, traced func(context.Context) (map[uint64]bool, error)) error {
	after, err := f.readStreams(ctx)
	f.record.After = after
	if err != nil {
		return err
	}
	deletes, err := traced(ctx)
	if err != nil {
		return err
	}
	f.record.Deletes = nonNilSlice(slices.Sorted(maps.Keys(deletes)))
	gone, err := fullStoreGuard(f.record.Before, after, deletes)
	f.record.Gone = gone
	verdict := "passed"
	if err != nil {
		verdict = err.Error()
	}
	f.record.Guard = &verdict
	return err
}

// makeFillMailboxes is fill_mailboxes' maker, a native run's alone (nativeEventContext.fillMailboxes).
func makeFillMailboxes(ctx context.Context, e *EventContext, event ScheduledEvent) (record EventRecord, err error) {
	record = beginEvent(e, event)
	defer func() { record, err = finishEvent(e, record, err) }()
	if e.Native == nil {
		return record, errors.New("fill_mailboxes is a native run's event: it fills fan-out's ENVOY_MAILBOXES")
	}
	return record, e.Native.fillMailboxes(ctx, e, event, &record)
}

// nativeFill is a fill_mailboxes event whose hold, raise and drain run past its maker, beside the
// step's load: its work, the window of the replicas' traced requests opened at its start, and, once
// done closes, the drain and its error.
type nativeFill struct {
	store  *fullStore
	window *traceWindow
	done   chan struct{}
	drain  FullStoreDrain
	err    error
}

// fullStoreDuration is fill_mailboxes' positive duration parameter key.
func fullStoreDuration(params map[string]any, key string) (time.Duration, error) {
	d, err := time.ParseDuration(eventString(params, key))
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("fill_mailboxes' %s %v is not a positive duration", key, params[key])
	}
	return d, nil
}

// fillMailboxes is fill_mailboxes on a native run: it fills ENVOY_MAILBOXES and stores the burst on
// the step plan's routed subjects through publishOffered, each reaching the partitions of the
// contexts the ledger gives it (fullStore.fill), then leaves the hold, the raise and the drain
// running beside the step's load, which the schedule's actions in turn would otherwise wait on; the
// step's end awaits them (takeFill) and runs the guard after its settle (finishFill).
func (n *nativeEventContext) fillMailboxes(ctx context.Context, e *EventContext, event ScheduledEvent, record *EventRecord) error {
	w := n.work
	hold, holdErr := fullStoreDuration(event.Params, "hold")
	bound, boundErr := fullStoreDuration(event.Params, "drain_bound")
	batch, batchErr := fanoutBatch(w.oc.Run.Builds)
	if err := errors.Join(holdErr, boundErr, batchErr); err != nil {
		return err
	}
	w.native.mu.Lock()
	plan := w.native.plan
	w.native.mu.Unlock()
	partitions := w.native.run.Setup.Partitions
	f := &fullStore{conn: w.native.storeConnection, subjects: plan.routed, partitions: partitions, router: w.native.run.Setup.Layout == NativeLayoutRouter,
		batch: batch, hold: hold, drainBound: bound,
		publish: func(ctx context.Context, subject string) (uint64, error) {
			id := fmt.Sprintf("load-burst-%d", w.readID.Add(1))
			return w.publishOfferedSeq(ctx, subject, nativeSource(id, subject, "full-store burst"))
		},
		reach: func(subject string) []uint32 {
			reached := map[uint32]bool{}
			for _, r := range w.native.ledger.EligibleRecipients(StoredMessage{Subject: subject, StreamSeq: math.MaxUint64, StoredAt: time.Now()}).Recipients {
				if sid, _, ok := strings.Cut(r.ID, "/"); ok && r.Kind == RecipientSession {
					reached[native.FanoutPartition(sid, partitions)] = true
				}
			}
			return slices.Sorted(maps.Keys(reached))
		}}
	fill := &nativeFill{store: f, done: make(chan struct{})}
	if w.native.trace != nil {
		fill.window = w.native.trace.open(e.now())
	}
	err := f.fill(ctx)
	if err != nil && f.record.LoweredAt != nil {
		err = errors.Join(err, f.raise(ctx))
	}
	setFullStoreFields(record, f.record)
	if err != nil {
		if fill.window != nil {
			w.native.trace.close(fill.window, nil)
		}
		return err
	}
	go func() {
		defer close(fill.done)
		fill.drain, fill.err = f.drain(ctx, workloadSleep)
	}()
	w.native.mu.Lock()
	w.native.fill = fill
	w.native.mu.Unlock()
	return nil
}

// setFullStoreFields puts rec's fields into record's.
func setFullStoreFields(record *EventRecord, rec FullStoreRecord) {
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(workloadRaw(rec), &fields)
	for name, value := range fields {
		record.Fields[name] = value
	}
}

// takeFill is the step's fill_mailboxes event once its drain has ended, nil where the step made
// none, and the drain's error; it leaves none for a later step.
func (w *loadWorkload) takeFill(ctx context.Context) (*nativeFill, error) {
	w.native.mu.Lock()
	fill := w.native.fill
	w.native.fill = nil
	w.native.mu.Unlock()
	if fill == nil {
		return nil, nil
	}
	select {
	case <-fill.done:
		return fill, fill.err
	case <-ctx.Done():
		return fill, ctx.Err()
	}
}

// finishFill keeps, after the step's settle, the replicas' largest window counts of the phase
// begun at from (fullStoreWindowMaxima), and runs fill's guard against the sequences of
// ENVOY_MAILBOXES the replicas' traced requests deleted since the event began: once the guard has
// read the streams, it takes every request the replicas' proxies hold, those still awaiting their
// answers too, into the trace, and closes the event's window.
func (w *loadWorkload) finishFill(ctx context.Context, fill *nativeFill, from time.Time) error {
	var logs [][]byte
	for _, id := range w.startedReplicas() {
		if data, err := os.ReadFile(w.replicaLog(id)); err == nil {
			logs = append(logs, data)
		}
	}
	fill.store.record.WindowMax = fullStoreWindowMaxima(from, time.Now(), logs...)
	return fill.store.guard(ctx, func(ctx context.Context) (map[uint64]bool, error) {
		traced := map[uint64]bool{}
		if fill.window == nil {
			return traced, nil
		}
		replicas := w.startedReplicas()
		err := w.drainRequests(ctx, replicas, true)
		for _, taken := range w.native.trace.close(fill.window, replicas) {
			for _, r := range taken.Requests {
				if r.Subject == "$JS.API.STREAM.MSG.DELETE."+native.MailboxStream && r.Seq > 0 {
					traced[r.Seq] = true
				}
			}
		}
		return traced, err
	})
}
