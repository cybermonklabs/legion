package dispatchstack

import (
	"crypto/x509"
	"encoding/pem"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testtmp"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The settings each Dispatch server of a stack starts with (dispatchEnvironment), read from the
// stand-in server's own environment (/proc/<pid>/environ) once the launcher has started it. Every
// row runs a stack of the fakes and Dispatch alone, on a database URL nothing connects to, since
// the stand-in reads no database.

// absent is a want of a setting the server must not be given at all.
const absent = "\x00absent"

// fakesAndDispatch are the parts a server-settings row starts.
var fakesAndDispatch = []string{componentEnvoy, componentGitHub, componentBroker, componentEmbedder, componentDispatch}

// unreadDatabase is a database URL on a loopback port nothing listens on, which no stand-in reads.
const unreadDatabase = "postgres://e2e@127.0.0.1:1/e2e?sslmode=disable"

// requireSettings fails the test for each setting of want the environment env does not hold, each
// value with ${VARIABLE} expanded from the stack's variables and ${DISPATCH_DIR} the checkout's
// packages/dispatch.
func requireSettings(t *testing.T, env map[string]string, stack manifestStack, want map[string]string) {
	t.Helper()
	dispatchDir := dispatchPackage(t)
	for name, value := range want {
		got, set := env[name]
		if value == absent {
			if set {
				t.Errorf("the server was given %s=%q", name, got)
			}
			continue
		}
		value = os.Expand(value, func(variable string) string {
			if variable == "DISPATCH_DIR" {
				return dispatchDir
			}
			return stack.Env[variable]
		})
		if !set || got != value {
			t.Errorf("the server's %s is %q (set %t), not %q", name, got, set, value)
		}
	}
}

// Each setting of the harness's the launcher gives the server, its default and the caller's own
// value where the caller may give one: the roots of The Spec (STE-1 unset, as given, none for
// empty), the settle delay, the two mark waits, the listener takeover window, the reconcile
// interval, the embedder (off, the development one, the fake Bedrock), the file store and the
// served origins. A run of more stacks shares the machine's CPUs between their servers.
func TestTheServerGetsEachSettingOfTheHarness(t *testing.T) {
	t.Parallel()
	s := newStandIns(t)
	rows := []struct {
		name string
		env  map[string]string
		want map[string]string
	}{
		{"the harness's own settings", nil, map[string]string{
			databaseURLVariable:                         unreadDatabase,
			"DISPATCH_AGENT_TOKEN":                      "e2e-token",
			"DISPATCH_APP_CLIENT_ID":                    "Iv1.e2efake",
			"DISPATCH_GITHUB_API_BASE":                  "http://127.0.0.1:${FAKE_GITHUB_PORT}",
			"ENVOY_URL":                                 "http://127.0.0.1:${FAKE_ENVOY_PORT}",
			"DISPATCH_AGENT_SECRETS_URL":                "http://127.0.0.1:${FAKE_BROKER_PORT}",
			"DISPATCH_IDENTITY":                         "cookie",
			"DISPATCH_INSECURE_COOKIE":                  "1",
			"DISPATCH_LISTEN_HOST":                      "127.0.0.1",
			"DISPATCH_LISTEN_FD":                        "3",
			"DISPATCH_PORT":                             "${DISPATCH_E2E_PORT}",
			"DISPATCH_SERVER_URL":                       "http://127.0.0.1:${DISPATCH_E2E_PORT}",
			"DISPATCH_WEB_DIST":                         "${DISPATCH_DIR}/web/dist",
			"DISPATCH_DEV_SIGNIN":                       "1",
			"DISPATCH_NATS_DISABLED":                    "1",
			"DISPATCH_TEST_HOOKS":                       "1",
			"DISPATCH_TEST_ROSTER_UNCACHED":             "1",
			"DISPATCH_SPEC_ROOTS":                       "STE-1",
			"DISPATCH_TEST_SETTLE_DELAY":                "250ms",
			"DISPATCH_TEST_MARK_WAIT":                   "250ms",
			"DISPATCH_TEST_UNRECORDED_MARK_TTL":         "4s",
			"DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW":    "500ms",
			"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL": absent,
			"DISPATCH_TEST_EMBEDDER_OFF":                "1",
			"DISPATCH_DEV_EMBEDDER":                     absent,
			"AWS_ENDPOINT_URL_BEDROCK_RUNTIME":          absent,
			"DISPATCH_FILE_STORE_BUCKET":                absent,
			"AWS_ENDPOINT_URL_S3":                       absent,
			"DISPATCH_SERVED_ORIGINS":                   absent,
			"DISPATCH_FORMER_ORIGINS":                   absent,
			"DISPATCH_PARENT_STATUS_RULE":               absent,
			"DISPATCH_DEV_SIGNIN_SHARED_KEY":            absent,
			"NATS_URLS":                                 absent,
			"GOMAXPROCS":                                absent,
			"HOME":                                      "/nonexistent",
			"XDG_CACHE_HOME":                            "/nonexistent",
			"XDG_CONFIG_HOME":                           "/nonexistent",
			"XDG_DATA_HOME":                             "/nonexistent",
		}},
		{"spec roots given", map[string]string{specRootsVariable: "STE-1,ABC-2"}, map[string]string{"DISPATCH_SPEC_ROOTS": "STE-1,ABC-2"}},
		{"spec roots empty", map[string]string{specRootsVariable: ""}, map[string]string{"DISPATCH_SPEC_ROOTS": ""}},
		{"settle delay given", map[string]string{"DISPATCH_TEST_SETTLE_DELAY": "1s"}, map[string]string{"DISPATCH_TEST_SETTLE_DELAY": "1s"}},
		{"mark waits given", map[string]string{"DISPATCH_TEST_MARK_WAIT": "2s", "DISPATCH_TEST_UNRECORDED_MARK_TTL": "9s"}, map[string]string{"DISPATCH_TEST_MARK_WAIT": "2s", "DISPATCH_TEST_UNRECORDED_MARK_TTL": "9s"}},
		{"takeover window given", map[string]string{"DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW": "3s"}, map[string]string{"DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW": "3s"}},
		{"reconcile interval given", map[string]string{"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL": "2s"}, map[string]string{"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL": "2s"}},
		{"embedder off given", map[string]string{"DISPATCH_TEST_EMBEDDER_OFF": "0"}, map[string]string{"DISPATCH_TEST_EMBEDDER_OFF": "0", "DISPATCH_DEV_EMBEDDER": absent}},
		{"the development embedder", map[string]string{embedderVariable: "1"}, map[string]string{"DISPATCH_DEV_EMBEDDER": "1", "DISPATCH_TEST_EMBEDDER_OFF": "0", "AWS_ENDPOINT_URL_BEDROCK_RUNTIME": absent}},
		{"the fake embedder", map[string]string{embedderVariable: "fake"}, map[string]string{
			"AWS_ENDPOINT_URL_BEDROCK_RUNTIME": "http://127.0.0.1:${FAKE_EMBEDDER_PORT}",
			"AWS_REGION":                       "us-east-1",
			"AWS_ACCESS_KEY_ID":                "e2e",
			"AWS_SECRET_ACCESS_KEY":            "e2e",
			"AWS_EC2_METADATA_DISABLED":        "true",
			"DISPATCH_TEST_EMBEDDER_OFF":       "0",
			"DISPATCH_DEV_EMBEDDER":            absent,
		}},
		{"a file store", map[string]string{fileStoreEndpointVariable: "http://127.0.0.1:9000/", fileStoreBucketVariable: "files"}, map[string]string{
			"DISPATCH_FILE_STORE_BUCKET": "files",
			"AWS_ENDPOINT_URL_S3":        "http://127.0.0.1:9000",
			"AWS_REGION":                 "us-east-1",
			"AWS_ACCESS_KEY_ID":          "e2e",
			"AWS_SECRET_ACCESS_KEY":      "e2e",
			"AWS_EC2_METADATA_DISABLED":  "true",
		}},
		{"served origins", map[string]string{"DISPATCH_SERVED_ORIGINS": "https://b.example.test", "DISPATCH_FORMER_ORIGINS": "", "DISPATCH_PARENT_STATUS_RULE": "on"}, map[string]string{
			"DISPATCH_SERVED_ORIGINS":     "https://b.example.test",
			"DISPATCH_FORMER_ORIGINS":     "",
			"DISPATCH_PARENT_STATUS_RULE": "on",
		}},
		{"a front door's origin", map[string]string{serverURLVariable: "https://a.example.test"}, map[string]string{"DISPATCH_SERVER_URL": "https://a.example.test"}},
		{"a web dist given", map[string]string{webDistVariable: "../dispatch/web/other-dist"}, map[string]string{"DISPATCH_WEB_DIST": "../dispatch/web/other-dist"}},
		{"no broker", map[string]string{agentSecretsURLVariable: ""}, map[string]string{"DISPATCH_AGENT_SECRETS_URL": absent, "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": absent}},
		{"a broker of the caller's", map[string]string{agentSecretsURLVariable: "https://broker.example.test", agentSecretsTokenFileVariable: "tokens/dispatch"}, map[string]string{
			"DISPATCH_AGENT_SECRETS_URL":                "https://broker.example.test",
			"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": filepath.Join(mustWorkDir(t), "tokens/dispatch"),
		}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			env := map[string]string{databaseURLVariable: unreadDatabase}
			for name, value := range row.env {
				env[name] = value
			}
			launcher := launchInProcess(t, s, env, launchOptions{opts: Options{Components: fakesAndDispatch}})
			stack := launcher.ready(t)[0]
			server := environOf(t, pidOf(t, stack, "dispatch"))
			requireSettings(t, server, stack, row.want)
			for variable, content := range map[string]string{"ENVOY_ACCOUNT_TOKEN_FILE": listenerAccountToken, "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": brokerAccountToken} {
				path := server[variable]
				if path == "" || !strings.HasPrefix(path, launcher.tempDir) {
					continue
				}
				if read, err := os.ReadFile(path); err != nil || strings.TrimSpace(string(read)) != content {
					t.Errorf("%s=%s holds %q (%v), not the throwaway token", variable, path, read, err)
				}
				if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
					t.Errorf("%s=%s is not readable by its owner alone: %v", variable, path, err)
				}
			}
			if row.env[fileStoreBucketVariable] != "" && stack.Env[fileStoreBucketVariable] != row.env[fileStoreBucketVariable] {
				t.Errorf("a stack of one names the bucket %q, not the caller's own %q", stack.Env[fileStoreBucketVariable], row.env[fileStoreBucketVariable])
			}
		})
	}
	t.Run("a run of more stacks shares the CPUs", func(t *testing.T) {
		t.Parallel()
		for _, shares := range []struct{ cpus, stacks, each int }{{8, 3, 2}, {2, 4, 1}, {8, 1, 0}} {
			l := &launcher{host: host{numCPU: shares.cpus, workDir: t.TempDir()}, plan: stackPlan{stacks: shares.stacks, settings: Settings{Broker: BrokerNone, SignIn: SignInDev, Processes: 1}}}
			st := &stack{files: t.TempDir(), env: map[string]string{fakeEnvoyPortVariable: "1", fakeGitHubPortVariable: "2"}}
			in, err := l.dispatchInput(st)
			if err != nil {
				t.Fatal(err)
			}
			want := absent
			if shares.each > 0 {
				want = strconv.Itoa(shares.each)
			}
			env := map[string]string{}
			for _, entry := range dispatchEnvironment(nil, l.plan.settings, in, dispatchServer{}, 1) {
				name, value, _ := strings.Cut(entry, "=")
				env[name] = value
			}
			requireSettings(t, env, manifestStack{}, map[string]string{"GOMAXPROCS": want})
		}
	})
	t.Run("a keeper's socket", func(t *testing.T) {
		t.Parallel()
		port, socket := heldPortKeeper(t)
		env := map[string]string{databaseURLVariable: unreadDatabase, agentSecretsURLVariable: ""}
		launcher := launchInProcess(t, s, env, launchOptions{opts: Options{Components: fakesAndDispatch, ListenFrom: socket}})
		stack := launcher.ready(t)[0]
		if stack.Env[dispatchPortVariable] != port {
			t.Fatalf("the stack's Dispatch serves on %s, not the keeper's port %s", stack.Env[dispatchPortVariable], port)
		}
		requireSettings(t, environOf(t, pidOf(t, stack, "dispatch")), stack, map[string]string{
			"DISPATCH_LISTEN_FD":  "3",
			"DISPATCH_PORT":       port,
			"DISPATCH_SERVER_URL": "http://127.0.0.1:" + port,
		})
		if body := probeBody(t, "http://127.0.0.1:"+port+"/healthz"); body != "ok" {
			t.Errorf("the keeper's port answers %q", body)
		}
	})
	t.Run("no peers", func(t *testing.T) {
		t.Parallel()
		env := map[string]string{databaseURLVariable: unreadDatabase}
		launcher := launchInProcess(t, s, env, launchOptions{opts: Options{Components: []string{componentDispatch}, NoPeers: true}})
		stack := launcher.ready(t)[0]
		server := environOf(t, pidOf(t, stack, "dispatch"))
		envoy, github := strings.TrimPrefix(server["ENVOY_URL"], "http://127.0.0.1:"), strings.TrimPrefix(server["DISPATCH_GITHUB_API_BASE"], "http://127.0.0.1:")
		if envoy == server["ENVOY_URL"] || envoy != github || !refuses(envoy) {
			t.Errorf("the server's Envoy is %s and its GitHub %s, not one loopback address that refuses", server["ENVOY_URL"], server["DISPATCH_GITHUB_API_BASE"])
		}
		requireSettings(t, server, stack, map[string]string{"DISPATCH_AGENT_SECRETS_URL": absent, "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": absent})
		for _, variable := range []string{fakeEnvoyPortVariable, fakeGitHubPortVariable, fakeBrokerPortVariable} {
			if port, named := stack.Env[variable]; named {
				t.Errorf("a stack with no peers names %s=%s", variable, port)
			}
		}
	})
}

