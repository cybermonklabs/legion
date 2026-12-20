package envoyload

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// A native run is four Jobs pinned to one worker (job.yaml.tmpl): the driver's, which holds the
// driver and the fan-out replicas, and one for each NATS server. The manager serves batch/v1 Jobs
// alone and Kueue admits each Job by itself, so a run can have some of its Jobs admitted and not
// the others; the driver starts no phase until every NATS pod has written its address, and fails
// the run past NativeNATSWaitBound naming each Job that has not (awaitNATSPods). No pod can make a
// Service, so each NATS pod writes its own IP, from the downward API, under the run's cluster
// folder in the bucket, which the driver reads.
const (
	// clusterFolder is the folder of a run, beside its attempts', of what its Jobs' pods and its
	// launcher write (ClusterPrefix).
	clusterFolder = "cluster"
	// natsControlPort is the port of each NATS pod's supervisor control (RunNodeCommand).
	natsControlPort = 7400
	// NativeNATSWaitBound is how long, from its attempt's start, the driver waits for every NATS
	// pod's address; each Job's wait-for-pods-ready annotation gives Kueue the same bound.
	NativeNATSWaitBound = 30 * time.Minute
	// nativeFanoutNATSRoundTrip is the round trip each replica's delay proxy adds between fan-out
	// and each NATS server: the deciding run's recorded delay, the route from fan-out's zone to the
	// hub's.
	nativeFanoutNATSRoundTrip = 45 * time.Millisecond
	// benchmarkNATSImage and benchmarkNATSVersion are a native run's NATS image and version where
	// the render is given none: testnats.HubImage, the clustered hub's next image, which the fence
	// proof runs on too (TestANativeRunsNATSImageDefaultsToTheHubImage holds them equal). The
	// launcher and the driver's gate refuse a run whose version production does not serve
	// (ProductionSpread.check), read at the run.
	benchmarkNATSImage   = "ghcr.io/cybermonklabs/legion/ci@sha256:fa092d225d8f01cf6a2e8dd0cb51f2dc9457a4cabc47996c18eb1c0bd79aa523"
	benchmarkNATSVersion = "2.15.4"
	// admissionObject is the launcher's record of each Job's admission and Ready times, under the
	// cluster folder (LaunchJobs).
	admissionObject = "admission.json"
	// natsPodPoll is how often the driver lists the cluster folder for NATS pods' addresses.
	natsPodPoll = 5 * time.Second
)

// ClusterPrefix is the folder in the bucket of what a native run's NATS pods and its launcher
// write: each NATS pod's address and log, and each Job's admission and Ready times. It lies in the
// run's folder (RunPrefix), where ReadAttemptState reads no attempt.
func ClusterPrefix(folder, run string) string {
	return RunPrefix(folder, run) + clusterFolder + "/"
}

// nativeNATSJobPrefix is the generateName of server's Job in run: the build farm's build-jobs
// policy leaves a build Job's name to the API server, which adds a suffix to it.
func nativeNATSJobPrefix(run, server string) string {
	return "envoy-harness-" + run + "-" + server + "-"
}

// natsAddressObject and natsLogObject are where, under the cluster folder, the pod podUID of
// server writes its address and its server log.
func natsAddressObject(server, podUID string) string { return server + "/" + podUID + "/address.json" }
func natsLogObject(server, podUID string) string     { return server + "/" + podUID + "/server.log" }

// NATSPodAddress is what a NATS pod writes once its supervisor serves: where the driver reaches
// the server and its control, and the nats-server it fetched.
type NATSPodAddress struct {
	Server             string    `json:"server"`
	Job                string    `json:"job"`
	PodName            string    `json:"pod_name"`
	PodUID             string    `json:"pod_uid"`
	PodIP              string    `json:"pod_ip"`
	ControlPort        int       `json:"control_port"`
	NATSServerSHA256   string    `json:"nats_server_sha256"`
	NATSServerVersion  string    `json:"nats_server_version"`
	ContainerStartedAt time.Time `json:"container_started_at"`
	WrittenAt          time.Time `json:"written_at"`
}

