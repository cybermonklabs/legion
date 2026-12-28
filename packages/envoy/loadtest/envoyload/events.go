package envoyload

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/harnessdrop"
)

// ScheduledEvent is an offset from the start of the steady workload.
type ScheduledEvent struct {
	Name   string         `json:"name"`
	Phase  string         `json:"phase"`
	At     time.Duration  `json:"-"`
	Params map[string]any `json:"params"`
}

type EventEvidence struct {
	Kind   string    `json:"kind"`
	At     time.Time `json:"at"`
	Detail string    `json:"detail"`
	Object *string   `json:"object"`
}

// EventRecord writes the common schema fields and the maker's specific fields
// at the same level. Extensions do not need to modify the Side A record type.
type EventRecord struct {
	Name         string          `json:"-"`
	Phase        *string         `json:"phase"`
	AtS          *float64        `json:"at_s"`
	StartedAt    time.Time       `json:"started_at"`
	EndedAt      *time.Time      `json:"ended_at"`
	Params       map[string]any  `json:"params"`
	Outcome      string          `json:"outcome"`
	NotRunRoute  *string         `json:"not_run_route"`
	Error        *string         `json:"error"`
	Evidence     []EventEvidence `json:"evidence"`
	Fields       map[string]any  `json:"-"`
	Observations []SessionTiming `json:"-"`
	complete     func(ctx context.Context, record *EventRecord, frames []FrameTranscript) error
}

func (r EventRecord) MarshalJSON() ([]byte, error) {
	type common EventRecord
	data, err := json.Marshal(common(r))
	if err != nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return nil, err
	}
	for key, value := range r.Fields {
		if _, exists := fields[key]; exists {
			return nil, fmt.Errorf("event field %q overwrites common evidence", key)
		}
		encoded, err := json.Marshal(value)
		if err != nil {
			return nil, err
		}
		fields[key] = encoded
	}
	return json.Marshal(fields)
}

// SessionTiming is one session's recovery observation: from OriginAt until ObservedAt, when the
// session received the message StreamSeq, which the event had stored for it (StoredAt) while the
// session could receive nothing. A missing origin, answer or delivery is null, never a zero
// duration. StreamSeq is null for a session that does not read its messages at once, for which no
// message waits. RegisteredAt is a reconnected session's first accepted registration, null for a
// replica's kill. ListenerInstance is the harness's assignment, not a process identity inferred
// from a frame's reply subject.
type SessionTiming struct {
	SessionID        string     `json:"session_id"`
	ListenerInstance string     `json:"listener_instance"`
	EventStartedAt   time.Time  `json:"event_started_at"`
	Phase            *string    `json:"phase"`
	Step             *int       `json:"step"`
	OriginAt         *time.Time `json:"origin_at"`
	RegisteredAt     *time.Time `json:"registered_at"`
	ObservedAt       *time.Time `json:"observed_at"`
	ThroughAt        time.Time  `json:"observed_through_at"`
	MS               *float64   `json:"ms"`
	StreamSeq        *uint64    `json:"stream_seq"`
	StoredAt         *time.Time `json:"stored_at"`
}

func timingSamples(observations []SessionTiming) (int, []float64) {
	missing, samples := 0, make([]float64, 0, len(observations))
	for _, observation := range observations {
		if observation.MS == nil {
			missing++
		} else {
			samples = append(samples, *observation.MS)
		}
	}
	return missing, samples
}

func waitingSamples(observations []SessionTiming) (waiting, missing int, samples []float64) {
	for _, observation := range observations {
		switch {
		case observation.StreamSeq == nil:
		case observation.MS == nil:
			waiting, missing = waiting+1, missing+1
		default:
			waiting, samples = waiting+1, append(samples, *observation.MS)
		}
	}
	return waiting, missing, samples
}

func messageWaits(observations []SessionTiming, stored []MovedMessage) {
	bySession := make(map[string]StoredMessage, len(stored))
	for _, message := range stored {
		bySession[message.SessionID] = message.Stored
	}
	for i := range observations {
		if message, waits := bySession[observations[i].SessionID]; waits {
			observations[i].StreamSeq, observations[i].StoredAt = new(message.StreamSeq), new(message.StoredAt)
		}
	}
}

func timeWaiting(observations []SessionTiming, frames []FrameTranscript, through time.Time) {
	bySession := make(map[string]*SessionTiming, len(observations))
	for i := range observations {
		observation := &observations[i]
		observation.ThroughAt, observation.ObservedAt, observation.MS = through, nil, nil
		if observation.OriginAt != nil && observation.StreamSeq != nil {
			bySession[observation.SessionID] = observation
		}
	}
	for i := range frames {
		frame := &frames[i]
		observation := bySession[frame.SessionID]
		if observation == nil || frame.StreamSeq != *observation.StreamSeq || frame.ReceivedAt.Before(*observation.OriginAt) || frame.ReceivedAt.After(through) {
			continue
		}
		if observation.ObservedAt == nil || frame.ReceivedAt.Before(*observation.ObservedAt) {
			observation.ObservedAt = new(frame.ReceivedAt)
			observation.MS = new(float64(frame.ReceivedAt.Sub(*observation.OriginAt)) / float64(time.Millisecond))
		}
	}
}

func completeKillTimings(record *EventRecord, frames []FrameTranscript, through time.Time) {
	if record.Name != "kill_delivering_replica" {
		return
	}
	timeWaiting(record.Observations, frames, through)
	waiting, missing, samples := waitingSamples(record.Observations)
	record.Fields["messages_waiting"], record.Fields["next_delivery"], record.Fields["no_delivery"] = waiting, latencySummary(samples), missing
	record.Fields["timing_observed_through_at"] = through
}

func completeRevocations(record *EventRecord, frames []FrameTranscript, pathOf func(uint64) string) {
	sessions, _ := record.Fields["sessions"].([]R3RevokedSession)
	if record.Name != "revoke_credential" || len(sessions) == 0 {
		return
	}
	bySession := make(map[string]*R3LastMessages, len(sessions))
	for i := range sessions {
		sessions[i].LastMessageByPath = R3LastMessages{}
		bySession[sessions[i].SessionID] = &sessions[i].LastMessageByPath
	}
	for _, frame := range frames {
		last := bySession[frame.SessionID]
		if last == nil {
			continue
		}
		at := map[string]**time.Time{pathDirect: &last.Direct, pathRole: &last.Role, pathTopic: &last.Topic}[pathOf(frame.StreamSeq)]
		if at != nil && (*at == nil || frame.ReceivedAt.After(**at)) {
			*at = new(frame.ReceivedAt)
		}
	}
	var sent []PathMessage
	_ = evidenceList(record.Evidence).read("sent_on_paths", &sent)
	missed := firstMissed(sent, frames)
	for i := range sessions {
		sessions[i].FirstMissedByPath = missed[sessions[i].SessionID]
	}
}

const pathDirect, pathRole, pathTopic = "direct", "role", "topic"

var sessionPathNames = []string{pathDirect, pathRole, pathTopic}

func (m *R3LastMessages) on(path string) **time.Time {
	return map[string]**time.Time{pathDirect: &m.Direct, pathRole: &m.Role, pathTopic: &m.Topic}[path]
}

// PathMessage is one message that an event sent a session on one of its paths, as the stream
// stored it.
type PathMessage struct {
	SessionID string
	Path      string
	Stored    StoredMessage
}

func firstMissed(sent []PathMessage, frames []FrameTranscript) map[string]R3LastMessages {
	received := receivedKeys(frames)
	missed := map[string]R3LastMessages{}
	for _, message := range slices.SortedFunc(slices.Values(sent), func(a, b PathMessage) int { return cmp.Compare(a.Stored.StreamSeq, b.Stored.StreamSeq) }) {
		session := missed[message.SessionID]
		at := session.on(message.Path)
		switch {
		case at == nil:
			continue
		case received[faultDeliveryKey{message.SessionID, message.Stored.StreamSeq}]:
			*at = nil
		case *at == nil:
			*at = new(message.Stored.StoredAt)
		}
		missed[message.SessionID] = session
	}
	return missed
}

func receivedKeys(frames []FrameTranscript) map[faultDeliveryKey]bool {
	received := make(map[faultDeliveryKey]bool, len(frames))
	for i := range frames {
		received[faultDeliveryKey{frames[i].SessionID, frames[i].StreamSeq}] = true
	}
	return received
}

// OwnMessages is how the messages that an event stored for sessions fared: how many there are, how
// many their session received, and the time from the storage to the first receipt of each of those.
// A phase's storage_to_receipt holds none of them.
type OwnMessages struct {
	Stored           int            `json:"stored"`
	Received         int            `json:"received"`
	StorageToReceipt LatencySummary `json:"storage_to_receipt"`
}

var ownMessageKinds = []string{"messages_stored", "messages_waiting", "post_move_stored", "stored_after_old_process_ended", "sent_on_paths"}

func ownMessages(evidence []EventEvidence, frames []FrameTranscript) (*OwnMessages, error) {
	stored := map[faultDeliveryKey]time.Time{}
	held := false
	for _, entry := range evidence {
		if !slices.Contains(ownMessageKinds, entry.Kind) {
			continue
		}
		held = true
		var messages []MovedMessage
		if err := json.Unmarshal([]byte(entry.Detail), &messages); err != nil {
			return nil, fmt.Errorf("unreadable %s evidence: %w", entry.Kind, err)
		}
		for _, message := range messages {
			stored[faultDeliveryKey{message.SessionID, message.Stored.StreamSeq}] = message.Stored.StoredAt
		}
	}
	if !held {
		return nil, nil
	}
	first := map[faultDeliveryKey]time.Time{}
	for i := range frames {
		key := faultDeliveryKey{frames[i].SessionID, frames[i].StreamSeq}
		if _, own := stored[key]; !own {
			continue
		}
		if at, seen := first[key]; !seen || frames[i].ReceivedAt.Before(at) {
			first[key] = frames[i].ReceivedAt
		}
	}
	samples := make([]float64, 0, len(first))
	for key, at := range first {
		samples = append(samples, float64(at.Sub(stored[key]))/float64(time.Millisecond))
	}
	return &OwnMessages{Stored: len(stored), Received: len(first), StorageToReceipt: latencySummary(samples)}, nil
}

func completeOwnMessages(record *EventRecord, frames []FrameTranscript) error {
	own, err := ownMessages(record.Evidence, frames)
	if err != nil || own == nil {
		return err
	}
	if record.Fields == nil {
		record.Fields = map[string]any{}
	}
	record.Fields["own_messages"] = own
	return nil
}

