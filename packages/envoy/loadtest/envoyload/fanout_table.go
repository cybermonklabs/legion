package envoyload

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// The phases of a native load file the table reads (README "The fan-out table"): the measured
// phases, whose records each criterion reads, and the full-store phase, which no criterion reads.
var fanoutMeasuredPhases = []string{"one-times", "ten-times"}

const fanoutFullStorePhase = "full-store"

// fanoutMaxPartitions is FANOUT_MAX_PARTITIONS, the largest partition count fan-out declares: the
// selection chooses no count above it.
const fanoutMaxPartitions = 256

// fanoutMailboxFenceDelete is the subject of fan-out's delete of a mailbox-fence version, the only
// message of ENVOY_MAILBOXES it deletes.
const fanoutMailboxFenceDelete = natsDeletePrefix + native.MailboxStream

// FanoutRun is one run the table reads: its record, and the opener of its trace, every request
// each fan-out replica sent through its delay proxies (cluster.fanout_requests), one JSON
// TracedRequest a line.
type FanoutRun struct {
	Record *EndRecord
	Trace  func() (io.ReadCloser, error)
}

// FanoutTable is the fan-out benchmark's results table: one row for each record read, of one arm,
// partition count and seed, with the raw value of each criterion and no mark applied, and the
// readings of each arm pooled across its records.
type FanoutTable struct {
	Rows []FanoutTableRow `json:"rows"`
	Arms []FanoutTableArm `json:"arms"`
}

// FanoutTableArm is an arm's readings pooled across every record of it, each partition count and
// seed: the p99 of a takeover request's round trip, from its proxy's read to its answer, over each
// survivor's requests from each kill in a phase at ten times on (takeover_requests); and the p99.9
// of the answers to fan-out's mailbox-fence deletes that each record's trace holds from the start
// to the end of each of its phases at ten times. A phase at ten times runs at scale "10" and
// climbs no margin ladder (fanoutTablePhaseRecord.tenTimes). A request no answer came for has no
// time.
type FanoutTableArm struct {
	Arm                string              `json:"arm"`
	TakeoverRoundTrip  FanoutPooledReading `json:"takeover_round_trip_p99"`
	MailboxFenceDelete FanoutPooledReading `json:"mailbox_fence_delete_answer_p999"`
}

// FanoutPooledReading is a quantile, by nearest rank, of pooled times in milliseconds, with how
// many times it is taken from. Below fanoutPooledFloor times it is short and its value null, so
// that no reader takes a short reading for a value that could pass.
type FanoutPooledReading struct {
	Count int      `json:"count"`
	MS    *float64 `json:"ms"`
	Short bool     `json:"short"`
}

// FanoutTableRow is one record's row: its run, arm, partition count and seed; each measured
// phase's values from its own record; the full-store phase's, nil where the run held none; each
// kind's largest tally outside the full-store phase that any step's read found, and each store's
// largest bytes outside it, which the retained-bytes mark reads; the longest partition takeover of
// the run's kills, nil where it made none; each kill with the state reads of its takeovers; and
// its margin rows, nil where the run climbed no margin ladder.
type FanoutTableRow struct {
	RunID         string                `json:"run_id"`
	Arm           string                `json:"arm"`
	Partitions    uint32                `json:"partitions"`
	Seed          int64                 `json:"seed"`
	Phases        []FanoutTablePhase    `json:"phases"`
	FullStore     *FanoutTableFullStore `json:"full_store"`
	Retained      []FanoutTableKind     `json:"retained"`
	RetainedBytes map[string]uint64     `json:"retained_bytes"`
	TakeoverMaxMS *float64              `json:"takeover_max_ms"`
	Kills         []FanoutTableKill     `json:"kills"`
	Margin        *FanoutTableMargin    `json:"margin"`
}

// FanoutTableMargin is a margin run's ladder as the table reads it (MarginRecord), headed by the
// ladder's step and the run's seed, so that every reading carries both labels: the count of
// partitions; o, in copies and bytes a second, beside rung 0's offered and stored copies a second
// over every partition, each divided by the count, and whether rung 0 is behind by them, storing
// under 90% of what it offered, by the rule each rung's partition 0 is read by; each rung; the
// ladder's stop and its correctness after the final drain; and why the ladder measures no margin,
// where the table sees so without a mark: rung 0 behind, or that correctness above zero or not
// read. The fresh reader applies the marks and names the margin's rung; the table names none.
type FanoutTableMargin struct {
	Step                   float64                 `json:"step"`
	Seed                   int64                   `json:"seed"`
	Partitions             uint32                  `json:"partitions"`
	OCopiesPerS            *float64                `json:"o_copies_per_s"`
	OBytesPerS             *float64                `json:"o_bytes_per_s"`
	Rung0OfferedCopiesPerS float64                 `json:"rung_0_offered_copies_per_s_over_count"`
	Rung0StoredCopiesPerS  float64                 `json:"rung_0_stored_copies_per_s_over_count"`
	Rung0Behind            bool                    `json:"rung_0_behind"`
	Rungs                  []FanoutTableMarginRung `json:"rungs"`
	Stop                   *string                 `json:"stop"`
	Correctness            *MarginCorrectness      `json:"correctness"`
	NoMargin               []string                `json:"no_margin"`
}

// FanoutTableMarginRung is one rung of a margin ladder: its raw values as the ladder recorded them;
// its hot recipient, written null where the ladder recorded none, which MarginRung's own field
// leaves out; and partition 0's sustained copies and bytes a second, what it stored in the rung's
// window but never more than the window offered it, so that a backlog an earlier rung left, which
// a window stores beside its own copies, adds nothing to the rate partition 0 sustains.
type FanoutTableMarginRung struct {
	MarginRung
	HotRecipient        *HotRecipient `json:"hot_recipient"`
	SustainedCopiesPerS float64       `json:"sustained_copies_per_s"`
	SustainedBytesPerS  float64       `json:"sustained_bytes_per_s"`
}

