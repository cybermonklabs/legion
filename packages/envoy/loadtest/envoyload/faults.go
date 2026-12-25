package envoyload

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/envoy/loadtest/listenerclient"
)

// FaultRecord uses the event envelope, with fault-specific comparison fields.
type FaultRecord = EventRecord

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
// duplicate stays in the list.
type StoreFaultObservations struct {
	SenderStatus       string
	SenderAt           time.Time
	RecipientEffects   []string
	RecipientAt        time.Time
	CommittedEffects   []string
	CommittedAt        time.Time
	FormerHolder       string
	CurrentHolder      string
	FormerHolderPaused bool
	UnreadBefore       int
	RemovalObserved    bool
	GapObserved        bool
}

// ListenerMetricsRead is one listener replica's raw /metrics answer: the replica, when the read
// ended, the body as the listener answered it, and the stored object that keeps the body.
type ListenerMetricsRead struct {
	InstanceID string    `json:"instance_id"`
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
// holder's unread messages, the listener's answer the sender lost, the stream's expiry).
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
	Expiry           *StreamExpiryRead    `json:"expiry,omitempty"`
}

// FaultSend is one send of a store fault as its sender read the call: the sender, the session or
// topic it sent to, the outcome (accepted for a 2xx answer, refused for an answer outside 2xx with
// its status, unknown for a call that got no HTTP answer), the error, and when the call returned.
type FaultSend struct {
	Session string    `json:"session"`
	To      string    `json:"to"`
	Outcome string    `json:"outcome"`
	Status  int       `json:"status"`
	Error   string    `json:"error"`
	At      time.Time `json:"at"`
}

// FaultMessage is one of a store fault's messages as the stream stored it, its marker found in its
// body: its stream sequence, subject, event id, sender session and stored time.
type FaultMessage struct {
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
// after it: the stream's MaxAge, duplicate window and first sequence before, the MaxAge and window
// it set and when, then the first sequence, which of the fault's messages are gone and which
// remain, and when that read ended.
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
// of its stored messages by stream sequence, each copy of its messages on the role's kept lane
// after the act's fence, the expiry fault's read of the stream's MaxAge, and when the read ended.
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
	for _, m := range c.Copies {
		effects = append(effects, m.EventID)
	}
	return effects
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

func faultSend(session, to string, err error, at time.Time) FaultSend {
	s := FaultSend{Session: session, To: to, At: at}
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
	// runStep reads the listeners' /metrics after the window for this fault's cut, not finalize.
	{"count_at_send", []EventWait{FixedWait(faultMetricsBound)}},
	{"lost_publish_answer", []EventWait{SettleWait, FixedWait(answerHopCloseGrace), FixedWait(faultFinalizeBound)}},
	{"paused_former_holder", []EventWait{FixedWait(faultFinalizeBound), SettleWait}},
	{"role_transfer_unread_mail", []EventWait{FixedWait(faultFinalizeBound)}},
	{"expired_or_restored_stream", []EventWait{FixedWait(faultFinalizeBound), SettleWait}},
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
	StreamID          string
	DropEvidenceErr   error
	Absent            map[string]bool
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
	before []ListenerMetricsRead
}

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
	absent, err := runMaker(ctx, f.e, ScheduledEvent{Name: "absent_recipients", Params: map[string]any{"share": share}})
	f.e.evidence(&f.rec, "absent_recipients", absent.Fields)
	if err != nil {
		return f.fail(err)
	}
	f.armed, f.bounds.ArmedAt = true, faultTime(f.e.now())
	before, err := faults.ReadListenerMetrics(ctx, "before")
	f.keepReads("metrics_before", before)
	if err != nil {
		return f.fail(err)
	}
	if len(before) == 0 {
		return f.fail(errors.New("count_at_send: no listener's /metrics was read before the window"))
	}
	f.before = before
	return nil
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
	InstanceID  string                 `json:"instance_id"`
	BeforeAt    time.Time              `json:"before_at"`
	AfterAt     time.Time              `json:"after_at"`
	Observation CountAtSendObservation `json:"observation"`
}

