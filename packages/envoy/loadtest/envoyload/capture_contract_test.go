package envoyload

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/censusstate"
	"github.com/sjawhar/envoy/internal/jsapitap"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The contract capture (COUNTERS.md, the capture runs; capture.sh's contract case): the raw
// payloads the consumer readers of the traffic change's API bank, census and binding evidence
// will parse, taken from real listener processes of the observation build beside a three-server
// cluster of the image's nats-server, before any of those readers exists. Every control call is
// kept whole, its request and its answer, every /metrics answer as its bytes between two host
// clock readings with the request recorder's counts read just before and just after it, and
// every process's whole output. A correct program cannot emit an invalid identity or a torn cut,
// so this capture writes none: a reader's negative copies are derived from these files later.
const (
	contractCaptureDirEnv  = "ENVOY_CONTRACT_CAPTURE_DIR"
	contractCaptureCommand = `ENVOY_CONTRACT_CAPTURE_DIR="$RUN/contract" go test -count=1 -v -timeout 60m -run '^TestCaptureConsumerContractShapes$' ./loadtest/envoyload -capture`
	// contractPassword and contractToken are public fixture values, as the spike's users' are.
	contractPassword = "test"
	contractToken    = "contract-shared-token"
	// contractCensusSubject is the team-family subject the census cases store on.
	contractCensusSubject = "notifications.team.contract-census"
	// contractPinnedTTL is the census build's PinnedTTL (main.censusPinnedTTLBuild), so a killed
	// holder's pin moves within seconds.
	contractPinnedTTL = "5s"
	// contractDeniedSubjects are the publishes the denied fixture user's grant refuses, as the
	// traffic change's W2 denies them: an API subject, a stream publish and a NEXT request.
	contractDeniedAPI  = "$JS.API.CONSUMER.INFO." + bus.Stream + ".denied"
	contractDeniedPub  = "notifications.team.contract_denied"
	contractDeniedNext = "$JS.API.CONSUMER.MSG.NEXT." + bus.Stream + ".denied"
)

// contractListeners are the listener generations the capture starts, each with a user of its own:
// instance, machine id.
var contractListeners = [][2]string{
	{"api-a", "contract-api"}, {"api-b", "contract-api"}, {"off-a", "contract-off"},
	{"census-a", "contract-census-a"}, {"census-b", "contract-census-b"},
	{"census-a2", "contract-census-a"}, {"census-b2", "contract-census-b"},
	{"census-a3", "contract-census-a"}, {"census-b3", "contract-census-b"},
	{"census-a4", "contract-census-a"}, {"census-b4", "contract-census-b"},
	{"census-a5", "contract-census-a"},
	{"denied", "contract-denied"},
}

func TestCaptureConsumerContractShapes(t *testing.T) {
	if !*captureFixtures {
		t.Skip("writes $" + contractCaptureDirEnv + " under -capture, from real listener processes beside nats-server: " + contractCaptureCommand)
	}
	dir := os.Getenv(contractCaptureDirEnv)
	if dir == "" {
		t.Fatalf("$%s names no directory: the capture writes into the directory it names (%s)", contractCaptureDirEnv, contractCaptureCommand)
	}
	c := &contractCapture{dir: dir, started: time.Now().UTC(), http: &http.Client{Timeout: 2 * time.Minute}, processes: map[string]*listenertest.Listener{}}
	c.startCluster(t)
	c.binary = listenertest.Binary(t, listenertest.Build{Tags: []string{listenertest.ObservationTag}})
	c.countsOff = listenertest.Binary(t, listenertest.Build{Tags: []string{listenertest.ObservationTag},
		X: []string{"github.com/sjawhar/envoy/internal/bus.apiObservationCountsBuild=off"}})
	c.census = listenertest.Binary(t, listenertest.Build{Tags: []string{listenertest.ObservationTag},
		X: []string{"main.censusPinnedTTLBuild=" + contractPinnedTTL}})
	for _, b := range []struct{ name, path string }{{"observation", c.binary}, {"counts-off", c.countsOff}, {"census", c.census}} {
		c.binaries = append(c.binaries, map[string]string{"build": b.name, "sha256": fileSum(t, b.path)})
	}
	t.Cleanup(func() { c.finish(t) })

	t.Run("api", c.api)
	t.Run("api_counts_off", c.apiCountsOff)
	t.Run("census_start_and_count", c.censusStartAndCount)
	t.Run("census_segments", c.censusSegments)
	t.Run("nats_shapes", c.natsShapes)
}

// contractCapture is one capture: its directory, the manifest of every file it wrote, its cluster
// and its processes.
type contractCapture struct {
	dir     string
	started time.Time
	http    *http.Client

	mu    sync.Mutex
	files []map[string]any

	servers   []*contractServer
	urls      map[string]string
	adminURL  string
	admin     *nats.Conn
	js        jetstream.JetStream
	recorder  *jsapitap.Recorder
	binaries  []map[string]string
	processes map[string]*listenertest.Listener
	binary    string
	countsOff string
	census    string
}

// contractServer is one nats-server process of the capture's cluster.
type contractServer struct {
	name                          string
	client, cluster, monitor, pro int
	cmd                           *exec.Cmd
	done                          chan struct{}
	log, stdout                   string
}

// write keeps data as the capture's file name, with the command or call that made it and its
// times, in the manifest.
func (c *contractCapture) write(t *testing.T, name string, data []byte, made string, started, ended time.Time) {
	t.Helper()
	path := filepath.Join(c.dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	c.mu.Lock()
	c.files = append(c.files, map[string]any{"path": name, "bytes": len(data), "sha256": hex.EncodeToString(sum[:]),
		"made_by": made, "started_at": started, "ended_at": ended, "test": t.Name()})
	c.mu.Unlock()
}

// writeJSON keeps value as indented JSON.
func (c *contractCapture) writeJSON(t *testing.T, name string, value any, made string, started, ended time.Time) {
	t.Helper()
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	c.write(t, name, append(data, '\n'), made, started, ended)
}

// contractCall is one HTTP call as the capture keeps it: the request whole and the answer whole.
type contractCall struct {
	Method    string              `json:"method"`
	URL       string              `json:"url"`
	Request   string              `json:"request_body,omitempty"`
	Status    int                 `json:"status"`
	Header    map[string][]string `json:"header,omitempty"`
	Body      string              `json:"body"`
	Error     string              `json:"error,omitempty"`
	StartedAt time.Time           `json:"started_at"`
	EndedAt   time.Time           `json:"ended_at"`
}

// decode reads the call's answer body into into.
func (c *contractCall) decode(t *testing.T, into any) {
	t.Helper()
	if err := json.Unmarshal([]byte(c.Body), into); err != nil {
		t.Fatalf("decode the answer of %s %s (%d): %v: %s", c.Method, c.URL, c.Status, err, c.Body)
	}
}

// call sends one request, with the listeners' bearer where bearer is set, keeps it as name.json
// and answers it. A call that fails to answer is kept with its error.
func (c *contractCapture) call(t *testing.T, name, method, address, body string, bearer bool) contractCall {
	t.Helper()
	answer := c.send(method, address, body, bearer)
	c.writeJSON(t, name+".json", answer, method+" "+address, answer.StartedAt, answer.EndedAt)
	return answer
}

// send is call's request alone, which a goroutine other than the test's may make: it touches no
// testing.T and keeps nothing.
func (c *contractCapture) send(method, address, body string, bearer bool) contractCall {
	answer := contractCall{Method: method, URL: address, Request: body, StartedAt: time.Now().UTC()}
	request, err := http.NewRequest(method, address, strings.NewReader(body))
	if err == nil {
		if body != "" {
			request.Header.Set("Content-Type", "application/json")
		}
		if bearer {
			request.Header.Set("Authorization", "Bearer "+contractToken)
		}
		var response *http.Response
		if response, err = c.http.Do(request); err == nil {
			var data []byte
			data, err = io.ReadAll(response.Body)
			_ = response.Body.Close()
			answer.Status, answer.Header, answer.Body = response.StatusCode, response.Header, string(data)
		}
	}
	answer.EndedAt = time.Now().UTC()
	if err != nil {
		answer.Error = err.Error()
	}
	return answer
}

// control is a call of a listener's observation control server.
func (c *contractCapture) control(t *testing.T, name string, l *listenertest.Listener, method, route, body string) contractCall {
	t.Helper()
	return c.call(t, name, method, "http://"+controlAddress(t, l)+route, body, false)
}

// controlAddress is the control server's address the listener logged (listenertest's
// observation control listening line).
func controlAddress(t *testing.T, l *listenertest.Listener) string {
	t.Helper()
	for line := range strings.Lines(l.Output.Lines("observation control listening")) {
		var record struct {
			Addr string `json:"addr"`
		}
		if json.Unmarshal([]byte(line), &record) == nil && record.Addr != "" {
			return record.Addr
		}
	}
	t.Fatalf("the listener at %s logged no control address", l.URL)
	return ""
}

// cut keeps one /metrics answer of l, the cut of one response, as name.prom, with the host clock
// read just before and just after it and the request recorder's counts read just before and
// just after it in name.cut.json.
func (c *contractCapture) cut(t *testing.T, name string, l *listenertest.Listener) string {
	t.Helper()
	before := c.recorderSample(t)
	started := time.Now().UTC()
	status, body := l.Call(t, http.MethodGet, "/metrics", "")
	ended := time.Now().UTC()
	after := c.recorderSample(t)
	c.write(t, name+".prom", []byte(body), "GET "+l.URL+"/metrics", started, ended)
	c.writeJSON(t, name+".cut.json", map[string]any{"listener": l.URL, "status": status, "host_before": started, "host_after": ended,
		"recorder_before": before, "recorder_after": after}, "the cut's brackets", started, ended)
	return body
}

// recorderSample is the request recorder's counts by inbox prefix once it has every request the
// servers received before the read, with the read's times.
func (c *contractCapture) recorderSample(t *testing.T) map[string]any {
	t.Helper()
	started := time.Now().UTC()
	err := c.recorder.Flush(testwait.Context(t))
	sample := map[string]any{"started_at": started, "counts": c.recorder.Counts(), "ended_at": time.Now().UTC()}
	if err != nil {
		sample["error"] = err.Error()
	}
	return sample
}

// freePorts are n loopback ports the kernel chose, each held until the test ends by a reservation
// (testport.Reserve, as workloadTestPorts holds its ports): a socket bound with SO_REUSEADDR that
// never listens, beside which a nats-server binds the port and which no other socket is given.
func freePorts(t *testing.T, n int) []int {
	t.Helper()
	ports := make([]int, n)
	for i := range ports {
		reservation, port, err := testport.Reserve(&syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}})
		if err != nil {
			t.Fatalf("reserve a loopback port: %v", err)
		}
		t.Cleanup(func() { _ = syscall.Close(reservation) })
		ports[i] = port
	}
	return ports
}

