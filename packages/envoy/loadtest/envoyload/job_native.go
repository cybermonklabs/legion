package envoyload

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"

	"gopkg.in/yaml.v3"
)

// natsVersionPattern is a nats-server release version, with or without its leading v.
var natsVersionPattern = regexp.MustCompile(`^v?[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$`)

// benchmarkCommitWord is the commit a native run's fanoutproto build names, which the render
// resolves to its -benchmark-commit: the commit whose arms CI proved, which the harness commit
// merges but is not.
const benchmarkCommitWord = "benchmark"

// jobNATSBin is where the driver puts the nats-server it fetches from the NATS image, which each
// NATS container of its pod runs in place of the worker image's own.
const jobNATSBin = "/work/builds/" + programNATSServer

// jobWorkDir is where every container of the Job mounts its work volume, and the driver's work
// directory there (envoy-run's -work-dir by default), under which each NATS server keeps its store.
const jobWorkDir = "/work"

// nativeStoreDir is server's JetStream store directory under the driver's work directory workDir.
func nativeStoreDir(workDir, server string) string {
	return filepath.Join(workDir, "nats", server)
}

// workerPattern is a cluster name a native run's Job is pinned to.
var workerPattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)

// runFileDriver is the driver data's run file names, "" where it names none or does not parse.
func runFileDriver(data []byte) string {
	var head struct {
		Driver string `yaml:"driver"`
	}
	if yaml.Unmarshal(data, &head) != nil {
		return ""
	}
	return head.Driver
}

// nativeInputProblems names each of a native run's external inputs the render lacks or cannot
// take, and refuses them beside a run on the listener: the measured profiles file (-profiles),
// the benchmark commit (-benchmark-commit), the worker its Job is pinned to (-worker), the NATS
// image (-nats-image) and the version it runs (-nats-version), which RenderJobManifest defaults
// before it asks, production's route round trip, which RunJobCommand reads from production, and
// the gate-only mode (-gate-only).
func (o JobRenderOptions) nativeInputProblems() []error {
	var errs []error
	if runFileDriver(o.RunFileData) != DriverNative {
		if o.ProfilesFile != "" || o.BenchmarkCommit != "" || o.NATSImage != "" || o.NATSVersion != "" || o.Worker != "" ||
			o.GateOnly || o.RouteRTT != nil || o.SnapshotBuild != "" {
			errs = append(errs, errors.New("-profiles, -benchmark-commit, -worker, -nats-image, -nats-version, -gate-only, -snapshot-build and production's route round trip are a native run's inputs, and the run file names driver listener"))
		}
		return errs
	}
	if err := o.RouteRTT.problem(); err != nil {
		errs = append(errs, err)
	}
	for _, r := range []struct{ flag, value, what string }{
		{"-profiles", o.ProfilesFile, "the measured profiles file, with each input's source and capture"},
		{"-benchmark-commit", o.BenchmarkCommit, "the benchmark commit whose cmd/fanoutproto the run builds"},
		{"-worker", o.Worker, "the cluster the run's Job is pinned to"},
		{"-nats-image", o.NATSImage, "the NATS image, pinned by its digest"},
		{"-nats-version", o.NATSVersion, "the nats-server version the NATS image runs"},
	} {
		if r.value == "" {
			errs = append(errs, fmt.Errorf("%s is required for a native run and has no default: %s", r.flag, r.what))
		}
	}
	if o.Worker != "" && !workerPattern.MatchString(o.Worker) {
		errs = append(errs, fmt.Errorf("-worker %q is not a cluster name", o.Worker))
	}
	if o.ProfilesFile != "" && len(o.Profiles) == 0 {
		errs = append(errs, fmt.Errorf("-profiles %s is empty", o.ProfilesFile))
	}
	if o.BenchmarkCommit != "" && !commitPattern.MatchString(o.BenchmarkCommit) {
		errs = append(errs, fmt.Errorf("-benchmark-commit %q is not a full commit", o.BenchmarkCommit))
	}
	if o.NATSImage != "" && !digestPattern.MatchString(o.NATSImage) {
		errs = append(errs, fmt.Errorf("-nats-image %q is not pinned by its digest (<image>@sha256:<digest>)", o.NATSImage))
	}
	if o.NATSVersion != "" && !natsVersionPattern.MatchString(o.NATSVersion) {
		errs = append(errs, fmt.Errorf("-nats-version %q is not a nats-server release version", o.NATSVersion))
	}
	if o.GateOnly && o.SnapshotBuild != "" {
		errs = append(errs, errors.New("-gate-only and -snapshot-build are refused together: a gate-only run builds nothing"))
	}
	return errs
}

