package envoyload

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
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

// launchJob is the Job of the manifest as the launcher submits and reads it; podErr is the last
// failed read of its pods, "" once one reads.
type launchJob struct {
	doc       []byte
	name, uid string
	admission JobAdmission
	podErr    string
}

// LaunchJobs reads production's spread and the NATS version its hub serves, and refuses,
// submitting nothing, a run whose NATS version is not production's; it writes that reading under
// the run's cluster folder (productionObject), where the driver's gate reads it, and only then
// submits the run's Job. It then reads the Job's admission on the manager and its first pod's Ready
// time and node on the worker until the pod is Ready or the bound has passed, and the node's zone,
// compute class and machine type, and writes what it read under the cluster folder
// (admissionObject), where the driver reads it into the run's record before its end. It fails,
// naming the Job, where it was not admitted or not Ready within the bound, names a node it could
// not read, and names the node and its machine type where that is not C4D (timingMachineErr).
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
		if (job.admission.AdmittedAt != nil && job.admission.ReadyAt != nil) || !time.Now().Before(deadline) {
			break
		}
		if err := workloadSleep(ctx, min(poll, time.Until(deadline)+time.Millisecond)); err != nil {
			return record, err
		}
	}
	var errs []error
	if job.admission.Node != "" {
		labels, err := nodeLabels(ctx, o.Kubectl, job.admission.Node)
		job.admission.Zone, job.admission.ComputeClass, job.admission.MachineType = labels[zoneLabel], labels[computeClassLabel], labels[machineTypeLabel]
		if err != nil {
			errs = append(errs, fmt.Errorf("envoy-job launch: %s's node: %w", job.name, err))
		} else if err := job.admission.timingMachineErr(); err != nil {
			errs = append(errs, fmt.Errorf("envoy-job launch: %w", err))
		}
	}
	a := job.admission
	record.ReadAt, record.Jobs = time.Now().UTC(), []JobAdmission{a}
	record.WithinBound = a.AdmittedAt != nil && a.ReadyAt != nil && !a.ReadyAt.After(deadline)
	if !record.WithinBound {
		errs = append(errs, fmt.Errorf("envoy-job launch: within %s of the submission %s (admitted %s, Ready %s%s)", o.Bound, a.Name, launchTime(a.AdmittedAt), launchTime(a.ReadyAt), job.podErr))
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

// launchRead reads job's Workload's admission and, once it is admitted, its pods' first Ready time,
// each once it is set. A Job is on a worker only once admitted, and the issue pod's kubectl reads
// its pods there; a pod read that fails is tried again at the next poll, and the Job's line names
// its last error where the bound passes with no Ready pod.
func launchRead(ctx context.Context, kubectl func(context.Context, []byte, ...string) ([]byte, error), job *launchJob) error {
	type condition struct {
		Type               string    `json:"type"`
		Status             string    `json:"status"`
		LastTransitionTime time.Time `json:"lastTransitionTime"`
	}
	var list struct {
		Items []struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Spec struct {
				NodeName string `json:"nodeName"`
			} `json:"spec"`
			Status struct {
				Conditions []condition `json:"conditions"`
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
	if job.admission.AdmittedAt == nil {
		out, err := kubectl(ctx, nil, "-n", "builds", "get", "workloads.kueue.x-k8s.io", "-l", "kueue.x-k8s.io/job-uid="+job.uid, "-o", "json")
		if err != nil {
			return fmt.Errorf("envoy-job launch: read %s's Workload: %w", job.name, err)
		}
		if err := json.Unmarshal(out, &list); err != nil {
			return fmt.Errorf("envoy-job launch: %s's Workloads: %w", job.name, err)
		}
		_, _, job.admission.AdmittedAt = first("Admitted")
	}
	if job.admission.AdmittedAt != nil && job.admission.ReadyAt == nil {
		list.Items = nil
		out, err := kubectl(ctx, nil, "-n", "builds", "get", "pods", "-l", "batch.kubernetes.io/job-name="+job.name, "-o", "json")
		if err != nil {
			job.podErr = fmt.Sprintf("; its pods: %v", err)
			return nil
		}
		if err := json.Unmarshal(out, &list); err != nil {
			return fmt.Errorf("envoy-job launch: %s's pods: %w", job.name, err)
		}
		job.podErr = ""
		job.admission.Pod, job.admission.Node, job.admission.ReadyAt = first("Ready")
	}
	return nil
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
					Containers []struct {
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
	return &launchJob{doc: doc}, bucket, folder, run, version, nil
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
// Job's admission, Ready time and node under the run's cluster folder with the metadata server's
// credential.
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
		fmt.Printf("%s %s created %s admitted %s Ready %s on %s in %s, class %s, machine type %s\n", job.Role, job.Name, launchTime(job.CreatedAt),
			launchTime(job.AdmittedAt), launchTime(job.ReadyAt), job.Node, job.Zone, job.ComputeClass, job.MachineType)
	}
	return err
}
