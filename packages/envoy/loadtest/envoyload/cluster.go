package envoyload

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// A native run is one Job whose one pod holds every container (job.yaml.tmpl): the driver, the
// three NATS servers and the fan-out replicas, so every address the run dials is a loopback port of
// the pod's network namespace, which no NetworkPolicy of the build farm stands between. The
// launcher writes its reading of production and its record of the Job's admission under the run's
// cluster folder in the bucket, which the driver reads into the record.
const (
	// clusterFolder is the folder of a run, beside its attempts', of what its launcher writes
	// (ClusterPrefix).
	clusterFolder = "cluster"
	// NativePodReadyBound is how long, from the submission, the launcher waits for the run's pod to
	// be Ready; the Job's wait-for-pods-ready annotation gives Kueue the same bound.
	NativePodReadyBound = 30 * time.Minute
	// benchmarkNATSImage and benchmarkNATSVersion are a native run's NATS image and version where
	// the render is given none: testnats.HubImage, the clustered hub's next image, which the fence
	// proof runs on too (TestANativeRunsNATSImageDefaultsToTheHubImage holds them equal). The
	// launcher and the driver refuse a run whose version production does not serve
	// (ProductionSpread.versionCheck), read at the run.
	benchmarkNATSImage   = "ghcr.io/cybermonklabs/legion/ci@sha256:fa092d225d8f01cf6a2e8dd0cb51f2dc9457a4cabc47996c18eb1c0bd79aa523"
	benchmarkNATSVersion = "2.15.4"
	// admissionObject is the launcher's record of an attempt's admission and Ready times, under the
	// attempt's folder of the cluster folder (attemptFolder).
	admissionObject = "admission.json"
	// nodePodsFolder holds, under an attempt's folder, each reading of the other pods on the
	// attempt's node that the launcher takes while the attempt's pod runs (WatchNode), one object
	// each, named by its sequence so that a listing reads them in order.
	nodePodsFolder = "node-pods/"
	// nodeWatchObject is the launcher's record of how its watch of an attempt's node ended, under
	// the attempt's folder (WatchNode).
	nodeWatchObject = "node-watch.json"
	// routeProxiesContainer is the container that runs every server's route delay proxies, outside
	// each NATS container's limits (job.yaml.tmpl); the driver writes each server's route proxy file
	// to its control directory (routeProxyFile).
	routeProxiesContainer = "route-proxies"
	// routeProxyBasePort places the route delay proxies on loopback: the one server i's routes
	// dial to reach server j listens on routeProxyBasePort + 10i + j, and server j advertises
	// routeProxyBasePort + 11j, where no proxy listens (clusterRoutes).
	routeProxyBasePort = 26220
)

// routeProxyFile is the file, in the route-proxies container's control directory, that names the
// delay proxies server's peers' routes dial it through (routeProxyConfig).
func routeProxyFile(server string) string { return "route-proxy-" + server + ".json" }

// natsChartArchive is the NATS chart archive whose nats.conf every server's config is rendered
// from (nats/render.sh).
var natsChartArchive = map[string]string{"path": "infra/internal/natschart/nats-2.15.1.tgz", "sha256": "b209c62784b1b24c714d5ff6503b4c7dd948ec187d4222beee16b579f1258cc1"}

// ClusterPrefix is the folder in the bucket of what a native run's launcher writes: its reading of
// production and the Job's admission and Ready times. It lies in the run's folder (RunPrefix),
// where ReadAttemptState reads no attempt.
func ClusterPrefix(folder, run string) string {
	return RunPrefix(folder, run) + clusterFolder + "/"
}

// NativeJobsRecord is a native run's record of its Job and its pod (the record's
// cluster.native_jobs): production's reading of each route link's round trip, which the route
// delay proxy of the rig's link adds; each route's round trip as its server's /routez read it once
// the cluster served, and each link those routes cross as the gate reads it (routeGate); the run's
// pod; production's spread and served NATS version as the launcher read them; whether the run was
// gate-only; each reach of a NATS server's addresses (reachNATSServers); the launcher's record of
// the Job's admission, null where the cluster folder holds none; and each reading of the other
// pods on the run's node that the launcher took while the run's pod ran (WatchNode). The record
// holds each part read before a failure, whatever failed.
type NativeJobsRecord struct {
	ProductionRouteRTT *ProductionRouteRTT `json:"production_route_rtt"`
	Routes             []NATSRouteRTT      `json:"routes"`
	Links              []NATSLinkRTT       `json:"links"`
	Pod                NativePod           `json:"pod"`
	Production         *ProductionSpread   `json:"production"`
	GateOnly           bool                `json:"gate_only"`
	Reach              []NATSReach         `json:"reach"`
	Admission          *AdmissionRecord    `json:"admission"`
	NodePods           []NodePods          `json:"node_pods"`
}