type EventMaker func(context.Context, *EventContext, ScheduledEvent) (EventRecord, error)
type PreKillHook func(context.Context, *EventContext, ReplicaProcess) error
type PreSIGTERMHook func(context.Context, *EventContext, ReplicaProcess) error

// EventBracketHook runs around an event's maker (RunEvent). run runs the maker, and the hooks
// inside this one, and answers the maker's record and error; it runs them once, and a second call
// runs nothing and answers an error. A hook takes its readings before run and after it returns,
// adds them to the record run answered (EventContext.AddEvidence), and returns that record with
// run's error. A hook that returns without calling run fails the event, as does one that returns
// a record other than the one run answered; an error of the hook's own is joined to the maker's.
type EventBracketHook func(ctx context.Context, e *EventContext, event ScheduledEvent, run func(context.Context) (EventRecord, error)) (EventRecord, error)

// An EventWait is one bounded wait an event's maker can make on its longest path: the most it
// waits for event in run. A step's events run one after another, so each wait of an event pushes
// back the events after it and the step's end, and a run's deadline holds every wait its scheduled
// events and planted faults declare (eventWaitTime). Their sum is also the longest an event can
// explain load errors (EventContext.away). A kind declares each wait bounded
// by the settle bound, the drive bound, an event parameter or a fixed bound of its own, as often
// as its longest path makes it. It declares no single request's own timeout or retries (an HTTP
// call, a NATS connect or flush, a JetStream request): a path makes those once per session,
// message, server or request, so their sum bounds nothing a run waits for when its requests are
// answered. Nor does it declare a wait bounded only by the step's context, such as a process's
// exit, a node control call or a stream drain.
type EventWait func(event ScheduledEvent, run EventRun) time.Duration

// An EventRun is what a run file gives that bounds an event's waits.
type EventRun struct {
	// Settle is the run's settle bound (EventContext.bound).
	Settle time.Duration
	// Listeners is how many listener machines the run has; each runs at most one live process.
	Listeners int
}

// SettleWait is a wait bounded by the run's settle bound.
func SettleWait(_ ScheduledEvent, run EventRun) time.Duration { return run.Settle }

// DriveWait is a drive's wait, bounded by the settle bound and at least driveMinBound
// (driveBound).
func DriveWait(_ ScheduledEvent, run EventRun) time.Duration {
	return max(run.Settle, driveMinBound)
}

// FixedWait is a wait bounded by d whatever the run's settle bound.
func FixedWait(d time.Duration) EventWait {
	return func(ScheduledEvent, EventRun) time.Duration { return d }
}

// ParamWait is a wait for the duration the scheduled event's parameter name gives, 0 where it
// gives none a run file can hold.
func ParamWait(name string) EventWait {
	return func(event ScheduledEvent, _ EventRun) time.Duration {
		d, err := time.ParseDuration(eventString(event.Params, name))
		if err != nil || d < 0 {
			return 0
		}
		return d
	}
}

// EachSession is wait once for each session the event's sessions parameter names, 1 where it
// names none; an invalid count is the event's own refusal and adds nothing.
func EachSession(wait EventWait) EventWait {
	return func(event ScheduledEvent, run EventRun) time.Duration {
		n, err := eventCount(event.Params, "sessions", 1)
		if err != nil {
			return 0
		}
		return time.Duration(n) * wait(event, run)
	}
}

// EachListener is wait once for each listener machine of the run.
func EachListener(wait EventWait) EventWait {
	return func(event ScheduledEvent, run EventRun) time.Duration {
		return time.Duration(run.Listeners) * wait(event, run)
	}
}

var eventMakers = struct {
	sync.RWMutex
	makers     map[string]EventMaker
	kinds      map[string]string
	waits      map[string][]EventWait
	preKill    []PreKillHook
	preSIGTERM []PreSIGTERMHook
	bracket    []EventBracketHook
}{makers: make(map[string]EventMaker), kinds: make(map[string]string), waits: make(map[string][]EventWait)}

// RegisterEventMaker registers maker as the maker of event name, of kind event, fault or drive,
// with the bounded waits it can make on its longest path. A maker that waits for nothing declares
// an empty list; one that declares none (nil) is refused, since no run's deadline could hold it.
func RegisterEventMaker(name, kind string, waits []EventWait, maker EventMaker) {
	eventMakers.Lock()
	defer eventMakers.Unlock()
	if name == "" || kind == "" || maker == nil || eventMakers.makers[name] != nil {
		panic("event maker: empty or duplicate registration: " + name)
	}
	if waits == nil {
		panic("event maker: " + name + " declares no bounded waits")
	}
	eventMakers.makers[name], eventMakers.kinds[name], eventMakers.waits[name] = maker, kind, slices.Clone(waits)
}

func LookupEventMaker(name string) (EventMaker, bool) {
	eventMakers.RLock()
	defer eventMakers.RUnlock()
	maker, ok := eventMakers.makers[name]
	return maker, ok
}

func RegisteredEventMakers() map[string]string {
	eventMakers.RLock()
	defer eventMakers.RUnlock()
	return maps.Clone(eventMakers.kinds)
}

func eventWaitTime(event ScheduledEvent, run EventRun) time.Duration {
	eventMakers.RLock()
	defer eventMakers.RUnlock()
	var total time.Duration
	for _, wait := range eventMakers.waits[event.Name] {
		total += wait(event, run)
	}
	return total
}

func RegisterPreKillHook(hook PreKillHook) {
	if hook == nil {
		panic("pre-kill hook is nil")
	}
	eventMakers.Lock()
	defer eventMakers.Unlock()
	eventMakers.preKill = append(eventMakers.preKill, hook)
}

func RegisterPreSIGTERMHook(hook PreSIGTERMHook) {
	if hook == nil {
		panic("pre-SIGTERM hook is nil")
	}
	eventMakers.Lock()
	defer eventMakers.Unlock()
	eventMakers.preSIGTERM = append(eventMakers.preSIGTERM, hook)
}

// RegisterEventBracketHook adds a hook that runs around every event's maker, in every run, after
// the hooks registered before it and around the context's own (EventContext.BracketHooks). It
// panics on a nil hook, as a registration at init does.
func RegisterEventBracketHook(hook EventBracketHook) {
	if hook == nil {
		panic("event bracket hook is nil")
	}
	eventMakers.Lock()
	defer eventMakers.Unlock()
	eventMakers.bracket = append(eventMakers.bracket, hook)
}

// ReplicaProcess identifies one generation; generations of a machine must not
// share an address or inbox prefix. A killed generation is never restarted.
type ReplicaProcess struct {
	MachineID   string `json:"machine_id"`
	InstanceID  string `json:"instance_id"`
	Address     string `json:"address"`
	InboxPrefix string `json:"inbox_prefix"`
}

type ReplicaWaitResult struct {
	InstanceID string `json:"instance_id"`
	ExitCode   int    `json:"exit_code"`
	Signal     string `json:"signal"`
	StdoutEOF  bool   `json:"stdout_eof"`
	StderrEOF  bool   `json:"stderr_eof"`
}

// StartReplacement starts alongside old. WaitReady must observe GET /v1.
// AssignedSessions is sampled before terminating the generation. SampleProcesses takes the run's
// process samples, a replica's last ones where its signal follows: a signal itself waits for none.
type ReplicaController interface {
	StartReplacement(context.Context, ReplicaProcess, string) (ReplicaProcess, error)
	WaitReady(context.Context, ReplicaProcess) error
	SampleProcesses(context.Context) error
	SIGKILL(context.Context, ReplicaProcess) error
	SIGTERM(context.Context, ReplicaProcess) error
	Wait(context.Context, ReplicaProcess) (ReplicaWaitResult, error)
	AssignedSessions(context.Context, ReplicaProcess) ([]string, error)
}

// ServerID is the id that the server's process answers with now, an error where none answers. Each
// process of a server has an id of its own. MoveStreamLeader has a server lead the notification
// stream, waits until it leads and each replica of the stream is current, and answers which server
// led before.
type NATSClusterController interface {
	MoveStreamLeader(ctx context.Context, server string) (before string, err error)
	StreamLeadership(context.Context) (StreamLeadership, error)
	KillServer(context.Context, string) error
	RestartServer(context.Context, string) error
	WaitServer(context.Context, string) error
	WaitStreamAccepts(context.Context) (StreamAcceptance, error)
	ServerID(context.Context, string) (string, error)
}

// StreamLeadership names the servers that lead the notification stream and the cluster's meta group.
type StreamLeadership struct {
	Stream string
	Meta   string
}

// StreamAcceptance is the first publish of a wait that the stream acknowledged: when it was sent
// and when its acknowledgement came.
type StreamAcceptance struct {
	SentAt     time.Time
	AcceptedAt time.Time
}

// MovedMessage joins a stream observation to its intended recipient, without
// trusting a send's answer as proof of storage.
type MovedMessage struct {
	SessionID string
	Stored    StoredMessage
}

// EventContext belongs to one serial lane of events, which runs beside the step's load. Transports
// and independent stream observations are injected; makers never require a concrete Sessions
// driver. A maker holds the sessions it changes (hold), takes no message for its own but by a mark
// it made, and says when it takes a service away (away), since load is sent all through it.
// BracketHooks run around each maker inside the registered bracket hooks, the first outermost.
// Probe is the run's probe (ProbeControl), nil where the run names none.
type EventContext struct {
	Sessions          Sessions
	SessionSpecs      []SessionSpec
	Replicas          []ReplicaProcess
	ReplicaController ReplicaController
	NATSController    NATSClusterController
	ObserverServer    string
	SettleBound       time.Duration
	Now               func() time.Time
	Sleep             func(context.Context, time.Duration) error
	PreKillHooks      []PreKillHook
	PreSIGTERMHooks   []PreSIGTERMHook
	BracketHooks      []EventBracketHook
	// StoreMessages sends count messages in turn to the sessions ids, through the listeners via, and
	// answers each one's stored copy.
	StoreMessages func(ctx context.Context, via, ids []string, count int) ([]MovedMessage, error)
	// StoreForEach sends each of the sessions ids one message through the listeners via and answers
	// the stored copies. Where then is given, the sends start all at once, and then runs for a
	// session as soon as its own message is stored.
	StoreForEach func(ctx context.Context, via, ids []string, then func(ctx context.Context, i int) error) ([]MovedMessage, error)
	// OpenPaths prepares a running session's three paths (SessionPaths).
	OpenPaths        func(ctx context.Context, id string) (SessionPaths, error)
	RevokeCredential func(context.Context, string) ([]EventEvidence, error)
	// Admits answers which NATS servers let a session's own credential connect now.
	Admits           func(ctx context.Context, id string) ([]string, error)
	SendNoJSRequests func(context.Context, float64) (NoJSRequests, error)
	Faults           *FaultContext
	Probe            ProbeControl
	retired          map[string]bool
	nextSession      int
	load             eventLoad
	slowInterval     time.Duration
	leaderSettle     time.Duration
	revokedWatch     time.Duration
}

