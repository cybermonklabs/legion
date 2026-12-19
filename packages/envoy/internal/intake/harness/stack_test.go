//go:build intake_harness && unix

package harness

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgservicefile"
	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/intake/stores"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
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

	// onInitialized gives an archive cleanup the partial stack, including secrets added later.
	// It runs synchronously after stack cleanup is installed, before the first child starts.
	onInitialized func(*Stack)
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
	// Build-time GOGC=20 stays in s.env for child Go builds and is not inherited
	// by the runtime NATS/service binaries.
	s.runtimeEnv = map[string]string{}
	for _, name := range []string{"PATH", "HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "TMPDIR", "LANG", "GOMAXPROCS"} {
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
	if o.onInitialized != nil {
		o.onInitialized(s)
	}
	buildEnv := append(os.Environ(), "GOWORK="+workspace, "GOMAXPROCS=2")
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
	provisioning, js := s.Provisioning(t)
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
	if err := bustest.Provision(provisioning, 3, testnats.MaxWait(t)); err != nil {
		t.Fatalf("provision the shared listener's copied buckets: %v", err)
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

// plainPostgresURL freezes pgx's connection settings before children replace
// HOME and drop PG* from their environment. Service settings override environment
// settings, and the source DSN overrides both. Resolved service/servicefile and
// pool_* query pairs are removed; every other raw pair stays byte for byte.
// New pairs encode spaces as %20, not '+'.
// Host and port lists stay in query settings, which pgx reads over the resolved
// single-server authority. The resolved database also occupies the path so a
// child can replace it with its private database.
func plainPostgresURL(t testing.TB, dsn string) string {
	t.Helper()
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal("Postgres DSN does not parse")
	}
	source := map[string]string{}
	var rawPairs []string
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		source, rawPairs = postgresURLSettings(t, dsn)
	} else {
		for _, setting := range keywordSettings(dsn) {
			key := setting.key
			if key == "dbname" {
				key = "database"
			}
			// pgx ignores an empty user in keyword syntax, but not in a URL query.
			if key != "user" || setting.value != "" {
				source[key] = setting.value
			}
		}
	}
	settings := postgresEnvironmentSettings()
	service, hasService := source["service"]
	if !hasService {
		service, hasService = settings["service"]
	}
	if hasService {
		servicePath, given := source["servicefile"]
		if !given {
			servicePath = settings["servicefile"]
		}
		file, err := pgservicefile.ReadServicefile(servicePath)
		if err != nil {
			t.Fatal("read Postgres service file")
		}
		entry, err := file.GetService(service)
		if err != nil {
			t.Fatal("read Postgres service settings")
		}
		for key, value := range entry.Settings {
			if key == "dbname" {
				key = "database"
			}
			settings[key] = value
		}
	}
	for key, value := range source {
		settings[key] = value
	}
	if _, given := settings["host"]; !given {
		settings["host"] = config.Host
	}
	if _, given := settings["port"]; !given {
		settings["port"] = strconv.Itoa(int(config.Port))
	}
	rawKeys := map[string]bool{}
	for _, pair := range rawPairs {
		key, _, _ := strings.Cut(pair, "=")
		rawKeys[postgresURLValue(t, key)] = true
	}
	var keys []string
	for key := range settings {
		switch key {
		case "user", "password", "database", "service", "servicefile":
			// Identity occupies userinfo/path. Service values are already resolved.
		default:
			if !rawKeys[key] && !strings.HasPrefix(key, "pool_") {
				keys = append(keys, key)
			}
		}
	}
	sort.Strings(keys)
	pairs := make([]string, 0, len(keys)+len(rawPairs))
	for _, key := range keys {
		pairs = append(pairs, postgresQueryPair(key, settings[key]))
	}
	// Keep raw pairs and their order. Only relative file paths need a later
	// absolute spelling of the same setting because children also change cwd.
	pairs = append(pairs, rawPairs...)
	for _, key := range []string{"passfile", "sslcert", "sslkey", "sslrootcert"} {
		value := settings[key]
		if value == "" || filepath.IsAbs(value) || key == "sslrootcert" && value == "system" {
			continue
		}
		absolute, err := filepath.Abs(value)
		if err != nil {
			t.Fatal("resolve Postgres connection file path")
		}
		pairs = append(pairs, postgresQueryPair(key, absolute))
	}
	host := net.JoinHostPort(config.Host, strconv.Itoa(int(config.Port)))
	if strings.HasPrefix(config.Host, "/") {
		host = "localhost"
	}
	u := url.URL{Scheme: "postgres", Host: host, Path: "/" + config.Database, RawQuery: strings.Join(pairs, "&"), User: url.UserPassword(config.User, config.Password)}
	return u.String()
}

