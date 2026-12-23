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
	"math"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// launchPoll is how often the launcher reads the Job's Workload and pods, and launchWatch how often
// it reads the pods on the run's node while the run's pod runs (WatchNode); jobNamespace is the
// namespace the Job runs in, on the manager and on its worker; jobNameLabel is the label the Job
// controller gives each pod of a Job, naming it.
const (
	launchPoll   = 5 * time.Second
	launchWatch  = 5 * time.Minute
	jobNamespace = "builds"
	jobNameLabel = "batch.kubernetes.io/job-name"
)

// LaunchOptions are LaunchJobs's and WatchNode's: the rendered manifest, the one Job of a native
// run; Kubectl, which runs kubectl with args and stdin and answers its standard output (the issue
// pod's kubectl routes a build namespace's Jobs and Workloads to the manager and a Job's pods to
// its worker); Store, the store of the cluster folder Prefix of Bucket; the bound the Job's pod
// must be Ready within, from the submission, read Poll apart (launchPoll where 0), which is also
// how far apart WatchNode reads the Job; how far apart WatchNode reads the node's pods
// (launchWatch where 0); and WatchNode's clock, the wall clock where nil.
type LaunchOptions struct {
	Manifest []byte
	Kubectl  func(ctx context.Context, stdin []byte, args ...string) ([]byte, error)
	Store    func(bucket, prefix string) ObjectStore
	Bound    time.Duration
	Poll     time.Duration
	Watch    time.Duration
	clock    AuditClock
}

// launchJob is the Job of the manifest as the launcher submits and reads it: class is the compute
// class its pod template selects, "" for none; deadline its activeDeadlineSeconds; deciding whether
// its run is a deciding run's (native.deciding); stores each NATS server's store as the Job
// declares it, but for the disk that backs it; evicted is the Evicted condition of the last read of
// its Workload where Kueue had evicted it and not admitted it again, nil otherwise; pods names each
// pod a read answered, in the order first read; podErr and workloadErr are the last failed read of
// its pods and, once it is admitted, of its Workload, "" once one reads.
type launchJob struct {
	doc                 []byte
	name, uid, class    string
	deadline            time.Duration
	deciding            bool
	stores              []NATSStore
	admission           JobAdmission
	evicted             *LaunchCondition
	pods                []string
	podErr, workloadErr string
}

// attempt is the manifest's Job as one attempt of the run submits it, read from the start.
func (job *launchJob) attempt() *launchJob {
	return &launchJob{doc: job.doc, class: job.class, deadline: job.deadline, deciding: job.deciding, stores: job.stores}
}

// launcher is one run's launch over its attempts: the options, the manifest's Job, the store of
// the run's cluster folder, and the run's admission record so far, whose bound runs from the run's
// first submission.
type launcher struct {
	o      LaunchOptions
	job    *launchJob
	store  ObjectStore
	record AdmissionRecord
}

func (l *launcher) bound() time.Duration {
	return time.Duration(math.Round(l.record.BoundS * float64(time.Second)))
}

func (l *launcher) deadline() time.Time { return l.record.SubmittedAt.Add(l.bound()) }

// relaunches says whether the refusal r is followed by the run's next attempt: one within the
// run's bound of a Job the launcher deleted, so that no two attempts of the run run at once.
func (l *launcher) relaunches(r *NodeRefusal) bool {
	return r != nil && r.JobDeleted && r.RefusedAt.Before(l.deadline())
}

