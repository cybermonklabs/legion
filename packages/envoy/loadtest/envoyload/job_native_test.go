package envoyload

import (
	"cmp"
	"encoding/base64"
	"errors"
	"io"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// nativeTestRunFiles are a committed run file of each arm.
var nativeTestRunFiles = []string{"runs/native/scan/load-p4-s20903.yaml", "runs/native/router/load-p4-s20903.yaml"}

// nativeTestImage stands for the production NATS image, pinned by a digest.
var nativeTestImage = "registry.example/nats@sha256:" + strings.Repeat("cd", 32)

// nativeTestBenchmarkCommit stands for the benchmark commit, which the harness commit merges.
var nativeTestBenchmarkCommit = strings.Repeat("be", 20)

// nativeTestOptions are the render's options for the committed run file name, with the synthetic
// profiles file of testdata, a benchmark commit, an image and a version, the worker the four Jobs
// are pinned to, and production's zones: a hub NATS server in each of three, and the listener in
// one of them.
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
	opts.Worker = "worker-1"
	opts.NATSZones, opts.ReplicaZones = []string{"us-west1-c", "us-west1-b", "us-west1-a"}, []string{"us-west1-b"}
	return opts
}

// A native run renders only from its external inputs: the measured profiles file, the benchmark
// commit and the worker its four Jobs are pinned to. Without any of them the render of each arm's
// run file refuses, naming every input it lacks, and writes no Job; the NATS image and its version
// have a default (TestANativeRunsNATSImageDefaultsToTheHubImage). A listener run takes no worker.
func TestANativeRenderRefusesEachMissingInputByName(t *testing.T) {
	t.Parallel()
	for _, name := range nativeTestRunFiles {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			opts := nativeTestOptions(t, name)
			opts.ProfilesFile, opts.Profiles, opts.BenchmarkCommit, opts.Worker = "", nil, "", ""
			_, err := RenderJobManifest(opts)
			if err == nil {
				t.Fatal("the render wrote a Job with no measured profiles, no benchmark commit and no worker")
			}
			for _, input := range []string{"-profiles", "-benchmark-commit", "-worker"} {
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
				{"-worker", func(o *JobRenderOptions) { o.Worker = "" }},
				{"-worker", func(o *JobRenderOptions) { o.Worker = "not a cluster" }},
				{"zone", func(o *JobRenderOptions) { o.NATSZones = nil }},
				{"zone", func(o *JobRenderOptions) { o.NATSZones = []string{"us-west1-c", "us-west1-b"} }},
				{"zone", func(o *JobRenderOptions) { o.ReplicaZones = nil }},
			} {
				opts := nativeTestOptions(t, name)
				missing.drop(&opts)
				if _, err := RenderJobManifest(opts); err == nil || !strings.Contains(err.Error(), missing.input) {
					t.Errorf("without %s the render answers %v, want a refusal naming it", missing.input, err)
				}
			}
		})
	}
	listener := jobTestOptions(jobTestLoadRun)
	listener.Worker = "worker-1"
	if _, err := RenderJobManifest(listener); err == nil || !strings.Contains(err.Error(), "-worker") {
		t.Errorf("a listener run with a worker renders: %v, want a refusal naming -worker", err)
	}
}

// syntheticEntry is the synthetic profiles file's form of one sourced input of value.
func syntheticEntry(value string) string {
	return `{value: "` + value + `", source: "synthetic", capture: "testdata/profiles-native-synthetic.yaml"}`
}

