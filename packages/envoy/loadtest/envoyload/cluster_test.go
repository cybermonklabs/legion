package envoyload

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/sjawhar/envoy/internal/testwait"
)

// writeNATSAddress writes the address of server's pod uid under the cluster folder store.
func writeNATSAddress(t *testing.T, store memoryStore, server, uid, ip, sha string) {
	t.Helper()
	a := NATSPodAddress{Server: server, Job: nativeNATSJobPrefix("run-1", server) + "abcde", PodName: server + "-pod", PodUID: uid, PodIP: ip,
		ControlPort: natsControlPort, NATSServerSHA256: sha, NATSServerVersion: "2.15.4", WrittenAt: time.Now().UTC()}
	if _, err := store.InsertOnce(context.Background(), natsAddressObject(server, uid), "application/json", workloadRaw(a)); err != nil {
		t.Fatal(err)
	}
}

// The driver starts no phase until each NATS pod has written its address: past its bound it fails,
// naming each server whose pod wrote none with its Job and no server that did; once each has
// written, it answers each server's newest address, as a Job's second pod writes one after its
// first; and it refuses an address that names another server.
func TestTheNATSPodGateFailsPastItsBoundNamingEachMissingJob(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	store := newMemoryStore()
	writeNATSAddress(t, store, "nats-0", "uid-0", "10.0.0.10", "aa")
	writeNATSAddress(t, store, "nats-2", "uid-2", "10.0.0.12", "aa")
	started := time.Now()
	_, err := awaitNATSPods(ctx, store, "run-1", jobServers, 300*time.Millisecond, started.Add(300*time.Millisecond), 20*time.Millisecond)
	if err == nil {
		t.Fatal("the gate passed with nats-1's pod missing")
	}
	if took := time.Since(started); took < 300*time.Millisecond {
		t.Errorf("the gate failed after %s, before its bound", took)
	}
	for _, want := range []string{"nats-1 (Job envoy-harness-run-1-nats-1-*)", "300ms", "not admitted"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the gate's failure %q names no %q", err, want)
		}
	}
	for _, present := range []string{"envoy-harness-run-1-nats-0-", "envoy-harness-run-1-nats-2-"} {
		if strings.Contains(err.Error(), present) {
			t.Errorf("the gate's failure %q names %s, whose pod wrote its address", err, present)
		}
	}

	go func() {
		time.Sleep(100 * time.Millisecond)
		writeNATSAddress(t, store, "nats-1", "uid-1", "10.0.0.11", "aa")
		writeNATSAddress(t, store, "nats-0", "uid-0b", "10.0.0.20", "aa")
	}()
	addresses, err := awaitNATSPods(ctx, store, "run-1", jobServers, time.Minute, time.Now().Add(time.Minute), 20*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if addresses["nats-1"].PodIP != "10.0.0.11" || addresses["nats-2"].PodIP != "10.0.0.12" || addresses["nats-0"].PodUID != "uid-0b" {
		t.Errorf("the gate answered %+v, want each server's newest address", addresses)
	}

	wrong := newMemoryStore()
	for _, server := range jobServers {
		writeNATSAddress(t, wrong, server, "uid", "10.0.0.1", "aa")
	}
	a := NATSPodAddress{Server: "nats-0", PodIP: "10.0.0.9", ControlPort: natsControlPort}
	if _, err := wrong.InsertOnce(ctx, natsAddressObject("nats-1", "uid-late"), "application/json", workloadRaw(a)); err != nil {
		t.Fatal(err)
	}
	if _, err := awaitNATSPods(ctx, wrong, "run-1", jobServers, time.Minute, time.Now().Add(time.Minute), 20*time.Millisecond); err == nil || !strings.Contains(err.Error(), "nats-1") {
		t.Errorf("an address of nats-0 under nats-1 answers %v, want a refusal naming nats-1", err)
	}
}

