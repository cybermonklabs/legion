package roleepoch_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/modelreplay"
	"github.com/sjawhar/envoy/rolelease"
)

const lcMain = "tests/models/role-epoch/lease_control_schedules.qnt"

// lcOpenLimit is the model's CONTROL_OPEN_LIMIT.
const lcOpenLimit = 2

type lcExecutor struct{ Kind, Identity, Instance string }
type lcBinding struct {
	Kind                                         string
	Owner, Scope, Role, Command, Digest, Attempt int64
}
type lcRecord struct {
	Binding             lcBinding
	State               string
	Dispatched, Started int64
	Executor            lcExecutor
	Result, ClosedBy    int64
}
type lcHead struct {
	Present                          bool
	Closed, Open, Clearing, Reopened int64
}
type lcOperation struct {
	Executor lcExecutor
	Ended    bool
	Clears   int64
}
type lcKeys struct {
	Records    map[int64]lcRecord
	Head       lcHead
	Operations map[int64]lcOperation
	Stages     map[int64]lcStage
}
type lcStage struct {
	Activation int64
	Close      string
	Admission  int64
}
type lcDecided struct{ ID, Admission, Activation int64 }
type lcEvent struct {
	Name              string
	ID                int64
	Answer            string
	Request           lcBinding
	Executor, Carried lcExecutor
	Attempt, Result   int64
	Won, Stale, Held  bool
	Activation        int64
}
type lcState struct {
	Keys                     map[int64]lcKeys
	Tick                     int64
	Bound                    map[int64]lcBinding
	Dispatches, Starts, Acts map[int64]int64
	Known                    map[int64]int64
	Ready, Lost              []int64
	Admissions               map[int64]int64
	Movers                   []int64
	Committed                int64
	Decided                  []lcDecided
	Event                    lcEvent
}
type lcTraceState struct {
	decodedState
	Controls lcState
}

func lcDecode(t testing.TB, trace modelreplay.Trace) []lcTraceState {
	t.Helper()
	states := make([]lcTraceState, len(trace.States))
	for k, state := range trace.States {
		vars := make(map[string]any, len(state.Vars))
		for name, value := range state.Vars {
			v, err := plain(value)
			if err != nil {
				t.Fatal(err)
			}
			vars[name] = v
		}
		value, ok := vars["controls"]
		if !ok {
			t.Fatalf("%s state %d has no controls", trace.Name, k)
		}
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&states[k].Controls); err != nil {
			t.Fatal(err)
		}
		delete(vars, "controls")
		data, err = json.Marshal(vars)
		if err != nil {
			t.Fatal(err)
		}
		decoder = json.NewDecoder(bytes.NewReader(data))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&states[k].modelState); err != nil {
			t.Fatal(err)
		}
		states[k].index = state.Index
	}
	return states
}

var lcProperties = []string{
	"controlActsAtMostOnce", "controlClaimsHaveOneWinner", "controlKnownResultReplays", "controlUncertainNeverRunsAgain",
	"controlOnlyTheWinnerResolves", "controlReuseHasNoEffect", "controlNoStartUnderActivation", "controlHeadCountsOperations",
	"controlMoveDecidesEachOpenId", "controlClosesWhatItDecided",
}

func (r lcRecord) open() bool {
	return r.ClosedBy == 0 && slices.Contains([]string{"admitted", "dispatched", "started"}, r.State)
}

func lcProperty(s lcState, generation int64, name string) bool {
	keys, event := s.Keys[generation], s.Event
	switch name {
	case "controlActsAtMostOnce":
		return s.Acts[1] <= 1 && s.Acts[2] <= 1
	case "controlClaimsHaveOneWinner":
		for _, id := range []int64{1, 2} {
			if s.Dispatches[id] > 1 || s.Starts[id] > s.Dispatches[id] || s.Acts[id] != 0 && s.Starts[id] != 1 {
				return false
			}
		}
	case "controlKnownResultReplays":
		for id, result := range s.Known {
			if r, found := keys.Records[id]; !found || r.State != "done" || r.Result != result {
				return false
			}
		}
		if result, known := s.Known[event.ID]; event.Name == "retry" && known && event.Request == s.Bound[event.ID] {
			return event.Answer == "result" && event.Result == result
		}
	case "controlUncertainNeverRunsAgain":
		for _, id := range []int64{1, 2} {
			if _, known := s.Known[id]; s.Starts[id] > 0 && !known {
				if s.Starts[id] != 1 || !slices.Contains([]string{"started", "effect_unknown"}, keys.Records[id].State) {
					return false
				}
				if event.Name == "retry" && event.ID == id && event.Request == s.Bound[id] && event.Answer != "effect_unknown" {
					return false
				}
			}
		}
	case "controlOnlyTheWinnerResolves":
		if event.Name == "result" && event.Won {
			r := keys.Records[event.ID]
			return event.Executor == r.Executor && event.Carried == r.Executor && event.Attempt == r.Binding.Attempt
		}
	case "controlReuseHasNoEffect":
		for id, r := range keys.Records {
			if r.Binding != s.Bound[id] {
				return false
			}
		}
		return event.Name != "retry" || event.Request == s.Bound[event.ID] || event.Answer == "reuse"
	case "controlNoStartUnderActivation":
		return !event.Held || event.Name == "start" && !event.Won
	case "controlHeadCountsOperations":
		count := len(keys.Operations)
		_, reset := keys.Operations[3]
		if reset {
			count--
		}
		return keys.Head.Open == int64(count) && (keys.Head.Clearing == 3) == reset
	case "controlMoveDecidesEachOpenId":
		if event.Name == "commit" && event.Answer == "active" {
			for id, r := range keys.Records {
				if r.open() && !slices.Contains(s.Decided, lcDecided{id, s.Admissions[id], s.Committed}) {
					return false
				}
			}
		}
	case "controlClosesWhatItDecided":
		for id, r := range keys.Records {
			if r.ClosedBy != 0 && !slices.Contains(s.Decided, lcDecided{id, s.Admissions[id], r.ClosedBy}) {
				return false
			}
		}
	default:
		panic("unknown CONTROL property " + name)
	}
	return true
}

