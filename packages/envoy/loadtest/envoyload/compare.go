package envoyload

// compare.go is H10's comparison (COUNTERS.md, "The harness's own record (H9)" and "The comparison
// (H10)"): the inventory of every series the build under test serves that the comparison takes,
// each with its source outside the program (H9) and its class (H10, "Tolerances"); the rule of
// each class; the consumer restart reasons, summed and alone in an isolated window; the one owned
// exemption, the restart reasons that have no outside count; and the comparison record,
// comparison in results.json (testdata/comparison-v1.schema.json).
//
// Other files of side B add to it, never beside it: each gives its harness values (HarnessValue)
// to CompareSeries from its own source (receipts.go the split, the open receipts and the machine
// moves; binding.go R1's binding count; api_*.go the API classes; census_compare.go the census;
// binding_gauges.go the fresh contributions; owed_age.go the oldest owed age), registers the rule
// of each evidence class it owns (RegisterEvidenceClassRule), fills its section of the record
// (ComparisonRecord) and registers the reader of each clause that section decides
// (judge_counters.go, RegisterCountersClauseReader).

import (
	"bytes"
	"cmp"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/webhook"
	"github.com/sjawhar/envoy/servicedurables"
)

// ComparisonClass is a row's class: the rule its program value is held to (COUNTERS.md,
// "Tolerances"; comparison-v1's $defs.class).
type ComparisonClass string

const (
	ClassOrdinaryCounter          ComparisonClass = "ordinary-counter"
	ClassReceiptEndBound          ComparisonClass = "receipt-end-bound"
	ClassOpenGaugeBound           ComparisonClass = "open-gauge-bound"
	ClassTimeGauge                ComparisonClass = "time-gauge"
	ClassCountGauge               ComparisonClass = "count-gauge"
	ClassAckFloorPosition         ComparisonClass = "ack-floor-position"
	ClassScriptedMaximum          ComparisonClass = "scripted-maximum"
	ClassHistogramCountSum        ComparisonClass = "histogram-count-sum"
	ClassHistogramBucket          ComparisonClass = "histogram-bucket"
	ClassCommittedMaximum         ComparisonClass = "committed-maximum"
	ClassCensusCommitted          ComparisonClass = "census-committed"
	ClassCensusHistory            ComparisonClass = "census-history"
	ClassBindingFreshContribution ComparisonClass = "binding-fresh-contribution"
	ClassRequestOutsideCumulative ComparisonClass = "request-outside-cumulative"
	ClassEndpointInterval         ComparisonClass = "endpoint-interval"
	ClassDerivedBankIdentity      ComparisonClass = "derived-bank-identity"
	ClassReaderValidatedMetadata  ComparisonClass = "reader-validated-metadata"
	ClassNativeOperationEvent     ComparisonClass = "native-operation-event"
	ClassOwnHeadJSourceProof      ComparisonClass = "own-head-j-source-proof"
	ClassNoOutsideCount           ComparisonClass = "no-outside-count"
	// ClassPresenceBacklogBound is the presence backlog's class: exactly 0 while the stream holds
	// no deleted message, else at most the owed messages at or above its first sequence.
	ClassPresenceBacklogBound ComparisonClass = "presence-backlog-bound"
	// ClassOwedAge is the oldest owed age's class: each 10-second sample of a recipient state
	// within 2 s of the range or the expected age of the rule the build serves.
	ClassOwedAge ComparisonClass = "owed-age"
)

// RowVerdict is a row's verdict (comparison-v1's $defs.verdict).
type RowVerdict string

const (
	RowPass                 RowVerdict = "pass"
	RowFail                 RowVerdict = "fail"
	RowIncomplete           RowVerdict = "incomplete"
	RowNotAvailable         RowVerdict = "not_available"
	RowNotServed            RowVerdict = "not_served"
	RowNoOutsideCount       RowVerdict = "no_outside_count"
	RowInsufficientEvidence RowVerdict = "insufficient_evidence"
)

var rowVerdicts = []RowVerdict{RowPass, RowFail, RowIncomplete, RowNotAvailable, RowNotServed, RowNoOutsideCount, RowInsufficientEvidence}

// The tolerance kinds of a row (comparison-v1's series_row.tolerance.kind).
const (
	ToleranceRelative     = "relative"
	ToleranceSeconds      = "seconds"
	ToleranceObservations = "observations"
	ToleranceExact        = "exact"
	ToleranceRule         = "rule"
)

// Tolerance is the bound a row's class holds its program value to.
type Tolerance struct {
	Kind  string   `json:"kind"`
	Value *float64 `json:"value"`
}

// The bounds of H10's tolerances: 1% of a count, 2 s of a time or an age, 1 observation of a
// histogram bucket, and a largest-observation gauge read within 30 s of its scripted observation,
// inside its window, two minutes where the build sets none (maxWindowBuild).
const (
	relativeTolerance  = 0.01
	timeGaugeTolerance = 2.0
	bucketTolerance    = 1.0
	maximumReadWithin  = 30 * time.Second
	defaultMaxWindow   = 2 * time.Minute
)

// The consumer restart counter and its reason label (COUNTERS.md, "Consumer restart reasons"), and
// the sample name of a histogram's buckets.
const (
	restartSeries       = "envoy_session_consumer_restarts_total"
	restartReasonLabel  = "reason"
	histogramBucketPart = "_bucket"
)

// classOwners names the file whose rule judges each evidence class of H10A, H10B and H10C: a row
// of such a class is incomplete until that file registers its rule.
var classOwners = map[ComparisonClass]string{
	ClassCensusCommitted:          "census_compare.go",
	ClassCensusHistory:            "census_compare.go",
	ClassBindingFreshContribution: "binding_gauges.go",
	ClassRequestOutsideCumulative: "api_compare.go",
	ClassEndpointInterval:         "api_cuts.go",
	ClassDerivedBankIdentity:      "api_cuts.go",
	ClassReaderValidatedMetadata:  "api_cuts.go",
	ClassNativeOperationEvent:     "api_operations.go",
	ClassOwnHeadJSourceProof:      "api_proof.go",
	ClassOwedAge:                  "owed_age.go",
}

// classTolerance is the tolerance each class holds a row to.
func classTolerance(class ComparisonClass) Tolerance {
	switch class {
	case ClassOrdinaryCounter, ClassReceiptEndBound, ClassOpenGaugeBound, ClassCountGauge, ClassHistogramCountSum,
		ClassCommittedMaximum, ClassBindingFreshContribution:
		return Tolerance{Kind: ToleranceRelative, Value: new(relativeTolerance)}
	case ClassTimeGauge, ClassOwedAge:
		return Tolerance{Kind: ToleranceSeconds, Value: new(timeGaugeTolerance)}
	case ClassHistogramBucket:
		return Tolerance{Kind: ToleranceObservations, Value: new(bucketTolerance)}
	case ClassAckFloorPosition, ClassScriptedMaximum, ClassCensusCommitted, ClassCensusHistory, ClassPresenceBacklogBound:
		return Tolerance{Kind: ToleranceExact, Value: new(0.0)}
	}
	return Tolerance{Kind: ToleranceRule}
}

// knownClass is whether class is one of comparison-v1's classes.
func knownClass(class ComparisonClass) bool {
	switch class {
	case ClassOrdinaryCounter, ClassReceiptEndBound, ClassOpenGaugeBound, ClassTimeGauge, ClassCountGauge, ClassAckFloorPosition,
		ClassScriptedMaximum, ClassHistogramCountSum, ClassHistogramBucket, ClassCommittedMaximum, ClassNoOutsideCount, ClassPresenceBacklogBound:
		return true
	}
	_, owned := classOwners[class]
	return owned
}

// ScriptedMaximumRead is the read of a largest-observation gauge that a scripted-maximum row
// compares: the served value read right after its scripted observation completed, when the
// observation completed and the read was taken, when the profile phase started, and the gauge's
// window (maxWindowBuild; two minutes where the build sets none).
type ScriptedMaximumRead struct {
	Value          *float64      `json:"value"`
	ObservedAt     time.Time     `json:"observed_at"`
	ReadAt         time.Time     `json:"read_at"`
	ProfileStartAt time.Time     `json:"profile_start_at"`
	Window         time.Duration `json:"window"`
}

// ListenerSample is one listener generation's sample of a committed total, which every listener
// holding the committed record serves: Value nil where the scrape served none.
type ListenerSample struct {
	InstanceID string   `json:"instance_id"`
	Value      *float64 `json:"value"`
}

// SeriesEvidence is what one row compares: its class, the program's value and the harness's value
// or range, and the evidence a class needs beyond them: a scripted maximum's read, each listener's
// sample of a committed total, or the evidence of an H10A, H10B or H10C class that its registered
// rule reads.
type SeriesEvidence struct {
	Class     ComparisonClass
	Program   *float64
	Harness   *float64
	Lower     *float64
	Upper     *float64
	Maximum   *ScriptedMaximumRead
	Listeners []ListenerSample
	Extension any
}

// Judgement is a row's verdict, why, the tolerance it was held to, and the program value it
// compared: the read value of a scripted maximum and the largest listener sample of a committed
// total, else the evidence's.
type Judgement struct {
	Verdict      RowVerdict
	Reason       string
	Tolerance    Tolerance
	ProgramValue *float64
}

// EvidenceClassRule is the rule of an evidence class that another file of side B owns.
type EvidenceClassRule func(SeriesEvidence) Judgement

var (
	evidenceRulesMu sync.RWMutex
	evidenceRules   = map[ComparisonClass]EvidenceClassRule{}
)

// RegisterEvidenceClassRule registers the rule of one of the evidence classes classOwners names,
// as its owning file does at init. It panics on a class no file owns, a nil rule or a class whose
// rule is already registered.
func RegisterEvidenceClassRule(class ComparisonClass, rule EvidenceClassRule) {
	if _, owned := classOwners[class]; !owned || rule == nil {
		panic(fmt.Sprintf("evidence class %q: no file owns it, or its rule is nil", class))
	}
	evidenceRulesMu.Lock()
	defer evidenceRulesMu.Unlock()
	if _, taken := evidenceRules[class]; taken {
		panic(fmt.Sprintf("evidence class %q already has its rule", class))
	}
	evidenceRules[class] = rule
}

func evidenceRule(class ComparisonClass) (EvidenceClassRule, bool) {
	evidenceRulesMu.RLock()
	defer evidenceRulesMu.RUnlock()
	rule, ok := evidenceRules[class]
	return rule, ok
}

// JudgeSeries holds ev to its class's rule. A missing value, a missing read or a missing sample is
// incomplete, never read as zero.
func JudgeSeries(ev SeriesEvidence) Judgement {
	j := Judgement{Tolerance: classTolerance(ev.Class), ProgramValue: ev.Program}
	verdict := func(v RowVerdict, format string, args ...any) Judgement {
		j.Verdict, j.Reason = v, fmt.Sprintf(format, args...)
		return j
	}
	switch ev.Class {
	case ClassNoOutsideCount:
		return verdict(RowNoOutsideCount, "no outside count: the value is listed with its reason and compared with nothing")
	case ClassScriptedMaximum:
		return judgeScriptedMaximum(ev, j)
	case ClassCommittedMaximum:
		var largest *float64
		for _, s := range ev.Listeners {
			if s.Value != nil && (largest == nil || *s.Value > *largest) {
				largest = new(*s.Value)
			}
		}
		if largest == nil {
			return verdict(RowIncomplete, "no listener served a sample of the committed total")
		}
		j.ProgramValue = largest
		ev.Program = largest
		ev.Class = ClassOrdinaryCounter
		inner := JudgeSeries(ev)
		inner.Tolerance, inner.ProgramValue = j.Tolerance, largest
		inner.Reason = "the largest listener sample, never their sum: " + inner.Reason
		return inner
	}
	if _, owned := classOwners[ev.Class]; owned {
		if rule, ok := evidenceRule(ev.Class); ok {
			out := rule(ev)
			out.Tolerance = cmp.Or(out.Tolerance, j.Tolerance)
			return out
		}
		return verdict(RowIncomplete, "the class %s is judged by %s, which has registered no rule", ev.Class, classOwners[ev.Class])
	}
	if !knownClass(ev.Class) {
		return verdict(RowIncomplete, "no class %q", ev.Class)
	}
	if ev.Program == nil {
		return verdict(RowIncomplete, "the program served no sample")
	}
	p := *ev.Program
	if math.IsNaN(p) || math.IsInf(p, 0) {
		return verdict(RowIncomplete, "the program's value %v is no finite number", p)
	}
	switch ev.Class {
	case ClassReceiptEndBound, ClassOpenGaugeBound:
		if ev.Lower == nil || ev.Upper == nil {
			return verdict(RowIncomplete, "the harness has no lower and upper bound")
		}
		lo, hi := *ev.Lower, *ev.Upper
		switch {
		case lo > hi:
			return verdict(RowIncomplete, "the harness's lower bound %v is above its upper bound %v", lo, hi)
		case p < lo-relativeTolerance*lo:
			return verdict(RowFail, "%v is below the lower bound %v less 1%%", p, lo)
		case p > hi+relativeTolerance*hi:
			return verdict(RowFail, "%v is above the upper bound %v and 1%%", p, hi)
		}
		return verdict(RowPass, "%v lies in [%v, %v], each end within 1%%", p, lo, hi)
	case ClassPresenceBacklogBound:
		if ev.Lower == nil || ev.Upper == nil {
			return verdict(RowIncomplete, "the harness has no stream read to bound the backlog by")
		}
		lo, hi := *ev.Lower, *ev.Upper
		switch {
		case lo > hi:
			return verdict(RowIncomplete, "the harness's lower bound %v is above its upper bound %v", lo, hi)
		case hi == 0 && p != 0:
			return verdict(RowFail, "%v wait for a presence read where the stream holds no deleted message or no owed message lies at or above its first sequence: none may", p)
		case p < lo || p > hi:
			return verdict(RowFail, "%v wait for a presence read, outside [%v, %v], the owed messages at or above the stream's first sequence", p, lo, hi)
		}
		return verdict(RowPass, "%v wait for a presence read, in [%v, %v]", p, lo, hi)
	}
	if ev.Harness == nil {
		return verdict(RowIncomplete, "the harness has no value from its source")
	}
	h := *ev.Harness
	if math.IsNaN(h) || math.IsInf(h, 0) {
		return verdict(RowIncomplete, "the harness's value %v is no finite number", h)
	}
	diff := math.Abs(p - h)
	switch ev.Class {
	case ClassOrdinaryCounter, ClassCountGauge, ClassHistogramCountSum:
		if diff > relativeTolerance*math.Abs(h) {
			return verdict(RowFail, "%v differs from the harness's %v by more than 1%%", p, h)
		}
		return verdict(RowPass, "%v is within 1%% of the harness's %v", p, h)
	case ClassTimeGauge:
		if diff > timeGaugeTolerance {
			return verdict(RowFail, "%v differs from the harness's %v by more than 2 s", p, h)
		}
		return verdict(RowPass, "%v is within 2 s of the harness's %v", p, h)
	case ClassHistogramBucket:
		if diff > bucketTolerance {
			return verdict(RowFail, "the bucket's %v differs from the harness's %v by more than 1 observation", p, h)
		}
		return verdict(RowPass, "the bucket's %v is within 1 observation of the harness's %v", p, h)
	case ClassAckFloorPosition:
		if p != h {
			return verdict(RowFail, "the floor position %v is not the consumer-info floor %v", p, h)
		}
		return verdict(RowPass, "the floor position %v is the consumer-info floor", p)
	}
	return verdict(RowIncomplete, "no rule of class %s", ev.Class)
}