// These are pgconn.parseEnvSettings' names in the pinned pgx version. No public
// pgx helper exposes this mapping or the TLS settings before they become a
// tls.Config; exporting only RuntimeParams would lose those connection options.
var postgresEnvironmentKeys = map[string]string{
	"PGHOST":               "host",
	"PGPORT":               "port",
	"PGDATABASE":           "database",
	"PGUSER":               "user",
	"PGPASS" + "WORD":      "pass" + "word",
	"PGPASSFILE":           "passfile",
	"PGAPPNAME":            "application_name",
	"PGCONNECT_TIMEOUT":    "connect_timeout",
	"PGSSLMODE":            "sslmode",
	"PGSSLKEY":             "sslkey",
	"PGSSLCERT":            "sslcert",
	"PGSSLCERTMODE":        "sslcertmode",
	"PGSSLSNI":             "sslsni",
	"PGSSLROOTCERT":        "sslrootcert",
	"PGSSLPASS" + "WORD":   "sslpass" + "word",
	"PGSSLNEGOTIATION":     "sslnegotiation",
	"PGTARGETSESSIONATTRS": "target_session_attrs",
	"PGSERVICE":            "service",
	"PGSERVICEFILE":        "servicefile",
	"PGTZ":                 "timezone",
	"PGOPTIONS":            "options",
	"PGMINPROTOCOLVERSION": "min_protocol_version",
	"PGMAXPROTOCOLVERSION": "max_protocol_version",
	"PGCHANNELBINDING":     "channel_binding",
	"PGREQUIREAUTH":        "require_auth",
}

func postgresEnvironmentSettings() map[string]string {
	settings := map[string]string{}
	// pgx derives these defaults from the parent's HOME, not the child's.
	if home, err := os.UserHomeDir(); err == nil {
		settings["passfile"] = filepath.Join(home, ".pgpass")
		settings["servicefile"] = filepath.Join(home, ".pg_service.conf")
		cert := filepath.Join(home, ".postgresql", "postgresql.crt")
		key := filepath.Join(home, ".postgresql", "postgresql.key")
		if _, err := os.Stat(cert); err == nil {
			if _, err := os.Stat(key); err == nil {
				settings["sslcert"], settings["sslkey"] = cert, key
			}
		}
		root := filepath.Join(home, ".postgresql", "root.crt")
		if _, err := os.Stat(root); err == nil {
			settings["sslrootcert"] = root
		}
	}
	for name, key := range postgresEnvironmentKeys {
		value, present := os.LookupEnv(name)
		if value != "" || present && key == "sslcertmode" {
			settings[key] = value
		}
	}
	return settings
}