// controlURL is the base URL of the pod's supervisor control.
func (a NATSPodAddress) controlURL() string {
	return "http://" + net.JoinHostPort(a.PodIP, strconv.Itoa(a.ControlPort))
}

// NativeNATSPods is where a native run's driver finds its NATS pods: Store reads the run's cluster
// folder, Run is the run's id, which names each NATS Job, and the driver waits until WaitFrom plus
// Bound (natsPodPoll apart where Poll is 0).
type NativeNATSPods struct {
	Store    ObjectReader
	Run      string
	WaitFrom time.Time
	Bound    time.Duration
	Poll     time.Duration
}

// awaitNATSPods reads the address of each of servers' pods from store, the cluster folder, until
// each has one or deadline passes; where a server's pod wrote more than once, as a Job's second
// pod does, the newest address is its. Past the deadline it fails naming each server, with its
// Job, whose pod wrote none: such a Job was not admitted, or its pod is not Ready.
func awaitNATSPods(ctx context.Context, store ObjectReader, run string, servers []string, bound time.Duration, deadline time.Time, poll time.Duration) (map[string]NATSPodAddress, error) {
	for {
		infos, err := store.ListObjects(ctx, "")
		if err != nil {
			return nil, fmt.Errorf("load cluster: list the NATS pods' addresses: %w", err)
		}
		newest := map[string]ObjectInfo{}
		for _, info := range infos {
			server, rest, ok := strings.Cut(info.Object, "/")
			if !ok || !strings.HasSuffix(rest, "/address.json") || !slices.Contains(servers, server) {
				continue
			}
			if old, seen := newest[server]; !seen || info.Created.After(old.Created) {
				newest[server] = info
			}
		}
		var missing []string
		for _, server := range servers {
			if _, ok := newest[server]; !ok {
				missing = append(missing, fmt.Sprintf("%s (Job %s*)", server, nativeNATSJobPrefix(run, server)))
			}
		}
		if len(missing) == 0 {
			addresses := map[string]NATSPodAddress{}
			for _, server := range servers {
				var a NATSPodAddress
				if err := readJSON(ctx, store, newest[server].Object, newest[server].Generation, &a); err != nil {
					return nil, fmt.Errorf("load cluster: the address of %s: %w", server, err)
				}
				if a.Server != server || net.ParseIP(a.PodIP) == nil || a.ControlPort <= 0 {
					return nil, fmt.Errorf("load cluster: %s holds the address %+v, not one of %s", newest[server].Object, a, server)
				}
				addresses[server] = a
			}
			return addresses, nil
		}
		if !time.Now().Before(deadline) {
			return nil, fmt.Errorf("load cluster: within the %s bound for the NATS Jobs no pod wrote its address for %s: each such Job was not admitted, or its pod was not Ready", bound, strings.Join(missing, ", "))
		}
		if err := workloadSleep(ctx, min(poll, time.Until(deadline)+time.Millisecond)); err != nil {
			return nil, fmt.Errorf("load cluster: wait for the NATS pods: %w", err)
		}
	}
}

// NativeJobsRecord is a native run's record of its four Jobs (the record's cluster.native_jobs):
// the bound the driver waited for the NATS pods from WaitFrom, the round trip each replica's delay
// proxy added, each NATS pod's address as the driver read it with the log it uploaded at its end,
// production's spread and served NATS version as the launcher read them, whether the run was
// gate-only and each reach of a NATS pod's addresses (reachNATSPods), and the launcher's record of
// each Job's admission, Ready time, node and zone, null where the cluster folder holds none.
type NativeJobsRecord struct {
	WaitBoundS            float64           `json:"wait_bound_s"`
	WaitFrom              time.Time         `json:"wait_from"`
	FanoutNATSRoundTripMS float64           `json:"fanout_nats_round_trip_ms"`
	Pods                  []NativeNATSPod   `json:"pods"`
	Production            *ProductionSpread `json:"production"`
	GateOnly              bool              `json:"gate_only"`
	Reach                 []NATSReach       `json:"reach"`
	Admission             *AdmissionRecord  `json:"admission"`
}