// judgeScriptedMaximum holds a largest-observation gauge to its scripted maximum, from the read
// taken right after the scripted observation: within 30 s of it, inside the gauge's window, and
// before the profile phase started. A final scrape never stands in for that read.
func judgeScriptedMaximum(ev SeriesEvidence, j Judgement) Judgement {
	verdict := func(v RowVerdict, format string, args ...any) Judgement {
		j.Verdict, j.Reason = v, fmt.Sprintf(format, args...)
		return j
	}
	r := ev.Maximum
	if r == nil || r.Value == nil || r.ObservedAt.IsZero() || r.ReadAt.IsZero() || r.ProfileStartAt.IsZero() {
		return verdict(RowIncomplete, "no read of the gauge right after its scripted observation")
	}
	j.ProgramValue = r.Value
	if ev.Harness == nil {
		return verdict(RowIncomplete, "the harness states no scripted maximum")
	}
	window := cmp.Or(r.Window, defaultMaxWindow)
	elapsed := r.ReadAt.Sub(r.ObservedAt)
	switch {
	case elapsed < 0:
		return verdict(RowIncomplete, "the read at %s is before the scripted observation at %s", r.ReadAt.Format(time.RFC3339Nano), r.ObservedAt.Format(time.RFC3339Nano))
	case elapsed > maximumReadWithin:
		return verdict(RowFail, "the read came %s after the scripted observation, past 30 s", elapsed)
	case elapsed >= window:
		return verdict(RowFail, "the read came %s after the scripted observation, past the gauge's %s window", elapsed, window)
	case !r.ReadAt.Before(r.ProfileStartAt):
		return verdict(RowFail, "the read at %s is not before the profile phase started at %s", r.ReadAt.Format(time.RFC3339Nano), r.ProfileStartAt.Format(time.RFC3339Nano))
	case *r.Value != *ev.Harness:
		return verdict(RowFail, "the gauge read %v, not the scripted maximum %v", *r.Value, *ev.Harness)
	}
	return verdict(RowPass, "the gauge read the scripted maximum %v, %s after its observation", *r.Value, elapsed)
}

// valueClass is whether a row of class is judged from its values alone, so the judge can compare
// them again from the record.
func valueClass(class ComparisonClass) bool {
	switch class {
	case ClassOrdinaryCounter, ClassReceiptEndBound, ClassOpenGaugeBound, ClassTimeGauge, ClassCountGauge,
		ClassAckFloorPosition, ClassHistogramCountSum, ClassHistogramBucket, ClassPresenceBacklogBound:
		return true
	}
	return false
}

// The programs whose series the comparison takes: each a directory under cmd/, as a run file's
// program names it. Dispatch's redeliver-webhooks mode is the program dispatch.
const (
	cmdListener = "listener"
	cmdDispatch = "dispatch"
	cmdMCP      = "mcp"
	cmdNatstail = "natstail"
	cmdProbe    = "envoy-probe"
)

// bankPrograms are the programs that install the JetStream API counter bank.
var bankPrograms = []string{cmdListener, cmdDispatch, cmdMCP, cmdNatstail}

// FleetReading is how the comparison reads a series across a program's generations
// (docs/architecture.md, "Delivery and traffic series", the column "Fleet reading").
type FleetReading string

const (
	FleetSum              FleetReading = "sum"
	FleetMaximum          FleetReading = "maximum"
	FleetPerProcess       FleetReading = "per_process"
	FleetCommittedMaximum FleetReading = "committed_maximum"
)

// ComparatorRow is one row of the inventory: the series of the programs it names, the label
// values it covers (none: every label set; Summed: only the row with no labels, the sum over the
// series' labels), the window it compares in, its class, its fleet reading, its source outside the
// program (H9), the reason of a row with no outside count, and the clauses its verdict serves.
type ComparatorRow struct {
	Programs []string
	Series   string
	Type     string
	Labels   map[string]string
	Summed   bool
	Window   string
	Class    ComparisonClass
	Fleet    FleetReading
	Source   string
	Reason   string
	Clauses  []string
}

func (r ComparatorRow) with(labels ...string) ComparatorRow {
	r.Labels = map[string]string{}
	for i := 0; i+1 < len(labels); i += 2 {
		r.Labels[labels[i]] = labels[i+1]
	}
	return r
}

func (r ComparatorRow) clauses(ids ...string) ComparatorRow {
	r.Clauses = ids
	return r
}

// inWindow is r for the isolated window of its restart reason.
func (r ComparatorRow) inWindow(window string) ComparatorRow {
	r.Window = window
	return r
}

// matches is whether r covers program's row of series with labels in window.
func (r ComparatorRow) matches(program, series string, labels map[string]string, window string) bool {
	if r.Series != series || r.Window != window || !slices.Contains(r.Programs, program) {
		return false
	}
	if r.Summed {
		return len(labels) == 0
	}
	for name, value := range r.Labels {
		if labels[name] != value {
			return false
		}
	}
	return true
}

func inventoryRow(programs []string, series, typ string, class ComparisonClass, fleet FleetReading, source string) ComparatorRow {
	return ComparatorRow{Programs: programs, Series: series, Type: typ, Class: class, Fleet: fleet, Source: source}
}

func listenerRow(series, typ string, class ComparisonClass, fleet FleetReading, source string) ComparatorRow {
	return inventoryRow([]string{cmdListener}, series, typ, class, fleet, source)
}

func probeRow(series, typ string, class ComparisonClass, source string) ComparatorRow {
	return inventoryRow([]string{cmdProbe}, series, typ, class, FleetSum, source)
}

// The sources of H9, as the rows name them.
const (
	srcTranscripts      = "each simulated session's transcript: its frames with their Envoy-Delivered, Envoy-Gap and Envoy-Stored-At headers and reply subjects, its registration answers and each reply it sent"
	srcOrdinaryReceipts = "the sum over all relays of the harness's ordinary receipts: each relay's first receipt of a stored message above its boundary (H10, the split; receipts.go)"
	srcHandoverReceipts = "the harness's first receipt of each stored message in each relay at or below that relay's boundary (H10, the split; receipts.go)"
	srcRefusalEvents    = "the refusal, expiry and dead-letter events the harness made, with their HTTP answers (H5)"
	srcRelayRefusals    = "the relay refusals the harness made (relay_refusal), by reason: each message it stored that a relay refused and no session read a frame of, the listener counting a relay's first refusal of a message alone"
	srcOpenEnd          = "each relay's receipts classed at its relay_end record, by the acknowledgement tap and the transcripts: open for certain to open for certain and unsure (H10, open receipts; receipts.go)"
	srcOpenGauge        = "the receipts of the relays live at each 10-second scrape, classed by the acknowledgement tap and the transcripts (H10, open receipts; receipts.go)"
	srcMachineMoves     = "the moves the harness caused and observed, each kind from the machine_id and process_id of the two relays' records (H10, moves; receipts.go)"
	srcBindingMoves     = "R1's rule applied to the bind records and the relay starts joined to them by bind_id, each record checked against the harness's reads (H10, binding moves; binding.go)"
	srcNoOtherMove      = "the harness makes and observes no move of another kind than machine and binding: 0"
	srcAwaiting         = "the frames the transcripts show sent with no receipt yet, at the scrape's time"
	srcOwedAge          = "the messages owed to each recipient state by the rule the build serves, at each 10-second sample against the harness's clock: under the framed rule those a running relay sent, from the harness's subscription on the deliver subjects joined to the relay log records, with no acknowledgement, done or removal seen; under the full rule the harness's oldest owed message where the read the sample serves lies in a window in which it did not change (owed_age.go)"
	srcPresence         = "the transcripts' owed messages and the harness's stream reads at the scrape's time: none waits while the stream holds no deleted message, else at most the owed messages above its first sequence"
	srcMissingConsumer  = "each consumer the harness deleted (restart_lost, repair_at_confirm), with its delete's answer, its deleted advisory and whether the listener logged the missing-consumer line"
	srcRestartSum       = "each session consumer's creations after its first, from the servers' consumer advisories (durables.go, SessionRestarts)"
	srcLostWindow       = "the restarts restart_lost made in the isolated lost window, each with its CREATED advisory"
	srcRepairWindow     = "the restarts repair_at_confirm made in the isolated repair window, each with its CREATED advisory"
	srcLifecycle        = "the stated events the harness made: accepted sends to unresponsive sessions with their duplicates, topic deliveries to an unresponsive session, sessions reaped at the gone horizon"
	srcDurableOutcomes  = "each machine-durable delivery and role send the harness made, with its recipients from the recipient ledger and each recipient's answer"
	srcStored           = "the independent ordered stream consumer's stored messages, by family (bus.SubjectFamily)"
	srcRecipients       = "the deliberately scripted recipient sets and the recipient ledger's eligible recipients of each stored message, by family and kind (H10B)"
	srcSizes            = "the stored size of each message the independent ordered stream consumer read, by family"
	srcScriptedMax      = "the scripted maximum, read right after its scripted observation"
	srcCensusCommitted  = "H10B: the committed record's frontier, awaited list, nonce, baseline sequence and writer time against the harness's independent stored and removal identities (census_compare.go)"
	srcCensusResets     = "H10B: the process-local increments, one winner after a record-only loss with a surviving census consumer, none after a full erasure (census_compare.go)"
	srcCensusBacklog    = "the census durable's num_pending and num_ack_pending from the harness's own consumer-info read at its own sample time (durables.go, CensusBacklog)"
	srcCensusListReads  = "the request tap's CONSUMER.LIST requests from the census holder's inbox prefix, one page each while the stream holds at most 256 consumers"
	srcRecordSequence   = "the census records the listener writes on its output, which the driver keeps as a file of its own: the highest record_seq of each lifetime"
	srcAcks             = "a subscriber to $JS.ACK.ENVOY_NOTIFICATIONS.> counting each +ACK and +TERM by durable, and the servers' MAX_DELIVERIES and MSG_TERMINATED advisories"
	srcFloorPassed      = "the stored messages matching each stand-in durable's filter between two reads of its floor, the harness acknowledging each stand-in itself (durables.go, FloorPassed)"
	srcFloorUncounted   = "the matching messages the harness's own purge removed between two floor reads; it recreates no stand-in and keeps fewer than the bound (durables.go, FloorPassed)"
	srcFloorPending     = "the stand-in durables' matching stored messages above their floors at the scrape's time"
	srcAckFloor         = "the consumer's ack_floor.stream_seq from the harness's own consumer-info read at the same settle point, the lowest of the label's durables (durables.go, AckFloorPositions)"
	srcGiveUps          = "the head-write failures the harness made, counted per envelope"
	srcAPIRequests      = "H10A: cumulative independent Q, P and D samples around one native coherent cut (api_compare.go)"
	srcAPIInterval      = "H10A: the endpoint balances of two valid cuts of one lifetime (api_cuts.go)"
	srcAPIIdentity      = "H10A: the lifetime's four identity parts against the process identity the program map records (api_cuts.go)"
	srcAPIMetadata      = "H10A: the cut's metadata against the independent host brackets (api_cuts.go)"
	srcAPIOperations    = "H10A: each scripted operation's native final result and its api-operation-settled report (api_operations.go)"
	srcWebhooks         = "the replay's own record of each delivery it sent and its answer (H13)"
	srcWebhookBodies    = "the replay's own record of each delivery's body size (H13)"
	srcCheckObservation = "the replay's own record of each check-run delivery: new, transition or repeat (H13)"
	srcRegistrations    = "the harness's registration ledger: each registration it sent with its plugin, version and resume point, and its 200 answer"
	srcDeregistrations  = "each deregistration the harness sent, with its first final status and its caller"
	srcLiveSessions     = "the registration ledger's live sessions of fresh contributing processes, with positive binding evidence under 90 s old (H10C; binding_gauges.go)"
	srcRolesHeld        = "the role ledger's roles held by fresh contributing processes' live sessions (H10C; binding_gauges.go)"
	srcStarts           = "the registration ledger's registrations that landed where no registration of the session stood"
	srcEnds             = "the harness's clean stops and the sessions reaped at the gone horizon, by how each ended"
	srcTopics           = "each admitted registration's topic count in the registration ledger, the session's agent subject among them"
	srcRoleSends        = "the harness's role ledger: each role send it made, by path and caller class (compare.go, RoleSendValues)"
	srcRelayReplies     = "each reply the sessions sent, once by word, after a forget and after a relay's end included, the edge's withheld replies left out"
	srcLogicalPublishes = "a subscriber to the stream's subjects that sees each publish attempt with its reply prefix and message id"
	srcLogicalRecords   = "the stream's stored sequences of each logical publish the subscriber saw"
	srcLogicalRetries   = "each refusal or duplicate answer the subscriber saw for a logical publish"
	srcProbeLastSend    = "the probe's output lines and the counting proxy's record of each accepted send, against the harness's clock"
	srcProbeOldest      = "the counting proxy's accepted sends and the frames on the probe session's deliver subject, against the harness's clock"
	srcProbeOverdue     = "the counting proxy's sends with no frame on the probe session's deliver subject 60 s after the send, by the harness's clock"
	srcProbeLatency     = "each send's time from the counting proxy and its receipt from the probe session's deliver subject"
	srcProbeSends       = "the counting proxy's record of each send of both of the probe's identities and its answer"
	srcProbeDuplicates  = "the subscriber to the probe's relay replies and the frames on its deliver subject: each later copy of a message already received"
	srcNoOtherOutcome   = "no outcome, word or reason outside the fixed list: 0"
)

// restartNoOutsideCount is why a restart reason's value over the whole run is compared with
// nothing (COUNTERS.md, "Consumer restart reasons").
const restartNoOutsideCount = "a relay restarts a consumer for reasons the server does not record: the reasons are compared summed against the consumer advisories, and lost and repair alone only in an isolated window the harness made"