// FanoutTableKill is one kill of a run: its phase, the replica it killed and the role it was taken
// for, when, each partition it affected with the state reads its takeover waited for, and each
// state-read request after the kill whose key names no one partition, which the table gives to
// none.
type FanoutTableKill struct {
	Phase                      string                `json:"phase"`
	InstanceID                 string                `json:"instance_id"`
	TargetRole                 string                `json:"target_role"`
	KilledAt                   *time.Time            `json:"killed_at"`
	Partitions                 []FanoutTableTakeover `json:"partitions"`
	StateReadsOfNoOnePartition []TracedRequest       `json:"state_reads_of_no_one_partition"`
}

// FanoutTableTakeover is one partition a kill affected: the liveness keys its first copy after the
// kill waits for, its takeover's time, from the latest last renewal among them to that copy
// (PartitionTakeover), and the state read of the slot of each of those keys.
type FanoutTableTakeover struct {
	Partition  uint32                 `json:"partition"`
	WaitsFor   []string               `json:"waits_for"`
	TakeoverMS *float64               `json:"takeover_ms"`
	StateReads []FanoutTableStateRead `json:"state_reads"`
}

// FanoutTableStateRead is a slot's state read in a takeover: the survivors' requests from the kill
// on whose subjects filter or first multi_last subject names a key of the slot in envoy_fanout
// (stateReadSlot), from the first one's read to the last one's answer, or its read where no answer
// came, that time, and its share of the partition's takeover time; each null where no request read
// the slot's state.
type FanoutTableStateRead struct {
	Slot      string     `json:"slot"`
	Requests  int        `json:"requests"`
	StartedAt *time.Time `json:"started_at"`
	EndedAt   *time.Time `json:"ended_at"`
	MS        *float64   `json:"ms"`
	Share     *float64   `json:"share"`
}

// FanoutTablePhase is a measured phase's values, each from its own record alone: its window, its
// counts with the receipt latencies, the deliveries a second over its steady window, the copies
// ENVOY_MAILBOXES gained since the step before's read and those a second over the step, each
// stored kind's growth since the step before's read, the harness's stored publishes' answer times,
// the key-value write rates, the stream bytes read, each stream fan-out writes as its leader
// answered at the step's end, each replica's steady window of the step, each NATS server's
// memory.current at the step's reads and its container's CPU over the steady window, the copy lag,
// the hot recipient, null where the step recorded none, the replicas' JetStream API requests, and
// the decision trace.
type FanoutTablePhase struct {
	Name                    string                      `json:"name"`
	StartedAt               time.Time                   `json:"started_at"`
	RampEndAt               time.Time                   `json:"ramp_end_at"`
	EndedAt                 time.Time                   `json:"ended_at"`
	Counts                  StorageToReceiptSummary     `json:"counts"`
	DeliveredPerS           *float64                    `json:"delivered_per_s"`
	CopiesStored            *uint64                     `json:"copies_stored"`
	CopiesPerS              *float64                    `json:"copies_per_s"`
	Kinds                   []FanoutTableKindRate       `json:"kinds"`
	Publish                 AnswerSummary               `json:"publish"`
	KVWritesPerS            map[string]float64          `json:"kv_writes_per_s"`
	StreamBytesRead         *uint64                     `json:"stream_bytes_read"`
	StreamBytesPerDelivered *float64                    `json:"stream_bytes_per_delivered"`
	FanoutStreams           map[string]FanoutStreamRead `json:"fanout_streams"`
	Replicas                []FanoutTableReplica        `json:"replicas"`
	NATSMemory              map[string]*uint64          `json:"nats_memory_current_bytes"`
	NATSCPU                 map[string]FanoutTableCPU   `json:"nats_cpu"`
	CopyLag                 *LatencySummary             `json:"copy_lag"`
	HotRecipient            *HotRecipient               `json:"hot_recipient"`
	JetStreamAPIRequests    *PhaseAPIRequests           `json:"jetstream_api_requests"`
	DecisionTrace           *DecisionTraceRecord        `json:"decision_trace"`
}

// FanoutTableKindRate is one stored kind's growth over a measured phase's step: the count and
// bytes it gained from the step before's read of its store to this step's read of it, that
// interval, each a second, and the largest complete stored record this step's read found. A run's
// first step has no read before it: its interval runs from its phase's start, and its gains count
// every message stored since the stores were made, the run's setup included. A warm phase's step
// starts on its restored snapshot: its interval runs from its phase's start, and its gains count
// from the snapshot's read at its quiet point (warm_start.stored_kinds). A count or bytes can fall,
// as a purged key leaves a bucket.
type FanoutTableKindRate struct {
	Store     string    `json:"store"`
	Form      string    `json:"form"`
	Kind      string    `json:"kind,omitempty"`
	Count     int64     `json:"count"`
	Bytes     int64     `json:"bytes"`
	From      time.Time `json:"from"`
	To        time.Time `json:"to"`
	IntervalS float64   `json:"interval_s"`
	CountPerS *float64  `json:"count_per_s"`
	BytesPerS *float64  `json:"bytes_per_s"`
	Largest   uint64    `json:"largest"`
}

// FanoutTableCPU is a NATS server's container over a measured phase's steady window: its peak and
// mean CPU in cores.
type FanoutTableCPU struct {
	PeakCPUCores *float64 `json:"peak_cpu_cores"`
	MeanCPUCores *float64 `json:"mean_cpu_cores"`
}

// FanoutTableReplica is a replica's steady window of a measured phase's step.
type FanoutTableReplica struct {
	InstanceID      string   `json:"instance_id"`
	PeakMemoryBytes *uint64  `json:"peak_memory_bytes"`
	PeakCPUCores    *float64 `json:"peak_cpu_cores"`
	MeanCPUCores    *float64 `json:"mean_cpu_cores"`
}

// FanoutTableFullStore is what the table reads of the full-store phase: its correctness counts,
// drain_finished and the sources still above the checkpoints, its Batch, the window clause of
// each arm (each partition's largest count above its checkpoint inside the phase, the router's own
// as router, and each partition's backlog at the drain's start with the drain), M, the copy-fence
// versions stored inside it, from which F is taken, and its stored messages and keys by kind.
type FanoutTableFullStore struct {
	Counts                   StorageToReceiptSummary `json:"counts"`
	DrainFinished            bool                    `json:"drain_finished"`
	SourcesAboveCheckpoints  uint64                  `json:"sources_above_checkpoints"`
	Batch                    int                     `json:"batch"`
	WindowMaxAboveCheckpoint map[string]int          `json:"window_max_above_checkpoint"`
	BacklogAtDrain           map[string]int          `json:"backlog_at_drain"`
	Drain                    *FullStoreDrain         `json:"drain"`
	M                        *int                    `json:"m"`
	CopyFenceVersions        uint64                  `json:"copy_fence_versions"`
	Kinds                    []FanoutTableKind       `json:"kinds"`
}

