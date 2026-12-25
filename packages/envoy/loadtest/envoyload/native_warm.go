package envoyload

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// errSnapshotBuilt ends a snapshot's build at its step's clock: the snapshot is built and stored,
// and the build runs no schedule.
var errSnapshotBuilt = errors.New("load workload: the snapshot is built")

// The stages of a step's progress that a warm start and a snapshot's build add (StepProgress.Stage).
const (
	stageRestoring    = "restoring"
	stageSnapshotting = "snapshotting"
)

// snapshotQuietBound is the longest a build waits, once fan-out has caught up, for its sessions'
// position writes and fan-out's reads of them to end (waitQuiet).
const snapshotQuietBound = 10 * time.Minute

// snapshotQuietSpan is how long the position and presence buckets must stay unchanged for a
// build's quiet point.
const snapshotQuietSpan = 10 * time.Second

// SnapshotBuild is a snapshot's build (the record's cluster.snapshot_build, and the build its
// manifest names): the phase, arm, partitions and scale it built, the population's kind and the
// key of its draws, the fanoutproto and harness commits, the run and the attempt's folder, when it
// began and ended, the registration sources fan-out took and their rate, a diagnostic, from the
// first start to the catch-up's end, the quiet point, the snapshot's id, population and manifest,
// its index, its archives' bytes, and its error, null where it built.
type SnapshotBuild struct {
	Phase         string           `json:"phase"`
	Layout        string           `json:"layout"`
	Partitions    uint32           `json:"partitions"`
	Scale         string           `json:"scale"`
	Kind          string           `json:"population_kind"`
	DrawKey       string           `json:"draw_key"`
	FanoutCommit  string           `json:"fanout_commit"`
	HarnessCommit string           `json:"harness_commit"`
	RunID         string           `json:"run_id"`
	AttemptPrefix string           `json:"attempt_prefix"`
	BeganAt       time.Time        `json:"began_at"`
	EndedAt       *time.Time       `json:"ended_at"`
	Sources       uint64           `json:"sources"`
	SourcesPerS   *float64         `json:"sources_per_s"`
	CatchUp       *CatchUpRecord   `json:"catch_up"`
	QuietAt       *time.Time       `json:"quiet_at"`
	Snapshot      string           `json:"snapshot"`
	Population    NativePopulation `json:"population"`
	Manifest      *SnapshotObject  `json:"manifest"`
	Index         *SnapshotObject  `json:"index"`
	Bytes         uint64           `json:"bytes"`
	Error         *string          `json:"error"`
}

// WarmStartRecord is a warm phase's start from its snapshot (the phase record's warm_start, and
// each of cluster.warm_starts): the phase, the snapshot's id, population and build run, its quiet
// point and its age at the restore, when each step of the start began and ended (stop, restore,
// start, check: runWarmStart), the archives' bytes and how long their read from storage took, each
// stream as restored, the sessions adopted, fan-out's start, the clean-start check, and its error,
// null where the start was clean.
type WarmStartRecord struct {
	Phase       string           `json:"phase"`
	Snapshot    string           `json:"snapshot"`
	Population  NativePopulation `json:"population"`
	BuildRun    string           `json:"build_run"`
	QuietAt     *time.Time       `json:"quiet_at"`
	AgeS        *float64         `json:"age_s"`
	Steps       []WarmStartStep  `json:"steps"`
	Bytes       uint64           `json:"bytes"`
	DownloadS   *float64         `json:"download_s"`
	RestoreS    *float64         `json:"restore_s"`
	Streams     []RestoredStream `json:"streams"`
	Adopted     int              `json:"sessions_adopted"`
	FanoutStart *FanoutStart     `json:"fanout_start"`
	CleanStart  CleanStartRecord `json:"clean_start"`
	Error       *string          `json:"error"`
	// StoredKinds is the snapshot's stores' kinds at its quiet point, from which the fan-out table
	// counts the phase's growth.
	StoredKinds *StoredKinds `json:"stored_kinds"`
}

// WarmStartStep is one step of a warm start: its name and when it began and ended.
type WarmStartStep struct {
	Name    string     `json:"name"`
	BeganAt time.Time  `json:"began_at"`
	EndedAt *time.Time `json:"ended_at"`
}

// RestoredStream is one stream a warm start restored: its name, identity, sequences, messages and
// consumers as its leader answered once restored, and how long its restore took.
type RestoredStream struct {
	Name      string   `json:"name"`
	Identity  string   `json:"identity"`
	FirstSeq  uint64   `json:"first_seq"`
	LastSeq   uint64   `json:"last_seq"`
	Messages  uint64   `json:"messages"`
	Consumers []string `json:"consumers"`
	S         float64  `json:"s"`
}

// CleanStartRecord is a warm start's check that fan-out started as after an ordinary restart:
// whether it was clean; each stream's identity and recovery records as fan-out reads them; each
// slot's checkpoint as committed after the start; partition 0's first pass record after the
// restore; the catch-up to the stream's end before the clock; the markers fan-out wrote into
// ENVOY_MAILBOXES between the restore and the clock, by kind; and after the phase, the markers a
// restore writes that the step's stored kinds count past the snapshot's, the router's log, and
// the copies of the first source stored after the clock. Broken names each break.
type CleanStartRecord struct {
	Clean         bool                       `json:"clean"`
	Identities    map[string]string          `json:"identities"`
	RecoveryLinks map[string]int             `json:"recovery_links"`
	Checkpoints   map[string]CleanCheckpoint `json:"checkpoints"`
	FirstPassSeq  *uint64                    `json:"first_pass_seq"`
	CatchUp       *CatchUpRecord             `json:"catch_up"`
	Markers       map[string]int             `json:"markers"`
	PhaseMarkers  map[string]int             `json:"phase_markers"`
	FirstSource   *FirstSourceCopy           `json:"first_source"`
	Broken        []string                   `json:"broken"`
}

// CleanCheckpoint is one slot's committed checkpoint after a warm start: its source and mailbox
// identities, its source sequence and the snapshot's, and the restore it names, "" for none.
type CleanCheckpoint struct {
	SourceStreamID  string  `json:"source_stream_id"`
	MailboxStreamID string  `json:"mailbox_stream_id"`
	SourceSeq       uint64  `json:"source_seq"`
	SnapshotSeq     uint64  `json:"snapshot_seq"`
	RecoveryID      string  `json:"recovery_id"`
	RestoredThrough *uint64 `json:"restored_through"`
}