// mustWorkDir is the test's working directory, which the in-process launcher reads a relative path
// from.
func mustWorkDir(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// heldPortKeeper runs scripts/e2e/lib/held-port.py's keeper, which holds a port the kernel chose for
// the test's whole run and hands it to each server that asks at its unix socket, and returns that
// port and the socket; the keeper is stopped when the test ends.
func heldPortKeeper(t *testing.T) (string, string) {
	t.Helper()
	script, err := filepath.Abs("../../../../scripts/e2e/lib/held-port.py")
	if err != nil {
		t.Fatal(err)
	}
	dir := testtmp.Dir(t, "keeper.sock")
	portFile, socket := filepath.Join(dir, "keeper.port"), filepath.Join(dir, "keeper.sock")
	keeper := exec.Command("python3", script, "keep", "--port-file", portFile, "--socket", socket)
	output := &cmdtest.LockedBuffer{}
	keeper.Stdout, keeper.Stderr = output, output
	if err := keeper.Start(); err != nil {
		t.Fatalf("start held-port.py's keeper, which needs python3: %v", err)
	}
	exited := make(chan struct{})
	go func() {
		_ = keeper.Wait()
		close(exited)
	}()
	t.Cleanup(func() {
		_ = keeper.Process.Signal(syscall.SIGTERM)
		testwait.Receive(t, "the keeper to stop", exited)
	})
	// The keeper writes its port file through a rename once it serves its socket.
	return testwait.Until(t, "the keeper to hold its port", func() (string, bool) {
		select {
		case <-exited:
			t.Fatalf("the keeper exited (%s) before it held its port: %s", keeper.ProcessState, output)
		default:
		}
		written, err := os.ReadFile(portFile)
		return strings.TrimSpace(string(written)), err == nil
	}), socket
}

// The server inherits no DISPATCH_*, ENVOY_* or NATS_* variable of the launcher's environment, the
// ones a Legion pane and a developer's shell export among them; every other variable it inherits
// as it is.
func TestTheServerGetsNoInheritedDispatchEnvoyOrNatsSetting(t *testing.T) {
	t.Parallel()
	s := newStandIns(t)
	inherited := map[string]string{
		"DISPATCH_URL":             "https://dispatch.example.com",
		"DISPATCH_TOKEN_FILE":      "/home/someone/.config/dispatch/token",
		"DISPATCH_SIGNING_KEY":     "a-developer's-key",
		"DISPATCH_APP_ID":          "12345",
		"DISPATCH_E2E_STACK_COUNT": "4",
		"ENVOY_URL":                "http://envoy.example.com:8080",
		"ENVOY_TOKEN":              "a-real-envoy-token",
		"ENVOY_LISTEN_FD":          "9",
		"NATS_URLS":                "nats://nats.example.com:4222",
		"NATS_NKEY_SEED":           "SUAOPERATORSEED",
		"NATS_NKEY_SEED_FILE":      "/home/someone/.nkey",
		"KEPT_SETTING":             "kept",
	}
	env := map[string]string{databaseURLVariable: unreadDatabase, agentSecretsURLVariable: ""}
	for name, value := range inherited {
		env[name] = value
	}
	launcher := launchInProcess(t, s, env, launchOptions{opts: Options{Components: fakesAndDispatch}})
	stack := launcher.ready(t)[0]
	server := environOf(t, pidOf(t, stack, "dispatch"))
	want := map[string]string{"KEPT_SETTING": "kept", "ENVOY_URL": "http://127.0.0.1:${FAKE_ENVOY_PORT}", "DISPATCH_NATS_DISABLED": "1"}
	for name := range inherited {
		if _, kept := want[name]; !kept {
			want[name] = absent
		}
	}
	requireSettings(t, server, stack, want)
	// Every setting of the swept families the server holds is one the launcher gave it.
	given := map[string]bool{}
	for _, entry := range dispatchEnvironment(nil, Settings{SignIn: SignInDev, PassedOn: map[string]string{}}, dispatchInput{brokerURL: "set"}, dispatchServer{}, 1) {
		name, _, _ := strings.Cut(entry, "=")
		given[name] = true
	}
	for name := range server {
		if slices.ContainsFunc(sweptPrefixes, func(prefix string) bool { return strings.HasPrefix(name, prefix) }) && !given[name] {
			t.Errorf("the server holds %s, which the launcher does not give", name)
		}
	}
}

// Each secret a server is started with, the database password, the App key and the sign-in keys,
// is in its environment and in no process's arguments, nor in the launcher's lines: under dev
// sign-in in two-process mode (one shared cookie key) and under OIDC sign-in (the client secret,
// which the issuer reads from a pipe, and one signing key).
func TestEverySecretReachesTheServerInItsEnvironmentAndNoneInItsArguments(t *testing.T) {
	t.Parallel()
	s := newStandIns(t)
	const canary = "the-database-canary"
	database := "postgres://e2e:" + canary + "@127.0.0.1:1/e2e?sslmode=disable"
	rows := []struct {
		name       string
		env        map[string]string
		components []string
		secrets    []string
	}{
		{"dev sign-in", map[string]string{processesVariable: "2"}, []string{componentEnvoy, componentGitHub, componentDispatch}, []string{"DISPATCH_DEV_SIGNIN_SHARED_KEY"}},
		{"OIDC sign-in", map[string]string{processesVariable: "2", signInVariable: "oidc"}, []string{componentEnvoy, componentGitHub, componentSignIn, componentDispatch}, []string{"DISPATCH_SIGNIN_CLIENT_SECRET", "DISPATCH_SIGNING_KEY"}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			env := map[string]string{databaseURLVariable: database, agentSecretsURLVariable: ""}
			for name, value := range row.env {
				env[name] = value
			}
			launcher := launchInProcess(t, s, env, launchOptions{opts: Options{Components: row.components}})
			stack := launcher.ready(t)[0]
			server := environOf(t, pidOf(t, stack, "dispatch-a"))
			if server[databaseURLVariable] != database {
				t.Errorf("the server's %s is %q, not the stack's database with its password", databaseURLVariable, server[databaseURLVariable])
			}
			block, _ := pem.Decode([]byte(server["DISPATCH_APP_PEM_B64"]))
			if block == nil {
				t.Fatalf("the server's DISPATCH_APP_PEM_B64 holds no PEM: %q", server["DISPATCH_APP_PEM_B64"])
			}
			key, err := x509.ParsePKCS1PrivateKey(block.Bytes)
			if err != nil || key.N.BitLen() != 2048 {
				t.Fatalf("the App key is no 2048-bit RSA key: %v", err)
			}
			secrets := map[string]string{"the database password": canary, "the App key": strings.TrimSpace(server["DISPATCH_APP_PEM_B64"])}
			for _, name := range row.secrets {
				if server[name] == "" {
					t.Fatalf("the server holds no %s", name)
				}
				secrets[name] = server[name]
			}
			for _, process := range stack.Processes {
				argv := strings.Join(argvOf(t, process.PID), " ")
				for what, secret := range secrets {
					if strings.Contains(argv, secret) || strings.Contains(argv, firstLine(secret)) {
						t.Errorf("%s's arguments hold %s: %s", process.Name, what, argv)
					}
				}
			}
			written := strings.Join(launcher.out.all(), "\n")
			for what, secret := range secrets {
				if what != "the database password" && strings.Contains(written, firstLine(secret)) {
					t.Errorf("the launcher's lines hold %s", what)
				}
			}
		})
	}
}