// NativePod is the run's pod as the downward API names it to the driver: its name and UID, its
// node, and its Job.
type NativePod struct {
	Name string `json:"name"`
	UID  string `json:"uid"`
	Node string `json:"node"`
	Job  string `json:"job"`
}

// NATSRouteRTT is one route of a server as its /routez read it: the server at its other end, the
// round trip nats-server measured on it, as it wrote it and in milliseconds, and when it was read;
// the link it crosses, from the server that dialed it (From) to the one whose route delay proxy it
// crosses (To); production's reading of that link, which that proxy adds (SetMS); and how far the
// round trip is above that reading (OverMS), which the gate holds to nativeRouteRTTOver.
type NATSRouteRTT struct {
	Server string    `json:"server"`
	Remote string    `json:"remote"`
	RTT    string    `json:"rtt"`
	RTTMS  float64   `json:"rtt_ms"`
	ReadAt time.Time `json:"read_at"`
	From   string    `json:"from"`
	To     string    `json:"to"`
	SetMS  float64   `json:"set_ms"`
	OverMS float64   `json:"over_ms"`
}

// AdmissionRecord is what the launcher writes at the end of each attempt's launch, once its Job is
// admitted and its pod Ready, once it has refused the node the scheduler placed the pod on, once
// Kueue has evicted its Workload, or once the run's bound has passed: when it submitted the run's
// first attempt, from which the bound runs, the bound, how the launch ended (End: launchReady,
// launchRefused, launchEvicted or launchTimedOut), each refusal of the run's attempts so far, in
// order, the Job's compute class as read at that end, and the attempt's Job. WithinBound says the
// attempt's pod was Ready within the bound of the run's first submission.
type AdmissionRecord struct {
	SubmittedAt  time.Time           `json:"submitted_at"`
	BoundS       float64             `json:"bound_s"`
	ReadAt       time.Time           `json:"read_at"`
	WithinBound  bool                `json:"within_bound"`
	End          string              `json:"end"`
	Refusals     []NodeRefusal       `json:"refusals"`
	ComputeClass *LaunchComputeClass `json:"compute_class"`
	Jobs         []JobAdmission      `json:"jobs"`
}

// The ways a launch ends: its pod Ready; its pod on a node the launcher refuses (NodeRefusal), or
// the run's bound passed after a refusal; its Workload evicted by Kueue before either; or the bound
// passed with no refusal.
const (
	launchReady    = "ready"
	launchRefused  = "refused"
	launchEvicted  = "evicted"
	launchTimedOut = "timed_out"
)

// NodeRefusal is the launcher's refusal of an attempt's node: the attempt's Job, the node, why
// (Reason: refusalMachineFamily or refusalCoTenant), the node's machine family and type, the other
// build pods on it that a deciding run refused it for, when the launcher refused it, the time from
// the attempt's submission to then, which the run lost, and whether the launcher deleted the Job
// then, so that nothing more of the attempt ran on that node.
type NodeRefusal struct {
	Job           string    `json:"job"`
	Node          string    `json:"node"`
	Reason        string    `json:"reason"`
	MachineFamily string    `json:"machine_family"`
	MachineType   string    `json:"machine_type"`
	CoTenants     []NodePod `json:"co_tenants"`
	RefusedAt     time.Time `json:"refused_at"`
	LostS         float64   `json:"lost_s"`
	JobDeleted    bool      `json:"job_deleted"`
}

// Why the launcher refuses a node: a timing run measures only on C4D (timingMachineErr), and a
// deciding run shares its node with no other build pod (NodePod.jobPod).
const (
	refusalMachineFamily = "machine_family"
	refusalCoTenant      = "co_tenant"
)

// attemptFolder is the folder, under the cluster folder, of what the launcher writes of the attempt
// whose Job is job: its admission record, its readings of the node's pods and the end of its watch.
// Each attempt has its own, so that the driver of one reads none of another's.
func attemptFolder(job string) string { return "jobs/" + job + "/" }

// NodeWatch is the end of the launcher's watch of an attempt's node (WatchNode): how it ended and
// when, the last state it read of the Job, nil where no read of it answered, how many readings of
// the node's pods it wrote, how many reads of the Job or the node's pods, or writes of a reading,
// failed, and the refusal that ended it, nil where none did. The Job ends after the driver writes
// the run's record, so no record holds it.
type NodeWatch struct {
	End         string       `json:"end"`
	EndedAt     time.Time    `json:"ended_at"`
	JobState    *JobState    `json:"job_state"`
	Readings    int          `json:"readings"`
	FailedReads int          `json:"failed_reads"`
	Refusal     *NodeRefusal `json:"refusal"`
}