// postgresURLSettings reads a URI already accepted by pgx. net/url cannot read
// all pgx authorities (socket paths and host lists with distinct ports), so split
// those components as pgconn.parseURLSettings does, then use PathUnescape rather
// than QueryUnescape: pgx treats '+' literally throughout a URI.
func postgresURLSettings(t testing.TB, dsn string) (map[string]string, []string) {
	t.Helper()
	_, rest, _ := strings.Cut(dsn, "://")
	settings := map[string]string{}
	if i := strings.IndexAny(rest, "@/"); i >= 0 && rest[i] == '@' {
		user, password, hasPassword := strings.Cut(rest[:i], ":")
		if user != "" {
			settings["user"] = postgresURLValue(t, user)
		}
		if hasPassword && password != "" {
			settings["password"] = postgresURLValue(t, password)
		}
		rest = rest[i+1:]
	}
	var hosts, ports []string
	for {
		var host, port string
		if after, bracketed := strings.CutPrefix(rest, "["); bracketed {
			host, rest, _ = strings.Cut(after, "]")
		} else {
			end := strings.IndexAny(rest, ":/?,")
			if end < 0 {
				end = len(rest)
			}
			host, rest = rest[:end], rest[end:]
		}
		if after, hasPort := strings.CutPrefix(rest, ":"); hasPort {
			end := strings.IndexAny(after, "/?,")
			if end < 0 {
				end = len(after)
			}
			port, rest = after[:end], after[end:]
		}
		hosts, ports = append(hosts, host), append(ports, port)
		after, more := strings.CutPrefix(rest, ",")
		if !more {
			break
		}
		rest = after
	}
	if host := strings.Join(hosts, ","); host != "" {
		settings["host"] = postgresURLValue(t, host)
	}
	if port := strings.Join(ports, ","); port != "" {
		settings["port"] = postgresURLValue(t, port)
	}
	if after, hasPath := strings.CutPrefix(rest, "/"); hasPath {
		database, query, hasQuery := strings.Cut(after, "?")
		if database != "" {
			settings["database"] = postgresURLValue(t, database)
		}
		rest = ""
		if hasQuery {
			rest = "?" + query
		}
	}
	var pairs []string
	sslWasLast := false
	if query, hasQuery := strings.CutPrefix(rest, "?"); hasQuery {
		for _, pair := range strings.Split(query, "&") {
			if pair == "" {
				continue
			}
			key, value, _ := strings.Cut(pair, "=")
			key, value = postgresURLValue(t, key), postgresURLValue(t, value)
			if key == "dbname" {
				key = "database"
			}
			settings[key] = value
			if key == "ssl" || key == "sslmode" {
				sslWasLast = key == "ssl"
			}
			if key != "service" && key != "servicefile" && !strings.HasPrefix(key, "pool_") {
				pairs = append(pairs, pair)
			}
		}
	}
	if settings["ssl"] == "true" {
		delete(settings, "ssl")
		if sslWasLast {
			settings["sslmode"] = "require"
		}
	}
	return settings, pairs
}

func postgresURLValue(t testing.TB, value string) string {
	t.Helper()
	decoded, err := url.PathUnescape(strings.Trim(value, " "))
	if err != nil {
		t.Fatal("Postgres URL component does not parse")
	}
	return decoded
}

// keywordSetting is one key and value of a keyword DSN, the value unquoted and
// unescaped as pgx reads it.
type keywordSetting struct{ key, value string }

// keywordSettings is each setting of dsn, a keyword DSN pgx.ParseConfig accepted,
// in order, split by the libpq rules pgx reads it by: space between settings and
// around '=', a value either single-quoted or ending at a space, and a
// backslash taking the byte after it literally.
func keywordSettings(dsn string) []keywordSetting {
	const space = " \t\n\r\v\f"
	var settings []keywordSetting
	rest := strings.TrimLeft(dsn, space)
	for rest != "" {
		key, after, found := strings.Cut(rest, "=")
		if !found {
			break
		}
		rest = strings.TrimLeft(after, space)
		quoted := strings.HasPrefix(rest, "'")
		if quoted {
			rest = rest[1:]
		}
		var unescaped strings.Builder
		i := 0
		for ; i < len(rest); i++ {
			c := rest[i]
			if quoted && c == '\'' || !quoted && strings.IndexByte(space, c) >= 0 {
				break
			}
			if c == '\\' {
				i++
				if i == len(rest) {
					break
				}
				c = rest[i]
			}
			unescaped.WriteByte(c)
		}
		if quoted && i < len(rest) {
			i++
		}
		settings = append(settings, keywordSetting{key: strings.TrimRight(key, space), value: unescaped.String()})
		rest = strings.TrimLeft(rest[i:], space)
	}
	return settings
}

// postgresQueryPair is key=value for a Postgres URL's query, each side escaped so
// that pgx and libpq decode it to the same bytes: url.QueryEscape writes a space
// as '+', which they read as a plus, so it becomes %20.
func postgresQueryPair(key, value string) string {
	escape := func(s string) string { return strings.ReplaceAll(url.QueryEscape(s), "+", "%20") }
	return escape(key) + "=" + escape(value)
}

