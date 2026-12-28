package envoyload

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/loadtest/listenerclient"
)

// FaultComparisonSide is one of a store fault's three observations: where it came from, what it
// held and when it was read.
type FaultComparisonSide struct {
	Source string     `json:"source"`
	Value  any        `json:"value"`
	At     *time.Time `json:"at"`
}

// StoreFaultObservations are a store fault's three observations and its own reads, each part from
// its own source with its own read time: the sender's status as the sender read its own calls, the
// recipients' effects from the transcripts at the comparison cut, and the committed effects from a
// read of the stream after the settle. Effects are stable message ids, not metric totals; a
// duplicate stays in the list. Sends sets each send beside its own message. Misreceived names each
// receipt whose frame carried another event than the stored message of its stream sequence, or
// reached another session than the one that message was owed to.
type StoreFaultObservations struct {
	SenderStatus       string
	SenderAt           time.Time
	Sends              []FaultSendEffect
	Unsent             []string
	RecipientEffects   []string
	RecipientAt        time.Time
	Misreceived        []FaultReceipt
	CommittedEffects   []string
	CommittedAt        time.Time
	AnswerWhole        bool
	FormerHolder       string
	CurrentHolder      string
	FormerHolderPaused bool
	UnreadBefore       int
	RemovalObserved    bool
	Gap                *GapTold
}

// FaultSendEffect is one send of a store fault beside its own message: the send's number, its
// outcome as its sender read it, the event ids under which the stream holds its message, and whether
// the two agree. An accepted send has its message once, a refused one has none, and one with no
// answer has at most one.
type FaultSendEffect struct {
	N         int      `json:"n"`
	Outcome   string   `json:"outcome"`
	Committed []string `json:"committed"`
	Agrees    bool     `json:"agrees"`
}

// GapTold is how the target of an expired stream was told that messages stored for it are gone: by
// the answer to a registration that named the resume point it held before them, or by its first
// frame after the stream's MaxAge was lowered. AfterMS is the time since then.
type GapTold struct {
	By        string    `json:"by"`
	At        time.Time `json:"at"`
	AfterMS   float64   `json:"after_ms"`
	ResumeSeq uint64    `json:"resume_seq"`
}

const (
	gapByRegistration = "registration"
	gapByFrame        = "frame"
	gapToldBound      = 150 * time.Second
)

// ListenerMetricsRead is one listener replica's raw /metrics answer: the replica, when the read
// was asked for and when it ended, the body as the listener answered it, and the stored object that
// keeps the body.
type ListenerMetricsRead struct {
	InstanceID string    `json:"instance_id"`
	AskedAt    time.Time `json:"asked_at"`
	At         time.Time `json:"at"`
	Body       []byte    `json:"-"`
	Object     ObjectRef `json:"object"`
}

// FaultContext supplies the fault injection points of the real transport. An
// absent injector is an error, never evidence that a fault was planted.
type FaultContext struct {
	ReadListenerMetrics  func(ctx context.Context, when string) ([]ListenerMetricsRead, error)
	CountAtSendBuild     func() (evidence any, err error)
	DropBuild            func(every int) (evidence any, err error)
	DropStreamID         func(context.Context) (string, error)
	ReadListenerDiscards func(context.Context) ([]StoredDiscard, error)
	LosePublishAnswer    StoreFaultInjector
	PauseFormerHolder    StoreFaultInjector
	TransferUnreadMail   StoreFaultInjector
	ExpireStream         StoreFaultInjector
}

// StoreFaultInjector is one store fault on the real transport. Its steps plant the fault and read
// what the fault's own reads are; Committed reads the committed effects after the settle,
// independently of the steps' reads; Restore, where set, undoes at the fault's removal what the
// steps leave in place when a later step did not run (a session left disconnected, an answer
// policy left absent). An injector with no step or no committed read is absent.
type StoreFaultInjector struct {
	Steps     []StoreFaultStep
	Committed func(ctx context.Context, act StoreFaultAct) (StoreFaultCommitted, error)
	Restore   func(ctx context.Context, act StoreFaultAct) error
}

// StoreFaultStep is one step of a store fault's act. Run runs at the measured window's start plus
// After, in the events' lane beside the load, and fills the fault's one StoreFaultAct. A step holds only its own few calls and never waits: a fault whose act needs a
// wait takes a later step.
type StoreFaultStep struct {
	After time.Duration
	Run   func(ctx context.Context, act *StoreFaultAct) error
}

// StoreFaultAct is what a store fault's steps did and read when they ran: the marker each of its
// messages carries, when its first step began, the stream's last sequence before its first send,
// each send as its sender read it, each of its messages as the stream stored it, and the reads of
// the fault that made them (the role claim before and after, the recorded claim, the former
// holder's unread messages, the listener's answer the sender lost, the resume point that the
// target held before the stream's expiry, and that expiry).
type StoreFaultAct struct {
	Marker           string               `json:"marker"`
	ActedAt          time.Time            `json:"acted_at"`
	Fence            uint64               `json:"fence"`
	Sends            []FaultSend          `json:"sends"`
	Stored           []FaultMessage       `json:"stored"`
	Role             string               `json:"role,omitempty"`
	Target           string               `json:"target,omitempty"`
	DisconnectedAt   *time.Time           `json:"disconnected_at,omitempty"`
	ReconnectedAt    *time.Time           `json:"reconnected_at,omitempty"`
	HoldersBefore    *RoleClaimRead       `json:"holders_before,omitempty"`
	HoldersAfter     *RoleClaimRead       `json:"holders_after,omitempty"`
	Claim            *FaultClaim          `json:"claim,omitempty"`
	Unread           *SessionConsumerRead `json:"unread,omitempty"`
	PolicyBefore     *AnswerPolicy        `json:"-"`
	PolicyRestoredAt *time.Time           `json:"policy_restored_at,omitempty"`
	ListenerStatus   *HopAnswer           `json:"listener_status,omitempty"`
	Resume           *FaultResume         `json:"resume,omitempty"`
	Expiry           *StreamExpiryRead    `json:"expiry,omitempty"`
}

