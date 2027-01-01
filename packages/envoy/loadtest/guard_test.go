package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func isolatePG(t *testing.T) {
	t.Helper()
	for _, name := range []string{
		"PGHOST", "PGPORT", "PGDATABASE", "PGUSER", "PGPASSWORD", "PGSERVICE", "PGSERVICEFILE",
		"PGSSLMODE", "PGSSLKEY", "PGSSLCERT", "PGSSLROOTCERT", "PGSSLPASSWORD",
	} {
		t.Setenv(name, "")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PGPASSFILE", filepath.Join(home, "absent.pgpass"))
}

func testStack() *stackFile {
	return &stackFile{
		Name: "loadtest-abc", DispatchToken: "agent-secret", ListenerToken: "listener-secret",
		Ports: stackPorts{Postgres: 15432, Proxy: 15433, ProxyStats: 15434, NATS: 14222, NATSMonitor: 18222, Listener: 19120, Dispatch: 18777, Pprof: 16061, Metrics: 16062},
		PIDs:  stackPIDs{Postgres: 11, Dispatch: 12},
	}
}

func TestGuardRefusesAFlagThatDiffersFromTheStack(t *testing.T) {
	cases := map[string]endpointFlags{
		"-token-file":          {token: "some-other-token"},
		"-listener-token-file": {listenerToken: "some-other-token"},
	}
	for flag, flags := range cases {
		_, err := resolveEndpoints(flags, testStack())
		var foreign *foreignFlagError
		if !errors.As(err, &foreign) {
			t.Fatalf("%s: not refused as a foreign flag: %v", flag, err)
		}
		if foreign.Flag != flag {
			t.Errorf("refusal names %s, want %s", foreign.Flag, flag)
		}
	}
}

func TestGuardTakesEndpointsFromTheStack(t *testing.T) {
	isolatePG(t)
	e, err := resolveEndpoints(endpointFlags{url: "http://127.0.0.1:18777/", metrics: "http://127.0.0.1:16062/"}, testStack())
	if err != nil {
		t.Fatalf("a flag equal to the stack's value was refused: %v", err)
	}
	if e.dispatch != "http://127.0.0.1:18777" || e.pg != "postgres://postgres@127.0.0.1:15432/dispatch?sslmode=disable" ||
		e.listenerToken != "listener-secret" || e.natsServerName != "loadtest-abc" || e.metrics != "http://127.0.0.1:16062" {
		t.Fatalf("endpoints %+v do not come from the stack", e)
	}
	if e.pids["postgres"] != 11 || e.pids["dispatch"] != 12 {
		t.Fatalf("pids %v, want the stack's", e.pids)
	}
	if got := redactEndpoint("-pg", e.pg); got != "postgres://127.0.0.1:15432/dispatch" {
		t.Fatalf("the stack's -pg recorded as %q, want its host, port and database", got)
	}
	if e.proxyStats != "http://127.0.0.1:15434" {
		t.Fatalf("proxy stats %q, want the stack's proxy_stats port", e.proxyStats)
	}
}

func foreignFlags() endpointFlags {
	return endpointFlags{
		url: "http://dispatch.example:8080/", listener: "http://listener.example:9120", nats: "nats://nats.example:4222",
		natsMon: "http://nats.example:8222", pprof: "http://dispatch.example:6061", pg: "postgres://postgres@db.example:5432/dispatch",
		token: "cluster-agent-token", listenerToken: "cluster-listener-token", allowForeign: true,
	}
}

func TestGuardAllowForeignRefusesAMissingFlag(t *testing.T) {
	unsetters := map[string]func(*endpointFlags){
		"-token-file":          func(f *endpointFlags) { f.token = "" },
		"-listener-token-file": func(f *endpointFlags) { f.listenerToken = "" },
	}
	for flag, unset := range unsetters {
		for _, st := range []*stackFile{testStack(), nil} {
			flags := foreignFlags()
			unset(&flags)
			_, err := resolveEndpoints(flags, st)
			var missing *missingForeignFlagError
			if !errors.As(err, &missing) {
				t.Fatalf("%s left empty (stack.json present: %t): not refused as a missing flag: %v", flag, st != nil, err)
			}
			if missing.Flag != flag {
				t.Errorf("refusal names %s, want %s", missing.Flag, flag)
			}
		}
	}
}

func credentialFileAt(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func credentialFiles(t *testing.T) endpointFlags {
	t.Helper()
	f := foreignFlags()
	f.token, f.listenerToken, f.pg = "", "", ""
	f.tokenFile = credentialFileAt(t, "token", "cluster-agent-token\n")
	f.listenerTokenFile = credentialFileAt(t, "listener-token", "cluster-listener-token \t\n")
	f.pgFile = credentialFileAt(t, "pg", "postgres://postgres:pw@db.example:5432/dispatch\n\n")
	return f
}

func TestGuardReadsCredentialFiles(t *testing.T) {
	isolatePG(t)
	e, err := resolveEndpoints(credentialFiles(t), testStack())
	if err != nil {
		t.Fatalf("a foreign run given its three credentials as files was refused: %v", err)
	}
	if e.token != "cluster-agent-token" || e.listenerToken != "cluster-listener-token" ||
		e.pg != "postgres://postgres:pw@db.example:5432/dispatch" {
		t.Fatalf("endpoints %+v: want each credential its file's content, trailing white space trimmed", e)
	}
}

func TestGuardRefusesBothCredentialForms(t *testing.T) {
	isolatePG(t)
	flags := credentialFiles(t)
	flags.pg = "postgres://postgres:pw@db.example:5432/dispatch"
	_, err := resolveEndpoints(flags, testStack())
	var both *bothCredentialFormsError
	if !errors.As(err, &both) {
		t.Fatalf("-pg given with its file too: not refused as one credential in two forms: %v", err)
	}
	if both.Flag != "-pg" || both.FileFlag != "-pg-file" {
		t.Errorf("refusal names %s and %s, want -pg and -pg-file", both.Flag, both.FileFlag)
	}
}

func TestGuardRefusesAnUnusableCredentialFile(t *testing.T) {
	isolatePG(t)
	absent := filepath.Join(t.TempDir(), "absent-credential")
	setters := map[string]func(*endpointFlags){
		"-token-file":          func(f *endpointFlags) { f.tokenFile = absent },
		"-listener-token-file": func(f *endpointFlags) { f.listenerTokenFile = absent },
		"-pg-file":             func(f *endpointFlags) { f.pgFile = absent },
	}
	for flag, set := range setters {
		flags := credentialFiles(t)
		set(&flags)
		_, err := resolveEndpoints(flags, testStack())
		if err == nil || !strings.Contains(err.Error(), flag) || !strings.Contains(err.Error(), absent) {
			t.Errorf("%s naming a file that is not there: refusal %v, want one naming the flag and the path", flag, err)
		}
	}
	empty := filepath.Join(t.TempDir(), "empty-credential")
	if err := os.WriteFile(empty, []byte("\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	flags := credentialFiles(t)
	flags.tokenFile = empty
	_, err := resolveEndpoints(flags, testStack())
	if err == nil || !strings.Contains(err.Error(), "-token-file") || !strings.Contains(err.Error(), empty) {
		t.Errorf("an empty -token-file: refusal %v, want one naming the flag and the path", err)
	}
}

func TestGuardPrintsNoURLPassword(t *testing.T) {
	isolatePG(t)
	const password = "url-password-51d2"
	flags := foreignFlags()
	flags.pg = "host=db.example user=postgres password=" + password
	if _, err := resolveEndpoints(flags, testStack()); err == nil || !strings.Contains(err.Error(), "-pg") || strings.Contains(err.Error(), password) {
		t.Fatalf("a -pg that is not a URL: refusal %v, want one naming -pg without its password", err)
	}
	for _, pg := range []string{"POSTGRES://u:pw-frag1@h/db", "pg://u:pw-frag2@h/db", "postgres://u:pw-frag3@h:notaport/db"} {
		flags := foreignFlags()
		flags.pg = pg
		_, err := resolveEndpoints(flags, testStack())
		if err == nil || !strings.Contains(err.Error(), "-pg") {
			t.Errorf("-pg %q: refusal %v, want one naming -pg", pg, err)
			continue
		}
		for _, part := range []string{"pw-frag", "u:", "@h", "notaport", "parse"} {
			if strings.Contains(err.Error(), part) {
				t.Errorf("-pg %q: refusal %q holds %q", pg, err, part)
			}
		}
	}
	flags = foreignFlags()
	flags.nats = "nats://tok@127.0.0.1:3,nats://u:" + password + "@127.0.0.1:4"
	if _, err := resolveEndpoints(flags, testStack()); err != nil {
		t.Fatalf("a -nats server list: refused %v, want it accepted", err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	withPassword := strings.Replace(srv.URL, "://", "://loadgen:"+password+"@", 1)
	host := strings.TrimPrefix(srv.URL, "http://")
	for _, e := range []endpoints{
		{natsMon: withPassword, natsServerName: "loadtest-abc"},
		{dispatch: withPassword},
	} {
		err := checkStack(context.Background(), e)
		if err == nil || strings.Contains(err.Error(), password) || strings.Contains(err.Error(), "loadgen") || !strings.Contains(err.Error(), host) {
			t.Errorf("guard check against %+v: error %v, want one naming the endpoint's host without its userinfo", e, err)
		}
	}
}

func TestGuardTakesAListenerThatHoldsTheStacksTokenAlone(t *testing.T) {
	t.Parallel()
	const token, password = "stack-listener-token", "url-password-77aa"
	for _, row := range []struct {
		name    string
		takes   func(bearer string) bool
		refusal int
		want    string
	}{
		{"it takes the stack's token alone", func(bearer string) bool { return bearer == "Bearer "+token }, http.StatusUnauthorized, ""},
		{"it refuses the stack's token", func(string) bool { return false }, http.StatusUnauthorized, "/v1/sessions with the stack's listener token answered 401 not this one"},
		{"it takes any token", func(string) bool { return true }, http.StatusUnauthorized, "/v1/sessions answers 200 to a token that is not the stack's"},
		{"it is unavailable when the other token comes", func(bearer string) bool { return bearer == "Bearer "+token }, http.StatusServiceUnavailable, "/v1/sessions answered 503 to a token that is not the stack's, want 401"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/v1/sessions" && !row.takes(r.Header.Get("Authorization")) {
					http.Error(w, "not this one", row.refusal)
					return
				}
				_, _ = w.Write([]byte(`[]`))
			}))
			t.Cleanup(srv.Close)
			err := checkStack(t.Context(), endpoints{dispatch: srv.URL, listenerToken: token,
				listener: strings.Replace(srv.URL, "://", "://loadgen:"+password+"@", 1)})
			if row.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), row.want) || strings.Contains(err.Error(), password) {
				t.Errorf("guard check: error %v, want one saying %q without the URL's password", err, row.want)
			}
		})
	}
}

