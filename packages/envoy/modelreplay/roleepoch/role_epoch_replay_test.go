package roleepoch_test

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/modelreplay"
	"github.com/sjawhar/envoy/rolelease"
)

func TestMain(m *testing.M) { os.Exit(testnats.Main(m)) }

var replaySeeds = []string{"0x7348", "0x6722"}

const replayTraces, replaySteps = 25, 30

const replayTick = time.Second

var replayBase = time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

const holderEpochHeader = "Envoy-Holder-Epoch"

func replayTime(reading int64) time.Time { return replayBase.Add(time.Duration(reading) * replayTick) }

func replayEpoch(reading int64) uint64 { return uint64(replayTime(reading).UnixMicro()) }

func storeRole(role string) string       { return "role-epoch-" + role }
func storeSession(session string) string { return "ses_role_epoch_" + session }

var storeProcesses = map[string]string{
	"":   "",
	"p1": "4f1c2a9e8b7d6c5a4f1c2a9e8b7d6c5a",
	"p2": "9b8a7c6d5e4f3a2b9b8a7c6d5e4f3a2b",
}

var replayedActions = []string{"grant", "renewal", "adoption", "hand-back mark", "release", "reap", "restore", "raise"}

var leaseReplayFoci = []string{"migrate", "generation", "receipts", "expiry", "refusal", "retain", "recover", "inputs", "owner", "exposure", "scan", "forward"}

const leaseReplaySeed, leaseReplayTraces = "0x7348", 30

func TestTheRoleEpochCodeFollowsTheOneHolderModel(t *testing.T) {
	t.Parallel()
	entry := readModelEntry(t, repositoryRoot(t))
	replayLegacy(t, modelreplay.Quint(t), entry.Main)
}

func TestTheRoleEpochCodeFollowsTheOneHolderModelLease(t *testing.T) {
	t.Parallel()
	entry := readModelEntry(t, repositoryRoot(t))
	replayLease(t, modelreplay.Quint(t), entry.Main, part(leaseReplayFoci, 0, 2), true)
}

func TestTheRoleEpochCodeFollowsTheOneHolderModelLeaseRest(t *testing.T) {
	t.Parallel()
	entry := readModelEntry(t, repositoryRoot(t))
	replayLease(t, modelreplay.Quint(t), entry.Main, part(leaseReplayFoci, 1, 2), false)
}

func replayLegacy(t *testing.T, quint modelreplay.QuintRunner, main string) {
	seedCounts := make([][]map[string]int, len(replaySeeds))
	if !t.Run("seeds", func(t *testing.T) {
		for i, seed := range replaySeeds {
			t.Run(seed, func(t *testing.T) {
				t.Parallel()
				opts := modelreplay.RunOptions{Main: main, Module: focusModule("legacy"), Seed: seed, Traces: replayTraces, Samples: replayTraces, Steps: replaySteps}
				t.Logf("Quint replay %s seed=%s, traces=%d, samples=%d, steps=%d", opts.Module, opts.Seed, opts.Traces, opts.Samples, opts.Steps)
				traces := quint.Run(t, opts)
				counts := make([]map[string]int, len(traces))
				seedCounts[i] = counts
				for j, trace := range traces {
					t.Run(trace.Name, func(t *testing.T) {
						t.Parallel()
						counts[j] = map[string]int{}
						replayTrace(t, testnats.URL(t), decodeTrace(t, trace), sampledClaimSteps, counts[j])
					})
				}
			})
		}
	}) {
		return
	}
	taken := map[string]int{}
	for _, traces := range seedCounts {
		for _, counts := range traces {
			for action, count := range counts {
				taken[action] += count
			}
		}
	}
	for _, action := range replayedActions {
		if taken[action] == 0 {
			t.Errorf("no trace at seeds %v takes a %s, so the replay never compared its epoch", replaySeeds, action)
		}
	}
	t.Logf("store operations replayed: %v", taken)
}

type lrOutcome struct{ name, result string }

func (o lrOutcome) String() string { return o.name + "/" + o.result }

func (o outcome) pair() lrOutcome {
	if o.Refused {
		return lrOutcome{o.Name, "not " + o.Result}
	}
	return lrOutcome{o.Name, o.Result}
}

type leaseFocusRun struct {
	traces   [][]decodedState
	reached  map[lrOutcome]int
	replayed map[lrOutcome]int
}

