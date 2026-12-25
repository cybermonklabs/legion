package envoyload

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"maps"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
	"gopkg.in/yaml.v3"
)

// nativeTestRunFiles are a committed run file of each arm.
var nativeTestRunFiles = []string{"runs/native/scan/load-p4-s20903.yaml", "runs/native/router/load-p4-s20903.yaml"}

// nativeTestImage stands for the production NATS image, pinned by a digest.
var nativeTestImage = "registry.example/nats@sha256:" + strings.Repeat("cd", 32)

// nativeTestBenchmarkCommit stands for the benchmark commit, which the harness commit merges.
var nativeTestBenchmarkCommit = strings.Repeat("be", 20)

// nativeTestRouteRTT stands for production's reading of its route round trip, a link at a time.
var nativeTestRouteRTT = func() *ProductionRouteRTT {
	reading := &ProductionRouteRTT{ReadAt: time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC), Metric: productionRouteRTTMetric, Window: productionRouteRTTWindow,
		Query: "histogram_quantile(0.5, ...)", Servers: map[string]string{}}
	for i, from := range jobServers {
		reading.Servers[from] = "envoy-" + from
		for j, to := range jobServers {
			if i != j {
				reading.Links = append(reading.Links, ProductionRouteLink{From: from, To: to, FromPod: "envoy-" + from, ToPod: "envoy-" + to,
					ToZone: "us-west1-" + string(rune('a'+j)), RoundTripMS: 0.5 + float64(10*i+j)/1000})
			}
		}
	}
	return reading
}()

// nativeTestSnapshotBytes are the archives' bytes of each snapshot nativeTestSnapshotIndex names.
const nativeTestSnapshotBytes = 3 << 30

// nativeTestSnapshotIndex names every snapshot id as made, by build run snap-test at the year's end,
// its archives nativeTestSnapshotBytes.
func nativeTestSnapshotIndex(_ context.Context, key string) (*SnapshotIndex, error) {
	return &SnapshotIndex{Key: key, BuildRun: "snap-test", QuietAt: time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC), Bytes: nativeTestSnapshotBytes,
		Manifest: SnapshotObject{Object: "results/test/envoy-harness/snap-test/pod/snapshot/manifest.json", Bytes: 2, SHA256: strings.Repeat("ab", 32), Generation: "1"}}, nil
}

// nativeTestOptions are the render's options for the committed run file name, with the synthetic
// profiles file of testdata, a benchmark commit, an image and a version, the worker the run's Job
// is pinned to, production's route round trip, and an index that names every snapshot as made.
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
	opts.RouteRTT = nativeTestRouteRTT
	opts.SnapshotIndex = nativeTestSnapshotIndex
	return opts
}

// A native run renders only from its external inputs: the measured profiles file, the benchmark
// commit, the worker its Job is pinned to and production's route round trip. Without any of them
// the render of each arm's run file refuses, naming every input it lacks, and writes no Job; the
// NATS image and its version have a default (TestANativeRunsNATSImageDefaultsToTheHubImage). A
// listener run takes neither a worker nor a route round trip, and a committed run file that writes
// the route round trip itself is refused.
func TestANativeRenderRefusesEachMissingInputByName(t *testing.T) {
	t.Parallel()
	for _, name := range nativeTestRunFiles {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			opts := nativeTestOptions(t, name)
			opts.ProfilesFile, opts.Profiles, opts.BenchmarkCommit, opts.Worker, opts.RouteRTT = "", nil, "", "", nil
			_, err := RenderJobManifest(opts)
			if err == nil {
				t.Fatal("the render wrote a Job with no measured profiles, no benchmark commit, no worker and no route round trip")
			}
			for _, input := range []string{"-profiles", "-benchmark-commit", "-worker", "route round trip"} {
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
				{"route round trip", func(o *JobRenderOptions) { o.RouteRTT = nil }},
				{"route round trip", func(o *JobRenderOptions) { o.RouteRTT = &ProductionRouteRTT{Metric: productionRouteRTTMetric} }},
			} {
				opts := nativeTestOptions(t, name)
				missing.drop(&opts)
				if _, err := RenderJobManifest(opts); err == nil || !strings.Contains(err.Error(), missing.input) {
					t.Errorf("without %s the render answers %v, want a refusal naming it", missing.input, err)
				}
			}
		})
	}
	for _, input := range []struct {
		name string
		set  func(*JobRenderOptions)
	}{
		{"-worker", func(o *JobRenderOptions) { o.Worker = "worker-1" }},
		{"route round trip", func(o *JobRenderOptions) { o.RouteRTT = nativeTestRouteRTT }},
	} {
		listener := jobTestOptions(jobTestLoadRun)
		input.set(&listener)
		if _, err := RenderJobManifest(listener); err == nil || !strings.Contains(err.Error(), input.name) {
			t.Errorf("a listener run with %s renders: %v, want a refusal naming it", input.name, err)
		}
	}
	written := nativeTestOptions(t, nativeTestRunFiles[0])
	written.RunFileData = []byte(strings.Replace(string(written.RunFileData), "native:\n", "native:\n  route_round_trip: {window: 1d, links: []}\n", 1))
	if _, err := RenderJobManifest(written); err == nil || !strings.Contains(err.Error(), "route_round_trip") {
		t.Errorf("a run file that writes route_round_trip renders: %v, want a refusal naming it", err)
	}
}

