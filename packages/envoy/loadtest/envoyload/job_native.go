package envoyload

import (
	"bytes"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"

	"gopkg.in/yaml.v3"
)

// natsVersionPattern is a nats-server release version, with or without its leading v.
var natsVersionPattern = regexp.MustCompile(`^v?[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$`)

// benchmarkCommitWord is the commit a native run's fanoutproto build names, which the render
// resolves to its -benchmark-commit: the commit whose arms CI proved, which the harness commit
// merges but is not.
const benchmarkCommitWord = "benchmark"

// jobNATSBin is where each NATS pod of a native run keeps the nats-server it fetched from the NATS
// image, which its node runs in place of the worker image's own; the driver fetches the same build
// to the same path of its own pod for the record.
const jobNATSBin = "/work/builds/" + programNATSServer

// workerPattern is a cluster name a native run's Jobs are pinned to.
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
// the benchmark commit (-benchmark-commit), the worker its Jobs are pinned to (-worker), the NATS
// image (-nats-image) and the version it runs (-nats-version), which RenderJobManifest defaults
// before it asks, production's zones, which RunJobCommand reads from production, and the
// gate-only mode (-gate-only).
func (o JobRenderOptions) nativeInputProblems() []error {
	var errs []error
	if runFileDriver(o.RunFileData) != DriverNative {
		if o.ProfilesFile != "" || o.BenchmarkCommit != "" || o.NATSImage != "" || o.NATSVersion != "" || o.Worker != "" ||
			o.GateOnly || len(o.NATSZones) > 0 || len(o.ReplicaZones) > 0 {
			errs = append(errs, errors.New("-profiles, -benchmark-commit, -worker, -nats-image, -nats-version, -gate-only and production's zones are a native run's inputs, and the run file names driver listener"))
		}
		return errs
	}
	if len(o.NATSZones) != len(jobServers) || slices.Contains(o.NATSZones, "") {
		errs = append(errs, fmt.Errorf("the zone of each of production's %d NATS servers is required for a native run, whose NATS Jobs stand in them; it has %v", len(jobServers), o.NATSZones))
	}
	if len(o.ReplicaZones) == 0 || slices.Contains(o.ReplicaZones, "") {
		errs = append(errs, fmt.Errorf("the zones of production's listener pods are required for a native run, whose replicas' Job stands in them; it has %v", o.ReplicaZones))
	}
	for _, r := range []struct{ flag, value, what string }{
		{"-profiles", o.ProfilesFile, "the measured profiles file, with each input's source and capture"},
		{"-benchmark-commit", o.BenchmarkCommit, "the benchmark commit whose cmd/fanoutproto the run builds"},
		{"-worker", o.Worker, "the cluster all four of the run's Jobs are pinned to"},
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
	return errs
}

// stageNativeInputs is a native run file as the render stages it: measured_profiles holds the
// -profiles file whole with its name and SHA-256, the fanoutproto build's `commit: benchmark` is
// -benchmark-commit, and the nats-server build holds -nats-image as its digest and -nats-version
// as its version. A run file that writes measured_profiles, or the nats-server build's digest or
// version, itself is refused, so that no committed file holds a measured input or the image. A
// run on the listener is staged as it is.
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
	if o.GateOnly {
		native := mappingValue(root, "native")
		if native == nil || native.Kind != yaml.MappingNode {
			return nil, errors.New("run file: native is not a mapping the render can stage gate_only in")
		}
		native.Content = append(native.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "gate_only"},
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: "true"})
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