func TestACredentialOnTheCommandLineIsRefused(t *testing.T) {
	isolatePG(t)
	t.Setenv("LOADTEST_ROOT", t.TempDir())
	const secret = "argv-secret-7d1f"
	tokenFile := credentialFileAt(t, "dispatch-token", "agent-token\n")
	listenerFile := credentialFileAt(t, "listener-token", "listener-token\n")
	foreign := func(extra ...string) []string {
		return append([]string{
			"-allow-foreign", "-url", "http://127.0.0.1:1", "-listener", "http://127.0.0.1:1", "-nats", "nats://127.0.0.1:1",
			"-nats-mon", "http://127.0.0.1:1", "-pprof", "http://127.0.0.1:1", "-pg", "postgres://postgres@127.0.0.1:1/dispatch",
		}, extra...)
	}
	run := func(extra ...string) []string {
		return foreign(append([]string{"-events", "0", "-sessions", "1", "-requests", "0", "-out", t.TempDir()}, extra...)...)
	}
	stubEmbed := func(args []string) error {
		_, err := stubEmbedArgs(args)
		return err
	}
	for _, c := range []struct {
		command        string
		run            func([]string) error
		args           []string
		flag, fileFlag string
	}{
		{"run", runLoad, run("-token", secret, "-listener-token-file", listenerFile), "-token", "-token-file"},
		{"run", runLoad, run("-token="+secret, "-listener-token-file", listenerFile), "-token", "-token-file"},
		{"run", runLoad, run("-token", secret, "-token-file", tokenFile, "-listener-token-file", listenerFile), "-token", "-token-file"},
		{"run", runLoad, run("-token-file", tokenFile, "--listener-token", secret), "-listener-token", "-listener-token-file"},
		{"seed", runSeed, foreign("-token", secret, "-listener-token-file", listenerFile), "-token", "-token-file"},
		{"seed-refs", runSeedRefs, foreign("-token-file", tokenFile, "-listener-token="+secret), "-listener-token", "-listener-token-file"},
		{"seed-finish", runSeedFinish, []string{"-pg", "postgres://postgres@127.0.0.1:1/dispatch", "-url", "http://127.0.0.1:1", "-token", secret}, "-token", "-token-file"},
		{"stub-embed", stubEmbed, []string{"-key", secret}, "-key", "-key-file"},
		{"stub-embed", stubEmbed, []string{"-key=" + secret, "-listen", ""}, "-key", "-key-file"},
		{"run", runLoad, run("-token-file", tokenFile, "-listener-token-file", listenerFile, "stray", "-token", secret), "-token", "-token-file"},
		{"replay-checksum", runReplayChecksum, []string{"--", "--listener-token=" + secret}, "-listener-token", "-listener-token-file"},
		{"replay-check-seed", runReplayCheckSeed, []string{"stray", "-token"}, "-token", "-token-file"},
		{"stub-embed", stubEmbed, []string{"-key-file", filepath.Join(t.TempDir(), "absent"), "--", "-key", secret}, "-key", "-key-file"},
	} {
		err := c.run(c.args)
		var removed *removedFlagError
		if !errors.As(err, &removed) || removed.Flag != c.flag || removed.FileFlag != c.fileFlag {
			t.Errorf("loadgen %s %q: error %v, want %s refused naming %s", c.command, c.args, err, c.flag, c.fileFlag)
			continue
		}
		if msg := err.Error(); !strings.Contains(msg, c.fileFlag) || strings.Contains(msg, secret) {
			t.Errorf("loadgen %s %q: refusal %q, want one naming %s and holding nothing of the value", c.command, c.args, msg, c.fileFlag)
		}
	}
}

