package dispatchstack

import (
	"errors"
	"io"
	"maps"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// The services of a stack and the modes of a run, as this test lists them: the launcher's tables
// (stackServices, stackModes) lack none and hold no other, and each row below, one or more for
// each mode, starts exactly the services it names. Every service is started by some row.
func TestTheLauncherStartsEveryServiceOfTheStack(t *testing.T) {
	t.Parallel()
	services := []string{
		"Postgres (given)", "Postgres (binaries)", "Postgres (image)",
		"bus", "bucket",
		"fake Envoy", "fake GitHub", "fake broker", "fake embedder",
		"sign-in issuer",
		"Dispatch",
		"round-robin proxy", "Dispatch A", "Dispatch B",
		"real broker's issuer", "real broker",
		"plain-HTTP proxy",
	}
	modes := []string{
		"default", "two processes", "OIDC sign-in", "real broker", "fake embedder", "deployed",
		"given database", "given bus", "broker off", "external broker",
	}
	var table []string
	for _, service := range stackServices {
		table = append(table, service.name)
	}
	for _, name := range services {
		if !slices.Contains(table, name) {
			t.Errorf("the launcher's service table lacks %s", name)
		}
	}
	for _, name := range table {
		if !slices.Contains(services, name) {
			t.Errorf("the launcher's service table holds %s, which the inventory does not list", name)
		}
	}
	var modeTable []string
	for _, mode := range stackModes {
		modeTable = append(modeTable, mode.name)
	}
	for _, name := range modes {
		if !slices.Contains(modeTable, name) {
			t.Errorf("the launcher's mode table lacks %s", name)
		}
	}
	for _, name := range modeTable {
		if !slices.Contains(modes, name) {
			t.Errorf("the launcher's mode table holds %s, which the inventory does not list", name)
		}
	}

	oneProcess := []string{"fake Envoy", "fake GitHub", "fake broker", "Dispatch", "real broker's issuer", "real broker", "plain-HTTP proxy"}
	rows := []struct {
		name     string
		env      map[string]string
		opts     Options
		modes    []string
		services []string
	}{
		{"default", nil, Options{}, []string{"default", "real broker"}, append([]string{"Postgres (image)"}, oneProcess...)},
		{
			"two stacks of the binaries provider, each with a bus and a bucket of its own",
			map[string]string{pgBinVariable: "/usr/lib/postgresql/18/bin", fileStoreEndpointVariable: "http://127.0.0.1:9000", fileStoreBucketVariable: "files"},
			Options{Stacks: 2, Bus: true},
			[]string{"default", "real broker"},
			append([]string{"Postgres (binaries)", "bus", "bucket"}, oneProcess...),
		},
		{
			"two processes", map[string]string{processesVariable: "2"}, Options{},
			[]string{"two processes"},
			[]string{"Postgres (image)", "fake Envoy", "fake GitHub", "fake broker", "round-robin proxy", "Dispatch A", "Dispatch B", "plain-HTTP proxy"},
		},
		{
			"OIDC sign-in", map[string]string{processesVariable: "2", signInVariable: "oidc"}, Options{},
			[]string{"two processes", "OIDC sign-in"},
			[]string{"Postgres (image)", "fake Envoy", "fake GitHub", "fake broker", "sign-in issuer", "round-robin proxy", "Dispatch A", "Dispatch B", "plain-HTTP proxy"},
		},
		{
			"real broker: one process beside the fake broker", map[string]string{processesVariable: "1"}, Options{},
			[]string{"default", "real broker"}, append([]string{"Postgres (image)"}, oneProcess...),
		},
		{
			"fake embedder", map[string]string{embedderVariable: "fake"}, Options{},
			[]string{"real broker", "fake embedder"},
			[]string{"Postgres (image)", "fake Envoy", "fake GitHub", "fake broker", "fake embedder", "Dispatch", "real broker's issuer", "real broker", "plain-HTTP proxy"},
		},
		{
			"deployed", map[string]string{baseURLVariable: "https://dispatch.example.com"}, Options{},
			[]string{"deployed"}, []string{"fake Envoy", "plain-HTTP proxy"},
		},
		{
			"given database", map[string]string{databaseURLVariable: "postgres://e2e@127.0.0.1:5432/e2e"}, Options{},
			[]string{"real broker", "given database"}, append([]string{"Postgres (given)"}, oneProcess...),
		},
		{
			"given bus", map[string]string{natsURLsVariable: "nats://127.0.0.1:4222"}, Options{Bus: true},
			[]string{"real broker", "given bus"}, append([]string{"Postgres (image)"}, oneProcess...),
		},
		{
			"broker off", map[string]string{agentSecretsURLVariable: ""}, Options{},
			[]string{"broker off"}, []string{"Postgres (image)", "fake Envoy", "fake GitHub", "Dispatch", "plain-HTTP proxy"},
		},
		{
			"external broker", map[string]string{agentSecretsURLVariable: "https://broker.example.com", agentSecretsTokenFileVariable: "/var/run/token"}, Options{},
			[]string{"external broker"}, []string{"Postgres (image)", "fake Envoy", "fake GitHub", "Dispatch", "plain-HTTP proxy"},
		},
		{
			"Dispatch alone with no peers", map[string]string{databaseURLVariable: "postgres://e2e@127.0.0.1:5432/e2e"},
			Options{Components: []string{componentDispatch}, NoPeers: true},
			[]string{"given database", "broker off"}, []string{"Dispatch"},
		},
	}
	startedBy := map[string]bool{}
	appliedBy := map[string]bool{}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			settings, err := ParseSettings(func(name string) (string, bool) {
				value, set := row.env[name]
				return value, set
			})
			if err != nil {
				t.Fatal(err)
			}
			opts := row.opts
			if opts.Stacks == 0 {
				opts.Stacks = 1
			}
			plan, err := newPlan(opts, settings, fakeProducts)
			if err != nil {
				t.Fatalf("the plan was refused: %v", err)
			}
			if got := plan.modes(); !reflect.DeepEqual(got, row.modes) {
				t.Errorf("the run is in the modes %q, not %q", got, row.modes)
			}
			if got := plan.services(); !reflect.DeepEqual(got, row.services) {
				t.Errorf("a stack starts %q, not %q", got, row.services)
			}
		})
		for _, name := range row.services {
			startedBy[name] = true
		}
		for _, name := range row.modes {
			appliedBy[name] = true
		}
	}
	for _, name := range services {
		if !startedBy[name] {
			t.Errorf("no row starts %s", name)
		}
	}
	for _, name := range modes {
		if !appliedBy[name] {
			t.Errorf("no row is in the mode %s", name)
		}
	}
}

