package roleepoch_test

import (
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/modelreplay"
)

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

// TestTheRoleEpochCodeFollowsTheOneHolderModel replays each trace against a store.Registry on an
// in-process NATS server, with a clock the trace sets, and compares each role's record with the
// model's after every step: the holder, the hand-back mark and the epoch of a claim
// (RoleClaim.HolderEpoch, read from the bucket stream's leader), the Envoy-Holder-Epoch header of a
// delete marker, and no message where the model keeps nothing.
func TestTheRoleEpochCodeFollowsTheOneHolderModel(t *testing.T) {
	t.Parallel()
	root := repositoryRoot(t)
	entry := readModelEntry(t, root)
	quint := modelreplay.Quint(t)
	seedCounts := make([]map[string]int, len(replaySeeds))
	if !t.Run("seeds", func(t *testing.T) {
		for i, seed := range replaySeeds {
			t.Run(seed, func(t *testing.T) {
				t.Parallel()
				_, url := testnats.Start(t)
				counts := map[string]int{}
				opts := modelreplay.RunOptions{Main: entry.Main, Seed: seed, Traces: replayTraces, Samples: replayTraces, Steps: replaySteps}
				t.Logf("Quint replay seed=%s, traces=%d, samples=%d, steps=%d", opts.Seed, opts.Traces, opts.Samples, opts.Steps)
				for _, trace := range quint.Run(t, opts) {
					if !t.Run(trace.Name, func(t *testing.T) {
						replayTrace(t, url, decodeTrace(t, trace), counts)
					}) {
						return
					}
				}
				seedCounts[i] = counts
			})
		}
	}) {
		return
	}
	taken := map[string]int{}
	for _, counts := range seedCounts {
		for action, count := range counts {
			taken[action] += count
		}
	}
	for _, action := range replayedActions {
		if taken[action] == 0 {
			t.Errorf("no trace at seeds %v takes a %s, so the replay never compared its epoch", replaySeeds, action)
		}
	}
	t.Logf("store operations replayed: %v", taken)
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

func replayTrace(t *testing.T, url string, states []decodedState, taken map[string]int) {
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
			if err := r.step(states[i-1], state); err != nil {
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
	r.reg = reg
}

func (r *replayer) deleteBucket(bucket string) {
	r.t.Helper()
	if err := r.js.DeleteKeyValue(bucket); err != nil && !errors.Is(err, natsgo.ErrBucketNotFound) && !errors.Is(err, natsgo.ErrStreamNotFound) {
		r.t.Fatalf("delete %s: %v", bucket, err)
	}
}

func (r *replayer) step(before, after decodedState) error {
	ctx := r.t.Context()
	r.clock.Set(replayTime(after.Clock))
	role, _ := pickString(after, "role")
	held := before.Store[role]
	lane := []string{contracts.RoleTopicPrefix + storeRole(role)}
	switch after.action {
	case "claim":
		session, err := pickString(after, "session")
		if err != nil {
			return err
		}
		process, err := pickString(after, "process")
		if err != nil {
			return err
		}
		if _, _, err := r.reg.SetRoleWithPrevious(ctx, store.RoleClaimRequest{
			SessionID: storeSession(session), MachineID: "role-epoch-host", ClientInstanceID: storeProcesses[process], Role: storeRole(role),
		}); err != nil {
			return fmt.Errorf("claim %s for %s/%q: %w", role, session, process, err)
		}
		r.taken["grant"]++
	case "renew", "adopt":
		process := held.Process
		if after.action == "adopt" {
			var err error
			if process, err = pickString(after, "process"); err != nil {
				return err
			}
		}
		renewal, err := r.renew(held.Session, process, role)
		if err != nil || len(renewal.Renewed) != 1 {
			return fmt.Errorf("%s %s for %s/%q: renewed %+v, %v", after.action, role, held.Session, process, renewal, err)
		}
		r.taken[map[string]string{"renew": "renewal", "adopt": "adoption"}[after.action]]++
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
		session, err := pickString(after, "session")
		if err != nil {
			return err
		}
		var want int
		for name, rec := range before.Store {
			if rec.Kind == "claim" && after.Store[name].Kind == "marker" {
				want++
			}
		}
		r.clock.Set(replayTime(after.Clock).Add(replayTick / 2))
		sweep, err := r.reg.ReapRoleClaims(ctx, func(id string) bool { return id != storeSession(session) }, 0, replayTick/4)
		if err != nil || sweep.Reaped != want {
			return fmt.Errorf("reap %s: %+v, %v; want %d reaped", session, sweep, err, want)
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
		if after.action == "restore" {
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
		if err != nil || !reflect.DeepEqual(raise, store.HolderEpochRaise{Raised: want}) {
			return fmt.Errorf("raise: %+v, %v; want %d raised", raise, err, want)
		}
		r.taken["raise"]++
	case "readRole":
		if _, err := r.reg.RoleClaim(ctx, storeRole(role)); err != nil {
			return fmt.Errorf("read %s: %w", role, err)
		}
	case "writePresence", "routeEffect", "destinationRead", "destinationCommit":
	default:
		return fmt.Errorf("unrecognized action %q", after.action)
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
	return r.reg.RenewRoleClaims(ctx, storeSession(session), storeProcesses[process], row, 0, func(name string) (bool, error) { return name == storeRole(role), nil }, store.HolderStatement{})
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