// syntheticEntry is the synthetic profiles file's form of one sourced input of value.
func syntheticEntry(value string) string {
	return `{value: "` + value + `", source: "synthetic", capture: "testdata/profiles-native-synthetic.yaml"}`
}

// syntheticCopied is the synthetic profiles file's copied_body_bytes_per_s_by_family.
const syntheticCopied = `copied_body_bytes_per_s_by_family: {value: {github: 7500, team: 8320, agent: 350, dispatch: 900, envoy_kept: 160, other: 0}, source: "synthetic", capture: "testdata/profiles-native-synthetic.yaml"}`

// The render refuses a measured profiles file that lacks a native input or an axis, holds an axis
// assumed or with no capture, names a stream the run does not write or a byte limit that is no
// whole number above 0, still writes a soft limit, a reserve or τ, or names copied bytes of a family
// with no copies or copies of a family with no copied bytes, naming it, and takes a measured zero
// as the value it is.
func TestANativeRenderNamesEachMeasuredInputItsProfilesLack(t *testing.T) {
	t.Parallel()
	const limits = "native_inputs.stream_limits."
	type edit struct{ old, replacement string }
	edited := func(t *testing.T, edits ...edit) JobRenderOptions {
		t.Helper()
		opts := nativeTestOptions(t, nativeTestRunFiles[0])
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
		edits []edit
		want  string
	}{
		{"no absent population", []edit{{"      absent_sessions: {value: 40, source: \"synthetic\", capture: \"testdata/profiles-native-synthetic.yaml\"}\n", ""}}, "absent_sessions is missing"},
		{"an absent population of no value", []edit{{"absent_sessions: {value: 40,", "absent_sessions: {value: null,"}}, "absent_sessions"},
		{"no context cap", []edit{{"      context_cap: " + syntheticEntry("4") + "\n", ""}}, "native_inputs.context_cap is missing"},
		{"no mailbox stream limit", []edit{{"        ENVOY_MAILBOXES: " + syntheticEntry("1000000000") + "\n", ""}}, limits + "ENVOY_MAILBOXES is missing"},
		{"no control stream limit", []edit{{"        ENVOY_CONTROL: {", "        # ENVOY_CONTROL: {"}}, limits + "ENVOY_CONTROL is missing"},
		{"a control stream limit of 0", []edit{{"ENVOY_CONTROL: {value: \"397410304\"", "ENVOY_CONTROL: {value: \"0\""}}, limits + "ENVOY_CONTROL \"0\""},
		{"a notification stream limit of no source", []edit{{"ENVOY_NOTIFICATIONS: {value: \"2000000000\", source: \"synthetic\",", "ENVOY_NOTIFICATIONS: {value: \"2000000000\","}}, limits + "ENVOY_NOTIFICATIONS needs its source"},
		{"a stream limit of 0", []edit{{"ENVOY_MAILBOXES: {value: \"1000000000\"", "ENVOY_MAILBOXES: {value: \"0\""}}, limits + "ENVOY_MAILBOXES \"0\""},
		{"a stream limit that is no whole number", []edit{{"ENVOY_NOTIFICATIONS: {value: \"2000000000\"", "ENVOY_NOTIFICATIONS: {value: \"2GB\""}}, limits + "ENVOY_NOTIFICATIONS \"2GB\""},
		{"a limit of a stream the run does not write", []edit{{"        ENVOY_MAILBOXES: ", "        ENVOY_OTHER: " + syntheticEntry("1") + "\n        ENVOY_MAILBOXES: "}}, limits + "ENVOY_OTHER"},
		{"a reading age", []edit{{"      stream_limits:\n", "      reading_age: " + syntheticEntry("2s") + "\n      stream_limits:\n"}}, "reading_age"},
		{"a reserved stream's soft limit", []edit{{"      stream_limits:\n", "      reserved_streams:\n        ENVOY_MAILBOXES:\n          soft_limit: " + syntheticEntry("967770000") + "\n      stream_limits:\n"}}, "reserved_streams"},
		{"an assumed live population", []edit{{"live_sessions: {value: 300, source: \"synthetic\", capture: \"testdata/profiles-native-synthetic.yaml\"}", "live_sessions: {value: 300, assumed: \"a guess\"}"}}, "live_sessions is assumed"},
		{"a provisional version", []edit{{"provisional: false", "provisional: true"}}, "provisional"},
		{"no family histogram", []edit{{"          team: [{recipients: 2, share: 0.6}, {recipients: 10, share: 0.4}]\n", ""}}, "recipients_per_message_by_family[team] is missing"},
		{"no copied body bytes", []edit{{"      " + syntheticCopied + "\n", ""}}, "copied_body_bytes_per_s_by_family is missing"},
		{"assumed copied body bytes", []edit{{syntheticCopied, strings.Replace(syntheticCopied, `source: "synthetic", capture: "testdata/profiles-native-synthetic.yaml"`, `assumed: "a guess"`, 1)}},
			"copied_body_bytes_per_s_by_family is assumed"},
		{"copied body bytes of no capture", []edit{{syntheticCopied, strings.Replace(syntheticCopied, `, capture: "testdata/profiles-native-synthetic.yaml"`, "", 1)}},
			"copied_body_bytes_per_s_by_family names no capture"},
		{"a family's copies with no copied bytes", []edit{{"team: 8320, ", ""}}, "copied_body_bytes_per_s_by_family[team] is missing"},
		{"copied bytes of a family with no copies", []edit{{"other: 0}", "other: 5}"}}, "copied_body_bytes_per_s_by_family[other] is 5 bytes a second"},
		{"a direct family's bucket above one session", []edit{{"agent: [{recipients: 0, share: 0.3}, {recipients: 1, share: 0.7}]", "agent: [{recipients: 0, share: 0.3}, {recipients: 2, share: 0.7}]"}},
			"recipients_per_message_by_family[agent] has a bucket of 2 recipient sessions"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if _, err := RenderJobManifest(edited(t, c.edits...)); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("the render answers %v, want a refusal naming %q", err, c.want)
			}
		})
	}
	if _, err := RenderJobManifest(edited(t, edit{"absent_sessions: {value: 40,", "absent_sessions: {value: 0,"})); err != nil {
		t.Fatalf("a measured zero absent population is refused: %v", err)
	}
}

