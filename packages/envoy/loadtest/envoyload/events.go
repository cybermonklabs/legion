package envoyload

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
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

// SessionTiming is one session's recovery observation. A missing origin, answer or delivery is
// null, never a zero duration. ListenerInstance is the harness's assignment, not a process
// identity inferred from a frame's reply subject.
type SessionTiming struct {
	SessionID        string     `json:"session_id"`
	ListenerInstance string     `json:"listener_instance"`
	EventStartedAt   time.Time  `json:"event_started_at"`
	Phase            *string    `json:"phase"`
	Step             *int       `json:"step"`
	OriginAt         *time.Time `json:"origin_at"`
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

func completeKillTimings(record *EventRecord, frames []FrameTranscript, through time.Time) {
	if record.Name != "kill_delivering_replica" {
		return
	}
	origin, _ := record.Fields["killed_at"].(time.Time)
	bySession := make(map[string]*SessionTiming, len(record.Observations))
	for i := range record.Observations {
		observation := &record.Observations[i]
		observation.ThroughAt = through
		bySession[observation.SessionID] = observation
		observation.OriginAt, observation.ObservedAt, observation.MS = nil, nil, nil
		observation.StreamSeq, observation.StoredAt = nil, nil
		if origin.IsZero() {
			continue
		}
		observation.OriginAt = new(origin)
	}
	if !origin.IsZero() {
		for i := range frames {
			frame := &frames[i]
			observation := bySession[frame.SessionID]
			if observation == nil || frame.ReceivedAt.Before(origin) || frame.ReceivedAt.After(through) {
				continue
			}
			if observation.ObservedAt == nil || frame.ReceivedAt.Before(*observation.ObservedAt) {
				observation.ObservedAt = new(frame.ReceivedAt)
				observation.ListenerInstance = frame.ListenerInstance
				observation.StreamSeq, observation.StoredAt = new(frame.StreamSeq), new(frame.StoredAt)
				observation.MS = new(float64(frame.ReceivedAt.Sub(origin)) / float64(time.Millisecond))
			}
		}
	}
	missing, samples := timingSamples(record.Observations)
	record.Fields["next_delivery"], record.Fields["no_delivery"] = latencySummary(samples), missing
	record.Fields["timing_observed_through_at"] = through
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

// eventWaitTime is the most event's maker can wait in run: the sum of the bounds of the waits its
// kind declares.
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
// AssignedSessions is sampled before terminating the generation.
type ReplicaController interface {
	StartReplacement(context.Context, ReplicaProcess, string) (ReplicaProcess, error)
	WaitReady(context.Context, ReplicaProcess) error
	SIGKILL(context.Context, ReplicaProcess) error
	SIGTERM(context.Context, ReplicaProcess) error
	Wait(context.Context, ReplicaProcess) (ReplicaWaitResult, error)
	AssignedSessions(context.Context, ReplicaProcess) ([]string, error)
}

type NATSClusterController interface {
	KillServer(context.Context, string) error
	RestartServer(context.Context, string) error
	WaitStreamAccepts(context.Context) error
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
	StoreMessages     func(context.Context, []string, int) ([]MovedMessage, error)
	// SendOnPaths sends a running session one message on each path by which a message reaches a
	// session, direct, role and topic, and answers each path's message as the stream stored it.
	SendOnPaths      func(ctx context.Context, id string) (map[string]StoredMessage, error)
	RevokeCredential func(context.Context, string) ([]EventEvidence, error)
	SendNoJSRequests func(context.Context, float64) (NoJSRequests, error)
	Faults           *FaultContext
	Probe            ProbeControl
	retired          map[string]bool
	nextSession      int
	load             eventLoad
}

func (e *EventContext) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}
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
			made, madeErr = inner(ctx)
			return made, madeErr
		}
		record, err := hook(ctx, e, event, run)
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
// rate, and the evidence of their NOJS advisories on the audit connections. EventContext's
// SendNoJSRequests sends JetStream API requests ($JS.API.INFO) from the account NOJS as
// harness-nojs, at the share it is given of the current step's calls.
type NoJSRequests struct {
	Requests int
	RatePerS float64
	Evidence []EventEvidence
}