func lcCheck(t testing.TB, states []lcTraceState) {
	t.Helper()
	for k, s := range states {
		for _, property := range lcProperties {
			if !lcProperty(s.Controls, s.World.Object.Generation, property) {
				t.Fatalf("state %d: %s failed", k, property)
			}
		}
	}
}

var requiredControls = []string{
	"oneDispatchAndOneStartWinTest", "knownResultReplaysTest", "lostAnswerFreezesTheIdTest", "crashBeforeTheActFreezesTheIdTest",
	"lateResultBesideItsKeyTest", "lateResultAfterAResetTest", "lateResultBeforeTheResetsResultTest", "lateResultAfterAGenerationMoveTest",
	"runningOperationsResultAfterAGenerationMoveTest", "losingStartResolvesNothingTest", "boundIdRefusesReuseTest",
	"moveClosesAnIdThatNeverStartedTest", "moveClosesAWonStartUncertainTest", "resultBeforeTheCloseStaysTest", "abortOpensTheHeadTest", "idsFreezeAcrossMovesTest",
	"startsWaitForAResetAndAPlaceTest", "secondResetHoldsTheDrainTest", "moveAdmitsNoIdTest", "abortedMoveClosesNothingTest", "lateMoveClosesNoRetryTest", "retryAfterALostLeaseTest",
}

func TestTheRoleEpochCodeFollowsTheOneHolderModelControlSchedules(t *testing.T) {
	traces := modelreplay.Quint(t).Schedules(t, modelreplay.ScheduleOptions{Main: lcMain, Seed: modelSeed})
	traces = slices.DeleteFunc(traces, func(trace modelreplay.Trace) bool { return strings.HasPrefix(trace.Name, "R::") })
	if missing := missingSchedules(traces, requiredControls); len(missing) > 0 {
		t.Fatalf("no schedule of the model replays %v", missing)
	}
	for _, trace := range traces {
		t.Run(trace.Name, func(t *testing.T) {
			states := lcDecode(t, trace)
			lcCheck(t, states)
			if err := lcReplay(states, lcReal()); err != nil {
				t.Fatal(err)
			}
		})
	}
	t.Run("planted-adapter-faults", func(t *testing.T) {
		closeWithout := func(kind rolelease.Kind) func(*lcImpl) {
			return func(i *lcImpl) {
				i.close = func(key string, read rolelease.Entry, apply rolelease.MoveApply) (*rolelease.Batch, error) {
					b, err := rolelease.ApplyMoveControl(key, read, apply)
					lcOmit(b, kind, false)
					return b, err
				}
			}
		}
		faults := []struct {
			name, schedule, want string
			change               func(*lcImpl)
		}{
			{"start-without-record", "oneDispatchAndOneStartWinTest", "record", func(i *lcImpl) {
				i.start = func(in rolelease.ControlStart) (rolelease.Batch, error) {
					b, e := rolelease.DecideControlStart(in)
					lcOmit(&b, rolelease.KindAdmission, false)
					return b, e
				}
			}},
			{"result-without-operation-delete", "knownResultReplaysTest", "operation", func(i *lcImpl) {
				i.result = func(in rolelease.ControlResultInput) (rolelease.ControlResultDecision, error) {
					d, e := rolelease.DecideControlResult(in)
					lcOmit(d.Batch, rolelease.KindControlOperation, true)
					return d, e
				}
			}},
			{"result-without-head", "knownResultReplaysTest", "head", func(i *lcImpl) {
				i.result = func(in rolelease.ControlResultInput) (rolelease.ControlResultDecision, error) {
					d, e := rolelease.DecideControlResult(in)
					lcOmit(d.Batch, rolelease.KindControlHead, false)
					return d, e
				}
			}},
			{"started-retry-invents-certainty", "crashBeforeTheActFreezesTheIdTest", "answer", func(i *lcImpl) {
				i.replay = func(r rolelease.ControlRecord) rolelease.ControlReplay {
					if r.State == rolelease.ControlStarted {
						return rolelease.ControlReplay{Step: rolelease.ControlStepResult, Result: "invented"}
					}
					return rolelease.ReplayControl(r)
				}
			}},
			{"close-keeps-its-decision", "moveClosesAnIdThatNeverStartedTest", "decision", closeWithout(rolelease.KindMoveDecision)},
			{"close-with-no-condition-on-the-lease", "moveClosesAnIdThatNeverStartedTest", "a write of the key", closeWithout(rolelease.KindLease)},
		}
		for _, fault := range faults {
			t.Run(fault.name, func(t *testing.T) {
				for _, trace := range traces {
					if trace.Name != fault.schedule {
						continue
					}
					impl := lcReal()
					fault.change(&impl)
					err := lcReplay(lcDecode(t, trace), impl)
					if err == nil || !strings.Contains(err.Error(), fault.want) {
						t.Fatalf("adapter fault not caught by %s comparison: %v", fault.want, err)
					}
					t.Logf("planted adapter fault rejected: %v", err)
					return
				}
				t.Fatal("fault's schedule missing")
			})
		}
	})
}

