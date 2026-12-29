package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type runKind struct {
	label  string
	base   bool
	census bool
}

var (
	censusOn  = runKind{label: "the base with the absence census on", base: true, census: true}
	censusOff = runKind{label: "the base with the absence census off", base: true}
	headRun   = runKind{label: "the head with the absence census setting", census: true}
)

const censusSetting = "ENVOY_ABSENCE_CENSUS=gke,envoy-hub"

const (
	runMachine = "headadds-machine"
	runProject = "HEADADDS"
)

const censusKeyPrefix = "census."

const (
	streamCensusConsumer = "envoy-stream-census"
	streamCensusBucket   = "envoy_census"
)

type run struct {
	kind      runKind
	server    *testnats.Server
	uri       string
	proxy     *testnats.Proxy
	admin     *natsgo.Conn
	js        natsgo.JetStreamContext
	names     names
	before    []string
	companion *companion
}

func newRun(t *testing.T, kind runKind, sessions ...string) *run {
	t.Helper()
	server, uri := testnats.Start(t)
	admin := testnats.Connect(t, uri)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream on the run's server: %v", err)
	}
	return &run{kind: kind, server: server, uri: uri, proxy: testnats.StartProxy(t, uri), admin: admin, js: js,
		names: names{sessions: sessions, machine: runMachine}}
}

func (r *run) env(environment ...string) []string {
	if r.kind.census {
		return append(environment, censusSetting)
	}
	return environment
}

type process struct {
	name   string
	cmd    *exec.Cmd
	stdout cmdtest.LockedBuffer
	stderr cmdtest.LockedBuffer
	exited chan struct{}
}

const stopBound = 30 * time.Second

func startProcess(t *testing.T, name string, cmd *exec.Cmd) *process {
	t.Helper()
	p := &process{name: name, cmd: cmd, exited: make(chan struct{})}
	cmd.Stdout, cmd.Stderr = &p.stdout, &p.stderr
	err := cmd.Start()
	cmdtest.CloseExtraFiles(cmd)
	if err != nil {
		t.Fatalf("start %s: %v", name, err)
	}
	go func() {
		_ = cmd.Wait()
		close(p.exited)
	}()
	t.Cleanup(func() {
		_ = p.stop()
		if t.Failed() {
			t.Logf("%s's standard output:\n%s\n%s's standard error:\n%s", name, p.stdout.String(), name, p.stderr.String())
		}
	})
	return p
}

func (p *process) stop() error {
	select {
	case <-p.exited:
		return fmt.Errorf("%s exited before the run stopped it: %s", p.name, p.cmd.ProcessState)
	default:
	}
	if err := p.cmd.Process.Signal(syscall.SIGTERM); errors.Is(err, os.ErrProcessDone) {
		<-p.exited
		return fmt.Errorf("%s exited before the run stopped it: %s", p.name, p.cmd.ProcessState)
	}
	timer := time.NewTimer(stopBound)
	defer timer.Stop()
	select {
	case <-p.exited:
		return nil
	case <-timer.C:
		_ = p.cmd.Process.Kill()
		<-p.exited
		return fmt.Errorf("%s had not exited %s after SIGTERM, so the run killed it", p.name, stopBound)
	}
}

func (p *process) stopCleanly(status int, line string) error {
	if err := p.stop(); err != nil {
		return err
	}
	state := p.cmd.ProcessState
	if line != "" {
		if !logged(p.stderr.String(), line, nil) {
			return fmt.Errorf("%s ended with %s after SIGTERM and logged no %q, the line of its ordered stop", p.name, state, line)
		}
	} else if wait, ok := state.Sys().(syscall.WaitStatus); ok && wait.Signaled() && wait.Signal() == syscall.SIGTERM {
		return nil
	}
	if state.ExitCode() != status {
		return fmt.Errorf("%s ended with %s after SIGTERM, where a clean stop exits with status %d", p.name, state, status)
	}
	return nil
}

func logged(stderr, msg string, entry any) bool {
	for line := range strings.Lines(stderr) {
		var head struct {
			Msg string `json:"msg"`
		}
		if json.Unmarshal([]byte(line), &head) == nil && head.Msg == msg {
			return entry == nil || json.Unmarshal([]byte(line), entry) == nil
		}
	}
	return false
}

func (p *process) running(t *testing.T) {
	t.Helper()
	select {
	case <-p.exited:
		t.Fatalf("%s exited: %s", p.name, p.cmd.ProcessState)
	default:
	}
}

func (p *process) awaitHealthy(t *testing.T, url, healthy string) {
	t.Helper()
	testwait.Until(t, p.name+" to answer 200 at "+url, func() (string, bool) {
		p.running(t)
		status, body := get(t, testwait.Context(t), url)
		var report struct {
			Status string `json:"status"`
		}
		served := status == http.StatusOK && (healthy == "" || json.Unmarshal([]byte(body), &report) == nil && report.Status == healthy)
		return fmt.Sprintf("%d %s", status, body), served
	})
}

