//go:build intake_harness && unix

package harness

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	// GitHubAppID and GitHubHookID identify the stack's constructed App and
	// webhook. Replay clients use these headers with the receiver's secret.
	GitHubAppID  = "900000001"
	GitHubHookID = "500000001"
	appSlug      = "example-intake-alpha"
	appProfile   = "HARNESS_ALPHA_DELIVERIES"
	readProfile  = "HARNESS_ALPHA_READ"
)

func (s *Stack) startBroker(t testing.TB, configure func(testing.TB, string)) {
	t.Helper()
	s.fixtureRoutes(t)
	if configure != nil {
		configure(t, s.FixtureDir)
	}
	var provenance struct {
		Repository string `json:"repository"`
	}
	readJSON(t, filepath.Join(s.FixtureDir, "PROVENANCE.json"), &provenance)
	owner, repo, ok := strings.Cut(provenance.Repository, "/")
	if !ok || owner == "" || repo == "" || strings.Contains(repo, "/") {
		t.Fatal("fixture provenance must name one owner/repository")
	}
	s.fixtureRepository = provenance.Repository
	// The shell has no signal trap while it waits for its broker. Its owned
	// broker PID is terminated first so wait completes and the EXIT trap runs.
	s.broker = s.program("broker-stack", "bash", map[string]string{"DEV_BROKER_POSTGRES_URL": s.adminURL, "DEV_BROKER_INTAKE": "1", "DEV_BROKER_PROXIED_GITHUB_IP": testport.LoopbackIP().String(), "DEV_BROKER_GITHUB_APP_ID": GitHubAppID, "DEV_BROKER_GITHUB_APP_SLUG": appSlug, "DEV_BROKER_INTAKE_GITHUB_OWNER": owner, "DEV_BROKER_INTAKE_READ_PROFILE": readProfile, "DEV_BROKER_INTAKE_APP_PROFILE": appProfile, "DEV_BROKER_GITHUB_FIXTURES_DIR": s.FixtureDir})
	s.broker.Args = []string{"scripts/dev-broker.sh"}
	s.broker.buildEnvironment = true
	s.broker.launch(t)
	s.broker.await(t, 20*time.Minute, "complete dev-broker banner", func() bool {
		return strings.Contains(s.broker.LogTail(600), "  Drive it with agent-secrets and agent-secrets-helper in another shell;")
	})
	data, err := os.ReadFile(s.broker.LogPath)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	if strings.Count(text, "dev-broker: ready.") != 1 {
		t.Fatal("broker wrote no single ready banner")
	}
	created := regexp.MustCompile(`dev-broker: created isolated database ([a-zA-Z0-9_]+)`).FindStringSubmatch(text)
	if len(created) != 2 {
		t.Fatal("broker did not identify the database it created")
	}
	s.brokerDatabase = created[1]
	s.BrokerExports = map[string]string{}
	for _, line := range strings.Split(text, "\n") {
		if !strings.HasPrefix(line, "  export ") {
			continue
		}
		key, value, ok := strings.Cut(strings.TrimPrefix(line, "  export "), "=")
		if !ok {
			continue
		}
		// Relevant banner values are URLs or paths below a mktemp directory.
		// Reject shell quoting rather than interpreting arbitrary banner code.
		if strings.ContainsAny(value, "\\\"'`$") {
			continue
		}
		s.BrokerExports[key] = value
	}
	for _, key := range []string{"DEV_BROKER_DIR", "AGENT_SECRETS_URL", "AGENT_SECRETS_ACCOUNT_TOKEN_FILE", "DEV_BROKER_INTAKE_POD_TOKEN_FILE", "DEV_BROKER_INTAKE_EXCHANGE_TOKEN_FILE", "DEV_BROKER_GITHUB_CALLS_URL"} {
		if s.BrokerExports[key] == "" {
			t.Fatalf("broker banner lacks %s", key)
		}
	}
	s.BrokerDir = s.BrokerExports["DEV_BROKER_DIR"]
	rel, err := filepath.Rel(filepath.Join(s.Dir, "tmp"), s.BrokerDir)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		t.Fatal("broker work directory escaped the stack root")
	}
	s.checkBrokerIdentity(t)
	for _, name := range []string{"broker", "dev-oidc-issuer", "dev-airlock-stands", "agent-secrets", "agent-secrets-helper", "agent-secrets-devrelay"} {
		s.Binaries[name] = filepath.Join(s.BrokerDir, "bin", name)
	}
}

