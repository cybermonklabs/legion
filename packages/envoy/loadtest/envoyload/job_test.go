package envoyload

import (
	"encoding/base64"
	"errors"
	"io/fs"
	"math"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/testexec"
)

const jobTestLoadRun = `checks: [h-v-job]
driver: listener
executor: load
seed: 1
builds:
  - program: listener
    commit: 0123456789abcdef0123456789abcdef01234567
  - program: dispatch
    commit: 0123456789abcdef0123456789abcdef01234567
programs:
  - program: listener
    machine_id: machine-0
    generations:
      - instance_id: machine-0-a
        address: 127.0.0.1:18080
        inbox_prefix: _INBOX.machine-0-a
        nats_user: listener-machine-0-a
  - program: dispatch
    generations:
      - instance_id: dispatch-a
        address: 127.0.0.1:18090
        inbox_prefix: _INBOX.dispatch-a
        nats_user: dispatch-a
session_assignment:
  - machine_id: machine-0
    share: 1
phases:
  - name: one
    profile: provisional-measure-2026-12-01
    scale: "1"
    ramp: 2m
    duration: 30m
  - name: two
    profile: provisional-measure-2026-12-01
    ramp: 1m
    duration: 10m
settle:
  bound: 2m
`

const jobTestExternalRun = `checks: [h-v-job]
executor: external_test
external_test:
  source_commit: head
  argv: [go, test, -count=1, ./loadtest/envoyload]
  env:
    ENVOY_CONTRACT_CAPTURE_DIR: $RUN/contract
  max_duration: 40m
  expected_artifacts: [contract/catalogue.json]
  mode: capture
`

func jobTestOptions(run string) JobRenderOptions {
	return JobRenderOptions{
		RunID:         "job-test-1",
		RunFile:       "loadtest/envoyload/runs/job-test.yaml",
		RunFileData:   []byte(run),
		ResultsFolder: "folder",
		Bucket:        "example-bucket",
		LabelDomain:   "example.com",
		HarnessCommit: testHarnessCommit,
		HarnessRepo:   "https://git.example/envoy.git",
		Session:       "session-1",
		Title:         `a "quoted" title`,
		Owner:         "owner",
		Project:       "project",
		Image:         "registry.example/worker@sha256:" + strings.Repeat("ab", 32),
		ComputeClass:  "example-compute",
		StorageClass:  "example-storage",
	}
}

func yamlAt(t *testing.T, node any, path ...any) any {
	t.Helper()
	for _, p := range path {
		switch k := p.(type) {
		case string:
			m, ok := node.(map[string]any)
			if !ok {
				t.Fatalf("%v: not a map above %q", path, k)
			}
			if node, ok = m[k]; !ok {
				t.Fatalf("%v: no key %q", path, k)
			}
		case int:
			l, ok := node.([]any)
			if !ok || k >= len(l) {
				t.Fatalf("%v: no item %d", path, k)
			}
			node = l[k]
		}
	}
	return node
}

func renderJobForTest(t *testing.T, opts JobRenderOptions) map[string]any {
	t.Helper()
	manifest, err := RenderJobManifest(opts)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.ToLower(manifest), "configmap") {
		t.Error("the Job names a ConfigMap")
	}
	var job map[string]any
	if err := yaml.Unmarshal([]byte(manifest), &job); err != nil {
		t.Fatalf("the rendered Job is not YAML: %v\n%s", err, manifest)
	}
	return job
}

func driverEnv(t *testing.T, job map[string]any) map[string]any {
	t.Helper()
	env := map[string]any{}
	for _, e := range yamlAt(t, job, "spec", "template", "spec", "containers", 0, "env").([]any) {
		m := e.(map[string]any)
		env[m["name"].(string)] = m["value"]
	}
	return env
}