// A native run's record holds its four Jobs: the bound the driver waited for the NATS pods, the
// round trip each replica's delay proxy adds, each NATS pod's address as the driver read it with
// the log it uploaded at its stop, production's spread and served NATS version as the launcher read
// them, and the launcher's admission, Ready time, node and zone of each Job. The driver refuses a
// NATS pod whose nats-server is not the run's build, a run whose launcher wrote no reading of
// production, and one whose NATS version is not the one production serves.
func TestTheNativeRecordHoldsTheDelayTheGateBoundAndEachJobsAdmission(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	workDir := t.TempDir()
	binary := []byte("nats-server build")
	if err := os.MkdirAll(filepath.Join(workDir, "builds"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workDir, "builds", programNATSServer), binary, 0o755); err != nil {
		t.Fatal(err)
	}
	store := newMemoryStore()
	for i, server := range jobServers {
		writeNATSAddress(t, store, server, "uid-"+server, "10.0.0."+string(rune('1'+i)), sha256Hex(binary))
	}
	submitted := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	admission := AdmissionRecord{SubmittedAt: submitted, BoundS: 1800, ReadAt: submitted.Add(4 * time.Minute), WithinBound: true}
	for i, role := range append([]string{"driver"}, jobServers...) {
		admission.Jobs = append(admission.Jobs, JobAdmission{Name: "envoy-harness-run-1-" + role, Role: role,
			CreatedAt: new(submitted.Add(time.Second)), AdmittedAt: new(submitted.Add(time.Duration(10+i) * time.Second)),
			ReadyAt: new(submitted.Add(time.Duration(60+i) * time.Second)), Pod: role + "-pod"})
	}
	if _, err := store.InsertOnce(ctx, admissionObject, "application/json", workloadRaw(admission)); err != nil {
		t.Fatal(err)
	}
	production := ProductionSpread{Namespace: "envoy", ReadAt: submitted.Add(-time.Second),
		NATS: []ProductionPod{{Pod: "envoy-nats-0", Node: "node-c", Zone: "us-west1-c", Image: "nats:2.15.4-alpine", Version: "2.15.4"},
			{Pod: "envoy-nats-1", Node: "node-b", Zone: "us-west1-b", Image: "nats:2.15.4-alpine", Version: "2.15.4"},
			{Pod: "envoy-nats-2", Node: "node-a", Zone: "us-west1-a", Image: "nats:2.15.4-alpine", Version: "2.15.4"}},
		Listeners: []ProductionPod{{Pod: "envoy-listener-1", Node: "node-l", Zone: "us-west1-b"}}}
	waitFrom := time.Now().UTC()
	w := &loadWorkload{oc: &ObserverContext{WorkDir: workDir}, native: &nativeWorkload{run: &EffectiveNative{NATSVersion: "2.15.4"}},
		opts: WorkloadRuntimeOptions{NATSPods: &NativeNATSPods{Store: store, Run: "run-1", WaitFrom: waitFrom, Bound: NativeNATSWaitBound, Poll: 10 * time.Millisecond}}}
	for _, server := range jobServers {
		w.opts.Servers = append(w.opts.Servers, WorkloadServer{Name: server, ClientPort: 14220})
	}
	if err := w.awaitNATSPods(ctx); err == nil || !strings.Contains(err.Error(), "production") {
		t.Errorf("a gate with no reading of production answers %v, want a refusal", err)
	}
	if _, err := store.InsertOnce(ctx, productionObject, "application/json", workloadRaw(production)); err != nil {
		t.Fatal(err)
	}
	w.native.run.NATSVersion = "2.15.3"
	if err := w.awaitNATSPods(ctx); err == nil || !strings.Contains(err.Error(), "2.15.4") || !strings.Contains(err.Error(), "2.15.3") {
		t.Errorf("a run of 2.15.3 beside production's 2.15.4 answers %v, want a refusal naming both", err)
	}
	w.native.run.NATSVersion = "2.15.4"
	if err := w.awaitNATSPods(ctx); err != nil {
		t.Fatal(err)
	}
	if s := w.opts.Servers[1]; s.Host != "10.0.0.2" || s.ControlURL != "http://10.0.0.2:7400" || s.hostPort(s.ClientPort) != "10.0.0.2:14220" {
		t.Errorf("nats-1 is %+v, want its pod's IP and control", s)
	}
	control := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		server := strings.Trim(r.URL.Path, "/")
		server, _, _ = strings.Cut(server, "/")
		_ = json.NewEncoder(rw).Encode(nodeAnswer{Command: "stop-supervisor", Log: &ObjectRef{Object: natsLogObject(server, "uid-"+server)}})
	}))
	t.Cleanup(control.Close)
	for i := range w.opts.Servers {
		w.opts.Servers[i].ControlURL = control.URL + "/" + w.opts.Servers[i].Name
	}
	w.cluster = map[string]any{"nats_server_version": "2.15.4"}
	var load LoadSections
	if failures := w.stopNATSPods(ctx, &load); len(failures) != 0 {
		t.Fatalf("the stop of the NATS pods fails %v", failures)
	}
	var cluster struct {
		Jobs NativeJobsRecord `json:"native_jobs"`
	}
	if err := json.Unmarshal(load.Cluster, &cluster); err != nil {
		t.Fatal(err)
	}
	if p := cluster.Jobs.Production; p == nil || len(p.NATS) != 3 || p.NATS[1].Zone != "us-west1-b" || p.NATS[2].Version != "2.15.4" || len(p.Listeners) != 1 {
		t.Errorf("the record's production reading is %+v, want the launcher's", p)
	}
	got := cluster.Jobs
	if got.WaitBoundS != 1800 || !got.WaitFrom.Equal(waitFrom) || got.FanoutNATSRoundTripMS != 45 {
		t.Errorf("the record's native_jobs waited %v s from %s with a %v ms delay, want 1800 s from %s and the deciding run's 45 ms", got.WaitBoundS, got.WaitFrom, got.FanoutNATSRoundTripMS, waitFrom)
	}
	if len(got.Pods) != 3 || got.Pods[2].PodIP != "10.0.0.3" || got.Pods[2].Job != "envoy-harness-run-1-nats-2-abcde" || got.Pods[0].AddressReadAt.IsZero() {
		t.Fatalf("the record's pods are %+v", got.Pods)
	}
	for _, pod := range got.Pods {
		if pod.Log == nil || pod.Log.Object != natsLogObject(pod.Server, pod.PodUID) {
			t.Errorf("%s's record names the log %+v, want the one its stop answered", pod.Server, pod.Log)
		}
	}
	if got.Admission == nil || len(got.Admission.Jobs) != 4 || !got.Admission.WithinBound {
		t.Fatalf("the record's admission is %+v, want the launcher's four Jobs", got.Admission)
	}
	for i, job := range got.Admission.Jobs {
		if job.AdmittedAt == nil || !job.AdmittedAt.Equal(submitted.Add(time.Duration(10+i)*time.Second)) || job.ReadyAt == nil || !job.ReadyAt.Equal(submitted.Add(time.Duration(60+i)*time.Second)) {
			t.Errorf("the record's admission of %s is %+v", job.Name, job)
		}
	}
	value, err := jsonschema.UnmarshalJSON(bytes.NewReader(workloadRaw(got)))
	if err != nil {
		t.Fatal(err)
	}
	if err := resultsSchema(t, "#/$defs/native_jobs").Validate(value); err != nil {
		t.Errorf("the record's native_jobs %s violates the schema: %v", workloadRaw(got), err)
	}

	other := newMemoryStore()
	for _, server := range jobServers {
		writeNATSAddress(t, other, server, "uid", "10.0.0.9", "not-the-build")
	}
	w.opts.NATSPods.Store = other
	if err := w.awaitNATSPods(ctx); err == nil || !strings.Contains(err.Error(), "not the run's build") {
		t.Errorf("a pod of another nats-server answers %v, want a refusal", err)
	}
}

