package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// podProbe is one Kubernetes probe of a Dispatch container. anyAnswer is the liveness probe's curl
// without --fail: it takes every HTTP status for an answer.
type podProbe struct {
	path      string
	delay     time.Duration
	period    time.Duration
	timeout   time.Duration
	failures  int
	anyAnswer bool
}

// The probes of a Dispatch pod that waits for a migrate step (packages/envoy/infra/gcp/dispatch_kube.go).
var (
	podStartup   = podProbe{path: "/livez", period: 2 * time.Second, timeout: 2 * time.Second, failures: 30}
	podLiveness  = podProbe{path: "/livez", period: 10 * time.Second, timeout: 8 * time.Second, failures: 3, anyAnswer: true}
	podReadiness = podProbe{path: "/readyz", delay: 2 * time.Second, period: 5 * time.Second, timeout: 2 * time.Second, failures: 3}
)

const (
	podMemoryEvery     = time.Second
	podFirstBackoff    = 10 * time.Second
	podMaxBackoff      = 5 * time.Minute
	podDialTimeout     = 2 * time.Second
	podDefaultStopWait = 60 * time.Second
)

type podSpec struct {
	Name        string `json:"name"`
	Binary      string `json:"binary"`
	EnvFile     string `json:"env_file"`
	CPUs        string `json:"cpus"`
	Port        int    `json:"port"`
	Log         string `json:"log"`
	MemoryLimit int64  `json:"memory_limit"`
	// Aside is a worker: it is kept like the servers, and the address hands it no connection.
	Aside bool `json:"aside"`
}

func (p podSpec) address() string { return "127.0.0.1:" + strconv.Itoa(p.Port) }

type podsSpec struct {
	Listen []string  `json:"listen"`
	Events string    `json:"events"`
	State  string    `json:"state"`
	Pods   []podSpec `json:"pods"`
}

func (s podsSpec) check() error {
	if len(s.Listen) == 0 || len(s.Pods) == 0 || s.Events == "" || s.State == "" {
		return errors.New("the spec names no listen address, no pod, no events file or no state file")
	}
	seen := map[string]bool{}
	for _, p := range s.Pods {
		if p.Name == "" || p.Binary == "" || p.EnvFile == "" || p.Log == "" || p.Port <= 0 || seen[p.Name] {
			return fmt.Errorf("pod %q needs a name of its own, a binary, an env_file, a log and a port", p.Name)
		}
		seen[p.Name] = true
	}
	return nil
}

const (
	podStarted  = "started"
	podReady    = "ready"
	podNotReady = "not_ready"
	podKilled   = "killed"
	podEnded    = "ended"
)

// podEvent is one change of a server's state, one JSON line of the events file. Since is when the
// first of the probes that took the server out of the address was sent.
type podEvent struct {
	At    time.Time `json:"at"`
	Pod   string    `json:"pod"`
	Event string    `json:"event"`
	PID   int       `json:"pid,omitempty"`
	Cause string    `json:"cause,omitempty"`
	Since time.Time `json:"since,omitzero"`
	Aside bool      `json:"aside,omitempty"`
}

type podState struct {
	Name     string `json:"name"`
	PID      int    `json:"pid"`
	Port     int    `json:"port"`
	Ready    bool   `json:"ready"`
	Restarts int    `json:"restarts"`
}

type podKeeper struct {
	spec     podsSpec
	stopWait time.Duration
	lg       *log.Logger
	client   *http.Client

	startup, liveness, readiness podProbe
	memoryEvery                  time.Duration

	mu     sync.Mutex
	states []podState
	events *os.File
}