// firstLine is the first line of a PEM key past its header, or the whole of any other secret.
func firstLine(secret string) string {
	lines := strings.Split(secret, "\n")
	if len(lines) > 1 {
		return lines[1]
	}
	return secret
}

// A server from before the testhooks tag, which DISPATCH_E2E_SERVER_BIN (read from the caller's
// directory) or DISPATCH_E2E_BINARY_B names, gets DISPATCH_TEST_HOOKS=1 beside the DISPATCH_TEST_*
// settings, which such a build takes only with it, and dispatchd-test, which ignores it, gets it
// too.
func TestAServerBuiltBeforeTheTagGetsTheHooksSwitch(t *testing.T) {
	t.Parallel()
	s := newStandIns(t)
	caller := t.TempDir()
	older := filepath.Join(caller, "previous", "envoy-dispatch")
	s.link(t, older)
	hooks := map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SETTLE_DELAY": "250ms", "DISPATCH_TEST_ROSTER_UNCACHED": "1"}
	t.Run("DISPATCH_E2E_SERVER_BIN", func(t *testing.T) {
		t.Parallel()
		env := map[string]string{databaseURLVariable: unreadDatabase, agentSecretsURLVariable: "", serverBinVariable: "previous/envoy-dispatch"}
		launcher := launchInProcess(t, s, env, launchOptions{opts: Options{Components: fakesAndDispatch}, workDir: caller})
		stack := launcher.ready(t)[0]
		pid := pidOf(t, stack, "dispatch")
		if argv := argvOf(t, pid); argv[0] != older {
			t.Fatalf("Dispatch runs %v, not %s", argv, older)
		}
		requireSettings(t, environOf(t, pid), stack, hooks)
	})
	t.Run("DISPATCH_E2E_BINARY_B", func(t *testing.T) {
		t.Parallel()
		env := map[string]string{databaseURLVariable: unreadDatabase, agentSecretsURLVariable: "", processesVariable: "2", binaryBVariable: older}
		launcher := launchInProcess(t, s, env, launchOptions{opts: Options{Components: fakesAndDispatch}})
		stack := launcher.ready(t)[0]
		for server, binary := range map[string]string{"dispatch-b": older, "dispatch-a": filepath.Join(s.binDir, binaryDispatchdTest)} {
			pid := pidOf(t, stack, server)
			if argv := argvOf(t, pid); argv[0] != binary {
				t.Errorf("%s runs %v, not %s", server, argv, binary)
			}
			requireSettings(t, environOf(t, pid), stack, hooks)
		}
	})
}