// A keyword DSN's plain URL connects as the DSN does: pgx reads from it the
// DSN's server, login and database, each other setting's exact value (a space
// in options stays a space, a '+' stays a plus), its TLS mode and no
// pgxpool-only key, and the database stands in the path alone, where
// testdb.DatabaseURL and the dev broker's script replace it. A socket server
// rides in the query beside the URL's placeholder host.
// Control: build the query with url.Values.Encode from pgx's RuntimeParams
// alone, and options reads "-c+statement_timeout=5000", sslmode=require falls
// back to plaintext, and connect_timeout and target_session_attrs are lost.
func TestAKeywordDSNsPlainURLKeepsEachOfItsSettings(t *testing.T) {
	// Not parallel: t.Setenv isolates pgx's environment and HOME defaults.
	isolatePostgresEnvironment(t)
	const settings = `port=6543 user=harness password='p w+\'d' dbname=harness_admin connect_timeout=7 target_session_attrs=read-write application_name=a+b options='-c statement_timeout=5000' pool_max_conns=3`
	// tls is one TLS attempt with no plaintext fallback, as sslmode=require
	// gives; pgx makes none to a socket.
	for _, tc := range []struct {
		name, dsn, host, urlHost string
		tls                      bool
	}{
		{"tcp", "host=db.internal.example sslmode=require " + settings, "db.internal.example", "db.internal.example:6543", true},
		{"socket", "host=/var/run/postgresql " + settings, "/var/run/postgresql", "localhost", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plain := plainPostgresURL(t, tc.dsn)
			parsed, err := url.Parse(plain)
			if err != nil {
				t.Fatal("the plain URL does not parse")
			}
			if parsed.Host != tc.urlHost || parsed.Path != "/harness_admin" {
				t.Errorf("the plain URL names server %q and path %q, want %q and /harness_admin", parsed.Host, parsed.Path, tc.urlHost)
			}
			query := parsed.Query()
			for _, key := range []string{"dbname", "database", "password", "pool_max_conns"} {
				if query.Has(key) {
					t.Errorf("the plain URL's query names %s", key)
				}
			}
			config, err := pgx.ParseConfig(plain)
			if err != nil {
				t.Fatal("pgx does not parse the plain URL")
			}
			if config.Host != tc.host || config.Port != 6543 || config.User != "harness" || config.Password != `p w+'d` || config.Database != "harness_admin" {
				t.Errorf("pgx reads server %s:%d, user %q, database %q and the DSN's password %t; want %s:6543, harness, harness_admin and true",
					config.Host, config.Port, config.User, config.Database, config.Password == `p w+'d`, tc.host)
			}
			if got := config.RuntimeParams["options"]; got != "-c statement_timeout=5000" {
				t.Errorf("options = %q, want %q", got, "-c statement_timeout=5000")
			}
			if got := config.RuntimeParams["application_name"]; got != "a+b" {
				t.Errorf("application_name = %q, want %q", got, "a+b")
			}
			if _, pooled := config.RuntimeParams["pool_max_conns"]; pooled {
				t.Error("pgx sends the pgxpool-only pool_max_conns as a runtime parameter")
			}
			if config.ConnectTimeout != 7*time.Second {
				t.Errorf("connect timeout = %s, want 7s", config.ConnectTimeout)
			}
			if config.ValidateConnect == nil {
				t.Error("target_session_attrs=read-write was lost: pgx checks no session attribute")
			}
			if tls := config.TLSConfig != nil && len(config.Fallbacks) == 0; tls != tc.tls {
				t.Errorf("one TLS attempt and no plaintext fallback = %t, want %t", tls, tc.tls)
			}
		})
	}
}

