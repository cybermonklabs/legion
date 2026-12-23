package envoyload

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"math"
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
// given, with a uid, naming the n-th Job of a generateName by launchTestSuffix, keeping when it
// created it and calling onCreate, where set, with the Job's name and n under mu, and answers each
// Job's Workload and pods with the admission, placement, Ready and eviction times admit, place,
// ready and evict hold for its name, read under mu, none where a time is zero. An admitted Job's
// Workload reads admitted on worker-1, and its pod reads pending with no node until it is placed
// on the node <Job>-node, or Ready there; an evicted Job's Workload reads evicted for its PodsReady
// timeout, requeued once a minute on, and its pods are on no worker. As the issue pod's kubectl
// does, it refuses a read of the pods of a Job not yet admitted, so not yet placed, and it fails
// the first read of each admitted Job's pods, as one before the worker is named. It answers each
// object's events from events, by the object's name, the class build-nosandbox-c4d as
// launchTestComputeClass, the pods on each node from nodePods, the run's own pod beside them once
// it is Ready, and each Job as complete from the time complete names for it, failed from fail's and
// not found from gone's, by clock's time, the wall clock's where clock is nil; a delete of a Job it
// keeps in deleted. Production's reads and every node and storage class it answers as production
// does; calls is the kind of each call in order.
type launchTestKubectl struct {
	t          *testing.T
	mu         sync.Mutex
	created    []string
	createdAt  []time.Time
	onCreate   func(name string, n int)
	deleted    []string
	uids       map[string]string
	admit      map[string]time.Time
	place      map[string]time.Time
	ready      map[string]time.Time
	evict      map[string]time.Time
	podReads   map[string]int
	events     map[string][]string
	nodePods   map[string][]string
	complete   map[string]time.Time
	fail       map[string]time.Time
	gone       map[string]time.Time
	clock      AuditClock
	production *productionTestKubectl
	calls      []string
}

// launchTestSuffix is the suffix the manager gives the n-th Job of a generateName, from 0.
func launchTestSuffix(n int) string {
	if n == 0 {
		return "x7k2p"
	}
	return fmt.Sprintf("r%04d", n+1)
}

// launchTestComputeClass is the build class as GKE answers it while a capacity cooldown excludes
// some of its configurations.
const launchTestComputeClass = `{"metadata":{"name":"build-nosandbox-c4d"},"status":{
"conditions":[{"type":"Health","status":"True","reason":"Health","message":"Crd is healthy.","lastTransitionTime":"2026-12-16T13:34:42Z"}],
"priorityStatuses":[{"identifier":"0","conditions":[{"type":"ProvisioningConstrained","status":"True","reason":"CapacityConstrained",
"message":"A subset (3/6) of configurations are excluded due to active capacity cooldowns across requested zones.","lastTransitionTime":"2026-12-21T06:51:12Z"}]}]}}`

// launchTestPod is a pod of namespace as the API answers it, with one container requesting cpu, ""
// for none, a controlling owner of kind owner, none where "", beside an owner that does not
// control it, and the job-name label naming jobName, none where "".
func launchTestPod(namespace, name, cpu, owner, jobName string) string {
	requests := "{}"
	if cpu != "" {
		requests = fmt.Sprintf(`{"cpu":%q,"memory":"1Gi"}`, cpu)
	}
	owners := `[{"kind":"ConfigMap","name":"owner-0","controller":false}`
	if owner != "" {
		owners += fmt.Sprintf(`,{"kind":%q,"name":"owner-1","controller":true}`, owner)
	}
	labels := "{}"
	if jobName != "" {
		labels = fmt.Sprintf(`{"batch.kubernetes.io/job-name":%q}`, jobName)
	}
	return fmt.Sprintf(`{"metadata":{"namespace":%q,"name":%q,"labels":%s,"ownerReferences":%s]},"spec":{"containers":[{"name":"main","resources":{"requests":%s}}]},"status":{"phase":"Running"}}`,
		namespace, name, labels, owners, requests)
}

func (k *launchTestKubectl) run(ctx context.Context, stdin []byte, args ...string) ([]byte, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if len(args) > 1 && ((args[0] == "-n" && args[1] == "envoy") || (args[0] == "get" && (args[1] == "node" || args[1] == "storageclass"))) {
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
		n := len(k.created)
		if name == "" {
			name = job.Metadata.GenerateName + launchTestSuffix(n)
		}
		k.created, k.createdAt, k.calls = append(k.created, name), append(k.createdAt, time.Now()), append(k.calls, "create")
		k.uids[name] = "uid-" + name
		if k.onCreate != nil {
			k.onCreate(name, n)
		}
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
		if placed := k.place[name]; !placed.IsZero() {
			return fmt.Appendf(nil, `{"items":[{"metadata":{"name":%q},"spec":{"nodeName":%q},"status":{"conditions":[%s]}}]}`,
				name+"-pod", name+"-node", condition("PodScheduled", "True", "", "", placed)), nil
		}
		return fmt.Appendf(nil, `{"items":[{"metadata":{"name":%q},"spec":{},"status":{"conditions":[%s]}}]}`,
			name+"-pod", condition("PodScheduled", "False", "Unschedulable", "0/284 nodes are available", k.admit[name])), nil
	case len(args) == 5 && args[0] == "-n" && args[1] == "builds" && args[2] == "delete" && args[3] == "job":
		k.calls, k.deleted = append(k.calls, "delete"), append(k.deleted, args[4])
		return fmt.Appendf(nil, "job.batch %q deleted\n", args[4]), nil
	case len(args) == 8 && args[3] == "events" && args[4] == "--field-selector":
		k.calls = append(k.calls, "events")
		return []byte(`{"items":[` + strings.Join(k.events[strings.TrimPrefix(args[5], "involvedObject.name=")], ",") + `]}`), nil
	case slices.Equal(args, []string{"get", "computeclass", "build-nosandbox-c4d", "-o", "json"}):
		k.calls = append(k.calls, "computeclass")
		return []byte(launchTestComputeClass), nil
	case len(args) == 7 && args[0] == "get" && args[1] == "pods" && args[2] == "-A" && args[3] == "--field-selector":
		k.calls = append(k.calls, "node-pods")
		selector := strings.Split(args[4], ",")
		node := strings.TrimPrefix(selector[0], "spec.nodeName=")
		if !slices.Equal(selector[1:], []string{"status.phase!=Succeeded", "status.phase!=Failed"}) {
			k.t.Errorf("the launcher reads the pods on %s by %s, which takes the pods that ended", node, args[4])
		}
		pods := slices.Clone(k.nodePods[node])
		for name, ready := range k.ready {
			if !ready.IsZero() && node == name+"-node" {
				pods = append(pods, launchTestPod("builds", name+"-pod", "25", "Job", name))
			}
		}
		return []byte(`{"items":[` + strings.Join(pods, ",") + `]}`), nil
	case len(args) == 7 && args[0] == "-n" && args[1] == "builds" && args[2] == "get" && args[3] == "job":
		k.calls = append(k.calls, "job")
		now, name := time.Now(), args[4]
		if k.clock != nil {
			now = k.clock.Now()
		}
		reached := func(times map[string]time.Time) bool { at, ok := times[name]; return ok && !now.Before(at) }
		switch {
		case reached(k.gone):
			return nil, fmt.Errorf("kubectl %s: exit status 1: Error from server (NotFound): jobs.batch %q not found", strings.Join(args, " "), name)
		case reached(k.fail):
			return fmt.Appendf(nil, `{"status":{"conditions":[%s]}}`, condition("Failed", "True", "DeadlineExceeded", "Job was active longer than specified deadline", k.fail[name])), nil
		case reached(k.complete):
			return fmt.Appendf(nil, `{"status":{"conditions":[%s]}}`, condition("Complete", "True", "CompletionsReached", "Reached expected number of succeeded pods", k.complete[name])), nil
		}
		return []byte(`{"status":{"active":1}}`), nil
	}
	k.t.Errorf("kubectl %v", args)
	return nil, fmt.Errorf("kubectl %v: not a call the launcher makes", args)
}