// SessionPaths sends one running session messages on each path by which a message reaches a
// session: direct, role and topic. Stored answers every message sent so far as the stream stored
// it. Close leaves the role path's role out of those that the run's next step looks for: the
// session keeps its claim, since the listener takes no hand-back from a revoked one.
type SessionPaths interface {
	Send(ctx context.Context, path string) error
	Stored(ctx context.Context) ([]PathMessage, error)
	Close()
}

func (e *EventContext) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return timeOfDay()
}

func timeOfDay() time.Time { return time.Now().Round(0) }

func (e *EventContext) sleep(ctx context.Context, d time.Duration) error {
	if e.Sleep == nil {
		return sleepContext(ctx, d)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if d <= 0 {
		return nil
	}
	return e.Sleep(ctx, d)
}
func (e *EventContext) bound() time.Duration {
	if e.SettleBound > 0 {
		return e.SettleBound
	}
	return 30 * time.Second
}
func (e *EventContext) evidence(r *EventRecord, kind string, value any) {
	r.Evidence = append(r.Evidence, newEvidence(e.now(), kind, value))
}

// AddEvidence adds value, as JSON, to r's evidence under kind, at the context's time: a bracket
// hook adds its readings to the record run answered it. A value JSON cannot encode is recorded as
// its encoding error. A reading taken before run keeps its own time when the hook adds it to a
// record of its own and appends that record's evidence to the one run answered.
func (e *EventContext) AddEvidence(r *EventRecord, kind string, value any) {
	e.evidence(r, kind, value)
}

func newEvidence(at time.Time, kind string, value any) EventEvidence {
	data, err := json.Marshal(value)
	if err != nil {
		data = []byte(err.Error())
	}
	return EventEvidence{Kind: kind, At: at, Detail: string(data)}
}

func beginEvent(e *EventContext, event ScheduledEvent) EventRecord {
	r := EventRecord{Name: event.Name, AtS: new(event.At.Seconds()), StartedAt: e.now(), Params: event.Params, Outcome: "made", Evidence: []EventEvidence{}, Fields: map[string]any{}}
	if event.Phase != "" {
		r.Phase = new(event.Phase)
	}
	if r.Params == nil {
		r.Params = map[string]any{}
	}
	if event.Name == "run_end_stop" {
		r.Fields["listeners"] = []map[string]any{}
	}
	return r
}
func finishEvent(e *EventContext, record EventRecord, err error) (EventRecord, error) {
	record.EndedAt = new(e.now())
	markFailed(&record, err)
	return record, err
}

func markFailed(record *EventRecord, err error) {
	if err == nil {
		return
	}
	record.Error = new(err.Error())
	if record.Outcome == "made" {
		record.Outcome = "failed"
	}
}

// RunEvent runs event's maker (runMaker) inside each bracket hook: the registered ones in
// registration order (RegisterEventBracketHook), then the context's, the first outermost. With no
// hook it calls the maker alone. It always retains a failed maker's partial outside evidence.
func RunEvent(ctx context.Context, e *EventContext, event ScheduledEvent) (EventRecord, error) {
	eventMakers.RLock()
	hooks := slices.Concat(eventMakers.bracket, e.BracketHooks)
	eventMakers.RUnlock()
	run := func(ctx context.Context) (EventRecord, error) { return runMaker(ctx, e, event) }
	for _, hook := range slices.Backward(hooks) {
		run = e.bracketed(event, hook, run)
	}
	return run(ctx)
}

func runMaker(ctx context.Context, e *EventContext, event ScheduledEvent) (EventRecord, error) {
	maker, ok := LookupEventMaker(event.Name)
	if !ok {
		return finishEvent(e, beginEvent(e, event), fmt.Errorf("no maker for %q", event.Name))
	}
	return maker(ctx, e, event)
}

func (e *EventContext) bracketed(event ScheduledEvent, hook EventBracketHook, inner func(context.Context) (EventRecord, error)) func(context.Context) (EventRecord, error) {
	return func(ctx context.Context) (EventRecord, error) {
		var (
			mu      sync.Mutex
			ran     bool
			made    EventRecord
			madeErr error
			again   error
		)
		run := func(ctx context.Context) (EventRecord, error) {
			mu.Lock()
			defer mu.Unlock()
			if ran {
				again = fmt.Errorf("event %s: a bracket hook called run again or after it returned; the maker runs once", event.Name)
				return made, again
			}
			ran = true
			made, madeErr = inner(workContext{ctx})
			return made, madeErr
		}
		record, err := hook(withRunDeadline(ctx), e, event, run)
		mu.Lock()
		called, repeated := ran, again
		ran = true
		mu.Unlock()
		if !called {
			never := beginEvent(e, event)
			never.Evidence = append(never.Evidence, record.Evidence...)
			return finishEvent(e, never, errors.Join(fmt.Errorf("event %s: a bracket hook returned without calling run, so the maker never ran", event.Name), err))
		}
		result := madeErr
		if err != nil {
			if errors.Is(err, madeErr) {
				result = err
			} else {
				result = errors.Join(madeErr, err)
			}
		}
		if repeated != nil && !errors.Is(result, repeated) {
			result = errors.Join(result, repeated)
		}
		if !keptRecord(record, made) {
			record = made
			result = errors.Join(result, fmt.Errorf("event %s: a bracket hook returned a record other than its maker's", event.Name))
		}
		markFailed(&record, result)
		return record, result
	}
}

func keptRecord(got, want EventRecord) bool {
	return got.Name == want.Name && got.StartedAt.Equal(want.StartedAt) && len(got.Evidence) >= len(want.Evidence) &&
		slices.Equal(got.Evidence[:len(want.Evidence)], want.Evidence)
}

func eventNumber(params map[string]any, key string, fallback float64) (float64, error) {
	value, ok := params[key]
	if !ok {
		return fallback, nil
	}
	n, err := strconv.ParseFloat(fmt.Sprint(value), 64)
	if err != nil || math.IsNaN(n) || math.IsInf(n, 0) {
		return 0, fmt.Errorf("event parameter %s is not a finite number", key)
	}
	return n, nil
}
func eventCount(params map[string]any, key string, fallback int) (int, error) {
	n, err := eventNumber(params, key, float64(fallback))
	if err != nil {
		return 0, err
	}
	if n < 0 || n != math.Trunc(n) || n >= math.MaxInt {
		return 0, fmt.Errorf("event parameter %s is not a count", key)
	}
	return int(n), nil
}
func eventString(params map[string]any, key string) string {
	value, _ := params[key].(string)
	return value
}
func (e *EventContext) liveReplicas() []ReplicaProcess {
	e.load.mu.Lock()
	defer e.load.mu.Unlock()
	out := make([]ReplicaProcess, 0, len(e.Replicas))
	for _, replica := range e.Replicas {
		if !e.retired[replica.InstanceID] {
			out = append(out, replica)
		}
	}
	return out
}
func instancesOf(replicas []ReplicaProcess) []string {
	instances := make([]string, len(replicas))
	for i, replica := range replicas {
		instances[i] = replica.InstanceID
	}
	return instances
}
func (e *EventContext) retire(instance string) {
	e.load.mu.Lock()
	defer e.load.mu.Unlock()
	if e.retired == nil {
		e.retired = map[string]bool{}
	}
	e.retired[instance] = true
}
func (e *EventContext) addReplica(replica ReplicaProcess) {
	e.load.mu.Lock()
	defer e.load.mu.Unlock()
	e.Replicas = append(e.Replicas, replica)
}
func (e *EventContext) specIndex(id string) int {
	return slices.IndexFunc(e.SessionSpecs, func(s SessionSpec) bool { return s.ID == id })
}

// NoJSRequests is what a nojs_requests event sent: its requests from NOJS as harness-nojs, their
// rate, and how many advisories of them the audit connections received. EventContext's
// SendNoJSRequests sends JetStream API requests ($JS.API.INFO) from the account NOJS as
// harness-nojs, at the share it is given of the current step's calls.
type NoJSRequests struct {
	Requests   int
	Advisories int
	RatePerS   float64
	Evidence   []EventEvidence
}

type namedWaits struct {
	name  string
	waits []EventWait
}

var (
	sampleLockWait = FixedWait(defaultNodeLostAfter)
	authLockWait   = FixedWait(bus.RequestTimeout)
)

var sideAEvents = []namedWaits{
	{"register", []EventWait{}},
	{"clean_stop", []EventWait{}},
	{"new_delivery_epoch", []EventWait{}},
	{"reconnect", []EventWait{SettleWait}},
	{"reconnect_all", []EventWait{SettleWait, SettleWait}},
	{"slow_recipients", []EventWait{SettleWait, FixedWait(slowMessages * SlowRecipientInterval), SettleWait}},
	{"absent_recipients", []EventWait{SettleWait, FixedWait(absentWatch)}},
	{"kill_delivering_replica", []EventWait{sampleLockWait, FixedWait(defaultNodeLostAfter), SettleWait, SettleWait, SettleWait}},
	{"rolling_restart", []EventWait{
		sampleLockWait, FixedWait(defaultReadyTimeout), FixedWait(defaultReadyTimeout),
		sampleLockWait, FixedWait(defaultNodeLostAfter), SettleWait, SettleWait, SettleWait, SettleWait,
	}},
	{"kill_nats_server", []EventWait{
		FixedWait(leaderMoveBound), leaderOverrun, FixedWait(leaderSettle),
		sampleLockWait, ParamWait("down_for"), sampleLockWait, FixedWait(defaultReadyTimeout),
	}},
	{"revoke_credential", []EventWait{SettleWait, EachSession(FixedWait(revokeLead)), EachSession(authLockWait), EachSession(FixedWait(revokedWatch))}},
	{"nojs_requests", []EventWait{FixedWait(nojsAdvisoryWait)}},
	{"run_end_stop", []EventWait{EachListener(sampleLockWait), EachListener(FixedWait(defaultNodeLostAfter))}},
}

func eventsInsideFault(fault *ScheduledEvent, ramp time.Duration, events []ScheduledEvent) []string {
	if fault == nil || fault.Name != "expired_or_restored_stream" {
		return nil
	}
	var inside []string
	for _, event := range events {
		if event.At > ramp && event.At <= ramp+faultExpiryWait {
			inside = append(inside, fmt.Sprintf("%s at %s", event.Name, event.At))
		}
	}
	return inside
}

func init() {
	for _, event := range sideAEvents {
		maker := EventMaker(makeSideAEvent)
		if event.name == "nojs_requests" {
			maker = makeNoJSRequests
		}
		RegisterEventMaker(event.name, "event", event.waits, maker)
	}
}

func makeNoJSRequests(ctx context.Context, e *EventContext, event ScheduledEvent) (record EventRecord, err error) {
	record = beginEvent(e, event)
	defer func() { record, err = finishEvent(e, record, err) }()
	record.Fields["requests"], record.Fields["rate_per_s"] = 0, 0.0
	if _, ok := event.Params["share"]; !ok {
		return record, errors.New("nojs_requests names no share")
	}
	share, err := eventNumber(event.Params, "share", 0)
	if err != nil {
		return record, err
	}
	if share <= 0 || share > 1 {
		return record, errors.New("nojs_requests share is outside (0,1]")
	}
	record.Fields["share"] = share
	if e.SendNoJSRequests == nil {
		return record, errors.New("no NOJS requester: nojs_requests needs audit.nojs: true")
	}
	sent, err := e.SendNoJSRequests(ctx, share)
	record.Evidence = append(record.Evidence, sent.Evidence...)
	record.Fields["requests"], record.Fields["rate_per_s"] = sent.Requests, sent.RatePerS
	record.Fields["advisories"] = sent.Advisories
	switch {
	case err != nil:
	case sent.Requests == 0:
		err = errors.New("nojs_requests sent no request")
	case sent.Advisories < sent.Requests:
		err = fmt.Errorf("the audit connections received %d advisories of the %d requests from %s", sent.Advisories, sent.Requests, AccountNOJS)
	}
	return record, err
}

func makeSideAEvent(ctx context.Context, e *EventContext, event ScheduledEvent) (record EventRecord, err error) {
	record = beginEvent(e, event)
	defer func() { record, err = finishEvent(e, record, err) }()
	if e.Sessions == nil {
		return record, errors.New("event: no sessions driver")
	}
	own := map[string]bool{}
	switch event.Name {
	case "kill_delivering_replica", "rolling_restart":
		err = e.moveReplica(ctx, event, &record, own)
	case "reconnect_all":
		own = nil
		replicas := e.liveReplicas()
		if len(replicas) < 2 {
			return record, errors.New("reconnect_all needs two live replicas")
		}
		if len(e.SessionSpecs) == 0 {
			return record, errors.New("reconnect_all has no session to reconnect")
		}
		connections, ok := e.Sessions.(SessionConnections)
		if !ok {
			return record, errors.New("reconnect_all needs connection-only session moves")
		}
		held, holdErr := e.holdSpecs(ctx, e.SessionSpecs)
		if holdErr != nil {
			return record, holdErr
		}
		defer held.release()
		moved := make([]SessionSpec, len(e.SessionSpecs))
		for i, spec := range e.SessionSpecs {
			index := slices.IndexFunc(replicas, func(r ReplicaProcess) bool { return r.InstanceID == spec.Listener })
			if index < 0 {
				return record, fmt.Errorf("session %s has no live replica", spec.ID)
			}
			spec.Listener = replicas[(index+1)%len(replicas)].InstanceID
			moved[i] = spec
		}
		if e.StoreForEach == nil {
			return record, errors.New("reconnect_all needs an independent stream observer")
		}
		reconnectAt := record.StartedAt
		var stored []MovedMessage
		record.Fields["all_closed_at"] = nil
		defer func() {
			if record.Observations == nil {
				record.Observations = e.registrationTimings(moved, reconnectAt, e.now())
			}
			record.Fields["reconnect_at"] = reconnectAt
			record.Fields["most_registrations_in_flight"] = mostInFlight(e.Sessions.Registrations(), moved, reconnectAt)
			for i := range record.Observations {
				record.Observations[i].EventStartedAt, record.Observations[i].Phase = record.StartedAt, record.Phase
			}
			messageWaits(record.Observations, stored)
			timeWaiting(record.Observations, e.Sessions.Transcripts(), e.now())
			waiting, missing, samples := waitingSamples(record.Observations)
			record.Fields["sessions"], record.Fields["messages_waiting"] = len(moved), waiting
			record.Fields["not_current"], record.Fields["current_again"] = missing, latencySummary(samples)
			record.Fields["registered_again"] = registeredAgain(record.Observations, reconnectAt)
		}()
		if err = atOnce(ctx, len(moved), func(ctx context.Context, i int) error {
			return connections.DisconnectSession(ctx, moved[i].ID)
		}); err != nil {
			return record, err
		}
		record.Fields["all_closed_at"] = e.now()
		stored, err = e.StoreForEach(ctx, instancesOf(replicas), sessionIDs(prompt(moved)), nil)
		e.evidence(&record, "messages_waiting", nonNilSlice(stored))
		if err != nil {
			return record, err
		}
		reconnectAt = e.now()
		back := e.away(registeringAgain(moved))
		if err = e.moveAtOnce(ctx, connections, moved); err != nil {
			return record, err
		}
		for i, spec := range moved {
			e.setSpec(i, spec)
		}
		record.Observations, err = e.waitRegistrations(ctx, moved, reconnectAt)
		back()
		if err == nil {
			messageWaits(record.Observations, stored)
			err = e.waitWaiting(ctx, record.Observations, reconnectAt.Add(e.bound()))
		}
	case "register":
		var count int
		count, err = eventSessions(event)
		if err != nil {
			return record, err
		}
		replicas := e.liveReplicas()
		if len(replicas) == 0 {
			return record, errors.New("register needs a live replica")
		}
		for range count {
			var id string
			for {
				e.nextSession++
				id = fmt.Sprintf("load-event-%08d", e.nextSession)
				if e.specIndex(id) < 0 {
					break
				}
			}
			spec := SessionSpec{ID: id, Listener: replicas[(e.nextSession-1)%len(replicas)].InstanceID, Topics: []string{contracts.LegacyAgentSubject(id)}, Policy: AnswerPolicy{Settles: true}}
			if err = e.Sessions.StartSession(ctx, spec); err != nil {
				return record, err
			}
			e.setSpecs(append(e.SessionSpecs, spec))
			own[spec.ID] = true
			if missing, _ := timingSamples(e.registrationTimings([]SessionSpec{spec}, record.StartedAt, e.now())); missing > 0 {
				return record, fmt.Errorf("listener %s accepted no registration of the new session %s", spec.Listener, spec.ID)
			}
		}
		record.Fields["sessions"] = count
	case "slow_recipients", "absent_recipients":
		err = e.changeRecipients(ctx, event, &record, own)
	case "revoke_credential":
		err = e.revokeCredentials(ctx, event, &record, own)
	case "clean_stop", "new_delivery_epoch", "reconnect":
		var count int
		count, err = eventSessions(event)
		if err != nil {
			return record, err
		}
		if count > len(e.SessionSpecs) {
			return record, errors.New("event names more sessions than are running")
		}
		held, holdErr := e.holdSpecs(ctx, e.SessionSpecs[:count])
		if holdErr != nil {
			return record, holdErr
		}
		defer held.release()
		selected := slices.Clone(e.SessionSpecs[:count])
		for _, spec := range selected {
			own[spec.ID] = true
		}
		record.Fields["sessions"] = count
		if event.Name == "reconnect" {
			err = e.reconnect(ctx, selected)
			break
		}
		for _, spec := range selected {
			if err = e.stopSession(ctx, &record, spec, event.Name != "clean_stop"); err != nil {
				return record, err
			}
		}
		if event.Name == "clean_stop" {
			e.setSpecs(e.SessionSpecs[count:])
		}
	case "kill_nats_server":
		server := eventString(event.Params, "server")
		record.Fields["server"] = server
		record.Fields["killed_at"], record.Fields["restarted_at"] = nil, nil
		record.Fields["stream_accepts_again_ms"], record.Fields["server_serves_again_ms"] = nil, nil
		record.Fields["stream_leader_before"], record.Fields["stream_leader_at_kill"], record.Fields["stream_leader_after"] = nil, nil, nil
		record.Fields["led_meta_group"] = nil
		if server == "" || server == "observer_server" || server == e.ObserverServer {
			record.Outcome = "refused"
			return record, errors.New("cannot kill the observer server or an unnamed server")
		}
		if e.NATSController == nil {
			return record, errors.New("no NATS cluster controller")
		}
		down, parseErr := time.ParseDuration(eventString(event.Params, "down_for"))
		if parseErr != nil || down < 0 {
			return record, errors.New("down_for must be a nonnegative duration")
		}
		var before, after string
		if before, err = e.NATSController.ServerID(ctx, server); err != nil {
			return record, fmt.Errorf("%s does not answer before its kill: %w", server, err)
		}
		back := e.away(serviceAway)
		led, moveErr := e.NATSController.MoveStreamLeader(ctx, server)
		if led != "" {
			record.Fields["stream_leader_before"] = led
		}
		if moveErr != nil {
			return record, moveErr
		}
		if err = e.sleep(ctx, cmp.Or(e.leaderSettle, leaderSettle)); err != nil {
			return record, err
		}
		leads, leadErr := e.NATSController.StreamLeadership(ctx)
		if leadErr != nil {
			return record, leadErr
		}
		record.Fields["stream_leader_at_kill"], record.Fields["led_meta_group"] = leads.Stream, leads.Meta == server
		if leads.Stream != server {
			return record, fmt.Errorf("%q leads the notification stream at the kill, not %s, so its loss would stop nothing", leads.Stream, server)
		}
		if err = e.NATSController.KillServer(ctx, server); err != nil {
			return record, err
		}
		killed := e.now()
		record.Fields["killed_at"] = killed
		e.evidence(&record, "nats_kill", server)
		still, downErr := e.NATSController.ServerID(ctx, server)
		if downErr == nil {
			return record, fmt.Errorf("%s still answers as %s after its kill", server, still)
		}
		e.evidence(&record, "nats_down", map[string]string{"server": server, "server_id": before, "error": downErr.Error()})
		since := func(at time.Time) float64 { return float64(at.Sub(killed)) / float64(time.Millisecond) }
		var accepted StreamAcceptance
		var acceptErr error
		var probing sync.WaitGroup
		probeCtx, stopProbing := context.WithTimeout(ctx, down+leaderMoveBound)
		probing.Go(func() { accepted, acceptErr = e.NATSController.WaitStreamAccepts(probeCtx) })
		defer func() {
			stopProbing()
			probing.Wait()
		}()
		if err = e.sleep(ctx, down); err != nil {
			return record, err
		}
		if err = e.NATSController.RestartServer(ctx, server); err != nil {
			return record, err
		}
		record.Fields["restarted_at"] = e.now()
		e.evidence(&record, "nats_start", server)
		if err = e.NATSController.WaitServer(ctx, server); err != nil {
			return record, err
		}
		served := e.now()
		record.Fields["server_serves_again_ms"] = since(served)
		if after, err = e.NATSController.ServerID(ctx, server); err != nil {
			return record, fmt.Errorf("%s does not answer after its start: %w", server, err)
		}
		if after == before {
			return record, fmt.Errorf("%s answers after its start as %s, the process that the event was to kill", server, before)
		}
		e.evidence(&record, "nats_back", map[string]any{"server": server, "server_id": after, "served_at": served})
		if probing.Wait(); acceptErr != nil {
			return record, acceptErr
		}
		if leads, leadErr = e.NATSController.StreamLeadership(ctx); leadErr != nil {
			return record, leadErr
		}
		record.Fields["stream_leader_after"] = leads.Stream
		back()
		record.Fields["stream_accepts_again_ms"] = since(accepted.AcceptedAt)
		e.evidence(&record, "stream_publish_accepted", accepted)
	case "run_end_stop":
		listeners := record.Fields["listeners"].([]map[string]any)
		defer func() { record.Fields["listeners"] = listeners }()
		for _, replica := range e.liveReplicas() {
			if e.ReplicaController == nil {
				return record, errors.New("no replica controller for finalization")
			}
			if err = e.runTerminationHooks(ctx, replica, false); err != nil {
				return record, err
			}
			if err = e.ReplicaController.SampleProcesses(ctx); err != nil {
				return record, err
			}
			if err = e.ReplicaController.SIGTERM(ctx, replica); err != nil {
				return record, err
			}
			listeners = append(listeners, map[string]any{"instance_id": replica.InstanceID, "sigterm_at": e.now()})
			if err = e.recordWait(ctx, replica, &record); err != nil {
				return record, err
			}
			e.retire(replica.InstanceID)
		}
	default:
		return record, fmt.Errorf("unsupported Side A event %q", event.Name)
	}
	if event.Name == "register" || event.Name == "clean_stop" || event.Name == "new_delivery_epoch" || event.Name == "reconnect" {
		answers := map[string]int{}
		for _, answer := range e.ownRegistrations(own) {
			if !answer.At.Before(record.StartedAt) {
				answers[strconv.Itoa(answer.Status)]++
			}
		}
		record.Fields["answers"] = answers
	}
	e.evidence(&record, "registration_transcripts", e.ownRegistrations(own))
	e.evidence(&record, "recipient_transcripts", e.ownFrames(own))
	return record, err
}

func (e *EventContext) stopSession(ctx context.Context, record *EventRecord, spec SessionSpec, again bool) error {
	open, err := e.load.gates.shut(ctx, spec.ID)
	if err != nil {
		return err
	}
	defer open()
	stops, ok := e.Sessions.(interface{ Stops() []StopTranscript })
	if !ok {
		return errors.New("a stop needs the listener's answer to it")
	}
	already := len(stops.Stops())
	if err := e.Sessions.StopSession(ctx, spec.ID); err != nil {
		return err
	}
	var stop StopTranscript
	for _, made := range stops.Stops()[already:] {
		if made.SessionID == spec.ID {
			stop = made
		}
	}
	e.evidence(record, "session_delete_answer", map[string]any{"session_id": spec.ID, "status": stop.Delete.Status, "deleted": stop.Deleted})
	if stop.Deleted == nil || !*stop.Deleted {
		return fmt.Errorf("the listener does not answer that %s's registration is gone after its delete", spec.ID)
	}
	if !again {
		return nil
	}
	if err := e.Sessions.StartSession(ctx, spec); err != nil {
		return err
	}
	return e.seeNewEpoch(stop)
}

func (e *EventContext) seeNewEpoch(stop StopTranscript) error {
	named := map[string]bool{}
	for _, answer := range e.Sessions.Registrations() {
		if answer.SessionID != stop.SessionID {
			continue
		}
		if answer.At.Before(stop.Delete.AnsweredAt) {
			named[answer.DeliveryEpoch] = true
			continue
		}
		if answer.Status/100 == 2 && answer.Err == "" && answer.ClientInstanceID != stop.ClientInstanceID && answer.DeliveryEpoch != "" && !named[answer.DeliveryEpoch] {
			return nil
		}
	}
	return fmt.Errorf("no listener accepted a registration of %s with a new delivery epoch and client instance", stop.SessionID)
}

func eventSessions(event ScheduledEvent) (int, error) {
	count, err := eventCount(event.Params, "sessions", 1)
	if err == nil && count == 0 {
		err = fmt.Errorf("%s names no session", event.Name)
	}
	return count, err
}

func (e *EventContext) reconnect(ctx context.Context, selected []SessionSpec) error {
	connections, ok := e.Sessions.(SessionConnections)
	if !ok {
		return errors.New("reconnect needs connection-only session moves")
	}
	for _, spec := range selected {
		if err := connections.DisconnectSession(ctx, spec.ID); err != nil {
			return err
		}
	}
	reconnectAt := e.now()
	for _, spec := range selected {
		began, ctx := e.now(), recordingCalls(ctx)
		var refusal *RefusedRegistration
		if err := connections.ReconnectSession(ctx, spec.ID); err != nil && (!errors.As(err, &refusal) || !e.refused(ctx, actionRegistration, spec.ID, began, err)) {
			return err
		}
	}
	_, err := e.waitRegistrations(ctx, selected, reconnectAt)
	return err
}

func (e *EventContext) runTerminationHooks(ctx context.Context, replica ReplicaProcess, kill bool) error {
	eventMakers.RLock()
	kills := slices.Clone(eventMakers.preKill)
	terms := slices.Clone(eventMakers.preSIGTERM)
	eventMakers.RUnlock()
	if kill {
		for _, hook := range append(kills, e.PreKillHooks...) {
			if err := hook(ctx, e, replica); err != nil {
				return err
			}
		}
	} else {
		for _, hook := range append(terms, e.PreSIGTERMHooks...) {
			if err := hook(ctx, e, replica); err != nil {
				return err
			}
		}
	}
	return nil
}

func (e *EventContext) recordWait(ctx context.Context, replica ReplicaProcess, record *EventRecord) error {
	wait, err := e.ReplicaController.Wait(ctx, replica)
	e.evidence(record, "process_wait", wait)
	if err != nil {
		return err
	}
	if !wait.StdoutEOF || !wait.StderrEOF {
		return fmt.Errorf("process %s exited without both output EOFs", replica.InstanceID)
	}
	killed := wait.Signal == syscall.SIGKILL.String()
	switch {
	case record.Name == "kill_delivering_replica" && !killed:
		return fmt.Errorf("process %s ended with exit code %d and signal %q, not by the kill", replica.InstanceID, wait.ExitCode, wait.Signal)
	case record.Name == "rolling_restart" && killed:
		return fmt.Errorf("process %s was killed and did not stop on its SIGTERM", replica.InstanceID)
	}
	return nil
}

func readsAtOnce(s SessionSpec) bool {
	return !s.Revoked && !s.Policy.Absent && s.Policy.SlowInterval == 0
}

func prompt(specs []SessionSpec) []SessionSpec {
	return slices.DeleteFunc(slices.Clone(specs), func(s SessionSpec) bool { return !readsAtOnce(s) })
}

func sessionIDs(specs []SessionSpec) []string {
	ids := make([]string, len(specs))
	for i, spec := range specs {
		ids[i] = spec.ID
	}
	return ids
}

func (e *EventContext) promptSessions(record *EventRecord) []SessionSpec {
	chosen := prompt(e.SessionSpecs)
	record.Fields["sessions_left_out"] = 0
	stops, ok := e.Sessions.(interface{ Stops() []StopTranscript })
	if !ok {
		return chosen
	}
	stopped := map[string]time.Time{}
	for _, stop := range stops.Stops() {
		if stop.StartedAt.After(stopped[stop.SessionID]) {
			stopped[stop.SessionID] = stop.StartedAt
		}
	}
	registered := map[string]int{}
	for _, registration := range e.Sessions.Registrations() {
		if at, again := stopped[registration.SessionID]; again && registration.Status == http.StatusOK && !registration.SentAt.Before(at) {
			registered[registration.SessionID]++
		}
	}
	served := slices.DeleteFunc(slices.Clone(chosen), func(s SessionSpec) bool {
		_, again := stopped[s.ID]
		return again && registered[s.ID] < 2
	})
	record.Fields["sessions_left_out"] = len(chosen) - len(served)
	return served
}

const (
	leaderMoveBound = time.Minute
	leaderSettle    = 10 * time.Second

	pathInterval = 100 * time.Millisecond
	revokeLead   = time.Second
	revokedWatch = 5 * time.Second

	absentWatch  = 2 * time.Second
	slowMessages = 3
	slowSlack    = 0.01

	nojsAdvisoryWait = 10 * time.Second
)

func (e *EventContext) takeShare(ctx context.Context, record *EventRecord, share float64, change func(*AnswerPolicy)) ([]SessionSpec, *heldTurns, error) {
	if share < 0 || share > 1 {
		return nil, nil, errors.New("recipient share is outside [0,1]")
	}
	count := int(math.Ceil(float64(len(e.SessionSpecs)) * share))
	chosen := e.promptSessions(record)
	switch {
	case count == 0:
		return nil, nil, fmt.Errorf("the share %g of %d sessions is no session", share, len(e.SessionSpecs))
	case count > len(chosen):
		return nil, nil, fmt.Errorf("the share %g is %d sessions, and %d read their messages at once", share, count, len(chosen))
	}
	chosen = chosen[:count]
	held, err := e.holdSpecs(ctx, chosen)
	if err != nil {
		return nil, nil, err
	}
	for i := range chosen {
		at := e.specIndex(chosen[i].ID)
		chosen[i] = e.SessionSpecs[at]
		change(&chosen[i].Policy)
		if err := e.Sessions.SetAnswerPolicy(chosen[i].ID, chosen[i].Policy); err != nil {
			held.release()
			return nil, nil, err
		}
		e.setSpec(at, chosen[i])
	}
	return chosen, held, nil
}

func (e *EventContext) changeRecipients(ctx context.Context, event ScheduledEvent, record *EventRecord, own map[string]bool) error {
	share, err := eventNumber(event.Params, "share", 0)
	if err != nil {
		return err
	}
	slow, interval := event.Name == "slow_recipients", cmp.Or(e.slowInterval, SlowRecipientInterval)
	record.Fields["share"], record.Fields["sessions"] = share, 0
	if slow {
		record.Fields["receipt_interval_s"], record.Fields["receipt_waits"], record.Fields["not_slowed"] = interval.Seconds(), LatencySummary{}, 0
	} else {
		record.Fields["received_anyway"] = 0
	}
	if e.StoreMessages == nil {
		return fmt.Errorf("%s needs an independent stream observer", event.Name)
	}
	chosen, held, err := e.takeShare(ctx, record, share, func(policy *AnswerPolicy) {
		if slow {
			policy.SlowInterval = interval
		} else {
			policy.Absent = true
		}
	})
	if err != nil {
		return err
	}
	defer held.release()
	record.Fields["sessions"] = len(chosen)
	each := 1
	if slow {
		each = slowMessages
	}
	var to []string
	for _, spec := range chosen {
		own[spec.ID] = true
		to = append(to, slices.Repeat([]string{spec.ID}, each)...)
	}
	stored, err := e.StoreMessages(ctx, instancesOf(e.liveReplicas()), to, len(to))
	e.evidence(record, "messages_stored", stored)
	if err != nil {
		return err
	}
	if len(stored) != len(to) {
		return fmt.Errorf("the stream stored %d of the %d messages for the chosen sessions", len(stored), len(to))
	}
	if slow {
		return e.seeSlowReceipts(ctx, record, stored, interval)
	}
	if err := e.sleep(ctx, absentWatch); err != nil {
		return err
	}
	received := receivedOf(stored, e.Sessions.Transcripts())
	record.Fields["received_anyway"] = len(received)
	if len(received) > 0 {
		return fmt.Errorf("%d of the %d absent sessions received the message stored for them, %s the first", len(received), len(chosen), received[0])
	}
	return nil
}

func (e *EventContext) seeSlowReceipts(ctx context.Context, record *EventRecord, stored []MovedMessage, interval time.Duration) error {
	if err := e.sleep(ctx, (slowMessages-1)*interval); err != nil {
		return err
	}
	var receipts []SlowReceipt
	_, _, waitErr := e.awaitChecks(ctx, e.now().Add(interval+e.bound()), "messages of slow sessions have no receipt", func() (int, []float64) {
		var missing int
		receipts, missing = slowReceipts(stored, e.Sessions.Transcripts())
		return missing, nil
	})
	e.evidence(record, "slow_receipts", nonNilSlice(receipts))
	waits, quick := slowWaits(receipts, interval)
	record.Fields["receipt_waits"], record.Fields["not_slowed"] = latencySummary(waits), len(quick)
	if waitErr != nil {
		return waitErr
	}
	if len(quick) > 0 {
		return fmt.Errorf("%d of the slow sessions gave a receipt sooner than %s after their last one or had no message waiting for it, %s the first", len(quick), interval, quick[0])
	}
	return nil
}

// SlowReceipt is when a slow session had one of the messages an event stored for it, and when it
// gave its receipt.
type SlowReceipt struct {
	SessionID  string    `json:"session_id"`
	StreamSeq  uint64    `json:"stream_seq"`
	ReceivedAt time.Time `json:"received_at"`
	ReceiptAt  time.Time `json:"receipt_at"`
}

func slowReceipts(stored []MovedMessage, frames []FrameTranscript) (receipts []SlowReceipt, missing int) {
	first := make(map[faultDeliveryKey]SlowReceipt, len(stored))
	for _, message := range stored {
		first[faultDeliveryKey{message.SessionID, message.Stored.StreamSeq}] = SlowReceipt{}
	}
	for _, frame := range frames {
		key := faultDeliveryKey{frame.SessionID, frame.StreamSeq}
		seen, asked := first[key]
		if !asked || !successfulReceipt(frame) {
			continue
		}
		at := frame.AnsweredAt
		if frame.ReceiptAt != nil {
			at = *frame.ReceiptAt
		}
		if seen.SessionID == "" || at.Before(seen.ReceiptAt) {
			first[key] = SlowReceipt{SessionID: frame.SessionID, StreamSeq: frame.StreamSeq, ReceivedAt: frame.ReceivedAt, ReceiptAt: at}
		}
	}
	for _, message := range stored {
		receipt := first[faultDeliveryKey{message.SessionID, message.Stored.StreamSeq}]
		if receipt.SessionID == "" {
			missing++
			continue
		}
		receipts = append(receipts, receipt)
	}
	return receipts, missing
}

func slowWaits(receipts []SlowReceipt, interval time.Duration) (waits []float64, quick []string) {
	atLeast := time.Duration(float64(interval) * (1 - slowSlack))
	last := map[string]SlowReceipt{}
	for _, receipt := range receipts {
		before, waited := last[receipt.SessionID]
		last[receipt.SessionID] = receipt
		if !waited {
			continue
		}
		waits = append(waits, float64(receipt.ReceiptAt.Sub(receipt.ReceivedAt))/float64(time.Millisecond))
		if (receipt.ReceiptAt.Sub(before.ReceiptAt) < atLeast || !receipt.ReceivedAt.Before(before.ReceiptAt.Add(atLeast))) && !slices.Contains(quick, receipt.SessionID) {
			quick = append(quick, receipt.SessionID)
		}
	}
	return waits, quick
}

func receivedOf(stored []MovedMessage, frames []FrameTranscript) []string {
	asked := make(map[faultDeliveryKey]bool, len(stored))
	for _, message := range stored {
		asked[faultDeliveryKey{message.SessionID, message.Stored.StreamSeq}] = true
	}
	received := map[string]bool{}
	for _, frame := range frames {
		if asked[faultDeliveryKey{frame.SessionID, frame.StreamSeq}] {
			received[frame.SessionID] = true
		}
	}
	return slices.Sorted(maps.Keys(received))
}

func (e *EventContext) revokeCredentials(ctx context.Context, event ScheduledEvent, record *EventRecord, own map[string]bool) error {
	count, err := eventSessions(event)
	if err != nil {
		return err
	}
	if e.RevokeCredential == nil || e.OpenPaths == nil || e.Admits == nil {
		return errors.New("no credential revoker")
	}
	chosen := e.promptSessions(record)
	if count > len(chosen) {
		return fmt.Errorf("event names %d sessions, and %d read their messages at once", count, len(chosen))
	}
	held, err := e.holdSpecs(ctx, chosen[:count])
	if err != nil {
		return err
	}
	defer held.release()
	for _, spec := range chosen[:count] {
		own[spec.ID] = true
	}
	var sessions []R3RevokedSession
	sent, refused := []PathMessage{}, map[string]int{}
	left := e.bound()
	for _, spec := range chosen[:count] {
		back := func() {}
		var revoked R3RevokedSession
		var messages []PathMessage
		revoked, messages, refused[spec.ID], err = e.revokeSession(ctx, record, spec.ID, &left, func() {
			back = e.away(credentialRevoked(map[string]bool{spec.ID: true}))
		})
		defer func() { back() }()
		sent = append(sent, messages...)
		if err != nil {
			break
		}
		sessions = append(sessions, revoked)
	}
	e.evidence(record, "sent_on_paths", sent)
	e.evidence(record, "refused_on_paths", refused)
	if err != nil {
		return err
	}
	record.Fields["sessions"] = sessions
	paths := make(map[uint64]string, len(sent))
	for _, message := range sent {
		paths[message.Stored.StreamSeq] = message.Path
	}
	completeRevocations(record, e.Sessions.Transcripts(), func(seq uint64) string { return paths[seq] })
	for i := range sessions {
		for _, path := range sessionPathNames {
			if *sessions[i].FirstMissedByPath.on(path) == nil {
				return fmt.Errorf("session %s received each message sent it on its %s path up to %s after its revocation, so nothing cut it off", sessions[i].SessionID, path, e.now().Sub(sessions[i].RevokedAt))
			}
		}
	}
	return nil
}

func (e *EventContext) revokeSession(ctx context.Context, record *EventRecord, id string, left *time.Duration, revoking func()) (revoked R3RevokedSession, sent []PathMessage, refused int, err error) {
	revoked.SessionID = id
	admitting, err := e.Admits(ctx, id)
	e.evidence(record, "admitted_before", map[string]any{"session_id": id, "servers": nonNilSlice(admitting)})
	if err != nil {
		return revoked, nil, 0, err
	}
	if len(admitting) == 0 {
		return revoked, nil, 0, fmt.Errorf("no NATS server admits %s's credential before its revocation, which would change nothing", id)
	}
	paths, err := e.OpenPaths(ctx, id)
	if err != nil {
		return revoked, nil, 0, fmt.Errorf("open the paths of %s: %w", id, err)
	}
	stop := make(chan struct{})
	var sending sync.WaitGroup
	var turnedAway int
	var sendErr error
	sending.Go(func() { turnedAway, sendErr = e.sendEvery(ctx, paths, stop) })
	defer func() {
		close(stop)
		sending.Wait()
		stored, readErr := paths.Stored(ctx)
		paths.Close()
		sent, refused, err = stored, turnedAway, errors.Join(err, sendErr, readErr)
	}()
	if err := e.sleep(ctx, revokeLead); err != nil {
		return revoked, nil, 0, err
	}
	began := e.now()
	var readErr error
	_, _, err = e.awaitChecks(ctx, began.Add(*left), "paths of "+id+" delivered no message before its revocation", func() (int, []float64) {
		var stored []PathMessage
		if stored, readErr = paths.Stored(ctx); readErr != nil {
			return 0, nil
		}
		received, delivers := receivedKeys(e.Sessions.Transcripts()), map[string]bool{}
		for _, message := range stored {
			if received[faultDeliveryKey{id, message.Stored.StreamSeq}] {
				delivers[message.Path] = true
			}
		}
		return len(sessionPathNames) - len(delivers), nil
	})
	*left -= e.now().Sub(began)
	if err := errors.Join(err, readErr); err != nil {
		return revoked, nil, 0, err
	}
	revoking()
	evidence, err := e.RevokeCredential(ctx, id)
	record.Evidence = append(record.Evidence, evidence...)
	if err != nil {
		return revoked, nil, 0, err
	}
	revoked.RevokedAt = e.now()
	admitting, err = e.Admits(ctx, id)
	e.evidence(record, "admitted_after", map[string]any{"session_id": id, "servers": nonNilSlice(admitting)})
	if err != nil {
		return revoked, nil, 0, err
	}
	if len(admitting) > 0 {
		return revoked, nil, 0, fmt.Errorf("%s still admits %s's credential after its revocation", strings.Join(admitting, " and "), id)
	}
	i := e.specIndex(id)
	spec := e.SessionSpecs[i]
	spec.Revoked = true
	e.setSpec(i, spec)
	return revoked, nil, 0, e.sleep(ctx, revoked.RevokedAt.Add(cmp.Or(e.revokedWatch, revokedWatch)).Sub(e.now()))
}

func (e *EventContext) sendEvery(ctx context.Context, paths SessionPaths, stop <-chan struct{}) (refused int, err error) {
	waiting, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		select {
		case <-stop:
			cancel()
		case <-waiting.Done():
		}
	}()
	var mu sync.Mutex
	var sends sync.WaitGroup
	began := e.now()
	for due := began; e.sleep(waiting, due.Sub(e.now())) == nil; due = due.Add(pathInterval) {
		for _, path := range sessionPathNames {
			sends.Go(func() {
				sendErr := paths.Send(ctx, path)
				if sendErr == nil {
					return
				}
				mu.Lock()
				defer mu.Unlock()
				if systemRefused(LoadError{Status: loadErrorStatus(sendErr)}) {
					refused++
					return
				}
				err = errors.Join(err, fmt.Errorf("send on the %s path: %w", path, sendErr))
			})
		}
	}
	sends.Wait()
	return refused, err
}

