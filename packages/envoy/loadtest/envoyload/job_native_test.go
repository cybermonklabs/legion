package envoyload

import (
	"encoding/base64"
	"os"
	"strings"
	"testing"
)

// nativeTestRunFiles are a committed run file of each arm.
var nativeTestRunFiles = []string{"runs/native/scan/load-p4-s20903.yaml", "runs/native/router/load-p4-s20903.yaml"}

// nativeTestImage stands for the production NATS image, pinned by a digest.
var nativeTestImage = "registry.example/nats@sha256:" + strings.Repeat("cd", 32)

// nativeTestBenchmarkCommit stands for the benchmark commit, which the harness commit merges.
var nativeTestBenchmarkCommit = strings.Repeat("be", 20)

// nativeTestOptions are the render's options for the committed run file name, with the synthetic
// profiles file of testdata, a benchmark commit, an image and a version.
func nativeTestOptions(t *testing.T, name string) JobRenderOptions {
	t.Helper()
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	profiles, err := os.ReadFile("testdata/profiles-native-synthetic.yaml")
	if err != nil {
		t.Fatal(err)
	}
	opts := jobTestOptions(string(data))
	opts.RunFile = "loadtest/envoyload/" + name
	opts.ProfilesFile, opts.Profiles = "profiles-native-synthetic.yaml", profiles
	opts.NATSImage, opts.NATSVersion, opts.BenchmarkCommit = nativeTestImage, "2.15.3", nativeTestBenchmarkCommit
	return opts
}

// A native run renders only from its external inputs: the measured profiles file, the benchmark
// commit and the production NATS image with its version. Without any of them the render of each
// arm's run file refuses, naming every input it lacks, and writes no Job.
func TestANativeRenderRefusesEachMissingInputByName(t *testing.T) {
	t.Parallel()
	for _, name := range nativeTestRunFiles {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			opts := nativeTestOptions(t, name)
			opts.ProfilesFile, opts.Profiles, opts.NATSImage, opts.NATSVersion, opts.BenchmarkCommit = "", nil, "", "", ""
			_, err := RenderJobManifest(opts)
			if err == nil {
				t.Fatal("the render wrote a Job with no measured profiles, no benchmark commit and no NATS image")
			}
			for _, input := range []string{"-profiles", "-benchmark-commit", "-nats-image", "-nats-version"} {
				if !strings.Contains(err.Error(), input) {
					t.Errorf("the refusal names no %s: %v", input, err)
				}
			}
			for _, missing := range []struct {
				input string
				drop  func(*JobRenderOptions)
			}{
				{"-profiles", func(o *JobRenderOptions) { o.ProfilesFile, o.Profiles = "", nil }},
				{"-benchmark-commit", func(o *JobRenderOptions) { o.BenchmarkCommit = "" }},
				{"-nats-image", func(o *JobRenderOptions) { o.NATSImage = "" }},
				{"-nats-version", func(o *JobRenderOptions) { o.NATSVersion = "" }},
			} {
				opts := nativeTestOptions(t, name)
				missing.drop(&opts)
				if _, err := RenderJobManifest(opts); err == nil || !strings.Contains(err.Error(), missing.input) {
					t.Errorf("without %s the render answers %v, want a refusal naming it", missing.input, err)
				}
			}
		})
	}
}