// NativeNATSPod is one NATS pod as the driver found it, and the log it uploaded on its supervisor's
// stop, null until then or where it uploaded none.
type NativeNATSPod struct {
	NATSPodAddress
	AddressReadAt time.Time  `json:"address_read_at"`
	Log           *ObjectRef `json:"log"`
}

// AdmissionRecord is what the launcher writes once every Job of a native run is admitted and its
// pod Ready, or once its bound has passed: when it submitted them, the bound, and each Job's.
// WithinBound says each Job's pod was Ready within the bound of the submission.
type AdmissionRecord struct {
	SubmittedAt time.Time      `json:"submitted_at"`
	BoundS      float64        `json:"bound_s"`
	ReadAt      time.Time      `json:"read_at"`
	WithinBound bool           `json:"within_bound"`
	Jobs        []JobAdmission `json:"jobs"`
}

// JobAdmission is one Job's: its name and role (driver, or the NATS server it runs), when the
// manager created it, when Kueue admitted its Workload, and when its first pod was Ready, each
// null where it has not been, and that pod's node and the node's zone.
type JobAdmission struct {
	Name       string     `json:"name"`
	Role       string     `json:"role"`
	CreatedAt  *time.Time `json:"created_at"`
	AdmittedAt *time.Time `json:"admitted_at"`
	ReadyAt    *time.Time `json:"ready_at"`
	Pod        string     `json:"pod"`
	Node       string     `json:"node"`
	Zone       string     `json:"zone"`
}

// readAdmission reads the launcher's record from store, the cluster folder; nil where it wrote
// none.
func readAdmission(ctx context.Context, store ObjectReader) (*AdmissionRecord, error) {
	var a AdmissionRecord
	if err := readJSON(ctx, store, admissionObject, "", &a); errors.Is(err, ErrNotFound) {
		return nil, nil
	} else if err != nil {
		return nil, fmt.Errorf("the launcher's admission record: %w", err)
	}
	return &a, nil
}

// remoteNodeOptions are a NATS pod's supervisor's: its server and control address, the
// nats-server it fetches from Image to Bin and checks against Version, the server's log, and where
// it writes its address and its log: Store, the cluster folder Prefix of Bucket where nil. Fetch
// is CraneExport's where nil.
type remoteNodeOptions struct {
	Server, ControlAddr, Bin, Log string
	Image, Version                string
	Bucket, Prefix                string
	PodIP, PodUID, PodName, Job   string
	Store                         ObjectStore
	Fetch                         DigestFetcher
}