// FaultResume is the resume point that a session holds: the stream's identity and the sequence that
// it has written through.
type FaultResume struct {
	StreamID string `json:"stream_id"`
	Seq      uint64 `json:"seq"`
}

// FaultSend is one send of a store fault as its sender read the call: its number, which its text
// carries after the fault's marker, the sender, the session or topic it sent to, the outcome
// (accepted for a 2xx answer, refused for an answer outside 2xx with its status, unknown for a call
// that got no HTTP answer), the error, and when the call returned.
type FaultSend struct {
	N       int       `json:"n"`
	Session string    `json:"session"`
	To      string    `json:"to"`
	Outcome string    `json:"outcome"`
	Status  int       `json:"status"`
	Error   string    `json:"error"`
	At      time.Time `json:"at"`
}

// FaultMessage is one of a store fault's messages as the stream stored it, its marker found in its
// body: the number of the send whose text it carries, nil where it carries none, its stream
// sequence, subject, event id, sender session and stored time.
type FaultMessage struct {
	Send          *int      `json:"send"`
	StreamSeq     uint64    `json:"stream_seq"`
	Subject       string    `json:"subject"`
	EventID       string    `json:"event_id"`
	SenderSession string    `json:"sender_session"`
	StoredAt      time.Time `json:"stored_at"`
}

// RoleClaimRead is one read of a role's claim in the role claim store: the role, the key the
// listener writes for it, whether the key holds a claim, the holder it names, its revision and when
// the read ended.
type RoleClaimRead struct {
	Role     string    `json:"role"`
	Key      string    `json:"key"`
	Found    bool      `json:"found"`
	Holder   string    `json:"holder"`
	Revision uint64    `json:"revision"`
	At       time.Time `json:"at"`
}

// FaultClaim is the hard role claim a store fault makes as its recorded act: the session that
// claims, the role, when the claim landed, and whether the driver held the former holder
// disconnected then.
type FaultClaim struct {
	Session                  string    `json:"session"`
	Role                     string    `json:"role"`
	At                       time.Time `json:"at"`
	FormerHolderDisconnected bool      `json:"former_holder_disconnected"`
}

// SessionConsumerRead is one read of a session's consumer on the notification stream: its name,
// its pending and acknowledgement-pending counts, its acknowledgement floor's stream sequence, how
// many of the fault's messages lie above that floor (unread), and when the read ended.
type SessionConsumerRead struct {
	Session       string    `json:"session"`
	Consumer      string    `json:"consumer"`
	NumPending    uint64    `json:"num_pending"`
	NumAckPending int       `json:"num_ack_pending"`
	AckFloor      uint64    `json:"ack_floor_stream_seq"`
	Unread        int       `json:"unread"`
	At            time.Time `json:"at"`
}

// StreamExpiryRead is expired_or_restored_stream's change of the notification stream and its read
// after it: the stream's MaxAge, duplicate window and first sequence before, when it asked for the
// change, then the MaxAge and window the stream had, its first sequence, which of the fault's
// messages are gone and which remain, and when that read ended.
type StreamExpiryRead struct {
	MaxAgeBefore     time.Duration `json:"max_age_before_ns"`
	DuplicatesBefore time.Duration `json:"duplicates_before_ns"`
	FirstSeqBefore   uint64        `json:"first_seq_before"`
	MaxAgeSet        time.Duration `json:"max_age_set_ns"`
	DuplicatesSet    time.Duration `json:"duplicates_set_ns"`
	LoweredAt        time.Time     `json:"lowered_at"`
	FirstSeqAfter    uint64        `json:"first_seq_after"`
	Gone             []uint64      `json:"gone"`
	Remaining        []uint64      `json:"remaining"`
	ReadAt           time.Time     `json:"read_at"`
}

func (r *StreamExpiryRead) removalObserved() bool {
	return r != nil && len(r.Gone) > 0 && len(r.Remaining) == 0 && r.FirstSeqAfter > r.FirstSeqBefore
}

// StoreFaultCommitted is a store fault's committed-effect read after the settle: the read of each
// of its stored messages by stream sequence, each copy of its messages stored after the act, on the
// role's kept lane or for either holder, the expiry fault's read of the stream's MaxAge, and when the read ended.
type StoreFaultCommitted struct {
	Messages []FaultCommittedRead `json:"messages"`
	Copies   []FaultMessage       `json:"copies"`
	MaxAge   *MaxAgeRestoreRead   `json:"max_age,omitempty"`
	At       time.Time            `json:"at"`
}

// FaultCommittedRead is the read of one stored message by its stream sequence: found, with the
// event id its body names, or gone, a valid empty observation.
type FaultCommittedRead struct {
	StreamSeq uint64 `json:"stream_seq"`
	Found     bool   `json:"found"`
	EventID   string `json:"event_id"`
}

// MaxAgeRestoreRead is the expiry fault's read of the stream's MaxAge after the settle: whether it
// is back at the value read before the act, both values in seconds, how many reads it took and when
// the last ended. A MaxAge not back is recorded as read.
type MaxAgeRestoreRead struct {
	Restored bool      `json:"restored"`
	BeforeS  float64   `json:"max_age_before_s"`
	ReadS    float64   `json:"max_age_read_s"`
	Reads    int       `json:"reads"`
	At       time.Time `json:"at"`
}

func (c StoreFaultCommitted) effects() []string {
	effects := []string{}
	for _, m := range c.Messages {
		if m.Found {
			effects = append(effects, m.EventID)
		}
	}
	return effects
}