// FanoutTableKind is one kind of the driver's closed list and a tally of it.
type FanoutTableKind struct {
	Store string `json:"store"`
	Form  string `json:"form"`
	Kind  string `json:"kind,omitempty"`
	KindTally
}

// fanoutTablePhaseRecord is what the table reads of a phase's record.
type fanoutTablePhaseRecord struct {
	Name    string `json:"name"`
	Step    int    `json:"step"`
	Profile struct {
		Scale *string `json:"scale"`
	} `json:"profile"`
	Events                  []string                    `json:"events"`
	StartedAt               time.Time                   `json:"started_at"`
	RampEndAt               time.Time                   `json:"ramp_end_at"`
	EndedAt                 time.Time                   `json:"ended_at"`
	Counts                  *StorageToReceiptSummary    `json:"counts"`
	Answers                 *R3Answers                  `json:"answers"`
	KVWritesPerS            map[string]float64          `json:"kv_writes_per_s"`
	StreamBytesRead         *uint64                     `json:"stream_bytes_read"`
	StreamBytesPerDelivered *float64                    `json:"stream_bytes_per_delivered"`
	FanoutStreams           map[string]FanoutStreamRead `json:"fanout_streams"`
	StoredKinds             *StoredKinds                `json:"stored_kinds"`
	CopyLag                 *LatencySummary             `json:"copy_lag"`
	HotRecipient            *HotRecipient               `json:"hot_recipient"`
	JetStreamAPIRequests    *PhaseAPIRequests           `json:"jetstream_api_requests"`
	DecisionTrace           *DecisionTraceRecord        `json:"decision_trace"`
	WarmStart               *struct {
		StoredKinds *StoredKinds `json:"stored_kinds"`
	} `json:"warm_start"`
}

// fanoutKillRecord is what the table reads of a kill_delivering_replica record: its phase, the
// replica it killed and the role it was taken for, when it killed, each partition's takeover and
// the longest, and each survivor's requests from just before the kill to the end of its wait
// (takeover_requests).
type fanoutKillRecord struct {
	Phase              *string             `json:"phase"`
	InstanceID         string              `json:"instance_id"`
	TargetRole         string              `json:"target_role"`
	KilledAt           *time.Time          `json:"killed_at"`
	PartitionTakeovers []PartitionTakeover `json:"partition_takeovers"`
	TakeoverMaxMS      *float64            `json:"partition_takeover_max_ms"`
	TakeoverRequests   []takeoverRequests  `json:"takeover_requests"`
}

// fanoutTableRecord is what the table reads of a record.
type fanoutTableRecord struct {
	runID      string
	arm        string
	partitions uint32
	seed       int64
	deciding   bool
	phases     []fanoutTablePhaseRecord
	steps      []StepRecord
	processes  []R3Process
	fill       *FullStoreRecord
	kills      []fanoutKillRecord
	control    map[string]any
	margin     *MarginRecord
}

// readFanoutTableRecord reads rec's parts the table reads, refusing a record of no native arm.
func readFanoutTableRecord(rec *EndRecord) (*fanoutTableRecord, error) {
	r := &fanoutTableRecord{runID: rec.RunID}
	if rec.Run.Effective["driver"] != DriverNative || rec.LoadSections == nil {
		return nil, errors.New("it is no native load run's record")
	}
	arm, _ := rec.Run.Effective["native"].(map[string]any)
	r.arm, _ = arm["layout"].(string)
	partitions, _ := arm["partitions"].(float64)
	seed, _ := rec.Run.Effective["seed"].(float64)
	r.partitions, r.seed, r.deciding = uint32(partitions), int64(seed), arm["deciding"] == true
	var events struct {
		Fill  []json.RawMessage  `json:"fill_mailboxes"`
		Kills []fanoutKillRecord `json:"kill_delivering_replica"`
	}
	var cluster struct {
		NativeSetup struct {
			Streams map[string]map[string]any `json:"streams"`
		} `json:"native_setup"`
	}
	for _, part := range []struct {
		name string
		raw  json.RawMessage
		v    any
	}{
		{"phases", rec.Phases, &r.phases}, {"steps", rec.Steps, &r.steps}, {"processes", rec.Processes, &r.processes},
		{"events", rec.Events, &events}, {"cluster", rec.Cluster, &cluster},
	} {
		if presentJSON(part.raw) {
			if err := json.Unmarshal(part.raw, part.v); err != nil {
				return nil, fmt.Errorf("its %s do not read: %w", part.name, err)
			}
		}
	}
	if len(events.Fill) > 0 {
		r.fill = &FullStoreRecord{}
		if err := json.Unmarshal(events.Fill[0], r.fill); err != nil {
			return nil, fmt.Errorf("its fill_mailboxes event does not read: %w", err)
		}
	}
	if presentJSON(rec.Margin) {
		r.margin = &MarginRecord{}
		if err := json.Unmarshal(rec.Margin, r.margin); err != nil {
			return nil, fmt.Errorf("its margin does not read: %w", err)
		}
	}
	r.kills = events.Kills
	r.control = cluster.NativeSetup.Streams[topology.ControlStream]
	return r, nil
}