func runPods(args []string) error {
	fs := newCommandFlagSet("pods", "-spec <pods.json>", "Runs the Dispatch servers of one build behind one address, as Kubernetes and a Service do:\n"+
		"it asks production's startup, liveness and readiness probes, hands each new connection to a ready server at random,\n"+
		"and starts a server again that has ended, that is not alive, or that uses more memory than its limit.\n"+
		"SIGTERM stops the servers and then this command.")
	specPath := fs.String("spec", "", "JSON file: listen (addresses), events and state (files), and pods, each with name, binary, env_file (NAME=value lines), cpus, port, log, memory_limit in bytes and, for a worker that the address hands no connection, aside (required)")
	stopWait := fs.Duration("stop-wait", podDefaultStopWait, "how long a server may take to end after SIGTERM before SIGKILL")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	raw, err := os.ReadFile(*specPath)
	if err != nil {
		return fmt.Errorf("-spec: %w", err)
	}
	var spec podsSpec
	if err := json.Unmarshal(raw, &spec); err != nil {
		return fmt.Errorf("-spec %s: %w", *specPath, err)
	}
	if err := spec.check(); err != nil {
		return fmt.Errorf("-spec %s: %w", *specPath, err)
	}
	k, err := newPodKeeper(spec, *stopWait, newLogger("pods"))
	if err != nil {
		return err
	}
	defer k.events.Close()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	return k.run(ctx)
}

func newPodKeeper(spec podsSpec, stopWait time.Duration, lg *log.Logger) (*podKeeper, error) {
	f, err := os.OpenFile(spec.Events, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, err
	}
	k := &podKeeper{spec: spec, stopWait: stopWait, lg: lg, events: f, states: make([]podState, len(spec.Pods)),
		client:  &http.Client{Transport: &http.Transport{DisableKeepAlives: true}},
		startup: podStartup, liveness: podLiveness, readiness: podReadiness, memoryEvery: podMemoryEvery}
	for i, p := range spec.Pods {
		k.states[i] = podState{Name: p.Name, Port: p.Port}
	}
	return k, nil
}

func (k *podKeeper) run(ctx context.Context) error {
	listeners := make([]net.Listener, 0, len(k.spec.Listen))
	for _, address := range k.spec.Listen {
		ln, err := net.Listen("tcp", address)
		if err != nil {
			return err
		}
		listeners = append(listeners, ln)
	}
	var pods, conns sync.WaitGroup
	for i := range k.spec.Pods {
		pods.Go(func() { k.keep(ctx, i) })
	}
	for _, ln := range listeners {
		conns.Go(func() { k.serve(ln) })
	}
	<-ctx.Done()
	for _, ln := range listeners {
		_ = ln.Close()
	}
	pods.Wait()
	conns.Wait()
	return nil
}

func (k *podKeeper) note(i int, event, cause string, since time.Time, change func(*podState)) {
	k.mu.Lock()
	defer k.mu.Unlock()
	s := &k.states[i]
	line, err := json.Marshal(podEvent{At: time.Now().UTC(), Pod: s.Name, Event: event, PID: s.PID, Cause: cause, Since: since, Aside: k.spec.Pods[i].Aside})
	if err == nil {
		_, err = k.events.Write(append(line, '\n'))
	}
	change(s)
	state, stateErr := json.Marshal(k.states)
	if stateErr == nil {
		stateErr = replaceFile(k.spec.State, state)
	}
	if err = errors.Join(err, stateErr); err != nil {
		k.lg.Printf("record %s of %s: %v", event, s.Name, err)
	}
	k.lg.Printf("%s %s %s", s.Name, event, cause)
}

func replaceFile(path string, content []byte) error {
	next := path + ".next"
	if err := os.WriteFile(next, content, 0o644); err != nil {
		return err
	}
	return os.Rename(next, path)
}

func podEnviron(path string) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var env []string
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		line := sc.Text()
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if !strings.Contains(line, "=") {
			return nil, fmt.Errorf("%s holds a line that is not NAME=value", path)
		}
		env = append(env, line)
	}
	return env, sc.Err()
}

