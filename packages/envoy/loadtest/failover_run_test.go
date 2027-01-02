//go:build failover

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/procgroup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

const (
	failoverPostgresEnv  = "DISPATCH_TEST_POSTGRES"
	failoverTestInstance = "scratch-run"
	failoverTestEarlier  = "scratch-before"
	failoverTestProject  = "LGA"
	failoverTestListener = "listener-token-of-the-failover-test"
	failoverTestCommit   = "1111111111111111111111111111111111111111"
	failoverTestOutage   = 2 * time.Second
	failoverTestIssues   = 15
	failoverCleanupTime  = 5 * time.Second
	failoverStopWait     = time.Second
	failoverUnruledPath  = "/api/v2/issues/" + failoverTestProject + "-1/claim"
	failoverLoadgenEnv   = "FAILOVER_LOADGEN"
)

type localInstance struct {
	name, data, log, bin string
	port                 int
}

func failoverProgram(t *testing.T, name string) string {
	t.Helper()
	path := os.Getenv(name)
	if path == "" {
		t.Fatalf("%s must name the prebuilt test program", name)
	}
	if root := os.Getenv("TEST_SRCDIR"); root != "" {
		if !filepath.IsLocal(path) {
			t.Fatalf("%s must name a program within TEST_SRCDIR", name)
		}
		path = filepath.Join(root, path)
	}
	return path
}

func failoverContext(t *testing.T) context.Context {
	t.Helper()
	end, bounded := t.Deadline()
	if !bounded {
		t.Fatal("the failover test needs a test timeout")
	}
	ctx, cancel := context.WithDeadline(t.Context(), end.Add(-failoverCleanupTime))
	t.Cleanup(cancel)
	return ctx
}

func failoverCommand(t *testing.T, name string, args ...string) *exec.Cmd {
	t.Helper()
	command := exec.CommandContext(failoverContext(t), name, args...)
	procgroup.Prepare(command)
	command.WaitDelay = failoverStopWait
	return command
}

func postgresProgram(t *testing.T, env []string, name string, args ...string) {
	t.Helper()
	command := failoverCommand(t, filepath.Join(filepath.Dir(failoverProgram(t, failoverPostgresEnv)), name), args...)
	command.Env = append([]string{"PATH=" + os.Getenv("PATH"), "TZ=UTC"}, env...)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("%s: %v\n%s", name, err, output)
	}
}

func freePort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	return listener.Addr().(*net.TCPAddr).Port
}

func (i localInstance) dsn(database string) string {
	return "postgres://postgres@" + net.JoinHostPort("127.0.0.1", strconv.Itoa(i.port)) + "/" + database + "?sslmode=disable"
}

func (i localInstance) startCommand() string {
	return shellWord(filepath.Join(i.bin, "pg_ctl")) + " -D " + shellWord(i.data) + " -l " + shellWord(i.log) + " -w -t 10 -o '-p " + strconv.Itoa(i.port) + "' start"
}

func (i localInstance) stopCommand(mode string) string {
	return shellWord(filepath.Join(i.bin, "pg_ctl")) + " -D " + shellWord(i.data) + " -m " + mode + " -w -t 10 stop"
}

func shellWord(text string) string {
	return "'" + strings.ReplaceAll(text, "'", "'\"'\"'") + "'"
}

func shell(t *testing.T, script string) {
	t.Helper()
	if output, err := failoverCommand(t, "sh", "-c", script).CombinedOutput(); err != nil {
		t.Fatalf("%s: %v\n%s", script, err, output)
	}
}

func (i localInstance) start(t *testing.T) {
	t.Helper()
	shell(t, i.startCommand())
	t.Cleanup(func() {
		if t.Failed() {
			written, _ := os.ReadFile(i.log)
			t.Logf("the end of %s's log:\n%s", i.name, written[max(0, len(written)-4000):])
		}
		ctx, cancel := context.WithTimeout(context.Background(), failoverStopWait)
		defer cancel()
		command := exec.CommandContext(ctx, filepath.Join(i.bin, "pg_ctl"), "-D", i.data, "-m", "immediate", "-w", "stop")
		if output, err := command.CombinedOutput(); err != nil {
			t.Errorf("stop %s: %v\n%s", i.name, err, output)
		}
	})
}

