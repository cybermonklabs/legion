package envoyload

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"
)

// FaultRecord uses the event envelope, with fault-specific comparison fields.
type FaultRecord = EventRecord

type FaultDelivery struct {
	Stored    StoredMessage
	SessionID string
}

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

// FaultContext supplies the fault injection points of the real transport. An
// absent injector is an error, never evidence that a fault was planted.
type FaultContext struct {
	// InstallDrop runs after storage and before delivery. A selected stored
	// message/recipient stays dropped on retries, not just on its first attempt.
	InstallDrop        func(context.Context, func(StoredMessage, string) bool) (func() error, error)
	RunDeliveries      func(context.Context) ([]FaultDelivery, error)
	DeliveredMetric    func(context.Context) (float64, error)
	MetricSnapshots    []ObjectRef
	EnableCountAtSend  func(context.Context) (func() error, error)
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

func init() {
	for _, name := range []string{"drop_after_storage", "count_at_send", "lost_publish_answer", "paused_former_holder", "role_transfer_unread_mail", "expired_or_restored_stream"} {
		RegisterEventMaker(name, "fault", makeSideAFault)
	}
}

func makeSideAFault(ctx context.Context, e *EventContext, event ScheduledEvent) (record EventRecord, err error) {
	record = beginEvent(e, event)
	defer func() { record, err = finishEvent(e, record, err) }()
	if e.Faults == nil || e.Sessions == nil {
		return record, errors.New("fault needs injectors and a sessions driver")
	}
	f := e.Faults
	switch event.Name {
	case "drop_after_storage":
		every, parseErr := eventCount(event.Params, "every", 100)
		if parseErr != nil {
			return record, parseErr
		}
		if every == 0 || f.InstallDrop == nil || f.RunDeliveries == nil {
			return record, errors.New("drop_after_storage needs a positive period and delivery injector")
		}
		record.Fields["every"] = every
		var deliveriesSeen, dropped int
		decisions := map[faultDeliveryKey]bool{}
		var mu sync.Mutex
		cleanup, injectErr := f.InstallDrop(ctx, func(message StoredMessage, session string) bool {
			mu.Lock()
			defer mu.Unlock()
			key := faultDeliveryKey{session, message.StreamSeq}
			if drop, exists := decisions[key]; exists {
				return drop
			}
			deliveriesSeen++
			drop := deliveriesSeen%every == 0
			decisions[key] = drop
			if drop {
				dropped++
			}
			return drop
		})
		if injectErr != nil {
			return record, injectErr
		}
		if cleanup == nil {
			return record, errors.New("drop injector returned no removal function")
		}
		defer func() { err = errors.Join(err, cleanup()) }()
		deliveries, runErr := f.RunDeliveries(ctx)
		if runErr != nil {
			return record, runErr
		}
		lost := missingFaultDeliveries(deliveries, e.Sessions.Transcripts())
		mu.Lock()
		droppedCount := dropped
		mu.Unlock()
		record.Fields["dropped"] = droppedCount
		record.Fields["lost"] = lost
		var share *float64
		if len(deliveries) > 0 {
			value := float64(lost) / float64(len(deliveries))
			share = &value
		}
		record.Fields["lost_share"] = share
		record.Fields["fault_seen"] = lost > 0 && droppedCount > 0
		e.evidence(&record, "stored_deliveries", deliveries)
		e.evidence(&record, "recipient_transcript", e.Sessions.Transcripts())
		if lost == 0 || droppedCount == 0 {
			return record, errors.New("drop_after_storage was not observed as a lost stored delivery")
		}
	case "count_at_send":
		share, parseErr := eventNumber(event.Params, "absent_share", 0.1)
		if parseErr != nil {
			return record, parseErr
		}
		if share <= 0 || share > 1 || f.DeliveredMetric == nil || f.EnableCountAtSend == nil || f.RunDeliveries == nil {
			return record, errors.New("count_at_send needs absent recipients, metrics and a tagged-build injector")
		}
		_, policyErr := RunEvent(ctx, e, ScheduledEvent{Name: "absent_recipients", Params: map[string]any{"share": share}})
		if policyErr != nil {
			return record, policyErr
		}
		cleanup, injectErr := f.EnableCountAtSend(ctx)
		if injectErr != nil {
			return record, injectErr
		}
		if cleanup == nil {
			return record, errors.New("count-at-send injector returned no removal function")
		}
		defer func() { err = errors.Join(err, cleanup()) }()
		before, readErr := f.DeliveredMetric(ctx)
		if readErr != nil {
			return record, readErr
		}
		deliveries, runErr := f.RunDeliveries(ctx)
		if runErr != nil {
			return record, runErr
		}
		after, readErr := f.DeliveredMetric(ctx)
		if readErr != nil {
			return record, readErr
		}
		// The listener counts a receipt at a message's first received or done, so the comparison
		// counts each of this fault's own deliveries with a successful receipt once: an earlier
		// event's frame, and a frame answered progress or nak, unanswered or failed, count none.
		_, receipts := faultDeliveryCounts(deliveries, e.Sessions.Transcripts(), successfulReceipt)
		delta := after - before
		excess := delta - float64(receipts)
		record.Fields["absent_share"], record.Fields["distinct_receipts"], record.Fields["excess"] = share, receipts, excess
		record.Fields["delivered_counter"] = map[string]float64{"before": before, "after": after, "delta": delta}
		snapshots := f.MetricSnapshots
		if snapshots == nil {
			snapshots = []ObjectRef{}
		}
		record.Fields["snapshots"], record.Fields["fault_seen"] = snapshots, excess > 0
		e.evidence(&record, "metrics_delivered_delta", record.Fields["delivered_counter"])
		e.evidence(&record, "recipient_transcript", e.Sessions.Transcripts())
		if excess <= 0 {
			return record, errors.New("count_at_send was not observed as an excess over distinct receipts")
		}
	default:
		var makeFault func(context.Context) (StoreFaultObservations, error)
		switch event.Name {
		case "lost_publish_answer":
			makeFault = f.LosePublishAnswer
		case "paused_former_holder":
			makeFault = f.PauseFormerHolder
		case "role_transfer_unread_mail":
			makeFault = f.TransferUnreadMail
		case "expired_or_restored_stream":
			makeFault = f.ExpireOrRestore
		default:
			return record, fmt.Errorf("unknown planted fault %q", event.Name)
		}
		if makeFault == nil {
			return record, fmt.Errorf("%s has no injector/observer", event.Name)
		}
		if event.Name == "expired_or_restored_stream" && f.Command != nil {
			if f.ObserveStoreFault == nil {
				return record, errors.New("stream restore needs an independent post-restore observer")
			}
			if f.Stream == "" || f.BackupDir == "" {
				return record, errors.New("stream backup needs stream and destination")
			}
			output, commandErr := f.Command(ctx, "nats", "stream", "backup", f.Stream, f.BackupDir)
			e.evidence(&record, "nats_stream_backup", output)
			if commandErr != nil {
				return record, commandErr
			}
		}
		observed, makeErr := makeFault(ctx)
		if event.Name == "expired_or_restored_stream" && f.Command != nil && makeErr == nil {
			output, commandErr := f.Command(ctx, "nats", "stream", "restore", f.BackupDir)
			e.evidence(&record, "nats_stream_restore", output)
			if commandErr != nil {
				return record, commandErr
			}
			// Read the effects again after restore; command success alone proves no effect.
			observed, makeErr = f.ObserveStoreFault(ctx, event.Name)
		}
		if makeErr != nil {
			return record, makeErr
		}
		if observed.At.IsZero() {
			return record, errors.New("fault observations have no read time")
		}
		agree, seen := compareStoreFault(event.Name, observed)
		record.Fields["sender_status"] = FaultComparisonSide{Source: "sender answer", Value: observed.SenderStatus, At: &observed.At}
		record.Fields["recipient_transcript"] = FaultComparisonSide{Source: "session transcripts", Value: nonNilSlice(observed.RecipientEffects), At: &observed.At}
		record.Fields["committed_effect"] = FaultComparisonSide{Source: "independent stream/effect read", Value: nonNilSlice(observed.CommittedEffects), At: &observed.At}
		record.Fields["agree"], record.Fields["detected"], record.Fields["fault_seen"] = agree, seen, seen
		e.evidence(&record, "fault_observations", observed)
		if !seen {
			return record, fmt.Errorf("%s was not observed", event.Name)
		}
		if !agree {
			return record, fmt.Errorf("%s sender, transcript and committed effect disagree", event.Name)
		}
	}
	return record, nil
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
		seen = o.GapObserved || o.StreamRestored
	}
	return agree, seen
}