// The render refuses a measured profiles file that lacks a native input, an axis or a term of a
// reserved stream's soft limit, or that declares fewer fan-out writers on a stream than the run's
// layout and partitions start there, naming it, and takes a measured zero, an evidenced zero term
// or an exact writer count as the value it is.
func TestANativeRenderNamesEachMeasuredInputItsProfilesLack(t *testing.T) {
	t.Parallel()
	scan, router := nativeTestRunFiles[0], nativeTestRunFiles[1]
	const mailboxes, notifications = "native_inputs.reserved_streams.ENVOY_MAILBOXES", "native_inputs.reserved_streams.ENVOY_NOTIFICATIONS"
	reservation := "- {owner: synthetic-reservation-owner, value: \"10000\", source: \"synthetic\", capture: \"testdata/profiles-native-synthetic.yaml\"}"
	type edit struct{ old, replacement string }
	edited := func(t *testing.T, file string, edits ...edit) JobRenderOptions {
		t.Helper()
		opts := nativeTestOptions(t, cmp.Or(file, scan))
		profiles := string(opts.Profiles)
		for _, e := range edits {
			next := strings.Replace(profiles, e.old, e.replacement, 1)
			if next == profiles {
				t.Fatalf("the synthetic profiles file holds no %q", e.old)
			}
			profiles = next
		}
		opts.Profiles = []byte(profiles)
		return opts
	}
	for _, c := range []struct {
		name  string
		file  string
		edits []edit
		want  string
	}{
		{"no absent population", "", []edit{{"      absent_contexts: {value: 40, source: \"synthetic\", capture: \"testdata/profiles-native-synthetic.yaml\"}\n", ""}}, "absent_contexts is missing"},
		{"an absent population of no value", "", []edit{{"absent_contexts: {value: 40,", "absent_contexts: {value: null,"}}, "absent_contexts"},
		{"no context cap", "", []edit{{"      context_cap: " + syntheticEntry("4") + "\n", ""}}, "native_inputs.context_cap is missing"},
		{"no reading age", "", []edit{{"      reading_age: " + syntheticEntry("2s") + "\n", ""}}, "native_inputs.reading_age is missing"},
		{"no clock-rate error", "", []edit{{"      clock_rate_error: " + syntheticEntry("0.0001") + "\n", ""}}, "native_inputs.clock_rate_error is missing"},
		{"a negative clock-rate error", "", []edit{{"clock_rate_error: {value: \"0.0001\"", "clock_rate_error: {value: \"-0.0001\""}}, "native_inputs.clock_rate_error \"-0.0001\""},
		{"a clock-rate error of one", "", []edit{{"clock_rate_error: {value: \"0.0001\"", "clock_rate_error: {value: \"1\""}}, "native_inputs.clock_rate_error"},
		{"a clock-rate error above one", "", []edit{{"clock_rate_error: {value: \"0.0001\"", "clock_rate_error: {value: \"1.1\""}}, "native_inputs.clock_rate_error"},
		{"no reserved notification stream", "", []edit{{"        ENVOY_NOTIFICATIONS:\n", "        ENVOY_OTHER:\n"}}, notifications + " is missing"},
		{"a writer inventory of no source", "", []edit{{"          inventory_source: \"synthetic declared inventory, including provisioned role-service cells\"\n", ""}}, mailboxes + ".inventory_source is missing"},
		{"no fan-out writer", "", []edit{{"            - class: fanout\n", "            - class: other_writer\n"}}, mailboxes + ".writers holds no class fanout"},
		{"no fan-out B_w on the notification stream", "", []edit{{"writer_bytes: {value: \"2000000\",", "writer_bytes: {value: null,"}}, notifications + ".writers[0].writer_bytes is missing"},
		{"no D term", "", []edit{{"          d:\n            - {owner: synthetic-replacement-owner, value: \"20000\", source: \"synthetic\", capture: \"testdata/profiles-native-synthetic.yaml\"}\n", ""}}, mailboxes + ".d is missing"},
		{"a zero term with no evidence", "", []edit{{reservation, strings.Replace(reservation, `"10000"`, `"0"`, 1)}}, mailboxes + ".c[0] is 0 with no evidence"},
		{"a soft limit its terms do not give", "", []edit{{"soft_limit: {value: \"967770000\"", "soft_limit: {value: \"967770001\""}}, mailboxes + ".soft_limit"},
		// Four partitions start four mailbox writers on the scanning arm; S follows the understated
		// count, so only the count is refused.
		{"an understated scan mailbox writer count", scan, []edit{
			{"cells: {value: \"32\"", "cells: {value: \"3\""},
			{"soft_limit: {value: \"967770000\"", "soft_limit: {value: \"996770000\""},
		}, mailboxes + ".writers[fanout].cells"},
		// Four partitions and the router start five notification writers on the read-once arm.
		{"an understated router notification writer count", router, []edit{
			{"cells: {value: \"33\"", "cells: {value: \"4\""},
			{"soft_limit: {value: \"933770000\"", "soft_limit: {value: \"991770000\""},
		}, notifications + ".writers[fanout].cells"},
		{"an assumed live population", "", []edit{{"live_sessions: {value: 300, source: \"synthetic\", capture: \"testdata/profiles-native-synthetic.yaml\"}", "live_sessions: {value: 300, assumed: \"a guess\"}"}}, "live_sessions is assumed"},
		{"a provisional version", "", []edit{{"provisional: false", "provisional: true"}}, "provisional"},
		{"no family histogram", "", []edit{{"          team: [{recipients: 2, share: 0.6}, {recipients: 10, share: 0.4}]\n", ""}}, "recipients_per_message_by_family[team] is missing"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if _, err := RenderJobManifest(edited(t, c.file, c.edits...)); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("the render answers %v, want a refusal naming %q", err, c.want)
			}
		})
	}
	for _, c := range []struct {
		name  string
		file  string
		edits []edit
	}{
		{"a valid fractional clock-rate error", "", []edit{{"clock_rate_error: {value: \"0.0001\"", "clock_rate_error: {value: \"0.25\""}}},
		{"a measured zero absent population", "", []edit{{"absent_contexts: {value: 40,", "absent_contexts: {value: 0,"}}},
		{"an evidenced zero term", "", []edit{
			{reservation, strings.Replace(reservation, `"10000", source: "synthetic", capture: "testdata/profiles-native-synthetic.yaml"}`, `"0", source: "synthetic", capture: "testdata/profiles-native-synthetic.yaml", evidence: "synthetic: the run provisions no reservation"}`, 1)},
			{"soft_limit: {value: \"967770000\"", "soft_limit: {value: \"967780000\""},
		}},
		{"exact router writer counts", router, []edit{
			{"cells: {value: \"32\"", "cells: {value: \"4\""},
			{"soft_limit: {value: \"967770000\"", "soft_limit: {value: \"995770000\""},
			{"cells: {value: \"33\"", "cells: {value: \"5\""},
			{"soft_limit: {value: \"933770000\"", "soft_limit: {value: \"989770000\""},
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if _, err := RenderJobManifest(edited(t, c.file, c.edits...)); err != nil {
				t.Fatalf("the render refused it: %v", err)
			}
		})
	}
}