func (s *Stack) checkBrokerIdentity(t testing.TB) {
	t.Helper()
	type claims struct {
		Subject    string          `json:"sub"`
		Audience   json.RawMessage `json:"aud"`
		Kubernetes struct {
			Pod struct {
				UID string `json:"uid"`
			} `json:"pod"`
		} `json:"kubernetes.io"`
	}
	decode := func(key string) ([]byte, claims) {
		path := s.BrokerExports[key]
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		parts := strings.Split(strings.TrimSpace(string(data)), ".")
		if len(parts) != 3 {
			t.Fatal("broker token is not a JWT")
		}
		payload, err := base64.RawURLEncoding.DecodeString(parts[1])
		if err != nil {
			t.Fatal("broker token payload does not decode")
		}
		var c claims
		if json.Unmarshal(payload, &c) != nil {
			t.Fatal("broker token claims do not decode")
		}
		s.secrets = append(s.secrets, strings.TrimSpace(string(data)))
		return data, c
	}
	pod, p := decode("DEV_BROKER_INTAKE_POD_TOKEN_FILE")
	machine, m := decode("DEV_BROKER_INTAKE_EXCHANGE_TOKEN_FILE")
	if bytes.Equal(pod, machine) || s.BrokerExports["DEV_BROKER_INTAKE_POD_TOKEN_FILE"] == s.BrokerExports["DEV_BROKER_INTAKE_EXCHANGE_TOKEN_FILE"] || p.Subject != "system:serviceaccount:envoy:envoy-intake-processor" || p.Subject != m.Subject || p.Kubernetes.Pod.UID == "" || p.Kubernetes.Pod.UID != m.Kubernetes.Pod.UID || bytes.Equal(p.Audience, m.Audience) {
		t.Fatal("broker tokens do not identify the same intake pod at two audiences")
	}
	var profiles struct {
		Kinds []struct {
			Hosts []string `json:"hosts"`
		} `json:"kinds"`
		Profiles []struct {
			Name   string `json:"name"`
			Source string `json:"source"`
			GitHub struct {
				Operations string `json:"operations"`
			} `json:"github"`
		} `json:"profiles"`
	}
	readJSON(t, filepath.Join(s.BrokerDir, "profiles.json"), &profiles)
	host, read, app := false, false, false
	for _, kind := range profiles.Kinds {
		for _, name := range kind.Hosts {
			host = host || name == "api.github.com"
		}
	}
	for _, profile := range profiles.Profiles {
		if strings.Contains(profile.Name, "legion-envoy") {
			t.Fatal("broker configured an unexpected App profile")
		}
		if profile.Name == readProfile {
			read = profile.Source == "INTAKE_GITHUB_APP"
		}
		if profile.Name == appProfile {
			app = profile.Source == "INTAKE_GITHUB_APP" && profile.GitHub.Operations == "webhook-deliveries"
		}
	}
	if !host || !read || !app {
		t.Fatal("broker lacks the proxied GitHub host or both single-App profile sources and delivery operation")
	}
	var memory struct {
		Secrets []struct {
			Tags  map[string]string `json:"tags"`
			Value string            `json:"value"`
		} `json:"secrets"`
	}
	readJSON(t, filepath.Join(s.BrokerDir, "memory-secrets.json"), &memory)
	found := false
	for _, secret := range memory.Secrets {
		if secret.Tags["type"] != "github-app" {
			continue
		}
		var value struct {
			AppID string `json:"app_id"`
		}
		if json.Unmarshal([]byte(secret.Value), &value) != nil || value.AppID != GitHubAppID {
			t.Fatal("broker secrets do not all identify the configured App")
		}
		found = true
	}
	if !found {
		t.Fatal("broker holds no App identity")
	}
}

func (s *Stack) stopBroker(t testing.TB) {
	t.Helper()
	s.broker.rememberChildren(t)
	if s.broker.running() {
		for pid, identity := range s.broker.current.children {
			row, ok := readProcess(pid)
			if !ok || row.started != identity {
				continue
			}
			if filepath.Base(row.command) == "broker" {
				_ = syscall.Kill(pid, syscall.SIGCONT)
				_ = syscall.Kill(pid, syscall.SIGTERM)
			}
		}
		if !awaitExit(s.broker.current, waitBound(t, 40*time.Second)) {
			s.broker.Stop(t)
		}
	}
	stopChildren(t, s.broker.current.children)
	// A failed startup may have created the database before its banner.
	if s.brokerDatabase == "" {
		data, _ := os.ReadFile(s.broker.LogPath)
		match := regexp.MustCompile(`created isolated database ([a-zA-Z0-9_]+)`).FindSubmatch(data)
		if len(match) == 2 {
			s.brokerDatabase = string(match[1])
		}
	}
}