func startFailoverInstance(t *testing.T) localInstance {
	t.Helper()
	dir := t.TempDir()
	run := localInstance{name: failoverTestInstance, data: filepath.Join(dir, "run"), log: filepath.Join(dir, "run.log"), port: freePort(t),
		bin: filepath.Dir(failoverProgram(t, failoverPostgresEnv))}
	postgresProgram(t, nil, "initdb", "-D", run.data, "-U", "postgres", "--auth=trust", "--encoding=UTF8", "--locale=C", "--no-instructions", "--no-sync")
	settings, err := os.OpenFile(filepath.Join(run.data, "postgresql.conf"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(settings, "\nlisten_addresses = '127.0.0.1'\nunix_socket_directories = ''\nshared_preload_libraries = 'pg_textsearch'\n"+
		"max_connections = 300\nshared_buffers = 64MB\njit = off\ndynamic_shared_memory_type = mmap\npg_textsearch.compress_segments = off\nfsync = off\nfull_page_writes = off\n"); err != nil {
		t.Fatal(err)
	}
	if err := settings.Close(); err != nil {
		t.Fatal(err)
	}
	run.start(t)
	postgresProgram(t, nil, "createdb", "--maintenance-db", run.dsn("postgres"), failoverDatabase)
	return run
}

func copyFailoverInstance(t *testing.T, run localInstance) localInstance {
	t.Helper()
	earlier := localInstance{name: failoverTestEarlier, data: filepath.Join(filepath.Dir(run.data), "before"), log: filepath.Join(filepath.Dir(run.data), "before.log"),
		port: freePort(t), bin: run.bin}
	shell(t, run.stopCommand("fast"))
	if err := os.CopyFS(earlier.data, os.DirFS(run.data)); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(earlier.data, 0o700); err != nil {
		t.Fatal(err)
	}
	shell(t, run.startCommand())
	earlier.start(t)
	return earlier
}

func seedFailoverInstance(t *testing.T, instance localInstance, phase func(string)) ([]string, copyRecord) {
	t.Helper()
	ctx := testwait.Context(t)
	database, err := store.Open(ctx, instance.dsn(failoverDatabase))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Pool.Close()
	if err := database.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	phase("migrations")
	handler, stop := newStoppableAgentTestServer(t, database, func(*dispatchapi.DepsInput) {})
	defer stop()
	server := httptest.NewServer(handler)
	defer server.Close()
	a := newAPI(server.URL, mixAgentToken, 1)
	defer a.client.CloseIdleConnections()
	if res := a.call(ctx, http.MethodPost, "/api/v1/projects", who{person: seedPerson}, map[string]any{"key": failoverTestProject, "name": "Failover drill"}); !res.ok() {
		t.Fatalf("create the drill's project: %d %s %v", res.status, res.body, res.err)
	}
	var keys []string
	for number := range failoverTestIssues {
		res := a.call(ctx, http.MethodPost, "/api/v1/issues", who{}, map[string]any{
			"project": failoverTestProject, "title": fmt.Sprintf("Failover drill issue %d", number), "spec": "A small document for the failover drill.\n",
			"force": true, "actor": sessionActor("ses-failover-seed"),
		})
		var issue struct {
			Key string `json:"key"`
		}
		if !res.ok() || json.Unmarshal(res.body, &issue) != nil || issue.Key == "" {
			t.Fatalf("create drill issue %d: %d %s %v", number, res.status, res.body, res.err)
		}
		keys = append(keys, issue.Key)
	}
	phase("API seed")
	return keys, copyRecord{Schema: copySchema, Multiple: 1, Source: copySource{Kind: copySourceSeed},
		ProjectSpans: []copyProjectSpan{{Project: failoverTestProject, Issues: len(keys)}}}
}

func failoverDrillMix(keys []string) mixDocument {
	route := func(method, path string, perSecond float64, spread ...mixKeySpread) mixRoute {
		r := readRoute(method, path, perSecond*mixDay.Seconds(), spread...)
		for hour := range r.RequestsPerHour {
			r.RequestsPerHour[hour] = perSecond * time.Hour.Seconds()
		}
		r.Peers.Credentials = map[string]mixCount{accesslog.KindSharedToken: {Requests: r.RequestsPerDay, Callers: 1}}
		return r
	}
	issues := spreadOf("key", keys)
	sessions := mixSessions{Day: mixSessionStat{Mean: 2, Peak: 2}}
	for hour := range sessions.Hours {
		sessions.Hours[hour] = sessions.Day
	}
	return mixDocument{Schema: mixSchema, FamiliesVersion: familiesVersion,
		Source:   mixSource{Complete: true, From: failoverTestStart.Add(-24 * time.Hour), To: failoverTestStart},
		Sessions: sessions,
		Routes: []mixRoute{
			route(http.MethodGet, "/api/v1/issues/{key}", 2, issues),
			route(http.MethodPost, "/api/v1/issues/{key}/comments", 4, issues),
			route(http.MethodPatch, "/api/v1/issues/{key}", 1, issues),
			route(http.MethodPost, "/api/v1/issues/{key}/asks", 1, issues),
			route(http.MethodPost, "/api/v1/issues/{key}/messages", 1, issues),
		}}
}

const failoverPersonalRoute = "/api/v1/me/issues/{key}/state"

// plantPerson gives the copy a person with an inbox and a comment, and the drill's mix the requests of a person: one that
// reads a person's nodes, whose key names the login as production's mix can, and one that writes as that person.
func plantPerson(t *testing.T, d failoverDrill, web string) {
	t.Helper()
	a := newAPI(web, mixAgentToken, 1)
	defer a.client.CloseIdleConnections()
	issue := failoverTestProject + "-1"
	if res := a.call(failoverContext(t), http.MethodPost, "/api/v1/issues/"+issue+"/comments", who{person: plantedLogin}, map[string]any{"body": "The queue drains."}); !res.ok() {
		t.Fatalf("comment as the planted person: %d %s %v", res.status, res.body, res.err)
	}
	runSQL(t, d.instance, `insert into user_threads (login, thread_id, kind, project_key, issue_key, read_through)
		values ('`+plantedLogin+`', gen_random_uuid(), 'comment', '`+failoverTestProject+`', '`+issue+`', now())`)
	path := filepath.Join(d.dir, "mix.json")
	text, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var mix mixDocument
	if err := json.Unmarshal(text, &mix); err != nil {
		t.Fatal(err)
	}
	for _, r := range []mixRoute{
		readRoute(http.MethodPut, failoverPersonalRoute, mixDay.Seconds(), spreadOf("key", []string{issue})),
		readRoute(http.MethodGet, "/api/v1/people/{login}/nodes", mixDay.Seconds(), spreadOf("login", []string{plantedLogin})),
	} {
		for hour := range r.RequestsPerHour {
			r.RequestsPerHour[hour] = time.Hour.Seconds()
		}
		r.CallerKinds = map[string]float64{mixPersonKind: r.RequestsPerDay}
		r.Peers.CallerKinds = map[string]mixCount{mixPersonKind: {Requests: r.RequestsPerDay, Callers: 1}}
		mix.Routes = append(mix.Routes, r)
	}
	d.asJSON(t, "mix.json", mix)
}

func startProxyStandIn(t *testing.T, instance localInstance) (address string, refuse func(time.Duration)) {
	t.Helper()
	var refusesUntil atomic.Int64
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			if time.Now().UnixNano() < refusesUntil.Load() {
				_ = client.Close()
				continue
			}
			go func() {
				defer client.Close()
				server, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(instance.port)))
				if err != nil {
					return
				}
				defer server.Close()
				ended := make(chan struct{}, 2)
				for _, way := range [][2]net.Conn{{client, server}, {server, client}} {
					go func() {
						_, _ = io.Copy(way[0], way[1])
						ended <- struct{}{}
					}()
				}
				<-ended
			}()
		}
	}()
	return listener.Addr().String(), func(lasts time.Duration) { refusesUntil.Store(time.Now().Add(lasts).UnixNano()) }
}

