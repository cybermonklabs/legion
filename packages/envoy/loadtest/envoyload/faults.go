package envoyload

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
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
	// ReadListenerMetrics reads each live listener replica's raw /metrics answer when ("before" or
	// "after") count_at_send's window, and keeps each complete body as an object. A refusal, empty
	// body or body-read error is an error, never an empty read or partial snapshot.
	ReadListenerMetrics func(ctx context.Context, when string) ([]ListenerMetricsRead, error)
	// CountAtSendBuild refuses unless every live listener runs a build with the tag
	// envoyharnessfault (faultBuildTag), and answers that build's identity as evidence.
	CountAtSendBuild func() (evidence any, err error)
	// The store faults' injection points, one for each (README.md, "The event catalogue").
	LosePublishAnswer  StoreFaultInjector
	PauseFormerHolder  StoreFaultInjector
	TransferUnreadMail StoreFaultInjector
	ExpireStream       StoreFaultInjector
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
// After, in the schedule's action loop beside the profile's own operations, and fills the fault's
// one StoreFaultAct. A step holds only its own few calls and never waits: a fault whose act needs a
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

// removalObserved is whether the read after the change shows the removal: each of the fault's
// messages gone and the stream's first sequence moved.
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

// effects is the committed effects the read found: the event id of each stored message found and
// of each kept-lane copy, a duplicate kept.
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

// sendOutcome is how a sender reads its call that ended with err: accepted for a 2xx answer,
// refused with its status for an answer outside 2xx (listenerclient.Refusal), and unknown for a
// call that got no HTTP answer.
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

// faultSend is the record of a send from session to to that returned err at at.
func faultSend(session, to string, err error, at time.Time) FaultSend {
	s := FaultSend{Session: session, To: to, At: at}
	s.Outcome, s.Status = sendOutcome(err)
	if err != nil {
		s.Error = err.Error()
	}
	return s
}

// senderStatus is the outcome sends share, mixed where they differ, and when the last returned.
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

// plantedFaultNames are the planted faults of the catalogue (README.md, "The event catalogue").
var plantedFaultNames = []string{"drop_after_storage", "count_at_send", "lost_publish_answer", "paused_former_holder", "role_transfer_unread_mail", "expired_or_restored_stream"}

// storeFaultNames is the read-only store-fault suffix of the catalogue.
var storeFaultNames = plantedFaultNames[2:]

func init() {
	for _, name := range plantedFaultNames {
		RegisterEventMaker(name, "fault", refusePlantedFaultAsEvent)
	}
}

// refusePlantedFaultAsEvent is each planted fault's registered maker, which keeps the catalogue's
// names and kinds. A planted fault runs over its phase's first step (startPlantedFault), never as
// one event at an offset, so the maker refuses rather than plant it on another path.
func refusePlantedFaultAsEvent(_ context.Context, e *EventContext, event ScheduledEvent) (EventRecord, error) {
	record := beginEvent(e, event)
	record.Outcome = "refused"
	return finishEvent(e, record, fmt.Errorf("%s is a planted fault: it runs over its phase's first step, armed before the schedule's clock and removed after the comparison cut, never as an event at an offset", event.Name))
}

// plantedFault is one planted fault over its phase's first step. arm runs before the schedule's
// clock starts; acts are the schedule operations that plant a store fault from the measured
// window's start on (start), none for another fault; finalize runs at the step's comparison cut
// while the fault is still in effect, and fills the record; disarm runs last on every path, removes
// what arm installed, and runs once however often it is called. The record keeps the event
// envelope: a stage's failure leaves it failed with its error and every evidence gathered so far.
type plantedFault interface {
	arm(ctx context.Context) error
	acts(start time.Duration) []ScheduleAct
	finalize(ctx context.Context, cut faultCut) error
	disarm() error
	record() EventRecord
}

// faultCut is what the step's accounting computed at its comparison cut: the transcripts at the
// cut (frames and registration answers), the storage-to-receipt counts of the stored messages of
// the measured window, the sessions intentionally absent, the step's boundaries, count_at_send's
// /metrics reads after its window, taken before the transcripts were cut, and, for
// drop_after_storage alone, each delivery the same count found lost (DeliveryAccounting.OnLost).
type faultCut struct {
	Frames            []FrameTranscript
	Registrations     []RegistrationTranscript
	Counts            StorageToReceiptSummary
	Lost              []LostDelivery
	Absent            map[string]bool
	MeasuredFrom      time.Time
	WorkloadStoppedAt time.Time
	SettledAt         time.Time
	ComparisonCutAt   time.Time
	AfterMetrics      []ListenerMetricsRead
	AfterMetricsErr   error
}