// The ways the watch of an attempt's node ends: the Job read complete, the Job read failed, the Job
// read not found before it read either, a reading of a deciding run's node held another build pod,
// so the launcher refused the node and deleted the Job, or one Watch past the Job's active deadline
// from its admission passed first. Only a complete end of the run's last attempt leaves
// `envoy-job launch` with no error.
const (
	watchComplete = "complete"
	watchFailed   = "failed"
	watchDeleted  = "deleted"
	watchRefused  = "refused"
	watchUnended  = "unended"
)

// JobState is one read of the manager's Job: active, complete or failed, the reason of its
// Complete or Failed condition ("" while active), and when it was read.
type JobState struct {
	State  string    `json:"state"`
	Reason string    `json:"reason"`
	ReadAt time.Time `json:"read_at"`
}

// JobAdmission is one Job's: its name and role, when the launcher submitted it, when the manager
// created it, when Kueue admitted its Workload, and when its first pod was Ready, each null where it
// has not been, and that pod's node, or where no pod was Ready the node of one the scheduler placed,
// with the node's zone, the compute class that made it, its machine type, when it was created and
// its disks. NATSStores is each NATS server's JetStream store as the Job declares it, NodePods the
// other pods on the node at the launch's end, Workload the Job's Kueue Workload as the launcher read
// it on the manager, and Events each event of its pods, its Workload and itself as kubectl answered
// them at the launch's end, each null where not read.
type JobAdmission struct {
	Name          string          `json:"name"`
	Role          string          `json:"role"`
	SubmittedAt   time.Time       `json:"submitted_at"`
	CreatedAt     *time.Time      `json:"created_at"`
	AdmittedAt    *time.Time      `json:"admitted_at"`
	ReadyAt       *time.Time      `json:"ready_at"`
	Pod           string          `json:"pod"`
	Node          string          `json:"node"`
	Zone          string          `json:"zone"`
	ComputeClass  string          `json:"compute_class"`
	MachineType   string          `json:"machine_type"`
	NodeCreatedAt *time.Time      `json:"node_created_at"`
	NodeDisks     *NodeDisks      `json:"node_disks"`
	NATSStores    []NATSStore     `json:"nats_stores"`
	NodePods      *NodePods       `json:"node_pods"`
	Workload      *LaunchWorkload `json:"workload"`
	Events        []LaunchEvent   `json:"events"`
}

// NodeDisks is a node's disks as its labels and status show them: its boot disk's type and size in
// GB (cloud.google.com/gke-boot-disk and cloud.google.com/gke-boot-disk-size, the size null where
// the node names none), whether its ephemeral storage, which holds every emptyDir of default
// medium, is on local SSD (cloud.google.com/gke-ephemeral-storage-local-ssd), and that storage's
// capacity (status.capacity).
type NodeDisks struct {
	BootDiskType      string `json:"boot_disk_type"`
	BootDiskSizeGB    *int   `json:"boot_disk_size_gb"`
	EphemeralLocalSSD bool   `json:"ephemeral_local_ssd"`
	EphemeralStorage  string `json:"ephemeral_storage"`
}

// NATSStore is a NATS server's JetStream store as the Job declares it: its directory, the mount
// that holds it with the volume's name, kind, medium and size limit, and the disk that backs it on
// the run's node (Disk: the storeDisk values, "" where the node's disks were not read).
type NATSStore struct {
	Server    string `json:"server"`
	Dir       string `json:"dir"`
	MountPath string `json:"mount_path"`
	Volume    string `json:"volume"`
	Kind      string `json:"kind"`
	Medium    string `json:"medium"`
	SizeLimit string `json:"size_limit"`
	Disk      string `json:"disk"`
}

// The disks that back a NATS store: the node's boot disk or local SSD for an emptyDir of default
// medium, as the node's ephemeral storage lies, memory for an emptyDir of medium Memory, and other
// for any other volume.
const (
	storeDiskBoot     = "boot_disk"
	storeDiskLocalSSD = "local_ssd"
	storeDiskMemory   = "memory"
	storeDiskOther    = "other"
)

// NodePods is one reading of the pods on the run's node other than the run's own, as the issue
// pod's kubectl answered it: when, the node, and each pod that had not ended.
type NodePods struct {
	ReadAt time.Time `json:"read_at"`
	Node   string    `json:"node"`
	Pods   []NodePod `json:"pods"`
}

