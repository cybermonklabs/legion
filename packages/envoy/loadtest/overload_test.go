package main

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

func TestEachClientRepeatsByItsOwnRule(t *testing.T) {
	t.Parallel()
	refusedAt := func(status int, code string, retryAfter time.Duration) callResult {
		return callResult{status: status, code: code, retryAfter: retryAfter}
	}
	overloaded := refusedAt(http.StatusTooManyRequests, codeOverloaded, 3*time.Second)
	busy := refusedAt(http.StatusServiceUnavailable, codeDatabaseBusy, time.Second)
	queueFull := refusedAt(http.StatusTooManyRequests, codeEditQueueFull, 0)
	inFlight := refusedAt(http.StatusConflict, contracts.IdempotencyKeyInFlight, 0)
	silent := callResult{err: context.DeadlineExceeded, connFailure: responseTimeout}
	reset := callResult{err: io.ErrUnexpectedEOF, connFailure: connReset}
	command20 := func(first ...time.Duration) []time.Duration {
		out := slices.Clone(first)
		for sum := total(first); sum < 55*time.Second; sum += 3 * time.Second {
			out = append(out, 3*time.Second)
		}
		return out
	}
	gone := refusedAt(http.StatusNotFound, "ISSUE_NOT_FOUND", 0)
	command, commandKeyed := repeatClient{}, repeatClient{write: true, keyed: true}
	page, pageKeyed := repeatClient{page: true}, repeatClient{page: true, write: true, keyed: true}
	for _, row := range []struct {
		name    string
		client  repeatClient
		method  string
		answers []callResult
		waits   []time.Duration
		ends    bool
	}{
		{"command read, refused", command, http.MethodGet, []callResult{overloaded, overloaded, overloaded}, []time.Duration{3 * time.Second, 3 * time.Second}, true},
		{"command read, busy", command, http.MethodGet, []callResult{busy, busy, busy}, []time.Duration{time.Second, time.Second}, true},
		{"command unkeyed write, busy", command, http.MethodPost, []callResult{busy}, nil, true},
		{"command keyed write, busy", commandKeyed, http.MethodPost, []callResult{busy, busy, busy, busy, busy}, []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second}, true},
		{"command keyed write, asked to wait past its time", commandKeyed, http.MethodPost, []callResult{refusedAt(http.StatusTooManyRequests, codeOverloaded, 31*time.Second)}, nil, true},
		{"command keyed write, the queue is full", commandKeyed, http.MethodPost, slices.Repeat([]callResult{queueFull}, 9), []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 8 * time.Second, 8 * time.Second, 8 * time.Second, 8 * time.Second}, true},
		{"command keyed write, still running", commandKeyed, http.MethodPost, slices.Repeat([]callResult{inFlight}, 100),
			append(append(command20(time.Second, 2*time.Second), slices.Repeat([]time.Duration{10 * time.Second}, 60)...), 3*time.Second), true},
		{"command keyed write, silent", commandKeyed, http.MethodPost, slices.Repeat([]callResult{silent}, 4), []time.Duration{time.Second, 2 * time.Second, 3 * time.Second, 3 * time.Second}, false},
		{"command keyed write, refused once a try was silent", commandKeyed, http.MethodPost, append([]callResult{silent}, slices.Repeat([]callResult{busy}, 6)...),
			[]time.Duration{time.Second, 2 * time.Second, 3 * time.Second, 3 * time.Second, 3 * time.Second, 3 * time.Second, 3 * time.Second}, false},
		{"command keyed write, cut", commandKeyed, http.MethodPost, slices.Repeat([]callResult{reset}, 6), []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second}, true},
		{"command call that stores nothing, still running", repeatClient{write: true, keyed: true, storesNothing: true}, http.MethodPost, slices.Repeat([]callResult{inFlight}, 100), command20(time.Second, 2*time.Second)[:19], true},
		{"command upload, silent", repeatClient{write: true, keyed: true, upload: true}, http.MethodPost, slices.Repeat([]callResult{silent}, 6), []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second}, true},
		{"command keyed write, not found", commandKeyed, http.MethodPost, []callResult{gone}, nil, true},
		{"page read, busy", page, http.MethodGet, []callResult{busy, busy, busy}, []time.Duration{time.Second, time.Second}, true},
		{"page read, no answer", page, http.MethodGet, []callResult{silent, silent, silent}, []time.Duration{500 * time.Millisecond, 500 * time.Millisecond}, true},
		{"page read, not found", page, http.MethodGet, []callResult{gone}, nil, true},
		{"page keyed write, no answer", pageKeyed, http.MethodPost, slices.Repeat([]callResult{silent}, 8), []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 30 * time.Second, 30 * time.Second, 30 * time.Second}, false},
		{"page keyed write, refused", pageKeyed, http.MethodPost, slices.Repeat([]callResult{overloaded}, 9), slices.Repeat([]time.Duration{3 * time.Second}, 9), false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			now := time.Unix(1000, 0)
			state := &repeatState{client: row.client, started: now, random: func() float64 { return 0 }}
			var waits []time.Duration
			ended := false
			for _, answer := range row.answers {
				state.try++
				wait, again := state.next(now, now, row.method, answer)
				if !again {
					ended = true
					break
				}
				waits = append(waits, wait)
				now = now.Add(wait)
			}
			if !slices.Equal(waits, row.waits) || ended != row.ends {
				t.Errorf("waited %v and ended %t, want %v and %t", waits, ended, row.waits, row.ends)
			}
		})
	}
}

func total(waits []time.Duration) (sum time.Duration) {
	for _, w := range waits {
		sum += w
	}
	return sum
}

