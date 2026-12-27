package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

func headerRequestLines(at time.Time) string {
	return "time=" + at.UTC().Format(time.RFC3339Nano) + ` level=INFO msg="dispatch: request" method=GET route=/api/v1/references/questions caller_kind=user caller=caller-a@example.test user_agent=curl/8.14.1 status=200 elapsed_ms=8 db_ms=8 db_wait_ms=0` + "\n"
}

type signInCheckFixtures struct {
	log         string
	signins     []signInRecord
	scenario    pageScenarioSummary
	scenarioAt  string
	people      map[string]*time.Time
	windowStart time.Time
}

func readSignInCheckFixtures(t *testing.T) signInCheckFixtures {
	t.Helper()
	var fx signInCheckFixtures
	fx.log = readTestdata(t, "signin-check-cookie.log")
	var signins struct {
		Signins []signInRecord `json:"signins"`
	}
	if err := json.Unmarshal([]byte(readTestdata(t, "signin-check-signins.json")), &signins); err != nil {
		t.Fatal(err)
	}
	fx.signins = signins.Signins
	fx.scenarioAt = filepath.Join("testdata", "signin-check-scenario-summary.json")
	if err := readJSONFile(fx.scenarioAt, &fx.scenario); err != nil {
		t.Fatal(err)
	}
	fx.windowStart = fx.scenario.WindowStart
	fx.people = map[string]*time.Time{}
	for _, line := range strings.Split(readTestdata(t, "signin-check-people.tsv"), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Split(line, "|")
		if len(f) != 3 {
			t.Fatalf("signin-check-people.tsv: %q is not email|signed_in_at|confirmed_at", line)
		}
		if f[2] == "" {
			fx.people[f[0]] = nil
			continue
		}
		at, err := time.Parse("2006-01-02 15:04:05.999999999-07", f[2])
		if err != nil {
			t.Fatalf("signin-check-people.tsv: %v", err)
		}
		fx.people[f[0]] = &at
	}
	if len(fx.signins) == 0 || len(fx.people) != len(fx.signins) || fx.windowStart.IsZero() {
		t.Fatalf("the fixtures hold %d sign-ins, %d people rows and window start %v; want as many rows as sign-ins and a window",
			len(fx.signins), len(fx.people), fx.windowStart)
	}
	return fx
}