func startListenerStandIn(t *testing.T) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+failoverTestListener {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == listenerSessionsRoute {
			_, _ = io.WriteString(w, `{"sessions":[]}`)
			return
		}
		_, _ = io.WriteString(w, `{}`)
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func startFailoverDispatch(t *testing.T, databaseURL, natsURL string) (base string, served func()) {
	t.Helper()
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-dispatch", Target: "../cmd/dispatch", Flags: []string{"-tags", "testhooks", "-ldflags", "-X main.buildCommit=" + failoverTestCommit}})
	home := t.TempDir()
	port := cmdtest.HoldPort(t)
	server := exec.Command(binary)
	server.Dir = home
	server.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + home, "XDG_CONFIG_HOME=" + home, "XDG_DATA_HOME=" + home,
		"DATABASE_URL=" + databaseURL, "DISPATCH_AGENT_TOKEN=" + mixAgentToken,
		"DISPATCH_IDENTITY=header:X-Dispatch-User", "DISPATCH_IDENTITY_HEADER_TRUSTED=1",
		"DISPATCH_LISTEN_HOST=127.0.0.1", "DISPATCH_PORT=" + strconv.Itoa(port.Port), "DISPATCH_WEB_DIST=" + home,
		"NATS_URLS=" + natsURL, "DISPATCH_SIGNING_KEY=" + strings.Repeat("f", 64),
	}
	port.Pass(server, "DISPATCH_LISTEN_FD")
	process := cmdtest.Start(t, "envoy-dispatch", server)
	t.Cleanup(func() {
		if written := process.Output.String(); t.Failed() {
			t.Logf("the end of envoy-dispatch's output:\n%s", written[max(0, len(written)-8000):])
		}
	})
	base = "http://" + port.Addr
	return base, func() {
		t.Helper()
		testwait.Until(t, "envoy-dispatch to answer /healthz", func() (string, bool) {
			select {
			case <-process.Exited:
				t.Fatal("envoy-dispatch exited before it served")
			default:
			}
			response, err := http.Get(base + "/healthz")
			if err != nil {
				return err.Error(), false
			}
			_ = response.Body.Close()
			return response.Status, response.StatusCode == http.StatusOK
		})
	}
}

// An embedded bytes.Buffer would take the command's output by its own ReadFrom, past this Write.
type tailWatch struct {
	said bytes.Buffer
	tail func()
}

func (w *tailWatch) Write(text []byte) (int, error) {
	n, err := w.said.Write(text)
	if w.tail != nil && bytes.Contains(w.said.Bytes(), []byte("; the load goes on for ")) {
		w.tail()
		w.tail = nil
	}
	return n, err
}

func failoverLoadgen(t *testing.T, args ...string) (status int, stdout, stderr string) {
	t.Helper()
	return failoverLoadgenWithTail(t, nil, args...)
}

func failoverLoadgenWithTail(t *testing.T, tail func(), args ...string) (status int, stdout, stderr string) {
	t.Helper()
	command := failoverCommand(t, failoverProgram(t, failoverLoadgenEnv), args...)
	var out bytes.Buffer
	errs := tailWatch{tail: tail}
	command.Stdout, command.Stderr = &out, &errs
	err := command.Run()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatal(err)
	}
	return command.ProcessState.ExitCode(), out.String(), errs.said.String()
}

func readFailoverTestRecord(t *testing.T, dir string) *failoverRecord {
	t.Helper()
	record, err := readFailoverRecord(dir)
	if err != nil {
		t.Fatal(err)
	}
	return record
}

type failoverDrill struct {
	dir      string
	instance localInstance
	proxy    string
	refuse   func(time.Duration)
	target   []string
}

func newFailoverDrill(t *testing.T, instance localInstance, earlier string) failoverDrill {
	t.Helper()
	d := failoverDrill{dir: t.TempDir(), instance: instance}
	d.proxy, d.refuse = startProxyStandIn(t, instance)
	d.target = []string{"-instance", instance.name, "-instance-prefix", "scratch-", "-prod-address", "192.0.2.1", "-proxy-address", d.proxy,
		"-dsn-file", d.file(t, "dsn", instance.dsn(failoverDatabase)), "-earlier-instance", failoverTestEarlier, "-earlier-dsn-file", d.file(t, "earlier-dsn", earlier)}
	return d
}