func missingFaultDeliveries(deliveries []FaultDelivery, frames []FrameTranscript) int {
	eligible, arrived := faultDeliveryCounts(deliveries, frames, frameArrived)
	return eligible - arrived
}

type faultDeliveryKey struct {
	session  string
	sequence uint64
}

func distinctFaultDeliveries(deliveries []FaultDelivery) map[faultDeliveryKey]bool {
	out := make(map[faultDeliveryKey]bool, len(deliveries))
	for _, delivery := range deliveries {
		out[faultDeliveryKey{delivery.SessionID, delivery.Stored.StreamSeq}] = true
	}
	return out
}

// frameArrived is whether frame reached its session, whatever the session answered: a stored
// delivery that drop_after_storage loses is one no frame of reached its recipient.
func frameArrived(FrameTranscript) bool { return true }

// faultDeliveryCounts is the number of distinct deliveries (session and stream sequence), and how
// many of them have a frame among frames that counts holds for. A delivery counts once however
// many of its frames do; a frame of no delivery counts nothing.
func faultDeliveryCounts(deliveries []FaultDelivery, frames []FrameTranscript, counts func(FrameTranscript) bool) (eligible, counted int) {
	remaining := distinctFaultDeliveries(deliveries)
	eligible = len(remaining)
	for _, frame := range frames {
		key := faultDeliveryKey{frame.SessionID, frame.StreamSeq}
		if remaining[key] && counts(frame) {
			counted++
			delete(remaining, key)
		}
	}
	return eligible, counted
}