// cookieKey is a shared key's shape: 32 random bytes, unpadded base64url.
var cookieKey = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)

// In two-process mode both servers sign cookies with one dev sign-in key and serve the round-robin
// proxy's origin. With DISPATCH_E2E_BINARY_B, B, the earlier build, starts first and A only once B
// is ready, so A migrates the database forward; without it A starts first and B once A is ready.
func TestTwoProcessesShareOneCookieKeyAndAnOlderBStartsFirst(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name string
		// olderB gives B a build of its own, an earlier one, in DISPATCH_E2E_BINARY_B.
		olderB bool
		// held is the role of the server that starts first, which the row holds unready.
		held string
		// order is the stack's processes in the order they start, and first the port variable
		// of the server that serves first.
		order []string
		first string
	}{
		{"an earlier build as B", true, "envoy-dispatch-b", []string{"round-robin-proxy", "dispatch-b", "dispatch-a"}, dispatchPortBVariable},
		{"one build", false, "dispatchd-test", []string{"round-robin-proxy", "dispatch-a", "dispatch-b"}, dispatchPortAVariable},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			each := newStandIns(t)
			release := filepath.Join(t.TempDir(), "release")
			env := map[string]string{databaseURLVariable: unreadDatabase, agentSecretsURLVariable: "", processesVariable: "2", "STANDIN_HOLD": row.held + "=" + release}
			if row.olderB {
				env[binaryBVariable] = filepath.Join(t.TempDir(), "previous", "envoy-dispatch-b")
				each.link(t, env[binaryBVariable])
			}
			launcher := launchInProcess(t, each, env, launchOptions{opts: Options{Components: []string{componentEnvoy, componentGitHub, componentDispatch}}})
			testwait.Eventually(t, "the first server to be asked for its readiness twice while it is held", func() bool {
				return strings.Count(strings.Join(each.records(t), "\n"), row.held+" held") >= 2
			})
			servers := 0
			for _, started := range each.started(t) {
				if !strings.HasPrefix(started, "round-robin-proxy ") {
					servers++
				}
			}
			if servers != 1 {
				t.Fatalf("%d servers started while the first was not ready: %v", servers, each.started(t))
			}
			if err := os.WriteFile(release, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			stack := launcher.ready(t)[0]
			var names []string
			for _, process := range stack.Processes {
				names = append(names, process.Name)
			}
			if !slices.Equal(names, row.order) {
				t.Errorf("the stack started %v, not %v", names, row.order)
			}
			if started := each.started(t); len(started) < 2 || started[1] != row.held+" "+stack.Env[row.first] {
				t.Errorf("the first server to serve was %v, not %s on %s", started, row.held, row.first)
			}
			a, b := environOf(t, pidOf(t, stack, "dispatch-a")), environOf(t, pidOf(t, stack, "dispatch-b"))
			key := a["DISPATCH_DEV_SIGNIN_SHARED_KEY"]
			if !cookieKey.MatchString(key) || b["DISPATCH_DEV_SIGNIN_SHARED_KEY"] != key {
				t.Errorf("A's dev sign-in key is %q and B's %q, not one shared key", key, b["DISPATCH_DEV_SIGNIN_SHARED_KEY"])
			}
			for server, env := range map[string]map[string]string{"dispatch-a": a, "dispatch-b": b} {
				variable := dispatchPortAVariable
				if server == "dispatch-b" {
					variable = dispatchPortBVariable
				}
				requireSettings(t, env, stack, map[string]string{
					"DISPATCH_SERVER_URL":  "http://127.0.0.1:${DISPATCH_E2E_PORT}",
					"DISPATCH_PORT":        "${" + variable + "}",
					"DISPATCH_DEV_SIGNIN":  "1",
					"DISPATCH_SIGNING_KEY": absent,
				})
			}
		})
	}
}

