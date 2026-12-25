package envoyload

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"math"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// measuredTestProfile is the measured profiles file's profile at scale.
func measuredTestProfile(t *testing.T, scale string) ResolvedProfile {
	t.Helper()
	data, err := os.ReadFile("profiles-measured-2026-12-24.yaml")
	if err != nil {
		t.Fatal(err)
	}
	pf, err := LoadProfiles(data)
	if err != nil {
		t.Fatal(err)
	}
	profile, err := ResolveProfile(pf, "measured-2026-12-24", scale, nil)
	if err != nil {
		t.Fatal(err)
	}
	return profile
}

// measuredTestPhase is a measured phase of profile: a ramp of 2 minutes and 15 minutes.
func measuredTestPhase(profile ResolvedProfile) EffectivePhase {
	return EffectivePhase{Name: "load", Ramp: 2 * time.Minute, Duration: 15 * time.Minute, Profiles: []ResolvedProfile{profile}}
}

// A native step's population is drawn by nativePopulationSeed whatever the run's seed, so the three
// engineering seeds of one arm and count share one snapshot: their committed run files stage one
// snapshot id for each phase they share, and their plans one population digest. Another arm and
// count stage another snapshot. A population whose sessions' registrations follow the run's own seed is another
// population, with another digest. Controls: a nativeSchedule that keeps the run seed's topic and
// context draws fails the first part; a populationOf that hashes only the sessions' ids fails the
// last.
func TestANativePopulationAndItsSnapshotAreTheSameForEverySeed(t *testing.T) {
	t.Parallel()
	seeds := []string{"runs/native/scan/load-p3-s20903.yaml", "runs/native/scan/load-p3-s20904.yaml"}
	first := nativeTestEffective(t, seeds[0])
	for _, file := range seeds[1:] {
		eff := nativeTestEffective(t, file)
		if eff.Run.Seed == first.Run.Seed {
			t.Fatalf("%s runs seed %d, the same as %s", file, eff.Run.Seed, seeds[0])
		}
		for name, got := range eff.Native.Snapshots {
			if snapshot := first.Native.Snapshots[name]; got.Key != snapshot.Key || got.Population != snapshot.Population {
				t.Errorf("phase %s of %s stages snapshot %s of population %s, want %s's %s of %s", name, file, got.Key, got.Population, seeds[0], snapshot.Key, snapshot.Population)
			}
		}
	}
	if len(first.Native.Snapshots) == 0 {
		t.Fatalf("%s stages no snapshot", seeds[0])
	}
	router := nativeTestEffective(t, "runs/native/router/load-p32-s20903.yaml")
	for name, snapshot := range router.Native.Snapshots {
		if snapshot.Key == first.Native.Snapshots[name].Key {
			t.Errorf("phase %s stages snapshot %s on both arms, want one an arm", name, snapshot.Key)
		}
	}

	profile := measuredTestProfile(t, "1")
	phase := measuredTestPhase(profile)
	var digest string
	for _, seed := range []int64{20903, 20904, 20905} {
		plan, err := nativePhasePlan(phase, profile, seed, 3)
		if err != nil {
			t.Fatal(err)
		}
		if digest == "" {
			digest = plan.population.Digest
		} else if plan.population.Digest != digest {
			t.Errorf("seed %d draws population %s, want seed 20903's %s", seed, plan.population.Digest, digest)
		}
	}
	runs, err := BuildSchedule(profile, 20904, phase.Duration+phase.Ramp)
	if err != nil {
		t.Fatal(err)
	}
	own := nativeSchedule(runs, &profile.Axes)
	for i := range own.Sessions {
		own.Sessions[i].Topics, own.Sessions[i].Contexts = runs.Sessions[i].Topics, runs.Sessions[i].Contexts
	}
	own.AbsentSessions = runs.AbsentSessions
	if slices.EqualFunc(own.Sessions, nativeSchedule(runs, &profile.Axes).Sessions, func(a, b ProfileSession) bool { return a.Topics == b.Topics && a.Contexts == b.Contexts }) {
		t.Fatal("seed 20904's own draws are seed 20903's")
	}
	plan, err := planNative(&own, nativeLayoutOf(&profile.Axes), 0)
	if err != nil {
		t.Fatal(err)
	}
	if plan.population.Digest == digest {
		t.Errorf("a population registered by seed 20904's own draws has digest %s, the same as seed 20903's", digest)
	}
}

