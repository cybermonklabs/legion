package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/modeltools"
	"github.com/sjawhar/legion/tools/models/internal/selection"
	"github.com/sjawhar/legion/tools/models/internal/verdict"
)

// lockedBuffer is a log that the stages and the server write to side by side.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// Every transpile of the run, the baseline's and two faults' at once, talks to one Apalache
// server, which the run starts once with the launcher quint would run and --port=0, on the port
// the server's own process owns; TLC runs on the transpiled file without one.
func TestConcurrentTranspilesShareTheRunsOneApalacheServer(t *testing.T) {
	s, m := searchFixture(t)
	servers := withFakeServers(t, s)
	s.env["QUINT_HOME"] = "/quint-home"
	s.options.Jobs = 2
	m.Properties = append(m.Properties, manifest.Property{Name: "reached", Kind: "witness"})
	for _, name := range []string{"first", "second"} {
		f := faultPatch(t, s, name, "model/model.qnt", "baseline", name)
		f.Violates = "mutex"
		m.Faults = append(m.Faults, f)
	}
	faultPorts := make(chan string, 2)
	var hold, witness string
	both := make(chan struct{})
	done := make(chan []string, 1)
	go func() {
		var ports []string
		for range 2 {
			select {
			case port := <-faultPorts:
				ports = append(ports, port)
			case <-time.After(5 * time.Second):
				t.Error("faults were not concurrent")
			}
		}
		close(both)
		done <- ports
	}()
	s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
		if c.Args[0] == "git" {
			return checker.Capture(ctx, c)
		}
		port := endpointOf(c)
		if isTLC(c) {
			if port != "" {
				t.Errorf("TLC run holds an Apalache endpoint: %v", c.Args)
			}
			switch source := tlcSourceOf(t, c); {
			case strings.HasPrefix(tlcCheckOf(t, c), "q_noObservation0 =="):
				witness = source
				return checker.Output{Text: tlcWitness, Code: 1}
			case source == "baseline":
				return checker.Output{Text: tlcOK}
			}
			return checker.Output{Text: tlcBad, Code: 1}
		}
		out := transpiledFrom(t, c)
		if strings.Contains(out.Text, "source: baseline") {
			hold = port
			return out
		}
		faultPorts <- port
		<-both
		return out
	}
	s.runSearchForTest(t, *m, []string{"exhaustive"})
	ports := <-done
	if len(s.results.Rows) != 4 || s.results.ExitCode() != 0 || witness != "baseline" {
		t.Fatalf("rows %v", s.results.Rows)
	}
	started := servers.all()
	if len(started) != 1 {
		t.Fatalf("%d servers started, want one for the run", len(started))
	}
	port := strconv.Itoa(started[0].Port())
	if hold != port || !slices.Equal(ports, []string{port, port}) || port == "0" || port == "8822" {
		t.Fatalf("transpiles on ports %s and %v, want each on the run's server's owned port %s, neither 0 nor Apalache's default", hold, ports, port)
	}
	c := servers.commands[0]
	if want := []string{"/quint-home/apalache-dist-0.62.4/apalache/bin/apalache-mc", "server", "--port=0"}; !slices.Equal(c.Args, want) || filepath.Dir(c.Dir) != s.work {
		t.Fatalf("server command %v in %s, want %v in the run's work directory", c.Args, c.Dir, want)
	}
}

// twoTranspiles is a fixture whose run transpiles twice, one after the other: the baseline's
// entry, then the fault's patched tree.
func twoTranspiles(t *testing.T) (*session, *manifest.Model, *fakeServers, *lockedBuffer) {
	t.Helper()
	s, m := searchFixture(t)
	servers := withFakeServers(t, s)
	log := &lockedBuffer{}
	s.Stderr = log
	f := faultPatch(t, s, "planted", "model/model.qnt", "baseline", "planted")
	f.Violates = "mutex"
	m.Faults = []manifest.Fault{f}
	return s, m, servers, log
}