func (d failoverDrill) file(t *testing.T, name, text string) string {
	t.Helper()
	path := filepath.Join(d.dir, name)
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func (d failoverDrill) behindProxy() string {
	return strings.Replace(d.instance.dsn(failoverDatabase), net.JoinHostPort("127.0.0.1", strconv.Itoa(d.instance.port)), d.proxy, 1)
}

func (d failoverDrill) run(t *testing.T, out string, webs []string, load ...string) []string {
	t.Helper()
	command := d.instance.stopCommand("immediate") + " && sleep " + strconv.Itoa(int(failoverTestOutage.Seconds())) + " && " + d.instance.startCommand() + " && " +
		`printf 'operation {"clock": "sqladmin.googleapis.com", "endTime": "%s", "instance": "` + d.instance.name + `", "operation": "op-1", "operationType": "FAILOVER"}\n' "$(date -u +%Y-%m-%dT%H:%M:%S.%NZ)"`
	return slices.Concat([]string{"failover", "-out", out}, d.target, []string{
		"-instance-file", d.file(t, "instance.json", `{"name":"`+d.instance.name+`","availabilityType":"REGIONAL","tier":"local","dataDiskSizeGb":1}`),
		"-web", "web-0=" + webs[0], "-web", "web-1=" + webs[1], "-failover-command", command, "-workers", "2", "-proxy-image", "stand-in",
		"-probe-every", "250ms", "-write-probe-every", "1s", "-lead", "100ms", "-tail", "4s", "-wait", "20s", "-probe-timeout", "3s", "-harness-commit", "the-tree-under-test",
		"-intake-merge", failoverNoIntakeMerge, "-intake-requirement", failoverTestIntakeRule,
		"--", "-source", sourceMix, "-out", filepath.Join(out, "load"), "-rate-multiple", "1", "-warmup", "1s", "-xact-interval", "0",
		"-url", webs[0], "-pg-file", d.file(t, "proxied-dsn", d.behindProxy()), "-token-file", d.file(t, "token", mixAgentToken)}, load)
}

//nolint:paralleltest // its target gives it the machine alone, as the drill's.
func TestAFailoverRunRefusesAnotherInstanceAndANeighbourDatabase(t *testing.T) {
	phase := failoverPhase(t)
	instance := startFailoverInstance(t)
	phase("database start")
	ctx := testwait.Context(t)
	d := newFailoverDrill(t, instance, localInstance{port: freePort(t)}.dsn(failoverDatabase))
	webs := []string{"http://127.0.0.1:1", "http://127.0.0.1:2"}
	refuse := func(args []string, want string) string {
		t.Helper()
		out := args[slices.Index(args, "-out")+1]
		status, _, said := failoverLoadgen(t, args...)
		if _, err := os.Stat(filepath.Join(out, journalAcknowledgedFile)); status != 1 || !strings.Contains(said, want) || !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("the run exited %d and its journal reads %v, want 1, no journal and %q; it said:\n%s", status, err, want, said)
		}
		return said
	}

	wrong := d.run(t, filepath.Join(d.dir, "wrong"), webs)
	wrong[slices.Index(wrong, "-instance")+1] = "production"
	t.Logf("a run on the instance production: exit 1: %s", refuse(wrong, `"production"`))
	phase("another instance")

	admin, err := pgx.Connect(ctx, instance.dsn("postgres"))
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(ctx)
	if _, err := admin.Exec(ctx, "create database loadtest_neighbour_one"); err != nil {
		t.Fatal(err)
	}
	beside := `instance ` + instance.name + ` holds the database "loadtest_neighbour_one"`
	t.Logf("a run beside a neighbour database: exit 1: %s", refuse(d.run(t, filepath.Join(d.dir, "beside"), webs), beside))
	if _, err := admin.Exec(ctx, "drop database loadtest_neighbour_one"); err != nil {
		t.Fatal(err)
	}
	if said := refuse(d.run(t, filepath.Join(d.dir, "alone"), webs), "the control's earlier copy"); strings.Contains(said, beside) {
		t.Errorf("without the neighbour database the run is still refused for it: %s", said)
	}
	phase("a neighbour database")
}

func (d failoverDrill) asJSON(t *testing.T, name string, value any) string {
	t.Helper()
	text, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return d.file(t, name, string(text))
}

func stageFailoverDrill(t *testing.T, phase func(string)) (d failoverDrill, earlier localInstance, webs, load []string) {
	t.Helper()
	instance := startFailoverInstance(t)
	phase("database start")
	keys, rec := seedFailoverInstance(t, instance, phase)
	earlier = copyFailoverInstance(t, instance)
	runSQL(t, earlier, "create database loadtest_neighbour_one")
	phase("earlier copy")
	d = newFailoverDrill(t, instance, earlier.dsn(failoverDatabase))
	hub, natsURL := testnats.Start(t)
	bustest.ProvisionStream(t, []string{natsURL}, testnatsstream.Settings{})
	phase("NATS start")
	webs = make([]string, 2)
	served := make([]func(), 2)
	for i := range webs {
		webs[i], served[i] = startFailoverDispatch(t, d.behindProxy(), natsURL)
	}
	for _, wait := range served {
		wait()
	}
	phase("Dispatch start")
	return d, earlier, webs, []string{"-allow-foreign", "-name", "failover", "-events", "0", "-requests", "0",
		"-mix", d.asJSON(t, "mix.json", failoverDrillMix(keys)), "-copy", d.asJSON(t, "copy.json", rec), "-session-multiple", "1",
		"-end-file-poll", "1s", "-grace", "1s", "-rng-seed", "1", "-box-busy-before", "0", "-listener", startListenerStandIn(t),
		"-listener-token-file", d.file(t, "listener-token", failoverTestListener), "-nats", natsURL, "-nats-mon", hub.MonitorURL(), "-pprof", webs[0]}
}

type scheduledDrill struct {
	status int
	record *failoverRecord
	report string
	saved  struct {
		Load struct {
			Schedule struct {
				Planned       time.Duration `json:"planned_ns"`
				PlannedMinute *int          `json:"planned_failover_minute"`
				MinutesSent   int           `json:"minutes_sent"`
				Failover      struct {
					Minute       int     `json:"minute"`
					Factor       float64 `json:"factor"`
					Acknowledged float64 `json:"acknowledged_writes_per_s"`
				} `json:"failover_minute"`
			} `json:"schedule"`
		} `json:"load"`
		Later []struct {
			Name        string    `json:"name"`
			Failed      int       `json:"failed_probes"`
			First       time.Time `json:"first"`
			FirstReason string    `json:"first_reason"`
			LastReason  string    `json:"last_reason"`
		} `json:"later_failures"`
	}
}