// renderJobsForTest is each document of the rendered manifest, in order.
func renderJobsForTest(t *testing.T, opts JobRenderOptions) []map[string]any {
	t.Helper()
	manifest, err := RenderJobManifest(opts)
	if err != nil {
		t.Fatal(err)
	}
	dec := yaml.NewDecoder(strings.NewReader(manifest))
	var jobs []map[string]any
	for {
		var job map[string]any
		if err := dec.Decode(&job); errors.Is(err, io.EOF) {
			return jobs
		} else if err != nil {
			t.Fatalf("the rendered manifest is not YAML: %v\n%s", err, manifest)
		}
		jobs = append(jobs, job)
	}
}

// With its inputs, the render of each arm's run file writes four Jobs, each pinned to the run's
// worker by its pod template's annotation, each with Kueue's wait-for-pods-ready annotation at the
// NATS wait bound, and none with a queue label. The driver Job stages the measured profiles file
// whole with its SHA-256, the benchmark commit as the fanoutproto build's, and the image and
// version as the nats-server build's; each replica of the measured count runs in a container of
// its own after the driver, at the deciding run's recorded replica limits, requests equal to
// limits, under the supervisor that starts its program on the driver's request. Each NATS server
// runs in a Job of its own, named for the run and the server, at the deciding run's recorded NATS
// limits, requests equal to limits, under a supervisor that fetches the image's nats-server, writes
// its pod's IP under the run's cluster folder and serves its control over HTTP.
func TestANativeRenderStagesItsMeasuredInputs(t *testing.T) {
	t.Parallel()
	for _, name := range nativeTestRunFiles {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			opts := nativeTestOptions(t, name)
			jobs := renderJobsForTest(t, opts)
			if len(jobs) != 1+len(jobServers) {
				t.Fatalf("the render wrote %d Jobs, want the driver's and one for each NATS server", len(jobs))
			}
			job := jobs[0]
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
			if eff.Native == nil || eff.Native.NATSVersion != "2.15.3" {
				t.Fatalf("the native run is %+v", eff.Native)
			}
			want := NativeSettings{ContextCap: 4, Replicas: 3, MailboxesHardLimit: 1000000000, NotificationsHardLimit: 1000000000,
				MailboxesSoftLimit: 967770000, NotificationsSoftLimit: 933770000, ReadingAge: 2 * time.Second, ClockRateError: 0.0001,
				MailboxesWriterBytes: 1000000, NotificationsWriterBytes: 2000000, MailboxesFanoutWriters: 32, NotificationsFanoutWriters: 33}
			if eff.Native.Settings != want {
				t.Errorf("the native settings are %+v, want %+v", eff.Native.Settings, want)
			}
			for _, b := range eff.Builds {
				if b.Program == programNATSServer && b.Digest != nativeTestImage {
					t.Errorf("the nats-server build is %+v, want the image %s", b, nativeTestImage)
				}
				if b.Program == programFanout && b.Commit != nativeTestBenchmarkCommit {
					t.Errorf("the fanoutproto build is %+v, want the benchmark commit %s", b, nativeTestBenchmarkCommit)
				}
			}
			if eff.Run.NATS.Memory != "32Gi" || eff.NATSMemory != 32<<30 {
				t.Errorf("the native run's NATS memory is %s (%d bytes), want the deciding run's 32Gi", eff.Run.NATS.Memory, eff.NATSMemory)
			}
			for i, j := range jobs {
				if ready := yamlAt(t, j, "metadata", "annotations", "kueue.x-k8s.io/wait-for-pods-ready"); ready != `{"timeoutSeconds": 1800}` {
					t.Errorf("Job %d's wait-for-pods-ready is %v, want the NATS wait bound of 1800 seconds", i, ready)
				}
				if pin := yamlAt(t, j, "spec", "template", "metadata", "annotations", "example.com/cluster"); pin != "worker-1" {
					t.Errorf("Job %d is pinned to %v, want the run's worker", i, pin)
				}
				for _, meta := range []any{yamlAt(t, j, "metadata"), yamlAt(t, j, "spec", "template", "metadata")} {
					for key := range yamlAt(t, meta, "labels").(map[string]any) {
						if strings.HasPrefix(key, "kueue.x-k8s.io/") {
							t.Errorf("Job %d carries the queue label %s", i, key)
						}
					}
					if _, pinned := yamlAt(t, meta, "labels").(map[string]any)["example.com/cluster"]; pinned {
						t.Errorf("Job %d pins its worker with a label", i)
					}
				}
			}
			// The driver's Job, which holds the replicas, runs in the listeners' zones, and each NATS
			// Job in the zone of production's server of its index.
			for i, want := range [][]string{opts.ReplicaZones, {opts.NATSZones[0]}, {opts.NATSZones[1]}, {opts.NATSZones[2]}} {
				term := yamlAt(t, jobs[i], "spec", "template", "spec", "affinity", "nodeAffinity", "requiredDuringSchedulingIgnoredDuringExecution", "nodeSelectorTerms", 0)
				wantTerm := map[string]any{"matchExpressions": []any{map[string]any{"key": "topology.kubernetes.io/zone", "operator": "In", "values": toAnySlice(want)}}}
				if !reflect.DeepEqual(term, wantTerm) {
					t.Errorf("Job %d's node affinity is %v, want the zones %v", i, term, want)
				}
			}
			containers := yamlAt(t, job, "spec", "template", "spec", "containers").([]any)
			replicas := []string{"fanoutproto-0", "fanoutproto-1", "fanoutproto-2"}
			var names []string
			for _, c := range containers {
				names = append(names, c.(map[string]any)["name"].(string))
			}
			if want := slices.Concat([]string{"driver"}, replicas); !slices.Equal(names, want) {
				t.Errorf("the native driver Job's containers are %v, want %v", names, want)
			}
			annotations := yamlAt(t, job, "spec", "template", "metadata", "annotations").(map[string]any)
			for _, server := range jobServers {
				if _, ok := annotations["size.example.com/"+server]; ok {
					t.Errorf("the driver's pod carries a size annotation for %s, which runs in a Job of its own", server)
				}
			}
			replicaResources := map[string]any{"cpu": "2", "memory": "8Gi"}
			for i, name := range replicas {
				container := containers[1+i].(map[string]any)
				for _, kind := range []string{"requests", "limits"} {
					if got := yamlAt(t, container, "resources", kind); !reflect.DeepEqual(got, replicaResources) {
						t.Errorf("%s's %s are %v, want %v", name, kind, got, replicaResources)
					}
				}
				if mounts := container["volumeMounts"]; !reflect.DeepEqual(mounts, []any{map[string]any{"name": "work", "mountPath": "/work"}}) {
					t.Errorf("%s mounts %v, want the work volume at /work alone", name, mounts)
				}
				if limit, ok := containerEnv(container)["GOMEMLIMIT"]; ok {
					t.Errorf("%s sets GOMEMLIMIT %v, which the recorded input names for no replica", name, limit)
				}
				args := yamlAt(t, container, "args", 0).(string)
				for _, part := range []string{"until [ -e /work/bin/ready ]", "envoy-replica -name " + name, "-program /work/builds/fanoutproto",
					"-control-dir /work/control/" + name, "-stop-file /work/control/stop", "-log /work/out/" + name + ".log"} {
					if !strings.Contains(args, part) {
						t.Errorf("%s's command holds no %q: %s", name, part, args)
					}
				}
				if size, ok := annotations["size.example.com/"+name].(string); !ok || size == "" {
					t.Errorf("no size annotation for %s", name)
				}
			}
			natsResources := map[string]any{"cpu": "5", "memory": "32Gi", "ephemeral-storage": "16Gi"}
			for i, server := range jobServers {
				nats := jobs[1+i]
				if got, want := yamlAt(t, nats, "metadata", "generateName"), "envoy-harness-job-test-1-"+server+"-"; got != want {
					t.Errorf("NATS Job %d's generateName is %v, want %s: the build farm's policy leaves a build Job's name to the API server", i, got, want)
				}
				if _, named := yamlAt(t, nats, "metadata").(map[string]any)["name"]; named {
					t.Errorf("NATS Job %d sets metadata.name, which the build farm's policy refuses", i)
				}
				if size, ok := yamlAt(t, nats, "spec", "template", "metadata", "annotations").(map[string]any)["size.example.com/"+server].(string); !ok || size == "" {
					t.Errorf("no size annotation for %s", server)
				}
				podContainers := yamlAt(t, nats, "spec", "template", "spec", "containers").([]any)
				if len(podContainers) != 1 {
					t.Fatalf("%s's pod has %d containers, want its server's alone", server, len(podContainers))
				}
				container := podContainers[0].(map[string]any)
				if container["name"] != server {
					t.Errorf("%s's container is named %v", server, container["name"])
				}
				for _, kind := range []string{"requests", "limits"} {
					if got := yamlAt(t, container, "resources", kind); !reflect.DeepEqual(got, natsResources) {
						t.Errorf("%s's %s are %v, want %v", server, kind, got, natsResources)
					}
				}
				env := containerEnv(container)
				if env["GOMEMLIMIT"] != "26214MiB" {
					t.Errorf("%s runs with GOMEMLIMIT %v, want the hub's rule for 32Gi, 26214MiB", server, env["GOMEMLIMIT"])
				}
				if env["NATS_IMAGE"] != nativeTestImage || env["NATS_VERSION"] != "2.15.3" || env["CLUSTER_PREFIX"] != ClusterPrefix("folder", "job-test-1") {
					t.Errorf("%s's NATS image, version and cluster folder are %v, %v and %v", server, env["NATS_IMAGE"], env["NATS_VERSION"], env["CLUSTER_PREFIX"])
				}
				var podIP any
				for _, e := range container["env"].([]any) {
					if e.(map[string]any)["name"] == "POD_IP" {
						podIP = yamlAt(t, e, "valueFrom", "fieldRef", "fieldPath")
					}
				}
				if podIP != "status.podIP" {
					t.Errorf("%s's POD_IP comes from %v, want the downward API's status.podIP", server, podIP)
				}
				args := yamlAt(t, container, "args", 0).(string)
				for _, part := range []string{"go build -o /work/bin/loadgen ./loadtest", "envoy-node -name " + server, "-config /work/nats/" + server + ".conf",
					"-control-addr :" + strconv.Itoa(natsControlPort), "-nats-bin " + jobNATSBin, `-nats-image "$NATS_IMAGE"`, `-nats-version "$NATS_VERSION"`,
					`-cluster-prefix "$CLUSTER_PREFIX"`, "-log /work/out/" + server + ".log"} {
					if !strings.Contains(args, part) {
						t.Errorf("%s's command holds no %q: %s", server, part, args)
					}
				}
			}
		})
	}
}