func TestTheCommandAsksASilentReadASecondTime(t *testing.T) {
	t.Parallel()
	l, err := newAttemptLog(t.TempDir(), "loadgen-replay/n")
	if err != nil {
		t.Fatal(err)
	}
	l.until.Store(math.MaxInt64)
	var asked atomic.Int64
	r := &repeatedRequest{log: l, id: 7, method: http.MethodGet, route: "/r", send: func(ctx context.Context, agent string) callResult {
		if asked.Add(1) == 1 {
			<-ctx.Done()
			return callResult{err: ctx.Err(), connFailure: connReset}
		}
		return callResult{status: http.StatusOK, body: []byte(agent)}
	}}
	got := r.askTwice(t.Context(), 10*time.Millisecond)
	if got.res.status != http.StatusOK || string(got.res.body) != "loadgen-replay/n/7.2" || got.try != 2 {
		t.Errorf("the read answered %+v, want the second ask's answer", got)
	}
	if err := l.close(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(l.file.Name()), attemptsFile))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "\t"+superseded+"\t") {
		t.Errorf("the first ask is not recorded as %s:\n%s", superseded, raw)
	}
}

func TestStepsSetTheRateOfTheirMinutes(t *testing.T) {
	t.Parallel()
	steps, err := parseOverloadSteps("reference=2m@1,overload=1m@2.5,after=2m@1")
	if err != nil {
		t.Fatal(err)
	}
	in := overloadSchedule(steps, time.Date(2026, 11, 30, 22, 0, 0, 0, time.UTC))
	setup := &mixSetup{opt: mixReplayOptions{schedule: in}}
	start := time.Unix(0, 0)
	win := start.Add(30 * time.Second)
	rateAt := func(at time.Time) float64 {
		var rate float64
		for _, s := range setup.mixRatePlan(100, start, win) {
			if !at.Before(s.from) {
				rate = s.rate
			}
		}
		return rate
	}
	for at, want := range map[time.Duration]float64{10 * time.Second: 100, 31 * time.Second: 100, 151 * time.Second: 250, 209 * time.Second: 250, 211 * time.Second: 100} {
		if got := rateAt(start.Add(at)); got != want {
			t.Errorf("%s after the start the rate is %g, want %g", at, got, want)
		}
	}
	for _, wrong := range []string{"a=90s@1", "a=1m", "a=1m@0", "a=61m@1", "a=1m@1,a=1m@2", "=1m@1"} {
		if _, err := parseOverloadSteps(wrong); err == nil {
			t.Errorf("-steps %s was taken", wrong)
		}
	}
}

func startHeldProxy(t *testing.T) (address string, hold *proxyHold, dialed *atomic.Int64) {
	t.Helper()
	echo, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = echo.Close(); _ = ln.Close() })
	dialed = &atomic.Int64{}
	go func() {
		for {
			conn, err := echo.Accept()
			if err != nil {
				return
			}
			dialed.Add(1)
			go func() { _, _ = io.Copy(conn, conn); _ = conn.Close() }()
		}
	}()
	hold = &proxyHold{}
	go func() { _ = serveProxy(ln, echo.Addr().String(), 0, nil, hold, newLogger("proxy", io.Discard)) }()
	return ln.Addr().String(), hold, dialed
}

func TestAFrozenProxyPassesNothingAndClosesNothing(t *testing.T) {
	t.Parallel()
	address, hold, _ := startHeldProxy(t)
	control := httptest.NewServer(hold.handler())
	defer control.Close()
	open, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	defer open.Close()
	say := func(conn net.Conn, words []byte, within time.Duration) error {
		if _, err := conn.Write(words); err != nil {
			return err
		}
		_ = conn.SetReadDeadline(time.Now().Add(within))
		got := make([]byte, len(words))
		_, err := io.ReadFull(conn, got)
		return err
	}
	if err := say(open, []byte("12345678"), 5*time.Second); err != nil {
		t.Fatalf("before the freeze: %v", err)
	}
	stall := frozenProxy(control.URL, freezeAll, time.Minute)
	if err := stall.begin(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := say(open, []byte("abcdefgh"), 200*time.Millisecond); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Errorf("a frozen proxy answered %v, want silence on an open connection", err)
	}
	if err := stall.end(t.Context()); err != nil {
		t.Fatal(err)
	}
	_ = open.SetReadDeadline(time.Now().Add(5 * time.Second))
	got := make([]byte, 8)
	if _, err := io.ReadFull(open, got); err != nil || string(got) != "abcdefgh" {
		t.Errorf("after the thaw the open connection read %q, %v", got, err)
	}
	cancels := frozenProxy(control.URL, freezeCancels, time.Minute)
	if err := cancels.begin(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := say(open, []byte("statement"), 5*time.Second); err != nil {
		t.Errorf("with the cancel requests held, a statement got %v", err)
	}
	request := binary.BigEndian.AppendUint32(nil, pgCancelRequestLength)
	request = binary.BigEndian.AppendUint32(request, pgCancelRequestCode)
	request = append(request, 1, 2, 3, 4, 5, 6, 7, 8)
	cancel, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	defer cancel.Close()
	if err := say(cancel, request, 200*time.Millisecond); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Errorf("a held cancel request got %v, want silence", err)
	}
	if err := cancels.end(t.Context()); err != nil {
		t.Fatal(err)
	}
	_ = cancel.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.ReadFull(cancel, make([]byte, len(request))); err != nil {
		t.Errorf("after the thaw the cancel request got %v", err)
	}
}

const overloadFakeServer = "LOADTEST_OVERLOAD_FAKE_SERVER"