func (e *EventContext) moveReplica(ctx context.Context, event ScheduledEvent, record *EventRecord, own map[string]bool) (err error) {
	if e.ReplicaController == nil {
		return errors.New("move needs a replica controller")
	}
	connections, ok := e.Sessions.(SessionConnections)
	if !ok {
		return errors.New("replica move needs connection-only session moves")
	}
	machine := eventString(event.Params, "machine_id")
	replicas := e.liveReplicas()
	index := slices.IndexFunc(replicas, func(r ReplicaProcess) bool { return r.MachineID == machine })
	if index < 0 {
		return fmt.Errorf("no live replica for machine %q", machine)
	}
	old := replicas[index]
	held, err := e.holdSpecs(ctx, e.SessionSpecs)
	if err != nil {
		return err
	}
	defer held.release()
	ids, err := e.ReplicaController.AssignedSessions(ctx, old)
	if err != nil {
		return err
	}
	places := make(map[string]int, len(e.SessionSpecs))
	for i, spec := range e.SessionSpecs {
		if _, ok := places[spec.ID]; !ok {
			places[spec.ID] = i
		}
	}
	for _, id := range ids {
		i, ok := places[id]
		if own[id] || !ok || e.SessionSpecs[i].Listener != old.InstanceID {
			return fmt.Errorf("invalid assigned session %q", id)
		}
		own[id] = true
	}
	for _, spec := range e.SessionSpecs {
		if spec.Listener == old.InstanceID && !own[spec.ID] {
			return fmt.Errorf("controller omitted assigned session %s", spec.ID)
		}
	}
	if len(ids) == 0 {
		return fmt.Errorf("replica %s delivers to no session", old.InstanceID)
	}
	held.keep(own)
	messages, err := eventCount(event.Params, "messages_after_move", 0)
	if err != nil {
		return err
	}
	record.Fields["machine_id"], record.Fields["moved_sessions"], record.Fields["messages_after_move"] = machine, len(ids), messages
	var targets []ReplicaProcess
	var back func()
	var lostAt time.Time
	if event.Name == "kill_delivering_replica" {
		record.Fields["instance_id"], record.Fields["killed_at"], record.Fields["next_delivery"], record.Fields["no_delivery"] = old.InstanceID, nil, LatencySummary{}, 0
		record.Fields["messages_waiting"], record.Fields["stored_after_kill"] = 0, LatencySummary{}
		for _, id := range ids {
			record.Observations = append(record.Observations, SessionTiming{SessionID: id, ListenerInstance: old.InstanceID,
				EventStartedAt: record.StartedAt, Phase: record.Phase})
		}
		defer func() { completeKillTimings(record, e.Sessions.Transcripts(), e.now()) }()
		for _, replica := range replicas {
			if replica.InstanceID != old.InstanceID {
				targets = append(targets, replica)
			}
		}
		if len(targets) == 0 {
			return errors.New("kill needs a surviving replica")
		}
		if err := e.runTerminationHooks(ctx, old, true); err != nil {
			return err
		}
		if err := e.ReplicaController.SampleProcesses(ctx); err != nil {
			return err
		}
		back = e.listenerAway(old, targets)
		if err := e.ReplicaController.SIGKILL(ctx, old); err != nil {
			return err
		}
		lostAt = e.now()
		e.retire(old.InstanceID)
		record.Fields["killed_at"] = lostAt
		for i := range record.Observations {
			record.Observations[i].OriginAt = new(lostAt)
		}
	} else {
		newID := eventString(event.Params, "new_instance_id")
		record.Fields["old_instance_id"], record.Fields["new_instance_id"] = old.InstanceID, newID
		record.Fields["new_ready_at"], record.Fields["sigterm_at"], record.Fields["unanswered_within_bound"] = nil, nil, len(ids)
		if newID == "" || slices.ContainsFunc(e.Replicas, func(r ReplicaProcess) bool { return r.InstanceID == newID }) {
			return errors.New("replacement needs a new instance id")
		}
		replacement, err := e.ReplicaController.StartReplacement(ctx, old, newID)
		e.evidence(record, "replacement_start", replacement)
		if err != nil {
			return err
		}
		if replacement.InstanceID != newID || replacement.MachineID != old.MachineID || replacement.Address == "" || replacement.InboxPrefix == "" {
			return errors.New("replacement identity does not match requested generation")
		}
		for _, live := range replicas {
			if replacement.Address == live.Address || replacement.InboxPrefix == live.InboxPrefix {
				return errors.New("replacement shares a running process address or inbox prefix")
			}
		}
		if err := connections.RegisterListener(replacement.InstanceID, replacement.Address, old.InstanceID); err != nil {
			return err
		}
		e.addReplica(replacement)
		if err := e.ReplicaController.WaitReady(ctx, replacement); err != nil {
			return err
		}
		record.Fields["new_ready_at"] = e.now()
		e.evidence(record, "v1_ready", replacement)
		if err := e.runTerminationHooks(ctx, old, false); err != nil {
			return err
		}
		targets = []ReplicaProcess{replacement}
		if err := e.ReplicaController.SampleProcesses(ctx); err != nil {
			return err
		}
		back = e.listenerAway(old, targets)
		if err := e.ReplicaController.SIGTERM(ctx, old); err != nil {
			return err
		}
		lostAt = e.now()
		e.retire(old.InstanceID)
		record.Fields["sigterm_at"] = lostAt
	}
	ended := false
	awaitEnd := func() error {
		if ended {
			return nil
		}
		ended = true
		return e.recordWait(ctx, old, record)
	}
	defer func() { err = errors.Join(err, awaitEnd()) }()
	moved := make([]SessionSpec, len(ids))
	for i, id := range ids {
		moved[i] = e.SessionSpecs[places[id]]
		moved[i].Listener = targets[i%len(targets)].InstanceID
		if event.Name == "kill_delivering_replica" {
			record.Observations[i].ListenerInstance = moved[i].Listener
		}
	}
	defer func() {
		record.Fields["most_registrations_in_flight"] = mostInFlight(e.Sessions.Registrations(), moved, lostAt)
	}()
	var stored []MovedMessage
	var storeErr error
	var storing sync.WaitGroup
	storeCtx, stopStoring := context.WithCancel(ctx)
	defer func() {
		stopStoring()
		storing.Wait()
	}()
	var to []string
	for _, spec := range prompt(moved) {
		to = append(to, spec.ID)
	}
	via := instancesOf(targets)
	if e.StoreMessages == nil || e.StoreForEach == nil {
		return errors.New("messages during a move need an independent stream observer")
	}
	if len(to) == 0 {
		return errors.New("messages during a move need a moved session that reads its messages at once")
	}
	if messages > 0 {
		storing.Go(func() { stored, storeErr = e.StoreMessages(storeCtx, via, to, messages) })
	}
	if event.Name == "kill_delivering_replica" {
		err = e.storeThenMove(ctx, connections, record, via, moved, lostAt)
	} else {
		err = e.moveAtOnce(ctx, connections, moved)
	}
	if err != nil {
		return err
	}
	for i, id := range ids {
		e.setSpec(places[id], moved[i])
	}
	registrations, err := e.waitRegistrations(ctx, moved, lostAt)
	back()
	if event.Name == "rolling_restart" {
		unanswered, _ := timingSamples(registrations)
		record.Fields["unanswered_within_bound"] = unanswered
	}
	e.evidence(record, "moved_registration_transcripts", e.ownRegistrations(own))
	if err != nil {
		return err
	}
	if event.Name == "kill_delivering_replica" {
		if err := e.waitWaiting(ctx, record.Observations, e.now().Add(e.bound())); err != nil {
			return err
		}
	}
	if messages > 0 {
		storing.Wait()
		e.evidence(record, "post_move_stored", stored)
		if storeErr != nil {
			return storeErr
		}
		if len(stored) != messages {
			return fmt.Errorf("the stream stored %d messages during the move, want %d", len(stored), messages)
		}
		for _, message := range stored {
			if !own[message.SessionID] || message.Stored.StreamSeq == 0 || message.Stored.StoredAt.Before(lostAt) {
				return errors.New("a message of the move has no storage evidence of its own")
			}
		}
		missing, latency, err := e.waitMovedFrames(ctx, moved, stored)
		if event.Name == "rolling_restart" {
			record.Fields["next_delivery"], record.Fields["no_delivery"] = latencySummary(latency), missing
		}
		e.evidence(record, "post_move_recipient_transcripts", e.ownFrames(own))
		if err != nil {
			return err
		}
	}
	if event.Name == "rolling_restart" {
		return e.seeSuccessor(ctx, record, moved, via, to[:1], awaitEnd)
	}
	return nil
}