// NodePod is a pod on the run's node: its namespace, name and CPU request, its containers'
// requests summed, in millicores, the kind of its controlling owner ("" for none, as a static
// pod's), and the Job its batch.kubernetes.io/job-name label names ("" for none).
type NodePod struct {
	Namespace   string `json:"namespace"`
	Name        string `json:"name"`
	CPURequestM int64  `json:"cpu_request_m"`
	OwnerKind   string `json:"owner_kind"`
	JobName     string `json:"job_name"`
}

// jobPod is whether the pod is a Job's, a build's in any namespace, as its owner or its label says.
func (p NodePod) jobPod() bool { return p.OwnerKind == "Job" || p.JobName != "" }

// LaunchWorkload is a Job's Kueue Workload as the launcher read it on the manager at each poll: its
// name, the worker MultiKueue placed it on ("" where none), each state of its conditions that a
// read answered, in the order first read, so that a condition that changed during the launch keeps
// each transition, and its requeue state and evictions as the last read answered them.
type LaunchWorkload struct {
	Name       string             `json:"name"`
	Cluster    string             `json:"cluster"`
	Conditions []LaunchCondition  `json:"conditions"`
	Requeue    *WorkloadRequeue   `json:"requeue"`
	Evictions  []WorkloadEviction `json:"evictions"`
}

// LaunchCondition is one Kubernetes condition as read: its type, status, reason and message, and
// its last transition.
type LaunchCondition struct {
	Type    string    `json:"type"`
	Status  string    `json:"status"`
	Reason  string    `json:"reason"`
	Message string    `json:"message"`
	At      time.Time `json:"at"`
}

// WorkloadRequeue is a Workload's requeue state: how many times Kueue requeued it, and when it
// next admits it again, null where it names no time.
type WorkloadRequeue struct {
	Count     int        `json:"count"`
	RequeueAt *time.Time `json:"requeue_at"`
}

// WorkloadEviction is a Workload's count of evictions for one reason and underlying cause.
type WorkloadEviction struct {
	Reason          string `json:"reason"`
	UnderlyingCause string `json:"underlying_cause"`
	Count           int    `json:"count"`
}

// LaunchEvent is one Kubernetes event as kubectl answered it: the object it is of (kind/name), its
// type, reason, message and the component that reported it, and how many times it happened from
// its first time to its last.
type LaunchEvent struct {
	Object  string     `json:"object"`
	Type    string     `json:"type"`
	Reason  string     `json:"reason"`
	Message string     `json:"message"`
	Source  string     `json:"source"`
	Count   int        `json:"count"`
	FirstAt *time.Time `json:"first_at"`
	LastAt  *time.Time `json:"last_at"`
}

// LaunchComputeClass is the compute class the Job's pod selects as read at the launch's end: its
// conditions, and each priority's conditions, where GKE says why it scales up no machine of that
// priority, such as an active capacity cooldown.
type LaunchComputeClass struct {
	Name       string                 `json:"name"`
	ReadAt     time.Time              `json:"read_at"`
	Conditions []LaunchCondition      `json:"conditions"`
	Priorities []ComputeClassPriority `json:"priorities"`
}

// ComputeClassPriority is one priority's status of a compute class: its identifier and conditions.
type ComputeClassPriority struct {
	Identifier string            `json:"identifier"`
	Conditions []LaunchCondition `json:"conditions"`
}

// timingMachineFamily is the prefix of the machine types of C4D, the one family a timing run
// measures on: the benchmark compares its runs' times, which another family's processors and disks
// would change, so the launcher refuses a node of another family, to which the Job's class falls
// back, as soon as the run's pod is placed on it, and a record of such a node is no measurement.
const timingMachineFamily = "c4d-"

// timingMachineErr refuses a Job whose pod's node has no C4D machine type, or none read.
func (j JobAdmission) timingMachineErr() error {
	if strings.HasPrefix(j.MachineType, timingMachineFamily) {
		return nil
	}
	return fmt.Errorf("%s's pod's node %q has machine type %q: a timing run measures only on C4D", j.Name, j.Node, j.MachineType)
}

// timingMachineErr refuses an admission record that is missing or holds no Job, so shows no
// machine type, or that holds a Job of a node of no C4D machine type.
func (a *AdmissionRecord) timingMachineErr() error {
	if a == nil || len(a.Jobs) == 0 {
		return errors.New("the record holds no admission of the run's Job, so no machine type it ran on: a timing run measures only on C4D")
	}
	var errs []error
	for _, j := range a.Jobs {
		errs = append(errs, j.timingMachineErr())
	}
	return errors.Join(errs...)
}