func TestTheRenderRefusesAMultiplierThatMovesAnotherAxis(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		axes string
		want []string
	}{
		{axes: "{recipients_per_message_by_kind: 3}", want: []string{"phase two", "role_sends_per_s", "2 is the largest multiplier tried"}},
		{axes: "{recipients_per_message_by_kind: 1.5}", want: []string{"phase two", "role_sends_per_s", "2 is the largest multiplier tried"}},
		{axes: "{recipients_per_message_by_kind: 3, question_map_per_s: 0}", want: []string{"phase two", "role_sends_per_s", "2 is the largest multiplier tried"}},
		{axes: "{role_sends_per_s: 0.5}", want: []string{"phase two", "stored_per_s_by_family", "0.9 is the smallest multiplier tried"}},
		{axes: "{webhook_deliveries_per_s: 3}", want: []string{"phase two", "GitHub store budget", "2 is the largest multiplier tried"}},
		{axes: "{recipients_per_message_by_kind: 2}"},
		{axes: "{role_sends_per_s: 3}"},
		{axes: "{question_map_per_s: 0}"},
	} {
		t.Run(row.axes, func(t *testing.T) {
			t.Parallel()
			_, err := RenderJobManifest(jobTestOptions(strings.Replace(jobTestLoadRun, "    duration: 10m\n", "    duration: 10m\n    axes: "+row.axes+"\n", 1)))
			if len(row.want) == 0 {
				if err != nil {
					t.Fatalf("the render refuses a multiplier that moves no other axis: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("the render takes a multiplier that moves another axis")
			}
			for _, word := range row.want {
				if !strings.Contains(err.Error(), word) {
					t.Errorf("the refusal is %q, want it to name %q", err, word)
				}
			}
		})
	}
}

func TestTheJobManifestCarriesTheBuildFarmsFields(t *testing.T) {
	t.Parallel()
	job := renderJobForTest(t, jobTestOptions(jobTestLoadRun))
	at := func(path ...any) any {
		t.Helper()
		return yamlAt(t, job, path...)
	}

	starts := time.Duration(math.Ceil(2169.0/listenerStartsPerSecond)) * time.Second
	wantPod := int((DefaultLoadBuildAllowance + (2+30+1+10+2+2)*time.Minute + 2*loadDrainBound + starts + DeadlineReserve + PodStartMargin).Seconds())
	if at("apiVersion") != "batch/v1" || at("kind") != "Job" {
		t.Errorf("apiVersion %v kind %v", at("apiVersion"), at("kind"))
	}
	if at("metadata", "generateName") != "envoy-harness-job-test-1-" || at("metadata", "namespace") != "builds" {
		t.Errorf("generateName %v namespace %v", at("metadata", "generateName"), at("metadata", "namespace"))
	}
	wantLabels := map[string]any{
		"owner":                   "owner",
		"project":                 "project",
		"example.com/omp-session": "session-1",
		"example.com/kind":        "envoy-harness",
		"example.com/cpu-qos":     "guaranteed",
	}
	for _, meta := range []any{at("metadata"), at("spec", "template", "metadata")} {
		if labels := yamlAt(t, meta, "labels"); !reflect.DeepEqual(labels, wantLabels) {
			t.Errorf("labels %v, want %v", labels, wantLabels)
		}
		if title := yamlAt(t, meta, "annotations", "example.com/omp-session-title"); title != `a "quoted" title` {
			t.Errorf("title annotation %q", title)
		}
	}
	for _, name := range []string{"source", "driver", "nats-0", "nats-1", "nats-2"} {
		if s, ok := yamlAt(t, at("spec", "template", "metadata", "annotations"), "size.example.com/"+name).(string); !ok || s == "" {
			t.Errorf("no size annotation for %s", name)
		}
	}
	if at("spec", "backoffLimit") != 1 || at("spec", "podReplacementPolicy") != "Failed" || at("spec", "ttlSecondsAfterFinished") != 86400 {
		t.Errorf("backoffLimit %v podReplacementPolicy %v ttlSecondsAfterFinished %v", at("spec", "backoffLimit"), at("spec", "podReplacementPolicy"), at("spec", "ttlSecondsAfterFinished"))
	}
	if at("spec", "activeDeadlineSeconds") != 2*wantPod {
		t.Errorf("the Job's activeDeadlineSeconds %v, want two attempts of %d", at("spec", "activeDeadlineSeconds"), wantPod)
	}
	pod := at("spec", "template", "spec").(map[string]any)
	if pod["restartPolicy"] != "Never" || pod["automountServiceAccountToken"] != false || pod["activeDeadlineSeconds"] != wantPod {
		t.Errorf("restartPolicy %v automountServiceAccountToken %v activeDeadlineSeconds %v (want %d)", pod["restartPolicy"], pod["automountServiceAccountToken"], pod["activeDeadlineSeconds"], wantPod)
	}
	if want := int(DeadlineReserve.Seconds()); pod["terminationGracePeriodSeconds"] != want {
		t.Errorf("terminationGracePeriodSeconds %v, want %d: the part of the deadline kept for the attempt's end", pod["terminationGracePeriodSeconds"], want)
	}
	if _, ok := pod["runtimeClassName"]; ok {
		t.Error("the pod names a runtimeClassName")
	}
	if sel := pod["nodeSelector"]; !reflect.DeepEqual(sel, map[string]any{"cloud.google.com/compute-class": "example-compute"}) {
		t.Errorf("nodeSelector %v", sel)
	}
	volumes := map[string]any{"work": map[string]any{"name": "work", "emptyDir": map[string]any{"sizeLimit": "16Gi"}}}
	for _, server := range jobServers {
		volumes["store-"+server] = map[string]any{"name": "store-" + server, "ephemeral": map[string]any{"volumeClaimTemplate": map[string]any{"spec": map[string]any{
			"accessModes": []any{"ReadWriteOnce"}, "storageClassName": "example-storage", "resources": map[string]any{"requests": map[string]any{"storage": "265Gi"}}}}}}
	}
	for _, v := range pod["volumes"].([]any) {
		name := v.(map[string]any)["name"].(string)
		if !reflect.DeepEqual(v, volumes[name]) {
			t.Errorf("volume %v, want %v", v, volumes[name])
		}
		delete(volumes, name)
	}
	if len(volumes) > 0 {
		t.Errorf("the pod has no volume %v", volumes)
	}
	var names []string
	for _, c := range pod["containers"].([]any) {
		container := c.(map[string]any)
		names = append(names, container["name"].(string))
		mounts := []any{map[string]any{"name": "work", "mountPath": "/work"}}
		if container["name"] != "driver" {
			mounts = append(mounts, map[string]any{"name": "store-" + container["name"].(string), "mountPath": natsStoreDir})
		}
		if !reflect.DeepEqual(container["volumeMounts"], mounts) {
			t.Errorf("%s mounts %v, want %v: a server's store volume is its own alone", container["name"], container["volumeMounts"], mounts)
		}
		requests, limits := yamlAt(t, container, "resources", "requests"), yamlAt(t, container, "resources", "limits")
		if !reflect.DeepEqual(requests, limits) || requests.(map[string]any)["cpu"] == nil || requests.(map[string]any)["memory"] == nil {
			t.Errorf("%s: requests %v, limits %v, want equal with cpu and memory", container["name"], requests, limits)
		}
	}
	if want := []string{"driver", "nats-0", "nats-1", "nats-2"}; !reflect.DeepEqual(names, want) {
		t.Errorf("containers %v, want %v", names, want)
	}
	env := driverEnv(t, job)
	if env["BUCKET"] != "example-bucket" || env["EXECUTOR"] != ExecutorLoad || env["POD_DEADLINE_SECONDS"] != strconv.Itoa(wantPod) || env["OBSERVERS"] != "" || env["HARNESS_CONTROLS"] != "[]" || env["NATS_STORE_CLASS"] != "example-storage" {
		t.Errorf("driver env %v", env)
	}
	if run, err := base64.StdEncoding.DecodeString(env["RUN_FILE_B64"].(string)); err != nil || string(run) != jobTestLoadRun || env["RUN_FILE_SHA256"] != sha256Hex([]byte(jobTestLoadRun)) {
		t.Errorf("the Job's run file %q (%v)", run, err)
	}

	for _, row := range []struct {
		name     string
		harness  string
		controls string
	}{
		{
			name:     "empty controls",
			harness:  "harness: {controls: []}\n",
			controls: "[]",
		},
		{
			name:     "commented block controls",
			harness:  "harness: # controls before the harness build\n  controls:\n    - controls/second.patch\n    - controls/first.patch # keep this order\n",
			controls: `["controls/second.patch","controls/first.patch"]`,
		},
		{
			name:     "flow controls",
			harness:  "harness: {controls: [controls/second.patch, controls/first.patch]}\n",
			controls: `["controls/second.patch","controls/first.patch"]`,
		},
		{
			name:     "multiline flow controls",
			harness:  "harness:\n  controls: [\n    controls/second.patch,\n    controls/first.patch]\n",
			controls: `["controls/second.patch","controls/first.patch"]`,
		},
		{
			name:     "quoted control paths",
			harness:  "harness: {controls: ['controls/with space.patch', \"controls/first.patch\\ncontrols/second.patch\"]}\n",
			controls: `["controls/with space.patch","controls/first.patch\ncontrols/second.patch"]`,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			job := renderJobForTest(t, jobTestOptions(row.harness+jobTestLoadRun))
			if got := driverEnv(t, job)["HARNESS_CONTROLS"]; got != row.controls {
				t.Errorf("harness controls %q, want %q", got, row.controls)
			}
		})
	}

	external := jobTestOptions(jobTestExternalRun)
	external.Observers = []string{"core"}
	ext := renderJobForTest(t, external)
	if pod, job := yamlAt(t, ext, "spec", "template", "spec", "activeDeadlineSeconds"), yamlAt(t, ext, "spec", "activeDeadlineSeconds"); pod != 2400+300+120 || job != 2*(2400+300+120) {
		t.Errorf("an external test of 40m: pod deadline %v, Job deadline %v; want 2820 and 5640: the test, the reserve and the pod's start", pod, job)
	}
	if env := driverEnv(t, ext); env["EXECUTOR"] != ExecutorExternalTest || env["OBSERVERS"] != "core" {
		t.Errorf("external test driver env %v", env)
	}

	refusals := map[string]func(*JobRenderOptions){
		"-bucket":         func(o *JobRenderOptions) { o.Bucket = "" },
		"-label-domain":   func(o *JobRenderOptions) { o.LabelDomain = "" },
		"-results-folder": func(o *JobRenderOptions) { o.ResultsFolder = "" },
		"-harness-commit": func(o *JobRenderOptions) { o.HarnessCommit = "" },
		"-session":        func(o *JobRenderOptions) { o.Session = "" },
		"-title":          func(o *JobRenderOptions) { o.Title = "" },
		"-image":          func(o *JobRenderOptions) { o.Image = "registry.example/worker:latest" },
		"-repo":           func(o *JobRenderOptions) { o.HarnessRepo = "" },
		"-compute-class":  func(o *JobRenderOptions) { o.ComputeClass = "" },
		"-storage-class":  func(o *JobRenderOptions) { o.StorageClass = "" },
		"observer":        func(o *JobRenderOptions) { o.Observers = []string{"absent"} },
		"executor":        func(o *JobRenderOptions) { o.RunFileData = []byte("checks: [x]\nexecutor: absent\n") },
		"knobs.nope":      func(o *JobRenderOptions) { o.RunFileData = []byte(jobTestLoadRun + "knobs: {nope: 1}\n") },
		`"h-v-nope"`: func(o *JobRenderOptions) {
			o.RunFileData = []byte(strings.Replace(jobTestLoadRun, "[h-v-job]", "[h-v-job, h-v-nope]", 1))
		},
		`"job.nope"`: func(o *JobRenderOptions) { o.RunFileData = []byte(jobTestLoadRun + "expect_fail: [job.nope]\n") },
		"max_duration": func(o *JobRenderOptions) {
			o.RunFileData = []byte(strings.Replace(jobTestExternalRun, "40m", "forever", 1))
		},
	}
	for word, mutate := range refusals {
		opts := jobTestOptions(jobTestLoadRun)
		if word == "max_duration" {
			opts = jobTestOptions(jobTestExternalRun)
		}
		mutate(&opts)
		if _, err := RenderJobManifest(opts); err == nil || !strings.Contains(err.Error(), word) {
			t.Errorf("a render with a bad %s: %v, want a refusal naming it", word, err)
		}
	}
	classes := jobTestOptions(jobTestLoadRun)
	classes.ComputeClass, classes.StorageClass = "two classes", "Not_A_Class"
	if _, err := RenderJobManifest(classes); err == nil || !strings.Contains(err.Error(), `-compute-class "two classes"`) || !strings.Contains(err.Error(), `-storage-class "Not_A_Class"`) {
		t.Errorf("a render with two malformed classes: %v, want a refusal naming both", err)
	}

	dir := t.TempDir()
	runPath := filepath.Join(dir, "run.yaml")
	if err := os.WriteFile(runPath, []byte(jobTestLoadRun), 0o644); err != nil {
		t.Fatal(err)
	}
	o := jobTestOptions(jobTestLoadRun)
	flags := [][2]string{
		{"-run", runPath}, {"-results-folder", o.ResultsFolder}, {"-bucket", o.Bucket}, {"-label-domain", o.LabelDomain},
		{"-harness-commit", o.HarnessCommit}, {"-repo", o.HarnessRepo}, {"-session", o.Session}, {"-title", o.Title},
		{"-owner", o.Owner}, {"-project", o.Project}, {"-image", o.Image},
		{"-compute-class", o.ComputeClass}, {"-storage-class", o.StorageClass},
	}
	command := func(omit, out string) error {
		args := []string{"render"}
		for _, f := range flags {
			if f[0] != omit {
				args = append(args, f[0], f[1])
			}
		}
		return RunJobCommand(append(args, "-out", out))
	}
	for _, omit := range []string{"-bucket", "-label-domain", "-compute-class", "-storage-class"} {
		out := filepath.Join(dir, "job"+omit+".yaml")
		if err := command(omit, out); err == nil || !strings.Contains(err.Error(), omit) {
			t.Errorf("envoy-job render without %s: %v, want a refusal naming it", omit, err)
		}
		if _, err := os.Stat(out); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("envoy-job render without %s wrote %s", omit, out)
		}
	}
	out := filepath.Join(dir, "job.yaml")
	if err := command("", out); err != nil {
		t.Fatal(err)
	}
	var rendered map[string]any
	if data, err := os.ReadFile(out); err != nil || yaml.Unmarshal(data, &rendered) != nil {
		t.Fatalf("envoy-job render wrote %q (%v)", data, err)
	}
	if name, _ := yamlAt(t, rendered, "metadata", "generateName").(string); !strings.HasPrefix(name, "envoy-harness-run-") || len(name) > 63-5 {
		t.Errorf("generateName %q, want envoy-harness-<run id>- from the run file's name, short enough for a pod name", name)
	}

	if err := checkTemplateLiterals(jobTemplate); err != nil {
		t.Errorf("the committed template: %v", err)
	}
	for _, text := range []string{"value: host.example.com\n", "value: gs://placeholder/x\n"} {
		if err := checkTemplateLiterals(text); err == nil {
			t.Errorf("a template that writes %q was not refused", text)
		}
	}
}

