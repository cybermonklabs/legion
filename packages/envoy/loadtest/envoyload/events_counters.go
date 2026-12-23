package envoyload

// events_counters.go is side B's makers (COUNTERS.md, "Side B's event catalogue"): pause_relays,
// restart_lost, repair_at_confirm, resume_session, plant_gap, forget_then_complete,
// uncounted_window and plant_unrelayed_at_bind, each registered with events.go's registry and
// recorded under events.<name>, and the kill fence, taken through events.go's hooks before a kill
// and before a SIGTERM.
//
// A maker acts through optional extensions of the session driver, as the refusal makers act
// through RefusalActions: MakerSessions on a session's registrations, MakerStream on the
// notification stream as the harness's own NATS user, MakerScrapes on a listener generation's
// /metrics, MakerAlerts on the evaluator and MakerRun on what side B keeps for the run, which the
// load workload's driver implements below; MakerLog on each generation's log and MakerControl on
// each generation's observation control (the build tag envoy_observation_test), which
// listener_log.go and listener_control.go implement, each read from the head capture first; and
// MakerAcks and MakerFences on the taps and the run's kill fences, which side B's counters observer
// holds. A driver without the extension a maker needs fails that maker's step, naming it.
// plant_gap's setup is a setup hook of workload.go (RegisterSetupHook), which runs before any
// session starts. The load workload's hold of a session's registrations keeps its start and its
// release in the run's book of holds, where the counters observer keeps one
// (keepRegistrationHolds), which the observer reads each held session's registry from.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/alertrules"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/loadtest/listenerclient"
)

// The events of side B's catalogue this file makes, each recorded under events.<name>.
const (
	pauseRelaysEvent          = "pause_relays"
	restartLostEvent          = "restart_lost"
	repairAtConfirmEvent      = "repair_at_confirm"
	resumeSessionEvent        = "resume_session"
	plantGapEvent             = "plant_gap"
	forgetThenCompleteEvent   = "forget_then_complete"
	uncountedWindowEvent      = "uncounted_window"
	plantUnrelayedAtBindEvent = "plant_unrelayed_at_bind"
)

const (
	// makerRelayReceiptWait is how long a relay waits for the oldest frame its session has not
	// answered before it pauses and forgets its frames (cmd/listener's relayReceiptWait).
	makerRelayReceiptWait = 3 * time.Second
	// missingConsumerWait bounds restart_lost's wait for the listener's missing-consumer line.
	missingConsumerWait = 30 * time.Second
	// repairHoldBound bounds how long repair_at_confirm holds a registration at its barrier.
	repairHoldBound = time.Second
	// forgetRecordWait bounds forget_then_complete's wait for the relay's forget record after its
	// messages are stored.
	forgetRecordWait = 10 * time.Second
	// plantGapMessages is how many messages plant_gap stores and deletes, and plantGapResume the
	// place among them, from 1, of the gap's resume point.
	plantGapMessages = 20
	plantGapResume   = 5
	// plantSetupBound bounds plant_unrelayed_at_bind from the replacement's start to the old
	// holder's SIGTERM, below the listener's bind deadline.
	plantSetupBound = 45 * time.Second
	// forgetMessages is forget_then_complete's default count of messages.
	forgetMessages = 11
	// alertGrace is how long past the missing-consumer rule's for restart_lost waits for its alert.
	alertGrace = 60 * time.Second
	// makerPoll is how often a maker reads a log, a control's events or the stream again while it
	// waits.
	makerPoll = 50 * time.Millisecond
)

const (
	// sessionWithoutConsumerAlert is the alert of the listener's rule on sessions without a
	// consumer (alerts/README.md).
	sessionWithoutConsumerAlert = "envoy_session_without_consumer"
	// openReceiptsSeries is the listener's gauge of the receipts its live relays hold open.
	openReceiptsSeries = "envoy_session_delivery_open_receipts"
	// plantGapSubject and uncountedSubject are the stream subjects of the harness's own on which
	// plant_gap and uncounted_window store their messages: team topics, which the stream captures
	// and no session follows.
	plantGapSubject  = "notifications.team.envoyload-plant-gap"
	uncountedSubject = "notifications.team.envoyload-uncounted-window"
)

// ResumePoint is a registration's resume point (listenerwire.SubscribeResume): the stream's
// identity and the sequence after which the session's consumer starts.
type ResumePoint struct {
	StreamID string `json:"stream_id"`
	Seq      uint64 `json:"seq"`
}

// APIAnswer is the answer to one JetStream API request of the harness's own user: when it came,
// the request's subject, and the answer's error, "" for none.
type APIAnswer struct {
	At      time.Time `json:"at"`
	Subject string    `json:"subject"`
	Error   string    `json:"error"`
}

// ConsumerRead is one read of a session consumer's info: its delivered stream sequence and its
// acknowledgement floor, and when it was read.
type ConsumerRead struct {
	Consumer  string    `json:"consumer"`
	Delivered uint64    `json:"delivered_stream_seq"`
	AckFloor  uint64    `json:"ack_floor_stream_seq"`
	At        time.Time `json:"at"`
}

// StreamState is one read of the notification stream's info: its identity (its envoy_stream_id
// metadata), its first and last sequence, and when it was read.
type StreamState struct {
	StreamID string    `json:"stream_id"`
	FirstSeq uint64    `json:"first_seq"`
	LastSeq  uint64    `json:"last_seq"`
	At       time.Time `json:"at"`
}

// MissingConsumerLine is one line a listener logs for a session whose relay found no consumer,
// "session relay paused: the session has no consumer; its next registration creates one".
type MissingConsumerLine struct {
	At        time.Time `json:"at"`
	SessionID string    `json:"session_id"`
	Line      string    `json:"line"`
}

// RelayRecord is one relay log record (COUNTERS.md, "The relay log records"; listener_log.go reads
// it): its event, the logger's machine id and instance and the process id, the relay's session,
// relay and run, and what its event carries, each field named as the listener writes it. A bind
// carries its id and branch, its own deliver subject, the holder evidence of the durable's info
// answer that judged it where that answer named it, the process's start, and the judging read's
// time and source; a relay start its cause, the stream's last sequence it read and its move kind,
// and for a start a gain made the bind's id and the consumer's creation time, delivered count and
// whether it counted a move; a run replacement its cause; a recreation the last sequence it read
// and the boundary after it; a forget its cause and the forgotten frames' stored sequences; a relay
// end its cause and the open receipts it counted. A field its event does not carry is empty.
type RelayRecord struct {
	At                   time.Time  `json:"at"`
	Event                string     `json:"event"`
	MachineID            string     `json:"machine_id"`
	Instance             string     `json:"instance"`
	ProcessID            string     `json:"process_id"`
	SessionID            string     `json:"session_id"`
	RelayID              string     `json:"relay_id"`
	RunID                string     `json:"run_id"`
	BindID               string     `json:"bind_id"`
	Branch               string     `json:"branch"`
	DeliverSubject       string     `json:"deliver_subject"`
	HolderPushBound      *bool      `json:"holder_push_bound"`
	HolderDeliverSubject string     `json:"holder_deliver_subject"`
	HolderCreated        *time.Time `json:"holder_created"`
	ProcessStart         *time.Time `json:"process_start"`
	ReadAt               *time.Time `json:"read_at"`
	ReadAtSource         string     `json:"read_at_source"`
	Cause                string     `json:"cause"`
	LastSeq              uint64     `json:"last_seq"`
	MoveKind             string     `json:"move_kind"`
	ConsumerCreated      *time.Time `json:"consumer_created"`
	ConsumerDelivered    *uint64    `json:"consumer_delivered"`
	MoveCounted          *bool      `json:"move_counted"`
	Boundary             uint64     `json:"boundary"`
	StreamSeqs           []uint64   `json:"stream_seqs"`
	OpenReceipts         int        `json:"open_receipts"`
}

// ListenerScrape is one read of a listener generation's /metrics: when, its status and its body.
type ListenerScrape struct {
	Instance string    `json:"instance"`
	At       time.Time `json:"at"`
	Status   int       `json:"status"`
	Body     string    `json:"body"`
}

// TapsSnapshot is the taps at one moment, once each is flushed: how many messages each tap had
// taken, by tap.
type TapsSnapshot struct {
	At    time.Time      `json:"at"`
	Taken map[string]int `json:"taken"`
}

// FenceEntry is the kill fence of one listener generation: its scrape and the taps' snapshot,
// taken just before the driver sent it Signal, SIGKILL or SIGTERM.
type FenceEntry struct {
	Instance  string         `json:"instance"`
	MachineID string         `json:"machine_id"`
	Signal    string         `json:"signal"`
	At        time.Time      `json:"at"`
	Scrape    ListenerScrape `json:"scrape"`
	Taps      TapsSnapshot   `json:"taps"`
}

// KillFences keeps every kill fence of a run, in the order the driver took them, for the
// comparison, which sums each process's last scrape.
type KillFences struct {
	mu      sync.Mutex
	entries []FenceEntry
}

func (f *KillFences) keep(entry FenceEntry) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.entries = append(f.entries, entry)
}