func TestACommandLineSecretIsRefusedBeforeAnyOtherInput(t *testing.T) {
	isolatePG(t)
	t.Setenv("LOADTEST_ROOT", t.TempDir())
	const secret = "argv-secret-3b9e"
	absent := filepath.Join(t.TempDir(), "absent")
	for _, c := range []struct {
		command string
		run     func([]string) error
		args    []string
	}{
		{"loop-seed-write", runLoopSeedWrite, []string{"-token", secret, "-plan", absent}},
		{"loop-seed-write", runLoopSeedWrite, []string{"-pg", "postgres://u:" + secret + "@h/db", "-plan", absent}},
		{"replay-check-seed", runReplayCheckSeed, []string{"-listener-token", secret, "-bundle", absent}},
		{"replay-seed", runReplaySeed, []string{"-token", secret, "-bundle", absent}},
		{"replay-checksum", runReplayChecksum, []string{"-token", secret}},
		{"replay-logical-dump", runReplayLogicalDump, []string{"-token", secret}},
		{"refs-fetch", runRefsFetch, []string{"-listener-token", secret}},
		{"pg-size", runPGSize, []string{"-pg", "postgres://u:" + secret + "@h/db"}},
		{"loop-seed-check", runLoopSeedCheck, []string{"-pg", "postgres://u:" + secret + "@h/db"}},
		{"stub-embed", runStubEmbed, []string{"-key", secret, "-listen", ""}},
	} {
		err := c.run(c.args)
		var removed *removedFlagError
		var password *pgPasswordError
		if !errors.As(err, &removed) && !errors.As(err, &password) {
			t.Errorf("loadgen %s %q: error %v, want the secret refused before any other input", c.command, c.args, err)
			continue
		}
		if strings.Contains(err.Error(), secret) {
			t.Errorf("loadgen %s %q: refusal %q holds the value", c.command, c.args, err)
		}
	}
	fifo := filepath.Join(t.TempDir(), "blocked-ca.fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	blocking := "host=127.0.0.1 port=1 user=postgres sslmode=verify-full sslrootcert='" +
		strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(fifo) + "'"
	for _, args := range [][]string{
		{"-token", secret, "-pg", blocking},
		{"-pg", blocking + " password=" + secret},
	} {
		done := make(chan error, 1)
		go func() { done <- runSeedFinish(args) }()
		err := testwait.Receive(t, fmt.Sprintf("loadgen seed-finish %q, with %s for its sslrootcert and the secret in its argv,", args, fifo), done)
		var removed *removedFlagError
		var password *pgPasswordError
		if !errors.As(err, &removed) && !errors.As(err, &password) {
			t.Errorf("loadgen seed-finish %q: error %v, want the secret refused", args, err)
		}
	}
}

func TestTheTokenFilesAreRead(t *testing.T) {
	isolatePG(t)
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var ef endpointFlags
	ef.register(fs)
	err := parseArgs(fs, []string{
		"-allow-foreign", "-url", "http://dispatch.example:8080", "-listener", "http://listener.example:9120",
		"-nats", "nats://nats.example:4222", "-nats-mon", "http://nats.example:8222", "-pprof", "http://dispatch.example:6061",
		"-pg", "postgres://postgres@db.example:5432/dispatch",
		"-token-file", credentialFileAt(t, "dispatch-token", "cluster-agent-token\n"),
		"-listener-token-file", credentialFileAt(t, "listener-token", "cluster-listener-token \t\n"),
	})
	if err != nil {
		t.Fatal(err)
	}
	e, err := resolveEndpoints(ef, nil)
	if err != nil {
		t.Fatalf("a foreign run given its tokens as files was refused: %v", err)
	}
	if e.token != "cluster-agent-token" || e.listenerToken != "cluster-listener-token" {
		t.Fatalf("token %q and listener token %q: want each its file's content, trailing white space trimmed", e.token, e.listenerToken)
	}
}

func TestAPostgresPasswordOnTheCommandLineIsRefused(t *testing.T) {
	isolatePG(t)
	const frag = "pw-frag"
	pgOnce := func(pg string) []string { return []string{"-pg", pg} }
	withPassword := [][]string{
		pgOnce("postgres://postgres:" + frag + "1@db.example:5432/dispatch"),
		pgOnce("postgresql://db.example/dispatch?sslmode=disable&password=" + frag + "2"),
		pgOnce("postgres://db.example/dispatch?pass%77ord=" + frag + "3"),
		pgOnce("postgres://u:#" + frag + "4@db.example/dispatch"),
		pgOnce("postgres://db.example/dispatch?sslpassword=" + frag + "5"),
		pgOnce("host=db.example user=postgres password=" + frag + "6"),
		{"-pg", "postgres://postgres:" + frag + "7@db.example/dispatch", "-pg", "postgres://postgres@db.example/dispatch"},
		pgOnce("host=db.example user=postgres password = '" + frag + "8' sslmode=invalid"),
		pgOnce("host=db.example user=postgres password\v=" + frag + "9"),
		pgOnce("host=db.example user=postgres sslpassword\v=" + frag + "10"),
		{"stray", "-pg", "postgres://postgres:" + frag + "11@db.example/dispatch"},
		{"--", "--pg=host=db.example password=" + frag + "12"},
	}
	withoutPassword := []string{
		"postgres://postgres@127.0.0.1:15432/dispatch?sslmode=disable",
		"postgres://db1.example,db2.example:5433/dispatch?application_name=loadgen&target_session_attrs=read-write",
		"postgresql://u@[::1]:5432/dispatch?ssl=true",
	}
	tokenFiles := []string{
		"-token-file", credentialFileAt(t, "dispatch-token", "cluster-agent-token\n"),
		"-listener-token-file", credentialFileAt(t, "listener-token", "cluster-listener-token\n"),
	}
	commands := map[string]func(pg []string) error{
		"run": func(pg []string) error {
			fs := flag.NewFlagSet("run", flag.ContinueOnError)
			fs.SetOutput(io.Discard)
			var ef endpointFlags
			ef.register(fs)
			args := append([]string{
				"-allow-foreign", "-url", "http://dispatch.example:8080", "-listener", "http://listener.example:9120",
				"-nats", "nats://nats.example:4222", "-nats-mon", "http://nats.example:8222", "-pprof", "http://dispatch.example:6061",
			}, tokenFiles...)
			if err := parseArgs(fs, append(args, pg...)); err != nil {
				return err
			}
			_, err := resolveEndpoints(ef, nil)
			return err
		},
		"seed-finish": func(pg []string) error {
			_, err := seedFinishResolve(t, pg...)
			return err
		},
		"loop-seed-check": func(pg []string) error {
			_, err := loopSeedCheckResolve(t, append([]string{"-plan", "loopseed.plan.json"}, pg...)...)
			return err
		},
		"loop-seed-export": func(pg []string) error {
			_, err := loopSeedExportResolve(t, append([]string{"-plan", "loopseed.plan.json"}, pg...)...)
			return err
		},
		"pg-statements": func(pg []string) error {
			return runPGStatements(append([]string{"-step", t.TempDir(), "-interval", "0"}, pg...))
		},
		"pg-size": func(pg []string) error {
			return runPGSize(append([]string{"-step", t.TempDir(), "-phase", "neither"}, pg...))
		},
	}
	for command, resolve := range commands {
		for _, pg := range withPassword {
			err := resolve(pg)
			var password *pgPasswordError
			if !errors.As(err, &password) {
				t.Errorf("loadgen %s %q: error %v, want the password refused", command, pg, err)
				continue
			}
			if msg := err.Error(); !strings.Contains(msg, "-pg-file") || strings.Contains(msg, frag) {
				t.Errorf("loadgen %s %q: refusal %q, want one naming -pg-file and holding nothing of the value", command, pg, msg)
			}
		}
		for _, pg := range withoutPassword {
			var password *pgPasswordError
			if err := resolve(pgOnce(pg)); errors.As(err, &password) {
				t.Errorf("loadgen %s -pg %q: refused %v, want a URL with no password taken", command, pg, err)
			}
		}
	}
}

func TestForeignCommandsRequireTheirOwnPersonalTokenPaths(t *testing.T) {
	isolatePG(t)
	for _, mode := range []string{"allow-foreign", "other-stack", "symlink-to-other-stack", "nested-stack", "other-file-in-root"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			t.Setenv("LOADTEST_ROOT", root)
			var requests atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				requests.Add(1)
				w.WriteHeader(http.StatusForbidden)
			}))
			defer srv.Close()
			stack := testStack()
			port, err := strconv.Atoi(strings.TrimPrefix(srv.URL, "http://127.0.0.1:"))
			if err != nil {
				t.Fatal(err)
			}
			stack.Ports.Dispatch, stack.Ports.Listener, stack.Ports.NATSMonitor = port, port, port
			stackPath := filepath.Join(t.TempDir(), "stack.json")
			args := []string{"-stack", stackPath}
			switch mode {
			case "allow-foreign":
				args = []string{"-allow-foreign", "-url", srv.URL, "-listener", srv.URL,
					"-nats", "nats://127.0.0.1:1", "-nats-mon", srv.URL, "-pprof", srv.URL,
					"-pg", "postgres://postgres@127.0.0.1:1/dispatch?sslmode=disable",
					"-token-file", credentialFileAt(t, "shared", "synthetic-shared"),
					"-listener-token-file", credentialFileAt(t, "listener", "synthetic-listener")}
			case "symlink-to-other-stack":
				link := filepath.Join(root, "stack.json")
				if err := os.Symlink(stackPath, link); err != nil {
					t.Fatal(err)
				}
				args = []string{"-stack", link}
			case "nested-stack":
				stackPath = filepath.Join(root, "nested", "stack.json")
				if err := os.Mkdir(filepath.Dir(stackPath), 0o755); err != nil {
					t.Fatal(err)
				}
				args = []string{"-stack", stackPath}
			case "other-file-in-root":
				stackPath = filepath.Join(root, "other-stack.json")
				args = []string{"-stack", stackPath}
			}
			writeFixtureJSON(t, stackPath, stack)
			seed := filepath.Join(root, "seed.json")
			writeFixtureJSON(t, seed, conditionalFixtureSeed())
			mix := credentialFileAt(t, "routes.txt", "1 cli token GET /api/v2/me\n")
			localTokens := filepath.Join(root, tokensFileName)
			if err := os.WriteFile(localTokens, []byte("not a tokens file"), 0o600); err != nil {
				t.Fatal(err)
			}
			watch := watchPersonalTokenFile(t, localTokens)
			for _, command := range []struct {
				name string
				run  func([]string) error
				args []string
				flag string
			}{
				{"run", runLoad, []string{"-events", "0", "-requests", "1", "-sessions", "1", "-out", filepath.Join(root, "out"),
					"-seed", seed, "-route-mix", mix}, "-tokens"},
				{"probe", runProbe, []string{"-seed", seed}, "-tokens"},
				{"seed-lists", runSeedLists, nil, "-tokens-out"},
				{"seed-tokens", runSeedTokens, nil, "-tokens-out"},
			} {
				t.Run(command.name, func(t *testing.T) {
					err := command.run(append(append([]string{}, args...), command.args...))
					if err == nil || !strings.Contains(err.Error(), command.flag) || strings.Contains(err.Error(), localTokens) {
						t.Errorf("omitted personal-token path: error %v, want %s required before the implicit file is read", err, command.flag)
					}
					if got := requests.Load(); got != 0 {
						t.Errorf("omitted personal-token path sent %d foreign requests", got)
					}
					if watch != nil {
						if opened, err := watch.Opened(); opened || err != nil {
							t.Errorf("implicit personal-token file was opened: %t, error %v", opened, err)
						}
					}
					content, err := os.ReadFile(localTokens)
					if err != nil || string(content) != "not a tokens file" {
						t.Errorf("implicit personal-token file changed: read error %v", err)
					}
					if watch != nil {
						if opened, err := watch.Opened(); !opened || err != nil {
							t.Errorf("file-open observer missed its control read: opened %t, error %v", opened, err)
						}
					}
				})
			}
		})
	}
}

