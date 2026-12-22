//go:build headadds

package headadds

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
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

// runKind is one of the check's three runs of a program.
type runKind struct {
	label string
	// base runs the program built at the base, else at the head.
	base bool
	// census gives the program censusSetting, which turns the base listener's absence producer
	// on; the other programs read no such setting.
	census bool
}

// The check's three runs, in the order they run.
var (
	censusOn  = runKind{label: "the base with the absence census on", base: true, census: true}
	censusOff = runKind{label: "the base with the absence census off", base: true}
	headRun   = runKind{label: "the head with the absence census setting", census: true}
)

// censusSetting is the value that turns the base listener's absence producer on, and that the head
// must start with and ignore.
const censusSetting = "ENVOY_ABSENCE_CENSUS=gke,envoy-hub"

// The names a run makes up, which its observations replace by their kind (names).
const (
	runMachine = "headadds-machine"
	runProject = "HEADADDS"
)

// censusKeyPrefix begins every key the base's absence producer writes into the known-session
// bucket: its clock lease and each session's state.
const censusKeyPrefix = "census."

// The census of the stream that the head's pull request removed: its consumer and its bucket,
// neither of which any run may hold.
const (
	streamCensusConsumer = "envoy-stream-census"
	streamCensusBucket   = "envoy_census"
)

// run is one run of one program: a NATS server of its own, the proxy the program's every client
// connects through, which records each JetStream API request the program sends, and the test's own
// connection to the server, which sets the server up and reads it past the proxy.
type run struct {
	kind   runKind
	server *testnats.Server
	uri    string
	proxy  *testnats.Proxy
	admin  *natsgo.Conn
	js     natsgo.JetStreamContext
	names  names
}

// newRun starts the server and the proxy of a run of kind. sessions are the session ids its
// traffic registers.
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

// env is the program's environment of the run: environment, then censusSetting where the run gives
// it.
func (r *run) env(environment ...string) []string {
	if r.kind.census {
		return append(environment, censusSetting)
	}
	return environment
}

// process is a program a run started, its standard output and error kept apart, so the run reads
// the program's lines on its standard error alone.
type process struct {
	name   string
	cmd    *exec.Cmd
	stdout cmdtest.LockedBuffer
	stderr cmdtest.LockedBuffer
	exited chan struct{}
}

// stopBound is how long a stop waits for a program to exit after its SIGTERM before it kills it.
const stopBound = 30 * time.Second

// startProcess starts cmd, which failures call name, stops it when the test ends if it still runs,
// and prints both its outputs when the test has failed.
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
		p.stop()
		if t.Failed() {
			t.Logf("%s's standard output:\n%s\n%s's standard error:\n%s", name, p.stdout.String(), name, p.stderr.String())
		}
	})
	return p
}

// stop ends the program with SIGTERM, as a deploy does, kills it after stopBound, and returns once
// it has exited.
func (p *process) stop() {
	select {
	case <-p.exited:
		return
	default:
	}
	_ = p.cmd.Process.Signal(syscall.SIGTERM)
	timer := time.NewTimer(stopBound)
	defer timer.Stop()
	select {
	case <-p.exited:
	case <-timer.C:
		_ = p.cmd.Process.Kill()
		<-p.exited
	}
}

// running fails the test when the program has exited.
func (p *process) running(t *testing.T) {
	t.Helper()
	select {
	case <-p.exited:
		t.Fatalf("%s exited: %s", p.name, p.cmd.ProcessState)
	default:
	}
}

// awaitHealthy waits for url to answer 200 while the program runs, and where healthy is not "", a
// health report whose status is healthy: a program that answers 200 while it starts says there
// whether it serves yet.
func (p *process) awaitHealthy(t *testing.T, url, healthy string) {
	t.Helper()
	testwait.Until(t, p.name+" to answer 200 at "+url, func() (string, bool) {
		p.running(t)
		status, body := get(t, url)
		var report struct {
			Status string `json:"status"`
		}
		served := status == http.StatusOK && (healthy == "" || json.Unmarshal([]byte(body), &report) == nil && report.Status == healthy)
		return fmt.Sprintf("%d %s", status, body), served
	})
}

// holdUntil holds the run until at, on the wall clock, while the program runs: the run's length,
// the same for every run of a program, so the work the program does on timers of its own falls
// into each run alike. It waits for no event of the program's.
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

// get sends GET url and answers the status and the body, status 0 for a request that drew no
// answer.
func get(t *testing.T, url string) (int, string) {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return 0, err.Error()
	}
	defer response.Body.Close()
	body, _ := io.ReadAll(response.Body)
	return response.StatusCode, string(body)
}

// observation is what one run of a program shows.
type observation struct {
	// series is each series name the program serves on /metrics, nil for a program that serves no
	// /metrics (served false).
	series []string
	served bool
	// made is each stream, bucket and consumer the program made (state), and held each the server
	// holds once the traffic has run, the fixture's own among them.
	made, held []string
	// requests is each JetStream API request the program sent, by its subject with every made-up
	// name replaced by its kind (names.subject), with how many times it was sent.
	requests map[string]int
	// sequenceGets is how many stored-message gets of the notification stream the program sent that
	// ask by sequence alone, and directGets how many direct gets of it.
	sequenceGets, directGets int
	// censusKeys is each key under censusKeyPrefix the known-session bucket holds once the traffic
	// has run, nil where the server holds no such bucket.
	censusKeys []string
	// marks is each envoy.mark line on the program's standard error that carries its program's
	// stamp.
	marks []string
	// took is how long the run took, from its server's start to the program's exit.
	took time.Duration
}