// A server that exited between two transpiles is named on stderr, and the next transpile starts
// another and sends its command there. The run frees the exited server's port when it stops that
// server, so the new server may get the same port. The servers are fakes, with no process and no
// socket, so the test sees the replacement as the runner does: a second server, with a pid of its
// own, on the port that the second transpile names.
func TestAnExitedApalacheServerIsNamedAndReplaced(t *testing.T) {
	s, m, servers, log := twoTranspiles(t)
	var ports []string
	s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
		switch {
		case c.Args[0] == "git":
			return checker.Capture(ctx, c)
		case isTranspile(c):
			ports = append(ports, endpointOf(c))
			return transpiledFrom(t, c)
		case tlcSourceOf(t, c) == "baseline":
			servers.first(t).kill()
			return checker.Output{Text: tlcOK}
		}
		return checker.Output{Text: tlcBad, Code: 1}
	}
	s.runSearchForTest(t, *m, []string{"exhaustive"})
	started := servers.all()
	if s.results.ExitCode() != 0 || len(started) != 2 || len(ports) != 2 ||
		ports[0] != strconv.Itoa(started[0].port) || ports[1] != strconv.Itoa(started[1].port) {
		t.Fatalf("servers %d, transpile ports %v, rows %v", len(started), ports, s.results.Rows)
	}
	if first, second := started[0], started[1]; first == second || first.Pid() == second.Pid() || !first.Exited() {
		t.Fatalf("server pids %d and %d, one server %t, the first exited %t; want two servers with pids of their own, the first exited", first.Pid(), second.Pid(), first == second, first.Exited())
	}
	named := fmt.Sprintf("localhost:%d (pid 1000)", started[0].port)
	reported := false
	for line := range strings.SplitSeq(log.String(), "\n") {
		if strings.Contains(line, named) && strings.Contains(line, "exited") && strings.Contains(line, "starting another") &&
			strings.Contains(line, "signal: killed") && strings.Contains(line, "fake server output") {
			reported = true
			break
		}
	}
	if !reported {
		t.Fatalf("stderr does not report replacing %s:\n%s", named, log)
	}
}

// A transpile that fails while its server goes away is NORESULT naming the server, not a verdict
// on the model: neither the baseline's FAIL nor a caught fault.
func TestTranspileWhoseServerGoesAwayIsNoResultNamingTheServer(t *testing.T) {
	for _, tc := range []struct{ name, how string }{
		{"exits", "exited (signal: killed)"},
		{"refuses connections", "stopped accepting connections"},
		{"loses its listening socket", "no longer owns a listening socket on its port"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, m, servers, log := twoTranspiles(t)
			m.Faults = nil
			s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
				if !isTranspile(c) {
					t.Fatalf("checker ran without a transpiled module: %v", c.Args)
				}
				f := servers.first(t)
				switch tc.name {
				case "exits":
					f.kill()
				case "refuses connections":
					f.refuse()
				case "loses its listening socket":
					f.disown()
				}
				return checker.Output{Code: 1, Stderr: "error: Apalache server unavailable\n"}
			}
			s.runSearchForTest(t, *m, []string{"exhaustive"})
			f := servers.first(t)
			name := fmt.Sprintf("the Apalache server on localhost:%d (pid 1000)", f.Port())
			rows := s.results.Rows
			if len(rows) != 1 || rows[0].Verdict.Status != verdict.NoResult || !strings.Contains(rows[0].Verdict.Detail, name) || !strings.Contains(rows[0].Verdict.Detail, tc.how) {
				t.Fatalf("rows %+v, want one NORESULT that names %s and says it %s", rows, name, tc.how)
			}
			if !f.wasStopped() && tc.name != "exits" || !strings.Contains(log.String(), name) {
				t.Fatalf("server stopped %t; stderr:\n%s", f.wasStopped(), log)
			}
		})
	}
}

// A transpile that fails while its server serves is the model's own failure, as before.
func TestTranspileThatFailsOnALiveServerKeepsQuintsError(t *testing.T) {
	s, m, servers, _ := twoTranspiles(t)
	m.Faults = nil
	s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
		return checker.Output{Code: 1, Stderr: "error: [QNT404] Name 'missing' not found\n"}
	}
	s.runSearchForTest(t, *m, []string{"exhaustive"})
	rows := s.results.Rows
	if len(rows) != 1 || rows[0].Verdict.Detail != "quint compile --target=tlaplus main: error: [QNT404] Name 'missing' not found" || servers.first(t).wasStopped() {
		t.Fatalf("rows %+v", rows)
	}
}