func TestTheRoleEpochCodeFollowsTheOneHolderModelControlSample(t *testing.T) {
	traces := modelreplay.Quint(t).Run(t, modelreplay.RunOptions{
		Main: readModelEntry(t, repositoryRoot(t)).Main, Module: focusModule("control"), Seed: leaseReplaySeed, Traces: leaseReplayTraces, Samples: leaseReplayTraces, Steps: replaySteps,
	})
	reached := map[string]int{}
	for _, trace := range traces {
		states := lcDecode(t, trace)
		lcCheck(t, states)
		for _, s := range states[1:] {
			reached[s.Controls.Event.Name+"/"+s.Controls.Event.Answer]++
		}
		if err := lcReplay(states, lcReal()); err != nil {
			t.Fatalf("%s: %v", trace.Name, err)
		}
	}
	for _, pair := range []string{"admit/admitted", "dispatch/won", "start/won", "act/ran", "result/result", "retry/effect_unknown", "generation/copied", "loss/copied", "prepare/activating", "drain/drained", "stage/staged", "commit/active", "commit/undecided", "close/never_executed"} {
		if reached[pair] == 0 {
			t.Errorf("sample never reached %s", pair)
		}
	}
	t.Logf("replayed %d CONTROL traces; outcomes %v", len(traces), reached)
}

func lcID(id int64) string { return fmt.Sprintf("control-%d", id) }
func lcKey(g, id int64) string {
	return fmt.Sprintf("adm.%d.%s", g, rolelease.ControlKeyHash(lcID(id)))
}
func lcHeadKey(g int64) string { return fmt.Sprintf("ctl.%d.%s", g, lrRole) }
func lcOpKey(g, id int64) string {
	operation := rolelease.ControlKeyHash(lcID(id))
	if id == 3 {
		operation = fmt.Sprintf("%032x", id)
	}
	return lcHeadKey(g) + "." + operation
}
func lcStageKey(g, id int64) string {
	return fmt.Sprintf("kdec.%d.%s.%s", g, lrRole, rolelease.ControlKeyHash(lcID(id)))
}
func lcRequest(id int64, b lcBinding) rolelease.ControlRequest {
	command := fmt.Sprintf(`{"verb":"read","argument":%d}`, b.Command)
	digest := rolelease.ControlCommandDigest(command)
	if b.Digest != b.Command {
		digest = rolelease.ControlCommandDigest("another-command")
	}
	role := lrRole
	if b.Role != 1 {
		role = "another-role"
	}
	scope := []string{"ALPHA"}
	if b.Scope != 1 {
		scope = []string{"BRAVO"}
	}
	return rolelease.ControlRequest{ID: lcID(id), Command: command, Digest: digest,
		Owner: rolelease.SendingCaller{Kind: rolelease.CallerOperator, Identity: fmt.Sprintf("owner-%d", b.Owner)},
		Scope: scope, Role: role, AttemptID: fmt.Sprintf("attempt-%d", b.Attempt)}
}
func lcIdentity(e lcExecutor) rolelease.ExecutorIdentity {
	return rolelease.ExecutorIdentity{Kind: rolelease.CallerKind(e.Kind), Identity: e.Identity, Process: e.Instance}
}
func lcCaller(e lcExecutor) rolelease.VerifiedCaller {
	return rolelease.VerifiedCaller{Kind: rolelease.CallerKind(e.Kind), Identity: e.Identity, Process: "verified-process-not-stated-instance"}
}
func lcResult(result int64) string {
	if result == 0 {
		return ""
	}
	return fmt.Sprintf("real-result-%d", result)
}

type lcImpl struct {
	start  func(rolelease.ControlStart) (rolelease.Batch, error)
	result func(rolelease.ControlResultInput) (rolelease.ControlResultDecision, error)
	replay func(rolelease.ControlRecord) rolelease.ControlReplay
	close  func(string, rolelease.Entry, rolelease.MoveApply) (*rolelease.Batch, error)
}