func init() {
	address := os.Getenv(overloadFakeServer)
	if address == "" {
		return
	}
	var deaf atomic.Bool
	mux := http.NewServeMux()
	mux.HandleFunc("/deaf", func(http.ResponseWriter, *http.Request) { deaf.Store(true) })
	mux.HandleFunc("/unready", func(http.ResponseWriter, *http.Request) { _ = os.WriteFile(os.Getenv("UNREADY"), nil, 0o600) })
	mux.HandleFunc("/pid", func(w http.ResponseWriter, _ *http.Request) { _, _ = fmt.Fprint(w, os.Getpid()) })
	mux.HandleFunc("/livez", func(w http.ResponseWriter, r *http.Request) {
		if deaf.Load() {
			<-r.Context().Done()
		}
	})
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, _ *http.Request) {
		if _, err := os.Stat(os.Getenv("UNREADY")); err == nil {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	})
	fmt.Fprintln(os.Stderr, http.ListenAndServe(address, mux))
	os.Exit(1)
}

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func TestThePodsServeAndStartAgainAsKubernetesDoes(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	shared := fmt.Sprintf("127.0.0.1:%d", freePort(t))
	spec := podsSpec{Listen: []string{shared}, Events: filepath.Join(dir, "events"), State: filepath.Join(dir, "state")}
	for i := range 3 {
		p := podSpec{Aside: i == 2, Name: fmt.Sprintf("dispatch-%d", i), Binary: self, Port: freePort(t), EnvFile: filepath.Join(dir, fmt.Sprintf("env-%d", i)), Log: filepath.Join(dir, fmt.Sprintf("log-%d", i))}
		if err := os.WriteFile(p.EnvFile, fmt.Appendf(nil, "%s=%s\nUNREADY=%s\n", overloadFakeServer, p.address(), filepath.Join(dir, fmt.Sprintf("unready-%d", i))), 0o600); err != nil {
			t.Fatal(err)
		}
		spec.Pods = append(spec.Pods, p)
	}
	k, err := newPodKeeper(spec, 5*time.Second, newLogger("pods", io.Discard))
	if err != nil {
		t.Fatal(err)
	}
	quick := func(p podProbe) podProbe {
		p.delay, p.period, p.timeout = 0, 50*time.Millisecond, 500*time.Millisecond
		return p
	}
	k.startup, k.liveness, k.readiness = quick(k.startup), quick(k.liveness), quick(k.readiness)
	k.startup.failures = 600
	ctx, stop := context.WithCancel(t.Context())
	ran := make(chan error, 1)
	go func() { ran <- k.run(ctx) }()
	defer func() {
		stop()
		if err := <-ran; err != nil {
			t.Error(err)
		}
	}()
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: 5 * time.Second}
	ask := func(address, path string) (int, string) {
		resp, err := client.Get("http://" + address + path)
		if err != nil {
			return 0, err.Error()
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(body)
	}
	until := func(what string, held func() bool) {
		t.Helper()
		for end := time.Now().Add(60 * time.Second); !held(); time.Sleep(20 * time.Millisecond) {
			if time.Now().After(end) {
				events, _ := os.ReadFile(spec.Events)
				t.Fatalf("not within a minute: %s\n%s", what, events)
			}
		}
	}
	state := func(i int) podState {
		k.mu.Lock()
		defer k.mu.Unlock()
		return k.states[i]
	}
	until("both servers and the worker ready", func() bool { return state(0).Ready && state(1).Ready && state(2).Ready })
	seen := map[string]bool{}
	until("both servers behind the address", func() bool {
		if status, pid := ask(shared, "/pid"); status == http.StatusOK {
			seen[pid] = true
		}
		return len(seen) == 2
	})
	ask(spec.Pods[1].address(), "/unready")
	until("the server that is not ready is out", func() bool { return !state(1).Ready })
	for range 20 {
		if status, pid := ask(shared, "/pid"); status != http.StatusOK || pid != fmt.Sprint(state(0).PID) {
			t.Fatalf("with one server ready, the address answered %d %s, want process %d", status, pid, state(0).PID)
		}
	}
	first := state(0).PID
	ask(spec.Pods[0].address(), "/deaf")
	until("the server that is not alive starts again", func() bool { return state(0).Ready && state(0).PID != first })
	ask(spec.Pods[0].address(), "/unready")
	until("no server ready", func() bool { return !state(0).Ready })
	if !state(2).Ready {
		t.Fatal("the worker is not ready, so the next answer does not show that the address passes it by")
	}
	if status, body := ask(shared, "/pid"); status != http.StatusServiceUnavailable {
		t.Errorf("with no server ready, the address answered %d %s, want 503", status, body)
	}
	events, err := readJSONLines[podEvent](spec.Events)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range events {
		if e.Event == podNotReady && (e.Since.IsZero() || !e.Since.Before(e.At)) {
			t.Errorf("%s left the address at %s and first failed its probe at %s, want an earlier moment", e.Pod, e.At, e.Since)
		}
	}
	if !slices.ContainsFunc(events, func(e podEvent) bool {
		return e.Pod == "dispatch-0" && e.Event == podKilled && e.Cause == "its liveness probe failed"
	}) {
		t.Errorf("the events name no server killed for its liveness probe: %+v", events)
	}
}

type fakeLocalProbe struct {
	address, dir, database string
	databases              []string
}

func (p fakeLocalProbe) serverAddr(context.Context) (string, error)      { return p.address, nil }
func (p fakeLocalProbe) currentDatabase(context.Context) (string, error) { return p.database, nil }
func (p fakeLocalProbe) listDatabases(context.Context) ([]string, error) { return p.databases, nil }
func (p fakeLocalProbe) serverVersion(context.Context) (string, error)   { return "18.0", nil }
func (p fakeLocalProbe) dataDirectory(context.Context) (string, error)   { return p.dir, nil }