// Last is the last fence of instance, and whether there is one; a run that keeps no fences (nil)
// has none.
func (f *KillFences) Last(instance string) (FenceEntry, bool) {
	if f == nil {
		return FenceEntry{}, false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := len(f.entries) - 1; i >= 0; i-- {
		if f.entries[i].Instance == instance {
			return f.entries[i], true
		}
	}
	return FenceEntry{}, false
}

// LastScrapes is each process's last scrape, by instance: its scrape in live, the scrapes of the
// processes still running at the comparison's cut, and otherwise the scrape of its last fence,
// the one a process the driver killed or stopped before the cut left.
func (f *KillFences) LastScrapes(live []ListenerScrape) []ListenerScrape {
	last := map[string]ListenerScrape{}
	f.mu.Lock()
	for _, entry := range f.entries {
		last[entry.Instance] = entry.Scrape
	}
	f.mu.Unlock()
	for _, scrape := range live {
		last[scrape.Instance] = scrape
	}
	out := make([]ListenerScrape, 0, len(last))
	for _, scrape := range last {
		out = append(out, scrape)
	}
	slices.SortFunc(out, func(a, b ListenerScrape) int { return strings.Compare(a.Instance, b.Instance) })
	return out
}

// MakerSessions is the optional extension of Sessions through which side B's makers send a
// session's registration themselves.
type MakerSessions interface {
	// HoldRegistrations stops the session's own registrations, its keep-alive, until release is
	// called; release sends none itself.
	HoldRegistrations(sessionID string) (release func(), err error)
	// Register sends the session's own registration at its listener now, its topics, consumer
	// delivery, epoch and client instance, with resume as its resume point, and answers its
	// transcript, which Registrations holds too.
	Register(ctx context.Context, sessionID string, resume ResumePoint) (RegistrationTranscript, error)
	// StartResumed starts spec's session as StartSession does, its first registration carrying
	// resume, and answers that registration's transcript.
	StartResumed(ctx context.Context, spec SessionSpec, resume ResumePoint) (RegistrationTranscript, error)
}

// MakerStream is the optional extension of Sessions through which side B's makers act on and read
// the notification stream as the harness's own NATS user, whose requests every program's API
// comparison leaves out, and read the harness's own record of it.
type MakerStream interface {
	// StreamState reads the stream's info ($JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS).
	StreamState(ctx context.Context) (StreamState, error)
	// CensusFloor reads the census durable's acknowledgement floor, ack_floor.stream_seq.
	CensusFloor(ctx context.Context) (uint64, error)
	// CensusPinTTL reads the census durable's pin, PinnedTTL, as the build under test made it.
	CensusPinTTL(ctx context.Context) (time.Duration, error)
	// Publish stores count messages on subject, a subject of the harness's own the stream
	// captures, one at a time, and answers each one as the stream stored it.
	Publish(ctx context.Context, subject string, count int) ([]StoredMessage, error)
	// DeleteMessage deletes the message at seq ($JS.API.STREAM.MSG.DELETE.ENVOY_NOTIFICATIONS).
	DeleteMessage(ctx context.Context, seq uint64) (APIAnswer, error)
	// Purge purges subject ($JS.API.STREAM.PURGE.ENVOY_NOTIFICATIONS with its filter), and
	// answers how many messages the purge removed.
	Purge(ctx context.Context, subject string) (APIAnswer, uint64, error)
	// SessionConsumer reads the info of the session's consumer, s-<session id>.
	SessionConsumer(ctx context.Context, sessionID string) (ConsumerRead, error)
	// DeleteSessionConsumer deletes s-<session id>
	// ($JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.s-<session id>).
	DeleteSessionConsumer(ctx context.Context, sessionID string) (APIAnswer, error)
	// StoredFor is every message the stream reader holds on the session's own agent subject, in
	// stream order.
	StoredFor(sessionID string) ([]StoredMessage, error)
}

// MakerAcks is the optional extension of Sessions through which side B's makers read the
// acknowledgement tap (AckTap.Observe), which side B's counters observer holds.
type MakerAcks interface {
	Acks() (AckTapObservation, error)
}

// MakerLog is the optional extension of Sessions through which side B's makers read a listener
// generation's log, by its instance id: every missing-consumer line and every relay log record it
// wrote so far, in order.
type MakerLog interface {
	MissingConsumerLines(ctx context.Context, instance string) ([]MissingConsumerLine, error)
	RelayRecords(ctx context.Context, instance string) ([]RelayRecord, error)
}

// MakerControl is the optional extension of Sessions through which side B's makers drive a
// listener generation's observation control, by its instance id: Seq, Arm, Release and Events as
// internal/listenertest's Control has them, and ArmStartHolds and StartHolds for the gate
// relay-before-first-start.
type MakerControl interface {
	Seq(ctx context.Context, instance string) (uint64, error)
	Arm(ctx context.Context, instance, barrier string, selector listenertest.Selector) (listenertest.Hold, error)
	Release(ctx context.Context, instance, holdID string) error
	Events(ctx context.Context, instance string, after uint64) ([]listenertest.Event, error)
	ArmStartHolds(ctx context.Context, instance string, sessionIDs []string) (listenertest.StartHoldAck, error)
	StartHolds(ctx context.Context, instance string) (listenertest.StartHoldReport, error)
}

// MakerScrapes is the optional extension of Sessions through which side B's makers and its kill
// fence read a listener generation's /metrics.
type MakerScrapes interface {
	// ScrapeListener reads the generation's /metrics now: its status, and its body where the
	// status is 200.
	ScrapeListener(ctx context.Context, replica ReplicaProcess) (ListenerScrape, error)
}

// MakerFences is the optional extension of Sessions through which side B's kill fence snapshots
// the taps and keeps the run's fences, both of which side B's counters observer holds.
type MakerFences interface {
	// SnapshotTaps flushes each tap and reads how many messages it has taken.
	SnapshotTaps(ctx context.Context) (TapsSnapshot, error)
	// KillFences is where the run keeps its kill fences.
	KillFences() *KillFences
}

// MakerAlerts is the optional extension of Sessions through which restart_lost reads the
// evaluator: an alert rule's for, as the rules file at the harness commit gives it, and when its
// alert first fired at or after a time, nil where it has not, so a read after the fire still
// gives its time.
type MakerAlerts interface {
	AlertFor(alert string) (time.Duration, error)
	AlertFiredAt(ctx context.Context, alert string, since time.Time) (*time.Time, error)
}

// MakerRun is the optional extension of Sessions through which side B's hooks find what they keep
// for a run: the run as the driver applies it, which each of the run's observers is given
// (ObserverContext.Run), and the harness's admin connection, which each of the run's setup hooks
// is given (SetupContext.Conn). Each is the run's own, so each names the run among the runs of
// one process.
type MakerRun interface {
	EffectiveRun() *EffectiveRun
	HarnessConn() *nats.Conn
}

func init() {
	for name, maker := range map[string]EventMaker{
		pauseRelaysEvent:          makePauseRelays,
		restartLostEvent:          makeRestartLost,
		repairAtConfirmEvent:      makeRepairAtConfirm,
		resumeSessionEvent:        makeResumeSession,
		plantGapEvent:             makePlantGap,
		forgetThenCompleteEvent:   makeForgetThenComplete,
		uncountedWindowEvent:      makeUncountedWindow,
		plantUnrelayedAtBindEvent: makePlantUnrelayedAtBind,
	} {
		RegisterEventMaker(name, "event", maker)
	}
	RegisterPreKillHook(func(ctx context.Context, e *EventContext, replica ReplicaProcess) error {
		return takeKillFence(ctx, e, replica, "SIGKILL")
	})
	RegisterPreSIGTERMHook(func(ctx context.Context, e *EventContext, replica ReplicaProcess) error {
		return takeKillFence(ctx, e, replica, "SIGTERM")
	})
	RegisterSetupHook(plantGapEvent, plantGapSetup)
}

// takeKillFence is the kill fence: just before the driver sends replica signal, it scrapes
// replica and snapshots the taps, and keeps both in the run's fences, so the comparison sums the
// process's last scrape and cuts the taps there. A scrape or a snapshot that fails fails the
// step, and the driver sends no signal. A driver without MakerFences, or one whose run keeps no
// fences (a run of side A's observer alone, KillFences nil), keeps no fence.
func takeKillFence(ctx context.Context, e *EventContext, replica ReplicaProcess, signal string) error {
	fences, ok := e.Sessions.(MakerFences)
	if !ok || fences.KillFences() == nil {
		return nil
	}
	scrapes, ok := e.Sessions.(MakerScrapes)
	if !ok {
		return fmt.Errorf("kill fence: the session driver %T keeps fences and has no MakerScrapes extension to scrape %s with", e.Sessions, replica.InstanceID)
	}
	scrape, err := scrapes.ScrapeListener(ctx, replica)
	if err == nil && scrape.Status != http.StatusOK {
		err = fmt.Errorf("answered %d", scrape.Status)
	}
	if err != nil {
		return fmt.Errorf("kill fence: the scrape of %s before its %s: %w", replica.InstanceID, signal, err)
	}
	taps, err := fences.SnapshotTaps(ctx)
	if err != nil {
		return fmt.Errorf("kill fence: the taps' snapshot before the %s of %s: %w", signal, replica.InstanceID, err)
	}
	fences.KillFences().keep(FenceEntry{Instance: replica.InstanceID, MachineID: replica.MachineID, Signal: signal, At: e.now(), Scrape: scrape, Taps: taps})
	return nil
}

// makerExtension is e's session driver as the extension T, which the event needs, or an error
// naming it.
func makerExtension[T any](e *EventContext, event, name string) (T, error) {
	x, ok := e.Sessions.(T)
	if !ok {
		var zero T
		return zero, fmt.Errorf("%s: the session driver %T has no %s extension", event, e.Sessions, name)
	}
	return x, nil
}

// awaitMaker reads check every makerPoll until it holds, it fails, or within has passed, and then
// fails naming what.
func awaitMaker(ctx context.Context, e *EventContext, within time.Duration, what string, check func() (bool, error)) error {
	return awaitEvery(ctx, e, makerPoll, within, what, check)
}

// awaitEvery reads check every poll until it holds, it fails, or within has passed, and then fails
// naming what.
func awaitEvery(ctx context.Context, e *EventContext, poll, within time.Duration, what string, check func() (bool, error)) error {
	deadline := e.now().Add(within)
	for {
		held, err := check()
		if err != nil || held {
			return err
		}
		now := e.now()
		if !now.Before(deadline) {
			return fmt.Errorf("%s within %s", what, within)
		}
		if err := e.sleep(ctx, min(poll, deadline.Sub(now))); err != nil {
			return err
		}
	}
}

// liveReplicaOf is e's live replica of machine.
func liveReplicaOf(e *EventContext, event, machine string) (ReplicaProcess, error) {
	for _, replica := range e.liveReplicas() {
		if replica.MachineID == machine {
			return replica, nil
		}
	}
	return ReplicaProcess{}, fmt.Errorf("%s: no live listener replica of machine %q", event, machine)
}

func freshSessionID(e *EventContext, event, prefix string) (string, error) {
	sessions, err := makerExtension[MakerSessionIdentities](e, event, "MakerSessionIdentities")
	if err != nil {
		return "", err
	}
	id, err := sessions.NextSessionID(prefix)
	if err != nil {
		return "", fmt.Errorf("%s: %w", event, err)
	}
	return id, nil
}

// firstRegistration is the session's first registration answer at listener among those the
// sessions took after the first from, in the order they took them, and whether there is one.
func firstRegistration(e *EventContext, sessionID, listener string, from int) (RegistrationTranscript, bool) {
	answers := e.Sessions.Registrations()
	for _, answer := range answers[min(from, len(answers)):] {
		if answer.SessionID == sessionID && answer.ListenerInstance == listener {
			return answer, true
		}
	}
	return RegistrationTranscript{}, false
}

// accepted is nil for a registration the listener took, and otherwise an error naming its answer.
func accepted(event string, answer RegistrationTranscript) error {
	if answer.Status == http.StatusOK && answer.Err == "" {
		return nil
	}
	return fmt.Errorf("%s: the registration of %s at %s answered %d %s", event, answer.SessionID, answer.ListenerInstance, answer.Status, answer.Err)
}

// sessionDebt is what a session owes by the harness's own record: the stream sequences of its
// frames not answered done, and of the messages the stream holds on its own subject after its last
// receipt; how many frames it answered done; and its last done, the resume point its client keeps.
type sessionDebt struct {
	unanswered, unread []uint64
	done               int
	last               ResumePoint
}

// owed is how many frames and messages the session owes.
func (d sessionDebt) owed() int { return len(d.unanswered) + len(d.unread) }

// refusal is why the session does not owe nothing, "" where it owes nothing: each frame answered
// done, at least one done, and no message after its last receipt.
func (d sessionDebt) refusal() string {
	switch {
	case len(d.unanswered) > 0:
		return fmt.Sprintf("its frames of %v are not answered done", d.unanswered)
	case len(d.unread) > 0:
		return fmt.Sprintf("the stream holds %v for it after its last receipt", d.unread)
	case d.done == 0:
		return "it answered no frame done"
	}
	return ""
}

// debtOf is session id's debt over frames, every frame the sessions read, and the stream reader's
// messages for it.
func debtOf(stream MakerStream, frames []FrameTranscript, id string) (sessionDebt, error) {
	var d sessionDebt
	var lastReceipt uint64
	for _, f := range frames {
		if f.SessionID != id {
			continue
		}
		lastReceipt = max(lastReceipt, f.StreamSeq)
		if f.AnswerWord != bus.RelayReplyDone || f.AnswerErr != "" {
			d.unanswered = append(d.unanswered, f.StreamSeq)
			continue
		}
		d.done++
		if f.StreamID != d.last.StreamID {
			d.last = ResumePoint{StreamID: f.StreamID}
		}
		d.last.Seq = max(d.last.Seq, f.StreamSeq)
	}
	stored, err := stream.StoredFor(id)
	if err != nil {
		return d, err
	}
	for _, m := range stored {
		if m.StreamSeq > lastReceipt {
			d.unread = append(d.unread, m.StreamSeq)
		}
	}
	return d, nil
}

// refusedSession is a session a maker did not take, and why.
type refusedSession struct {
	SessionID string `json:"session_id"`
	Reason    string `json:"reason"`
}

// consumerCreated is the first CREATED advisory of session id's consumer after its last DELETED
// one, in the acknowledgement tap's order, nil for none.
func consumerCreated(obs AckTapObservation, id string) *ConsumerAdvisory {
	consumer := sessionConsumerNamePrefix + id
	deleted := -1
	for i, a := range obs.Advisories {
		if a.Consumer == consumer && a.Event == AdvisoryDeleted {
			deleted = i
		}
	}
	for _, a := range obs.Advisories[deleted+1:] {
		if a.Consumer == consumer && a.Event == AdvisoryCreated {
			return new(a.ConsumerAdvisory)
		}
	}
	return nil
}

// consumersCreated is each of sessions' first CREATED advisory after its consumer's last DELETED
// one, by session, nil where the tap shows none. A driver without MakerAcks, or a tap that fails
// its read, gives none, and the record's evidence says why.
func consumersCreated(e *EventContext, record *EventRecord, sessions []string) []*ConsumerAdvisory {
	if len(sessions) == 0 {
		return nil
	}
	created := make([]*ConsumerAdvisory, len(sessions))
	acks, ok := e.Sessions.(MakerAcks)
	if !ok {
		e.evidence(record, "consumer_advisories_unread", fmt.Sprintf("the session driver %T has no MakerAcks extension", e.Sessions))
		return created
	}
	obs, err := acks.Acks()
	if err != nil {
		e.evidence(record, "consumer_advisories_unread", err.Error())
		return created
	}
	for i, id := range sessions {
		created[i] = consumerCreated(obs, id)
	}
	return created
}

// targetReplicas are e's live replicas that relay a session of the run's, in order, or every live
// replica where none does: a restart target goes where the run's sessions go, never to a replica
// kept for a maker of its own, such as forget_then_complete's.
func targetReplicas(e *EventContext) []ReplicaProcess {
	live := e.liveReplicas()
	var relaying []ReplicaProcess
	for _, replica := range live {
		if slices.ContainsFunc(e.SessionSpecs, func(s SessionSpec) bool { return s.Listener == replica.InstanceID }) {
			relaying = append(relaying, replica)
		}
	}
	if len(relaying) == 0 {
		return live
	}
	return relaying
}

// startRestartTarget starts the nth restart target of event: a fresh session, direct-only, which
// answers every frame done, at the next of targetReplicas; stores one message for it, waits within
// the settle bound for its done, and answers its spec, the message's stream sequence and its debt,
// which must be nothing. With kept, the target is a session of the run (LifecycleSessions.StartKept),
// which no later step stops, and its message is sent through its listener's send route; without it,
// a session of the step whose message the run's StoreMessages stores.
func startRestartTarget(ctx context.Context, e *EventContext, stream MakerStream, kept LifecycleSessions, event string, n int) (SessionSpec, uint64, sessionDebt, error) {
	replicas := targetReplicas(e)
	if len(replicas) == 0 {
		return SessionSpec{}, 0, sessionDebt{}, fmt.Errorf("%s: no live listener replica for a restart target", event)
	}
	if kept == nil && e.StoreMessages == nil {
		return SessionSpec{}, 0, sessionDebt{}, fmt.Errorf("%s: no stream observer stores a restart target's message", event)
	}
	id, err := freshSessionID(e, event, "restart-target")
	if err != nil {
		return SessionSpec{}, 0, sessionDebt{}, err
	}
	spec := SessionSpec{ID: id, Listener: replicas[n%len(replicas)].InstanceID, Policy: AnswerPolicy{DoneShare: 1}}
	var stored []StoredMessage
	if kept != nil {
		if err := kept.StartKept(ctx, spec); err != nil {
			return spec, 0, sessionDebt{}, err
		}
		e.SessionSpecs = append(e.SessionSpecs, spec)
		var err error
		if stored, err = sendOwed(ctx, e, kept, stream, event, silencedSession{SessionID: spec.ID, Listener: spec.Listener}, 1); err != nil {
			return spec, 0, sessionDebt{}, err
		}
	} else {
		if err := e.Sessions.StartSession(ctx, spec); err != nil {
			return spec, 0, sessionDebt{}, err
		}
		e.SessionSpecs = append(e.SessionSpecs, spec)
		moved, err := e.StoreMessages(ctx, []string{spec.ID}, 1)
		if err != nil {
			return spec, 0, sessionDebt{}, err
		}
		for _, m := range moved {
			stored = append(stored, m.Stored)
		}
	}
	if len(stored) != 1 {
		return spec, 0, sessionDebt{}, fmt.Errorf("%s: the stream stored %d messages for the restart target %s, want 1", event, len(stored), spec.ID)
	}
	seq := stored[0].StreamSeq
	if err := awaitMaker(ctx, e, e.bound(), fmt.Sprintf("%s: the restart target %s did not answer its message %d done", event, spec.ID, seq), func() (bool, error) {
		return slices.ContainsFunc(e.Sessions.Transcripts(), func(f FrameTranscript) bool {
			return f.SessionID == spec.ID && f.StreamSeq == seq && f.AnswerWord == bus.RelayReplyDone && f.AnswerErr == ""
		}), nil
	}); err != nil {
		return spec, seq, sessionDebt{}, err
	}
	debt, err := debtOf(stream, e.Sessions.Transcripts(), spec.ID)
	if err != nil {
		return spec, seq, debt, err
	}
	if reason := debt.refusal(); reason != "" {
		return spec, seq, debt, fmt.Errorf("%s: the restart target %s owes: %s", event, spec.ID, reason)
	}
	return spec, seq, debt, nil
}

// makePauseRelays is the maker of pause_relays: share of the phase's sessions that still answer
// stops answering, so that each one's relay pauses after relayReceiptWait and restarts its
// consumer with reason redeliver. Each stays silent until the settle, unless answer_again_after
// tells it to answer again, as runs/controls/probe-handover-as-delivered.yaml does, which a run of
// h-v-counters refuses (run_rules_counters.go).
func makePauseRelays(ctx context.Context, e *EventContext, event ScheduledEvent) (record EventRecord, err error) {
	record = beginEvent(e, event)
	defer func() { record, err = finishEvent(e, record, err) }()
	record.Fields["share"], record.Fields["sessions"], record.Fields["session_ids"] = 0.0, 0, []string{}
	record.Fields["paused_at"], record.Fields["answer_again_after_s"], record.Fields["answered_again_at"] = nil, nil, nil
	own := map[string]bool{}
	defer func() { e.evidence(&record, "recipient_transcripts", e.ownFrames(own)) }()
	share, err := eventNumber(event.Params, "share", 0)
	if err != nil {
		return record, err
	}
	if share <= 0 || share > 1 {
		return record, errors.New("pause_relays: share is outside (0,1]")
	}
	record.Fields["share"] = share
	var again time.Duration
	if raw, ok := event.Params["answer_again_after"]; ok {
		again, err = time.ParseDuration(fmt.Sprint(raw))
		if err != nil || again <= makerRelayReceiptWait {
			return record, fmt.Errorf("pause_relays: answer_again_after %v is no duration past relayReceiptWait, %s, after which a relay pauses", raw, makerRelayReceiptWait)
		}
		record.Fields["answer_again_after_s"] = again.Seconds()
	}
	count := int(math.Ceil(float64(len(e.SessionSpecs)) * share))
	var paused []int
	for i, spec := range e.SessionSpecs {
		if len(paused) < count && !spec.Policy.Absent && !spec.Policy.Silent {
			paused = append(paused, i)
		}
	}
	if len(paused) < count {
		return record, fmt.Errorf("pause_relays: %d of the phase's sessions still answer, fewer than its share's %d", len(paused), count)
	}
	ids := make([]string, 0, count)
	policies := make([]AnswerPolicy, 0, count)
	for _, i := range paused {
		spec := e.SessionSpecs[i]
		policy := spec.Policy
		policy.Absent = true
		if err := e.Sessions.SetAnswerPolicy(spec.ID, policy); err != nil {
			return record, err
		}
		e.SessionSpecs[i].Policy = policy
		own[spec.ID] = true
		ids, policies = append(ids, spec.ID), append(policies, spec.Policy)
	}
	record.Fields["sessions"], record.Fields["session_ids"], record.Fields["paused_at"] = count, ids, e.now()
	if again == 0 {
		return record, nil
	}
	if err := e.sleep(ctx, again); err != nil {
		return record, err
	}
	for j, i := range paused {
		if err := e.Sessions.SetAnswerPolicy(ids[j], policies[j]); err != nil {
			return record, err
		}
		e.SessionSpecs[i].Policy = policies[j]
	}
	record.Fields["answered_again_at"] = e.now()
	return record, nil
}

// lostRestart is one restart restart_lost made: the session, its listener, the stream sequence of
// the message it answered done, and its owed count, 0, read before the delete; its consumer's
// delivered sequence; the delete's answer; the listener's missing-consumer line; the alert's wait;
// the resume point, its last done; the registration's answer; and the new consumer's CREATED
// advisory.
type lostRestart struct {
	SessionID           string                  `json:"session_id"`
	Listener            string                  `json:"listener"`
	MessageStreamSeq    uint64                  `json:"message_stream_seq"`
	Owed                int                     `json:"owed"`
	DeliveredStreamSeq  uint64                  `json:"delivered_stream_seq"`
	Delete              *APIAnswer              `json:"delete"`
	MissingConsumerLine *MissingConsumerLine    `json:"missing_consumer_line"`
	Alert               *alertWait              `json:"alert"`
	Resume              ResumePoint             `json:"resume"`
	Registration        *RegistrationTranscript `json:"registration"`
	ConsumerCreated     *ConsumerAdvisory       `json:"consumer_created"`
}

// alertWait is restart_lost's wait for the missing-consumer alert: the rule's for, when the alert
// fired, nil where it did not, and when the wait ended.
type alertWait struct {
	Alert   string     `json:"alert"`
	ForS    float64    `json:"for_s"`
	FiredAt *time.Time `json:"fired_at"`
	EndedAt time.Time  `json:"ended_at"`
}

// alertRestart is a restart of restart_lost with wait_for_alert whose session has lost its
// consumer and waits for the missing-consumer alert: the restart as recorded so far, when its
// consumer was deleted, and the release of its held registrations.
type alertRestart struct {
	restart lostRestart
	deleted time.Time
	release func()
}

// makeRestartLost is the maker of restart_lost. Count times, it starts a fresh restart target that
// owes nothing (startRestartTarget), has its consumer deleted as the harness's own user, the
// listener logs its missing-consumer line within 30 s, and only then the session registers with its
// own body and its last done as its resume point, with no registration of its own from the delete
// to that one.
//
// With wait_for_alert, each target is a session of the run, and the maker returns once the line is
// logged, leaving the session without its consumer and its registrations held, so the schedule
// runs on while the missing-consumer alert's for passes. A later restart_lost with
// register_after_alert registers each such session of the run once the alert has fired, or the
// rule's for plus 60 s has passed since its delete, and records the alert's fire and the
// registration (registerAfterAlert).
func makeRestartLost(ctx context.Context, e *EventContext, event ScheduledEvent) (record EventRecord, err error) {
	record = beginEvent(e, event)
	restarts := []lostRestart{}
	record.Fields["count"], record.Fields["wait_for_alert"], record.Fields["register_after_alert"], record.Fields["restarts"] = 0, false, false, restarts
	defer func() {
		ids := make([]string, len(restarts))
		for i := range restarts {
			ids[i] = restarts[i].SessionID
		}
		for i, created := range consumersCreated(e, &record, ids) {
			if restarts[i].Registration != nil {
				restarts[i].ConsumerCreated = created
			}
		}
		record.Fields["restarts"] = restarts
		record, err = finishEvent(e, record, err)
	}()
	flag := func(name string) (bool, error) {
		raw, ok := event.Params[name]
		if !ok {
			return false, nil
		}
		if b, ok := raw.(bool); ok {
			return b, nil
		}
		return false, fmt.Errorf("restart_lost: %s %v is not true or false", name, raw)
	}
	waitForAlert, err := flag("wait_for_alert")
	if err != nil {
		return record, err
	}
	afterAlert, err := flag("register_after_alert")
	if err != nil {
		return record, err
	}
	record.Fields["wait_for_alert"], record.Fields["register_after_alert"] = waitForAlert, afterAlert
	sessions, err := makerExtension[MakerSessions](e, event.Name, "MakerSessions")
	if err != nil {
		return record, err
	}
	if afterAlert {
		if _, named := event.Params["count"]; named || waitForAlert {
			return record, errors.New("restart_lost: register_after_alert names no count and no wait_for_alert: it registers the sessions an earlier restart_lost of wait_for_alert left without their consumer")
		}
		alerts, err := makerExtension[MakerAlerts](e, event.Name, "MakerAlerts")
		if err != nil {
			return record, err
		}
		return record, registerAfterAlert(ctx, e, sessions, alerts, &record, &restarts)
	}
	count, err := eventCount(event.Params, "count", 1)
	if err != nil {
		return record, err
	}
	if count == 0 {
		return record, errors.New("restart_lost: count is 0")
	}
	record.Fields["count"] = count
	stream, err := makerExtension[MakerStream](e, event.Name, "MakerStream")
	if err != nil {
		return record, err
	}
	log, err := makerExtension[MakerLog](e, event.Name, "MakerLog")
	if err != nil {
		return record, err
	}
	var kept LifecycleSessions
	if waitForAlert {
		if _, err := makerExtension[MakerAlerts](e, event.Name, "MakerAlerts"); err != nil {
			return record, err
		}
		if kept, err = makerExtension[LifecycleSessions](e, event.Name, "LifecycleSessions"); err != nil {
			return record, err
		}
	}
	for i := range count {
		spec, seq, debt, err := startRestartTarget(ctx, e, stream, kept, event.Name, i)
		if spec.ID != "" {
			restarts = append(restarts, lostRestart{SessionID: spec.ID, Listener: spec.Listener, MessageStreamSeq: seq, Owed: debt.owed(), Resume: debt.last})
		}
		if err != nil {
			return record, err
		}
		restart := &restarts[len(restarts)-1]
		release, deleted, err := loseConsumer(ctx, e, stream, log, sessions, restart)
		if waitForAlert && err == nil {
			run := lifecycleRunOf(e)
			run.mu.Lock()
			run.alerts = append(run.alerts, &alertRestart{restart: *restart, deleted: deleted, release: release})
			run.mu.Unlock()
			continue
		}
		if release != nil {
			err = errors.Join(err, registerLost(ctx, sessions, restart))
			release()
		}
		if err != nil {
			return record, err
		}
	}
	return record, nil
}

// loseConsumer reads restart's consumer, holds the session's own registrations, deletes the
// consumer and waits at most 30 s for the listener's missing-consumer line, and answers the
// release of the hold, nil where it held nothing, and the time of the delete.
func loseConsumer(ctx context.Context, e *EventContext, stream MakerStream, log MakerLog, sessions MakerSessions, restart *lostRestart) (func(), time.Time, error) {
	read, err := stream.SessionConsumer(ctx, restart.SessionID)
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("restart_lost: read the consumer of %s: %w", restart.SessionID, err)
	}
	restart.DeliveredStreamSeq = read.Delivered
	release, err := sessions.HoldRegistrations(restart.SessionID)
	if err != nil {
		return nil, time.Time{}, err
	}
	deleted := e.now()
	answer, err := stream.DeleteSessionConsumer(ctx, restart.SessionID)
	restart.Delete = &answer
	if err == nil && answer.Error != "" {
		err = errors.New(answer.Error)
	}
	if err != nil {
		release()
		return nil, deleted, fmt.Errorf("restart_lost: delete the consumer of %s: %w", restart.SessionID, err)
	}
	err = awaitMaker(ctx, e, missingConsumerWait, fmt.Sprintf("restart_lost: no missing-consumer line of %s at %s", restart.SessionID, restart.Listener), func() (bool, error) {
		lines, err := log.MissingConsumerLines(ctx, restart.Listener)
		for _, line := range lines {
			if line.SessionID == restart.SessionID && !line.At.Before(deleted) {
				restart.MissingConsumerLine = new(line)
				return true, err
			}
		}
		return false, err
	})
	if err != nil {
		release()
		return nil, deleted, err
	}
	return release, deleted, nil
}