const natsSizedRun = "nats:\n  memory: 48Gi\n  sized_from:\n    run: h-v-traffic-261214-070539-3732\n    cgroup_peak_bytes: 34359738368\n"

// Each NATS container runs at production's 5 CPU and the run file's nats.memory, production's 32Gi
// by default, its request equal to its limit, under GOMEMLIMIT by the clustered hub's rule; the
// Job's other limits stay.
func TestTheNATSContainersRunAtTheRunsMemoryUnderTheHubsGoMemLimit(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, run, memory, goMemLimit string }{
		{"a load run at the default", jobTestLoadRun, "32Gi", "26214MiB"},
		{"an external test at the default", jobTestExternalRun, "32Gi", "26214MiB"},
		{"a run file's setting", natsSizedRun + jobTestLoadRun, "48Gi", "39321MiB"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			job := renderJobForTest(t, jobTestOptions(row.run))
			for _, c := range yamlAt(t, job, "spec", "template", "spec", "containers").([]any) {
				container := c.(map[string]any)
				env := map[string]any{}
				for _, e := range container["env"].([]any) {
					env[e.(map[string]any)["name"].(string)] = e.(map[string]any)["value"]
				}
				want, goMemLimit := map[string]any{"cpu": "5", "memory": row.memory, "ephemeral-storage": "4Gi"}, any(row.goMemLimit)
				if container["name"] == "driver" {
					want, goMemLimit = map[string]any{"cpu": "8", "memory": "12Gi", "ephemeral-storage": "16Gi"}, nil
				}
				for _, kind := range []string{"requests", "limits"} {
					if got := yamlAt(t, container, "resources", kind); !reflect.DeepEqual(got, want) {
						t.Errorf("%s's %s are %v, want %v", container["name"], kind, got, want)
					}
				}
				if env["GOMEMLIMIT"] != goMemLimit {
					t.Errorf("%s runs with GOMEMLIMIT %v, want %v", container["name"], env["GOMEMLIMIT"], goMemLimit)
				}
			}
		})
	}
}