// runRemoteNode is envoy-node in a NATS pod of its own: it fetches and checks the image's
// nats-server, serves s's control on ControlAddr, writes the pod's address under the cluster folder,
// and serves the driver until stop-supervisor, which shuts the server down and uploads its log
// before it answers, or until ctx ends, which does the same.
func runRemoteNode(ctx context.Context, s *NodeSupervisor, o remoteNodeOptions) error {
	var errs []error
	for _, r := range []struct{ flag, value string }{
		{"-nats-image", o.Image}, {"-nats-version", o.Version}, {"-cluster-prefix", o.Prefix},
		{"-pod-ip", o.PodIP}, {"-pod-uid", o.PodUID}, {"-job-name", o.Job},
	} {
		if r.value == "" {
			errs = append(errs, fmt.Errorf("%s is required with -control-addr", r.flag))
		}
	}
	if o.Store == nil && o.Bucket == "" {
		errs = append(errs, errors.New("-bucket is required with -control-addr"))
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	store := o.Store
	if store == nil {
		store = GCSAttemptStore{Client: &StorageClient{Tokens: MetadataTokenSource{}}, Bucket: o.Bucket, Prefix: o.Prefix}
	}
	started, err := containerStartedAt()
	if err != nil {
		return fmt.Errorf("the container's start: %w", err)
	}
	fetch := o.Fetch
	if fetch == nil {
		fetch = CraneExport{}.Fetch
	}
	if err := fetch(ctx, programNATSServer, o.Image, o.Bin); err != nil {
		return fmt.Errorf("fetch nats-server from %s: %w", o.Image, err)
	}
	version, err := checkServerVersion(exec.CommandContext(ctx, o.Bin, "--version"), o.Bin, o.Version)
	if err != nil {
		return err
	}
	binary, err := os.ReadFile(o.Bin)
	if err != nil {
		return err
	}
	listener, err := net.Listen("tcp", o.ControlAddr)
	if err != nil {
		return err
	}
	address := NATSPodAddress{Server: o.Server, Job: o.Job, PodName: o.PodName, PodUID: o.PodUID, PodIP: o.PodIP,
		ControlPort: listener.Addr().(*net.TCPAddr).Port, NATSServerSHA256: sha256Hex(binary), NATSServerVersion: version,
		ContainerStartedAt: started, WrittenAt: time.Now().UTC()}
	if _, err := store.InsertOnce(ctx, natsAddressObject(o.Server, o.PodUID), "application/json", workloadRaw(address)); err != nil {
		_ = listener.Close()
		return fmt.Errorf("write the pod's address: %w", err)
	}
	finish := sync.OnceValues(func() (*ObjectRef, error) {
		data, err := os.ReadFile(o.Log)
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		ref, err := store.InsertOnce(context.WithoutCancel(ctx), natsLogObject(o.Server, o.PodUID), "text/plain", data)
		if err != nil {
			return nil, fmt.Errorf("upload the server's log: %w", err)
		}
		return &ref, nil
	})
	s.Finish = func(context.Context) (*ObjectRef, error) { return finish() }
	serveErr := s.serveHTTP(ctx, listener)
	_, shutdownErr := s.Shutdown(context.WithoutCancel(ctx))
	_, finishErr := finish()
	return errors.Join(serveErr, shutdownErr, finishErr)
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

// nativeJobsRecord is the record's cluster.native_jobs of the pods found, production's reading,
// the reaches made and admission. w.recordMu is held.
func (w *loadWorkload) nativeJobsRecord(admission *AdmissionRecord) NativeJobsRecord {
	p := w.opts.NATSPods
	return NativeJobsRecord{WaitBoundS: p.Bound.Seconds(), WaitFrom: p.WaitFrom.UTC(),
		FanoutNATSRoundTripMS: float64(nativeFanoutNATSRoundTrip) / float64(time.Millisecond), Pods: nonNilSlice(w.natsPods),
		Production: w.production, GateOnly: w.native != nil && w.native.run.GateOnly, Reach: nonNilSlice(w.natsReach), Admission: admission}
}

// awaitNATSPods waits for the address of each server's pod (awaitNATSPods), checks that each runs
// the nats-server the driver fetched, reads the launcher's reading of production and refuses a run
// whose NATS version is not the one production serves, and makes each server's host its pod's IP
// and its control its pod's supervisor.
func (w *loadWorkload) awaitNATSPods(ctx context.Context) error {
	p := w.opts.NATSPods
	names := make([]string, len(w.opts.Servers))
	for i, server := range w.opts.Servers {
		names[i] = server.Name
	}
	poll := p.Poll
	if poll <= 0 {
		poll = natsPodPoll
	}
	addresses, err := awaitNATSPods(ctx, p.Store, p.Run, names, p.Bound, p.WaitFrom.Add(p.Bound), poll)
	if err != nil {
		return err
	}
	readAt := time.Now().UTC()
	binary, err := os.ReadFile(filepath.Join(w.oc.WorkDir, "builds", programNATSServer))
	if err != nil {
		return fmt.Errorf("load cluster: the run's nats-server build: %w", err)
	}
	want := sha256Hex(binary)
	pods := make([]NativeNATSPod, 0, len(names))
	for _, name := range names {
		a := addresses[name]
		if a.NATSServerSHA256 != want {
			return fmt.Errorf("load cluster: %s's pod %s runs a nats-server of SHA-256 %s, not the run's build %s", name, a.PodName, a.NATSServerSHA256, want)
		}
		pods = append(pods, NativeNATSPod{NATSPodAddress: a, AddressReadAt: readAt})
	}
	var production ProductionSpread
	if err := readJSON(ctx, p.Store, productionObject, "", &production); err != nil {
		return fmt.Errorf("load cluster: the launcher's reading of production (envoy-job launch writes it before the submission): %w", err)
	}
	if err := production.versionCheck(w.native.run.NATSVersion); err != nil {
		return fmt.Errorf("load cluster: the run does not start: %w", err)
	}
	for i, name := range names {
		a := addresses[name]
		w.opts.Servers[i].Host, w.opts.Servers[i].ControlURL = a.PodIP, a.controlURL()
	}
	w.recordMu.Lock()
	w.natsPods, w.production = pods, &production
	w.recordMu.Unlock()
	return nil
}

// serverFiles is each file a NATS pod's server reads, as a files request carries them, relative to
// the pod's files directory: the server's config where withConfig, and every file of the auth
// directory the config includes.
func (w *loadWorkload) serverFiles(server WorkloadServer, withConfig bool) ([]byte, error) {
	dir := filepath.Join(w.oc.WorkDir, "nats")
	files := map[string]string{}
	if withConfig {
		config, err := os.ReadFile(filepath.Join(dir, server.Name+".conf"))
		if err != nil {
			return nil, err
		}
		files[server.Name+".conf"] = string(config)
	}
	entries, err := os.ReadDir(filepath.Join(dir, "auth"))
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if !entry.Type().IsRegular() {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, "auth", entry.Name()))
		if err != nil {
			return nil, err
		}
		files["auth/"+entry.Name()] = string(data)
	}
	return json.Marshal(map[string]any{"files": files})
}