// registerLost registers restart's session with its own body and its last done as its resume
// point, which its listener must answer 200 with the consumer start after that done.
func registerLost(ctx context.Context, sessions MakerSessions, restart *lostRestart) error {
	registration, err := sessions.Register(ctx, restart.SessionID, restart.Resume)
	restart.Registration = &registration
	if err != nil {
		return fmt.Errorf("restart_lost: register %s: %w", restart.SessionID, err)
	}
	if err := accepted(restartLostEvent, registration); err != nil {
		return err
	}
	if registration.ConsumerStart != restart.Resume.Seq+1 {
		return fmt.Errorf("restart_lost: the registration of %s answered consumer_start %d, not its last done's sequence %d plus one", restart.SessionID, registration.ConsumerStart, restart.Resume.Seq)
	}
	return nil
}

// registerAfterAlert is restart_lost with register_after_alert: for each session an earlier
// restart_lost of wait_for_alert left without its consumer in e's run, it waits until the
// missing-consumer alert has fired since the session's delete, or the rule's for plus alertGrace
// has passed since it, then registers the session (registerLost) and puts its registrations back.
// A wait that would pass the settle bound fails at once, naming the event to schedule later, and
// leaves that session and the ones after it to a later register_after_alert. Each restart's record
// keeps its earlier evidence, its alert's wait and its registration; count is the sessions it
// registered.
func registerAfterAlert(ctx context.Context, e *EventContext, sessions MakerSessions, alerts MakerAlerts, record *EventRecord, restarts *[]lostRestart) error {
	run := lifecycleRunOf(e)
	run.mu.Lock()
	waiting := run.alerts
	run.alerts = nil
	run.mu.Unlock()
	if len(waiting) == 0 {
		return errors.New("restart_lost: no earlier restart_lost of wait_for_alert in this run left a session without its consumer")
	}
	leave := func(rest []*alertRestart) {
		run.mu.Lock()
		run.alerts = slices.Concat(rest, run.alerts)
		run.mu.Unlock()
	}
	for i, w := range waiting {
		*restarts = append(*restarts, w.restart)
		restart := &(*restarts)[len(*restarts)-1]
		wait, err := awaitAlert(ctx, e, alerts, w.deleted)
		restart.Alert = wait
		if err != nil {
			leave(waiting[i:])
			return err
		}
		err = registerLost(ctx, sessions, restart)
		w.release()
		record.Fields["count"] = len(*restarts)
		if err != nil {
			leave(waiting[i+1:])
			return err
		}
	}
	return nil
}

// awaitAlert waits until the missing-consumer alert has fired since deleted, or its rule's for
// plus alertGrace has passed since deleted, whichever comes first, and keeps when it fired, nil
// where it did not. A wait that neither ends by the settle bound fails at once.
func awaitAlert(ctx context.Context, e *EventContext, alerts MakerAlerts, deleted time.Time) (*alertWait, error) {
	rule, err := alerts.AlertFor(sessionWithoutConsumerAlert)
	if err != nil {
		return nil, err
	}
	wait := &alertWait{Alert: sessionWithoutConsumerAlert, ForS: rule.Seconds()}
	deadline := deleted.Add(rule + alertGrace)
	bound := e.now().Add(e.bound())
	for {
		fired, err := alerts.AlertFiredAt(ctx, sessionWithoutConsumerAlert, deleted)
		if err != nil {
			return wait, err
		}
		now := e.now()
		wait.FiredAt = fired
		if fired != nil || !now.Before(deadline) {
			wait.EndedAt = now
			return wait, nil
		}
		if !now.Before(bound) {
			return wait, fmt.Errorf("restart_lost: register_after_alert came %s before the missing-consumer alert's for plus %s had passed since the delete at %s, and the alert has not fired: schedule it later", deadline.Sub(now).Round(time.Second), alertGrace, deleted.Format(time.RFC3339))
		}
		if err := e.sleep(ctx, min(makerPoll, deadline.Sub(now), bound.Sub(now))); err != nil {
			return wait, err
		}
	}
}

// repairRestart is one repair repair_at_confirm made: the session, its listener, the stream
// sequence of the message it answered done, its owed count and its resume point; the barrier's
// hold, when it was armed, the report of its reach and when the maker read it; the delete's
// answer; the release and the hold's length; the registration's answer; the relay's
// missing-consumer line, which a repair must not cause; and the new consumer's CREATED advisory.
type repairRestart struct {
	SessionID           string                  `json:"session_id"`
	Listener            string                  `json:"listener"`
	MessageStreamSeq    uint64                  `json:"message_stream_seq"`
	Owed                int                     `json:"owed"`
	Resume              ResumePoint             `json:"resume"`
	HoldID              string                  `json:"hold_id"`
	ArmedAt             *time.Time              `json:"armed_at"`
	Reached             *listenertest.Event     `json:"reached"`
	ReachedAt           *time.Time              `json:"reached_at"`
	Delete              *APIAnswer              `json:"delete"`
	ReleasedAt          *time.Time              `json:"released_at"`
	HoldMS              *float64                `json:"hold_ms"`
	Registration        *RegistrationTranscript `json:"registration"`
	MissingConsumerLine *MissingConsumerLine    `json:"missing_consumer_line"`
	ConsumerCreated     *ConsumerAdvisory       `json:"consumer_created"`
}

