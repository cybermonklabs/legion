//go:build unix

package testnats

import (
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"

	"github.com/sjawhar/envoy/internal/testwait"
)

// heldAuthentication holds each client's authentication, once it has said so on entered, until
// release is closed, and then refuses the client.
type heldAuthentication struct {
	entered chan<- struct{}
	release <-chan struct{}
}

func (a heldAuthentication) Check(natsserver.ClientAuthentication) bool {
	a.entered <- struct{}{}
	<-a.release
	return false
}

// errorRecorder is t with each Errorf recorded rather than failing t.
type errorRecorder struct {
	testing.TB

	mu     sync.Mutex
	errors []string
}

func (r *errorRecorder) Errorf(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.errors = append(r.errors, fmt.Sprintf(format, args...))
}

func (r *errorRecorder) Deadline() (time.Time, bool) {
	if timed, ok := r.TB.(interface{ Deadline() (time.Time, bool) }); ok {
		return timed.Deadline()
	}
	return time.Time{}, false
}

func (r *errorRecorder) recorded() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.errors...)
}

// heldShutdown is a server one of whose clients is in its authentication, which holds until letGo
// is called: nats-server checks it on the client's read loop, and its Shutdown waits for that
// goroutine, so the server's shutdown cannot end before letGo. The row's end lets it go and shuts
// the server down, whatever the row found; letGo may be called more than once.
func heldShutdown(t *testing.T) (server *Server, srv *natsserver.Server, letGo func()) {
	t.Helper()
	entered, release := make(chan struct{}, 1), make(chan struct{})
	srv, err := natsserver.NewServer(&natsserver.Options{
		Host: "127.0.0.1", Port: natsserver.RANDOM_PORT, NoLog: true, NoSigs: true,
		CustomClientAuthentication: heldAuthentication{entered: entered, release: release},
	})
	if err != nil {
		t.Fatalf("create the server: %v", err)
	}
	letGo = sync.OnceFunc(func() { close(release) })
	t.Cleanup(func() {
		letGo()
		srv.Shutdown()
	})
	go srv.Start()
	testwait.Until(t, "the server to accept connections", func() (bool, bool) {
		ready := srv.ReadyForConnections(100 * time.Millisecond)
		return ready, ready
	})
	conn, err := net.Dial("tcp", srv.Addr().String())
	if err != nil {
		t.Fatalf("dial the server: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if _, err := conn.Write([]byte("CONNECT {\"verbose\":false}\r\n")); err != nil {
		t.Fatalf("send CONNECT: %v", err)
	}
	testwait.Receive(t, "the client's authentication to begin", entered)
	server = &Server{srv: srv, name: "held-member", url: "nats://held-member.invalid:4222", store: "/held/store"}
	return server, srv, letGo
}

// errorRecorderWithDeadline is an errorRecorder that names its own test binary's deadline, as
// deadlineRecorder does for a fatalRecorder, so a row can set the moment every wait for a fact
// gives up (testwait.GiveUpAt) rather than wait for the binary's.
type errorRecorderWithDeadline struct {
	*errorRecorder
	deadline time.Time
}

func (r *errorRecorderWithDeadline) Deadline() (time.Time, bool) { return r.deadline, true }

// errorsGivingUpAt is an errorRecorderWithDeadline for t whose waits give up at end
// (testwait.DeadlineGivingUpAt), as givingUpAt is for a fatalRecorder.
func errorsGivingUpAt(t *testing.T, end time.Time) *errorRecorderWithDeadline {
	return &errorRecorderWithDeadline{errorRecorder: &errorRecorder{TB: t}, deadline: testwait.DeadlineGivingUpAt(end)}
}

// A Stop whose server has not shut down when every wait for a fact gives up fails the test naming
// the server and its store, how long it waited, and every goroutine's stack, and returns, rather
// than holding the test to go test's alarm. Here a client's authentication never returns
// (heldShutdown), and the row sets that moment 2 s ahead (errorsGivingUpAt) rather than wait for
// the binary's own. The stop must return at that moment: not before it, and not later than
// LateSlack after it beyond the time the machine held this process up meanwhile (OnTimeWithin).
func TestAStopWhoseServerDoesNotShutDownFailsNamingTheServer(t *testing.T) {
	t.Parallel()
	server, srv, letGo := heldShutdown(t)
	meter := testwait.StartStallMeter(t)
	called := time.Now()
	giveUp := called.Add(2 * time.Second)
	recorder := errorsGivingUpAt(t, giveUp)
	server.stop(recorder)
	took := testwait.OnTimeWithin(t, meter, "the stop of a server that never shut down", called, giveUp.Sub(called), testwait.LateSlack)
	if early := time.Until(giveUp); early > 0 {
		t.Errorf("the stop returned %s before every wait for a fact gives up", early)
	}
	failures := recorder.recorded()
	if len(failures) != 1 {
		t.Fatalf("the stop recorded %d failures, want 1: %q", len(failures), failures)
	}
	const (
		before = "the NATS server held-member at nats://held-member.invalid:4222 (store /held/store) had not shut down "
		after  = " after its stop began, when every wait for a fact gives up"
	)
	for _, want := range []string{before, after, "goroutine ", "heldAuthentication.Check("} {
		if !strings.Contains(failures[0], want) {
			t.Errorf("the failure does not say %q:\n%s", want, failures[0])
		}
	}
	// Between those two phrases the failure says how long the stop waited: no longer than the call
	// took (stop rounds it to the millisecond). It can be 0s, where a stall spent the span before
	// the give-up before the stop began.
	if _, rest, found := strings.Cut(failures[0], before); found {
		reported, _, _ := strings.Cut(rest, after)
		waited, err := time.ParseDuration(reported)
		switch {
		case err != nil:
			t.Errorf("the failure says the stop waited %q, which is no duration: %v", reported, err)
		case waited < 0 || waited > took+time.Millisecond:
			t.Errorf("the failure says the stop waited %s, want no less than 0 and no more than the %s the call took", waited, took)
		}
	}
	if server.running() {
		t.Error("the stop left the server attached")
	}
	letGo()
	testwait.Returns(t, "the server's shutdown once its client's authentication returned", srv.WaitForShutdown)
}

// A Stop whose server takes longer to shut down than testwait.CleanupShare, as a loaded machine
// makes a shutdown take, waits for that shutdown and fails nothing: the shutdown is the fact stop
// waits for, and the row's own give-up is far off. Here stop runs on a goroutine of its own, and
// the held authentication (heldShutdown) is let go slowShutdown after the row saw the stop take the
// server off, which is the stop's first step, before any wait of its own begins. So the shutdown
// cannot end sooner than slowShutdown after that step, however late the stop's goroutine first ran.
func TestAStopWaitsForAShutdownLongerThanTheCleanupShare(t *testing.T) {
	t.Parallel()
	const slowShutdown = testwait.CleanupShare + 2*time.Second
	server, _, letGo := heldShutdown(t)
	recorder := &errorRecorder{TB: t}
	returned := make(chan time.Time, 1)
	go func() {
		server.stop(recorder)
		returned <- time.Now()
	}()
	testwait.Until(t, "the stop to take the server off (the last read is whether it runs)", func() (bool, bool) {
		running := server.running()
		return running, !running
	})
	detached := time.Now()
	released := make(chan time.Time, 1)
	release := time.AfterFunc(slowShutdown, func() {
		released <- time.Now()
		letGo()
	})
	t.Cleanup(func() { release.Stop() })
	stopped := testwait.Receive(t, "the stop's return", returned)
	if took := stopped.Sub(detached); took < slowShutdown {
		t.Errorf("the stop returned %s after it took the server off, before the shutdown it waits for could end at %s", took, slowShutdown)
	}
	select {
	case at := <-released:
		if stopped.Before(at) {
			t.Errorf("the stop returned %s before the shutdown was let go", at.Sub(stopped))
		}
	default:
		t.Error("the stop returned before the shutdown was let go")
	}
	if failures := recorder.recorded(); len(failures) != 0 {
		t.Fatalf("the stop of a server that shut down %s after the stop took it off recorded %d failures, want none: %q", slowShutdown, len(failures), failures)
	}
}

// passingGiveUp is t, whose deadline a row moves, when it calls pass, so that the moment every
// wait for a fact gives up passed a second before and the deadline itself is still ahead, as for a
// binary whose last test ended near its deadline.
type passingGiveUp struct {
	testing.TB
	mu       sync.Mutex
	deadline time.Time
}

func (p *passingGiveUp) Deadline() (time.Time, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.deadline.IsZero() {
		return p.deadline, true
	}
	if timed, ok := p.TB.(interface{ Deadline() (time.Time, bool) }); ok {
		return timed.Deadline()
	}
	return time.Time{}, false
}

func (p *passingGiveUp) pass() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.deadline = testwait.DeadlineGivingUpAt(time.Now().Add(-time.Second))
}

