package envoyload

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cmd/envoy-probe/probe"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// probeTestBase is where the fake wall clock of each stop row starts.
var probeTestBase = time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)

// controlRequest is one request a fake probe control took: the fake wall clock's moment, the
// method, the route and the body, and whether its process had been killed.
type controlRequest struct {
	at     time.Time
	method string
	route  string
	body   string
	dead   bool
}

// fakeControl is a probe control server that records each request and answers each POST 204, as
// the observation build answers every route but /test/clock. before, when set, runs before the
// answer, so a row can make an answer late on the fake wall clock.
type fakeControl struct {
	clock  *clocktest.Fake
	server *httptest.Server
	before func(route string)

	mu       sync.Mutex
	requests []controlRequest
}

func newFakeControl(t *testing.T, clk *clocktest.Fake) *fakeControl {
	t.Helper()
	f := &fakeControl{clock: clk}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.requests = append(f.requests, controlRequest{at: clk.Now(), method: r.Method, route: r.URL.Path, body: string(body)})
		before := f.before
		f.mu.Unlock()
		if before != nil {
			before(r.URL.Path)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(f.server.Close)
	return f
}

func (f *fakeControl) taken() []controlRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.requests)
}

// await waits until the fake has taken n requests and answers them.
func (f *fakeControl) await(t *testing.T, what string, n int) []controlRequest {
	t.Helper()
	return testwait.Until(t, what, func() ([]controlRequest, bool) {
		requests := f.taken()
		return requests, len(requests) >= n
	})
}

// process is a probe process whose control is the fake's.
func (f *fakeControl) process(lines *ProbeLines) *ProbeProcess {
	return &ProbeProcess{Control: NewProbeControlClient(strings.TrimPrefix(f.server.URL, "http://"), f.clock), Lines: lines}
}

// fedLine is one line the probe writes on its standard output, as package probe writes it.
type fedLine struct {
	Event   string     `json:"event"`
	Server  string     `json:"server,omitempty"`
	Addr    string     `json:"addr,omitempty"`
	Path    string     `json:"path,omitempty"`
	ID      string     `json:"id,omitempty"`
	Result  string     `json:"result,omitempty"`
	Status  int        `json:"status,omitempty"`
	SentAt  *time.Time `json:"sent_at,omitempty"`
	At      *time.Time `json:"at,omitempty"`
	Seconds *float64   `json:"seconds,omitempty"`
	Overdue bool       `json:"overdue,omitempty"`
	Copies  int        `json:"copies,omitempty"`
}

// feed writes l to lines as the probe's standard output carries it, one JSON object and a newline.
func feed(t *testing.T, lines io.Writer, l fedLine) {
	t.Helper()
	raw, err := json.Marshal(l)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lines.Write(append(raw, '\n')); err != nil {
		t.Fatal(err)
	}
}

func messageID(run, path string, n int) string { return run + "-" + path + "-" + strconv.Itoa(n) }

func sendLine(run, path string, n int, sentAt time.Time) fedLine {
	return fedLine{Event: "send", Path: path, ID: messageID(run, path, n), Result: probe.ResultAccepted, Status: http.StatusAccepted, SentAt: &sentAt}
}

func receiptLine(run, path string, n int, sentAt, at time.Time) fedLine {
	seconds := at.Sub(sentAt).Seconds()
	return fedLine{Event: "receipt", Path: path, ID: messageID(run, path, n), SentAt: &sentAt, At: &at, Seconds: &seconds}
}

func heldLine(run, path string, n int, sentAt, until time.Time) fedLine {
	return fedLine{Event: "held", Path: path, ID: messageID(run, path, n), SentAt: &sentAt, At: &until, Copies: 1}
}

// stopOf runs stop on a goroutine of its own and answers the channel its record comes on.
func stopOf(stop func() ProbeStopRecord) <-chan ProbeStopRecord {
	done := make(chan ProbeStopRecord, 1)
	go func() { done <- stop() }()
	return done
}

// fakeProbe is a probe process of the observation build as its control answers: a clock that
// moves only through POST /test/clock, sends every 15 s of it once the clock passes them unless
// paused, each written to out as the probe writes a send line to its standard output (lines,
// unless a test spools them), 204 to every other POST, and every request recorded on the fake
// wall clock. Its first send is armed 15 s after the clock it starts at, as the probe's
// startSending arms it.
type fakeProbe struct {
	wall   *clocktest.Fake
	run    string
	lines  *ProbeLines
	out    io.Writer
	server *httptest.Server

	mu       sync.Mutex
	now      time.Time
	nextSend time.Time
	sends    int
	paused   bool
	dead     bool
	requests []controlRequest
}

func newFakeProbe(t *testing.T, wall *clocktest.Fake, run string, start time.Time) *fakeProbe {
	t.Helper()
	p := &fakeProbe{wall: wall, run: run, lines: NewProbeLines(wall), now: start, nextSend: start.Add(probe.DefaultInterval)}
	p.out = p.lines
	p.server = httptest.NewServer(http.HandlerFunc(p.serve))
	t.Cleanup(p.server.Close)
	return p
}

func (p *fakeProbe) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.requests = append(p.requests, controlRequest{at: p.wall.Now(), method: r.Method, route: r.URL.Path, body: string(body), dead: p.dead})
	if p.dead {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	switch r.Method + " " + r.URL.Path {
	case "GET /test/clock":
	case "POST /test/clock":
		var move struct {
			Set *time.Time `json:"set"`
		}
		if json.Unmarshal(body, &move) != nil || move.Set == nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		for !p.nextSend.After(*move.Set) {
			if !p.paused {
				p.sends++
				for _, path := range []string{probe.PathDirect, probe.PathRole} {
					raw, _ := json.Marshal(sendLine(p.run, path, p.sends, p.nextSend))
					_, _ = p.out.Write(append(raw, '\n'))
				}
			}
			p.nextSend = p.nextSend.Add(probe.DefaultInterval)
		}
		if move.Set.After(p.now) {
			p.now = *move.Set
		}
	case "POST /test/sends":
		var pause struct {
			Paused bool `json:"paused"`
		}
		_ = json.Unmarshal(body, &pause)
		p.paused = pause.Paused
		w.WriteHeader(http.StatusNoContent)
		return
	case "POST /test/holds", "POST /test/holds/release", "POST /test/holds/next", "POST /test/role":
		w.WriteHeader(http.StatusNoContent)
		return
	default:
		w.WriteHeader(http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"now": p.now, "armed": []time.Time{p.now.Add(time.Second), p.nextSend}})
}

func (p *fakeProbe) taken() []controlRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.requests)
}

func (p *fakeProbe) killed() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.dead
}

func (p *fakeProbe) process() *ProbeProcess {
	return &ProbeProcess{
		Control: NewProbeControlClient(strings.TrimPrefix(p.server.URL, "http://"), p.wall),
		Lines:   p.lines,
		Kill: func() error {
			p.mu.Lock()
			defer p.mu.Unlock()
			p.dead = true
			return nil
		},
	}
}

// fakeProbeControl is the run's probe control (ProbeControl) over fake probes, one for each of
// ids in turn, the first started by start as the run starts it: each generation's control address
// is its fake's, which starts behind[i] behind the wall clock, and its spool is the output of a
// process of its own, cat, which copies the fake's lines to its standard output, spooled to store.
// Kill ends the fake and its process with SIGKILL and awaits the spool's end; calls is each Kill
// and StartNext, by the generation it killed or started.
type fakeProbeControl struct {
	t      *testing.T
	wall   *clocktest.Fake
	store  ObjectStore
	ids    []string
	behind []time.Duration

	mu    sync.Mutex
	fakes []*fakeProbe
	gens  []ProbeGeneration
	calls []string
}

// start starts the next generation; the caller holds mu, but for the run's own first start.
func (c *fakeProbeControl) start() (ProbeGeneration, error) {
	n := len(c.gens)
	if n == len(c.ids) {
		return ProbeGeneration{}, errors.New("no probe generation is left to start")
	}
	p := newFakeProbe(c.t, c.wall, c.ids[n], c.wall.Now().Add(-c.behind[n]))
	stdin, out, err := os.Pipe()
	if err != nil {
		return ProbeGeneration{}, err
	}
	cmd := exec.Command("cat")
	cmd.Stdin = stdin
	spool := &ProcessSpool{Store: c.store, Program: programProbe, InstanceID: c.ids[n], PartSize: spoolPartSize}
	err = spool.Start(context.Background(), cmd)
	_ = stdin.Close()
	if err != nil {
		_ = out.Close()
		return ProbeGeneration{}, err
	}
	c.t.Cleanup(func() {
		_ = spool.Signal(syscall.SIGKILL)
		_ = out.Close()
		spool.Abandon()
	})
	p.out = out
	g := ProbeGeneration{InstanceID: c.ids[n], ControlAddress: strings.TrimPrefix(p.server.URL, "http://"), Spool: spool, StartedAt: c.wall.Now()}
	c.fakes, c.gens = append(c.fakes, p), append(c.gens, g)
	return g, nil
}

// fake is the fake probe of generation i, once it started.
func (c *fakeProbeControl) fake(t *testing.T, i int) *fakeProbe {
	t.Helper()
	return testwait.Until(t, "the probe's generation "+strconv.Itoa(i+1), func() (*fakeProbe, bool) {
		c.mu.Lock()
		defer c.mu.Unlock()
		if len(c.fakes) <= i {
			return nil, false
		}
		return c.fakes[i], true
	})
}

func (c *fakeProbeControl) Current() (ProbeGeneration, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if n := len(c.gens); n > 0 && c.gens[n-1].EndedAt == nil {
		return c.gens[n-1], true
	}
	return ProbeGeneration{}, false
}

func (c *fakeProbeControl) Generations() []ProbeGeneration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.gens)
}

func (c *fakeProbeControl) Kill(ctx context.Context) (ProbeGeneration, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := len(c.gens)
	if n == 0 || c.gens[n-1].EndedAt != nil {
		return ProbeGeneration{}, errors.New("no probe generation runs, so none is killed")
	}
	g, p := &c.gens[n-1], c.fakes[n-1]
	c.calls = append(c.calls, "kill "+g.InstanceID)
	p.mu.Lock()
	p.dead = true
	p.mu.Unlock()
	if err := g.Spool.Signal(syscall.SIGKILL); err != nil {
		return *g, err
	}
	select {
	case <-g.Spool.Done():
	case <-ctx.Done():
		return *g, ctx.Err()
	}
	g.EndedAt = new(c.wall.Now())
	return *g, nil
}

func (c *fakeProbeControl) StartNext(context.Context) (ProbeGeneration, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if n := len(c.gens); n > 0 && c.gens[n-1].EndedAt == nil {
		return ProbeGeneration{}, fmt.Errorf("probe generation %s still runs", c.gens[n-1].InstanceID)
	}
	g, err := c.start()
	if err == nil {
		c.calls = append(c.calls, "start "+g.InstanceID)
	}
	return g, err
}

func (c *fakeProbeControl) called() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.calls)
}

// routes is each request's method, route and body, for a failure's text and an order's check.
func routes(requests []controlRequest) []string {
	out := make([]string, 0, len(requests))
	for _, r := range requests {
		out = append(out, strings.TrimSpace(r.method+" "+r.route+" "+r.body))
	}
	return out
}