// startCluster starts three nats-server processes of the binary on PATH, the load cluster's
// server, from the chart's render and the authorization of the harness (RenderServerConfig,
// WriteAuthDir), and the request recorder as the harness's admin.
func (c *contractCapture) startCluster(t *testing.T) {
	t.Helper()
	started := time.Now().UTC()
	version, err := exec.Command("nats-server", "--version").CombinedOutput()
	if err != nil {
		t.Fatalf("nats-server --version: %v: %s", err, version)
	}
	c.write(t, "servers/nats-server-version.txt", version, "nats-server --version", started, time.Now().UTC())
	auth := AuthClusterSpec{Users: NewHarnessUsers(contractPassword, false)}
	for _, g := range contractListeners {
		u, err := NewListenerGenerationUser(g[0], g[1], contractPassword)
		if err != nil {
			t.Fatal(err)
		}
		auth.Users = append(auth.Users, u)
	}
	if auth, err = DenyPublishSubjects(auth, ProgramListener+"-denied", contractDeniedAPI, contractDeniedPub, contractDeniedNext); err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	if err := WriteAuthDir(filepath.Join(work, "auth"), auth); err != nil {
		t.Fatal(err)
	}
	ports := freePorts(t, 12)
	for i := range 3 {
		c.servers = append(c.servers, &contractServer{name: "nats-" + strconv.Itoa(i), client: ports[i], cluster: ports[3+i], monitor: ports[6+i], pro: ports[9+i]})
	}
	for i, s := range c.servers {
		var routes []string
		for _, peer := range c.servers {
			if peer != s {
				routes = append(routes, "nats://127.0.0.1:"+strconv.Itoa(peer.cluster))
			}
		}
		config, err := RenderServerConfig(natsConfTemplate, auth.ServerOptions(ServerConfigOptions{
			ServerName: s.name, ClusterName: "envoy-contract", ClientPort: s.client, ClusterPort: s.cluster,
			MonitorPort: s.monitor, ProfPort: s.pro, StoreDir: filepath.Join(work, "store-"+strconv.Itoa(i)), Routes: routes,
		}, "auth"))
		if err != nil {
			t.Fatal(err)
		}
		conf := filepath.Join(work, s.name+".conf")
		if err := os.WriteFile(conf, []byte(config), 0o600); err != nil {
			t.Fatal(err)
		}
		c.write(t, "servers/"+s.name+".conf", []byte(config), "RenderServerConfig", started, time.Now().UTC())
		s.log = filepath.Join(c.dir, "servers", s.name+".log")
		s.stdout = filepath.Join(work, s.name+".stdout")
		out, err := os.Create(s.stdout)
		if err != nil {
			t.Fatal(err)
		}
		s.cmd = exec.Command("nats-server", "-c", conf, "-l", s.log)
		s.cmd.Stdout, s.cmd.Stderr = out, out
		if err := s.cmd.Start(); err != nil {
			t.Fatalf("start %s: %v", s.name, err)
		}
		s.done = make(chan struct{})
		go func() {
			_ = s.cmd.Wait()
			_ = out.Close()
			close(s.done)
		}()
	}
	for _, account := range auth.Accounts() {
		data, err := os.ReadFile(filepath.Join(work, "auth", account+".conf"))
		if err != nil {
			t.Fatal(err)
		}
		c.write(t, "servers/auth/"+account+".conf", data, "WriteAuthDir", started, time.Now().UTC())
	}
	c.urls = map[string]string{}
	for _, u := range auth.Users {
		var urls []string
		for _, s := range c.servers {
			urls = append(urls, (&url.URL{Scheme: "nats", User: url.UserPassword(u.Name, contractPassword), Host: "127.0.0.1:" + strconv.Itoa(s.client)}).String())
		}
		c.urls[u.Name] = strings.Join(urls, ",")
	}
	c.adminURL = strings.Split(c.urls[HarnessAdminUser], ",")[0]
	testwait.Eventually(t, "the three servers to form a cluster with a meta leader", func() bool {
		for _, s := range c.servers {
			response, err := http.Get("http://127.0.0.1:" + strconv.Itoa(s.monitor) + "/jsz")
			if err != nil {
				return false
			}
			var jsz struct {
				Meta *struct {
					Leader string `json:"leader"`
				} `json:"meta_cluster"`
			}
			err = json.NewDecoder(response.Body).Decode(&jsz)
			_ = response.Body.Close()
			if err != nil || jsz.Meta == nil || jsz.Meta.Leader == "" {
				return false
			}
		}
		return true
	})
	conn, err := nats.Connect(c.adminURL, nats.Name("contract capture admin"))
	if err != nil {
		t.Fatal(err)
	}
	c.admin = conn
	if c.js, err = jetstream.New(conn); err != nil {
		t.Fatal(err)
	}
	prefixes := []string{"_INBOX.capture_api_fixture", "_INBOX.capture_off_fixture", "_INBOX.capture_denied_fixture"}
	for _, g := range contractListeners {
		prefixes = append(prefixes, "_INBOX."+g[0])
	}
	recorderConn, err := nats.Connect(c.adminURL, nats.Name("contract capture API recorder"))
	if err != nil {
		t.Fatal(err)
	}
	if c.recorder, err = jsapitap.New(recorderConn, prefixes...); err != nil {
		t.Fatal(err)
	}
	c.writeJSON(t, "servers/cluster.json", map[string]any{"servers": c.serverRows(), "recorder_prefixes": prefixes, "users": userRows(auth)},
		"startCluster", started, time.Now().UTC())
}