// The launcher reads production's spread and NATS version first, and writes them under the run's
// cluster folder before it submits anything; where production serves another version than the
// run's, it refuses and submits nothing. It then submits the run's Job, reads its admission and
// its pod's Ready time, node, the node's zone, class and machine type until the pod is Ready, and
// writes them under the attempt's folder of the run's cluster folder, where the driver reads them
// into the record. Where the Job is not admitted within the bound, it still writes what it read,
// says the run was not within the bound, and fails naming the Job. Where the pod's node is not C4D,
// it refuses the node, deletes the Job, still writes the node's class and machine type with the
// refusal, and submits the run's next attempt; where no attempt is Ready within the bound, the run
// ends refused, failing naming the node and its machine type, since a timing run measures only on
// C4D.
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
		{"the Job admitted and Ready on a C4D node", served, true, "c4d-highmem-32", ""},
		{"the Job admitted and Ready on an N4D node", served, true, "n4d-highmem-48",
			fmt.Sprintf(`%s's pod's node %q has machine type "n4d-highmem-48": a timing run measures only on C4D`, name, name+"-node")},
		{"the Job never admitted", served, false, "c4d-highmem-32", name},
		{"production serves another version", "mirror.gcr.io/library/nats:2.15.4-alpine@sha256:" + strings.Repeat("fa", 32), false, "c4d-highmem-32", "2.15.4"},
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
			refused := row.admitted && strings.HasPrefix(row.machine, "n4d-")
			want := []string{name}
			if refused {
				want = append(want, "envoy-harness-job-test-1-"+launchTestSuffix(1))
			}
			if !slices.Equal(kubectl.created, want) {
				t.Errorf("the launcher created %v, want %v: the run's Job, and its next attempt only where it refused the first's node", kubectl.created, want)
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
			if err := readJSON(ctx, store.at(prefix), attemptFolder(name)+admissionObject, "", &written); err != nil {
				t.Fatal(err)
			}
			if written.WithinBound != row.admitted || record.WithinBound != (row.admitted && !refused) || written.BoundS != 0.4 || len(written.Jobs) != 1 {
				t.Fatalf("the launcher wrote %s and ended within_bound %t, want within_bound %t for one Job", workloadRaw(written), record.WithinBound, row.admitted)
			}
			job := written.Jobs[0]
			if job.Name != name || job.Role != "driver" || job.CreatedAt == nil {
				t.Errorf("the Job is %+v, want %s's", job, name)
			}
			if row.admitted != (job.AdmittedAt != nil && job.ReadyAt != nil) {
				t.Errorf("%s's admission is %+v", job.Name, job)
			}
			if row.admitted && (!job.AdmittedAt.Equal(at) || !job.ReadyAt.Equal(at.Add(time.Second)) || job.Pod != name+"-pod" || job.Node != name+"-node" ||
				job.Zone != "us-west1-b" || job.ComputeClass != "build-nosandbox-c4d" || job.MachineType != row.machine) {
				t.Errorf("%s's times and place are %s, want node %s of class build-nosandbox-c4d and machine type %s", job.Name, workloadRaw(job), name+"-node", row.machine)
			}
			if row.admitted && (refused != (written.End == launchRefused) || refused != slices.Equal(kubectl.deleted, []string{name})) {
				t.Errorf("the launch on %s ended %s and deleted %v, want it refused, deleting %s, only on a node outside C4D", row.machine, written.End, kubectl.deleted, name)
			}
			if r := written.Refusals; refused &&
				(len(r) != 1 || r[0].Job != name || r[0].Node != name+"-node" || r[0].Reason != refusalMachineFamily || r[0].MachineFamily != "n4d" || r[0].MachineType != row.machine || !r[0].JobDeleted || r[0].LostS <= 0) {
				t.Errorf("the refusals are %s, want node %s of family n4d and type %s, the Job deleted", workloadRaw(r), name+"-node", row.machine)
			}
			if refused && (record.End != launchRefused || len(record.Refusals) != 1) {
				t.Errorf("the run whose next attempt was not admitted within the bound ended %s with refusals %s, want refused with the first attempt's", record.End, workloadRaw(record.Refusals))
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
			raw, err := store.at(prefix).ReadObject(ctx, attemptFolder(name)+admissionObject, "")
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
			if c := written.ComputeClass; c == nil || c.Name != "build-nosandbox-c4d" || len(c.Conditions) != 1 || c.Conditions[0].Type != "Health" ||
				len(c.Priorities) != 1 || c.Priorities[0].Identifier != "0" || len(c.Priorities[0].Conditions) != 1 ||
				c.Priorities[0].Conditions[0] != (LaunchCondition{Type: "ProvisioningConstrained", Status: "True", Reason: "CapacityConstrained",
					Message: "A subset (3/6) of configurations are excluded due to active capacity cooldowns across requested zones.", At: time.Date(2026, 12, 21, 6, 51, 12, 0, time.UTC)}) {
				t.Errorf("the record's compute class is %s, want build-nosandbox-c4d with its capacity cooldown", workloadRaw(c))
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

// launchTestManifest is the rendered Job of the scan arm's committed load file, a deciding run's,
// or, where deciding is false, a smoke's: the same file without its deciding mark.
func launchTestManifest(t *testing.T, deciding bool) []byte {
	t.Helper()
	opts := nativeTestOptions(t, nativeTestRunFiles[0])
	if !deciding {
		data := strings.Replace(string(opts.RunFileData), "  deciding: true\n", "", 1)
		if data == string(opts.RunFileData) {
			t.Fatalf("%s holds no deciding mark", nativeTestRunFiles[0])
		}
		opts.RunFileData = []byte(data)
	}
	manifest, err := RenderJobManifest(opts)
	if err != nil {
		t.Fatal(err)
	}
	return []byte(manifest)
}

// The launcher keeps in the admission record the run's node's disks and the other pods on it at
// the launch's end, each with its namespace, name, CPU request, controlling owner's kind and Job
// label, but for the run's own pod, and each NATS server's store as the Job declares it: under the
// work volume, an emptyDir of default medium, on the node's boot disk, or on its local SSD where
// the node keeps its ephemeral storage there. While the run's Job runs, it reads the node's pods
// again every Watch and writes each reading under the attempt's folder, in order, until the Job is
// complete: a smoke's, which keeps a build pod that came during the run.
func TestTheLauncherRecordsTheNodesPodsAndDisks(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	manifest := launchTestManifest(t, false)
	name := "envoy-harness-job-test-1-x7k2p"
	node := name + "-node"
	zones := map[string]string{"node-a": "us-west1-a", "node-b": "us-west1-b", "node-c": "us-west1-c", "node-l": "us-west1-b", node: "us-west1-b"}
	served := "mirror.gcr.io/library/nats:2.15.3-alpine@sha256:" + strings.Repeat("fa", 32)
	at := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	daemon, static, build := launchTestPod("kube-system", "fluentbit-gke-x1", "100m", "DaemonSet", ""), launchTestPod("kube-system", "kube-proxy-x1", "", "Node", ""), launchTestPod("ci-builds", "infra-build-q7", "1.5", "Job", "infra-build")
	resident := []NodePod{{Namespace: "kube-system", Name: "fluentbit-gke-x1", CPURequestM: 100, OwnerKind: "DaemonSet"}, {Namespace: "kube-system", Name: "kube-proxy-x1", OwnerKind: "Node"}}
	for _, row := range []struct {
		name     string
		localSSD bool
		disk     string
	}{
		{"a node whose ephemeral storage is its boot disk", false, storeDiskBoot},
		{"a node whose ephemeral storage is on local SSD", true, storeDiskLocalSSD},
	} {
		t.Run(row.name, func(t *testing.T) {
			kubectl := &launchTestKubectl{t: t, uids: map[string]string{}, admit: map[string]time.Time{name: at}, ready: map[string]time.Time{name: at.Add(time.Second)},
				evict: map[string]time.Time{}, podReads: map[string]int{}, nodePods: map[string][]string{node: {daemon, static}}, complete: map[string]time.Time{},
				production: &productionTestKubectl{natsImage: served, zones: zones, localSSD: map[string]bool{node: row.localSSD}}}
			store := newMemoryStore()
			var prefix string
			opts := LaunchOptions{Manifest: manifest, Kubectl: kubectl.run, Store: func(_, p string) ObjectStore { prefix = p; return store.at(p) },
				Bound: 2 * time.Second, Poll: 10 * time.Millisecond, Watch: 20 * time.Millisecond}
			record, err := LaunchJobs(ctx, opts)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := store.at(prefix).ReadObject(ctx, attemptFolder(name)+admissionObject, "")
			if err != nil {
				t.Fatal(err)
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
			job := written.Jobs[0]
			if p := job.NodePods; p == nil || p.Node != node || p.ReadAt.IsZero() || !slices.Equal(p.Pods, resident) {
				t.Errorf("the other pods on the node at the launch's end are %s, want %v and not the run's own", workloadRaw(p), resident)
			}
			if d := job.NodeDisks; d == nil || d.BootDiskType != "hyperdisk-balanced" || d.BootDiskSizeGB == nil || *d.BootDiskSizeGB != 256 ||
				d.EphemeralLocalSSD != row.localSSD || d.EphemeralStorage != "259853860Ki" {
				t.Errorf("the node's disks are %s, want a 256 GB hyperdisk-balanced boot disk, ephemeral storage on local SSD %t, of 259853860Ki", workloadRaw(d), row.localSSD)
			}
			var stores []NATSStore
			for _, server := range jobServers {
				stores = append(stores, NATSStore{Server: server, Dir: "/work/nats/" + server, MountPath: "/work", Volume: "work", Kind: "emptyDir", SizeLimit: "31Gi", Disk: row.disk})
			}
			if !slices.Equal(job.NATSStores, stores) {
				t.Errorf("the NATS stores are %s, want %s", workloadRaw(job.NATSStores), workloadRaw(stores))
			}

			go func() {
				time.Sleep(60 * time.Millisecond)
				kubectl.mu.Lock()
				kubectl.nodePods[node] = append(kubectl.nodePods[node], build)
				kubectl.mu.Unlock()
				time.Sleep(200 * time.Millisecond)
				kubectl.mu.Lock()
				defer kubectl.mu.Unlock()
				kubectl.complete[name] = time.Now()
			}()
			_, w, err := WatchNode(ctx, opts, record)
			if err != nil || w.End != watchComplete {
				t.Fatalf("the watch ended %q (%v), want complete", w.End, err)
			}
			readings, err := readNodePods(ctx, store.at(prefix), name)
			if err != nil || len(readings) != w.Readings || w.Readings < 2 {
				t.Fatalf("the launcher wrote %d readings of the node's pods during the run and %d read (%v), want at least two", w.Readings, len(readings), err)
			}
			for i, r := range readings {
				if r.Node != node || len(r.Pods) < 2 || !slices.Equal(r.Pods[:2], resident) || (i > 0 && r.ReadAt.Before(readings[i-1].ReadAt)) {
					t.Errorf("reading %d of the node's pods is %s, want %v first, read after the reading before it", i, workloadRaw(r), resident)
				}
			}
			if last := readings[len(readings)-1]; !slices.Contains(last.Pods, NodePod{Namespace: "ci-builds", Name: "infra-build-q7", CPURequestM: 1500, OwnerKind: "Job", JobName: "infra-build"}) {
				t.Errorf("the last reading of the node's pods %s holds no build pod that came during the run", workloadRaw(last))
			}
			if calls := kubectl.calls; calls[len(calls)-1] != "job" {
				t.Errorf("the launcher's last call is %s, want the read of its complete Job", calls[len(calls)-1])
			}
		})
	}
}

// The launcher reads the node as soon as the scheduler places the run's pod on it, before the
// pod's containers start: a node of another family than C4D it refuses there, on every run, a
// smoke's too, before the pod is Ready and long before the bound, deletes the Job, records the
// node's machine family and type, when it refused it and the seconds lost from that attempt's
// submission, and submits the run's next attempt, which is Ready on a C4D node; it watches the
// next attempt's node alone, never the refused one. A C4D node it takes, and the launch goes on
// until the pod is Ready.
func TestTheLauncherRefusesANodeOutsideC4DOnceThePodIsPlaced(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	name, next := "envoy-harness-job-test-1-x7k2p", "envoy-harness-job-test-1-"+launchTestSuffix(1)
	node := name + "-node"
	zones := map[string]string{"node-a": "us-west1-a", "node-b": "us-west1-b", "node-c": "us-west1-c", "node-l": "us-west1-b", node: "us-west1-b", next + "-node": "us-west1-a"}
	served := "mirror.gcr.io/library/nats:2.15.3-alpine@sha256:" + strings.Repeat("fa", 32)
	at := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	const bound = 5 * time.Second
	for _, row := range []struct {
		name     string
		deciding bool
		machine  string
		refused  bool
	}{
		{"a smoke's pod placed on an N4D node", false, "n4d-highmem-48", true},
		{"a deciding run's pod placed on a C4D node", true, "c4d-highmem-32", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			kubectl := &launchTestKubectl{t: t, uids: map[string]string{}, admit: map[string]time.Time{name: at}, place: map[string]time.Time{name: at.Add(time.Second)},
				ready: map[string]time.Time{}, evict: map[string]time.Time{}, podReads: map[string]int{}, complete: map[string]time.Time{},
				production: &productionTestKubectl{natsImage: served, zones: zones, machines: map[string]string{node: row.machine}}}
			kubectl.onCreate = func(created string, n int) {
				if n == 1 {
					kubectl.admit[created], kubectl.ready[created] = at.Add(30*time.Second), at.Add(40*time.Second)
				}
			}
			if !row.refused {
				go func() {
					time.Sleep(200 * time.Millisecond)
					kubectl.mu.Lock()
					defer kubectl.mu.Unlock()
					kubectl.ready[name] = at.Add(time.Minute)
				}()
			}
			store := newMemoryStore()
			opts := LaunchOptions{Manifest: launchTestManifest(t, row.deciding), Kubectl: kubectl.run, Store: func(_, p string) ObjectStore { return store.at(p) },
				Bound: bound, Poll: 10 * time.Millisecond, Watch: 10 * time.Millisecond}
			record, err := LaunchJobs(ctx, opts)
			if err != nil {
				t.Fatalf("the launch fails: %v", err)
			}
			job := record.Jobs[0]
			if !row.refused {
				if record.End != launchReady || len(record.Refusals) != 0 || len(kubectl.deleted) != 0 || job.Name != name || job.ReadyAt == nil {
					t.Errorf("the launch on a C4D node ended %s with refusals %s and deleted %v, want it Ready, refusing nothing", record.End, workloadRaw(record.Refusals), kubectl.deleted)
				}
				return
			}
			if record.End != launchReady || job.Name != next || job.ReadyAt == nil || !slices.Equal(kubectl.created, []string{name, next}) || !slices.Equal(kubectl.deleted, []string{name}) {
				t.Errorf("the launch ended %s on %s, Ready at %v, having created %v and deleted %v; want the next attempt %s Ready, the first deleted", record.End, job.Name, job.ReadyAt, kubectl.created, kubectl.deleted, next)
			}
			cluster := store.at(ClusterPrefix("folder", "job-test-1"))
			raw, err := cluster.ReadObject(ctx, attemptFolder(name)+admissionObject, "")
			if err != nil {
				t.Fatal(err)
			}
			doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
			if err != nil {
				t.Fatal(err)
			}
			if err := resultsSchema(t, "#/$defs/native_jobs/properties/admission").Validate(doc); err != nil {
				t.Errorf("the admission record %s violates the schema: %v", raw, err)
			}
			var first AdmissionRecord
			if err := json.Unmarshal(raw, &first); err != nil || len(first.Jobs) != 1 {
				t.Fatalf("the first attempt's admission record %s (%v) holds no one Job", raw, err)
			}
			if a := first.Jobs[0]; first.End != launchRefused || a.Name != name || a.ReadyAt != nil || a.Node != node || a.MachineType != row.machine {
				t.Errorf("the first attempt ended %s, its pod Ready at %v on %s of %s; want it refused before the pod was Ready", first.End, a.ReadyAt, a.Node, a.MachineType)
			}
			if len(record.Refusals) != 1 || string(workloadRaw(first.Refusals)) != string(workloadRaw(record.Refusals)) {
				t.Fatalf("the run's refusals are %s and the first attempt's %s, want its one refusal in both", workloadRaw(record.Refusals), workloadRaw(first.Refusals))
			}
			r, submitted := record.Refusals[0], first.Jobs[0].SubmittedAt
			if r.Job != name || r.Node != node || r.Reason != refusalMachineFamily || r.MachineFamily != "n4d" || r.MachineType != row.machine || len(r.CoTenants) != 0 || !r.JobDeleted ||
				r.RefusedAt.Before(submitted) || math.Abs(r.LostS-r.RefusedAt.Sub(submitted).Seconds()) > 1e-6 || r.LostS >= bound.Seconds() {
				t.Errorf("the refusal is %s, want %s's node %s of family n4d and type %s refused within the bound of its submission at %s, the Job deleted", workloadRaw(r), name, node, row.machine, submitted)
			}
			kubectl.mu.Lock()
			kubectl.complete[next] = time.Now()
			kubectl.mu.Unlock()
			if _, w, err := WatchNode(ctx, opts, record); w.End != watchComplete || err != nil {
				t.Errorf("the watch of the next attempt ended %q (%v), want complete", w.End, err)
			}
			if refused := cluster.at(attemptFolder(name)).names(); !slices.Equal(refused, []string{admissionObject}) {
				t.Errorf("the refused attempt's folder holds %v, want its admission record alone: the launcher watched the refused node", refused)
			}
			if _, err := cluster.ReadObject(ctx, attemptFolder(next)+nodeWatchObject, ""); err != nil {
				t.Errorf("the next attempt's folder holds no end of its watch: %v", err)
			}
		})
	}
}

// launchTestRefusals checks the refusals of the run's attempts created, each but the last created
// refused for coTenant on its own node, its Job deleted, and its admission record, in its own
// folder of cluster, refused before its pod was Ready with the run's refusals up to its own; and
// the last attempt's admission record, which is the run's record.
func launchTestRefusals(t *testing.T, ctx context.Context, cluster memoryStore, record AdmissionRecord, created []string, coTenant NodePod) {
	t.Helper()
	for i, name := range created {
		raw, err := cluster.ReadObject(ctx, attemptFolder(name)+admissionObject, "")
		if err != nil {
			t.Fatalf("attempt %s wrote no admission record: %v", name, err)
		}
		doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		if err := resultsSchema(t, "#/$defs/native_jobs/properties/admission").Validate(doc); err != nil {
			t.Errorf("attempt %s's admission record %s violates the schema: %v", name, raw, err)
		}
		if i == len(created)-1 {
			if string(raw) != string(workloadRaw(record)) {
				t.Errorf("the last attempt's admission record is %s, want the run's %s", raw, workloadRaw(record))
			}
			continue
		}
		var attempt AdmissionRecord
		if err := json.Unmarshal(raw, &attempt); err != nil || len(attempt.Jobs) != 1 || i >= len(record.Refusals) {
			t.Fatalf("attempt %s's admission record %s (%v) holds no one Job, or the run's refusals %s hold none of it", name, raw, err, workloadRaw(record.Refusals))
		}
		if a := attempt.Jobs[0]; attempt.End != launchRefused || a.Name != name || a.ReadyAt != nil || string(workloadRaw(attempt.Refusals)) != string(workloadRaw(record.Refusals[:i+1])) {
			t.Errorf("attempt %s ended %s, its pod Ready at %v, with refusals %s; want it refused before its pod was Ready, with the run's first %d", name, attempt.End, a.ReadyAt, workloadRaw(attempt.Refusals), i+1)
		}
		r, submitted := record.Refusals[i], attempt.Jobs[0].SubmittedAt
		if r.Job != name || r.Node != name+"-node" || r.Reason != refusalCoTenant || !slices.Equal(r.CoTenants, []NodePod{coTenant}) || r.MachineType != "c4d-highmem-32" || !r.JobDeleted ||
			r.RefusedAt.Before(submitted) || math.Abs(r.LostS-r.RefusedAt.Sub(submitted).Seconds()) > 1e-6 {
			t.Errorf("refusal %d is %s, want %s's node %s refused for the build pod %+v, %s after its submission at %s, the Job deleted", i, workloadRaw(r), name, name+"-node", coTenant, r.RefusedAt.Sub(submitted), submitted)
		}
	}
}

// A deciding run's attempt whose pod the scheduler places beside another build pod, a Job's pod of
// any namespace, the launcher refuses as soon as the pod is placed, before it is Ready: it deletes
// the Job, records the refusal with the node, the build pod and its Job and the time lost from the
// attempt's submission, and submits the run's next attempt, so that a run placed twice beside a
// build pod and then on a node of its own is Ready on its third attempt with two refusals, each
// attempt's admission record, in its own folder, holding the run's refusals up to it. A smoke's
// pod beside another build pod is not refused: only a deciding run's node holds no other.
func TestTheLauncherRefusesADecidingRunsPlacementBesideAnotherBuildPodAndRelaunches(t *testing.T) {
	t.Parallel()
	served := "mirror.gcr.io/library/nats:2.15.3-alpine@sha256:" + strings.Repeat("fa", 32)
	at := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	daemon, build := launchTestPod("kube-system", "fluentbit-gke-x1", "100m", "DaemonSet", ""), launchTestPod("ci-builds", "infra-build-q7", "1.5", "Job", "infra-build")
	coTenant := NodePod{Namespace: "ci-builds", Name: "infra-build-q7", CPURequestM: 1500, OwnerKind: "Job", JobName: "infra-build"}
	for _, row := range []struct {
		name     string
		deciding bool
		shared   int
		refused  int
	}{
		{"a deciding run placed twice beside another build pod", true, 2, 2},
		{"a smoke placed beside another build pod", false, 1, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			kubectl := &launchTestKubectl{t: t, uids: map[string]string{}, admit: map[string]time.Time{}, place: map[string]time.Time{}, ready: map[string]time.Time{},
				evict: map[string]time.Time{}, podReads: map[string]int{}, nodePods: map[string][]string{},
				production: &productionTestKubectl{natsImage: served, zones: map[string]string{"node-a": "us-west1-a", "node-b": "us-west1-b", "node-c": "us-west1-c", "node-l": "us-west1-b"}}}
			kubectl.onCreate = func(name string, n int) {
				node := name + "-node"
				kubectl.production.zones[node], kubectl.admit[name], kubectl.nodePods[node] = "us-west1-b", at, []string{daemon}
				if n < row.shared {
					kubectl.nodePods[node] = append(kubectl.nodePods[node], build)
				}
				if n < row.refused {
					kubectl.place[name] = at.Add(time.Second)
				} else {
					kubectl.ready[name] = at.Add(time.Minute)
				}
			}
			store := newMemoryStore()
			var prefix string
			record, err := LaunchJobs(ctx, LaunchOptions{Manifest: launchTestManifest(t, row.deciding), Kubectl: kubectl.run,
				Store: func(_, p string) ObjectStore { prefix = p; return store.at(p) }, Bound: 2 * time.Second, Poll: 10 * time.Millisecond})
			if err != nil {
				t.Fatalf("the launch fails: %v", err)
			}
			kubectl.mu.Lock()
			created, deleted := slices.Clone(kubectl.created), slices.Clone(kubectl.deleted)
			kubectl.mu.Unlock()
			if len(created) != row.refused+1 || !slices.Equal(deleted, created[:row.refused]) {
				t.Fatalf("the launcher created %v and deleted %v, want %d attempts, each but the last deleted", created, deleted, row.refused+1)
			}
			last := created[row.refused]
			if record.End != launchReady || !record.WithinBound || len(record.Jobs) != 1 || record.Jobs[0].Name != last || record.Jobs[0].ReadyAt == nil || len(record.Refusals) != row.refused {
				t.Fatalf("the launch ended %s with %d refusals, Jobs %s; want %s Ready within the bound, after %d refusals", record.End, len(record.Refusals), workloadRaw(record.Jobs), last, row.refused)
			}
			if p := record.Jobs[0].NodePods; row.shared > row.refused && (p == nil || !slices.Contains(p.Pods, coTenant)) {
				t.Errorf("the smoke's reading of its node at the launch's end is %s, want the build pod beside it", workloadRaw(p))
			}
			launchTestRefusals(t, ctx, store.at(prefix), record, created, coTenant)
		})
	}
}

// A deciding run's node that takes another build pod while the run's pod runs, as a reading of the
// launcher's watch shows, the launcher refuses there: it deletes the Job, ends that attempt's
// watch refused, keeping the refusal with the node, the build pod and its Job and the time lost
// from that attempt's submission, and submits the run's next attempt within the run's bound, whose
// node it watches until its Job completes. Each attempt's folder keeps its own readings and the end
// of its own watch, and the next attempt's admission record holds the refusal. The first attempt's
// Job would complete long after the build pod came, so a launcher that kept it would end its watch
// complete.
func TestTheLauncherRefusesADecidingRunsNodeThatTakesAnotherBuildPodDuringTheRunAndRelaunches(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	served := "mirror.gcr.io/library/nats:2.15.3-alpine@sha256:" + strings.Repeat("fa", 32)
	at := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	daemon, build := launchTestPod("kube-system", "fluentbit-gke-x1", "100m", "DaemonSet", ""), launchTestPod("ci-builds", "infra-build-q7", "1.5", "Job", "infra-build")
	coTenant := NodePod{Namespace: "ci-builds", Name: "infra-build-q7", CPURequestM: 1500, OwnerKind: "Job", JobName: "infra-build"}
	kubectl := &launchTestKubectl{t: t, uids: map[string]string{}, admit: map[string]time.Time{}, ready: map[string]time.Time{}, evict: map[string]time.Time{},
		podReads: map[string]int{}, nodePods: map[string][]string{}, complete: map[string]time.Time{},
		production: &productionTestKubectl{natsImage: served, zones: map[string]string{"node-a": "us-west1-a", "node-b": "us-west1-b", "node-c": "us-west1-c", "node-l": "us-west1-b"}}}
	kubectl.onCreate = func(name string, n int) {
		node := name + "-node"
		kubectl.production.zones[node], kubectl.admit[name], kubectl.ready[name], kubectl.nodePods[node] = "us-west1-b", at, at.Add(time.Minute), []string{daemon}
		kubectl.complete[name] = time.Now().Add([]time.Duration{3 * time.Second, 300 * time.Millisecond}[min(n, 1)])
	}
	store := newMemoryStore()
	var prefix string
	opts := LaunchOptions{Manifest: launchTestManifest(t, true), Kubectl: kubectl.run, Store: func(_, p string) ObjectStore { prefix = p; return store.at(p) },
		Bound: 10 * time.Second, Poll: 10 * time.Millisecond, Watch: 20 * time.Millisecond}
	record, err := LaunchJobs(ctx, opts)
	if err != nil || record.End != launchReady || len(record.Jobs) != 1 {
		t.Fatalf("the launch ended %s with Jobs %s (%v), want one Ready", record.End, workloadRaw(record.Jobs), err)
	}
	first := record.Jobs[0]
	kubectl.mu.Lock()
	kubectl.nodePods[first.Node] = append(kubectl.nodePods[first.Node], build)
	kubectl.mu.Unlock()
	final, w, err := WatchNode(ctx, opts, record)
	if err != nil || w.End != watchComplete {
		t.Fatalf("the watch ended %q (%v), want the next attempt's complete", w.End, err)
	}
	kubectl.mu.Lock()
	created, deleted := slices.Clone(kubectl.created), slices.Clone(kubectl.deleted)
	kubectl.mu.Unlock()
	if len(created) != 2 || created[0] != first.Name || !slices.Equal(deleted, []string{first.Name}) {
		t.Fatalf("the launcher created %v and deleted %v, want %s deleted and one more attempt", created, deleted, first.Name)
	}
	if final.End != launchReady || len(final.Jobs) != 1 || final.Jobs[0].Name != created[1] || len(final.Refusals) != 1 {
		t.Fatalf("the run ended %s with Jobs %s and refusals %s, want %s Ready after one refusal", final.End, workloadRaw(final.Jobs), workloadRaw(final.Refusals), created[1])
	}
	r := final.Refusals[0]
	if r.Job != first.Name || r.Node != first.Node || r.Reason != refusalCoTenant || !slices.Equal(r.CoTenants, []NodePod{coTenant}) || !r.JobDeleted ||
		r.RefusedAt.Before(first.SubmittedAt) || math.Abs(r.LostS-r.RefusedAt.Sub(first.SubmittedAt).Seconds()) > 1e-6 {
		t.Errorf("the refusal is %s, want %s's node %s refused for the build pod %+v, the time lost counted from its submission at %s, the Job deleted", workloadRaw(r), first.Name, first.Node, coTenant, first.SubmittedAt)
	}
	cluster := store.at(prefix)
	for _, attempt := range []struct {
		job, end string
		refusal  *NodeRefusal
		shared   bool
	}{{first.Name, watchRefused, &r, true}, {created[1], watchComplete, nil, false}} {
		raw, err := cluster.ReadObject(ctx, attemptFolder(attempt.job)+nodeWatchObject, "")
		if err != nil {
			t.Fatalf("attempt %s wrote no end of its watch: %v", attempt.job, err)
		}
		doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		if err := resultsSchema(t, "#/$defs/node_watch").Validate(doc); err != nil {
			t.Errorf("attempt %s's end of its watch %s violates the schema: %v", attempt.job, raw, err)
		}
		var ended NodeWatch
		if err := json.Unmarshal(raw, &ended); err != nil || ended.End != attempt.end || string(workloadRaw(ended.Refusal)) != string(workloadRaw(attempt.refusal)) {
			t.Errorf("attempt %s's watch ended %s (%v), want %s with refusal %s", attempt.job, raw, err, attempt.end, workloadRaw(attempt.refusal))
		}
		readings, err := readNodePods(ctx, cluster, attempt.job)
		if err != nil || len(readings) == 0 {
			t.Fatalf("attempt %s's folder holds readings %s (%v), want its own", attempt.job, workloadRaw(readings), err)
		}
		if held := slices.Contains(readings[len(readings)-1].Pods, coTenant); held != attempt.shared {
			t.Errorf("attempt %s's last reading %s holds the build pod %t, want %t", attempt.job, workloadRaw(readings[len(readings)-1]), held, attempt.shared)
		}
	}
	if raw, err := cluster.ReadObject(ctx, attemptFolder(created[1])+admissionObject, ""); err != nil || string(raw) != string(workloadRaw(final)) {
		t.Errorf("the next attempt's admission record is %s (%v), want the run's %s", raw, err, workloadRaw(final))
	}
}

// Once the run's bound has passed, the launcher submits no further attempt: a deciding run whose
// every attempt the scheduler places beside another build pod ends refused, failing, with every
// refusal in the list, each of a Job it deleted, and a next attempt submitted after each refusal
// within the bound and after no other; the last attempt's admission record holds every refusal.
func TestTheLaunchEndsRefusedWithEveryRefusalOnceTheRunsBoundRunsOut(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	served := "mirror.gcr.io/library/nats:2.15.3-alpine@sha256:" + strings.Repeat("fa", 32)
	at := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	daemon, build := launchTestPod("kube-system", "fluentbit-gke-x1", "100m", "DaemonSet", ""), launchTestPod("ci-builds", "infra-build-q7", "1.5", "Job", "infra-build")
	coTenant := NodePod{Namespace: "ci-builds", Name: "infra-build-q7", CPURequestM: 1500, OwnerKind: "Job", JobName: "infra-build"}
	kubectl := &launchTestKubectl{t: t, uids: map[string]string{}, admit: map[string]time.Time{}, place: map[string]time.Time{}, ready: map[string]time.Time{},
		evict: map[string]time.Time{}, podReads: map[string]int{}, nodePods: map[string][]string{},
		production: &productionTestKubectl{natsImage: served, zones: map[string]string{"node-a": "us-west1-a", "node-b": "us-west1-b", "node-c": "us-west1-c", "node-l": "us-west1-b"}}}
	kubectl.onCreate = func(name string, _ int) {
		node := name + "-node"
		kubectl.production.zones[node], kubectl.admit[name], kubectl.place[name], kubectl.nodePods[node] = "us-west1-b", at, at.Add(time.Second), []string{daemon, build}
	}
	store := newMemoryStore()
	var prefix string
	const bound = 150 * time.Millisecond
	record, err := LaunchJobs(ctx, LaunchOptions{Manifest: launchTestManifest(t, true), Kubectl: kubectl.run,
		Store: func(_, p string) ObjectStore { prefix = p; return store.at(p) }, Bound: bound, Poll: 20 * time.Millisecond})
	kubectl.mu.Lock()
	created, deleted := slices.Clone(kubectl.created), slices.Clone(kubectl.deleted)
	kubectl.mu.Unlock()
	if err == nil || !strings.Contains(err.Error(), "ends refused") || !strings.Contains(err.Error(), created[0]) {
		t.Errorf("the launch answers %v, want a failure saying the run ends refused, naming each refused Job", err)
	}
	if record.End != launchRefused || record.WithinBound || len(deleted) < 2 || len(record.Refusals) != len(deleted) {
		t.Fatalf("the launch ended %s, within its bound %t, with %d refusals of the %d Jobs it deleted, want refused with a refusal of each of two or more", record.End, record.WithinBound, len(record.Refusals), len(deleted))
	}
	deadline, relaunched := record.SubmittedAt.Add(bound), 0
	for i, r := range record.Refusals {
		if r.Job != deleted[i] || deleted[i] != created[i] {
			t.Errorf("refusal %d is of %s, want of %s, the Job deleted and created %d", i, r.Job, deleted[i], i)
		}
		if r.RefusedAt.Before(deadline) {
			relaunched++
		}
	}
	if len(created) != 1+relaunched {
		t.Errorf("the launcher created %d Jobs, refusing %d within the bound at %s: want one more attempt after each refusal within the bound, and none after one past it", len(created), relaunched, deadline)
	}
	launchTestRefusals(t, ctx, store.at(prefix), record, created, coTenant)
}

// launchTestClock is a clock whose waits pass at once, moving it on by their length, but for the
// first wait that would move it past stop: that one never passes and cancels cancel, so that a
// watch still waiting there ends with its context.
type launchTestClock struct {
	mu     sync.Mutex
	now    time.Time
	stop   time.Time
	cancel context.CancelFunc
}

func (c *launchTestClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *launchTestClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	ch := make(chan time.Time, 1)
	if c.now.Add(d).After(c.stop) {
		c.cancel()
		return ch
	}
	c.now = c.now.Add(d)
	ch <- c.now
	return ch
}

// The launcher's watch of the run's node reads the Job every Poll and the node's pods every Watch,
// on its clock, and ends at the first read of the Job that answers complete, which leaves it no
// error, failed, or not found, which it records as deleted, with the time and the last state it
// read of the Job, and fails, so that a Job deleted before a read saw it complete never reads as
// complete. It writes that end under the run's cluster folder. A watch still waiting two Polls
// after the read that should have ended it is cut off there, and so fails the test.
func TestTheWatchEndsAtTheFirstReadOfTheJobsEnd(t *testing.T) {
	t.Parallel()
	manifest, err := RenderJobManifest(nativeTestOptions(t, nativeTestRunFiles[0]))
	if err != nil {
		t.Fatal(err)
	}
	_, _, folder, run, _, err := launchManifest([]byte(manifest))
	if err != nil {
		t.Fatal(err)
	}
	const poll, watch = 15 * time.Second, time.Minute
	name, admitted := "envoy-harness-job-test-1-x7k2p", time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	end := admitted.Add(4*time.Minute + poll)
	deleted := fmt.Sprintf("the Job %s read not found at 2026-12-21T09:04:15Z, last read active at 2026-12-21T09:04:00Z: a Job deleted before it read complete is no complete run", name)
	for _, row := range []struct {
		name                 string
		complete, fail, gone time.Duration
		end                  string
		last                 JobState
		failure              string
	}{
		{"a Job that completes and is deleted a minute later", 4*time.Minute + 5*time.Second, 0, 5*time.Minute + 5*time.Second,
			watchComplete, JobState{State: watchComplete, Reason: "CompletionsReached", ReadAt: end}, ""},
		{"a Job deleted while it runs", 0, 0, 4*time.Minute + 5*time.Second,
			watchDeleted, JobState{State: jobActive, ReadAt: end.Add(-poll)}, deleted},
		{"a Job that completes and is deleted between two reads", 4*time.Minute + 3*time.Second, 0, 4*time.Minute + 10*time.Second,
			watchDeleted, JobState{State: jobActive, ReadAt: end.Add(-poll)}, deleted},
		{"a Job that fails", 0, 4*time.Minute + 5*time.Second, 5*time.Minute + 5*time.Second,
			watchFailed, JobState{State: watchFailed, Reason: "DeadlineExceeded", ReadAt: end}, fmt.Sprintf("the Job %s read failed (DeadlineExceeded) at 2026-12-21T09:04:15Z", name)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			clock := &launchTestClock{now: admitted.Add(time.Minute), stop: end.Add(2 * poll), cancel: cancel}
			at := func(d time.Duration) map[string]time.Time {
				if d == 0 {
					return nil
				}
				return map[string]time.Time{name: admitted.Add(d)}
			}
			kubectl := &launchTestKubectl{t: t, nodePods: map[string][]string{name + "-node": {launchTestPod("kube-system", "fluentbit-gke-x1", "100m", "DaemonSet", "")}},
				complete: at(row.complete), fail: at(row.fail), gone: at(row.gone), clock: clock}
			store := newMemoryStore()
			opts := LaunchOptions{Manifest: []byte(manifest), Kubectl: kubectl.run, Store: func(_, p string) ObjectStore { return store.at(p) },
				Poll: poll, Watch: watch, clock: clock}
			record := AdmissionRecord{SubmittedAt: admitted.Add(-time.Minute), BoundS: 1800, ReadAt: admitted.Add(time.Minute), WithinBound: true, End: launchReady,
				Jobs: []JobAdmission{{Name: name, Role: "driver", AdmittedAt: new(admitted), ReadyAt: new(admitted.Add(30 * time.Second)), Pod: name + "-pod", Node: name + "-node"}}}
			_, w, err := WatchNode(ctx, opts, record)
			if w.End != row.end || !w.EndedAt.Equal(end) {
				t.Fatalf("the watch ended %q at %s (%v), want %s at %s, the first read of the Job after its end", w.End, w.EndedAt.Format(time.RFC3339), err, row.end, end.Format(time.RFC3339))
			}
			if row.failure == "" && err != nil || row.failure != "" && (err == nil || !strings.Contains(err.Error(), row.failure)) {
				t.Errorf("the watch answers %v, want %q", err, cmp.Or(row.failure, "no error"))
			}
			if s := w.JobState; s == nil || *s != row.last || w.Readings != 3 || w.FailedReads != 0 {
				t.Errorf("the watch read the Job last as %s, with %d readings of the node's pods and %d failed reads; want %s, 3 readings and none failed", workloadRaw(s), w.Readings, w.FailedReads, workloadRaw(row.last))
			}
			cluster := store.at(ClusterPrefix(folder, run))
			if readings, err := readNodePods(ctx, cluster, name); err != nil || len(readings) != w.Readings {
				t.Errorf("the attempt's folder holds %d readings of the node's pods (%v), want the watch's %d", len(readings), err, w.Readings)
			}
			raw, err := cluster.ReadObject(ctx, attemptFolder(name)+nodeWatchObject, "")
			if err != nil {
				t.Fatal(err)
			}
			if string(raw) != string(workloadRaw(w)) {
				t.Errorf("the attempt's folder's end of the watch is %s, want %s", raw, workloadRaw(w))
			}
			doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
			if err != nil {
				t.Fatal(err)
			}
			if err := resultsSchema(t, "#/$defs/node_watch").Validate(doc); err != nil {
				t.Errorf("the end of the watch %s violates the schema: %v", raw, err)
			}
		})
	}
}