// FirstSourceCopy is the first source a warm phase stored after its clock with a recipient that
// reads: its sequence, its recipients that read, and those the step's frames hold a copy for, with
// no gap before it.
type FirstSourceCopy struct {
	Seq        uint64   `json:"seq"`
	Recipients []string `json:"recipients"`
	Copied     []string `json:"copied"`
}

// warmRestoreMarkers are the markers a restore of a stream writes, none of which an ordinary
// restart writes: a gap marker of a replaced stream or of retention, and a rebuild's end.
var warmRestoreMarkers = []string{native.GapKindStreamReplaced, native.GapKindRetention, native.MarkerRebuildComplete}

// breakf records a break of the clean start.
func (r *CleanStartRecord) breakf(format string, args ...any) {
	r.Broken = append(r.Broken, fmt.Sprintf(format, args...))
}

// err is the clean start's failure, "warm start broken", naming each break, nil where none.
func (r *CleanStartRecord) err() error {
	r.Clean = len(r.Broken) == 0
	if r.Clean {
		return nil
	}
	return fmt.Errorf("warm start broken: %s", strings.Join(r.Broken, "; "))
}

// warmStartSteps are a warm start's operations, which runWarmStart runs in their order.
type warmStartSteps interface {
	stopFanout(ctx context.Context) error
	restore(ctx context.Context) error
	startFanout(ctx context.Context) error
	checkCleanStart(ctx context.Context) error
}

// runWarmStart runs a warm start's steps in order, each recorded in record (WarmStartStep): it stops
// fan-out, restores the snapshot into the run's cluster, starts fan-out again and checks its start
// was clean, and stops at the first that fails. The phase's clock starts only after it returns.
func runWarmStart(ctx context.Context, steps warmStartSteps, record *WarmStartRecord) error {
	for _, step := range []struct {
		name string
		run  func(context.Context) error
	}{{"stop", steps.stopFanout}, {"restore", steps.restore}, {"start", steps.startFanout}, {"check", steps.checkCleanStart}} {
		record.Steps = append(record.Steps, WarmStartStep{Name: step.name, BeganAt: time.Now().UTC()})
		err := step.run(ctx)
		record.Steps[len(record.Steps)-1].EndedAt = new(time.Now().UTC())
		if err != nil {
			return fmt.Errorf("load workload: phase %s's warm start: %s: %w", record.Phase, step.name, err)
		}
	}
	return nil
}

// snapshotStore is where w reads and writes snapshots, and the attempt's folder there.
func (w *loadWorkload) snapshotStore() (snapshotStorage, string, error) {
	client, bucket, prefix := w.opts.SnapshotClient, w.opts.SnapshotBucket, w.opts.SnapshotPrefix
	if client == nil {
		s, ok := w.oc.Recorder.Store.(GCSAttemptStore)
		if !ok {
			return snapshotStorage{}, "", errors.New("load workload: snapshots live in the results bucket, and the recorder writes to no bucket")
		}
		client, bucket, prefix = s.Client, s.Bucket, s.Prefix
	}
	if w.oc.Run.Run.ResultsFolder == "" {
		return snapshotStorage{}, "", errors.New("load workload: snapshots live under the run's results folder, and the run has none")
	}
	return snapshotStorage{client: client, bucket: bucket, folder: w.oc.Run.Run.ResultsFolder}, prefix, nil
}

// phaseIndex is the index of phase among the run's phases.
func (w *loadWorkload) phaseIndex(phase EffectivePhase) int {
	return slices.IndexFunc(w.oc.Run.Phases, func(p EffectivePhase) bool { return p.Name == phase.Name })
}

// fanoutCommit is the commit of the run's fanoutproto build.
func (w *loadWorkload) fanoutCommit() string {
	for _, b := range w.oc.Run.Builds {
		if b.Program == programFanout {
			return b.Commit
		}
	}
	return ""
}

// populationKind is the kind of phase's population: margin where its plan raises partition 0, and
// load for any other.
func populationKind(phase EffectivePhase) string {
	if phase.Margin != nil {
		return "margin"
	}
	return "load"
}

// prepareBuild begins the build of the snapshot of plan, the population of phase, the run's one:
// its record, in the record's cluster section from here on, and a refusal, before any session
// starts, of a snapshot another build has made.
func (w *loadWorkload) prepareBuild(ctx context.Context, phase EffectivePhase, plan *nativePlan) (*SnapshotBuild, error) {
	storage, prefix, err := w.snapshotStore()
	if err != nil {
		return nil, err
	}
	id := snapshotIdentity(w.oc.Run, w.phaseIndex(phase), plan.population)
	build := &SnapshotBuild{Phase: phase.Name, Layout: id.Layout, Partitions: id.Partitions, Scale: id.Scale, Kind: populationKind(phase),
		DrawKey: plan.population.DrawKey, FanoutCommit: id.FanoutCommit, HarnessCommit: w.oc.Run.Run.Harness.Commit, RunID: w.oc.Recorder.RunID,
		AttemptPrefix: prefix, BeganAt: time.Now().UTC(), Snapshot: id.Key(), Population: plan.population}
	w.recordMu.Lock()
	w.cluster["snapshot_build"] = build
	w.recordMu.Unlock()
	index, err := storage.readIndex(ctx, build.Snapshot)
	if err != nil {
		return build, w.failBuild(build, err)
	}
	if index != nil {
		return build, w.failBuild(build, fmt.Errorf("snapshot %s exists, built by run %s", build.Snapshot, index.BuildRun))
	}
	return build, nil
}

// failBuild records err as build's error and answers it.
func (w *loadWorkload) failBuild(build *SnapshotBuild, err error) error {
	w.recordMu.Lock()
	build.Error = new(err.Error())
	build.EndedAt = new(time.Now().UTC())
	w.recordMu.Unlock()
	return err
}

// buildCatchUpBound is how long a build waits for fan-out to take its population's registrations:
// until its attempt's work deadline less the build's tail.
func buildCatchUpBound(ctx context.Context) time.Duration {
	deadline, ok := ctx.Deadline()
	if !ok {
		return catchUpBound
	}
	return max(time.Until(deadline)-snapshotBuildTail, time.Minute)
}