// seriesInventory is every series the comparison takes, with its source and its class.
var seriesInventory = func() []ComparatorRow {
	outcomes := "envoy_session_delivery_outcomes_total"
	l := listenerRow
	rows := []ComparatorRow{
		l(outcomes, "counter", ClassOrdinaryCounter, FleetSum, srcTranscripts).with("outcome", "sent").clauses("counters.sent"),
		l(outcomes, "counter", ClassOrdinaryCounter, FleetSum, srcOrdinaryReceipts).with("outcome", "received").clauses("counters.delivered", "events.receipts", "probe.receipts"),
		l(outcomes, "counter", ClassOrdinaryCounter, FleetSum, srcTranscripts).with("outcome", "done").clauses("counters.completed"),
		l(outcomes, "counter", ClassOrdinaryCounter, FleetSum, srcTranscripts).with("outcome", "nak").clauses("counters.nak"),
		l(outcomes, "counter", ClassOrdinaryCounter, FleetSum, srcTranscripts).with("outcome", "redelivered"),
		l(outcomes, "counter", ClassOrdinaryCounter, FleetSum, srcRelayRefusals).with("outcome", "refused").clauses("counters.refused"),
		l(outcomes, "counter", ClassOrdinaryCounter, FleetSum, srcRefusalEvents).with("outcome", "expired").clauses("counters.expired"),
		l(outcomes, "counter", ClassOrdinaryCounter, FleetSum, srcRefusalEvents).with("outcome", "dead_letter").clauses("counters.deadletter"),
		l(outcomes, "counter", ClassOrdinaryCounter, FleetSum, srcTranscripts).with("outcome", "gap").clauses("counters.gap"),
		l(outcomes, "counter", ClassOrdinaryCounter, FleetSum, srcNoOtherOutcome).with("outcome", "other"),
		l(deliveryRefusalsSeries, "counter", ClassOrdinaryCounter, FleetSum, srcRelayRefusals).clauses("counters.refused"),
		l("envoy_session_delivery_expiries_total", "counter", ClassOrdinaryCounter, FleetSum, srcRefusalEvents).clauses("counters.expired"),
		l("envoy_session_delivery_handover_receipts_total", "counter", ClassOrdinaryCounter, FleetSum, srcHandoverReceipts).clauses("counters.handover", "events.handover", "probe.handover"),
		l("envoy_session_delivery_open_receipts_total", "counter", ClassReceiptEndBound, FleetSum, srcOpenEnd).clauses("counters.open", "events.open", "probe.open"),
		l("envoy_session_delivery_open_receipts", "gauge", ClassOpenGaugeBound, FleetSum, srcOpenGauge).clauses("counters.open", "events.open", "probe.open"),
		l("envoy_session_relay_moves_total", "counter", ClassOrdinaryCounter, FleetSum, srcMachineMoves).with("kind", "machine").clauses("counters.no-move", "events.machine-moves", "probe.moves"),
		l("envoy_session_relay_moves_total", "counter", ClassOrdinaryCounter, FleetSum, srcBindingMoves).with("kind", "binding").clauses("counters.no-move", "events.binding-rule", "probe.moves"),
		l("envoy_session_relay_moves_total", "counter", ClassOrdinaryCounter, FleetSum, srcNoOtherMove).with("kind", "other").clauses("counters.no-move", "probe.moves"),
		l("envoy_session_delivery_awaiting_receipt", "gauge", ClassCountGauge, FleetSum, srcAwaiting).clauses("counters.awaiting"),
		l("envoy_session_delivery_owed_oldest_seconds", "gauge", ClassOwedAge, FleetMaximum, srcOwedAge).clauses("counters.owed-age"),
		l("envoy_session_delivery_presence_backlog", "gauge", ClassPresenceBacklogBound, FleetSum, srcPresence),
		l("envoy_registrations_refused_total", "counter", ClassOrdinaryCounter, FleetSum, srcRefusalEvents).clauses("counters.refusal-causes"),
		l("envoy_sessions_without_consumer", "gauge", ClassCountGauge, FleetSum, srcMissingConsumer).clauses("counters.missing-consumer"),
		l("envoy_session_consumer_missing_total", "counter", ClassOrdinaryCounter, FleetSum, srcMissingConsumer).clauses("counters.missing-consumer"),
		{Programs: []string{cmdListener}, Series: restartSeries, Type: "counter", Class: ClassNoOutsideCount, Fleet: FleetSum,
			Source: "the reason the listener's relay gave; no outside source records it", Reason: restartNoOutsideCount},
		{Programs: []string{cmdListener}, Series: restartSeries, Type: "counter", Summed: true, Class: ClassOrdinaryCounter, Fleet: FleetSum,
			Source: srcRestartSum, Clauses: []string{"counters.restart"}},
		l(restartSeries, "counter", ClassOrdinaryCounter, FleetSum, srcLostWindow).with(restartReasonLabel, "lost").inWindow("lost").clauses("counters.lost-window"),
		l(restartSeries, "counter", ClassOrdinaryCounter, FleetSum, srcRepairWindow).with(restartReasonLabel, "repair").inWindow("repair").clauses("counters.repair-window"),
		l("envoy_listener_durable_outcomes_total", "counter", ClassOrdinaryCounter, FleetSum, srcDurableOutcomes),
		l("envoy_sends_unresponsive_total", "counter", ClassOrdinaryCounter, FleetSum, srcLifecycle).clauses("counters.lifecycle"),
		l("envoy_fanout_unresponsive_skipped_total", "counter", ClassOrdinaryCounter, FleetSum, srcLifecycle).clauses("counters.lifecycle"),
		l("envoy_sessions_reaped_total", "counter", ClassOrdinaryCounter, FleetSum, srcLifecycle).clauses("counters.lifecycle"),

		l("envoy_stream_messages_stored_total", "counter", ClassOrdinaryCounter, FleetSum, srcStored).clauses("recipients.families"),
		l("envoy_stream_messages_stored_total", "counter", ClassOrdinaryCounter, FleetSum, srcStored).with("family", "github").clauses("recipients.families", "recipients.webhook"),
		l("envoy_stream_messages_stored_total", "counter", ClassOrdinaryCounter, FleetSum, srcStored).with("family", "slack").clauses("recipients.families", "recipients.webhook"),
		l("envoy_stream_messages_stored_total", "counter", ClassOrdinaryCounter, FleetSum, srcStored).with("family", "dispatch").clauses("recipients.families", "recipients.outbox"),
		l("envoy_stream_messages_stored_total", "counter", ClassOrdinaryCounter, FleetSum, srcStored).with("family", "other").clauses("recipients.families", "recipients.other"),
		l("envoy_stream_message_recipients", "histogram", ClassHistogramCountSum, FleetSum, srcRecipients).clauses("recipients.scripted", "recipients.families"),
		l("envoy_stream_message_recipients_max", "gauge", ClassScriptedMaximum, FleetMaximum, srcScriptedMax).clauses("recipients.maximum"),
		l("envoy_stream_message_size_bytes", "histogram", ClassHistogramCountSum, FleetSum, srcSizes).clauses("recipients.families", "traffic.sizes"),
		l("envoy_stream_message_size_bytes_max", "gauge", ClassScriptedMaximum, FleetMaximum, srcScriptedMax).clauses("traffic.sizes"),
		l("envoy_stream_messages_uncounted_total", "counter", ClassCensusCommitted, FleetCommittedMaximum, srcCensusCommitted).clauses("recipients.committed-uncounted"),
		l("envoy_stream_census_baseline_sequence", "gauge", ClassCensusCommitted, FleetPerProcess, srcCensusCommitted).clauses("recipients.completion"),
		l("envoy_stream_census_baseline_timestamp_seconds", "gauge", ClassCensusCommitted, FleetPerProcess, srcCensusCommitted).clauses("recipients.baseline-clock"),
		l("envoy_stream_census_resets_total", "counter", ClassCensusHistory, FleetSum, srcCensusResets).clauses("recipients.record-loss", "recipients.full-erasure"),
		l("envoy_stream_census_pending", "gauge", ClassCountGauge, FleetMaximum, srcCensusBacklog),
		l("envoy_stream_census_list_reads_total", "counter", ClassOrdinaryCounter, FleetSum, srcCensusListReads),
		inventoryRow([]string{cmdListener, cmdDispatch}, "envoy_service_durable_acknowledgements_total", "counter", ClassOrdinaryCounter, FleetSum, srcAcks),
		l("envoy_service_durable_floor_passed_messages_total", "counter", ClassCommittedMaximum, FleetCommittedMaximum, srcFloorPassed),
		l("envoy_service_durable_uncounted_total", "counter", ClassCommittedMaximum, FleetCommittedMaximum, srcFloorUncounted),
		l("envoy_service_durable_pending_sequences", "gauge", ClassCountGauge, FleetMaximum, srcFloorPending),
		l("envoy_service_durable_ack_floor", "gauge", ClassAckFloorPosition, FleetMaximum, srcAckFloor),
		l("envoy_census_record_sequence_issued", "gauge", ClassCountGauge, FleetPerProcess, srcRecordSequence),
		inventoryRow([]string{cmdDispatch}, "envoy_dispatch_intake_give_ups_total", "counter", ClassOrdinaryCounter, FleetSum, srcGiveUps),

		l("envoy_webhook_deliveries_total", "counter", ClassOrdinaryCounter, FleetSum, srcWebhooks).clauses("traffic.webhooks", "traffic.hooks", "traffic.actions"),
		l("envoy_webhook_refused_total", "counter", ClassOrdinaryCounter, FleetSum, srcWebhooks).clauses("traffic.webhooks"),
		l("envoy_webhook_body_bytes", "histogram", ClassHistogramCountSum, FleetSum, srcWebhookBodies).clauses("traffic.sizes"),
		l("envoy_webhook_body_bytes_max", "gauge", ClassScriptedMaximum, FleetMaximum, srcScriptedMax).clauses("traffic.sizes"),
		l("envoy_ci_observations_total", "counter", ClassOrdinaryCounter, FleetSum, srcCheckObservation).clauses("traffic.check-observations"),
		l("envoy_registrations_total", "counter", ClassOrdinaryCounter, FleetSum, srcRegistrations).clauses("traffic.registrations", "traffic.versions", "traffic.resume"),
		l("envoy_session_deregistrations_total", "counter", ClassOrdinaryCounter, FleetSum, srcDeregistrations),
		l("envoy_live_sessions", "gauge", ClassBindingFreshContribution, FleetSum, srcLiveSessions).clauses("traffic.live-sessions", "traffic.versions", "traffic.binding-gauges"),
		l("envoy_roles_held", "gauge", ClassBindingFreshContribution, FleetSum, srcRolesHeld).clauses("traffic.roles", "traffic.binding-gauges"),
		l("envoy_session_starts_total", "counter", ClassOrdinaryCounter, FleetSum, srcStarts).clauses("traffic.session-starts"),
		l("envoy_session_ends_total", "counter", ClassOrdinaryCounter, FleetSum, srcEnds).clauses("traffic.session-ends"),
		l("envoy_session_topics", "histogram", ClassHistogramCountSum, FleetSum, srcTopics).clauses("traffic.sizes"),
		l("envoy_session_topics_max", "gauge", ClassScriptedMaximum, FleetMaximum, srcScriptedMax).clauses("traffic.sizes"),
		l("envoy_role_sends_total", "counter", ClassOrdinaryCounter, FleetSum, srcRoleSends).clauses("traffic.role-sends"),
		l("envoy_relay_replies_total", "counter", ClassOrdinaryCounter, FleetSum, srcRelayReplies).clauses("traffic.relay-replies"),
		inventoryRow([]string{cmdListener, cmdDispatch}, "envoy_logical_publishes_total", "counter", ClassOrdinaryCounter, FleetSum, srcLogicalPublishes).clauses("traffic.logical"),
		inventoryRow([]string{cmdListener, cmdDispatch}, "envoy_logical_publish_records_total", "counter", ClassOrdinaryCounter, FleetSum, srcLogicalRecords).clauses("traffic.records"),
		inventoryRow([]string{cmdListener, cmdDispatch}, "envoy_logical_publish_retries_total", "counter", ClassOrdinaryCounter, FleetSum, srcLogicalRetries).clauses("traffic.retries"),

		inventoryRow(bankPrograms, "envoy_jetstream_api_attempts_total", "counter", ClassRequestOutsideCumulative, FleetPerProcess, srcAPIRequests).clauses("traffic.api-cumulative"),
		inventoryRow(bankPrograms, "envoy_jetstream_api_answers_total", "counter", ClassRequestOutsideCumulative, FleetPerProcess, srcAPIRequests).clauses("traffic.api-cumulative"),
		inventoryRow(bankPrograms, "envoy_jetstream_api_raw_refusals_total", "counter", ClassRequestOutsideCumulative, FleetPerProcess, srcAPIRequests).clauses("traffic.api-cumulative"),
		inventoryRow(bankPrograms, "envoy_jetstream_api_unresolved_balance", "gauge", ClassEndpointInterval, FleetPerProcess, srcAPIInterval).clauses("traffic.api-interval"),
		inventoryRow(bankPrograms, "envoy_jetstream_api_cut_timestamp_seconds", "gauge", ClassReaderValidatedMetadata, FleetPerProcess, srcAPIMetadata).clauses("traffic.api-coherent"),
		inventoryRow(bankPrograms, "envoy_jetstream_api_lifetime_start_seconds", "gauge", ClassReaderValidatedMetadata, FleetPerProcess, srcAPIMetadata).clauses("traffic.api-coherent"),
		inventoryRow(bankPrograms, "envoy_jetstream_api_lifetime_id", "gauge", ClassDerivedBankIdentity, FleetPerProcess, srcAPIIdentity).clauses("traffic.api-coherent"),
		inventoryRow(bankPrograms, "envoy_jetstream_api_cut_valid", "gauge", ClassReaderValidatedMetadata, FleetPerProcess, srcAPIMetadata).clauses("traffic.api-coherent"),
		inventoryRow(bankPrograms, "envoy_jetstream_operation_outcomes_total", "counter", ClassNativeOperationEvent, FleetPerProcess, srcAPIOperations).clauses("traffic.operation-outcomes"),

		probeRow("envoy_probe_last_send_timestamp_seconds", "gauge", ClassTimeGauge, srcProbeLastSend).clauses("probe.last-send"),
		probeRow("envoy_probe_oldest_unreceived_send_timestamp_seconds", "gauge", ClassTimeGauge, srcProbeOldest).clauses("probe.oldest"),
		probeRow("envoy_probe_overdue_messages_total", "counter", ClassOrdinaryCounter, srcProbeOverdue).clauses("probe.overdue"),
		probeRow("envoy_probe_overdue_messages", "gauge", ClassCountGauge, srcProbeOverdue).clauses("probe.overdue"),
		probeRow("envoy_probe_send_to_receipt_seconds", "histogram", ClassHistogramCountSum, srcProbeLatency).clauses("probe.histogram"),
		probeRow("envoy_probe_send_to_receipt_seconds_max", "gauge", ClassScriptedMaximum, srcScriptedMax).clauses("probe.histogram"),
		probeRow("envoy_probe_sends_total", "counter", ClassOrdinaryCounter, srcProbeSends),
		probeRow("envoy_probe_duplicate_receipts_total", "counter", ClassOrdinaryCounter, srcProbeDuplicates),
	}
	if err := ValidateComparatorRows(rows); err != nil {
		panic(err)
	}
	return rows
}()