func (c StoreFaultCommitted) found(stored []FaultMessage) []FaultMessage {
	held := map[uint64]bool{}
	for _, m := range c.Messages {
		held[m.StreamSeq] = m.Found
	}
	return slices.Concat(slices.DeleteFunc(slices.Clone(stored), func(m FaultMessage) bool { return !held[m.StreamSeq] }), c.Copies)
}

func sendOutcome(err error) (outcome string, status int) {
	var refusal *listenerclient.Refusal
	switch {
	case err == nil:
		return "accepted", 0
	case errors.As(err, &refusal):
		return "refused", refusal.Status
	}
	return "unknown", 0
}

func faultText(marker string, n int) string { return fmt.Sprintf("%s %d", marker, n) }

func faultTextNumber(data []byte, marker string) *int {
	_, rest, _ := bytes.Cut(data, []byte(marker+" "))
	n, err := strconv.Atoi(string(rest[:len(rest)-len(bytes.TrimLeft(rest, "0123456789"))]))
	if err != nil {
		return nil
	}
	return &n
}

func faultSend(n int, session, to string, err error, at time.Time) FaultSend {
	s := FaultSend{N: n, Session: session, To: to, At: at}
	s.Outcome, s.Status = sendOutcome(err)
	if err != nil {
		s.Error = err.Error()
	}
	return s
}

func senderStatus(sends []FaultSend) (string, time.Time) {
	status, at := "", time.Time{}
	for i, s := range sends {
		if i == 0 {
			status = s.Outcome
		} else if s.Outcome != status {
			status = "mixed"
		}
		if s.At.After(at) {
			at = s.At
		}
	}
	return status, at
}

var plantedFaults = []namedWaits{
	{"drop_after_storage", []EventWait{FixedWait(faultFinalizeBound)}},
	{"count_at_send", []EventWait{FixedWait(faultMetricsBound)}},
	{"lost_publish_answer", []EventWait{SettleWait, FixedWait(answerHopCloseGrace), FixedWait(faultForwardWait), FixedWait(faultFinalizeBound)}},
	{"paused_former_holder", []EventWait{FixedWait(faultFinalizeBound), SettleWait}},
	{"role_transfer_unread_mail", []EventWait{FixedWait(faultFinalizeBound)}},
	{"expired_or_restored_stream", []EventWait{FixedWait(faultForwardWait), FixedWait(faultFinalizeBound), SettleWait}},
}

var storeFaults = plantedFaults[2:]

func init() {
	for _, fault := range plantedFaults {
		RegisterEventMaker(fault.name, "fault", fault.waits, refusePlantedFaultAsEvent)
	}
}

func refusePlantedFaultAsEvent(_ context.Context, e *EventContext, event ScheduledEvent) (EventRecord, error) {
	record := beginEvent(e, event)
	record.Outcome = "refused"
	return finishEvent(e, record, fmt.Errorf("%s is a planted fault: it runs over its phase's first step, armed before the schedule's clock and removed after the comparison cut, never as an event at an offset", event.Name))
}

type plantedFault interface {
	arm(ctx context.Context) error
	acts(start time.Duration) []ScheduleAct
	finalize(ctx context.Context, cut faultCut) error
	disarm() error
	record() EventRecord
}

type faultCut struct {
	Frames            []FrameTranscript
	Registrations     []RegistrationTranscript
	Counts            StorageToReceiptSummary
	Lost              []LostDelivery
	Stored            []StoredMessage
	Eligible          []LostDelivery
	Forwarded         []ForwardedRoleMessage
	StreamID          string
	DropEvidenceErr   error
	Away              sessionAbsences
	MeasuredFrom      time.Time
	WorkloadStoppedAt time.Time
	SettledAt         time.Time
	ComparisonCutAt   time.Time
	AfterMetrics      []ListenerMetricsRead
	AfterMetricsErr   error
}

type faultBoundaries struct {
	ArmedAt           *time.Time `json:"armed_at"`
	MeasuredFrom      *time.Time `json:"measured_from"`
	WorkloadStoppedAt *time.Time `json:"workload_stopped_at"`
	SettledAt         *time.Time `json:"settled_at"`
	ComparisonCutAt   *time.Time `json:"comparison_cut_at"`
	RemovedAt         *time.Time `json:"removed_at"`
}

func isStoreFault(name string) bool {
	return slices.ContainsFunc(storeFaults, func(fault namedWaits) bool { return fault.name == name })
}

func startPlantedFault(e *EventContext, event ScheduledEvent) (plantedFault, error) {
	if e == nil {
		return nil, errors.New("planted fault: no event context")
	}
	base := faultBase{e: e, rec: beginEvent(e, event)}
	switch {
	case event.Name == "drop_after_storage":
		return &dropFault{faultBase: base}, nil
	case event.Name == "count_at_send":
		return &countAtSendFault{faultBase: base}, nil
	case isStoreFault(event.Name):
		return &storeFault{faultBase: base, injector: storeInjector(e.Faults, event.Name)}, nil
	}
	return nil, fmt.Errorf("unknown planted fault %q", event.Name)
}

type faultBase struct {
	e        *EventContext
	rec      EventRecord
	bounds   faultBoundaries
	err      error
	armed    bool
	disarmed bool
}

func (b *faultBase) fail(err error) error {
	if err != nil {
		b.err = errors.Join(b.err, err)
	}
	return err
}

func (b *faultBase) incomplete(err error) error {
	if b.err != nil {
		return nil
	}
	return b.fail(err)
}

func (b *faultBase) acts(time.Duration) []ScheduleAct { return nil }

func (b *faultBase) cutBoundaries(cut faultCut) {
	b.bounds.MeasuredFrom = faultTime(cut.MeasuredFrom)
	b.bounds.WorkloadStoppedAt = faultTime(cut.WorkloadStoppedAt)
	b.bounds.SettledAt = faultTime(cut.SettledAt)
	b.bounds.ComparisonCutAt = faultTime(cut.ComparisonCutAt)
}