type namedWaits struct {
	name  string
	waits []EventWait
}

// The samplers hold their locks for one read at most: sampleMu for the process sampler's node read
// (sampleProcesses), authReloadMu for the consumer sampler's JetStream API read (sampleConsumers).
var (
	sampleLockWait = FixedWait(defaultNodeLostAfter)
	authLockWait   = FixedWait(bus.RequestTimeout)
)

var sideAEvents = []namedWaits{
	{"register", []EventWait{}},
	{"clean_stop", []EventWait{}},
	{"new_delivery_epoch", []EventWait{}},
	{"reconnect", []EventWait{}},
	{"reconnect_all", []EventWait{SettleWait}},
	{"slow_recipients", []EventWait{}},
	{"absent_recipients", []EventWait{}},
	{"kill_delivering_replica", []EventWait{sampleLockWait, FixedWait(defaultNodeLostAfter), SettleWait, SettleWait}},
	{"rolling_restart", []EventWait{
		sampleLockWait, FixedWait(defaultReadyTimeout), FixedWait(defaultReadyTimeout),
		sampleLockWait, FixedWait(defaultNodeLostAfter), SettleWait, SettleWait,
	}},
	{"kill_nats_server", []EventWait{sampleLockWait, ParamWait("down_for"), sampleLockWait}},
	{"revoke_credential", []EventWait{SettleWait, EachSession(authLockWait), FixedWait(revokedWatch)}},
	{"nojs_requests", []EventWait{}},
	{"run_end_stop", []EventWait{EachListener(sampleLockWait), EachListener(FixedWait(defaultNodeLostAfter))}},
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
		defer func() {
			if record.Observations == nil {
				record.Observations = e.registrationTimings(moved, record.StartedAt, minTime(e.now(), record.StartedAt.Add(e.bound())))
			}
			for i := range record.Observations {
				record.Observations[i].EventStartedAt, record.Observations[i].Phase = record.StartedAt, record.Phase
			}
			missing, samples := timingSamples(record.Observations)
			record.Fields["sessions"], record.Fields["not_current"], record.Fields["current_again"] = len(moved), missing, latencySummary(samples)
		}()
		for _, spec := range e.SessionSpecs {
			if err = connections.DisconnectSession(ctx, spec.ID); err != nil {
				return record, err
			}
		}
		for i, spec := range moved {
			if err = connections.MoveSession(ctx, spec.ID, spec.Listener); err != nil {
				return record, err
			}
			e.setSpec(i, spec)
		}
		record.Observations, err = e.waitRegistrations(ctx, moved, record.StartedAt)
	case "register":
		var count int
		count, err = eventCount(event.Params, "sessions", 1)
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
			spec := SessionSpec{ID: id, Listener: replicas[(e.nextSession-1)%len(replicas)].InstanceID, Policy: AnswerPolicy{Settles: true}}
			if err = e.Sessions.StartSession(ctx, spec); err != nil {
				return record, err
			}
			e.setSpecs(append(e.SessionSpecs, spec))
			own[spec.ID] = true
		}
		record.Fields["sessions"] = count
	case "slow_recipients", "absent_recipients":
		var share float64
		share, err = eventNumber(event.Params, "share", 0)
		if err != nil {
			return record, err
		}
		if share < 0 || share > 1 {
			return record, errors.New("recipient share is outside [0,1]")
		}
		count := int(math.Ceil(float64(len(e.SessionSpecs)) * share))
		held, holdErr := e.holdSpecs(ctx, e.SessionSpecs[:count])
		if holdErr != nil {
			return record, holdErr
		}
		defer held.release()
		for i, spec := range e.SessionSpecs[:count] {
			own[spec.ID] = true
			if event.Name == "slow_recipients" {
				spec.Policy.SlowInterval = SlowRecipientInterval
			} else {
				spec.Policy.Absent = true
			}
			if err = e.Sessions.SetAnswerPolicy(spec.ID, spec.Policy); err != nil {
				return record, err
			}
			e.setSpec(i, spec)
		}
		record.Fields["share"], record.Fields["sessions"] = share, count
		if event.Name == "slow_recipients" {
			record.Fields["receipt_interval_s"] = SlowRecipientInterval.Seconds()
		}
	case "revoke_credential":
		err = e.revokeCredentials(ctx, event, &record, own)
	case "clean_stop", "new_delivery_epoch", "reconnect":
		var count int
		count, err = eventCount(event.Params, "sessions", 1)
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
		for _, spec := range selected {
			if event.Name == "reconnect" {
				connections, ok := e.Sessions.(SessionConnections)
				if !ok {
					return record, errors.New("reconnect needs connection-only session moves")
				}
				if err = connections.ReconnectSession(ctx, spec.ID); err != nil {
					return record, err
				}
				continue
			}
			if err = e.stopSession(ctx, &record, spec, event.Name != "clean_stop"); err != nil {
				return record, err
			}
		}
		if event.Name == "clean_stop" {
			e.setSpecs(e.SessionSpecs[count:])
		}
		record.Fields["sessions"] = count
	case "kill_nats_server":
		server := eventString(event.Params, "server")
		record.Fields["server"] = server
		record.Fields["killed_at"], record.Fields["restarted_at"], record.Fields["stream_accepts_again_ms"] = nil, nil, nil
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
		back := e.away(serviceAway)
		if err = e.NATSController.KillServer(ctx, server); err != nil {
			return record, err
		}
		killed := e.now()
		record.Fields["killed_at"] = killed
		e.evidence(&record, "nats_kill", server)
		if err = e.sleep(ctx, down); err != nil {
			return record, err
		}
		if err = e.NATSController.RestartServer(ctx, server); err != nil {
			return record, err
		}
		record.Fields["restarted_at"] = e.now()
		e.evidence(&record, "nats_start", server)
		if err = e.NATSController.WaitStreamAccepts(ctx); err != nil {
			return record, err
		}
		back()
		record.Fields["stream_accepts_again_ms"] = float64(e.now().Sub(killed)) / float64(time.Millisecond)
		e.evidence(&record, "stream_publish_accepted", server)
	case "run_end_stop":
		listeners := []map[string]any{}
		for _, replica := range e.liveReplicas() {
			if e.ReplicaController == nil {
				return record, errors.New("no replica controller for finalization")
			}
			if err = e.runTerminationHooks(ctx, replica, false); err != nil {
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
		record.Fields["listeners"] = listeners
	default:
		return record, fmt.Errorf("unsupported Side A event %q", event.Name)
	}
	if event.Name == "register" || event.Name == "clean_stop" || event.Name == "new_delivery_epoch" || event.Name == "reconnect" {
		answers := map[string]int{}
		for _, answer := range e.Sessions.Registrations() {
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

// stopSession stops a session, and starts it again where again says so, with the load's sends to it
// waiting meanwhile.
func (e *EventContext) stopSession(ctx context.Context, record *EventRecord, spec SessionSpec, again bool) error {
	open, err := e.load.gates.shut(ctx, spec.ID)
	if err != nil {
		return err
	}
	defer open()
	if err := e.Sessions.StopSession(ctx, spec.ID); err != nil {
		return err
	}
	e.evidence(record, "session_delete_answer", map[string]any{"session_id": spec.ID, "accepted": true})
	if !again {
		return nil
	}
	return e.Sessions.StartSession(ctx, spec)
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
	return nil
}

// prompt are those of specs whose client reads and answers each message at once: none that an
// earlier event made slow or absent, and none whose credential it revoked.
func prompt(specs []SessionSpec) []SessionSpec {
	return slices.DeleteFunc(slices.Clone(specs), func(s SessionSpec) bool {
		return s.Revoked || s.Policy.Absent || s.Policy.SlowInterval > 0
	})
}

// revokedWatch is how long revoke_credential watches for a message it sent a session after the
// session's credential was revoked.
const revokedWatch = 2 * time.Second

// revokeCredentials revokes sessions that read their messages at once, since only these show when
// the last one came. Each is sent a message on each path before its revocation, which it must
// receive, and one after them all, which it must not: a last message with nothing sent after it
// would say nothing of the revocation.
func (e *EventContext) revokeCredentials(ctx context.Context, event ScheduledEvent, record *EventRecord, own map[string]bool) error {
	count, err := eventCount(event.Params, "sessions", 1)
	if err != nil {
		return err
	}
	if e.RevokeCredential == nil || e.SendOnPaths == nil {
		return errors.New("no credential revoker")
	}
	chosen := prompt(e.SessionSpecs)
	if count > len(chosen) {
		return fmt.Errorf("event names %d sessions, and %d read their messages at once", count, len(chosen))
	}
	held, err := e.holdSpecs(ctx, chosen[:count])
	if err != nil {
		return err
	}
	defer held.release()
	type revocation struct {
		id    string
		at    time.Time
		paths map[uint64]string
		last  map[string]*time.Time
	}
	revoked := make([]*revocation, count)
	bySession := make(map[string]*revocation, count)
	for i, spec := range chosen[:count] {
		own[spec.ID] = true
		revoked[i] = &revocation{id: spec.ID, paths: map[uint64]string{}, last: map[string]*time.Time{"direct": nil, "role": nil, "topic": nil}}
		bySession[spec.ID] = revoked[i]
	}
	defer e.away(credentialRevoked(own))()
	send := func(step string) error {
		for _, r := range revoked {
			sent, err := e.SendOnPaths(ctx, r.id)
			e.evidence(record, "sent_"+step, sent)
			if err != nil {
				return fmt.Errorf("send %s on each path: %w", r.id, err)
			}
			for path, message := range sent {
				r.paths[message.StreamSeq] = path
			}
		}
		return nil
	}
	read := 0
	receive := func() (int, []float64) {
		frames := e.Sessions.Transcripts()
		for _, frame := range frames[read:] {
			r := bySession[frame.SessionID]
			if r == nil {
				continue
			}
			if path, ok := r.paths[frame.StreamSeq]; ok && (r.last[path] == nil || frame.ReceivedAt.After(*r.last[path])) {
				r.last[path] = new(frame.ReceivedAt)
			}
		}
		read = len(frames)
		missing := 0
		for _, r := range revoked {
			for _, at := range r.last {
				if at == nil {
					missing++
				}
			}
		}
		return missing, nil
	}
	if err := send("before"); err != nil {
		return err
	}
	if _, _, err := e.awaitChecks(ctx, e.now().Add(e.bound()), "messages before a revocation have no delivery", receive); err != nil {
		return err
	}
	for _, r := range revoked {
		evidence, err := e.RevokeCredential(ctx, r.id)
		record.Evidence = append(record.Evidence, evidence...)
		if err != nil {
			return err
		}
		r.at = e.now()
		i := e.specIndex(r.id)
		spec := e.SessionSpecs[i]
		spec.Revoked = true
		e.setSpec(i, spec)
	}
	if err := send("after"); err != nil {
		return err
	}
	if err := e.sleep(ctx, revokedWatch); err != nil {
		return err
	}
	receive()
	sessions := make([]map[string]any, count)
	for i, r := range revoked {
		sessions[i] = map[string]any{"session_id": r.id, "revoked_at": r.at, "last_message_by_path": r.last}
	}
	record.Fields["sessions"] = sessions
	return nil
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
	held.keep(own)
	messages, err := eventCount(event.Params, "messages_after_move", 0)
	if err != nil {
		return err
	}
	record.Fields["machine_id"], record.Fields["moved_sessions"], record.Fields["messages_after_move"] = machine, len(ids), messages
	var targets []ReplicaProcess
	var back func()
	if event.Name == "kill_delivering_replica" {
		record.Fields["instance_id"], record.Fields["killed_at"], record.Fields["next_delivery"], record.Fields["no_delivery"] = old.InstanceID, nil, LatencySummary{}, len(ids)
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
		back = e.away(serviceAway)
		if err := e.ReplicaController.SIGKILL(ctx, old); err != nil {
			return err
		}
		e.retire(old.InstanceID)
		record.Fields["killed_at"] = e.now()
		if err := e.recordWait(ctx, old, record); err != nil {
			return err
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
		back = e.away(serviceAway)
		if err := e.ReplicaController.SIGTERM(ctx, old); err != nil {
			return err
		}
		e.retire(old.InstanceID)
		record.Fields["sigterm_at"] = e.now()
		defer func() { err = errors.Join(err, e.recordWait(ctx, old, record)) }()
		targets = []ReplicaProcess{replacement}
	}
	moved := make([]SessionSpec, 0, len(ids))
	moveAt := e.now()
	for i, id := range ids {
		j := places[id]
		spec := e.SessionSpecs[j]
		spec.Listener = targets[i%len(targets)].InstanceID
		if err := connections.MoveSession(ctx, id, spec.Listener); err != nil {
			return err
		}
		e.setSpec(j, spec)
		if event.Name == "kill_delivering_replica" {
			record.Observations[i].ListenerInstance = spec.Listener
		}
		moved = append(moved, spec)
	}
	registrations, err := e.waitRegistrations(ctx, moved, moveAt)
	back()
	if event.Name == "rolling_restart" {
		unanswered, _ := timingSamples(registrations)
		record.Fields["unanswered_within_bound"] = unanswered
	}
	e.evidence(record, "moved_registration_transcripts", e.ownRegistrations(own))
	if err != nil {
		return err
	}
	if messages > 0 {
		if len(ids) == 0 || e.StoreMessages == nil {
			return errors.New("post-move messages need recipients and an independent stream observer")
		}
		readers := prompt(moved)
		if len(readers) == 0 {
			return errors.New("post-move messages need a moved session that reads its messages at once")
		}
		to := make([]string, len(readers))
		for i, spec := range readers {
			to[i] = spec.ID
		}
		stored, err := e.StoreMessages(ctx, to, messages)
		e.evidence(record, "post_move_stored", stored)
		if err != nil {
			return err
		}
		if len(stored) != messages {
			return fmt.Errorf("post-move stream stored %d messages, want %d", len(stored), messages)
		}
		for _, message := range stored {
			if !own[message.SessionID] || message.Stored.StreamSeq == 0 || message.Stored.StoredAt.Before(moveAt) {
				return errors.New("invalid post-move storage evidence")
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

func observeRegistration(observation *SessionTiming, answer RegistrationTranscript, since, through time.Time) {
	if observation == nil || answer.ListenerInstance != observation.ListenerInstance || answer.At.Before(since) || answer.At.After(through) || answer.Status/100 != 2 || answer.Err != "" {
		return
	}
	if observation.ObservedAt == nil || answer.At.Before(*observation.ObservedAt) {
		observation.ObservedAt = new(answer.At)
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

func scheduleTopics(count int) []string {
	topics := make([]string, count)
	for i := range topics {
		topics[i] = scheduleTopic(i)
	}
	return topics
}

func scheduleTopic(n int) string {
	return fmt.Sprintf("notifications.load.topic.%d", n)
}

const scheduleSessionPrefix = "load-session-"

func scheduleSessionID(n int) string {
	return fmt.Sprintf(scheduleSessionPrefix+"%08d", n)
}

func scheduleRoleID(n int) string {
	return fmt.Sprintf("load-role-%d", n)
}