func signInCheckStep(t *testing.T, log string, signins []signInRecord, windowStart time.Time) string {
	t.Helper()
	dir := t.TempDir()
	meta, err := json.Marshal(map[string]any{"window_start": windowStart})
	if err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{"dispatch.log": []byte(log), "meta.json": meta}
	if signins != nil {
		if files[signInsFile], err = json.MarshalIndent(signins, "", "  "); err != nil {
			t.Fatal(err)
		}
	}
	for name, b := range files {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func standInPeopleRows(rows map[string]*time.Time) readPeopleConfirmed {
	return func(_ context.Context, _ string, logins []string) (map[string]*time.Time, error) {
		out := map[string]*time.Time{}
		for _, login := range logins {
			if at, ok := rows[login]; ok {
				out[login] = at
			}
		}
		return out, nil
	}
}

type signInCheckResult struct {
	out    string
	failed map[string]string
	err    error
}

func signInCheckOver(t *testing.T, dir, scenario string, people map[string]*time.Time) signInCheckResult {
	t.Helper()
	var out strings.Builder
	err := signInCheck([]string{"--step", dir, "--scenario", scenario}, &out, io.Discard, standInPeopleRows(people))
	r := signInCheckResult{out: out.String(), failed: map[string]string{}, err: err}
	for _, line := range strings.Split(r.out, "\n") {
		if rest, ok := strings.CutPrefix(line, "FAIL: "); ok {
			name, _, _ := strings.Cut(rest, ": ")
			r.failed[name] = line
		}
	}
	return r
}

func (r signInCheckResult) wantPass(t *testing.T) {
	t.Helper()
	if r.err != nil || len(r.failed) > 0 || !strings.Contains(r.out, "verdict: pass") {
		t.Errorf("signin-check fails (%v), want a pass:\n%s", r.err, r.out)
	}
}

func (r signInCheckResult) wantFail(t *testing.T, want map[string][]string) {
	t.Helper()
	if r.err == nil {
		t.Errorf("signin-check passes, want it to fail:\n%s", r.out)
	}
	for _, name := range slices.Sorted(maps.Keys(r.failed)) {
		if _, ok := want[name]; !ok {
			t.Errorf("signin-check fails on %q too, want only %v:\n%s", name, slices.Sorted(maps.Keys(want)), r.out)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(want)) {
		mentions := want[name]
		line, ok := r.failed[name]
		if !ok {
			t.Errorf("signin-check does not fail on %q:\n%s", name, r.out)
			continue
		}
		for _, m := range mentions {
			if !strings.Contains(line, m) {
				t.Errorf("the %q line does not name %q: %s", name, m, line)
			}
		}
		if r.err != nil && !strings.Contains(r.err.Error(), name+": ") {
			t.Errorf("the error does not name %q: %v", name, r.err)
		}
	}
}

func cookieLogLine(t *testing.T, log string, keep func(line string) bool) string {
	t.Helper()
	for _, line := range strings.Split(log, "\n") {
		if !strings.HasPrefix(line, "#") && keep(line) {
			return line
		}
	}
	t.Fatal("signin-check-cookie.log holds no such line")
	return ""
}

func holding(parts ...string) func(string) bool {
	return func(line string) bool {
		for _, p := range parts {
			if !strings.Contains(line, p) {
				return false
			}
		}
		return true
	}
}

func TestSignInCheckReadsCapturedCookieRequestLines(t *testing.T) {
	t.Parallel()

	fx := readSignInCheckFixtures(t)
	ws := fx.windowStart
	inWindow := func(line string, after time.Duration) string {
		return setFields(line, "time", ws.Add(after).UTC().Format(time.RFC3339Nano))
	}
	run := func(t *testing.T, log string, signins []signInRecord, people map[string]*time.Time) signInCheckResult {
		t.Helper()
		return signInCheckOver(t, signInCheckStep(t, log, signins, ws), fx.scenarioAt, people)
	}
	without := func(name string) []signInRecord {
		return slices.DeleteFunc(slices.Clone(fx.signins), func(s signInRecord) bool { return s.Name == name })
	}
	withPerson := func(login string, at *time.Time) map[string]*time.Time {
		people := maps.Clone(fx.people)
		people[login] = at
		return people
	}
	mapRead := cookieLogLine(t, fx.log, holding(`msg="dispatch: request" `, " caller=person-3@loadtest.test "))
	if !strings.HasPrefix(mapRead, "time=") || !strings.Contains(mapRead, " route=/api/v1/references/questions ") {
		t.Fatalf("person-3's line is no map read: %s", mapRead)
	}

	t.Run("the captured step passes", func(t *testing.T) {
		r := run(t, fx.log, fx.signins, fx.people)
		r.wantPass(t)
		if !strings.Contains(r.out, "signins.json lists 53 addresses") {
			t.Errorf("the run does not read the 53 sign-ins:\n%s", r.out)
		}
	})

	t.Run("a person signins.json does not list fails", func(t *testing.T) {
		r := run(t, fx.log, without("person-3"), fx.people)
		r.wantFail(t, map[string][]string{"unsigned callers": {"caller=person-3@loadtest.test", "/api/v1/references/questions"}})
		stranger := setFields(mapRead, "caller", "person-7@loadtest.test")
		r = run(t, fx.log+stranger+"\n", fx.signins, fx.people)
		r.wantFail(t, map[string][]string{"unsigned callers": {"caller=person-7@loadtest.test"}})
	})

	t.Run("bare question-map polls require a listed person, not an agent", func(t *testing.T) {
		for _, tc := range []struct {
			name, kind, caller string
		}{
			{"shared token", "shared-token", `""`},
			{"session", "session", "loadtest-session"},
			{"service", "service", "service:loadtest"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				wrong := setFields(mapRead, "caller_kind", tc.kind, "caller", tc.caller, "user_agent", "Go-http-client/1.1")
				run(t, fx.log+wrong+"\n", fx.signins, fx.people).wantFail(t, map[string][]string{
					"question-map identity": {"/api/v1/references/questions", "caller_kind=" + tc.kind, "user_agent=Go-http-client/1.1"},
				})
			})
		}
		emptyCaller := setFields(mapRead, "caller_kind", "user", "caller", `""`, "user_agent", "Go-http-client/1.1")
		run(t, fx.log+emptyCaller+"\n", fx.signins, fx.people).wantFail(t, map[string][]string{
			"unsigned callers":      {"/api/v1/references/questions", `caller=""`},
			"question-map identity": {"/api/v1/references/questions", `caller=""`},
		})
		answers := cookieLogLine(t, fx.log, holding(" route=/api/v1/agents/{session_id}/answers ", " caller_kind=shared-token "))
		run(t, fx.log+inWindow(answers, time.Second)+"\n", fx.signins, fx.people).wantPass(t)
	})

	t.Run("a step with no signins.json reads it as an empty list and fails on its first person line", func(t *testing.T) {
		r := run(t, fx.log, nil, fx.people)
		r.wantFail(t, map[string][]string{"unsigned callers": {"caller=person-3@loadtest.test"},
			"scenario identity": {"no corresponding sign-in record"}})
		if !strings.Contains(r.out, "the step has no signins.json, read as an empty list") {
			t.Errorf("the run does not say signins.json is absent:\n%s", r.out)
		}
	})

	t.Run("a 401 in the window fails", func(t *testing.T) {
		refused := cookieLogLine(t, fx.log, holding(" route=/auth/whoami ", " status=401 "))
		r := run(t, fx.log+inWindow(refused, time.Minute)+"\n", fx.signins, fx.people)
		r.wantFail(t, map[string][]string{"401 answers": {"/auth/whoami", "status 401"}, "anonymous requests": {"/auth/whoami"}})
		r = run(t, fx.log+setFields(mapRead, "status", "401")+"\n", fx.signins, fx.people)
		r.wantFail(t, map[string][]string{"401 answers": {"caller=person-3@loadtest.test", "status 401"}})
	})

	t.Run("an anonymous request on /ws/live or a map route fails, and one on /healthz does not", func(t *testing.T) {
		socket := cookieLogLine(t, fx.log, holding(" route=/ws/live ", " caller=viewer-0@loadtest.test "))
		r := run(t, fx.log+setFields(socket, "caller_kind", "anonymous", "caller", `""`)+"\n", fx.signins, fx.people)
		r.wantFail(t, map[string][]string{"anonymous requests": {"/ws/live", "caller_kind=anonymous"}})
		r = run(t, fx.log+setFields(mapRead, "caller_kind", "anonymous", "caller", `""`)+"\n", fx.signins, fx.people)
		r.wantFail(t, map[string][]string{
			"anonymous requests":    {"/api/v1/references/questions", "caller_kind=anonymous"},
			"question-map identity": {"/api/v1/references/questions", "caller_kind=anonymous"},
		})
		healthz := setFields(mapRead, "route", "/healthz", "path", "/healthz", "caller_kind", "anonymous", "caller", `""`)
		run(t, fx.log+healthz+"\n", fx.signins, fx.people).wantPass(t)
	})

	t.Run("a sign-in in the window fails", func(t *testing.T) {
		start := cookieLogLine(t, fx.log, holding(" route=/auth/start "))
		r := run(t, fx.log+inWindow(start, time.Minute)+"\n", fx.signins, fx.people)
		r.wantFail(t, map[string][]string{"sign-in lines": {"/auth/start"}, "anonymous requests": {"/auth/start"}})
		callback := cookieLogLine(t, fx.log, holding(" route=/auth/callback ", " caller_kind=user "))
		r = run(t, fx.log+inWindow(callback, time.Minute)+"\n", fx.signins, fx.people)
		r.wantFail(t, map[string][]string{"sign-in lines": {"/auth/callback", "caller=person-seed@loadtest.test"}})
	})

	t.Run("each scenario client must use its own signed-in person", func(t *testing.T) {
		client := pageScenarioClients()[0]
		line := cookieLogLine(t, fx.log, holding(" user_agent="+client.UserAgent+" "))
		for _, tc := range []struct {
			name, kind, caller string
		}{
			{"another scenario person's cookie", "user", signInLogin(pageScenarioClients()[1].Name)},
			{"another listed person's cookie", "user", "person-3@loadtest.test"},
			{"the shared session token", "session", "loadtest-session"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				wrong := setFields(line, "caller_kind", tc.kind, "caller", tc.caller)
				r := run(t, fx.log+wrong+"\n", fx.signins, fx.people)
				r.wantFail(t, map[string][]string{"scenario identity": {client.UserAgent, "caller_kind=" + tc.kind,
					"caller=" + tc.caller, signInLogin(client.Name)}})
			})
		}
		signins := slices.Clone(fx.signins)
		for i := range signins {
			if signins[i].Name == client.Name {
				signins[i].Name = "not-the-scenario-client"
			}
		}
		run(t, fx.log, signins, fx.people).wantFail(t, map[string][]string{
			"scenario identity": {client.UserAgent, "no corresponding sign-in record", signInLogin(client.Name)},
		})
		run(t, fx.log, without(client.Name), fx.people).wantFail(t, map[string][]string{
			"unsigned callers":  {"caller=" + signInLogin(client.Name)},
			"scenario identity": {client.UserAgent, "no corresponding sign-in record", signInLogin(client.Name)},
		})
	})

	t.Run("a scenario User-Agent with no line fails", func(t *testing.T) {
		var kept []string
		for _, line := range strings.Split(fx.log, "\n") {
			if !strings.Contains(line, " user_agent=dispatch-map-scenario/client-03 ") {
				kept = append(kept, line)
			}
		}
		r := run(t, strings.Join(kept, "\n"), fx.signins, fx.people)
		r.wantFail(t, map[string][]string{"scenario clients": {"dispatch-map-scenario/client-03, which has no request line in the window"}})

		sum := fx.scenario
		sum.Clients = sum.Clients[:9]
		b, err := json.Marshal(sum)
		if err != nil {
			t.Fatal(err)
		}
		short := writeTemp(t, "scenario-summary.json", string(b))
		r = signInCheckOver(t, signInCheckStep(t, fx.log, fx.signins, ws), short, fx.people)
		r.wantFail(t, map[string][]string{"scenario clients": {"dispatch-map-scenario/client-09, which " + short + " does not list"}})
	})

	t.Run("a membership confirmed in the window or never fails", func(t *testing.T) {
		const login = "person-3@loadtest.test"
		r := run(t, fx.log, fx.signins, withPerson(login, nil))
		r.wantFail(t, map[string][]string{"memberships": {login + ": its confirmed_at is null"}})
		late := ws.Add(time.Minute)
		r = run(t, fx.log, fx.signins, withPerson(login, &late))
		r.wantFail(t, map[string][]string{"memberships": {login + ": its confirmed_at 2026-12-12T14:56:39.188691259Z is not before the window's start"}})
		at := ws
		r = run(t, fx.log, fx.signins, withPerson(login, &at))
		r.wantFail(t, map[string][]string{"memberships": {login + ": its confirmed_at " + ws.Format(time.RFC3339Nano) + " is not before"}})
		just := ws.Add(-time.Nanosecond)
		run(t, fx.log, fx.signins, withPerson(login, &just)).wantPass(t)
		people := maps.Clone(fx.people)
		delete(people, login)
		r = run(t, fx.log, fx.signins, people)
		r.wantFail(t, map[string][]string{"memberships": {login + ": no people row"}})
	})

	t.Run("a request line in the window that does not parse fails", func(t *testing.T) {
		openQuote := cookieLogLine(t, fx.log, holding(` caller="person-seed@loadtest.test `))
		r := run(t, fx.log+inWindow(openQuote, time.Minute)+"\n", fx.signins, fx.people)
		r.wantFail(t, map[string][]string{"unparsed lines": {"field caller has an unterminated quoted value"}})
		noKind := cookieLogLine(t, fx.log, func(line string) bool {
			return strings.Contains(line, " route=/auth/callback ") && !strings.Contains(line, " caller_kind=")
		})
		r = run(t, fx.log+inWindow(noKind, time.Minute)+"\n", fx.signins, fx.people)
		r.wantFail(t, map[string][]string{"unparsed lines": {"no caller_kind"}})
		cut := cookieLogLine(t, fx.log, func(line string) bool {
			return strings.Contains(line, " route=/auth/whoami ") && strings.HasSuffix(line, " status=200")
		})
		run(t, fx.log+inWindow(cut, time.Minute)+"\n", fx.signins, fx.people).wantPass(t)
	})

	t.Run("the stack's header request lines fail", func(t *testing.T) {
		dir := signInCheckStep(t, headerRequestLines(ws), nil, ws)
		r := signInCheckOver(t, dir, fx.scenarioAt, nil)
		r.wantFail(t, map[string][]string{
			"unsigned callers": {"caller=caller-a@example.test"},
			"scenario clients": {"dispatch-map-scenario/client-00, which has no request line in the window"},
		})
	})
}

//nolint:paralleltest // it clears the PG* variables that pgx reads (t.Setenv).
func TestSignInCheckCLIReadsConfirmedMembershipFromPostgres(t *testing.T) {
	bin := os.Getenv("PGBIN")
	binary := os.Getenv("LOADTEST_TEST_BINARY")
	root := cmp.Or(os.Getenv("RUNFILES_DIR"), os.Getenv("TEST_SRCDIR"))
	if bin == "" || binary == "" || root == "" {
		const why = "run //packages/envoy/loadtest:loadtest_signin_postgres_test with its pinned PostgreSQL and loadgen runfiles"
		if os.Getenv("TEST_SRCDIR") != "" || os.Getenv("RUNFILES_DIR") != "" || os.Getenv("GITHUB_ACTIONS") == "true" {
			t.Fatal(why)
		}
		t.Skip(why)
	}
	if !filepath.IsAbs(bin) || !filepath.IsLocal(filepath.FromSlash(binary)) || binary == "." {
		t.Fatalf("invalid runfile tool paths PGBIN=%q LOADTEST_TEST_BINARY=%q", bin, binary)
	}
	for _, pair := range os.Environ() {
		name, _, _ := strings.Cut(pair, "=")
		if strings.HasPrefix(name, "PG") {
			t.Setenv(name, "")
		}
	}
	ctx := testwait.Context(t)
	data := filepath.Join(t.TempDir(), "data")
	initdb := exec.CommandContext(ctx, filepath.Join(bin, "initdb"), "-D", data, "-U", "postgres",
		"--auth=trust", "--encoding=UTF8", "--locale=C", "--no-sync", "--no-instructions")
	initdb.Env = []string{"TZ=UTC"}
	if out, err := initdb.CombinedOutput(); err != nil {
		t.Fatalf("initialize the owned PostgreSQL cluster: %v\n%s", err, out)
	}
	fd, port, err := testport.Reserve(&syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Close(fd) })
	cmd := exec.Command(filepath.Join(bin, "postgres"), "-D", data, "-p", fmt.Sprint(port),
		"-c", "listen_addresses=127.0.0.1", "-c", "unix_socket_directories=",
		"-c", "shared_preload_libraries=", "-c", "dynamic_shared_memory_type=mmap", "-c", "fsync=off")
	cmd.Env = []string{"TZ=UTC"}
	server := cmdtest.Start(t, "signin-check's owned PostgreSQL", cmd)
	t.Cleanup(func() {
		select {
		case <-server.Exited:
		default:
			server.Terminate(t)
			server.WaitExit(t, "SIGTERM")
		}
		if !server.Cmd.ProcessState.Success() {
			t.Errorf("owned PostgreSQL exited with %v:\n%s", server.Cmd.ProcessState, server.Output)
		}
	})
	adminURL := fmt.Sprintf("postgres://postgres@127.0.0.1:%d/postgres?sslmode=disable", port)
	var admin *pgx.Conn
	if err := testwait.Until(t, "the owned PostgreSQL cluster to accept a connection", func() (error, bool) {
		select {
		case <-server.Exited:
			t.Fatalf("owned PostgreSQL exited before readiness:\n%s", server.Output)
		default:
		}
		var connErr error
		admin, connErr = pgx.Connect(ctx, adminURL)
		return connErr, connErr == nil
	}); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = admin.Close(context.Background()) }()
	if _, err := admin.Exec(ctx, `create database dispatch`); err != nil {
		t.Fatal(err)
	}
	db, err := pgx.Connect(ctx, fmt.Sprintf("postgres://postgres@127.0.0.1:%d/dispatch?sslmode=disable", port))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close(context.Background()) }()
	if _, err := db.Exec(ctx, `create table public.people (
		email text primary key check (email <> '' and email = lower(email)),
		signed_in_at timestamptz not null default now(),
		refresh_token text,
		confirmed_at timestamptz,
		check ((refresh_token is null) = (confirmed_at is null))
	)`); err != nil {
		t.Fatal(err)
	}
	fx := readSignInCheckFixtures(t)
	scenarioAbs, err := filepath.Abs(fx.scenarioAt)
	if err != nil {
		t.Fatal(err)
	}
	before := fx.windowStart.Add(-time.Second).UTC().Truncate(time.Microsecond)
	for _, s := range fx.signins {
		if _, err := db.Exec(ctx, `insert into public.people (email, refresh_token, confirmed_at) values ($1, 'tok', $2)`, s.Login, before); err != nil {
			t.Fatal(err)
		}
	}
	dir := signInCheckStep(t, fx.log, fx.signins, fx.windowStart)
	stack := stackFile{Name: "signin-check-owned", Root: data, DispatchToken: "unused", ListenerToken: "unused",
		Ports: stackPorts{Postgres: port, NATS: 1, NATSMonitor: 1, Listener: 1, Dispatch: 1, Pprof: 1, Metrics: 1}}
	body, err := json.Marshal(stack)
	if err != nil {
		t.Fatal(err)
	}
	stackPath := filepath.Join(dir, "stack.json")
	if err := os.WriteFile(stackPath, body, 0o600); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(root, filepath.FromSlash(binary))
	run := func(stackArg string) (string, error) {
		t.Helper()
		cli := exec.CommandContext(ctx, exe, "signin-check", "--step", dir, "--scenario", scenarioAbs, "--stack", stackArg)
		cli.Env = []string{"HOME=" + dir, "TZ=UTC"}
		out, err := cli.CombinedOutput()
		return string(out), err
	}
	if out, err := run(stackPath); err != nil || !strings.Contains(out, "verdict: pass") {
		t.Fatalf("the CLI rejected memberships confirmed before the window (%v):\n%s", err, out)
	}
	const login = "person-3@loadtest.test"
	during := fx.windowStart.Add(time.Second).UTC().Truncate(time.Microsecond)
	tag, err := db.Exec(ctx, `update public.people set confirmed_at = $1 where email = $2`, during, login)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("set the in-window confirmation: rows=%d, err=%v", tag.RowsAffected(), err)
	}
	out, err := run(stackPath)
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Errorf("CLI exit = %v, want exit 1 for the in-window membership:\n%s", err, out)
	}
	want := login + ": its confirmed_at " + during.Format(time.RFC3339Nano) + " is not before the window's start"
	if !strings.Contains(out, "FAIL: memberships:") || !strings.Contains(out, want) || strings.Contains(out, "verdict: pass") {
		t.Errorf("CLI did not reject the stored in-window confirmation %q:\n%s", want, out)
	}
	badOut, badErr := run(filepath.Join(dir, "absent-stack.json"))
	if !errors.As(badErr, &exit) || exit.ExitCode() != 1 || !strings.Contains(badOut, "read stack") {
		t.Errorf("CLI did not refuse an absent stack.json (err=%v):\n%s", badErr, badOut)
	}
}