// A warm phase of a committed run file restores the snapshot that the render of the same file with
// -snapshot-build <phase> builds, so each build serves the run it is rendered from; and at one
// count of an arm, each stress, fault and margin file's phase restores the load file's snapshot of
// its population, so the arm and count build one snapshot of each of its four: scale 1, scale 10,
// the fanout stress and the margin. Control: a snapshotIdentity that keys the phase's index fails
// it.
func TestEachWarmPhaseRestoresTheSnapshotItsBuildMakes(t *testing.T) {
	t.Parallel()
	measured, err := os.ReadFile("profiles-measured-2026-12-24.yaml")
	if err != nil {
		t.Fatal(err)
	}
	files := map[string][]string{
		NativeLayoutScan:   {"load-p2-s20903", "reconnect-all-p2-s20903", "kill-delivering-replica-p2-s20903", "broad-follow-p2-s20903", "margin-p2-s20903"},
		NativeLayoutRouter: {"load-p2-s20903", "reconnect-all-p2-s20903", "kill-router-owner-p2-s20903", "broad-follow-p2-s20903", "margin-p2-s20903"},
	}
	for layout, names := range files {
		t.Run(layout, func(t *testing.T) {
			t.Parallel()
			restored := map[string]map[string]string{}
			for _, name := range names {
				file := "runs/native/" + layout + "/" + name + ".yaml"
				opts := nativeTestOptions(t, file)
				opts.ProfilesFile, opts.Profiles = "profiles-measured-2026-12-24.yaml", measured
				eff := renderedNativeRun(t, opts)
				for i, phase := range eff.Phases {
					if !eff.Native.Warm[i] {
						continue
					}
					staged := eff.Native.Snapshots[phase.Name].Key
					build := opts
					build.SnapshotBuild = phase.Name
					var built string
					build.SnapshotIndex = func(_ context.Context, key string) (*SnapshotIndex, error) {
						built = key
						return nil, nil
					}
					if _, err := RenderJobManifest(build); err != nil {
						t.Fatalf("the build of phase %s of %s: %v", phase.Name, file, err)
					}
					if built != staged {
						t.Errorf("phase %s of %s restores snapshot %s, and its build makes %s", phase.Name, file, staged, built)
					}
					population := "scale " + phase.Profiles[0].Scale
					if phase.Margin != nil {
						population = "margin"
					}
					if restored[population] == nil {
						restored[population] = map[string]string{}
					}
					restored[population][staged] = name + "/" + phase.Name
				}
			}
			if len(restored) != 4 {
				t.Errorf("the arm's files at count 2 restore the populations %v, want 4", slices.Sorted(maps.Keys(restored)))
			}
			for population, snapshots := range restored {
				if len(snapshots) != 1 {
					t.Errorf("the arm's files at count 2 restore %d snapshots of %s, want one: %v", len(snapshots), population, snapshots)
				}
			}
		})
	}
}

// A native population follows the profile it is drawn from: its live sessions' topic counts and
// contexts and its absent sessions' contexts take each bucket's share of the profile's
// topics_per_session and contexts_per_session within 2 points, its session topics a session are the
// profile's mean within 2%, and its audience follows a session stay below the session topics.
// Control: a nativeSchedule that draws no topics for a native session fails it.
func TestANativePopulationTakesItsProfilesDistributions(t *testing.T) {
	t.Parallel()
	profile := measuredTestProfile(t, "1")
	phase := measuredTestPhase(profile)
	schedule, err := BuildSchedule(profile, 20904, phase.Duration+phase.Ramp)
	if err != nil {
		t.Fatal(err)
	}
	plan, schedule, err := planNativeStep(schedule, profile, 0)
	if err != nil {
		t.Fatal(err)
	}
	shares := func(name string, values []int, buckets []float64, want []float64) {
		t.Helper()
		for i, bucket := range buckets {
			n := 0
			for _, v := range values {
				if float64(v) == bucket {
					n++
				}
			}
			if got := float64(n) / float64(len(values)); math.Abs(got-want[i]) > 0.02 {
				t.Errorf("%s: %g holds a share of %.4f, want the profile's %.4f", name, bucket, got, want[i])
			}
		}
	}
	var topics, contexts []int
	for _, s := range schedule.Sessions {
		topics = append(topics, s.Topics)
		contexts = append(contexts, s.Contexts)
	}
	var topicBuckets, topicShares, contextBuckets, contextShares []float64
	for _, b := range profile.Axes.TopicsPerSession.Value {
		topicBuckets, topicShares = append(topicBuckets, b.Topics), append(topicShares, b.Share)
	}
	for _, b := range profile.Axes.ContextsPerSession.Value {
		contextBuckets, contextShares = append(contextBuckets, b.Contexts), append(contextShares, b.Share)
	}
	shares("live topics_per_session", topics, topicBuckets, topicShares)
	shares("live contexts_per_session", contexts, contextBuckets, contextShares)
	shares("absent contexts_per_session", schedule.AbsentSessions, contextBuckets, contextShares)
	follows := plan.population.Follows
	if follows.ProfileTopics == 0 || math.Abs(follows.SessionTopics-follows.ProfileTopics) > 0.02*follows.ProfileTopics {
		t.Errorf("the population's session topics a session are %.4f, want the profile's %.4f within 2%%", follows.SessionTopics, follows.ProfileTopics)
	}
	if follows.AudienceFollows <= 0 || follows.AudienceFollows >= follows.SessionTopics || follows.Total != follows.SessionTopics+follows.AudienceFollows {
		t.Errorf("the population follows %+v a session, want audience follows above 0 and below the session topics, adding to the total", follows)
	}
}

