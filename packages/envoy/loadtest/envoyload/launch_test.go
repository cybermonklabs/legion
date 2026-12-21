package envoyload

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/sjawhar/envoy/internal/testwait"
	"gopkg.in/yaml.v3"
)

// launchTestKubectl stands in for kubectl on the manager and the worker: it creates each Job it is
// given, with a uid, and answers each Job's Workload and pods with the admission, Ready and
// eviction times admit, ready and evict hold for its name, read under mu, none where a time is
// zero. An admitted Job's Workload reads admitted on worker-1, and its pod reads pending with no
// node until it is Ready on the node <Job>-node; an evicted Job's Workload reads evicted for its
// PodsReady timeout, requeued once a minute on, and its pods are on no worker. As the issue pod's
// kubectl does, it refuses a read of the pods of a Job not yet admitted, so not yet placed, and it
// fails the first read of each admitted Job's pods, as one before the worker is named. It answers
// each object's events from events, by the object's name, and the class build-timing-c4d as
// launchTestComputeClass. Production's reads and every node it answers as production does; calls
// is the kind of each call in order.
type launchTestKubectl struct {
	t          *testing.T
	mu         sync.Mutex
	created    []string
	uids       map[string]string
	admit      map[string]time.Time
	ready      map[string]time.Time
	evict      map[string]time.Time
	podReads   map[string]int
	events     map[string][]string
	production *productionTestKubectl
	calls      []string
}

// launchTestComputeClass is the timing class as GKE answers it while a capacity cooldown excludes
// some of its configurations.
const launchTestComputeClass = `{"metadata":{"name":"build-timing-c4d"},"status":{
"conditions":[{"type":"Health","status":"True","reason":"Health","message":"Crd is healthy.","lastTransitionTime":"2026-12-16T13:34:42Z"}],
"priorityStatuses":[{"identifier":"0","conditions":[{"type":"ProvisioningConstrained","status":"True","reason":"CapacityConstrained",
"message":"A subset (3/6) of configurations are excluded due to active capacity cooldowns across requested zones.","lastTransitionTime":"2026-12-21T06:51:12Z"}]}]}}`