func TestTheLocalTargetTakesTheStacksOwnPostgresAlone(t *testing.T) {
	t.Parallel()
	data, other := t.TempDir(), t.TempDir()
	link := filepath.Join(t.TempDir(), "data")
	if err := errors.Join(os.Symlink(data, link),
		os.WriteFile(filepath.Join(data, "postmaster.pid"), []byte("1\n"+data+"\n0\n5431\n\n127.0.0.1\n"), 0o600)); err != nil {
		t.Fatal(err)
	}
	const dsn = "postgres://postgres@127.0.0.1:5431/dispatch?sslmode=disable"
	own := fakeLocalProbe{address: "127.0.0.1", dir: data, database: "dispatch", databases: []string{"dispatch", "dispatch_seed", "postgres", "template0", "template1"}}
	with := func(change func(*fakeLocalProbe)) fakeLocalProbe {
		p := own
		change(&p)
		return p
	}
	for _, row := range []struct {
		name    string
		target  localCopyTarget
		probe   fakeLocalProbe
		refusal string
	}{
		{"the stack's own", localCopyTarget{dsn, link}, own, ""},
		{"a name for the host", localCopyTarget{strings.Replace(dsn, "127.0.0.1", "localhost", 1), data}, own, "neither 127.0.0.1 nor ::1"},
		{"another machine", localCopyTarget{strings.Replace(dsn, "127.0.0.1", "192.0.2.4", 1), data}, own, "neither 127.0.0.1 nor ::1"},
		{"a second host", localCopyTarget{strings.Replace(dsn, "5431", "5431,192.0.2.4:5431", 1), data}, own, "second host"},
		{"a proxy on the loopback address", localCopyTarget{dsn, data}, with(func(p *fakeLocalProbe) { p.address = "192.0.2.4" }), "passes the connection on"},
		{"another data directory", localCopyTarget{dsn, data}, with(func(p *fakeLocalProbe) { p.dir = other }), "not one directory"},
		{"a directory of another machine", localCopyTarget{dsn, data}, with(func(p *fakeLocalProbe) { p.dir = "/pgdata/remote" }), "data_directory"},
		{"another port", localCopyTarget{strings.Replace(dsn, "5431", "5432", 1), data}, own, "names port 5431"},
		{"no server on the directory", localCopyTarget{dsn, other}, with(func(p *fakeLocalProbe) { p.dir = other }), "no server runs"},
		{"a database of someone else", localCopyTarget{dsn, data}, with(func(p *fakeLocalProbe) { p.databases = append([]string{"payroll"}, p.databases...) }), "payroll"},
		{"the wrong database", localCopyTarget{dsn, data}, with(func(p *fakeLocalProbe) { p.database = "postgres" }), "current_database()"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, err := row.target.guard(t.Context(), row.probe)
			switch {
			case row.refusal == "" && err != nil:
				t.Errorf("refused: %v", err)
			case row.refusal != "" && (err == nil || !strings.Contains(err.Error(), row.refusal)):
				t.Errorf("answered %v, want a refusal that names %q", err, row.refusal)
			}
		})
	}
}

type overloadTraffic struct {
	perSecond, refusedPerSecond, latePerSecond int
	ms, refusedMs                              float32
	silentPerSecond                            int
}

func overloadRunOf(t *testing.T, traffic func(second int, step string) overloadTraffic) *overloadData {
	t.Helper()
	steps, err := parseOverloadSteps("reference=2m@1,overload=2m@2.3,after=3m@1")
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	d := &overloadData{dir: "run", byName: map[string]int{}, servers: []string{"0", "1"}, failOnly: map[string]bool{}, steps: placeOverloadSteps(steps, start)}
	read := d.entry(http.MethodGet, "/api/v1/issues/{key}")
	for second := range 7 * 60 {
		at := start.Add(time.Duration(second) * time.Second)
		add := func(n int, change func(*overloadTry)) {
			for i := range n {
				try := overloadTry{entry: read, sent: at.Add(time.Duration(i) * time.Second / time.Duration(n)).UnixNano(), status: http.StatusOK, line: http.StatusOK, server: int8(i % 2), first: true}
				change(&try)
				d.tries = append(d.tries, try)
			}
		}
		w := traffic(second, d.stepAt(at))
		add(w.perSecond, func(t *overloadTry) { t.ms, t.serverMs = w.ms, w.ms })
		add(w.refusedPerSecond, func(t *overloadTry) {
			t.status, t.code, t.ms, t.serverMs = http.StatusTooManyRequests, codeOverloaded, w.refusedMs, w.refusedMs
		})
		add(w.latePerSecond, func(t *overloadTry) {
			t.status, t.code, t.ms, t.serverMs = http.StatusServiceUnavailable, codeDatabaseBusy, 2500, 2500
		})
		add(w.silentPerSecond, func(t *overloadTry) { t.status, t.failure, t.serverMs = 0, responseTimeout, -1 })
	}
	return d
}