// containerEnv is a container's env by name.
func containerEnv(container map[string]any) map[string]any {
	env := map[string]any{}
	for _, e := range container["env"].([]any) {
		env[e.(map[string]any)["name"].(string)] = e.(map[string]any)["value"]
	}
	return env
}

// toAnySlice is values as a decoded YAML list holds them.
func toAnySlice(values []string) []any {
	out := make([]any, len(values))
	for i, v := range values {
		out[i] = v
	}
	return out
}

// A gate-only render stages native.gate_only in the run file, so the driver brings the four Jobs
// up, checks every NATS pod's addresses and stops before any phase; a run file that writes it
// itself is refused, and a listener run takes no gate-only mode.
func TestANativeGateOnlyRenderStagesTheMode(t *testing.T) {
	t.Parallel()
	opts := nativeTestOptions(t, nativeTestRunFiles[0])
	opts.GateOnly = true
	jobs := renderJobsForTest(t, opts)
	staged, err := base64.StdEncoding.DecodeString(driverEnv(t, jobs[0])["RUN_FILE_B64"].(string))
	if err != nil {
		t.Fatal(err)
	}
	rf, err := ParseRunFile(staged)
	if err != nil {
		t.Fatal(err)
	}
	rf.Harness.Commit = testHarnessCommit
	eff, err := ValidateRunFile(rf, nil)
	if err != nil {
		t.Fatal(err)
	}
	if eff.Native == nil || !eff.Native.GateOnly {
		t.Errorf("the staged run is %+v, want gate-only", eff.Native)
	}
	plain := nativeTestOptions(t, nativeTestRunFiles[0])
	if eff := renderNativeRun(t, plain); eff.Native.GateOnly {
		t.Error("a run rendered with no -gate-only is gate-only")
	}
	written := nativeTestOptions(t, nativeTestRunFiles[0])
	written.RunFileData = []byte(strings.Replace(string(written.RunFileData), "native:\n", "native:\n  gate_only: true\n", 1))
	if _, err := RenderJobManifest(written); err == nil || !strings.Contains(err.Error(), "gate_only") {
		t.Errorf("a run file that writes gate_only renders: %v, want a refusal naming it", err)
	}
	listener := jobTestOptions(jobTestLoadRun)
	listener.GateOnly = true
	if _, err := RenderJobManifest(listener); err == nil || !strings.Contains(err.Error(), "-gate-only") {
		t.Errorf("a gate-only listener run renders: %v, want a refusal naming -gate-only", err)
	}
}