func (b *faultBase) disarmWith(remove func() error) error {
	if !b.armed || b.disarmed {
		return nil
	}
	b.disarmed = true
	var err error
	if remove != nil {
		err = remove()
	}
	b.bounds.RemovedAt = faultTime(b.e.now())
	return b.fail(err)
}

func (b *faultBase) record() EventRecord {
	r := b.rec
	r.Fields = maps.Clone(b.rec.Fields)
	r.Evidence = slices.Clone(b.rec.Evidence)
	r.Fields["boundaries"] = b.bounds
	r, _ = finishEvent(b.e, r, b.err)
	if b.bounds.RemovedAt != nil {
		r.EndedAt = b.bounds.RemovedAt
	}
	return r
}

func faultTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

type dropFault struct {
	faultBase
	every    int
	build    []byte
	streamID string
}

func (f *dropFault) arm(ctx context.Context) error {
	every, err := eventCount(f.rec.Params, "every", 100)
	if err != nil {
		return f.fail(err)
	}
	if every == 0 {
		return f.fail(errors.New("drop_after_storage: every must be above 0"))
	}
	f.rec.Fields["every"], f.every = every, every
	faults := f.e.Faults
	if faults == nil || faults.DropBuild == nil || faults.DropStreamID == nil || faults.ReadListenerDiscards == nil {
		return f.fail(errors.New("drop_after_storage needs the envoyharnessdrop listener build check, independent stream identity and process logs"))
	}
	build, err := faults.DropBuild(every)
	if build != nil {
		f.e.evidence(&f.rec, "drop_build", build)
	}
	if err != nil {
		return f.fail(err)
	}
	f.build, err = json.Marshal(build)
	if err != nil {
		return f.fail(err)
	}
	f.streamID, err = faults.DropStreamID(ctx)
	if err != nil || f.streamID == "" {
		return f.fail(errors.Join(err, errors.New("drop_after_storage: no independent stream incarnation")))
	}
	f.armed, f.bounds.ArmedAt = true, faultTime(f.e.now())
	return nil
}

func (f *dropFault) finalize(ctx context.Context, cut faultCut) error {
	f.cutBoundaries(cut)
	if !f.armed {
		return f.incomplete(errors.New("drop_after_storage was not armed: the step ended before its schedule's clock started"))
	}
	build, buildErr := f.e.Faults.DropBuild(f.every)
	afterBuild, marshalErr := json.Marshal(build)
	if !bytes.Equal(f.build, afterBuild) {
		buildErr = errors.Join(buildErr, errors.New("drop_after_storage: listener processes or tagged builds changed during the run"))
	}
	records, readErr := f.e.Faults.ReadListenerDiscards(ctx)
	comparison, compareErr := reconcileStoredDiscards(cut, records)
	if cut.StreamID != f.streamID {
		compareErr = errors.Join(compareErr, errors.New("drop_after_storage: stream incarnation changed during the run"))
	}
	lost := cut.Counts.Lost
	var share *float64
	if deliveries := cut.Counts.Delivered + lost; deliveries > 0 {
		share = new(float64(lost) / float64(deliveries))
	}
	err := errors.Join(buildErr, marshalErr, readErr, cut.DropEvidenceErr, compareErr)
	f.rec.Fields["dropped"], f.rec.Fields["discarded_attempts"], f.rec.Fields["matched_lost"] = comparison.Dropped, comparison.DiscardedAttempts, comparison.MatchedLost
	f.rec.Fields["lost"], f.rec.Fields["lost_share"], f.rec.Fields["fault_seen"] = lost, share, err == nil
	f.rec.Fields["discard_records"], f.rec.Fields["reconciliation"] = nonNilSlice(records), comparison
	f.e.evidence(&f.rec, "lost_deliveries", nonNilSlice(cut.Lost))
	f.e.evidence(&f.rec, "stored_messages", nonNilSlice(cut.Stored))
	f.e.evidence(&f.rec, "eligible_deliveries", nonNilSlice(cut.Eligible))
	f.e.evidence(&f.rec, "stream_id", cut.StreamID)
	f.e.evidence(&f.rec, "window_counts", cut.Counts)
	return f.fail(err)
}

func (f *dropFault) disarm() error {
	return f.disarmWith(func() error {
		f.e.evidence(&f.rec, "fault_removal", map[string]any{"build_tag": dropBuildTag, "compiled_in": true, "removed_by": "run_end_stop"})
		return nil
	})
}

type countAtSendFault struct {
	faultBase
	start []ListenerMetricsRead
}

const (
	metricsBefore = "before"
	metricsStart  = "start"
	metricsAfter  = "after"
)

func (f *countAtSendFault) arm(ctx context.Context) error {
	share, err := eventNumber(f.rec.Params, "absent_share", 0.1)
	if err != nil {
		return f.fail(err)
	}
	if share <= 0 || share > 1 {
		return f.fail(errors.New("count_at_send: absent_share must lie above 0 and at most 1"))
	}
	f.rec.Fields["absent_share"], f.rec.Fields["snapshots"] = share, []ObjectRef{}
	faults := f.e.Faults
	if faults == nil || faults.CountAtSendBuild == nil || faults.ReadListenerMetrics == nil {
		return f.fail(errors.New("count_at_send needs the tagged listener build's check and the listeners' /metrics reads"))
	}
	build, err := faults.CountAtSendBuild()
	if build != nil {
		f.e.evidence(&f.rec, "count_at_send_build", build)
	}
	if err != nil {
		return f.fail(err)
	}
	absent, held, err := f.e.takeShare(ctx, &f.rec, share, func(policy *AnswerPolicy) { policy.Absent = true })
	f.e.evidence(&f.rec, "absent_recipients", map[string]any{"share": share, "sessions": len(absent)})
	if err != nil {
		return f.fail(err)
	}
	held.release()
	f.armed, f.bounds.ArmedAt = true, faultTime(f.e.now())
	_, err = f.read(ctx, metricsBefore)
	return err
}