func (p *process) awaitSeries(t *testing.T, url, name string, within time.Duration) {
	t.Helper()
	bound := testwait.Bounded(t, within, testwait.Margin())
	ctx, cancel := context.WithTimeout(testwait.Context(t), bound)
	defer cancel()
	served := "it answered no read"
	if !testwait.Holds(bound, testwait.Poll, func() bool {
		p.running(t)
		status, body := get(t, ctx, url)
		if status == 0 && ctx.Err() != nil {
			return false
		}
		names := seriesNames(t, url, status, body)
		served = fmt.Sprintf("it served %v", names)
		return slices.Contains(names, name)
	}) {
		t.Fatalf("%s served no %s at %s within %s; %s", p.name, name, url, within, served)
	}
}

func (p *process) holdUntil(t *testing.T, at time.Time) {
	t.Helper()
	timer := time.NewTimer(time.Until(at))
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-p.exited:
	case <-testwait.Context(t).Done():
		t.Fatalf("the test's wait ended before %s's run had lasted its length", p.name)
	}
	p.running(t)
}

func get(t *testing.T, ctx context.Context, url string) (int, string) {
	t.Helper()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return 0, err.Error()
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return 0, err.Error()
	}
	return response.StatusCode, string(body)
}

type observation struct {
	series                   []string
	status                   int
	made, held               []string
	requests                 map[string]int
	sequenceGets, directGets int
	gets                     []string
	censusKeys               []string
	madeAfterExit            []string
	heldAfterExit            []string
	censusKeysAfterExit      []string
	marks                    []string
	took                     time.Duration
}

func (r *run) observe(t *testing.T, p program, process *process, metrics string, started time.Time) observation {
	t.Helper()
	var o observation
	if metrics != "" {
		status, body := get(t, testwait.Context(t), metrics)
		o.status, o.series = status, seriesNames(t, metrics, status, body)
	}
	o.held = r.state(t)
	o.made = without(o.held, r.before)
	o.censusKeys = r.censusKeys(t)
	if err := process.stopCleanly(p.stopStatus, p.stopLine); err != nil {
		t.Errorf("%s: %v", r.kind.label, err)
	}
	o.heldAfterExit = r.state(t)
	o.madeAfterExit = without(o.heldAfterExit, r.before)
	o.censusKeysAfterExit = r.censusKeys(t)
	for _, request := range r.proxy.Traffic().APIRequests {
		if o.requests == nil {
			o.requests = map[string]int{}
		}
		o.requests[r.names.subject(request.Subject)]++
		if request.Get != nil {
			o.gets = append(o.gets, fmt.Sprintf("  %s seq=%d next_by_subj=%q last_by_subj=%q",
				r.names.subject(request.Subject), request.Get.Seq, request.Get.NextBySubject, request.Get.LastBySubject))
		}
		switch {
		case request.Subject == "$JS.API.DIRECT.GET."+bus.Stream || strings.HasPrefix(request.Subject, "$JS.API.DIRECT.GET."+bus.Stream+"."):
			o.directGets++
		case request.Subject == "$JS.API.STREAM.MSG.GET."+bus.Stream && request.Get != nil && asksBySequence(*request.Get):
			o.sequenceGets++
		}
	}
	if len(o.requests) == 0 {
		t.Fatalf("%s: the proxy recorded no JetStream API request of %s, so its clients did not connect through it", r.kind.label, p.name)
	}
	o.marks = marks(process.stderr.String(), p.name)
	o.took = time.Since(started)
	return o
}

// asksBySequence reports whether get asks for whichever message follows a sequence: by the sequence
// alone, or by the subject that every message matches.
func asksBySequence(get testnats.StoredMessageGet) bool {
	return get.LastBySubject == "" && (get.NextBySubject == "" || get.NextBySubject == ">")
}

func TestAReadOfEverySubjectAsksBySequence(t *testing.T) {
	for _, row := range []struct {
		get  testnats.StoredMessageGet
		want bool
	}{
		{testnats.StoredMessageGet{Seq: 7}, true},
		{testnats.StoredMessageGet{Seq: 7, NextBySubject: ">"}, true},
		{testnats.StoredMessageGet{Seq: 7, NextBySubject: "notifications.role.>"}, false},
		{testnats.StoredMessageGet{LastBySubject: "notifications.role.a"}, false},
		{testnats.StoredMessageGet{LastBySubject: ">"}, false},
	} {
		if got := asksBySequence(row.get); got != row.want {
			t.Errorf("a get of %+v asks by sequence: %t, want %t", row.get, got, row.want)
		}
	}
}

func seriesNames(t *testing.T, url string, status int, body string) []string {
	t.Helper()
	if status != http.StatusOK {
		t.Fatalf("GET %s answered %d, want 200: %s", url, status, body)
	}
	names := map[string]bool{}
	scanner := bufio.NewScanner(strings.NewReader(body))
	scanner.Buffer(make([]byte, 0, 64<<10), 4<<20)
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, _, _ := strings.Cut(line, " ")
		name, _, _ = strings.Cut(name, "{")
		names[name] = true
	}
	return slices.Sorted(maps.Keys(names))
}