// One deadline covers a transpile once it holds its slot: the start of the run's server and the
// command, which ends at that deadline, so the run's first transpile takes one `transpile` bound, as
// the deep budget and the Job deadline count it, and the next, on the running server, gets the whole
// bound. A start and a command that pass the bound inside the slot report the transpile's bound,
// and a start that takes the whole bound leaves the command no time. The fake clock runs the
// server's start, and a command that times out runs to its deadline.
func TestTranspileBoundCoversTheServersStart(t *testing.T) {
	const detail = "quint compile --target=tlaplus main: timed out after 1s; raise depths.ci.exhaustive.timeouts.transpile"
	for _, tc := range []struct {
		name     string
		start    time.Duration
		timesOut bool
		bounds   []time.Duration
		rows     []string
	}{
		{"the command gets what the start left", 600 * time.Millisecond, false, []time.Duration{400 * time.Millisecond, time.Second}, []string{"PASS", "PASS"}},
		{"a command that reaches it reports the bound", 600 * time.Millisecond, true, []time.Duration{400 * time.Millisecond}, []string{"NORESULT " + detail}},
		{"a start that takes the whole bound", time.Second, false, nil, []string{"NORESULT " + detail}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, m, servers, _ := twoTranspiles(t)
			m.Depths["ci"].Exhaustive.Timeouts["transpile"] = "1s"
			if len(tc.rows) == 1 {
				m.Faults = nil
			}
			s.StartServer = func(ctx context.Context, c checker.Command, port int) (Server, error) {
				time.Sleep(tc.start)
				return servers.start(ctx, c, port)
			}
			var mu sync.Mutex
			var bounds []time.Duration
			synctest.Test(t, func(t *testing.T) {
				s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
					switch {
					case c.Args[0] == "git":
						return checker.Capture(ctx, c)
					case isTranspile(c):
						if c.Timeout != time.Second {
							t.Errorf("command reports a bound of %v, want the transpile's 1s", c.Timeout)
						}
						mu.Lock()
						bounds = append(bounds, time.Until(c.Deadline))
						mu.Unlock()
						if tc.timesOut {
							time.Sleep(time.Until(c.Deadline))
							return timedOut(c)
						}
						return transpiledFrom(t, c)
					case tlcSourceOf(t, c) == "baseline":
						return checker.Output{Text: tlcOK}
					}
					return checker.Output{Text: tlcBad, Code: 1}
				}
				s.runSearchForTest(t, *m, []string{"exhaustive"})
			})
			var rows []string
			for _, row := range s.results.Rows {
				got := row.Verdict.Status
				if got != verdict.Pass {
					got += " " + row.Verdict.Detail
				}
				rows = append(rows, got)
			}
			if !slices.Equal(bounds, tc.bounds) || !slices.Equal(rows, tc.rows) {
				t.Fatalf("command bounds %v, rows %q; want %v, %q", bounds, rows, tc.bounds, tc.rows)
			}
		})
	}
}

// transpileFixture is a session with a search of the fixture's exhaustive entry, a --jobs pool of
// jobs slots, and the fake servers it starts, whose start takes start, for tests that call a
// transpile directly.
func transpileFixture(t *testing.T, jobs int, start time.Duration) (*session, *search, *fakeServers) {
	t.Helper()
	s, m := searchFixture(t)
	servers := withFakeServers(t, s)
	s.slots = newSlots(jobs)
	s.StartServer = func(ctx context.Context, c checker.Command, port int) (Server, error) {
		time.Sleep(start) // Whatever its context says, as a start that hangs.
		return servers.start(ctx, c, port)
	}
	q, err := s.newSearch(t.Context(), *m, "exhaustive", *m.Depths["ci"].Exhaustive)
	if err != nil {
		t.Fatal(err)
	}
	file(t, s.work, "tree/model.qnt", "baseline\n")
	return s, q, servers
}

// A transpile's bound starts once it holds its slot of the --jobs pool: the wait for the slot is
// time another check spends inside its own bound, so a transpile that waits long for it still has
// its whole bound for the server's start and the command. On the fake clock another check holds
// the one slot for 5s.
func TestTranspileBoundStartsOnceItHoldsItsSlot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, q, _ := transpileFixture(t, 1, 600*time.Millisecond)
		began := time.Now()
		var startAt, left time.Duration
		start := s.StartServer
		s.StartServer = func(ctx context.Context, c checker.Command, port int) (Server, error) {
			startAt = time.Since(began)
			return start(ctx, c, port)
		}
		s.Capture = func(_ context.Context, c checker.Command) checker.Output {
			left = time.Until(c.Deadline)
			time.Sleep(300 * time.Millisecond)
			return transpiledFrom(t, c)
		}
		if err := s.slots.acquire(t.Context(), 1); err != nil {
			t.Fatal(err)
		}
		go func() {
			time.Sleep(5 * time.Second)
			s.slots.release(1)
		}()
		dir := filepath.Join(s.work, "tree")
		_, out, err := q.transpile(t.Context(), dir, filepath.Join(dir, "model.qnt"), "main", time.Second)
		if err != nil || startAt != 5*time.Second || left != 400*time.Millisecond {
			t.Fatalf("transpile: %v (%+v); server start at +%v, command had %v left; want the start at +5s, once the slot is free, and 400ms left of the 1s bound",
				err, out, startAt, left)
		}
	})
}

