//go:build intake_harness && unix

package harness

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/intake/stores"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testcheckout"
)

// Options selects a private stack. Servers defaults to three and must be at
// least three: the programs require the declared three-copy topology.
type Options struct {
	Dir      string
	Servers  int
	Dispatch bool
	// DispatchEnv supplies settings such as merge-window repositories, worker
	// URL and App credentials before Dispatch's first boot.
	DispatchEnv map[string]string
	ExtraUsers  map[string]natsgrant.Permissions
	// ConfigureFixtures runs after default fixtures are rendered, before the
	// broker starts. It may append or replace routes.json and response files.
	// PROVENANCE.json's repository selects the seeded Dispatch repository and
	// the broker installation's owner; retain or update it with custom routes.
	ConfigureFixtures func(t testing.TB, dir string)
	// CIEventsMaxBytes is the byte limit ENVOY_CI_EVENTS is provisioned with, in place of
	// proctest.CIEvents' small default, before any program starts. Zero takes it from
	// INTAKE_CI_EVENTS_MAX_BYTES, the run descriptor's input, and keeps the declaration's limit
	// where that is unset. Every other setting of the stream stays the declaration's.
	CIEventsMaxBytes int64
}

// Stack exposes the run's files without exposing credential contents.
type Stack struct {
	Dir           string
	FixtureDir    string
	SeedFiles     map[string]string
	Binaries      map[string]string
	BrokerDir     string
	BrokerExports map[string]string
	MachineID     string

	module            string
	env               map[string]string
	runtimeEnv        map[string]string
	urls              string
	receiver          *Program
	processor         *Program
	dispatch          *Program
	dispatchEnv       map[string]string
	broker            *Program
	servers           []*Program
	instances         []*instance
	provisioning      *nats.Conn
	js                nats.JetStreamContext
	secrets           []string
	githubSecret      string
	slackSecret       string
	adminURL          string
	brokerDatabase    string
	fixtureRepository string
	ciEventsMaxBytes  int64
}

// Main runs a package's TestMain through cmdtest in a private scratch directory,
// so its stale-build sweep cannot remove another test process's files.
func Main(m *testing.M) int {
	parent, hadParent := os.LookupEnv("TMPDIR")
	dir, err := os.MkdirTemp("", "intake-harness-builds-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "harness: create private build root:", err)
		return 1
	}
	if err := os.Setenv("TMPDIR", dir); err != nil {
		_ = os.RemoveAll(dir)
		return 1
	}
	code := cmdtest.Main(m)
	if hadParent {
		_ = os.Setenv("TMPDIR", parent)
	} else {
		_ = os.Unsetenv("TMPDIR")
	}
	if err := os.RemoveAll(dir); err != nil {
		fmt.Fprintln(os.Stderr, "harness: remove private build root:", err)
		return 1
	}
	return code
}