func (f *countAtSendFault) read(ctx context.Context, when string) ([]ListenerMetricsRead, error) {
	reads, err := f.e.Faults.ReadListenerMetrics(ctx, when)
	f.keepReads("metrics_"+when, reads)
	if err == nil && len(reads) == 0 {
		err = fmt.Errorf("count_at_send: no listener's /metrics was read (%s)", when)
	}
	return reads, f.fail(err)
}

func (f *countAtSendFault) acts(start time.Duration) []ScheduleAct {
	return []ScheduleAct{{At: start, Run: func(ctx context.Context) error {
		reads, err := f.read(ctx, metricsStart)
		if err == nil {
			f.start = reads
		}
		return err
	}}}
}

func (f *countAtSendFault) keepReads(kind string, reads []ListenerMetricsRead) {
	snapshots, _ := f.rec.Fields["snapshots"].([]ObjectRef)
	for _, read := range reads {
		snapshots = append(snapshots, read.Object)
	}
	f.rec.Fields["snapshots"] = nonNilSlice(snapshots)
	f.e.evidence(&f.rec, kind, nonNilSlice(reads))
}

type countAtSendListener struct {
	InstanceID    string                 `json:"instance_id"`
	BeforeAskedAt time.Time              `json:"before_asked_at"`
	BeforeAt      time.Time              `json:"before_at"`
	AfterAt       time.Time              `json:"after_at"`
	Observation   CountAtSendObservation `json:"observation"`
}

func observeCountWindow(start, after []ListenerMetricsRead, frames []FrameTranscript) ([]countAtSendListener, error) {
	byInstance := make(map[string]ListenerMetricsRead, len(after))
	for _, read := range after {
		byInstance[read.InstanceID] = read
	}
	observations := []countAtSendListener{}
	var errs []error
	for _, b := range start {
		a, ok := byInstance[b.InstanceID]
		if !ok {
			errs = append(errs, fmt.Errorf("count_at_send: listener %s has no /metrics read after the window", b.InstanceID))
			continue
		}
		delete(byInstance, b.InstanceID)
		var between []FrameTranscript
		for _, frame := range frames {
			if frame.ListenerInstance == b.InstanceID && !frame.AnsweredAt.Before(b.AskedAt) && !frame.AnsweredAt.After(a.At) {
				between = append(between, frame)
			}
		}
		o, err := ObserveCountAtSend(b.Body, a.Body, between)
		if err != nil {
			errs = append(errs, fmt.Errorf("listener %s: %w", b.InstanceID, err))
			continue
		}
		observations = append(observations, countAtSendListener{InstanceID: b.InstanceID, BeforeAskedAt: b.AskedAt, BeforeAt: b.At, AfterAt: a.At, Observation: o})
	}
	for _, instance := range slices.Sorted(maps.Keys(byInstance)) {
		errs = append(errs, fmt.Errorf("count_at_send: listener %s has no /metrics read at the window's start", instance))
	}
	return observations, errors.Join(errs...)
}

func sumCountWindow(observations []countAtSendListener) CountAtSendObservation {
	var sum CountAtSendObservation
	for _, listener := range observations {
		o := listener.Observation
		sum.BeforeDelivered, sum.AfterDelivered = sum.BeforeDelivered+o.BeforeDelivered, sum.AfterDelivered+o.AfterDelivered
		sum.DeliveredDelta, sum.DistinctReceipts = sum.DeliveredDelta+o.DeliveredDelta, sum.DistinctReceipts+o.DistinctReceipts
	}
	sum.Excess = sum.DeliveredDelta - sum.DistinctReceipts
	sum.PositiveExcess = sum.Excess > 0
	return sum
}

func (f *countAtSendFault) finalize(_ context.Context, cut faultCut) error {
	f.cutBoundaries(cut)
	if !f.armed {
		return f.incomplete(errors.New("count_at_send was not armed: the step ended before its schedule's clock started"))
	}
	if len(cut.AfterMetrics) > 0 || cut.AfterMetricsErr != nil {
		f.keepReads("metrics_after", cut.AfterMetrics)
	}
	f.e.evidence(&f.rec, "absent_sessions", cut.Away.gone())
	if f.start == nil {
		return f.incomplete(errors.New("count_at_send has no /metrics reads at the start of its measured window"))
	}
	if cut.AfterMetricsErr != nil {
		return f.fail(fmt.Errorf("count_at_send: the /metrics reads after the window: %w", cut.AfterMetricsErr))
	}
	observations, err := observeCountWindow(f.start, cut.AfterMetrics, cut.Frames)
	f.e.evidence(&f.rec, "count_at_send_observations", observations)
	if err != nil {
		return f.fail(err)
	}
	window := sumCountWindow(observations)
	f.rec.Fields["distinct_receipts"], f.rec.Fields["excess"] = window.DistinctReceipts, window.Excess
	f.rec.Fields["delivered_counter"] = map[string]int64{"before": window.BeforeDelivered, "after": window.AfterDelivered, "delta": window.DeliveredDelta}
	f.rec.Fields["fault_seen"] = window.PositiveExcess
	if !window.PositiveExcess {
		return f.fail(errors.New("count_at_send was not observed in the measured window as an excess over distinct receipts"))
	}
	return nil
}

func (f *countAtSendFault) disarm() error {
	return f.disarmWith(func() error {
		f.e.evidence(&f.rec, "fault_removal", "the listener build with tags ["+faultBuildTag+"] counts at send for its whole process; nothing is removed at runtime")
		return nil
	})
}

type storeFault struct {
	faultBase
	injector StoreFaultInjector
	act      StoreFaultAct
	acted    bool
	ran      int
}