func (c *contractCapture) serverRows() []map[string]any {
	var rows []map[string]any
	for _, s := range c.servers {
		rows = append(rows, map[string]any{"name": s.name, "client_port": s.client, "cluster_port": s.cluster, "monitor_port": s.monitor, "prof_port": s.pro})
	}
	return rows
}

func userRows(auth AuthClusterSpec) []map[string]any {
	var rows []map[string]any
	for _, u := range auth.Users {
		rows = append(rows, map[string]any{"name": u.Name, "account": u.Account, "program": u.Program, "instance": u.InstanceID,
			"machine": u.MachineID, "inbox_prefix": u.InboxPrefix, "measured": u.Measured, "publish_deny": u.Permissions.PublishDeny})
	}
	return rows
}

// listener starts a listener generation of binary with its own user, instance and inbox prefix,
// the relay log on and its control server, held at holds from its start, and waits for its ready
// line unless it is held.
func (c *contractCapture) listener(t *testing.T, binary, instance string, holds ...string) *listenertest.Listener {
	t.Helper()
	machine := ""
	for _, g := range contractListeners {
		if g[0] == instance {
			machine = g[1]
		}
	}
	l := listenertest.Start(t, listenertest.Options{
		Binary: binary, NATSURL: c.urls[ProgramListener+"-"+instance], MachineID: machine, Token: contractToken, Observe: true, Holds: holds,
		Env: []string{"ENVOY_INSTANCE_ID=" + instance, "ENVOY_INBOX_PREFIX=_INBOX." + instance, "ENVOY_NATS_REPLICAS=3", "ENVOY_RELAY_LOG=1"},
	})
	c.mu.Lock()
	c.processes[instance] = l
	c.mu.Unlock()
	if len(holds) == 0 {
		l.WaitForOutput(t, `"msg":"envoy-listener ready (NATS connected)"`)
	}
	return l
}

// stopped ends a listener with sig and keeps its whole output and its exit.
func (c *contractCapture) stopped(t *testing.T, instance string, sig syscall.Signal) {
	t.Helper()
	c.mu.Lock()
	l := c.processes[instance]
	delete(c.processes, instance)
	c.mu.Unlock()
	sent := time.Now().UTC()
	l.Signal(t, sig)
	testwait.Receive(t, "the listener "+instance+" to exit at "+sig.String(), l.Exited)
	c.keepOutput(t, instance, l, sig.String(), sent)
}

func (c *contractCapture) keepOutput(t *testing.T, instance string, l *listenertest.Listener, signal string, sent time.Time) {
	t.Helper()
	ended := time.Now().UTC()
	c.write(t, "processes/"+instance+".log", []byte(l.Output.String()), "the listener's standard output and error", sent, ended)
	code, exited := l.ExitCode()
	c.writeJSON(t, "processes/"+instance+".exit.json", map[string]any{"signal": signal, "signal_sent_at": sent, "exited": exited, "exit_code": code},
		"the listener's exit", sent, ended)
}

// events keeps the listener's whole control event stream so far.
func (c *contractCapture) events(t *testing.T, name string, l *listenertest.Listener) []listenertest.Event {
	t.Helper()
	answer := c.control(t, name, l, http.MethodGet, "/test/events?after=0", "")
	var events struct {
		Events []listenertest.Event `json:"events"`
	}
	answer.decode(t, &events)
	return events.Events
}

// apiCall is one call of the native fixture client on a tagged listener (/test/jsapi).
func (c *contractCapture) apiCall(t *testing.T, name string, l *listenertest.Listener, command map[string]any) contractCall {
	t.Helper()
	body, err := json.Marshal(command)
	if err != nil {
		t.Fatal(err)
	}
	return c.control(t, name, l, http.MethodPost, "/test/jsapi", string(body))
}