func TestARunFileSizesTheNATSStoreVolumes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, nats, storage string
		gib                 int
		ioPerS              float64
		faster              bool
	}{
		{"the default", "", "265Gi", DefaultNATSStoreGiB, 4590, false},
		{"a larger volume", "nats: {store_gib: 1000}\n", "1000Gi", 1000, 9000, true},
		{"a disk below production's", "nats: {store_gib: 10, store_below_production: true}\n", "10Gi", 10, 3060, false},
	} {
		job := renderJobForTest(t, jobTestOptions(row.nats+jobTestLoadRun))
		stores := 0
		for _, v := range yamlAt(t, job, "spec", "template", "spec", "volumes").([]any) {
			if !strings.HasPrefix(yamlAt(t, v, "name").(string), "store-") {
				continue
			}
			stores++
			if got := yamlAt(t, v, "ephemeral", "volumeClaimTemplate", "spec", "resources", "requests", "storage"); got != row.storage {
				t.Errorf("%s: a store volume of %v, want %s", row.name, got, row.storage)
			}
		}
		if stores != len(jobServers) {
			t.Errorf("%s: %d store volumes, want %d", row.name, stores, len(jobServers))
		}
		if got := natsStoreRates("example-storage", row.gib); got.StorageClass != "example-storage" || got.IOPerS != row.ioPerS || got.FasterThanProduction != row.faster || got.ProductionIOPerS != 4590 {
			t.Errorf("%s: the record's volume is %+v, want the class it was made with and %g operations a second beside production's 4590 and faster: %t", row.name, got, row.ioPerS, row.faster)
		}
	}
	for nats, refusal := range map[string]string{
		"{store_gib: 200}": "nats.store_gib 200 is below 265",
		"{store_gib: -1, store_below_production: true}":  "nats.store_gib -1 is no size",
		"{store_gib: 265, store_below_production: true}": "nats.store_below_production is set beside store_gib 265",
		"{store_below_production: true}":                 "nats.store_below_production is set beside store_gib 265",
	} {
		if _, err := RenderJobManifest(jobTestOptions("nats: " + nats + "\n" + jobTestLoadRun)); err == nil || !strings.Contains(err.Error(), refusal) {
			t.Errorf("the render of nats %s: %v, want the refusal %q", nats, err, refusal)
		}
	}
}