func storeInjector(faults *FaultContext, name string) StoreFaultInjector {
	if faults == nil {
		return StoreFaultInjector{}
	}
	switch name {
	case "lost_publish_answer":
		return faults.LosePublishAnswer
	case "paused_former_holder":
		return faults.PauseFormerHolder
	case "role_transfer_unread_mail":
		return faults.TransferUnreadMail
	case "expired_or_restored_stream":
		return faults.ExpireStream
	}
	return StoreFaultInjector{}
}

func (f *storeFault) arm(context.Context) error {
	if len(f.injector.Steps) == 0 || f.injector.Committed == nil || slices.ContainsFunc(f.injector.Steps, func(s StoreFaultStep) bool { return s.Run == nil }) {
		return f.fail(fmt.Errorf("%s has no injector: it needs its steps and its committed read", f.rec.Name))
	}
	f.armed, f.bounds.ArmedAt = true, faultTime(f.e.now())
	return nil
}

func (f *storeFault) acts(start time.Duration) []ScheduleAct {
	acts := make([]ScheduleAct, 0, len(f.injector.Steps))
	for i, step := range f.injector.Steps {
		acts = append(acts, ScheduleAct{At: start + step.After, Run: func(ctx context.Context) error { return f.step(ctx, i, step) }})
	}
	return acts
}

func (f *storeFault) step(ctx context.Context, i int, step StoreFaultStep) error {
	if i == 0 {
		f.acted, f.act.ActedAt = true, f.e.now()
	}
	if !f.armed || f.ran != i {
		return nil
	}
	if err := step.Run(ctx, &f.act); err != nil {
		return f.fail(fmt.Errorf("%s step %d of %d: %w", f.rec.Name, i+1, len(f.injector.Steps), err))
	}
	f.ran++
	return nil
}

func (f *storeFault) finalize(ctx context.Context, cut faultCut) error {
	f.cutBoundaries(cut)
	name := f.rec.Name
	if !f.acted {
		return f.incomplete(fmt.Errorf("%s was not planted: the step ended before its measured window began", name))
	}
	f.e.evidence(&f.rec, "fault_act", f.act)
	if f.ran < len(f.injector.Steps) {
		return f.incomplete(fmt.Errorf("%s ran %d of its %d steps", name, f.ran, len(f.injector.Steps)))
	}
	if len(f.act.Sends) == 0 {
		return f.fail(fmt.Errorf("%s has no sender status: the act made no send", name))
	}
	committed, committedErr := f.injector.Committed(ctx, f.act)
	f.e.evidence(&f.rec, "committed_read", committed)
	receipts := faultReceipts(cut.Frames, slices.Concat(f.act.Stored, committed.Copies), f.act.Target)
	o, handovers := observeStoreFault(name, f.act, committed, receipts, cut.Frames, cut.Registrations)
	o.RecipientAt = cut.ComparisonCutAt
	defer func() { f.e.evidence(&f.rec, "fault_observations", o) }()
	f.rec.Fields["sender_status"] = FaultComparisonSide{Source: "the sender's own call outcomes", Value: o.SenderStatus, At: faultTime(o.SenderAt)}
	f.recordOwnReads(o)
	if cut.ComparisonCutAt.IsZero() {
		return f.fail(fmt.Errorf("%s has no transcript snapshot: the comparison cut has no time", name))
	}
	f.e.evidence(&f.rec, "fault_receipts", receipts)
	f.rec.Fields["recipient_transcript"] = FaultComparisonSide{Source: "the recipients' transcripts at the comparison cut", Value: nonNilSlice(o.RecipientEffects), At: faultTime(o.RecipientAt)}
	f.rec.Fields["misreceived"] = nonNilSlice(o.Misreceived)
	if name == "expired_or_restored_stream" {
		f.rec.Fields["gap_notices"] = gapNoticesSince(cut.Registrations, cut.Frames, f.act.Target, f.act.ActedAt)
	}
	if committedErr != nil {
		return f.fail(fmt.Errorf("%s: the committed read: %w", name, committedErr))
	}
	if committed.At.IsZero() {
		return f.fail(fmt.Errorf("%s: the committed read has no read time", name))
	}
	if handovers != nil {
		f.rec.Fields["handovers"] = handovers
	}
	f.rec.Fields["sends"] = o.Sends
	f.rec.Fields["committed_effect"] = FaultComparisonSide{Source: "the stream's stored messages read after the settle", Value: nonNilSlice(o.CommittedEffects), At: faultTime(o.CommittedAt)}
	if name == "expired_or_restored_stream" {
		if committed.MaxAge == nil {
			return f.fail(fmt.Errorf("%s: the committed read has no read of the stream's MaxAge", name))
		}
		f.rec.Fields["max_age_restored"] = *committed.MaxAge
	}
	agree, missing := compareStoreFault(name, o)
	f.rec.Fields["agree"], f.rec.Fields["detected"], f.rec.Fields["fault_seen"] = agree, missing == "", missing == ""
	if missing != "" {
		return f.fail(fmt.Errorf("%s was not observed: %s", name, missing))
	}
	return nil
}