// The driver sends each NATS pod its server's config and every auth file, then restarts it, in
// that order for each pod; an authorization reload sends each pod the auth files alone.
func TestTheDriverSendsEachNATSPodItsFilesBeforeItStartsIt(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	workDir := t.TempDir()
	writeTestFiles(t, filepath.Join(workDir, "nats"), map[string][]byte{
		"nats-0.conf": []byte("server_name: nats-0"), "nats-1.conf": []byte("server_name: nats-1"),
		"auth/accounts.conf": []byte("accounts: {}"), "auth/users.conf": []byte("users: []"),
	})
	type request struct {
		path  string
		files map[string]string
	}
	var mu sync.Mutex
	var requests []request
	control := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		var body struct {
			Files map[string]string `json:"files"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		requests = append(requests, request{r.URL.Path, body.Files})
		mu.Unlock()
		_ = json.NewEncoder(rw).Encode(nodeAnswer{Command: r.URL.Path[strings.LastIndexByte(r.URL.Path, '/')+1:]})
	}))
	t.Cleanup(control.Close)
	w := &loadWorkload{oc: &ObserverContext{WorkDir: workDir}}
	for _, server := range []string{"nats-0", "nats-1"} {
		w.opts.Servers = append(w.opts.Servers, WorkloadServer{Name: server, ControlURL: control.URL + "/" + server})
	}
	if err := w.startNATSPods(ctx); err != nil {
		t.Fatal(err)
	}
	auth := map[string]string{"auth/accounts.conf": "accounts: {}", "auth/users.conf": "users: []"}
	want := []request{
		{"/nats-0/files", map[string]string{"nats-0.conf": "server_name: nats-0", "auth/accounts.conf": "accounts: {}", "auth/users.conf": "users: []"}},
		{"/nats-0/restart", nil},
		{"/nats-1/files", map[string]string{"nats-1.conf": "server_name: nats-1", "auth/accounts.conf": "accounts: {}", "auth/users.conf": "users: []"}},
		{"/nats-1/restart", nil},
	}
	if !reflect.DeepEqual(requests, want) {
		t.Errorf("the start sent %+v, want %+v", requests, want)
	}
	requests = nil
	if err := w.sendAuthFiles(ctx); err != nil {
		t.Fatal(err)
	}
	if want := []request{{"/nats-0/files", auth}, {"/nats-1/files", auth}}; !reflect.DeepEqual(requests, want) {
		t.Errorf("the reload sent %+v, want %+v", requests, want)
	}
}

// A NATS pod's supervisor fetches the image's nats-server and refuses one of another version;
// once it serves its control, it writes its pod's address under the cluster folder, and on
// stop-supervisor it stops its server, uploads its log there, and answers the log's object.
func TestARemoteNodeWritesItsAddressAndUploadsItsLog(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	dir := t.TempDir()
	bin, log := filepath.Join(dir, "nats-server"), filepath.Join(dir, "nats-0.log")
	standIn := "#!/bin/sh\nif [ \"$1\" = --version ]; then echo 'nats-server: v2.15.4'; exit 0; fi\n" +
		"echo started >> " + log + "\ntrap 'exit 0' TERM\nwhile :; do sleep 0.05; done\n"
	fetch := func(_ context.Context, program, digest, out string) error {
		if program != programNATSServer || digest != benchmarkNATSImage {
			return errors.New("fetched another program or image")
		}
		return os.WriteFile(out, []byte(standIn), 0o755)
	}
	store := newMemoryStore()
	options := remoteNodeOptions{Server: "nats-0", ControlAddr: "127.0.0.1:0", Bin: bin, Log: log, Image: benchmarkNATSImage, Version: "2.15.4",
		Prefix: "cluster/", PodIP: "127.0.0.1", PodUID: "uid-0", PodName: "nats-0-pod", Job: "envoy-harness-run-1-nats-0", Store: store, Fetch: fetch}

	refused := options
	refused.Version = "2.15.3"
	if err := runRemoteNode(ctx, &NodeSupervisor{Args: []string{bin}}, refused); err == nil || !strings.Contains(err.Error(), "2.15.3") {
		t.Errorf("a node whose image's server is not the run's version answers %v, want a refusal naming it", err)
	}

	s := &NodeSupervisor{Args: []string{bin}, Grace: 5 * time.Second, FilesDir: dir}
	ended := make(chan error, 1)
	go func() { ended <- runRemoteNode(ctx, s, options) }()
	var address NATSPodAddress
	testwait.Eventually(t, "the node to write its address", func() bool {
		return readJSON(ctx, store, natsAddressObject("nats-0", "uid-0"), "", &address) == nil
	})
	if address.Server != "nats-0" || address.PodIP != "127.0.0.1" || address.ControlPort == 0 || address.NATSServerVersion != "2.15.4" ||
		address.NATSServerSHA256 != sha256Hex([]byte(standIn)) || address.Job != "envoy-harness-run-1-nats-0" {
		t.Fatalf("the node wrote %+v", address)
	}
	w := &loadWorkload{}
	if started, err := w.controlRequest(ctx, address.controlURL(), "restart", nil); err != nil || !started.Running {
		t.Fatalf("restart answers %+v, %v", started, err)
	}
	testwait.Eventually(t, "the server to start", func() bool {
		data, _ := os.ReadFile(log)
		return strings.Contains(string(data), "started")
	})
	stopped, err := w.controlRequest(ctx, address.controlURL(), "stop-supervisor", nil)
	if err != nil || stopped.Running || stopped.Log == nil || stopped.Log.Object != natsLogObject("nats-0", "uid-0") {
		t.Fatalf("stop-supervisor answers %+v, %v, want the server stopped and its log's object", stopped, err)
	}
	if data, err := store.ReadObject(ctx, natsLogObject("nats-0", "uid-0"), ""); err != nil || string(data) != "started\n" {
		t.Errorf("the uploaded log is %q (%v)", data, err)
	}
	select {
	case err := <-ended:
		if err != nil {
			t.Errorf("the node ended with %v", err)
		}
	case <-ctx.Done():
		t.Fatal("the node did not end after stop-supervisor")
	}
}