// A transpile that waits for the server's lock, while another transpile's start holds it past this
// one's bound, stops waiting at its deadline and gives the bound and the field that raises it.
func TestTranspileStopsWaitingForTheServerAtItsDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, q, _ := transpileFixture(t, 2, 3*time.Second)
		s.Capture = func(_ context.Context, c checker.Command) checker.Output { return transpiledFrom(t, c) }
		dir := filepath.Join(s.work, "tree")
		first := make(chan error, 1)
		go func() {
			_, _, err := s.transpiled(t.Context(), q, dir, filepath.Join(dir, "model.qnt"), "main", time.Minute)
			first <- err
		}()
		synctest.Wait()
		file(t, s.work, "other/model.qnt", "other\n")
		other := filepath.Join(s.work, "other")
		began := time.Now()
		_, ran, err := s.transpiled(t.Context(), q, other, filepath.Join(other, "model.qnt"), "main", time.Second)
		waited := time.Since(began)
		const want = "quint compile --target=tlaplus main: no Apalache server accepted a connection within the transpile bound of 1s; raise depths.ci.exhaustive.timeouts.transpile"
		if err == nil || err.Error() != want || !ran.TimedOut() || waited != time.Second {
			t.Fatalf("second transpile after %v: %v (%+v); want %q after 1s", waited, err, ran, want)
		}
		if err := <-first; err != nil {
			t.Fatalf("first transpile: %v", err)
		}
	})
}

// A transpile whose command fails while another transpile restarts the run's server waits to learn
// whether its own server still serves only within its bound: at its deadline it ends with the
// bound and the field that raises it, though the restart still holds the server's lock. On the
// fake clock the restart takes 3s and the bound is 1s.
func TestFailedTranspileStopsWaitingForARestartAtItsDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, q, servers := transpileFixture(t, 2, 0)
		s.StartServer = func(ctx context.Context, c checker.Command, port int) (Server, error) {
			if len(servers.all()) != 0 {
				time.Sleep(3 * time.Second) // The restart, whatever its context says.
			}
			return servers.start(ctx, c, port)
		}
		file(t, s.work, "other/model.qnt", "other\n")
		dir, other := filepath.Join(s.work, "tree"), filepath.Join(s.work, "other")
		restarted := make(chan error, 1)
		s.Capture = func(_ context.Context, c checker.Command) checker.Output {
			if c.Dir == other {
				return transpiledFrom(t, c)
			}
			servers.first(t).kill()
			go func() {
				_, _, err := s.transpiled(t.Context(), q, other, filepath.Join(other, "model.qnt"), "main", time.Minute)
				restarted <- err
			}()
			synctest.Wait()
			return checker.Output{Code: 1, Stderr: "error: Apalache server unavailable\n"}
		}
		began := time.Now()
		_, ran, err := s.transpiled(t.Context(), q, dir, filepath.Join(dir, "model.qnt"), "main", time.Second)
		waited := time.Since(began)
		want := fmt.Sprintf("quint compile --target=tlaplus main: timed out after 1s waiting to check the Apalache server on localhost:%d (pid 1000); quint: error: Apalache server unavailable; raise depths.ci.exhaustive.timeouts.transpile", servers.first(t).port)
		if err == nil || err.Error() != want || !ran.TimedOut() || waited != time.Second {
			t.Fatalf("failed transpile after %v: %v (%+v); want %q after 1s", waited, err, ran, want)
		}
		if err := <-restarted; err != nil {
			t.Fatalf("the restart's transpile: %v", err)
		}
	})
}

// A transpile whose command fails on a server whose probe answers nothing stops probing at its
// deadline: it ends with the bound and the field that raises it, and keeps the server, which it
// could not show had stopped serving. On the fake clock the command takes 600ms of the 1s bound.
func TestFailedTranspileStopsProbingItsServerAtItsDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, q, servers := transpileFixture(t, 1, 0)
		s.Capture = func(_ context.Context, c checker.Command) checker.Output {
			time.Sleep(600 * time.Millisecond)
			servers.first(t).hang()
			return checker.Output{Code: 1, Stderr: "error: Apalache server unavailable\n"}
		}
		dir := filepath.Join(s.work, "tree")
		began := time.Now()
		_, ran, err := s.transpiled(t.Context(), q, dir, filepath.Join(dir, "model.qnt"), "main", time.Second)
		waited := time.Since(began)
		f := servers.first(t)
		want := fmt.Sprintf("quint compile --target=tlaplus main: timed out after 1s waiting to check the Apalache server on localhost:%d (pid 1000); quint: error: Apalache server unavailable; raise depths.ci.exhaustive.timeouts.transpile", f.port)
		if err == nil || err.Error() != want || !ran.TimedOut() || waited != time.Second || f.wasStopped() {
			t.Fatalf("failed transpile after %v: %v (%+v), server stopped %t; want %q after 1s and the server kept", waited, err, ran, f.wasStopped(), want)
		}
	})
}