// faultBoundaries are a planted fault's times (results-v1.schema.json, fault_boundaries): when it
// was armed, the measured window's start and the schedule's end, when the deliveries settled,
// when the transcripts were cut for the comparison, and when the fault was removed. A time the
// step did not reach is null.
type faultBoundaries struct {
	ArmedAt           *time.Time `json:"armed_at"`
	MeasuredFrom      *time.Time `json:"measured_from"`
	WorkloadStoppedAt *time.Time `json:"workload_stopped_at"`
	SettledAt         *time.Time `json:"settled_at"`
	ComparisonCutAt   *time.Time `json:"comparison_cut_at"`
	RemovedAt         *time.Time `json:"removed_at"`
}

// isStoreFault is whether name is a store fault, planted by its act at the measured window's start.
func isStoreFault(name string) bool {
	return slices.Contains(storeFaultNames, name)
}

// startPlantedFault begins event's planted fault over e, its record begun and nothing armed yet.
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

// faultBase is the record, the boundaries and the stage state each planted fault shares. All its
// stages run on the step's goroutine.
type faultBase struct {
	e      *EventContext
	rec    EventRecord
	bounds faultBoundaries
	// err is every stage's error so far, the record's error.
	err error
	// armed is whether the fault is in effect, so disarm has something to remove.
	armed    bool
	disarmed bool
}

// fail keeps err among the record's errors and returns it.
func (b *faultBase) fail(err error) error {
	if err != nil {
		b.err = errors.Join(b.err, err)
	}
	return err
}

// incomplete is finalize's answer for a fault with nothing to compare: nil where an earlier stage
// already failed the record, else err.
func (b *faultBase) incomplete(err error) error {
	if b.err != nil {
		return nil
	}
	return b.fail(err)
}

// acts plants nothing: only a store fault acts from the measured window's start.
func (b *faultBase) acts(time.Duration) []ScheduleAct { return nil }

// cutBoundaries records the step's boundaries the cut carries.
func (b *faultBase) cutBoundaries(cut faultCut) {
	b.bounds.MeasuredFrom = faultTime(cut.MeasuredFrom)
	b.bounds.WorkloadStoppedAt = faultTime(cut.WorkloadStoppedAt)
	b.bounds.SettledAt = faultTime(cut.SettledAt)
	b.bounds.ComparisonCutAt = faultTime(cut.ComparisonCutAt)
}

// disarmWith runs remove once, and only while the fault is in effect, and records removed_at.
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

// record is the fault's record so far: failed with every stage's error where one failed, its
// boundaries, and ended at its removal once it was removed.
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

// faultTime is t, nil where it is zero.
func faultTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

// frameAdmitter is a sessions driver whose relay frames pass an admission filter before a session
// records or answers them (ListenerSessions.SetFrameAdmission).
type frameAdmitter interface {
	SetFrameAdmission(func(FrameIdentity) bool)
	RejectedFrames() []RejectedFrame
}

// framePair is one stored message and recipient pair: the session and the message's stream and
// stream sequence.
type framePair struct {
	session, stream string
	seq             uint64
}

// dropFault is drop_after_storage: from its arm to its removal, the driver rejects each every-th
// distinct stored message and recipient pair before the recipient records or answers its frame,
// on every retry, and the step's accounting finds those deliveries lost.
type dropFault struct {
	faultBase
	admitter frameAdmitter
	mu       sync.Mutex
	every    int
	// pairs is each pair the filter has seen, and whether it is dropped.
	pairs map[framePair]bool
}