// Environment settings must survive the child's clean environment, but never
// override explicit DSN values. Compare the pinned driver's parsed behavior
// before and after clearing PG* and replacing HOME, not just the URL's text.
func TestPlainPostgresURLPreservesEnvironmentAndPrecedence(t *testing.T) {
	// Not parallel: each subtest uses t.Setenv to model parent and child settings.
	for _, tc := range []struct {
		name, dsn string
	}{
		{"keyword environment", ""},
		{"URL environment", "postgres:///"},
		{"keyword overrides", "host=source.internal.example port=7301 user=source password=source_password dbname=source_db sslmode=require sslrootcert='' options='-c work_mem=7MB' connect_timeout=7 target_session_attrs=read-write"},
		{"URL overrides", (&url.URL{Scheme: "postgres", User: url.UserPassword("source", "source_password"), Host: "source.internal.example:7301", Path: "/source_db", RawQuery: "sslmode=require&sslrootcert=&options=-c%20work_mem%3D7MB&connect_timeout=7&target_session_attrs=read-write"}).String()},
		{"URL TLS alias overrides", "postgres://source@source.internal.example:7301/source_db?sslrootcert=&ssl=true"},
		{"URL explicit TLS mode wins", "postgres://source@source.internal.example:7301/source_db?ssl=true&sslmode=disable&sslrootcert="},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolatePostgresEnvironment(t)
			for name, value := range map[string]string{
				"PGHOST":               "env.internal.example,backup.internal.example",
				"PGPORT":               "6101,6102",
				"PGUSER":               "environment_user",
				"PGPASSWORD":           "environment + password",
				"PGDATABASE":           "environment_database",
				"PGAPPNAME":            "environment + application",
				"PGOPTIONS":            "-c statement_timeout=1234",
				"PGTZ":                 "Etc/UTC",
				"PGCONNECT_TIMEOUT":    "9",
				"PGSSLMODE":            "verify-full",
				"PGSSLROOTCERT":        "system",
				"PGSSLSNI":             "0",
				"PGSSLCERTMODE":        "disable",
				"PGSSLNEGOTIATION":     "direct",
				"PGSSLPASSWORD":        "unused + key password",
				"PGTARGETSESSIONATTRS": "standby",
				"PGCHANNELBINDING":     "require",
				"PGREQUIREAUTH":        "scram-sha-256",
				"PGMINPROTOCOLVERSION": "3.0",
				"PGMAXPROTOCOLVERSION": "latest",
			} {
				t.Setenv(name, value)
			}
			assertPostgresURLSurvivesCleanEnvironment(t, tc.dsn)
		})
	}
}

func TestPlainPostgresURLPreservesHostAndPortLists(t *testing.T) {
	// Not parallel: t.Setenv isolates defaults and supplies conflicting PGPORT.
	for _, tc := range []struct {
		name, dsn string
	}{
		{"keyword lists", "host=first.internal.example,second.internal.example,::1 port=7101,,7103 user=harness dbname=admin sslmode=prefer"},
		{"keyword single port", "host=first.internal.example,second.internal.example port=7101 user=harness dbname=admin sslmode=allow"},
		{"URL authority lists", "postgres://harness@first.internal.example:7101,second.internal.example:,[::1]:7103/admin?sslmode=prefer"},
		{"URL query lists", "postgres://harness@placeholder.internal.example/admin?host=first.internal.example%2Csecond.internal.example%2C%3A%3A1&port=7101%2C%2C7103&sslmode=prefer"},
		{"URL implicit default ports", "postgres://harness@first.internal.example,second.internal.example,[::1]/admin?sslmode=disable"},
		{"URL socket authority", "postgres://harness@%2Fvar%2Frun%2Fpostgresql:5433/admin?sslmode=disable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolatePostgresEnvironment(t)
			t.Setenv("PGPORT", "6101,6102")
			assertPostgresURLSurvivesCleanEnvironment(t, tc.dsn)
		})
	}
}

func TestPlainPostgresURLKeepsRawQueryPairs(t *testing.T) {
	// Not parallel: t.Setenv isolates pgx's environment and HOME defaults.
	isolatePostgresEnvironment(t)
	const kept = "application_name=first+literal&application_name=last%2Bvalue&options=-c%20work_mem%3d7MB&sslmode=disable&port=5433&port=5434"
	const dsn = "postgres://harness@db.internal.example/admin?" + kept + "&pool_max_conns=3"
	plain := plainPostgresURL(t, dsn)
	if !strings.HasSuffix(plain, "&"+kept) {
		t.Error("non-pool query pairs changed their bytes or order")
	}
	assertPostgresURLSurvivesCleanEnvironment(t, dsn)
}

