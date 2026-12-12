package envoyload

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"
)

// FaultRecord uses the event envelope, with fault-specific comparison fields.
type FaultRecord = EventRecord

type FaultComparisonSide struct {
	Source string     `json:"source"`
	Value  any        `json:"value"`
	At     *time.Time `json:"at"`
}

// StoreFaultObservations are read after the planted action, independently of its
// sender's answer. Effects are stable message/effect ids, not metric totals.
type StoreFaultObservations struct {
	SenderStatus       string
	RecipientEffects   []string
	CommittedEffects   []string
	FormerHolder       string
	CurrentHolder      string
	FormerHolderPaused bool
	UnreadBefore       int
	GapObserved        bool
	StreamRestored     bool
	At                 time.Time
}

type FaultCommandRunner func(context.Context, string, ...string) (string, error)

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
	// "after") count_at_send's window, and keeps each body as an object. A non-200 answer or an
	// empty body is an error, never an empty read.
	ReadListenerMetrics func(ctx context.Context, when string) ([]ListenerMetricsRead, error)
	// CountAtSendBuild refuses unless every live listener runs a build with the tag
	// envoyharnessfault (faultBuildTag), and answers that build's identity as evidence.
	CountAtSendBuild   func() (evidence any, err error)
	LosePublishAnswer  func(context.Context) (StoreFaultObservations, error)
	PauseFormerHolder  func(context.Context) (StoreFaultObservations, error)
	TransferUnreadMail func(context.Context) (StoreFaultObservations, error)
	ExpireOrRestore    func(context.Context) (StoreFaultObservations, error)
	// ObserveStoreFault reads the three observations after a backup restore,
	// without planting the action a second time.
	ObserveStoreFault func(context.Context, string) (StoreFaultObservations, error)
	Command           FaultCommandRunner
	Stream            string
	BackupDir         string
}

// plantedFaultNames are the planted faults of the catalogue (README.md, "The event catalogue").
var plantedFaultNames = []string{"drop_after_storage", "count_at_send", "lost_publish_answer", "paused_former_holder", "role_transfer_unread_mail", "expired_or_restored_stream"}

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
// clock starts; act runs at the measured window's start, and plants a store fault; finalize runs
// at the step's comparison cut while the fault is still in effect, and fills the record; disarm
// runs last on every path, removes what arm installed, and runs once however often it is called.
// The record keeps the event envelope: a stage's failure leaves it failed with its error and every
// evidence gathered so far.
type plantedFault interface {
	arm(ctx context.Context) error
	act(ctx context.Context) error
	finalize(ctx context.Context, cut faultCut) error
	disarm() error
	record() EventRecord
}