// stageNativeInputs is a native run file as the render stages it: measured_profiles holds the
// -profiles file whole with its name and SHA-256, the fanoutproto build's `commit: benchmark` is
// -benchmark-commit, the nats-server build holds -nats-image as its digest and -nats-version as its
// version, and native.route_round_trip holds production's route round trip. A run file that writes
// measured_profiles, the nats-server build's digest or version, gate_only or route_round_trip
// itself is refused, so that no committed file holds a measured input or the image. A run on the
// listener is staged as it is.
func stageNativeInputs(data []byte, o JobRenderOptions) ([]byte, error) {
	rf, err := ParseRunFile(data)
	if err != nil || rf.Driver != DriverNative {
		return data, nil
	}
	if rf.MeasuredProfiles != nil {
		return nil, errors.New("run file: measured_profiles is the render's -profiles, never a committed value")
	}
	if rf.Native != nil && rf.Native.GateOnly {
		return nil, errors.New("run file: native.gate_only is the render's -gate-only, never a committed value")
	}
	if rf.Native != nil && rf.Native.RouteRoundTrip != nil {
		return nil, errors.New("run file: native.route_round_trip is production's reading, which the render stages, never a committed value")
	}
	if rf.Native != nil && (len(rf.Native.Snapshots) > 0 || rf.Native.SnapshotBuild != nil) {
		return nil, errors.New("run file: native.snapshots and native.snapshot_build are the render's, never committed values")
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("run file: %w", err)
	}
	root := doc.Content[0]
	builds := mappingValue(root, "builds")
	if builds == nil || builds.Kind != yaml.SequenceNode || len(builds.Content) != len(rf.Builds) {
		return nil, errors.New("run file: builds is not one list of builds")
	}
	for i, b := range rf.Builds {
		switch {
		case b.Program == programFanout && b.Commit != benchmarkCommitWord:
			return nil, fmt.Errorf("run file: builds[%d] (fanoutproto): commit is the render's -benchmark-commit, so the file writes commit: %s", i, benchmarkCommitWord)
		case b.Program == programFanout && o.BenchmarkCommit != "":
			mappingValue(builds.Content[i], "commit").SetString(o.BenchmarkCommit)
		case b.Program == programNATSServer:
			if b.Digest != "" || b.Version != "" {
				return nil, fmt.Errorf("run file: builds[%d] (nats-server): digest and version are the render's -nats-image and -nats-version, never committed values", i)
			}
			for _, field := range []struct{ key, value string }{{"digest", o.NATSImage}, {"version", o.NATSVersion}} {
				if field.value != "" {
					builds.Content[i].Content = append(builds.Content[i].Content,
						&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: field.key},
						&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: field.value})
				}
			}
		}
	}
	native := mappingValue(root, "native")
	if native == nil || native.Kind != yaml.MappingNode {
		return nil, errors.New("run file: native is not a mapping the render can stage its inputs in")
	}
	if o.GateOnly {
		native.Content = append(native.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "gate_only"},
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: "true"})
	}
	if o.SnapshotBuild != "" {
		var build yaml.Node
		if err := build.Encode(RunSnapshotBuild{Phase: o.SnapshotBuild}); err != nil {
			return nil, fmt.Errorf("run file: the snapshot build: %w", err)
		}
		native.Content = append(native.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "snapshot_build"}, &build)
	}
	if o.RouteRTT != nil {
		var reading yaml.Node
		if err := reading.Encode(o.RouteRTT); err != nil {
			return nil, fmt.Errorf("run file: production's route round trip: %w", err)
		}
		native.Content = append(native.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "route_round_trip"}, &reading)
	}
	if len(o.Profiles) > 0 {
		staged := &yaml.Node{Kind: yaml.MappingNode}
		for _, field := range [][2]string{
			{"source", filepath.Base(o.ProfilesFile)},
			{"sha256", sha256Hex(o.Profiles)},
			{"content", string(o.Profiles)},
		} {
			staged.Content = append(staged.Content,
				&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: field[0]},
				&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: field[1]})
		}
		root.Content = append(root.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "measured_profiles"}, staged)
	}
	var out bytes.Buffer
	enc := yaml.NewEncoder(&out)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		return nil, fmt.Errorf("run file: %w", err)
	}
	if err := enc.Close(); err != nil {
		return nil, fmt.Errorf("run file: %w", err)
	}
	return out.Bytes(), nil
}