// Each of the schedule's other minutes counts 2 requests, and the drill's whole window lies in its
// first, which counts first.
func runScheduledDrill(t *testing.T, first int64, duration string, after func(localInstance) string, tail func(failoverDrill)) scheduledDrill {
	t.Helper()
	phase := failoverPhase(t)
	d, _, webs, load := stageFailoverDrill(t, phase)
	out := filepath.Join(d.dir, "out")
	args := d.run(t, out, webs, slices.Concat(load, []string{"-duration", duration, "-mix-hour", "06",
		"-schedule", d.asJSON(t, "schedule.json", scheduleOf(failoverTestStart.Add(-time.Hour), first))})...)
	args[slices.Index(args, "-failover-command")+1] += after(d.instance)
	var run scheduledDrill
	var said string
	run.status, run.report, said = failoverLoadgenWithTail(t, func() { tail(d) }, args...)
	phase("the run")
	t.Logf("the run exited %d; it said:\n%s\nand reported:\n%s", run.status, said[max(0, len(said)-12000):], run.report)
	run.record = readFailoverTestRecord(t, out)
	text, err := os.ReadFile(filepath.Join(out, failoverRecordFile))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(text, &run.saved); err != nil {
		t.Fatal(err)
	}
	return run
}

func nothingAfter(localInstance) string { return "" }

func nothingInTheTail(failoverDrill) {}

//nolint:paralleltest // it measures times that another test's load on the machine would move.
func TestAScheduledFailoverRunDrivesItsWholeWindow(t *testing.T) {
	run := runScheduledDrill(t, 3, "30s", nothingAfter, nothingInTheTail)
	if run.status != 0 || run.record.Verdict != failoverPassed {
		t.Errorf("the run exited %d with %s (failed: %v, not judged: %v), want a pass", run.status, run.record.Verdict, run.record.Failures, run.record.Unjudged)
	}
	load, schedule := run.record.Load, run.saved.Load.Schedule
	if load.Window.EndedBy != windowEndedByDuration || schedule.Planned != 30*time.Second || schedule.MinutesSent != 1 {
		t.Errorf("the load ended at %s by its %q with %+v, want it to end by its duration of 30 s, in the one minute that it sent in", load.Window.End, load.Window.EndedBy, schedule)
	}
	// The mix's hour is 9 requests/s and the minute's factor 3 / (121 / 60), so the load offers about 13.4.
	if load.OfferedPerS < 11 || load.OfferedPerS > 16 {
		t.Errorf("the load offered %.1f requests/s, want about 13.4, the hour's 9 by the minute's factor", load.OfferedPerS)
	}
	if at := schedule.Failover; at.Minute != 0 || at.Factor < 1.48 || at.Factor > 1.49 || at.Acknowledged <= 0 {
		t.Errorf("the failover's minute reads as %+v, want source minute 0 at a factor of about 1.488 with writes acknowledged", at)
	}
	if at := schedule.PlannedMinute; at == nil || *at != 0 {
		t.Errorf("the failover's planned minute reads as %v, want source minute 0", at)
	}
	if len(run.saved.Later) != 0 {
		t.Errorf("the run counts %+v as failing again, want none", run.saved.Later)
	}
}

//nolint:paralleltest // it measures times that another test's load on the machine would move.
func TestAScheduledFailoverRunDoesNotBlameTheServerForAMinuteWithoutLoad(t *testing.T) {
	run := runScheduledDrill(t, 0, "30s", nothingAfter, nothingInTheTail)
	if run.status != failoverExitNotJudged || run.record.Verdict != failoverNotJudged || len(run.record.Failures) > 0 {
		t.Errorf("the run exited %d with %s (failed: %v), want %d and no failure", run.status, run.record.Verdict, run.record.Failures, failoverExitNotJudged)
	}
	if said := strings.Join(run.record.Unjudged, "\n"); !strings.Contains(said, "0 (factor 0)") {
		t.Errorf("the run is not judged for %q, want it to name the schedule's minute 0 and its factor 0", said)
	}
	if slowest, known := run.record.Times.slowest(); !known || slowest.least > failoverLimit {
		t.Errorf("the slowest web server served again as %+v (known: %t), want each return seen without the load", slowest, known)
	}
	if run.record.Moments.LastSeconds == 0 || run.record.Moments.After == 0 || run.record.Match == nil || run.record.Match.Total.Missing != 0 {
		t.Errorf("the run holds %+v and %+v, want the probes' writes before and after the failover and none missing", run.record.Moments, run.record.Match)
	}
}

//nolint:paralleltest // it measures times that another test's load on the machine would move.
func TestAScheduledFailoverRunShowsAServerThatFailsAgainWithinItsWindow(t *testing.T) {
	run := runScheduledDrill(t, 3, "32s", func(instance localInstance) string {
		return " && { (sleep 13; " + instance.stopCommand("fast") + "; sleep " + strconv.Itoa(int(failoverTestOutage.Seconds())) + "; " + instance.startCommand() + ") >/dev/null 2>&1 & }"
	}, func(d failoverDrill) { d.refuse(750 * time.Millisecond) })
	if run.status != failoverExitNotJudged || run.record.Verdict != failoverNotJudged || len(run.record.Failures) > 0 {
		t.Errorf("the run exited %d with %s (failed: %v), want %d and no failure", run.status, run.record.Verdict, run.record.Failures, failoverExitNotJudged)
	}
	var webs, databases int
	for _, later := range run.saved.Later {
		if later.Failed <= 0 || later.FirstReason == "" || later.LastReason == "" {
			t.Errorf("%+v is listed as failing again, want its failed probes and the reason of the first and the last", later)
		}
		switch {
		case strings.Contains(later.Name, "web server"):
			webs++
		case strings.Contains(later.Name, "database"):
			databases++
		}
		if asked := run.record.Load.Asked; strings.Contains(later.Name, "Auth Proxy") && !later.First.Before(asked) {
			t.Errorf("the database through the Auth Proxy failed again first at %s, want the refusals counted that came before the load after the failover ended at %s", later.First, asked)
		}
	}
	if webs != 2 || databases != 2 {
		t.Errorf("%+v failed again when the database was down a second time, want both web servers and both paths to the database", run.saved.Later)
	}
	if said := strings.Join(run.record.Unjudged, "\n"); !strings.Contains(said, "web-0") || !strings.Contains(said, "web-1") {
		t.Errorf("the run is not judged for %q, want it to name both web servers", said)
	}
}