// makeRepairAtConfirm is the maker of repair_at_confirm, on listeners built with
// envoy_observation_test: count times, a fresh restart target that owes nothing
// (startRestartTarget) registers with registration-before-confirm armed for it, and once the
// control reports that barrier reached for that session, its consumer is deleted and the barrier
// released within 1 s, so the registration's confirm read makes the consumer again, a repair.
func makeRepairAtConfirm(ctx context.Context, e *EventContext, event ScheduledEvent) (record EventRecord, err error) {
	record = beginEvent(e, event)
	repairs := []repairRestart{}
	record.Fields["count"], record.Fields["repairs"] = 0, repairs
	defer func() {
		ids := make([]string, len(repairs))
		for i := range repairs {
			ids[i] = repairs[i].SessionID
		}
		for i, created := range consumersCreated(e, &record, ids) {
			repairs[i].ConsumerCreated = created
		}
		record.Fields["repairs"] = repairs
		record, err = finishEvent(e, record, err)
	}()
	count, err := eventCount(event.Params, "count", 1)
	if err != nil {
		return record, err
	}
	if count == 0 {
		return record, errors.New("repair_at_confirm: count is 0")
	}
	record.Fields["count"] = count
	stream, err := makerExtension[MakerStream](e, event.Name, "MakerStream")
	if err != nil {
		return record, err
	}
	log, err := makerExtension[MakerLog](e, event.Name, "MakerLog")
	if err != nil {
		return record, err
	}
	sessions, err := makerExtension[MakerSessions](e, event.Name, "MakerSessions")
	if err != nil {
		return record, err
	}
	control, err := makerExtension[MakerControl](e, event.Name, "MakerControl")
	if err != nil {
		return record, err
	}
	for i := range count {
		spec, seq, debt, err := startRestartTarget(ctx, e, stream, nil, event.Name, i)
		if spec.ID != "" {
			repairs = append(repairs, repairRestart{SessionID: spec.ID, Listener: spec.Listener, MessageStreamSeq: seq, Owed: debt.owed(), Resume: debt.last})
		}
		if err != nil {
			return record, err
		}
		if err := repairAtConfirm(ctx, e, stream, log, sessions, control, &repairs[len(repairs)-1]); err != nil {
			return record, err
		}
	}
	return record, nil
}

// registrationAnswer is what a registration a maker sent from a goroutine of its own answered.
type registrationAnswer struct {
	answer RegistrationTranscript
	err    error
}

// repairAtConfirm makes one repair of repair_at_confirm on repair's session. It releases its hold
// and waits for its registration's call to return on every path.
func repairAtConfirm(ctx context.Context, e *EventContext, stream MakerStream, log MakerLog, sessions MakerSessions, control MakerControl, repair *repairRestart) (err error) {
	release, err := sessions.HoldRegistrations(repair.SessionID)
	if err != nil {
		return err
	}
	defer release()
	after, err := control.Seq(ctx, repair.Listener)
	if err != nil {
		return err
	}
	hold, err := control.Arm(ctx, repair.Listener, listenertest.BarrierRegistrationBeforeConfirm, listenertest.Selector{SessionID: repair.SessionID})
	if err != nil {
		return fmt.Errorf("repair_at_confirm: arm %s for %s at %s: %w", listenertest.BarrierRegistrationBeforeConfirm, repair.SessionID, repair.Listener, err)
	}
	repair.HoldID, repair.ArmedAt = hold.ID, new(e.now())
	released := false
	releaseHold := func() error {
		released = true
		err := control.Release(ctx, repair.Listener, hold.ID)
		repair.ReleasedAt = new(e.now())
		return err
	}
	registerCtx, cancel := context.WithCancel(ctx)
	answered := make(chan registrationAnswer, 1)
	go func() {
		answer, err := sessions.Register(registerCtx, repair.SessionID, repair.Resume)
		answered <- registrationAnswer{answer, err}
	}()
	var got *registrationAnswer
	defer func() {
		if !released {
			err = errors.Join(err, releaseHold())
		}
		cancel()
		if got == nil {
			<-answered
		}
	}()
	take := func() bool {
		select {
		case a := <-answered:
			got = &a
		default:
		}
		return got != nil
	}
	if err := awaitMaker(ctx, e, e.bound(), fmt.Sprintf("repair_at_confirm: %s at %s did not report %s reached for %s", hold.ID, repair.Listener, hold.Barrier, repair.SessionID), func() (bool, error) {
		events, err := control.Events(ctx, repair.Listener, after)
		for _, event := range events {
			after = event.Seq
			if event.Kind == listenertest.EventReached && event.Hold == hold.ID && event.SessionID == repair.SessionID {
				repair.Reached = new(event)
				return true, err
			}
		}
		if err == nil && take() {
			err = fmt.Errorf("repair_at_confirm: the registration of %s was answered before its barrier was reached", repair.SessionID)
		}
		return false, err
	}); err != nil {
		return err
	}
	reached := e.now()
	repair.ReachedAt = &reached
	answer, deleteErr := stream.DeleteSessionConsumer(ctx, repair.SessionID)
	repair.Delete = &answer
	if deleteErr == nil && answer.Error != "" {
		deleteErr = errors.New(answer.Error)
	}
	releaseErr := releaseHold()
	held := repair.ReleasedAt.Sub(reached)
	repair.HoldMS = new(float64(held) / float64(time.Millisecond))
	switch {
	case deleteErr != nil:
		return fmt.Errorf("repair_at_confirm: delete the consumer of %s: %w", repair.SessionID, deleteErr)
	case releaseErr != nil:
		return fmt.Errorf("repair_at_confirm: release %s at %s: %w", hold.ID, repair.Listener, releaseErr)
	case held > repairHoldBound:
		return fmt.Errorf("repair_at_confirm: the hold of %s lasted %s, over %s", repair.SessionID, held, repairHoldBound)
	}
	if err := awaitMaker(ctx, e, e.bound(), fmt.Sprintf("repair_at_confirm: the registration of %s was not answered", repair.SessionID), func() (bool, error) {
		return take(), nil
	}); err != nil {
		return err
	}
	repair.Registration = &got.answer
	if got.err != nil {
		return fmt.Errorf("repair_at_confirm: register %s: %w", repair.SessionID, got.err)
	}
	if err := accepted(repairAtConfirmEvent, got.answer); err != nil {
		return err
	}
	lines, err := log.MissingConsumerLines(ctx, repair.Listener)
	if err != nil {
		return err
	}
	for _, line := range lines {
		if line.SessionID == repair.SessionID && !line.At.Before(*repair.ArmedAt) {
			repair.MissingConsumerLine = new(line)
			return fmt.Errorf("repair_at_confirm: the relay of %s logged its missing-consumer line at %s", repair.SessionID, line.At)
		}
	}
	return nil
}

// resumedSession is one session resume_session registered again: its listener, its resume point,
// its last done, and the registration's answer with its gap.
type resumedSession struct {
	SessionID    string                 `json:"session_id"`
	Listener     string                 `json:"listener"`
	Resume       ResumePoint            `json:"resume"`
	Registration RegistrationTranscript `json:"registration"`
}

// makeResumeSession is the maker of resume_session: that many times, a fresh restart target that
// owes nothing (startRestartTarget) closes its connection, keeps its consumer and registers again
// with the same listener, its last done as its resume point. It starts sessions of its own because
// a profile's sessions can all follow topics, as the provisional profile's do. A target that does
// not come to owe nothing is refused and fails the step, as does a registration that is not
// answered, not accepted or not from its last done.
func makeResumeSession(ctx context.Context, e *EventContext, event ScheduledEvent) (record EventRecord, err error) {
	record = beginEvent(e, event)
	defer func() { record, err = finishEvent(e, record, err) }()
	resumed := []resumedSession{}
	record.Fields["sessions"], record.Fields["resumed"], record.Fields["refused"] = 0, resumed, []refusedSession{}
	own := map[string]bool{}
	defer func() {
		record.Fields["resumed"] = resumed
		e.evidence(&record, "registration_transcripts", e.ownRegistrations(own))
	}()
	count, err := eventCount(event.Params, "sessions", 1)
	if err != nil {
		return record, err
	}
	if count == 0 {
		return record, errors.New("resume_session: sessions is 0")
	}
	record.Fields["sessions"] = count
	connections, err := makerExtension[SessionConnections](e, event.Name, "SessionConnections")
	if err != nil {
		return record, err
	}
	stream, err := makerExtension[MakerStream](e, event.Name, "MakerStream")
	if err != nil {
		return record, err
	}
	for i := range count {
		spec, _, debt, err := startRestartTarget(ctx, e, stream, nil, event.Name, i)
		if spec.ID != "" {
			own[spec.ID] = true
		}
		if err != nil {
			if spec.ID != "" {
				record.Fields["refused"] = []refusedSession{{SessionID: spec.ID, Reason: err.Error()}}
			}
			return record, err
		}
		from := len(e.Sessions.Registrations())
		if err := connections.ReconnectSession(ctx, spec.ID); err != nil {
			return record, err
		}
		answer, ok := firstRegistration(e, spec.ID, spec.Listener, from)
		if !ok {
			return record, fmt.Errorf("resume_session: %s has no registration answer from %s", spec.ID, spec.Listener)
		}
		resumed = append(resumed, resumedSession{SessionID: spec.ID, Listener: spec.Listener, Resume: debt.last, Registration: answer})
		if err := accepted(resumeSessionEvent, answer); err != nil {
			return record, err
		}
		if answer.ResumeStreamID != debt.last.StreamID || answer.ResumeSeq != debt.last.Seq {
			return record, fmt.Errorf("resume_session: %s registered from %s %d, not its last done, %s %d", spec.ID, answer.ResumeStreamID, answer.ResumeSeq, debt.last.StreamID, debt.last.Seq)
		}
	}
	return record, nil
}

// awaitCensusFloor waits, within the settle bound, until the census durable's acknowledgement
// floor passes last, the last sequence a removal takes, and answers the floor it read last: in a
// run that compares the census, a purge or a message delete goes only then, so the census has
// counted and recorded each message it removes (COUNTERS.md, "Run rules of side B").
func awaitCensusFloor(ctx context.Context, e *EventContext, stream plantGapStream, last uint64) (uint64, error) {
	var floor uint64
	err := awaitMaker(ctx, e, e.bound(), fmt.Sprintf("the census floor did not pass %d", last), func() (bool, error) {
		read, err := stream.CensusFloor(ctx)
		floor = read
		return read >= last, err
	})
	return floor, err
}

// plantGapSetupRecord is what plant_gap's setup did: the sequences of the 20 messages it stored,
// the census floor that passed them, each delete's answer, each wake report it deleted below them,
// the stream's identity and first sequence after them, the message the stream held first where
// that sequence did not lie above the 20, and the error that ended it, nil where it did all of it.
type plantGapSetupRecord struct {
	sequences     []uint64
	floor         *uint64
	deletes       []APIAnswer
	wakeDeletes   []plantGapWakeDelete
	streamID      string
	firstSeqAfter *uint64
	firstMessage  *StoredMessage
	err           error
}

// plantGapSetupEvidence is the kind of the evidence plant_gap's setup adds to its entry of the
// record's setup section: what it did (plantGapSetupRecord), but its error, which the entry keeps.
const plantGapSetupEvidence = "plant_gap_setup"

// plantGapFirstMessage is the message the stream held first after plant_gap's deletes, as its
// setup's evidence keeps it.
type plantGapFirstMessage struct {
	Seq      uint64    `json:"seq"`
	Subject  string    `json:"subject"`
	StoredAt time.Time `json:"stored_at"`
}

// plantGapWakeDelete is a wake report plant_gap's setup deleted below its 20 messages, with its
// delete's answer.
type plantGapWakeDelete struct {
	Seq      uint64    `json:"seq"`
	Subject  string    `json:"subject"`
	StoredAt time.Time `json:"stored_at"`
	Answer   APIAnswer `json:"answer"`
}

// plantGapSetupDetail is the detail of plant_gap's setup's evidence.
type plantGapSetupDetail struct {
	Subject       string                `json:"subject"`
	Sequences     []uint64              `json:"sequences"`
	CensusFloor   *uint64               `json:"census_floor"`
	Deletes       []APIAnswer           `json:"deletes"`
	WakeDeletes   []plantGapWakeDelete  `json:"wake_deletes"`
	StreamID      string                `json:"stream_id"`
	FirstSeqAfter *uint64               `json:"first_seq_after"`
	FirstMessage  *plantGapFirstMessage `json:"first_message"`
}

// detail is the setup's evidence detail.
func (s *plantGapSetupRecord) detail() plantGapSetupDetail {
	d := plantGapSetupDetail{Subject: plantGapSubject, Sequences: nonNilSlice(s.sequences), CensusFloor: s.floor, Deletes: s.deletes,
		WakeDeletes: nonNilSlice(s.wakeDeletes), StreamID: s.streamID, FirstSeqAfter: s.firstSeqAfter}
	if m := s.firstMessage; m != nil {
		d.FirstMessage = &plantGapFirstMessage{Seq: m.StreamSeq, Subject: m.Subject, StoredAt: m.StoredAt}
	}
	return d
}

// plantGapSetups is each run's plantGapSetupRecord, by the run's harness admin connection
// (SetupContext.Conn, MakerRun.HarnessConn), from its setup until its plant_gap event takes it.
var plantGapSetups sync.Map

// plantGapStream is the notification stream as plant_gap's setup acts on it, as the harness's own
// user: MakerStream's StreamState, CensusFloor, Publish and DeleteMessage, and StoredAt, a read of
// the message the stream holds at a sequence. A setup hook's own is setupStream.
type plantGapStream interface {
	StreamState(ctx context.Context) (StreamState, error)
	CensusFloor(ctx context.Context) (uint64, error)
	Publish(ctx context.Context, subject string, count int) ([]StoredMessage, error)
	DeleteMessage(ctx context.Context, seq uint64) (APIAnswer, error)
	StoredAt(ctx context.Context, seq uint64) (StoredMessage, error)
}

// plantGapSetup is plant_gap's setup hook (RegisterSetupHook), which runs once in every load run,
// before any session starts. In a run whose phases name no plant_gap it returns at once. Otherwise
// it does plant_gap's setup (plantGapSetUp) on the notification stream through the harness's own
// JetStream client (setupStream), adds what it did to its entry of the record's setup section, and
// keeps it for the run's plant_gap event, by the run's harness connection.
func plantGapSetup(ctx context.Context, s *SetupContext) error {
	return plantGapSetupOn(ctx, s, setupStream{js: s.JetStream})
}