func TestPlainPostgresURLPreservesServicePrecedence(t *testing.T) {
	// Not parallel: t.Setenv selects a service and then models a clean child.
	for _, tc := range []struct {
		name, dsn string
	}{
		{"keyword environment service", ""},
		{"URL environment service", "postgres:///"},
		{"keyword explicit service", "service=other options='-c work_mem=9MB'"},
		{"URL explicit service", "postgres:///?service=other&options=-c%20work_mem%3D9MB"},
		{"keyword relative service", "service=other servicefile=pg_service.conf options='-c work_mem=9MB'"},
		{"URL relative service", "postgres:///?service=other&servicefile=pg_service.conf&options=-c%20work_mem%3D9MB"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolatePostgresEnvironment(t)
			path := filepath.Join(t.TempDir(), "pg_service.conf")
			const services = "[reader]\nhost=service.internal.example,backup.internal.example\nport=7201,7202\nuser=service_user\ndbname=service_db\nsslmode=require\nsslrootcert=\nconnect_timeout=8\ntarget_session_attrs=read-write\noptions=-c work_mem=7MB\n" +
				"[other]\nhost=other.internal.example\nport=7203\nuser=other_user\ndbname=other_db\nsslmode=verify-full\nsslrootcert=\nconnect_timeout=6\ntarget_session_attrs=primary\noptions=-c work_mem=8MB\n"
			if err := os.WriteFile(path, []byte(services), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PGSERVICEFILE", path)
			t.Setenv("PGSERVICE", "reader")
			t.Setenv("PGHOST", "environment.internal.example")
			t.Setenv("PGSSLMODE", "verify-full")
			t.Setenv("PGSSLROOTCERT", "system")
			t.Setenv("PGOPTIONS", "-c work_mem=1MB")
			t.Chdir(filepath.Dir(path))
			plain, err := url.Parse(plainPostgresURL(t, tc.dsn))
			if err != nil {
				t.Fatal("the resolved service URL does not parse")
			}
			if plain.Query().Has("service") || plain.Query().Has("servicefile") {
				t.Error("the child URL still depends on a service-file lookup")
			}
			assertPostgresURLSurvivesCleanEnvironment(t, tc.dsn)
		})
	}
}

func TestPlainPostgresURLPreservesPasswordFiles(t *testing.T) {
	// Not parallel: t.Setenv selects a password file before clearing the child environment.
	for _, tc := range []struct {
		name, dsn string
	}{
		{"keyword", "host=db.internal.example port=5433 user=harness dbname=admin password='' sslmode=disable"},
		{"URL", "postgres://harness@db.internal.example:5433/admin?password=&sslmode=disable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolatePostgresEnvironment(t)
			path := filepath.Join(t.TempDir(), "pgpass")
			if err := os.WriteFile(path, []byte("db.internal.example:5433:admin:harness:file + password\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PGPASSFILE", path)
			config, err := pgx.ParseConfig(tc.dsn)
			if err != nil {
				t.Fatal("pgx does not parse the password-file DSN")
			}
			if config.Password != "file + password" {
				t.Fatal("the source DSN did not read its password file")
			}
			assertPostgresURLSurvivesCleanEnvironment(t, tc.dsn)
		})
	}
}

func isolatePostgresEnvironment(t *testing.T) {
	t.Helper()
	for name := range postgresEnvironmentKeys {
		t.Setenv(name, "")
	}
	// pgx rejects a present-but-empty PGSSLCERTMODE.
	t.Setenv("PGSSLCERTMODE", "allow")
	t.Setenv("HOME", t.TempDir())
}