// decidingNodeErr refuses a deciding run's readings of its node's pods, the admission record's at
// the launch's end and those taken during the run, that do not show the run's pod alone among the
// Jobs' pods there, of any namespace: a run with no reading at the launch's end or none during the
// run, since nothing then shows who shared the node, and a run whose readings hold another Job's
// pod, named once each at the first reading that held it. A DaemonSet's pod and a static pod do
// not count.
func decidingNodeErr(admission *AdmissionRecord, during []NodePods) error {
	var readings []NodePods
	if admission != nil {
		for _, j := range admission.Jobs {
			if j.NodePods != nil {
				readings = append(readings, *j.NodePods)
			}
		}
	}
	switch {
	case len(readings) == 0:
		return errors.New("the launcher read no pods on the run's node at the launch's end: a deciding run measures only on a node no other build pod shares")
	case len(during) == 0:
		return errors.New("the launcher read no pods on the run's node during the run: a deciding run measures only on a node no other build pod shares")
	}
	var errs []error
	named := map[string]bool{}
	for _, r := range append(readings, during...) {
		for _, p := range r.Pods {
			if !p.jobPod() || named[p.Namespace+"/"+p.Name] {
				continue
			}
			named[p.Namespace+"/"+p.Name] = true
			errs = append(errs, fmt.Errorf("node %s held the build pod %s/%s of Job %q, requesting %dm CPU, at %s: a deciding run measures only on a node no other build pod shares",
				r.Node, p.Namespace, p.Name, p.JobName, p.CPURequestM, r.ReadAt.Format(time.RFC3339)))
		}
	}
	return errors.Join(errs...)
}

// readAdmission reads the launcher's record of the attempt whose Job is job from store, the
// cluster folder; nil where it wrote none.
func readAdmission(ctx context.Context, store ObjectReader, job string) (*AdmissionRecord, error) {
	var a AdmissionRecord
	if err := readJSON(ctx, store, attemptFolder(job)+admissionObject, "", &a); errors.Is(err, ErrNotFound) {
		return nil, nil
	} else if err != nil {
		return nil, fmt.Errorf("the launcher's admission record: %w", err)
	}
	return &a, nil
}

// checkServerVersion runs cmd, bin's --version, and answers the version it reports, refusing one
// other than want.
func checkServerVersion(cmd *exec.Cmd, bin, want string) (string, error) {
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("%s --version: %w: %s", bin, err, bytes.TrimSpace(out.Bytes()))
	}
	reported := strings.TrimSpace(out.String())
	fields := strings.Fields(reported)
	if len(fields) == 0 {
		return "", fmt.Errorf("%s --version reported nothing", bin)
	}
	got := strings.TrimPrefix(fields[len(fields)-1], "v")
	if got != strings.TrimPrefix(want, "v") {
		return "", fmt.Errorf("the NATS image's nats-server reports %q, not the run's -nats-version %s: the run does not start", reported, want)
	}
	return got, nil
}

// nativeJobsRecord is the record's cluster.native_jobs of what the run has read, with admission
// and the launcher's readings of the node's pods. w.recordMu is held.
func (w *loadWorkload) nativeJobsRecord(admission *AdmissionRecord, nodePods []NodePods) NativeJobsRecord {
	return NativeJobsRecord{ProductionRouteRTT: w.native.run.RouteRTT, Routes: nonNilSlice(w.natsRoutes), Links: nonNilSlice(w.natsLinks), Pod: w.nativePod, Production: w.production,
		GateOnly: w.native.run.GateOnly, Reach: nonNilSlice(w.natsReach), Admission: admission, NodePods: nonNilSlice(nodePods)}
}

// startNativeCluster makes a native run's cluster section, which the record holds from the run's
// start whatever fails later: what the run has read under native_jobs, and the chart, servers,
// accounts and streams, none yet, that preparation fills.
func (w *loadWorkload) startNativeCluster() {
	w.recordMu.Lock()
	defer w.recordMu.Unlock()
	w.cluster = map[string]any{"chart_archive": natsChartArchive, "servers": []any{}, "accounts": []any{}, "streams": []any{},
		"native_jobs": w.nativeJobsRecord(nil, nil), "native_storage": nativeStorage(w.native.run.Settings)}
}

// nativeCluster is a native run's cluster section with native_jobs as the run has read it so far,
// nil on the listener.
func (w *loadWorkload) nativeCluster() map[string]any {
	if w.native == nil {
		return nil
	}
	w.recordMu.Lock()
	defer w.recordMu.Unlock()
	w.cluster["native_jobs"] = w.nativeJobsRecord(nil, nil)
	return w.cluster
}