// A failed transpile's look that cannot read its server's sockets decides nothing: the transpile
// looks again startupCadence later, and keeps Quint's error and the server once a look sees the
// server serve, or reaches its bound and keeps the server, which it could not show had stopped
// serving. A look that sees the server exit names the exit at once. On the fake clock the command
// takes 600ms of the 1s bound.
func TestFailedTranspileLooksAgainAtAServerItCouldNotRead(t *testing.T) {
	const quint = "error: [QNT404] Name 'missing' not found"
	for _, tc := range []struct {
		name     string
		look     func(*fakeServer)
		took     time.Duration
		timedOut bool
		// served: the failure is Quint's own. Otherwise the transpile is NORESULT naming the server
		// and reason.
		served bool
		reason string
	}{
		{name: "one look fails to read, the next sees it serve", look: func(f *fakeServer) { f.unread(1) }, took: 650 * time.Millisecond, served: true},
		{name: "every look fails to read", look: func(f *fakeServer) { f.unread(-1) }, took: time.Second, timedOut: true},
		{name: "a look sees it exit", look: (*fakeServer).crash, took: 600 * time.Millisecond, reason: "signal: killed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, q, servers := transpileFixture(t, 1, 0)
				s.Capture = func(_ context.Context, c checker.Command) checker.Output {
					time.Sleep(600 * time.Millisecond)
					tc.look(servers.first(t))
					return checker.Output{Code: 1, Stderr: quint + "\n"}
				}
				dir := filepath.Join(s.work, "tree")
				began := time.Now()
				_, ran, err := s.transpiled(t.Context(), q, dir, filepath.Join(dir, "model.qnt"), "main", time.Second)
				waited := time.Since(began)
				f := servers.first(t)
				name := serverName(f)
				switch {
				case err == nil || !strings.Contains(err.Error(), quint):
					t.Fatalf("failed transpile: %v; want Quint's error %q in it", err, quint)
				case waited != tc.took || ran.TimedOut() != tc.timedOut || tc.timedOut && ran.Timeout != time.Second:
					t.Fatalf("failed transpile ended after %v with timeout %v; want after %v, timed out %t at the 1s bound", waited, ran.Timeout, tc.took, tc.timedOut)
				case tc.served && (ran.Problem != "" || strings.Contains(err.Error(), name)):
					t.Fatalf("failed transpile on a server that serves: %v (%+v); want Quint's error alone", err, ran)
				case !tc.served && (!strings.Contains(ran.Problem, name) || !strings.Contains(ran.Problem, tc.reason)):
					t.Fatalf("failed transpile: problem %q; want NORESULT naming %s and %q", ran.Problem, name, tc.reason)
				case (tc.served || tc.timedOut) && f.wasStopped():
					t.Fatal("the transpile stopped a server it could not show had stopped serving")
				}
			})
		})
	}
}

// A transpile whose command fails at its deadline takes no lock to learn how its server fared, even
// where the lock is free: the deadline has passed, so the row gives the bound and the field that
// raises it, not the exit of a server that crashed under the command. On the fake clock the
// command runs its whole 1s bound and fails.
func TestFailedTranspileTakesNoFreeLockAfterItsDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, q, servers := transpileFixture(t, 1, 0)
		s.Capture = func(_ context.Context, c checker.Command) checker.Output {
			servers.first(t).kill()
			time.Sleep(time.Until(c.Deadline))
			return checker.Output{Code: 1, Stderr: "error: Apalache server unavailable\n"}
		}
		dir := filepath.Join(s.work, "tree")
		_, ran, err := s.transpiled(t.Context(), q, dir, filepath.Join(dir, "model.qnt"), "main", time.Second)
		want := fmt.Sprintf("quint compile --target=tlaplus main: timed out after 1s waiting to check the Apalache server on localhost:%d (pid 1000); quint: error: Apalache server unavailable; raise depths.ci.exhaustive.timeouts.transpile", servers.first(t).port)
		if err == nil || err.Error() != want || !ran.TimedOut() {
			t.Fatalf("failed transpile: %v (%+v); want %q", err, ran, want)
		}
	})
}

// A start whose context has ended starts no launcher: the launcher, whose first act marks that it
// ran, never runs, and the error says the start started nothing, where a launcher it started would
// name its pid.
func TestStartApalacheStartsNothingAfterItsDeadline(t *testing.T) {
	dir := t.TempDir()
	file(t, dir, "apalache-mc", "#!/bin/sh\ntouch \"$0.ran\"\nexec sleep 600\n")
	ended, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	proc, err := startApalache(ended, checker.Command{Args: []string{filepath.Join(dir, "apalache-mc"), "server", "--port=0"}, Dir: dir}, 0)
	if proc != nil || !errors.Is(err, context.DeadlineExceeded) || !strings.HasPrefix(err.Error(), "started nothing:") {
		t.Fatalf("start after the deadline: %v, %v; want no process and a deadline error that says it started nothing", proc, err)
	}
	if manifest.RegularFile(filepath.Join(dir, "apalache-mc.ran")) {
		t.Fatal("the launcher ran after the deadline")
	}
}