type databaseRead struct {
	Started    time.Time `json:"started"`
	InRecovery *bool     `json:"in_recovery"`
	Database   string    `json:"database"`
	Commit     string    `json:"synchronous_commit"`
	System     string    `json:"system_identifier"`
	Address    string    `json:"address"`
	ToReplay   *int64    `json:"wal_since_redo_bytes"`
}

type databaseReads struct {
	Before    databaseRead `json:"before"`
	FirstGood databaseRead `json:"first_good"`
	WindowEnd databaseRead `json:"window_end"`
}

func runReadingsDrill(t *testing.T, command func(localInstance, string) string, changes ...string) (status int, record *failoverRecord, reads []databaseReads) {
	t.Helper()
	phase := failoverPhase(t)
	d, _, webs, load := stageFailoverDrill(t, phase)
	out := filepath.Join(d.dir, "out")
	args := d.run(t, out, webs, append(load, "-mix-hour", mixHourDay, "-duration", "90s")...)
	given := func(name string) *string { return &args[slices.Index(args, name)+1] }
	*given("-failover-command") = command(d.instance, *given("-failover-command"))
	for i := 0; i < len(changes); i += 2 {
		*given(changes[i]) = changes[i+1]
	}
	status, report, said := failoverLoadgen(t, args...)
	phase("the run")
	t.Logf("the run exited %d; it said:\n%s\nand reported:\n%s", status, said[max(0, len(said)-12000):], report)
	text, err := os.ReadFile(filepath.Join(out, failoverRecordFile))
	if err != nil {
		t.Fatal(err)
	}
	var saved struct {
		Times struct {
			Direct  databaseReads `json:"direct"`
			Proxied databaseReads `json:"proxied"`
		} `json:"times"`
	}
	if err := json.Unmarshal(text, &saved); err != nil {
		t.Fatal(err)
	}
	return status, readFailoverTestRecord(t, out), []databaseReads{saved.Times.Direct, saved.Times.Proxied}
}

//nolint:paralleltest // it measures times that another test's load on the machine would move.
func TestAFailoverRunNamesASecondStartAsNoFault(t *testing.T) {
	status, record, reads := runReadingsDrill(t, func(instance localInstance, failover string) string {
		return failover + " && sleep 27 && " + instance.stopCommand("fast") + " && " + instance.startCommand()
	}, "-wait", "60s")
	if status != 0 || record.Verdict != failoverPassed {
		t.Errorf("the run exited %d with %s (failed: %v, not judged: %v), want a pass", status, record.Verdict, record.Failures, record.Unjudged)
	}
	for i, path := range reads {
		if log := path.Before.ToReplay; log == nil || *log <= 0 {
			t.Errorf("path %d reads %v bytes of log since the last checkpoint's start before the failover, want those of the load's writes", i, log)
		}
		first, second := path.FirstGood.Started, path.WindowEnd.Started
		if apart := second.Sub(first); !first.After(path.Before.Started) || apart < 27*time.Second || apart > failoverLimit {
			t.Errorf("path %d: the server started at %s, %s and %s, want a new start at the first good answer and another 27 s or more after it", i, path.Before.Started, first, second)
		}
		for _, read := range []databaseRead{path.Before, path.FirstGood, path.WindowEnd} {
			if read.InRecovery == nil || *read.InRecovery || read.Database != failoverDatabase || read.Commit != "on" || read.System == "" || read.System != reads[0].Before.System || read.Address != "127.0.0.1" {
				t.Errorf("path %d reads %+v, want %s out of recovery with synchronous_commit on, on one system at 127.0.0.1", i, read, failoverDatabase)
			}
		}
	}
}

//nolint:paralleltest // it measures times that another test's load on the machine would move.
func TestAFailoverRunNamesAStartThatDidNotChange(t *testing.T) {
	status, record, reads := runReadingsDrill(t, func(_ localInstance, failover string) string {
		return failover[strings.Index(failover, "printf "):]
	}, "-wait", "3s")
	if status != failoverExitNotJudged || record.Verdict != failoverNotJudged || len(record.Failures) > 0 {
		t.Errorf("the run exited %d with %s (failed: %v), want %d and no failure", status, record.Verdict, record.Failures, failoverExitNotJudged)
	}
	started := reads[0].Before.Started
	if said := strings.Join(record.Unjudged, "\n"); started.IsZero() || strings.Count(said, started.Format(time.RFC3339Nano)) != len(reads) {
		t.Errorf("the run is not judged for %q, want it to name the one start at %s for each path", said, started)
	}
	for i, path := range reads {
		if !path.Before.Started.Equal(started) || !path.WindowEnd.Started.Equal(started) {
			t.Errorf("path %d: the server started at %s before the failover and at %s by the end, want %s both times", i, path.Before.Started, path.WindowEnd.Started, started)
		}
	}
}