// LaunchJobs reads production's spread and the NATS version its hub serves, and refuses,
// submitting nothing, a run whose NATS version is not production's; it writes that reading under
// the run's cluster folder (productionObject), where the driver's gate reads it, and only then
// submits the run's attempts in turn (launcher.attempt) until one is not refused, the refused
// one's Job is not deleted, or a refusal comes once the bound from the first submission has
// passed. It answers the run's admission record, which its last attempt wrote, and fails naming
// each read that failed, and, where the run ends refused, each refusal.
func LaunchJobs(ctx context.Context, o LaunchOptions) (AdmissionRecord, error) {
	job, bucket, folder, run, version, err := launchManifest(o.Manifest)
	if err != nil {
		return AdmissionRecord{}, err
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
	l := &launcher{o: o, job: job, store: store, record: AdmissionRecord{SubmittedAt: time.Now().UTC(), BoundS: o.Bound.Seconds(), Refusals: []NodeRefusal{}}}
	err = l.launch(ctx)
	return l.record, err
}

// launch submits the run's attempts in turn until one answers that no next attempt is due, and
// answers each attempt's failures, and the run's refusal where it ends refused.
func (l *launcher) launch(ctx context.Context) error {
	var errs []error
	for {
		next, err := l.attempt(ctx)
		errs = append(errs, err)
		if !next {
			return errors.Join(append(errs, l.refusedErr())...)
		}
	}
}

// attempt submits the run's next attempt and reads its Workload on the manager and its pods on the
// worker until the pod is Ready, Kueue has evicted the Workload or the run's bound has passed. It
// reads the node as soon as the scheduler places the pod on it and refuses the node there, before
// the pod's containers start, deleting the Job: on every run a node of another family than C4D
// (timingMachineErr), and on a deciding run one that holds another build pod (buildPods), which it
// refuses at the launch's end too, where one came while the pod started. It then reads the node's
// disks and other pods, the events of the Job's pods, its Workload and itself, and the compute
// class's status, with each NATS server's store as the Job declares it, and writes the run's
// admission record, with the attempt's Job, under the attempt's folder of the cluster folder
// (attemptFolder), where the driver of that attempt reads it into the run's record before its end.
// It answers whether the run's next attempt is due, after a refusal within the run's bound whose
// Job it deleted, and the attempt's failures: each read that failed, a delete that failed, the
// Workload and Kueue's reason where Kueue evicted it, and, where the attempt is the run's last, the
// Job where its pod was not Ready within the bound.
func (l *launcher) attempt(ctx context.Context) (bool, error) {
	o, record, job := l.o, &l.record, l.job.attempt()
	poll := o.Poll
	if poll <= 0 {
		poll = launchPoll
	}
	submitted := time.Now().UTC()
	out, err := o.Kubectl(ctx, job.doc, "-n", jobNamespace, "create", "-o", "json", "-f", "-")
	if err != nil {
		return false, fmt.Errorf("envoy-job launch: create the Job: %w", err)
	}
	var created struct {
		Metadata struct {
			Name              string    `json:"name"`
			UID               string    `json:"uid"`
			CreationTimestamp time.Time `json:"creationTimestamp"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal(out, &created); err != nil || created.Metadata.Name == "" || created.Metadata.UID == "" {
		return false, fmt.Errorf("envoy-job launch: kubectl answered the Job's create with no name and uid: %v", err)
	}
	job.name, job.uid = created.Metadata.Name, created.Metadata.UID
	job.admission = JobAdmission{Name: job.name, Role: "driver", SubmittedAt: submitted}
	if !created.Metadata.CreationTimestamp.IsZero() {
		job.admission.CreatedAt = new(created.Metadata.CreationTimestamp.UTC())
	}
	deadline := l.deadline()
	var errs []error
	var node kubeNode
	var nodeErr error
	var refusal *NodeRefusal
	for read := ""; ; {
		if err := launchRead(ctx, o.Kubectl, job); err != nil {
			return false, err
		}
		// The scheduler places the pod before its containers start, so a node read here is
		// refused before any of the run starts on it; a read that fails is tried again at the
		// next poll.
		if n := job.admission.Node; n != "" && n != read {
			node, nodeErr = readNode(ctx, o.Kubectl, n)
			job.admission.Zone, job.admission.ComputeClass, job.admission.MachineType = node.Labels[zoneLabel], node.Labels[computeClassLabel], node.Labels[machineTypeLabel]
			job.admission.NodeCreatedAt = nil
			if !node.CreatedAt.IsZero() {
				job.admission.NodeCreatedAt = new(node.CreatedAt.UTC())
			}
			if nodeErr == nil {
				read = n
				why, coTenants := refusalMachineFamily, []NodePod{}
				if job.admission.timingMachineErr() == nil {
					why = ""
					if job.deciding {
						pods, err := readPodsOnNode(ctx, o.Kubectl, n, job.admission.Pod)
						if err != nil {
							read = ""
						}
						if coTenants = buildPods(pods); len(coTenants) > 0 {
							why = refusalCoTenant
						}
					}
				}
				if why != "" {
					r, err := l.refuse(ctx, job.admission, node.Labels[machineFamilyLabel], why, coTenants, time.Now().UTC())
					refusal, errs = &r, append(errs, err)
				}
			}
		}
		if refusal != nil || (job.admission.AdmittedAt != nil && job.admission.ReadyAt != nil) || job.evicted != nil || !time.Now().Before(deadline) {
			break
		}
		if err := workloadSleep(ctx, min(poll, time.Until(deadline)+time.Millisecond)); err != nil {
			return false, err
		}
	}
	if job.admission.Node != "" {
		if nodeErr != nil {
			errs = append(errs, fmt.Errorf("envoy-job launch: %s's node: %w", job.name, nodeErr))
		} else {
			job.admission.NodeDisks = nodeDisks(node)
		}
		pods, err := readPodsOnNode(ctx, o.Kubectl, job.admission.Node, job.admission.Pod)
		if err != nil {
			errs = append(errs, err)
		} else {
			job.admission.NodePods = &pods
			if coTenants := buildPods(pods); refusal == nil && job.deciding && len(coTenants) > 0 {
				r, err := l.refuse(ctx, job.admission, node.Labels[machineFamilyLabel], refusalCoTenant, coTenants, time.Now().UTC())
				refusal, errs = &r, append(errs, err)
			}
		}
	}
	job.admission.NATSStores = natsStores(job.stores, job.admission.NodeDisks)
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
	case refusal != nil:
		record.End = launchRefused
	case a.AdmittedAt != nil && a.ReadyAt != nil:
		record.End = launchReady
	case job.evicted != nil:
		record.End = launchEvicted
		errs = append(errs, fmt.Errorf("envoy-job launch: Kueue evicted %s's Workload %s at %s (%s: %s)", a.Name, a.Workload.Name, job.evicted.At.Format(time.RFC3339), job.evicted.Reason, job.evicted.Message))
	case len(record.Refusals) > 0:
		record.End = launchRefused
	default:
		record.End = launchTimedOut
	}
	next := l.relaunches(refusal)
	if !next && !record.WithinBound {
		errs = append(errs, fmt.Errorf("envoy-job launch: within %s of the run's first submission %s (admitted %s, Ready %s%s%s)", l.bound(), a.Name, launchTime(a.AdmittedAt), launchTime(a.ReadyAt), job.podErr, job.workloadErr))
	}
	if _, err := l.store.InsertOnce(ctx, attemptFolder(a.Name)+admissionObject, "application/json", workloadRaw(*record)); err != nil {
		errs = append(errs, fmt.Errorf("envoy-job launch: write %s's admission record: %w", a.Name, err))
	}
	return next, errors.Join(errs...)
}

// buildPods is each pod of the reading that is a build's, a Job's of any namespace
// (NodePod.jobPod), which a deciding run's node holds none of.
func buildPods(reading NodePods) []NodePod {
	pods := []NodePod{}
	for _, p := range reading.Pods {
		if p.jobPod() {
			pods = append(pods, p)
		}
	}
	return pods
}

// refuse refuses job's node, of machine family, at for why, beside the build pods coTenants: it
// deletes the Job, so that nothing more of the attempt runs there, and adds the refusal, with the
// time lost from the attempt's submission, to the run's record. It answers the refusal and the
// delete's failure.
func (l *launcher) refuse(ctx context.Context, job JobAdmission, family, why string, coTenants []NodePod, at time.Time) (NodeRefusal, error) {
	r := NodeRefusal{Job: job.Name, Node: job.Node, Reason: why, MachineFamily: family, MachineType: job.MachineType, CoTenants: coTenants, RefusedAt: at, LostS: at.Sub(job.SubmittedAt).Seconds()}
	var err error
	if _, err = l.o.Kubectl(ctx, nil, "-n", jobNamespace, "delete", "job", job.Name); err != nil {
		err = fmt.Errorf("envoy-job launch: delete the Job %s, whose pod is on the refused node %s: %w", job.Name, job.Node, err)
	} else {
		r.JobDeleted = true
	}
	l.record.Refusals = append(l.record.Refusals, r)
	return r, err
}

// refusedErr is the failure of a run that ends refused, naming each of its refusals; nil for a run
// that ends otherwise.
func (l *launcher) refusedErr() error {
	if l.record.End != launchRefused {
		return nil
	}
	why := make([]string, len(l.record.Refusals))
	for i, r := range l.record.Refusals {
		why[i] = r.why()
	}
	return fmt.Errorf("envoy-job launch: the run ends refused after %d refusals within its bound of %s from its first submission: %s", len(why), l.bound(), strings.Join(why, "; "))
}

// why is the refusal as the launcher's failure names it.
func (r NodeRefusal) why() string {
	if r.Reason == refusalMachineFamily {
		return JobAdmission{Name: r.Job, Node: r.Node, MachineType: r.MachineType}.timingMachineErr().Error()
	}
	pods := make([]string, len(r.CoTenants))
	for i, p := range r.CoTenants {
		pods[i] = fmt.Sprintf("%s/%s of Job %q", p.Namespace, p.Name, p.JobName)
	}
	return fmt.Sprintf("%s's pod's node %q held the build pod %s at %s: a deciding run measures only on a node no other build pod shares", r.Job, r.Node, strings.Join(pods, ", "), r.RefusedAt.Format(time.RFC3339))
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
	out, err := kubectl(ctx, nil, "-n", jobNamespace, "get", "workloads.kueue.x-k8s.io", "-l", "kueue.x-k8s.io/job-uid="+job.uid, "-o", "json")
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
	out, err = kubectl(ctx, nil, "-n", jobNamespace, "get", "pods", "-l", jobNameLabel+"="+job.name, "-o", "json")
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
		out, err := kubectl(ctx, nil, "-n", jobNamespace, "get", "events", "--field-selector", "involvedObject.name="+object, "-o", "json")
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
// folder and id from the driver container's environment, and the NATS version the run runs and
// whether it is a deciding run from the run file it stages.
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
			ActiveDeadlineSeconds int64 `yaml:"activeDeadlineSeconds"`
			Template              struct {
				Spec struct {
					NodeSelector map[string]string   `yaml:"nodeSelector"`
					Volumes      []map[string]any    `yaml:"volumes"`
					Containers   []manifestContainer `yaml:"containers"`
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
	stores, err := manifestStores(parsed.Spec.Template.Spec.Volumes, parsed.Spec.Template.Spec.Containers)
	if err != nil {
		return refuse("%w", err)
	}
	return &launchJob{doc: doc, class: parsed.Spec.Template.Spec.NodeSelector[computeClassLabel], deadline: time.Duration(parsed.Spec.ActiveDeadlineSeconds) * time.Second,
			deciding: rf.Native != nil && rf.Native.Deciding, stores: stores},
		bucket, folder, run, version, nil
}

// manifestContainer is a container of the manifest's pod template as the launcher reads it.
type manifestContainer struct {
	Name string `yaml:"name"`
	Env  []struct {
		Name  string `yaml:"name"`
		Value string `yaml:"value"`
	} `yaml:"env"`
	VolumeMounts []struct {
		Name      string `yaml:"name"`
		MountPath string `yaml:"mountPath"`
	} `yaml:"volumeMounts"`
}

// manifestStores is each NATS server's store as the pod template declares it: the directory the
// driver keeps it in under its work directory, and the mount of the server's container that holds
// that directory, the longest that does, with its volume's name, kind, medium and size limit.
func manifestStores(volumes []map[string]any, containers []manifestContainer) ([]NATSStore, error) {
	var stores []NATSStore
	for _, server := range jobServers {
		i := slices.IndexFunc(containers, func(c manifestContainer) bool { return c.Name == server })
		if i < 0 {
			return nil, fmt.Errorf("the manifest has no container %s", server)
		}
		store := NATSStore{Server: server, Dir: nativeStoreDir(jobWorkDir, server)}
		for _, m := range containers[i].VolumeMounts {
			if (store.Dir == m.MountPath || strings.HasPrefix(store.Dir, strings.TrimSuffix(m.MountPath, "/")+"/")) && len(m.MountPath) > len(store.MountPath) {
				store.MountPath, store.Volume = m.MountPath, m.Name
			}
		}
		for _, v := range volumes {
			if v["name"] != store.Volume {
				continue
			}
			for kind, source := range v {
				if kind == "name" {
					continue
				}
				store.Kind = kind
				if fields, ok := source.(map[string]any); ok {
					store.Medium, _ = fields["medium"].(string)
					if limit, ok := fields["sizeLimit"]; ok {
						store.SizeLimit = fmt.Sprint(limit)
					}
				}
			}
		}
		stores = append(stores, store)
	}
	return stores, nil
}

// natsStores is stores with the disk that backs each on a node of disks: an emptyDir of default
// medium lies on the node's ephemeral storage, its boot disk unless that storage is on local SSD,
// and is unknown where disks is nil.
func natsStores(stores []NATSStore, disks *NodeDisks) []NATSStore {
	out := slices.Clone(stores)
	for i, s := range out {
		switch {
		case s.Kind == "emptyDir" && s.Medium == "Memory":
			out[i].Disk = storeDiskMemory
		case s.Kind == "emptyDir" && s.Medium == "" && disks == nil:
		case s.Kind == "emptyDir" && s.Medium == "" && disks.EphemeralLocalSSD:
			out[i].Disk = storeDiskLocalSSD
		case s.Kind == "emptyDir" && s.Medium == "":
			out[i].Disk = storeDiskBoot
		default:
			out[i].Disk = storeDiskOther
		}
	}
	return out
}

// nodeDisks is node's disks as its labels and status show them.
func nodeDisks(node kubeNode) *NodeDisks {
	disks := &NodeDisks{BootDiskType: node.Labels[bootDiskLabel], EphemeralLocalSSD: node.Labels[ephemeralLocalSSDLabel] == "true", EphemeralStorage: node.EphemeralStorage}
	if gb, err := strconv.Atoi(node.Labels[bootDiskSizeLabel]); err == nil {
		disks.BootDiskSizeGB = &gb
	}
	return disks
}

// readPodsOnNode reads the pods on node that have not ended, but own, the run's pod. The issue
// pod's kubectl routes no read of pods by node, so it answers from the cluster the pod runs in,
// the worker of a run pinned there.
func readPodsOnNode(ctx context.Context, kubectl func(context.Context, []byte, ...string) ([]byte, error), node, own string) (NodePods, error) {
	reading := NodePods{ReadAt: time.Now().UTC(), Node: node, Pods: []NodePod{}}
	out, err := kubectl(ctx, nil, "get", "pods", "-A", "--field-selector", "spec.nodeName="+node+",status.phase!=Succeeded,status.phase!=Failed", "-o", "json")
	if err != nil {
		return reading, fmt.Errorf("envoy-job launch: read the pods on node %s: %w", node, err)
	}
	var list struct {
		Items []struct {
			Metadata struct {
				Namespace       string            `json:"namespace"`
				Name            string            `json:"name"`
				Labels          map[string]string `json:"labels"`
				OwnerReferences []struct {
					Kind       string `json:"kind"`
					Controller bool   `json:"controller"`
				} `json:"ownerReferences"`
			} `json:"metadata"`
			Spec struct {
				Containers []struct {
					Resources struct {
						Requests struct {
							CPU string `json:"cpu"`
						} `json:"requests"`
					} `json:"resources"`
				} `json:"containers"`
			} `json:"spec"`
		} `json:"items"`
	}
	if err := json.Unmarshal(out, &list); err != nil {
		return reading, fmt.Errorf("envoy-job launch: the pods on node %s: %w", node, err)
	}
	for _, item := range list.Items {
		if item.Metadata.Namespace == jobNamespace && item.Metadata.Name == own {
			continue
		}
		pod := NodePod{Namespace: item.Metadata.Namespace, Name: item.Metadata.Name, JobName: item.Metadata.Labels[jobNameLabel]}
		for _, o := range item.Metadata.OwnerReferences {
			if o.Controller {
				pod.OwnerKind = o.Kind
			}
		}
		for _, c := range item.Spec.Containers {
			m, err := milliCPU(c.Resources.Requests.CPU)
			if err != nil {
				return reading, fmt.Errorf("envoy-job launch: pod %s/%s on node %s: %w", pod.Namespace, pod.Name, node, err)
			}
			pod.CPURequestM += m
		}
		reading.Pods = append(reading.Pods, pod)
	}
	return reading, nil
}

// milliCPU is a CPU quantity, as a resource request writes it, in millicores rounded up; 0 for "".
func milliCPU(quantity string) (int64, error) {
	if quantity == "" {
		return 0, nil
	}
	if m, ok := strings.CutSuffix(quantity, "m"); ok {
		return strconv.ParseInt(m, 10, 64)
	}
	cores, err := strconv.ParseFloat(quantity, 64)
	if err != nil {
		return 0, fmt.Errorf("CPU request %q is no quantity", quantity)
	}
	return int64(math.Ceil(cores * 1000)), nil
}

// WatchNode watches the node of the run's last attempt (launcher.watch) and, where a deciding run's
// watch refuses the node for another build pod, submits the run's next attempts as LaunchJobs does,
// where the refusal came within the run's bound and its Job was deleted, and watches the node of
// the one that is Ready. A launch that placed no pod, or ended refused, has no node to watch. It
// answers the run's admission record and the end of the last watch, failing for every end but
// complete, so that a run whose Job was deleted before it read complete never reads as complete,
// naming the last of the reads or writes that failed and how many did, and, where the run ends
// refused, each refusal.
func WatchNode(ctx context.Context, o LaunchOptions, record AdmissionRecord) (AdmissionRecord, NodeWatch, error) {
	job, bucket, folder, run, _, err := launchManifest(o.Manifest)
	if err != nil {
		return record, NodeWatch{}, err
	}
	l := &launcher{o: o, job: job, store: o.Store(bucket, ClusterPrefix(folder, run)), record: record}
	var w NodeWatch
	var errs []error
	for len(l.record.Jobs) == 1 && l.record.Jobs[0].Node != "" && l.record.End != launchRefused {
		w, err = l.watch(ctx)
		errs = append(errs, err)
		switch {
		case w.Refusal == nil:
			return l.record, w, errors.Join(errs...)
		case l.relaunches(w.Refusal):
			errs = append(errs, l.launch(ctx))
		default:
			errs = append(errs, l.refusedErr())
		}
	}
	return l.record, w, errors.Join(errs...)
}

// watch reads the manager's Job of the run's last attempt every Poll and, every Watch until the Job
// ends, the other pods on the node the attempt's pod is on, writing each reading under the
// attempt's folder (nodePodsFolder), where the driver reads them into the run's record before its
// end. A reading of a deciding run's node that holds another build pod (buildPods) refuses the
// node, deleting the Job, and ends the watch refused, the run's record refused with the refusal.
// Otherwise the watch ends at the first read of the Job that answers complete, failed or not
// found, or once one Watch past the Job's active deadline from its admission has passed. It writes
// how it ended under the attempt's folder (nodeWatchObject), and answers that end, failing for a
// Job that read failed, not found or not ended, and naming the last of the reads or writes that
// failed and how many did.
func (l *launcher) watch(ctx context.Context) (NodeWatch, error) {
	o, a := l.o, l.record.Jobs[0]
	poll, every, clock := o.Poll, o.Watch, o.clock
	if poll <= 0 {
		poll = launchPoll
	}
	if every <= 0 {
		every = launchWatch
	}
	if clock == nil {
		clock = auditWallClock{}
	}
	started := l.record.SubmittedAt
	if a.AdmittedAt != nil {
		started = *a.AdmittedAt
	}
	// Kueue's admission starts the Job, and its active deadline counts from its start.
	until := started.Add(l.job.deadline + every)
	w := NodeWatch{End: watchUnended}
	reads, next := 0, clock.Now().Add(every)
	var last error
	var errs []error
	for w.End == watchUnended && clock.Now().Before(until) {
		if err := launchSleep(ctx, clock, poll); err != nil {
			return w, err
		}
		reads++
		state, err := launchJobState(ctx, o.Kubectl, a.Name, clock.Now())
		switch {
		case err == nil:
			w.JobState = &state
			if state.State != jobActive {
				w.End = state.State
			}
		case errors.Is(err, errJobNotFound):
			w.End = watchDeleted
		default:
			w.FailedReads, last = w.FailedReads+1, err
		}
		if w.End != watchUnended || clock.Now().Before(next) {
			continue
		}
		next = next.Add(every)
		reads++
		reading, err := readPodsOnNode(ctx, o.Kubectl, a.Node, a.Pod)
		if err == nil {
			_, err = l.store.InsertOnce(ctx, fmt.Sprintf("%s%s%06d.json", attemptFolder(a.Name), nodePodsFolder, w.Readings+1), "application/json", workloadRaw(reading))
		}
		if err != nil {
			w.FailedReads, last = w.FailedReads+1, err
			continue
		}
		w.Readings++
		if coTenants := buildPods(reading); l.job.deciding && len(coTenants) > 0 {
			reads++
			node, err := readNode(ctx, o.Kubectl, a.Node)
			if err != nil {
				w.FailedReads, last = w.FailedReads+1, err
			}
			r, err := l.refuse(ctx, a, node.Labels[machineFamilyLabel], refusalCoTenant, coTenants, clock.Now().UTC())
			w.End, w.Refusal, l.record.End, errs = watchRefused, &r, launchRefused, append(errs, err)
		}
	}
	w.EndedAt = clock.Now().UTC()
	seen := "no read of it having answered"
	if s := w.JobState; s != nil {
		seen = fmt.Sprintf("last read %s at %s", s.State, s.ReadAt.Format(time.RFC3339))
	}
	switch w.End {
	case watchDeleted:
		errs = append(errs, fmt.Errorf("envoy-job launch: the Job %s read not found at %s, %s: a Job deleted before it read complete is no complete run", a.Name, w.EndedAt.Format(time.RFC3339), seen))
	case watchFailed:
		errs = append(errs, fmt.Errorf("envoy-job launch: the Job %s read failed (%s) at %s", a.Name, w.JobState.Reason, w.EndedAt.Format(time.RFC3339)))
	case watchUnended:
		errs = append(errs, fmt.Errorf("envoy-job launch: the Job %s had not ended at %s, one watch past its active deadline from its admission, %s", a.Name, w.EndedAt.Format(time.RFC3339), seen))
	}
	if w.FailedReads > 0 {
		errs = append(errs, fmt.Errorf("envoy-job launch: %d of %d reads of the Job %s and of node %s's pods failed, the last: %w", w.FailedReads, reads, a.Name, a.Node, last))
	}
	if _, err := l.store.InsertOnce(ctx, attemptFolder(a.Name)+nodeWatchObject, "application/json", workloadRaw(w)); err != nil {
		errs = append(errs, fmt.Errorf("envoy-job launch: write the end of the watch of node %s: %w", a.Node, err))
	}
	return w, errors.Join(errs...)
}

func launchSleep(ctx context.Context, clock AuditClock, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case <-clock.After(d):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// jobActive is the state of a Job that reads neither complete nor failed.
const jobActive = "active"

// errJobNotFound is a read of a Job that the manager does not hold, since it was deleted.
var errJobNotFound = errors.New("the manager holds no such Job")

// launchJobState reads the manager's Job at now: complete or failed where its Complete or Failed
// condition is true, with that condition's reason, and active otherwise; errJobNotFound where
// kubectl answers that the Job is not found.
func launchJobState(ctx context.Context, kubectl func(context.Context, []byte, ...string) ([]byte, error), name string, now time.Time) (JobState, error) {
	state := JobState{State: jobActive, ReadAt: now.UTC()}
	out, err := kubectl(ctx, nil, "-n", jobNamespace, "get", "job", name, "-o", "json")
	if err != nil && strings.Contains(err.Error(), "(NotFound)") {
		return state, fmt.Errorf("envoy-job launch: read the Job %s: %w: %w", name, errJobNotFound, err)
	}
	if err != nil {
		return state, fmt.Errorf("envoy-job launch: read the Job %s: %w", name, err)
	}
	var j struct {
		Status struct {
			Conditions []kubeCondition `json:"conditions"`
		} `json:"status"`
	}
	if err := json.Unmarshal(out, &j); err != nil {
		return state, fmt.Errorf("envoy-job launch: the Job %s: %w", name, err)
	}
	for _, c := range j.Status.Conditions {
		switch {
		case c.Status != "True":
		case c.Type == "Complete":
			state.State, state.Reason = watchComplete, c.Reason
		case c.Type == "Failed":
			state.State, state.Reason = watchFailed, c.Reason
		}
	}
	return state, nil
}

// launchUsage is `loadgen envoy-job launch`'s usage.
const launchUsage = `usage: loadgen envoy-job launch -manifest <rendered Job> [-bound 30m] [-watch 5m]`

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
// Workload to the manager and its pods to its worker, and records production's reading and each
// attempt's admission, Ready time, node and wait for it under the run's cluster folder with the
// metadata server's credential; it then reads the node's other pods every -watch until the Job
// ends (WatchNode), so it runs as long as the run, submitting the next attempt where it refuses
// the node, and fails unless the last attempt's Job read complete.
func runLaunchCommand(args []string) error {
	fs := flag.NewFlagSet("envoy-job launch", flag.ContinueOnError)
	manifest := fs.String("manifest", "", "the rendered Job of one run (envoy-job render -out)")
	bound := fs.Duration("bound", NativePodReadyBound, "how long after the run's first submission an attempt's pod must be Ready, and a refused attempt is submitted again")
	watch := fs.Duration("watch", launchWatch, "how often, while the run's Job runs, to read the other pods on its node")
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
	ctx := context.Background()
	opts := LaunchOptions{
		Manifest: data,
		Kubectl:  runKubectl,
		Store: func(bucket, prefix string) ObjectStore {
			return GCSAttemptStore{Client: &StorageClient{Tokens: MetadataTokenSource{}}, Bucket: bucket, Prefix: prefix}
		},
		Bound: *bound,
		Watch: *watch,
	}
	record, err := LaunchJobs(ctx, opts)
	printAdmission(record, 0, *watch)
	final, w, watchErr := WatchNode(ctx, opts, record)
	if w.Refusal != nil {
		printAdmission(final, len(record.Refusals), *watch)
	}
	if w.End != "" {
		fmt.Printf("the watch of %s ended %s at %s, having written %d readings of the node's pods, %d reads failing\n", final.Jobs[0].Name, w.End, w.EndedAt.Format(time.RFC3339), w.Readings, w.FailedReads)
	}
	return errors.Join(err, watchErr)
}

// printAdmission prints each refusal of the run's record from the from'th on and the record's
// last attempt: its Job's times, node, the other pods on it, zone, class and machine type, and how
// the launch ended.
func printAdmission(record AdmissionRecord, from int, watch time.Duration) {
	for _, r := range record.Refusals[from:] {
		fmt.Printf("refused: %s; %.0f seconds lost from the attempt's submission, the Job deleted: %t\n", r.why(), r.LostS, r.JobDeleted)
	}
	for _, job := range record.Jobs {
		var created, neighbours string
		if job.NodeCreatedAt != nil {
			created = ", created " + launchTime(job.NodeCreatedAt)
		}
		if job.NodePods != nil {
			neighbours = fmt.Sprintf(" beside %d other pods", len(job.NodePods.Pods))
		}
		fmt.Printf("%s %s created %s admitted %s Ready %s on %s%s in %s, class %s, machine type %s%s; the launch ended %s with %d events\n", job.Role, job.Name,
			launchTime(job.CreatedAt), launchTime(job.AdmittedAt), launchTime(job.ReadyAt), job.Node, neighbours, job.Zone, job.ComputeClass, job.MachineType, created, record.End, len(job.Events))
		if job.Node != "" && record.End != launchRefused {
			fmt.Printf("reading the other pods on %s every %s until the Job ends\n", job.Node, watch)
		}
	}
}