// buildSnapshot builds the snapshot of build's population once fan-out has taken every
// registration its sessions' starts wrote (caughtUp, waitCatchUp's record): it waits for the quiet
// point (waitQuiet), stops every replica of fan-out, keeps each session's state, each slot's
// checkpoint and the stores' stored kinds, snapshots every stream of the stores to disk and writes
// each archive, the sessions' state and the manifest to the attempt's folder, and the snapshot's
// index, once, to the results folder's snapshots/. It answers errSnapshotBuilt where it built.
func (w *loadWorkload) buildSnapshot(ctx context.Context, build *SnapshotBuild, sessions *workloadSessions, caughtUp CatchUpRecord) error {
	w.progress.to(stageSnapshotting)
	start := sessions.sessionStart(w.startConcurrency())
	w.recordMu.Lock()
	build.CatchUp, build.Sources = &caughtUp, caughtUp.LastSource
	if start.BeganAt != nil && !caughtUp.EndedAt.IsZero() {
		if s := caughtUp.EndedAt.Sub(*start.BeganAt).Seconds(); s > 0 {
			build.SourcesPerS = new(float64(caughtUp.LastSource) / s)
		}
	}
	w.recordMu.Unlock()
	storage, prefix, err := w.snapshotStore()
	if err != nil {
		return w.failBuild(build, err)
	}
	if err := w.waitQuiet(ctx); err != nil {
		return w.failBuild(build, err)
	}
	if err := w.stopFanout(ctx); err != nil {
		return w.failBuild(build, err)
	}
	quiet := time.Now().UTC()
	w.recordMu.Lock()
	build.QuietAt = &quiet
	w.recordMu.Unlock()
	manifest := &SnapshotManifest{Format: snapshotFormat, Key: build.Snapshot, Population: build.Population, QuietAt: quiet, Checkpoints: map[string]uint64{}}
	manifest.Identity = snapshotIdentity(w.oc.Run, 0, build.Population)
	states, err := sessions.snapshotSessions()
	if err != nil {
		return w.failBuild(build, err)
	}
	conn, setup := w.native.storeConnection, w.native.run.Setup
	checkpoints, router, err := readCheckpoints(ctx, conn, setup.Partitions, setup.Layout == NativeLayoutRouter)
	if err != nil {
		return w.failBuild(build, err)
	}
	for p, seq := range checkpoints {
		manifest.Checkpoints[strconv.FormatUint(uint64(p), 10)] = seq
	}
	if router != nil {
		manifest.Checkpoints[routerSlotName] = *router
	}
	kinds, _ := readStoredKinds(ctx, conn, nil, nil, nil)
	manifest.StoredKinds = &kinds
	w.progress.polled()
	if err := checkSnapshotStreams(ctx, conn); err != nil {
		return w.failBuild(build, err)
	}
	dir := filepath.Join(w.oc.WorkDir, "snapshot")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return w.failBuild(build, err)
	}
	for _, name := range nativeSnapshotStreams {
		s, err := w.snapshotOne(ctx, storage, name, filepath.Join(dir, name), prefix+"snapshot/"+name)
		if err != nil {
			return w.failBuild(build, err)
		}
		manifest.Streams = append(manifest.Streams, s)
		manifest.Bytes += s.Archive.Bytes
	}
	var packed bytes.Buffer
	zw := gzip.NewWriter(&packed)
	if err := json.NewEncoder(zw).Encode(states); err != nil {
		return w.failBuild(build, err)
	}
	if err := zw.Close(); err != nil {
		return w.failBuild(build, err)
	}
	if manifest.Sessions, err = storage.put(ctx, prefix+"snapshot/sessions.json.gz", packed.Bytes()); err != nil {
		return w.failBuild(build, err)
	}
	w.recordMu.Lock()
	ended := time.Now().UTC()
	build.EndedAt, build.Bytes = &ended, manifest.Bytes
	manifest.Build = *build
	w.recordMu.Unlock()
	obj, err := storage.put(ctx, prefix+"snapshot/manifest.json", workloadRaw(manifest))
	if err != nil {
		return w.failBuild(build, err)
	}
	index, err := storage.put(ctx, snapshotIndexObject(storage.folder, build.Snapshot),
		workloadRaw(SnapshotIndex{Key: build.Snapshot, Manifest: obj, BuildRun: build.RunID, QuietAt: quiet, Bytes: manifest.Bytes}))
	if err != nil {
		return w.failBuild(build, err)
	}
	w.recordMu.Lock()
	build.Manifest, build.Index = &obj, &index
	w.recordMu.Unlock()
	return errSnapshotBuilt
}

// routerSlotName is the read-once router's slot as a snapshot's checkpoints name it.
const routerSlotName = "router"

// snapshotOne snapshots stream name, through its owning account's operator connection, to path
// (snapshotStream), and writes its archive under object. The archive on disk goes once it is
// written.
func (w *loadWorkload) snapshotOne(ctx context.Context, storage snapshotStorage, name, path, object string) (SnapshotStream, error) {
	s, err := snapshotStream(ctx, w.native.storeConnection(name), name, path, w.progress.polled)
	if err != nil {
		return SnapshotStream{}, err
	}
	if s.Archive, s.Parts, err = storage.putArchive(ctx, path, object, w.progress.polled); err != nil {
		return SnapshotStream{}, err
	}
	return s, os.Remove(path)
}

// waitQuiet waits, within snapshotQuietBound, polling every second, for a build's quiet point:
// the position and presence buckets unchanged for snapshotQuietSpan, and every durable of
// snapshotQuietDurables with nothing pending and nothing awaiting its acknowledgement (quietBusy),
// so the snapshot holds every reading of the sessions' registrations fan-out made.
func (w *loadWorkload) waitQuiet(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, snapshotQuietBound)
	defer cancel()
	durables, err := snapshotQuietDurables(ctx, w.native.storeConnection, w.native.durables())
	if err != nil {
		return err
	}
	buckets := []string{"KV_" + native.PositionsBucket, "KV_" + native.PresenceBucket}
	last, since := map[string]uint64{}, time.Now()
	var busy string
	for {
		changed := false
		for _, stream := range buckets {
			info, err := readStreamInfo(ctx, w.native.storeConnection(stream), stream)
			if err != nil {
				return fmt.Errorf("snapshot: %w", err)
			}
			if info.State.LastSeq != last[stream] {
				last[stream], changed = info.State.LastSeq, true
			}
		}
		if changed {
			since, busy = time.Now(), "the position and presence buckets changed"
		}
		if time.Since(since) >= snapshotQuietSpan {
			if busy, err = quietBusy(ctx, w.native.storeConnection, durables); err != nil {
				return err
			}
			if busy == "" {
				return nil
			}
		}
		w.progress.polled()
		if err := workloadSleep(ctx, time.Second); err != nil {
			return fmt.Errorf("snapshot: no quiet point within %s: %s", snapshotQuietBound, busy)
		}
	}
}