func (r *run) state(t *testing.T) []string {
	t.Helper()
	var held []string
	for stream := range r.js.StreamNames(natsgo.Context(testwait.Context(t))) {
		switch {
		case strings.HasPrefix(stream, "KV_"):
			held = append(held, "bucket "+strings.TrimPrefix(stream, "KV_"))
		case strings.HasPrefix(stream, "OBJ_"):
			held = append(held, "object store "+strings.TrimPrefix(stream, "OBJ_"))
		default:
			held = append(held, "stream "+stream)
		}
		for info := range r.js.ConsumersInfo(stream, natsgo.Context(testwait.Context(t))) {
			name := "ephemeral"
			if info.Config.Durable != "" {
				name = r.names.consumer(info.Name)
			}
			held = append(held, "consumer "+stream+" "+name)
		}
	}
	slices.Sort(held)
	return slices.Compact(held)
}

func (r *run) censusKeys(t *testing.T) []string {
	t.Helper()
	kv, err := r.js.KeyValue(bus.KnownSessionBucket)
	if errors.Is(err, natsgo.ErrBucketNotFound) {
		return nil
	}
	if err != nil {
		t.Fatalf("open %s: %v", bus.KnownSessionBucket, err)
	}
	keys, err := kv.Keys(natsgo.Context(testwait.Context(t)))
	if errors.Is(err, natsgo.ErrNoKeysFound) {
		return []string{}
	}
	if err != nil {
		t.Fatalf("list %s's keys: %v", bus.KnownSessionBucket, err)
	}
	census := []string{}
	for _, key := range keys {
		if strings.HasPrefix(key, censusKeyPrefix) {
			census = append(census, key)
		}
	}
	slices.Sort(census)
	return census
}

func marks(stderr, program string) []string {
	var found []string
	for line := range strings.Lines(stderr) {
		var entry struct {
			Event         string `json:"event"`
			Program       string `json:"program"`
			Replica       string `json:"replica"`
			LifetimeID    string `json:"lifetime_id"`
			LifetimeStart string `json:"lifetime_start"`
			Line          *int64 `json:"line"`
		}
		if json.Unmarshal([]byte(line), &entry) != nil || entry.Event != "envoy.mark" || entry.Program != program {
			continue
		}
		if entry.Replica == "" || entry.LifetimeID == "" || entry.LifetimeStart == "" || entry.Line == nil {
			continue
		}
		found = append(found, strings.TrimSpace(line))
	}
	return found
}

func without(all, some []string) []string {
	out := []string{}
	for _, entry := range all {
		if !slices.Contains(some, entry) {
			out = append(out, entry)
		}
	}
	return out
}

type names struct {
	sessions []string
	machine  string
}

func (n names) token(s string) string {
	for _, id := range n.sessions {
		s = strings.ReplaceAll(s, id, "<session id>")
	}
	return strings.ReplaceAll(s, n.machine, "<machine id>")
}

var nameByNATS = regexp.MustCompile(`^([0-9A-Za-z]{8}|[0-9A-Za-z]{22}_[0-9]+)$`)

func (n names) consumer(name string) string {
	if logical, _, fresh := strings.Cut(name, "~"); fresh {
		return n.token(logical) + "~*"
	}
	if nameByNATS.MatchString(name) {
		return "ephemeral"
	}
	return n.token(name)
}

func (n names) subject(subject string) string {
	rest, ok := strings.CutPrefix(subject, "$JS.API.")
	if !ok {
		return n.token(subject)
	}
	tokens := strings.Split(rest, ".")
	at := consumerToken(tokens)
	for i, token := range tokens {
		switch {
		case i == at:
			tokens[i] = n.consumer(token)
		case i > 3 && tokens[0] == "DIRECT" && tokens[1] == "GET" && tokens[3] == "$KV":
			if i == 5 {
				tokens = append(tokens[:5], "<key>")
				return "$JS.API." + strings.Join(tokens, ".")
			}
		default:
			tokens[i] = n.token(token)
		}
	}
	return "$JS.API." + strings.Join(tokens, ".")
}

func consumerToken(tokens []string) int {
	if len(tokens) < 3 || tokens[0] != "CONSUMER" {
		return -1
	}
	at := 3
	switch tokens[1] {
	case "CREATE", "INFO", "DELETE", "PAUSE", "UNPIN", "RESET":
	case "DURABLE", "MSG", "LEADER":
		at = 4
	default:
		return -1
	}
	if at >= len(tokens) {
		return -1
	}
	return at
}

func counted(requests map[string]int) string {
	subjects := slices.Sorted(maps.Keys(requests))
	lines := make([]string, len(subjects))
	for i, subject := range subjects {
		lines[i] = fmt.Sprintf("  %s ×%d", subject, requests[subject])
	}
	return strings.Join(lines, "\n")
}

func notIn(some, all []string) []string {
	missing := []string{}
	for _, entry := range some {
		if !slices.Contains(all, entry) {
			missing = append(missing, entry)
		}
	}
	sort.Strings(missing)
	return missing
}