func (f *dropFault) arm(context.Context) error {
	every, err := eventCount(f.rec.Params, "every", 100)
	if err != nil {
		return f.fail(err)
	}
	if every == 0 {
		return f.fail(errors.New("drop_after_storage: every must be above 0"))
	}
	f.rec.Fields["every"] = every
	admitter, ok := f.e.Sessions.(frameAdmitter)
	if driven, wraps := f.e.Sessions.(interface{ admitter() (frameAdmitter, bool) }); wraps {
		admitter, ok = driven.admitter()
	}
	if !ok {
		return f.fail(errors.New("drop_after_storage needs a sessions driver with a frame admission filter"))
	}
	f.admitter, f.every, f.pairs = admitter, every, map[framePair]bool{}
	admitter.SetFrameAdmission(f.admit)
	f.armed, f.bounds.ArmedAt = true, faultTime(f.e.now())
	return nil
}

// admit is the drop's selection: each every-th distinct pair it sees is dropped, and a pair seen
// again keeps its first decision, so each retry of a dropped delivery is dropped too.
func (f *dropFault) admit(frame FrameIdentity) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := framePair{frame.SessionID, frame.StreamID, frame.StreamSeq}
	drop, seen := f.pairs[key]
	if !seen {
		drop = (len(f.pairs)+1)%f.every == 0
		f.pairs[key] = drop
	}
	return !drop
}

// finalize takes lost and lost_share from the accounting of the measured window and dropped from
// the driver's rejected frames up to the comparison cut. Its evidence keeps both sets apart: the
// rejected frames as the driver logged them, and the lost deliveries as the window's own count
// found them, never read from the rejected frames. A window with no loss did not show the fault,
// which is an error.
func (f *dropFault) finalize(_ context.Context, cut faultCut) error {
	f.cutBoundaries(cut)
	if !f.armed {
		return f.incomplete(errors.New("drop_after_storage was not armed: the step ended before its schedule's clock started"))
	}
	allRejected := f.admitter.RejectedFrames()
	rejected := allRejected[:0]
	pairs := map[framePair]bool{}
	for _, r := range allRejected {
		if !cut.ComparisonCutAt.IsZero() && r.At.After(cut.ComparisonCutAt) {
			continue
		}
		rejected = append(rejected, r)
		pairs[framePair{r.SessionID, r.StreamID, r.StreamSeq}] = true
	}
	dropped, lost := len(pairs), cut.Counts.Lost
	var share *float64
	if deliveries := cut.Counts.Delivered + lost; deliveries > 0 {
		share = new(float64(lost) / float64(deliveries))
	}
	seen := dropped > 0 && lost > 0
	f.rec.Fields["dropped"], f.rec.Fields["rejected_attempts"], f.rec.Fields["lost"], f.rec.Fields["lost_share"] = dropped, len(rejected), lost, share
	f.rec.Fields["fault_seen"] = seen
	f.e.evidence(&f.rec, "rejected_frames", nonNilSlice(rejected))
	f.e.evidence(&f.rec, "lost_deliveries", nonNilSlice(cut.Lost))
	f.e.evidence(&f.rec, "window_counts", cut.Counts)
	if !seen {
		return f.fail(errors.New("drop_after_storage was not observed as a lost stored delivery"))
	}
	return nil
}

func (f *dropFault) disarm() error {
	return f.disarmWith(func() error {
		f.admitter.SetFrameAdmission(nil)
		return nil
	})
}

// countAtSendFault is count_at_send: the listeners run the build with the tag envoyharnessfault,
// which counts a frame received where the relay sends it, and absent_share of the sessions stop
// answering, so the listeners' delivered count rises above the distinct receipts the sessions sent
// between a raw /metrics read before the window and one after it.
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
	// absent_recipients is part of the fault's arming, no event of the step, so it runs its maker
	// inside no bracket hook (runMaker), whose readings the fault would drop.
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

// keepReads adds each read's stored object to the record's snapshots, and the reads to its
// evidence as kind.
func (f *countAtSendFault) keepReads(kind string, reads []ListenerMetricsRead) {
	snapshots, _ := f.rec.Fields["snapshots"].([]ObjectRef)
	for _, read := range reads {
		snapshots = append(snapshots, read.Object)
	}
	f.rec.Fields["snapshots"] = nonNilSlice(snapshots)
	f.e.evidence(&f.rec, kind, nonNilSlice(reads))
}

// countAtSendListener is one listener's count_at_send observation, between its two reads.
type countAtSendListener struct {
	InstanceID  string                 `json:"instance_id"`
	BeforeAt    time.Time              `json:"before_at"`
	AfterAt     time.Time              `json:"after_at"`
	Observation CountAtSendObservation `json:"observation"`
}

