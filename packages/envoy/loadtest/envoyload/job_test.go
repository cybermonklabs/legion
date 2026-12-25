package envoyload

import (
	"encoding/base64"
	"errors"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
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

const jobTestExternalRun = `checks: [h-v-capture]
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

func TestTheJobManifestCarriesTheBuildFarmsFields(t *testing.T) {
	t.Parallel()
	job := renderJobForTest(t, jobTestOptions(jobTestLoadRun))
	at := func(path ...any) any {
		t.Helper()
		return yamlAt(t, job, path...)
	}

	// The load run's deadline: the build allowance, each phase's ramp and duration, the settle
	// bound for each of its two steps, the start allowance of the first phase's 2,169 sessions at
	// listenerStartsPerSecond, the second carrying them all, and the 300-second reserve that holds
	// the 120-second finalization.
	starts := time.Duration(math.Ceil(2169.0/listenerStartsPerSecond)) * time.Second
	wantPod := int((DefaultLoadBuildAllowance + (2+30+1+10+2+2)*time.Minute + 2*loadDrainBound + starts + DeadlineReserve).Seconds())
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
	if _, ok := pod["runtimeClassName"]; ok {
		t.Error("the pod names a runtimeClassName")
	}
	if sel := pod["nodeSelector"]; !reflect.DeepEqual(sel, map[string]any{"cloud.google.com/compute-class": "build-nosandbox-c4d"}) {
		t.Errorf("nodeSelector %v", sel)
	}
	volumes := map[string]any{"work": map[string]any{"name": "work", "emptyDir": map[string]any{"sizeLimit": "16Gi"}}}
	for _, server := range jobServers {
		volumes["store-"+server] = map[string]any{"name": "store-" + server, "ephemeral": map[string]any{"volumeClaimTemplate": map[string]any{"spec": map[string]any{
			"accessModes": []any{"ReadWriteOnce"}, "storageClassName": "build-scratch", "resources": map[string]any{"requests": map[string]any{"storage": "265Gi"}}}}}}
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
	if env["BUCKET"] != "example-bucket" || env["EXECUTOR"] != ExecutorLoad || env["POD_DEADLINE_SECONDS"] != strconv.Itoa(wantPod) || env["OBSERVERS"] != "" || env["HARNESS_CONTROLS"] != "[]" {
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
	if pod, job := yamlAt(t, ext, "spec", "template", "spec", "activeDeadlineSeconds"), yamlAt(t, ext, "spec", "activeDeadlineSeconds"); pod != 2400+300 || job != 2*(2400+300) {
		t.Errorf("an external test of 40m: pod deadline %v, Job deadline %v; want 2700 and 5400", pod, job)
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
		"observer":        func(o *JobRenderOptions) { o.Observers = []string{"absent"} },
		"executor":        func(o *JobRenderOptions) { o.RunFileData = []byte("checks: [x]\nexecutor: absent\n") },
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
	for _, omit := range []string{"-bucket", "-label-domain"} {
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
		if got := natsStoreRates(row.gib); got.IOPerS != row.ioPerS || got.FasterThanProduction != row.faster || got.ProductionIOPerS != 4590 {
			t.Errorf("%s: the record's volume is %+v, want %g operations a second beside production's 4590 and faster: %t", row.name, got, row.ioPerS, row.faster)
		}
	}
	if _, err := RenderJobManifest(jobTestOptions("nats: {store_gib: 200}\n" + jobTestLoadRun)); err == nil || !strings.Contains(err.Error(), "nats.store_gib 200 is below 265") {
		t.Errorf("the render of a smaller volume: %v, want a refusal", err)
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
		if slices.ContainsFunc(rf.Phases, func(p RunPhase) bool { return len(p.Steps) > 0 }) {
			want.StoreGiB = 1000
		}
		if rf.NATS != want {
			t.Errorf("%s sets nats %+v, want %+v", file, rf.NATS, want)
		}
	}
}