// apiCalls are the native calls of the API rows: ordinary and direct-get code answers, a raw
// refusal of an oversized raw request (nonzero raw F), a publish, NEXT, and the denied user's
// API, publish and NEXT.
var apiCalls = []struct {
	name, client, method, stream, call string
	oversized                          bool
}{
	{"stream-info", "fixture", "legacy_stream_info", bus.Stream, "", false},
	{"consumer-info-missing", "fixture", "legacy_consumer_info", bus.Stream, "contract-missing", false},
	{"typed-stream-info-missing", "fixture", "typed_stream_info", "CONTRACT_MISSING", "", false},
	{"consumer-names", "fixture", "raw_consumer_names", bus.Stream, "", false},
	{"stream-state", "fixture", "raw_stream_state", bus.Stream, "", false},
	{"publish", "fixture", "publish", "", "notifications.team.contract-api", false},
	{"direct-get", "fixture", "direct_get", bus.Stream, "notifications.team.contract-api", false},
	{"direct-get-missing", "fixture", "direct_get", bus.Stream, "notifications.team.contract-none", false},
	{"next-accepted", "fixture", "next", bus.Stream, "contract-missing", false},
	{"raw-update-oversized", "fixture", "raw_update_consumer", bus.Stream, "contract-missing", true},
	{"legacy-add-oversized", "fixture", "legacy_add_stream", "CONTRACT_OVERSIZED", "", true},
	{"denied-consumer-info", "denied", "legacy_consumer_info", bus.Stream, "denied", false},
	{"denied-publish", "denied", "publish", "", contractDeniedPub, false},
	{"denied-next", "denied", "next", bus.Stream, "denied", false},
}

// runAPICalls opens the two fixture clients on l, runs every call of apiCalls, and keeps a cut
// before and after the calls. A publish runs once more while a process-wide hold of
// api-operation-settled is armed, so the reach's event carries its native report; every other
// boundary of the calls is a passed event of the control stream, kept whole.
func (c *contractCapture) runAPICalls(t *testing.T, dir string, l *listenertest.Listener, fixturePrefix string) {
	t.Helper()
	server := strings.Split(c.urls[ProgramListener+"-api-a"], ",")[0]
	c.cut(t, dir+"/cut-before-calls", l)
	c.apiCall(t, dir+"/open-fixture", l, map[string]any{"action": "open", "client": "fixture", "url": server, "prefix": fixturePrefix})
	denied := strings.Split(c.urls[ProgramListener+"-denied"], ",")[0]
	c.apiCall(t, dir+"/open-denied", l, map[string]any{"action": "open", "client": "denied", "url": denied, "prefix": "_INBOX.capture_denied_fixture"})
	for i, call := range apiCalls {
		command := map[string]any{"action": "call", "client": call.client, "call": "contract-" + call.name, "method": call.method,
			"stream": call.stream, "name": call.call, "timeout": "10s"}
		if call.oversized {
			command["oversized"] = true
		}
		c.apiCall(t, fmt.Sprintf("%s/call-%02d-%s", dir, i+1, call.name), l, command)
	}
	c.cut(t, dir+"/cut-after-calls", l)

	armed := c.arm(t, dir+"/operation-settled/arm", l, listenertest.BarrierAPIOperationSettled)
	body, err := json.Marshal(map[string]any{"action": "call", "client": "fixture", "call": "contract-held-publish", "method": "publish",
		"name": "notifications.team.contract-held", "timeout": "30s"})
	if err != nil {
		t.Fatal(err)
	}
	address := "http://" + controlAddress(t, l) + "/test/jsapi"
	answered := make(chan contractCall, 1)
	go func() { answered <- c.send(http.MethodPost, address, string(body), false) }()
	if !c.reachedWithin(t, dir+"/operation-settled/wait", l, armed, 30*time.Second) {
		t.Errorf("no reach of %s within 30 s of the held publish", listenertest.BarrierAPIOperationSettled)
	}
	c.control(t, dir+"/operation-settled/holds", l, http.MethodGet, "/test/holds", "")
	c.release(t, dir+"/operation-settled/release", l, armed)
	select {
	case answer := <-answered:
		c.writeJSON(t, dir+"/operation-settled/held-publish.json", answer, "POST "+address, answer.StartedAt, answer.EndedAt)
	case <-time.After(90 * time.Second):
		t.Errorf("the held publish had no answer 90 s after the release")
	}
	c.apiCall(t, dir+"/status-fixture", l, map[string]any{"action": "status", "client": "fixture"})
	c.apiCall(t, dir+"/stop-fixture", l, map[string]any{"action": "stop", "client": "fixture"})
	c.apiCall(t, dir+"/stop-denied", l, map[string]any{"action": "stop", "client": "denied"})
	c.cut(t, dir+"/cut-after-held-publish", l)
	c.events(t, dir+"/events", l)
}

// part keeps, once the subtest ends, the whole output of every listener it started and did not
// stop: listenertest kills such a listener when its test ends, before this cleanup runs.
func (c *contractCapture) part(t *testing.T) {
	t.Cleanup(func() {
		c.mu.Lock()
		left := map[string]*listenertest.Listener{}
		for instance, l := range c.processes {
			left[instance] = l
			delete(c.processes, instance)
		}
		c.mu.Unlock()
		for instance, l := range left {
			select {
			case <-l.Exited:
			case <-time.After(30 * time.Second):
			}
			c.keepOutput(t, instance, l, "killed at the end of "+t.Name(), time.Now().UTC())
		}
	})
}

// api: the multi-family bank cuts of one listener lifetime, before and after its native calls
// (raw F among them), its startup, its restart into a new lifetime held at
// api-startup-requests-complete and that lifetime's first cut; then, on the new lifetime, the
// stored rows and recipient-row-observed of a registration, the binding read events and the
// metric-freshness clock.
func (c *contractCapture) api(t *testing.T) {
	c.part(t)
	a := c.listener(t, c.binary, "api-a")
	c.cut(t, "api/api-lifetime-start", a)
	c.events(t, "api/startup-events", a)
	c.runAPICalls(t, "api/calls", a, "_INBOX.capture_api_fixture")
	c.cut(t, "api-valid", a)
	c.cut(t, "api-raw-refusal", a)
	c.cut(t, "api-lifetime-before", a)
	c.stopped(t, "api-a", syscall.SIGTERM)
	b := c.listener(t, c.binary, "api-b", listenertest.BarrierAPIStartupComplete)
	reached := c.awaitEvent(t, "api/restart", b, func(e listenertest.Event) bool {
		return e.Barrier == listenertest.BarrierAPIStartupComplete && e.Kind == listenertest.EventReached
	})
	c.cut(t, "api/restart/held-at-startup", b)
	c.release(t, "api/restart/release-startup", b, listenertest.Hold{ID: reached.Hold})
	b.WaitForOutput(t, `"msg":"envoy-listener ready (NATS connected)"`)
	c.cut(t, "api-lifetime-after", b)
	c.events(t, "api/restart/events", b)
	c.recipientRows(t, b)
	c.bindingReadSettled(t, b)
	c.stopped(t, "api-b", syscall.SIGTERM)
}