// TestEachProbeStopIsTimedToItsPhase holds the stops P1 to P5 of H11 (COUNTERS.md, "The probe and
// its stops") on a fake wall clock, fed the probe's output lines and Prometheus's lastScrape: each
// stop acts on the line it is timed to within 1 s and undoes its act 3 minutes later, a late act
// fails its stop, P4 reads no clock while its process is down and seeds the restarted probe before
// its first send, and P5 answers one message at 58 s at each phase of the scrape it can reach.
// P1, P2, P3 and P5's hold of a receipt hold also on the head capture's lines and answers.
func TestEachProbeStopIsTimedToItsPhase(t *testing.T) {
	t.Parallel()
	const run = "run0"
	hold := 3 * time.Minute

	// A hold stop (P1, P2, P3): the lines before its phase and the lines in it that are not its
	// trigger move nothing; its trigger line does, at once, and its undo comes 3 minutes later.
	type holdRow struct {
		stop      string
		alert     string
		run       func(ProbeStops, context.Context, *ProbeProcess, LineMark) ProbeStopRecord
		before    []fedLine
		trigger   fedLine
		act, undo string
	}
	sentAt := probeTestBase.Add(-15 * time.Second)
	at := probeTestBase.Add(-14900 * time.Millisecond)
	for _, row := range []holdRow{
		{
			stop: "P1", alert: "envoy_probe_delivery_overdue",
			run:     ProbeStops.RolePath,
			before:  []fedLine{receiptLine(run, probe.PathDirect, 1, sentAt, at), sendLine(run, probe.PathRole, 2, probeTestBase)},
			trigger: receiptLine(run, probe.PathRole, 1, sentAt, at),
			act:     `POST /test/role {"claim":false}`, undo: `POST /test/role {"claim":true}`,
		},
		{
			stop: "P2", alert: "envoy_probe_delivery_overdue",
			run:     ProbeStops.BothPaths,
			before:  []fedLine{sendLine(run, probe.PathDirect, 2, probeTestBase)},
			trigger: receiptLine(run, probe.PathDirect, 1, sentAt, at),
			act:     `POST /test/holds {"paths":["direct","role"]}`, undo: `POST /test/holds/release {"paths":["direct","role"]}`,
		},
		{
			stop: "P3", alert: "envoy_probe_stopped",
			run:     ProbeStops.Sends,
			before:  []fedLine{receiptLine(run, probe.PathRole, 1, sentAt, at)},
			trigger: sendLine(run, probe.PathRole, 2, probeTestBase),
			act:     `POST /test/sends {"paused":true}`, undo: `POST /test/sends {"paused":false}`,
		},
	} {
		t.Run(row.stop, func(t *testing.T) {
			t.Parallel()
			clk := clocktest.New(probeTestBase)
			control := newFakeControl(t, clk)
			lines := NewProbeLines(clk)
			// A line of the trigger's kind before the phase starts is not the stop's.
			feed(t, lines, row.trigger)
			from := lines.Mark()
			done := stopOf(func() ProbeStopRecord {
				return row.run(ProbeStops{Clock: clk}, testwait.Context(t), control.process(lines), from)
			})
			for _, l := range row.before {
				feed(t, lines, l)
			}
			if requests := control.taken(); len(requests) != 0 {
				t.Fatalf("%s acted before its trigger line: %v", row.stop, routes(requests))
			}
			feed(t, lines, row.trigger)
			acted := control.await(t, row.stop+"'s act", 1)
			clk.AwaitArmedAt(t, row.stop+"'s 3-minute hold", probeTestBase.Add(hold))
			clk.Advance(hold)
			record := testwait.Receive(t, row.stop+"'s record", done)
			requests := control.taken()
			if got := routes(requests); !slices.Equal(got, []string{row.act, row.undo}) {
				t.Fatalf("%s made %q, want %q then %q", row.stop, got, row.act, row.undo)
			}
			if !acted[0].at.Equal(probeTestBase) || !requests[1].at.Equal(probeTestBase.Add(hold)) {
				t.Fatalf("%s acted at %s and undid at %s, want at its trigger line %s and 3 minutes later", row.stop, acted[0].at, requests[1].at, probeTestBase)
			}
			want := row.trigger.SentAt
			if row.trigger.At != nil {
				want = row.trigger.At
			}
			if record.Stop != row.stop || record.Verdict != "pass" || record.Alert == nil || *record.Alert != row.alert || record.Failure != nil ||
				record.TimedToLineAt == nil || !record.TimedToLineAt.Equal(*want) || record.Line == nil || record.Line.ID != row.trigger.ID ||
				record.ActionAt == nil || !record.ActionAt.Equal(probeTestBase) || record.EndedAt == nil || !record.EndedAt.Equal(probeTestBase.Add(hold)) {
				t.Fatalf("%s's record is %+v, want a pass timed to %s at %s, acting at %s and ending 3 minutes later, for %s", row.stop, record, row.trigger.ID, *want, probeTestBase, row.alert)
			}
		})
	}

	// An act the control answers more than 1 s after its line fails the stop, which undoes it at
	// once rather than hold the probe stopped for 3 minutes.
	t.Run("late act", func(t *testing.T) {
		t.Parallel()
		clk := clocktest.New(probeTestBase)
		control := newFakeControl(t, clk)
		control.before = func(route string) {
			if route == "/test/holds" {
				clk.Advance(2 * time.Second)
			}
		}
		lines := NewProbeLines(clk)
		from := lines.Mark()
		done := stopOf(func() ProbeStopRecord {
			return ProbeStops{Clock: clk}.BothPaths(testwait.Context(t), control.process(lines), from)
		})
		feed(t, lines, receiptLine(run, probe.PathRole, 1, sentAt, at))
		record := testwait.Receive(t, "the late stop's record", done)
		late := probeTestBase.Add(2 * time.Second)
		if got := routes(control.taken()); !slices.Equal(got, []string{`POST /test/holds {"paths":["direct","role"]}`, `POST /test/holds/release {"paths":["direct","role"]}`}) {
			t.Fatalf("the late stop made %q, want its hold and its release at once", got)
		}
		if record.Verdict != "fail" || record.Failure == nil || !strings.Contains(*record.Failure, "2s") || record.ActionAt == nil || !record.ActionAt.Equal(late) || record.EndedAt == nil || !record.EndedAt.Equal(late) {
			t.Fatalf("the late stop's record is %+v, want a failure naming its 2s and its release at once at %s", record, late)
		}
	})

	t.Run("P4", func(t *testing.T) {
		t.Parallel()
		clk := clocktest.New(probeTestBase)
		ctx := testwait.Context(t)
		// The first process's clock starts 14.5 s behind the wall clock, so its first send is due
		// half a second after its seed. The restarted one's starts 29 s behind, so the seed passes
		// its first send while the sends are paused and its next comes a second after the seed.
		var fakes []*fakeProbe
		var mu sync.Mutex
		start := func(_ context.Context, generation int) (*ProbeProcess, error) {
			behind := 14500 * time.Millisecond
			if generation > 1 {
				behind = 29 * time.Second
			}
			f := newFakeProbe(t, clk, "gen"+strconv.Itoa(generation), clk.Now().Add(-behind))
			mu.Lock()
			fakes = append(fakes, f)
			mu.Unlock()
			return f.process(), nil
		}
		paced, started, err := StartPacedProbe(ctx, clk, start, time.Time{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(paced.Stop)
		first := fakes[0]
		wantStart := []string{
			`POST /test/sends {"paused":true}`,
			"GET /test/clock",
			`POST /test/clock {"set":"2026-12-12T09:00:00Z"}`,
			"GET /test/clock",
			`POST /test/sends {"paused":false}`,
		}
		if got := routes(first.taken()); len(got) < len(wantStart) || !slices.Equal(got[:len(wantStart)], wantStart) {
			t.Fatalf("the first process's start made %q, want %q first: paused before its seed, resumed after its first read", got, wantStart)
		}
		if started.Generation != 1 || !started.SeededAt.Equal(probeTestBase) || !started.FirstReadAt.Equal(probeTestBase) {
			t.Fatalf("the first start is %+v, want generation 1 seeded and read at %s", started, probeTestBase)
		}

		from := paced.Current().Lines.Mark()
		done := stopOf(func() ProbeStopRecord { return ProbeStops{Clock: clk}.ProcessEnd(ctx, paced, from) })
		// The pacer moves the clock every 100 ms of the wall clock: the fifth move passes the
		// first send, whose line the stop is timed to.
		step := func(what string) {
			t.Helper()
			next := clk.Now().Add(100 * time.Millisecond)
			clk.AwaitArmedAt(t, what, next)
			clk.Advance(100 * time.Millisecond)
		}
		for range 5 {
			step("the first pacer's next move")
		}
		testwait.Until(t, "the stop to kill the first process", func() (bool, bool) { return first.killed(), first.killed() })
		killedAt := probeTestBase.Add(500 * time.Millisecond)
		clk.AwaitArmedAt(t, "P4's 3 minutes down", killedAt.Add(hold))
		takenAtKill := len(first.taken())
		clk.Advance(hold)
		second := testwait.Until(t, "the restarted process", func() (*fakeProbe, bool) {
			mu.Lock()
			defer mu.Unlock()
			if len(fakes) < 2 {
				return nil, false
			}
			return fakes[1], true
		})
		restartedAt := killedAt.Add(hold)
		for range 10 {
			step("the restarted pacer's next move")
		}
		record := testwait.Receive(t, "P4's record", done)

		if dead := first.taken()[takenAtKill:]; len(dead) != 0 {
			t.Fatalf("the first process took %q after it was killed: the pacer read its clock while it was down", routes(dead))
		}
		for _, r := range first.taken() {
			if r.dead {
				t.Fatalf("the first process took %s %s while it was down", r.method, r.route)
			}
		}
		taken := second.taken()
		wantRestart := []string{
			`POST /test/sends {"paused":true}`,
			"GET /test/clock",
			`POST /test/clock {"set":"2026-12-12T09:03:00.5Z"}`,
			"GET /test/clock",
			`POST /test/sends {"paused":false}`,
		}
		if got := routes(taken); len(got) < len(wantRestart) || !slices.Equal(got[:len(wantRestart)], wantRestart) || !taken[0].at.Equal(restartedAt) {
			t.Fatalf("the restarted process took %q from %s, want %q first at %s: paused, seeded, read, resumed", got, taken[0].at, wantRestart, restartedAt)
		}
		sends := slices.DeleteFunc(second.lines.All(), func(l ProbeLine) bool { return l.Event != "send" })
		if len(sends) == 0 || sends[0].SentAt == nil || !sends[0].SentAt.Equal(restartedAt.Add(time.Second)) || !strings.HasSuffix(sends[0].ID, "-1") {
			t.Fatalf("the restarted process's sends are %+v, want its first at %s, after its seed, and none for the send its seed passed while paused", sends, restartedAt.Add(time.Second))
		}
		if record.Stop != "P4" || record.Verdict != "pass" || record.Failure != nil || record.Alert == nil || *record.Alert != "envoy_probe_stopped" ||
			record.Line == nil || record.Line.ID != "gen1-direct-1" && record.Line.ID != "gen1-role-1" ||
			record.TimedToLineAt == nil || !record.TimedToLineAt.Equal(killedAt) || record.ActionAt == nil || !record.ActionAt.Equal(killedAt) ||
			record.End == nil || record.End.PacerStoppedAt.After(record.End.KilledAt) || record.ReadsWhileDown == nil || *record.ReadsWhileDown != 0 ||
			record.Restart == nil || record.Restart.Generation != 2 || !record.Restart.SeededAt.Equal(restartedAt) ||
			record.FirstSend == nil || record.FirstSend.SentAt == nil || !record.FirstSend.SentAt.Equal(restartedAt.Add(time.Second)) ||
			record.EndedAt == nil || !record.EndedAt.Equal(restartedAt) {
			t.Fatalf("P4's record is %+v, want a pass killing at its send line %s, no read while down, generation 2 seeded at %s and its first send after", record, killedAt, restartedAt)
		}
		pacer := paced.Record()
		if len(pacer.Generations) != 2 || pacer.Generations[0].StoppedAt == nil || pacer.Generations[0].StoppedAt.After(killedAt) || pacer.Generations[0].Failure != nil ||
			pacer.Generations[1].Generation != 2 || !pacer.Generations[1].SeededAt.Equal(restartedAt) {
			t.Fatalf("the pacer's record is %+v, want generation 1 stopped by the kill and generation 2 seeded at the restart", pacer.Generations)
		}
		for _, generation := range pacer.Generations {
			for _, move := range generation.Moves {
				if move.RequestAt.After(killedAt) && move.RequestAt.Before(restartedAt) {
					t.Fatalf("the pacer's generation %d called the control at %s, while the probe was down", generation.Generation, move.RequestAt)
				}
			}
		}
	})

	// P4 on the run's probe control: the paced probe's first process is the generation the run
	// started itself, its client the generation's control address and its lines the generation's
	// spool; P4's kill is the control's Kill of that generation, and its restart the control's
	// StartNext, whose generation the restarted probe's client and lines are.
	testP4WithSpool := func(t *testing.T, actDelay time.Duration) {
		t.Helper()
		t.Parallel()
		clk := clocktest.New(probeTestBase)
		ctx := testwait.Context(t)
		store := newMemoryStore()
		control := &fakeProbeControl{t: t, wall: clk, store: store, ids: []string{"probe-a", "probe-b"}, behind: []time.Duration{14500 * time.Millisecond, 29 * time.Second}}
		if _, err := control.start(); err != nil {
			t.Fatal(err)
		}
		polls := []*clocktest.Fake{clocktest.New(probeTestBase), clocktest.New(probeTestBase)}
		start := func(ctx context.Context, generation int) (*ProbeProcess, error) {
			return ProbeStarterOf(control, clocktest.WithNow(polls[generation-1], clk.Now), store)(ctx, generation)
		}
		paced, _, err := StartPacedProbe(ctx, clk, start, time.Time{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(paced.Stop)
		first := control.fake(t, 0)
		if base := paced.Current().Control.base; base != first.server.URL {
			t.Fatalf("the first process's control client calls %s, want the run's generation's control address %s", base, first.server.URL)
		}
		lines := paced.Current().Lines
		from := lines.Mark()
		runStop := func() <-chan ProbeStopRecord {
			return stopOf(func() ProbeStopRecord { return ProbeStops{Clock: clk}.ProcessEnd(ctx, paced, from) })
		}
		var done <-chan ProbeStopRecord
		if actDelay == 0 {
			done = runStop()
		}
		// A spool poll must not stand in for the pacer's next completed HTTP cycle. Its waits
		// have a clock of their own, while line and control timestamps still use the wall clock.
		step := func() {
			t.Helper()
			next := clk.Now().Add(100 * time.Millisecond)
			clk.AwaitArmedAt(t, "the pacer's next move", next)
			clk.Advance(100 * time.Millisecond)
		}
		follow := func(generation int) {
			t.Helper()
			poll := polls[generation-1]
			poll.AwaitArmedAt(t, "the spool's next poll", poll.Now().Add(200*time.Millisecond))
			poll.Advance(200 * time.Millisecond)
			poll.AwaitArmedAt(t, "the spool poll to finish", poll.Now().Add(200*time.Millisecond))
		}
		cycle := func(generation int) {
			t.Helper()
			step()
			step()
			follow(generation)
		}
		awaitSpooled := func(generation int) {
			t.Helper()
			g := control.Generations()[generation-1]
			testwait.Until(t, g.InstanceID+"'s first sends to reach its real spool", func() (string, bool) {
				data, err := g.Spool.StreamSince(ctx, store, "stdout", 0)
				if err != nil {
					t.Fatal(err)
				}
				return string(data), bytes.Count(data, []byte{'\n'}) >= 2
			})
		}
		for range 2 {
			cycle(1)
		}
		step()
		awaitSpooled(1)
		step()
		follow(1)
		if _, err := lines.Await(ctx, from.Index, "P4's spooled first send", func(l ProbeLine) bool { return l.Event == "send" }); err != nil {
			t.Fatal(err)
		}
		if actDelay > 0 {
			for elapsed := time.Duration(0); elapsed < actDelay; elapsed += 200 * time.Millisecond {
				cycle(1)
			}
			done = runStop()
		}
		killedAt := probeTestBase.Add(600*time.Millisecond + actDelay)
		restartedAt := killedAt.Add(hold)
		clk.AwaitArmedAt(t, "P4's 3 minutes down", restartedAt)
		if !first.killed() || !slices.Equal(control.called(), []string{"kill probe-a"}) {
			t.Fatalf("P4 holds with the probe killed %t and the control called %q, want probe-a's kill", first.killed(), control.called())
		}
		clk.Advance(hold)
		second := control.fake(t, 1)
		for range 5 {
			cycle(2)
		}
		awaitSpooled(2)
		cycle(2)
		record := testwait.Receive(t, "P4's record", done)

		if got := control.called(); !slices.Equal(got, []string{"kill probe-a", "start probe-b"}) {
			t.Fatalf("the run's probe control was called %q, want probe-a's kill and then the next generation's start", got)
		}
		// The pacer made no call of probe-a after the kill; a read it had in flight when P4 stopped
		// it may still reach the fake after the kill, as it may reach a dying process.
		for _, generation := range paced.Record().Generations {
			for _, move := range generation.Moves {
				if generation.Generation == 1 && record.End != nil && move.RequestAt.After(record.End.KilledAt) {
					t.Fatalf("the pacer called probe-a's control at %s, after its kill at %s", move.RequestAt, record.End.KilledAt)
				}
			}
		}
		wantRestart := []string{`POST /test/sends {"paused":true}`, "GET /test/clock"}
		if got := routes(second.taken()); len(got) < len(wantRestart) || !slices.Equal(got[:len(wantRestart)], wantRestart) {
			t.Fatalf("probe-b took %q, want its sends paused and its clock read first", got)
		}
		if base := paced.Current().Control.base; base != second.server.URL {
			t.Fatalf("the restarted process's control client calls %s, want probe-b's control address %s", base, second.server.URL)
		}
		wantVerdict := "pass"
		if actDelay > 0 {
			wantVerdict = "fail"
		}
		failure := ""
		if record.Failure != nil {
			failure = *record.Failure
		}
		if record.Stop != "P4" || record.Verdict != wantVerdict || actDelay == 0 && record.Failure != nil ||
			record.Line == nil || !strings.HasPrefix(record.Line.ID, "probe-a-") || !record.Line.ReadAt.Equal(probeTestBase.Add(600*time.Millisecond)) ||
			record.TimedToLineAt == nil || !record.TimedToLineAt.Equal(probeTestBase.Add(500*time.Millisecond)) ||
			record.ActionAt == nil || !record.ActionAt.Equal(killedAt) || record.End == nil || record.End.PacerStoppedAt.After(record.End.KilledAt) ||
			record.ReadsWhileDown == nil || *record.ReadsWhileDown != 0 || record.Restart == nil || record.Restart.Generation != 2 ||
			!record.Restart.SeededAt.Equal(restartedAt) || record.Restart.SeededAt.Before(record.Restart.Pause.AnswerAt) ||
			record.Restart.Resume.RequestAt.Before(record.Restart.FirstReadAt) || record.EndedAt == nil || !record.EndedAt.Equal(restartedAt) ||
			record.FirstSend == nil || !strings.HasPrefix(record.FirstSend.ID, "probe-b-") || record.FirstSend.SentAt == nil ||
			!record.FirstSend.SentAt.Equal(restartedAt.Add(time.Second)) || !record.FirstSend.SentAt.After(record.Restart.SeededTo) ||
			record.FirstSend.ReadAt.Before(record.Restart.Resume.AnswerAt) {
			t.Fatalf("P4's record is %+v (failure: %q), want %s timed to probe-a's spooled send line, killing at %s and starting probe-b at %s, seeded before its first send", record, failure, wantVerdict, killedAt, restartedAt)
		}
		if actDelay > 0 && !strings.Contains(failure, "P4 acted 2s after the line it is timed to") {
			t.Fatalf("P4's failure is %q, want its act 2s after the spooled send line to exceed the unchanged 1s bound", failure)
		}
	}
	t.Run("P4 on the run's probe control", func(t *testing.T) { testP4WithSpool(t, 0) })
	t.Run("P4 late act on the run's probe control", func(t *testing.T) { testP4WithSpool(t, 2*time.Second) })

	// P5 on the run's own first process, whose start the run chose: StartProbe takes it at once,
	// as it is. P5 ends it at its phase's first send line, as P4 does but at once, and starts the
	// next process at the moment that process's target's lastScrape gives for the first two
	// phases, so its messages answered at 58 s fall just after a scrape and between two; after those
	// two receipts, the next send line ends that process too, and the one after it starts at the
	// moment its own target's lastScrape gives for the third phase, just before a scrape. Each
	// restart is an event of P5's record with its own times.
	t.Run("P5", func(t *testing.T) {
		t.Parallel()
		// Prometheus scrapes the second process's target at :x0.5 of each 10 s and the third's at
		// :x4.2. A process's clock starts at the whole second it starts in, and its message k is
		// sent 15k s later, so a process that starts at :03 answers message k at 58 s
		// (15k + 61 s) 0.5 s or 5.5 s after a scrape at :x0.5, and one that starts at :05 answers
		// it 3.8 s or 8.8 s after a scrape at :x4.2. Each start is the one of the next whole
		// seconds whose offsets lie farthest inside their phases. The first process's target's
		// scrapes time nothing: the run started that process.
		evaluated := EvaluatorRecord{Targets: []ScrapedTarget{
			{ScrapePool: "listener-l1", Scrapes: []TargetScrape{{At: probeTestBase.Add(-3 * time.Second)}}},
			{ScrapePool: "probe-p1", Scrapes: []TargetScrape{{At: probeTestBase.Add(-7 * time.Second)}}},
			{ScrapePool: "probe-p2", Scrapes: []TargetScrape{{At: probeTestBase.Add(-19500 * time.Millisecond)}, {At: probeTestBase.Add(-9500 * time.Millisecond)}}},
			{ScrapePool: "probe-p3", Scrapes: []TargetScrape{{At: probeTestBase.Add(-5800 * time.Millisecond)}}},
		}}
		scrapes := func(generation int) []time.Time { return ProbeLastScrapes(evaluated, "p"+strconv.Itoa(generation)) }
		if got := scrapes(2); len(got) != 2 || !got[1].Equal(probeTestBase.Add(-9500*time.Millisecond)) {
			t.Fatalf("ProbeLastScrapes read %v, want the second probe's two scrapes", got)
		}
		late := 58 * time.Second
		// sent is the send time of message n of a process whose first message is sent at first.
		sent := func(first time.Time, n int) time.Time { return first.Add(time.Duration(n-1) * probe.DefaultInterval) }

		// fakes starts each process of a paced probe on the fake wall clock clk as a fake probe
		// whose clock starts at the whole second it starts in, as the probe's does, or slipped
		// behind it by slipped[generation]; process waits for the generation-th of them.
		fakes := func(t *testing.T, clk *clocktest.Fake, slipped map[int]time.Duration) (ProbeStarter, func(generation int) *fakeProbe) {
			var mu sync.Mutex
			var started []*fakeProbe
			start := func(_ context.Context, generation int) (*ProbeProcess, error) {
				f := newFakeProbe(t, clk, "gen"+strconv.Itoa(generation), clk.Now().Truncate(time.Second).Add(-slipped[generation]))
				mu.Lock()
				defer mu.Unlock()
				started = append(started, f)
				return f.process(), nil
			}
			return start, func(generation int) *fakeProbe {
				return testwait.Until(t, "the probe's process "+strconv.Itoa(generation), func() (*fakeProbe, bool) {
					mu.Lock()
					defer mu.Unlock()
					if len(started) < generation {
						return nil, false
					}
					return started[generation-1], true
				})
			}
		}
		holds := func(f *fakeProbe) []string {
			return slices.DeleteFunc(routes(f.taken()), func(r string) bool { return !strings.HasPrefix(r, "POST /test/holds/next ") })
		}
		// answer plays the lines of process f, whose first direct message of the phase is sent at
		// first, while P5 holds the receipts of the messages held, in order: each held message is
		// sent, and its frame held, only once P5 has armed its hold.
		answer := func(t *testing.T, f *fakeProbe, first time.Time, held ...int) {
			t.Helper()
			feed(t, f.lines, sendLine(f.run, probe.PathDirect, 1, first))
			feed(t, f.lines, receiptLine(f.run, probe.PathDirect, 1, first, first.Add(50*time.Millisecond)))
			for i, n := range held {
				testwait.Until(t, "hold "+strconv.Itoa(i+1)+" of "+f.run, func() ([]string, bool) {
					got := holds(f)
					return got, len(got) > i
				})
				feed(t, f.lines, sendLine(f.run, probe.PathDirect, n, sent(first, n)))
				feed(t, f.lines, heldLine(f.run, probe.PathDirect, n, sent(first, n), sent(first, n).Add(late)))
			}
			for _, n := range held {
				feed(t, f.lines, receiptLine(f.run, probe.PathDirect, n, sent(first, n), sent(first, n).Add(late)))
			}
		}
		hold := `POST /test/holds/next {"path":"direct","age":"58s"}`
		// begin takes the run's process at once as the paced probe's first, starts P5 on it, and
		// feeds it a send line of P5's phase, which ends it.
		begin := func(t *testing.T, clk *clocktest.Fake, start ProbeStarter, process func(int) *fakeProbe) (*PacedProbe, <-chan ProbeStopRecord) {
			t.Helper()
			stops := ProbeStops{Clock: clk, Scrapes: scrapes}
			p, started, err := stops.StartProbe(testwait.Context(t), start)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(p.Stop)
			if started.Generation != 1 || !started.SeededTo.Equal(probeTestBase) {
				t.Fatalf("the first process's start is %+v, want the run's process taken at once, seeded at %s", started, probeTestBase)
			}
			first := process(1)
			from := p.Current().Lines.Mark()
			done := stopOf(func() ProbeStopRecord { return stops.LateReceipts(testwait.Context(t), p, from) })
			feed(t, first.lines, sendLine(first.run, probe.PathRole, 1, probeTestBase.Add(probe.DefaultInterval)))
			testwait.Until(t, "P5 to end the run's process", func() (bool, bool) { return first.killed(), first.killed() })
			return p, done
		}
		firstStart := probeTestBase.Add(3050 * time.Millisecond)

		t.Run("each start timed from lastScrape, with two restarts", func(t *testing.T) {
			t.Parallel()
			clk := clocktest.New(probeTestBase)
			start, process := fakes(t, clk, nil)
			_, done := begin(t, clk, start, process)
			first := process(1)
			clk.AwaitArmedAt(t, "the second process's timed start", firstStart)
			clk.Advance(firstStart.Sub(probeTestBase))
			second := process(2)
			secondSend := probeTestBase.Add(18 * time.Second)
			answer(t, second, secondSend, 2, 3)
			// The send line after the held receipts ends the second process.
			feed(t, second.lines, sendLine(second.run, probe.PathRole, 7, secondSend.Add(6*probe.DefaultInterval)))
			testwait.Until(t, "P5 to end the second process", func() (bool, bool) { return second.killed(), second.killed() })
			restartAt := probeTestBase.Add(5050 * time.Millisecond)
			clk.AwaitArmedAt(t, "the third process's timed start", restartAt)
			clk.Advance(restartAt.Sub(firstStart))
			third := process(3)
			thirdSend := probeTestBase.Add(20 * time.Second)
			answer(t, third, thirdSend, 2)
			record := testwait.Receive(t, "P5's record", done)

			for i, want := range [][]string{nil, {hold, hold}, {hold}} {
				if got := holds(process(i + 1)); !slices.Equal(got, want) {
					t.Fatalf("P5 made %q on process %d, want %q", got, i+1, want)
				}
			}
			for _, f := range []*fakeProbe{first, second} {
				for _, r := range f.taken() {
					if r.dead {
						t.Fatalf("the process %s took %s %s after P5 killed it", f.run, r.method, r.route)
					}
				}
			}
			if record.Stop != "P5" || record.Verdict != "pass" || record.Failure != nil || record.Alert != nil || len(record.Receipts) != 3 ||
				record.ActionAt == nil || !record.ActionAt.Equal(probeTestBase) || record.Line == nil || record.Line.ID != messageID("gen1", probe.PathRole, 1) {
				t.Fatalf("P5's record is %+v, want a pass with no alert and three receipts, acting at once on the run's process's send line", record)
			}
			for i, want := range []struct {
				phase      string
				generation int
				id         string
				scrape     time.Time
				offset     time.Duration
			}{
				{ScrapePhaseJustAfter, 2, messageID("gen2", probe.PathDirect, 2), probeTestBase.Add(90500 * time.Millisecond), 500 * time.Millisecond},
				{ScrapePhaseBetween, 2, messageID("gen2", probe.PathDirect, 3), probeTestBase.Add(100500 * time.Millisecond), 5500 * time.Millisecond},
				{ScrapePhaseJustBefore, 3, messageID("gen3", probe.PathDirect, 2), probeTestBase.Add(84200 * time.Millisecond), 8800 * time.Millisecond},
			} {
				got := record.Receipts[i]
				if got.Phase != want.phase || got.Reached != want.phase || got.Generation != want.generation || got.ID != want.id || got.Hold == nil ||
					got.Receipt == nil || got.Receipt.Seconds == nil || *got.Receipt.Seconds != late.Seconds() || got.Failure != nil ||
					got.ScrapeAt == nil || !got.ScrapeAt.Equal(want.scrape) || got.OffsetS == nil ||
					time.Duration(*got.OffsetS*float64(time.Second)).Round(time.Millisecond) != want.offset {
					t.Fatalf("P5's receipt %d is %+v, want %s of process %d answered at 58 s, %s after the scrape at %s (%s)", i, got, want.id, want.generation, want.offset, want.scrape, want.phase)
				}
			}
			restarts := []*ProbeRestart{record.FirstRestartEvent, record.RestartEvent}
			for i, want := range []struct {
				line            string
				killed, startAt time.Time
				firstSend       time.Time
			}{
				{messageID("gen1", probe.PathRole, 1), probeTestBase, firstStart, secondSend},
				{messageID("gen2", probe.PathRole, 7), firstStart, restartAt, thirdSend},
			} {
				restart := restarts[i]
				if restart == nil {
					t.Fatalf("P5 records no restart %d: %+v", i, record)
				}
				if restart.Line.Event != "send" || restart.Line.ID != want.line || !restart.End.KilledAt.Equal(want.killed) || restart.End.PacerStoppedAt.After(restart.End.KilledAt) ||
					restart.ReadsWhileDown != 0 || !restart.StartAt.Equal(want.startAt) || restart.Start.Generation != i+2 ||
					!restart.Start.FirstSendAt.Equal(want.firstSend) || !restart.Start.SeededTo.Equal(want.startAt) {
					t.Fatalf("P5's restart %d is %+v, want it timed to the send line %s, killing at once at %s and starting process %d at %s", i, restart, want.line, want.killed, i+2, want.startAt)
				}
			}
		})

		// A timed start that slipped: the second process's clock starts at :00, three seconds
		// before the second its start was timed for, so it answers at 58 s 2.5 s or 7.5 s after a
		// scrape at :x0.5, never between two, and P5 fails before it holds any receipt on it.
		t.Run("a timed start whose grid misses a phase", func(t *testing.T) {
			t.Parallel()
			clk := clocktest.New(probeTestBase)
			start, process := fakes(t, clk, map[int]time.Duration{2: 3 * time.Second})
			_, done := begin(t, clk, start, process)
			clk.AwaitArmedAt(t, "the second process's timed start", firstStart)
			clk.Advance(firstStart.Sub(probeTestBase))
			second := process(2)
			secondSend := probeTestBase.Add(probe.DefaultInterval)
			feed(t, second.lines, sendLine(second.run, probe.PathDirect, 1, secondSend))
			feed(t, second.lines, receiptLine(second.run, probe.PathDirect, 1, secondSend, secondSend.Add(50*time.Millisecond)))
			record := testwait.Receive(t, "P5's record", done)
			if got := holds(second); len(got) != 0 || second.killed() || record.FirstRestartEvent == nil || record.RestartEvent != nil {
				t.Fatalf("P5 held %q and restarted %+v then %+v though the second process's grid misses a phase", got, record.FirstRestartEvent, record.RestartEvent)
			}
			if record.Verdict != "fail" || record.Failure == nil || !strings.Contains(*record.Failure, ScrapePhaseBetween) || !strings.Contains(*record.Failure, "2.5s") || !strings.Contains(*record.Failure, "7.5s") {
				t.Fatalf("P5's record is %+v, want a failure naming the phase between and the offsets 2.5s and 7.5s it reaches", record)
			}
		})
	})

	// The head capture's probe (probe-control/, TestTheProbeControlClientReadsEachCapturedAnswer)
	// holds the calls of P1, P2 and P3 and of P5's hold, each beside the lines the probe wrote:
	// each such stop, fed the probe's captured lines up to its act, is timed to the captured line
	// and makes the captured calls, and the lines of the calls between its act and its undo show
	// the stop. The test makes those calls, the clock moves a run's pacer makes, through the
	// client in the capture's order. The capture kills no probe, so P4 and P5's restart are on the
	// lines the rows above write; it holds no Prometheus, so P5's lastScrape is the row's.
	t.Run("on the captured lines", func(t *testing.T) {
		t.Parallel()
		captured := readCapturedProbe(t)
		// replay feeds lines the probe's captured output before the from-th call, marks the
		// stop's phase there, feeds the output of the calls from there to the act-th, and replays
		// the calls from the act-th to the last-th.
		replay := func(t *testing.T, clk *clocktest.Fake, from, act, last int) (*ProbeLines, LineMark, *probeReplay) {
			t.Helper()
			lines := NewProbeLines(clk)
			if _, err := lines.Write(captured.output(0, from)); err != nil {
				t.Fatal(err)
			}
			mark := lines.Mark()
			if _, err := lines.Write(captured.output(from, act)); err != nil {
				t.Fatal(err)
			}
			return lines, mark, newProbeReplay(t, lines, captured.calls[act:last+1])
		}
		// pace makes the captured calls through control, as the run's pacer and its other stops
		// would, and answers each clock they read.
		pace := func(t *testing.T, control *ProbeControlClient, calls []capturedProbeCall) []ProbeClock {
			t.Helper()
			var read []ProbeClock
			for _, call := range calls {
				got, _, err := capturedClientCall(t, call)(testwait.Context(t), control)
				if err != nil {
					t.Fatalf("%s: %v", call.name, err)
				}
				if got != nil {
					read = append(read, *got)
				}
			}
			return read
		}
		receivedEach := func(ids []string, lines []ProbeLine) error {
			for _, id := range ids {
				if !slices.ContainsFunc(lines, func(l ProbeLine) bool { return l.Event == "receipt" && l.ID == id }) {
					return fmt.Errorf("the undo's lines hold no receipt of %s", id)
				}
			}
			return nil
		}
		type capturedRow struct {
			stop            string
			run             func(ProbeStops, context.Context, *ProbeProcess, LineMark) ProbeStopRecord
			from, act, undo string
			// trigger is the event of the line the stop is timed to and its message's path and
			// number.
			trigger string
			// stopped holds the lines from the act on to the undo, the undo's lines and the
			// clocks read between to the stop.
			stopped func(trigger ProbeLine, between, undone []ProbeLine, read []ProbeClock) error
		}
		for _, row := range []capturedRow{
			{
				stop: "P1", run: ProbeStops.RolePath,
				from: "clock-advance-45s-to-age", act: "role-release", undo: "role-claim", trigger: "receipt role-5",
				stopped: func(_ ProbeLine, between, undone []ProbeLine, _ []ProbeClock) error {
					var sent []string
					for _, l := range between {
						switch {
						case l.Path != probe.PathRole:
						case l.Event == "receipt":
							return fmt.Errorf("the role path received %s while its claim was released", l.ID)
						case l.Event == "send":
							sent = append(sent, l.ID)
						}
					}
					if len(sent) == 0 || !slices.ContainsFunc(between, func(l ProbeLine) bool { return l.Event == "receipt" && l.Path == probe.PathDirect }) {
						return fmt.Errorf("the lines %+v hold no role send or no direct receipt while the role's claim was released", between)
					}
					return receivedEach(sent, undone)
				},
			},
			{
				stop: "P2", run: ProbeStops.BothPaths,
				from: "holds-release-direct", act: "holds-both", undo: "holds-release-both", trigger: "receipt direct-2",
				stopped: func(_ ProbeLine, between, undone []ProbeLine, _ []ProbeClock) error {
					var held []string
					paths := map[string]bool{}
					for _, l := range between {
						switch l.Event {
						case "receipt":
							return fmt.Errorf("the probe received %s while both paths were held", l.ID)
						case "held":
							held, paths[l.Path] = append(held, l.ID), true
						}
					}
					if !paths[probe.PathDirect] || !paths[probe.PathRole] {
						return fmt.Errorf("the probe held %q, not a message of each path", held)
					}
					return receivedEach(held, undone)
				},
			},
			{
				stop: "P3", run: ProbeStops.Sends,
				from: "clock-advance-15s", act: "sends-pause", undo: "sends-resume", trigger: "send direct-1",
				stopped: func(trigger ProbeLine, between, _ []ProbeLine, read []ProbeClock) error {
					if i := slices.IndexFunc(between, func(l ProbeLine) bool { return l.Event == "send" }); i >= 0 {
						return fmt.Errorf("the probe sent %s while its sends were paused", between[i].ID)
					}
					if len(read) == 0 || read[len(read)-1].Now.Before(trigger.SentAt.Add(probe.DefaultInterval)) {
						return fmt.Errorf("the clock read %+v while the sends were paused, not past the send an interval after %s", read, trigger.SentAt)
					}
					return nil
				},
			},
		} {
			t.Run(row.stop, func(t *testing.T) {
				t.Parallel()
				from, act, undo := captured.index(t, row.from), captured.index(t, row.act), captured.index(t, row.undo)
				clk := clocktest.New(probeTestBase)
				lines, mark, replayed := replay(t, clk, from, act, undo)
				acted := lines.Mark()
				done := stopOf(func() ProbeStopRecord {
					return row.run(ProbeStops{Clock: clk}, testwait.Context(t), &ProbeProcess{Control: replayed.control(clk), Lines: lines}, mark)
				})
				replayed.await(t, row.stop+"'s act", 1)
				read := pace(t, replayed.control(clk), captured.calls[act+1:undo])
				between := lines.All()[acted.Index:]
				clk.AwaitArmedAt(t, row.stop+"'s 3-minute hold", probeTestBase.Add(hold))
				clk.Advance(hold)
				record := testwait.Receive(t, row.stop+"'s record", done)
				undone := lines.All()[acted.Index+len(between):]
				event, id, _ := strings.Cut(row.trigger, " ")
				if record.Stop != row.stop || record.Verdict != "pass" || record.Failure != nil || record.Line == nil || record.Line.Event != event || !strings.HasSuffix(record.Line.ID, "-"+id) ||
					record.TimedToLineAt == nil || !record.TimedToLineAt.Equal(*record.Line.moment()) ||
					record.ActionAt == nil || !record.ActionAt.Equal(probeTestBase) || record.EndedAt == nil || !record.EndedAt.Equal(probeTestBase.Add(hold)) {
					t.Fatalf("%s's record is %+v, want a pass timed to the captured %s, acting at once and ending 3 minutes later", row.stop, record, row.trigger)
				}
				if len(record.Calls) != 2 {
					t.Fatalf("%s made %+v, want the capture's %s and %s", row.stop, record.Calls, row.act, row.undo)
				}
				for i, call := range []capturedProbeCall{captured.calls[act], captured.calls[undo]} {
					made := record.Calls[i]
					if strings.TrimSpace(made.Method+" "+made.Route+" "+string(made.Body)) != call.what() || made.Status != call.answer.status {
						t.Fatalf("%s made %+v, want the capture's %s answered %d", row.stop, made, call.what(), call.answer.status)
					}
				}
				if err := row.stopped(*record.Line, between, undone, read); err != nil {
					t.Fatalf("the captured lines of %s: %v", row.stop, err)
				}
			})
		}

		// P5's hold of the next direct receipt to 58 s: the capture held it once message 3's frame
		// had come and before message 4 was sent, and message 4's receipt came 58 s after its send.
		// The row's lastScrape is 2 s before that receipt, so P5 plans message 4 for the phase just
		// after a scrape.
		t.Run("P5", func(t *testing.T) {
			t.Parallel()
			from, act, last := captured.index(t, "clock-advance-15s-held-both"), captured.index(t, "holds-next-direct"), captured.index(t, "clock-advance-15s-released")
			after := NewProbeLines(clocktest.New(probeTestBase))
			if _, err := after.Write(captured.output(act, last+1)); err != nil {
				t.Fatal(err)
			}
			i := slices.IndexFunc(after.All(), func(l ProbeLine) bool { return l.Event == "held" && l.At != nil })
			if i < 0 {
				t.Fatal("the capture held no receipt to an age")
			}
			aged := after.All()[i]
			scrape := aged.At.Add(-2 * time.Second)
			clk := clocktest.New(probeTestBase)
			lines, mark, replayed := replay(t, clk, from, act, last)
			paced := &PacedProbe{clock: clk, process: &ProbeProcess{Control: replayed.control(clk), Lines: lines}, gens: make([]PacerGeneration, 1)}
			stops := ProbeStops{Clock: clk, Scrapes: func(generation int) []time.Time {
				if generation != 1 {
					return nil
				}
				return []time.Time{scrape}
			}}
			done := stopOf(func() ProbeStopRecord {
				record := newStopRecord(stopLate, "", mark)
				record.Receipts = []ProbeLateReceipt{}
				stops.lateOnGrid(testwait.Context(t), &record, paced, mark.Index, []string{ScrapePhaseJustAfter})
				return record
			})
			replayed.await(t, "P5's hold", 1)
			pace(t, replayed.control(clk), captured.calls[act+1:last+1])
			record := testwait.Receive(t, "P5's record", done)
			if record.Verdict != "pass" || record.Failure != nil || len(record.Receipts) != 1 || len(record.Calls) != 1 {
				t.Fatalf("P5's record is %+v, want a pass holding one receipt", record)
			}
			late, holdCall := record.Receipts[0], record.Calls[0]
			if strings.TrimSpace(holdCall.Method+" "+holdCall.Route+" "+string(holdCall.Body)) != captured.calls[act].what() || holdCall.Status != captured.calls[act].answer.status {
				t.Fatalf("P5 made %+v, want the capture's %s", holdCall, captured.calls[act].what())
			}
			if late.Phase != ScrapePhaseJustAfter || late.Generation != 1 || late.ID != aged.ID || late.Failure != nil || late.Receipt == nil || late.Receipt.At == nil || !late.Receipt.At.Equal(*aged.At) ||
				late.ScrapeAt == nil || !late.ScrapeAt.Equal(scrape) || late.OffsetS == nil || *late.OffsetS != 2 || late.Reached != ScrapePhaseJustAfter {
				t.Fatalf("P5's late receipt is %+v, want %s's captured receipt at %s, 2 s after the scrape at %s", late, aged.ID, aged.At, scrape)
			}
			prefix, n, ok := probeMessage(aged.ID)
			if record.Line == nil || record.Line.ID != prefix+"-"+strconv.FormatUint(n-1, 10) || !ok {
				t.Fatalf("P5 is timed to %+v, want the frame of the message before %s", record.Line, aged.ID)
			}
		})
	})
}

// followScript writes JSON lines of the probe's form to standard output, and lines that would
// read as probe lines to standard error, in two batches: the second only once the file @GATE@
// names exists.
const followScript = `batch() {
	i=$1
	while [ "$i" -le "$2" ]; do
		printf '{"event":"send","path":"direct","id":"run-direct-%d","result":"accepted"}\n' "$i"
		printf '{"event":"receipt","path":"direct","id":"stderr-direct-%d"}\n' "$i" >&2
		i=$((i + 1))
	done
}
batch 1 12
while [ ! -e '@GATE@' ]; do sleep 0.05; done
batch 13 24`

// TestProbeLinesFollowTheSpooledStdoutOnce reads a probe's lines as side A's process spool keeps
// its output, in parts of 256 bytes over a store, and in memory before a part is full: the lines
// follow standard output while the child runs, each line once and in order across the parts'
// boundaries, and take no byte of standard error; the follow ends with the child's output.
func TestProbeLinesFollowTheSpooledStdoutOnce(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	gate := filepath.Join(t.TempDir(), "gate")
	store := newMemoryStore()
	spool := startSpool(t, store, "probe-1", strings.ReplaceAll(followScript, "@GATE@", gate))
	lines := NewProbeLines(clock.Real())
	followed := make(chan error, 1)
	go func() { followed <- lines.Follow(ctx, spool, store) }()

	if _, err := lines.Await(ctx, 0, "the first batch's last line", func(l ProbeLine) bool { return l.ID == "run-direct-12" }); err != nil {
		t.Fatal(err)
	}
	select {
	case <-spool.Done():
		t.Fatal("the child's output ended before its gate opened: the lines came from no running child")
	default:
	}
	if err := os.WriteFile(gate, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the follow to end with the child's output", followed); err != nil {
		t.Fatalf("the follow ended with %v, want the child's whole standard output", err)
	}
	var ids, want []string
	for _, l := range lines.All() {
		ids = append(ids, l.ID)
	}
	for n := 1; n <= 24; n++ {
		want = append(want, messageID("run", probe.PathDirect, n))
	}
	if !slices.Equal(ids, want) {
		t.Fatalf("the lines read %q, want each standard output line once, in order, and none of standard error", ids)
	}
	if parts := spool.Output().Streams[0].Parts; len(parts) < 3 {
		t.Fatalf("the child's standard output took %d parts, want it across several", len(parts))
	}
}

// unreadableStore is an object reader whose every read fails.
type unreadableStore struct{}

func (unreadableStore) ReadObject(context.Context, string, string) ([]byte, error) {
	return nil, errors.New("the object store is unreachable")
}

func (unreadableStore) ListObjects(context.Context, string) ([]ObjectInfo, error) {
	return nil, errors.New("the object store is unreachable")
}

// A follow of a probe's spooled standard output that cannot read a part the spool stored ends
// with that error, and a wait for a line the probe has not written ends with it too, rather than
// waiting on for lines no follow takes.
func TestAWaitForAProbeLineEndsWithTheFollowThatCannotReadItsSpool(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	spool := startSpool(t, newMemoryStore(), "probe-1", strings.ReplaceAll(followScript, "@GATE@", filepath.Join(t.TempDir(), "gate")))
	lines := NewProbeLines(clock.Real())
	followed := make(chan error, 1)
	go func() { followed <- lines.Follow(ctx, spool, unreadableStore{}) }()
	_, err := lines.Await(ctx, 0, "a line it never writes", func(l ProbeLine) bool { return l.ID == "never" })
	if err == nil || !strings.Contains(err.Error(), "the object store is unreachable") {
		t.Fatalf("the wait answered %v, want the follow's failure to read the stored part", err)
	}
	if err := testwait.Receive(t, "the follow to end", followed); err == nil || !strings.Contains(err.Error(), "the object store is unreachable") {
		t.Fatalf("the follow ended with %v, want its failure to read the stored part", err)
	}
}

// probeShape is how a timeline treats message k of a path sent at sent: whether it is sent, and
// when its receipt comes, none where received is false.
type probeShape func(path string, k int, sent time.Time) (send bool, receipt time.Time, received bool)

// probeTimeline is one process's lines: message k of each path is sent at first + (k-1)·every
// where shape sends it, received 50 ms later unless shape says otherwise, and counted overdue 60 s
// after its send, as the probe counts it, where no receipt came before.
func probeTimeline(run string, first time.Time, every time.Duration, n int, shape probeShape) []fedLine {
	var out []fedLine
	for k := 1; k <= n; k++ {
		sent := first.Add(time.Duration(k-1) * every)
		for _, path := range []string{probe.PathDirect, probe.PathRole} {
			send, at, received := true, sent.Add(50*time.Millisecond), true
			if shape != nil {
				send, at, received = shape(path, k, sent)
			}
			if !send {
				continue
			}
			out = append(out, sendLine(run, path, k, sent))
			bound := sent.Add(probe.DefaultReceiptBound)
			if !received || !at.Before(bound) {
				out = append(out, fedLine{Event: "overdue", Path: path, ID: messageID(run, path, k), SentAt: &sent, At: &bound})
			}
			if received {
				receipt := receiptLine(run, path, k, sent, at)
				receipt.Overdue = !at.Before(bound)
				out = append(out, receipt)
			}
		}
	}
	return out
}

// probeAt is s seconds after probeTestBase.
func probeAt(s float64) time.Time { return probeTestBase.Add(time.Duration(s * float64(time.Second))) }

// probeRun is the probe section of an h-v-probe run, the lines the test writes, each process's in
// the generation of its place: the first process's sends start at 15 s; P2 holds both paths' receipts
// from 120.1 s to 300.1 s, when the held ones are answered; P1 releases the role from 330.05 s to
// 510.05 s, and the role's messages meanwhile get no receipt; P3 pauses the sends from 540.1 s to
// 630.1 s; P4 kills the first process at 690.2 s, just after its last send, and resumes the next at
// 875 s, whose sends start at 885 s; P5 restarts the probe from 900.1 s, just after that process's
// last send, to 908 s, the third process's sends starting at 918 s, holds that process's second
// direct message to 58 s, and restarts the probe again from 993.1 s, just after its last send, to
// 998 s, the fourth process's sends starting at 1008 s. drop takes away the first process's
// receipt of a message.
type probeRun struct {
	intervals *ProbeIntervals
	stops     []ProbeStopRecord
	drop      func(path string, k int) bool
}

func newProbeRun() *probeRun {
	stop := func(name string, from, to float64) ProbeStopRecord {
		action, ended := probeAt(from), probeAt(to)
		return ProbeStopRecord{Stop: name, Verdict: VerdictPass, ActionAt: &action, EndedAt: &ended, Calls: []ProbeControlCall{}}
	}
	restart := func(killed, resumed float64, generation int) *ProbeRestart {
		return &ProbeRestart{End: ProbeEnd{KilledAt: probeAt(killed)}, StartAt: probeAt(resumed), Start: ProbeStart{Generation: generation, Resume: ProbeControlCall{AnswerAt: probeAt(resumed)}}}
	}
	heldSent, heldAt := probeAt(933), probeAt(991)
	held := ProbeLine{Event: "receipt", Path: probe.PathDirect, ID: messageID("g3", probe.PathDirect, 2), SentAt: &heldSent, At: &heldAt}
	p5 := ProbeStopRecord{Stop: "P5", Verdict: VerdictPass, Calls: []ProbeControlCall{},
		Receipts:          []ProbeLateReceipt{{Phase: ScrapePhaseBetween, Generation: 3, ID: held.ID, Receipt: &held}},
		FirstRestartEvent: restart(900.1, 908, 3),
		RestartEvent:      restart(993.1, 998, 4),
	}
	return &probeRun{
		intervals: ProbeIntervalsOf(EvaluatorIntervals{ProbeScrapeS: 10, ListenerScrapeS: 60, DispatchScrapeS: 60, EvaluationS: 30, AlertReadS: 5}),
		stops:     []ProbeStopRecord{stop("P2", 120.1, 300.1), stop("P1", 330.05, 510.05), stop("P3", 540.1, 630.1), stop("P4", 690.2, 875), p5},
		drop:      func(string, int) bool { return false },
	}
}

// lines are the four processes' lines.
func (r *probeRun) lines() [][]fedLine {
	first := func(path string, k int, sent time.Time) (bool, time.Time, bool) {
		s := sent.Sub(probeTestBase).Seconds()
		switch {
		case r.drop(path, k):
			return true, time.Time{}, false
		case s > 540.1 && s <= 630.1:
			return false, time.Time{}, false
		case s > 120.1 && s <= 300.1:
			return true, probeAt(300.2), true
		case path == probe.PathRole && s > 330.05 && s <= 510.05:
			return true, time.Time{}, false
		}
		return true, sent.Add(50 * time.Millisecond), true
	}
	third := func(path string, k int, sent time.Time) (bool, time.Time, bool) {
		if path == probe.PathDirect && k == 2 {
			return true, sent.Add(58 * time.Second), true
		}
		return true, sent.Add(50 * time.Millisecond), true
	}
	return [][]fedLine{
		probeTimeline("g1", probeAt(15), probe.DefaultInterval, 46, first),
		probeTimeline("g2", probeAt(885), probe.DefaultInterval, 2, nil),
		probeTimeline("g3", probeAt(918), probe.DefaultInterval, 6, third),
		probeTimeline("g4", probeAt(1008), probe.DefaultInterval, 4, nil),
	}
}

// probeSection is the probe section of the processes' lines, each in the generation of its place,
// with the stops and the evaluator's intervals given.
func probeSection(t *testing.T, intervals *ProbeIntervals, stops []ProbeStopRecord, generations ...[]fedLine) *ProbeSection {
	t.Helper()
	s := &ProbeSection{Pacer: ProbePacerRecord{Generations: []PacerGeneration{}}, Stops: stops, Intervals: intervals}
	if s.Stops == nil {
		s.Stops = []ProbeStopRecord{}
	}
	for i, lines := range generations {
		read := NewProbeLines(clocktest.New(probeTestBase))
		for _, l := range lines {
			feed(t, read, l)
		}
		s.AddLines(i+1, read.All())
	}
	return s
}

func (r *probeRun) section(t *testing.T) *ProbeSection {
	t.Helper()
	return probeSection(t, r.intervals, r.stops, r.lines()...)
}

// readProbeClause judges clause of h-v-probe from a record whose probe section is s, none where s
// is nil, and requires want, its detail naming detail.
func readProbeClause(t *testing.T, name, clause string, s *ProbeSection, want ClauseStatus, detail string) {
	t.Helper()
	verdicts := fieldVerdicts(t, "h-v-probe", func(rec *ComparisonRecord) {
		if s == nil {
			return
		}
		raw, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		rec.Probe = raw
	})
	requireStatuses(t, name, verdicts, map[string]ClauseStatus{clause: want}, detail)
}

// The judge decides probe.intervals from the record's probe section, judged again from its own
// fields: a pass where the run's evaluator scraped the probe at most every 10 s and the listener
// every 60 s and evaluated the rules every 30 s, and the probe's lines show its sends on a grid of
// 15 s and each overdue message counted 60 s after its send; a fail on any other interval; and
// incomplete where the record holds no probe section, no evaluator intervals, no overdue line or
// no two sends of one process on a path.
func TestTheJudgeReadsTheProbeIntervalsFromItsRecord(t *testing.T) {
	t.Parallel()
	const id = "probe.intervals"
	run := newProbeRun()
	passing := run.section(t)
	if err := comparisonSchemaError(t, "#/$defs/probe", passing); err != nil {
		t.Fatalf("the probe section violates comparison-v1: %v", err)
	}
	readProbeClause(t, "the production intervals", id, passing, ClausePass, "")

	with := func(change func(*ProbeIntervals)) *ProbeSection {
		intervals := *run.intervals
		change(&intervals)
		return probeSection(t, &intervals, run.stops, run.lines()...)
	}
	readProbeClause(t, "a scrape of the probe every 15 s", id, with(func(i *ProbeIntervals) { i.ProbeScrapeS = f64(15) }), ClauseFail, "15")
	readProbeClause(t, "the listener scraped every 10 s", id, with(func(i *ProbeIntervals) { i.ListenerScrapeS = f64(10) }), ClauseFail, "listener")
	readProbeClause(t, "an evaluation every 60 s", id, with(func(i *ProbeIntervals) { i.EvaluationS = f64(60) }), ClauseFail, "evaluat")
	unreceived := func(path string, k int, sent time.Time) (bool, time.Time, bool) {
		return true, sent.Add(50 * time.Millisecond), path != probe.PathRole || k != 3
	}
	readProbeClause(t, "sends 20 s apart", id, probeSection(t, run.intervals, nil, probeTimeline("g1", probeAt(15), 20*time.Second, 6, unreceived)), ClauseFail, "20s")
	early := run.lines()
	for i, l := range early[0] {
		if l.Event == "overdue" {
			at := l.SentAt.Add(45 * time.Second)
			early[0][i].At = &at
			break
		}
	}
	readProbeClause(t, "an overdue message counted 45 s after its send", id, probeSection(t, run.intervals, run.stops, early...), ClauseFail, "45s")

	readProbeClause(t, "no probe section", id, nil, ClauseIncomplete, "comparison.probe")
	readProbeClause(t, "no evaluator intervals", id, probeSection(t, nil, run.stops, run.lines()...), ClauseIncomplete, "intervals")
	readProbeClause(t, "no overdue line", id, probeSection(t, run.intervals, nil, probeTimeline("g1", probeAt(15), probe.DefaultInterval, 6, nil)), ClauseIncomplete, "overdue")
	roleUnreceived := func(path string, _ int, sent time.Time) (bool, time.Time, bool) {
		return true, sent.Add(50 * time.Millisecond), path != probe.PathRole
	}
	readProbeClause(t, "one send of each path", id, probeSection(t, run.intervals, nil, probeTimeline("g1", probeAt(15), probe.DefaultInterval, 1, roleUnreceived)), ClauseIncomplete, "two sends")
}

// The judge decides probe.delivery-each-15s from the record's probe section, judged again from its
// own fields: a pass where each path records a receipt at least every 15 s, within the 1 s the
// pacer holds the probe's clock to the wall clock, from its first send to its last, outside the
// stops' windows (P1's on the role path, P2's, P3's and P4's on both, each message P5 held on its
// path, and each of P5's restarts on both); a fail on a longer gap outside them; and incomplete
// where the record holds no probe section, no paths, a path with no send, or a stop whose window
// it cannot tell.
func TestTheJudgeReadsADeliveryEvery15sOnEachPath(t *testing.T) {
	t.Parallel()
	const id = "probe.delivery-each-15s"
	readProbeClause(t, "a receipt every 15 s outside the stops", id, newProbeRun().section(t), ClausePass, "")

	missing := newProbeRun()
	missing.drop = func(path string, k int) bool { return path == probe.PathDirect && k == 5 }
	readProbeClause(t, "a receipt missing outside every stop", id, missing.section(t), ClauseFail, "direct")
	directInRoleStop := newProbeRun()
	directInRoleStop.drop = func(path string, k int) bool { return path == probe.PathDirect && k >= 25 && k <= 27 }
	readProbeClause(t, "a direct gap inside the role path's stop", id, directInRoleStop.section(t), ClauseFail, "direct")
	early := newProbeRun()
	ended := probeAt(200.1)
	early.stops[0].EndedAt = &ended
	readProbeClause(t, "delivery not back at the stop's end", id, early.section(t), ClauseFail, "role")
	firstRestartUnrecorded := newProbeRun()
	p5 := &firstRestartUnrecorded.stops[len(firstRestartUnrecorded.stops)-1]
	p5.FirstRestartEvent = nil
	readProbeClause(t, "the gap of P5's first restart with no window of it", id, firstRestartUnrecorded.section(t), ClauseFail, "direct")

	readProbeClause(t, "no probe section", id, nil, ClauseIncomplete, "comparison.probe")
	noPaths := newProbeRun().section(t)
	noPaths.Paths = nil
	readProbeClause(t, "no paths", id, noPaths, ClauseIncomplete, "paths")
	noRole := newProbeRun().section(t)
	noRole.Paths = slices.DeleteFunc(noRole.Paths, func(p ProbePath) bool { return p.Path == probe.PathRole })
	readProbeClause(t, "no role path", id, noRole, ClauseIncomplete, "role")
	unended := newProbeRun()
	unended.stops[0].EndedAt = nil
	readProbeClause(t, "a stop with no end", id, unended.section(t), ClauseIncomplete, "P2")
	unresumed := newProbeRun()
	unresumed.stops[len(unresumed.stops)-1].FirstRestartEvent.Start.Resume.AnswerAt = time.Time{}
	readProbeClause(t, "a P5 restart with no resume", id, unresumed.section(t), ClauseIncomplete, "P5's first restart")
	directOnly := newProbeRun()
	lines := directOnly.lines()
	for i := range lines {
		lines[i] = slices.DeleteFunc(lines[i], func(l fedLine) bool { return l.Path == probe.PathRole })
	}
	readProbeClause(t, "a path with no send", id, probeSection(t, directOnly.intervals, directOnly.stops, lines...), ClauseIncomplete, "role")
}

// capturedProbeCall is one call the head capture made of the probe's control (probe-control/): its
// file's name there, the method and route and the body the capture's curl sent, read from the
// capture's manifest, the probe's answer, and the probe's standard output from the call on to the
// next call, which the call's .lines holds.
type capturedProbeCall struct {
	name    string
	request string
	body    string
	answer  capturedAnswer
	lines   []byte
}

// what is the call's request and body, as replayed and as a failure names it.
func (c capturedProbeCall) what() string { return strings.TrimSpace(c.request + " " + c.body) }

// capturedProbe is the head capture's probe of the observation build: the control address the
// capture called, the probe's standard output before its first call, and each call in order.
type capturedProbe struct {
	addr   string
	before []byte
	calls  []capturedProbeCall
}

// index is the index of the call named name, without its number.
func (c capturedProbe) index(t *testing.T, name string) int {
	t.Helper()
	i := slices.IndexFunc(c.calls, func(call capturedProbeCall) bool { return strings.TrimLeft(call.name, "0123456789-") == name })
	if i < 0 {
		t.Fatalf("the capture made no call %s of the probe's control", name)
	}
	return i
}

// output is the probe's standard output before the from-th call, with from 0, or of the calls from
// the from-th to the one before the to-th.
func (c capturedProbe) output(from, to int) []byte {
	var out []byte
	if from == 0 {
		out = slices.Clone(c.before)
	}
	for _, call := range c.calls[from:to] {
		out = append(out, call.lines...)
	}
	return out
}

// capturedCurl is a curl command of the capture's manifest: its method, its body, quoted as the
// shell's printf %q quotes it, the control's address and the route.
var capturedCurl = regexp.MustCompile(`-X (\S+) (?:--data-binary (\S+) )?http://([^/\s]+)(/\S*)$`)

// shellQuoted is one character the shell's printf %q escapes.
var shellQuoted = regexp.MustCompile(`\\(.)`)

// readCapturedProbe reads the head capture's calls of the probe's control in the manifest's order,
// and fails the test unless the calls' .lines are, in that order, the probe's whole standard output
// from its first call on.
func readCapturedProbe(t *testing.T) capturedProbe {
	t.Helper()
	const control = "probe-control/"
	const dir = headCapture + "/" + control
	var captured capturedProbe
	for line := range strings.Lines(string(capturedFixture(t, headCapture+"/manifest.jsonl"))) {
		var entry struct {
			Path    string `json:"path"`
			Command string `json:"command"`
		}
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatal(err)
		}
		name, ok := strings.CutPrefix(entry.Path, control)
		name, answered := strings.CutSuffix(name, ".http")
		if !ok || !answered || strings.Contains(name, "/") {
			continue
		}
		curl := capturedCurl.FindStringSubmatch(entry.Command)
		if curl == nil {
			t.Fatalf("the capture's %s came of %q, no curl of the probe's control", entry.Path, entry.Command)
		}
		if captured.addr == "" {
			captured.addr = curl[3]
		} else if curl[3] != captured.addr {
			t.Fatalf("the capture's %s called %s, its other calls %s", entry.Path, curl[3], captured.addr)
		}
		captured.calls = append(captured.calls, capturedProbeCall{
			name:    name,
			request: curl[1] + " " + curl[4],
			body:    shellQuoted.ReplaceAllString(curl[2], "$1"),
			answer:  readCapturedAnswer(t, dir+name+".http"),
			lines:   capturedFixture(t, dir+name+".lines"),
		})
	}
	if len(captured.calls) == 0 {
		t.Fatal("the capture's manifest names no call of the probe's control")
	}
	// Before is still empty, so output is every call's lines.
	before, ok := bytes.CutSuffix(capturedFixture(t, dir+"processes/probe-obs/stdout"), captured.output(0, len(captured.calls)))
	if !ok {
		t.Fatal("the .lines of the capture's calls are not the probe's standard output from its first call on")
	}
	captured.before = before
	return captured
}

// probeReplay is a probe control that replays captured calls: it takes each request only as the
// next captured call made it, writes that call's lines to lines, as the probe wrote them while the
// call ran and after, and answers the probe's captured answer. A request out of the capture's order
// fails the test, and ends a wait for the replay's calls.
type probeReplay struct {
	server *httptest.Server

	mu      sync.Mutex
	calls   []capturedProbeCall
	next    int
	refused string
}

func newProbeReplay(t *testing.T, lines io.Writer, calls []capturedProbeCall) *probeReplay {
	t.Helper()
	r := &probeReplay{calls: calls}
	r.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		request := strings.TrimSpace(req.Method + " " + req.URL.RequestURI() + " " + string(body))
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.next == len(r.calls) || request != r.calls[r.next].what() {
			r.refused = request
			t.Errorf("the probe's control took %s, which is not the capture's next call", request)
			http.Error(w, "not captured", http.StatusTeapot)
			return
		}
		call := r.calls[r.next]
		r.next++
		if lines != nil {
			_, _ = lines.Write(call.lines)
		}
		if call.answer.contentType != "" {
			w.Header().Set("Content-Type", call.answer.contentType)
		}
		w.WriteHeader(call.answer.status)
		_, _ = w.Write(call.answer.body)
	}))
	t.Cleanup(r.server.Close)
	return r
}