// plantGapSetupOn is plantGapSetup acting on stream. The setup waits for the census floor within
// the run's settle bound, as a maker waits within it.
func plantGapSetupOn(ctx context.Context, s *SetupContext, stream plantGapStream) error {
	if !namesEvent(plantGapEvent)(&s.Run) {
		return nil
	}
	setup := &plantGapSetupRecord{deletes: []APIAnswer{}}
	plantGapSetups.Store(s.Conn, setup)
	bound, _ := time.ParseDuration(s.Run.Settle.Bound)
	setup.err = plantGapSetUp(ctx, &EventContext{SettleBound: bound}, stream, setup)
	s.AddEvidence(plantGapSetupEvidence, setup.detail())
	return setup.err
}

// plantGapSetUp does plant_gap's setup into setup: it stores 20 messages on a subject of its own,
// waits until the census floor passes the twentieth, deletes each and reads the stream's first
// sequence, which must lie above them, so that they were the stream's first messages. Each listener
// stores a wake report as it starts (bus.IsLegionWakeSubject), before any setup hook can run, so
// a wake report the stream holds first is deleted too. Where any other message lies first, the
// stream held it before the setup, and the failure names it.
func plantGapSetUp(ctx context.Context, e *EventContext, stream plantGapStream, setup *plantGapSetupRecord) error {
	stored, err := stream.Publish(ctx, plantGapSubject, plantGapMessages)
	for _, m := range stored {
		setup.sequences = append(setup.sequences, m.StreamSeq)
	}
	if err != nil {
		return err
	}
	if len(stored) != plantGapMessages {
		return fmt.Errorf("plant_gap: the stream stored %d messages, want %d", len(stored), plantGapMessages)
	}
	last := setup.sequences[plantGapMessages-1]
	floor, err := awaitCensusFloor(ctx, e, stream, last)
	setup.floor = new(floor)
	if err != nil {
		return fmt.Errorf("plant_gap: %w", err)
	}
	for _, seq := range setup.sequences {
		answer, err := stream.DeleteMessage(ctx, seq)
		setup.deletes = append(setup.deletes, answer)
		if err == nil && answer.Error != "" {
			err = errors.New(answer.Error)
		}
		if err != nil {
			return fmt.Errorf("plant_gap: delete %d: %w", seq, err)
		}
	}
	for {
		state, err := stream.StreamState(ctx)
		if err != nil {
			return err
		}
		setup.streamID, setup.firstSeqAfter = state.StreamID, new(state.FirstSeq)
		if state.FirstSeq > last {
			return nil
		}
		failure := fmt.Errorf("plant_gap: the stream's first sequence is %d after the deletes, not above the 20 it stored (%d to %d)", state.FirstSeq, setup.sequences[0], last)
		first, err := stream.StoredAt(ctx, state.FirstSeq)
		if err != nil {
			return fmt.Errorf("%w; its message at %d does not read: %w", failure, state.FirstSeq, err)
		}
		if !bus.IsLegionWakeSubject(first.Subject) {
			setup.firstMessage = &first
			return fmt.Errorf("%w: the stream held a message before the setup, its first stored message %d on %s, stored at %s", failure, first.StreamSeq, first.Subject, first.StoredAt.Format(time.RFC3339Nano))
		}
		answer, err := stream.DeleteMessage(ctx, first.StreamSeq)
		setup.wakeDeletes = append(setup.wakeDeletes, plantGapWakeDelete{Seq: first.StreamSeq, Subject: first.Subject, StoredAt: first.StoredAt, Answer: answer})
		if err == nil && answer.Error != "" {
			err = errors.New(answer.Error)
		}
		if err != nil {
			return fmt.Errorf("plant_gap: delete the wake report at %d: %w", first.StreamSeq, err)
		}
	}
}

// setupStream is plant_gap's stream on a setup hook's JetStream client, the harness's own, which
// made the notification stream (SetupContext.JetStream).
type setupStream struct{ js jetstream.JetStream }

// stream is the notification stream.
func (s setupStream) stream(ctx context.Context) (jetstream.Stream, error) {
	stream, err := s.js.Stream(ctx, bus.Stream)
	if err != nil {
		return nil, fmt.Errorf("the stream %s: %w", bus.Stream, err)
	}
	return stream, nil
}

// StreamState reads the stream's info ($JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS).
func (s setupStream) StreamState(ctx context.Context) (StreamState, error) {
	stream, err := s.stream(ctx)
	if err != nil {
		return StreamState{}, err
	}
	info, err := stream.Info(ctx)
	if err != nil {
		return StreamState{}, fmt.Errorf("the stream %s's info: %w", bus.Stream, err)
	}
	return StreamState{StreamID: info.Config.Metadata[bus.StreamIDMetadataKey], FirstSeq: info.State.FirstSeq, LastSeq: info.State.LastSeq, At: time.Now().UTC()}, nil
}

// CensusFloor reads the census durable's acknowledgement floor.
func (s setupStream) CensusFloor(ctx context.Context) (uint64, error) { return censusFloor(ctx, s.js) }

// Publish stores count envelopes on subject, one at a time, each at the sequence its publish
// acknowledgement gives.
func (s setupStream) Publish(ctx context.Context, subject string, count int) ([]StoredMessage, error) {
	out := make([]StoredMessage, 0, count)
	for range count {
		ack, err := s.js.Publish(ctx, subject, workloadRaw(makerEnvelope(subject)))
		if err != nil {
			return out, fmt.Errorf("publish to %s: %w", subject, err)
		}
		out = append(out, StoredMessage{StreamSeq: ack.Sequence, Subject: subject})
	}
	return out, nil
}

// DeleteMessage deletes the message at seq ($JS.API.STREAM.MSG.DELETE.ENVOY_NOTIFICATIONS).
func (s setupStream) DeleteMessage(ctx context.Context, seq uint64) (APIAnswer, error) {
	stream, err := s.stream(ctx)
	if err == nil {
		err = stream.DeleteMsg(ctx, seq)
	}
	return apiAnswer("$JS.API.STREAM.MSG.DELETE."+bus.Stream, err), err
}

// StoredAt reads the message the stream holds at seq.
func (s setupStream) StoredAt(ctx context.Context, seq uint64) (StoredMessage, error) {
	stream, err := s.stream(ctx)
	if err != nil {
		return StoredMessage{}, err
	}
	m, err := stream.GetMsg(ctx, seq)
	if err != nil {
		return StoredMessage{}, fmt.Errorf("the stream %s's message %d: %w", bus.Stream, seq, err)
	}
	return StoredMessage{StreamSeq: m.Sequence, Subject: m.Subject, StoredAt: m.Time, Bytes: len(m.Data)}, nil
}

// makePlantGap is the maker of plant_gap, after its setup hook (plantGapSetup) ran in the run: a
// fresh direct-only session registers with a resume point at the fifth of the 20 messages the
// setup deleted, an answer that must tell a gap, sends two heartbeats with the same resume point,
// and only then is its first message stored. Where no setup of plant_gap ran in its run, it
// refuses, naming the setup hook.
func makePlantGap(ctx context.Context, e *EventContext, event ScheduledEvent) (record EventRecord, err error) {
	record = beginEvent(e, event)
	defer func() { record, err = finishEvent(e, record, err) }()
	heartbeats := []RegistrationTranscript{}
	record.Fields["subject"], record.Fields["sequences"], record.Fields["census_floor"] = plantGapSubject, []uint64{}, nil
	record.Fields["deletes"], record.Fields["wake_deletes"], record.Fields["first_seq_after"], record.Fields["resume"], record.Fields["session_id"] = []APIAnswer{}, []plantGapWakeDelete{}, nil, nil, nil
	record.Fields["answer"], record.Fields["heartbeats"], record.Fields["first_message_seq"], record.Fields["first_frame_gap"] = nil, heartbeats, nil, nil
	record.Fields["gap_notices"] = 0
	own := map[string]bool{}
	defer func() {
		record.Fields["heartbeats"] = heartbeats
		e.evidence(&record, "registration_transcripts", e.ownRegistrations(own))
		e.evidence(&record, "recipient_transcripts", e.ownFrames(own))
	}()
	runs, err := makerExtension[MakerRun](e, event.Name, "MakerRun")
	if err != nil {
		return record, err
	}
	kept, ok := plantGapSetups.LoadAndDelete(runs.HarnessConn())
	if !ok {
		return record, errors.New("plant_gap: no setup of plant_gap ran in this run: its setup hook (RegisterSetupHook) stores and deletes the 20 messages before any session starts, in a load run whose phases name plant_gap")
	}
	setup := kept.(*plantGapSetupRecord)
	record.Fields["sequences"], record.Fields["deletes"] = nonNilSlice(setup.sequences), setup.deletes
	record.Fields["wake_deletes"] = nonNilSlice(setup.wakeDeletes)
	if setup.floor != nil {
		record.Fields["census_floor"] = setup.floor
	}
	if setup.firstSeqAfter != nil {
		record.Fields["first_seq_after"] = setup.firstSeqAfter
	}
	if setup.err != nil {
		return record, setup.err
	}
	sessions, err := makerExtension[MakerSessions](e, event.Name, "MakerSessions")
	if err != nil {
		return record, err
	}
	sequences := setup.sequences
	replicas := e.liveReplicas()
	if len(replicas) == 0 {
		return record, errors.New("plant_gap: no live listener replica")
	}
	id, err := freshSessionID(e, event.Name, "plant-gap")
	if err != nil {
		return record, err
	}
	spec := SessionSpec{ID: id, Listener: replicas[0].InstanceID, Policy: AnswerPolicy{DoneShare: 1}}
	resume := ResumePoint{StreamID: setup.streamID, Seq: sequences[plantGapResume-1]}
	own[spec.ID] = true
	record.Fields["session_id"], record.Fields["resume"] = spec.ID, &resume
	answer, err := sessions.StartResumed(ctx, spec, resume)
	record.Fields["answer"] = &answer
	if err != nil {
		return record, err
	}
	e.SessionSpecs = append(e.SessionSpecs, spec)
	if err := accepted(plantGapEvent, answer); err != nil {
		return record, err
	}
	if !answer.GapAnswer {
		return record, fmt.Errorf("plant_gap: the registration resumed at %d, below the stream's first sequence %d, told no gap", resume.Seq, *setup.firstSeqAfter)
	}
	for range 2 {
		heartbeat, err := sessions.Register(ctx, spec.ID, resume)
		heartbeats = append(heartbeats, heartbeat)
		if err != nil {
			return record, err
		}
		if err := accepted(plantGapEvent, heartbeat); err != nil {
			return record, err
		}
	}
	if e.StoreMessages == nil {
		return record, errors.New("plant_gap: no stream observer stores the session's first message")
	}
	first, err := e.StoreMessages(ctx, []string{spec.ID}, 1)
	if err != nil {
		return record, err
	}
	if len(first) != 1 {
		return record, fmt.Errorf("plant_gap: the stream stored %d first messages, want 1", len(first))
	}
	record.Fields["first_message_seq"] = new(first[0].Stored.StreamSeq)
	_ = awaitMaker(ctx, e, e.bound(), "", func() (bool, error) {
		for _, frame := range e.Sessions.Transcripts() {
			if frame.SessionID == spec.ID && frame.StreamSeq == first[0].Stored.StreamSeq {
				record.Fields["first_frame_gap"] = frame.GapHeader
				return true, nil
			}
		}
		return false, nil
	})
	record.Fields["gap_notices"] = countGapNotices(e.ownRegistrations(own), e.ownFrames(own))
	return record, nil
}