func replayLease(t *testing.T, quint modelreplay.QuintRunner, main string, foci []string, controls bool) {
	runs := make([]leaseFocusRun, len(foci))
	if !t.Run("foci", func(t *testing.T) {
		for i, focus := range foci {
			t.Run(focus, func(t *testing.T) {
				t.Parallel()
				r := &runs[i]
				r.reached, r.replayed = map[lrOutcome]int{}, map[lrOutcome]int{}
				opts := modelreplay.RunOptions{Main: main, Module: focusModule(focus), Seed: leaseReplaySeed, Traces: leaseReplayTraces, Samples: leaseReplayTraces, Steps: replaySteps}
				for _, trace := range quint.Run(t, opts) {
					states := decodeTrace(t, trace)
					r.traces = append(r.traces, states)
					for _, s := range states[1:] {
						r.reached[s.Outcome.pair()]++
					}
					t.Run(trace.Name, func(t *testing.T) {
						synctest.Test(t, func(t *testing.T) {
							if k, err := replayLeaseTrace(states, lrReal(), r.replayed); err != nil {
								t.Fatalf("state %d (%s): %v", states[k].index, states[k].step(), err)
							}
						})
					})
				}
			})
		}
	}) {
		return
	}
	reached, replayed := map[lrOutcome]int{}, map[lrOutcome]int{}
	for _, r := range runs {
		for o, n := range r.reached {
			reached[o] += n
		}
		for o, n := range r.replayed {
			replayed[o] += n
		}
	}
	for _, o := range lrUncovered(reached, replayed) {
		t.Errorf("the traces reach %s %d times and the replay never replays it", o, reached[o])
	}
	t.Logf("(action, outcome) pairs the traces reach, with the times the replay replayed each: %s", lrCounts(reached, replayed))
	if !controls {
		return
	}
	expiry, receipts := slices.Index(foci, "expiry"), slices.Index(foci, "receipts")
	if expiry < 0 || receipts < 0 {
		t.Fatalf("the controls replay the traces of the expiry and receipts foci, and this group runs %v", foci)
	}
	t.Run("controls", func(t *testing.T) {
		t.Run("a floor fault with the pair unchanged fails at the first differing step", func(t *testing.T) {
			lrFloorFaultFails(t, runs[expiry].traces)
		})
		t.Run("a removed pair's replay fails the coverage assertion", func(t *testing.T) {
			r := runs[receipts]
			lrRemovedPairFailsCoverage(t, r.traces, r.reached, lrOutcome{"staleReceipt", "other_holder"})
		})
	})
}

func lrUncovered(reached, replayed map[lrOutcome]int) []lrOutcome {
	var uncovered []lrOutcome
	for _, o := range slices.SortedFunc(maps.Keys(reached), lrOrder) {
		if replayed[o] == 0 {
			uncovered = append(uncovered, o)
		}
	}
	return uncovered
}

func lrOrder(a, b lrOutcome) int { return strings.Compare(a.String(), b.String()) }

func lrCounts(reached, replayed map[lrOutcome]int) string {
	var parts []string
	for _, o := range slices.SortedFunc(maps.Keys(reached), lrOrder) {
		parts = append(parts, fmt.Sprintf("%s %d/%d", o, replayed[o], reached[o]))
	}
	return strings.Join(parts, ", ")
}

func replayLeaseTrace(states []decodedState, impl lrImpl, replayed map[lrOutcome]int) (int, error) {
	w, err := newLRWorld(states, impl)
	if err != nil {
		return 0, fmt.Errorf("build the fixture: %w", err)
	}
	if err := w.compare(); err != nil {
		return 0, err
	}
	for k := 1; k < len(states); k++ {
		w.k = k
		o := states[k].Outcome
		if err := w.replayStep(o); err != nil {
			return k, err
		}
		if o.Name != impl.skip {
			replayed[o.pair()]++
		}
	}
	return 0, nil
}

func (w *lrWorld) replayStep(o outcome) error {
	if o.Name == "" {
		return errors.New("the model names no step")
	}
	if o.Name == w.impl.skip {
		return nil
	}
	step, ok := lrSteps[o.Name]
	if !ok {
		return fmt.Errorf("no step replays %s", o.Name)
	}
	written, lease := w.written(), w.leaseWrite()
	answer, err := step(w, o)
	switch {
	case err != nil:
		return fmt.Errorf("%s: %w", o.Name, err)
	case o.Refused && answer == o.Result:
		return fmt.Errorf("%s: the code answers %q, and the model refuses the step", o.Name, answer)
	case o.Refused && w.written() != written:
		return fmt.Errorf("%s: the code answers %q after it wrote, and the model refuses the step", o.Name, answer)
	case !o.Refused && answer != o.Result:
		return fmt.Errorf("%s: the code answers %q, the model %q", o.Name, answer, o.Result)
	}
	if err := w.compare(); err != nil {
		return err
	}
	return w.compareLeaseWrite(lease)
}