// readNativeProduction reads the launcher's reading of production from the cluster folder into the
// record, and refuses a run with none, or whose NATS version is not the one production serves.
func (w *loadWorkload) readNativeProduction(ctx context.Context) error {
	var production ProductionSpread
	if err := readJSON(ctx, w.opts.ClusterFolder, productionObject, "", &production); err != nil {
		return fmt.Errorf("load cluster: the launcher's reading of production (envoy-job launch writes it before the submission): %w", err)
	}
	w.recordMu.Lock()
	w.production = &production
	w.recordMu.Unlock()
	if err := production.versionCheck(w.native.run.NATSVersion); err != nil {
		return fmt.Errorf("load cluster: the run does not start: %w", err)
	}
	return nil
}

// finishNativeRecord fills the record's cluster.native_jobs with the launcher's admission record
// and readings of the node's pods of the run's own attempt, its Job's (attemptFolder), never those
// of an attempt before it, and with the launcher's reading of production where the run read none,
// into load where the run has its sections. A read that fails fails the finalization without
// holding the rest of it, and so does an admission record that does not show the run's Job on a
// C4D node (timingMachineErr). A run whose servers its runtime options give, as a test's are, has
// no cluster folder and reads none of them.
func (w *loadWorkload) finishNativeRecord(ctx context.Context, load *LoadSections) []FailureRecord {
	var failures []FailureRecord
	fail := func(err error) {
		failures = append(failures, FailureRecord{Kind: "workload", Detail: err.Error(), At: new(time.Now().UTC())})
	}
	var admission *AdmissionRecord
	var nodePods []NodePods
	if w.opts.ClusterFolder != nil {
		var err error
		if admission, err = readAdmission(ctx, w.opts.ClusterFolder, w.nativePod.Job); err != nil {
			fail(err)
		} else if err := admission.timingMachineErr(); err != nil {
			fail(fmt.Errorf("the run is no timing measurement: %w", err))
		}
		if nodePods, err = readNodePods(ctx, w.opts.ClusterFolder, w.nativePod.Job); err != nil {
			fail(err)
		}
		w.recordMu.Lock()
		read := w.production != nil
		w.recordMu.Unlock()
		if !read {
			var production ProductionSpread
			switch err := readJSON(ctx, w.opts.ClusterFolder, productionObject, "", &production); {
			case errors.Is(err, ErrNotFound):
			case err != nil:
				fail(fmt.Errorf("the launcher's reading of production: %w", err))
			default:
				w.recordMu.Lock()
				w.production = &production
				w.recordMu.Unlock()
			}
		}
	}
	w.recordMu.Lock()
	defer w.recordMu.Unlock()
	w.cluster["native_jobs"] = w.nativeJobsRecord(admission, nodePods)
	if load != nil {
		load.Cluster = workloadRaw(w.cluster)
	}
	return failures
}

// readNodePods reads each reading of the node's pods that the launcher wrote under the folder of
// the attempt whose Job is job, of the cluster folder store, while the attempt's pod ran, in the
// order it took them, keeping those read before a failure.
func readNodePods(ctx context.Context, store ObjectReader, job string) ([]NodePods, error) {
	objects, err := store.ListObjects(ctx, attemptFolder(job)+nodePodsFolder)
	if err != nil {
		return nil, fmt.Errorf("list the launcher's readings of the node's pods: %w", err)
	}
	slices.SortFunc(objects, func(a, b ObjectInfo) int { return strings.Compare(a.Object, b.Object) })
	readings := make([]NodePods, 0, len(objects))
	for _, o := range objects {
		var reading NodePods
		if err := readJSON(ctx, store, o.Object, o.Generation, &reading); err != nil {
			return readings, fmt.Errorf("the launcher's reading of the node's pods %s: %w", o.Object, err)
		}
		readings = append(readings, reading)
	}
	return readings, nil
}

// routeProxyAddress is the loopback address of server's delay proxy that peer's routes dial.
func (s WorkloadServer) routeProxyAddress(peer string) string {
	return net.JoinHostPort(loopbackHost, strconv.Itoa(s.RouteProxyPorts[peer]))
}

// clusterRoutes are the routes server dials and the cluster address it advertises to its peers. On
// a native run each route dials the delay proxy of its own link, before the peer's cluster port, so
// each route carries production's round trip of its link; and the server advertises a port where
// nothing listens, so a route a server would dial from a peer's gossip, which would cross no
// proxy, fails at its one attempt (nats-server gives an implicit route cluster.connect_retries
// attempts, none by default), and every route stays on the links each server's config names. On
// the listener each route dials the peer's cluster port.
func (w *loadWorkload) clusterRoutes(server WorkloadServer) (routes []string, advertise string) {
	for _, peer := range w.opts.Servers {
		switch {
		case peer.Name == server.Name:
		case w.native != nil:
			routes = append(routes, "nats://"+peer.routeProxyAddress(server.Name))
		default:
			routes = append(routes, "nats://"+peer.hostPort(peer.ClusterPort))
		}
	}
	if w.native != nil {
		advertise = server.hostPort(server.AdvertisePort)
	}
	return routes, advertise
}