// SeriesInventory is every row of the inventory, a copy of its own.
func SeriesInventory() []ComparatorRow {
	return slices.Clone(seriesInventory)
}

// mainSeriesReason is why a series the head serves from main is no series of the two changes: main
// added it after 9c715778 in another change, and the baseline commit: baseline resolves to, the
// first parent of the delivery change's merge, serves it.
const mainSeriesReason = "served from main, which added it after 9c715778 in a change of its own; the baseline that commit: baseline resolves to, the first parent of the delivery change's merge, serves it, so the comparison takes it for neither change"

// ServedSeriesExemptions are the series the head serves that are neither change's, each with the
// reason the comparison takes no row of them.
var ServedSeriesExemptions = map[string]string{
	"envoy_role_kept_sweep_passes_total":         mainSeriesReason,
	"envoy_stopped_interests":                    mainSeriesReason,
	"envoy_interest_chunks_collected_total":      mainSeriesReason,
	"envoy_interest_reaper_deleted_total":        mainSeriesReason,
	"envoy_interest_reaper_stopped_total":        mainSeriesReason,
	"envoy_known_session_chunks_collected_total": mainSeriesReason,
	"envoy_known_session_refreshes_total":        mainSeriesReason,
	"envoy_listener_wakes_without_project_total": mainSeriesReason,
	"envoy_kv_buckets_missing":                   mainSeriesReason,
	"envoy_dispatch_nats_stream_missing":         mainSeriesReason,
	"envoy_listener_proxy_refusals_total":        mainSeriesReason,
	"envoy_webhook_ci_lane_total":                mainSeriesReason,
}

// ErrOutsideCountExemption is a row that claims no outside count where the one owned exemption does
// not reach: only the reason values of envoy_session_consumer_restarts_total may be compared with
// nothing, each with its reason.
var ErrOutsideCountExemption = errors.New("only the consumer restart reasons may have no outside count")

// ValidateComparatorRows refuses an inventory a row of which has no program, series, type, known
// class, fleet reading or source; a row of no-outside-count on any series but the consumer restart
// counter, or with no reason; and a reason on any other row. A clause a row names must be a side B
// clause of some check.
func ValidateComparatorRows(rows []ComparatorRow) error {
	var problems []error
	for _, r := range rows {
		name := r.Series
		switch {
		case len(r.Programs) == 0 || r.Series == "" || r.Source == "" || r.Fleet == "":
			problems = append(problems, fmt.Errorf("the row of %q has no program, source or fleet reading", name))
		case r.Type != "counter" && r.Type != "gauge" && r.Type != "histogram":
			problems = append(problems, fmt.Errorf("the row of %s has the type %q", name, r.Type))
		case !knownClass(r.Class):
			problems = append(problems, fmt.Errorf("the row of %s has no class %q", name, r.Class))
		case r.Class == ClassNoOutsideCount && r.Series != restartSeries:
			problems = append(problems, fmt.Errorf("%w: the row of %s", ErrOutsideCountExemption, name))
		case r.Class == ClassNoOutsideCount && r.Reason == "":
			problems = append(problems, fmt.Errorf("%w: the row of %s names no reason", ErrOutsideCountExemption, name))
		case r.Class != ClassNoOutsideCount && r.Reason != "":
			problems = append(problems, fmt.Errorf("the row of %s gives a reason but is compared", name))
		case r.Window != "" && (r.Series != restartSeries || r.Labels[restartReasonLabel] != r.Window):
			problems = append(problems, fmt.Errorf("the row of %s has the window %q, which only its own restart reason has", name, r.Window))
		}
		for _, id := range r.Clauses {
			if !sideBClause(id) {
				problems = append(problems, fmt.Errorf("the row of %s names %q, no side B clause", name, id))
			}
		}
	}
	return errors.Join(problems...)
}

// sideBClause is whether id is a side B clause of a check of the manifest.
func sideBClause(id string) bool {
	return slices.ContainsFunc(AllCheckManifests(), func(m CheckManifest) bool {
		c, ok := m.Clause(id)
		return ok && c.Side == SideB
	})
}

// histogramParts are the sample names of a histogram family's parts.
var histogramParts = []string{histogramBucketPart, "_count", "_sum"}

// LookupComparatorRow is the inventory's row of program's row of series with labels in window: a
// histogram's _bucket, _count or _sum taken by its family's row, the most specific row first. The
// class it returns is the row's, histogram-bucket for a bucket.
func LookupComparatorRow(program, series string, labels map[string]string, window string) (ComparatorRow, bool) {
	find := func(name string, labels map[string]string) (ComparatorRow, bool) {
		best, found := ComparatorRow{}, false
		for _, r := range seriesInventory {
			if r.matches(program, name, labels, window) && (!found || len(r.Labels) > len(best.Labels) || r.Summed) {
				best, found = r, true
			}
		}
		return best, found
	}
	if r, ok := find(series, labels); ok && r.Type != "histogram" {
		return r, true
	}
	for _, part := range histogramParts {
		family, ok := strings.CutSuffix(series, part)
		if !ok {
			continue
		}
		withoutLE := labels
		if part == histogramBucketPart {
			withoutLE = maps.Clone(labels)
			delete(withoutLE, "le")
		}
		if r, ok := find(family, withoutLE); ok && r.Type == "histogram" {
			if part == histogramBucketPart {
				r.Class = ClassHistogramBucket
			}
			return r, true
		}
	}
	return ComparatorRow{}, false
}

// SeriesRow is one row of comparison.series (comparison-v1's $defs.series_row): a series of a
// program, or of a generation for a reading per process, with the program's value, the harness's
// value or range, its class, its source and its verdict, zero rows included. A row of a labelled
// series with no labels is the sum over its labels.
type SeriesRow struct {
	Program       string            `json:"program"`
	InstanceID    *string           `json:"instance_id"`
	Series        string            `json:"series"`
	Labels        map[string]string `json:"labels"`
	Type          string            `json:"type"`
	Class         ComparisonClass   `json:"class"`
	Source        string            `json:"source"`
	ProgramValue  *float64          `json:"program_value"`
	HarnessValue  *float64          `json:"harness_value"`
	HarnessLower  *float64          `json:"harness_lower"`
	HarnessUpper  *float64          `json:"harness_upper"`
	BaselineValue *float64          `json:"baseline_value"`
	Exercised     bool              `json:"exercised"`
	Window        *string           `json:"window"`
	Tolerance     Tolerance         `json:"tolerance"`
	Verdict       RowVerdict        `json:"verdict"`
	Reason        *string           `json:"reason"`
	BlockedBy     []string          `json:"blocked_by"`
}

func (r SeriesRow) window() string {
	if r.Window == nil {
		return ""
	}
	return *r.Window
}

func (r SeriesRow) name() string {
	at := r.Program
	if r.InstanceID != nil {
		at += " " + *r.InstanceID
	}
	if w := r.window(); w != "" {
		at += ", window " + w
	}
	return fmt.Sprintf("%s (%s)", seriesName(r.Series, r.Labels), at)
}

// rejudge is the row's verdict from its values where its class is judged from them alone, else
// the verdict the record holds.
func (r SeriesRow) rejudge() (RowVerdict, string) {
	if !valueClass(r.Class) {
		return r.Verdict, deref(r.Reason)
	}
	j := JudgeSeries(SeriesEvidence{Class: r.Class, Program: r.ProgramValue, Harness: r.HarnessValue, Lower: r.HarnessLower, Upper: r.HarnessUpper})
	return j.Verdict, j.Reason
}

// ServedSample is one sample a program generation served at the run's final settled scrape: its
// exposition name (a histogram's _bucket, _count or _sum), labels and value, its family's type, its
// value at the baseline scrape (nil where that scrape served none: a generation started after it
// begins at zero), and for a gauge whether one of the driver's 10-second scrapes read it above
// zero.
type ServedSample struct {
	Program    string
	InstanceID string
	Series     string
	Labels     map[string]string
	Type       string
	Value      float64
	Baseline   *float64
	AboveZero  bool
}

// HarnessValue is the harness's own value of one series from its source: the program and, for a
// reading per process, the generation; the series, labels and window; the value or the range; a
// scripted maximum's read or the evidence of an evidence class. ProgramValue, where set, is the
// program value the row compares in place of the final scrape's: a window's growth, or the sum over
// a series' labels. Reason says why the source gave no value.
type HarnessValue struct {
	Program      string
	InstanceID   string
	Series       string
	Labels       map[string]string
	Window       string
	Value        *float64
	Lower        *float64
	Upper        *float64
	Maximum      *ScriptedMaximumRead
	Extension    any
	ProgramValue *float64
	Reason       string
}

func (h HarnessValue) key() string {
	return rowKey(h.Program, h.InstanceID, h.Series, h.Labels, h.Window)
}

func rowKey(program, instance, series string, labels map[string]string, window string) string {
	return program + "\x00" + instance + "\x00" + seriesName(series, labels) + "\x00" + window
}

// servedGroup is the samples of one row of the comparison: one series of one program, of one
// generation for a reading per process.
type servedGroup struct {
	row       ComparatorRow
	program   string
	instance  string
	series    string
	labels    map[string]string
	typ       string
	value     float64
	baseline  float64
	aboveZero bool
	listeners []ListenerSample
}

// CompareSeries makes comparison.series from what the build under test served and the harness's
// values. Each served sample's series must have an inventory row, be served by the baseline build
// (baselineServes) without being of the two changes, or be exempt; a served series with
// none of these is refused. The samples of each row are read by its fleet reading; a row is
// exercised where its value moved from the baseline scrape, or a gauge read above zero. A row the
// harness gave no value is incomplete; a harness value with no served series reads not_served.
func CompareSeries(served []ServedSample, baselineServed map[string][]string, harness []HarnessValue) ([]SeriesRow, error) {
	groups := map[string]*servedGroup{}
	var order []string
	var problems []error
	for _, s := range served {
		row, ok := LookupComparatorRow(s.Program, s.Series, s.Labels, "")
		if !ok {
			family := histogramFamily(s.Series, s.Type)
			if _, exempt := ServedSeriesExemptions[family]; exempt || baselineServes(baselineServed, s.Program, family) {
				continue
			}
			problems = append(problems, fmt.Errorf("%s of %s %s has no comparator row", seriesName(s.Series, s.Labels), s.Program, s.InstanceID))
			continue
		}
		instance := ""
		if row.Fleet == FleetPerProcess {
			instance = s.InstanceID
		}
		key := rowKey(s.Program, instance, s.Series, s.Labels, "")
		g, seen := groups[key]
		if !seen {
			g = &servedGroup{row: row, program: s.Program, instance: instance, series: s.Series, labels: s.Labels, typ: s.Type}
			groups[key] = g
			order = append(order, key)
		}
		base := 0.0
		if s.Baseline != nil {
			base = *s.Baseline
		}
		switch row.Fleet {
		case FleetMaximum, FleetCommittedMaximum:
			if !seen || s.Value > g.value {
				g.value = s.Value
			}
			if !seen || base > g.baseline {
				g.baseline = base
			}
		default:
			g.value += s.Value
			g.baseline += base
		}
		g.aboveZero = g.aboveZero || s.AboveZero
		g.listeners = append(g.listeners, ListenerSample{InstanceID: s.InstanceID, Value: new(s.Value)})
	}
	values := map[string]HarnessValue{}
	for _, h := range harness {
		if _, dup := values[h.key()]; dup {
			problems = append(problems, fmt.Errorf("two harness values of %s of %s", seriesName(h.Series, h.Labels), h.Program))
			continue
		}
		values[h.key()] = h
	}
	if len(problems) > 0 {
		return nil, errors.Join(problems...)
	}
	var rows []SeriesRow
	used := map[string]bool{}
	for _, key := range order {
		g := groups[key]
		h, ok := values[key]
		used[key] = ok
		row := newSeriesRow(g.row, g.program, g.instance, g.series, g.labels, "")
		row.Type = g.typ
		row.ProgramValue, row.BaselineValue = new(g.value), new(g.baseline)
		row.Exercised = g.value != g.baseline || g.typ == "gauge" && g.aboveZero
		row.judge(g.row, h, ok, SeriesEvidence{Class: row.Class, Program: row.ProgramValue, Listeners: g.listeners})
		rows = append(rows, row)
	}
	for _, key := range slices.Sorted(maps.Keys(values)) {
		if used[key] {
			continue
		}
		h := values[key]
		r, ok := LookupComparatorRow(h.Program, h.Series, h.Labels, h.Window)
		if !ok {
			problems = append(problems, fmt.Errorf("the harness gave a value of %s of %s, which has no comparator row", seriesName(h.Series, h.Labels), h.Program))
			continue
		}
		row := newSeriesRow(r, h.Program, h.InstanceID, h.Series, h.Labels, h.Window)
		if h.ProgramValue == nil && h.Maximum == nil {
			row.HarnessValue, row.HarnessLower, row.HarnessUpper = h.Value, h.Lower, h.Upper
			row.Verdict, row.Reason, row.Tolerance = RowNotServed, new("the program served no sample of the series"), classTolerance(row.Class)
		} else {
			row.ProgramValue = h.ProgramValue
			row.Exercised = h.ProgramValue != nil && *h.ProgramValue != 0 || h.Value != nil && *h.Value != 0
			row.judge(r, h, true, SeriesEvidence{Class: row.Class, Program: h.ProgramValue})
		}
		rows = append(rows, row)
	}
	if len(problems) > 0 {
		return nil, errors.Join(problems...)
	}
	return rows, nil
}

// Head-only runs start no baseline generation. These real captures retain the baseline's family
// declarations even where its counters served no samples (testdata/captured/README.md,
// "Side B's baseline capture").
//
//go:embed testdata/captured/baseline-6cece6d2/metrics/bl0a-end.prom testdata/captured/baseline-6cece6d2/metrics/bdispatch-end.prom
var baselineCaptureFiles embed.FS

var capturedBaselineServed = func() map[string]map[string]bool {
	out := map[string]map[string]bool{}
	for program, file := range map[string]string{cmdListener: "bl0a-end.prom", cmdDispatch: "bdispatch-end.prom"} {
		body, err := baselineCaptureFiles.ReadFile("testdata/captured/baseline-6cece6d2/metrics/" + file)
		if err == nil {
			out[program], err = servedSeriesOf(body)
		}
		if err != nil {
			panic(fmt.Sprintf("the baseline capture of %s: %v", program, err))
		}
	}
	return out
}()