func (k *launchTestKubectl) run(ctx context.Context, stdin []byte, args ...string) ([]byte, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if len(args) > 1 && ((args[0] == "-n" && args[1] == "envoy") || (args[0] == "get" && args[1] == "node")) {
		k.calls = append(k.calls, "production")
		return k.production.run(ctx, stdin, args...)
	}
	condition := func(kind, status, reason, message string, at time.Time) string {
		return fmt.Sprintf(`{"type":%q,"status":%q,"reason":%q,"message":%q,"lastTransitionTime":%q}`, kind, status, reason, message, at.Format(time.RFC3339))
	}
	switch {
	case slices.Equal(args, []string{"-n", "builds", "create", "-o", "json", "-f", "-"}):
		var job struct {
			Metadata struct {
				Name         string `yaml:"name"`
				GenerateName string `yaml:"generateName"`
			} `yaml:"metadata"`
		}
		if err := yaml.Unmarshal(stdin, &job); err != nil {
			k.t.Errorf("create of a document that is no Job: %v", err)
			return nil, err
		}
		name := job.Metadata.Name
		if name == "" {
			name = job.Metadata.GenerateName + "x7k2p"
		}
		k.created, k.calls = append(k.created, name), append(k.calls, "create")
		k.uids[name] = "uid-" + name
		return fmt.Appendf(nil, `{"metadata":{"name":%q,"uid":%q,"creationTimestamp":"2026-12-20T09:00:00Z"}}`, name, k.uids[name]), nil
	case len(args) == 8 && args[3] == "workloads.kueue.x-k8s.io":
		k.calls = append(k.calls, "workload")
		for name, uid := range k.uids {
			admit, ready, evict := k.admit[name], k.ready[name], k.evict[name]
			if args[5] != "kueue.x-k8s.io/job-uid="+uid || admit.IsZero() {
				continue
			}
			conditions := []string{condition("QuotaReserved", "True", "QuotaReserved", "Quota reserved in ClusterQueue builds", admit),
				condition("Admitted", "True", "Admitted", "The workload is admitted", admit),
				condition("PodsReady", "False", "WaitForStart", "Not all pods are ready or succeeded", admit)}
			status := `"clusterName":"worker-1"`
			switch {
			case !evict.IsZero():
				timeout := "Exceeded the PodsReady timeout builds/workload-" + name
				conditions = []string{condition("QuotaReserved", "False", "PendingEvaluation", timeout, evict), condition("Evicted", "True", "PodsReadyTimeout", timeout, evict),
					condition("Admitted", "False", "NoReservation", "The workload has no reservation", evict), condition("Requeued", "False", "PodsReadyTimeout", timeout, evict), conditions[2]}
				status = fmt.Sprintf(`"requeueState":{"count":1,"requeueAt":%q},"schedulingStats":{"evictions":[{"reason":"PodsReadyTimeout","underlyingCause":"WaitForStart","count":1}]}`,
					evict.Add(time.Minute).Format(time.RFC3339))
			case !ready.IsZero():
				conditions[2] = condition("PodsReady", "True", "Started", "All pods reached readiness", ready)
			}
			return fmt.Appendf(nil, `{"items":[{"metadata":{"name":"workload-%s"},"status":{%s,"conditions":[%s]}}]}`, name, status, strings.Join(conditions, ",")), nil
		}
		return []byte(`{"items":[]}`), nil
	case len(args) == 8 && args[3] == "pods":
		name := strings.TrimPrefix(args[5], "batch.kubernetes.io/job-name=")
		if k.admit[name].IsZero() {
			k.t.Errorf("the launcher read the pods of %s, which is not admitted", name)
			return nil, fmt.Errorf("the manager has not placed job/%s yet", name)
		}
		if k.podReads[name]++; k.podReads[name] == 1 || !k.evict[name].IsZero() {
			return nil, fmt.Errorf("the manager has not placed job/%s yet", name)
		}
		if ready := k.ready[name]; !ready.IsZero() {
			return fmt.Appendf(nil, `{"items":[{"metadata":{"name":%q},"spec":{"nodeName":%q},"status":{"conditions":[%s]}}]}`,
				name+"-pod", name+"-node", condition("Ready", "True", "", "", ready)), nil
		}
		return fmt.Appendf(nil, `{"items":[{"metadata":{"name":%q},"spec":{},"status":{"conditions":[%s]}}]}`,
			name+"-pod", condition("PodScheduled", "False", "Unschedulable", "0/284 nodes are available", k.admit[name])), nil
	case len(args) == 8 && args[3] == "events" && args[4] == "--field-selector":
		k.calls = append(k.calls, "events")
		return []byte(`{"items":[` + strings.Join(k.events[strings.TrimPrefix(args[5], "involvedObject.name=")], ",") + `]}`), nil
	case slices.Equal(args, []string{"get", "computeclass", "build-timing-c4d", "-o", "json"}):
		k.calls = append(k.calls, "computeclass")
		return []byte(launchTestComputeClass), nil
	}
	k.t.Errorf("kubectl %v", args)
	return nil, fmt.Errorf("kubectl %v: not a call the launcher makes", args)
}