// The dial of a real server runs within its context: one whose context has ended connects to
// nothing, though the port accepts, so the start's looks and a failed transpile's end with the
// transpile's bound.
func TestApalacheProbeDialsWithinItsContext(t *testing.T) {
	l, err := net.Listen("tcp", "localhost:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if err := dialTCP(t.Context(), l.Addr().String()); err != nil {
		t.Fatalf("a dial within a live context did not connect to a port that accepts: %v", err)
	}
	ended, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	if err := dialTCP(ended, l.Addr().String()); err == nil {
		t.Fatal("a dial whose deadline had passed connected")
	}
}

// A transpile that arrives at the server's lock while another waits for it writes nothing that the
// waiter reads once the lock's release wakes it. A woken waiter reads the lock of the server's
// condition before it holds the server's mutex (sync.Cond.Wait), so the condition has its lock from
// when the server is made. The race detector cannot see that read: go builds sync without race
// instrumentation of its memory (noRaceFuncPkgs in cmd/internal/objabi/pkgspecial.go, read by
// cmd/compile/internal/ssagen/ssa.go:339-341, at go1.27.3). So a goroutine of the test makes the
// same read as the waiter does, outside the mutex and ordered after nothing the arrival did; under
// -race an arrival that writes the condition's lock is a data race with it.
func TestApalacheServerLockWakesAWaiterAnotherArrivedBeside(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := (&session{}).apalacheServer()
		if err := a.lock(t.Context()); err != nil {
			t.Fatal(err)
		}
		var took atomic.Int32
		var transpiles sync.WaitGroup
		take := func() {
			if err := a.lock(t.Context()); err != nil {
				t.Error(err)
				return
			}
			took.Add(1)
			a.unlock()
		}
		transpiles.Go(take)
		synctest.Wait()
		transpiles.Go(func() {
			time.Sleep(time.Second) // On the fake clock: once the arrival and the waiter have both taken the lock.
			if a.free.L != sync.Locker(&a.mu) {
				t.Error("the server's condition does not wait on the server's mutex")
			}
		})
		transpiles.Go(take)
		synctest.Wait()
		a.unlock()
		transpiles.Wait()
		if took.Load() != 2 {
			t.Fatalf("%d of the two transpiles took the lock", took.Load())
		}
	})
}

// launcherFixture puts script where the run looks for the Apalache launcher, and uses the real
// server start, which runs it.
func launcherFixture(t *testing.T, script string) (*session, *manifest.Model, *lockedBuffer) {
	t.Helper()
	s, m := searchFixture(t)
	s.StartServer = nil
	home := t.TempDir()
	file(t, home, "apalache-dist-0.62.4/apalache/bin/apalache-mc", "#!/bin/sh\n"+script)
	s.env["QUINT_HOME"] = home
	log := &lockedBuffer{}
	s.Stderr = log
	s.Capture = func(_ context.Context, c checker.Command) checker.Output {
		t.Fatalf("a checker ran without a server: %v", c.Args)
		return checker.Output{}
	}
	return s, m, log
}

func onlyNoResult(t *testing.T, s *session, want string) {
	t.Helper()
	rows := s.results.Rows
	if len(rows) != 1 || rows[0].Verdict.Status != verdict.NoResult || !strings.HasPrefix(rows[0].Verdict.Detail, want) {
		t.Fatalf("rows %+v, want one NORESULT %q", rows, want)
	}
}

// A server that exits before it listens on an owned port is NORESULT naming the server, its pid,
// its requested port 0, and its exit output.
func TestApalacheServerThatExitsBeforeServingIsNoResult(t *testing.T) {
	s, m, log := launcherFixture(t, "echo 'Exception in thread \"main\" java.net.BindException: Address already in use' >&2\nexit 1\n")
	s.runSearchForTest(t, *m, []string{"exhaustive"})
	onlyNoResult(t, s, "quint compile --target=tlaplus main: the Apalache server started with --port=0: pid ")
	detail := s.results.Rows[0].Verdict.Detail
	if !strings.Contains(detail, "(started with --port=0) exited (exit status 1) before it served") ||
		!strings.Contains(detail, `Exception in thread "main" java.net.BindException: Address already in use`) {
		t.Fatalf("detail %q", detail)
	}
	if !strings.Contains(log.String(), "started with --port=0") {
		t.Fatalf("stderr did not log failed start:\n%s", log)
	}
}