func baselineServes(runRead map[string][]string, program, family string) bool {
	if served, ok := runRead[program]; ok {
		return slices.Contains(served, family)
	}
	// The capture mounted no GitHub route. The baseline registers this gauge only with that
	// route: cmd/listener/main.go:1572-1573 at 6cece6d2 (1282-1283 at 9c715778).
	return capturedBaselineServed[program][family] || program == cmdListener && family == "envoy_ci_legacy_records_held"
}

// histogramFamily is the family name of a sample: a histogram part's family, else its own name.
func histogramFamily(series, typ string) string {
	if typ == "histogram" {
		for _, part := range histogramParts {
			if family, ok := strings.CutSuffix(series, part); ok {
				return family
			}
		}
	}
	return series
}

func newSeriesRow(r ComparatorRow, program, instance, series string, labels map[string]string, window string) SeriesRow {
	row := SeriesRow{Program: program, Series: series, Labels: nonNilMap(maps.Clone(labels)), Type: r.Type, Class: r.Class, Source: r.Source, BlockedBy: []string{}}
	if instance != "" {
		row.InstanceID = new(instance)
	}
	if window != "" {
		row.Window = new(window)
	}
	return row
}

// judge holds the row to its class with h, the harness's value where ok: a row the harness gave
// no value, or whose source gave none with its reason, is incomplete with that reason, and a row
// of no outside count keeps its inventory row's reason.
func (r *SeriesRow) judge(inv ComparatorRow, h HarnessValue, ok bool, ev SeriesEvidence) {
	if ok {
		r.HarnessValue, r.HarnessLower, r.HarnessUpper = h.Value, h.Lower, h.Upper
		ev.Harness, ev.Lower, ev.Upper, ev.Maximum, ev.Extension = h.Value, h.Lower, h.Upper, h.Maximum, h.Extension
	}
	j := JudgeSeries(ev)
	switch {
	case r.Class == ClassNoOutsideCount:
		j.Reason = inv.Reason
	case !ok:
		j.Verdict, j.Reason = RowIncomplete, "the harness gave no value from its source"
	case h.Value == nil && h.Lower == nil && h.Upper == nil && h.Maximum == nil && h.Extension == nil && h.Reason != "":
		j.Verdict, j.Reason = RowIncomplete, h.Reason
	}
	r.Verdict, r.Tolerance, r.ProgramValue, r.Reason = j.Verdict, j.Tolerance, j.ProgramValue, nil
	if j.Reason != "" {
		r.Reason = new(j.Reason)
	}
}

// RestartWindow is one window in which the harness compares one restart reason alone: its reason,
// lost or repair; the restarts the reason's maker made in it, each with its CREATED advisory; the
// events in it other than that maker that can make a restart of the reason, which leave it not
// isolated; and the fleet's served value of the reason at the window's start and end.
type RestartWindow struct {
	Reason       string    `json:"reason"`
	From         time.Time `json:"from"`
	To           time.Time `json:"to"`
	Made         int       `json:"made"`
	Contaminants []string  `json:"contaminants"`
	ServedFrom   *float64  `json:"served_from"`
	ServedTo     *float64  `json:"served_to"`
}

// RestartEvidence is the consumer restarts as the harness saw them: the consumer advisories its
// tap took, the tap's error where it is incomplete, the fleet's served value of each reason at the
// final settled scrape and at the baseline scrape, and its isolated windows.
type RestartEvidence struct {
	Advisories []AdvisoryObservation
	TapErr     error
	Served     map[string]float64
	Baseline   map[string]float64
	Windows    []RestartWindow
}

// restartWindowMakers names the maker that alone makes each reason the harness can isolate.
var restartWindowMakers = map[string]string{"lost": restartLostEvent, "repair": repairAtConfirmEvent}

// ConsumerRestartValues is the harness's values of the consumer restart counter
// (COUNTERS.md, "Consumer restart reasons"): the restarts summed over every reason, against each
// session consumer's creations after its first from the consumer advisories; and each isolated
// window's reason alone, its growth in the window against the restarts its maker made. A window
// with another event that can make its reason is not isolated, and its comparison is incomplete. A
// window of a reason no maker alone makes, redeliver or other, is refused: those values are listed
// with no outside count.
func ConsumerRestartValues(ev RestartEvidence) ([]HarnessValue, error) {
	sum := HarnessValue{Program: cmdListener, Series: restartSeries}
	total := 0.0
	for reason, v := range ev.Served {
		total += v - ev.Baseline[reason]
	}
	sum.ProgramValue = new(total)
	switch restarts, err := SessionRestarts(ev.Advisories); {
	case ev.TapErr != nil:
		sum.Reason = "the acknowledgement tap is incomplete: " + ev.TapErr.Error()
	case err != nil:
		sum.Reason = err.Error()
	default:
		sum.Value = new(float64(restarts))
	}
	out := []HarnessValue{sum}
	seen := map[string]bool{}
	for _, w := range ev.Windows {
		if _, ok := restartWindowMakers[w.Reason]; !ok {
			return nil, fmt.Errorf("a window of the restart reason %q: only lost and repair have a window the harness alone makes", w.Reason)
		}
		if seen[w.Reason] {
			return nil, fmt.Errorf("two windows of the restart reason %s", w.Reason)
		}
		seen[w.Reason] = true
		v := HarnessValue{Program: cmdListener, Series: restartSeries, Labels: map[string]string{restartReasonLabel: w.Reason}, Window: w.Reason}
		if w.ServedFrom != nil && w.ServedTo != nil {
			v.ProgramValue = new(*w.ServedTo - *w.ServedFrom)
		}
		switch {
		case len(w.Contaminants) > 0:
			v.Reason = fmt.Sprintf("the %s window is not isolated: %s also made restarts in it", w.Reason, strings.Join(w.Contaminants, ", "))
		case v.ProgramValue == nil:
			v.Reason = fmt.Sprintf("no served value of reason %s at the %s window's start and end", w.Reason, w.Reason)
		default:
			v.Value = new(float64(w.Made))
		}
		out = append(out, v)
	}
	return out, nil
}

// CensusBacklogValue is the harness's value of envoy_stream_census_pending from its own read of
// the census durable's info, nil read for none: incomplete, never 0.
func CensusBacklogValue(read *ConsumerInfoRead) HarnessValue {
	v := HarnessValue{Program: cmdListener, Series: "envoy_stream_census_pending"}
	if read == nil {
		v.Reason = "no read of the census durable's info"
		return v
	}
	backlog, err := CensusBacklog(*read)
	if err != nil {
		v.Reason = err.Error()
		return v
	}
	v.Value = new(backlog)
	return v
}

// PresenceStreamRead is the harness's read of the notification stream at a scrape's time, which
// the presence backlog is bounded by: when it was read, the stream's first sequence and its
// num_deleted.
type PresenceStreamRead struct {
	At         time.Time `json:"at"`
	FirstSeq   uint64    `json:"first_seq"`
	NumDeleted uint64    `json:"num_deleted"`
}

// PresenceBacklogValue is the harness's bounds of envoy_session_delivery_presence_backlog
// (docs/architecture.md, "The presence observer"): exactly 0 while read shows the stream holds no
// deleted message, since every owed message at or above its first sequence is then present and no
// read waits; otherwise from 0 to the owed messages at or above the first sequence, since each cycle
// reads at most 256 of them and the rest wait. owed is the stream sequence of each message the
// transcripts show owed, one for each session it is owed to, an upper bound whether the observer
// counts reads or messages. A missing read leaves the row incomplete.
func PresenceBacklogValue(read *PresenceStreamRead, owed []uint64) HarnessValue {
	v := HarnessValue{Program: cmdListener, Series: "envoy_session_delivery_presence_backlog"}
	if read == nil {
		v.Reason = "no read of the stream's first sequence and num_deleted at the scrape's time"
		return v
	}
	upper := 0.0
	if read.NumDeleted > 0 {
		for _, seq := range owed {
			if seq >= read.FirstSeq {
				upper++
			}
		}
	}
	v.Lower, v.Upper = new(0.0), new(upper)
	return v
}

// The reasons of envoy_service_durable_uncounted_total (docs/architecture.md, "Service durables").
var floorUncountedReasons = []string{"unread", "bound", "recreated", "other"}

// FloorValues is the harness's values of the floor counting's two committed totals from counts:
// the messages each label's floor passed, and its uncounted messages, unread those its purge
// removed and 0 for each other reason, since it recreates no stand-in and keeps fewer than the
// bound.
func FloorValues(counts FloorCounts) []HarnessValue {
	var out []HarnessValue
	for _, label := range slices.Sorted(maps.Keys(counts.Passed)) {
		out = append(out, HarnessValue{Program: cmdListener, Series: "envoy_service_durable_floor_passed_messages_total",
			Labels: map[string]string{"durable": label}, Value: new(counts.Passed[label])})
		for _, reason := range floorUncountedReasons {
			v := 0.0
			if reason == "unread" {
				v = counts.Unread[label]
			}
			out = append(out, HarnessValue{Program: cmdListener, Series: "envoy_service_durable_uncounted_total",
				Labels: map[string]string{"durable": label, "reason": reason}, Value: new(v)})
		}
	}
	return out
}

// The label values of envoy_role_sends_total (cmd/listener/census_series.go, newCensusSeries):
// each path and each caller class, and other at the end of each list.
var (
	roleSendPaths   = []string{"publish", "send_mark", "core_lane", "other"}
	roleSendClasses = []string{"session", "daemon", "dispatch", "service", "shared_token", "core_unverified", "other"}
)

// harnessRoleSendClasses are the caller classes a role send the harness makes can have: a send with
// the run's shared token, and a send with a session's own credential. No harness run makes a send
// as the daemon, a service, Dispatch or any other caller.
var harnessRoleSendClasses = []string{"shared_token", "session"}

// RoleSend is one role send the harness made, as its role ledger keeps it: the path it took, its
// caller class and the caller its request names.
type RoleSend struct {
	At          time.Time `json:"at"`
	Instance    string    `json:"instance"`
	Path        string    `json:"path"`
	CallerClass string    `json:"caller_class"`
	Caller      string    `json:"caller"`
}

// RoleSendValues is the harness's value of envoy_role_sends_total for every path and caller class
// from its role ledger: the sends it made of each, 0 for each it made none of. A send of a class the
// harness makes none of, or of no path of the list, is refused.
func RoleSendValues(sends []RoleSend) ([]HarnessValue, error) {
	counts := map[[2]string]float64{}
	var problems []error
	for _, s := range sends {
		if !slices.Contains(harnessRoleSendClasses, s.CallerClass) || !slices.Contains(roleSendPaths[:len(roleSendPaths)-1], s.Path) {
			problems = append(problems, fmt.Errorf("the role send of %s by path %q has the caller class %q, which no harness run makes", s.Caller, s.Path, s.CallerClass))
			continue
		}
		counts[[2]string{s.Path, s.CallerClass}]++
	}
	if len(problems) > 0 {
		return nil, errors.Join(problems...)
	}
	var out []HarnessValue
	for _, path := range roleSendPaths {
		for _, class := range roleSendClasses {
			out = append(out, HarnessValue{Program: cmdListener, Series: "envoy_role_sends_total",
				Labels: map[string]string{"path": path, "caller": class}, Value: new(counts[[2]string{path, class}])})
		}
	}
	return out, nil
}

// roleSendCallerMessage is the message of the listener's role-send log line
// (cmd/listener/census_series.go, censusSeries.roleSend).
const roleSendCallerMessage = "listener role send caller"

// RoleSendLine is one role-send log line a listener wrote: its time, the logger's machine id and
// instance, the line's path, caller class and caller, and the byte offset of the line in the output
// it was read from.
type RoleSendLine struct {
	Time        time.Time `json:"time"`
	MachineID   string    `json:"machine_id"`
	Instance    string    `json:"instance"`
	Path        string    `json:"path"`
	CallerClass string    `json:"caller_class"`
	Caller      string    `json:"caller"`
	Offset      int64     `json:"offset"`
}

// ParseRoleSendLog reads the role-send lines of a listener's output, one JSON object a line: each
// line whose msg is the role-send caller line, which must name its path, caller class and caller,
// with its byte offset in data. Another line is skipped; a role-send line that does not read is an
// error.
func ParseRoleSendLog(data []byte) ([]RoleSendLine, error) {
	var out []RoleSendLine
	for n, offset := 1, 0; offset < len(data); n++ {
		end := bytes.IndexByte(data[offset:], '\n')
		if end < 0 {
			end = len(data) - offset
		}
		text, at := bytes.TrimSpace(data[offset:offset+end]), int64(offset)
		offset += end + 1
		if len(text) == 0 || text[0] != '{' {
			continue
		}
		var line struct {
			Msg string `json:"msg"`
			RoleSendLine
		}
		if err := json.Unmarshal(text, &line); err != nil {
			if bytes.Contains(text, []byte(roleSendCallerMessage)) {
				return nil, fmt.Errorf("line %d: a role-send line that does not read: %w", n, err)
			}
			continue
		}
		if line.Msg != roleSendCallerMessage {
			continue
		}
		if line.Path == "" || line.CallerClass == "" || line.Time.IsZero() {
			return nil, fmt.Errorf("line %d: a role-send line names no time, path or caller class", n)
		}
		line.Offset = at
		out = append(out, line.RoleSendLine)
	}
	return out, nil
}

// names is whether l is the line of send s: its path, caller class and caller, written by the
// listener generation s was sent to where both name one.
func (l RoleSendLine) names(s RoleSend) bool {
	return l.Path == s.Path && l.CallerClass == s.CallerClass && l.Caller == s.Caller && (s.Instance == "" || l.Instance == "" || l.Instance == s.Instance)
}

// RoleSendMatch is one role send the harness made, with the log line matched to it, nil for none,
// and its verdict.
type RoleSendMatch struct {
	RoleSend
	Line    *RoleSendLine `json:"line"`
	Verdict RowVerdict    `json:"verdict"`
}

// judge is the send's verdict and why it does not pass: incomplete where it names no path or caller
// class, a fail where no line, or a line of another send, is matched to it.
func (m RoleSendMatch) judge() (RowVerdict, string) {
	switch {
	case m.Path == "" || m.CallerClass == "":
		return RowIncomplete, fmt.Sprintf("the role send of caller %q names no path or caller class", m.Caller)
	case m.Line == nil:
		return RowFail, fmt.Sprintf("the role send of caller %q (%s) by path %s has no log line naming it", m.Caller, m.CallerClass, m.Path)
	case !m.Line.names(m.RoleSend):
		return RowFail, fmt.Sprintf("the role send of caller %q (%s) by path %s is matched to the line of caller %q (%s) by path %s at offset %d of %s",
			m.Caller, m.CallerClass, m.Path, m.Line.Caller, m.Line.CallerClass, m.Line.Path, m.Line.Offset, m.Line.Instance)
	}
	return RowPass, ""
}