// stageSnapshots is data, a native run file the render staged (stageNativeInputs) of plan, with the
// snapshot of each phase that starts warm (native.snapshots): the snapshot of the phase's
// population, by the id its identity gives (snapshotIdentity), whose index o.SnapshotIndex reads.
// It refuses a warm phase whose snapshot no build has made, naming the phase, the id and the
// population, since a phase that starts cold would measure its sessions' registrations. For a
// snapshot's build it stages nothing, and refuses a build of a snapshot another build has made.
func stageSnapshots(data []byte, plan *EffectiveRun, o JobRenderOptions) ([]byte, error) {
	if o.SnapshotIndex == nil {
		return nil, errors.New("the render reads no snapshot index, from which a native run takes its warm phases' snapshots")
	}
	ctx := context.Background()
	key := func(i int) (string, NativePopulation, error) {
		phase := plan.Phases[i]
		p, err := nativePhasePlan(phase, phase.Profiles[0], plan.Run.Seed, plan.Native.Setup.Partitions)
		if err != nil {
			return "", NativePopulation{}, fmt.Errorf("phase %s: %w", phase.Name, err)
		}
		return snapshotIdentity(plan, i, p.population).Key(), p.population, nil
	}
	if plan.Native.SnapshotBuild != "" {
		id, _, err := key(0)
		if err != nil {
			return nil, err
		}
		index, err := o.SnapshotIndex(ctx, id)
		if err != nil {
			return nil, err
		}
		if index != nil {
			return nil, fmt.Errorf("phase %s's snapshot %s exists, built by run %s; a build of it is refused", plan.Native.SnapshotBuild, id, index.BuildRun)
		}
		return data, nil
	}
	var snapshots []RunSnapshot
	for i, phase := range plan.Phases {
		if !plan.Native.Warm[i] {
			continue
		}
		id, population, err := key(i)
		if err != nil {
			return nil, err
		}
		index, err := o.SnapshotIndex(ctx, id)
		if err != nil {
			return nil, err
		}
		if index == nil {
			return nil, fmt.Errorf("phase %s starts warm from snapshot %s of population %s, which no build has made: render its build with -snapshot-build %s", phase.Name, id, population.Digest, phase.Name)
		}
		snapshots = append(snapshots, RunSnapshot{Phase: phase.Name, Key: id, Population: population.Digest, Manifest: index.Manifest,
			BuildRun: index.BuildRun, QuietAt: index.QuietAt, Bytes: index.Bytes})
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("run file: %w", err)
	}
	native := mappingValue(doc.Content[0], "native")
	var staged yaml.Node
	if err := staged.Encode(snapshots); err != nil {
		return nil, fmt.Errorf("run file: the snapshots: %w", err)
	}
	native.Content = append(native.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "snapshots"}, &staged)
	var out bytes.Buffer
	enc := yaml.NewEncoder(&out)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		return nil, fmt.Errorf("run file: %w", err)
	}
	if err := enc.Close(); err != nil {
		return nil, fmt.Errorf("run file: %w", err)
	}
	return out.Bytes(), nil
}