// A run whose flags leave a service without what it reads is refused before anything starts, as
// a usage error naming what is missing and how to give it.
func TestTheLauncherRefusesAStackMissingWhatItsServicesRead(t *testing.T) {
	t.Parallel()
	given := map[string]string{databaseURLVariable: "postgres://e2e@127.0.0.1:5432/e2e"}
	rows := []struct {
		name    string
		env     map[string]string
		opts    Options
		refusal string
	}{
		{"Dispatch with no database", nil, Options{Components: []string{componentEnvoy, componentGitHub, componentBroker, componentDispatch}}, "the stack's Dispatch needs a database: add postgres to --components, or set DATABASE_URL"},
		{"Dispatch with no fake Envoy", given, Options{Components: []string{componentGitHub, componentBroker, componentDispatch}}, "reads the fake Envoy, which the run does not start: add envoy to --components, or set FAKE_ENVOY_PORT"},
		{"Dispatch with no fake broker", given, Options{Components: []string{componentEnvoy, componentGitHub, componentDispatch}}, "reads the fake broker, which the run does not start: add broker to --components, or set FAKE_BROKER_PORT to a fake of your own, or set DISPATCH_E2E_AGENT_SECRETS_URL empty"},
		{"OIDC sign-in with no issuer", map[string]string{databaseURLVariable: given[databaseURLVariable], processesVariable: "2", signInVariable: "oidc", agentSecretsURLVariable: ""}, Options{Components: []string{componentEnvoy, componentGitHub, componentDispatch}}, "add signin to --components"},
		{"the plain-HTTP proxy with no Dispatch", nil, Options{Components: []string{componentPlainHTTP}}, "add dispatch to --components, or set DISPATCH_E2E_PORT"},
		{"a bus --components leaves out", given, Options{Bus: true, Components: []string{componentPostgres}}, "add bus to --components"},
		{"a keeper's socket and a port", map[string]string{databaseURLVariable: given[databaseURLVariable], dispatchPortVariable: "8080"}, Options{ListenFrom: "/run/keeper.sock"}, "--listen-from names the socket Dispatch serves on"},
		{"a database of its own on no server", nil, Options{OwnDatabase: "own"}, "--own-database makes its database on the server DATABASE_URL names"},
		{"no stack", nil, Options{Stacks: -1}, "--stacks must be 1 or more"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			settings, err := ParseSettings(func(name string) (string, bool) {
				value, set := row.env[name]
				return value, set
			})
			if err != nil {
				t.Fatal(err)
			}
			opts := row.opts
			if opts.Stacks == 0 {
				opts.Stacks = 1
			}
			_, err = newPlan(opts, settings, fakeProducts)
			var usage UsageError
			if !errors.As(err, &usage) || !strings.Contains(err.Error(), row.refusal) {
				t.Fatalf("the plan was refused with %v, not a usage error saying %q", err, row.refusal)
			}
		})
	}
}