//nolint:paralleltest // it measures times that another test's load on the machine would move.
func TestAFailoverRunPassesAndFindsAWriteThatItsDatabaseLost(t *testing.T) {
	phase := failoverPhase(t)
	d, earlier, webs, load := stageFailoverDrill(t, phase)
	instance, dir, target := d.instance, d.dir, d.target
	plantPerson(t, d, webs[0])

	out := filepath.Join(dir, "out")
	status, report, said := failoverLoadgen(t, d.run(t, out, webs, append(load, "-mix-hour", mixHourDay, "-duration", "30s")...)...)
	phase("the run")
	t.Logf("the run exited %d; it said:\n%s\nand reported:\n%s", status, said[max(0, len(said)-12000):], report)
	if status != 0 {
		t.Fatalf("the run exited %d, want 0", status)
	}
	passed := readFailoverTestRecord(t, out)
	if passed.Verdict != failoverPassed || passed.Match.Total.Missing != 0 || passed.Match.Total.Matched == 0 {
		t.Errorf("the run judged %s with %+v, want a pass with matched writes and none missing", passed.Verdict, passed.Match.Total)
	}
	personal := http.MethodPut + " " + failoverPersonalRoute
	if at := slices.IndexFunc(passed.Match.Routes, func(r *matchRoute) bool { return r.Name == personal }); at < 0 || passed.Match.Routes[at].Matched == 0 {
		t.Errorf("the run matched no %s, which it sends as the planted person: %+v", personal, passed.Match.Routes)
	}
	holdNoLogin(t, out)
	if strings.Contains(said+report, plantedLogin) {
		t.Error("the run printed the login of the person it sent as")
	}
	if passed.Earlier.Total.Missing == 0 || !passed.Double.shown() {
		t.Errorf("the controls count %+v on the earlier copy and %+v with a doubled write, want missing writes and one doubled write", passed.Earlier.Total, passed.Double)
	}
	if slowest, known := passed.Times.slowest(); !known || slowest.atMost <= 0 || len(passed.Times.Servers) != len(webs) {
		t.Errorf("the slowest web server served again as %+v (known: %t)", slowest, known)
	}
	if down := passed.Times.Direct.Accepted.Answered.Sub(passed.Times.Started); down < failoverTestOutage {
		t.Errorf("the database accepted a connection %s after the failover's start, and it was down for %s", down, failoverTestOutage)
	}
	if passed.Times.Operation == nil || passed.Times.Operation.Operation != "op-1" || passed.Times.Proxied.Accepted == nil {
		t.Errorf("the record holds the operation %+v and the proxied path %+v, want the command's operation and the proxy's own return", passed.Times.Operation, passed.Times.Proxied)
	}
	if passed.Load.Window.EndedBy != endedByFile {
		t.Errorf("without a schedule the load ended by its %q, want it ended after the servers' return and the load that follows", passed.Load.Window.EndedBy)
	}
	if passed.Load.OfferedPerS <= 0 || passed.Load.SentPerS <= 0 {
		t.Errorf("the record holds %+v, want the load's offered and sent rates", passed.Load)
	}
	for _, server := range passed.Times.Servers {
		if again, served := server.again(); !served || !again.Before(passed.Load.Window.End) {
			t.Errorf("%s served again at %s (known: %t), want it before the load's last offer at %s", server.Name, again, served, passed.Load.Window.End)
		}
	}
	back := passed.Times.Started.Add(passed.Waited + 4*time.Second)
	t.Logf("recovery and tail ended no earlier than %s; asked to end at %s; last offer at %s",
		back.Format(time.RFC3339Nano), passed.Load.Asked.Format(time.RFC3339Nano), passed.Load.Window.End.Format(time.RFC3339Nano))
	if asked := passed.Load.Asked; asked.Before(back) || passed.Load.Window.End.Before(asked) {
		t.Errorf("asked at %s, want it from %s to the last offer at %s", asked, back, passed.Load.Window.End)
	}
	record, err := json.Marshal(passed)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("the passed run's record: %s", record)
	var timed struct {
		Load struct {
			Minutes []struct {
				Reads *stat `json:"reads_ms"`
			} `json:"minutes"`
		} `json:"load"`
	}
	if err := json.Unmarshal(record, &timed); err != nil {
		t.Fatal(err)
	}
	if minutes := timed.Load.Minutes; len(minutes) == 0 || minutes[0].Reads == nil || minutes[0].Reads.P95 <= 0 || !strings.Contains(report, "| Minute of the load | Requests |") {
		t.Errorf("the record holds %+v, want the read times of each minute of the load in it and in the report", minutes)
	}
	for _, want := range []string{fmt.Sprintf(failoverIntakeWarning, failoverTestIntakeRule), "commit `" + failoverTestCommit + "`"} {
		if !strings.Contains(report, want) {
			t.Errorf("the report does not say %q:\n%s", want, report)
		}
	}

	match := func(out string) (int, *failoverRecord, string) {
		status, report, said := failoverLoadgen(t, slices.Concat([]string{"failover-match", "-out", out}, target)...)
		return status, readFailoverTestRecord(t, out), said + "\n" + report
	}
	fetched := filepath.Join(dir, "fetched")
	if err := os.CopyFS(fetched, os.DirFS(out)); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{journalAcknowledgedFile, journalUnacknowledgedFile, journalPeopleFile} {
		shell(t, "gzip "+filepath.Join(fetched, name))
	}
	shell(t, "rm "+filepath.Join(fetched, failoverReportFile))
	runSQL(t, earlier, `alter table public.events rename to events_away`)
	status, unmatched, said := match(fetched)
	if status != failoverExitNotJudged || unmatched.Verdict != failoverNotJudged || unmatched.Match != nil || !strings.Contains(unmatched.MatchError, "events") {
		t.Errorf("a match that fails exited %d with %s and the error %q, want %d; it said:\n%s", status, unmatched.Verdict, unmatched.MatchError, failoverExitNotJudged, said)
	}
	t.Logf("with a match that fails: exit %d, %s, %v", status, unmatched.Verdict, unmatched.Unjudged)
	runSQL(t, earlier, `alter table public.events_away rename to events`)
	if status, again, said := match(fetched); status != 0 || again.Verdict != failoverPassed || again.Match.Total != passed.Match.Total {
		t.Errorf("the packed journals judged again exited %d with %+v, want 0 and %+v; it said:\n%s", status, again.Match, passed.Match.Total, said)
	}

	phase("control: an earlier copy that cannot be read")

	unruled := filepath.Join(dir, "unruled")
	if err := os.CopyFS(unruled, os.DirFS(out)); err != nil {
		t.Fatal(err)
	}
	addUnruledWrite(t, webs[0], unruled, passed.Match)
	status, judged, said := match(unruled)
	if status != failoverExitNotJudged || judged.Verdict != failoverNotJudged || judged.Match.Total.NotJudged != 1 || !strings.Contains(said, http.MethodDelete+" "+failoverUnruledPath) {
		t.Errorf("a journal with a write of a route that has no rule exited %d with %s and %+v, want %d and one write not judged; it said:\n%s",
			status, judged.Verdict, judged.Match.Total, failoverExitNotJudged, said)
	}
	t.Logf("with a write of a route that has no rule: exit %d, %s, %v", status, judged.Verdict, judged.Unjudged)

	phase("control: a route with no rule")

	restarted := filepath.Join(dir, "restarted")
	if err := os.CopyFS(restarted, os.DirFS(out)); err != nil {
		t.Fatal(err)
	}
	shell(t, instance.stopCommand("fast")+" && "+instance.startCommand())
	status, stale, said := match(restarted)
	if status != failoverExitNotJudged || stale.Verdict != failoverNotJudged || stale.Match == nil || stale.Match.Total.Missing != 0 || !strings.Contains(strings.Join(stale.Unjudged, "\n"), "started 2 times") {
		t.Errorf("a match after another restart of the database exited %d with %s, %v and %+v, want %d, two starts and no write missing; it said:\n%s", status, stale.Verdict, stale.Unjudged, stale.Match, failoverExitNotJudged, said)
	}
	t.Logf("with a database that has restarted since the run: exit %d, %s, %v", status, stale.Verdict, stale.Unjudged)

	phase("control: a second start")

	comment := passed.Double.Write.Named["id"]
	addCommentAgain(t, instance, comment)
	status, doubled, said := match(out)
	if status != failoverExitFailed || doubled.Verdict != failoverFailed || doubled.Match.Total.Doubled != 1 || doubled.Match.Doubled[0].Seq != passed.Double.Write.Seq {
		t.Errorf("a database with one acknowledged comment twice exited %d with %s and %+v, want %d and that write doubled; it said:\n%s", status, doubled.Verdict, doubled.Match, failoverExitFailed, said)
	}
	t.Logf("with one acknowledged comment twice: exit %d, %s, %v", status, doubled.Verdict, doubled.Failures)

	phase("control: a comment twice")

	runSQL(t, instance, `delete from public.comments where body = (select body from public.comments where id = '`+comment+`')`)
	status, lost, said := match(out)
	if status != failoverExitFailed || lost.Verdict != failoverFailed || lost.Match.Total.Missing != 1 || lost.Match.Missing[0].Seq != passed.Double.Write.Seq {
		t.Errorf("a database without one acknowledged comment exited %d with %s and %+v, want %d and that write missing; it said:\n%s", status, lost.Verdict, lost.Match.Total, failoverExitFailed, said)
	}
	t.Logf("without one acknowledged comment: exit %d, %s, %v", status, lost.Verdict, lost.Failures)
	phase("control: a comment lost")
}