// mainRunResult is what afterTheTests's MainRun answered: its exit code, what the stop reported,
// and when MainRun returned.
type mainRunResult struct {
	code     int
	report   string
	returned time.Time
}

// afterTheTests has MainRun stop server after the last test, as it stops the package's shared
// server, for a test whose deadline is deadline. MainRun runs on a goroutine of its own, and the
// channel answered gets its result; the shared server is set aside until then. However the row
// ends, its end lets the server's shutdown go (letGo) and waits for that goroutine, so no later
// test finds the shared server set aside or set back late, even where the stop ignores its own
// end.
func afterTheTests(t *testing.T, server *Server, letGo func(), deadline time.Time) <-chan mainRunResult {
	t.Helper()
	var reported strings.Builder
	held := &sharedTB{TB: &errorRecorderWithDeadline{errorRecorder: &errorRecorder{TB: t}, deadline: deadline}, report: &reported}
	held.Cleanup(func() { server.stop(held) })
	sharedMu.Lock()
	aside, asideCleanup := shared, sharedCleanup
	shared, sharedCleanup = nil, held
	sharedMu.Unlock()
	ran := make(chan mainRunResult, 1)
	done := make(chan struct{})
	t.Cleanup(func() {
		letGo()
		<-done
	})
	go func() {
		defer close(done)
		code := MainRun(func() int { return 0 })
		returned := time.Now()
		sharedMu.Lock()
		shared, sharedCleanup = aside, asideCleanup
		sharedMu.Unlock()
		ran <- mainRunResult{code: code, report: reported.String(), returned: returned}
	}()
	return ran
}

