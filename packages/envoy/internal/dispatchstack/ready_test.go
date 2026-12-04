package dispatchstack

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The launcher's readiness, as awaitReady waits for it, each against a stand-in whose readiness
// answer the test controls: a fake the registry builds, an HTTP server, a process that ends, and a
// Postgres whose answers the test gives.

// standInFake is a fake the registry builds whose /healthz answers 503 until the test says it is
// ready, counting each ask.
type standInFake struct {
	ready  atomic.Bool
	asked  atomic.Int32
	closed atomic.Bool
}

func (f *standInFake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/healthz" {
		http.NotFound(w, r)
		return
	}
	f.asked.Add(1)
	if !f.ready.Load() {
		http.Error(w, "still starting", http.StatusServiceUnavailable)
		return
	}
	_, _ = io.WriteString(w, "ok")
}

func (f *standInFake) Close() { f.closed.Store(true) }

// A fake that does not yet answer 200 holds its start, so nothing that depends on it starts; once
// it answers 200, its start returns the port it serves on.
func TestReadinessStartsNothingUntilTheServiceAnswers200(t *testing.T) {
	t.Parallel()
	stand := &standInFake{}
	product := fakeProduct{
		product:      "stand-in",
		name:         "stand-in fake",
		portVariable: "STAND_IN_PORT",
		starts:       func(Settings) bool { return true },
		build:        func(fakeInput) fakeHandler { return stand },
	}
	type started struct {
		fake *runningFake
		err  error
	}
	done := make(chan started, 1)
	go func() {
		fake, err := startFake(context.Background(), product, Settings{}, 0, fakeInput{})
		done <- started{fake, err}
	}()
	testwait.Eventually(t, "the stand-in to be asked for its readiness twice", func() bool { return stand.asked.Load() >= 2 })
	select {
	case result := <-done:
		t.Fatalf("the start returned while the stand-in answered 503: %+v", result)
	default:
	}
	stand.ready.Store(true)
	result := testwait.Receive(t, "the start of the stand-in once it answers 200", done)
	if result.err != nil {
		t.Fatalf("the start failed: %v", result.err)
	}
	t.Cleanup(func() { result.fake.stop(context.Background()) })
	response, err := fixtureClient.Get("http://127.0.0.1:" + strconv.Itoa(result.fake.port) + "/healthz")
	if err != nil {
		t.Fatalf("the started fake does not answer on its port: %v", err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("the started fake answers %s", response.Status)
	}
	result.fake.stop(context.Background())
	if !stand.closed.Load() {
		t.Fatal("the stop did not close the fake")
	}
}

// standInServer serves handler on a loopback address of the test's own.
func standInServer(t *testing.T, handler http.Handler) string {
	t.Helper()
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(handler)
	server.Listener = listener
	server.Start()
	t.Cleanup(server.Close)
	return server.URL
}

// A service that answers, but not 200, until its bound fails the start at the bound, naming the
// service, what it was waited for, its last answer and its last lines.
func TestReadinessFailsAtTheBoundNamingTheServiceAndItsLastLines(t *testing.T) {
	t.Parallel()
	url := standInServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "still migrating", http.StatusInternalServerError)
	}))
	const bound = 300 * time.Millisecond
	ready := httpReadiness("stack 0's Dispatch", url+"/healthz", bound)
	ready.lastLines = func() string { return "migration 0072 running\nmigration 0073 running" }
	began := time.Now()
	err := awaitReady(context.Background(), ready)
	if err == nil {
		t.Fatal("the wait for a service answering 500 succeeded")
	}
	if waited := time.Since(began); waited < bound {
		t.Fatalf("the wait failed after %s, before its bound of %s", waited, bound)
	}
	for _, said := range []string{
		"stack 0's Dispatch did not answer GET " + url + "/healthz with 200 within 300ms",
		"last read: 500 Internal Server Error: still migrating",
		"its last lines:\nmigration 0072 running\nmigration 0073 running",
	} {
		if !strings.Contains(err.Error(), said) {
			t.Errorf("the failure does not say %q: %v", said, err)
		}
	}
}

