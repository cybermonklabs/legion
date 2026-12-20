package envoyload

import (
	"bytes"
	"context"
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

// launchPoll is how often the launcher reads each Job's Workload and pods.
const launchPoll = 5 * time.Second

// LaunchOptions are LaunchJobs's: the rendered manifest, every Job of one run; Kubectl, which runs
// kubectl with args and stdin and answers its standard output (the issue pod's kubectl routes a
// build namespace's Jobs and Workloads to the manager and a Job's pods to its worker); Store, the
// store of the cluster folder Prefix of Bucket; and the bound each Job's pod must be Ready within,
// from the submission, read Poll apart (launchPoll where 0).
type LaunchOptions struct {
	Manifest []byte
	Kubectl  func(ctx context.Context, stdin []byte, args ...string) ([]byte, error)
	Store    func(bucket, prefix string) ObjectStore
	Bound    time.Duration
	Poll     time.Duration
}

// launchJob is one Job of the manifest as the launcher submits and reads it: its zones, from its
// node affinity, and a NATS Job's NATS version; podErr is the last failed read of its pods, ""
// once one reads.
type launchJob struct {
	doc         []byte
	role        string
	zones       []string
	natsVersion string
	name, uid   string
	admission   JobAdmission
	podErr      string
}

// LaunchJobs reads production's spread and the NATS version its hub serves, and refuses, submitting
// nothing, a run whose NATS version or Jobs' zones are not production's; it writes that reading
// under the run's cluster folder (productionObject), where the driver's gate reads it, and only
// then submits every Job of the manifest together. It then reads each Job's admission on the
// manager and its first pod's Ready time, node and zone on the worker until every one is Ready or
// the bound has passed, and writes what it read under the cluster folder (admissionObject), where
// the driver reads it into the run's record before its end. It fails, naming each Job, where one
// was not admitted or not Ready within the bound.
func LaunchJobs(ctx context.Context, o LaunchOptions) (AdmissionRecord, error) {
	jobs, bucket, folder, run, err := launchManifest(o.Manifest)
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
	natsZones := make([]string, 0, len(jobs)-1)
	for _, job := range jobs[1:] {
		natsZones = append(natsZones, strings.Join(job.zones, ","))
	}
	if err := spread.check(jobs[1].natsVersion, natsZones, jobs[0].zones); err != nil {
		return AdmissionRecord{}, fmt.Errorf("envoy-job launch: the run does not stand as production does, and nothing was submitted: %w", err)
	}
	store := o.Store(bucket, ClusterPrefix(folder, run))
	if _, err := store.InsertOnce(ctx, productionObject, "application/json", workloadRaw(spread)); err != nil {
		return AdmissionRecord{}, fmt.Errorf("envoy-job launch: write production's reading: %w", err)
	}
	record := AdmissionRecord{SubmittedAt: time.Now().UTC(), BoundS: o.Bound.Seconds()}
	for _, job := range jobs {
		out, err := o.Kubectl(ctx, job.doc, "-n", "builds", "create", "-o", "json", "-f", "-")
		if err != nil {
			return record, fmt.Errorf("envoy-job launch: create the %s Job: %w", job.role, err)
		}
		var created struct {
			Metadata struct {
				Name              string    `json:"name"`
				UID               string    `json:"uid"`
				CreationTimestamp time.Time `json:"creationTimestamp"`
			} `json:"metadata"`
		}
		if err := json.Unmarshal(out, &created); err != nil || created.Metadata.Name == "" || created.Metadata.UID == "" {
			return record, fmt.Errorf("envoy-job launch: kubectl answered the %s Job's create with no name and uid: %v", job.role, err)
		}
		job.name, job.uid = created.Metadata.Name, created.Metadata.UID
		job.admission = JobAdmission{Name: job.name, Role: job.role}
		if !created.Metadata.CreationTimestamp.IsZero() {
			job.admission.CreatedAt = new(created.Metadata.CreationTimestamp.UTC())
		}
	}
	deadline := record.SubmittedAt.Add(o.Bound)
	for {
		ready := true
		for _, job := range jobs {
			if err := launchRead(ctx, o.Kubectl, job); err != nil {
				return record, err
			}
			ready = ready && job.admission.AdmittedAt != nil && job.admission.ReadyAt != nil
		}
		if ready || !time.Now().Before(deadline) {
			break
		}
		if err := workloadSleep(ctx, min(poll, time.Until(deadline)+time.Millisecond)); err != nil {
			return record, err
		}
	}
	for _, job := range jobs {
		if job.admission.ReadyAt == nil {
			continue
		}
		if job.admission.Zone, err = nodeZone(ctx, o.Kubectl, job.admission.Node); err != nil {
			return record, fmt.Errorf("envoy-job launch: %s's node: %w", job.name, err)
		}
	}
	record.ReadAt, record.WithinBound = time.Now().UTC(), true
	var late []string
	for _, job := range jobs {
		record.Jobs = append(record.Jobs, job.admission)
		a := job.admission
		if a.AdmittedAt == nil || a.ReadyAt == nil || a.ReadyAt.After(deadline) {
			record.WithinBound = false
			late = append(late, fmt.Sprintf("%s (admitted %s, Ready %s%s)", a.Name, launchTime(a.AdmittedAt), launchTime(a.ReadyAt), job.podErr))
		}
	}
	if _, err := store.InsertOnce(ctx, admissionObject, "application/json", workloadRaw(record)); err != nil {
		return record, fmt.Errorf("envoy-job launch: write the admission record: %w", err)
	}
	if len(late) > 0 {
		return record, fmt.Errorf("envoy-job launch: within %s of the submission %s", o.Bound, strings.Join(late, ", "))
	}
	return record, nil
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

// launchManifest splits a rendered manifest into its Jobs, the driver's first, each with the zones
// its node affinity names and a NATS Job's NATS version, and reads the run's bucket, results folder
// and id from the driver container's environment.
func launchManifest(manifest []byte) (jobs []*launchJob, bucket, folder, run string, err error) {
	dec := yaml.NewDecoder(bytes.NewReader(manifest))
	for {
		var doc yaml.Node
		if err := dec.Decode(&doc); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, "", "", "", fmt.Errorf("envoy-job launch: the manifest is not YAML: %w", err)
		}
		var job struct {
			Spec struct {
				Template struct {
					Spec struct {
						Affinity struct {
							NodeAffinity struct {
								Required struct {
									Terms []struct {
										Expressions []struct {
											Key    string   `yaml:"key"`
											Values []string `yaml:"values"`
										} `yaml:"matchExpressions"`
									} `yaml:"nodeSelectorTerms"`
								} `yaml:"requiredDuringSchedulingIgnoredDuringExecution"`
							} `yaml:"nodeAffinity"`
						} `yaml:"affinity"`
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
		if err := doc.Decode(&job); err != nil || len(job.Spec.Template.Spec.Containers) == 0 {
			return nil, "", "", "", fmt.Errorf("envoy-job launch: document %d of the manifest is no Job with a container (%v)", len(jobs)+1, err)
		}
		data, err := yaml.Marshal(&doc)
		if err != nil {
			return nil, "", "", "", err
		}
		first := job.Spec.Template.Spec.Containers[0]
		j := &launchJob{doc: data, role: first.Name}
		for _, term := range job.Spec.Template.Spec.Affinity.NodeAffinity.Required.Terms {
			for _, e := range term.Expressions {
				if e.Key == zoneLabel {
					j.zones = append(j.zones, e.Values...)
				}
			}
		}
		for _, e := range first.Env {
			switch {
			case e.Name == "NATS_VERSION":
				j.natsVersion = e.Value
			case first.Name == "driver" && e.Name == "BUCKET":
				bucket = e.Value
			case first.Name == "driver" && e.Name == "RESULTS_FOLDER":
				folder = e.Value
			case first.Name == "driver" && e.Name == "RUN_ID":
				run = e.Value
			}
		}
		jobs = append(jobs, j)
	}
	if len(jobs) == 0 || jobs[0].role != "driver" || bucket == "" || folder == "" || run == "" {
		return nil, "", "", "", errors.New("envoy-job launch: the manifest's first Job is no driver naming BUCKET, RESULTS_FOLDER and RUN_ID")
	}
	if slices.ContainsFunc(jobs[1:], func(j *launchJob) bool { return j.role == "driver" }) {
		return nil, "", "", "", errors.New("envoy-job launch: the manifest holds two driver Jobs")
	}
	if len(jobs) != 1+len(jobServers) || slices.ContainsFunc(jobs[1:], func(j *launchJob) bool { return j.natsVersion == "" || len(j.zones) != 1 }) {
		return nil, "", "", "", errors.New("envoy-job launch: the manifest is no native run's four Jobs, each NATS Job naming its NATS version and its one zone")
	}
	return jobs, bucket, folder, run, nil
}

// launchUsage is `loadgen envoy-job launch`'s usage.
const launchUsage = `usage: loadgen envoy-job launch -manifest <rendered Jobs> [-bound 30m]`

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

// runLaunchCommand is `loadgen envoy-job launch`: it checks the rendered Jobs of -manifest against
// production and submits them through the issue pod's plain kubectl, which routes them and their
// Workloads to the manager and their pods to their worker, and records production's reading and
// each Job's admission, Ready time, node and zone under the run's cluster folder with the metadata
// server's credential.
func runLaunchCommand(args []string) error {
	fs := flag.NewFlagSet("envoy-job launch", flag.ContinueOnError)
	manifest := fs.String("manifest", "", "the rendered Jobs of one run (envoy-job render -out)")
	bound := fs.Duration("bound", NativeNATSWaitBound, "how long after the submission each Job's pod must be Ready")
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
		fmt.Printf("%s %s created %s admitted %s Ready %s on %s in %s\n", job.Role, job.Name, launchTime(job.CreatedAt), launchTime(job.AdmittedAt), launchTime(job.ReadyAt), job.Node, job.Zone)
	}
	return err
}