// Under DISPATCH_E2E_SIGNIN=oidc the sign-in issuer starts before the round-robin proxy and both
// servers, and the one client secret it reads from its pipe is the one both servers are handed,
// beside one signing key of their own, and none of it in an argument.
func TestTheOIDCRunStartsTheIssuerBeforeTheServersWithOneSecret(t *testing.T) {
	t.Parallel()
	s := newStandIns(t)
	env := map[string]string{databaseURLVariable: unreadDatabase, agentSecretsURLVariable: "", processesVariable: "2", signInVariable: "oidc"}
	launcher := launchInProcess(t, s, env, launchOptions{opts: Options{Components: []string{componentEnvoy, componentGitHub, componentSignIn, componentDispatch}}})
	stack := launcher.ready(t)[0]
	var names []string
	for _, process := range stack.Processes {
		names = append(names, process.Name)
	}
	if want := []string{"signin-issuer", "round-robin-proxy", "dispatch-a", "dispatch-b"}; !slices.Equal(names, want) {
		t.Errorf("the stack started %v, not %v", names, want)
	}
	var roles []string
	for _, started := range s.started(t) {
		role, _, _ := strings.Cut(started, " ")
		roles = append(roles, role)
	}
	if want := []string{"dev-oidc-issuer", "round-robin-proxy", "dispatchd-test", "dispatchd-test"}; !slices.Equal(roles, want) {
		t.Errorf("the processes served in the order %v, not %v", roles, want)
	}
	issuerPort := stack.Env[signInIssuerPortVariable]
	secret := probeBody(t, "http://127.0.0.1:"+issuerPort+"/_standin/secret")
	if !cookieKey.MatchString(secret) {
		t.Fatalf("the issuer read the client secret %q", secret)
	}
	issuer := pidOf(t, stack, "signin-issuer")
	if argv, want := argvOf(t, issuer), []string{filepath.Join(s.binDir, binaryDevOIDCIssuer), "--code-flow", "dispatch-e2e=/dev/fd/3=http://127.0.0.1/auth/callback", "--sign-in-as", "alice@example.com", "--sign-in-group", "dispatch-e2e-people"}; !slices.Equal(argv, want) {
		t.Errorf("the issuer runs %q, not %q", argv, want)
	}
	for name, value := range environOf(t, issuer) {
		if strings.Contains(value, secret) {
			t.Errorf("the issuer's environment holds the client secret in %s", name)
		}
	}
	a, b := environOf(t, pidOf(t, stack, "dispatch-a")), environOf(t, pidOf(t, stack, "dispatch-b"))
	signingKey := a["DISPATCH_SIGNING_KEY"]
	if !cookieKey.MatchString(signingKey) || signingKey == secret {
		t.Errorf("the signing key %q is no key of its own", signingKey)
	}
	for _, env := range []map[string]string{a, b} {
		requireSettings(t, env, stack, map[string]string{
			"DISPATCH_SIGNIN_ISSUER":         "http://127.0.0.1:" + issuerPort,
			"DISPATCH_SIGNIN_CLIENT_ID":      "dispatch-e2e",
			"DISPATCH_SIGNIN_GROUP":          "dispatch-e2e-people",
			"DISPATCH_SIGNIN_CLIENT_SECRET":  secret,
			"DISPATCH_SIGNING_KEY":           signingKey,
			"DISPATCH_DEV_SIGNIN":            absent,
			"DISPATCH_DEV_SIGNIN_SHARED_KEY": absent,
		})
	}
}