// The stop StartUnbound answers, which a TestMain runs after m.Run, as the daemon's testnats.Main
// does for its in-process pool, waits for the server's shutdown past the moment every wait for a
// fact gives up, up to the test binary's deadline (sharedTB.runAfterTests). Here the test that
// started the server has its give-up pass before the stop.
func TestAnUnboundServersStopAfterTheGiveUpWaitsForItsShutdown(t *testing.T) {
	t.Parallel()
	asker := &passingGiveUp{TB: t}
	server, stop := StartUnbound(asker)
	asker.pass()
	if err := stop(); err != nil {
		t.Errorf("the stop of an unbound server after the give-up answered %v, want its shutdown waited for", err)
	}
	if server.running() {
		t.Error("the stop left the server attached")
	}
}

// MainRun's shutdown of the package's shared server after the last test waits past the give-up
// too. The row sets the shared server aside, starts one for a test whose give-up then passes, and
// has MainRun shut it down, with every cleanup the shared server registers.
//
//nolint:paralleltest // it takes the package's shared server aside and sets shared and sharedCleanup, which every other test's URL reads.
func TestMainRunShutsTheSharedServerDownAfterTheGiveUp(t *testing.T) {
	sharedMu.Lock()
	aside, asideCleanup := shared, sharedCleanup
	shared, sharedCleanup = nil, nil
	sharedMu.Unlock()
	t.Cleanup(func() {
		sharedMu.Lock()
		defer sharedMu.Unlock()
		if sharedCleanup != nil {
			sharedCleanup.run()
		}
		shared, sharedCleanup = aside, asideCleanup
	})
	asker := &passingGiveUp{TB: t}
	server := sharedServer(asker)
	asker.pass()
	code := MainRun(func() int { return 0 })
	sharedMu.Lock()
	shared, sharedCleanup = nil, nil
	sharedMu.Unlock()
	if code != 0 {
		t.Errorf("MainRun after tests that all passed answered %d, want 0: its shutdown of the shared server after the give-up failed (its reasons are on stderr)", code)
	}
	if server.srv.running() {
		t.Error("MainRun left the shared server attached")
	}
}

// MainRun's stop after the last test waits for a shutdown that ends after the give-up. Here the
// give-up passed a second before, and the server's shutdown is let go 2 s after the row saw the
// stop take the server off (heldShutdown), which is the stop's first step. A stop that gave up at
// the give-up checks the shutdown just after that step, so it finds the shutdown held unless its
// goroutine stalls 2 s in between, the gap TestAStopWaitsForAShutdownLongerThanTheCleanupShare has
// too. A stop that did not wait at all returns before the shutdown was let go.
//
//nolint:paralleltest // it sets the package's shared server and sharedCleanup (afterTheTests), which every other test's URL reads.
func TestMainRunWaitsForAShutdownPastTheGiveUpAfterTheTests(t *testing.T) {
	server, _, letGo := heldShutdown(t)
	ran := afterTheTests(t, server, letGo, testwait.DeadlineGivingUpAt(time.Now().Add(-time.Second)))
	testwait.Until(t, "MainRun's stop to take the server off (the last read is whether it runs)", func() (bool, bool) {
		running := server.running()
		return running, !running
	})
	// The release is timed before the shutdown is let go: a stop that waits for the shutdown
	// returns after both, and timing it after letGo could read a moment after such a return.
	released := make(chan time.Time, 1)
	release := time.AfterFunc(2*time.Second, func() {
		released <- time.Now()
		letGo()
	})
	t.Cleanup(func() { release.Stop() })
	got := testwait.Receive(t, "MainRun's return", ran)
	if got.code != 0 {
		t.Errorf("MainRun after tests that all passed answered %d, want 0: its stop of a server whose shutdown ended after the give-up reported %q", got.code, firstLine(got.report))
	}
	select {
	case at := <-released:
		if got.returned.Before(at) {
			t.Errorf("MainRun returned %s before the shutdown was let go", at.Sub(got.returned))
		}
	default:
		t.Error("MainRun returned before the shutdown was let go")
	}
}