// A run file never sets the NATS containers' memory below production's, and sets more only with the
// run whose cgroup peak it is sized from and that peak.
func TestARunFileSetsMoreNATSMemoryOnlyWithItsSizingRun(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, nats, refusal string }{
		{"more with no sizing run", "nats: {memory: 48Gi}\n", "needs sized_from"},
		{"a sizing run with no peak", "nats: {memory: 48Gi, sized_from: {run: h-v-traffic-261214-070539-3732}}\n", "needs sized_from"},
		{"a peak with no sizing run", "nats: {memory: 48Gi, sized_from: {cgroup_peak_bytes: 34359738368}}\n", "needs sized_from"},
		{"a sizing run that is no run id", "nats: {memory: 48Gi, sized_from: {run: Not A Run, cgroup_peak_bytes: 34359738368}}\n", "needs sized_from"},
		{"a sizing run beside the default", "nats: {sized_from: {run: h-v-traffic-261214-070539-3732, cgroup_peak_bytes: 34359738368}}\n", "nats.sized_from is refused"},
		{"less than the default", "nats: {memory: 10Gi}\n", "below production's 32Gi"},
		{"no whole number of Mi or Gi", "nats: {memory: 16G}\n", "not a whole number of Mi or Gi"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if _, err := RenderJobManifest(jobTestOptions(row.nats + jobTestLoadRun)); err == nil || !strings.Contains(err.Error(), row.refusal) {
				t.Errorf("the render: %v, want a refusal naming %q", err, row.refusal)
			}
		})
	}
	if _, err := RenderJobManifest(jobTestOptions("nats: {memory: 32768Mi}\n" + jobTestLoadRun)); err != nil {
		t.Errorf("production's memory written out needs no sizing run: %v", err)
	}
}

// The NATS servers' GOMEMLIMIT is the clustered hub's for the same memory: the values infra/gcp's
// tests pin for natsMemory (clusteredhub_kube_test.go), and production's 32Gi.
func TestTheNATSGoMemLimitIsTheClusteredHubsRule(t *testing.T) {
	t.Parallel()
	for memory, want := range map[int64]string{2 << 30: "1638MiB", 4 << 30: "3276MiB", 4608 << 20: "3686MiB", 5 << 30: "4096MiB", 32 << 30: "26214MiB"} {
		if got := natsGoMemLimit(memory); got != want {
			t.Errorf("GOMEMLIMIT for %d bytes: %s, want the hub's %s", memory, got, want)
		}
	}
}

func TestEveryCommittedRunFileKeepsProductionsNATSServers(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("runs/*.yaml")
	if err != nil {
		t.Fatal(err)
	}
	controls, err := filepath.Glob("runs/controls/*.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range append(files, controls...) {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		rf, err := ParseRunFile(data)
		if err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		var want RunNATS
		if slices.ContainsFunc(rf.Phases, func(p RunPhase) bool { return len(p.Steps) > 0 && slices.Max(p.Steps) > 1 }) {
			want.StoreGiB = 1000
		}
		if rf.NATS != want {
			t.Errorf("%s sets nats %+v, want %+v", file, rf.NATS, want)
		}
	}
}