// cleanTestManifest is a snapshot of the two streams fan-out reads a restore from, with a checkpoint
// of partition 0 and of the router.
func cleanTestManifest() *SnapshotManifest {
	return &SnapshotManifest{Key: "k", Streams: []SnapshotStream{{Name: bus.Stream, Identity: "notifications-1"}, {Name: native.MailboxStream, Identity: "mailboxes-1"}},
		Checkpoints: map[string]uint64{"0": 10, routerSlotName: 10}}
}

// The clean-start check passes a start that holds the snapshot's identities, no recovery record,
// checkpoints of those identities past the snapshot's that name no restore, and no restore's
// marker; it fails "warm start broken", naming the break, for each restore fan-out could read or
// write. Control: a judgeCheckpoints that does not read a checkpoint's restore fails it.
func TestACleanStartFailsOnARestoreFanOutReads(t *testing.T) {
	t.Parallel()
	recovery, err := listenerwire.EncodeCatchup(listenerwire.CatchupRecoveryRecord{RecoveryID: "restore-1", PreviousStreamID: "notifications-0", StreamID: "notifications-1", RestoredThrough: 5})
	if err != nil {
		t.Fatal(err)
	}
	type start struct {
		statuses    map[string]bus.StreamStatus
		checkpoints map[string]listenerwire.FanoutCheckpoint
		markers     map[string]int
	}
	clean := func() start {
		return start{
			statuses: map[string]bus.StreamStatus{bus.Stream: {ID: "notifications-1"}, native.MailboxStream: {ID: "mailboxes-1"}},
			checkpoints: map[string]listenerwire.FanoutCheckpoint{
				"0":            {SourceStreamID: "notifications-1", MailboxStreamID: "mailboxes-1", SourceSeq: 12},
				routerSlotName: {SourceStreamID: "notifications-1", SourceSeq: 10},
			},
			markers: map[string]int{native.MarkerRegistration: 3},
		}
	}
	judge := func(s start) (*CleanStartRecord, error) {
		record := &CleanStartRecord{}
		judgeStreams(record, cleanTestManifest(), s.statuses)
		judgeCheckpoints(record, cleanTestManifest(), s.checkpoints)
		judgeMarkers(record, s.markers)
		return record, record.err()
	}
	if record, err := judge(clean()); err != nil || !record.Clean || record.Identities[bus.Stream] != "notifications-1" || record.Checkpoints["0"].SnapshotSeq != 10 {
		t.Fatalf("a clean start answers %v with %+v, want it clean, recording what it read", err, record)
	}
	restored := uint64(5)
	cases := []struct {
		name   string
		break_ func(*start)
		want   string
	}{
		{"another identity", func(s *start) { s.statuses[bus.Stream] = bus.StreamStatus{ID: "notifications-2"} }, "not the snapshot's notifications-1"},
		{"a recovery record", func(s *start) {
			s.statuses[bus.Stream] = bus.StreamStatus{ID: "notifications-1", Metadata: map[string]string{listenerwire.CatchupRecoveryMetadataPrefix + "notifications-1": string(recovery)}}
		}, "holds 1 recovery records"},
		{"a checkpoint of another identity", func(s *start) {
			c := s.checkpoints["0"]
			c.MailboxStreamID = "mailboxes-0"
			s.checkpoints["0"] = c
		}, "names ENVOY_MAILBOXES identity mailboxes-0"},
		{"a checkpoint naming a restore", func(s *start) {
			c := s.checkpoints["0"]
			c.RecoveryID, c.RestoredThrough = "restore-1", &restored
			s.checkpoints["0"] = c
		}, `names restore "restore-1"`},
		{"a checkpoint taken back", func(s *start) {
			c := s.checkpoints[routerSlotName]
			c.SourceSeq = 9
			s.checkpoints[routerSlotName] = c
		}, "behind the snapshot's 10"},
		{"a checkpoint gone", func(s *start) { delete(s.checkpoints, routerSlotName) }, "checkpoint router, which the snapshot holds, is gone"},
	}
	for _, kind := range warmRestoreMarkers {
		cases = append(cases, struct {
			name   string
			break_ func(*start)
			want   string
		}{"a " + kind + " marker", func(s *start) { s.markers[kind] = 1 }, "1 " + kind + " markers"})
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := clean()
			c.break_(&s)
			record, err := judge(s)
			if err == nil || !strings.HasPrefix(err.Error(), "warm start broken: ") || !strings.Contains(err.Error(), c.want) || record.Clean {
				t.Errorf("a start with %s answers %v (clean %t), want \"warm start broken\" naming %q", c.name, err, record.Clean, c.want)
			}
		})
	}
}