// apiCountsOff: the same native calls on the counts-off build, its cuts and native results.
func (c *contractCapture) apiCountsOff(t *testing.T) {
	c.part(t)
	off := c.listener(t, c.countsOff, "off-a")
	c.runAPICalls(t, "api-counts-off", off, "_INBOX.capture_off_fixture")
	c.stopped(t, "off-a", syscall.SIGTERM)
}

// awaitEvent waits until l's control stream holds an event match accepts, keeps the stream as
// name/events-*.json and answers the event.
func (c *contractCapture) awaitEvent(t *testing.T, name string, l *listenertest.Listener, match func(listenertest.Event) bool) listenertest.Event {
	t.Helper()
	var found listenertest.Event
	n := 0
	testwait.Eventually(t, "an event of "+name, func() bool {
		n++
		for _, e := range c.events(t, fmt.Sprintf("%s/events-wait-%03d", name, n), l) {
			if match(e) {
				found = e
				return true
			}
		}
		time.Sleep(500 * time.Millisecond)
		return false
	})
	return found
}

// recipientRows: a normal registration with l, the interest bucket's stored row of it, and
// recipient-row-observed with no subject, the session's agent subject and two team subjects.
func (c *contractCapture) recipientRows(t *testing.T, l *listenertest.Listener) {
	t.Helper()
	const session = "contract-row"
	c.call(t, "recipient-row-observed/registration", http.MethodPost, l.URL+"/v1/interests/subscribe",
		`{"session_id":"`+session+`","topics":["notifications.agent.`+session+`","notifications.team.contract"],"capabilities":[],"self_subscribed":true,"delivery":{"consumer":true,"epoch":"`+session+`-epoch"},"client_instance_id":"`+session+`-instance"}`, true)
	c.keepBucketRows(t, "recipient-row-observed/interest-bucket", bus.InterestBucket, session)
	c.keepBucketRows(t, "recipient-row-observed/known-session-bucket", bus.KnownSessionBucket, session)
	for _, q := range []struct{ name, query string }{
		{"no-subject", "session_id=" + session},
		{"agent-subject", "session_id=" + session + "&subject=notifications.agent." + session},
		{"team-subject", "session_id=" + session + "&subject=notifications.team.contract"},
		{"other-team-subject", "session_id=" + session + "&subject=notifications.team.other"},
		{"unregistered", "session_id=contract-never-registered"},
	} {
		c.control(t, "recipient-row-observed/"+q.name, l, http.MethodGet, "/test/recipient-row-observed?"+q.query, "")
	}
}

// keepBucketRows keeps every entry of bucket whose key names session, with its revision and its
// value as stored.
func (c *contractCapture) keepBucketRows(t *testing.T, name, bucket, session string) {
	t.Helper()
	started := time.Now().UTC()
	kv, err := c.js.KeyValue(testwait.Context(t), bucket)
	if err != nil {
		t.Fatalf("open %s: %v", bucket, err)
	}
	keys, err := kv.Keys(testwait.Context(t))
	if err != nil {
		t.Fatalf("list %s: %v", bucket, err)
	}
	var rows []map[string]any
	for _, key := range keys {
		if !strings.Contains(key, session) {
			continue
		}
		entry, err := kv.Get(testwait.Context(t), key)
		if err != nil {
			t.Fatalf("read %s %s: %v", bucket, key, err)
		}
		rows = append(rows, map[string]any{"key": key, "revision": entry.Revision(), "created": entry.Created(), "value": string(entry.Value())})
	}
	c.writeJSON(t, name+".json", map[string]any{"bucket": bucket, "rows": rows}, "KeyValue "+bucket+" Keys and Get", started, time.Now().UTC())
}

// bindingReadSettled: the binding read events of l holding its binding, the probe's return, the
// reads after its binding durable is deleted, and the metric-freshness clock.
func (c *contractCapture) bindingReadSettled(t *testing.T, l *listenertest.Listener) {
	t.Helper()
	c.events(t, "binding-read-settled/events-start", l)
	c.keepConsumers(t, "binding-read-settled/consumers-before")
	c.control(t, "binding-read-settled/binding-probe-1", l, http.MethodPost, "/test/binding-probe", "")
	time.Sleep(3 * time.Second)
	c.events(t, "binding-read-settled/events-after-probe-1", l)
	for _, name := range c.consumerNames(t) {
		if strings.HasPrefix(name, "listener-") && strings.Contains(name, "contract-api") {
			started := time.Now().UTC()
			err := c.js.DeleteConsumer(testwait.Context(t), bus.Stream, name)
			result := "deleted"
			if err != nil {
				result = err.Error()
			}
			c.writeJSON(t, "binding-read-settled/delete-"+name+".json", map[string]string{"consumer": name, "result": result},
				"DeleteConsumer "+bus.Stream+" "+name, started, time.Now().UTC())
		}
	}
	c.control(t, "binding-read-settled/binding-probe-2", l, http.MethodPost, "/test/binding-probe", "")
	time.Sleep(10 * time.Second)
	c.events(t, "binding-read-settled/events-after-probe-2", l)
	c.keepConsumers(t, "binding-read-settled/consumers-after")
	c.cut(t, "binding-read-settled/metrics", l)
	c.control(t, "metric-clock/get-1", l, http.MethodGet, "/test/metric-clock", "")
	c.control(t, "metric-clock/advance-91s", l, http.MethodPost, "/test/metric-clock", `{"advance":"91s"}`)
	c.control(t, "metric-clock/get-2", l, http.MethodGet, "/test/metric-clock", "")
	c.cut(t, "metric-clock/metrics-after-advance", l)
	c.control(t, "metric-clock/advance-negative", l, http.MethodPost, "/test/metric-clock", `{"advance":"-1s"}`)
}

// consumerNames are the names of the notification stream's consumers, sorted.
func (c *contractCapture) consumerNames(t *testing.T) []string {
	t.Helper()
	stream, err := c.js.Stream(testwait.Context(t), bus.Stream)
	if err != nil {
		t.Fatalf("open %s: %v", bus.Stream, err)
	}
	var names []string
	lister := stream.ConsumerNames(testwait.Context(t))
	for name := range lister.Name() {
		names = append(names, name)
	}
	if err := lister.Err(); err != nil {
		t.Fatalf("list the consumers of %s: %v", bus.Stream, err)
	}
	slices.Sort(names)
	return names
}