func (k *podKeeper) keep(ctx context.Context, i int) {
	backoff := time.Duration(0)
	for ctx.Err() == nil {
		began := time.Now()
		cause := k.once(ctx, i)
		k.note(i, podEnded, cause, time.Time{}, func(s *podState) { s.PID, s.Ready = 0, false; s.Restarts++ })
		if ctx.Err() != nil {
			return
		}
		if time.Since(began) > 2*podMaxBackoff {
			backoff = 0
		}
		sleepUntil(ctx, time.Now().Add(backoff))
		backoff = min(max(2*backoff, podFirstBackoff), podMaxBackoff)
	}
}

// once runs one life of a server and says why it ended.
func (k *podKeeper) once(ctx context.Context, i int) string {
	p := k.spec.Pods[i]
	env, err := podEnviron(p.EnvFile)
	if err != nil {
		return err.Error()
	}
	out, err := os.OpenFile(p.Log, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err.Error()
	}
	defer out.Close()
	argv := []string{p.Binary}
	if p.CPUs != "" {
		argv = []string{"taskset", "-c", p.CPUs, p.Binary}
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env, cmd.Stdout, cmd.Stderr = env, out, out
	if err := cmd.Start(); err != nil {
		return "it did not start: " + err.Error()
	}
	k.note(i, podStarted, "", time.Time{}, func(s *podState) { s.PID = cmd.Process.Pid })
	exited := make(chan string, 1)
	go func() {
		err := cmd.Wait()
		how := "exit 0"
		if err != nil {
			how = err.Error()
		}
		exited <- how
	}()
	life, end := context.WithCancel(ctx)
	defer end()
	unfit := make(chan string, 3)
	go k.watch(life, i, p, cmd.Process.Pid, unfit)
	stop := func(signal syscall.Signal, cause string) string {
		k.note(i, podKilled, cause, time.Time{}, func(s *podState) { s.Ready = false })
		_ = cmd.Process.Signal(signal)
		select {
		case <-exited:
		case <-time.After(k.stopWait):
			_ = cmd.Process.Kill()
			<-exited
			cause += "; it had not ended after " + k.stopWait.String()
		}
		return cause
	}
	select {
	case how := <-exited:
		return how
	case <-ctx.Done():
		return stop(syscall.SIGTERM, "the pods stop")
	case cause := <-unfit:
		if cause == podOutOfMemory {
			return stop(syscall.SIGKILL, cause)
		}
		return stop(syscall.SIGTERM, cause)
	}
}

const podOutOfMemory = "OOMKilled"

func (k *podKeeper) watch(ctx context.Context, i int, p podSpec, pid int, unfit chan<- string) {
	if p.MemoryLimit > 0 {
		go func() {
			for sleepUntil(ctx, time.Now().Add(k.memoryEvery)) {
				if used, err := residentBytes(pid); err == nil && used > p.MemoryLimit {
					unfit <- podOutOfMemory
					return
				}
			}
		}()
	}
	if !k.passes(ctx, p, k.startup) {
		if ctx.Err() == nil {
			unfit <- "its startup probe failed"
		}
		return
	}
	go func() {
		if k.failsUntil(ctx, p, k.liveness, nil) {
			unfit <- "its liveness probe failed"
		}
	}()
	ready := func(on bool, why string, since time.Time) {
		event := podReady
		if !on {
			event = podNotReady
		}
		k.note(i, event, why, since, func(s *podState) { s.Ready = on })
	}
	k.failsUntil(ctx, p, k.readiness, ready)
}

func (k *podKeeper) passes(ctx context.Context, p podSpec, probe podProbe) bool {
	for range probe.failures {
		if k.ask(ctx, p, probe) == nil {
			return true
		}
		if !sleepUntil(ctx, time.Now().Add(probe.period)) {
			return false
		}
	}
	return false
}

// failsUntil asks probe again and again. With told, it reports each change and goes on; without, it
// ends with true once the probe has failed as often in a row as Kubernetes allows.
func (k *podKeeper) failsUntil(ctx context.Context, p podSpec, probe podProbe, told func(on bool, why string, since time.Time)) bool {
	failed, on := 0, false
	var since time.Time
	next := time.Now().Add(probe.delay)
	for sleepUntil(ctx, next) {
		asked := time.Now()
		next = asked.Add(probe.period)
		err := k.ask(ctx, p, probe)
		if ctx.Err() != nil {
			return false
		}
		if err == nil {
			if failed = 0; !on && told != nil {
				told(true, "", time.Time{})
			}
			on = true
			continue
		}
		if failed == 0 {
			since = asked.UTC()
		}
		if failed++; failed < probe.failures {
			continue
		}
		if told == nil {
			return true
		}
		if on {
			told(false, err.Error(), since)
		}
		on = false
	}
	return false
}

func (k *podKeeper) ask(ctx context.Context, p podSpec, probe podProbe) error {
	ctx, cancel := context.WithTimeout(ctx, probe.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+p.address()+probe.path, nil)
	if err != nil {
		return err
	}
	resp, err := k.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if _, err := io.Copy(io.Discard, resp.Body); err != nil {
		return err
	}
	if !probe.anyAnswer && resp.StatusCode >= http.StatusBadRequest {
		return fmt.Errorf("%s answered HTTP %d", probe.path, resp.StatusCode)
	}
	return nil
}

func residentBytes(pid int) (int64, error) {
	raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/statm")
	if err != nil {
		return 0, err
	}
	fields := strings.Fields(string(raw))
	if len(fields) < 2 {
		return 0, fmt.Errorf("/proc/%d/statm holds %q", pid, raw)
	}
	pages, err := strconv.ParseInt(fields[1], 10, 64)
	return pages * int64(os.Getpagesize()), err
}

func (k *podKeeper) readyAddress() (string, bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	var ready []int
	for i, s := range k.states {
		if s.Ready && !k.spec.Pods[i].Aside {
			ready = append(ready, i)
		}
	}
	if len(ready) == 0 {
		return "", false
	}
	return k.spec.Pods[ready[rand.IntN(len(ready))]].address(), true
}

func (k *podKeeper) serve(ln net.Listener) {
	for {
		client, err := ln.Accept()
		if err != nil {
			if !errors.Is(err, net.ErrClosed) {
				k.lg.Printf("accept on %s: %v", ln.Addr(), err)
			}
			return
		}
		go k.pass(client.(*net.TCPConn))
	}
}

const podFrontDoorAnswer = "HTTP/1.1 503 Service Unavailable\r\nContent-Type: text/plain\r\nContent-Length: 20\r\nConnection: close\r\n\r\nno healthy upstream\n"

// refuse answers in place of a server, as production's front door does while none is ready.
func (k *podKeeper) refuse(client *net.TCPConn) {
	defer client.Close()
	_ = client.SetDeadline(time.Now().Add(podDialTimeout))
	req, err := http.ReadRequest(bufio.NewReader(client))
	if err != nil {
		return
	}
	_, _ = io.Copy(io.Discard, req.Body)
	_, _ = io.WriteString(client, podFrontDoorAnswer)
}

// pass joins one connection to one ready server for as long as both keep it.
func (k *podKeeper) pass(client *net.TCPConn) {
	address, ok := k.readyAddress()
	if !ok {
		k.refuse(client)
		return
	}
	conn, err := net.DialTimeout("tcp", address, podDialTimeout)
	if err != nil {
		k.refuse(client)
		return
	}
	server := conn.(*net.TCPConn)
	var both sync.WaitGroup
	one := func(dst, src *net.TCPConn) {
		if _, err := io.Copy(dst, src); err != nil {
			_ = dst.SetLinger(0)
			_ = dst.Close()
			_ = src.Close()
			return
		}
		_ = dst.CloseWrite()
	}
	both.Go(func() { one(server, client) })
	both.Go(func() { one(client, server) })
	both.Wait()
	_ = client.Close()
	_ = server.Close()
}