func TestTheJudgePassesARightServerAndFailsEachFault(t *testing.T) {
	t.Parallel()
	right := func(_ int, step string) overloadTraffic {
		if step == stepOverload {
			return overloadTraffic{perSecond: 200, ms: 250, refusedPerSecond: 60, refusedMs: 1050}
		}
		return overloadTraffic{perSecond: 180, ms: 40}
	}
	busy := func(first, later, afterCommit int32) func(*overloadData) {
		return func(d *overloadData) {
			for i := range d.tries {
				if d.tries[i].code == codeDatabaseBusy {
					d.tries[i].firstWaitMs, d.tries[i].laterWaitMs, d.tries[i].afterCommit = first, later, afterCommit
				}
			}
		}
	}
	in := func(step string, change func(*overloadTraffic)) func(int, string) overloadTraffic {
		return func(second int, at string) overloadTraffic {
			w := right(second, at)
			if at == step {
				change(&w)
			}
			return w
		}
	}
	each := func(nth int, step string, change func(*overloadTry)) func(*overloadData) {
		return func(d *overloadData) {
			for i := range d.tries {
				if t := &d.tries[i]; i%nth == 0 && (step == "" || d.stepAt(time.Unix(0, t.sent)) == step) {
					change(t)
				}
			}
		}
	}
	cut := func(t *overloadTry) {
		if t.status == http.StatusOK {
			t.failure = connReset
		}
	}
	reconnect := func(sockets int, change func(*overloadData)) func(*overloadData) {
		return func(d *overloadData) {
			d.closed = &overloadReconnect{At: d.steps[0].From, Sockets: sockets, Wanted: 150}
			change(d)
		}
	}
	frozen := func(slowFor time.Duration) func(*overloadData) {
		return func(d *overloadData) {
			from := d.steps[2].From.Add(90 * time.Second)
			to := from.Add(15 * time.Second)
			d.stalls = []overloadStall{{Kind: stallDatabase, From: from, To: to}}
			each(1, "", func(t *overloadTry) {
				switch at := time.Unix(0, t.sent); {
				case !at.Before(from) && at.Before(to):
					t.status, t.failure, t.serverMs = 0, responseTimeout, -1
				case !at.Before(to) && at.Before(to.Add(slowFor)):
					t.serverMs = 1500
				}
			})(d)
		}
	}
	stored := func(counts ...int) func(*overloadData) {
		return func(d *overloadData) {
			d.stored = &effectsInput{}
			for _, n := range counts {
				d.stored.Writes = append(d.stored.Writes, effectsWrite{Kind: "POST /x", DBCount: n})
			}
		}
	}
	for _, row := range []struct {
		name    string
		traffic func(int, string) overloadTraffic
		change  func(*overloadData)
		fails   []string
	}{
		{"a right server", right, nil, nil},
		{"slow at the reference load", in(stepReference, func(w *overloadTraffic) { w.ms = 400 }), nil, []string{"a"}},
		{"failures at the reference load", in(stepReference, func(w *overloadTraffic) { w.silentPerSecond = 1 }), nil, []string{"a"}},
		{"no refusal in the overload", in(stepOverload, func(w *overloadTraffic) { w.refusedPerSecond = 0 }), nil, []string{"c", "d"}},
		{"answers fall away in the overload", in(stepOverload, func(w *overloadTraffic) { w.perSecond = 150 }), nil, []string{"c"}},
		{"slow refusals", in(stepOverload, func(w *overloadTraffic) { w.refusedMs = 2100 }), nil, []string{"d"}},
		{"refusals after the start", in(stepOverload, func(w *overloadTraffic) { w.latePerSecond = 1 }), nil, []string{"g"}},
		{"late refusals of requests that had no connection yet", in(stepOverload, func(w *overloadTraffic) { w.latePerSecond = 1 }), busy(500, 0, 0), nil},
		{"late refusals of requests that waited for a first connection and for a later one", in(stepOverload, func(w *overloadTraffic) { w.latePerSecond = 1 }), busy(400, 2000, 0), []string{"g"}},
		{"late refusals of requests that waited for a first connection and after their commit", in(stepOverload, func(w *overloadTraffic) { w.latePerSecond = 1 }), busy(400, 0, 2000), []string{"g"}},
		{"late refusals whose line names no wait", in(stepOverload, func(w *overloadTraffic) { w.latePerSecond = 1 }), busy(0, 0, 0), []string{"g"}},
		{"it does not recover", in("after", func(w *overloadTraffic) { w.ms = 1500 }), nil, []string{"e"}},
		{"it recovers within the minute", func(second int, step string) overloadTraffic {
			w := right(second, step)
			if step == "after" && second < 4*60+58 {
				w.ms = 1500
			}
			return w
		}, nil, nil},
		{"a server starts again in the overload", right, func(d *overloadData) {
			d.events = append(d.events, podEvent{At: d.steps[1].From.Add(time.Second), Pod: "dispatch-1", Event: podEnded, Cause: podOutOfMemory})
		}, []string{"f"}},
		{"a server leaves the address in the overload", right, func(d *overloadData) {
			d.events = append(d.events, podEvent{At: d.steps[1].From.Add(time.Second), Pod: "dispatch-1", Event: podNotReady})
		}, []string{"f"}},
		{"a server leaves the address after it", right, func(d *overloadData) {
			d.events = append(d.events, podEvent{At: d.steps[2].From.Add(time.Second), Pod: "dispatch-1", Event: podNotReady})
		}, nil},
		{"a server stops answering as the overload ends", right, func(d *overloadData) {
			d.events = append(d.events, podEvent{At: d.steps[2].From.Add(6 * time.Second), Since: d.steps[2].From.Add(-5 * time.Second), Pod: "dispatch-1", Event: podNotReady})
		}, []string{"f"}},
		{"a server stands outside the address as the overload begins", right, func(d *overloadData) {
			d.events = append(d.events, podEvent{At: d.steps[0].From.Add(time.Second), Pod: "dispatch-1", Event: podNotReady})
		}, []string{"f"}},
		{"a server came back before the overload", right, func(d *overloadData) {
			d.events = append(d.events, podEvent{At: d.steps[0].From.Add(time.Second), Pod: "dispatch-1", Event: podNotReady}, podEvent{At: d.steps[0].From.Add(9 * time.Second), Pod: "dispatch-1", Event: podReady})
		}, nil},
		{"the worker starts again", right, func(d *overloadData) {
			d.events = append(d.events, podEvent{At: d.steps[2].From.Add(time.Second), Pod: "worker", Event: podKilled, Aside: true}, podEvent{At: d.steps[2].From.Add(3 * time.Second), Pod: "worker", Event: podEnded, Aside: true})
		}, []string{"f"}},
		{"the worker is not ready for a while", right, func(d *overloadData) {
			d.events = append(d.events, podEvent{At: d.steps[1].From.Add(time.Second), Pod: "worker", Event: podNotReady, Aside: true}, podEvent{At: d.steps[1].To.Add(-time.Second), Pod: "worker", Event: podReady, Aside: true})
		}, nil},
		{"answers whose request line is lost", right, each(50, stepReference, func(t *overloadTry) { t.serverMs = -1 }), []string{"a"}},
		{"reads that hang until a second ask answers", right, each(50, "", func(t *overloadTry) {
			t.status, t.failure, t.serverMs = 0, superseded, 10000
		}), []string{"a", "e"}},
		{"a few reads that a second ask overtook", right, each(500, "", func(t *overloadTry) {
			t.status, t.failure, t.serverMs = 0, superseded, 10000
		}), nil},
		{"slow after the overload, with fewer requests in the judged minutes than in the step", in("after", func(w *overloadTraffic) { w.perSecond, w.ms = 70, 1500 }), nil, []string{"e"}},
		{"slow after the overload, with too few requests in the step", in("after", func(w *overloadTraffic) { w.perSecond, w.ms = 50, 1500 }), nil, nil},
		{"a few overtaken reads of a family that is judged on failures alone", right, func(d *overloadData) {
			d.failOnly[string(familyIssueRead)+" read"] = true
			each(500, "", func(t *overloadTry) { t.status, t.failure, t.serverMs = 0, superseded, 10000 })(d)
		}, []string{"a", "e"}},
		{"answers cut in the middle", right, each(50, stepReference, cut), []string{"a"}},
		{"answers that the server aborted", right, each(50, stepReference, func(t *overloadTry) { t.aborted = true }), []string{"a"}},
		{"answers cut in the overload are no successes", right, each(4, stepOverload, cut), []string{"c"}},
		{"refusals that leave after their client", right, each(30, stepOverload, func(t *overloadTry) {
			if t.code == codeOverloaded {
				t.status, t.code, t.failure, t.lineCode, t.ms, t.serverMs = 0, "", responseTimeout, codeOverloaded, 15000, 16000
			}
		}), []string{"d"}},
		{"another 503 is no refusal", right, each(1, stepOverload, func(t *overloadTry) {
			if t.code == codeOverloaded {
				t.status, t.code = http.StatusServiceUnavailable, codeRequestTimeout
			}
		}), []string{"c", "d"}},
		{"no request after the overload", in("after", func(w *overloadTraffic) { w.perSecond = 0 }), nil, []string{"e"}},
		{"the database freezes after the overload", right, frozen(50 * time.Second), nil},
		{"slow for longer than a minute after the database froze", right, frozen(75 * time.Second), []string{"e"}},
		{"each answered write is stored once", right, stored(1, 1), nil},
		{"a write is stored twice", right, stored(1, 2), []string{"h"}},
		{"no write was answered", right, stored(), []string{"h"}},
		{"every live page reconnects", right, reconnect(150, func(*overloadData) {}), nil},
		{"fewer live pages than asked for", right, reconnect(10, func(*overloadData) {}), []string{"live"}},
		{"slow in the minute in which the pages reconnect", right, reconnect(150, func(d *overloadData) {
			each(66, "", func(t *overloadTry) {
				if t.sent < d.closed.At.Add(time.Minute).UnixNano() {
					t.serverMs = 1500
				}
			})(d)
		}), []string{"live"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			d := overloadRunOf(t, row.traffic)
			if row.change != nil {
				row.change(d)
			}
			var failed []string
			for _, l := range d.judge(d.minutes()) {
				if !l.Pass {
					failed = append(failed, l.Line)
				}
			}
			if !slices.Equal(failed, row.fails) {
				t.Errorf("the judge fails %v, want %v", failed, row.fails)
			}
		})
	}
}