// quietDurable is a durable a build's quiet point waits on: its stream and its name.
type quietDurable struct{ stream, name string }

// snapshotQuietDurables are the durables a build's quiet point waits on, read through conn:
// fanout, fan-out's durables on ENVOY_NOTIFICATIONS; the durable of envoy_context_records' source
// into ENVOY_NOTIFICATIONS (nativeHeadsConsumer), whose flow_control acknowledgements trail its
// deliveries until its burst ends, and which a restore delivers again from its acknowledged floor;
// and every reader of the position and presence buckets.
func snapshotQuietDurables(ctx context.Context, conn func(stream string) *nats.Conn, fanout []string) ([]quietDurable, error) {
	var durables []quietDurable
	for _, name := range fanout {
		durables = append(durables, quietDurable{bus.Stream, name})
	}
	durables = append(durables, quietDurable{store.ContextRecordsStream, nativeHeadsConsumer})
	for _, stream := range []string{"KV_" + native.PositionsBucket, "KV_" + native.PresenceBucket} {
		names, err := streamConsumers(ctx, conn(stream), stream)
		if err != nil {
			return nil, fmt.Errorf("snapshot: the readers of %s: %w", stream, err)
		}
		for _, name := range names {
			durables = append(durables, quietDurable{stream, name})
		}
	}
	return durables, nil
}

// quietBusy is the first of durables, read through conn, that holds a message pending or awaiting
// its acknowledgement, named with those counts, and "" where none does.
func quietBusy(ctx context.Context, conn func(stream string) *nats.Conn, durables []quietDurable) (string, error) {
	for _, d := range durables {
		var info struct {
			NumPending    uint64 `json:"num_pending"`
			NumAckPending int    `json:"num_ack_pending"`
		}
		if err := nativeAPI(ctx, conn(d.stream), "$JS.API.CONSUMER.INFO."+d.stream+"."+d.name, nil, &info); err != nil {
			return "", fmt.Errorf("snapshot: %w", err)
		}
		if info.NumPending > 0 || info.NumAckPending > 0 {
			return fmt.Sprintf("%s on %s holds %d pending and %d awaiting acknowledgement", d.name, d.stream, info.NumPending, info.NumAckPending), nil
		}
	}
	return "", nil
}