// The launcher reads production's spread and NATS version first, and writes them under the run's
// cluster folder before it submits anything; where production serves another version than the
// run's, it refuses and submits nothing. It then submits the run's one Job, reads its admission and
// its pod's Ready time, node, the node's zone, class and machine type until the pod is Ready, and
// writes them under the run's cluster folder, where the driver reads them into the record. Where
// the Job is not admitted within the bound, it still writes what it read, says the run was not
// within the bound, and fails naming the Job. Where the pod's node is not C4D, it still writes the
// node's class and machine type, and fails naming the node and its machine type, since a timing run
// measures only on C4D.
func TestTheLauncherSubmitsTheRunsJobAndRecordsItsAdmission(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	manifest, err := RenderJobManifest(nativeTestOptions(t, nativeTestRunFiles[0]))
	if err != nil {
		t.Fatal(err)
	}
	name := "envoy-harness-job-test-1-x7k2p"
	zones := map[string]string{"node-a": "us-west1-a", "node-b": "us-west1-b", "node-c": "us-west1-c", "node-l": "us-west1-b", name + "-node": "us-west1-b"}
	served := "mirror.gcr.io/library/nats:2.15.3-alpine@sha256:" + strings.Repeat("fa", 32)
	at := time.Now().UTC().Add(-2 * time.Second).Truncate(time.Second)
	for _, row := range []struct {
		name      string
		image     string
		admitted  bool
		machine   string
		wantError string
	}{
		{"the Job admitted and Ready on a C4D node", served, true, "c4d-highmem-96-lssd", ""},
		{"the Job admitted and Ready on an N4D node", served, true, "n4d-highmem-48",
			fmt.Sprintf(`%s's pod's node %q has machine type "n4d-highmem-48": a timing run measures only on C4D`, name, name+"-node")},
		{"the Job never admitted", served, false, "c4d-highmem-96-lssd", name},
		{"production serves another version", "mirror.gcr.io/library/nats:2.15.4-alpine@sha256:" + strings.Repeat("fa", 32), false, "c4d-highmem-96-lssd", "2.15.4"},
	} {
		t.Run(row.name, func(t *testing.T) {
			kubectl := &launchTestKubectl{t: t, uids: map[string]string{}, admit: map[string]time.Time{}, ready: map[string]time.Time{}, podReads: map[string]int{},
				production: &productionTestKubectl{natsImage: row.image, zones: zones, machines: map[string]string{name + "-node": row.machine}}}
			if row.admitted {
				go func() {
					time.Sleep(50 * time.Millisecond)
					kubectl.mu.Lock()
					defer kubectl.mu.Unlock()
					kubectl.admit[name], kubectl.ready[name] = at, at.Add(time.Second)
				}()
			}
			store := newMemoryStore()
			var bucket, prefix string
			record, err := LaunchJobs(ctx, LaunchOptions{Manifest: []byte(manifest), Kubectl: kubectl.run,
				Store: func(b, p string) ObjectStore { bucket, prefix = b, p; return store.at(p) },
				Bound: 400 * time.Millisecond, Poll: 10 * time.Millisecond})
			if row.wantError == "" && err != nil {
				t.Fatal(err)
			}
			if row.wantError != "" && (err == nil || !strings.Contains(err.Error(), row.wantError)) {
				t.Errorf("the launch answers %v, want a failure naming %s", err, row.wantError)
			}
			if row.image != served {
				if len(kubectl.created) != 0 || len(store.names()) != 0 {
					t.Errorf("a refused launch created %v and wrote %v", kubectl.created, store.names())
				}
				return
			}
			if !slices.Equal(kubectl.created, []string{name}) {
				t.Errorf("the launcher created %v, want the run's one Job %s", kubectl.created, name)
			}
			if p, c := slices.Index(kubectl.calls, "production"), slices.Index(kubectl.calls, "create"); p < 0 || c < 0 || p > c {
				t.Errorf("the launcher's calls are %v, want production read before the create", kubectl.calls)
			}
			if bucket != "example-bucket" || prefix != ClusterPrefix("folder", "job-test-1") {
				t.Errorf("the launcher wrote to %s/%s, want the run's cluster folder", bucket, prefix)
			}
			var production ProductionSpread
			if err := readJSON(ctx, store.at(prefix), productionObject, "", &production); err != nil {
				t.Fatal(err)
			}
			if len(production.NATS) != 3 || production.NATS[0].Zone != "us-west1-c" || production.NATS[0].Version != "2.15.3" || len(production.Listeners) != 1 {
				t.Errorf("the launcher wrote production's spread %s", workloadRaw(production))
			}
			var written AdmissionRecord
			if err := readJSON(ctx, store.at(prefix), admissionObject, "", &written); err != nil {
				t.Fatal(err)
			}
			if written.WithinBound != row.admitted || record.WithinBound != row.admitted || written.BoundS != 0.4 || len(written.Jobs) != 1 {
				t.Fatalf("the launcher wrote %s, want within_bound %t for one Job", workloadRaw(written), row.admitted)
			}
			job := written.Jobs[0]
			if job.Name != name || job.Role != "driver" || job.CreatedAt == nil {
				t.Errorf("the Job is %+v, want %s's", job, name)
			}
			if row.admitted != (job.AdmittedAt != nil && job.ReadyAt != nil) {
				t.Errorf("%s's admission is %+v", job.Name, job)
			}
			if row.admitted && (!job.AdmittedAt.Equal(at) || !job.ReadyAt.Equal(at.Add(time.Second)) || job.Pod != name+"-pod" || job.Node != name+"-node" ||
				job.Zone != "us-west1-b" || job.ComputeClass != "build-timing-c4d" || job.MachineType != row.machine) {
				t.Errorf("%s's times and place are %s, want node %s of class build-timing-c4d and machine type %s", job.Name, workloadRaw(job), name+"-node", row.machine)
			}
			raw, err := json.Marshal(written)
			if err != nil || !strings.Contains(string(raw), `"admitted_at"`) || !strings.Contains(string(raw), `"machine_type"`) {
				t.Errorf("the admission record encodes as %s (%v)", raw, err)
			}
		})
	}
	if _, err := LaunchJobs(ctx, LaunchOptions{Manifest: []byte("kind: Job\n")}); err == nil {
		t.Error("a manifest with no driver's Job launches")
	}
	if _, err := LaunchJobs(ctx, LaunchOptions{Manifest: []byte(manifest + "---\n" + manifest)}); err == nil {
		t.Error("a manifest of two Jobs launches")
	}
}