// keepConsumers keeps the info of every consumer of the notification stream.
func (c *contractCapture) keepConsumers(t *testing.T, name string) {
	t.Helper()
	started := time.Now().UTC()
	var infos []any
	for _, consumer := range c.consumerNames(t) {
		info, err := c.js.Consumer(testwait.Context(t), bus.Stream, consumer)
		if err != nil {
			infos = append(infos, map[string]string{"name": consumer, "error": err.Error()})
			continue
		}
		infos = append(infos, info.CachedInfo())
	}
	c.writeJSON(t, name+".json", infos, "ConsumerNames and Consumer of "+bus.Stream, started, time.Now().UTC())
}

// censusRecord keeps the census bucket's frontier entry as stored, with its revision, and each
// running census listener's served record (/test/census) and /metrics.
func (c *contractCapture) censusRecord(t *testing.T, name string, listeners ...string) {
	t.Helper()
	started := time.Now().UTC()
	row := map[string]any{"bucket": bus.CensusBucket, "key": censusstate.FrontierKey}
	if kv, err := c.js.KeyValue(testwait.Context(t), bus.CensusBucket); err != nil {
		row["error"] = err.Error()
	} else if entry, err := kv.Get(testwait.Context(t), censusstate.FrontierKey); err != nil {
		row["error"] = err.Error()
	} else {
		row["revision"], row["created"], row["value"] = entry.Revision(), entry.Created(), string(entry.Value())
	}
	c.writeJSON(t, name+"/bucket-frontier.json", row, "KeyValue "+bus.CensusBucket+" Get "+censusstate.FrontierKey, started, time.Now().UTC())
	if info, err := c.js.Stream(testwait.Context(t), bus.Stream); err == nil {
		c.writeJSON(t, name+"/stream-info.json", info.CachedInfo(), "Stream "+bus.Stream, started, time.Now().UTC())
	}
	if consumer, err := c.js.Consumer(testwait.Context(t), bus.Stream, bus.CensusDurable); err == nil {
		c.writeJSON(t, name+"/census-consumer-info.json", consumer.CachedInfo(), "Consumer "+bus.CensusDurable, started, time.Now().UTC())
	} else {
		c.writeJSON(t, name+"/census-consumer-info.json", map[string]string{"error": err.Error()}, "Consumer "+bus.CensusDurable, started, time.Now().UTC())
	}
	for _, instance := range listeners {
		l := c.processes[instance]
		c.control(t, name+"/"+instance+"-census", l, http.MethodGet, "/test/census", "")
		c.cut(t, name+"/"+instance+"-metrics", l)
	}
}

// store publishes n messages on the census subject as the harness's admin and answers their
// stream sequences.
func (c *contractCapture) store(t *testing.T, name string, n int) []uint64 {
	t.Helper()
	started := time.Now().UTC()
	var seqs []uint64
	for i := range n {
		ack, err := c.js.Publish(testwait.Context(t), contractCensusSubject, fmt.Appendf(nil, `{"contract":%d}`, i))
		if err != nil {
			t.Fatalf("store on %s: %v", contractCensusSubject, err)
		}
		seqs = append(seqs, ack.Sequence)
	}
	c.writeJSON(t, name+".json", map[string]any{"subject": contractCensusSubject, "sequences": seqs}, "Publish "+contractCensusSubject, started, time.Now().UTC())
	return seqs
}

// arm arms a process-wide hold of barrier on l and answers it.
func (c *contractCapture) arm(t *testing.T, name string, l *listenertest.Listener, barrier string) listenertest.Hold {
	t.Helper()
	answer := c.control(t, name, l, http.MethodPost, "/test/holds", `{"barrier":"`+barrier+`"}`)
	var hold listenertest.Hold
	answer.decode(t, &hold)
	return hold
}

// reached waits until hold has caught a reach on l, and answers the reach's event.
func (c *contractCapture) reached(t *testing.T, name string, l *listenertest.Listener, hold listenertest.Hold) listenertest.Event {
	t.Helper()
	return c.awaitEvent(t, name, l, func(e listenertest.Event) bool { return e.Kind == listenertest.EventReached && e.Hold == hold.ID })
}

func (c *contractCapture) release(t *testing.T, name string, l *listenertest.Listener, hold listenertest.Hold) {
	t.Helper()
	c.control(t, name, l, http.MethodPost, "/test/holds/"+url.PathEscape(hold.ID)+"/release", "")
}

// censusStartAndCount: the C6 records as the census writes them. The parts before this one ran
// listeners of the default build, whose census made the census durable with the deployment's 30 s
// PinnedTTL; a census build's create of its own 5 s one is refused over it and leaves it so, and the
// last of those listeners' pin stands for 30 s after its stop. So with no listener running the
// durable is deleted and its record kept: census-a, started alone, makes it again with the census
// build's PinnedTTL, counts nothing at or below the record's frontier, and holds the count, which
// its log says, before census-b starts. Only the pinned listener counts, and both fetch, so a reach
// of census-before-fetch names no holder. B is held before its fetch, so it sends no pull while
// A counts. The holder A counts a batch of three messages, stored while it waits before a fetch,
// and is held at census-before-commit; A is killed holding the batch; B is armed at
// census-after-start and released before its fetch, so its pull gains the pin, and its start
// commit awaits the batch, held at census-after-start; once released, B counts and commits. The
// bucket's frontier entry, each listener's served record and /metrics are kept at each step.
func (c *contractCapture) censusStartAndCount(t *testing.T) {
	c.part(t)
	d := "census-start-and-count"
	c.deleteCensusDurable(t, d+"/0-delete-durable")
	a := c.listener(t, c.census, "census-a")
	c.store(t, d+"/0-first-message", 1)
	a.WaitForOutput(t, `"msg":"the census holds the count"`)
	b := c.listener(t, c.census, "census-b")
	time.Sleep(3 * time.Second)
	c.censusRecord(t, d+"/1-both-running", "census-a", "census-b")
	otherFetch := c.arm(t, d+"/2-arm-fetch-census-b", b, listenertest.BarrierCensusBeforeFetch)
	c.reached(t, d+"/2-fetch-census-b", b, otherFetch)
	fetch := c.arm(t, d+"/2-arm-fetch-census-a", a, listenertest.BarrierCensusBeforeFetch)
	c.reached(t, d+"/2-fetch-census-a", a, fetch)
	batch := c.store(t, d+"/3-batch", 3)
	counting := c.arm(t, d+"/3-arm-commit-census-a", a, listenertest.BarrierCensusBeforeCommit)
	c.release(t, d+"/3-release-fetch-census-a", a, fetch)
	held := c.reached(t, d+"/3-commit-census-a", a, counting)
	c.writeJSON(t, d+"/3-held-batch.json", map[string]any{"stored": batch, "census": held.Census}, "the batch the holder held at census-before-commit", time.Now().UTC(), time.Now().UTC())
	c.censusRecord(t, d+"/3-before-the-kill", "census-a", "census-b")
	c.store(t, d+"/4-rest", 2)
	c.stopped(t, "census-a", syscall.SIGKILL)
	started := c.arm(t, d+"/4-arm-start-census-b", b, listenertest.BarrierCensusAfterStart)
	c.release(t, d+"/4-release-fetch-census-b", b, otherFetch)
	c.reached(t, d+"/4-start-census-b", b, started)
	c.censusRecord(t, d+"/4-start-commit-awaiting", "census-b")
	c.release(t, d+"/5-release-start-census-b", b, started)
	time.Sleep(5 * time.Second)
	c.censusRecord(t, d+"/5-after-the-count", "census-b")
	c.events(t, d+"/5-events-census-b", b)
	copyFile(t, c, d+"/4-start-commit-awaiting/bucket-frontier.json", "census-frontier-awaiting.json")
	copyFile(t, c, d+"/5-after-the-count/bucket-frontier.json", "census-committed.json")
	c.stopped(t, "census-b", syscall.SIGTERM)
}