// stopFanout ends every running replica of fan-out with its supervisor's term, then takes every
// request their proxies still hold into the run's trace and forgets the routes it read, since the
// replicas that start next count theirs from their own start.
func (w *loadWorkload) stopFanout(ctx context.Context) error {
	var errs []error
	for _, replica := range w.nativeReplicas() {
		errs = append(errs, w.endReplica(ctx, replica.InstanceID, "term"))
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	if w.native.trace == nil {
		return nil
	}
	if err := w.drainRequests(ctx, w.startedReplicas(), true); err != nil {
		return err
	}
	w.native.trace.resetRoutes()
	return nil
}

// snapshotSessions is every running session as a snapshot keeps it, in id order.
func (s *workloadSessions) snapshotSessions() ([]snapshotSession, error) {
	driver, ok := s.workloadDriver.(*NativeSessions)
	if !ok {
		return nil, errors.New("load workload: only the native driver's sessions go into a snapshot")
	}
	s.mu.Lock()
	specs := make([]SessionSpec, 0, len(s.specs))
	for _, spec := range s.specs {
		specs = append(specs, spec)
	}
	s.mu.Unlock()
	slices.SortFunc(specs, func(a, b SessionSpec) int { return strings.Compare(a.ID, b.ID) })
	states := make([]snapshotSession, 0, len(specs))
	for _, spec := range specs {
		state, err := driver.snapshotState(spec)
		if err != nil {
			return nil, err
		}
		states = append(states, state)
	}
	return states, nil
}

// adopt runs each of states, a restored snapshot's sessions, as running sessions of the step,
// nativeStartConcurrency at a time (NativeSessions.adoptSession), each spec its snapshot's: its
// contexts, topics and whether it is absent. A spec of the step carries it from here as a session
// it already ran (carrySession), so no registration of it is written again.
func (s *workloadSessions) adopt(ctx context.Context, states []snapshotSession) error {
	driver, ok := s.workloadDriver.(*NativeSessions)
	if !ok {
		return errors.New("load workload: only the native driver adopts a snapshot's sessions")
	}
	return runBounded(ctx, len(states), nativeStartConcurrency, func(i int) error {
		state := states[i]
		spec := SessionSpec{ID: state.ID, Topics: slices.Clone(state.Topics), Policy: AnswerPolicy{ReceivedShare: 1}}
		if state.Absent {
			spec.Policy = AnswerPolicy{Absent: true}
		}
		for _, c := range state.Contexts {
			spec.Contexts = append(spec.Contexts, c.SessionContext)
		}
		if err := driver.adoptSession(spec, state); err != nil {
			return err
		}
		s.mu.Lock()
		s.specs[spec.ID] = spec
		s.mu.Unlock()
		s.work.ledger.PutSession(SessionRecord{SessionID: spec.ID, Topics: spec.Topics, State: SessionLive, ValidRow: true})
		s.work.progress.started()
		return nil
	})
}

// warmStart starts phase, the run's phase at index, whose first step's plan is plan, from its
// snapshot (README "Warm starts"): it checks the snapshot is plan's population's and young enough
// (snapshotAgeProblem), reads its archives and sessions from storage, and runs the warm start's
// steps (runWarmStart) on the run's own cluster, fan-out and sessions (warmRun). The record is in
// the record's cluster section from its start, and its error, a "warm start broken" among them,
// fails the step before its clock.
func (w *loadWorkload) warmStart(ctx context.Context, index int, plan *nativePlan) (*WarmStartRecord, error) {
	phase := w.oc.Run.Phases[index]
	snapshot, staged := w.native.run.Snapshots[phase.Name]
	record := &WarmStartRecord{Phase: phase.Name, Snapshot: snapshot.Key, Population: plan.population, BuildRun: snapshot.BuildRun,
		Steps: []WarmStartStep{}, Streams: []RestoredStream{}}
	w.recordMu.Lock()
	starts, _ := w.cluster["warm_starts"].([]*WarmStartRecord)
	w.cluster["warm_starts"] = append(starts, record)
	w.recordMu.Unlock()
	fail := func(err error) (*WarmStartRecord, error) {
		w.recordMu.Lock()
		record.Error = new(err.Error())
		w.recordMu.Unlock()
		return record, err
	}
	w.progress.to(stageRestoring)
	if !staged {
		return fail(fmt.Errorf("load workload: phase %s starts warm, and the render staged no snapshot of its population", phase.Name))
	}
	key := snapshotIdentity(w.oc.Run, index, plan.population).Key()
	if key != snapshot.Key || plan.population.Digest != snapshot.Population {
		return fail(fmt.Errorf("warm start broken: phase %s's population %s is snapshot %s's, and the render staged snapshot %s of population %s",
			phase.Name, plan.population.Digest, key, snapshot.Key, snapshot.Population))
	}
	storage, _, err := w.snapshotStore()
	if err != nil {
		return fail(err)
	}
	manifest, err := storage.readManifest(ctx, snapshot.Manifest, snapshot.Key)
	if err != nil {
		return fail(err)
	}
	restoring := time.Now().UTC()
	deadline, _ := ctx.Deadline()
	w.recordMu.Lock()
	record.QuietAt, record.AgeS, record.Bytes, record.StoredKinds = &manifest.QuietAt, new(restoring.Sub(manifest.QuietAt).Seconds()), manifest.Bytes, manifest.StoredKinds
	w.recordMu.Unlock()
	if problem := snapshotAgeProblem(manifest, restoring, deadline); problem != "" {
		return fail(errors.New("load workload: " + problem + ": build it again"))
	}
	dir, states, err := w.downloadSnapshot(ctx, storage, manifest, record)
	if err != nil {
		return fail(err)
	}
	if err := runWarmStart(ctx, &warmRun{w: w, manifest: manifest, dir: dir, states: states, record: record}, record); err != nil {
		return fail(err)
	}
	return record, nil
}

// downloadSnapshot reads manifest's archives and sessions from storage, its archives into a
// directory of the work volume once in a run, however many of its phases restore it, and answers
// that directory and the sessions.
func (w *loadWorkload) downloadSnapshot(ctx context.Context, storage snapshotStorage, manifest *SnapshotManifest, record *WarmStartRecord) (string, []snapshotSession, error) {
	began := time.Now()
	dir := filepath.Join(w.oc.WorkDir, "snapshots", manifest.Key)
	w.native.mu.Lock()
	read := w.native.downloaded[manifest.Key]
	w.native.mu.Unlock()
	if !read {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return "", nil, err
		}
		for _, s := range manifest.Streams {
			if err := storage.getArchive(ctx, s, filepath.Join(dir, s.Name), w.progress.polled); err != nil {
				return "", nil, err
			}
		}
		w.native.mu.Lock()
		w.native.downloaded[manifest.Key] = true
		w.native.mu.Unlock()
	}
	packed, err := storage.get(ctx, manifest.Sessions)
	if err != nil {
		return "", nil, err
	}
	zr, err := gzip.NewReader(bytes.NewReader(packed))
	if err != nil {
		return "", nil, fmt.Errorf("snapshot %s's sessions: %w", manifest.Key, err)
	}
	var states []snapshotSession
	if err := json.NewDecoder(zr).Decode(&states); err != nil {
		return "", nil, fmt.Errorf("snapshot %s's sessions: %w", manifest.Key, err)
	}
	w.recordMu.Lock()
	record.DownloadS = new(time.Since(began).Seconds())
	w.recordMu.Unlock()
	return dir, states, nil
}

// warmRun is a warm start's steps on the run's own cluster, fan-out and sessions, from manifest's
// archives in dir and its sessions' states.
type warmRun struct {
	w        *loadWorkload
	manifest *SnapshotManifest
	dir      string
	states   []snapshotSession
	record   *WarmStartRecord
}

func (r *warmRun) stopFanout(ctx context.Context) error { return r.w.stopFanout(ctx) }

// restore stops the run's own reader of ENVOY_NOTIFICATIONS, deletes every stream of the stores,
// in the reverse of nativeSnapshotStreams' order, and restores each from its archive in that order,
// each through its owning account's operator connection, until its leader holds the snapshot's
// identity, sequences, messages and consumers with every replica current (restoredAsSnapshot).
func (r *warmRun) restore(ctx context.Context) error {
	w := r.w
	began := time.Now()
	w.tracker.StopStream()
	streams := map[string]SnapshotStream{}
	for _, s := range r.manifest.Streams {
		streams[s.Name] = s
	}
	for _, name := range slices.Backward(nativeSnapshotStreams) {
		if err := deleteStream(ctx, w.native.storeConnection(name), name); err != nil {
			return err
		}
		w.progress.polled()
	}
	for _, name := range nativeSnapshotStreams {
		s, ok := streams[name]
		if !ok {
			return fmt.Errorf("snapshot %s holds no stream %s", r.manifest.Key, name)
		}
		conn, at := w.native.storeConnection(name), time.Now()
		if err := restoreStream(ctx, conn, s, filepath.Join(r.dir, name), w.progress.polled); err != nil {
			return err
		}
		if err := restoredAsSnapshot(ctx, conn, s, w.progress.polled); err != nil {
			return err
		}
		w.recordMu.Lock()
		r.record.Streams = append(r.record.Streams, RestoredStream{Name: name, Identity: s.Identity, FirstSeq: s.FirstSeq, LastSeq: s.LastSeq,
			Messages: s.Messages, Consumers: s.Consumers, S: time.Since(at).Seconds()})
		w.recordMu.Unlock()
	}
	w.recordMu.Lock()
	r.record.RestoreS = new(time.Since(began).Seconds())
	w.recordMu.Unlock()
	return nil
}