// A process that exits before it answers fails the start at once, naming how it ended and its
// last lines, without waiting out the bound.
func TestReadinessFailsAtOnceWhenTheProcessEnds(t *testing.T) {
	t.Parallel()
	output := newLineTail(io.Discard)
	process := exec.Command("sh", "-c", "echo starting; echo the database is not there >&2; exit 3")
	process.Stdout, process.Stderr = output, output
	if err := process.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan struct{})
	go func() {
		_ = process.Wait()
		close(ended)
	}()
	// The address it would serve on refuses every ask, as a server that never bound does.
	ready := httpReadiness("stack 0's Dispatch", "http://"+testport.Refused(t)+"/healthz", time.Hour)
	ready.ended = ended
	ready.howEnded = func() string { return process.ProcessState.String() }
	ready.lastLines = output.String
	failed := make(chan error, 1)
	go func() { failed <- awaitReady(context.Background(), ready) }()
	err := testwait.Receive(t, "the wait for a process that exited", failed)
	if err == nil {
		t.Fatal("the wait for a process that exited succeeded")
	}
	for _, said := range []string{
		"stack 0's Dispatch ended before it was ready (exit status 3)",
		"its last lines:\nstarting\nthe database is not there",
	} {
		if !strings.Contains(err.Error(), said) {
			t.Errorf("the failure does not say %q: %v", said, err)
		}
	}
}

// The image provider's Postgres: while the server that answers on the socket is the image's
// entrypoint's own, its postmaster.pid naming a process other than 1, the wait goes on, so no
// stack database is created and nothing that depends on Postgres starts; once the container's
// process 1 answers, the wait returns.
func TestReadinessOfTheImageProvidersServerWaitsForProcessOne(t *testing.T) {
	t.Parallel()
	var pid atomic.Value
	pid.Store("64")
	var askedPID atomic.Int32
	query := func(_ context.Context, statements ...string) ([]string, error) {
		answers := make([]string, 0, len(statements))
		for _, statement := range statements {
			switch statement {
			case selectOne:
				answers = append(answers, "1")
			case processOne:
				askedPID.Add(1)
				answers = append(answers, pid.Load().(string))
			default:
				return nil, errors.New("the stand-in answers no " + statement)
			}
		}
		return answers, nil
	}
	done := make(chan error, 1)
	go func() { done <- awaitReady(context.Background(), postgresReadiness("stack 0's Postgres", query, true)) }()
	testwait.Eventually(t, "the stand-in to be asked its postmaster's process twice", func() bool { return askedPID.Load() >= 2 })
	select {
	case err := <-done:
		t.Fatalf("the wait returned while the entrypoint's server answered: %v", err)
	default:
	}
	pid.Store("1")
	if err := testwait.Receive(t, "the wait once process 1 answers", done); err != nil {
		t.Fatalf("the wait failed once process 1 answered: %v", err)
	}
}

// A wait the launcher's own stop ends returns at once, saying so.
func TestReadinessEndsWhenTheLauncherStops(t *testing.T) {
	t.Parallel()
	ctx, stop := context.WithCancel(context.Background())
	var asked atomic.Int32
	ready := readiness{
		service:  "stack 0's fake Envoy",
		waitsFor: "answer",
		bound:    time.Hour,
		probe: func(context.Context) (bool, string) {
			asked.Add(1)
			return false, "not yet"
		},
	}
	done := make(chan error, 1)
	go func() { done <- awaitReady(ctx, ready) }()
	testwait.Eventually(t, "the service to be asked", func() bool { return asked.Load() >= 1 })
	stop()
	err := testwait.Receive(t, "the wait the launcher stopped", done)
	if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "the launcher stopped while it waited") {
		t.Fatalf("the stopped wait answered %v", err)
	}
}