// deleteCensusDurable keeps the census durable's info and then deletes the durable as the
// harness's admin, keeping the census record, with no listener running: the next census start
// makes the durable again (docs/architecture.md, "A new baseline and a lost record"). Where no
// census durable stands, or no stream, as when this part runs alone, the read's answer is kept and
// nothing is deleted.
func (c *contractCapture) deleteCensusDurable(t *testing.T, name string) {
	t.Helper()
	c.mu.Lock()
	running := len(c.processes)
	c.mu.Unlock()
	if running != 0 {
		t.Fatalf("%d listeners still run; the census durable is deleted only with none running", running)
	}
	started := time.Now().UTC()
	consumer, err := c.js.Consumer(testwait.Context(t), bus.Stream, bus.CensusDurable)
	if errors.Is(err, jetstream.ErrConsumerNotFound) || errors.Is(err, jetstream.ErrStreamNotFound) {
		c.writeJSON(t, name+"/census-consumer-info.json", map[string]string{"error": err.Error()}, "Consumer "+bus.CensusDurable, started, time.Now().UTC())
		return
	}
	if err != nil {
		t.Fatalf("read %s before its delete: %v", bus.CensusDurable, err)
	}
	c.writeJSON(t, name+"/census-consumer-info.json", consumer.CachedInfo(), "Consumer "+bus.CensusDurable, started, time.Now().UTC())
	started = time.Now().UTC()
	if err := c.js.DeleteConsumer(testwait.Context(t), bus.Stream, bus.CensusDurable); err != nil {
		t.Fatalf("delete %s: %v", bus.CensusDurable, err)
	}
	c.writeJSON(t, name+"/deleted.json", map[string]string{"stream": bus.Stream, "consumer": bus.CensusDurable}, "DeleteConsumer "+bus.CensusDurable, started, time.Now().UTC())
}

// reachedWithin reports whether hold caught a reach on l within d, keeping each read.
func (c *contractCapture) reachedWithin(t *testing.T, name string, l *listenertest.Listener, hold listenertest.Hold, d time.Duration) bool {
	t.Helper()
	end := time.Now().Add(d)
	for n := 1; time.Now().Before(end); n++ {
		for _, e := range c.events(t, fmt.Sprintf("%s/events-wait-%03d", name, n), l) {
			if e.Kind == listenertest.EventReached && e.Hold == hold.ID {
				return true
			}
		}
		time.Sleep(time.Second)
	}
	return false
}

// copyFile keeps a copy of the capture's file from under the name to, as the readers name it.
func copyFile(t *testing.T, c *contractCapture, from, to string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(c.dir, filepath.FromSlash(from)))
	if err != nil {
		t.Fatal(err)
	}
	c.write(t, to, data, "a copy of "+from, time.Now().UTC(), time.Now().UTC())
}

// censusSegments: a new incarnation's absence, a record-only loss (the bucket deleted, the census
// consumer kept), a full erasure (bucket and consumer deleted) and a full erasure with no stream
// message removed (the same baseline sequence at a later writer time), each with both listeners
// stopped with SIGTERM before the deletes and started again after, held at census-before-fetch
// from their start for the first read.
func (c *contractCapture) censusSegments(t *testing.T) {
	c.part(t)
	segments := []struct {
		dir                       string
		deleteConsumer, removeOne bool
		first, second             string
	}{
		{"census-record-loss", false, true, "census-a2", "census-b2"},
		{"census-full-erasure", true, true, "census-a3", "census-b3"},
		{"census-same-sequence", true, false, "census-a4", "census-b4"},
	}
	c.listener(t, c.census, "census-a5")
	c.store(t, "census-segments/0-messages", 5)
	time.Sleep(3 * time.Second)
	c.censusRecord(t, "census-segments/0-counted", "census-a5")
	c.stopped(t, "census-a5", syscall.SIGTERM)
	for _, s := range segments {
		c.censusRecord(t, s.dir+"/0-before-the-delete")
		if s.removeOne {
			c.store(t, s.dir+"/0-retained", 3)
			seqs := c.store(t, s.dir+"/0-removed", 1)
			started := time.Now().UTC()
			stream, err := c.js.Stream(testwait.Context(t), bus.Stream)
			if err == nil {
				err = stream.DeleteMsg(testwait.Context(t), seqs[0])
			}
			result := "deleted"
			if err != nil {
				result = err.Error()
			}
			c.writeJSON(t, s.dir+"/0-delete-message.json", map[string]any{"sequence": seqs[0], "result": result}, "DeleteMsg", started, time.Now().UTC())
		}
		started := time.Now().UTC()
		result := map[string]string{"bucket": "deleted"}
		if err := c.js.DeleteKeyValue(testwait.Context(t), bus.CensusBucket); err != nil {
			result["bucket"] = err.Error()
		}
		if s.deleteConsumer {
			result["census_consumer"] = "deleted"
			if err := c.js.DeleteConsumer(testwait.Context(t), bus.Stream, bus.CensusDurable); err != nil {
				result["census_consumer"] = err.Error()
			}
		}
		c.writeJSON(t, s.dir+"/1-deletes.json", result, "DeleteKeyValue "+bus.CensusBucket+" and DeleteConsumer "+bus.CensusDurable, started, time.Now().UTC())
		hostBefore := time.Now().UTC()
		first := c.listener(t, c.census, s.first, listenertest.BarrierCensusBeforeFetch)
		reached := c.awaitEvent(t, s.dir+"/2-first-held", first, func(e listenertest.Event) bool {
			return e.Barrier == listenertest.BarrierCensusBeforeFetch && e.Kind == listenertest.EventReached
		})
		c.cut(t, s.dir+"/2-new-incarnation-before-its-first-fetch", first)
		c.control(t, s.dir+"/2-first-census", first, http.MethodGet, "/test/census", "")
		c.release(t, s.dir+"/2-release-first-fetch", first, listenertest.Hold{ID: reached.Hold})
		first.WaitForOutput(t, `"msg":"envoy-listener ready (NATS connected)"`)
		c.listener(t, c.census, s.second)
		c.store(t, s.dir+"/3-fresh-marker", 1)
		time.Sleep(5 * time.Second)
		c.writeJSON(t, s.dir+"/3-host-clock.json", map[string]any{"before_restart": hostBefore, "after_both_baselines": time.Now().UTC()},
			"the host clock around the restart", hostBefore, time.Now().UTC())
		c.censusRecord(t, s.dir+"/3-after-the-restart", s.first, s.second)
		c.stopped(t, s.first, syscall.SIGTERM)
		c.stopped(t, s.second, syscall.SIGTERM)
	}
	// The record-only loss's new incarnation holds no record before its first fetch, so its scrape
	// serves no U, baseline sequence or baseline time; a full erasure writes its new record at its
	// start, before that fetch, and serves all three.
	copyFile(t, c, "census-record-loss/2-new-incarnation-before-its-first-fetch.prom", "census-new-incarnation-absent.prom")
}