// await waits until the replay has answered n calls, and fails the test once it has refused one.
func (r *probeReplay) await(t *testing.T, what string, n int) {
	t.Helper()
	refused := testwait.Until(t, what, func() (string, bool) {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.refused, r.next >= n || r.refused != ""
	})
	if refused != "" {
		t.Fatalf("%s: the replay refused %s", what, refused)
	}
}

// control is a client of the replay, its calls stamped on clk.
func (r *probeReplay) control(clk clock.Clock) *ProbeControlClient {
	return NewProbeControlClient(strings.TrimPrefix(r.server.URL, "http://"), clk)
}

// capturedClientCall is the client's call that makes the captured call: each route and body the
// capture sent is one method of ProbeControlClient. It answers the clock a clock call read.
func capturedClientCall(t *testing.T, call capturedProbeCall) func(context.Context, *ProbeControlClient) (*ProbeClock, ProbeControlCall, error) {
	t.Helper()
	var body struct {
		Advance *string    `json:"advance"`
		Set     *time.Time `json:"set"`
		Paused  *bool      `json:"paused"`
		Paths   []string   `json:"paths"`
		Path    string     `json:"path"`
		Age     string     `json:"age"`
		Claim   *bool      `json:"claim"`
	}
	if call.body != "" {
		if err := json.Unmarshal([]byte(call.body), &body); err != nil {
			t.Fatalf("the capture's %s sent %s: %v", call.name, call.body, err)
		}
	}
	duration := func(text string) time.Duration {
		d, err := time.ParseDuration(text)
		if err != nil {
			t.Fatalf("the capture's %s sent %s: %v", call.name, call.body, err)
		}
		return d
	}
	read := func(do func(context.Context, *ProbeControlClient) (ProbeClock, ProbeControlCall, error)) func(context.Context, *ProbeControlClient) (*ProbeClock, ProbeControlCall, error) {
		return func(ctx context.Context, c *ProbeControlClient) (*ProbeClock, ProbeControlCall, error) {
			got, made, err := do(ctx, c)
			if err != nil {
				return nil, made, err
			}
			return &got, made, nil
		}
	}
	other := func(do func(context.Context, *ProbeControlClient) (ProbeControlCall, error)) func(context.Context, *ProbeControlClient) (*ProbeClock, ProbeControlCall, error) {
		return func(ctx context.Context, c *ProbeControlClient) (*ProbeClock, ProbeControlCall, error) {
			made, err := do(ctx, c)
			return nil, made, err
		}
	}
	switch {
	case call.request == "GET /test/clock" && call.body == "":
		return read(func(ctx context.Context, c *ProbeControlClient) (ProbeClock, ProbeControlCall, error) {
			return c.ReadClock(ctx)
		})
	case call.request == "POST /test/clock" && body.Advance != nil:
		d := duration(*body.Advance)
		return read(func(ctx context.Context, c *ProbeControlClient) (ProbeClock, ProbeControlCall, error) {
			return c.AdvanceClock(ctx, d)
		})
	case call.request == "POST /test/clock" && body.Set != nil:
		return read(func(ctx context.Context, c *ProbeControlClient) (ProbeClock, ProbeControlCall, error) {
			return c.SetClock(ctx, *body.Set)
		})
	case call.request == "POST /test/sends" && body.Paused != nil:
		return other(func(ctx context.Context, c *ProbeControlClient) (ProbeControlCall, error) {
			return c.PauseSends(ctx, *body.Paused)
		})
	case call.request == "POST /test/holds" && body.Paths != nil:
		return other(func(ctx context.Context, c *ProbeControlClient) (ProbeControlCall, error) {
			return c.HoldPaths(ctx, body.Paths...)
		})
	case call.request == "POST /test/holds/release" && body.Paths != nil:
		return other(func(ctx context.Context, c *ProbeControlClient) (ProbeControlCall, error) {
			return c.ReleasePaths(ctx, body.Paths...)
		})
	case call.request == "POST /test/holds/next" && body.Path != "":
		age := duration(body.Age)
		return other(func(ctx context.Context, c *ProbeControlClient) (ProbeControlCall, error) {
			return c.HoldNextReceipt(ctx, body.Path, age)
		})
	case call.request == "POST /test/role" && body.Claim != nil:
		return other(func(ctx context.Context, c *ProbeControlClient) (ProbeControlCall, error) {
			return c.ClaimRole(ctx, *body.Claim)
		})
	}
	t.Fatalf("the capture's %s made %s, which no method of the probe's control client makes", call.name, call.what())
	return nil
}