func lcReal() lcImpl {
	return lcImpl{rolelease.DecideControlStart, rolelease.DecideControlResult, rolelease.ReplayControl, rolelease.ApplyMoveControl}
}
func lcOmit(batch *rolelease.Batch, kind rolelease.Kind, deleted bool) {
	if batch == nil {
		return
	}
	batch.Ops = slices.DeleteFunc(slices.Clone(batch.Ops), func(op rolelease.KeyOp) bool {
		info, err := rolelease.ParseKey(op.Key)
		return err == nil && info.Kind == kind && (!deleted || op.Op == rolelease.OpDelete)
	})
}

type lcWorld struct {
	*lrWorld
	impl     lcImpl
	controls []lcState
	acts     map[int64]int64
	ready    map[int64]bool
	moves    map[int64]rolelease.Activating
	reported map[string]uint64
}

func (w *lcWorld) timeOf(tick int64) time.Time {
	if tick < 0 {
		return w.times.at[0].Add(time.Duration(tick) * time.Second)
	}
	return w.times.at[tick]
}
func lcReplay(states []lcTraceState, impl lcImpl) error {
	leaseStates := make([]decodedState, len(states))
	controlStates := make([]lcState, len(states))
	for k, s := range states {
		leaseStates[k], controlStates[k] = s.decodedState, s.Controls
	}
	base, err := newLRWorld(leaseStates, lrReal())
	if err != nil {
		return err
	}
	w := lcWorld{lrWorld: base, impl: impl, controls: controlStates, acts: map[int64]int64{}, ready: map[int64]bool{}, moves: map[int64]rolelease.Activating{}, reported: map[string]uint64{}}
	if err := w.fixtureControls(); err != nil {
		return err
	}
	for k := range states {
		w.k = k
		if k > 0 {
			event, lease := controlStates[k].Event, w.leaseWrite()
			answer, result, stale, err := w.controlStep(event)
			if err != nil {
				return fmt.Errorf("step %d %s: %w", k, event.Name, err)
			}
			if answer != event.Answer || event.Name == "retry" && result != lcResult(event.Result) || stale != event.Stale {
				return fmt.Errorf("step %d %s answer: core=(%s,%q,stale=%t), model=(%s,%q,stale=%t)", k, event.Name, answer, result, stale, event.Answer, lcResult(event.Result), event.Stale)
			}
			if err := w.compareLeaseWrite(lease); err != nil {
				return fmt.Errorf("step %d %s: %w", k, event.Name, err)
			}
		}
		if err := w.compareControl(); err != nil {
			return fmt.Errorf("step %d %s: %w", k, controlStates[k].Event.Name, err)
		}
	}
	return nil
}
func (w *lcWorld) codeControl(id int64, r lcRecord) rolelease.ControlRecord {
	req := lcRequest(id, r.Binding)
	out := rolelease.ControlRecord{ID: req.ID, State: rolelease.ControlState(r.State), Command: req.Command, Digest: req.Digest,
		Owner: req.Owner, Scope: req.Scope, Role: req.Role, AttemptID: req.AttemptID, Result: lcResult(r.Result)}
	if r.Dispatched != 0 {
		out.DispatchedAt = w.timeOf(r.Dispatched)
	}
	if r.Started != 0 {
		executor := lcIdentity(r.Executor)
		out.StartedAt, out.StartedBy = w.timeOf(r.Started), &executor
	}
	if r.ClosedBy != 0 {
		out.ClosedBy = lrActivationID(r.ClosedBy)
	}
	return out
}
func (w *lcWorld) codeHead(h lcHead) rolelease.ControlHead {
	out := rolelease.ControlHead{Open: uint64(h.Open)}
	if h.Closed != 0 {
		out.Closed = lrActivationID(h.Closed)
	}
	if h.Clearing != 0 {
		out.Clearing = fmt.Sprintf("%032x", h.Clearing)
	}
	if h.Reopened != 0 {
		out.ReopenedAt = w.timeOf(h.Reopened)
	}
	return out
}
func lcAttempt(id int64, e lcExecutor) string {
	if id == 3 {
		return "reset-connection"
	}
	return e.Instance
}
func lcCodeOperation(id int64, op lcOperation) rolelease.ControlOperation {
	code := rolelease.ControlOperation{ID: rolelease.ControlKeyHash(lcID(id)), Kind: rolelease.ControlOperationCaller, Executor: lcAttempt(id, op.Executor), StartedBy: lcIdentity(op.Executor)}
	if id == 3 {
		code.ID, code.Kind, code.Clears = fmt.Sprintf("%032x", id), rolelease.ControlOperationClearingReset, rolelease.ControlKeyHash(lcID(op.Clears))
	}
	return code
}
func (w *lcWorld) fixtureControls() error {
	s := w.controls[0]
	for generation, keys := range s.Keys {
		for id, r := range keys.Records {
			record := w.codeControl(id, r)
			key := lcKey(generation, id)
			value, err := rolelease.EncodeAdmissionRecord(key, rolelease.AdmissionRecord{Control: &record})
			if err != nil {
				return err
			}
			w.leases.Put(key, value)
		}
		if keys.Head.Present {
			key := lcHeadKey(generation)
			value, err := rolelease.EncodeControlHead(key, w.codeHead(keys.Head))
			if err != nil {
				return err
			}
			w.leases.Put(key, value)
		}
		for id, op := range keys.Operations {
			key := lcOpKey(generation, id)
			value, err := rolelease.EncodeControlOperation(key, lcCodeOperation(id, op))
			if err != nil {
				return err
			}
			w.leases.Put(key, value)
			if op.Ended {
				w.endAttempt(key)
			}
		}
	}
	maps.Copy(w.acts, s.Acts)
	for _, id := range s.Ready {
		w.ready[id] = true
	}
	return nil
}
func (w *lcWorld) control(id int64) (rolelease.ControlRecord, rolelease.Entry, error) {
	key := lcKey(int64(w.gen), id)
	entry, err := w.leases.Get(w.ctx, key)
	if err != nil {
		return rolelease.ControlRecord{}, entry, err
	}
	record, err := rolelease.DecodeAdmissionRecord(key, entry.Value)
	if err != nil {
		return rolelease.ControlRecord{}, entry, err
	}
	if record.Control == nil {
		return rolelease.ControlRecord{}, entry, fmt.Errorf("%s is no CONTROL", key)
	}
	return *record.Control, entry, nil
}
func (w *lcWorld) operation(id int64) (rolelease.OperationRead, error) {
	key := lcOpKey(int64(w.gen), id)
	entry, found := w.leases.Peek(key)
	read := rolelease.OperationRead{Key: key, Revision: entry.Revision, Found: found && !entry.Deleted, Absent: !found || entry.Deleted}
	if read.Found {
		op, err := rolelease.DecodeControlOperation(key, entry.Value)
		read.Operation = op
		return read, err
	}
	return read, nil
}
func (w *lcWorld) startInput(id int64, executor lcExecutor, reset bool) (rolelease.ControlStart, error) {
	head, err := w.headRead()
	if err != nil {
		return rolelease.ControlStart{}, err
	}
	in := rolelease.ControlStart{Generation: w.gen, Role: lrRole, HeadRevision: head.Revision, NCtl: lcOpenLimit,
		OperationsUpTo: w.leases.LastSequence(), Caller: lcCaller(executor), Instance: executor.Instance}
	if head.Found {
		in.Head = &head.Head
	}
	for _, id := range []int64{1, 2, 3} {
		op, err := w.operation(id)
		if err != nil {
			return in, err
		}
		if op.Found {
			in.Operations = append(in.Operations, rolelease.LiveOperation{Key: op.Key, Revision: op.Revision, Operation: op.Operation, Ended: w.attemptEnded(op.Key)})
		}
	}
	if reset {
		in.Operation = rolelease.ControlOperation{ID: fmt.Sprintf("%032x", 3), Kind: rolelease.ControlOperationClearingReset, Executor: lcAttempt(3, executor), Clears: rolelease.ControlKeyHash(lcID(id))}
	} else {
		_, entry, err := w.control(id)
		if err != nil {
			return in, err
		}
		in.Claim = &rolelease.ControlClaim{Key: entry.Key, Read: entry, At: w.now()}
		in.Operation = rolelease.ControlOperation{ID: rolelease.ControlKeyHash(lcID(id)), Kind: rolelease.ControlOperationCaller, Executor: lcAttempt(id, executor)}
	}
	return in, nil
}
func lcError(err error) string {
	switch {
	case errors.Is(err, rolelease.ErrRoleLeased):
		return "leased"
	case errors.Is(err, rolelease.ErrConflictingPreparation):
		return "preparing"
	case errors.Is(err, rolelease.ErrNotQuiesced):
		return "not_quiesced"
	case errors.Is(err, rolelease.ErrActivationMismatch):
		return "mismatch"
	case errors.Is(err, rolelease.ErrControlClaimed):
		return "claimed"
	case errors.Is(err, rolelease.ErrControlClosed):
		return "closed"
	case errors.Is(err, rolelease.ErrControlUnavailable):
		return "unavailable"
	case errors.Is(err, rolelease.ErrAdmissionReuse):
		return "reuse"
	case errors.Is(err, rolelease.ErrControlResult):
		return "conflict"
	}
	return ""
}
func (w *lcWorld) applyOneWinner(first, rival rolelease.Batch) error {
	if err := w.apply(&first); err != nil {
		return err
	}
	_, err := w.leases.Apply(w.ctx, rival)
	if !errors.Is(err, rolelease.ErrConditionFailed) {
		return fmt.Errorf("rival claim on the same read: %v, want condition failure", err)
	}
	return nil
}
func (w *lcWorld) controlStep(e lcEvent) (string, string, bool, error) {
	var batch rolelease.Batch
	var err error
	answer := ""
	switch e.Name {
	case "admit":
		route, routeErr := w.route()
		if routeErr != nil {
			return "", "", false, routeErr
		}
		_, batch, err = rolelease.AdmitControl(lcKey(int64(w.gen), e.ID), lcRequest(e.ID, e.Request), route)
		answer = "admitted"
	case "supersede":
		_, entry, readErr := w.control(e.ID)
		if readErr != nil {
			return "", "", false, readErr
		}
		route, routeErr := w.route()
		if routeErr != nil {
			return "", "", false, routeErr
		}
		_, batch, err = rolelease.AdmitSupersedingControl(entry.Key, entry, lcRequest(e.ID, e.Request), route)
		if err != nil {
			break
		}
		_, rival, err := rolelease.AdmitSupersedingControl(entry.Key, entry, lcRequest(e.ID, e.Request), route)
		if err != nil {
			return "", "", false, err
		}
		return "admitted", "", false, w.applyOneWinner(batch, rival)
	case "dispatch":
		_, entry, readErr := w.control(e.ID)
		if readErr != nil {
			return "", "", false, readErr
		}
		_, batch, err = rolelease.ClaimControlDispatch(entry.Key, entry, w.now())
		if err == nil {
			_, rival, err := rolelease.ClaimControlDispatch(entry.Key, entry, w.now())
			if err != nil {
				return "", "", false, err
			}
			return "won", "", false, w.applyOneWinner(batch, rival)
		}
	case "start", "resetStart":
		in, readErr := w.startInput(e.ID, e.Executor, e.Name == "resetStart")
		if readErr != nil {
			return "", "", false, readErr
		}
		batch, err = w.impl.start(in)
		if err != nil && e.Executor.Instance == "" && errors.Is(err, rolelease.ErrInvalidRequest) {
			return "no_instance", "", false, nil
		}
		if err == nil && e.Name == "start" {
			rival, err := w.impl.start(in)
			if err != nil {
				return "", "", false, err
			}
			if err := w.applyOneWinner(batch, rival); err != nil {
				return "", "", false, err
			}
			w.ready[e.ID] = true
			return "won", "", false, nil
		}
		answer = "won"
	case "act":
		if !w.ready[e.ID] {
			return "", "", false, fmt.Errorf("no won start authorizes act %d", e.ID)
		}
		w.acts[e.ID]++
		delete(w.ready, e.ID)
		return "ran", "", false, nil
	case "loseAnswer":
		if w.acts[e.ID] == 0 {
			return "", "", false, fmt.Errorf("no committed opaque act to lose")
		}
		return "lost", "", false, nil
	case "end":
		return w.controlEnd(e.ID)
	case "uncertain":
		_, entry, readErr := w.control(e.ID)
		if readErr != nil {
			return "", "", false, readErr
		}
		_, batch, err = rolelease.RecordControlUncertain(entry.Key, entry)
		answer = "effect_unknown"
	case "retry":
		record, entry, readErr := w.control(e.ID)
		if readErr != nil {
			return "", "", false, readErr
		}
		if e.Request.Kind != "control" {
			wrongKey := fmt.Sprintf("adm.%d.%s", w.gen, rolelease.ImportedKeyHash(lcID(e.ID)))
			if _, err := rolelease.DecodeAdmissionRecord(wrongKey, entry.Value); err == nil {
				return "", "", false, fmt.Errorf("CONTROL record decoded under imported SEND key")
			}
			return "reuse", "", false, nil
		}
		err = rolelease.CheckControlRequest(rolelease.AdmissionRecord{Control: &record}, lcRequest(e.ID, e.Request))
		if err == nil {
			replay := w.impl.replay(record)
			return string(replay.Step), replay.Result, false, nil
		}
	case "result", "resetResult":
		return w.controlResult(e)
	case "prepare":
		answer, err = w.prepareStep(outcome{})
		return answer, "", false, err
	case "quiesce":
		answer, err = w.quiesceStep(outcome{})
		if errors.Is(err, rolelease.ErrIncompleteEvidence) {
			return "undrained", "", false, nil
		} else if err != nil {
			return "", "", false, err
		}
		record, err := w.record()
		if err == nil {
			w.moves[w.before().Lease.Activation.ID] = *record.Lease.Activating
		}
		return answer, "", false, err
	case "commit":
		answer, err = w.commitStep(outcome{})
		return answer, "", false, err
	case "drain":
		drain, drainErr := w.drain()
		if drainErr != nil {
			return "", "", false, drainErr
		}
		if drain, err = w.claimReset(drain); err != nil {
			return "", "", false, err
		}
		batch, err = rolelease.DrainDelete(w.gen, lrRole, w.activationID(), drain)
		if errors.Is(err, rolelease.ErrIncompleteEvidence) {
			return "running", "", false, nil
		}
		answer = "drained"
	case "stage":
		return w.controlStage(e)
	case "close":
		_, before, readErr := w.control(e.ID)
		if readErr != nil {
			return "", "", false, readErr
		}
		lease, readErr := w.record()
		if readErr != nil {
			return "", "", false, readErr
		}
		apply := rolelease.MoveApply{Lease: lease, Stage: w.keyRead(lcStageKey(int64(w.gen), e.ID))}
		first, err := w.impl.close(before.Key, before, apply)
		if err != nil || first == nil {
			return "nothing", "", false, err
		}
		rival, err := w.impl.close(before.Key, before, apply)
		if err != nil {
			return "", "", false, err
		}
		if err := w.applyOneWinner(*first, *rival); err != nil {
			return "", "", false, err
		}
		r, after, err := w.control(e.ID)
		if bytes.Equal(after.Value, before.Value) {
			return "kept", "", false, err
		}
		return string(r.State), "", false, err
	case "deadline":
		return "expired", "", false, nil
	case "abort":
		answer, err = w.abortStep(outcome{})
		return answer, "", false, err
	case "generation":
		return "copied", "", false, w.controlGeneration(false)
	case "loss":
		return "copied", "", false, w.controlGeneration(true)
	default:
		return "", "", false, fmt.Errorf("unhandled CONTROL step %s", e.Name)
	}
	if err != nil {
		if refusal := lcError(err); refusal != "" {
			return refusal, "", false, nil
		}
		return "", "", false, err
	}
	return answer, "", false, w.apply(&batch)
}
func (w *lcWorld) controlResult(e lcEvent) (string, string, bool, error) {
	head, err := w.headRead()
	if err != nil {
		return "", "", false, err
	}
	id := e.ID
	if e.Name == "resetResult" {
		id = 3
	}
	op, err := w.operation(id)
	if err != nil {
		return "", "", false, err
	}
	in := rolelease.ControlResultInput{Generation: w.gen, Role: lrRole, Head: head.Head, HeadRevision: head.Revision, Operation: op,
		Executor: e.Executor.Instance, Caller: lcCaller(e.Executor), Instance: e.Executor.Instance,
		Attempt: rolelease.ControlAttempt{ID: fmt.Sprintf("attempt-%d", e.Attempt), Executor: lcIdentity(e.Carried)}, Result: lcResult(e.Result)}
	if e.Name == "resetResult" {
		in.Executor = lcAttempt(id, e.Executor)
		in.Cleared, err = w.operation(e.ID)
	} else {
		_, entry, readErr := w.control(e.ID)
		if readErr != nil {
			return "", "", false, readErr
		}
		in.Claim = &rolelease.ControlClaim{Key: entry.Key, Read: entry, At: w.now()}
	}
	if err != nil {
		return "", "", false, err
	}
	decision, err := w.impl.result(in)
	if err != nil {
		if refusal := lcError(err); refusal != "" {
			return refusal, "", false, nil
		}
		return "", "", false, err
	}
	if err := w.apply(decision.Batch); err != nil {
		return "", "", false, err
	}
	answer := "result"
	if decision.Stale && decision.Batch == nil {
		answer = "stale"
	}
	return answer, "", decision.Stale, nil
}