func TestTheWaitsOfEachStepCountTheRequestsAboveEachBound(t *testing.T) {
	t.Parallel()
	d := overloadRunOf(t, func(int, string) overloadTraffic { return overloadTraffic{perSecond: 100, ms: 40} })
	for i := range d.tries {
		try := &d.tries[i]
		if d.stepAt(time.Unix(0, try.sent)) != stepOverload {
			continue
		}
		switch {
		case i%1000 == 0:
			try.waitMs, try.firstWaitMs, try.laterWaitMs = 2001, 501, 1499
		case i%100 == 1, i%100 == 2:
			try.waitMs = 1001
		case i%100 == 3:
			try.waitMs, try.firstWaitMs = 500, 500
		case i%100 == 4:
			try.waitMs, try.firstWaitMs, try.serverMs = 0, 0, -1
		}
	}
	d.waited = map[string]bool{fieldWaits: true, fieldFirstWait: true, fieldLaterWait: true}
	route := http.MethodGet + " /api/v1/issues/{key}"
	none := func(step, of string, requests int) overloadWait {
		return overloadWait{Step: step, Of: of, Requests: requests, Above: []int{0, 0, 0, 0}}
	}
	want := []overloadWait{
		none(stepReference, waitsAll, 12000), none(stepReference, waitsFirst, 12000), none(stepReference, waitsLater, 12000),
		{Step: stepOverload, Of: waitsAll, Requests: 11880, NoLine: 120, P99Ms: 1001, P999Ms: 2001, Longest: 2001, Above: []int{252, 252, 12, 12}, Routes: []string{route + ": 252"}},
		{Step: stepOverload, Of: waitsFirst, Requests: 11880, NoLine: 120, P99Ms: 500, P999Ms: 501, Longest: 501, Above: []int{12, 0, 0, 0}, Routes: []string{route + ": 12"}},
		{Step: stepOverload, Of: waitsLater, Requests: 11880, NoLine: 120, P99Ms: 0, P999Ms: 1499, Longest: 1499, Above: []int{12, 12, 0, 0}, Routes: []string{route + ": 12"}},
		none("after", waitsAll, 18000), none("after", waitsFirst, 18000), none("after", waitsLater, 18000),
	}
	if got := d.waits(); !reflect.DeepEqual(got, want) {
		t.Errorf("the waits read\n%+v, want\n%+v", got, want)
	}
}