func (e *EventContext) storeThenMove(ctx context.Context, connections SessionConnections, record *EventRecord, via []string, moved []SessionSpec, lostAt time.Time) error {
	reading := prompt(moved)
	others := slices.DeleteFunc(slices.Clone(moved), readsAtOnce)
	until := e.now().Add(e.bound())
	var moving sync.WaitGroup
	var moveErr error
	moving.Go(func() { moveErr = e.moveAtOnce(ctx, connections, others) })
	stored, err := e.StoreForEach(ctx, via, sessionIDs(reading), func(ctx context.Context, i int) error {
		return e.move(ctx, connections, reading[i], until)
	})
	moving.Wait()
	e.evidence(record, "messages_waiting", nonNilSlice(stored))
	messageWaits(record.Observations, stored)
	took := make([]float64, len(stored))
	for i, message := range stored {
		took[i] = float64(message.Stored.StoredAt.Sub(lostAt)) / float64(time.Millisecond)
	}
	record.Fields["stored_after_kill"] = latencySummary(took)
	return errors.Join(err, moveErr)
}

func (e *EventContext) seeSuccessor(ctx context.Context, record *EventRecord, moved []SessionSpec, via, to []string, awaitEnd func() error) error {
	if err := awaitEnd(); err != nil {
		return err
	}
	stored, err := e.StoreMessages(ctx, via, to, 1)
	e.evidence(record, "stored_after_old_process_ended", stored)
	if err != nil {
		return err
	}
	if _, _, err := e.waitMovedFrames(ctx, moved, stored); err != nil {
		return fmt.Errorf("the new process does not deliver once the old one has ended: %w", err)
	}
	return nil
}