// No input of the render may carry a credential into the Job, whose text and whose record both hold
// the run file: the refusal names the field, and never prints its value.
func TestTheRenderRefusesACredentialAndNeverPrintsIt(t *testing.T) {
	t.Parallel()
	const secret = "made-up-hunter2"
	github := "gh" + "p_" + strings.Repeat("a1B2", 9)
	repo := func(value string) func(*JobRenderOptions) {
		return func(o *JobRenderOptions) { o.HarnessRepo = value }
	}
	withUser := func(scheme string, user *url.Userinfo, host, path string) string {
		return (&url.URL{Scheme: scheme, User: user, Host: host, Path: path}).String()
	}
	run := func(text string, mutate func(*RunFile)) func(*JobRenderOptions) {
		return func(o *JobRenderOptions) {
			rf := runTestFile(t, text)
			mutate(rf)
			o.RunFileData = []byte(runTestYAML(t, rf))
		}
	}
	setting := func(build int, name, value string) func(*JobRenderOptions) {
		return run(jobTestLoadRun, func(rf *RunFile) { rf.Builds[build].Settings = map[string]string{name: value} })
	}
	for _, row := range []struct {
		name, field string
		mutate      func(*JobRenderOptions)
	}{
		{"a repository URL with a user and a password", "-repo", repo(withUser("https", url.UserPassword("user", secret), "git.example", "/envoy.git"))},
		{"a repository URL with a token for its user", "-repo", repo(withUser("https", url.User(github), "git.example", "/envoy.git"))},
		{"a repository URL with a user alone", "-repo", repo(withUser("ssh", url.User(secret), "git.example", "/envoy.git"))},
		{"a repository URL with a token in its query", "-repo", repo("https://git.example/envoy.git?" + url.Values{"access_token": {secret}}.Encode())},
		{"a repository URL that is not one URL", "-repo", repo(withUser("https", url.UserPassword("user", secret), "git.example", "/envoy") + " .git")},
		{"a listener's setting named as a key", "builds[0] (listener): setting EXAMPLE_SERVICE_KEY", setting(0, "EXAMPLE_SERVICE_KEY", secret)},
		{"Dispatch's setting that holds an encoded key file", "builds[1] (dispatch): setting DISPATCH_APP_PEM_B64", setting(1, "DISPATCH_APP_PEM_B64", secret)},
		{"a setting that holds a NATS seed", "builds[1] (dispatch): setting NATS_NKEY_SEED", setting(1, "NATS_NKEY_SEED", secret)},
		{"a setting whose URL has a user part", "builds[0] (listener): setting EXAMPLE_URL", setting(0, "EXAMPLE_URL", withUser("https", url.UserPassword("user", secret), "service.example", "/"))},
		{"a setting whose value is a token", "builds[0] (listener): setting EXAMPLE", setting(0, "EXAMPLE", github)},
		{"a probe's timing that is a token", "builds[1] (probe): setting ENVOY_PROBE_INTERVAL", run(runTestProbeRun, func(rf *RunFile) {
			rf.Builds[1].Settings["ENVOY_PROBE_INTERVAL"] = github
		})},
		{"a build flag that is a token", "builds[0] (listener): flag exampleBuild", run(jobTestLoadRun, func(rf *RunFile) {
			rf.Builds[0].Flags = map[string]string{"exampleBuild": github}
		})},
		{"a build flag refused for its spaces", "build listener: flag exampleBuild", run(jobTestLoadRun, func(rf *RunFile) {
			rf.Builds[0].Flags = map[string]string{"exampleBuild": secret + " and more"}
		})},
		{"an external test's variable named as a token", "external_test.env EXAMPLE_TOKEN", run(jobTestExternalRun, func(rf *RunFile) {
			rf.ExternalTest.Env["EXAMPLE_TOKEN"] = secret
		})},
		{"a field with no name of its own", "line 7", func(o *JobRenderOptions) {
			o.RunFileData = []byte(strings.Replace(jobTestLoadRun, "    commit: 0123456789abcdef0123456789abcdef01234567\n",
				"    ldflags: [\"-X main.example="+github+"\"]\n    commit: 0123456789abcdef0123456789abcdef01234567\n", 1))
		}},
		{"a comment", "line 1", func(o *JobRenderOptions) { o.RunFileData = []byte("# " + github + "\n" + jobTestLoadRun) }},
		{"an external test's flag before its value", "external_test.argv[5]", run(jobTestExternalRun, func(rf *RunFile) {
			rf.ExternalTest.Argv = append(rf.ExternalTest.Argv, "--password", secret)
		})},
		{"an external test's key flag before a value of two words", "external_test.argv[5]", run(jobTestExternalRun, func(rf *RunFile) {
			rf.ExternalTest.Argv = append(rf.ExternalTest.Argv, "-api-key", secret+" and more")
		})},
		{"an external test's flag with its value", "external_test.argv[4]", run(jobTestExternalRun, func(rf *RunFile) {
			rf.ExternalTest.Argv = append(rf.ExternalTest.Argv, "--db-password="+secret)
		})},
		{"an external test's script that sets a password", "external_test.argv[2]", run(jobTestExternalRun, func(rf *RunFile) {
			rf.ExternalTest.Argv = []string{"bash", "-c", "PGPASSWORD=" + secret + " psql"}
		})},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			opts := jobTestOptions(jobTestLoadRun)
			row.mutate(&opts)
			_, err := RenderJobManifest(opts)
			if err == nil || !strings.Contains(err.Error(), row.field) {
				t.Fatalf("the render answered %v, want a refusal naming %s", err, row.field)
			}
			if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), github) {
				t.Errorf("the refusal prints the credential: %v", err)
			}
		})
	}
	for name, value := range map[string]string{"ENVOY_SESSION_REAP_INTERVAL": "10s", "ENVOY_SESSION_GONE_HORIZON": "14m30s"} {
		opts := jobTestOptions(jobTestLoadRun)
		setting(0, name, value)(&opts)
		if _, err := RenderJobManifest(opts); err != nil {
			t.Errorf("an allowed setting %s=%q: %v", name, value, err)
		}
	}
	for name, value := range map[string]string{"EXAMPLE_TOKEN_FILE": "/work/token", "EXAMPLE_KEY": "", "EXAMPLE_TOKENS_PER_MINUTE": "600", "EXAMPLE_URL": "https://service.example/"} {
		opts := jobTestOptions(jobTestExternalRun)
		run(jobTestExternalRun, func(rf *RunFile) { rf.ExternalTest.Env[name] = value })(&opts)
		if _, err := RenderJobManifest(opts); err != nil {
			t.Errorf("an external test's variable %s=%q that carries no credential: %v", name, value, err)
		}
	}
}