// deleteStream deletes stream through conn and waits until its account no longer holds it.
func deleteStream(ctx context.Context, conn *nats.Conn, stream string) error {
	if err := nativeAPI(ctx, conn, "$JS.API.STREAM.DELETE."+stream, nil, nil); err != nil {
		return fmt.Errorf("delete %s: %w", stream, err)
	}
	for {
		names, err := accountStreams(ctx, conn)
		if err != nil {
			return fmt.Errorf("delete %s: %w", stream, err)
		}
		if !slices.Contains(names, stream) {
			return nil
		}
		if err := workloadSleep(ctx, 200*time.Millisecond); err != nil {
			return fmt.Errorf("delete %s: the stream is still listed: %w", stream, err)
		}
	}
}

// startFanout makes the run's harness the restored stores': a fresh native ledger, the step's
// sessions the snapshot's (adopt) on a new driver in place of the run's earlier ones, which it
// abandons, and its reader of ENVOY_NOTIFICATIONS from the restored stream's last sequence; then it
// starts every replica of fan-out again, waits until each slot is acquired again after the restore
// (reacquired), and stops the run's stopped replicas.
func (r *warmRun) startFanout(ctx context.Context) error {
	w := r.w
	w.abandonSessions()
	w.recordMu.Lock()
	w.sessions = nil
	w.recordMu.Unlock()
	w.native.ledger = newNativeLedger(w.native.ledger.repositories)
	driver, err := w.newNativeDriver(w.oc.Run.Run.Seed)
	if err != nil {
		return err
	}
	plugins, err := sessionPlugins(w.oc.Run.Run.Knobs[sessionPluginsKnob])
	if err != nil {
		return err
	}
	sessions := &workloadSessions{workloadDriver: driver, work: w, plugins: plugins, specs: map[string]SessionSpec{}, roles: map[string]string{}}
	w.progress.plan(len(r.states), 0)
	if err := sessions.adopt(ctx, r.states); err != nil {
		return err
	}
	w.recordMu.Lock()
	w.sessions = sessions
	r.record.Adopted = len(r.states)
	w.recordMu.Unlock()
	notifications := r.restored(bus.Stream)
	if err := w.tracker.RestartStream(ctx, w.js, bus.Stream, notifications.LastSeq); err != nil {
		return err
	}
	start, err := w.startReplicas(ctx, w.native.run.StoppedReplicas, r.reacquired)
	w.recordMu.Lock()
	r.record.FanoutStart = start
	if _, ok := w.cluster["fanout_start"]; !ok && start != nil {
		w.cluster["fanout_start"] = start
	}
	w.recordMu.Unlock()
	return err
}

// restored is stream as the snapshot holds it.
func (r *warmRun) restored(stream string) SnapshotStream {
	i := slices.IndexFunc(r.manifest.Streams, func(s SnapshotStream) bool { return s.Name == stream })
	if i < 0 {
		return SnapshotStream{}
	}
	return r.manifest.Streams[i]
}

// reacquired is each owner key and fence of the arm's slots that no replica has written since the
// restore, above the restored stream's last sequence, with the owner keys' holders: the restored
// stores already hold the build's, so only a write past them shows this start's acquisition.
func (r *warmRun) reacquired(ctx context.Context) ([]string, map[string]string, error) {
	w := r.w
	setup := w.native.run.Setup
	slots := make([]uint32, 0, setup.Partitions+1)
	for p := range setup.Partitions {
		slots = append(slots, p)
	}
	if setup.Layout == NativeLayoutRouter {
		slots = append(slots, store.RouterSlot)
	}
	state, notifications, mailboxes := r.restored("KV_"+topology.FanoutStateBucket), r.restored(bus.Stream), r.restored(native.MailboxStream)
	type read struct {
		client *bus.Client
		stream string
		after  uint64
	}
	stateRead := read{&bus.Client{Conn: w.native.storeConnection(state.Name)}, state.Name, state.LastSeq}
	owners := map[string]string{}
	var missing []string
	for _, slot := range slots {
		reads := []struct {
			read
			subject, name string
		}{{stateRead, "$KV." + topology.FanoutStateBucket + "." + store.OwnerKey(slot), store.OwnerKey(slot)},
			{read{&bus.Client{Conn: w.native.storeConnection(bus.Stream)}, bus.Stream, notifications.LastSeq}, native.CopyFencePrefix + store.LivenessKey(slot), native.CopyFencePrefix + store.LivenessKey(slot)}}
		if slot != store.RouterSlot {
			fence := native.MailboxFenceSubject(uint64(slot))
			reads = append(reads, struct {
				read
				subject, name string
			}{read{&bus.Client{Conn: w.native.storeConnection(native.MailboxStream)}, native.MailboxStream, mailboxes.LastSeq}, fence, fence})
		}
		for _, f := range reads {
			msg, err := f.client.LastBySubject(ctx, f.stream, f.subject)
			switch {
			case errors.Is(err, bus.ErrNoMessage):
				missing = append(missing, f.name)
			case err != nil:
				return nil, nil, fmt.Errorf("%s's %s: %w", f.stream, f.name, err)
			case msg.Sequence <= f.after:
				missing = append(missing, f.name)
			case f.stream == state.Name:
				owner, err := listenerwire.DecodeFanout[listenerwire.FanoutOwner](msg.Data)
				if err != nil {
					return nil, nil, fmt.Errorf("%s at %d: %w", f.name, msg.Sequence, err)
				}
				owners[f.name] = owner.Holder
			}
		}
	}
	return missing, owners, nil
}