// refusal is why the table refuses r, nil where it reads it: a record without the deciding mark;
// one whose decision trace was not observed off in a measured phase; one whose ENVOY_CONTROL, as
// the native setup read it back, allows deletes, purges or per-message TTLs, under which the claim
// check proves nothing; one whose drain finished with sources still above the checkpoints; one
// with a stored message of no kind, in or outside the full-store phase, or a step whose read of the
// stored kinds is missing or failed, which then shows none; and one whose margin record holds no
// rung 0, from which o and the reading of every rung come.
func (r *fanoutTableRecord) refusal() error {
	var errs []error
	if !r.deciding {
		errs = append(errs, errors.New("it is no deciding record: its run file does not set native.deciding"))
	}
	for _, p := range r.phases {
		if !slices.Contains(fanoutMeasuredPhases, p.Name) {
			continue
		}
		observed := "unrecorded"
		if p.DecisionTrace != nil {
			observed = p.DecisionTrace.Observed
		}
		if observed != "off" {
			errs = append(errs, fmt.Errorf("its decision trace was observed %s in the measured phase %s", observed, p.Name))
		}
	}
	for setting, deny := range map[string]bool{"deny_delete": true, "deny_purge": true, "allow_msg_ttl": false} {
		if value, _ := r.control[setting].(bool); value != deny {
			errs = append(errs, fmt.Errorf("its ENVOY_CONTROL, as the native setup read it back, allows deletes (%s %v)", setting, r.control[setting]))
		}
	}
	if r.fill != nil && r.fill.DrainFinished && r.fill.SourcesAbove > 0 {
		errs = append(errs, fmt.Errorf("drain_finished is true while %d sources stay above the committed checkpoints", r.fill.SourcesAbove))
	}
	if m := r.margin; m != nil && (len(m.Rungs) == 0 || m.Rungs[0].Rung != 0) {
		errs = append(errs, errors.New("its margin record holds no rung 0"))
	}
	for _, p := range r.phases {
		if p.StoredKinds == nil {
			errs = append(errs, fmt.Errorf("step %s/%d holds no read of the stored kinds, so it shows no message of no kind", p.Name, p.Step))
			continue
		}
		for _, s := range p.StoredKinds.Stores {
			if s.Error != nil {
				errs = append(errs, fmt.Errorf("step %s/%d's read of %s failed (%s), so it shows no message of no kind", p.Name, p.Step, s.Stream, *s.Error))
			}
			if n := s.NoKind.Inside.Count + s.NoKind.Outside.Count; n > 0 {
				errs = append(errs, fmt.Errorf("step %s/%d holds %d stored message of no kind in %s (%s)", p.Name, p.Step, n, s.Stream, strings.Join(s.NoKindSubjects, ", ")))
			}
		}
	}
	return errors.Join(errs...)
}

// FanoutBenchTable is the table of runs, one row each, in their order, with each arm's pooled
// readings in the order of its first run. It refuses every run whose record the table cannot read
// (fanoutTableRecord.refusal) or whose trace does not read whole, naming each run and why, and
// then answers no table.
func FanoutBenchTable(runs []FanoutRun) (FanoutTable, error) {
	table := FanoutTable{Rows: []FanoutTableRow{}, Arms: []FanoutTableArm{}}
	takeovers, deletes := map[string][]float64{}, map[string][]float64{}
	var errs []error
	for _, run := range runs {
		rec := run.Record
		r, err := readFanoutTableRecord(rec)
		var answered []float64
		if err == nil {
			err = errors.Join(r.refusal(), readFanoutTrace(run.Trace, func(q TracedRequest) {
				if q.Subject == fanoutMailboxFenceDelete && q.ReplyAt != nil && r.atTenTimes(q.ReadAt) {
					answered = append(answered, roundTripMS(q.ProxyRequest))
				}
			}))
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("the fan-out table refuses run %s: %w", rec.RunID, err))
			continue
		}
		table.Rows = append(table.Rows, r.row())
		if !slices.ContainsFunc(table.Arms, func(a FanoutTableArm) bool { return a.Arm == r.arm }) {
			table.Arms = append(table.Arms, FanoutTableArm{Arm: r.arm})
		}
		takeovers[r.arm] = append(takeovers[r.arm], r.takeoverRoundTrips()...)
		deletes[r.arm] = append(deletes[r.arm], answered...)
	}
	if err := errors.Join(errs...); err != nil {
		return FanoutTable{}, err
	}
	for i, arm := range table.Arms {
		table.Arms[i].TakeoverRoundTrip, table.Arms[i].MailboxFenceDelete = pooledReading(takeovers[arm.Arm], 990), pooledReading(deletes[arm.Arm], 999)
	}
	return table, nil
}

// atTenTimes reports whether at falls in one of r's phases at ten times (tenTimes), from its start
// to its end.
func (r *fanoutTableRecord) atTenTimes(at time.Time) bool {
	return slices.ContainsFunc(r.phases, func(p fanoutTablePhaseRecord) bool {
		return p.tenTimes() && !at.Before(p.StartedAt) && !at.After(p.EndedAt)
	})
}

// tenTimes reports whether p ran at ten times the profile: at scale "10", climbing no margin
// ladder, which raises a partition past it.
func (p fanoutTablePhaseRecord) tenTimes() bool {
	return p.Profile.Scale != nil && *p.Profile.Scale == "10" && !slices.Contains(p.Events, raisePartition)
}

// takeoverRoundTrips is the round trip of each request that a survivor of one of r's kills in a
// phase at ten times sent from the kill on and had answered.
func (r *fanoutTableRecord) takeoverRoundTrips() []float64 {
	var ms []float64
	for _, k := range r.kills {
		if k.Phase == nil || k.KilledAt == nil || !slices.ContainsFunc(r.phases, func(p fanoutTablePhaseRecord) bool { return p.Name == *k.Phase && p.tenTimes() }) {
			continue
		}
		for _, survivor := range k.TakeoverRequests {
			for _, q := range survivor.Requests {
				if q.ReplyAt != nil && !q.ReadAt.Before(*k.KilledAt) {
					ms = append(ms, roundTripMS(q))
				}
			}
		}
	}
	return ms
}

// roundTripMS is the milliseconds from q's read to its answer, which q has.
func roundTripMS(q ProxyRequest) float64 {
	return float64(q.ReplyAt.Sub(q.ReadAt)) / float64(time.Millisecond)
}

// fanoutPooledFloor is the fewest times R2 takes each pooled reading from: below it the reading is
// short.
const fanoutPooledFloor = 1000

// pooledReading is ms's quantile of permille per mille by nearest rank, the value at rank
// ⌈permille/1000 × n⌉, short and null below fanoutPooledFloor times. It sorts ms.
func pooledReading(ms []float64, permille int) FanoutPooledReading {
	reading := FanoutPooledReading{Count: len(ms), Short: len(ms) < fanoutPooledFloor}
	if !reading.Short {
		slices.Sort(ms)
		reading.MS = new(ms[(permille*len(ms)+999)/1000-1])
	}
	return reading
}