func lrFloorFaultFails(t *testing.T, traces [][]decodedState) {
	var faulted *lrWorld
	impl := lrReal()
	impl.expire = func(w *lrWorld, read rolelease.LeaseRead, c rolelease.MailboxCopy, record rolelease.SendRecord, scan rolelease.PrefixScan, now time.Time) (rolelease.ExpiryDecision, error) {
		d, err := rolelease.DecideExpiry(read, c, record, scan, now)
		if err != nil || d.Write == nil {
			return d, err
		}
		next := *d.Lease
		next.Active.Projects = maps.Clone(next.Active.Projects)
		project, _ := rolelease.CopyProject(c)
		state := next.Active.Projects[project]
		state.Floor--
		next.Active.Projects[project] = state
		value, err := rolelease.EncodeLease(next)
		if err != nil {
			return d, err
		}
		write := *d.Write
		write.Ops = []rolelease.KeyOp{rolelease.UpdateOp(write.Ops[0].Key, value, write.Ops[0].Revision)}
		d.Write, d.Lease = &write, &next
		w.faulty[d.Write] = true
		faulted = w
		return d, nil
	}
	for _, states := range traces {
		faulted = nil
		var failed int
		var err error
		synctest.Test(t, func(t *testing.T) {
			failed, err = replayLeaseTrace(states, impl, map[lrOutcome]int{})
		})
		if faulted == nil || faulted.faultLanded == 0 {
			continue
		}
		if err == nil {
			t.Fatalf("an expiry decision that moves the floor one below its copy landed at state %d, and the replay passed", states[faulted.faultLanded].index)
		}
		if failed != faulted.faultLanded || !strings.Contains(err.Error(), " Floor ") {
			t.Fatalf("the floor fault landed at state %d, and the replay failed at state %d: %v", states[faulted.faultLanded].index, states[failed].index, err)
		}
		t.Logf("the floor fault fails the replay at state %d, where it landed: %v", states[failed].index, err)
		return
	}
	t.Fatal("no trace of the expiry focus lands an expiry decision")
}

func lrRemovedPairFailsCoverage(t *testing.T, traces [][]decodedState, reached map[lrOutcome]int, removed lrOutcome) {
	if reached[removed] == 0 {
		t.Fatalf("the traces never reach %s", removed)
	}
	impl := lrReal()
	impl.skip = removed.name
	replayed := map[lrOutcome]int{}
	for _, states := range traces {
		synctest.Test(t, func(t *testing.T) {
			if k, err := replayLeaseTrace(states, impl, replayed); err != nil {
				t.Fatalf("with no replay of %s, state %d (%s): %v", removed.name, states[k].index, states[k].action, err)
			}
		})
	}
	uncovered := lrUncovered(reached, replayed)
	if !slices.Contains(uncovered, removed) {
		t.Fatalf("with no replay of %s, the coverage assertion finds %v uncovered", removed, uncovered)
	}
	t.Logf("with no replay of %s, the coverage assertion finds %v uncovered", removed, uncovered)
}

type replayer struct {
	t      *testing.T
	conn   *natsgo.Conn
	js     natsgo.JetStreamContext
	clock  *clocktest.Fake
	reg    *store.Registry
	backup map[string]*natsgo.RawStreamMsg
	taken  map[string]int
}

type claimStep struct{ action, role, session, process string }

var claimStepPicks = map[string][]string{
	"claim": {"role", "session", "process"}, "renew": {"role"}, "adopt": {"role", "process"}, "handBack": {"role"}, "release": {"role"},
	"reap": {"session"}, "readRole": {"role"},
}

func sampledClaimSteps(_, after decodedState) ([]claimStep, error) {
	do := claimStep{action: after.action}
	into := map[string]*string{"role": &do.role, "session": &do.session, "process": &do.process}
	for _, name := range claimStepPicks[after.action] {
		value, err := pickString(after, name)
		if err != nil {
			return nil, err
		}
		*into[name] = value
	}
	return []claimStep{do}, nil
}