// warmTestSteps records the order a warm start runs its steps in, failing the step named fail.
type warmTestSteps struct {
	calls []string
	fail  string
}

func (s *warmTestSteps) step(name string) error {
	s.calls = append(s.calls, name)
	if name == s.fail {
		return errors.New("planted")
	}
	return nil
}

func (s *warmTestSteps) stopFanout(context.Context) error      { return s.step("stop") }
func (s *warmTestSteps) restore(context.Context) error         { return s.step("restore") }
func (s *warmTestSteps) startFanout(context.Context) error     { return s.step("start") }
func (s *warmTestSteps) checkCleanStart(context.Context) error { return s.step("check") }

// A warm start stops fan-out, restores the snapshot, starts fan-out and checks its start, in that
// order, each recorded with when it began and ended; the phase's clock, which starts once the warm
// start returns, comes after all four. A step that fails stops the rest and the clock, naming the
// step. Control: a runWarmStart that starts fan-out before the restore fails it.
func TestAWarmStartStopsRestoresStartsAndChecksBeforeItsClock(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	run := func(steps *warmTestSteps, record *WarmStartRecord) error {
		err := runWarmStart(ctx, steps, record)
		if err == nil {
			steps.calls = append(steps.calls, "clock")
		}
		return err
	}
	steps := &warmTestSteps{}
	record := &WarmStartRecord{Phase: "load"}
	if err := run(steps, record); err != nil {
		t.Fatal(err)
	}
	want := []string{"stop", "restore", "start", "check", "clock"}
	if !slices.Equal(steps.calls, want) {
		t.Fatalf("a warm start runs %v, want %v", steps.calls, want)
	}
	for i, step := range record.Steps {
		if step.Name != want[i] || step.EndedAt == nil || step.EndedAt.Before(step.BeganAt) || (i > 0 && step.BeganAt.Before(*record.Steps[i-1].EndedAt)) {
			t.Errorf("step %d is recorded as %+v, want %s, begun after the step before ended", i, step, want[i])
		}
	}
	failing := &warmTestSteps{fail: "restore"}
	failed := &WarmStartRecord{Phase: "load"}
	err := run(failing, failed)
	if !slices.Equal(failing.calls, []string{"stop", "restore"}) || err == nil || !strings.Contains(err.Error(), "phase load's warm start: restore: planted") || len(failed.Steps) != 2 {
		t.Errorf("a failed restore runs %v and answers %v with steps %+v, want stop and restore alone, naming the restore", failing.calls, err, failed.Steps)
	}
}

// validateTestDef holds value's JSON to results-v1.schema.json's $defs.def.
func validateTestDef(t *testing.T, def string, value any) map[string]any {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if err := resultsSchema(t, "#/$defs/"+def).Validate(doc); err != nil {
		t.Errorf("the record violates $defs.%s:\n%v\n%s", def, err, data)
	}
	var fields map[string]any
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	return fields
}