// The sign-in issuer alone (--components signin) under DISPATCH_E2E_SIGNIN=oidc runs with one
// process, for the client the caller names: its id, its one callback, and the person and group it
// signs in are the issuer's arguments, and its secret reaches the issuer on its pipe alone, in no
// argument, not in its environment and not in the launcher's lines. The stack's line names the
// port the issuer serves on, which a run of Dispatch alone then takes.
func TestTheIssuerAloneServesTheCallersClient(t *testing.T) {
	t.Parallel()
	s := newStandIns(t)
	const canary = "the-callers-client-canary"
	env := map[string]string{
		signInVariable:             "oidc",
		signInAsVariable:           "carol@example.test",
		signInCallbackVariable:     "https://b.example.test/auth/callback",
		signInClientIDVariable:     "served-addresses",
		signInClientSecretVariable: canary,
		signInGroupVariable:        "served-people",
	}
	launcher := launchInProcess(t, s, env, launchOptions{opts: Options{Components: []string{componentSignIn}}})
	stack := launcher.ready(t)[0]
	var names []string
	for _, process := range stack.Processes {
		names = append(names, process.Name)
	}
	if want := []string{"signin-issuer"}; !slices.Equal(names, want) {
		t.Errorf("the stack started %v, not %v", names, want)
	}
	issuerPort := stack.Env[signInIssuerPortVariable]
	if issuerPort == "" {
		t.Fatalf("the stack names no %s: %v", signInIssuerPortVariable, stack.Env)
	}
	if read := probeBody(t, "http://127.0.0.1:"+issuerPort+"/_standin/secret"); read != canary {
		t.Errorf("the issuer read the client secret %q, not the caller's", read)
	}
	issuer := pidOf(t, stack, "signin-issuer")
	if argv, want := argvOf(t, issuer), []string{filepath.Join(s.binDir, binaryDevOIDCIssuer), "--code-flow", "served-addresses=/dev/fd/3=https://b.example.test/auth/callback", "--sign-in-as", "carol@example.test", "--sign-in-group", "served-people"}; !slices.Equal(argv, want) {
		t.Errorf("the issuer runs %q, not %q", argv, want)
	}
	for name, value := range environOf(t, issuer) {
		if strings.Contains(value, canary) {
			t.Errorf("the issuer's environment holds the client secret in %s", name)
		}
	}
	if strings.Contains(strings.Join(launcher.out.all(), "\n"), canary) {
		t.Error("the launcher's lines hold the client secret")
	}
}