// A deciding run's pod shares its node with no Job's pod of any namespace: its one required anti-
// affinity term matches each pod that carries the Job controller's job-name label, in every
// namespace by an empty namespace selector, on the node's host name, and so no DaemonSet's pod.
// The same run file without deciding, a smoke's, keeps only other harness pods off its node.
func TestADecidingRunsPodSharesItsNodeWithNoOtherBuildPod(t *testing.T) {
	t.Parallel()
	deciding := []any{map[string]any{
		"labelSelector":     map[string]any{"matchExpressions": []any{map[string]any{"key": "batch.kubernetes.io/job-name", "operator": "Exists"}}},
		"namespaceSelector": map[string]any{},
		"topologyKey":       "kubernetes.io/hostname",
	}}
	harness := []any{map[string]any{"labelSelector": map[string]any{"matchLabels": map[string]any{"example.com/kind": "envoy-harness"}}, "topologyKey": "kubernetes.io/hostname"}}
	for _, name := range nativeTestRunFiles {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			opts := nativeTestOptions(t, name)
			if !bytes.Contains(opts.RunFileData, []byte("\n  deciding: true\n")) {
				t.Fatalf("%s is not marked deciding", name)
			}
			for _, row := range []struct {
				name string
				data []byte
				want []any
			}{
				{"the deciding run", opts.RunFileData, deciding},
				{"its smoke", bytes.Replace(opts.RunFileData, []byte("\n  deciding: true\n"), []byte("\n"), 1), harness},
			} {
				opts.RunFileData = row.data
				job := renderJobForTest(t, opts)
				if terms := yamlAt(t, job, "spec", "template", "spec", "affinity", "podAntiAffinity", "requiredDuringSchedulingIgnoredDuringExecution"); !reflect.DeepEqual(terms, row.want) {
					t.Errorf("%s's pod anti-affinity is %v, want %v", row.name, terms, row.want)
				}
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

// With its inputs, the render of each arm's run file writes one Job, pinned to the run's worker by
// its pod template's annotation, in the compute class build-nosandbox-c4d alone, which the
// worker's admission takes with no machine family or type beside it, with Kueue's
// wait-for-pods-ready annotation at the pod's Ready bound, no queue label and no node affinity.
// The Job stages the measured profiles file whole with its SHA-256, the benchmark commit as the
// fanoutproto build's, the image and version as the nats-server build's, and production's route
// round trip. Its one pod holds every container, each with requests equal to limits: the driver;
// each NATS server at the deciding run's recorded NATS limits under the hub's GOMEMLIMIT for them,
// running the nats-server the driver fetched and no delay proxy; one route-proxies container at
// its own 2 CPU and 1Gi, whose supervisor runs every server's route delay proxies from its control
// directory, so no proxy spins inside a server's limits; and each replica of the measured count at
// the deciding run's recorded replica limits, under the supervisor that starts its program on the
// driver's request. Each container carries a size annotation of its own, and the pod requests 25
// CPU.
func TestANativeRenderIsOnePodOfEveryContainer(t *testing.T) {
	t.Parallel()
	for _, name := range nativeTestRunFiles {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			opts := nativeTestOptions(t, name)
			jobs := renderJobsForTest(t, opts)
			if len(jobs) != 1 {
				t.Fatalf("the render wrote %d Jobs, want one", len(jobs))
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
			if got := eff.Native.RouteRTT; got == nil || !reflect.DeepEqual(*got, *nativeTestRouteRTT) {
				t.Errorf("the staged route round trip is %+v, want production's reading %+v", got, nativeTestRouteRTT)
			}
			want := NativeSettings{ContextCap: 4, Replicas: 2, MailboxesMaxBytes: 1000000000, NotificationsMaxBytes: 2000000000, ControlMaxBytes: 397410304}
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
			if ready := yamlAt(t, job, "metadata", "annotations", "kueue.x-k8s.io/wait-for-pods-ready"); ready != `{"timeoutSeconds": 1800}` {
				t.Errorf("the Job's wait-for-pods-ready is %v, want the Ready bound of 1800 seconds", ready)
			}
			if pin := yamlAt(t, job, "spec", "template", "metadata", "annotations", "example.com/cluster"); pin != "worker-1" {
				t.Errorf("the Job is pinned to %v, want the run's worker", pin)
			}
			if sel := yamlAt(t, job, "spec", "template", "spec", "nodeSelector"); !reflect.DeepEqual(sel, map[string]any{"cloud.google.com/compute-class": "build-nosandbox-c4d"}) {
				t.Errorf("the native pod's nodeSelector is %v, want the class build-nosandbox-c4d alone", sel)
			}
			for _, meta := range []any{yamlAt(t, job, "metadata"), yamlAt(t, job, "spec", "template", "metadata")} {
				for key := range yamlAt(t, meta, "labels").(map[string]any) {
					if strings.HasPrefix(key, "kueue.x-k8s.io/") || key == "example.com/cluster" {
						t.Errorf("the Job carries the label %s", key)
					}
				}
			}
			if _, ok := yamlAt(t, job, "spec", "template", "spec", "affinity").(map[string]any)["nodeAffinity"]; ok {
				t.Error("the pod carries a node affinity, which no zone of production needs")
			}
			if limit := yamlAt(t, job, "spec", "template", "spec", "volumes", 0, "emptyDir", "sizeLimit"); limit != "31Gi" {
				t.Errorf("the work volume's size limit is %v, want three 5 GiB stores beside the driver's 16 GiB", limit)
			}
			containers := yamlAt(t, job, "spec", "template", "spec", "containers").([]any)
			replicas := []string{"fanoutproto-0", "fanoutproto-1"}
			var names []string
			for _, c := range containers {
				names = append(names, c.(map[string]any)["name"].(string))
			}
			if want := slices.Concat([]string{"driver"}, jobServers, []string{"route-proxies"}, replicas); !slices.Equal(names, want) {
				t.Fatalf("the native pod's containers are %v, want %v", names, want)
			}
			annotations := yamlAt(t, job, "spec", "template", "metadata", "annotations").(map[string]any)
			for _, name := range names {
				if size, ok := annotations["size.example.com/"+name].(string); !ok || size == "" {
					t.Errorf("no size annotation for %s", name)
				}
			}
			var cpu int
			for _, c := range containers {
				container := c.(map[string]any)
				if requests, limits := yamlAt(t, container, "resources", "requests"), yamlAt(t, container, "resources", "limits"); !reflect.DeepEqual(requests, limits) {
					t.Errorf("%s requests %v and is limited to %v, want them equal", container["name"], requests, limits)
				}
				n, err := strconv.Atoi(yamlAt(t, container, "resources", "requests", "cpu").(string))
				if err != nil {
					t.Fatalf("%s requests CPU %v, not whole cores", container["name"], yamlAt(t, container, "resources", "requests", "cpu"))
				}
				cpu += n
			}
			if cpu != 25 {
				t.Errorf("the pod requests %d CPU, want 25: the driver's 4, three servers' 15, the route proxies' 2 and two replicas' 4", cpu)
			}
			proxies := containers[1+len(jobServers)].(map[string]any)
			if got := yamlAt(t, proxies, "resources", "limits"); !reflect.DeepEqual(got, map[string]any{"cpu": "2", "memory": "1Gi"}) {
				t.Errorf("route-proxies' limits are %v, want 2 CPU and 1Gi", got)
			}
			if mounts := proxies["volumeMounts"]; !reflect.DeepEqual(mounts, []any{map[string]any{"name": "work", "mountPath": "/work"}}) {
				t.Errorf("route-proxies mounts %v, want the work volume at /work alone", mounts)
			}
			proxyArgs := yamlAt(t, proxies, "args", 0).(string)
			proxyParts := []string{"until [ -e /work/bin/ready ]", "envoy-proxies -name route-proxies", "-control-dir /work/control/route-proxies", "-stop-file /work/control/stop"}
			for _, server := range jobServers {
				proxyParts = append(proxyParts, "-proxy-file /work/control/route-proxies/route-proxy-"+server+".json")
			}
			for _, part := range proxyParts {
				if !strings.Contains(proxyArgs, part) {
					t.Errorf("route-proxies' command holds no %q: %s", part, proxyArgs)
				}
			}
			replicaResources := map[string]any{"cpu": "2", "memory": "8Gi"}
			for i, name := range replicas {
				container := containers[2+len(jobServers)+i].(map[string]any)
				if got := yamlAt(t, container, "resources", "limits"); !reflect.DeepEqual(got, replicaResources) {
					t.Errorf("%s's limits are %v, want %v", name, got, replicaResources)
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
			}
			natsResources := map[string]any{"cpu": "5", "memory": "32Gi", "ephemeral-storage": "9Gi"}
			for i, server := range jobServers {
				container := containers[1+i].(map[string]any)
				if got := yamlAt(t, container, "resources", "limits"); !reflect.DeepEqual(got, natsResources) {
					t.Errorf("%s's limits are %v, want %v, its ephemeral storage its 5 GiB store beside 4 GiB of its own", server, got, natsResources)
				}
				if env := containerEnv(container); env["GOMEMLIMIT"] != "26214MiB" {
					t.Errorf("%s runs with GOMEMLIMIT %v, want the hub's rule for 32Gi, 26214MiB", server, env["GOMEMLIMIT"])
				}
				args := yamlAt(t, container, "args", 0).(string)
				for _, part := range []string{"until [ -e /work/bin/ready ]", "envoy-node -name " + server, "-config /work/nats/" + server + ".conf",
					"-control-dir /work/control/" + server, "-stop-file /work/control/stop", "-log /work/out/" + server + ".log",
					"-nats-bin " + jobNATSBin} {
					if !strings.Contains(args, part) {
						t.Errorf("%s's command holds no %q: %s", server, part, args)
					}
				}
				if strings.Contains(args, "go build") || strings.Contains(args, "proxy") {
					t.Errorf("%s builds loadgen or runs a delay proxy, which the driver and the route-proxies container do for it: %s", server, args)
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

// A gate-only render stages native.gate_only in the run file, so the driver starts the pod's NATS
// servers, reaches each and stops before any phase; a run file that writes it itself is refused,
// and a listener run takes no gate-only mode.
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

// A replica's environment holds the run's resources, its arm, the measured context cap, the
// decision trace of the phase it starts in and the stand-in it reads project visibility from
// alone: the run gives fan-out no soft limit, no reserve, no reading age and no sender rate.
func TestAReplicaIsGivenNoSoftLimitReserveOrSenderRate(t *testing.T) {
	t.Parallel()
	w := &loadWorkload{oc: &ObserverContext{WorkDir: t.TempDir()}, native: &nativeWorkload{run: &EffectiveNative{
		Setup:    NativeSetup{Layout: NativeLayoutScan, Partitions: 4},
		Settings: NativeSettings{ContextCap: 4, Replicas: 2, MailboxesMaxBytes: 1000000000, NotificationsMaxBytes: 2000000000},
	}}}
	env, err := w.nativeFanoutEnv("fanoutproto-0")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"ENVOY_FANOUT_CIPHER_TOKEN_FILE", "ENVOY_FANOUT_CIPHER_URL", "ENVOY_FANOUT_CONTEXT_CAP", "ENVOY_FANOUT_CREDENTIALS_FILE",
		"ENVOY_FANOUT_DECISION_TRACE", "ENVOY_FANOUT_DISPATCH_TOKEN_FILE", "ENVOY_FANOUT_DISPATCH_URL", "ENVOY_FANOUT_HOLDER", "ENVOY_FANOUT_LAYOUT",
		"ENVOY_FANOUT_NATS_URLS", "ENVOY_FANOUT_PARTITIONS", "ENVOY_FANOUT_PROJECTS"}
	if got := slices.Sorted(maps.Keys(env)); !slices.Equal(got, want) {
		t.Errorf("a replica is given %v, want %v", got, want)
	}
	if env["ENVOY_FANOUT_CONTEXT_CAP"] != "4" {
		t.Errorf("a replica's context cap is %q, want the measured 4", env["ENVOY_FANOUT_CONTEXT_CAP"])
	}
}

// Fan-out is started with one project for each context of a session (nativeFanoutProjects), and
// its authority writer refuses more than listenerwire.CatchupAuthorityProjectsMax, so a context cap
// past that is refused at render rather than at the replicas' start.
func TestAContextCapIsRefusedWhereItsProjectsPassTheAuthorityWritersLimit(t *testing.T) {
	t.Parallel()
	input := func(value string) *NativeInput {
		return &NativeInput{Value: value, Source: "synthetic", Capture: "synthetic"}
	}
	most := listenerwire.CatchupAuthorityProjectsMax
	for _, c := range []struct {
		cap     int
		refused bool
	}{{most, false}, {most + 1, true}} {
		_, err := nativeSettings(&NativeInputs{ContextCap: input(strconv.Itoa(c.cap)), Replicas: input("2"), StreamLimits: map[string]*NativeInput{
			native.MailboxStream: input("1000000000"), bus.Stream: input("2000000000"), topology.ControlStream: input("397410304"),
		}})
		refused := err != nil && strings.Contains(err.Error(), "past the "+strconv.Itoa(most)+" its authority writer takes")
		if refused != c.refused {
			t.Errorf("a context cap of %d, which gives fan-out %d projects, is refused %t (%v), want %t", c.cap, len(nativeFanoutProjects(c.cap)), refused, err, c.refused)
		}
	}
}