// makeForgetThenComplete is the maker of forget_then_complete, on the live replica of machine_id,
// which relays no other session: a fresh session registers there; messages messages are stored
// for it, the session answering each frame received but the last, so that after relayReceiptWait
// the relay forgets every frame and sends them again in the same relay; the session answers each
// done; once the acknowledgement tap has the relay's acknowledgement of each, the replica's
// open-receipts gauge must read 0 at the next scrape; then the session deregisters, and its relay's
// end must count 0 open receipts. A missing forget record, a relay start between a message's two
// frames, or a wait past the settle bound fails the step.
func makeForgetThenComplete(ctx context.Context, e *EventContext, event ScheduledEvent) (record EventRecord, err error) {
	record = beginEvent(e, event)
	defer func() { record, err = finishEvent(e, record, err) }()
	machine := eventString(event.Params, "machine_id")
	record.Fields["machine_id"], record.Fields["listener"], record.Fields["session_id"], record.Fields["messages"] = machine, nil, "", 0
	record.Fields["stream_seqs"], record.Fields["forget"], record.Fields["relay_starts_between_frames"], record.Fields["acked"] = []uint64{}, nil, 0, 0
	record.Fields["open_receipts_gauge"], record.Fields["gauge_scraped_at"], record.Fields["relay_end_open_receipts"], record.Fields["deregistered_at"] = nil, nil, nil, nil
	own := map[string]bool{}
	defer func() {
		e.evidence(&record, "registration_transcripts", e.ownRegistrations(own))
		e.evidence(&record, "recipient_transcripts", e.ownFrames(own))
	}()
	messages, err := eventCount(event.Params, "messages", forgetMessages)
	if err != nil {
		return record, err
	}
	if messages < 2 {
		return record, errors.New("forget_then_complete: messages is below 2: one frame answered received and the last unanswered")
	}
	record.Fields["messages"] = messages
	acks, err := makerExtension[MakerAcks](e, event.Name, "MakerAcks")
	if err != nil {
		return record, err
	}
	log, err := makerExtension[MakerLog](e, event.Name, "MakerLog")
	if err != nil {
		return record, err
	}
	scrapes, err := makerExtension[MakerScrapes](e, event.Name, "MakerScrapes")
	if err != nil {
		return record, err
	}
	if e.StoreMessages == nil {
		return record, errors.New("forget_then_complete: no stream observer stores its messages")
	}
	replica, err := liveReplicaOf(e, event.Name, machine)
	if err != nil {
		return record, err
	}
	record.Fields["listener"] = replica.InstanceID
	if i := slices.IndexFunc(e.SessionSpecs, func(s SessionSpec) bool { return s.Listener == replica.InstanceID }); i >= 0 {
		return record, fmt.Errorf("forget_then_complete: %s relays %s, and the forget case's replica relays its session alone", replica.InstanceID, e.SessionSpecs[i].ID)
	}
	id, err := freshSessionID(e, event.Name, "forget-then-complete")
	if err != nil {
		return record, err
	}
	spec := SessionSpec{ID: id, Listener: replica.InstanceID, Policy: AnswerPolicy{ReceivedShare: 1}}
	own[spec.ID] = true
	record.Fields["session_id"] = spec.ID
	began := e.now()
	if err := e.Sessions.StartSession(ctx, spec); err != nil {
		return record, err
	}
	e.SessionSpecs = append(e.SessionSpecs, spec)
	index := len(e.SessionSpecs) - 1
	setPolicy := func(policy AnswerPolicy) error {
		if err := e.Sessions.SetAnswerPolicy(spec.ID, policy); err != nil {
			return err
		}
		e.SessionSpecs[index].Policy = policy
		return nil
	}
	answered := func(seqs []uint64, word string, pass int) func() (bool, error) {
		return func() (bool, error) {
			frames := forgetFrames(e.Sessions.Transcripts(), spec.ID)
			for _, seq := range seqs {
				if len(frames[seq]) < pass || frames[seq][pass-1].AnswerWord != word {
					return false, nil
				}
			}
			return true, nil
		}
	}
	stored, err := e.StoreMessages(ctx, []string{spec.ID}, messages-1)
	if err != nil {
		return record, err
	}
	var seqs []uint64
	for _, m := range stored {
		seqs = append(seqs, m.Stored.StreamSeq)
	}
	if err := awaitMaker(ctx, e, e.bound(), "forget_then_complete: the first frames were not answered received", answered(seqs, bus.RelayReplyReceived, 1)); err != nil {
		return record, err
	}
	if err := setPolicy(AnswerPolicy{ReceivedShare: 1, Silent: true}); err != nil {
		return record, err
	}
	lastStored, err := e.StoreMessages(ctx, []string{spec.ID}, 1)
	if err != nil {
		return record, err
	}
	for _, m := range lastStored {
		seqs = append(seqs, m.Stored.StreamSeq)
	}
	record.Fields["stream_seqs"] = seqs
	if len(seqs) != messages {
		return record, fmt.Errorf("forget_then_complete: the stream stored %d messages, want %d", len(seqs), messages)
	}
	storedAt := e.now()
	deadline := storedAt.Add(e.bound())
	if err := awaitMaker(ctx, e, e.bound(), "forget_then_complete: the last frame was not read", answered(seqs[messages-1:], "", 1)); err != nil {
		return record, err
	}
	if err := setPolicy(AnswerPolicy{DoneShare: 1}); err != nil {
		return record, err
	}
	var forget *RelayRecord
	if err := awaitMaker(ctx, e, forgetRecordWait-e.now().Sub(storedAt), fmt.Sprintf("forget_then_complete: no forget record of %s at %s", spec.ID, replica.InstanceID), func() (bool, error) {
		records, err := log.RelayRecords(ctx, replica.InstanceID)
		for _, r := range records {
			if r.Event == "forget" && r.SessionID == spec.ID && !r.At.Before(began) {
				forget = new(r)
				return true, err
			}
		}
		return false, err
	}); err != nil {
		return record, err
	}
	record.Fields["forget"] = forget
	if forget.Cause != "pause" || slices.ContainsFunc(seqs, func(seq uint64) bool { return !slices.Contains(forget.StreamSeqs, seq) }) {
		return record, fmt.Errorf("forget_then_complete: the forget record of cause %s names %v, not every message %v with cause pause", forget.Cause, forget.StreamSeqs, seqs)
	}
	if err := awaitMaker(ctx, e, deadline.Sub(e.now()), "forget_then_complete: the frames sent again were not answered done", answered(seqs, bus.RelayReplyDone, 2)); err != nil {
		return record, err
	}
	records, err := log.RelayRecords(ctx, replica.InstanceID)
	if err != nil {
		return record, err
	}
	frames := forgetFrames(e.Sessions.Transcripts(), spec.ID)
	between := 0
	for _, r := range records {
		if r.Event != "relay_start" || r.SessionID != spec.ID {
			continue
		}
		if slices.ContainsFunc(seqs, func(seq uint64) bool {
			return r.At.After(frames[seq][0].ReceivedAt) && !r.At.After(frames[seq][1].ReceivedAt)
		}) {
			between++
		}
	}
	record.Fields["relay_starts_between_frames"] = between
	if between > 0 {
		return record, fmt.Errorf("forget_then_complete: %d relay_start records of %s came between a message's two frames", between, spec.ID)
	}
	acked := 0
	if err := awaitMaker(ctx, e, deadline.Sub(e.now()), "forget_then_complete: the acknowledgement tap lacks the relay's acknowledgement of a message", func() (bool, error) {
		obs, err := acks.Acks()
		if err != nil {
			return false, err
		}
		seen := map[uint64]bool{}
		for _, a := range obs.SessionAcks {
			if a.SessionID == spec.ID && (a.Kind == AckPositive || a.Kind == AckNext) && slices.Contains(seqs, a.StreamSeq) {
				seen[a.StreamSeq] = true
			}
		}
		acked = len(seen)
		return acked == len(seqs), nil
	}); err != nil {
		record.Fields["acked"] = acked
		return record, err
	}
	record.Fields["acked"] = acked
	scrape, err := scrapes.ScrapeListener(ctx, replica)
	if err != nil {
		return record, err
	}
	gauge, ok := sampleOf(scrape.Body, openReceiptsSeries)
	if scrape.Status != http.StatusOK || !ok {
		return record, fmt.Errorf("forget_then_complete: the scrape of %s answered %d with no %s", replica.InstanceID, scrape.Status, openReceiptsSeries)
	}
	record.Fields["open_receipts_gauge"], record.Fields["gauge_scraped_at"] = new(gauge), scrape.At
	if gauge != 0 {
		return record, fmt.Errorf("forget_then_complete: the open-receipts gauge of %s read %g at the next scrape, not 0", replica.InstanceID, gauge)
	}
	if err := e.Sessions.StopSession(ctx, spec.ID); err != nil {
		return record, err
	}
	e.SessionSpecs = slices.Delete(e.SessionSpecs, index, index+1)
	record.Fields["deregistered_at"] = e.now()
	var open *int
	if err := awaitMaker(ctx, e, max(deadline.Sub(e.now()), makerPoll), fmt.Sprintf("forget_then_complete: no relay_end record of %s at %s", spec.ID, replica.InstanceID), func() (bool, error) {
		records, err := log.RelayRecords(ctx, replica.InstanceID)
		for _, r := range records {
			if r.Event == "relay_end" && r.SessionID == spec.ID {
				open = new(r.OpenReceipts)
				return true, err
			}
		}
		return false, err
	}); err != nil {
		return record, err
	}
	record.Fields["relay_end_open_receipts"] = open
	if *open != 0 {
		return record, fmt.Errorf("forget_then_complete: the relay_end record of %s counted %d open receipts, not 0", spec.ID, *open)
	}
	return record, nil
}

// forgetFrames is session id's frames by stream sequence, each message's in the order read.
func forgetFrames(frames []FrameTranscript, id string) map[uint64][]FrameTranscript {
	out := map[uint64][]FrameTranscript{}
	for _, f := range frames {
		if f.SessionID == id {
			out[f.StreamSeq] = append(out[f.StreamSeq], f)
		}
	}
	return out
}

// sampleOf is the value of the sample of series, a name with its labels as /metrics writes them,
// in body, and whether body has one.
func sampleOf(body, series string) (float64, bool) {
	for line := range strings.Lines(body) {
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[0] != series {
			continue
		}
		value, err := strconv.ParseFloat(fields[1], 64)
		return value, err == nil
	}
	return 0, false
}

// heldBarrier is one hold uncounted_window armed: the listener and the hold.
type heldBarrier struct {
	Instance string `json:"instance"`
	HoldID   string `json:"hold_id"`
	after    uint64
	released bool
}

// makeUncountedWindow is the maker of uncounted_window, on listeners built with
// envoy_observation_test: it arms census-before-fetch on every live listener, waits for the
// holder's report that it holds before a fetch, the one reach that names its census record's nonce
// (censusHolderReach: a listener that holds no count reaches the barrier too, with none),
// publishes messages messages on a subject of its own and purges them, then releases every hold,
// all within a hold shorter than the census durable's pin and the settle bound. No listener stops
// and no batch is held unrecorded, so the purged messages enter uncounted once.
func makeUncountedWindow(ctx context.Context, e *EventContext, event ScheduledEvent) (record EventRecord, err error) {
	record = beginEvent(e, event)
	var holds []*heldBarrier
	defer func() {
		var errs []error
		for _, h := range holds {
			if !h.released {
				errs = append(errs, uncountedRelease(ctx, e, h))
				record.Fields["released_at"] = e.now()
			}
		}
		record.Fields["arms"] = holds
		record, err = finishEvent(e, record, errors.Join(append([]error{err}, errs...)...))
	}()
	record.Fields["messages"], record.Fields["subject"], record.Fields["pin_ttl_ms"], record.Fields["arms"] = 0, uncountedSubject, nil, []*heldBarrier{}
	record.Fields["holder"], record.Fields["reached_at"], record.Fields["published"], record.Fields["purge"] = nil, nil, []uint64{}, nil
	record.Fields["purged"], record.Fields["released_at"], record.Fields["hold_ms"] = nil, nil, nil
	messages, err := eventCount(event.Params, "messages", 0)
	if err != nil {
		return record, err
	}
	if messages == 0 {
		return record, errors.New("uncounted_window: messages is 0")
	}
	record.Fields["messages"] = messages
	stream, err := makerExtension[MakerStream](e, event.Name, "MakerStream")
	if err != nil {
		return record, err
	}
	control, err := makerExtension[MakerControl](e, event.Name, "MakerControl")
	if err != nil {
		return record, err
	}
	pin, err := stream.CensusPinTTL(ctx)
	if err != nil {
		return record, err
	}
	record.Fields["pin_ttl_ms"] = float64(pin) / float64(time.Millisecond)
	replicas := e.liveReplicas()
	if len(replicas) == 0 {
		return record, errors.New("uncounted_window: no live listener")
	}
	for _, replica := range replicas {
		after, err := control.Seq(ctx, replica.InstanceID)
		if err != nil {
			return record, err
		}
		hold, err := control.Arm(ctx, replica.InstanceID, listenertest.BarrierCensusBeforeFetch, listenertest.Selector{})
		if err != nil {
			return record, fmt.Errorf("uncounted_window: arm %s at %s: %w", listenertest.BarrierCensusBeforeFetch, replica.InstanceID, err)
		}
		holds = append(holds, &heldBarrier{Instance: replica.InstanceID, HoldID: hold.ID, after: after})
	}
	var holder string
	if err := awaitMaker(ctx, e, e.bound(), fmt.Sprintf("uncounted_window: no census holder reached %s naming its record's nonce", listenertest.BarrierCensusBeforeFetch), func() (bool, error) {
		for _, h := range holds {
			events, err := control.Events(ctx, h.Instance, h.after)
			if err != nil {
				return false, err
			}
			for _, event := range events {
				h.after = event.Seq
				if censusHolderReach(event, h.HoldID) {
					holder = h.Instance
					return true, nil
				}
			}
		}
		return false, nil
	}); err != nil {
		return record, err
	}
	reached := e.now()
	record.Fields["holder"], record.Fields["reached_at"] = new(holder), reached
	stored, err := stream.Publish(ctx, uncountedSubject, messages)
	published := make([]uint64, len(stored))
	for i, m := range stored {
		published[i] = m.StreamSeq
	}
	record.Fields["published"] = published
	if err != nil {
		return record, err
	}
	answer, purged, err := stream.Purge(ctx, uncountedSubject)
	record.Fields["purge"], record.Fields["purged"] = &answer, new(purged)
	if err == nil && answer.Error != "" {
		err = errors.New(answer.Error)
	}
	if err != nil {
		return record, fmt.Errorf("uncounted_window: purge %s: %w", uncountedSubject, err)
	}
	for _, h := range holds {
		if err := uncountedRelease(ctx, e, h); err != nil {
			return record, err
		}
	}
	releasedAt := e.now()
	held := releasedAt.Sub(reached)
	record.Fields["released_at"], record.Fields["hold_ms"] = releasedAt, float64(held)/float64(time.Millisecond)
	switch {
	case held >= pin:
		return record, fmt.Errorf("uncounted_window: the hold lasted %s, reaching the census durable's pin, %s", held, pin)
	case held >= e.bound():
		return record, fmt.Errorf("uncounted_window: the hold lasted %s, reaching the settle bound, %s", held, e.bound())
	}
	return record, nil
}

// uncountedRelease releases h.
func uncountedRelease(ctx context.Context, e *EventContext, h *heldBarrier) error {
	h.released = true
	control, err := makerExtension[MakerControl](e, uncountedWindowEvent, "MakerControl")
	if err != nil {
		return err
	}
	if err := control.Release(ctx, h.Instance, h.HoldID); err != nil {
		return fmt.Errorf("uncounted_window: release %s at %s: %w", h.HoldID, h.Instance, err)
	}
	return nil
}