// readFanoutTrace hands each request of the trace open opens to each, in its order, and fails
// where the trace does not open or does not read whole.
func readFanoutTrace(open func() (io.ReadCloser, error), each func(TracedRequest)) error {
	file, err := open()
	if err != nil {
		return fmt.Errorf("its trace does not open: %w", err)
	}
	dec := json.NewDecoder(file)
	for {
		var line TracedRequest
		err := dec.Decode(&line)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return errors.Join(fmt.Errorf("its trace does not read: %w", err), file.Close())
		}
		each(line)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("its trace does not read: %w", err)
	}
	return nil
}

// row is r's row of the table.
func (r *fanoutTableRecord) row() FanoutTableRow {
	row := FanoutTableRow{RunID: r.runID, Arm: r.arm, Partitions: r.partitions, Seed: r.seed, Phases: []FanoutTablePhase{},
		Retained: []FanoutTableKind{}, RetainedBytes: map[string]uint64{}, Kills: r.killRows(), Margin: r.marginRows()}
	for _, k := range r.kills {
		if ms := k.TakeoverMaxMS; ms != nil && (row.TakeoverMaxMS == nil || *ms > *row.TakeoverMaxMS) {
			row.TakeoverMaxMS = new(*ms)
		}
	}
	var copiesBefore uint64
	var before *StoredKinds
	for _, p := range r.phases {
		// A warm phase's stores are its snapshot's, restored before it, so it grows from the
		// snapshot's read and over its own steps alone, as a run's first step grows from its start.
		if p.WarmStart != nil && p.WarmStart.StoredKinds != nil {
			copiesBefore, before = fanoutCopies(p.WarmStart.StoredKinds), &StoredKinds{Kinds: p.WarmStart.StoredKinds.Kinds}
		}
		copies := fanoutCopies(p.StoredKinds)
		if slices.Contains(fanoutMeasuredPhases, p.Name) {
			row.Phases = append(row.Phases, r.phase(p, copies-min(copies, copiesBefore), before))
		}
		copiesBefore, before = copies, p.StoredKinds
		for _, k := range p.StoredKinds.Kinds {
			i := slices.IndexFunc(row.Retained, func(o FanoutTableKind) bool { return o.Store == k.Store && o.Form == k.Form && o.Kind == k.Kind })
			if i < 0 {
				i = len(row.Retained)
				row.Retained = append(row.Retained, FanoutTableKind{Store: k.Store, Form: k.Form, Kind: k.Kind})
			}
			if k.Outside.Bytes > row.Retained[i].Bytes || k.Outside.Bytes == row.Retained[i].Bytes && k.Outside.Count > row.Retained[i].Count {
				row.Retained[i].KindTally = k.Outside
			}
		}
		stored := map[string]uint64{}
		for _, k := range p.StoredKinds.Kinds {
			stored[k.Store] += k.Outside.Bytes
		}
		for store, bytes := range stored {
			row.RetainedBytes[store] = max(row.RetainedBytes[store], bytes)
		}
		if p.Name == fanoutFullStorePhase && r.fill != nil {
			row.FullStore = r.fullStore(p)
		}
	}
	return row
}

// marginRows is the table's reading of r's margin record (FanoutTableMargin), nil where r holds
// none; refusal has seen that the record holds rung 0.
func (r *fanoutTableRecord) marginRows() *FanoutTableMargin {
	m := r.margin
	if m == nil {
		return nil
	}
	count := float64(m.Partitions)
	out := &FanoutTableMargin{Step: m.Step, Seed: r.seed, Partitions: m.Partitions, OCopiesPerS: m.OCopiesPerS, OBytesPerS: m.OBytesPerS,
		Rung0OfferedCopiesPerS: m.Rungs[0].AllOfferedCopiesPerS / count, Rung0StoredCopiesPerS: m.Rungs[0].AllStoredCopiesPerS / count,
		Rungs: []FanoutTableMarginRung{}, Stop: m.Stop, Correctness: m.Correctness, NoMargin: []string{}}
	for _, rung := range m.Rungs {
		out.Rungs = append(out.Rungs, FanoutTableMarginRung{MarginRung: rung, HotRecipient: rung.HotRecipient,
			SustainedCopiesPerS: min(rung.StoredCopiesPerS, rung.OfferedCopiesPerS), SustainedBytesPerS: min(rung.StoredBytesPerS, rung.OfferedBytesPerS)})
	}
	if out.Rung0Behind = out.Rung0StoredCopiesPerS < marginBehindShare*out.Rung0OfferedCopiesPerS; out.Rung0Behind {
		out.NoMargin = append(out.NoMargin, fmt.Sprintf("rung 0 is behind: over the count it stored %g copies a second, under %g%% of the %g it offered",
			out.Rung0StoredCopiesPerS, marginBehindShare*100, out.Rung0OfferedCopiesPerS))
	}
	switch c := m.Correctness; {
	case c == nil:
		out.NoMargin = append(out.NoMargin, "its correctness after the final drain was not read")
	case c.Lost > 0 || c.Owed > 0 || c.DeliveredTwice > 0:
		out.NoMargin = append(out.NoMargin, fmt.Sprintf("its correctness after the final drain holds %d lost, %d owed and %d twice-delivered deliveries",
			c.Lost, c.Owed, c.DeliveredTwice))
	}
	return out
}

// fanoutStateStream is topology.FanoutStateBucket's stream, whose keys a takeover's state read
// lists by subjects filter (STREAM.INFO) and reads in multi_last chunks (DIRECT.GET).
const fanoutStateStream = "KV_" + topology.FanoutStateBucket