// A warm phase's record names its snapshot, the snapshot's build run, its age at the restore and
// the restore's duration, and a snapshot's build names the snapshot, its population and its
// catch-up's throughput, each as the results schema requires. Control: a WarmStartRecord without
// its build run fails it.
func TestAWarmStartAndASnapshotBuildRecordTheirSnapshot(t *testing.T) {
	t.Parallel()
	key := strings.Repeat("ab", 32)
	quiet := time.Date(2026, 12, 25, 8, 0, 0, 0, time.UTC)
	population := NativePopulation{Digest: strings.Repeat("cd", 32), DrawKey: nativeDrawKey, Sessions: 2, AbsentSessions: 1, Contexts: 4, RegistrationSources: 12,
		Follows: NativeFollows{SessionTopics: 3.5, AudienceFollows: 0.25, Total: 3.75, ProfileTopics: 3.55}}
	warm := &WarmStartRecord{Phase: "load", Snapshot: key, Population: population, BuildRun: "snap-load-p1", QuietAt: &quiet, AgeS: new(3600.0),
		Steps: []WarmStartStep{{Name: "stop", BeganAt: quiet, EndedAt: &quiet}}, Bytes: 1 << 30, DownloadS: new(60.0), RestoreS: new(90.0),
		Streams:    []RestoredStream{{Name: bus.Stream, Identity: "notifications-1", FirstSeq: 1, LastSeq: 10, Messages: 10, Consumers: []string{}, S: 1.5}},
		CleanStart: CleanStartRecord{Clean: true}}
	fields := validateTestDef(t, "warm_start", warm)
	if fields["snapshot"] != key || fields["build_run"] != "snap-load-p1" || fields["restore_s"] != 90.0 || fields["age_s"] != 3600.0 {
		t.Errorf("the warm start records %v, want its snapshot, build run, age and restore's duration", fields)
	}
	build := &SnapshotBuild{Phase: "load", Layout: NativeLayoutScan, Partitions: 1, Scale: "fanout", Kind: "load", DrawKey: nativeDrawKey, RunID: "snap-load-p1",
		BeganAt: quiet, Sources: 909720, SourcesPerS: new(70.0), QuietAt: &quiet, Snapshot: key, Population: population, Bytes: 1 << 30}
	fields = validateTestDef(t, "snapshot_build", build)
	if fields["snapshot"] != key || fields["sources_per_s"] != 70.0 || fields["run_id"] != "snap-load-p1" {
		t.Errorf("the build records %v, want its snapshot, run and throughput", fields)
	}
}

// A snapshot is refused at its restore older than snapshotMaxAge, 40 hours, from its quiet point,
// and where a stream's age removes one of its messages before the run's deadline; the liveness
// bucket, whose keys age out in seconds, is never refused. Control: a snapshotMaxAge of 48 hours
// fails it.
func TestASnapshotOlderThanFortyHoursIsRefusedAtItsRestore(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	manifest := func(age time.Duration) *SnapshotManifest {
		quiet := now.Add(-age)
		return &SnapshotManifest{Key: "k", QuietAt: quiet, Streams: []SnapshotStream{
			{Name: "ENVOY_CONTROL", Messages: 1, FirstTime: quiet.Add(-time.Hour), MaxAge: 48 * time.Hour},
			{Name: fanoutLivenessStream, Messages: 1, FirstTime: quiet, MaxAge: 7 * time.Second},
		}}
	}
	deadline := now.Add(9 * time.Hour)
	if problem := snapshotAgeProblem(manifest(39*time.Hour), now, now.Add(time.Hour)); problem != "" {
		t.Errorf("a snapshot 39 hours old is refused: %s", problem)
	}
	if problem := snapshotAgeProblem(manifest(41*time.Hour), now, deadline); !strings.Contains(problem, "41h0m0s old at its restore, past 40h0m0s") {
		t.Errorf("a snapshot 41 hours old answers %q, want a refusal naming its age and 40 hours", problem)
	}
	if problem := snapshotAgeProblem(manifest(39*time.Hour), now, deadline); !strings.Contains(problem, "ENVOY_CONTROL") {
		t.Errorf("a snapshot whose ENVOY_CONTROL message ages out before the deadline answers %q, want a refusal naming the stream", problem)
	}
}