const podScriptCurl = `#!/bin/bash
url= header=
while [ $# -gt 0 ]; do
  case "$1" in
    -H) case "$2" in @*) header=$(cat "${2#@}") ;; esac; shift 2 ;;
    --data-binary) body=$(cat); shift 2 ;;
    -o | -w | -m | --retry) shift 2 ;;
    http*) url=$1; shift ;;
    *) shift ;;
  esac
done
case "$url" in
  http://169.254.169.254/*) jq -nc --arg t "$BEARER" '{access_token: $t}'; exit 0 ;;
  https://storage.googleapis.com/upload/storage/v1/b/example-bucket/o\?*uploadType=media*ifGenerationMatch=0*) ;;
  *) printf 'unexpected request %s\n' "$url" >&2; exit 3 ;;
esac
name=${url##*name=}
name=$(printf '%b' "${name//%/\\x}")
if [ "$header" != "Authorization: Bearer $BEARER" ]; then printf 401; exit 0; fi
printf 'store %s\n' "$name" >> "$JOURNAL"
if [ -n "$STORAGE_STATUS" ]; then printf '%s' "$STORAGE_STATUS"; exit 0; fi
mkdir -p "$STORE/$(dirname "$name")"
printf '%s' "$body" > "$STORE/$name"
printf 200
`

const podScriptGit = `#!/bin/bash
printf 'git\n' >> "$JOURNAL"
if [ "$1" = clone ]; then
  [ -z "$CLONE_EXIT" ] || exit "$CLONE_EXIT"
  mkdir -p "${@: -1}/packages/envoy"
fi
`

const podScriptGo = `#!/bin/bash
printf 'go\n' >> "$JOURNAL"
[ -z "$BUILD_EXIT" ] || exit "$BUILD_EXIT"
printf '#!/bin/bash\nexit %s\n' "${DRIVER_EXIT:-0}" > "$3"
chmod +x "$3"
`