// checkCleanStart checks fan-out started on the restored stores as after an ordinary restart,
// and fails "warm start broken" naming each break: every stream holds its snapshot's identity and
// no recovery record (judgeStreams); partition 0 stores a pass record past the restore; every slot
// catches up to the stream's end (waitCatchUp, within nativeWarmStartBound); each slot's committed
// checkpoint then names the restored streams' identities and no restore, at or past the snapshot's
// (judgeCheckpoints); and fan-out wrote no restore's marker (warmRestoreMarkers) into
// ENVOY_MAILBOXES since the restore (judgeMarkers).
func (r *warmRun) checkCleanStart(ctx context.Context) error {
	w, clean := r.w, &r.record.CleanStart
	ctx, cancel := context.WithTimeout(ctx, nativeWarmStartBound)
	defer cancel()
	statuses := map[string]bus.StreamStatus{}
	for _, s := range r.manifest.Streams {
		status, err := (&bus.Client{Conn: w.native.storeConnection(s.Name)}).StreamStatus(ctx, s.Name, "")
		if err != nil {
			return err
		}
		statuses[s.Name] = status
	}
	judgeStreams(clean, r.manifest, statuses)
	if err := clean.err(); err != nil {
		return err
	}
	notifications := &bus.Client{Conn: w.native.storeConnection(bus.Stream)}
	for clean.FirstPassSeq == nil {
		msg, err := notifications.NextBySubject(ctx, bus.Stream, native.AuthorityPassSubject, r.restored(bus.Stream).LastSeq+1)
		switch {
		case err == nil:
			clean.FirstPassSeq = &msg.Sequence
		case !errors.Is(err, bus.ErrNoMessage):
			return err
		default:
			if err := w.progressSleep(ctx, fullStoreDrainPoll); err != nil {
				return fmt.Errorf("warm start broken: partition 0 stored no pass record since the restore: %w", err)
			}
		}
	}
	caughtUp, err := w.waitCatchUp(ctx, nativeWarmStartBound)
	clean.CatchUp = &caughtUp
	if err != nil {
		return fmt.Errorf("warm start broken: %w", err)
	}
	checkpoints, err := readCheckpointValues(ctx, w.native.storeConnection, w.native.run.Setup)
	if err != nil {
		return err
	}
	judgeCheckpoints(clean, r.manifest, checkpoints)
	markers, err := mailboxMarkersSince(ctx, w.native.storeConnection(native.MailboxStream), r.restored(native.MailboxStream).LastSeq)
	if err != nil {
		return err
	}
	judgeMarkers(clean, markers)
	return clean.err()
}

// judgeStreams records in clean each restored stream's identity and recovery records as its
// leader answered them (statuses), and a break for each stream whose identity is not its
// snapshot's, whose recovery records do not decode, or that holds any: fan-out reads a restore
// from either.
func judgeStreams(clean *CleanStartRecord, manifest *SnapshotManifest, statuses map[string]bus.StreamStatus) {
	clean.Identities, clean.RecoveryLinks = map[string]string{}, map[string]int{}
	for _, s := range manifest.Streams {
		status := statuses[s.Name]
		clean.Identities[s.Name] = status.ID
		if status.ID != s.Identity {
			clean.breakf("%s's identity is %s, not the snapshot's %s", s.Name, status.ID, s.Identity)
		}
		chain, err := listenerwire.DecodeRecoveryChain(s.Name, status.ID, status.Metadata)
		if err != nil {
			clean.breakf("%s's recovery records do not decode: %v", s.Name, err)
			continue
		}
		clean.RecoveryLinks[s.Name] = len(chain.Links())
		if n := len(chain.Links()); n > 0 {
			clean.breakf("%s holds %d recovery records", s.Name, n)
		}
	}
}

// judgeCheckpoints records in clean each slot's committed checkpoint after the start, and a break
// for each that names another identity of ENVOY_NOTIFICATIONS or ENVOY_MAILBOXES than the restored
// stream's (clean.Identities), that names a restore, which a rebuild past it records, or that lies
// behind the snapshot's, which a restore of envoy_fanout takes back.
func judgeCheckpoints(clean *CleanStartRecord, manifest *SnapshotManifest, checkpoints map[string]listenerwire.FanoutCheckpoint) {
	clean.Checkpoints = map[string]CleanCheckpoint{}
	for slot, c := range checkpoints {
		got := CleanCheckpoint{SourceStreamID: c.SourceStreamID, MailboxStreamID: c.MailboxStreamID, SourceSeq: c.SourceSeq,
			SnapshotSeq: manifest.Checkpoints[slot], RecoveryID: c.RecoveryID, RestoredThrough: c.RestoredThrough}
		clean.Checkpoints[slot] = got
		if want := clean.Identities[bus.Stream]; got.SourceStreamID != want {
			clean.breakf("checkpoint %s names ENVOY_NOTIFICATIONS identity %s, not %s", slot, got.SourceStreamID, want)
		}
		if want := clean.Identities[native.MailboxStream]; got.MailboxStreamID != "" && got.MailboxStreamID != want {
			clean.breakf("checkpoint %s names ENVOY_MAILBOXES identity %s, not %s", slot, got.MailboxStreamID, want)
		}
		if got.RecoveryID != "" || got.RestoredThrough != nil {
			clean.breakf("checkpoint %s names restore %q", slot, got.RecoveryID)
		}
		if got.SourceSeq < got.SnapshotSeq {
			clean.breakf("checkpoint %s is at %d, behind the snapshot's %d", slot, got.SourceSeq, got.SnapshotSeq)
		}
	}
	for slot := range manifest.Checkpoints {
		if _, ok := checkpoints[slot]; !ok {
			clean.breakf("checkpoint %s, which the snapshot holds, is gone", slot)
		}
	}
}

// judgeMarkers records in clean the markers fan-out wrote into ENVOY_MAILBOXES since the restore,
// by kind, and a break for each restore's marker among them (warmRestoreMarkers).
func judgeMarkers(clean *CleanStartRecord, markers map[string]int) {
	clean.Markers = markers
	for _, kind := range warmRestoreMarkers {
		if markers[kind] > 0 {
			clean.breakf("fan-out wrote %d %s markers into ENVOY_MAILBOXES since the restore", markers[kind], kind)
		}
	}
}