// Two processes are a whole stack's OIDC sign-in's (testdata/switches.json holds that parse): its
// one spec starts a sign-in on Dispatch A and completes it on B. A run of one half takes one: the
// issuer alone, which serves on a port the OS chooses as a whole stack's does, and Dispatch alone
// at an issuer of the caller's, refused without any of that issuer's settings, named. Each row is
// read as the launcher reads a run of its parts.
func TestARunOfOneHalfOfTheOIDCSignInTakesOneProcess(t *testing.T) {
	t.Parallel()
	callers := map[string]string{
		databaseURLVariable:        "postgres://e2e@127.0.0.1:5432/e2e",
		agentSecretsURLVariable:    "",
		fakeEnvoyPortVariable:      "8701",
		fakeGitHubPortVariable:     "8702",
		signInVariable:             "oidc",
		signInIssuerPortVariable:   "8704",
		signInClientIDVariable:     "served-addresses",
		signInClientSecretVariable: "the-callers-client-canary",
		signInGroupVariable:        "served-people",
		signingKeyVariable:         "the-callers-cookie-canary",
	}
	without := func(variable string) map[string]string {
		env := maps.Clone(callers)
		delete(env, variable)
		return env
	}
	issuerAlone, dispatchAlone := []string{componentSignIn}, []string{componentDispatch}
	type row struct {
		name       string
		components []string
		env        map[string]string
		// refusal is what the run's refusal says, empty for a run that is not refused.
		refusal string
	}
	rows := []row{
		{"a whole stack of one process", nil, map[string]string{signInVariable: "oidc"}, "DISPATCH_E2E_SIGNIN=oidc needs DISPATCH_E2E_PROCESSES=2"},
		{"the issuer and Dispatch of one process", []string{componentEnvoy, componentGitHub, componentSignIn, componentDispatch}, without(signInIssuerPortVariable), "DISPATCH_E2E_SIGNIN=oidc needs DISPATCH_E2E_PROCESSES=2"},
		{"the issuer alone", issuerAlone, map[string]string{signInVariable: "oidc"}, ""},
		{"the issuer alone on a port of the caller's", issuerAlone, map[string]string{signInVariable: "oidc", signInIssuerPortVariable: "8704"}, "unset DISPATCH_E2E_SIGNIN_ISSUER_PORT"},
		{"Dispatch alone at the caller's issuer", dispatchAlone, callers, ""},
	}
	for _, variable := range []string{signInIssuerPortVariable, signInClientIDVariable, signInClientSecretVariable, signInGroupVariable, signingKeyVariable} {
		rows = append(rows, row{"Dispatch alone without " + variable, dispatchAlone, without(variable), "; " + variable + " is unset"})
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			settings, err := parseSettings(func(name string) (string, bool) {
				value, set := row.env[name]
				return value, set
			}, signInHalvesOf(row.components))
			if err == nil {
				_, err = newPlan(Options{Stacks: 1, Components: row.components}, settings, fakeProducts)
			}
			switch {
			case row.refusal == "" && err != nil:
				t.Fatalf("the run was refused: %v", err)
			case row.refusal != "" && (err == nil || !strings.Contains(err.Error(), row.refusal)):
				t.Fatalf("the run was refused with %v, not saying %q", err, row.refusal)
			}
		})
	}
}