// killRows is the row of each of r's kills (FanoutTableKill), in their order.
func (r *fanoutTableRecord) killRows() []FanoutTableKill {
	forms := fanoutStateForms()
	rows := []FanoutTableKill{}
	for _, k := range r.kills {
		row := FanoutTableKill{InstanceID: k.InstanceID, TargetRole: k.TargetRole, KilledAt: k.KilledAt, Partitions: []FanoutTableTakeover{},
			StateReadsOfNoOnePartition: []TracedRequest{}}
		if k.Phase != nil {
			row.Phase = *k.Phase
		}
		reads := map[string]*FanoutTableStateRead{}
		for _, survivor := range k.TakeoverRequests {
			for _, q := range survivor.Requests {
				key, ok := stateReadKey(q)
				if !ok || k.KilledAt != nil && q.ReadAt.Before(*k.KilledAt) {
					continue
				}
				slot, ok := stateReadSlot(forms, key)
				if !ok {
					row.StateReadsOfNoOnePartition = append(row.StateReadsOfNoOnePartition, TracedRequest{Replica: survivor.Replica, ProxyRequest: q})
					continue
				}
				end := q.ReadAt
				if q.ReplyAt != nil {
					end = *q.ReplyAt
				}
				read := reads[slot]
				if read == nil {
					read = &FanoutTableStateRead{Slot: slot, StartedAt: new(q.ReadAt), EndedAt: new(end)}
					reads[slot] = read
				}
				read.Requests++
				if q.ReadAt.Before(*read.StartedAt) {
					read.StartedAt = new(q.ReadAt)
				}
				if end.After(*read.EndedAt) {
					read.EndedAt = new(end)
				}
			}
		}
		for _, t := range k.PartitionTakeovers {
			takeover := FanoutTableTakeover{Partition: t.Partition, WaitsFor: t.WaitsFor, TakeoverMS: t.MS, StateReads: []FanoutTableStateRead{}}
			for _, slot := range t.WaitsFor {
				read := FanoutTableStateRead{Slot: slot}
				if found := reads[slot]; found != nil {
					read = *found
					read.MS = new(float64(read.EndedAt.Sub(*read.StartedAt)) / float64(time.Millisecond))
					if t.MS != nil && *t.MS > 0 {
						read.Share = new(*read.MS / *t.MS)
					}
				}
				takeover.StateReads = append(takeover.StateReads, read)
			}
			row.Partitions = append(row.Partitions, takeover)
		}
		rows = append(rows, row)
	}
	return rows
}

// stateReadKey is the key q names where q is a state read's request: the subjects filter of a
// stream info of envoy_fanout's stream, or the first multi_last subject of a direct get of it.
func stateReadKey(q ProxyRequest) (string, bool) {
	switch {
	case q.Subject == natsStreamInfo+fanoutStateStream && q.SubjectsFilter != "":
		return q.SubjectsFilter, true
	case q.Subject == natsDirectGetPrefix+fanoutStateStream && q.MultiLast != "":
		return q.MultiLast, true
	}
	return "", false
}

// fanoutStateForms is the form of each key of envoy_fanout in the driver's closed list of kinds
// (storedKindRows).
func fanoutStateForms() []string {
	var forms []string
	for _, row := range storedKindRows() {
		if row.store == fanoutStateStream {
			forms = append(forms, row.form)
		}
	}
	return forms
}

// stateReadSlot is the slot whose keys key names, a subject of envoy_fanout's stream in which *
// stands for one token and a last > for one or more: the one slot every form of forms it can match
// names (formSlot). It is false where key can match no form, or a form whose keys name no one
// slot, or keys of two slots.
func stateReadSlot(forms []string, key string) (string, bool) {
	rest, ok := strings.CutPrefix(key, "$KV."+topology.FanoutStateBucket+".")
	if !ok {
		return "", false
	}
	slot := ""
	for _, form := range forms {
		named, match := formSlot(form, rest)
		switch {
		case !match:
			continue
		case named == "", slot != "" && named != slot:
			return "", false
		}
		slot = named
	}
	return slot, slot != ""
}

// formSlot reports whether key, in which * stands for one token and a last > for one or more, can
// match a key of form, and the slot each key it matches names: the partition at form's
// <partition>, or the router's slot for a form of the router's own keys; "" where key leaves the
// partition open or form names no slot.
func formSlot(form, key string) (string, bool) {
	want, got := strings.Split(form, "."), strings.Split(key, ".")
	router := store.LivenessKey(store.RouterSlot)
	slot, open := "", false
	if slices.Contains(want, router) {
		slot = router
	}
	for i, token := range want {
		if i == len(got) {
			return "", false
		}
		switch g := got[i]; {
		case g == ">" && i == len(got)-1:
			if open || slices.Contains(want[i:], "<partition>") {
				return "", true
			}
			return slot, true
		case token == "<partition>" && g == "*":
			open = true
		case token == "<partition>":
			if n, err := strconv.ParseUint(g, 10, 32); err != nil || strconv.FormatUint(n, 10) != g {
				return "", false
			}
			slot = g
		case strings.HasPrefix(token, "<"):
			if g == "" || g == ">" {
				return "", false
			}
		case g != "*" && g != token:
			return "", false
		}
	}
	if len(got) != len(want) {
		return "", false
	}
	if open {
		return "", true
	}
	return slot, true
}

// fanoutCopies is the copies outside the full-store phase that read holds in ENVOY_MAILBOXES.
func fanoutCopies(read *StoredKinds) uint64 {
	for _, k := range read.Kinds {
		if k.Store == native.MailboxStream && k.Kind == kindCopy {
			return k.Outside.Count
		}
	}
	return 0
}