// A server that never serves reaches the transpile's own bound, which names the server, its pid,
// its requested port 0, what its start observed, and the field that raises the bound: on the fake
// clock, the start's context ends at the bound.
func TestApalacheServerThatNeverAcceptsReachesTheTranspileBound(t *testing.T) {
	s, m := searchFixture(t)
	m.Depths["ci"].Exhaustive.Timeouts["transpile"] = "1s"
	var waited time.Duration
	s.StartServer = func(ctx context.Context, _ checker.Command, port int) (Server, error) {
		began := time.Now()
		<-ctx.Done()
		waited = time.Since(began)
		return nil, fmt.Errorf("pid 1000 (started with --port=%d) did not serve: %w; observed: no socket", port, ctx.Err())
	}
	synctest.Test(t, func(t *testing.T) {
		s.Capture = func(_ context.Context, c checker.Command) checker.Output {
			t.Errorf("a checker ran without a server: %v", c.Args)
			return checker.Output{}
		}
		s.runSearchForTest(t, *m, []string{"exhaustive"})
	})
	onlyNoResult(t, s, "quint compile --target=tlaplus main: ")
	detail := s.results.Rows[0].Verdict.Detail
	for _, part := range []string{"pid 1000 ", "--port=0", "observed: no socket", "depths.ci.exhaustive.timeouts.transpile"} {
		if !strings.Contains(detail, part) {
			t.Errorf("detail %q does not name %q", detail, part)
		}
	}
	if waited != time.Second {
		t.Fatalf("the start waited %v, want the 1s bound", waited)
	}
}

// A start that returns a server with no port of its own, as a start given to the run may, gives
// the transpile NORESULT naming the server's pid and its --port=0, and the run stops that server
// and never sends Quint to localhost:0.
func TestApalacheServerWithoutAnAssignedPortIsStoppedAndNoResult(t *testing.T) {
	s, m := searchFixture(t)
	var started []*fakeServer
	s.StartServer = func(context.Context, checker.Command, int) (Server, error) {
		f := &fakeServer{pid: 1000}
		started = append(started, f)
		return f, nil
	}
	t.Cleanup(func() { s.server.stop() })
	s.Capture = func(_ context.Context, c checker.Command) checker.Output {
		t.Errorf("a checker ran without a server's port: %v", c.Args)
		return checker.Output{}
	}
	s.runSearchForTest(t, *m, []string{"exhaustive"})
	onlyNoResult(t, s, "quint compile --target=tlaplus main: ")
	detail := s.results.Rows[0].Verdict.Detail
	if len(started) != 1 || !started[0].wasStopped() || !strings.Contains(detail, "pid 1000 ") || !strings.Contains(detail, "--port=0") {
		t.Fatalf("%d servers started, the first stopped %t, detail %q; want one, stopped, and its pid and --port=0 named",
			len(started), len(started) == 1 && started[0].wasStopped(), detail)
	}
}

// The run owns its server: it stops it when the run ends, also on an interrupt and on a limit.
func TestRunStopsItsApalacheServer(t *testing.T) {
	for _, end := range []string{"done", "interrupt", "limit"} {
		t.Run(end, func(t *testing.T) {
			t.Setenv("MODELS_JAVA", "1")
			// On the fake clock the limit ends only once every goroutine of the run waits, so the
			// run reaches its server's start first, however loaded the machine is.
			synctest.Test(t, func(t *testing.T) {
				s, m := searchFixture(t)
				servers := withFakeServers(t, s)
				s.env["APALACHE_VERSION"] = "0.62.4"
				s.Tools = func(context.Context, string, bool, io.Writer) (map[string]string, error) { return s.env, nil }
				options := Options{Depth: "ci", Jobs: 1}
				if end == "limit" {
					ci := m.Depths["ci"]
					ci.Limit = "200ms"
					m.Depths["ci"] = ci
					options.EnforceLimit = true
				}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
					if isTranspile(c) {
						return checker.Output{Text: transpiled}
					}
					if end == "done" {
						return checker.Output{Text: tlcOK}
					}
					if end == "interrupt" {
						cancel()
					}
					<-ctx.Done()
					return checker.Output{Code: -1, Problem: "interrupted"}
				}
				if _, err := s.Run(ctx, []selection.Model{selected(*m, "exhaustive")}, options); err != nil {
					t.Fatal(err)
				}
				started := servers.all()
				if len(started) != 1 || !started[0].wasStopped() {
					t.Fatalf("servers %d, stopped %t", len(started), len(started) == 1 && started[0].wasStopped())
				}
			})
		})
	}
}