// Start builds once, provisions only as the administrator, and fails at the
// first missing prerequisite. Cleanup is installed before any child starts.
func Start(t testing.TB, o Options) *Stack {
	t.Helper()
	if o.Servers == 0 {
		o.Servers = 3
	}
	if o.Servers < 3 {
		t.Fatal("intake needs at least three JetStream servers")
	}
	for name := range o.ExtraUsers {
		if name == "provision" || name == "receiver" || name == "processor" || name == "dispatch" || name == "" || filepath.Base(name) != name || name == "." || name == ".." {
			t.Fatalf("invalid or reserved extra NATS user %q", name)
		}
	}
	admin := os.Getenv("DISPATCH_TEST_DATABASE_URL")
	if admin == "" {
		admin = os.Getenv("LEGION_TEST_PG_DSN")
	}
	if admin == "" {
		t.Fatal("set DISPATCH_TEST_DATABASE_URL or LEGION_TEST_PG_DSN to the disposable Postgres server")
	}
	admin = plainPostgresURL(t, admin)
	if err := enableChildReaping(); err != nil {
		t.Fatalf("enable owned-child reaping: %v", err)
	}
	for _, binary := range []string{"go", "bash", "curl", "jq", "psql"} {
		if _, err := exec.LookPath(binary); err != nil {
			t.Fatalf("stack prerequisite %s: %v", binary, err)
		}
	}
	packageDir, err := testcheckout.Find()
	if err != nil {
		t.Fatal(err)
	}
	module := packageDir
	for {
		if info, err := os.Stat(filepath.Join(module, "go.mod")); err == nil && !info.IsDir() {
			break
		}
		next := filepath.Dir(module)
		if next == module {
			t.Fatal("cannot locate envoy go.mod")
		}
		module = next
	}
	dir := o.Dir
	if dir == "" {
		dir = t.TempDir()
	}
	dir, err = filepath.Abs(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, sub := range []string{"", "logs", "home", "tmp", "tools"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	s := &Stack{Dir: dir, module: module, adminURL: admin, SeedFiles: map[string]string{}, Binaries: map[string]string{}, MachineID: "intake-harness-" + randomHex(t, 8), ciEventsMaxBytes: ciEventsMaxBytes(t, o.CIEventsMaxBytes)}
	s.dispatchEnv = cloneMap(o.DispatchEnv)
	for name, value := range s.dispatchEnv {
		if strings.Contains(name, "TOKEN") || strings.Contains(name, "SECRET") || strings.Contains(name, "KEY") || strings.Contains(name, "DATABASE_URL") {
			s.secrets = append(s.secrets, value)
		}
	}
	s.secrets = append(s.secrets, admin)
	workspace := filepath.Join(module, "..", "..", "go.work")
	s.env = map[string]string{"PATH": os.Getenv("PATH"), "HOME": filepath.Join(dir, "home"), "XDG_CONFIG_HOME": filepath.Join(dir, "home", "config"), "XDG_DATA_HOME": filepath.Join(dir, "home", "data"), "TMPDIR": filepath.Join(dir, "tmp"), "LANG": "C.UTF-8", "GOMAXPROCS": "2", "GOGC": "20", "GOFLAGS": "-p=1 -mod=readonly", "GOWORK": workspace}
	for _, key := range []string{"GOCACHE", "GOMODCACHE", "GOPATH", "GOPROXY", "GOSUMDB"} {
		if value := os.Getenv(key); value != "" {
			s.env[key] = value
		}
	}
	if s.env["GOCACHE"] == "" {
		if cache, err := os.UserCacheDir(); err == nil {
			s.env["GOCACHE"] = filepath.Join(cache, "go-build")
		}
	}
	if s.env["GOPATH"] == "" {
		if home, err := os.UserHomeDir(); err == nil {
			s.env["GOPATH"] = filepath.Join(home, "go")
		}
	}
	// Intake's closed settings readers accept platform runtime settings, not
	// the Go tool's cache, module and build settings used by the broker script.
	s.runtimeEnv = map[string]string{}
	for _, name := range []string{"PATH", "HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "TMPDIR", "LANG", "GOMAXPROCS", "GOGC"} {
		s.runtimeEnv[name] = s.env[name]
	}
	// DatabaseOn registers its drop first. The later stack cleanup therefore
	// stops all binaries before that drop runs, including on a failed boot.
	dispatchDatabase := ""
	if o.Dispatch {
		dispatchDatabase = testdb.DatabaseOn(t, admin, "", "intake_dispatch")
		s.secrets = append(s.secrets, dispatchDatabase)
	}
	t.Cleanup(func() { s.cleanup(t) })
	buildEnv := append(os.Environ(), "GOWORK="+workspace)
	for _, target := range []struct{ name, target string }{{"envoy-intake-processor", "./cmd/intake-processor"}, {"envoy-intake-receiver", "./cmd/intake-receiver"}, {"envoy-dispatch", "./cmd/dispatch"}, {"nats-server", "github.com/nats-io/nats-server/v2"}} {
		s.Binaries[target.name] = cmdtest.BuildCommand(t, cmdtest.Command{Name: target.name, Dir: module, Target: target.target, Flags: []string{"-p=1"}, Env: buildEnv})
	}
	s.startCluster(t, o)
	s.startBroker(t, o.ConfigureFixtures)
	var dispatchPort *cmdtest.HeldPort
	dispatchAddress := ""
	if o.Dispatch {
		dispatchPort = cmdtest.HoldPort(t)
		dispatchAddress = dispatchPort.Addr
	} else {
		dispatchAddress = loopbackAddress(t)
	}
	dispatchURL := "http://" + dispatchAddress
	s.githubSecret, s.slackSecret = randomHex(t, 24), randomHex(t, 24)
	s.secrets = append(s.secrets, s.githubSecret, s.slackSecret)
	s.receiver = s.program("receiver", s.Binaries["envoy-intake-receiver"], map[string]string{"NATS_URLS": s.urls, "NATS_NKEY_SEED_FILE": s.SeedFiles["receiver"], "ENVOY_GITHUB_WEBHOOK_SECRET": s.githubSecret, "ENVOY_SLACK_SIGNING_SECRET": s.slackSecret})
	s.receiver.prepare = func(t testing.TB, p *Program) {
		p.Address = loopbackAddress(t)
		p.MetricsAddress = loopbackAddress(t)
		p.Env["ENVOY_INTAKE_LISTEN"], p.Env["ENVOY_INTAKE_METRICS_LISTEN"] = p.Address, p.MetricsAddress
	}
	hooks := filepath.Join(dir, "hooks.json")
	owner, _, _ := strings.Cut(s.fixtureRepository, "/")
	writeJSON(t, hooks, map[string]any{"hooks": []any{map[string]any{"kind": "app", "owner": appSlug, "id": GitHubHookID, "app_id": GitHubAppID, "profile": appProfile, "installations": map[string]int{owner: 10}}}})
	s.processor = s.program("processor", s.Binaries["envoy-intake-processor"], map[string]string{"NATS_URLS": s.urls, "NATS_NKEY_SEED_FILE": s.SeedFiles["processor"], "ENVOY_INTAKE_HOOK_LIST": hooks, "ENVOY_VERDICT_APP_ID": GitHubAppID, "AGENT_SECRETS_URL": s.BrokerExports["AGENT_SECRETS_URL"], "AGENT_SECRETS_MACHINE_IDENTITY": "kubernetes", "AGENT_SECRETS_POD_TOKEN_FILE": s.BrokerExports["DEV_BROKER_INTAKE_POD_TOKEN_FILE"], "AGENT_SECRETS_MACHINE_TOKEN_FILE": s.BrokerExports["DEV_BROKER_INTAKE_EXCHANGE_TOKEN_FILE"], "ENVOY_INTAKE_GITHUB_READ_PROFILE": readProfile, "DISPATCH_URL": dispatchURL})
	s.processor.prepare = func(t testing.TB, p *Program) {
		p.Address = loopbackAddress(t)
		p.MetricsAddress = loopbackAddress(t)
		p.Env["ENVOY_INTAKE_ADMIN_LISTEN"], p.Env["ENVOY_INTAKE_METRICS_LISTEN"] = p.Address, p.MetricsAddress
	}
	s.receiver.Start(t)
	s.processor.Start(t)
	if o.Dispatch {
		s.startDispatch(t, dispatchDatabase, dispatchPort)
		s.AwaitKey(t, bus.WebhookRedeliveryBucket, "stopped")
		s.AwaitKey(t, bus.IntakeStateBucket, "handover.taken")
	}
	return s
}

func (s *Stack) program(name, binary string, env map[string]string) *Program {
	return &Program{Name: name, Binary: binary, Env: env, stack: s, readyPath: "/readyz", healthyBody: true}
}
func (s *Stack) URLs() string          { return s.urls }
func (s *Stack) Receiver() *Program    { return s.receiver }
func (s *Stack) Processor() *Program   { return s.processor }
func (s *Stack) Dispatch() *Program    { return s.dispatch }
func (s *Stack) Server(i int) *Program { return s.servers[i] }

// Provisioning returns a stack-owned connection; cleanup closes it before NATS.
// Callers use it for admin observations, never to stand in for a service grant.
func (s *Stack) Provisioning(t testing.TB) (*nats.Conn, nats.JetStreamContext) {
	t.Helper()
	if s.provisioning == nil {
		s.provisioning, s.js = s.connect(t, s.urls)
	}
	return s.provisioning, s.js
}

func (s *Stack) connect(t testing.TB, urls string) (*nats.Conn, nats.JetStreamContext) {
	t.Helper()
	option, err := nats.NkeyOptionFromSeed(s.SeedFiles["provision"])
	if err != nil {
		t.Fatal(err)
	}
	nc, err := nats.Connect(urls, option, nats.Name("intake-harness-provision"), nats.Timeout(5*time.Second), nats.MaxReconnects(5))
	if err != nil {
		t.Fatalf("connect provisioning user: %v\n%s", err, s.serverLogs())
	}
	js, err := nc.JetStream(nats.MaxWait(3 * time.Second))
	if err != nil {
		nc.Close()
		t.Fatal(err)
	}
	return nc, js
}

func (s *Stack) startCluster(t testing.TB, o Options) {
	t.Helper()
	grants := map[string]natsgrant.Permissions{"provision": {Publish: []string{">"}, Subscribe: []string{">"}}, "receiver": natsgrant.IntakeReceiver(), "processor": natsgrant.IntakeProcessor(), "dispatch": natsgrant.Dispatch(s.MachineID)}
	for name, permissions := range o.ExtraUsers {
		grants[name] = permissions
	}
	type rules struct {
		Allow []string `json:"allow"`
		Deny  []string `json:"deny,omitempty"`
	}
	type permissions struct {
		Publish   rules `json:"publish"`
		Subscribe rules `json:"subscribe"`
	}
	type user struct {
		NKey        string      `json:"nkey"`
		Permissions permissions `json:"permissions"`
	}
	names := make([]string, 0, len(grants))
	for name := range grants {
		names = append(names, name)
	}
	sort.Strings(names)
	users := make([]user, 0, len(names))
	for _, name := range names {
		key, err := nkeys.CreateUser()
		if err != nil {
			t.Fatal(err)
		}
		seed, err := key.Seed()
		if err != nil {
			key.Wipe()
			t.Fatal(err)
		}
		public, err := key.PublicKey()
		if err != nil {
			key.Wipe()
			t.Fatal(err)
		}
		path := filepath.Join(s.Dir, name+".seed")
		if err := os.WriteFile(path, seed, 0o600); err != nil {
			key.Wipe()
			t.Fatal(err)
		}
		key.Wipe()
		s.SeedFiles[name] = path
		grant := grants[name]
		users = append(users, user{public, permissions{rules{grant.Publish, grant.PublishDeny}, rules{grant.Subscribe, grant.SubscribeDeny}}})
	}
	host, ports, err := testport.LoopbackPorts(o.Servers * 3)
	if err != nil {
		t.Fatal(err)
	}
	urls := make([]string, o.Servers)
	for i := range o.Servers {
		urls[i] = "nats://" + net.JoinHostPort(host, strconv.Itoa(ports[i*3]))
		routes := []string{}
		for j := range o.Servers {
			if j != i {
				routes = append(routes, "nats-route://"+net.JoinHostPort(host, strconv.Itoa(ports[j*3+1])))
			}
		}
		monitor := net.JoinHostPort(host, strconv.Itoa(ports[i*3+2]))
		// no_advertise keeps each server's client URLs out of INFO, so a client reaches only the
		// URLs it was given: a test that puts a proxy in front of a program keeps every connect
		// and reconnect of that program on the proxy.
		config := map[string]any{"server_name": fmt.Sprintf("%s-%d", s.MachineID, i), "host": host, "port": ports[i*3], "http": monitor, "jetstream": map[string]any{"store_dir": filepath.Join(s.Dir, fmt.Sprintf("nats-%d", i)), "max_memory_store": 64 << 20, "max_file_store": int64(120) << 30}, "cluster": map[string]any{"name": s.MachineID, "host": host, "port": ports[i*3+1], "routes": routes, "no_advertise": true}, "authorization": map[string]any{"users": users}}
		path := filepath.Join(s.Dir, fmt.Sprintf("nats-%d.json", i))
		writeJSON(t, path, config)
		p := s.program(fmt.Sprintf("nats-%d", i), s.Binaries["nats-server"], nil)
		p.Args = []string{"-js", "-c", path}
		p.MetricsAddress = monitor
		p.readyPath = "/healthz?js-enabled-only=true"
		p.healthyBody = false
		p.launch(t)
		s.servers = append(s.servers, p)
	}
	s.urls = strings.Join(urls, ",")
	if !testwait.Holds(waitBound(t, time.Minute), 100*time.Millisecond, func() bool {
		for _, server := range s.servers {
			if !server.running() {
				t.Fatalf("NATS exited before readiness:\n%s", s.serverLogs())
			}
			body, status := getHTTP("http://" + server.MetricsAddress + server.readyPath)
			if status != 200 || !bytes.Contains(body, []byte(`"ok"`)) {
				return false
			}
		}
		return true
	}) {
		t.Fatalf("NATS JetStream health did not answer:\n%s", s.serverLogs())
	}
	_, js := s.Provisioning(t)
	if !testwait.Holds(waitBound(t, time.Minute), 200*time.Millisecond, func() bool { _, err := js.AccountInfo(); return err == nil }) {
		t.Fatalf("JetStream account API did not become ready:\n%s", s.serverLogs())
	}
	// The required provisioning command is the sole creator of intake's
	// topology. There is no retry that omits CI events and no fallback creator.
	provision := []string{"run", "-p=1", "./internal/intake/stores/testdata/provision", "-url", s.urls, "-creds", s.SeedFiles["provision"], "-copies", "3", "-ci-events"}
	if s.ciEventsMaxBytes > 0 {
		provision = append(provision, "-ci-events-max-bytes", strconv.FormatInt(s.ciEventsMaxBytes, 10))
	}
	s.run(t, "provision", "go", provision...)
	for _, store := range stores.Declared(3) {
		name := store.Name
		if store.KeyValue != nil {
			name = "KV_" + store.KeyValue.Bucket
		} else if store.Object != nil {
			name = "OBJ_" + store.Object.Bucket
		} else {
			name = store.Stream.Name
		}
		info, err := js.StreamInfo(name)
		if err != nil || info.Config.Replicas != 3 {
			t.Fatalf("provisioned store %s lacks three copies: %v\n%s", name, err, s.serverLogs())
		}
		for _, consumer := range store.Consumers {
			if _, err := js.ConsumerInfo(name, consumer.Durable); err != nil {
				t.Fatalf("provisioned durable %s/%s: %v", name, consumer.Durable, err)
			}
		}
	}
	ciInfo, err := js.StreamInfo(bus.CIEventsStream)
	if err != nil {
		t.Fatalf("read the provisioned CI stream: %v", err)
	}
	if want := s.ciEventsDeclaration(); !ciStreamMatches(ciInfo.Config, want) {
		t.Fatalf("provisioned CI stream differs from its declaration: copies %d max_bytes %d, want copies %d max_bytes %d and every other setting the declaration's", ciInfo.Config.Replicas, ciInfo.Config.MaxBytes, want.Replicas, want.MaxBytes)
	}
	owner, err := bus.ConnectOwningStream(strings.Split(s.urls, ","), bus.WithReplicas(3), bus.WithRemoteNATSAuthorization(true), bus.WithEnvironment(func(name string) (string, bool) {
		if name == "NATS_NKEY_SEED_FILE" {
			return s.SeedFiles["provision"], true
		}
		return "", false
	}))
	if err != nil {
		t.Fatalf("shared notification owner path: %v", err)
	}
	defer owner.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	ci, err := cistore.Open(ctx, owner.Conn, logging.NewWithWriter("intake-harness", io.Discard), cistore.WithReplicas(3))
	if err != nil {
		t.Fatalf("shared CI owner path: %v", err)
	}
	ci.StopWatch()
	for _, name := range []string{bus.Stream, "KV_" + bus.CIStateBucket} {
		info, err := js.StreamInfo(name)
		if err != nil || info.Config.Replicas != 3 {
			t.Fatalf("shared owner baseline %s lacks three copies: %v", name, err)
		}
	}
}

func (s *Stack) serverLogs() string {
	var out strings.Builder
	for _, p := range s.servers {
		fmt.Fprintf(&out, "%s:\n%s\n", p.Name, p.LogTail(30))
	}
	return out.String()
}

func (s *Stack) run(t testing.TB, name, binary string, args ...string) []byte {
	t.Helper()
	p := s.program(name, binary, nil)
	p.Args = args
	p.buildEnvironment = true
	p.launch(t)
	if !awaitExit(p.current, waitBound(t, 20*time.Minute)) {
		p.Kill(t)
		t.Fatalf("%s exceeded its command deadline:\n%s", name, p.LogTail(80))
	}
	data, err := os.ReadFile(p.LogPath)
	if err != nil {
		t.Fatal(err)
	}
	if p.current.exit != 0 {
		t.Fatalf("%s exited %d:\n%s", name, p.current.exit, s.clean(string(data)))
	}
	return data
}

// AwaitKey reads the current stream leader, not a possibly lagging KV replica.
func (s *Stack) AwaitKey(t testing.TB, bucket, key string) nats.KeyValueEntry {
	t.Helper()
	nc, js := s.Provisioning(t)
	kv, err := bus.OpenKeyValue(context.Background(), nc, js, bucket)
	if err != nil {
		t.Fatalf("open %s: %v", bucket, err)
	}
	var entry nats.KeyValueEntry
	var last error
	if !testwait.Holds(waitBound(t, 90*time.Second), 100*time.Millisecond, func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		entry, last = kv.GetFromLeader(ctx, key)
		return last == nil
	}) {
		t.Fatalf("leader key %s/%s did not appear: %v\nprocessor:\n%s\ndispatch:\n%s", bucket, key, last, s.processor.LogTail(60), s.dispatchLog())
	}
	return entry
}
func (s *Stack) dispatchLog() string {
	if s.dispatch == nil {
		return "not started"
	}
	return s.dispatch.LogTail(60)
}

// SendGitHub posts exactly body with the configured App hook headers and HMAC.
func (s *Stack) SendGitHub(t testing.TB, deliveryID, event string, body []byte) int {
	t.Helper()
	signature := hmac.New(sha256.New, []byte(s.githubSecret))
	_, _ = signature.Write(body)
	return s.send(t, "/webhook/github", body, map[string]string{"X-Hub-Signature-256": "sha256=" + hex.EncodeToString(signature.Sum(nil)), "X-GitHub-Delivery": deliveryID, "X-GitHub-Event": event, "X-GitHub-Hook-ID": GitHubHookID, "X-GitHub-Hook-Installation-Target-Type": "integration", "X-GitHub-Hook-Installation-Target-ID": GitHubAppID})
}

// SendSlack signs the current timestamp and exactly body as Slack v0 specifies.
func (s *Stack) SendSlack(t testing.TB, body []byte) int {
	t.Helper()
	stamp := strconv.FormatInt(time.Now().Unix(), 10)
	signature := hmac.New(sha256.New, []byte(s.slackSecret))
	_, _ = io.WriteString(signature, "v0:"+stamp+":")
	_, _ = signature.Write(body)
	return s.send(t, "/webhook/slack", body, map[string]string{"X-Slack-Request-Timestamp": stamp, "X-Slack-Signature": "v0=" + hex.EncodeToString(signature.Sum(nil))})
}
func (s *Stack) send(t testing.TB, path string, body []byte, headers map[string]string) int {
	t.Helper()
	request, err := http.NewRequest(http.MethodPost, "http://"+s.receiver.Address+path, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	client := &http.Client{Transport: localHTTP.Transport, Timeout: 15 * time.Second}
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("send %s: %v\n%s", path, err, s.receiver.LogTail(50))
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, response.Body)
	return response.StatusCode
}

func (s *Stack) cleanup(t testing.TB) {
	t.Helper()
	// Stop services before the broker and NATS; keep the broker's shell alive
	// long enough to run its own exact-PID and database cleanup trap.
	for _, p := range []*Program{s.dispatch, s.processor, s.receiver} {
		if p != nil && p.current != nil {
			p.Stop(t)
		}
	}
	if s.broker != nil && s.broker.current != nil {
		s.stopBroker(t)
	}
	if s.provisioning != nil {
		s.provisioning.Close()
	}
	for i := len(s.servers) - 1; i >= 0; i-- {
		s.servers[i].Stop(t)
	}
	for _, in := range s.instances {
		select {
		case <-in.done:
		default:
			_ = in.cmd.Process.Signal(syscall.SIGCONT)
			_ = in.cmd.Process.Kill()
			<-in.done
		}
		stopChildren(t, in.children)
	}
	if s.brokerDatabase != "" {
		ctx, cancel := testdb.DropContext(t)
		defer cancel()
		conn, err := pgx.Connect(ctx, s.adminURL)
		if err != nil {
			t.Error("connect for broker database cleanup:", s.clean(err.Error()))
			return
		}
		defer conn.Close(ctx)
		if err := testdb.Drop(ctx, conn, s.brokerDatabase); err != nil {
			t.Error("drop broker database:", s.clean(err.Error()))
		}
		var exists bool
		if err := conn.QueryRow(ctx, "select exists(select 1 from pg_database where datname=$1)", s.brokerDatabase).Scan(&exists); err != nil || exists {
			t.Errorf("broker database cleanup not confirmed: exists=%t error=%v", exists, err)
		}
	}
}

func environment(base, extra map[string]string) []string {
	merged := cloneMap(base)
	for key, value := range extra {
		merged[key] = value
	}
	keys := make([]string, 0, len(merged))
	for key := range merged {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	result := make([]string, 0, len(keys))
	for _, key := range keys {
		result = append(result, key+"="+merged[key])
	}
	return result
}
func cloneMap(source map[string]string) map[string]string {
	result := make(map[string]string, len(source))
	for key, value := range source {
		result[key] = value
	}
	return result
}
func randomHex(t testing.TB, n int) string {
	t.Helper()
	data := make([]byte, n)
	if _, err := rand.Read(data); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(data)
}
func loopbackAddress(t testing.TB) string {
	t.Helper()
	host, ports, err := testport.LoopbackPorts(1)
	if err != nil {
		t.Fatal(err)
	}
	return net.JoinHostPort(host, strconv.Itoa(ports[0]))
}
func writeJSON(t testing.TB, path string, value any) {
	t.Helper()
	var data bytes.Buffer
	encoder := json.NewEncoder(&data)
	encoder.SetIndent("", "  ")
	// NATS reads its configuration syntax, not arbitrary JSON escapes:
	// Go's default \u003e spelling of a grant's ">" is not accepted.
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

// plainPostgresURL accepts libpq URLs and keyword DSNs, including socket-only
// runners, and removes pgxpool-only query keys before a child reads the URL.
func plainPostgresURL(t testing.TB, dsn string) string {
	t.Helper()
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		parsed, err := url.Parse(dsn)
		if err != nil {
			t.Fatal("Postgres URL does not parse")
		}
		pairs := []string{}
		for _, pair := range strings.Split(parsed.RawQuery, "&") {
			key, _, _ := strings.Cut(pair, "=")
			key, err = url.QueryUnescape(key)
			if err != nil {
				t.Fatal("Postgres URL query does not parse")
			}
			if pair != "" && !strings.HasPrefix(key, "pool_") {
				pairs = append(pairs, pair)
			}
		}
		parsed.RawQuery = strings.Join(pairs, "&")
		if parsed.Host == "" {
			parsed.Host = "localhost"
		}
		return parsed.String()
	}
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal("Postgres DSN does not parse")
	}
	query := url.Values{}
	for key, value := range config.RuntimeParams {
		if !strings.HasPrefix(key, "pool_") {
			query.Set(key, value)
		}
	}
	host := config.Host
	if strings.HasPrefix(host, "/") {
		query.Set("host", host)
		host = "localhost"
	} else {
		host = net.JoinHostPort(host, strconv.Itoa(int(config.Port)))
	}
	query.Set("port", strconv.Itoa(int(config.Port)))
	if config.TLSConfig == nil {
		query.Set("sslmode", "disable")
	}
	u := url.URL{Scheme: "postgres", Host: host, Path: "/" + config.Database, RawQuery: query.Encode(), User: url.UserPassword(config.User, config.Password)}
	return u.String()
}