// The launcher keeps in the admission record, at each end of a launch, what shows how the run's
// Job waited for its node: each state of its Workload's conditions it read on the manager, with
// Kueue's requeue state and evictions; each event of its pod, its Workload and itself as kubectl
// answers them; the compute class's status as read at that end; and, where the pod has a node,
// when that node was created. A launch whose pod is Ready ends ready and keeps the scale-up and
// the node's arrival; one whose Workload Kueue evicts ends evicted, before the bound, keeps the
// eviction and the requeue, and fails naming the eviction; one with neither ends at the bound,
// timed out, and keeps the events of the pod that waited.
func TestTheLauncherRecordsHowTheJobWaitedForItsNode(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	manifest, err := RenderJobManifest(nativeTestOptions(t, nativeTestRunFiles[0]))
	if err != nil {
		t.Fatal(err)
	}
	name := "envoy-harness-job-test-1-x7k2p"
	pod, workload := name+"-pod", "workload-"+name
	zones := map[string]string{"node-a": "us-west1-a", "node-b": "us-west1-b", "node-c": "us-west1-c", "node-l": "us-west1-b", name + "-node": "us-west1-b"}
	served := "mirror.gcr.io/library/nats:2.15.3-alpine@sha256:" + strings.Repeat("fa", 32)
	at := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	scaledUpAt, nodeUp, evictedAt := at.Add(28*time.Minute), at.Add(29*time.Minute), at.Add(30*time.Minute)
	event := func(object, kind, reason, message, source string, count int, first, last time.Time) string {
		objectKind, objectName, _ := strings.Cut(object, "/")
		return fmt.Sprintf(`{"involvedObject":{"kind":%q,"name":%q},"type":%q,"reason":%q,"message":%q,"source":{"component":%q},"count":%d,"firstTimestamp":%q,"lastTimestamp":%q}`,
			objectKind, objectName, kind, reason, message, source, count, first.Format(time.RFC3339), last.Format(time.RFC3339))
	}
	scheduledFirst, scheduledLast := at.Add(time.Second+123456*time.Microsecond), at.Add(2*time.Second+654321*time.Microsecond)
	unscheduled := fmt.Sprintf(`{"involvedObject":{"kind":"Pod","name":%q},"type":"Warning","reason":"FailedScheduling","message":"0/284 nodes are available: 21 node(s) didn't match Pod's node affinity/selector.",`+
		`"source":{},"reportingComponent":"default-scheduler","count":0,"firstTimestamp":null,"lastTimestamp":null,"eventTime":%q,"series":{"count":4,"lastObservedTime":%q}}`,
		pod, scheduledFirst.Format(time.RFC3339Nano), scheduledLast.Format(time.RFC3339Nano))
	waited := event("Pod/"+pod, "Normal", "NotTriggerScaleUp", "Pod didn't trigger scale-up: ", "cluster-autoscaler", 217, at.Add(3*time.Second), at.Add(25*time.Minute))
	scaledUp := event("Pod/"+pod, "Normal", "TriggeredScaleUp",
		"Pod triggered scale-up: [{https://www.googleapis.com/compute/v1/projects/example-project/zones/us-west1-b/instanceGroups/nap-example 0->1 (max: 1000)}]",
		"cluster-autoscaler", 1, scaledUpAt, scaledUpAt)
	reserved := event("Workload/"+workload, "Normal", "QuotaReserved", "Quota reserved in ClusterQueue builds, wait time since queued was 1s", "kueue-admission", 1, at, at)
	createdWorkload := event("Job/"+name, "Normal", "CreatedWorkload", "Created Workload: builds/"+workload, "batch/job-kueue-controller", 1, at, at)
	for _, row := range []struct {
		name         string
		ready, evict bool
		bound        time.Duration
		podEvents    []string
		end          string
		wantError    string
		reasons      []string
	}{
		{"a launch whose pod is Ready", true, false, 2 * time.Second, []string{unscheduled, waited, scaledUp}, launchReady, "",
			[]string{"FailedScheduling", "NotTriggerScaleUp", "TriggeredScaleUp", "QuotaReserved", "CreatedWorkload"}},
		{"a launch whose Workload Kueue evicts", false, true, 5 * time.Second, []string{unscheduled, waited}, launchEvicted,
			"Kueue evicted " + name + "'s Workload " + workload + " at " + evictedAt.Format(time.RFC3339) + " (PodsReadyTimeout",
			[]string{"FailedScheduling", "NotTriggerScaleUp", "QuotaReserved", "CreatedWorkload"}},
		{"a launch that times out", false, false, 300 * time.Millisecond, []string{unscheduled, waited}, launchTimedOut, name,
			[]string{"FailedScheduling", "NotTriggerScaleUp", "QuotaReserved", "CreatedWorkload"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			kubectl := &launchTestKubectl{t: t, uids: map[string]string{}, admit: map[string]time.Time{}, ready: map[string]time.Time{}, evict: map[string]time.Time{},
				podReads: map[string]int{}, events: map[string][]string{pod: row.podEvents, workload: {reserved}, name: {createdWorkload}},
				production: &productionTestKubectl{natsImage: served, zones: zones, created: map[string]time.Time{name + "-node": nodeUp}}}
			go func() {
				time.Sleep(50 * time.Millisecond)
				kubectl.mu.Lock()
				kubectl.admit[name] = at
				kubectl.mu.Unlock()
				time.Sleep(100 * time.Millisecond)
				kubectl.mu.Lock()
				defer kubectl.mu.Unlock()
				if row.ready {
					kubectl.ready[name] = nodeUp.Add(30 * time.Second)
				}
				if row.evict {
					kubectl.evict[name] = evictedAt
				}
			}()
			store := newMemoryStore()
			var prefix string
			_, err := LaunchJobs(ctx, LaunchOptions{Manifest: []byte(manifest), Kubectl: kubectl.run,
				Store: func(_, p string) ObjectStore { prefix = p; return store.at(p) }, Bound: row.bound, Poll: 10 * time.Millisecond})
			if row.wantError == "" && err != nil {
				t.Errorf("the launch fails: %v", err)
			}
			if row.wantError != "" && (err == nil || !strings.Contains(err.Error(), row.wantError)) {
				t.Errorf("the launch answers %v, want a failure naming %s", err, row.wantError)
			}
			raw, err := store.at(prefix).ReadObject(ctx, admissionObject, "")
			if err != nil {
				t.Fatalf("the launcher wrote no admission record: %v", err)
			}
			doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
			if err != nil {
				t.Fatal(err)
			}
			if err := resultsSchema(t, "#/$defs/native_jobs/properties/admission").Validate(doc); err != nil {
				t.Errorf("the admission record %s violates the schema: %v", raw, err)
			}
			var written AdmissionRecord
			if err := json.Unmarshal(raw, &written); err != nil || len(written.Jobs) != 1 {
				t.Fatalf("the admission record %s (%v) holds no one Job", raw, err)
			}
			if written.End != row.end {
				t.Errorf("the launch ended %q, want %q", written.End, row.end)
			}
			if row.evict && !written.ReadAt.Before(written.SubmittedAt.Add(row.bound)) {
				t.Errorf("the evicted launch ended at %s, %s after its submission, not before its bound of %s", written.ReadAt, written.ReadAt.Sub(written.SubmittedAt), row.bound)
			}
			if c := written.ComputeClass; c == nil || c.Name != "build-timing-c4d" || len(c.Conditions) != 1 || c.Conditions[0].Type != "Health" ||
				len(c.Priorities) != 1 || c.Priorities[0].Identifier != "0" || len(c.Priorities[0].Conditions) != 1 ||
				c.Priorities[0].Conditions[0] != (LaunchCondition{Type: "ProvisioningConstrained", Status: "True", Reason: "CapacityConstrained",
					Message: "A subset (3/6) of configurations are excluded due to active capacity cooldowns across requested zones.", At: time.Date(2026, 12, 21, 6, 51, 12, 0, time.UTC)}) {
				t.Errorf("the record's compute class is %s, want build-timing-c4d with its capacity cooldown", workloadRaw(c))
			}
			job := written.Jobs[0]
			var reasons []string
			events := map[string]LaunchEvent{}
			for _, e := range job.Events {
				reasons, events[e.Reason] = append(reasons, e.Reason), e
			}
			if !slices.Equal(reasons, row.reasons) {
				t.Errorf("the record's events are %s, want those of reasons %v", workloadRaw(job.Events), row.reasons)
			}
			if e := events["NotTriggerScaleUp"]; e.Object != "Pod/"+pod || e.Source != "cluster-autoscaler" || e.Count != 217 ||
				e.FirstAt == nil || !e.FirstAt.Equal(at.Add(3*time.Second)) || e.LastAt == nil || !e.LastAt.Equal(at.Add(25*time.Minute)) {
				t.Errorf("the pod's wait for a scale-up is recorded as %s, want 217 times from %s to %s", workloadRaw(e), at.Add(3*time.Second), at.Add(25*time.Minute))
			}
			if e := events["FailedScheduling"]; e.Object != "Pod/"+pod || e.Type != "Warning" || e.Source != "default-scheduler" || e.Count != 4 ||
				e.FirstAt == nil || !e.FirstAt.Equal(scheduledFirst) || e.LastAt == nil || !e.LastAt.Equal(scheduledLast) {
				t.Errorf("the scheduler's series is recorded as %s, want 4 times from %s to %s", workloadRaw(e), scheduledFirst, scheduledLast)
			}
			if e := events["QuotaReserved"]; e.Object != "Workload/"+workload || e.Count != 1 {
				t.Errorf("the Workload's event is recorded as %s", workloadRaw(e))
			}
			w := job.Workload
			if w == nil || w.Name != workload || w.Cluster != "worker-1" ||
				!slices.Contains(w.Conditions, LaunchCondition{Type: "Admitted", Status: "True", Reason: "Admitted", Message: "The workload is admitted", At: at}) {
				t.Fatalf("the record's Workload is %s, want %s admitted on worker-1 at %s", workloadRaw(w), workload, at)
			}
			switch row.end {
			case launchReady:
				if e := events["TriggeredScaleUp"]; e.Count != 1 || e.FirstAt == nil || !e.FirstAt.Equal(scaledUpAt) {
					t.Errorf("the scale-up is recorded as %s, want it at %s", workloadRaw(e), scaledUpAt)
				}
				if job.Node != name+"-node" || job.NodeCreatedAt == nil || !job.NodeCreatedAt.Equal(nodeUp) {
					t.Errorf("the Job's node is %q created at %v, want %s created at %s", job.Node, job.NodeCreatedAt, name+"-node", nodeUp)
				}
				if !slices.ContainsFunc(w.Conditions, func(c LaunchCondition) bool { return c.Type == "PodsReady" && c.Status == "True" }) {
					t.Errorf("the Workload's conditions %s hold no PodsReady", workloadRaw(w.Conditions))
				}
			case launchEvicted:
				timeout := "Exceeded the PodsReady timeout builds/" + workload
				for _, want := range []LaunchCondition{{Type: "Evicted", Status: "True", Reason: "PodsReadyTimeout", Message: timeout, At: evictedAt},
					{Type: "Requeued", Status: "False", Reason: "PodsReadyTimeout", Message: timeout, At: evictedAt},
					{Type: "Admitted", Status: "False", Reason: "NoReservation", Message: "The workload has no reservation", At: evictedAt}} {
					if !slices.Contains(w.Conditions, want) {
						t.Errorf("the Workload's conditions %s hold no %+v", workloadRaw(w.Conditions), want)
					}
				}
				if r := w.Requeue; r == nil || r.Count != 1 || r.RequeueAt == nil || !r.RequeueAt.Equal(evictedAt.Add(time.Minute)) {
					t.Errorf("the Workload's requeue is %s, want one, again at %s", workloadRaw(r), evictedAt.Add(time.Minute))
				}
				if !slices.Equal(w.Evictions, []WorkloadEviction{{Reason: "PodsReadyTimeout", UnderlyingCause: "WaitForStart", Count: 1}}) {
					t.Errorf("the Workload's evictions are %s, want one for its PodsReady timeout", workloadRaw(w.Evictions))
				}
				fallthrough
			default:
				if job.Node != "" || job.NodeCreatedAt != nil || job.ReadyAt != nil {
					t.Errorf("the Job whose pod never had a node records node %q created at %v, Ready at %v", job.Node, job.NodeCreatedAt, job.ReadyAt)
				}
			}
		})
	}
}