func replayTrace(t *testing.T, url string, states []decodedState, stepsOf func(before, after decodedState) ([]claimStep, error), taken map[string]int) {
	conn := bustest.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	r := &replayer{t: t, conn: conn, js: js, clock: clocktest.New(replayTime(0)), taken: taken}
	for _, bucket := range []string{bus.RoleClaimBucket, bus.InterestBucket} {
		r.deleteBucket(bucket)
	}
	r.open()
	t.Cleanup(func() { r.reg.StopWatch() })
	for i, state := range states {
		if i > 0 {
			steps, err := stepsOf(states[i-1], state)
			for _, do := range steps {
				if err == nil {
					err = r.step(do, states[i-1], state)
				}
			}
			if err != nil {
				t.Fatalf("state %d (%s): %v", state.index, state.action, err)
			}
		}
		if err := r.compare(state); err != nil {
			t.Fatalf("state %d (%s): %v", state.index, state.action, err)
		}
	}
}

func (r *replayer) open() {
	r.t.Helper()
	reg, err := store.Open(r.t.Context(), r.conn, store.WithClock(r.clock.Now), store.WithEpochClock(r.clock.Now))
	if err != nil {
		r.t.Fatalf("open the registry: %v", err)
	}
	if err := reg.WaitForCacheReady(testwait.Context(r.t)); err != nil {
		reg.StopWatch()
		r.t.Fatalf("wait for the registry's caches: %v", err)
	}
	r.reg = reg
}

func (r *replayer) deleteBucket(bucket string) {
	r.t.Helper()
	if err := r.js.DeleteKeyValue(bucket); err != nil && !errors.Is(err, natsgo.ErrBucketNotFound) && !errors.Is(err, natsgo.ErrStreamNotFound) {
		r.t.Fatalf("delete %s: %v", bucket, err)
	}
}

func (r *replayer) step(do claimStep, before, after decodedState) error {
	ctx := r.t.Context()
	r.clock.Set(replayTime(after.Clock))
	role := do.role
	held := before.Store[role]
	lane := []string{contracts.RoleTopicPrefix + storeRole(role)}
	switch do.action {
	case "claim":
		if _, _, err := r.reg.SetRoleWithPrevious(ctx, store.RoleClaimRequest{
			SessionID: storeSession(do.session), MachineID: "role-epoch-host", ClientInstanceID: storeProcesses[do.process], Role: storeRole(role),
		}); err != nil {
			return fmt.Errorf("claim %s for %s/%q: %w", role, do.session, do.process, err)
		}
		r.taken["grant"]++
	case "renew", "adopt":
		process := held.Process
		if do.action == "adopt" {
			process = do.process
		}
		renewal, err := r.renew(held.Session, process, role)
		if err != nil || len(renewal.Renewed) != 1 {
			return fmt.Errorf("%s %s for %s/%q: renewed %+v, %v", do.action, role, held.Session, process, renewal, err)
		}
		r.taken[map[string]string{"renew": "renewal", "adopt": "adoption"}[do.action]]++
	case "handBack":
		if _, err := r.reg.Remove(ctx, storeSession(held.Session), lane, store.RoleReleaseAuthority{}, nil); err != nil {
			return fmt.Errorf("hand back %s: %w", role, err)
		}
		r.taken["hand-back mark"]++
	case "release":
		if _, err := r.reg.Remove(ctx, storeSession(held.Session), lane, store.RoleReleaseAuthority{ClientInstanceID: storeProcesses[held.Process]}, nil); err != nil {
			return fmt.Errorf("release %s: %w", role, err)
		}
		r.taken["release"]++
	case "reap":
		var want int
		for name, rec := range before.Store {
			if rec.Kind == "claim" && after.Store[name].Kind == "marker" {
				want++
			}
		}
		r.clock.Set(replayTime(after.Clock).Add(replayTick / 2))
		sweep, err := r.reg.ReapRoleClaims(ctx, func(id string) bool { return id != storeSession(do.session) }, 0, replayTick/4)
		if err != nil || sweep.Reaped != want {
			return fmt.Errorf("reap %s: %+v, %v; want %d reaped", do.session, sweep, err, want)
		}
		r.taken["reap"]++
	case "copyStore":
		r.backup = map[string]*natsgo.RawStreamMsg{}
		for name := range before.Store {
			msg, err := r.lastMessage(name)
			if err != nil {
				return err
			}
			r.backup[name] = msg
		}
	case "restore", "newBucket":
		r.reg.StopWatch()
		r.deleteBucket(bus.RoleClaimBucket)
		if _, err := r.js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.RoleClaimBucket, Replicas: 1, Storage: natsgo.FileStorage}); err != nil {
			return fmt.Errorf("make %s again: %w", bus.RoleClaimBucket, err)
		}
		if do.action == "restore" {
			for name, msg := range r.backup {
				if msg == nil {
					continue
				}
				var header natsgo.Header
				if len(msg.Header) > 0 {
					header = make(natsgo.Header, len(msg.Header))
					for k, vals := range msg.Header {
						if k == natsgo.ExpectedLastSubjSeqHdr {
							continue
						}
						header[k] = append([]string(nil), vals...)
					}
				}
				if _, err := r.js.PublishMsg(&natsgo.Msg{Subject: msg.Subject, Header: header, Data: msg.Data}); err != nil {
					return fmt.Errorf("put back %s's record: %w", name, err)
				}
			}
			r.taken["restore"]++
		}
		r.open()
	case "raiseEpochs":
		var want int
		for _, rec := range before.Store {
			if rec.Kind == "claim" {
				want++
			}
		}
		raise, err := r.reg.RaiseHolderEpochs(ctx)
		if err != nil || raise != (store.HolderEpochRaise{Raised: want}) {
			return fmt.Errorf("raise: %+v, %v; want %d raised", raise, err, want)
		}
		r.taken["raise"]++
	case "readRole":
		if _, err := r.reg.RoleClaim(ctx, storeRole(role)); err != nil {
			return fmt.Errorf("read %s: %w", role, err)
		}
	case "writePresence", "routeEffect", "destinationRead", "destinationCommit":
	default:
		return fmt.Errorf("unrecognized action %q", do.action)
	}
	return nil
}