func (e *EventContext) ownRegistrations(own map[string]bool) []RegistrationTranscript {
	return sessionRecords(e.Sessions.Registrations(), own, func(r RegistrationTranscript) string { return r.SessionID })
}

func (e *EventContext) ownFrames(own map[string]bool) []FrameTranscript {
	return sessionRecords(e.Sessions.Transcripts(), own, func(f FrameTranscript) string { return f.SessionID })
}

func sessionRecords[T any](all []T, own map[string]bool, session func(T) string) []T {
	if own == nil {
		return all
	}
	kept := []T{}
	for _, record := range all {
		if own[session(record)] {
			kept = append(kept, record)
		}
	}
	return kept
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func (e *EventContext) registrationTimings(moved []SessionSpec, since, through time.Time) []SessionTiming {
	observations := make([]SessionTiming, len(moved))
	bySession := make(map[string]*SessionTiming, len(moved))
	for i, spec := range moved {
		observations[i] = SessionTiming{SessionID: spec.ID, ListenerInstance: spec.Listener, OriginAt: new(since), ThroughAt: through}
		bySession[spec.ID] = &observations[i]
	}
	for _, answer := range e.Sessions.Registrations() {
		observeRegistration(bySession[answer.SessionID], answer, since, through)
	}
	return observations
}

func (e *EventContext) moveAtOnce(ctx context.Context, connections SessionConnections, moved []SessionSpec) error {
	until := e.now().Add(e.bound())
	return atOnce(ctx, len(moved), func(ctx context.Context, i int) error { return e.move(ctx, connections, moved[i], until) })
}

func (e *EventContext) move(ctx context.Context, connections SessionConnections, spec SessionSpec, until time.Time) error {
	for {
		began, ctx := e.now(), recordingCalls(ctx)
		err := connections.MoveSession(ctx, spec.ID, spec.Listener)
		var refusal *RefusedRegistration
		switch {
		case err == nil:
			return nil
		case !e.refused(ctx, actionRegistration, spec.ID, began, err) || !e.now().Before(until):
			return err
		case errors.As(err, &refusal):
			return nil
		}
		if err := e.sleep(ctx, moveRetryPause); err != nil {
			return err
		}
	}
}

const moveRetryPause = 100 * time.Millisecond

func atOnce(ctx context.Context, count int, act func(context.Context, int) error) error {
	errs := make([]error, count)
	release := make(chan struct{})
	var ready, done sync.WaitGroup
	for i := range count {
		ready.Add(1)
		done.Go(func() {
			ready.Done()
			<-release
			errs[i] = act(ctx, i)
		})
	}
	ready.Wait()
	close(release)
	done.Wait()
	return errors.Join(errs...)
}

func registeringAgain(moved []SessionSpec) func(LoadError) bool {
	ids := make(map[string]bool, len(moved))
	for _, spec := range moved {
		ids[spec.ID] = true
	}
	return func(failed LoadError) bool {
		return failed.Action == actionRegistration && serviceAway(failed) && failed.SessionID != nil && ids[*failed.SessionID]
	}
}

func mostInFlight(registrations []RegistrationTranscript, moved []SessionSpec, since time.Time) int {
	listeners := make(map[string]string, len(moved))
	for _, spec := range moved {
		listeners[spec.ID] = spec.Listener
	}
	type edge struct {
		at   time.Time
		step int
	}
	var edges []edge
	for _, r := range registrations {
		if listener, ok := listeners[r.SessionID]; ok && listener == r.ListenerInstance && !r.SentAt.Before(since) {
			edges = append(edges, edge{r.SentAt, 1}, edge{r.At, -1})
		}
	}
	slices.SortFunc(edges, func(a, b edge) int { return cmp.Or(a.at.Compare(b.at), a.step-b.step) })
	open, most := 0, 0
	for _, edge := range edges {
		open += edge.step
		most = max(most, open)
	}
	return most
}

func observeRegistration(observation *SessionTiming, answer RegistrationTranscript, since, through time.Time) {
	if observation == nil || answer.ListenerInstance != observation.ListenerInstance || answer.At.Before(since) || answer.At.After(through) || answer.Status/100 != 2 || answer.Err != "" {
		return
	}
	if observation.ObservedAt == nil || answer.At.Before(*observation.ObservedAt) {
		observation.RegisteredAt, observation.ObservedAt = new(answer.At), new(answer.At)
		observation.MS = new(float64(answer.At.Sub(since)) / float64(time.Millisecond))
	}
}

func (e *EventContext) waitRegistrations(ctx context.Context, moved []SessionSpec, since time.Time) ([]SessionTiming, error) {
	deadline := since.Add(e.bound())
	observations := make([]SessionTiming, len(moved))
	bySession := make(map[string]*SessionTiming, len(moved))
	for i, spec := range moved {
		observations[i] = SessionTiming{SessionID: spec.ID, ListenerInstance: spec.Listener, OriginAt: new(since)}
		bySession[spec.ID] = &observations[i]
	}
	read := 0
	_, _, err := e.awaitChecks(ctx, deadline, "moved sessions unanswered", func() (int, []float64) {
		answers := e.Sessions.Registrations()
		for _, answer := range answers[read:] {
			observeRegistration(bySession[answer.SessionID], answer, since, deadline)
		}
		read = len(answers)
		return timingSamples(observations)
	})
	through := minTime(e.now(), deadline)
	for i := range observations {
		observations[i].ThroughAt = through
	}
	return observations, err
}

func (e *EventContext) waitWaiting(ctx context.Context, observations []SessionTiming, deadline time.Time) error {
	_, _, err := e.awaitChecks(ctx, deadline, "sessions have not received the message that waited for them", func() (int, []float64) {
		timeWaiting(observations, e.Sessions.Transcripts(), e.now())
		_, missing, samples := waitingSamples(observations)
		return missing, samples
	})
	return err
}

func registeredAgain(observations []SessionTiming, since time.Time) LatencySummary {
	var samples []float64
	for _, observation := range observations {
		if observation.RegisteredAt != nil {
			samples = append(samples, float64(observation.RegisteredAt.Sub(since))/float64(time.Millisecond))
		}
	}
	return latencySummary(samples)
}

func (e *EventContext) waitMovedFrames(ctx context.Context, moved []SessionSpec, messages []MovedMessage) (int, []float64, error) {
	deadline := e.now().Add(e.bound())
	listeners := make(map[string]string, len(moved))
	for _, spec := range moved {
		if _, ok := listeners[spec.ID]; !ok {
			listeners[spec.ID] = spec.Listener
		}
	}
	type delivery struct {
		session string
		seq     uint64
	}
	byDelivery := make(map[delivery][]int, len(messages))
	for i, message := range messages {
		key := delivery{message.SessionID, message.Stored.StreamSeq}
		byDelivery[key] = append(byDelivery[key], i)
	}
	found, latency, read := make([]bool, len(messages)), make([]float64, len(messages)), 0
	return e.awaitChecks(ctx, deadline, "post-move messages have no delivery", func() (int, []float64) {
		frames := e.Sessions.Transcripts()
		for _, frame := range frames[read:] {
			if frame.ListenerInstance != listeners[frame.SessionID] || frame.ReceivedAt.After(deadline) {
				continue
			}
			for _, i := range byDelivery[delivery{frame.SessionID, frame.StreamSeq}] {
				stored := messages[i].Stored.StoredAt
				if !found[i] && !frame.ReceivedAt.Before(stored) {
					found[i], latency[i] = true, float64(frame.ReceivedAt.Sub(stored))/float64(time.Millisecond)
				}
			}
		}
		read = len(frames)
		return firstLatencies(found, latency)
	})
}

func (e *EventContext) awaitChecks(ctx context.Context, deadline time.Time, what string, check func() (int, []float64)) (int, []float64, error) {
	for {
		missing, latency := check()
		if missing == 0 {
			return 0, latency, nil
		}
		if !e.now().Before(deadline) {
			return missing, latency, fmt.Errorf("%d %s within %s", missing, what, e.bound())
		}
		if err := e.sleep(ctx, min(10*time.Millisecond, deadline.Sub(e.now()))); err != nil {
			return missing, latency, err
		}
	}
}

func firstLatencies(found []bool, latency []float64) (int, []float64) {
	missing, out := 0, make([]float64, 0, len(found))
	for i, ok := range found {
		if ok {
			out = append(out, latency[i])
		} else {
			missing++
		}
	}
	return missing, out
}

func scheduleTopic(n int) string {
	return fmt.Sprintf("notifications.load.topic.%d", n)
}

func scheduleSessionID(n int) string {
	return fmt.Sprintf(harnessdrop.SessionPrefix+"%08d", n)
}

const scheduleRolePrefix = "load-role-"

func scheduleRoleID(n int) string { return scheduleRolePrefix + strconv.Itoa(n) }

type evidenceList []EventEvidence

func (l evidenceList) read(kind string, out any) error {
	for _, evidence := range l {
		if evidence.Kind == kind {
			return json.Unmarshal([]byte(evidence.Detail), out)
		}
	}
	return fmt.Errorf("no %s evidence", kind)
}