// Dispatch alone (--components dispatch) under DISPATCH_E2E_SIGNIN=oidc runs with one process at
// the caller's issuer, which DISPATCH_E2E_SIGNIN_ISSUER_PORT names, as the caller's client and with
// the caller's cookie key, each in its environment, and neither secret in its arguments nor in the
// launcher's lines. It serves on the keeper's socket, at the caller's front door beside the
// addresses it serves and served before, and reaches the caller's fakes at their ports, as
// e2e/served-addresses.e2e.ts starts each of its servers.
func TestDispatchAloneSignsInAtTheCallersIssuer(t *testing.T) {
	t.Parallel()
	s := newStandIns(t)
	port, socket := heldPortKeeper(t)
	const clientCanary, keyCanary = "the-callers-client-canary", "the-callers-cookie-canary"
	env := map[string]string{
		databaseURLVariable:        unreadDatabase,
		fakeEnvoyPortVariable:      "8701",
		fakeGitHubPortVariable:     "8702",
		fakeBrokerPortVariable:     "8703",
		serverURLVariable:          "https://a.example.test",
		"DISPATCH_SERVED_ORIGINS":  "https://b.example.test",
		"DISPATCH_FORMER_ORIGINS":  "https://old.example.test",
		signInVariable:             "oidc",
		signInIssuerPortVariable:   "8704",
		signInClientIDVariable:     "served-addresses",
		signInClientSecretVariable: clientCanary,
		signInGroupVariable:        "served-people",
		signingKeyVariable:         keyCanary,
	}
	launcher := launchInProcess(t, s, env, launchOptions{opts: Options{Components: []string{componentDispatch}, ListenFrom: socket}})
	stack := launcher.ready(t)[0]
	var names []string
	for _, process := range stack.Processes {
		names = append(names, process.Name)
	}
	if want := []string{"dispatch"}; !slices.Equal(names, want) {
		t.Errorf("the stack started %v, not %v", names, want)
	}
	if stack.Env[dispatchPortVariable] != port {
		t.Fatalf("the stack's Dispatch serves on %s, not the keeper's port %s", stack.Env[dispatchPortVariable], port)
	}
	server := pidOf(t, stack, "dispatch")
	requireSettings(t, environOf(t, server), stack, map[string]string{
		databaseURLVariable:              unreadDatabase,
		"DISPATCH_PORT":                  port,
		"DISPATCH_SERVER_URL":            "https://a.example.test",
		"DISPATCH_SERVED_ORIGINS":        "https://b.example.test",
		"DISPATCH_FORMER_ORIGINS":        "https://old.example.test",
		"ENVOY_URL":                      "http://127.0.0.1:8701",
		"DISPATCH_GITHUB_API_BASE":       "http://127.0.0.1:8702",
		"DISPATCH_AGENT_SECRETS_URL":     "http://127.0.0.1:8703",
		"DISPATCH_SIGNIN_ISSUER":         "http://127.0.0.1:8704",
		"DISPATCH_SIGNIN_CLIENT_ID":      "served-addresses",
		"DISPATCH_SIGNIN_GROUP":          "served-people",
		"DISPATCH_SIGNIN_CLIENT_SECRET":  clientCanary,
		"DISPATCH_SIGNING_KEY":           keyCanary,
		"DISPATCH_DEV_SIGNIN":            absent,
		"DISPATCH_DEV_SIGNIN_SHARED_KEY": absent,
	})
	argv := strings.Join(argvOf(t, server), " ")
	written := strings.Join(launcher.out.all(), "\n")
	for what, canary := range map[string]string{"the client secret": clientCanary, "the signing key": keyCanary} {
		if strings.Contains(argv, canary) {
			t.Errorf("the server's arguments hold %s: %s", what, argv)
		}
		if strings.Contains(written, canary) {
			t.Errorf("the launcher's lines hold %s", what)
		}
	}
	if body := probeBody(t, "http://127.0.0.1:"+port+"/healthz"); body != "ok" {
		t.Errorf("the keeper's port answers %q", body)
	}
}