// phase is the row of measured phase p, whose step stored copies copies, and whose step before
// read the stores as before holds, nil for the run's first step.
func (r *fanoutTableRecord) phase(p fanoutTablePhaseRecord, copies uint64, before *StoredKinds) FanoutTablePhase {
	out := FanoutTablePhase{Name: p.Name, StartedAt: p.StartedAt, RampEndAt: p.RampEndAt, EndedAt: p.EndedAt, KVWritesPerS: p.KVWritesPerS,
		StreamBytesRead: p.StreamBytesRead, StreamBytesPerDelivered: p.StreamBytesPerDelivered, FanoutStreams: p.FanoutStreams,
		Replicas: []FanoutTableReplica{}, NATSMemory: map[string]*uint64{}, NATSCPU: map[string]FanoutTableCPU{}, CopyLag: p.CopyLag, HotRecipient: p.HotRecipient,
		JetStreamAPIRequests: p.JetStreamAPIRequests, DecisionTrace: p.DecisionTrace, CopiesStored: &copies, Kinds: kindRates(p, before)}
	if p.Counts != nil {
		out.Counts = *p.Counts
	}
	if p.Answers != nil {
		out.Publish = p.Answers.Publish
	}
	if steady := p.EndedAt.Sub(p.RampEndAt).Seconds(); steady > 0 {
		out.DeliveredPerS = new(float64(out.Counts.Delivered) / steady)
	}
	if span := p.EndedAt.Sub(p.StartedAt).Seconds(); span > 0 {
		out.CopiesPerS = new(float64(copies) / span)
	}
	for _, proc := range r.processes {
		if proc.ReplicaContainer != nil && proc.InstanceID != nil {
			for _, w := range proc.ReplicaContainer.Windows {
				if w.Phase == p.Name && w.Step == p.Step && w.Kind == replicaWindowSteady {
					out.Replicas = append(out.Replicas, FanoutTableReplica{InstanceID: *proc.InstanceID, PeakMemoryBytes: w.PeakMemoryBytes,
						PeakCPUCores: w.PeakCPUCores, MeanCPUCores: w.MeanCPUCores})
				}
			}
		}
		if proc.Container != nil {
			for _, w := range proc.Container.Windows {
				if w.Phase == p.Name && w.Step == p.Step && w.Kind == replicaWindowSteady {
					out.NATSCPU[proc.Name] = FanoutTableCPU{PeakCPUCores: w.PeakCPUCores, MeanCPUCores: w.MeanCPUCores}
				}
			}
		}
	}
	for _, s := range r.steps {
		if s.Phase != p.Name || s.Index != p.Step {
			continue
		}
		for _, server := range s.Servers {
			if got := out.NATSMemory[server.Server]; got == nil || server.MemoryCurrentBytes != nil && *server.MemoryCurrentBytes > *got {
				out.NATSMemory[server.Server] = server.MemoryCurrentBytes
			}
		}
	}
	return out
}

// kindRates is each kind's growth over step p (FanoutTableKindRate) from before, the step
// before's read of the stores, nil for the run's first step: from each store's read in before, or
// from p's start, to its read in p, outside the full-store phase.
func kindRates(p fanoutTablePhaseRecord, before *StoredKinds) []FanoutTableKindRate {
	type kindKey struct{ store, form, kind string }
	from, to, was := map[string]time.Time{}, map[string]time.Time{}, map[kindKey]KindTally{}
	if before != nil {
		for _, s := range before.Stores {
			from[s.Stream] = s.StartedAt
		}
		for _, k := range before.Kinds {
			was[kindKey{k.Store, k.Form, k.Kind}] = k.Outside
		}
	}
	for _, s := range p.StoredKinds.Stores {
		to[s.Stream] = s.StartedAt
	}
	rates := []FanoutTableKindRate{}
	for _, k := range p.StoredKinds.Kinds {
		start, ok := from[k.Store]
		if !ok {
			start = p.StartedAt
		}
		prior := was[kindKey{k.Store, k.Form, k.Kind}]
		rate := FanoutTableKindRate{Store: k.Store, Form: k.Form, Kind: k.Kind, Count: int64(k.Outside.Count) - int64(prior.Count),
			Bytes: int64(k.Outside.Bytes) - int64(prior.Bytes), From: start, To: to[k.Store], IntervalS: to[k.Store].Sub(start).Seconds(), Largest: k.Outside.Largest}
		if rate.IntervalS > 0 {
			rate.CountPerS, rate.BytesPerS = new(float64(rate.Count)/rate.IntervalS), new(float64(rate.Bytes)/rate.IntervalS)
		}
		rates = append(rates, rate)
	}
	return rates
}

// fullStore is the row of the full-store phase p, of r's fill_mailboxes event.
func (r *fanoutTableRecord) fullStore(p fanoutTablePhaseRecord) *FanoutTableFullStore {
	f := r.fill
	out := &FanoutTableFullStore{DrainFinished: f.DrainFinished, SourcesAboveCheckpoints: f.SourcesAbove, Batch: f.Batch,
		WindowMaxAboveCheckpoint: f.WindowMax, BacklogAtDrain: f.Backlog, Drain: f.Drain, M: f.M, Kinds: []FanoutTableKind{}}
	if p.Counts != nil {
		out.Counts = *p.Counts
	}
	for _, k := range p.StoredKinds.Kinds {
		out.Kinds = append(out.Kinds, FanoutTableKind{Store: k.Store, Form: k.Form, Kind: k.Kind, KindTally: k.Inside})
		if k.Store == bus.Stream && strings.HasPrefix(k.Form, native.CopyFencePrefix) {
			out.CopyFenceVersions += k.Inside.Count
		}
	}
	return out
}

// FanoutSelection is an arm's partition count by R2's extension rule: the count it selects, nil
// until every count the rule asks for has a verdict; the counts it asks for next, none once it is
// decided; and whether no tested count up to 128 passes.
type FanoutSelection struct {
	Selected                   *uint32  `json:"selected"`
	Next                       []uint32 `json:"next"`
	NoTestedCountUpTo128Passes bool     `json:"no_tested_count_up_to_128_passes"`
}

// The bracket of partition counts every arm runs, and the steps an arm with no passing count in
// it runs in turn up to 128.
var (
	fanoutBracket = []uint32{1, 2, 4, 8, 16, 32}
	fanoutSteps   = []uint32{40, 48, 56, 64, 80, 96, 112, 128}
)

// SelectFanoutCount is an arm's selection from verdicts, whether each count read so far passes
// the marks the run applies: the first passing count of the bracket, or where none passes the
// first passing step, each tested in turn and stopping there, then every integer between the last
// failing count below it and it, the lowest passing of those selected. Where every step fails no
// tested count up to 128 passes. A count above fanoutMaxPartitions is never selected, whatever its
// verdict.
func SelectFanoutCount(verdicts map[uint32]bool) FanoutSelection {
	missing := func(counts []uint32) []uint32 {
		var out []uint32
		for _, n := range counts {
			if _, ok := verdicts[n]; !ok {
				out = append(out, n)
			}
		}
		return out
	}
	decide := func(lastFailing, firstPassing uint32) FanoutSelection {
		var gap []uint32
		for n := lastFailing + 1; n < firstPassing; n++ {
			gap = append(gap, n)
		}
		if next := missing(gap); len(next) > 0 {
			return FanoutSelection{Next: next}
		}
		for _, n := range append(gap, firstPassing) {
			if verdicts[n] && n <= fanoutMaxPartitions {
				return FanoutSelection{Selected: &n, Next: []uint32{}}
			}
		}
		return FanoutSelection{Next: []uint32{}}
	}
	if next := missing(fanoutBracket); len(next) > 0 {
		return FanoutSelection{Next: next}
	}
	var lastFailing uint32
	for _, n := range fanoutBracket {
		if verdicts[n] {
			return decide(lastFailing, n)
		}
		lastFailing = n
	}
	for _, n := range fanoutSteps {
		pass, ok := verdicts[n]
		if !ok {
			return FanoutSelection{Next: []uint32{n}}
		}
		if pass {
			return decide(lastFailing, n)
		}
		lastFailing = n
	}
	return FanoutSelection{Next: []uint32{}, NoTestedCountUpTo128Passes: true}
}