// renderNativeRun is the run the driver's Job of opts stages, as the driver validates it.
func renderNativeRun(t *testing.T, opts JobRenderOptions) *EffectiveRun {
	t.Helper()
	staged, err := base64.StdEncoding.DecodeString(driverEnv(t, renderJobsForTest(t, opts)[0])["RUN_FILE_B64"].(string))
	if err != nil {
		t.Fatal(err)
	}
	rf, err := ParseRunFile(staged)
	if err != nil {
		t.Fatal(err)
	}
	rf.Harness.Commit = testHarnessCommit
	eff, err := ValidateRunFile(rf, nil)
	if err != nil {
		t.Fatal(err)
	}
	return eff
}

// A native run's NATS containers run at the deciding run's recorded limits alone: a run file that
// sets another nats.memory is refused, naming them, and one that writes the same memory renders.
func TestANativeRunRefusesAnotherNATSMemory(t *testing.T) {
	t.Parallel()
	for _, nats := range []string{"nats: {memory: 10Gi}\n", "nats: {memory: 64Gi, sized_from: {run: h-v-traffic-261214-070539-3732, cgroup_peak_bytes: 10737418240}}\n"} {
		opts := nativeTestOptions(t, nativeTestRunFiles[0])
		opts.RunFileData = append([]byte(nats), opts.RunFileData...)
		if _, err := RenderJobManifest(opts); err == nil || !strings.Contains(err.Error(), "32Gi") {
			t.Errorf("a native run file that writes %q renders: %v, want a refusal naming 32Gi", nats, err)
		}
	}
	for _, nats := range []string{"nats: {memory: 32Gi}\n", "nats: {memory: 32768Mi}\n"} {
		opts := nativeTestOptions(t, nativeTestRunFiles[0])
		opts.RunFileData = append([]byte(nats), opts.RunFileData...)
		if _, err := RenderJobManifest(opts); err != nil {
			t.Errorf("a native run file that writes %q is refused: %v", nats, err)
		}
	}
}
