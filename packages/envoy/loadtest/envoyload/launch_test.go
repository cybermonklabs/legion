package envoyload

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
	"gopkg.in/yaml.v3"
)

// launchTestKubectl stands in for kubectl on the manager and the worker: it creates each Job it is
// given, with a uid, and answers each Job's Workload and pods with the admission and Ready times
// admitted and ready hold for its name, read under mu, none where a time is zero, each pod on the
// node <Job>-node. As the issue pod's kubectl does, it refuses a read of the pods of a Job not yet
// admitted, so not yet placed, and it fails the first read of each admitted Job's pods, as one
// before the worker is named. Production's reads and every node's zone it answers as production
// does; calls is the kind of each call in order.
type launchTestKubectl struct {
	t          *testing.T
	mu         sync.Mutex
	created    []string
	uids       map[string]string
	admit      map[string]time.Time
	ready      map[string]time.Time
	podReads   map[string]int
	production *productionTestKubectl
	calls      []string
}

func (k *launchTestKubectl) run(ctx context.Context, stdin []byte, args ...string) ([]byte, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if len(args) > 1 && ((args[0] == "-n" && args[1] == "envoy") || (args[0] == "get" && args[1] == "node")) {
		k.calls = append(k.calls, "production")
		return k.production.run(ctx, stdin, args...)
	}
	condition := func(kind string, at time.Time, name string) string {
		if at.IsZero() {
			return `{"items":[]}`
		}
		return fmt.Sprintf(`{"items":[{"metadata":{"name":%q},"spec":{"nodeName":%q},"status":{"conditions":[{"type":%q,"status":"True","lastTransitionTime":%q}]}}]}`,
			name, strings.TrimSuffix(name, "-pod")+"-node", kind, at.Format(time.RFC3339))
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
		for name, uid := range k.uids {
			if args[5] == "kueue.x-k8s.io/job-uid="+uid {
				return []byte(condition("Admitted", k.admit[name], "workload-"+name)), nil
			}
		}
		return []byte(`{"items":[]}`), nil
	case len(args) == 8 && args[3] == "pods":
		name := strings.TrimPrefix(args[5], "batch.kubernetes.io/job-name=")
		if k.admit[name].IsZero() {
			k.t.Errorf("the launcher read the pods of %s, which is not admitted", name)
			return nil, fmt.Errorf("the manager has not placed job/%s yet", name)
		}
		if k.podReads[name]++; k.podReads[name] == 1 {
			return nil, fmt.Errorf("the manager has not placed job/%s yet", name)
		}
		return []byte(condition("Ready", k.ready[name], name+"-pod")), nil
	}
	k.t.Errorf("kubectl %v", args)
	return nil, fmt.Errorf("kubectl %v: not a call the launcher makes", args)
}

// The launcher reads production's spread and NATS version first, and writes them under the run's
// cluster folder before it submits anything; where production serves another version than the
// run's, or its servers or listeners stand in other zones than the rendered Jobs, it refuses and
// submits nothing. It then submits the four Jobs together, reads each Job's admission and its pod's
// Ready time, node and zone until every one is Ready, and writes them under the run's cluster
// folder, where the driver reads them into the record. Where a Job is not admitted within the
// bound, it still writes what it read, says the run was not within the bound, and fails naming
// that Job.
func TestTheLauncherSubmitsTheFourJobsAndRecordsTheirAdmission(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	manifest, err := RenderJobManifest(nativeTestOptions(t, nativeTestRunFiles[0]))
	if err != nil {
		t.Fatal(err)
	}
	driver := "envoy-harness-job-test-1-x7k2p"
	names := []string{driver}
	for _, server := range jobServers {
		names = append(names, nativeNATSJobPrefix("job-test-1", server)+"x7k2p")
	}
	rigZones := []string{"us-west1-b", "us-west1-c", "us-west1-b", "us-west1-a"}
	zones := map[string]string{"node-a": "us-west1-a", "node-b": "us-west1-b", "node-c": "us-west1-c", "node-l": "us-west1-b"}
	for i, name := range names {
		zones[name+"-node"] = rigZones[i]
	}
	served := "mirror.gcr.io/library/nats:2.15.3-alpine@sha256:" + strings.Repeat("fa", 32)
	at := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	for _, row := range []struct {
		name      string
		image     string
		admitted  []string
		within    bool
		wantError string
	}{
		{"every Job admitted and Ready", served, names, true, ""},
		{"nats-2 never admitted", served, names[:3], false, names[3]},
		{"production serves another version", "mirror.gcr.io/library/nats:2.15.4-alpine@sha256:" + strings.Repeat("fa", 32), nil, false, "2.15.4"},
	} {
		t.Run(row.name, func(t *testing.T) {
			kubectl := &launchTestKubectl{t: t, uids: map[string]string{}, admit: map[string]time.Time{}, ready: map[string]time.Time{}, podReads: map[string]int{},
				production: &productionTestKubectl{natsImage: row.image, zones: zones}}
			go func() {
				time.Sleep(50 * time.Millisecond)
				kubectl.mu.Lock()
				defer kubectl.mu.Unlock()
				for i, name := range row.admitted {
					kubectl.admit[name], kubectl.ready[name] = at.Add(time.Duration(i)*time.Second), at.Add(time.Duration(10+i)*time.Second)
				}
			}()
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
			if row.admitted == nil {
				if len(kubectl.created) != 0 || len(store.names()) != 0 {
					t.Errorf("a refused launch created %v and wrote %v", kubectl.created, store.names())
				}
				return
			}
			if !slices.Equal(kubectl.created, names) {
				t.Errorf("the launcher created %v, want the driver's Job and each NATS Job, %v", kubectl.created, names)
			}
			if p, c := slices.Index(kubectl.calls, "production"), slices.Index(kubectl.calls, "create"); p < 0 || c < 0 || p > c {
				t.Errorf("the launcher's calls are %v, want production read before the first create", kubectl.calls)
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
			if written.WithinBound != row.within || record.WithinBound != row.within || written.BoundS != 0.4 || len(written.Jobs) != 4 {
				t.Fatalf("the launcher wrote %s, want within_bound %t for four Jobs", workloadRaw(written), row.within)
			}
			for i, job := range written.Jobs {
				if want := append([]string{"driver"}, jobServers...)[i]; job.Name != names[i] || job.Role != want || job.CreatedAt == nil {
					t.Errorf("Job %d is %+v, want %s's of role %s", i, job, names[i], want)
				}
				admittedNow := slices.Contains(row.admitted, job.Name)
				if admittedNow != (job.AdmittedAt != nil && job.ReadyAt != nil) {
					t.Errorf("%s's admission is %+v", job.Name, job)
				}
				if admittedNow && (!job.AdmittedAt.Equal(at.Add(time.Duration(i)*time.Second)) || !job.ReadyAt.Equal(at.Add(time.Duration(10+i)*time.Second)) ||
					job.Pod != job.Name+"-pod" || job.Node != job.Name+"-node" || job.Zone != rigZones[i]) {
					t.Errorf("%s's times and place are %+v, want node %s in %s", job.Name, job, job.Name+"-node", rigZones[i])
				}
			}
			raw, err := json.Marshal(written)
			if err != nil || !strings.Contains(string(raw), `"admitted_at"`) {
				t.Errorf("the admission record encodes as %s (%v)", raw, err)
			}
		})
	}
	if _, err := LaunchJobs(ctx, LaunchOptions{Manifest: []byte("kind: Job\n")}); err == nil {
		t.Error("a manifest with no driver's Job launches")
	}
}