// The render refuses a measured profiles file that lacks a native input or axis, naming it, and
// takes a measured zero absent population as the value it is.
func TestANativeRenderNamesEachMeasuredInputItsProfilesLack(t *testing.T) {
	t.Parallel()
	name := nativeTestRunFiles[0]
	for _, c := range []struct {
		name, old, replacement, want string
	}{
		{"no absent population", "      absent_contexts: {value: 40, source: \"synthetic\", capture: \"testdata/profiles-native-synthetic.yaml\"}\n", "", "absent_contexts is missing"},
		{"an absent population of no value", "absent_contexts: {value: 40,", "absent_contexts: {value: null,", "absent_contexts"},
		{"no context cap", "      context_cap: {value: \"4\", source: \"synthetic\", capture: \"testdata/profiles-native-synthetic.yaml\"}\n", "", "native_inputs.context_cap is missing"},
		{"no writer bytes", "      writer_bytes: {value: \"8388608\", source: \"synthetic\", capture: \"testdata/profiles-native-synthetic.yaml\"}\n", "", "native_inputs.writer_bytes is missing"},
		{"an assumed live population", "live_sessions: {value: 300, source: \"synthetic\", capture: \"testdata/profiles-native-synthetic.yaml\"}", "live_sessions: {value: 300, assumed: \"a guess\"}", "live_sessions is assumed"},
		{"a provisional version", "provisional: false", "provisional: true", "provisional"},
		{"no family histogram", "          team: [{recipients: 2, share: 0.6}, {recipients: 10, share: 0.4}]\n", "", "recipients_per_message_by_family[team] is missing"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			opts := nativeTestOptions(t, name)
			edited := strings.Replace(string(opts.Profiles), c.old, c.replacement, 1)
			if edited == string(opts.Profiles) {
				t.Fatalf("the synthetic profiles file holds no %q", c.old)
			}
			opts.Profiles = []byte(edited)
			if _, err := RenderJobManifest(opts); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("the render answers %v, want a refusal naming %q", err, c.want)
			}
		})
	}
	t.Run("a measured zero absent population", func(t *testing.T) {
		t.Parallel()
		opts := nativeTestOptions(t, name)
		opts.Profiles = []byte(strings.Replace(string(opts.Profiles), "absent_contexts: {value: 40,", "absent_contexts: {value: 0,", 1))
		if _, err := RenderJobManifest(opts); err != nil {
			t.Fatalf("a measured zero absent population was refused: %v", err)
		}
	})
}

// With its inputs, the render of each arm's run file writes a Job that stages the measured
// profiles file whole with its SHA-256, the benchmark commit as the fanoutproto build's, the image
// and version as the nats-server build's, and has each node run that nats-server.
func TestANativeRenderStagesItsMeasuredInputs(t *testing.T) {
	t.Parallel()
	for _, name := range nativeTestRunFiles {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			opts := nativeTestOptions(t, name)
			job := renderJobForTest(t, opts)
			staged, err := base64.StdEncoding.DecodeString(driverEnv(t, job)["RUN_FILE_B64"].(string))
			if err != nil {
				t.Fatal(err)
			}
			rf, err := ParseRunFile(staged)
			if err != nil {
				t.Fatal(err)
			}
			if m := rf.MeasuredProfiles; m == nil || m.Content != string(opts.Profiles) || m.SHA256 != sha256Hex(opts.Profiles) || m.Source != opts.ProfilesFile {
				t.Errorf("the staged run file's measured_profiles is %+v, want the -profiles file whole", m)
			}
			rf.Harness.Commit = testHarnessCommit
			eff, err := ValidateRunFile(rf, nil)
			if err != nil {
				t.Fatalf("the staged run file does not validate: %v", err)
			}
			if eff.Native == nil || eff.Native.NATSVersion != "2.15.3" || eff.Native.Settings.ContextCap != 4 || eff.Native.Settings.Replicas != 3 {
				t.Errorf("the native run is %+v", eff.Native)
			}
			for _, b := range eff.Builds {
				if b.Program == programNATSServer && b.Digest != nativeTestImage {
					t.Errorf("the nats-server build is %+v, want the image %s", b, nativeTestImage)
				}
				if b.Program == programFanout && b.Commit != nativeTestBenchmarkCommit {
					t.Errorf("the fanoutproto build is %+v, want the benchmark commit %s", b, nativeTestBenchmarkCommit)
				}
			}
			for i := range jobServers {
				args := yamlAt(t, job, "spec", "template", "spec", "containers", i+1, "args", 0).(string)
				if !strings.Contains(args, "-nats-bin "+jobNATSBin) {
					t.Errorf("node %d runs no nats-server of the image: %s", i, args)
				}
			}
		})
	}
}