// Each captured output of a process the launcher reads a port from (testdata/README.md) has one
// line its parser takes, reporting the port the process served on, and no line another parser
// takes: cipherd's metrics listener and the issuer's code-flow line are not its listening line.
func TestTheLauncherParsesEachChildsListeningLine(t *testing.T) {
	t.Parallel()
	for _, capture := range captures {
		t.Run(capture.file, func(t *testing.T) {
			t.Parallel()
			captured, err := os.ReadFile("testdata/" + capture.file)
			if err != nil {
				t.Fatal(err)
			}
			var reported []int
			for _, line := range strings.Split(strings.TrimSuffix(string(captured), "\n"), "\n") {
				if port, ok := capture.parse(line); ok {
					reported = append(reported, port)
				}
				for _, other := range captures {
					if other.role == capture.role {
						continue
					}
					if port, ok := other.parse(line); ok {
						t.Errorf("%s's parser takes %q of %s's output as its own, port %d", other.role, line, capture.role, port)
					}
				}
			}
			if len(reported) != 1 || reported[0] != capture.port {
				t.Fatalf("%s reports the ports %v, not %d alone", capture.file, reported, capture.port)
			}
		})
	}
	for _, refused := range []struct {
		parse func(string) (int, bool)
		line  string
	}{
		{parseIssuerListening, "dev-oidc-issuer: issuer listening url=http://127.0.0.1:0"},
		{parseIssuerListening, "dev-oidc-issuer: issuer listening url=http://127.0.0.1:70000"},
		{parseBrokerListening, `{"severity":"INFO","message":"broker listening","addr":"0.0.0.0:8080"}`},
		{parseBrokerListening, `not json "message":"broker listening","addr":"127.0.0.1:8080"`},
		{parseRoundRobinListening, "round-robin proxy on http://localhost:8080 for Dispatch A"},
		{parsePlainHTTPListening, "plain-HTTP proxy on http://127.0.0.1:8080 for http://127.0.0.1:1"},
	} {
		if port, ok := refused.parse(refused.line); ok {
			t.Errorf("%q is read as a listening line, port %d", refused.line, port)
		}
	}
}