func observeStoreFault(name string, act StoreFaultAct, committed StoreFaultCommitted, receipts []FaultReceipt, frames []FrameTranscript, registrations []RegistrationTranscript) (o StoreFaultObservations, handovers []FaultHandover) {
	o.SenderStatus, o.SenderAt = senderStatus(act.Sends)
	o.RecipientEffects = receiptEffects(receipts)
	for _, receipt := range receipts {
		if receipt.EventID != receipt.StoredEventID || receipt.Session != receipt.OwedTo {
			o.Misreceived = append(o.Misreceived, receipt)
		}
	}
	found := committed.found(act.Stored)
	o.CommittedEffects, o.CommittedAt = committed.effects(), committed.At
	o.Sends, o.Unsent = sendEffects(act.Sends, found)
	switch name {
	case "lost_publish_answer":
		o.AnswerWhole = act.ListenerStatus.wholeAnswerOf(publishRoute, o.SenderAt)
	case "paused_former_holder", "role_transfer_unread_mail":
		if act.HoldersBefore != nil {
			o.FormerHolder = act.HoldersBefore.Holder
		}
		if act.HoldersAfter != nil {
			o.CurrentHolder = act.HoldersAfter.Holder
		}
		o.FormerHolderPaused = act.Claim != nil && act.Claim.FormerHolderDisconnected
		if act.Unread != nil {
			o.UnreadBefore = act.Unread.Unread
		}
		handovers, o.CommittedEffects = faultHandovers(found, receipts)
		for _, message := range handovers {
			o.CommittedEffects = append(o.CommittedEffects, message.EventID)
		}
	case "expired_or_restored_stream":
		o.RemovalObserved = act.Expiry.removalObserved()
		o.Gap = gapTold(act, frames, registrations)
	}
	return o, handovers
}

func sendEffects(sends []FaultSend, committed []FaultMessage) (effects []FaultSendEffect, unsent []string) {
	byNumber := map[int][]string{}
	for _, message := range committed {
		if message.Send == nil || !slices.ContainsFunc(sends, func(send FaultSend) bool { return send.N == *message.Send }) {
			unsent = append(unsent, message.EventID)
			continue
		}
		if ids := byNumber[*message.Send]; !slices.Contains(ids, message.EventID) {
			byNumber[*message.Send] = append(ids, message.EventID)
		}
	}
	effects = []FaultSendEffect{}
	for _, send := range sends {
		effect := FaultSendEffect{N: send.N, Outcome: send.Outcome, Committed: nonNilSlice(byNumber[send.N])}
		switch send.Outcome {
		case "accepted":
			effect.Agrees = len(effect.Committed) == 1
		case "refused":
			effect.Agrees = len(effect.Committed) == 0
		case "unknown":
			effect.Agrees = len(effect.Committed) <= 1
		}
		effects = append(effects, effect)
	}
	return effects, unsent
}

func gapTold(act StoreFaultAct, frames []FrameTranscript, registrations []RegistrationTranscript) *GapTold {
	if act.Resume == nil || act.Expiry == nil {
		return nil
	}
	since := act.Expiry.LoweredAt
	var told *GapTold
	tell := func(by string, at time.Time) {
		if told == nil || at.Before(told.At) {
			told = &GapTold{By: by, At: at, AfterMS: float64(at.Sub(since)) / float64(time.Millisecond), ResumeSeq: act.Resume.Seq}
		}
	}
	for _, answer := range registrations {
		if answer.SessionID == act.Target && answer.GapAnswer && answer.Status/100 == 2 && !answer.At.Before(since) && answer.ResumePresent &&
			answer.ResumeSeq == act.Resume.Seq && answer.ResumeStreamID == act.Resume.StreamID {
			tell(gapByRegistration, answer.At)
		}
	}
	var first *FrameTranscript
	for i, frame := range frames {
		if frame.SessionID == act.Target && !frame.ReceivedAt.Before(since) && (first == nil || frame.ReceivedAt.Before(first.ReceivedAt)) {
			first = &frames[i]
		}
	}
	if first != nil && first.GapHeader {
		tell(gapByFrame, first.ReceivedAt)
	}
	return told
}

func (f *storeFault) recordOwnReads(o StoreFaultObservations) {
	act := f.act
	switch f.rec.Name {
	case "lost_publish_answer":
		f.rec.Fields["listener_status"] = act.ListenerStatus
	case "paused_former_holder", "role_transfer_unread_mail":
		f.rec.Fields["former_holder"], f.rec.Fields["current_holder"], f.rec.Fields["claim"] = o.FormerHolder, o.CurrentHolder, act.Claim
		if f.rec.Name == "paused_former_holder" {
			f.rec.Fields["former_holder_paused"] = o.FormerHolderPaused
			f.rec.Fields["pause"] = "a communication pause, not an OS process suspension: the former holder's connection closed and its registrations and frame reads stopped, without deregistering, then it resumed with its session epoch, client instance, roles and resume point"
		} else {
			f.rec.Fields["unread_before"] = o.UnreadBefore
		}
	case "expired_or_restored_stream":
		f.rec.Fields["removal_observed"], f.rec.Fields["gap_told"], f.rec.Fields["gap_observed"] = o.RemovalObserved, o.Gap, o.Gap.inTime()
	}
}

func (g *GapTold) inTime() bool {
	return g != nil && g.AfterMS <= float64(gapToldBound)/float64(time.Millisecond)
}

func (f *storeFault) disarm() error {
	return f.disarmWith(func() error {
		if !f.acted || f.injector.Restore == nil {
			return nil
		}
		ctx, cancel := context.WithTimeout(context.Background(), f.e.bound())
		defer cancel()
		return f.injector.Restore(ctx, f.act)
	})
}

// FaultReceipt is one distinct receipt of a store fault's message: the session, the message's
// stream sequence, the event id that the frame itself carried, how many such frames the session
// took, and when the first came. StoredEventID is the event id of the message that the stream holds
// at that sequence, and OwedTo the session it was stored for: its agent subject's, or the fault's
// target for a topic.
type FaultReceipt struct {
	Session       string    `json:"session"`
	StreamSeq     uint64    `json:"stream_seq"`
	EventID       string    `json:"event_id"`
	StoredEventID string    `json:"stored_event_id"`
	OwedTo        string    `json:"owed_to"`
	Frames        int       `json:"frames"`
	FirstAt       time.Time `json:"first_at"`
}

