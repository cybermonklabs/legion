package envoyload

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// launchPoll is how often the launcher reads the Job's Workload and pods.
const launchPoll = 5 * time.Second

// LaunchOptions are LaunchJobs's: the rendered manifest, the one Job of a native run; Kubectl,
// which runs kubectl with args and stdin and answers its standard output (the issue pod's kubectl
// routes a build namespace's Jobs and Workloads to the manager and a Job's pods to its worker);
// Store, the store of the cluster folder Prefix of Bucket; and the bound the Job's pod must be
// Ready within, from the submission, read Poll apart (launchPoll where 0).
type LaunchOptions struct {
	Manifest []byte
	Kubectl  func(ctx context.Context, stdin []byte, args ...string) ([]byte, error)
	Store    func(bucket, prefix string) ObjectStore
	Bound    time.Duration
	Poll     time.Duration
}

// launchJob is the Job of the manifest as the launcher submits and reads it: class is the compute
// class its pod template selects, "" for none; evicted is the Evicted condition of the last read
// of its Workload where Kueue had evicted it and not admitted it again, nil otherwise; pods names
// each pod a read answered, in the order first read; podErr and workloadErr are the last failed
// read of its pods and, once it is admitted, of its Workload, "" once one reads.
type launchJob struct {
	doc                 []byte
	name, uid, class    string
	admission           JobAdmission
	evicted             *LaunchCondition
	pods                []string
	podErr, workloadErr string
}