func TestARunIsVoidForWhatTheCheckNames(t *testing.T) {
	t.Parallel()
	quiet := func(d *overloadData) {
		for at := d.steps[0].From; !at.After(d.steps[2].To); at = at.Add(5 * time.Second) {
			s := at.Sub(d.steps[0].From).Seconds()
			d.samples = append(d.samples, overloadSample{At: at, CPUSeconds: map[string]float64{partGenerator: 4 * s, partAddress: s, partProxy: s}, OwnCPU: 30 * s, MachineCPU: 30.5 * s})
		}
	}
	cpus := map[string]float64{partGenerator: 16, partAddress: 4, partProxy: 4, partWorker: 4, partPostgres: 32}
	for _, row := range []struct {
		name   string
		change func(*overloadData)
		failed bool
		why    string
	}{
		{"a quiet machine", quiet, false, ""},
		{"no readings", func(*overloadData) {}, false, "no reading of the machine"},
		{"requests dropped at the cap", func(d *overloadData) { quiet(d); d.dropped = 1 }, false, "at its cap"},
		{"requests dropped at the cap of a run that fails", func(d *overloadData) { quiet(d); d.dropped = 1 }, true, ""},
		{"requests left out", func(d *overloadData) { quiet(d); d.unsent = map[string]int64{"GET /x": 2} }, false, "left out 2"},
		{"one request left out of 1,200", func(d *overloadData) { quiet(d); d.unsent = map[string]int64{"GET /x": 1} }, false, ""},
		{"an entry that nobody named", func(d *overloadData) {
			quiet(d)
			d.perDay, d.unnamed = 1e6, []mixLeftOut{{Name: "GET /y", RequestsPerDay: 2000}}
		}, false, "1 in 500 of its requests: GET /y"},
		{"a rare entry that nobody named", func(d *overloadData) {
			quiet(d)
			d.perDay, d.unnamed = 1e6, []mixLeftOut{{Name: "GET /y", RequestsPerDay: 900}}
		}, false, ""},
		{"a reading that failed", func(d *overloadData) { quiet(d); d.samples[3].Error = "no cpu line" }, false, "no cpu line"},
		{"a full address", func(d *overloadData) {
			quiet(d)
			for i := range d.samples {
				d.samples[i].CPUSeconds[partAddress] *= 3.5
			}
		}, false, "the address used 3.5"},
		{"a worker that is the brake", func(d *overloadData) {
			quiet(d)
			for i := range d.samples {
				d.samples[i].CPUSeconds[partServerPrefix+partWorker] = 3.4 * float64(i) * 5
			}
		}, false, "the worker used 3.4 of its 4 CPUs"},
		{"work outside the run", func(d *overloadData) {
			quiet(d)
			for i := range d.samples {
				d.samples[i].MachineCPU *= 1.1
			}
		}, false, "outside the run used"},
		{"work outside a trial on a shared machine", func(d *overloadData) {
			quiet(d)
			d.shared = true
			for i := range d.samples {
				d.samples[i].MachineCPU *= 1.1
			}
		}, false, ""},
		{"writes outside the run", func(d *overloadData) {
			quiet(d)
			for i := range d.samples {
				d.samples[i].MachineWrite = int64(i) * 5 * 70e6
			}
		}, false, "wrote 70 MB/s"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			d := overloadRunOf(t, func(int, string) overloadTraffic { return overloadTraffic{perSecond: 10, ms: 1} })
			row.change(d)
			short, _ := d.tooFewCPUs(d.minutes(), cpus)
			why := strings.Join(append(d.void(d.minutes(), cpus, row.failed), short...), "; ")
			if row.why == "" && why != "" || !strings.Contains(why, row.why) {
				t.Errorf("void for %q, want %q", why, row.why)
			}
		})
	}
}

func TestAWorkerWithProductionsCPUsVoidsNoRun(t *testing.T) {
	t.Parallel()
	d := overloadRunOf(t, func(int, string) overloadTraffic { return overloadTraffic{perSecond: 1, ms: 1} })
	for i := range 90 {
		s := float64(i) * 5
		d.samples = append(d.samples, overloadSample{At: d.steps[0].From.Add(time.Duration(i) * 5 * time.Second), CPUSeconds: map[string]float64{partServerPrefix + partWorker: 8.5 * s}})
	}
	for _, row := range []struct {
		given       float64
		short, told int
	}{{9, 0, 1}, {8, 1, 0}, {12, 0, 0}} {
		short, told := d.tooFewCPUs(d.minutes(), map[string]float64{partWorker: row.given})
		if len(short) != row.short || len(told) != row.told {
			t.Errorf("with %g CPUs the worker that uses 8.5 voids by %v and is told by %v", row.given, short, told)
		}
	}
	if v := d.verdict(map[string]float64{partWorker: 8}); len(v.TooFew) != 1 || !slices.Contains(v.Void, v.TooFew[0]) {
		t.Errorf("the verdict is void for %v and names too few CPUs in %v", v.Void, v.TooFew)
	}
	d.shared = true
	if v := d.verdict(map[string]float64{partWorker: 8}); len(v.TooFew) != 0 || !slices.ContainsFunc(v.NotRead, func(s string) bool { return strings.Contains(s, "the worker used 8.5") }) {
		t.Errorf("a trial is void for %v, and tells %v", v.TooFew, v.NotRead)
	}
}

func TestARunThatFailedOnLessThanTheFullLoadSaysSo(t *testing.T) {
	t.Parallel()
	d := overloadRunOf(t, func(int, string) overloadTraffic { return overloadTraffic{perSecond: 100, ms: 5000} })
	d.dropped = 7
	drops := func(s string) bool { return strings.Contains(s, "dropped 7 requests at its cap") }
	if v := d.verdict(map[string]float64{partWorker: 9}); v.Pass || slices.ContainsFunc(v.Void, drops) || !slices.ContainsFunc(v.NotRead, drops) {
		t.Errorf("a run that failed (%t) is void for %v, and tells %v", !v.Pass, v.Void, v.NotRead)
	}
}