// FaultHandover is one of a role fault's messages and what became of it once its role moved: the
// stream sequences of its first store, of its copy on the role's kept lane and of the forward that
// handed that copy to the next holder, each nil for none, and who received the message first, by
// the first store or by the forward, nil where no transcript holds it.
type FaultHandover struct {
	EventID    string     `json:"event_id"`
	StreamSeq  uint64     `json:"stream_seq"`
	KeptCopy   *uint64    `json:"kept_copy_seq"`
	Forward    *uint64    `json:"forward_seq"`
	ReceivedBy *string    `json:"received_by"`
	ReceivedAt *time.Time `json:"received_at"`
}

func faultHandovers(stored []FaultMessage, receipts []FaultReceipt) (handovers []FaultHandover, repeated []string) {
	stored = slices.SortedFunc(slices.Values(stored), func(a, b FaultMessage) int { return cmp.Compare(a.StreamSeq, b.StreamSeq) })
	handovers = []FaultHandover{}
	index := map[string]int{}
	for _, m := range stored {
		_, _, kept := bus.ParseKeptRoleSubject(m.Subject)
		i, known := index[m.EventID]
		if !known {
			i = len(handovers)
			index[m.EventID] = i
			handovers = append(handovers, FaultHandover{EventID: m.EventID, StreamSeq: m.StreamSeq})
		}
		switch message := &handovers[i]; {
		case kept:
			message.KeptCopy = new(m.StreamSeq)
		case known && message.KeptCopy != nil:
			message.Forward = new(m.StreamSeq)
		case known:
			repeated = append(repeated, m.EventID)
		}
	}
	for _, receipt := range receipts {
		i, known := index[receipt.EventID]
		if !known {
			continue
		}
		if message := &handovers[i]; message.ReceivedAt == nil || receipt.FirstAt.Before(*message.ReceivedAt) {
			message.ReceivedBy, message.ReceivedAt = new(receipt.Session), new(receipt.FirstAt)
		}
	}
	return handovers, repeated
}

func faultReceipts(frames []FrameTranscript, messages []FaultMessage, target string) []FaultReceipt {
	type receipt struct {
		faultDeliveryKey
		eventID string
	}
	bySeq := make(map[uint64]FaultMessage, len(messages))
	for _, m := range messages {
		bySeq[m.StreamSeq] = m
	}
	receipts := []FaultReceipt{}
	index := map[receipt]int{}
	for _, frame := range frames {
		message, ok := bySeq[frame.StreamSeq]
		if !ok || frame.StreamSeq == 0 {
			continue
		}
		key := receipt{faultDeliveryKey{frame.SessionID, frame.StreamSeq}, frame.EventID}
		if i, seen := index[key]; seen {
			receipts[i].Frames++
			continue
		}
		index[key] = len(receipts)
		owedTo, direct := agentSubjectSession(message.Subject)
		if !direct {
			owedTo = target
		}
		receipts = append(receipts, FaultReceipt{Session: frame.SessionID, StreamSeq: frame.StreamSeq, EventID: frame.EventID,
			StoredEventID: message.EventID, OwedTo: owedTo, Frames: 1, FirstAt: frame.ReceivedAt})
	}
	return receipts
}

func receiptEffects(receipts []FaultReceipt) []string {
	effects := make([]string, 0, len(receipts))
	for _, r := range receipts {
		effects = append(effects, r.EventID)
	}
	return effects
}

func gapNoticesSince(registrations []RegistrationTranscript, frames []FrameTranscript, session string, since time.Time) int {
	return countGapNotices(
		slices.DeleteFunc(slices.Clone(registrations), func(r RegistrationTranscript) bool { return r.SessionID != session || r.At.Before(since) }),
		slices.DeleteFunc(slices.Clone(frames), func(f FrameTranscript) bool { return f.SessionID != session || f.ReceivedAt.Before(since) }))
}

func compareStoreFault(name string, o StoreFaultObservations) (agree bool, missing string) {
	received, committed := slices.Sorted(slices.Values(o.RecipientEffects)), slices.Sorted(slices.Values(o.CommittedEffects))
	agree = slices.Equal(received, committed) && len(slices.Compact(slices.Clone(committed))) == len(committed) &&
		len(o.Misreceived) == 0 && len(o.Unsent) == 0 && !slices.ContainsFunc(o.Sends, func(send FaultSendEffect) bool { return !send.Agrees })
	moved := o.FormerHolder != "" && o.CurrentHolder != "" && o.FormerHolder != o.CurrentHolder
	switch {
	case name == "lost_publish_answer" && o.SenderStatus != "unknown":
		missing = fmt.Sprintf("its sender read %q, not an unknown outcome", o.SenderStatus)
	case name == "lost_publish_answer" && !o.AnswerWhole:
		missing = "the hop had no whole answer to " + publishRoute + " before it cut the sender, or the sender returned before that cut"
	case name == "paused_former_holder" && !o.FormerHolderPaused:
		missing = "the former holder was not paused when the role was claimed"
	case name == "role_transfer_unread_mail" && o.UnreadBefore == 0:
		missing = "the former holder had no unread message before the claim"
	case (name == "paused_former_holder" || name == "role_transfer_unread_mail") && !moved:
		missing = fmt.Sprintf("the role was held by %q before the claim and by %q after it", o.FormerHolder, o.CurrentHolder)
	case name == "expired_or_restored_stream" && !o.RemovalObserved:
		missing = "the stream did not remove each of its messages"
	case name == "expired_or_restored_stream" && o.Gap == nil:
		missing = "the target was told no gap for the resume point it held before the removed messages"
	case name == "expired_or_restored_stream" && !o.Gap.inTime():
		missing = fmt.Sprintf("the target was told the gap %s after the removal, later than %s", time.Duration(o.Gap.AfterMS*float64(time.Millisecond)).Round(time.Millisecond), gapToldBound)
	case name != "expired_or_restored_stream" && len(committed) == 0:
		missing = "the stream holds none of its messages"
	}
	return agree, missing
}

type faultDeliveryKey struct {
	session  string
	sequence uint64
}