// LaunchJobs reads production's spread and the NATS version its hub serves, and refuses,
// submitting nothing, a run whose NATS version is not production's; it writes that reading under
// the run's cluster folder (productionObject), where the driver's gate reads it, and only then
// submits the run's Job. It then reads the Job's Workload on the manager and its pods on the
// worker until the pod is Ready, Kueue has evicted the Workload or the bound has passed, and then
// the node's zone, compute class, machine type and creation, the events of the Job's pods, its
// Workload and itself, and the compute class's status; it writes what it read under the cluster
// folder (admissionObject), where the driver reads it into the run's record before its end. It
// fails, naming the Job, where it was not admitted or not Ready within the bound, names the
// Workload and Kueue's reason where Kueue evicted it, names each read that failed, and names the
// node and its machine type where that is not C4D (timingMachineErr).
func LaunchJobs(ctx context.Context, o LaunchOptions) (AdmissionRecord, error) {
	job, bucket, folder, run, version, err := launchManifest(o.Manifest)
	if err != nil {
		return AdmissionRecord{}, err
	}
	poll := o.Poll
	if poll <= 0 {
		poll = launchPoll
	}
	spread, err := ReadProductionSpread(ctx, o.Kubectl)
	if err != nil {
		return AdmissionRecord{}, fmt.Errorf("envoy-job launch: %w", err)
	}
	if err := spread.versionCheck(version); err != nil {
		return AdmissionRecord{}, fmt.Errorf("envoy-job launch: the run does not run production's NATS version, and nothing was submitted: %w", err)
	}
	store := o.Store(bucket, ClusterPrefix(folder, run))
	if _, err := store.InsertOnce(ctx, productionObject, "application/json", workloadRaw(spread)); err != nil {
		return AdmissionRecord{}, fmt.Errorf("envoy-job launch: write production's reading: %w", err)
	}
	record := AdmissionRecord{SubmittedAt: time.Now().UTC(), BoundS: o.Bound.Seconds()}
	out, err := o.Kubectl(ctx, job.doc, "-n", "builds", "create", "-o", "json", "-f", "-")
	if err != nil {
		return record, fmt.Errorf("envoy-job launch: create the Job: %w", err)
	}
	var created struct {
		Metadata struct {
			Name              string    `json:"name"`
			UID               string    `json:"uid"`
			CreationTimestamp time.Time `json:"creationTimestamp"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal(out, &created); err != nil || created.Metadata.Name == "" || created.Metadata.UID == "" {
		return record, fmt.Errorf("envoy-job launch: kubectl answered the Job's create with no name and uid: %v", err)
	}
	job.name, job.uid = created.Metadata.Name, created.Metadata.UID
	job.admission = JobAdmission{Name: job.name, Role: "driver"}
	if !created.Metadata.CreationTimestamp.IsZero() {
		job.admission.CreatedAt = new(created.Metadata.CreationTimestamp.UTC())
	}
	deadline := record.SubmittedAt.Add(o.Bound)
	for {
		if err := launchRead(ctx, o.Kubectl, job); err != nil {
			return record, err
		}
		if (job.admission.AdmittedAt != nil && job.admission.ReadyAt != nil) || job.evicted != nil || !time.Now().Before(deadline) {
			break
		}
		if err := workloadSleep(ctx, min(poll, time.Until(deadline)+time.Millisecond)); err != nil {
			return record, err
		}
	}
	var errs []error
	if job.admission.Node != "" {
		node, err := readNode(ctx, o.Kubectl, job.admission.Node)
		job.admission.Zone, job.admission.ComputeClass, job.admission.MachineType = node.Labels[zoneLabel], node.Labels[computeClassLabel], node.Labels[machineTypeLabel]
		if !node.CreatedAt.IsZero() {
			job.admission.NodeCreatedAt = new(node.CreatedAt.UTC())
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("envoy-job launch: %s's node: %w", job.name, err))
		} else if err := job.admission.timingMachineErr(); err != nil {
			errs = append(errs, fmt.Errorf("envoy-job launch: %w", err))
		}
	}
	errs = append(errs, job.readEvents(ctx, o.Kubectl))
	if job.class != "" {
		class, err := readComputeClass(ctx, o.Kubectl, job.class)
		record.ComputeClass = class
		errs = append(errs, err)
	}
	a := job.admission
	record.ReadAt, record.Jobs = time.Now().UTC(), []JobAdmission{a}
	record.WithinBound = a.AdmittedAt != nil && a.ReadyAt != nil && !a.ReadyAt.After(deadline)
	switch {
	case a.AdmittedAt != nil && a.ReadyAt != nil:
		record.End = launchReady
	case job.evicted != nil:
		record.End = launchEvicted
		errs = append(errs, fmt.Errorf("envoy-job launch: Kueue evicted %s's Workload %s at %s (%s: %s)", a.Name, a.Workload.Name, job.evicted.At.Format(time.RFC3339), job.evicted.Reason, job.evicted.Message))
	default:
		record.End = launchTimedOut
	}
	if !record.WithinBound {
		errs = append(errs, fmt.Errorf("envoy-job launch: within %s of the submission %s (admitted %s, Ready %s%s%s)", o.Bound, a.Name, launchTime(a.AdmittedAt), launchTime(a.ReadyAt), job.podErr, job.workloadErr))
	}
	if _, err := store.InsertOnce(ctx, admissionObject, "application/json", workloadRaw(record)); err != nil {
		errs = append(errs, fmt.Errorf("envoy-job launch: write the admission record: %w", err))
	}
	return record, errors.Join(errs...)
}

func launchTime(t *time.Time) string {
	if t == nil {
		return "never"
	}
	return t.Format(time.RFC3339)
}

// kubeCondition is a Kubernetes condition as the API answers it.
type kubeCondition struct {
	Type               string    `json:"type"`
	Status             string    `json:"status"`
	Reason             string    `json:"reason"`
	Message            string    `json:"message"`
	LastTransitionTime time.Time `json:"lastTransitionTime"`
}

func (c kubeCondition) record() LaunchCondition {
	return LaunchCondition{Type: c.Type, Status: c.Status, Reason: c.Reason, Message: c.Message, At: c.LastTransitionTime.UTC()}
}

func launchConditions(conditions []kubeCondition) []LaunchCondition {
	out := make([]LaunchCondition, 0, len(conditions))
	for _, c := range conditions {
		out = append(out, c.record())
	}
	return out
}

// launchRead reads job's Workload, keeping each state of its conditions and its last requeue
// state and evictions, and its admission, once it is set; and, once it is admitted and while it is
// neither Ready nor evicted, its pods: their first Ready time, and the node of the Ready pod or,
// where none is Ready, of a pod the scheduler placed. A Job is on a worker only once admitted, and
// the issue pod's kubectl reads its pods there; a pod read that fails, and a read of an admitted
// Job's Workload that fails, is tried again at the next poll, and the Job's line names its last
// error where the bound passes with no Ready pod.
func launchRead(ctx context.Context, kubectl func(context.Context, []byte, ...string) ([]byte, error), job *launchJob) error {
	var list struct {
		Items []struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Spec struct {
				NodeName string `json:"nodeName"`
			} `json:"spec"`
			Status struct {
				Conditions   []kubeCondition `json:"conditions"`
				ClusterName  string          `json:"clusterName"`
				RequeueState *struct {
					Count     int        `json:"count"`
					RequeueAt *time.Time `json:"requeueAt"`
				} `json:"requeueState"`
				SchedulingStats struct {
					Evictions []struct {
						Reason          string `json:"reason"`
						UnderlyingCause string `json:"underlyingCause"`
						Count           int    `json:"count"`
					} `json:"evictions"`
				} `json:"schedulingStats"`
			} `json:"status"`
		} `json:"items"`
	}
	// first is the name, node and time of the item whose condition kind turned True first.
	first := func(kind string) (string, string, *time.Time) {
		var name, node string
		var earliest *time.Time
		for _, item := range list.Items {
			for _, c := range item.Status.Conditions {
				if c.Type == kind && c.Status == "True" && (earliest == nil || c.LastTransitionTime.Before(*earliest)) {
					name, node, earliest = item.Metadata.Name, item.Spec.NodeName, new(c.LastTransitionTime.UTC())
				}
			}
		}
		return name, node, earliest
	}
	out, err := kubectl(ctx, nil, "-n", "builds", "get", "workloads.kueue.x-k8s.io", "-l", "kueue.x-k8s.io/job-uid="+job.uid, "-o", "json")
	switch {
	case err != nil && job.admission.AdmittedAt == nil:
		return fmt.Errorf("envoy-job launch: read %s's Workload: %w", job.name, err)
	case err != nil:
		job.workloadErr = fmt.Sprintf("; its Workload: %v", err)
	default:
		if err := json.Unmarshal(out, &list); err != nil {
			return fmt.Errorf("envoy-job launch: %s's Workloads: %w", job.name, err)
		}
		job.workloadErr = ""
		if job.admission.AdmittedAt == nil {
			_, _, job.admission.AdmittedAt = first("Admitted")
		}
		job.evicted = nil
		if len(list.Items) > 0 {
			item := list.Items[0]
			w := job.admission.Workload
			if w == nil {
				w = &LaunchWorkload{Conditions: []LaunchCondition{}}
				job.admission.Workload = w
			}
			w.Name, w.Cluster = item.Metadata.Name, cmp.Or(item.Status.ClusterName, w.Cluster)
			var admitted bool
			var evicted *LaunchCondition
			for _, c := range item.Status.Conditions {
				state := c.record()
				if !slices.Contains(w.Conditions, state) {
					w.Conditions = append(w.Conditions, state)
				}
				switch {
				case c.Type == "Admitted" && c.Status == "True":
					admitted = true
				case c.Type == "Evicted" && c.Status == "True":
					evicted = &state
				}
			}
			if !admitted {
				job.evicted = evicted
			}
			w.Requeue = nil
			if r := item.Status.RequeueState; r != nil {
				w.Requeue = &WorkloadRequeue{Count: r.Count}
				if r.RequeueAt != nil {
					w.Requeue.RequeueAt = new(r.RequeueAt.UTC())
				}
			}
			w.Evictions = []WorkloadEviction{}
			for _, e := range item.Status.SchedulingStats.Evictions {
				w.Evictions = append(w.Evictions, WorkloadEviction{Reason: e.Reason, UnderlyingCause: e.UnderlyingCause, Count: e.Count})
			}
		}
	}
	if job.admission.AdmittedAt == nil || job.admission.ReadyAt != nil || job.evicted != nil {
		return nil
	}
	list.Items = nil
	out, err = kubectl(ctx, nil, "-n", "builds", "get", "pods", "-l", "batch.kubernetes.io/job-name="+job.name, "-o", "json")
	if err != nil {
		job.podErr = fmt.Sprintf("; its pods: %v", err)
		return nil
	}
	if err := json.Unmarshal(out, &list); err != nil {
		return fmt.Errorf("envoy-job launch: %s's pods: %w", job.name, err)
	}
	job.podErr = ""
	for _, item := range list.Items {
		if !slices.Contains(job.pods, item.Metadata.Name) {
			job.pods = append(job.pods, item.Metadata.Name)
		}
		if item.Spec.NodeName != "" {
			job.admission.Pod, job.admission.Node = item.Metadata.Name, item.Spec.NodeName
		}
	}
	if pod, node, ready := first("Ready"); ready != nil {
		job.admission.Pod, job.admission.Node, job.admission.ReadyAt = pod, node, ready
	}
	return nil
}

// readEvents reads each event of the Job's pods, its Workload and the Job itself into its
// admission, in that order, each object's as kubectl answers them. The issue pod's kubectl routes
// no read of events, so it answers them from the cluster the pod runs in, the worker of a run
// pinned there. It names each object whose events it could not read.
func (job *launchJob) readEvents(ctx context.Context, kubectl func(context.Context, []byte, ...string) ([]byte, error)) error {
	objects := slices.Clone(job.pods)
	if w := job.admission.Workload; w != nil {
		objects = append(objects, w.Name)
	}
	objects = append(objects, job.name)
	var list struct {
		Items []struct {
			InvolvedObject struct {
				Kind string `json:"kind"`
				Name string `json:"name"`
			} `json:"involvedObject"`
			Type    string `json:"type"`
			Reason  string `json:"reason"`
			Message string `json:"message"`
			Source  struct {
				Component string `json:"component"`
			} `json:"source"`
			ReportingComponent string     `json:"reportingComponent"`
			Count              int        `json:"count"`
			FirstTimestamp     *time.Time `json:"firstTimestamp"`
			LastTimestamp      *time.Time `json:"lastTimestamp"`
			EventTime          *time.Time `json:"eventTime"`
			Series             *struct {
				Count            int        `json:"count"`
				LastObservedTime *time.Time `json:"lastObservedTime"`
			} `json:"series"`
		} `json:"items"`
	}
	// utc is the first of times that is set.
	utc := func(times ...*time.Time) *time.Time {
		for _, t := range times {
			if t != nil && !t.IsZero() {
				return new(t.UTC())
			}
		}
		return nil
	}
	events := []LaunchEvent{}
	var errs []error
	for _, object := range objects {
		list.Items = nil
		out, err := kubectl(ctx, nil, "-n", "builds", "get", "events", "--field-selector", "involvedObject.name="+object, "-o", "json")
		if err == nil {
			err = json.Unmarshal(out, &list)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("envoy-job launch: the events of %s: %w", object, err))
			continue
		}
		for _, e := range list.Items {
			event := LaunchEvent{Object: e.InvolvedObject.Kind + "/" + e.InvolvedObject.Name, Type: e.Type, Reason: e.Reason, Message: e.Message,
				Source: cmp.Or(e.Source.Component, e.ReportingComponent), Count: e.Count, FirstAt: utc(e.FirstTimestamp, e.EventTime), LastAt: utc(e.LastTimestamp, e.EventTime)}
			// A series event names its first time in eventTime alone, and its count and last time in
			// its series.
			if s := e.Series; s != nil {
				event.Count, event.LastAt = s.Count, utc(s.LastObservedTime, e.LastTimestamp, e.EventTime)
			}
			event.Count = max(event.Count, 1)
			events = append(events, event)
		}
	}
	job.admission.Events = events
	return errors.Join(errs...)
}

// readComputeClass reads the compute class name, its conditions and each priority's.
func readComputeClass(ctx context.Context, kubectl func(context.Context, []byte, ...string) ([]byte, error), name string) (*LaunchComputeClass, error) {
	out, err := kubectl(ctx, nil, "get", "computeclass", name, "-o", "json")
	if err != nil {
		return nil, fmt.Errorf("envoy-job launch: read the compute class %s: %w", name, err)
	}
	var class struct {
		Status struct {
			Conditions       []kubeCondition `json:"conditions"`
			PriorityStatuses []struct {
				Identifier string          `json:"identifier"`
				Conditions []kubeCondition `json:"conditions"`
			} `json:"priorityStatuses"`
		} `json:"status"`
	}
	if err := json.Unmarshal(out, &class); err != nil {
		return nil, fmt.Errorf("envoy-job launch: the compute class %s: %w", name, err)
	}
	c := &LaunchComputeClass{Name: name, ReadAt: time.Now().UTC(), Conditions: launchConditions(class.Status.Conditions), Priorities: []ComputeClassPriority{}}
	for _, p := range class.Status.PriorityStatuses {
		c.Priorities = append(c.Priorities, ComputeClassPriority{Identifier: p.Identifier, Conditions: launchConditions(p.Conditions)})
	}
	return c, nil
}

// launchManifest reads a rendered manifest's one Job, the driver's, and the run's bucket, results
// folder and id from the driver container's environment, and the NATS version the run runs from
// the run file it stages.
func launchManifest(manifest []byte) (job *launchJob, bucket, folder, run, version string, err error) {
	refuse := func(format string, args ...any) (*launchJob, string, string, string, string, error) {
		return nil, "", "", "", "", fmt.Errorf("envoy-job launch: "+format, args...)
	}
	dec := yaml.NewDecoder(bytes.NewReader(manifest))
	var docs []yaml.Node
	for {
		var doc yaml.Node
		if err := dec.Decode(&doc); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return refuse("the manifest is not YAML: %w", err)
		}
		docs = append(docs, doc)
	}
	if len(docs) != 1 {
		return refuse("the manifest holds %d documents, not a native run's one Job", len(docs))
	}
	var parsed struct {
		Spec struct {
			Template struct {
				Spec struct {
					NodeSelector map[string]string `yaml:"nodeSelector"`
					Containers   []struct {
						Name string `yaml:"name"`
						Env  []struct {
							Name  string `yaml:"name"`
							Value string `yaml:"value"`
						} `yaml:"env"`
					} `yaml:"containers"`
				} `yaml:"spec"`
			} `yaml:"template"`
		} `yaml:"spec"`
	}
	if err := docs[0].Decode(&parsed); err != nil || len(parsed.Spec.Template.Spec.Containers) == 0 || parsed.Spec.Template.Spec.Containers[0].Name != "driver" {
		return refuse("the manifest is no Job whose first container is the driver (%v)", err)
	}
	var staged string
	for _, e := range parsed.Spec.Template.Spec.Containers[0].Env {
		switch e.Name {
		case "BUCKET":
			bucket = e.Value
		case "RESULTS_FOLDER":
			folder = e.Value
		case "RUN_ID":
			run = e.Value
		case "RUN_FILE_B64":
			staged = e.Value
		}
	}
	data, decodeErr := base64.StdEncoding.DecodeString(staged)
	rf, parseErr := ParseRunFile(data)
	if decodeErr != nil || parseErr != nil || rf.Driver != DriverNative {
		return refuse("the driver stages no native run file (%v)", errors.Join(decodeErr, parseErr))
	}
	for _, b := range rf.Builds {
		if b.Program == programNATSServer {
			version = b.Version
		}
	}
	if bucket == "" || folder == "" || run == "" || version == "" {
		return refuse("the driver names no BUCKET, RESULTS_FOLDER, RUN_ID or nats-server version")
	}
	doc, err := yaml.Marshal(&docs[0])
	if err != nil {
		return refuse("%w", err)
	}
	return &launchJob{doc: doc, class: parsed.Spec.Template.Spec.NodeSelector[computeClassLabel]}, bucket, folder, run, version, nil
}

// launchUsage is `loadgen envoy-job launch`'s usage.
const launchUsage = `usage: loadgen envoy-job launch -manifest <rendered Job> [-bound 30m]`

// runKubectl runs the issue pod's plain kubectl with args and stdin and answers its standard
// output; its error holds kubectl's.
func runKubectl(ctx context.Context, stdin []byte, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "kubectl", args...)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("kubectl %s: %w: %s", strings.Join(args, " "), err, bytes.TrimSpace(stderr.Bytes()))
	}
	return out, nil
}

// runLaunchCommand is `loadgen envoy-job launch`: it checks the rendered Job of -manifest against
// production and submits it through the issue pod's plain kubectl, which routes it and its
// Workload to the manager and its pods to its worker, and records production's reading and the
// Job's admission, Ready time, node and wait for it under the run's cluster folder with the
// metadata server's credential.
func runLaunchCommand(args []string) error {
	fs := flag.NewFlagSet("envoy-job launch", flag.ContinueOnError)
	manifest := fs.String("manifest", "", "the rendered Job of one run (envoy-job render -out)")
	bound := fs.Duration("bound", NativePodReadyBound, "how long after the submission the Job's pod must be Ready")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *manifest == "" || fs.NArg() > 0 {
		return errors.New(launchUsage)
	}
	data, err := os.ReadFile(*manifest)
	if err != nil {
		return fmt.Errorf("envoy-job launch: %w", err)
	}
	record, err := LaunchJobs(context.Background(), LaunchOptions{
		Manifest: data,
		Kubectl:  runKubectl,
		Store: func(bucket, prefix string) ObjectStore {
			return GCSAttemptStore{Client: &StorageClient{Tokens: MetadataTokenSource{}}, Bucket: bucket, Prefix: prefix}
		},
		Bound: *bound,
	})
	for _, job := range record.Jobs {
		var created string
		if job.NodeCreatedAt != nil {
			created = ", created " + launchTime(job.NodeCreatedAt)
		}
		fmt.Printf("%s %s created %s admitted %s Ready %s on %s in %s, class %s, machine type %s%s; the launch ended %s with %d events\n", job.Role, job.Name,
			launchTime(job.CreatedAt), launchTime(job.AdmittedAt), launchTime(job.ReadyAt), job.Node, job.Zone, job.ComputeClass, job.MachineType, created, record.End, len(job.Events))
	}
	return err
}