// observe reads, once the program has run r's traffic, what it serves at metrics ("" for none) and
// what the server holds, stops the program, then reads the requests it sent, from its start to its
// exit, and the marks it wrote. before is what the server held before the program started.
func (r *run) observe(t *testing.T, program string, p *process, metrics string, before []string, started time.Time) observation {
	t.Helper()
	var o observation
	if metrics != "" {
		o.series, o.served = seriesNames(t, metrics)
	}
	o.held = r.state(t)
	o.made = without(o.held, before)
	o.censusKeys = r.censusKeys(t)
	p.stop()
	for _, request := range r.proxy.Traffic().APIRequests {
		if o.requests == nil {
			o.requests = map[string]int{}
		}
		o.requests[r.names.subject(request.Subject)]++
		switch {
		case request.Subject == "$JS.API.DIRECT.GET."+bus.Stream || strings.HasPrefix(request.Subject, "$JS.API.DIRECT.GET."+bus.Stream+"."):
			o.directGets++
		case request.Subject == "$JS.API.STREAM.MSG.GET."+bus.Stream && request.Get != nil &&
			request.Get.NextBySubject == "" && request.Get.LastBySubject == "":
			o.sequenceGets++
		}
	}
	if len(o.requests) == 0 {
		t.Fatalf("%s: the proxy recorded no JetStream API request of %s, so its clients did not connect through it", r.kind.label, program)
	}
	o.marks = marks(p.stderr.String(), program)
	o.took = time.Since(started)
	return o
}

// seriesNames reads url's /metrics and answers each series name it serves, sorted, and whether it
// served the route at all: a 404 is a program that serves none.
func seriesNames(t *testing.T, url string) ([]string, bool) {
	t.Helper()
	status, body := get(t, url)
	switch status {
	case http.StatusOK:
	case http.StatusNotFound:
		return nil, false
	default:
		t.Fatalf("GET %s answered %d: %s", url, status, body)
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
	return slices.Sorted(maps.Keys(names)), true
}

// state is each stream, bucket, object store and consumer the server holds, read past the proxy,
// sorted, each by its kind and its name with every made-up name replaced (names.consumer): a
// consumer with no durable name is ephemeral.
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

// censusKeys is each key under censusKeyPrefix the known-session bucket holds, nil where the
// server holds no such bucket.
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

// marks is each line of stderr that is an envoy.mark line of program: its event, its program and
// the rest of its stamp.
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

// without is each entry of all that is not in some, in all's order.
func without(all, some []string) []string {
	out := []string{}
	for _, entry := range all {
		if !slices.Contains(some, entry) {
			out = append(out, entry)
		}
	}
	return out
}

// names is what a run made up, which its observations replace by their kind: the session ids its
// traffic registers and the machine id its programs run as.
type names struct {
	sessions []string
	machine  string
}

// token is s with each session id and the machine id in it replaced by its kind.
func (n names) token(s string) string {
	for _, id := range n.sessions {
		s = strings.ReplaceAll(s, id, "<session id>")
	}
	return strings.ReplaceAll(s, n.machine, "<machine id>")
}

// nameByNATS matches the names nats.go and nats-server give a consumer that its creator names
// none: eight of the base-62 digits, or a NUID and a serial for an ordered consumer.
var nameByNATS = regexp.MustCompile(`^([0-9A-Za-z]{8}|[0-9A-Za-z]{22}_[0-9]+)$`)

// consumer is a consumer's name with every made-up part replaced: a fresh name, <logical>~<random>,
// becomes its logical name followed by ~* (session~* for a session's), a name nats.go made becomes
// ephemeral, and a durable keeps its name, with a session id or the machine id in it replaced
// (token).
func (n names) consumer(name string) string {
	if logical, _, fresh := strings.Cut(name, "~"); fresh {
		return n.token(logical) + "~*"
	}
	if nameByNATS.MatchString(name) {
		return "ephemeral"
	}
	return n.token(name)
}

// subject is a JetStream API request's subject with every made-up name replaced: the consumer it
// names (consumer), the key of a bucket a direct get names, which becomes <key>, and a session id
// or the machine id anywhere else (token).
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

// consumerToken is where the consumer's name lies among tokens, a JetStream API subject's tokens
// after $JS.API., or -1 for a request that names none.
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

// counted is requests as a failure prints them, one subject a line with its count, sorted.
func counted(requests map[string]int) string {
	subjects := slices.Sorted(maps.Keys(requests))
	lines := make([]string, len(subjects))
	for i, subject := range subjects {
		lines[i] = fmt.Sprintf("  %s ×%d", subject, requests[subject])
	}
	return strings.Join(lines, "\n")
}

// notIn is each entry of some that all does not hold, sorted.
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