// The port each proxy reports is the port its variable carries in the stack's record: a stand-in
// in bun's place prints the captured line with the port it serves on, and the stack's
// DISPATCH_E2E_PORT is the round-robin proxy's, which both servers serve as their origin and the
// plain-HTTP proxy forwards to, and its PLAIN_HTTP_PORT the plain-HTTP proxy's.
func TestTheProxysReportedPortReachesTheManifest(t *testing.T) {
	t.Parallel()
	s := newStandIns(t)
	env := map[string]string{processesVariable: "2", databaseURLVariable: "postgres://e2e@127.0.0.1:1/e2e?sslmode=disable", agentSecretsURLVariable: ""}
	launcher := launchInProcess(t, s, env, launchOptions{opts: Options{Components: []string{componentEnvoy, componentGitHub, componentDispatch, componentPlainHTTP}}})
	stack := launcher.ready(t)[0]
	served := map[string]string{}
	for _, line := range s.records(t) {
		if fields := strings.Fields(line); len(fields) == 3 {
			served[fields[0]] = fields[2]
		}
	}
	for variable, role := range map[string]string{dispatchPortVariable: "round-robin-proxy", plainHTTPPortVariable: "plain-http-proxy"} {
		if served[role] == "" || stack.Env[variable] != served[role] {
			t.Errorf("the stack's %s is %q, not the %s's port %q", variable, stack.Env[variable], role, served[role])
		}
	}
	origin := "http://127.0.0.1:" + served["round-robin-proxy"]
	for _, server := range []string{"dispatch-a", "dispatch-b"} {
		if got := environOf(t, pidOf(t, stack, server))["DISPATCH_SERVER_URL"]; got != origin {
			t.Errorf("%s serves the origin %s, not the round-robin proxy's %s", server, got, origin)
		}
	}
	plain := environOf(t, pidOf(t, stack, "plain-http-proxy"))
	if plain[dispatchPortVariable] != served["round-robin-proxy"] {
		t.Errorf("the plain-HTTP proxy forwards to %s=%s, not the round-robin proxy's %s", dispatchPortVariable, plain[dispatchPortVariable], served["round-robin-proxy"])
	}
	if _, set := plain[plainHTTPPortVariable]; set {
		t.Errorf("the plain-HTTP proxy was handed %s=%s, where it binds a port the kernel chooses", plainHTTPPortVariable, plain[plainHTTPPortVariable])
	}
	for _, port := range []string{stack.Env[dispatchPortVariable], stack.Env[plainHTTPPortVariable]} {
		if body := probeBody(t, "http://127.0.0.1:"+port+"/healthz"); body != "ok" {
			t.Errorf("the proxy on %s answers %q", port, body)
		}
	}
	if _, err := strconv.Atoi(stack.Env[dispatchPortAVariable]); err != nil {
		t.Errorf("the stack names no %s: %v", dispatchPortAVariable, stack.Env)
	}
}

// A stop gives every process one grace from its SIGTERM, however many of them ignore that signal:
// two processes that trap it, each the leader of a process group of its own as startChild starts
// every process, are both killed once the grace has passed, and the stop returns then, not a grace
// later for each.
func TestTheStopKillsEveryProcessThatIgnoresItsSIGTERM(t *testing.T) {
	t.Parallel()
	const grace = 2 * time.Second
	l := &launcher{stderr: &syncWriter{to: io.Discard}}
	st := &stack{}
	var children []*child
	for _, service := range []string{serviceDispatchA, serviceDispatchB} {
		process, err := l.startChild(st, childSpec{service: service, path: "/bin/sh", args: []string{"-c", `trap "" TERM; echo trapped; sleep 600`}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			select {
			case <-process.exited:
			default:
				_ = syscall.Kill(-process.cmd.Process.Pid, syscall.SIGKILL)
			}
		})
		children = append(children, process)
	}
	for _, process := range children {
		// A SIGTERM before the trap would end the shell by itself.
		testwait.Eventually(t, process.what+" to trap SIGTERM", func() bool { return strings.Contains(process.tail.String(), "trapped") })
	}
	began := time.Now()
	testwait.Returns(t, "the stop of two processes that ignore SIGTERM", func() { stopChildren(children, grace) })
	took := time.Since(began)
	for _, process := range children {
		if how := process.how(); how != "signal: killed" {
			t.Errorf("%s ended %q, not by the stop's SIGKILL", process.what, how)
		}
	}
	if took < grace || took >= 2*grace {
		t.Errorf("the stop took %s, not the one grace of %s both processes share and their SIGKILL after it", took, grace)
	}
}
