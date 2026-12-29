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
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/loadtest/listenerclient"
	"github.com/sjawhar/envoy/testnatsstream"
)

const (
	failoverPostgresBin   = "/usr/lib/postgresql/18/bin"
	failoverTestInstance  = "scratch-run"
	failoverTestEarlier   = "scratch-before"
	failoverTestListener  = "listener-token-of-the-failover-test"
	failoverTestCommit    = "7170717071707170717071707170717071707170"
	failoverTestOutage    = 2 * time.Second
	failoverUnruledMethod = http.MethodDelete
	failoverLoadgenEnv    = "FAILOVER_LOADGEN"
)

type localInstance struct {
	name, data, log string
	port            int
}

func postgresProgram(t *testing.T, env []string, name string, args ...string) {
	t.Helper()
	command := exec.CommandContext(testwait.Context(t), filepath.Join(failoverPostgresBin, name), args...)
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
	return filepath.Join(failoverPostgresBin, "pg_ctl") + " -D " + i.data + " -l " + i.log + " -w -t 60 -o '-p " + strconv.Itoa(i.port) + "' start"
}

func (i localInstance) stopCommand(mode string) string {
	return filepath.Join(failoverPostgresBin, "pg_ctl") + " -D " + i.data + " -m " + mode + " -w stop"
}

func shell(t *testing.T, script string) {
	t.Helper()
	if output, err := exec.Command("sh", "-c", script).CombinedOutput(); err != nil {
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
		if output, err := exec.Command("sh", "-c", i.stopCommand("immediate")).CombinedOutput(); err != nil {
			t.Errorf("stop %s: %v\n%s", i.name, err, output)
		}
	})
}

