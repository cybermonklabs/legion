package envoyload

import (
	"cmp"
	"context"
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

// completeKillTimings selects each recipient's FIRST post-kill frame by receive time, not
// transcript append order, stream sequence or the post-move stored subset. At step end it runs
// again over the step's whole transcript, excluding frames received after that boundary.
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

var eventMakers = struct {
	sync.RWMutex
	makers     map[string]EventMaker
	kinds      map[string]string
	preKill    []PreKillHook
	preSIGTERM []PreSIGTERMHook
	bracket    []EventBracketHook
}{makers: make(map[string]EventMaker), kinds: make(map[string]string)}

func RegisterEventMaker(name, kind string, maker EventMaker) {
	eventMakers.Lock()
	defer eventMakers.Unlock()
	if name == "" || kind == "" || maker == nil || eventMakers.makers[name] != nil {
		panic("event maker: empty or duplicate registration: " + name)
	}
	eventMakers.makers[name], eventMakers.kinds[name] = maker, kind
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

// EventContext belongs to one serial driver. Transports and independent stream
// observations are injected; makers never require a concrete Sessions driver.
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
	RevokeCredential  func(context.Context, string) ([]EventEvidence, error)
	SendNoJSRequests  func(context.Context, float64) (NoJSRequests, error)
	Faults            *FaultContext
	Probe             ProbeControl
	// Native is a native run's own makers' context (workload_native.go), nil on the listener:
	// kill_delivering_replica kills a fanoutproto replica, and reconnect_all reads mailboxes.
	Native      *nativeEventContext
	retired     map[string]bool
	nextSession int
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

// newEvidence is the evidence entry of kind at at: value as JSON, or its encoding error where JSON
// cannot encode it.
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

// markFailed sets err, where it is not nil, as record's error, and turns a made record failed.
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

// runMaker runs event's registered maker alone, inside no bracket hook, and answers a failed
// record naming the missing maker where none is registered. A planted fault calls it for a maker
// it uses as part of its own stage (count_at_send's absent_recipients when it arms), which is no
// event of the step, so no bracket hook runs around it.
func runMaker(ctx context.Context, e *EventContext, event ScheduledEvent) (EventRecord, error) {
	maker, ok := LookupEventMaker(event.Name)
	if !ok {
		return finishEvent(e, beginEvent(e, event), fmt.Errorf("no maker for %q", event.Name))
	}
	return maker(ctx, e, event)
}

// bracketed is inner run inside hook. The run hook is given calls inner at most once: a second
// call, or a call after hook returned, runs nothing and answers an error. Its result is the record
// inner answered, with what hook appended to its evidence, and inner's error, which hook cannot
// drop: an error of hook's own is joined to it, as is a second call's. A hook that returns
// without calling run fails the event, which records that its maker never ran; one that returns a
// record other than inner's has inner's kept in its place, and fails the event.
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

// keptRecord reports whether got is want with evidence appended, as a bracket hook returns the
// record run answered it.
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
	out := make([]ReplicaProcess, 0, len(e.Replicas))
	for _, replica := range e.Replicas {
		if !e.retired[replica.InstanceID] {
			out = append(out, replica)
		}
	}
	return out
}
func (e *EventContext) retire(instance string) {
	if e.retired == nil {
		e.retired = map[string]bool{}
	}
	e.retired[instance] = true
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

// sideAEventNames are the events of side A's catalogue, each recorded under events.<name>, in the
// order the judge reads them.
var sideAEventNames = []string{
	"register", "clean_stop", "new_delivery_epoch", "reconnect", "reconnect_all", "slow_recipients", "absent_recipients",
	"kill_delivering_replica", "rolling_restart", "kill_nats_server", "revoke_credential", "nojs_requests", "run_end_stop",
}

func init() {
	for _, name := range sideAEventNames {
		maker := EventMaker(makeSideAEvent)
		if name == "nojs_requests" {
			maker = makeNoJSRequests
		}
		RegisterEventMaker(name, "event", maker)
	}
}

// makeNoJSRequests is the maker of nojs_requests: JetStream API requests from NOJS, an
// account without JetStream, at share of the step's calls. The audit tallies their advisories
// apart from the comparison with api.total. The run needs audit.nojs: true for the user.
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
	// own is the sessions the event acts on through the driver, whose registrations and frames its
	// evidence keeps (ownRegistrations, ownFrames); kill_nats_server and run_end_stop act on none.
	// nil keeps every session's, for reconnect_all, which acts on all of them.
	own := map[string]bool{}
	switch event.Name {
	case "kill_delivering_replica", "rolling_restart":
		if e.Native != nil && event.Name == "kill_delivering_replica" {
			err = e.Native.killDeliveringReplica(ctx, e, event, &record)
			break
		}
		err = e.moveReplica(ctx, event, &record, own)
	case "reconnect_all":
		own = nil
		if e.Native != nil {
			err = e.Native.reconnectAll(ctx, e, &record)
			break
		}
		replicas := e.liveReplicas()
		if len(replicas) < 2 {
			return record, errors.New("reconnect_all needs two live replicas")
		}
		// Close every connection before opening any replacement connection.
		connections, ok := e.Sessions.(SessionConnections)
		if !ok {
			return record, errors.New("reconnect_all needs connection-only session moves")
		}
		moved := make([]SessionSpec, len(e.SessionSpecs))
		for i, spec := range e.SessionSpecs {
			index := slices.IndexFunc(replicas, func(r ReplicaProcess) bool { return r.InstanceID == spec.Listener })
			if index < 0 {
				return record, fmt.Errorf("session %s has no live replica", spec.ID)
			}
			spec.Listener = replicas[(index+1)%len(replicas)].InstanceID
			moved[i] = spec
		}
		// Retain identities and nulls even when a disconnect or move fails partway through.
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
			e.SessionSpecs[i] = spec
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
			spec := SessionSpec{ID: id, Listener: replicas[(e.nextSession-1)%len(replicas)].InstanceID, Policy: AnswerPolicy{ReceivedShare: 1}}
			if err = e.Sessions.StartSession(ctx, spec); err != nil {
				return record, err
			}
			e.SessionSpecs = append(e.SessionSpecs, spec)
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
		for i := range count {
			own[e.SessionSpecs[i].ID] = true
			policy := e.SessionSpecs[i].Policy
			if event.Name == "slow_recipients" {
				policy.SlowInterval = SlowRecipientInterval
			} else {
				policy.Absent = true
			}
			if err = e.Sessions.SetAnswerPolicy(e.SessionSpecs[i].ID, policy); err != nil {
				return record, err
			}
			e.SessionSpecs[i].Policy = policy
		}
		record.Fields["share"], record.Fields["sessions"] = share, count
		if event.Name == "slow_recipients" {
			record.Fields["receipt_interval_s"] = SlowRecipientInterval.Seconds()
		}
	case "clean_stop", "new_delivery_epoch", "reconnect", "revoke_credential":
		var count int
		count, err = eventCount(event.Params, "sessions", 1)
		if err != nil {
			return record, err
		}
		if count > len(e.SessionSpecs) {
			return record, errors.New("event names more sessions than are running")
		}
		selected := slices.Clone(e.SessionSpecs[:count])
		revoked := make([]map[string]any, 0, count)
		for _, spec := range selected {
			own[spec.ID] = true
			if event.Name == "revoke_credential" {
				if e.RevokeCredential == nil {
					return record, errors.New("no credential revoker")
				}
				var evidence []EventEvidence
				evidence, err = e.RevokeCredential(ctx, spec.ID)
				record.Evidence = append(record.Evidence, evidence...)
				if err != nil {
					return record, err
				}
				last := map[string]*time.Time{"direct": nil, "role": nil, "topic": nil}
				for _, frame := range e.Sessions.Transcripts() {
					if frame.SessionID != spec.ID {
						continue
					}
					path := "topic"
					if strings.Contains(frame.Subject, ".agent.") {
						path = "direct"
					}
					if strings.Contains(frame.Subject, ".role.") {
						path = "role"
					}
					at := frame.ReceivedAt
					if last[path] == nil || at.After(*last[path]) {
						last[path] = &at
					}
				}
				revoked = append(revoked, map[string]any{"session_id": spec.ID, "revoked_at": e.now(), "last_message_by_path": last})
				continue
			}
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
			// A fresh StartSession creates a fresh delivery epoch and connection.
			if err = e.Sessions.StopSession(ctx, spec.ID); err != nil {
				return record, err
			}
			e.evidence(&record, "session_delete_answer", map[string]any{"session_id": spec.ID, "accepted": true})
			if event.Name != "clean_stop" {
				if err = e.Sessions.StartSession(ctx, spec); err != nil {
					return record, err
				}
			}
		}
		if event.Name == "clean_stop" {
			e.SessionSpecs = e.SessionSpecs[count:]
		}
		if event.Name == "revoke_credential" {
			record.Fields["sessions"] = revoked
		} else {
			record.Fields["sessions"] = count
		}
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

// moveReplica moves the sessions of the replica the event names to the replicas that take them, and
// adds the id of each session it moves to own.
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
	ids, err := e.ReplicaController.AssignedSessions(ctx, old)
	if err != nil {
		return err
	}
	// The controller's assignment must match the driver's population exactly. places is each
	// session's place in the population, the first where an id is twice; the move adds, drops and
	// reorders no spec, so the moves below read the same places.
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
	messages, err := eventCount(event.Params, "messages_after_move", 0)
	if err != nil {
		return err
	}
	record.Fields["machine_id"], record.Fields["moved_sessions"], record.Fields["messages_after_move"] = machine, len(ids), messages
	var targets []ReplicaProcess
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
		e.Replicas = append(e.Replicas, replacement)
		if err := e.ReplicaController.WaitReady(ctx, replacement); err != nil {
			return err
		}
		record.Fields["new_ready_at"] = e.now()
		e.evidence(record, "v1_ready", replacement)
		if err := e.runTerminationHooks(ctx, old, false); err != nil {
			return err
		}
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
		e.SessionSpecs[j] = spec
		if event.Name == "kill_delivering_replica" {
			record.Observations[i].ListenerInstance = spec.Listener
		}
		moved = append(moved, spec)
	}
	registrations, err := e.waitRegistrations(ctx, moved, moveAt)
	if event.Name == "rolling_restart" {
		unanswered, _ := timingSamples(registrations)
		record.Fields["unanswered_within_bound"] = unanswered
	}
	e.evidence(record, "moved_registration_transcripts", e.ownRegistrations(own))
	if err != nil {
		return err
	}
	// Registration, not a delivery frame, gates the first post-move store.
	if messages > 0 {
		if len(ids) == 0 || e.StoreMessages == nil {
			return errors.New("post-move messages need recipients and an independent stream observer")
		}
		stored, err := e.StoreMessages(ctx, ids, messages)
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

// ownRegistrations is the step's registration answers of the sessions in own, in their order, from
// the step's start: what an event's evidence keeps of them. A nil own keeps every session's.
func (e *EventContext) ownRegistrations(own map[string]bool) []RegistrationTranscript {
	return sessionRecords(e.Sessions.Registrations(), own, func(r RegistrationTranscript) string { return r.SessionID })
}

// ownFrames is the step's frames of the sessions in own, as ownRegistrations is of their answers.
func (e *EventContext) ownFrames(own map[string]bool) []FrameTranscript {
	return sessionRecords(e.Sessions.Transcripts(), own, func(f FrameTranscript) string { return f.SessionID })
}

// sessionRecords is the records of all whose session is in own, in their order; a nil own keeps all.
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

// waitRegistrations retains each moved session's first successful registration at its new
// listener, or a null observation through the settle bound or early failure. It reads only the
// answers past the last check, and returns those same observations to the event's summary.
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

// waitMovedFrames waits until each of messages has a frame at its session's new listener (the first
// of moved with its id, none where moved has no such session), at or after its storage and within
// the settle bound, and answers how many have none and the latency from storage of each one's first
// such frame, in messages' order. As in waitRegistrations, each check reads only the new frames.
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

// awaitChecks runs check every 10ms until it finds none missing or deadline passes, and answers its
// last count of those missing and the latencies it found; missing ones at the deadline are an error
// that names them as what.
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

// firstLatencies is how many keys found does not mark, and the latency of each marked one, in key
// order.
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

// ScheduleRunOptions supplies only the operations outside Sessions. A schedule
// naming one of these operations without its executor fails rather than omits it.
type ScheduleRunOptions struct {
	Events      *EventContext
	Webhook     func(context.Context, ProfileWebhook) error
	QuestionMap func(context.Context) error
	BindRole    func(context.Context, string, string) error
	// Message executes one stored message with all its resolved recipients.
	// It is required for service-durable and other non-session recipients.
	Message func(context.Context, ProfileMessage) error
	// StartConcurrency bounds parallel initial session starts and role binds
	// when greater than 1. Zero or 1 runs them sequentially.
	StartConcurrency int
	// ScheduleStarted, where set, is called with the time the schedule's clock starts: once every
	// initial session has started and every role is bound. Each operation runs at that time plus
	// its offset, so a phase's steady window is measured from it.
	ScheduleStarted func(time.Time)
	// BeforeClock, where set, is called once every initial session has started and every role is
	// bound, before the schedule's clock starts: a planted fault is armed there, before the first
	// operation. Its error ends the schedule before any operation runs.
	BeforeClock func(context.Context) error
	// Acts are more operations of the schedule, each run at its offset in stable order with the
	// others. An act outside [0, Duration) is refused as any operation is.
	Acts []ScheduleAct
	// Registrations, where set, is the open loop a run's step issues the schedule's registrations
	// through (offeredLoop, README "Offered load"): each at its instant, awaiting none before it,
	// named by its session and offset; the step waits for the loop after the schedule. Nil
	// registers each in turn, as a schedule on a test clock, whose sleeps pass no time, does.
	Registrations *offeredLoop
}

// ScheduleAct is one operation a caller adds to a schedule: Run runs at the offset At.
type ScheduleAct struct {
	At  time.Duration
	Run func(context.Context) error
}

// RunScheduleOnSessions merges all schedule operations and events stably by
// offset. The seed has already resolved every draw in BuildSchedule.
func RunScheduleOnSessions(ctx context.Context, sched Schedule, sessions Sessions, events []ScheduledEvent, options ...ScheduleRunOptions) ([]EventRecord, error) {
	var opts ScheduleRunOptions
	if len(options) > 1 {
		return nil, errors.New("schedule: more than one options value")
	}
	if len(options) == 1 {
		opts = options[0]
	}
	e := opts.Events
	if e == nil {
		e = &EventContext{}
	}
	e.Sessions = sessions
	if sessions == nil {
		return nil, errors.New("schedule: no sessions driver")
	}
	if sched.Seed == 0 || sched.Duration <= 0 {
		return nil, errors.New("schedule: seed and duration are required")
	}
	replicas := e.liveReplicas()
	if len(replicas) == 0 {
		return nil, errors.New("schedule: no session assignment replicas")
	}
	ids := make(map[int]string, len(sched.Sessions))
	specs := make([]SessionSpec, len(sched.Sessions))
	for i, session := range sched.Sessions {
		id := scheduleSessionID(session.ID)
		ids[session.ID] = id
		policy := AnswerPolicy{ReceivedShare: 1}
		switch session.AnswerPolicy {
		case "", bus.RelayReplyReceived:
		case bus.RelayReplyProgress:
			policy = AnswerPolicy{ProgressShare: 1}
		case bus.RelayReplyDone:
			policy = AnswerPolicy{DoneShare: 1}
		case bus.RelayReplyNak:
			policy = AnswerPolicy{NakShare: 1}
		case "slow":
			policy.SlowInterval = SlowRecipientInterval
		case "absent":
			policy.Absent = true
		case "silent":
			policy.Silent = true
		default:
			return nil, fmt.Errorf("schedule: unknown answer policy %q", session.AnswerPolicy)
		}
		specs[i] = SessionSpec{ID: id, Listener: replicas[i%len(replicas)].InstanceID, Policy: policy, RegistrationInterval: session.RegistrationInterval, Topics: scheduleTopics(session.Topics)}
	}
	if len(sched.Roles) > 0 && opts.BindRole == nil {
		return nil, errors.New("schedule: roles need a role-binding executor")
	}
	if err := runBounded(ctx, len(specs), opts.StartConcurrency, func(i int) error {
		return sessions.StartSession(ctx, specs[i])
	}); err != nil {
		return nil, err
	}
	e.SessionSpecs = append(e.SessionSpecs, specs...)
	if err := runBounded(ctx, len(sched.Roles), opts.StartConcurrency, func(i int) error {
		role := sched.Roles[i]
		return opts.BindRole(ctx, scheduleRoleID(role.ID), ids[role.Session])
	}); err != nil {
		return nil, err
	}
	type action struct {
		at  time.Duration
		run func() error
	}
	var actions []action
	var records []EventRecord
	// start is when the schedule's clock starts, which each registration's instant counts from.
	var start time.Time
	for _, registration := range sched.Registrations {
		actions = append(actions, action{registration.At, func() error {
			id := ids[registration.Session]
			topics := scheduleTopics(registration.Topics)
			if index := e.specIndex(id); index >= 0 {
				e.SessionSpecs[index].Topics = topics
			}
			follow := func(ctx context.Context) error { return sessions.FollowTopics(ctx, id, topics) }
			if opts.Registrations == nil {
				return follow(ctx)
			}
			return opts.Registrations.offer(ctx, start.Add(registration.At), fmt.Sprintf("registration of %s at %s", id, registration.At), follow)
		}})
	}
	for _, churn := range sched.Churn {
		actions = append(actions, action{churn.At, func() error {
			id := ids[churn.Session]
			index := e.specIndex(id)
			if index < 0 {
				return fmt.Errorf("schedule: churn session %d is absent", churn.Session)
			}
			if err := sessions.StopSession(ctx, id); err != nil {
				return err
			}
			return sessions.StartSession(ctx, e.SessionSpecs[index])
		}})
	}
	sender := func() string {
		if len(e.SessionSpecs) == 0 {
			return ""
		}
		return e.SessionSpecs[0].ID
	}
	for i, message := range sched.Messages {
		actions = append(actions, action{message.At, func() error {
			if opts.Message != nil {
				return opts.Message(ctx, message)
			}
			text := fmt.Sprintf("load seed=%d message=%d family=%s", sched.Seed, i, message.Family)
			for _, group := range message.Recipients {
				for _, recipient := range group.IDs {
					var err error
					switch group.Kind {
					case RecipientSession, "direct", "agent":
						err = sessions.SendDirect(ctx, sender(), ids[recipient], text)
					case RecipientRole, "role_holder":
						err = sessions.SendRole(ctx, sender(), scheduleRoleID(recipient), text)
					case "topic":
						err = sessions.PublishTopic(ctx, sender(), scheduleTopic(recipient), text)
					default:
						return fmt.Errorf("schedule: recipient kind %q needs an executor", group.Kind)
					}
					if err != nil {
						return err
					}
				}
			}
			if len(message.Recipients) == 0 {
				return sessions.PublishTopic(ctx, sender(), "notifications."+message.Family+".load", text)
			}
			return nil
		}})
	}
	for _, send := range sched.RoleSends {
		actions = append(actions, action{send.At, func() error {
			return sessions.SendRole(ctx, sender(), scheduleRoleID(send.Role), "scheduled role send")
		}})
	}
	for _, webhook := range sched.Webhooks {
		actions = append(actions, action{webhook.At, func() error {
			if opts.Webhook == nil {
				return errors.New("schedule: no webhook executor")
			}
			return opts.Webhook(ctx, webhook)
		}})
	}
	for _, at := range sched.QuestionMaps {
		actions = append(actions, action{at, func() error {
			if opts.QuestionMap == nil {
				return errors.New("schedule: no question-map executor")
			}
			return opts.QuestionMap(ctx)
		}})
	}
	for _, event := range events {
		actions = append(actions, action{event.At, func() error { record, err := RunEvent(ctx, e, event); records = append(records, record); return err }})
	}
	for _, act := range opts.Acts {
		if act.Run == nil {
			return nil, errors.New("schedule: an act has nothing to run")
		}
		actions = append(actions, action{act.At, func() error { return act.Run(ctx) }})
	}
	slices.SortStableFunc(actions, func(a, b action) int { return cmp.Compare(a.at, b.at) })
	if opts.BeforeClock != nil {
		if err := opts.BeforeClock(ctx); err != nil {
			return nil, err
		}
	}
	start = e.now()
	if opts.ScheduleStarted != nil {
		opts.ScheduleStarted(start.UTC())
	}
	for _, action := range actions {
		if action.at < 0 || action.at >= sched.Duration {
			return records, errors.New("schedule: operation outside duration")
		}
		if err := e.sleep(ctx, start.Add(action.at).Sub(e.now())); err != nil {
			return records, err
		}
		if err := action.run(); err != nil {
			return records, err
		}
	}
	return records, e.sleep(ctx, start.Add(sched.Duration).Sub(e.now()))
}

// runBounded runs fn for each of 0 to n-1, at most workers of them at once, and one after another
// where workers is 1 or less. The first error stops the rest: no fn starts after it, those running
// end, and it is the answer; where ctx ends first, its error is.
func runBounded(ctx context.Context, n, workers int, fn func(int) error) error {
	if n == 0 {
		return nil
	}
	workers = min(max(workers, 1), n)
	if workers == 1 {
		for i := range n {
			if err := fn(i); err != nil {
				return err
			}
		}
		return nil
	}
	work, cancel := context.WithCancel(ctx)
	defer cancel()
	next := make(chan int, n)
	for i := range n {
		next <- i
	}
	close(next)
	var (
		mu       sync.Mutex
		firstErr error
		running  sync.WaitGroup
	)
	for range workers {
		running.Go(func() {
			for i := range next {
				if work.Err() != nil {
					return
				}
				if err := fn(i); err != nil {
					mu.Lock()
					if firstErr == nil {
						firstErr = err
						cancel()
					}
					mu.Unlock()
					return
				}
			}
		})
	}
	running.Wait()
	if firstErr == nil {
		return ctx.Err()
	}
	return firstErr
}

func scheduleTopics(count int) []string {
	topics := make([]string, count)
	for i := range topics {
		topics[i] = scheduleTopic(i)
	}
	return topics
}

// scheduleTopic is the subject of the schedule's topic n.
func scheduleTopic(n int) string {
	return fmt.Sprintf("notifications.load.topic.%d", n)
}

// scheduleSessionPrefix begins the id of each session a schedule names (scheduleSessionID).
const scheduleSessionPrefix = "load-session-"

// scheduleSessionID is the id of the schedule's session n.
func scheduleSessionID(n int) string {
	return fmt.Sprintf(scheduleSessionPrefix+"%08d", n)
}

// scheduleRoleID is the name of the schedule's role n.
func scheduleRoleID(n int) string {
	return fmt.Sprintf("load-role-%d", n)
}