// RoleSendLog is comparison.role_sends, the listeners' role-send lines held to the harness's role
// ledger (COUNTERS.md, H9, "The log line of each role send that names its caller"): whether every
// listener output the lines were read from is complete, each send the harness made with its matched
// line, each line no send is matched to, and the verdict.
type RoleSendLog struct {
	LogComplete    bool            `json:"log_complete"`
	Sends          []RoleSendMatch `json:"sends"`
	UnmatchedLines []RoleSendLine  `json:"unmatched_lines"`
	Verdict        RowVerdict      `json:"verdict"`
}

// RoleSendLogRecord matches each role send the harness made to one line of lines, in order, and
// judges the comparison; logComplete is whether every listener output the lines were read from is
// complete.
func RoleSendLogRecord(sends []RoleSend, lines []RoleSendLine, logComplete bool) RoleSendLog {
	used := make([]bool, len(lines))
	log := RoleSendLog{LogComplete: logComplete, Sends: make([]RoleSendMatch, 0, len(sends)), UnmatchedLines: []RoleSendLine{}}
	for _, s := range sends {
		m := RoleSendMatch{RoleSend: s}
		for i, l := range lines {
			if !used[i] && l.names(s) {
				used[i], m.Line = true, new(l)
				break
			}
		}
		m.Verdict, _ = m.judge()
		log.Sends = append(log.Sends, m)
	}
	for i, l := range lines {
		if !used[i] {
			log.UnmatchedLines = append(log.UnmatchedLines, l)
		}
	}
	log.Verdict, _ = log.judge()
	return log
}

// judge is the comparison's verdict from its sends and lines, and why it does not pass:
// incomplete where an output the lines came from is incomplete, since a missing line is then no
// evidence, or where it holds no send; else the worst of its sends, and a fail for each line no
// send is matched to.
func (l RoleSendLog) judge() (RowVerdict, []string) {
	if !l.LogComplete {
		return RowIncomplete, []string{"a listener output the role-send lines were read from is incomplete, so a missing line is no evidence"}
	}
	if len(l.Sends) == 0 {
		return RowIncomplete, []string{"the record holds no role send the harness made"}
	}
	verdict, problems := RowPass, []string(nil)
	worse := func(v RowVerdict, problem string) {
		if v == RowPass {
			return
		}
		if v == RowFail || verdict == RowPass {
			verdict = v
		}
		problems = append(problems, problem)
	}
	for _, m := range l.Sends {
		worse(m.judge())
	}
	type key struct{ path, class, caller string }
	unmatched := map[key]int{}
	for _, line := range l.UnmatchedLines {
		unmatched[key{line.Path, line.CallerClass, line.Caller}]++
	}
	for _, k := range slices.SortedFunc(maps.Keys(unmatched), func(a, b key) int {
		return cmp.Or(cmp.Compare(a.path, b.path), cmp.Compare(a.class, b.class), cmp.Compare(a.caller, b.caller))
	}) {
		worse(RowFail, fmt.Sprintf("%d log line(s) name caller %q (%s) by path %s, of which the harness made no send", unmatched[k], k.caller, k.class, k.path))
	}
	return verdict, problems
}

// CompareRoleSendLog holds the listener's role-send lines to the harness's role ledger, every
// output read whole: each send the harness made has one line of its path, caller class and caller,
// and each line is of a send the harness made. It answers why the comparison does not pass, none
// where it passes.
func CompareRoleSendLog(sends []RoleSend, lines []RoleSendLine) []string {
	_, problems := RoleSendLogRecord(sends, lines, true).judge()
	return problems
}

// minuteReadings are the per-minute readings of h-v-counters (Verification, h-v-counters; COUNTERS.md,
// "The comparison record"), each with the clause it decides, the served series whose increase over
// a minute it reads, summed over the listeners, and the harness's source: the messages stored, by
// family; delivered; refused; delivered again, naks and copies sent again; and dead-lettered.
var minuteReadings = []minuteReadingSpec{
	{"stored", "counters.minute-stored", "envoy_stream_messages_stored_total{family}", "the independent ordered stream consumer's messages stored in the window, by family"},
	{"delivered", "counters.minute-delivered", `envoy_session_delivery_outcomes_total{outcome="received"}`, "the harness's ordinary receipts in the window (H10, the split; receipts.go)"},
	{"refused", "counters.minute-refused", `envoy_session_delivery_outcomes_total{outcome="refused"}`, "the relay refusals the harness made in the window (relay_refusal): each message it stored in the window that a relay refused and no session read a frame of"},
	{"again", "counters.minute-again", `envoy_session_delivery_outcomes_total{outcome=~"nak|redelivered"}`, "the sessions' naks in the window and the frames their own subscriptions received in it with an Envoy-Delivered above 1 (DriverRecord.Arrivals)"},
	{"deadletter", "counters.minute-deadletter", `envoy_session_delivery_outcomes_total{outcome="dead_letter"}`, "the dead letters the harness made in the window"},
}

// The relay refusal reasons of envoy_session_delivery_refusals_total
// (cmd/listener/delivery_outcomes.go, deliveryRefusalReasons): a frame too large to relay, and
// each verdict the edge withholds a frame for; the label also takes other.
const deliveryRefusalsSeries = "envoy_session_delivery_refusals_total"

var relayRefusalReasons = []string{"too_large", "not_in_project", "project_not_held", "ambiguous_key", "prototype_key", "dispatch_project_unread", "answer_unknown"}

// minuteReadingSpec is one per-minute reading: its name, its clause, the served series it reads and
// the harness's source.
type minuteReadingSpec struct{ reading, clause, served, source string }

// minuteReadingIndex is reading's index in minuteReadings, -1 for none.
func minuteReadingIndex(reading string) int {
	return slices.IndexFunc(minuteReadings, func(r minuteReadingSpec) bool { return r.reading == reading })
}

// MinuteReading is one minute window of one per-minute reading of h-v-counters
// (comparison.minutes[]): the reading, the window's start and end, the labels (a stored reading's
// family), the harness's source, the served increase over the window summed over the listeners,
// the harness's count of its own events in the window, the class and tolerance, and the verdict.
type MinuteReading struct {
	Reading      string            `json:"reading"`
	From         time.Time         `json:"from"`
	To           time.Time         `json:"to"`
	Labels       map[string]string `json:"labels"`
	Source       string            `json:"source"`
	ProgramValue *float64          `json:"program_value"`
	HarnessValue *float64          `json:"harness_value"`
	Class        ComparisonClass   `json:"class"`
	Tolerance    Tolerance         `json:"tolerance"`
	Verdict      RowVerdict        `json:"verdict"`
	Reason       *string           `json:"reason"`
}

// NewMinuteReading is reading's window from from to to, with labels, the served increase program
// and the harness's count harness, judged as an ordinary counter: within 1%.
func NewMinuteReading(reading string, from, to time.Time, labels map[string]string, program, harness *float64) MinuteReading {
	m := MinuteReading{Reading: reading, From: from, To: to, Labels: nonNilMap(maps.Clone(labels)), ProgramValue: program, HarnessValue: harness,
		Class: ClassOrdinaryCounter, Tolerance: classTolerance(ClassOrdinaryCounter)}
	if i := minuteReadingIndex(reading); i >= 0 {
		m.Source = minuteReadings[i].source
	}
	verdict, reason := m.judge()
	m.Verdict, m.Reason = verdict, new(reason)
	return m
}

// judge is the window's verdict from its values and why: incomplete for no known reading, a window
// that ends at or before it starts, or a value missing; else the served increase within 1% of the
// harness's count.
func (m MinuteReading) judge() (RowVerdict, string) {
	switch {
	case minuteReadingIndex(m.Reading) < 0:
		return RowIncomplete, fmt.Sprintf("no per-minute reading %q", m.Reading)
	case !m.To.After(m.From):
		return RowIncomplete, "the window ends at or before it starts"
	}
	j := JudgeSeries(SeriesEvidence{Class: ClassOrdinaryCounter, Program: m.ProgramValue, Harness: m.HarnessValue})
	return j.Verdict, j.Reason
}

func (m MinuteReading) name() string {
	return fmt.Sprintf("the %s minute from %s%s", m.Reading, m.From.Format(time.RFC3339), seriesName("", m.Labels))
}

// The rules that pass a label value of a series the phase with more sessions added.
const (
	// RuleDeclared: the value is in the metric's declared list, `other` included.
	RuleDeclared = "declared"
	// RuleOffered: the label is kept whole, with no list, and the harness offered the value in both
	// phases, from the run's own script.
	RuleOffered = "offered"
	// RuleBucket: the label is a histogram bucket's `le`, whose bounds the histogram declares.
	RuleBucket = "bucket"
	// RuleNone: no rule passes the value.
	RuleNone = "none"
)

// labelDecl is how the cardinality comparison takes one label's values: a fixed list, or kept
// whole, whose values only the harness's offer in both phases declares.
type labelDecl struct {
	values    []string
	keptWhole bool
}

// fixedLabel is a label of the metrics package's fixed kinds, whose values are values and `other`
// for a value outside them (metrics.Other).
func fixedLabel(values ...string) labelDecl {
	if !slices.Contains(values, "other") {
		values = append(slices.Clone(values), "other")
	}
	return labelDecl{values: values}
}

// listedLabel is a label of a plain counter, gauge set or histogram, which takes no `other`: its
// values are exactly the list in code its callers pass.
func listedLabel(values ...string) labelDecl {
	return labelDecl{values: values}
}

var labelKeptWhole = labelDecl{keptWhole: true}

// apiCodes is the code label of the JetStream API answers and operation outcomes, as the pinned
// catalogue lists it: none, each err_code 10002 to 10228 of nats-server v2.15.1's schema, the
// DIRECT.GET statuses and other.
func apiCodes() []string {
	codes := []string{"none"}
	for code := 10002; code <= 10228; code++ {
		codes = append(codes, strconv.Itoa(code))
	}
	return append(codes, "404", "408", "412", "413", "500", "other")
}