// The driver container's script stores pod-started.json before it asks for the harness's source, and
// pod-failed.json when it exits non-zero, whatever it was doing: a pod that fails before the driver
// starts leaves its attempt and its failure in storage, and is the run's newest attempt after an
// earlier pod that completed.
func TestAPodThatFailsBeforeItsDriverLeavesItsFailureInStorage(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("jq"); err != nil {
		t.Fatalf("the script writes its records with jq: %v", err)
	}
	const started, failed = "pod-started.json", "pod-failed.json"
	for _, row := range []struct {
		name, env string
		exit      int
		stage     string
		command   string
		journal   []string
	}{
		{"the clone fails", "CLONE_EXIT=128", 128, "source", "git clone", []string{"store " + started, "git", "store " + failed}},
		{"the harness does not compile", "BUILD_EXIT=2", 2, "compile", "go build", []string{"store " + started, "git", "git", "go", "store " + failed}},
		{"the driver fails", "DRIVER_EXIT=1", 1, "driver", "", []string{"store " + started, "git", "git", "go", "store " + failed}},
		{"the driver ends", "DRIVER_EXIT=0", 0, "", "", []string{"store " + started, "git", "git", "go"}},
		{"storage refuses the first object", "STORAGE_STATUS=503", 1, "", "", []string{"store " + started, "store " + failed}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			work, bin, store, journal := filepath.Join(dir, "work"), filepath.Join(dir, "bin"), filepath.Join(dir, "store"), filepath.Join(dir, "journal")
			for _, d := range []string{work, bin, store} {
				if err := os.MkdirAll(d, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			for name, script := range map[string]string{"curl": podScriptCurl, "git": podScriptGit, "go": podScriptGo} {
				if err := testexec.WriteFile(filepath.Join(bin, name), []byte(script), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			job := renderJobForTest(t, jobTestOptions(jobTestLoadRun))
			env := []string{"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH"), "JOURNAL=" + journal, "STORE=" + store, "BEARER=example", row.env,
				"POD_UID=pod-2", "POD_NAME=envoy-harness-job-test-1-abcde-2", "NODE_NAME=node-1", "JOB_NAME=envoy-harness-job-test-1-abcde", "JOB_UID=job-uid-1"}
			for name, value := range driverEnv(t, job) {
				if value != nil {
					env = append(env, name+"="+strings.ReplaceAll(value.(string), "/work/", work+"/"))
				}
			}
			script := yamlAt(t, job, "spec", "template", "spec", "containers", 0, "args", 0).(string)
			cmd := exec.Command("bash", "-c", strings.ReplaceAll(script, "/work/", work+"/"))
			cmd.Env, cmd.Dir = env, dir
			out, _ := cmd.CombinedOutput()
			if code := cmd.ProcessState.ExitCode(); code != row.exit {
				t.Fatalf("the script exited %d, want %d:\n%s", code, row.exit, out)
			}
			if _, err := os.Stat(filepath.Join(work, "control", "stop")); err != nil {
				t.Errorf("the script left the NATS containers no stop file: %v", err)
			}
			prefix := AttemptPrefix("folder", "job-test-1", "pod-2")
			said, err := os.ReadFile(journal)
			if err != nil {
				t.Fatalf("the script did nothing: %v\n%s", err, out)
			}
			if got := strings.Split(strings.TrimSpace(strings.ReplaceAll(string(said), prefix, "")), "\n"); !slices.Equal(got, row.journal) {
				t.Fatalf("the script did %q, want %q\n%s", got, row.journal, out)
			}
			if row.name == "storage refuses the first object" {
				return
			}

			objects := newMemoryStore()
			first := startedRecorder(t, objects.at(AttemptPrefix("folder", "job-test-1", "pod-1")), "job-test-1", "pod-1", time.Now().UTC().Add(-time.Hour), ExecutorLoad)
			if _, _, err := first.FinalizeAndPublish(t.Context(), FinalizeConfig{LoadOffered: true}); err != nil {
				t.Fatal(err)
			}
			records := map[string]map[string]any{}
			for name, fragment := range map[string]string{started: "#/$defs/pod_started", failed: "#/$defs/pod_failed"} {
				data, err := os.ReadFile(filepath.Join(store, filepath.FromSlash(prefix), name))
				if errors.Is(err, fs.ErrNotExist) {
					continue
				}
				if err != nil {
					t.Fatal(err)
				}
				value, err := jsonschema.UnmarshalJSON(strings.NewReader(string(data)))
				if err != nil {
					t.Fatalf("%s is no JSON: %v\n%s", name, err, data)
				}
				if err := resultsSchema(t, fragment).Validate(value); err != nil {
					t.Errorf("%s breaks its schema: %v\n%s", name, err, data)
				}
				records[name] = value.(map[string]any)
				if _, err := objects.InsertOnce(t.Context(), prefix+name, "application/json", data); err != nil {
					t.Fatal(err)
				}
			}
			for name, record := range records {
				if record["run_id"] != "job-test-1" || yamlAt(t, record, "attempt", "pod_uid") != "pod-2" ||
					!reflect.DeepEqual(record["job"], map[string]any{"namespace": "builds", "name": "envoy-harness-job-test-1-abcde", "uid": "job-uid-1", "pod_name": "envoy-harness-job-test-1-abcde-2"}) ||
					yamlAt(t, record, "harness", "commit") != testHarnessCommit || yamlAt(t, record, "run", "file") != "loadtest/envoyload/runs/job-test.yaml" {
					t.Errorf("%s names its attempt as %v", name, record)
				}
			}
			if records[started] == nil || records[started]["status"] != StatusStarted {
				t.Errorf("pod-started.json reads %v, want status started", records[started])
			}
			switch end := records[failed]; {
			case row.exit == 0 && end != nil:
				t.Errorf("a pod whose driver ended wrote %v", end)
			case row.exit != 0:
				detail, _ := yamlAt(t, end, "failures", 0, "detail").(string)
				if end["status"] != StatusFailed || end["stage"] != row.stage || end["exit_code"] == nil ||
					!strings.Contains(detail, row.stage) || !strings.Contains(detail, strconv.Itoa(row.exit)) || !strings.Contains(detail, row.command) {
					t.Errorf("pod-failed.json reads %v, want stage %s and exit %d of %q", end, row.stage, row.exit, row.command)
				}
			}
			state, err := ReadAttemptState(t.Context(), objects, RunPrefix("folder", "job-test-1"), true)
			if err != nil {
				t.Fatal(err)
			}
			if state.Newest.PodUID != "pod-2" || state.Newest.State != "killed" || !state.Retried || state.Earlier[0].State != StatusComplete {
				t.Errorf("the run's attempts read %+v, want the later pod as the newest, with no end of its own", state)
			}
		})
	}
}

func TestAnExternalTestsNATSContainersOutlastItsReserve(t *testing.T) {
	t.Parallel()
	job := renderJobForTest(t, jobTestOptions(jobTestExternalRun))
	containers := yamlAt(t, job, "spec", "template", "spec", "containers").([]any)
	for _, container := range containers[1:] {
		c := container.(map[string]any)
		t.Run(c["name"].(string), func(t *testing.T) {
			dir := t.TempDir()
			work := filepath.Join(dir, "work")
			if err := os.MkdirAll(filepath.Join(work, "control"), 0o755); err != nil {
				t.Fatal(err)
			}
			bin := filepath.Join(dir, "bin")
			if err := os.MkdirAll(bin, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := testexec.WriteFile(filepath.Join(bin, "sleep"), []byte("#!/bin/bash\ntouch \"$STOP\"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			script := c["args"].([]any)[0].(string)
			elapsed := strconv.Itoa(int((40*time.Minute + DeadlineReserve).Seconds()))
			cmd := exec.Command("bash", "-c", "SECONDS="+elapsed+"\n"+strings.ReplaceAll(script, "/work/", work+"/"))
			cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "HOME="+dir, "TMPDIR="+dir, "STOP="+filepath.Join(work, "control", "stop"))
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Errorf("NATS container ends before the driver's stop file: %v\n%s", err, out)
			}
		})
	}
}