// makePlantUnrelayedAtBind is the maker of plant_unrelayed_at_bind, in place of rolling_restart in
// runs/controls/events-binding-unrelayed.yaml, through the same listener start, SIGTERM and
// registration calls. It mints planted fresh session ids and arms relay-before-first-start for
// the whole set at every live earlier listener process, each of which must relay an ordinary
// session, waiting for each exact acknowledgement; starts the unarmed replacement
// new_instance_id beside the old holder of machine_id and waits for its /v1; registers each
// planted id there alone, storing no message for it; waits for the old holder's engaged report of
// each; takes the kill fence; and sends the old holder SIGTERM, at most 45 s after the
// replacement's start, before moving the old holder's sessions to the replacement. It records the
// setup's readiness alone: the population is admitted after the final drain.
func makePlantUnrelayedAtBind(ctx context.Context, e *EventContext, event ScheduledEvent) (record EventRecord, err error) {
	record = beginEvent(e, event)
	defer func() { record, err = finishEvent(e, record, err) }()
	machine, newID := eventString(event.Params, "machine_id"), eventString(event.Params, "new_instance_id")
	arms, registrations := []plantArm{}, []RegistrationTranscript{}
	record.Fields["machine_id"], record.Fields["old_instance_id"], record.Fields["new_instance_id"], record.Fields["planted"] = machine, nil, newID, []string{}
	record.Fields["arms"], record.Fields["replacement_started_at"], record.Fields["new_ready_at"], record.Fields["registrations"] = arms, nil, nil, registrations
	record.Fields["engaged"], record.Fields["fence_at"], record.Fields["setup_s"], record.Fields["sigterm_at"] = nil, nil, nil, nil
	record.Fields["moved_sessions"], record.Fields["unanswered_within_bound"] = 0, 0
	defer func() { record.Fields["arms"], record.Fields["registrations"] = arms, registrations }()
	planted, err := eventCount(event.Params, "planted", 0)
	if err != nil {
		return record, err
	}
	if planted == 0 {
		return record, errors.New("plant_unrelayed_at_bind: planted is 0")
	}
	if e.ReplicaController == nil {
		return record, errors.New("plant_unrelayed_at_bind: no replica controller")
	}
	connections, err := makerExtension[SessionConnections](e, event.Name, "SessionConnections")
	if err != nil {
		return record, err
	}
	control, err := makerExtension[MakerControl](e, event.Name, "MakerControl")
	if err != nil {
		return record, err
	}
	log, err := makerExtension[MakerLog](e, event.Name, "MakerLog")
	if err != nil {
		return record, err
	}
	fences, err := makerExtension[MakerFences](e, event.Name, "MakerFences")
	if err != nil {
		return record, err
	}
	old, err := liveReplicaOf(e, event.Name, machine)
	if err != nil {
		return record, err
	}
	record.Fields["old_instance_id"] = old.InstanceID
	if newID == "" || slices.ContainsFunc(e.Replicas, func(r ReplicaProcess) bool { return r.InstanceID == newID }) {
		return record, errors.New("plant_unrelayed_at_bind: the replacement needs a new instance id")
	}
	earlier := e.liveReplicas()
	for _, replica := range earlier {
		if !slices.ContainsFunc(e.SessionSpecs, func(s SessionSpec) bool { return s.Listener == replica.InstanceID }) {
			return record, fmt.Errorf("plant_unrelayed_at_bind: the earlier listener %s relays no ordinary session beside the planted ones", replica.InstanceID)
		}
	}
	ids := make([]string, planted)
	for i := range ids {
		ids[i], err = freshSessionID(e, event.Name, "unrelayed")
		if err != nil {
			return record, err
		}
	}
	slices.Sort(ids)
	record.Fields["planted"] = ids
	for _, replica := range earlier {
		ack, err := control.ArmStartHolds(ctx, replica.InstanceID, ids)
		if err != nil {
			return record, fmt.Errorf("plant_unrelayed_at_bind: arm %s at %s: %w", listenertest.GateRelayBeforeFirstStart, replica.InstanceID, err)
		}
		arms = append(arms, plantArm{StartHoldAck: ack, AcknowledgedAt: e.now()})
		switch {
		case ack.Instance != replica.InstanceID || ack.ProcessID == "":
			return record, fmt.Errorf("plant_unrelayed_at_bind: the arm at %s was acknowledged by %q, process %q", replica.InstanceID, ack.Instance, ack.ProcessID)
		case ack.Count != len(ids) || !slices.Equal(ack.SessionIDs, ids):
			return record, fmt.Errorf("plant_unrelayed_at_bind: %s acknowledged %d holds %v, not the planted set %v", replica.InstanceID, ack.Count, ack.SessionIDs, ids)
		}
	}
	replacement, err := e.ReplicaController.StartReplacement(ctx, old, newID)
	started := e.now()
	record.Fields["replacement_started_at"] = started
	e.evidence(&record, "replacement_start", replacement)
	if err != nil {
		return record, err
	}
	if replacement.InstanceID != newID || replacement.MachineID != old.MachineID || replacement.Address == "" || replacement.InboxPrefix == "" {
		return record, errors.New("plant_unrelayed_at_bind: the replacement's identity is not the generation asked for")
	}
	if slices.ContainsFunc(earlier, func(r ReplicaProcess) bool {
		return r.Address == replacement.Address || r.InboxPrefix == replacement.InboxPrefix
	}) {
		return record, errors.New("plant_unrelayed_at_bind: the replacement shares a running process's address or inbox prefix")
	}
	if err := connections.RegisterListener(replacement.InstanceID, replacement.Address, old.InstanceID); err != nil {
		return record, err
	}
	e.Replicas = append(e.Replicas, replacement)
	if err := e.ReplicaController.WaitReady(ctx, replacement); err != nil {
		return record, err
	}
	record.Fields["new_ready_at"] = e.now()
	e.evidence(&record, "v1_ready", replacement)
	withinSetup := func() error {
		if setup := e.now().Sub(started); setup > plantSetupBound {
			return fmt.Errorf("plant_unrelayed_at_bind: the setup took %s from the replacement's start, over %s", setup, plantSetupBound)
		}
		return nil
	}
	if err := withinSetup(); err != nil {
		return record, err
	}
	for _, id := range ids {
		spec := SessionSpec{ID: id, Listener: replacement.InstanceID, Policy: AnswerPolicy{DoneShare: 1}}
		from := len(e.Sessions.Registrations())
		if err := e.Sessions.StartSession(ctx, spec); err != nil {
			return record, err
		}
		e.SessionSpecs = append(e.SessionSpecs, spec)
		answer, ok := firstRegistration(e, id, replacement.InstanceID, from)
		if !ok {
			return record, fmt.Errorf("plant_unrelayed_at_bind: %s has no registration answer from %s", id, replacement.InstanceID)
		}
		registrations = append(registrations, answer)
		if err := accepted(plantUnrelayedAtBindEvent, answer); err != nil {
			return record, err
		}
	}
	var report listenertest.StartHoldReport
	engagedErr := awaitMaker(ctx, e, started.Add(plantSetupBound).Sub(e.now()), fmt.Sprintf("plant_unrelayed_at_bind: the old holder %s has no engaged report of every planted session", old.InstanceID), func() (bool, error) {
		read, err := control.StartHolds(ctx, old.InstanceID)
		if err != nil {
			return false, err
		}
		report = read
		return !slices.ContainsFunc(ids, func(id string) bool { hold, ok := read.Hold(id); return !ok || !hold.Engaged }), nil
	})
	record.Fields["engaged"] = &report
	if engagedErr != nil {
		return record, engagedErr
	}
	records, err := log.RelayRecords(ctx, replacement.InstanceID)
	if err != nil {
		return record, err
	}
	if slices.ContainsFunc(records, func(r RelayRecord) bool { return r.Event == "bind" }) {
		return record, fmt.Errorf("plant_unrelayed_at_bind: the replacement %s bound before the old holder's SIGTERM", replacement.InstanceID)
	}
	fenceFrom := e.now()
	if err := e.runTerminationHooks(ctx, old, false); err != nil {
		return record, err
	}
	fence, ok := fences.KillFences().Last(old.InstanceID)
	if !ok || fence.Signal != "SIGTERM" || fence.At.Before(fenceFrom) {
		return record, fmt.Errorf("plant_unrelayed_at_bind: no kill fence of %s before its SIGTERM", old.InstanceID)
	}
	record.Fields["fence_at"] = fence.At
	record.Fields["setup_s"] = e.now().Sub(started).Seconds()
	if err := withinSetup(); err != nil {
		return record, err
	}
	if err := e.ReplicaController.SIGTERM(ctx, old); err != nil {
		return record, err
	}
	e.retire(old.InstanceID)
	record.Fields["sigterm_at"] = e.now()
	defer func() { err = errors.Join(err, e.recordWait(ctx, old, &record)) }()
	assigned, err := e.ReplicaController.AssignedSessions(ctx, old)
	if err != nil {
		return record, err
	}
	moved := make([]SessionSpec, 0, len(assigned))
	moveAt := e.now()
	for _, id := range assigned {
		i := e.specIndex(id)
		if i < 0 || e.SessionSpecs[i].Listener != old.InstanceID {
			return record, fmt.Errorf("plant_unrelayed_at_bind: invalid assigned session %q", id)
		}
		if err := connections.MoveSession(ctx, id, replacement.InstanceID); err != nil {
			return record, err
		}
		e.SessionSpecs[i].Listener = replacement.InstanceID
		moved = append(moved, e.SessionSpecs[i])
	}
	record.Fields["moved_sessions"] = len(moved)
	observations, err := e.waitRegistrations(ctx, moved, moveAt)
	unanswered, _ := timingSamples(observations)
	record.Fields["unanswered_within_bound"] = unanswered
	own := map[string]bool{}
	for _, spec := range moved {
		own[spec.ID] = true
	}
	e.evidence(&record, "moved_registration_transcripts", e.ownRegistrations(own))
	return record, err
}

// plantArm is one earlier process's answer to plant_unrelayed_at_bind's arm, and when the harness
// had it on its clock.
type plantArm struct {
	listenertest.StartHoldAck
	AcknowledgedAt time.Time `json:"acknowledged_at"`
}

// The load workload's driver carries the extensions whose state its workload holds: the harness's
// own connection and its stream reader, the listener clients, the session driver, the evaluator
// and the run. Each method reaches that state through s.work as side A's own event closures do.
var (
	_ MakerStream   = (*workloadSessions)(nil)
	_ MakerSessions = (*workloadSessions)(nil)
	_ MakerScrapes  = (*workloadSessions)(nil)
	_ MakerAlerts   = (*workloadSessions)(nil)
	_ MakerRun      = (*workloadSessions)(nil)
)

// EffectiveRun is MakerRun's run: the workload's, as the driver applies it.
func (s *workloadSessions) EffectiveRun() *EffectiveRun { return s.work.oc.Run }

// HarnessConn is MakerRun's connection: the workload's admin connection, which its setup hooks
// are given.
func (s *workloadSessions) HarnessConn() *nats.Conn { return s.work.conn }

// heldRegistrationInterval is the registration interval HoldRegistrations gives a session, longer
// than any run, so its own registrations wait until the release.
const heldRegistrationInterval = 100 * 365 * 24 * time.Hour

var (
	_ MakerAcks   = (*workloadSessions)(nil)
	_ MakerFences = (*workloadSessions)(nil)
)

// Acks is MakerAcks' read of the acknowledgement tap that the run's counters observer holds.
func (s *workloadSessions) Acks() (AckTapObservation, error) {
	a := attemptOf(s.work.oc.Run)
	if a == nil {
		return AckTapObservation{}, errors.New("the run has no counters observer, whose acknowledgement tap side B's makers read")
	}
	return a.observeAcks()
}

// SnapshotTaps is MakerFences' snapshot of the taps that the run's counters observer holds.
func (s *workloadSessions) SnapshotTaps(ctx context.Context) (TapsSnapshot, error) {
	a := attemptOf(s.work.oc.Run)
	if a == nil {
		return TapsSnapshot{}, errors.New("the run has no counters observer, whose taps a kill fence snapshots")
	}
	return a.snapshotTaps(ctx)
}

// KillFences is where the run's counters observer keeps its kill fences, nil in a run with none.
func (s *workloadSessions) KillFences() *KillFences {
	if a := attemptOf(s.work.oc.Run); a != nil {
		return &a.fences
	}
	return nil
}

// StreamState is MakerStream's read of the stream's info.
func (s *workloadSessions) StreamState(ctx context.Context) (StreamState, error) {
	info, err := s.work.legacy.StreamInfo(bus.Stream, nats.Context(ctx))
	if err != nil {
		return StreamState{}, fmt.Errorf("the stream %s's info: %w", bus.Stream, err)
	}
	return StreamState{StreamID: info.Config.Metadata[bus.StreamIDMetadataKey], FirstSeq: info.State.FirstSeq, LastSeq: info.State.LastSeq, At: time.Now().UTC()}, nil
}

// CensusFloor is MakerStream's read of the census durable's acknowledgement floor.
func (s *workloadSessions) CensusFloor(ctx context.Context) (uint64, error) {
	return censusFloor(ctx, s.work.js)
}

// censusFloor reads the census durable's acknowledgement floor, ack_floor.stream_seq, through js.
func censusFloor(ctx context.Context, js jetstream.JetStream) (uint64, error) {
	consumer, err := js.Consumer(ctx, bus.Stream, bus.CensusDurable)
	if err != nil {
		return 0, fmt.Errorf("the census durable %s: %w", bus.CensusDurable, err)
	}
	return consumer.CachedInfo().AckFloor.Stream, nil
}

// CensusPinTTL is MakerStream's read of the census durable's pin; a durable with none is an error.
func (s *workloadSessions) CensusPinTTL(ctx context.Context) (time.Duration, error) {
	consumer, err := s.work.js.Consumer(ctx, bus.Stream, bus.CensusDurable)
	if err != nil {
		return 0, fmt.Errorf("the census durable %s: %w", bus.CensusDurable, err)
	}
	pin := consumer.CachedInfo().Config.PinnedTTL
	if pin <= 0 {
		return 0, fmt.Errorf("the census durable %s has no pin", bus.CensusDurable)
	}
	return pin, nil
}

// makerEnvelope is the envelope of one message a side B maker or setup stores on subject, under a
// fresh id.
func makerEnvelope(subject string) listenerwire.Envelope {
	id := "envoyload-maker-" + uuid.NewString()
	return listenerwire.Envelope{EventID: id, TraceID: id, Source: "agent", SourceEventID: id, Topic: subject, DedupeKey: id,
		IssuedAt: time.Now().UnixMilli(), PayloadSummary: "a side B maker's message"}
}

// Publish is MakerStream's store of count envelopes on subject, each one as the workload's stream
// reader recorded it.
func (s *workloadSessions) Publish(ctx context.Context, subject string, count int) ([]StoredMessage, error) {
	out := make([]StoredMessage, 0, count)
	for range count {
		ack, err := s.work.js.Publish(ctx, subject, workloadRaw(makerEnvelope(subject)))
		if err != nil {
			return out, fmt.Errorf("publish to %s: %w", subject, err)
		}
		if err := s.work.tracker.DrainTo(ctx, ack.Sequence); err != nil {
			return out, err
		}
		stored := s.work.tracker.StoredAfter(ack.Sequence - 1)
		if len(stored) == 0 || stored[0].StreamSeq != ack.Sequence {
			return out, fmt.Errorf("the stream reader holds no message at %d, the sequence the publish to %s was stored at", ack.Sequence, subject)
		}
		out = append(out, stored[0])
	}
	return out, nil
}

// DeleteMessage is MakerStream's delete of the message at seq.
func (s *workloadSessions) DeleteMessage(ctx context.Context, seq uint64) (APIAnswer, error) {
	err := s.work.legacy.DeleteMsg(bus.Stream, seq, nats.Context(ctx))
	return apiAnswer("$JS.API.STREAM.MSG.DELETE."+bus.Stream, err), err
}

// Purge is MakerStream's purge of subject, through the API request itself, whose answer counts the
// messages it removed.
func (s *workloadSessions) Purge(ctx context.Context, subject string) (APIAnswer, uint64, error) {
	request := "$JS.API.STREAM.PURGE." + bus.Stream
	reply, err := s.work.conn.RequestWithContext(ctx, request, workloadRaw(map[string]string{"filter": subject}))
	if err != nil {
		return apiAnswer(request, err), 0, err
	}
	var answer struct {
		Purged uint64 `json:"purged"`
		Error  *struct {
			Description string `json:"description"`
		} `json:"error"`
	}
	if err := json.Unmarshal(reply.Data, &answer); err != nil {
		return apiAnswer(request, err), 0, fmt.Errorf("the purge of %s answered %q: %w", subject, reply.Data, err)
	}
	if answer.Error != nil {
		err := errors.New(answer.Error.Description)
		return apiAnswer(request, err), 0, err
	}
	return apiAnswer(request, nil), answer.Purged, nil
}

// SessionConsumer is MakerStream's read of the session's consumer.
func (s *workloadSessions) SessionConsumer(ctx context.Context, sessionID string) (ConsumerRead, error) {
	name, ok := bus.SessionConsumerName(sessionID)
	if !ok {
		return ConsumerRead{}, fmt.Errorf("session %s can have no consumer", sessionID)
	}
	info, err := s.work.legacy.ConsumerInfo(bus.Stream, name, nats.Context(ctx))
	if err != nil {
		return ConsumerRead{}, fmt.Errorf("session %s's consumer %s: %w", sessionID, name, err)
	}
	return ConsumerRead{Consumer: name, Delivered: info.Delivered.Stream, AckFloor: info.AckFloor.Stream, At: time.Now().UTC()}, nil
}