func addCommentAgain(t *testing.T, instance localInstance, id string) {
	t.Helper()
	ctx := failoverContext(t)
	conn, err := pgx.Connect(ctx, instance.dsn(failoverDatabase))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		_, comment, err := plainComment(ctx, tx, []string{id})
		if err != nil {
			return err
		}
		comment.ID = uuid.NewString()
		return refs.InsertComment(ctx, tx, comment)
	}); err != nil {
		t.Fatalf("add the comment %s a second time: %v", id, err)
	}
}

func addUnruledWrite(t *testing.T, web, out string, match *matchResult) {
	t.Helper()
	sent := t.TempDir()
	journal, err := openWriteJournal(sent)
	if err != nil {
		t.Fatal(err)
	}
	a := newAPI(web, mixAgentToken, 1)
	defer a.client.CloseIdleConnections()
	a.journal = journal
	claim := "/api/v1/issues/" + failoverTestProject + "-1/claim"
	actor := map[string]any{"actor": sessionActor("ses-failover-test")}
	if res := a.call(t.Context(), http.MethodPost, claim, who{}, actor); !res.ok() {
		t.Fatalf("claim: %d %s %v", res.status, res.body, res.err)
	}
	if res := a.call(t.Context(), http.MethodDelete, failoverUnruledPath, who{}, actor); !res.ok() {
		t.Fatalf("release the claim: %d %s %v", res.status, res.body, res.err)
	}
	if err := journal.finish(); err != nil {
		t.Fatal(err)
	}
	writes, _, err := readWriteJournal(sent)
	if err != nil || len(writes) != 2 {
		t.Fatalf("the journal of a claim and its release holds %d writes: %v", len(writes), err)
	}
	unruled := writes[1]
	unruled.Seq = int64(match.Total.Acknowledged+match.Total.Unacknowledged) + 1
	line, err := json.Marshal(unruled)
	if err != nil {
		t.Fatal(err)
	}
	whole, err := os.OpenFile(filepath.Join(out, journalAcknowledgedFile), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := whole.Write(append(line, '\n')); err != nil {
		t.Fatal(err)
	}
	if err := whole.Close(); err != nil {
		t.Fatal(err)
	}
}

func runSQL(t *testing.T, instance localInstance, sql string) {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, instance.dsn(failoverDatabase))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, sql); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}