// routeProxyConfig is server's route proxy file: for each peer, a delay proxy to the server's
// cluster port that the peer's routes dial, which adds production's round trip of the link from
// the peer to the server; it relays NATS routes and so keeps no request.
func (w *loadWorkload) routeProxyConfig(server WorkloadServer) replicaProxyConfig {
	config := replicaProxyConfig{Cluster: true}
	for _, peer := range w.opts.Servers {
		if peer.Name == server.Name {
			continue
		}
		link, _ := w.native.run.RouteRTT.link(peer.Name, server.Name)
		config.Routes = append(config.Routes, replicaProxyRoute{Server: server.Name, From: peer.Name, Listen: server.routeProxyAddress(peer.Name),
			Target: server.hostPort(server.ClusterPort), RoundTripMS: link.RoundTripMS})
	}
	return config
}

// nativeRouteRTTOver is how far above production's reading of a link the median of the round trips
// its routes read may be at the gate.
const nativeRouteRTTOver = 150 * time.Microsecond

// NATSLinkRTT is one route link as the gate reads it: production's reading of the link, a median
// over a day of its flows' round trips; how many of the routes that cross it the servers read; the
// median and the most of those readings, each one PING and PONG through two servers; and how far
// the median is above production's reading.
type NATSLinkRTT struct {
	From     string  `json:"from"`
	To       string  `json:"to"`
	SetMS    float64 `json:"set_ms"`
	Routes   int     `json:"routes"`
	MedianMS float64 `json:"median_ms"`
	MaxMS    float64 `json:"max_ms"`
	OverMS   float64 `json:"over_ms"`
}

// routeGate is each link that routes cross, in order, as the gate reads it from routes, each of
// which names its link and that link's reading; and the gate's refusal, naming each route that read
// less than its link's reading, which only a route that crossed no delay proxy can, and each link
// whose routes' median is more than nativeRouteRTTOver above its reading.
func routeGate(routes []NATSRouteRTT) ([]NATSLinkRTT, error) {
	var errs []error
	readings := map[[2]string][]float64{}
	set := map[[2]string]float64{}
	for _, r := range routes {
		if r.RTTMS < r.SetMS {
			errs = append(errs, fmt.Errorf("load cluster: %s's route to %s read %s, below production's %.3f ms on the link from %s to %s, so it crossed no delay proxy",
				r.Server, r.Remote, r.RTT, r.SetMS, r.From, r.To))
		}
		key := [2]string{r.From, r.To}
		readings[key], set[key] = append(readings[key], r.RTTMS), r.SetMS
	}
	links := make([]NATSLinkRTT, 0, len(readings))
	for _, key := range slices.SortedFunc(maps.Keys(readings), func(a, b [2]string) int { return strings.Compare(a[0]+" "+a[1], b[0]+" "+b[1]) }) {
		ms := slices.Sorted(slices.Values(readings[key]))
		median := (ms[(len(ms)-1)/2] + ms[len(ms)/2]) / 2
		link := NATSLinkRTT{From: key[0], To: key[1], SetMS: set[key], Routes: len(ms), MedianMS: median, MaxMS: ms[len(ms)-1], OverMS: median - set[key]}
		if link.OverMS > float64(nativeRouteRTTOver)/float64(time.Millisecond) {
			errs = append(errs, fmt.Errorf("load cluster: the %d routes on the link from %s to %s read a median of %.3f ms, %.3f ms above production's %.3f ms, past the %s the median may be",
				link.Routes, link.From, link.To, link.MedianMS, link.OverMS, link.SetMS, nativeRouteRTTOver))
		}
		links = append(links, link)
	}
	return links, errors.Join(errs...)
}