// controlEnd ends the attempt of operation id. An executor that crashed before its act reports nothing, so
// the service's verdict from the server's times ends that attempt; every other one reports its own end,
// which the key keeps.
func (w *lcWorld) controlEnd(id int64) (string, string, bool, error) {
	key := lcOpKey(int64(w.gen), id)
	if w.ready[id] {
		delete(w.ready, id)
		w.endAttempt(key)
		return "ended", "", false, nil
	}
	op, err := w.operation(id)
	if err != nil {
		return "", "", false, err
	}
	executor := w.controls[w.k-1].Keys[int64(w.gen)].Operations[id].Executor
	decision, err := rolelease.DecideControlEnd(rolelease.ControlEndInput{
		Generation: w.gen, Role: lrRole, Operation: op, Executor: lcAttempt(id, executor), Caller: lcCaller(executor), Instance: executor.Instance,
	})
	switch {
	case err != nil:
		return "", "", false, err
	case decision.Batch == nil:
		return "unended", "", decision.Stale, nil
	}
	if err := w.apply(decision.Batch); err != nil {
		return "", "", false, err
	}
	entry, _ := w.leases.Peek(key)
	w.reported[key] = entry.Revision
	return "ended", "", false, nil
}

// route reads what an admission needs to know that the role still takes its old path.
func (w *lcWorld) route() (rolelease.LegacyRoute, error) {
	head, err := w.headRead()
	return rolelease.LegacyRoute{Lease: w.read(), Head: head}, err
}