func TestPersonalTokenPathDefaultsFollowTheResolvedLocalStack(t *testing.T) {
	isolatePG(t)
	root := t.TempDir()
	t.Setenv("LOADTEST_ROOT", root)
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()
	port, err := strconv.Atoi(strings.TrimPrefix(srv.URL, "http://127.0.0.1:"))
	if err != nil {
		t.Fatal(err)
	}
	stack := testStack()
	stack.Ports.Dispatch, stack.Ports.Listener, stack.Ports.NATSMonitor = port, port, port
	stackPath := filepath.Join(root, "stack.json")
	writeFixtureJSON(t, stackPath, stack)
	localLink := filepath.Join(t.TempDir(), "local-stack.json")
	if err := os.Symlink(stackPath, localLink); err != nil {
		t.Fatal(err)
	}
	rootLink := filepath.Join(t.TempDir(), "root")
	if err := os.Symlink(root, rootLink); err != nil {
		t.Fatal(err)
	}
	seed := filepath.Join(root, "seed.json")
	writeFixtureJSON(t, seed, conditionalFixtureSeed())
	tokens := personTokens{}
	for n := range routePeople {
		tokens[fmt.Sprintf("person-%d", n)] = fmt.Sprintf("synthetic-person-%d", n)
	}
	if err := writeTokens(filepath.Join(root, tokensFileName), tokens); err != nil {
		t.Fatal(err)
	}
	explicit := credentialFileAt(t, "explicit-tokens.json", "")
	raw, err := json.Marshal(tokens)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(explicit, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	tokenMix := credentialFileAt(t, "token-routes.txt", "1 cli token GET /api/v2/me\n")
	plainMix := credentialFileAt(t, "plain-routes.txt", "1 pod agent GET /api/v2/projects\n")
	foreign := []string{"-allow-foreign", "-url", srv.URL, "-listener", srv.URL,
		"-nats", "nats://127.0.0.1:1", "-nats-mon", srv.URL, "-pprof", srv.URL,
		"-pg", "postgres://postgres@127.0.0.1:1/dispatch?sslmode=disable",
		"-token-file", credentialFileAt(t, "shared", "synthetic-shared"),
		"-listener-token-file", credentialFileAt(t, "listener", "synthetic-listener")}
	for _, command := range []struct {
		name string
		run  func([]string) error
		args []string
	}{
		{"local-run", runLoad, []string{"-route-mix", tokenMix}},
		{"resolved-local-run", runLoad, []string{"-stack", localLink, "-route-mix", tokenMix}},
		{"explicit-foreign-run", runLoad, append(append([]string{}, foreign...), "-route-mix", tokenMix, "-tokens", explicit)},
		{"foreign-without-token-routes", runLoad, append(append([]string{}, foreign...), "-route-mix", plainMix)},
		{"local-probe", runProbe, nil},
		{"resolved-local-probe", runProbe, []string{"-stack", localLink}},
		{"linked-root-probe", runProbe, []string{"-stack", stackPath}},
		{"explicit-foreign-probe", runProbe, append(append([]string{}, foreign...), "-tokens", explicit)},
		{"explicit-foreign-seed", runSeedLists, append(append([]string{}, foreign...), "-tokens-out", filepath.Join(root, "foreign-tokens.json"))},
	} {
		t.Run(command.name, func(t *testing.T) {
			if command.name == "linked-root-probe" {
				t.Setenv("LOADTEST_ROOT", rootLink)
			}
			args := append([]string{}, command.args...)
			if strings.HasSuffix(command.name, "run") || command.name == "foreign-without-token-routes" {
				args = append(args, "-events", "0", "-requests", "1", "-sessions", "1", "-out", filepath.Join(root, command.name))
			}
			if command.name != "explicit-foreign-seed" {
				args = append(args, "-seed", seed)
			}
			before := requests.Load()
			err := command.run(args)
			if err == nil || !strings.Contains(err.Error(), "guard:") || requests.Load() <= before {
				t.Errorf("valid personal-token selection did not reach the endpoint guard: error %v, requests %d -> %d", err, before, requests.Load())
			}
		})
	}
}

type personalTokenFileWatch interface {
	Opened() (bool, error)
}