// readRoutes reads each server's /routez and keeps each route's round trip for the record
// (NativeJobsRecord.Routes), with the link it crosses, production's reading of that link and how
// far above it the round trip is, and each link as the gate reads it (NativeJobsRecord.Links); it
// fails where the gate refuses (routeGate), after keeping them all.
func (w *loadWorkload) readRoutes(ctx context.Context) error {
	var routes []NATSRouteRTT
	for _, server := range w.opts.Servers {
		raw, err := w.monitorRead(ctx, server, "/routez")
		if err != nil {
			return fmt.Errorf("load cluster: %s's routes: %w", server.Name, err)
		}
		readAt := time.Now().UTC()
		var routez struct {
			Routes []struct {
				RemoteName string `json:"remote_name"`
				IP         string `json:"ip"`
				Port       int    `json:"port"`
				RTT        string `json:"rtt"`
			} `json:"routes"`
		}
		if err := json.Unmarshal(raw, &routez); err != nil {
			return fmt.Errorf("load cluster: %s's routes: %w", server.Name, err)
		}
		for _, r := range routez.Routes {
			remote := slices.IndexFunc(w.opts.Servers, func(s WorkloadServer) bool { return s.Name == r.RemoteName })
			if remote < 0 {
				return fmt.Errorf("load cluster: %s has a route to %q, no server of the run", server.Name, r.RemoteName)
			}
			// A route crosses the proxy of the server it dialed. /routez's did_solicit cannot say
			// which: a server that closes its own duplicate route marks the peer's route it keeps
			// as solicited (nats-server's handleDuplicateRoute). Its remote address can: the peer's
			// proxy where this server dialed it, and that proxy's own outbound address where the
			// peer did.
			route := NATSRouteRTT{Server: server.Name, Remote: r.RemoteName, RTT: r.RTT, ReadAt: readAt, From: r.RemoteName, To: server.Name}
			if net.JoinHostPort(r.IP, strconv.Itoa(r.Port)) == w.opts.Servers[remote].routeProxyAddress(server.Name) {
				route.From, route.To = server.Name, r.RemoteName
			}
			if d, err := time.ParseDuration(r.RTT); err == nil {
				route.RTTMS = float64(d) / float64(time.Millisecond)
			}
			link, ok := w.native.run.RouteRTT.link(route.From, route.To)
			if !ok {
				return fmt.Errorf("load cluster: %s's route to %s crosses the link from %s to %s, which production's reading holds none of", server.Name, r.RemoteName, route.From, route.To)
			}
			route.SetMS, route.OverMS = link.RoundTripMS, route.RTTMS-link.RoundTripMS
			routes = append(routes, route)
		}
	}
	links, err := routeGate(routes)
	w.recordMu.Lock()
	w.natsRoutes, w.natsLinks = routes, links
	w.recordMu.Unlock()
	return err
}

// reachNATSServers reaches each NATS server's client and cluster ports, each of its route delay
// proxies and its control directory from the driver, and from each replica's supervisor, which
// reaches the client port through the replica's delay proxy too (NodeSupervisor.reach), and keeps
// each reach for the record (NativeJobsRecord.Reach). It fails naming each address one of them did
// not reach.
func (w *loadWorkload) reachNATSServers(ctx context.Context) error {
	var targets []reachTarget
	for _, server := range w.opts.Servers {
		targets = append(targets,
			reachTarget{Server: server.Name, Port: "client", Address: server.hostPort(server.ClientPort)},
			reachTarget{Server: server.Name, Port: "cluster", Address: server.hostPort(server.ClusterPort)})
		for _, peer := range w.opts.Servers {
			if peer.Name != server.Name {
				targets = append(targets, reachTarget{Server: server.Name, Port: "cluster_via_proxy", Address: server.routeProxyAddress(peer.Name)})
			}
		}
		targets = append(targets, reachTarget{Server: server.Name, Port: "control", Address: server.ControlDir})
	}
	var reach []NATSReach
	for _, target := range targets {
		reach = append(reach, reachAddress(ctx, "driver", target.Server, target.Port, target.Address))
	}
	var errs []error
	for i := range w.native.run.Settings.Replicas {
		id := fanoutInstanceID(i)
		proxies, _ := w.replicaProxies(i)
		if err := writeControlFile(w.replicaControlDir(id), "proxy.json", workloadRaw(proxies)); err != nil {
			return err
		}
		body, err := json.Marshal(reachRequest{From: id, Targets: targets})
		if err != nil {
			return err
		}
		answer, err := w.requestBody(ctx, w.replicaControlDir(id), "reach", body)
		if err != nil {
			errs = append(errs, fmt.Errorf("load cluster: %s's reach: %w", id, err))
			continue
		}
		reach = append(reach, answer.Reach...)
	}
	for _, r := range reach {
		if !r.OK {
			errs = append(errs, fmt.Errorf("load cluster: %s did not reach %s's %s at %s: %s", r.From, r.Server, r.Port, r.Address, r.Error))
		}
	}
	w.recordMu.Lock()
	w.natsReach = append(w.natsReach, reach...)
	w.recordMu.Unlock()
	return errors.Join(errs...)
}

// writeControlFile writes data as name in the control directory dir, mode 0600, which it makes.
func writeControlFile(dir, name string, data []byte) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, name), data, 0o600)
}