// declaredLabels is each metric the head serves (the served-series files, and Dispatch's series of
// docs/architecture.md's "Delivery and traffic series") with its labels' declarations: the pinned
// catalogue's values for the JetStream API series (internal/bus/testdata/jetstream-api-catalogue.json),
// the table's own lists for the other series it names, the lists in code the table names
// (bus.SubjectFamilies, servicedurables.Values, the refusal causes of "Registration refusals", the
// delivery statuses of the table above it, internal/webhook's action list), and for a series the
// table does not name the list in code its callers pass. A label with no list in code is kept
// whole. A metric with no labels has an empty map.
var declaredLabels = func() map[string]map[string]labelDecl {
	families := fixedLabel(bus.SubjectFamilies()...)
	durables := fixedLabel(servicedurables.Values()...)
	recipientKinds := fixedLabel("session", "role", "service_durable")
	route, path := labelKeptWhole, fixedLabel("direct", "role")
	deliveryStatus := fixedLabel("delivered", "skipped", "dedupe", "kept", "failed", "handed_off", "wake_reported", "unresponsive", "wake_left_to_shared")
	keptResult := listedLabel("stored", "refused")
	producer := fixedLabel("listener_publish", "listener_send", "webhook", "dispatch_outbox")
	apiFamily := fixedLabel(apiFamilies...)
	apiCaller, rawCaller := fixedLabel(append([]string{"none"}, apiRawCallers...)...), fixedLabel(apiRawCallers...)
	origin, code := fixedLabel(apiOrigins...), fixedLabel(apiCodes()...)
	none := map[string]labelDecl{}
	return map[string]map[string]labelDecl{
		"envoy_session_delivery_outcomes_total":             {"outcome": fixedLabel("sent", "received", "done", "nak", "redelivered", "refused", "expired", "dead_letter", "gap")},
		deliveryRefusalsSeries:                              {"reason": fixedLabel(relayRefusalReasons...)},
		"envoy_session_delivery_expiries_total":             {"reason": fixedLabel("kept_hour", "stream_removed", "session_gone")},
		"envoy_session_delivery_handover_receipts_total":    none,
		"envoy_session_delivery_open_receipts_total":        none,
		"envoy_session_delivery_open_receipts":              none,
		"envoy_session_relay_moves_total":                   {"kind": fixedLabel("machine", "binding")},
		"envoy_session_delivery_awaiting_receipt":           none,
		"envoy_session_delivery_owed_oldest_seconds":        {"recipient_state": fixedLabel("live", "unresponsive")},
		"envoy_session_delivery_presence_backlog":           none,
		"envoy_registrations_refused_total":                 {"cause": fixedLabel(slices.Sorted(maps.Keys(refusalMakers))...)},
		"envoy_sessions_without_consumer":                   none,
		"envoy_session_consumer_missing_total":              none,
		"envoy_session_consumer_restarts_total":             {"reason": fixedLabel("redeliver", "lost", "repair")},
		"envoy_listener_durable_outcomes_total":             {"delivery_status": deliveryStatus},
		"envoy_stream_messages_stored_total":                {"family": families},
		"envoy_stream_message_recipients":                   {"family": families, "kind": recipientKinds},
		"envoy_stream_message_recipients_max":               {"family": families, "kind": recipientKinds},
		"envoy_stream_message_size_bytes":                   {"family": families},
		"envoy_stream_message_size_bytes_max":               {"family": families},
		"envoy_stream_messages_uncounted_total":             none,
		"envoy_stream_census_baseline_sequence":             none,
		"envoy_stream_census_baseline_timestamp_seconds":    none,
		"envoy_stream_census_resets_total":                  none,
		"envoy_stream_census_pending":                       none,
		"envoy_stream_census_list_reads_total":              none,
		"envoy_service_durable_acknowledgements_total":      {"durable": durables, "outcome": fixedLabel("acked", "terminal")},
		"envoy_dispatch_intake_give_ups_total":              {"durable": durables},
		"envoy_service_durable_floor_passed_messages_total": {"durable": durables},
		"envoy_service_durable_uncounted_total":             {"durable": durables, "reason": fixedLabel("unread", "bound", "recreated")},
		"envoy_service_durable_pending_sequences":           none,
		"envoy_service_durable_ack_floor":                   {"durable": durables},
		"envoy_census_record_sequence_issued":               none,
		"envoy_jetstream_api_lifetime_id":                   {"part": fixedLabel("0", "1", "2", "3")},
		"envoy_jetstream_api_lifetime_start_seconds":        none,
		"envoy_webhook_deliveries_total": {"route": route, "event": labelKeptWhole, "hook": labelKeptWhole,
			"action": fixedLabel(append(webhook.ListedActions(), "none")...),
			"result": fixedLabel("published", "ci_recorded", "ignored", "refused", "failed")},
		"envoy_webhook_refused_total":         {"route": route, "reason": fixedLabel("missing_headers", "invalid_signature")},
		"envoy_webhook_body_bytes":            {"route": route},
		"envoy_webhook_body_bytes_max":        {"route": route},
		"envoy_ci_observations_total":         {"outcome": fixedLabel("new", "transition", "repeat")},
		"envoy_registrations_total":           {"plugin": labelKeptWhole, "plugin_version": labelKeptWhole, "resume": fixedLabel("yes", "no")},
		"envoy_session_deregistrations_total": {"result": fixedLabel("deleted", "kept_another_instance", "kept_later_registration", "kept_lost_race", "refused", "unavailable", "abandoned"), "caller": fixedLabel("daemon_clean_stop", "session")},
		"envoy_live_sessions":                 {"plugin": labelKeptWhole, "plugin_version": labelKeptWhole},
		"envoy_roles_held":                    none,
		"envoy_session_starts_total":          none,
		"envoy_session_ends_total":            {"how": fixedLabel("clean_stop", "reaped")},
		"envoy_session_topics":                none,
		"envoy_session_topics_max":            none,
		"envoy_role_sends_total":              {"path": fixedLabel(roleSendPaths...), "caller": fixedLabel(roleSendClasses...)},
		"envoy_relay_replies_total":           {"word": fixedLabel("received", "progress", "done", "nak")},
		"envoy_logical_publishes_total":       {"producer": producer, "transport": fixedLabel("core", "jetstream")},
		"envoy_logical_publish_records_total": {"producer": producer},
		"envoy_logical_publish_retries_total": {"producer": producer},
		"envoy_jetstream_api_attempts_total":  {"family": apiFamily, "origin": origin, "caller": apiCaller},
		"envoy_jetstream_api_answers_total":   {"family": apiFamily, "origin": origin, "caller": apiCaller, "code": code},
		"envoy_jetstream_api_raw_refusals_total": {"family": apiFamily, "caller": rawCaller,
			"cause": fixedLabel("draining", "max_payload", "reconnect_buffer")},
		"envoy_jetstream_operation_outcomes_total": {"caller": rawCaller, "kind": fixedLabel("api", "publish"),
			"outcome": fixedLabel("success", "coded_error", "returned_error"), "code": code},
		"envoy_jetstream_api_unresolved_balance":               {"family": apiFamily},
		"envoy_jetstream_api_cut_timestamp_seconds":            none,
		"envoy_jetstream_api_cut_valid":                        none,
		"envoy_probe_last_send_timestamp_seconds":              {"path": path},
		"envoy_probe_oldest_unreceived_send_timestamp_seconds": {"path": path},
		"envoy_probe_overdue_messages_total":                   {"path": path},
		"envoy_probe_overdue_messages":                         {"path": path},
		"envoy_probe_send_to_receipt_seconds":                  {"path": path},
		"envoy_probe_send_to_receipt_seconds_max":              {"path": path},
		"envoy_probe_sends_total":                              {"path": path, "result": fixedLabel("accepted", "refused", "failed")},
		"envoy_probe_duplicate_receipts_total":                 {"path": path},
		// The listener's series the docs' table does not name, each with the labels its callers
		// pass (cmd/listener): a credential of apiauth.go's list and the route a request reached;
		// a message's envelope source and topic prefix (metrics.TopicPrefix), neither from a list;
		// a delivery attempt's status; a kept copy's keeper (keptCopyKeptBy) and staleness; a dead
		// letter's or expiry notice's result; an old-form name's kind (internal/store's
		// countLegacy); the process's machine id; an identity token issuer (issuer_health.go); and
		// the webhook route path the body budget refused (internal/webhook's BodyBudget).
		"envoy_listener_requests_total": {"credential": listedLabel("shared_token", "none", "none_broker_token", "oidc", "google", "broker"),
			"path": labelKeptWhole},
		"envoy_messages_received_total":         {"source": labelKeptWhole, "topic_prefix": labelKeptWhole},
		"envoy_delivery_duration_seconds":       {"delivery_status": deliveryStatus},
		"envoy_role_kept_expired_total":         {"kept_by": listedLabel("listener", "dispatch_outbox", "dispatch_keep_for"), "stale": listedLabel("true", "false")},
		"envoy_role_dead_letters_total":         {"result": keptResult},
		"envoy_role_kept_expiry_notices_total":  {"result": keptResult},
		"envoy_listener_legacy_subjects_total":  {"kind": listedLabel("interest", "role", "role_read")},
		"envoy_listener_start_time_seconds":     {"machine": labelKeptWhole},
		"envoy_listener_oidc_issuer_discovered": {"issuer": listedLabel("cluster", "google")},
		"envoy_kv_buckets_missing":              none,
		"envoy_webhook_body_refused_total":      {"path": labelKeptWhole},
		"envoy_listener_proxy_refusals_total":   {"path": labelKeptWhole},
		"envoy_listener_wakes_without_project_total": {"kind": listedLabel("role_message", "agent_message", "followed_topic"),
			"cause": listedLabel("not_a_legion_role", "no_entry", "unread")},
		"envoy_webhook_ci_lane_total": {"event": listedLabel("workflow_job", "workflow_run"), "action": labelKeptWhole,
			"result": listedLabel("stored", "duplicate", "marker", "refused", "in_process", "failed")},
		"envoy_active_interests":                              none,
		"envoy_active_sessions":                               none,
		"envoy_fanout_unresponsive_skipped_total":             none,
		"envoy_interest_chunks_collected_total":               none,
		"envoy_interest_reaper_deleted_total":                 none,
		"envoy_interest_reaper_stopped_total":                 none,
		"envoy_known_session_chunks_collected_total":          none,
		"envoy_known_session_refreshes_total":                 none,
		"envoy_messages_naked_total":                          none,
		"envoy_role_claim_repair_completed_timestamp_seconds": none,
		"envoy_role_claim_repair_put_back":                    none,
		"envoy_role_claim_repair_took_out":                    none,
		"envoy_role_forwards_outstanding":                     none,
		"envoy_role_kept_expired_unaccounted_total":           none,
		"envoy_role_kept_sweep_hold_age_seconds":              none,
		"envoy_role_kept_sweep_passes_total":                  none,
		"envoy_role_kept_sweep_walked_total":                  none,
		"envoy_role_kept_undecodable_total":                   none,
		"envoy_role_lane_slow_consumers":                      none,
		"envoy_sends_unresponsive_total":                      none,
		"envoy_session_messages_stored_after_last_seen_total": none,
		"envoy_sessions_reaped_total":                         none,
		"envoy_stopped_interests":                             none,
		// Dispatch's series of its own, which no served-series file lists and the head capture's
		// Dispatch answers: a publish failure's reason and a held role forward's holder state
		// (internal/dispatch/outbox), a result write's named role (held), and the CSP report
		// route's directive of CSP Level 3, format and refusal reason (internal/dispatch/routes).
		"envoy_dispatch_outbox_publish_failures_total":            {"reason": listedLabel("denied", "refused", "unanswered", "holder", "failed")},
		"envoy_dispatch_outbox_role_forwards_held_total":          {"holder_state": listedLabel("unresponsive", "undated", "unresolved")},
		"envoy_dispatch_result_roles_named_total":                 {"held": listedLabel("yes", "no")},
		"envoy_dispatch_csp_reports_total":                        {"directive": fixedLabel(cspDirectives...), "format": listedLabel("csp-report", "reports+json")},
		"envoy_dispatch_csp_reports_refused_total":                {"reason": listedLabel("content_type", "too_large", "not_a_report", "rate")},
		"envoy_dispatch_agent_frame_relay_seconds":                none,
		"envoy_dispatch_delivery_accept_seconds":                  none,
		"envoy_dispatch_document_replacements_unguarded_total":    none,
		"envoy_dispatch_file_replacements_unguarded_total":        none,
		"envoy_dispatch_search_record_failures_total":             none,
		"envoy_dispatch_mention_sends_held":                       none,
		"envoy_dispatch_mention_send_held_oldest_seconds":         none,
		"envoy_dispatch_outbox_fallback_copies_held":              none,
		"envoy_dispatch_outbox_fallback_copy_held_oldest_seconds": none,
		"envoy_dispatch_question_blocks_cache_bytes":              none,
		"envoy_dispatch_question_blocks_cache_entries":            none,
	}
}()

// cspDirectives are the directive names of CSP Level 3, the values the CSP report counter's
// directive takes besides other (internal/dispatch/routes' cspDirectives, unexported).
var cspDirectives = []string{
	"base-uri", "child-src", "connect-src", "default-src", "fenced-frame-src", "font-src", "form-action",
	"frame-ancestors", "frame-src", "img-src", "manifest-src", "media-src", "object-src", "prefetch-src",
	"require-trusted-types-for", "script-src", "script-src-attr", "script-src-elem", "style-src",
	"style-src-attr", "style-src-elem", "trusted-types", "webrtc", "worker-src",
}

// CardinalityOffered is one label kept whole of one metric, with each value the harness offered
// in a phase, from the run's own script.
type CardinalityOffered struct {
	Metric string   `json:"metric"`
	Label  string   `json:"label"`
	Values []string `json:"values"`
}

// CardinalityRun is one of the two phases the series counts are read in: its name, its live
// sessions, the harness's measure of the phase, and the values the harness offered of each label
// kept whole.
type CardinalityRun struct {
	Phase        string               `json:"phase"`
	LiveSessions *float64             `json:"live_sessions"`
	Offered      []CardinalityOffered `json:"offered"`
}

// offers is whether the harness offered value of metric's label in the phase.
func (r CardinalityRun) offers(metric, label, value string) bool {
	return slices.ContainsFunc(r.Offered, func(o CardinalityOffered) bool {
		return o.Metric == metric && o.Label == label && slices.Contains(o.Values, value)
	})
}

// CardinalityAdded is one series the phase with more sessions served and the other did not: its
// sample name and labels, the rule that passed each label's value, RuleNone where none did, and
// its verdict.
type CardinalityAdded struct {
	Series  string            `json:"series"`
	Labels  map[string]string `json:"labels"`
	Rules   map[string]string `json:"rules"`
	Verdict RowVerdict        `json:"verdict"`
	Reason  *string           `json:"reason"`
}

// judge sorts the added series of metric label by label: a value of the metric's declared list,
// a value of a label kept whole that the harness offered in both phases, or a histogram bucket's
// bound passes; any other value, a label the metric does not declare, or a metric the reader holds
// no declaration of fails, naming the value no rule passed.
func (a CardinalityAdded) judge(metric string, low, high CardinalityRun) (map[string]string, RowVerdict, string) {
	decls, known := declaredLabels[metric]
	rules := map[string]string{}
	var unsorted []string
	for _, label := range slices.Sorted(maps.Keys(a.Labels)) {
		value := a.Labels[label]
		decl, declared := decls[label]
		rule, why := RuleNone, ""
		switch {
		case label == "le" && strings.HasSuffix(a.Series, histogramBucketPart):
			rule = RuleBucket
		case !known:
			why = fmt.Sprintf("%s declares no label values", metric)
		case !declared:
			why = fmt.Sprintf("%s declares no label %s", metric, label)
		case decl.keptWhole && low.offers(metric, label, value) && high.offers(metric, label, value):
			rule = RuleOffered
		case decl.keptWhole:
			why = fmt.Sprintf("the harness did not offer it in both %s and %s", low.Phase, high.Phase)
		case slices.Contains(decl.values, value):
			rule = RuleDeclared
		default:
			why = "it is in no declared list of the label"
		}
		rules[label] = rule
		if rule == RuleNone {
			unsorted = append(unsorted, fmt.Sprintf("the value %q of label %s: %s", value, label, why))
		}
	}
	name := seriesName(a.Series, a.Labels)
	switch {
	case histogramFamily(a.Series, "histogram") != metric && a.Series != metric:
		return rules, RowFail, fmt.Sprintf("the added series %s is no series of %s", name, metric)
	case len(unsorted) > 0:
		return rules, RowFail, fmt.Sprintf("the added series %s: %s", name, strings.Join(unsorted, "; "))
	case !known:
		return rules, RowFail, fmt.Sprintf("the added series %s: %s declares no label values", name, metric)
	}
	return rules, RowPass, fmt.Sprintf("the added series %s: each label value passed by its rule", name)
}

// CardinalityMetric is one metric of one program with its series count in each phase, nil where
// that phase's scrape was not read, each series the phase with more sessions added, and its
// verdict.
type CardinalityMetric struct {
	Program    string             `json:"program"`
	Metric     string             `json:"metric"`
	LowSeries  *int               `json:"low_series"`
	HighSeries *int               `json:"high_series"`
	Added      []CardinalityAdded `json:"added"`
	Verdict    RowVerdict         `json:"verdict"`
	Reason     *string            `json:"reason"`
}

// judge is the metric's verdict and why: incomplete where a phase's count is missing; a fail where
// an added series has a label value no rule passes, or where the count grew by more than the added
// series the record lists, growth no rule can sort.
func (m CardinalityMetric) judge(low, high CardinalityRun) (RowVerdict, string) {
	if m.LowSeries == nil || m.HighSeries == nil {
		return RowIncomplete, fmt.Sprintf("%s of %s: a phase's series count has no value", m.Metric, m.Program)
	}
	if *m.HighSeries-len(m.Added) > *m.LowSeries {
		return RowFail, fmt.Sprintf("%s of %s serves %d series in %s and %d in %s, more than the %d added series the record lists", m.Metric, m.Program,
			*m.LowSeries, low.Phase, *m.HighSeries, high.Phase, len(m.Added))
	}
	var failed []string
	for _, a := range m.Added {
		if _, verdict, reason := a.judge(m.Metric, low, high); verdict != RowPass {
			failed = append(failed, reason)
		}
	}
	if len(failed) > 0 {
		return RowFail, fmt.Sprintf("%s of %s: %s", m.Metric, m.Program, strings.Join(failed, "; "))
	}
	return RowPass, fmt.Sprintf("%s of %s serves %d series in %s and %d in %s, each added series passed by its rules", m.Metric, m.Program,
		*m.LowSeries, low.Phase, *m.HighSeries, high.Phase)
}

// Cardinality is comparison.cardinality (Verification, h-v-traffic: "no metric's series count grows
// with the live sessions"): the phase with the run's session count and the phase with ten times it,
// each metric's series count in both with the series the second added, and the verdict.
type Cardinality struct {
	Low     CardinalityRun      `json:"low"`
	High    CardinalityRun      `json:"high"`
	Metrics []CardinalityMetric `json:"metrics"`
	Verdict RowVerdict          `json:"verdict"`
}