func assertPostgresURLSurvivesCleanEnvironment(t *testing.T, dsn string) {
	t.Helper()
	want, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal("pgx does not parse the source DSN")
	}
	plain := plainPostgresURL(t, dsn)
	isolatePostgresEnvironment(t)
	t.Chdir(t.TempDir())
	got, err := pgx.ParseConfig(plain)
	if err != nil {
		t.Fatal("pgx does not parse the plain URL in the child's environment")
	}
	if want.Host != got.Host || want.Port != got.Port || want.User != got.User || want.Password != got.Password || want.Database != got.Database {
		t.Error("server, port, user, password or database changed")
	}
	params := cloneMap(want.RuntimeParams)
	for key := range params {
		if strings.HasPrefix(key, "pool_") {
			delete(params, key)
		}
	}
	if !reflect.DeepEqual(params, got.RuntimeParams) {
		t.Errorf("runtime parameters changed: want %v, got %v", params, got.RuntimeParams)
	}
	if want.ConnectTimeout != got.ConnectTimeout ||
		want.SSLNegotiation != got.SSLNegotiation ||
		want.SSLCertMode != got.SSLCertMode ||
		want.ChannelBinding != got.ChannelBinding ||
		want.RequireAuth != got.RequireAuth ||
		want.MinProtocolVersion != got.MinProtocolVersion ||
		want.MaxProtocolVersion != got.MaxProtocolVersion ||
		reflect.ValueOf(want.ValidateConnect).Pointer() != reflect.ValueOf(got.ValidateConnect).Pointer() {
		t.Error("connection timeout, TLS negotiation, authentication, protocol or session-attribute requirements changed")
	}
	checkTLS := func(want, got *tls.Config) {
		t.Helper()
		if want == nil || got == nil {
			if want != got {
				t.Error("TLS became plaintext or plaintext became TLS")
			}
			return
		}
		sameRoots := want.RootCAs == nil && got.RootCAs == nil ||
			want.RootCAs != nil && got.RootCAs != nil && want.RootCAs.Equal(got.RootCAs)
		if want.ServerName != got.ServerName || want.InsecureSkipVerify != got.InsecureSkipVerify ||
			!reflect.DeepEqual(want.NextProtos, got.NextProtos) || !sameRoots ||
			(want.VerifyPeerCertificate == nil) != (got.VerifyPeerCertificate == nil) {
			t.Error("TLS server identity, verification, root certificates or protocol changed")
		}
	}
	checkTLS(want.TLSConfig, got.TLSConfig)
	if len(want.Fallbacks) != len(got.Fallbacks) {
		t.Fatalf("connection fallback count changed: want %d, got %d", len(want.Fallbacks), len(got.Fallbacks))
	}
	for i, fallback := range want.Fallbacks {
		actual := got.Fallbacks[i]
		if fallback.Host != actual.Host || fallback.Port != actual.Port {
			t.Errorf("fallback %d changed from %s:%d to %s:%d", i, fallback.Host, fallback.Port, actual.Host, actual.Port)
		}
		checkTLS(fallback.TLSConfig, actual.TLSConfig)
	}
}

func TestPlainPostgresURLPreservesTLSFilesAcrossChildDirectories(t *testing.T) {
	// Not parallel: t.Setenv and t.Chdir model the parent and sanitized child.
	for _, tc := range []struct {
		name, dsn string
	}{
		{"keyword environment files", "host=db.internal.example port=5433 user=harness dbname=admin"},
		{"URL environment files", "postgres://harness@db.internal.example:5433/admin"},
		{"URL explicit relative files", "postgres://harness@db.internal.example:5433/admin?sslcert=client.crt&sslkey=client.key&sslrootcert=root.crt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolatePostgresEnvironment(t)
			dir := t.TempDir()
			t.Chdir(dir)
			key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
			if err != nil {
				t.Fatal(err)
			}
			cert := &x509.Certificate{
				SerialNumber:          big.NewInt(1),
				NotBefore:             time.Now().Add(-time.Hour),
				NotAfter:              time.Now().Add(time.Hour),
				IsCA:                  true,
				BasicConstraintsValid: true,
				KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
			}
			der, err := x509.CreateCertificate(rand.Reader, cert, cert, &key.PublicKey, key)
			if err != nil {
				t.Fatal(err)
			}
			keyDER, err := x509.MarshalECPrivateKey(key)
			if err != nil {
				t.Fatal(err)
			}
			certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
			for name, data := range map[string][]byte{
				"client.crt": certPEM,
				"root.crt":   certPEM,
				"client.key": pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}),
			} {
				if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("PGSSLMODE", "verify-full")
			t.Setenv("PGSSLCERTMODE", "require")
			t.Setenv("PGSSLCERT", "client.crt")
			t.Setenv("PGSSLKEY", "client.key")
			t.Setenv("PGSSLROOTCERT", "root.crt")
			plain, err := url.Parse(plainPostgresURL(t, tc.dsn))
			if err != nil {
				t.Fatal("the TLS URL does not parse")
			}
			query := plain.Query()
			for name, file := range map[string]string{"sslcert": "client.crt", "sslkey": "client.key", "sslrootcert": "root.crt"} {
				values := query[name]
				if len(values) == 0 || values[len(values)-1] != filepath.Join(dir, file) {
					t.Errorf("%s did not retain the parent's absolute file path", name)
				}
			}
			assertPostgresURLSurvivesCleanEnvironment(t, tc.dsn)
		})
	}
}