func (s *Stack) startDispatch(t testing.TB, database string, held *cmdtest.HeldPort) {
	t.Helper()
	home := filepath.Join(s.Dir, "dispatch-home")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	token := randomHex(t, 24)
	s.secrets = append(s.secrets, token)
	address := held.Addr
	s.dispatch = s.program("dispatch", s.Binaries["envoy-dispatch"], map[string]string{"HOME": home, "XDG_CONFIG_HOME": home, "XDG_DATA_HOME": home, "DATABASE_URL": database, "DISPATCH_AGENT_TOKEN": token, "DISPATCH_IDENTITY": "header:X-Dispatch-User", "DISPATCH_IDENTITY_HEADER_TRUSTED": "1", "DISPATCH_SERVER_URL": "http://" + address, "DISPATCH_WEB_DIST": home, "DISPATCH_CI_LOOPS": "intake", "ENVOY_MACHINE_ID": s.MachineID, "NATS_URLS": s.urls, "NATS_NKEY_SEED_FILE": s.SeedFiles["dispatch"], "ENVOY_NATS_REPLICAS": "3", "DISPATCH_AGENT_SECRETS_URL": s.BrokerExports["AGENT_SECRETS_URL"], "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": s.BrokerExports["AGENT_SECRETS_ACCOUNT_TOKEN_FILE"]})
	for name, value := range s.dispatchEnv {
		s.dispatch.Env[name] = value
	}
	// Dispatch supports an inherited listening socket, unlike the intake
	// programs. Keep this socket held from selection through child startup.
	s.dispatch.Address, s.dispatch.MetricsAddress = address, address
	s.dispatch.port = held
	s.dispatch.readyPath, s.dispatch.healthyBody, s.dispatch.readyTimeout = "/healthz", false, 5*time.Minute
	s.dispatch.prepare = func(t testing.TB, p *Program) {
		if p.generation > 0 {
			p.port = cmdtest.HoldPort(t)
		}
		p.Address, p.MetricsAddress = p.port.Addr, p.port.Addr
		p.Env["DISPATCH_SERVER_URL"] = "http://" + p.Address
	}
	s.dispatch.Start(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	conn, err := pgx.Connect(ctx, database)
	if err != nil {
		t.Fatal("connect Dispatch's private database:", s.clean(err.Error()))
	}
	defer conn.Close(ctx)
	var mode bool
	if err := conn.QueryRow(ctx, "select exists(select 1 from server_process_ci_loops where ci_loops='intake')").Scan(&mode); err != nil || !mode {
		t.Fatalf("Dispatch did not register intake CI mode: %v\n%s", err, s.dispatch.LogTail(80))
	}
	query := `SELECT count(*) FROM (VALUES ('ci-reconcile'),('ci-verify'),('webhook-redelivery')) AS x(name) WHERE EXISTS(SELECT 1 FROM pg_locks l WHERE l.locktype='advisory' AND l.granted AND l.database=(SELECT oid FROM pg_database WHERE datname=current_database()) AND l.objsubid=2 AND l.classid=1280266064::oid AND l.objid=hashtext(x.name)::oid)`
	var locks int
	if !testwait.Holds(waitBound(t, 90*time.Second), 100*time.Millisecond, func() bool {
		if !s.dispatch.running() {
			return false
		}
		return conn.QueryRow(ctx, query).Scan(&locks) == nil && locks == 3
	}) {
		t.Fatalf("Dispatch held %d of its three CI advisory locks\n%s", locks, s.dispatch.LogTail(80))
	}
	for _, seed := range []struct {
		method, path, body string
		status             int
	}{{"POST", "/api/v1/projects", `{"key":"HARNESS","name":"Intake harness"}`, 201}, {"PUT", "/api/v1/projects/HARNESS/default-repository", `{"repo":"` + s.fixtureRepository + `"}`, 200}} {
		request, err := http.NewRequest(seed.method, "http://"+address+seed.path, strings.NewReader(seed.body))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-Dispatch-User", "harness@example.invalid")
		response, err := localHTTP.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
		if response.StatusCode != seed.status {
			t.Fatalf("seed Dispatch %s: status %d, want %d\n%s", seed.path, response.StatusCode, seed.status, s.dispatch.LogTail(80))
		}
	}
}

func readJSON(t testing.TB, path string, value any) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.HasPrefix(data, []byte("HTTP/")) {
		split := bytes.Index(data, []byte("\r\n\r\n"))
		width := 4
		if split < 0 {
			split = bytes.Index(data, []byte("\n\n"))
			width = 2
		}
		if split < 0 {
			t.Fatalf("captured response %s lacks its header terminator", path)
		}
		data = data[split+width:]
	}
	if err := json.Unmarshal(data, value); err != nil {
		t.Fatalf("decode fixture %s: %v", path, err)
	}
}