const fanoutTableUsage = `usage: loadgen envoy-judge fanout-table <results.json>...
  or: loadgen envoy-judge fanout-table -make-record <scan|router> [-out-dir <dir>]
  or: loadgen envoy-judge fanout-table -select <verdicts.json>`

// runFanoutTableCommand is `loadgen envoy-judge fanout-table`: it writes the table of each
// results.json it names (FanoutBenchTable), each read with its trace from artifacts/ beside it
// (readFanoutRun), as JSON, and fails naming each record it refuses. -make-record writes the made
// runs of an arm and reads nothing; -select writes an arm's selection (SelectFanoutCount) from a
// JSON object of each count read so far and whether it passes.
func runFanoutTableCommand(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("envoy-judge fanout-table", flag.ContinueOnError)
	makeRecord := fs.String("make-record", "", "write the made runs of this arm, scan or router, into -out-dir, and read nothing")
	outDir := fs.String("out-dir", APIAuditControlRecordDir, "the directory -make-record writes into")
	selectFile := fs.String("select", "", "write the selection of the arm whose verdicts this JSON file holds, by count")
	if err := fs.Parse(args); err != nil {
		return err
	}
	write := func(v any) error {
		data, err := json.MarshalIndent(v, "", "  ")
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(out, "%s\n", data)
		return err
	}
	switch {
	case *makeRecord != "" && (*selectFile != "" || fs.NArg() > 0), *selectFile != "" && fs.NArg() > 0:
		return fmt.Errorf("-make-record, -select and a list of records are each refused beside another\n%s", fanoutTableUsage)
	case *makeRecord != "":
		files, err := MakeFanoutTableRecord(*outDir, *makeRecord)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(out, strings.Join(files, "\n"))
		return err
	case *selectFile != "":
		data, err := os.ReadFile(*selectFile)
		if err != nil {
			return err
		}
		var byCount map[string]bool
		if err := json.Unmarshal(data, &byCount); err != nil {
			return fmt.Errorf("%s: %w", *selectFile, err)
		}
		verdicts := map[uint32]bool{}
		for count, pass := range byCount {
			n, err := strconv.ParseUint(count, 10, 32)
			if err != nil || n == 0 {
				return fmt.Errorf("%s: %q is no partition count", *selectFile, count)
			}
			verdicts[uint32(n)] = pass
		}
		return write(SelectFanoutCount(verdicts))
	case fs.NArg() == 0:
		return fmt.Errorf("name a results.json to read\n%s", fanoutTableUsage)
	}
	var runs []FanoutRun
	for _, name := range fs.Args() {
		run, err := readFanoutRun(name)
		if err != nil {
			return err
		}
		runs = append(runs, run)
	}
	table, err := FanoutBenchTable(runs)
	if err != nil {
		return err
	}
	return write(table)
}

// readFanoutRun is the run of the results.json at file, whose trace it opens, when the table
// reads it, from artifacts/ beside file, as the artifact its cluster.fanout_requests names.
func readFanoutRun(file string) (FanoutRun, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return FanoutRun{}, err
	}
	var rec EndRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		return FanoutRun{}, fmt.Errorf("%s: %w", file, err)
	}
	var cluster struct {
		Trace *FanoutRequestTrace `json:"fanout_requests"`
	}
	if rec.LoadSections != nil && presentJSON(rec.Cluster) {
		if err := json.Unmarshal(rec.Cluster, &cluster); err != nil {
			return FanoutRun{}, fmt.Errorf("%s: its cluster does not read: %w", file, err)
		}
	}
	open := func() (io.ReadCloser, error) {
		if cluster.Trace == nil {
			return nil, errors.New("it names no trace (cluster.fanout_requests)")
		}
		path := filepath.Join(filepath.Dir(file), "artifacts", cluster.Trace.Artifact)
		f, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		unzipped, err := gzip.NewReader(f)
		if err != nil {
			return nil, errors.Join(fmt.Errorf("%s: %w", path, err), f.Close())
		}
		return gzipFile{unzipped, f}, nil
	}
	return FanoutRun{Record: &rec, Trace: open}, nil
}

// gzipFile is a gzip file read through its reader, which Close closes with the file.
type gzipFile struct {
	*gzip.Reader
	file *os.File
}

func (f gzipFile) Close() error { return errors.Join(f.Reader.Close(), f.file.Close()) }

// MakeFanoutTableRecord writes arm's made runs into dir, each record with its trace in
// dir/artifacts, gzip-compressed, and answers their paths (`loadgen envoy-judge fanout-table
// -make-record`).
func MakeFanoutTableRecord(dir, arm string) ([]string, error) {
	var files []string
	for _, run := range fanoutMadeRunNames(arm) {
		record, trace, err := fanoutTableMadeFiles(run)
		if err != nil {
			return nil, err
		}
		var zipped bytes.Buffer
		zip := gzip.NewWriter(&zipped)
		if _, err := zip.Write(trace); err != nil {
			return nil, err
		}
		if err := zip.Close(); err != nil {
			return nil, err
		}
		recordFile, traceFile := filepath.Join(dir, fanoutTableRecordFile(run)), filepath.Join(dir, "artifacts", fanoutTableTraceFile(run))
		if err := os.MkdirAll(filepath.Dir(traceFile), 0o755); err != nil {
			return nil, err
		}
		if err := errors.Join(os.WriteFile(recordFile, record, 0o644), os.WriteFile(traceFile, zipped.Bytes(), 0o644)); err != nil {
			return nil, err
		}
		files = append(files, recordFile, traceFile)
	}
	return files, nil
}