// The run's one server writes, byte for byte, the TLA+ that a transpile with a server of its own
// writes, for each exhaustive entry of the repository's Quint models at ci: one transpile after
// another, and all at once. It runs the pinned Quint and Apalache, so it needs MODELS_JAVA=1 and
// the tools in MODELS_TOOLS_DIR, which `models tools` installs.
func TestOneApalacheServerTranspilesTheBytesOfAServerPerTranspile(t *testing.T) {
	if os.Getenv("MODELS_JAVA") != "1" {
		t.Skip("needs MODELS_JAVA=1 and the pinned tools in MODELS_TOOLS_DIR")
	}
	ctx := t.Context()
	root, err := manifest.Root(".")
	if err != nil {
		t.Fatal(err)
	}
	settings, err := modeltools.Tools(ctx, root, true, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := manifest.Load(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	env := checker.Environment()
	for key, value := range settings {
		env[key] = value
	}
	env.PrependPath(filepath.Join(env["JAVA_HOME"], "bin"))
	log := &lockedBuffer{}
	s := &session{Runner: Runner{Root: root, Stderr: log, Capture: checker.Capture}, work: t.TempDir(), env: env,
		options: Options{Depth: "ci", Jobs: 4}, java: true, apalache: settings["APALACHE_VERSION"], slots: newSlots(4)}
	t.Cleanup(func() { s.server.stop() })
	const bound = 10 * time.Minute
	type entry struct {
		q               *search
		name, dir, file string
		own             string
	}
	var entries []entry
	for _, m := range catalog.Models() {
		d := m.Depths["ci"]
		if m.Kind != "quint" || d.Exhaustive == nil {
			continue
		}
		q, err := s.newSearch(ctx, m, "exhaustive", *d.Exhaustive)
		if err != nil {
			t.Fatal(err)
		}
		tree, err := s.quintTree(ctx, m, treeOptions{})
		if err != nil {
			t.Fatal(err)
		}
		seen := map[string]bool{}
		for _, p := range m.Properties {
			if !p.ChecksAt("ci") || !p.ChecksStage("exhaustive") {
				continue
			}
			e := q.forProperty(p)
			if seen[e.file+" "+e.module] {
				continue
			}
			seen[e.file+" "+e.module] = true
			dir := filepath.Join(tree, m.Dir)
			entries = append(entries, entry{q: e, name: m.ID + " " + e.module, dir: dir, file: filepath.Join(dir, e.file)})
		}
	}
	if len(entries) == 0 {
		t.Fatal("UNKNOWN: the manifest gave no exhaustive entry at ci to compare")
	}
	for i, e := range entries {
		listener, err := net.Listen("tcp", "localhost:0")
		if err != nil {
			t.Fatal(err)
		}
		port := listener.Addr().(*net.TCPAddr).Port
		if err := listener.Close(); err != nil {
			t.Fatal(err)
		}
		// The command the runner ran before it kept a server: quint finds none on the port and
		// starts one of its own, which it stops when it exits.
		out := checker.Capture(ctx, checker.Command{Args: []string{env["QUINT"], "compile", "--target=tlaplus", "--main", e.q.module,
			"--invariant", "true", "--apalache-version", s.apalache, fmt.Sprintf("--server-endpoint=localhost:%d", port), "--verbosity=0", e.file},
			Dir: e.dir, Env: env, Timeout: bound, SplitStderr: true})
		if out.Problem != "" || out.Code != 0 || !strings.HasPrefix(out.Text, "----") {
			t.Fatalf("%s on a server of its own: %+v", e.name, out)
		}
		entries[i].own = out.Text
		t.Logf("%s: %d bytes of TLA+, %.1fs on a server of its own", e.name, len(out.Text), out.Elapsed.Seconds())
	}
	shared := func(e entry) (string, *time.Duration) {
		target, out, err := e.q.transpile(ctx, e.dir, e.file, e.q.module, bound)
		if err != nil {
			t.Errorf("%s on the run's server: %v", e.name, err)
			return "", nil
		}
		data, err := os.ReadFile(filepath.Join(target, e.q.module+".tla"))
		if err != nil {
			t.Error(err)
		}
		return string(data), out.Elapsed
	}
	for _, e := range entries {
		got, elapsed := shared(e)
		if got != e.own {
			t.Errorf("%s: the run's server wrote %d bytes that differ from the %d of a server of its own", e.name, len(got), len(e.own))
		} else {
			t.Logf("%s: the same bytes, %.1fs on the run's server", e.name, elapsed.Seconds())
		}
	}
	var wg sync.WaitGroup
	for _, e := range entries {
		wg.Go(func() {
			if got, _ := shared(e); got != e.own {
				t.Errorf("%s at once with the others: the run's server wrote %d bytes that differ from the %d of a server of its own", e.name, len(got), len(e.own))
			}
		})
	}
	wg.Wait()
	if n := strings.Count(log.String(), "accepts connections after"); n != 1 {
		t.Errorf("%d servers started for %d transpiles, want one:\n%s", n, 2*len(entries), log)
	}
}