// controlStage stores the decision that the driver of e's activation makes from the value that it
// quiesced.
func (w *lcWorld) controlStage(e lcEvent) (string, string, bool, error) {
	record, entry, err := w.control(e.ID)
	if err != nil {
		return "", "", false, err
	}
	lease, err := w.record()
	if err != nil {
		return "", "", false, err
	}
	move, err := w.moveInput(w.moves[e.Activation])
	if err != nil {
		return "", "", false, err
	}
	decision, err := rolelease.DecideMoveControl(move, record)
	if err != nil {
		return "", "", false, err
	}
	batch, err := rolelease.StageMoveDecision(rolelease.MoveStage{
		Lease: lease, ActivationID: move.ActivationID, Action: entry, Stage: w.keyRead(lcStageKey(int64(w.gen), e.ID)),
	}, decision)
	switch refusal := lcError(err); {
	case refusal != "":
		return refusal, "", false, nil
	case err != nil:
		return "", "", false, err
	case batch == nil:
		return "stands", "", false, nil
	}
	return "staged", "", false, w.apply(batch)
}

// controlGeneration copies the role's keys to the next generation, from a listing without the lease key
// where that was lost.
func (w *lcWorld) controlGeneration(lost bool) error {
	from, to := w.gen, w.gen+1
	listing, err := w.leases.List(w.ctx)
	if err != nil {
		return err
	}
	if lost {
		listing.Entries = slices.DeleteFunc(listing.Entries, func(e rolelease.Entry) bool { return e.Key == w.leaseKey() })
	}
	copy := rolelease.GenerationCopy{Body: rolelease.GenerationBody{Generation: to, RecoveryID: lrRecoveryID, State: rolelease.GenerationMoving, From: &from}}
	plan, err := rolelease.MoveCopy(copy, 0, listing, rolelease.RecoveryBasis{Generation: to, Start: w.now()})
	if err != nil {
		return err
	}
	for _, batch := range plan.Batches {
		if err := w.apply(&batch); err != nil {
			return err
		}
	}
	clear(w.ready)
	w.facts.carry(from, to)
	w.gen = to
	return nil
}
func (w *lcWorld) compareControl() error {
	s := w.controls[w.k]
	var diff lrDiff
	expected := map[string]bool{}
	for _, generation := range slices.Sorted(maps.Keys(s.Keys)) {
		keys := s.Keys[generation]
		for id, model := range keys.Records {
			key := lcKey(generation, id)
			expected[key] = true
			entry, found := w.leases.Peek(key)
			diff.want("record "+key+" present", found && !entry.Deleted, true)
			if !found || entry.Deleted {
				continue
			}
			record, err := rolelease.DecodeAdmissionRecord(key, entry.Value)
			if err != nil {
				return err
			}
			want := w.codeControl(id, model)
			diff.wantAll("record "+key, reflect.ValueOf(record.Control), reflect.ValueOf(&want))
		}
		headKey := lcHeadKey(generation)
		expected[headKey] = keys.Head.Present
		entry, found := w.leases.Peek(headKey)
		diff.want("head "+headKey+" present", found && !entry.Deleted, keys.Head.Present)
		if keys.Head.Present && found && !entry.Deleted {
			code, err := rolelease.DecodeControlHead(headKey, entry.Value)
			if err != nil {
				return err
			}
			diff.wantAll("head "+headKey, reflect.ValueOf(code), reflect.ValueOf(w.codeHead(keys.Head)))
		}
		for id, model := range keys.Operations {
			key := lcOpKey(generation, id)
			expected[key] = true
			entry, found := w.leases.Peek(key)
			diff.want("operation "+key+" present", found && !entry.Deleted, true)
			if !found || entry.Deleted {
				continue
			}
			code, err := rolelease.DecodeControlOperation(key, entry.Value)
			if err != nil {
				return err
			}
			want := lcCodeOperation(id, model)
			want.Ended = w.reported[key] == entry.Revision
			diff.wantAll("operation "+key, reflect.ValueOf(code), reflect.ValueOf(want))
			diff.want("the end of the attempt of "+key, code.Ended || w.attemptEnded(key), model.Ended)
		}
		for id, model := range keys.Stages {
			key := lcStageKey(generation, id)
			expected[key] = true
			entry, found := w.leases.Peek(key)
			diff.want("decision "+key+" present", found && !entry.Deleted, true)
			if !found || entry.Deleted {
				continue
			}
			code, err := rolelease.DecodeMoveDecision(key, entry.Value)
			if err != nil {
				return err
			}
			diff.want("the activation of "+key, code.ActivationID, lrActivationID(model.Activation))
			diff.want("the close of "+key, string(code.Close), model.Close)
		}
	}
	listing, err := w.leases.List(w.ctx)
	if err != nil {
		return err
	}
	for _, entry := range listing.Entries {
		if entry.Deleted {
			continue
		}
		info, err := rolelease.ParseKey(entry.Key)
		if err != nil {
			return err
		}
		kinds := []rolelease.Kind{rolelease.KindAdmission, rolelease.KindControlHead, rolelease.KindControlOperation, rolelease.KindMoveDecision}
		if slices.Contains(kinds, info.Kind) && !expected[entry.Key] {
			diff.add("unexpected record/head/operation/decision key %s", entry.Key)
		}
	}
	for _, id := range []int64{1, 2} {
		diff.want(fmt.Sprintf("opaque act %d count", id), w.acts[id], s.Acts[id])
	}
	if err := diff.err("CONTROL storage"); err != nil {
		return err
	}
	return w.compareLease()
}