func TestTheRoutesOfARunStandWithTheirOwnTimes(t *testing.T) {
	t.Parallel()
	d := overloadRunOf(t, func(int, string) overloadTraffic { return overloadTraffic{perSecond: 100, ms: 40} })
	inbox := d.entry(http.MethodGet, "/api/v1/inbox")
	for i := range d.tries {
		switch try := &d.tries[i]; {
		case i%100 < 90:
			try.dbMs = 1
		case i%1000 == 99:
			try.entry, try.serverMs, try.dbMs = inbox, -1, 9000
		case i%100 == 90:
			try.entry, try.serverMs, try.dbMs = inbox, 700, 90
		default:
			try.entry, try.serverMs, try.dbMs = inbox, 150, 20
		}
	}
	outside := d.tries[90]
	outside.sent, outside.serverMs = d.steps[len(d.steps)-1].To.UnixNano(), 9000
	d.tries = append(d.tries, outside)
	want := []overloadRouteTimes{
		{Route: "GET /api/v1/inbox", Requests: 4158, Database: 112560.0 / (112560 + 37800), EachMs: 112560.0 / 4158, MedianMs: 150, P95Ms: 700, P99Ms: 700, LongestMs: 700},
		{Route: "GET /api/v1/issues/{key}", Requests: 37800, Database: 37800.0 / (112560 + 37800), EachMs: 1, MedianMs: 40, P95Ms: 40, P99Ms: 40, LongestMs: 40},
	}
	if got := d.routeTimes(); !reflect.DeepEqual(got, want) {
		t.Errorf("the routes read\n%+v, want\n%+v", got, want)
	}
}

func TestTheJudgeJoinsEachTryWithItsLine(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	put := func(name, text string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	put("summary.json", `{"requests": {"dropped_inflight_cap": 3}, "mix": {
		"entries": [{"name": "GET /a", "method": "GET", "route": "/a", "requests_per_day": 600, "unsent": 4}, {"name": "PUT /b", "method": "PUT", "route": "/b", "requests_per_day": 300, "unsent": 9},
			{"name": "GET /ws/live", "method": "GET", "route": "/ws/live", "family": "websockets", "unsent": 7}],
		"left_out": [{"name": "GET /named", "requests_per_day": 60}, {"name": "GET /new", "requests_per_day": 40}]}}`)
	put(overloadStepsFile, `[{"name": "reference", "minutes": 1, "factor": 1, "from": "2026-12-31T12:00:00Z", "to": "2026-12-31T12:01:00Z"}]`)
	l, err := newAttemptLog(dir, "loadgen/n")
	if err != nil {
		t.Fatal(err)
	}
	l.write(1, 1, repeatClient{}, http.MethodGet, "/a", callResult{status: http.StatusOK}, false)
	l.write(2, 1, repeatClient{page: true, write: true, keyed: true}, http.MethodPut, "/b", callResult{err: context.DeadlineExceeded, connFailure: responseTimeout}, true)
	l.write(2, 2, repeatClient{page: true, write: true, keyed: true}, http.MethodPut, "/b", callResult{status: http.StatusOK}, false)
	if err := l.close(); err != nil {
		t.Fatal(err)
	}
	line := func(method, agent, more string) string {
		return `{"time": "2026-12-31T12:00:01Z", "severity": "INFO", "message": "dispatch: request", "method": "` + method + `", "route": "/a", "path": "/a", "caller_kind": "session", "caller": "s", "user_agent": "` + agent + `", "db_calls": 1, "db_ms": 5` + more + "}\n"
	}
	first := put("server-0.log", line("GET", "loadgen/n/1.1", `, "status": 200, "elapsed_ms": 70, "db_wait_ms": 6, "db_first_wait_ms": 4, "db_later_wait_ms": 2, "db_wait_after_commit_ms": 3, "aborted": true`)+line("GET", "another/1.1", `, "status": 500, "elapsed_ms": 9`))
	second := put("server-1.log", line("PUT", "loadgen/n/2.1", `, "status": 503, "elapsed_ms": 16000, "db_wait_ms": 0, "code": "OVERLOADED"`))
	d, err := readOverloadData(overloadPaths{run: dir, events: put("events", ""), samples: put("samples", ""), logs: []string{first, second}, leftOut: []string{"GET /named", "PUT /b"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(d.tries) != 3 {
		t.Fatalf("read %d tries, want 3", len(d.tries))
	}
	if got := d.tries[0]; got.serverMs != 70 || got.server != 0 || got.waitMs != 6 || got.firstWaitMs != 4 || got.laterWaitMs != 2 || got.afterCommit != 3 || !got.aborted || !got.first {
		t.Errorf("the first try reads %+v", got)
	}
	if got := d.tries[1]; got.serverMs != 16000 || got.server != 1 || got.firstWaitMs != 0 || got.lineCode != codeOverloaded || got.failure != responseTimeout {
		t.Errorf("the write that its page gave up reads %+v", got)
	}
	if got := d.tries[2]; got.serverMs != -1 || got.first {
		t.Errorf("the repeat without a line reads %+v", got)
	}
	if d.dropped != 3 || len(d.unsent) != 1 || d.unsent["GET /a"] != 4 || len(d.unnamed) != 1 || d.unnamed[0].Name != "GET /new" || d.perDay != 1000 {
		t.Errorf("left out: %d dropped, unsent %v, unnamed %v of %v a day", d.dropped, d.unsent, d.unnamed, d.perDay)
	}
}

func TestARequestThatGotNoConnectionIsNotLeftOut(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		l, err := newAttemptLog(t.TempDir(), "loadgen-replay/n")
		if err != nil {
			t.Fatal(err)
		}
		l.until.Store(math.MaxInt64)
		a := &api{base: "http://dispatch.example", attempts: l, client: &http.Client{Transport: apiTestTransport(func(*http.Request) (*http.Response, error) {
			return nil, &net.OpError{Op: "dial", Net: "tcp", Err: os.ErrDeadlineExceeded}
		})}}
		res := a.sendRepeated(t.Context(), mixRequest{entry: &mixEntry{Route: "/r"}, method: http.MethodGet, browser: true}, "/r", "", nil, "", sendOptions{anonymous: true})
		if res.err == nil || res.wrote == 0 {
			t.Errorf("a request without a connection answers %+v, want an error and a request that counts as sent", res)
		}
		if err := l.close(); err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(l.file.Name())
		if err != nil {
			t.Fatal(err)
		}
		if n := strings.Count(string(raw), "\n") - 1; n != pageReadTries {
			t.Errorf("the attempts hold %d tries, want %d:\n%s", n, pageReadTries, raw)
		}
	})
}