// probeLineEvents are the events of the probe's standard output (cmd/envoy-probe/README.md,
// "Standard output").
var probeLineEvents = []string{"listening", "ready", "send", "receipt", "overdue", "duplicate", "held", "foreign"}

// TestTheProbeControlClientReadsEachCapturedAnswer replays the head capture's calls of the probe's
// control (probe-control/, the probe's observation build at the harness commit): the client makes
// each call with the capture's request and body, at the control address the probe's listening
// line names, and reads the probe's answer as the capture holds it; ProbeLines reads each line the
// call caused whole; and each call answered otherwise fails as a probe answering so fails it. The
// normal build, started with the control's setting, names no control and exits 2.
func TestTheProbeControlClientReadsEachCapturedAnswer(t *testing.T) {
	t.Parallel()
	captured := readCapturedProbe(t)

	t.Run("each captured answer", func(t *testing.T) {
		t.Parallel()
		ctx := testwait.Context(t)
		clk := clocktest.New(probeTestBase)
		lines := NewProbeLines(clk)
		if _, err := lines.Write(captured.before); err != nil {
			t.Fatal(err)
		}
		listening, err := lines.Await(ctx, 0, "listening line of the control", func(l ProbeLine) bool { return l.Event == "listening" && l.Server == "control" })
		if err != nil || listening.Addr != captured.addr {
			t.Fatalf("the probe named its control at %+v (%v), the capture called %s", listening, err, captured.addr)
		}
		// The plan's capture holds a call of each route and each kind of move and hold.
		for _, kind := range []string{
			`GET /test/clock`, `POST /test/clock {"advance":`, `POST /test/clock {"set":`,
			`POST /test/sends {"paused":true}`, `POST /test/sends {"paused":false}`,
			`POST /test/holds {"paths":["direct"]}`, `POST /test/holds/release {"paths":["direct"]}`,
			`POST /test/holds {"paths":["direct","role"]}`, `POST /test/holds/release {"paths":["direct","role"]}`,
			`POST /test/holds/next {"path":"direct","age":"58s"}`, `POST /test/role {"claim":false}`, `POST /test/role {"claim":true}`,
		} {
			if !slices.ContainsFunc(captured.calls, func(c capturedProbeCall) bool { return strings.HasPrefix(c.what(), kind) }) {
				t.Errorf("the capture made no call %s of the probe's control", kind)
			}
		}
		control := newProbeReplay(t, lines, captured.calls).control(clk)
		var first, last *ProbeClock
		for _, call := range captured.calls {
			mark := lines.Mark()
			read, made, err := capturedClientCall(t, call)(ctx, control)
			if got := strings.TrimSpace(made.Method + " " + made.Route + " " + string(made.Body)); got != call.what() || made.Status != call.answer.status {
				t.Fatalf("%s: the client recorded %s answered %d, the capture %s answered %d", call.name, got, made.Status, call.what(), call.answer.status)
			}
			switch call.answer.status {
			case http.StatusOK:
				var want ProbeClock
				if err := json.Unmarshal(call.answer.body, &want); err != nil {
					t.Fatalf("%s: the captured clock %s: %v", call.name, call.answer.body, err)
				}
				if err != nil || read == nil || !read.Now.Equal(want.Now) || !slices.EqualFunc(read.Armed, want.Armed, time.Time.Equal) {
					t.Fatalf("%s: the client read %+v (%v), the captured answer %s", call.name, read, err, call.answer.body)
				}
				if !slices.IsSortedFunc(read.Armed, time.Time.Compare) || last != nil && read.Now.Before(last.Now) {
					t.Fatalf("%s: the clock %+v after %+v is not earliest first and never back", call.name, read, last)
				}
				if first == nil {
					first = read
				}
				last = read
			case http.StatusNoContent:
				if err != nil || read != nil || made.Error != nil || made.Answer != "" {
					t.Fatalf("%s: the client read %+v and %+v (%v) of a 204", call.name, read, made, err)
				}
			default:
				var refused *ProbeControlError
				if !errors.As(err, &refused) || errors.Is(err, ErrNoProbeControl) || refused.Call.Answer != strings.TrimSpace(string(call.answer.body)) ||
					made.Error == nil || *made.Error != err.Error() || read != nil {
					t.Fatalf("%s: the client read %+v and %v of the probe's refusal %d %s", call.name, made, err, call.answer.status, call.answer.body)
				}
			}
			got := lines.All()[mark.Index:]
			raws := strings.Split(strings.TrimSuffix(string(call.lines), "\n"), "\n")
			if len(call.lines) == 0 {
				raws = nil
			}
			if len(got) != len(raws) {
				t.Fatalf("%s: ProbeLines read %d lines of the %d the call caused", call.name, len(got), len(raws))
			}
			for i, raw := range raws {
				var want, back map[string]any
				encoded, err := json.Marshal(got[i])
				if err != nil {
					t.Fatal(err)
				}
				if err := errors.Join(json.Unmarshal([]byte(raw), &want), json.Unmarshal(encoded, &back)); err != nil {
					t.Fatalf("%s: %v", call.name, err)
				}
				delete(back, "read_at")
				if !reflect.DeepEqual(back, want) || !slices.Contains(probeLineEvents, got[i].Event) || !got[i].ReadAt.Equal(probeTestBase) {
					t.Fatalf("%s: ProbeLines read %s as %s", call.name, raw, encoded)
				}
			}
		}
		// The first clock the capture read arms the probe's first send as the pacer's start reads
		// it, the last deadline past the overdue scan a second on, and the first sends are sent at it.
		sends := slices.DeleteFunc(lines.All(), func(l ProbeLine) bool { return l.Event != "send" })
		if first == nil || len(first.Armed) == 0 || !first.Armed[len(first.Armed)-1].After(first.Now.Add(probeOverdueScan)) ||
			len(sends) == 0 || sends[0].SentAt == nil || !sends[0].SentAt.Equal(first.Armed[len(first.Armed)-1]) {
			t.Fatalf("the capture's first clock %+v arms no first send its first send line %+v was sent at", first, sends)
		}
	})

	// Each call answered otherwise fails as a probe answering so fails it: a 404, as the normal
	// build's mux answers every /test/ route, is no control; a 502 with the listener's answer, as
	// the probe answers a role release or claim the listener refused, is the control's refusal; a
	// clock answer with no clock, or cut short, reads no clock; and a 200 where the route answers
	// 204 is no success of that route.
	const listenerAnswer = `{"error":"listener unavailable"}`
	for _, change := range []struct {
		what   string
		answer func(capturedAnswer) (capturedAnswer, bool)
		failed func(error) bool
	}{
		{
			what: "a 404",
			answer: func(capturedAnswer) (capturedAnswer, bool) {
				return capturedAnswer{status: http.StatusNotFound, body: []byte("404 page not found\n")}, true
			},
			failed: func(err error) bool { return errors.Is(err, ErrNoProbeControl) },
		},
		{
			what: "a 502 with the listener's answer",
			answer: func(capturedAnswer) (capturedAnswer, bool) {
				return capturedAnswer{status: http.StatusBadGateway, contentType: "application/json", body: []byte(listenerAnswer)}, true
			},
			failed: func(err error) bool {
				var refused *ProbeControlError
				return errors.As(err, &refused) && refused.Call.Status == http.StatusBadGateway && refused.Call.Answer == listenerAnswer && !errors.Is(err, ErrNoProbeControl)
			},
		},
		{
			what: "a clock answer with no clock",
			answer: func(a capturedAnswer) (capturedAnswer, bool) {
				a.body = []byte(`{"armed":[]}`)
				return a, a.status == http.StatusOK
			},
			failed: func(err error) bool { return strings.Contains(err.Error(), "no clock") },
		},
		{
			what: "a clock answer cut short",
			answer: func(a capturedAnswer) (capturedAnswer, bool) {
				a.body = a.body[:len(a.body)/2]
				return a, a.status == http.StatusOK
			},
			failed: func(err error) bool { return strings.Contains(err.Error(), "no clock") },
		},
		{
			what: "a 200 where the route answers 204",
			answer: func(a capturedAnswer) (capturedAnswer, bool) {
				return capturedAnswer{status: http.StatusOK, contentType: "application/json", body: []byte(`{"now":"2026-12-12T09:00:00Z","armed":[]}`)}, a.status == http.StatusNoContent
			},
			failed: func(err error) bool {
				var refused *ProbeControlError
				return errors.As(err, &refused) && refused.Call.Status == http.StatusOK
			},
		},
	} {
		t.Run(change.what, func(t *testing.T) {
			t.Parallel()
			var calls []capturedProbeCall
			for _, call := range captured.calls {
				if answer, ok := change.answer(call.answer); ok {
					call.answer = answer
					calls = append(calls, call)
				}
			}
			if len(calls) == 0 {
				t.Fatalf("the capture holds no answer to change to %s", change.what)
			}
			control := newProbeReplay(t, nil, calls).control(clocktest.New(probeTestBase))
			for _, call := range calls {
				read, made, err := capturedClientCall(t, call)(testwait.Context(t), control)
				if err == nil || !change.failed(err) || read != nil || made.Error == nil || *made.Error != err.Error() || made.Status != call.answer.status {
					t.Errorf("%s answered %s: the client read %+v and %+v (%v)", call.name, change.what, read, made, err)
				}
			}
		})
	}

	// The normal build refuses the control's setting at its start: it exits 2 having written no
	// line, so it names no control to call, and its standard error names the setting.
	t.Run("the normal build", func(t *testing.T) {
		t.Parallel()
		const dir = headCapture + "/probe-control/processes/probe-normal/"
		var process struct {
			Env []string `json:"env"`
		}
		var exit struct {
			Signal     *string `json:"signal"`
			WaitStatus int     `json:"wait_status"`
		}
		if err := errors.Join(json.Unmarshal(capturedFixture(t, dir+"process.json"), &process), json.Unmarshal(capturedFixture(t, dir+"exit.json"), &exit)); err != nil {
			t.Fatal(err)
		}
		lines := NewProbeLines(clocktest.New(probeTestBase))
		if _, err := lines.Write(capturedFixture(t, dir+"stdout")); err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(process.Env, func(v string) bool { return strings.HasPrefix(v, probe.ControlAddrSetting+"=") }) {
			t.Fatalf("the capture started the normal build with %q, not %s", process.Env, probe.ControlAddrSetting)
		}
		if exit.Signal != nil || exit.WaitStatus != 2 || len(lines.All()) != 0 || !strings.Contains(string(capturedFixture(t, dir+"stderr")), probe.ControlAddrSetting) {
			t.Fatalf("the normal build ended %+v with lines %+v, want exit 2, no line, and its standard error naming %s", exit, lines.All(), probe.ControlAddrSetting)
		}
	})
}