// startNATSPods sends each NATS pod its server's config and auth files and starts, or on a later
// attempt restarts, its server.
func (w *loadWorkload) startNATSPods(ctx context.Context) error {
	for _, server := range w.opts.Servers {
		body, err := w.serverFiles(server, true)
		if err != nil {
			return err
		}
		if _, err := w.controlRequest(ctx, server.ControlURL, "files", body); err != nil {
			return fmt.Errorf("load cluster: send %s its files: %w", server.Name, err)
		}
		if _, err := w.controlRequest(ctx, server.ControlURL, "restart", nil); err != nil {
			return fmt.Errorf("load cluster: start %s: %w", server.Name, err)
		}
	}
	return nil
}

// sendAuthFiles sends each NATS pod the auth files the driver just wrote, before it reloads them.
func (w *loadWorkload) sendAuthFiles(ctx context.Context) error {
	for _, server := range w.opts.Servers {
		body, err := w.serverFiles(server, false)
		if err != nil {
			return err
		}
		if _, err := w.controlRequest(ctx, server.ControlURL, "files", body); err != nil {
			return fmt.Errorf("load cluster: send %s its auth files: %w", server.Name, err)
		}
	}
	return nil
}

// controlRequest posts command, with body, to the HTTP control at base and answers its answer;
// an answer's error is the request's.
func (w *loadWorkload) controlRequest(ctx context.Context, base, command string, body []byte) (nodeAnswer, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/"+command, bytes.NewReader(body))
	if err != nil {
		return nodeAnswer{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nodeAnswer{}, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nodeAnswer{}, err
	}
	var answer nodeAnswer
	if err := json.Unmarshal(raw, &answer); err != nil {
		return answer, fmt.Errorf("load cluster: the control at %s answered %d: %s", base, resp.StatusCode, bytes.TrimSpace(raw))
	}
	if answer.Command != command {
		return answer, errors.New("load cluster: node answered a different command")
	}
	if answer.Error != "" {
		return answer, errors.New(answer.Error)
	}
	return answer, nil
}

// stopNATSPods ends each NATS pod's supervisor, which stops its server and uploads its log, and
// fills the record's cluster.native_jobs with each pod's log and the launcher's admission record,
// into load where the run has its sections. A pod that does not answer, and an admission record
// that does not read, fail the finalization without holding the rest of it.
func (w *loadWorkload) stopNATSPods(ctx context.Context, load *LoadSections) []FailureRecord {
	var failures []FailureRecord
	logs := make([]*ObjectRef, len(w.opts.Servers))
	for i, server := range w.opts.Servers {
		if server.ControlURL == "" {
			continue
		}
		answer, err := w.controlRequest(ctx, server.ControlURL, "stop-supervisor", nil)
		if err != nil {
			failures = append(failures, FailureRecord{Kind: "workload", Detail: fmt.Sprintf("load cluster: stop %s: %v", server.Name, err), At: new(time.Now().UTC())})
		}
		logs[i] = answer.Log
	}
	admission, err := readAdmission(ctx, w.opts.NATSPods.Store)
	if err != nil {
		failures = append(failures, FailureRecord{Kind: "workload", Detail: err.Error(), At: new(time.Now().UTC())})
	}
	w.recordMu.Lock()
	defer w.recordMu.Unlock()
	for i := range w.natsPods {
		w.natsPods[i].Log = logs[i]
	}
	if w.cluster != nil {
		w.cluster["native_jobs"] = w.nativeJobsRecord(admission)
		if load != nil {
			load.Cluster = workloadRaw(w.cluster)
		}
	}
	return failures
}

// reachNATSPods reaches each NATS pod's client, cluster and control address from the driver, and
// from each replica's supervisor, which reaches each through the replica's delay proxies and
// directly (NodeSupervisor.reach), and keeps each reach for the record (NativeJobsRecord.Reach). It
// fails naming each address that one of them did not reach.
func (w *loadWorkload) reachNATSPods(ctx context.Context) error {
	var targets []reachTarget
	for _, server := range w.opts.Servers {
		targets = append(targets,
			reachTarget{Server: server.Name, Port: "client", Address: server.hostPort(server.ClientPort)},
			reachTarget{Server: server.Name, Port: "cluster", Address: server.hostPort(server.ClusterPort)},
			reachTarget{Server: server.Name, Port: "control", Address: strings.TrimPrefix(server.ControlURL, "http://")})
	}
	var reach []NATSReach
	for _, target := range targets {
		r := reachAddress(ctx, target.Server, target.Port, target.Address)
		r.From = "driver"
		reach = append(reach, r)
	}
	body, err := json.Marshal(map[string]any{"targets": targets})
	if err != nil {
		return err
	}
	var errs []error
	for i := range w.native.run.Settings.Replicas {
		id := fanoutInstanceID(i)
		dir := w.replicaControlDir(id)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		proxies, _ := w.replicaProxies(i)
		if err := os.WriteFile(filepath.Join(dir, "proxy.json"), workloadRaw(proxies), 0o600); err != nil {
			return err
		}
		answer, err := w.requestBody(ctx, dir, "reach", body)
		if err != nil {
			errs = append(errs, fmt.Errorf("load cluster: %s's reach: %w", id, err))
			continue
		}
		for _, r := range answer.Reach {
			r.From = id
			reach = append(reach, r)
		}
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