func (f *countAtSendFault) finalize(_ context.Context, cut faultCut) error {
	f.cutBoundaries(cut)
	if !f.armed {
		return f.incomplete(errors.New("count_at_send was not armed: the step ended before its schedule's clock started"))
	}
	if len(cut.AfterMetrics) > 0 || cut.AfterMetricsErr != nil {
		f.keepReads("metrics_after", cut.AfterMetrics)
	}
	f.e.evidence(&f.rec, "absent_sessions", slices.Sorted(maps.Keys(cut.Absent)))
	if f.before == nil {
		return f.incomplete(errors.New("count_at_send has no /metrics reads before its window"))
	}
	if cut.AfterMetricsErr != nil {
		return f.fail(fmt.Errorf("count_at_send: the /metrics reads after the window: %w", cut.AfterMetricsErr))
	}
	after := make(map[string]ListenerMetricsRead, len(cut.AfterMetrics))
	for _, read := range cut.AfterMetrics {
		after[read.InstanceID] = read
	}
	observations := []countAtSendListener{}
	var errs []error
	var before, afterCount, delta, receipts int64
	var frames []FrameTranscript
	for _, b := range f.before {
		a, ok := after[b.InstanceID]
		if !ok {
			errs = append(errs, fmt.Errorf("count_at_send: listener %s has no /metrics read after the window", b.InstanceID))
			continue
		}
		delete(after, b.InstanceID)
		frames = frames[:0]
		for _, frame := range cut.Frames {
			if frame.ListenerInstance == b.InstanceID && !frame.AnsweredAt.Before(b.At) && !frame.AnsweredAt.After(a.At) {
				frames = append(frames, frame)
			}
		}
		o, err := ObserveCountAtSend(b.Body, a.Body, frames)
		if err != nil {
			errs = append(errs, fmt.Errorf("listener %s: %w", b.InstanceID, err))
			continue
		}
		observations = append(observations, countAtSendListener{InstanceID: b.InstanceID, BeforeAt: b.At, AfterAt: a.At, Observation: o})
		before, afterCount, delta, receipts = before+o.BeforeDelivered, afterCount+o.AfterDelivered, delta+o.DeliveredDelta, receipts+o.DistinctReceipts
	}
	for _, instance := range slices.Sorted(maps.Keys(after)) {
		errs = append(errs, fmt.Errorf("count_at_send: listener %s has no /metrics read before the window", instance))
	}
	f.e.evidence(&f.rec, "count_at_send_observations", observations)
	if len(errs) > 0 {
		return f.fail(errors.Join(errs...))
	}
	excess := delta - receipts
	f.rec.Fields["distinct_receipts"], f.rec.Fields["excess"] = receipts, excess
	f.rec.Fields["delivered_counter"] = map[string]int64{"before": before, "after": afterCount, "delta": delta}
	f.rec.Fields["fault_seen"] = excess > 0
	if excess <= 0 {
		return f.fail(errors.New("count_at_send was not observed as an excess over distinct receipts"))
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
	var o StoreFaultObservations
	defer func() { f.e.evidence(&f.rec, "fault_observations", o) }()
	if len(f.act.Sends) == 0 {
		return f.fail(fmt.Errorf("%s has no sender status: the act made no send", name))
	}
	o.SenderStatus, o.SenderAt = senderStatus(f.act.Sends)
	f.rec.Fields["sender_status"] = FaultComparisonSide{Source: "the sender's own call outcomes", Value: o.SenderStatus, At: faultTime(o.SenderAt)}
	f.recordOwnReads(&o)
	committed, committedErr := f.injector.Committed(ctx, f.act)
	f.e.evidence(&f.rec, "committed_read", committed)
	if cut.ComparisonCutAt.IsZero() {
		return f.fail(fmt.Errorf("%s has no transcript snapshot: the comparison cut has no time", name))
	}
	receipts := faultReceipts(cut.Frames, slices.Concat(f.act.Stored, committed.Copies))
	f.e.evidence(&f.rec, "fault_receipts", receipts)
	o.RecipientEffects, o.RecipientAt = receiptEffects(receipts), cut.ComparisonCutAt
	f.rec.Fields["recipient_transcript"] = FaultComparisonSide{Source: "the recipients' transcripts at the comparison cut", Value: nonNilSlice(o.RecipientEffects), At: faultTime(o.RecipientAt)}
	if name == "expired_or_restored_stream" {
		notices := gapNoticesSince(cut, f.act.Target, f.act.ActedAt)
		o.GapObserved = notices > 0
		f.rec.Fields["gap_notices"], f.rec.Fields["gap_observed"] = notices, o.GapObserved
	}
	if committedErr != nil {
		return f.fail(fmt.Errorf("%s: the committed read: %w", name, committedErr))
	}
	if committed.At.IsZero() {
		return f.fail(fmt.Errorf("%s: the committed read has no read time", name))
	}
	o.CommittedEffects, o.CommittedAt = committed.effects(), committed.At
	f.rec.Fields["committed_effect"] = FaultComparisonSide{Source: "the stream's stored messages read after the settle", Value: o.CommittedEffects, At: faultTime(o.CommittedAt)}
	if name == "expired_or_restored_stream" {
		if committed.MaxAge == nil {
			return f.fail(fmt.Errorf("%s: the committed read has no read of the stream's MaxAge", name))
		}
		f.rec.Fields["max_age_restored"] = *committed.MaxAge
	}
	agree, seen := compareStoreFault(name, o)
	f.rec.Fields["agree"], f.rec.Fields["detected"], f.rec.Fields["fault_seen"] = agree, seen, seen
	if !seen {
		return f.fail(fmt.Errorf("%s was not observed", name))
	}
	return nil
}

func (f *storeFault) recordOwnReads(o *StoreFaultObservations) {
	act := f.act
	switch f.rec.Name {
	case "lost_publish_answer":
		f.rec.Fields["listener_status"] = act.ListenerStatus
	case "paused_former_holder", "role_transfer_unread_mail":
		if act.HoldersBefore != nil {
			o.FormerHolder = act.HoldersBefore.Holder
		}
		if act.HoldersAfter != nil {
			o.CurrentHolder = act.HoldersAfter.Holder
		}
		f.rec.Fields["former_holder"], f.rec.Fields["current_holder"], f.rec.Fields["claim"] = o.FormerHolder, o.CurrentHolder, act.Claim
		if f.rec.Name == "paused_former_holder" {
			o.FormerHolderPaused = act.Claim != nil && act.Claim.FormerHolderDisconnected
			f.rec.Fields["former_holder_paused"] = o.FormerHolderPaused
			f.rec.Fields["pause"] = "a communication pause, not an OS process suspension: the former holder's connection closed and its registrations and frame reads stopped, without deregistering, then it resumed with its session epoch, client instance, roles and resume point"
		} else {
			if act.Unread != nil {
				o.UnreadBefore = act.Unread.Unread
			}
			f.rec.Fields["unread_before"] = o.UnreadBefore
		}
	case "expired_or_restored_stream":
		o.RemovalObserved = act.Expiry.removalObserved()
		f.rec.Fields["removal_observed"] = o.RemovalObserved
	}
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
// stream sequence and event id, how many frames of it the session took, and when the first came.
type FaultReceipt struct {
	Session   string    `json:"session"`
	StreamSeq uint64    `json:"stream_seq"`
	EventID   string    `json:"event_id"`
	Frames    int       `json:"frames"`
	FirstAt   time.Time `json:"first_at"`
}

func faultReceipts(frames []FrameTranscript, messages []FaultMessage) []FaultReceipt {
	bySeq := make(map[uint64]FaultMessage, len(messages))
	for _, m := range messages {
		bySeq[m.StreamSeq] = m
	}
	receipts := []FaultReceipt{}
	index := map[faultDeliveryKey]int{}
	for _, frame := range frames {
		message, ok := bySeq[frame.StreamSeq]
		if !ok || frame.StreamSeq == 0 {
			continue
		}
		key := faultDeliveryKey{frame.SessionID, frame.StreamSeq}
		if i, seen := index[key]; seen {
			receipts[i].Frames++
			continue
		}
		index[key] = len(receipts)
		receipts = append(receipts, FaultReceipt{Session: frame.SessionID, StreamSeq: frame.StreamSeq, EventID: message.EventID, Frames: 1, FirstAt: frame.ReceivedAt})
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

func gapNoticesSince(cut faultCut, session string, since time.Time) int {
	var registrations []RegistrationTranscript
	for _, r := range cut.Registrations {
		if r.SessionID == session && !r.At.Before(since) {
			registrations = append(registrations, r)
		}
	}
	var frames []FrameTranscript
	for _, frame := range cut.Frames {
		if frame.SessionID == session && !frame.ReceivedAt.Before(since) {
			frames = append(frames, frame)
		}
	}
	return countGapNotices(registrations, frames)
}

func compareStoreFault(name string, o StoreFaultObservations) (agree, seen bool) {
	received, committed := slices.Clone(o.RecipientEffects), slices.Clone(o.CommittedEffects)
	slices.Sort(received)
	slices.Sort(committed)
	agree = slices.Equal(received, committed) && len(slices.Compact(slices.Clone(received))) == len(received) && len(slices.Compact(slices.Clone(committed))) == len(committed)
	switch o.SenderStatus {
	case "accepted":
		agree = agree && len(committed) > 0
	case "refused":
		agree = agree && len(committed) == 0
	case "unknown":
	default:
		agree = false
	}
	switch name {
	case "lost_publish_answer":
		seen = o.SenderStatus == "unknown" && len(committed) > 0
	case "paused_former_holder":
		seen = o.FormerHolderPaused && o.FormerHolder != "" && o.CurrentHolder != "" && o.FormerHolder != o.CurrentHolder && len(committed) > 0
	case "role_transfer_unread_mail":
		seen = o.UnreadBefore > 0 && o.FormerHolder != "" && o.CurrentHolder != "" && o.FormerHolder != o.CurrentHolder && len(committed) > 0
	case "expired_or_restored_stream":
		seen = o.RemovalObserved && o.GapObserved
	}
	return agree, seen
}

type faultDeliveryKey struct {
	session  string
	sequence uint64
}