// faultCut is what the step's accounting computed at its comparison cut: the transcripts at the
// cut, the storage-to-receipt counts of the stored messages of the measured window, the sessions
// intentionally absent, the step's boundaries, and count_at_send's /metrics reads after its
// window, taken before the transcripts were cut.
type faultCut struct {
	Frames            []FrameTranscript
	Counts            StorageToReceiptSummary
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
	switch name {
	case "lost_publish_answer", "paused_former_holder", "role_transfer_unread_mail", "expired_or_restored_stream":
		return true
	}
	return false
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
		return &storeFault{faultBase: base}, nil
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

// act plants nothing: only a store fault acts at the measured window's start.
func (b *faultBase) act(context.Context) error { return nil }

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
// the driver's rejected frames up to the comparison cut. A window with no loss did not show the
// fault, which is an error.
func (f *dropFault) finalize(_ context.Context, cut faultCut) error {
	f.cutBoundaries(cut)
	if !f.armed {
		return f.incomplete(errors.New("drop_after_storage was not armed: the step ended before its schedule's clock started"))
	}
	rejected := []RejectedFrame{}
	pairs := map[framePair]bool{}
	for _, r := range f.admitter.RejectedFrames() {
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
	f.e.evidence(&f.rec, "rejected_frames", rejected)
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
	absent, err := RunEvent(ctx, f.e, ScheduledEvent{Name: "absent_recipients", Params: map[string]any{"share": share}})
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
	for _, b := range f.before {
		a, ok := after[b.InstanceID]
		if !ok {
			errs = append(errs, fmt.Errorf("count_at_send: listener %s has no /metrics read after the window", b.InstanceID))
			continue
		}
		delete(after, b.InstanceID)
		var frames []FrameTranscript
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

// storeFault is one of the four store faults: its injector plants the action at the measured
// window's start, and its record compares the three observations of it.
type storeFault struct {
	faultBase
	acted    bool
	observed *StoreFaultObservations
}

// storeInjector is the injector of the store fault name, nil where faults holds none.
func storeInjector(faults *FaultContext, name string) func(context.Context) (StoreFaultObservations, error) {
	if faults == nil {
		return nil
	}
	switch name {
	case "lost_publish_answer":
		return faults.LosePublishAnswer
	case "paused_former_holder":
		return faults.PauseFormerHolder
	case "role_transfer_unread_mail":
		return faults.TransferUnreadMail
	case "expired_or_restored_stream":
		return faults.ExpireOrRestore
	}
	return nil
}

// arm plants nothing; it refuses a fault with no injector before the schedule's clock starts.
func (f *storeFault) arm(context.Context) error {
	if storeInjector(f.e.Faults, f.rec.Name) == nil {
		return f.fail(fmt.Errorf("%s has no injector/observer", f.rec.Name))
	}
	f.armed, f.bounds.ArmedAt = true, faultTime(f.e.now())
	return nil
}

// act plants the fault with its injector and keeps the observations it reads. A stream restore
// takes a backup first, restores it after, and reads the observations again after the restore.
func (f *storeFault) act(ctx context.Context) error {
	f.acted = true
	name, faults := f.rec.Name, f.e.Faults
	makeFault := storeInjector(faults, name)
	if makeFault == nil {
		return f.fail(fmt.Errorf("%s has no injector/observer", name))
	}
	restore := name == "expired_or_restored_stream" && faults.Command != nil
	if restore {
		if faults.ObserveStoreFault == nil {
			return f.fail(errors.New("stream restore needs an independent post-restore observer"))
		}
		if faults.Stream == "" || faults.BackupDir == "" {
			return f.fail(errors.New("stream backup needs stream and destination"))
		}
		output, err := faults.Command(ctx, "nats", "stream", "backup", faults.Stream, faults.BackupDir)
		f.e.evidence(&f.rec, "nats_stream_backup", output)
		if err != nil {
			return f.fail(err)
		}
	}
	observed, err := makeFault(ctx)
	if restore && err == nil {
		output, commandErr := faults.Command(ctx, "nats", "stream", "restore", faults.BackupDir)
		f.e.evidence(&f.rec, "nats_stream_restore", output)
		if commandErr != nil {
			return f.fail(commandErr)
		}
		// Read the effects again after restore; command success alone proves no effect.
		observed, err = faults.ObserveStoreFault(ctx, name)
	}
	if err != nil {
		return f.fail(err)
	}
	f.observed = &observed
	f.e.evidence(&f.rec, "fault_observations", observed)
	return nil
}

// finalize records the three observations and whether they agree and show the fault. Agreement is
// an observation, false or duplicate effects included; observations with no read time, and a
// fault they do not show, are errors.
func (f *storeFault) finalize(_ context.Context, cut faultCut) error {
	f.cutBoundaries(cut)
	name := f.rec.Name
	if f.observed == nil {
		if !f.acted {
			return f.incomplete(fmt.Errorf("%s was not planted: the step ended before its measured window began", name))
		}
		return f.incomplete(fmt.Errorf("%s has no observations", name))
	}
	observed := *f.observed
	if observed.At.IsZero() {
		return f.fail(errors.New("fault observations have no read time"))
	}
	agree, seen := compareStoreFault(name, observed)
	f.rec.Fields["sender_status"] = FaultComparisonSide{Source: "sender answer", Value: observed.SenderStatus, At: &observed.At}
	f.rec.Fields["recipient_transcript"] = FaultComparisonSide{Source: "session transcripts", Value: nonNilSlice(observed.RecipientEffects), At: &observed.At}
	f.rec.Fields["committed_effect"] = FaultComparisonSide{Source: "independent stream/effect read", Value: nonNilSlice(observed.CommittedEffects), At: &observed.At}
	f.rec.Fields["agree"], f.rec.Fields["detected"], f.rec.Fields["fault_seen"] = agree, seen, seen
	if !seen {
		return f.fail(fmt.Errorf("%s was not observed", name))
	}
	return nil
}

func (f *storeFault) disarm() error { return f.disarmWith(nil) }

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
		seen = o.GapObserved || o.StreamRestored
	}
	return agree, seen
}

// faultDeliveryKey is one delivery: a session and a stored message's stream sequence.
type faultDeliveryKey struct {
	session  string
	sequence uint64
}