// DeleteSessionConsumer is MakerStream's delete of the session's consumer.
func (s *workloadSessions) DeleteSessionConsumer(ctx context.Context, sessionID string) (APIAnswer, error) {
	name, ok := bus.SessionConsumerName(sessionID)
	if !ok {
		return APIAnswer{}, fmt.Errorf("session %s can have no consumer", sessionID)
	}
	err := s.work.legacy.DeleteConsumer(bus.Stream, name, nats.Context(ctx))
	return apiAnswer("$JS.API.CONSUMER.DELETE."+bus.Stream+"."+name, err), err
}

// StoredFor is MakerStream's read of the stream reader's messages on the session's own agent
// subject.
func (s *workloadSessions) StoredFor(sessionID string) ([]StoredMessage, error) {
	return s.work.tracker.storedAfterMatching(0, func(subject string) bool { return onAgentSubject(subject, sessionID) }), nil
}

// apiAnswer is the answer to the API request on subject that ended with err.
func apiAnswer(subject string, err error) APIAnswer {
	answer := APIAnswer{At: time.Now().UTC(), Subject: subject}
	if err != nil {
		answer.Error = err.Error()
	}
	return answer
}

// HoldRegistrations is MakerSessions' hold of the session's own registrations: its registration
// interval is held past any run until the release puts the interval back. In a run whose counters
// observer keeps the run's holds (keepRegistrationHolds), the hold's start and its release are
// kept there, on the session driver's clock, with the listener the session registers with.
func (s *workloadSessions) HoldRegistrations(sessionID string) (func(), error) {
	sess, err := s.running(sessionID)
	if err != nil {
		return nil, err
	}
	sess.mu.Lock()
	interval := sess.interval
	sess.mu.Unlock()
	if err := s.SetRegistrationInterval(sessionID, heldRegistrationInterval); err != nil {
		return nil, err
	}
	released := registrationHoldsOf(s.work.oc.Run).begin(sessionID, sess.listener, s.now(), s.heldListener(sessionID))
	return func() {
		_ = s.SetRegistrationInterval(sessionID, interval)
		released(s.now())
	}, nil
}

// heldListener answers the listener generation the running session registers with now, the one
// that answered its last accepted registration, and the requests that reach it through the
// session's own client; false once the session no longer runs. The session driver hands out the
// session under its lock, and a session's listener and client never change (a move makes a new
// session), so the counters observer sends these from a goroutine of its own and reads no map the
// run's program starts write (loadWorkload.clients).
func (s *workloadSessions) heldListener(sessionID string) func() (string, listenerRequests, bool) {
	return func() (string, listenerRequests, bool) {
		sess, err := s.running(sessionID)
		if err != nil {
			return "", nil, false
		}
		return sess.listener, sessionClient{sess.client}, true
	}
}

// sessionClient is the listener requests of one listener generation's client: a running
// session's own (workloadSessions.heldListener), or the load workload's client of the generation
// (workloadSessions.ListenerRequest).
type sessionClient struct {
	client *listenerclient.Client
}

// ListenerRequest sends the request build makes, given the base URL of the client's listener and
// the run's API bearer, on the client's HTTP client, http.DefaultClient where it has none, and
// answers what the listener answered: when, its status, its Retry-After and its body, cut at
// refusalAnswerLimit bytes. instance is the listener the client already reaches.
func (c sessionClient) ListenerRequest(ctx context.Context, _ string, build func(listenerURL, bearer string) (*http.Request, error)) (RefusalAnswer, error) {
	r, err := build(c.client.URL, c.client.Token)
	if err != nil {
		return RefusalAnswer{}, err
	}
	response, err := cmp.Or(c.client.HTTP, http.DefaultClient).Do(r.WithContext(ctx))
	if err != nil {
		return RefusalAnswer{}, err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, refusalAnswerLimit))
	if err != nil {
		return RefusalAnswer{}, err
	}
	return RefusalAnswer{At: time.Now().UTC(), Status: response.StatusCode, RetryAfter: response.Header.Get("Retry-After"), Body: string(body)}, nil
}

// RegistrationHold is one hold of a session's own registrations (MakerSessions.HoldRegistrations)
// in a run of the counters observer: the session, the listener generation it registered with as
// the hold began, when the hold began, and when its release put the session's registrations back,
// nil while it holds.
type RegistrationHold struct {
	SessionID  string     `json:"session_id"`
	Listener   string     `json:"listener"`
	HeldAt     time.Time  `json:"held_at"`
	ReleasedAt *time.Time `json:"released_at"`
}

// heldSession is one hold as a run's book keeps it, with the session's listener now and the
// requests that reach it (workloadSessions.heldListener).
type heldSession struct {
	RegistrationHold
	listener func() (string, listenerRequests, bool)
}

// registrationHolds is one run's book of the holds of its sessions' registrations, in the order
// they began.
type registrationHolds struct {
	mu    sync.Mutex
	holds []*heldSession
}

// runRegistrationHolds is the book of each run whose counters observer keeps one, by the run as
// the driver applies it (EffectiveRun), from the observer's start to its stop.
var runRegistrationHolds sync.Map

// keepRegistrationHolds starts run's book, to which HoldRegistrations writes each hold of the
// run's sessions from then on, and answers it with the function that stops keeping it. A run whose
// book is already kept is refused.
func keepRegistrationHolds(run *EffectiveRun) (*registrationHolds, func(), error) {
	book := &registrationHolds{}
	if _, taken := runRegistrationHolds.LoadOrStore(run, book); taken {
		return nil, nil, errors.New("another observer of the run already keeps its registration holds")
	}
	return book, func() { runRegistrationHolds.CompareAndDelete(run, book) }, nil
}

// registrationHoldsOf is run's book, nil where no observer keeps one.
func registrationHoldsOf(run *EffectiveRun) *registrationHolds {
	book, _ := runRegistrationHolds.Load(run)
	held, _ := book.(*registrationHolds)
	return held
}

// begin keeps a hold of sessionID's registrations from at, the session registering with listener
// as it began, and answers the hold's release, which keeps the time of its first call; current
// answers the session's listener at each later read. A nil book keeps nothing.
func (b *registrationHolds) begin(sessionID, listener string, at time.Time, current func() (string, listenerRequests, bool)) func(time.Time) {
	if b == nil {
		return func(time.Time) {}
	}
	h := &heldSession{RegistrationHold: RegistrationHold{SessionID: sessionID, Listener: listener, HeldAt: at}, listener: current}
	b.mu.Lock()
	b.holds = append(b.holds, h)
	b.mu.Unlock()
	return func(releasedAt time.Time) {
		b.mu.Lock()
		defer b.mu.Unlock()
		if h.ReleasedAt == nil {
			h.ReleasedAt = new(releasedAt)
		}
	}
}

// held is each session under a hold now, once, in the order its first unreleased hold began.
func (b *registrationHolds) held() []heldSession {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []heldSession
	for _, h := range b.holds {
		if h.ReleasedAt == nil && !slices.ContainsFunc(out, func(o heldSession) bool { return o.SessionID == h.SessionID }) {
			out = append(out, *h)
		}
	}
	return out
}

// record is each hold, in the order they began.
func (b *registrationHolds) record() []RegistrationHold {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]RegistrationHold, len(b.holds))
	for i, h := range b.holds {
		out[i] = h.RegistrationHold
		if h.ReleasedAt != nil {
			out[i].ReleasedAt = new(*h.ReleasedAt)
		}
	}
	return out
}

// Register is MakerSessions' registration of the session now, its resume point set to resume
// first, and tried again as the workload tries a registration a contended listener refused.
func (s *workloadSessions) Register(ctx context.Context, sessionID string, resume ResumePoint) (RegistrationTranscript, error) {
	err := retryTransientListener(ctx, func() error {
		sess, err := s.running(sessionID)
		if err != nil {
			return err
		}
		sess.mu.Lock()
		sess.streamID, sess.written = resume.StreamID, resume.Seq
		sess.mu.Unlock()
		return s.register(ctx, sess)
	})
	answer, ok := s.lastRegistration(sessionID)
	if !ok && err == nil {
		err = fmt.Errorf("sessions: %s's registration left no answer", sessionID)
	}
	return answer, err
}

// StartResumed is MakerSessions' start of spec's session, its first registration carrying resume,
// kept in the workload's record of its sessions as StartSession keeps one.
func (s *workloadSessions) StartResumed(ctx context.Context, spec SessionSpec, resume ResumePoint) (RegistrationTranscript, error) {
	start := spec
	start.RegistrationInterval = keepAliveInterval(spec.RegistrationInterval)
	if err := retryTransientListener(ctx, func() error { return s.ListenerSessions.startResumed(ctx, start, resume) }); err != nil {
		answer, _ := s.lastRegistration(spec.ID)
		return answer, err
	}
	s.mu.Lock()
	s.specs[spec.ID] = spec
	if s.preparing {
		s.step.Started++
	}
	s.mu.Unlock()
	s.work.tracker.RecordSessionStart(time.Now().UTC())
	s.work.ledger.PutSession(SessionRecord{SessionID: spec.ID, Topics: spec.Topics, State: SessionLive, ValidRow: true})
	answer, ok := s.lastRegistration(spec.ID)
	if !ok {
		return answer, fmt.Errorf("sessions: %s's start left no registration answer", spec.ID)
	}
	return answer, nil
}

// lastRegistration is the session's last registration answer, and whether it has one.
func (s *workloadSessions) lastRegistration(sessionID string) (RegistrationTranscript, bool) {
	answers := s.Registrations()
	for i := len(answers) - 1; i >= 0; i-- {
		if answers[i].SessionID == sessionID {
			return answers[i], true
		}
	}
	return RegistrationTranscript{}, false
}

// startResumed starts spec's session as StartSession does, with resume as the resume point its
// client keeps from the start, so its first registration carries it.
func (s *ListenerSessions) startResumed(ctx context.Context, spec SessionSpec, resume ResumePoint) error {
	if _, ok := bus.SessionConsumerName(spec.ID); !ok {
		return fmt.Errorf("sessions: %q is no id a session's consumer can be named after", spec.ID)
	}
	s.mu.Lock()
	client := s.cfg.Listeners[spec.Listener]
	s.mu.Unlock()
	if client == nil {
		return fmt.Errorf("sessions: %s is assigned to %q, which is no listener of the run", spec.ID, spec.Listener)
	}
	if err := spec.Policy.Validate(); err != nil {
		return fmt.Errorf("sessions: %s: %w", spec.ID, err)
	}
	runCtx, cancel := context.WithCancel(s.base)
	epoch := spec.ID + "-" + strconv.FormatInt(s.now().UnixNano(), 36)
	sess := &listenerSession{
		id: spec.ID, listener: spec.Listener, client: client, epoch: epoch, instance: epoch,
		interval: cmp.Or(spec.RegistrationInterval, DefaultRegistrationInterval),
		cancel:   cancel, ended: runCtx.Done(), done: make(chan struct{}), wake: make(chan struct{}, 1),
		rng: profileRNG(s.cfg.Seed, "answers/"+spec.ID), policy: spec.Policy, topics: slices.Clone(spec.Topics),
		streamID: resume.StreamID, written: resume.Seq,
	}
	sess.plugin, sess.pluginVersion = spec.Plugin, spec.PluginVersion
	s.mu.Lock()
	switch {
	case s.closed:
		s.mu.Unlock()
		cancel()
		return errors.New("sessions: the driver is closed")
	case s.sessions[spec.ID] != nil || s.starting[spec.ID]:
		s.mu.Unlock()
		cancel()
		return fmt.Errorf("sessions: %s is already running", spec.ID)
	}
	s.starting[spec.ID] = true
	s.mu.Unlock()
	err := s.open(ctx, sess)
	s.mu.Lock()
	delete(s.starting, spec.ID)
	if err == nil && s.closed {
		err = errors.New("sessions: the driver closed while the session started")
	}
	if err == nil {
		s.sessions[spec.ID] = sess
	}
	s.mu.Unlock()
	if err != nil {
		cancel()
		if sess.conn != nil {
			sess.conn.Close()
		}
		return err
	}
	go s.registerEvery(runCtx, sess)
	return nil
}

// ScrapeListener is MakerScrapes' read of the generation's /metrics through its listener client;
// an answer other than 2xx is a scrape with its status and no body.
func (s *workloadSessions) ScrapeListener(ctx context.Context, replica ReplicaProcess) (ListenerScrape, error) {
	client := s.work.clients[replica.InstanceID]
	if client == nil {
		return ListenerScrape{}, fmt.Errorf("listener %s has no client", replica.InstanceID)
	}
	body, err := client.Metrics(ctx)
	scrape := ListenerScrape{Instance: replica.InstanceID, At: time.Now().UTC(), Status: http.StatusOK}
	var refusal *listenerclient.Refusal
	switch {
	case errors.As(err, &refusal):
		scrape.Status = refusal.Status
		return scrape, nil
	case err != nil:
		return ListenerScrape{}, err
	}
	scrape.Body = string(body)
	return scrape, nil
}

// AlertFor is MakerAlerts' read of alert's for in the rules the run's evaluator renders, the rules
// file at the harness commit with the run's overrides.
func (s *workloadSessions) AlertFor(alert string) (time.Duration, error) {
	if s.work.evaluator == nil {
		return 0, errors.New("the run prepared no evaluator")
	}
	var rendered struct {
		Groups []alertrules.Group `yaml:"groups"`
	}
	if err := yaml.Unmarshal(s.work.evaluator.engine.rendered, &rendered); err != nil {
		return 0, fmt.Errorf("the evaluator's rules: %w", err)
	}
	for _, group := range rendered.Groups {
		for _, rule := range group.Rules {
			if rule.Alert != alert {
				continue
			}
			if rule.For == "" {
				return 0, nil
			}
			d, err := time.ParseDuration(rule.For)
			if err != nil {
				return 0, fmt.Errorf("rule %s's for %q: %w", alert, rule.For, err)
			}
			return d, nil
		}
	}
	return 0, fmt.Errorf("the evaluator evaluates no rule %s", alert)
}

// AlertFiredAt is MakerAlerts' read of when alert's rule first fired at or after since, by the
// transitions the evaluator's reads saw: the evaluation that made it firing, or the read that first
// saw it firing where Prometheus gave no evaluation time.
func (s *workloadSessions) AlertFiredAt(_ context.Context, alert string, since time.Time) (*time.Time, error) {
	if s.work.evaluator == nil {
		return nil, errors.New("the run prepared no evaluator")
	}
	for _, rule := range s.work.evaluator.engine.Record().Rules {
		if rule.Alert != alert {
			continue
		}
		for _, t := range rule.Transitions {
			at := t.ReadAt
			if t.At != nil {
				at = *t.At
			}
			if t.State == "firing" && !at.Before(since) {
				return new(at), nil
			}
		}
		return nil, nil
	}
	return nil, fmt.Errorf("the evaluator has no rule %s", alert)
}