// finalize compares each listener's delivered count in its before and after /metrics bodies with
// the distinct receipts of the frames that listener sent whose answers lie between its two reads,
// and sums them over the listeners. A listener with either read missing, or whose observation
// ObserveCountAtSend refuses, is missing evidence; no excess did not show the fault. Each is an
// error.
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

// disarm removes nothing at runtime: the tag is compiled into the listener, which counts at send
// for its whole process. It records the removal time and says so.
func (f *countAtSendFault) disarm() error {
	return f.disarmWith(func() error {
		f.e.evidence(&f.rec, "fault_removal", "the listener build with tags ["+faultBuildTag+"] counts at send for its whole process; nothing is removed at runtime")
		return nil
	})
}

// storeFault is one of the four store faults: its injector's steps plant it from the measured
// window's start, and its record compares three observations of it, each from its own source.
type storeFault struct {
	faultBase
	injector StoreFaultInjector
	act      StoreFaultAct
	// acted is whether the first step began, and ran how many steps ended without an error, in
	// order.
	acted bool
	ran   int
}

// storeInjector is the injector of the store fault name, the zero injector where faults holds none.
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

// arm plants nothing; it refuses a fault with no injector before the schedule's clock starts.
func (f *storeFault) arm(context.Context) error {
	if len(f.injector.Steps) == 0 || f.injector.Committed == nil || slices.ContainsFunc(f.injector.Steps, func(s StoreFaultStep) bool { return s.Run == nil }) {
		return f.fail(fmt.Errorf("%s has no injector: it needs its steps and its committed read", f.rec.Name))
	}
	f.armed, f.bounds.ArmedAt = true, faultTime(f.e.now())
	return nil
}

// acts are the injector's steps as schedule operations, each at start plus its offset.
func (f *storeFault) acts(start time.Duration) []ScheduleAct {
	acts := make([]ScheduleAct, 0, len(f.injector.Steps))
	for i, step := range f.injector.Steps {
		acts = append(acts, ScheduleAct{At: start + step.After, Run: func(ctx context.Context) error { return f.step(ctx, i, step) }})
	}
	return acts
}

// step runs the injector's step i into the fault's act. A step whose earlier step failed or did
// not run plants nothing more; a step's error fails the record, with the act read so far.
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

// finalize records the three observations, each with its own source and read time, the fault's
// own reads, and whether the observations agree and show the fault. The sender's status is its
// calls' outcomes as it read them; the recipients' effects are the receipts in the transcripts at
// the cut of the fault's messages (each one the act stored and each kept-lane copy the committed
// read found), one for each distinct session and stream sequence; the committed effects are
// Committed's read after the settle. Agreement is an observation, false or duplicate effects
// included. A fault not planted in full, an observation that is absent, failed or carries no read
// time, and a fault the observations do not show are errors, the record keeping what it read.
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
	// The observations so far are the record's evidence on every path from here, a failed one too.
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

// recordOwnReads takes the fault's own reads from its act into o and the record: the listener's
// answer the sender lost, the role's holders read from the claim store before and after the act
// and the recorded claim, the pause of the former holder, its unread messages, and the stream's
// removal of the fault's messages.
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

// disarm runs the injector's Restore, where it has one and the fault acted, so a step that did not
// run leaves no session disconnected and no answer policy changed.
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

// faultReceipts are the receipts in frames of messages, joined by stream sequence: one for each
// distinct session and stream sequence, in the order the first frame of each came.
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

// receiptEffects is the effect of each receipt, its message's event id: a second session's
// receipt of a message is a second effect.
func receiptEffects(receipts []FaultReceipt) []string {
	effects := make([]string, 0, len(receipts))
	for _, r := range receipts {
		effects = append(effects, r.EventID)
	}
	return effects
}

// gapNoticesSince is the gap notices session read from since on, as its client counts them
// (countGapNotices): its registration answers and frames at the cut from that time.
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
	// Duplicate effects are disagreement, not made invisible by deduplication.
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

// faultDeliveryKey is one delivery: a session and a stored message's stream sequence.
type faultDeliveryKey struct {
	session  string
	sequence uint64
}