func (r *replayer) renew(session, process, role string) (store.RoleRenewal, error) {
	ctx := r.t.Context()
	row, _, err := r.reg.RefreshAt(ctx, storeSession(session))
	if errors.Is(err, natsgo.ErrKeyNotFound) {
		row, err = store.Interest{SessionID: storeSession(session)}, nil
	}
	if err != nil {
		return store.RoleRenewal{}, err
	}
	return r.reg.RenewRoleClaims(ctx, storeSession(session), storeProcesses[process], row, 0, func(name string) bool { return name == storeRole(role) }, nil, nil)
}

func (r *replayer) lastMessage(role string) (*natsgo.RawStreamMsg, error) {
	msg, err := r.js.GetLastMsg("KV_"+bus.RoleClaimBucket, "$KV."+bus.RoleClaimBucket+"."+storeRole(role))
	if errors.Is(err, natsgo.ErrMsgNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s's last message: %w", role, err)
	}
	return msg, nil
}

func (r *replayer) compare(state decodedState) error {
	for role, rec := range state.Store {
		claim, err := r.reg.RoleClaimFromLeader(r.t.Context(), storeRole(role))
		if err != nil {
			return fmt.Errorf("read %s from the leader: %w", role, err)
		}
		if rec.Kind == "claim" {
			if claim.HolderSessionID != storeSession(rec.Session) || claim.ClientInstanceID != storeProcesses[rec.Process] ||
				claim.HandedBack != rec.HandedBack || claim.HolderEpoch() != replayEpoch(rec.Epoch) {
				return fmt.Errorf("%s's claim is %+v (epoch %d), the model's %+v (epoch %d)", role, claim, claim.HolderEpoch(), rec, replayEpoch(rec.Epoch))
			}
			continue
		}
		if !reflect.DeepEqual(claim, store.RoleClaim{}) {
			return fmt.Errorf("%s holds the claim %+v, the model keeps %s", role, claim, rec.Kind)
		}
		msg, err := r.lastMessage(role)
		if err != nil {
			return err
		}
		switch {
		case rec.Kind == "none" && msg != nil:
			return fmt.Errorf("%s's subject holds a message (%v), the model keeps nothing", role, msg.Header)
		case rec.Kind == "marker" && (msg == nil || msg.Header.Get(holderEpochHeader) != strconv.FormatUint(replayEpoch(rec.Epoch), 10)):
			return fmt.Errorf("%s's marker is %v, the model's marker has epoch %d", role, msg, replayEpoch(rec.Epoch))
		}
	}
	return nil
}