// CardinalityRecord counts each metric's series, its distinct samples of each label set, of each
// program in the two phases' scrapes, a metric a phase did not serve at 0 there; lists each series
// the phase with more sessions added, each label value with the rule that passed it; and judges
// them. A phase whose scrape was not read has nil samples, and every count of it is missing.
func CardinalityRecord(low CardinalityRun, lowSamples []ServedSample, high CardinalityRun, highSamples []ServedSample) Cardinality {
	for _, run := range []*CardinalityRun{&low, &high} {
		run.Offered = nonNilSlice(slices.Clone(run.Offered))
		for i := range run.Offered {
			run.Offered[i].Values = nonNilSlice(run.Offered[i].Values)
		}
	}
	type metric struct{ program, name string }
	count := func(samples []ServedSample) map[metric]map[string]ServedSample {
		out := map[metric]map[string]ServedSample{}
		for _, s := range samples {
			m := metric{s.Program, histogramFamily(s.Series, s.Type)}
			if out[m] == nil {
				out[m] = map[string]ServedSample{}
			}
			out[m][seriesName(s.Series, s.Labels)] = s
		}
		return out
	}
	lows, highs := count(lowSamples), count(highSamples)
	union := map[metric]bool{}
	for m := range lows {
		union[m] = true
	}
	for m := range highs {
		union[m] = true
	}
	metrics := slices.SortedFunc(maps.Keys(union), func(a, b metric) int { return cmp.Or(cmp.Compare(a.program, b.program), cmp.Compare(a.name, b.name)) })
	c := Cardinality{Low: low, High: high, Metrics: make([]CardinalityMetric, 0, len(metrics))}
	for _, m := range metrics {
		row := CardinalityMetric{Program: m.program, Metric: m.name, Added: []CardinalityAdded{}}
		if lowSamples != nil {
			row.LowSeries = new(len(lows[m]))
		}
		if highSamples != nil {
			row.HighSeries = new(len(highs[m]))
		}
		if lowSamples != nil && highSamples != nil {
			for _, name := range slices.Sorted(maps.Keys(highs[m])) {
				if _, served := lows[m][name]; served {
					continue
				}
				s := highs[m][name]
				added := CardinalityAdded{Series: s.Series, Labels: nonNilMap(maps.Clone(s.Labels))}
				rules, verdict, reason := added.judge(m.name, low, high)
				added.Rules, added.Verdict, added.Reason = rules, verdict, new(reason)
				row.Added = append(row.Added, added)
			}
		}
		verdict, reason := row.judge(low, high)
		row.Verdict, row.Reason = verdict, new(reason)
		c.Metrics = append(c.Metrics, row)
	}
	c.Verdict, _ = c.judge()
	return c
}

// judge is the series counts' verdict and why they do not pass: incomplete where a phase names no
// live sessions, or the second ran no more sessions than the first, so no growth can show, or where
// no metric is counted; else the worst of its metrics, each judged again from its counts and its
// added series.
func (c Cardinality) judge() (RowVerdict, []string) {
	switch {
	case c.Low.LiveSessions == nil || c.High.LiveSessions == nil:
		return RowIncomplete, []string{"a phase of the series counts names no live sessions"}
	case *c.High.LiveSessions <= *c.Low.LiveSessions:
		return RowIncomplete, []string{fmt.Sprintf("%s ran %v live sessions, no more than %s's %v", c.High.Phase, *c.High.LiveSessions, c.Low.Phase, *c.Low.LiveSessions)}
	case len(c.Metrics) == 0:
		return RowIncomplete, []string{"no metric is counted"}
	}
	verdict, problems := RowPass, []string(nil)
	for _, m := range c.Metrics {
		v, reason := m.judge(c.Low, c.High)
		if v == RowPass {
			continue
		}
		if v == RowFail || verdict == RowPass {
			verdict = v
		}
		problems = append(problems, reason)
	}
	return verdict, problems
}

// ScriptedMessage is one message of the scripted set of h-v-recipients: its family, the subject it
// is stored on and the producer that stores it.
type ScriptedMessage struct {
	Family   string `json:"family"`
	Subject  string `json:"subject"`
	Producer string `json:"producer"`
}

// The producers of the scripted set: the listener's publish and send routes, a webhook delivery,
// Dispatch's outbox, the listener's own lanes as the effect of a scripted act (a role send no
// session holds, a deleted session consumer, a role claimed from its holder, a failed delivery),
// and the harness's own user, which stores the daemon's state lane and the other family's subject.
const (
	ProducerListenerPublish = "listener_publish"
	ProducerListenerSend    = "listener_send"
	ProducerWebhook         = "webhook"
	ProducerDispatchOutbox  = "dispatch_outbox"
	ProducerListenerLane    = "listener_lane"
	ProducerHarnessStream   = "harness_stream"
)

// ScriptedOtherStreamSubject is the subject the harness adds to the stream of an h-v-recipients
// run, as a newer build's stream would carry it, so that the scripted set stores a message whose
// subject is of no family of this build: the family other.
const ScriptedOtherStreamSubject = bus.NotificationTopicPrefix + "envoyload-other.>"

// ScriptedSet is the scripted set of h-v-recipients: one message in each family of bus at the head,
// other included.
var ScriptedSet = []ScriptedMessage{
	{Family: "agent", Subject: "notifications.agent.envoyload-scripted-recipient", Producer: ProducerListenerSend},
	{Family: "dispatch", Subject: bus.DispatchTopicPrefix + "envoyload.issue.scripted", Producer: ProducerDispatchOutbox},
	{Family: "github", Subject: "notifications.github.example.load.push", Producer: ProducerWebhook},
	{Family: "slack", Subject: "notifications.slack.envoyload.message", Producer: ProducerWebhook},
	{Family: "legion", Subject: "notifications.legion.envoyload.state", Producer: ProducerHarnessStream},
	{Family: "ghostwispr", Subject: "notifications.ghostwispr.envoyload.transcript", Producer: ProducerListenerPublish},
	{Family: "whatsapp", Subject: "notifications.whatsapp.envoyload.message", Producer: ProducerListenerPublish},
	{Family: "team", Subject: "notifications.team.envoyload-squad", Producer: ProducerListenerPublish},
	{Family: "envoy_exceptions", Subject: bus.ExceptionTopicPrefix + "notifications.agent.envoyload-scripted-recipient", Producer: ProducerListenerLane},
	{Family: "envoy_kept", Subject: bus.KeptTopicPrefix + "role.envoyload-unclaimed", Producer: ProducerListenerLane},
	{Family: "envoy_resume", Subject: bus.SessionResumeSubjectPrefix + "envoyload-scripted-recipient", Producer: ProducerListenerLane},
	{Family: "envoy_takeover", Subject: bus.TakeoverSubjectPrefix + "envoyload-claimed", Producer: ProducerListenerLane},
	{Family: "other", Subject: bus.NotificationTopicPrefix + "envoyload-other.scripted", Producer: ProducerHarnessStream},
}

// ScriptedFamilyCoverage refuses a scripted set's stored messages, as the independent ordered
// consumer read them, that leave a family of bus without a stored message, naming each.
func ScriptedFamilyCoverage(stored []StoredMessage) error {
	have := map[string]bool{}
	for _, m := range stored {
		have[bus.SubjectFamily(m.Subject)] = true
	}
	var missing []string
	for _, family := range bus.SubjectFamilies() {
		if !have[family] {
			missing = append(missing, family)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("the scripted set stored no message in the families %s", strings.Join(missing, ", "))
	}
	return nil
}

// AlertRow is one row of comparison.alerts: a rule's expected and observed states and times in a
// phase, and the clause its verdict serves.
type AlertRow struct {
	Rule      string       `json:"rule"`
	Phase     *string      `json:"phase"`
	Expected  string       `json:"expected"`
	States    []AlertState `json:"states"`
	PendingAt *time.Time   `json:"pending_at"`
	FiringAt  *time.Time   `json:"firing_at"`
	Clause    string       `json:"clause"`
	Verdict   RowVerdict   `json:"verdict"`
}

// AlertState is one state an alert rule was read in, and when.
type AlertState struct {
	State string    `json:"state"`
	At    time.Time `json:"at"`
}

// NotAvailableRow is one comparison a build before the delivery change cannot make, with its
// clause and why.
type NotAvailableRow struct {
	Clause     string `json:"clause"`
	Comparison string `json:"comparison"`
	Reason     string `json:"reason"`
}

// ComparisonRecord is comparison in results.json (testdata/comparison-v1.schema.json). The
// sections other files of side B own are kept as their JSON, null where the run makes no such
// comparison; the per-minute readings, the role-send log comparison and the series counts at two
// cardinalities are this file's, nil where the run makes no such comparison.
type ComparisonRecord struct {
	Schema         int               `json:"schema"`
	Checks         []string          `json:"checks"`
	Observers      []string          `json:"observers"`
	BeforeCounters bool              `json:"before_counters"`
	Series         []SeriesRow       `json:"series"`
	Alerts         []AlertRow        `json:"alerts"`
	Receipts       json.RawMessage   `json:"receipts"`
	Binding        json.RawMessage   `json:"binding"`
	NeverRelayed   json.RawMessage   `json:"never_relayed"`
	NotAvailable   []NotAvailableRow `json:"not_available"`
	API            json.RawMessage   `json:"api"`
	Census         json.RawMessage   `json:"census"`
	BindingGauges  json.RawMessage   `json:"binding_gauges"`
	Probe          json.RawMessage   `json:"probe"`
	OwedAge        json.RawMessage   `json:"owed_age"`
	Minutes        []MinuteReading   `json:"minutes"`
	RoleSends      *RoleSendLog      `json:"role_sends"`
	Cardinality    *Cardinality      `json:"cardinality"`

	// consumerHead is the harness commit of the run the record belongs to, which the judge sets
	// from the end record: the head an *.api-source-proof clause holds the native proof to.
	consumerHead string
}

// comparisonSchema is the version of comparison-v1.
const comparisonSchema = 1

var jsonNull = json.RawMessage("null")

// NewComparisonRecord is a record of the side B checks a run serves, with the observers that ran,
// no row yet and every section null.
func NewComparisonRecord(checks, observers []string, beforeCounters bool) *ComparisonRecord {
	return &ComparisonRecord{Schema: comparisonSchema, Checks: slices.Clone(checks), Observers: slices.Clone(observers), BeforeCounters: beforeCounters,
		Series: []SeriesRow{}, Alerts: []AlertRow{}, NotAvailable: []NotAvailableRow{},
		Receipts: jsonNull, Binding: jsonNull, NeverRelayed: jsonNull, API: jsonNull, Census: jsonNull, BindingGauges: jsonNull, Probe: jsonNull,
		OwedAge: jsonNull}
}

// Extension is the record as results.json's comparison object.
func (c *ComparisonRecord) Extension() (ExtensionObject, error) {
	data, err := json.Marshal(c)
	if err != nil {
		return nil, fmt.Errorf("the comparison record: %w", err)
	}
	var ext ExtensionObject
	if err := json.Unmarshal(data, &ext); err != nil {
		return nil, fmt.Errorf("the comparison record: %w", err)
	}
	return ext, nil
}

// ParseComparison reads results.json's comparison object. It refuses a record of another schema,
// one that serves no check, before_counters rules broken (a build with the delivery change that
// reports a comparison not_available; a build before it with a receipt, bind or never-relayed
// section, or with no not_available row), and a row of comparison.series that breaks the
// inventory: no-outside-count on a series other than the restart counter, or with no reason; an
// unknown class, type or verdict; or an exercised row of a series that is not exempt and has no
// source, no comparator row, or another class than its row's.
func ParseComparison(ext ExtensionObject) (*ComparisonRecord, error) {
	if ext == nil {
		return nil, errors.New("the record holds no comparison")
	}
	data, err := json.Marshal(ext)
	if err != nil {
		return nil, fmt.Errorf("the comparison: %w", err)
	}
	var c ComparisonRecord
	if err := json.Unmarshal(data, &c); err != nil {
		return nil, fmt.Errorf("the comparison: %w", err)
	}
	var problems []error
	if c.Schema != comparisonSchema {
		problems = append(problems, fmt.Errorf("the comparison's schema is %d, not %d", c.Schema, comparisonSchema))
	}
	if len(c.Checks) == 0 {
		problems = append(problems, errors.New("the comparison serves no check"))
	}
	if !slices.Contains(c.Observers, "counters") {
		problems = append(problems, errors.New("the comparison's observers do not include counters"))
	}
	switch {
	case !c.BeforeCounters && len(c.NotAvailable) > 0:
		problems = append(problems, errors.New("a build with the delivery change writes relay records and reports no comparison not_available"))
	case c.BeforeCounters && (presentJSON(c.Receipts) || presentJSON(c.Binding) || presentJSON(c.NeverRelayed)):
		problems = append(problems, errors.New("a build before the delivery change makes no receipt, bind or never-relayed comparison"))
	case c.BeforeCounters && len(c.NotAvailable) == 0:
		problems = append(problems, errors.New("a build before the delivery change names no comparison it cannot make"))
	}
	for _, row := range c.Series {
		problems = append(problems, seriesRowProblems(row)...)
	}
	for _, m := range c.Minutes {
		if minuteReadingIndex(m.Reading) < 0 || m.Class != ClassOrdinaryCounter {
			problems = append(problems, fmt.Errorf("a minute window of the reading %q and the class %q, not a per-minute reading of the class %s", m.Reading, m.Class, ClassOrdinaryCounter))
		}
	}
	if len(problems) > 0 {
		return nil, fmt.Errorf("the comparison is refused: %w", errors.Join(problems...))
	}
	return &c, nil
}

// seriesRowProblems is each way row breaks the inventory or the record's shape.
func seriesRowProblems(row SeriesRow) []error {
	var problems []error
	name := row.name()
	if !knownClass(row.Class) {
		problems = append(problems, fmt.Errorf("%s has no class %q", name, row.Class))
	}
	if row.Type != "counter" && row.Type != "gauge" && row.Type != "histogram" {
		problems = append(problems, fmt.Errorf("%s has the type %q", name, row.Type))
	}
	if !slices.Contains(rowVerdicts, row.Verdict) {
		problems = append(problems, fmt.Errorf("%s has the verdict %q", name, row.Verdict))
	}
	if (row.Class == ClassNoOutsideCount) != (row.Verdict == RowNoOutsideCount) {
		problems = append(problems, fmt.Errorf("%s: the class no-outside-count and the verdict no_outside_count go together", name))
	}
	if row.Class == ClassNoOutsideCount && (row.Series != restartSeries || deref(row.Reason) == "") {
		problems = append(problems, fmt.Errorf("%w: %s", ErrOutsideCountExemption, name))
	}
	if !row.Exercised {
		return problems
	}
	if _, exempt := ServedSeriesExemptions[histogramFamily(row.Series, row.Type)]; exempt {
		return problems
	}
	inv, ok := LookupComparatorRow(row.Program, row.Series, row.Labels, row.window())
	switch {
	case row.Source == "":
		problems = append(problems, fmt.Errorf("the exercised %s names no source outside the program", name))
	case !ok:
		problems = append(problems, fmt.Errorf("the exercised %s has no comparator row", name))
	case inv.Class != row.Class:
		problems = append(problems, fmt.Errorf("the exercised %s has the class %s, not its row's %s", name, row.Class, inv.Class))
	}
	return problems
}