// readCheckpointValues reads each slot's committed checkpoint of setup's arm from envoy_fanout at
// its leader, by the slot's name: each partition's number and the router's routerSlotName. A slot
// with none is left out.
func readCheckpointValues(ctx context.Context, conn func(stream string) *nats.Conn, setup NativeSetup) (map[string]listenerwire.FanoutCheckpoint, error) {
	client := &bus.Client{Conn: conn(fullStoreStateStream)}
	slots := map[string]uint32{}
	for p := range setup.Partitions {
		slots[strconv.FormatUint(uint64(p), 10)] = p
	}
	if setup.Layout == NativeLayoutRouter {
		slots[routerSlotName] = store.RouterSlot
	}
	out := map[string]listenerwire.FanoutCheckpoint{}
	for name, slot := range slots {
		msg, err := client.LastBySubject(ctx, fullStoreStateStream, "$KV."+topology.FanoutStateBucket+"."+store.CheckpointKey(slot))
		if errors.Is(err, bus.ErrNoMessage) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if nats.Header(msg.Header).Get(kvOperationHeader) != "" {
			continue
		}
		checkpoint, err := listenerwire.DecodeFanout[listenerwire.FanoutCheckpoint](msg.Data)
		if err != nil {
			return nil, fmt.Errorf("%s at %d: %w", store.CheckpointKey(slot), msg.Sequence, err)
		}
		out[name] = checkpoint
	}
	return out, nil
}

// mailboxMarkersSince counts the markers ENVOY_MAILBOXES stored above after, by kind (a gap
// marker by its gap kind), through conn, with a headers-only ordered consumer that stops at the
// last sequence the stream held when the read began.
func mailboxMarkersSince(ctx context.Context, conn *nats.Conn, after uint64) (map[string]int, error) {
	counts := map[string]int{}
	info, err := readStreamInfo(ctx, conn, native.MailboxStream)
	if err != nil {
		return nil, err
	}
	if info.State.LastSeq <= after {
		return counts, nil
	}
	js, err := jetstream.New(conn)
	if err != nil {
		return nil, err
	}
	consumer, err := js.OrderedConsumer(ctx, native.MailboxStream, jetstream.OrderedConsumerConfig{FilterSubjects: []string{native.SessionMailboxPrefix + ">"},
		DeliverPolicy: jetstream.DeliverByStartSequencePolicy, OptStartSeq: after + 1, HeadersOnly: true, InactiveThreshold: storedKindsReadBound})
	if err != nil {
		return nil, err
	}
	for {
		msg, err := consumer.Next(jetstream.FetchMaxWait(storedKindsIdle))
		if errors.Is(err, jetstream.ErrNoMessages) || errors.Is(err, nats.ErrTimeout) {
			return counts, nil
		}
		if err != nil {
			return nil, err
		}
		meta, err := msg.Metadata()
		if err != nil {
			return nil, err
		}
		switch marker := msg.Headers().Get(native.HeaderMarker); marker {
		case "":
		case native.MarkerGap:
			counts[msg.Headers().Get(native.HeaderGapKind)]++
		default:
			counts[marker]++
		}
		if meta.Sequence.Stream >= info.State.LastSeq {
			return counts, nil
		}
	}
}

// routerTookBackLine is the line the read-once router logs where a restore of envoy_fanout took its
// checkpoint back (router.Router at the benchmark commit), which an ordinary restart never logs.
const routerTookBackLine = "a restore of envoy_fanout took the router's checkpoint back"

// finishWarmStart checks, after a warm phase's step, what only the phase shows of its start: the
// markers a restore writes that the step's stored kinds count in ENVOY_MAILBOXES past the
// snapshot's; the router's line of a checkpoint a restore took back in any replica's log since the
// start; and the first source stored after the clock (started) with a recipient that reads, which
// each of those recipients' frames must hold a copy of, with no gap before it. It answers "warm
// start broken" naming each break.
func (w *loadWorkload) finishWarmStart(record *WarmStartRecord, kinds *StoredKinds, snapshot *StoredKinds, stored []StoredMessage, frames []FrameTranscript, absent map[string]bool, started time.Time) error {
	clean := &record.CleanStart
	clean.PhaseMarkers = map[string]int{}
	count := func(k *StoredKinds, kind string) int {
		n := 0
		if k == nil {
			return 0
		}
		for _, row := range k.Kinds {
			if row.Store == native.MailboxStream && row.Kind == kind {
				n += int(row.Outside.Count + row.Inside.Count)
			}
		}
		return n
	}
	for _, kind := range warmRestoreMarkers {
		if added := count(kinds, kind) - count(snapshot, kind); added != 0 {
			clean.PhaseMarkers[kind] = added
			clean.breakf("the phase's stores hold %d %s markers past the snapshot's", added, kind)
		}
	}
	var since time.Time
	if len(record.Steps) > 0 {
		since = record.Steps[0].BeganAt
	}
	for _, id := range w.startedReplicas() {
		data, err := os.ReadFile(w.replicaLog(id))
		if err != nil {
			clean.breakf("%s's log does not read: %v", id, err)
			continue
		}
		if n := loggedSince(data, since, routerTookBackLine); n > 0 {
			clean.breakf("%s logged %q %d times since the warm start", id, routerTookBackLine, n)
		}
	}
	for _, m := range stored {
		if m.StoredAt.Before(started) {
			continue
		}
		var readers []string
		for _, r := range w.eligibility().EligibleRecipients(m).Recipients {
			if r.Kind == RecipientSession && !absent[r.ID] {
				readers = append(readers, r.ID)
			}
		}
		if len(readers) == 0 {
			continue
		}
		first := &FirstSourceCopy{Seq: m.StreamSeq, Recipients: readers, Copied: []string{}}
		for _, f := range frames {
			if f.StreamSeq == m.StreamSeq && !f.GapHeader && slices.Contains(readers, f.SessionID+"/"+f.Context) && !slices.Contains(first.Copied, f.SessionID+"/"+f.Context) {
				first.Copied = append(first.Copied, f.SessionID+"/"+f.Context)
			}
		}
		clean.FirstSource = first
		if len(first.Copied) != len(readers) {
			clean.breakf("the first source stored after the clock, %d, reached %d of its %d recipients that read", m.StreamSeq, len(first.Copied), len(readers))
		}
		break
	}
	return clean.err()
}

// loggedSince counts the lines of log at or after since whose message is msg.
func loggedSince(log []byte, since time.Time, msg string) int {
	n := 0
	for line := range bytes.Lines(log) {
		var entry struct {
			Time time.Time `json:"time"`
			Msg  string    `json:"msg"`
		}
		if json.Unmarshal(line, &entry) == nil && entry.Msg == msg && !entry.Time.Before(since) {
			n++
		}
	}
	return n
}

var _ warmStartSteps = (*warmRun)(nil)