// natsShapes: the cluster binary's own replies and refusals on raw connections, as the spike's
// raw-request.py makes them, and the servers' permission violation lines in their whole logs.
func (c *contractCapture) natsShapes(t *testing.T) {
	c.part(t)
	server := c.servers[0]
	for _, r := range []struct{ name, user, subject, payload string }{
		{"api-success", HarnessAdminUser, "$JS.API.STREAM.INFO." + bus.Stream, ""},
		{"api-json-error", HarnessAdminUser, "$JS.API.STREAM.INFO.CONTRACT_MISSING", ""},
		{"api-permission-denied", ProgramListener + "-denied", contractDeniedAPI, ""},
		{"publish-success", HarnessAdminUser, contractCensusSubject, `{"contract":"shape"}`},
		{"publish-permission-denied", ProgramListener + "-denied", contractDeniedPub, `{"contract":"denied"}`},
		{"next-accepted", HarnessAdminUser, "$JS.API.CONSUMER.MSG.NEXT." + bus.Stream + ".CONTRACT_MISSING", `{"batch":1,"no_wait":true}`},
		{"next-denied", ProgramListener + "-denied", contractDeniedNext, `{"batch":1,"no_wait":true}`},
		{"direct-get-missing", HarnessAdminUser, "$JS.API.DIRECT.GET." + bus.Stream, `{"seq":999999999}`},
	} {
		started := time.Now().UTC()
		wire := rawRequest(t, server.client, r.user, r.subject, r.payload)
		c.write(t, "nats-shapes/"+r.name+".wire", wire, fmt.Sprintf("raw CONNECT as %s, SUB, PUB %s, PING, 2 s of reads", r.user, r.subject), started, time.Now().UTC())
	}
	for _, s := range c.servers {
		started := time.Now().UTC()
		response, err := c.http.Get("http://127.0.0.1:" + strconv.Itoa(s.monitor) + "/connz?subs=1&auth=true&limit=1024")
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(response.Body)
		_ = response.Body.Close()
		c.write(t, "nats-shapes/connz-"+s.name+".json", data, "GET /connz?subs=1&auth=true&limit=1024", started, time.Now().UTC())
	}
}

// rawRequest is the spike's raw-request.py in Go: a connection as user with the fixture password
// that subscribes an inbox, publishes payload on subject with that inbox as reply, pings, and
// keeps every byte the server sends until it is silent for 2 s.
func rawRequest(t *testing.T, port int, user, subject, payload string) []byte {
	t.Helper()
	conn, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(port), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	connect, err := json.Marshal(map[string]any{"name": user, "user": user, "pass": contractPassword, "headers": true, "no_responders": true, "verbose": false})
	if err != nil {
		t.Fatal(err)
	}
	reply := "_INBOX.contract_raw." + strings.NewReplacer("-", "_", ".", "_").Replace(user)
	if user == HarnessAdminUser {
		reply = "_INBOX.contract_raw.admin"
	}
	var wire bytes.Buffer
	fmt.Fprintf(&wire, "CONNECT %s\r\nSUB %s 1\r\nPUB %s %s %d\r\n%s\r\nPING\r\n", connect, reply, subject, reply, len(payload), payload)
	if _, err := conn.Write(wire.Bytes()); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	reader := bufio.NewReader(conn)
	buf := make([]byte, 65536)
	for {
		_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		n, err := reader.Read(buf)
		out.Write(buf[:n])
		if err != nil {
			break
		}
	}
	return out.Bytes()
}

// finish stops every listener still running and the servers, keeps their whole output and logs,
// and writes the manifest of every file the capture wrote.
func (c *contractCapture) finish(t *testing.T) {
	c.mu.Lock()
	var running []string
	for instance := range c.processes {
		running = append(running, instance)
	}
	c.mu.Unlock()
	slices.Sort(running)
	for _, instance := range running {
		c.stopped(t, instance, syscall.SIGTERM)
	}
	if c.recorder != nil {
		_ = c.recorder.Close()
	}
	if c.admin != nil {
		c.admin.Close()
	}
	for _, s := range c.servers {
		sent := time.Now().UTC()
		_ = s.cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-s.done:
		case <-time.After(60 * time.Second):
			_ = s.cmd.Process.Kill()
			<-s.done
		}
		for _, f := range []struct{ name, path string }{{s.name + ".log", s.log}, {s.name + ".stdout", s.stdout}} {
			data, err := os.ReadFile(f.path)
			if err != nil {
				t.Errorf("read %s: %v", f.path, err)
				continue
			}
			c.write(t, "servers/"+f.name, data, "the server's whole "+strings.TrimPrefix(filepath.Ext(f.name), "."), sent, time.Now().UTC())
		}
	}
	module := ""
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, dep := range info.Deps {
			if dep.Path == "github.com/nats-io/nats-server/v2" {
				module = dep.Version
			}
		}
	}
	version, _ := os.ReadFile(filepath.Join(c.dir, "servers", "nats-server-version.txt"))
	c.mu.Lock()
	files := slices.Clone(c.files)
	c.mu.Unlock()
	c.writeJSON(t, "shapes-manifest.json", map[string]any{
		"command": contractCaptureCommand, "started_at": c.started, "ended_at": time.Now().UTC(), "failed": t.Failed(),
		"nats_server":     map[string]string{"cluster_binary": strings.TrimSpace(string(version)), "compiled_catalogue_module": module},
		"listener_builds": c.binaries, "files": files,
	}, "TestCaptureConsumerContractShapes", c.started, time.Now().UTC())
}

// fileSum is the hex SHA-256 of the file at path.
func fileSum(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