func startInstances(t *testing.T, seeded *store.Store) (run, earlier localInstance) {
	t.Helper()
	dir := t.TempDir()
	run = localInstance{name: failoverTestInstance, data: filepath.Join(dir, "run"), log: filepath.Join(dir, "run.log"), port: freePort(t)}
	earlier = localInstance{name: failoverTestEarlier, data: filepath.Join(dir, "before"), log: filepath.Join(dir, "before.log"), port: freePort(t)}
	postgresProgram(t, nil, "initdb", "-D", run.data, "-U", "postgres", "--auth=trust", "--encoding=UTF8", "--locale=C", "--no-instructions")
	settings, err := os.OpenFile(filepath.Join(run.data, "postgresql.conf"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(settings, "\nlisten_addresses = '127.0.0.1'\nunix_socket_directories = ''\nshared_preload_libraries = 'pg_textsearch'\n"+
		"max_connections = 300\nshared_buffers = 64MB\njit = off\n"); err != nil {
		t.Fatal(err)
	}
	if err := settings.Close(); err != nil {
		t.Fatal(err)
	}
	shell(t, run.startCommand())
	dump := filepath.Join(dir, "seeded.dump")
	postgresProgram(t, nil, "pg_dump", "-Fc", "--no-owner", "-f", dump, isolatedTestDatabaseURL(t, t.Context(), seeded))
	postgresProgram(t, nil, "createdb", "--maintenance-db", run.dsn("postgres"), failoverDatabase)
	postgresProgram(t, nil, "pg_restore", "--no-owner", "--exit-on-error", "-d", run.dsn(failoverDatabase), dump)
	shell(t, run.stopCommand("fast"))
	if err := os.CopyFS(earlier.data, os.DirFS(run.data)); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(earlier.data, 0o700); err != nil {
		t.Fatal(err)
	}
	run.start(t)
	earlier.start(t)
	return run, earlier
}

func startProxyStandIn(t *testing.T, instance localInstance) string {
	t.Helper()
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
	return listener.Addr().String()
}

func startListenerStandIn(t *testing.T) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+failoverTestListener {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == listenerclient.SessionsRoute {
			_, _ = io.WriteString(w, `{"sessions":[]}`)
			return
		}
		_, _ = io.WriteString(w, `{}`)
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func startFailoverDispatch(t *testing.T, databaseURL, natsURL string) string {
	t.Helper()
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-dispatch", Target: "../cmd/dispatch", Flags: []string{"-ldflags", "-X main.buildCommit=" + failoverTestCommit}})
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
	base := "http://" + port.Addr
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
	return base
}

func failoverLoadgen(t *testing.T, args ...string) (status int, stdout, stderr string) {
	t.Helper()
	binary := os.Getenv(failoverLoadgenEnv)
	if binary == "" {
		t.Fatalf("%s names no loadgen: build the one that the image delivers with CGO_ENABLED=0 go build -trimpath -o <file> ./loadtest, and give its path", failoverLoadgenEnv)
	}
	command := exec.Command(binary, args...)
	var out, errs bytes.Buffer
	command.Stdout, command.Stderr = &out, &errs
	err := command.Run()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatal(err)
	}
	return command.ProcessState.ExitCode(), out.String(), errs.String()
}

func readFailoverTestRecord(t *testing.T, dir string) *failoverRecord {
	t.Helper()
	record, err := readFailoverRecord(dir)
	if err != nil {
		t.Fatal(err)
	}
	return record
}

//nolint:paralleltest // it measures times that another test's load on the machine would move.
func TestAFailoverRunPassesAndFindsAWriteThatItsDatabaseLost(t *testing.T) {
	seeded, _, rec := seedAsTheFlowDoes(t)
	ctx := t.Context()
	dir := t.TempDir()
	file := func(name, text string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	minted := filepath.Join(dir, "minted")
	if err := mintMixCredentials(ctx, newStoreTestCopyTarget(t, seeded), rec, minted, time.Hour); err != nil {
		t.Fatal(err)
	}
	record, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	instance, earlier := startInstances(t, seeded)
	proxy := startProxyStandIn(t, instance)
	behindProxy := strings.Replace(instance.dsn(failoverDatabase), net.JoinHostPort("127.0.0.1", strconv.Itoa(instance.port)), proxy, 1)
	hub, natsURL := testnats.Start(t)
	bustest.ProvisionStream(t, []string{natsURL}, testnatsstream.Settings{})
	webs := []string{startFailoverDispatch(t, behindProxy, natsURL), startFailoverDispatch(t, behindProxy, natsURL)}

	target := []string{"-instance", instance.name, "-instance-prefix", "scratch-", "-prod-address", "192.0.2.1", "-proxy-address", proxy,
		"-dsn-file", file("dsn", instance.dsn(failoverDatabase)), "-earlier-instance", earlier.name, "-earlier-dsn-file", file("earlier-dsn", earlier.dsn(failoverDatabase))}
	run := func(out string) []string {
		own := slices.Concat([]string{"failover", "-out", out}, target, []string{
			"-instance-file", file("instance.json", `{"name":"`+instance.name+`","availabilityType":"REGIONAL","tier":"local","dataDiskSizeGb":1}`),
			"-web", "web-0=" + webs[0], "-web", "web-1=" + webs[1],
			"-failover-command", instance.stopCommand("immediate") + " && sleep " + strconv.Itoa(int(failoverTestOutage.Seconds())) + " && " + instance.startCommand() + " && " +
				`printf 'operation {"clock": "sqladmin.googleapis.com", "endTime": "%s", "instance": "` + instance.name + `", "operation": "op-1", "operationType": "FAILOVER"}\n' "$(date -u +%Y-%m-%dT%H:%M:%S.%NZ)"`,
			"-workers", "2", "-proxy-image", "stand-in", "-probe-every", "500ms", "-write-probe-every", "2s", "-lead", "8s", "-tail", "6s", "-wait", "2m", "-harness-commit", "the-tree-under-test", "-intake-merge", failoverNoIntakeMerge, "-intake-requirement", failoverTestIntakeRule})
		return append(own, "--", "-source", sourceMix, "-allow-foreign", "-name", "failover", "-out", filepath.Join(out, "load"), "-events", "0", "-requests", "0",
			"-mix", keptMixRoutesFile, "-copy", file("copy.json", string(record)), "-mix-hour", mixHourPeak,
			"-personal-token-file", filepath.Join(minted, "personal-token"), "-broker-token-file", filepath.Join(minted, "broker-token"),
			"-broker-key-file", filepath.Join(minted, "broker-key.pem"), "-daemon-broker-tokens-file", filepath.Join(minted, "daemon-broker-tokens.json"),
			"-rate-multiple", "0.2", "-session-multiple", "0.02", "-duration", "10m", "-warmup", "2s", "-grace", "2s", "-rng-seed", "1",
			"-url", webs[0], "-listener", startListenerStandIn(t), "-nats", natsURL, "-nats-mon", hub.MonitorURL(), "-pprof", webs[0],
			"-pg-file", file("proxied-dsn", behindProxy), "-token-file", file("token", mixAgentToken), "-listener-token-file", file("listener-token", failoverTestListener))
	}

	refused := filepath.Join(dir, "refused")
	wrong := run(refused)
	wrong[slices.Index(wrong, "-instance")+1] = "production"
	status, _, said := failoverLoadgen(t, wrong...)
	if _, err := os.Stat(filepath.Join(refused, journalAcknowledgedFile)); status != 1 || !strings.Contains(said, "production") || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a run on an instance outside the prefix exited %d and its journal reads %v; it said:\n%s", status, err, said)
	}
	t.Logf("a run on the instance production: exit %d: %s", status, said)

	for _, held := range []struct {
		on      localInstance
		refused bool
	}{{instance, true}, {earlier, false}} {
		admin, err := pgx.Connect(ctx, held.on.dsn("postgres"))
		if err != nil {
			t.Fatal(err)
		}
		defer admin.Close(ctx)
		if _, err := admin.Exec(ctx, "create database loadtest_neighbour_one"); err != nil {
			t.Fatal(err)
		}
		if !held.refused {
			continue
		}
		status, _, said := failoverLoadgen(t, run(filepath.Join(dir, "neighbour"))...)
		if status != 1 || !strings.Contains(said, `instance `+instance.name+` holds the database "loadtest_neighbour_one"`) {
			t.Fatalf("a run on an instance with a neighbour database exited %d; it said:\n%s", status, said)
		}
		if _, err := admin.Exec(ctx, "drop database loadtest_neighbour_one"); err != nil {
			t.Fatal(err)
		}
	}

	out := filepath.Join(dir, "out")
	status, report, said := failoverLoadgen(t, run(out)...)
	t.Logf("the run exited %d; it said:\n%s\nand reported:\n%s", status, said[max(0, len(said)-12000):], report)
	if status != 0 {
		t.Fatalf("the run exited %d, want 0", status)
	}
	passed := readFailoverTestRecord(t, out)
	if passed.Verdict != failoverPassed || passed.Match.Total.Missing != 0 || passed.Match.Total.Matched == 0 {
		t.Errorf("the run judged %s with %+v, want a pass with matched writes and none missing", passed.Verdict, passed.Match.Total)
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
	if passed.Load.OfferedPerS <= 0 || passed.Load.SentPerS <= 0 {
		t.Errorf("the record holds %+v, want the load's offered and sent rates", passed.Load)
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
	for _, name := range []string{journalAcknowledgedFile, journalUnacknowledgedFile} {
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

	unruled := filepath.Join(dir, "unruled")
	if err := os.CopyFS(unruled, os.DirFS(out)); err != nil {
		t.Fatal(err)
	}
	addUnruledWrite(t, webs[0], unruled, passed.Match)
	status, judged, said := match(unruled)
	if status != failoverExitNotJudged || judged.Verdict != failoverNotJudged || judged.Match.Total.NotJudged != 1 || !strings.Contains(said, failoverUnruledMethod+" /api/v1/issues/") {
		t.Errorf("a journal with a write of a route that has no rule exited %d with %s and %+v, want %d and one write not judged; it said:\n%s",
			status, judged.Verdict, judged.Match.Total, failoverExitNotJudged, said)
	}
	t.Logf("with a write of a route that has no rule: exit %d, %s, %v", status, judged.Verdict, judged.Unjudged)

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

	comment := passed.Double.Write.Named["id"]
	runSQL(t, instance, `create temp table copied as select * from public.comments where id = '`+comment+`'; update copied set id = gen_random_uuid();
		do $$ begin execute (select 'insert into public.comments (' || string_agg(quote_ident(attname), ', ') || ') select ' || string_agg(quote_ident(attname), ', ') || ' from copied'
			from pg_attribute where attrelid = 'public.comments'::regclass and attnum > 0 and not attisdropped and attgenerated = ''); end $$`)
	status, doubled, said := match(out)
	if status != failoverExitFailed || doubled.Verdict != failoverFailed || doubled.Match.Total.Doubled != 1 || doubled.Match.Doubled[0].Seq != passed.Double.Write.Seq {
		t.Errorf("a database with one acknowledged comment twice exited %d with %s and %+v, want %d and that write doubled; it said:\n%s", status, doubled.Verdict, doubled.Match, failoverExitFailed, said)
	}
	t.Logf("with one acknowledged comment twice: exit %d, %s, %v", status, doubled.Verdict, doubled.Failures)

	runSQL(t, instance, `delete from public.comments where body = (select body from public.comments where id = '`+comment+`')`)
	status, lost, said := match(out)
	if status != failoverExitFailed || lost.Verdict != failoverFailed || lost.Match.Total.Missing != 1 || lost.Match.Missing[0].Seq != passed.Double.Write.Seq {
		t.Errorf("a database without one acknowledged comment exited %d with %s and %+v, want %d and that write missing; it said:\n%s", status, lost.Verdict, lost.Match.Total, failoverExitFailed, said)
	}
	t.Logf("without one acknowledged comment: exit %d, %s, %v", status, lost.Verdict, lost.Failures)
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
	claim := "/api/v1/issues/LGA-1/claim"
	actor := map[string]any{"actor": sessionActor("ses-failover-test")}
	if res := a.call(t.Context(), http.MethodPost, claim, who{}, actor); !res.ok() {
		t.Fatalf("claim: %d %s %v", res.status, res.body, res.err)
	}
	if res := a.call(t.Context(), failoverUnruledMethod, claim, who{}, actor); !res.ok() {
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