// A shutdown after the last test that has not ended at the test binary's deadline fails the binary
// then, naming the server (stop), with exit code 1, rather than leaving it to the watchdog of the
// shared testwait package, which prints every goroutine's stack 2 s past the end of
// bazel/sh/deadline.sh's budget, and to the TERM the script sends its lead after that end (5 s, or
// less for a deadline under 6 s, whose budget it floors at 1 s). Here the server's shutdown never
// ends, and the deadline is 2 s ahead.
//
//nolint:paralleltest // it sets the package's shared server and sharedCleanup (afterTheTests), which every other test's URL reads.
func TestMainRunFailsAShutdownAfterTheTestsThatOutlastsTheDeadline(t *testing.T) {
	server, _, letGo := heldShutdown(t)
	meter := testwait.StartStallMeter(t)
	began := time.Now()
	deadline := began.Add(2 * time.Second)
	got := testwait.Receive(t, "MainRun's return", afterTheTests(t, server, letGo, deadline))
	testwait.OnTimeWithin(t, meter, "MainRun's stop of a server that never shut down", began, deadline.Sub(began), testwait.LateSlack)
	if early := deadline.Sub(got.returned); early > 0 {
		t.Errorf("MainRun returned %s before the test binary's deadline", early)
	}
	if got.code != 1 {
		t.Errorf("MainRun answered %d, want 1: the shared server's shutdown never ended", got.code)
	}
	if want := "the NATS server held-member at nats://held-member.invalid:4222 (store /held/store) had not shut down "; !strings.Contains(got.report, want) {
		t.Errorf("the stop's report does not say %q: %q", want, firstLine(got.report))
	}
}

// After the last test, a stand-in for a test gives up at the test binary's deadline as a TestMain
// counts it (testwait.MainDeadline), where that comes before the test's own, or where the test
// that started the server names none, as a benchmark does: testing counts the test's from when
// m.Run starts its alarm, after the TestMain's setup.
func TestASharedTBAfterTheTestsGivesUpAtTheDeadlineATestMainCounts(t *testing.T) {
	t.Parallel()
	counted, bounded := testwait.MainDeadline()
	if !bounded {
		t.Skip("under -timeout 0, with no Bazel deadline, the binary has no deadline to count")
	}
	for _, starter := range []struct {
		name string
		tb   testing.TB
	}{
		{"a test whose deadline comes an hour later", errorsGivingUpAt(t, counted.Add(time.Hour))},
		{"a starter that names no deadline", struct{ testing.TB }{t}},
	} {
		held := &sharedTB{TB: starter.tb, afterTests: true}
		if end, _ := testwait.GiveUpAt(held); !end.Equal(counted) {
			t.Errorf("after the tests, for %s, the stand-in gives up at %s, want the deadline a TestMain counts, %s", starter.name, end, counted)
		}
	}
}

// The deadline a TestMain counts is no later than the end of bazel/sh/deadline.sh's budget, which
// it exports as LEGION_DEADLINE_END, its lead before its TERM (5 s, or less for a deadline under
// 6 s): a runner that starts the binary late, such as a service test starting its services first,
// moves the -timeout span's end past it. Here that end is 5 s ahead, before the binary's own
// deadline.
func TestTheDeadlineATestMainCountsIsNoLaterThanTheRunsDeadlineEnd(t *testing.T) {
	// Not parallel: it sets LEGION_DEADLINE_END, which MainDeadline reads.
	end := time.Unix(time.Now().Add(5*time.Second).Unix(), 0)
	if flagged, bounded := testwait.MainDeadline(); bounded && !end.Before(flagged) {
		t.Skipf("the binary's own deadline, %s, comes before the end this row sets, %s", flagged, end)
	}
	t.Setenv("LEGION_DEADLINE_END", strconv.FormatInt(end.Unix(), 10))
	if got, bounded := testwait.MainDeadline(); !bounded || !got.Equal(end) {
		t.Errorf("with LEGION_DEADLINE_END at %s, the deadline a TestMain counts is %s (bounded %t), want that end", end, got, bounded)
	}
}

// firstLine is the first line of a report, without the goroutine stacks after it.
func firstLine(report string) string {
	line, _, _ := strings.Cut(report, "\n")
	return line
}
