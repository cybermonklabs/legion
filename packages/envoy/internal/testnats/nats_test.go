//go:build unix

package testnats

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testwait"
)

// testnatsTestParallelism is how many of this package's tests, and of a test's parallel subtests,
// run at once when the command line names no -parallel.
//
// The tests wait on servers and clusters of their own, on child test binaries and on the waits
// they test, not on a core. On #5604's tree (main at b38d7da9, before #5898 rebuilt the package's
// waits), a serial run of the package alone on 4 CPUs used 3.6 s of CPU time over 148 s of wall
// time (build-cluster Job legion-ci-testnatspar-lllr2, 2026-11-25). The go test default would be
// GOMAXPROCS, 4 on CI's runner.
//
// On 4 CPUs the package took 39-53 s at -parallel 4, 28-33 s at 8, and 17-31 s at 12, 16, 24
// and 32 (build-cluster Job infra-6300-testnats-tvxvz, 2026-11-28, two or three runs each), against
// 132-135 s serially (Job infra-6300-testnats-nk8bm, 2026-11-28). At 12 and above, the longest
// test in each run had a cluster of its own and took 14.8-28.2 s, accounting for most of the
// package's time.
//
// Every top-level test of the untagged build calls t.Parallel unless it writes state every other
// test can read (the shared server and its cleanup, shared and sharedCleanup, or its start,
// startShared), takes internal/testwait's process-wide clock (testwait.SetUpDone) outside a child
// test binary, sets the environment, or has a wall-clock bound close to what it waits for. Each
// exception says why in a `// Not parallel:` comment on its first line.
//
// A child-only test calls t.Parallel. It takes testwait's clock only after the child's environment
// check, in the child binary its parent starts, where it is the only test that runs. The tests
// behind the natslive tag, which testnats_natslive_test (BUILD.bazel) runs on their own, do not
// call t.Parallel. A test that needs a server has an account of its own on the shared one (URL) or
// a server of its own.
//
// go test parses its flags inside m.Run, so a -parallel on the command line still wins.
const testnatsTestParallelism = 16

// TestMain sets the package's default -parallel and removes the NATS server the package's tests
// share (Main).
func TestMain(m *testing.M) {
	if err := flag.Set("test.parallel", strconv.Itoa(testnatsTestParallelism)); err != nil {
		panic("set this package's default -parallel: " + err.Error())
	}
	os.Exit(Main(m))
}

// This protects the rig's readiness boundary: a server can accept NATS's
// protocol handshake while JetStream is still starting, so a KV test that returns at the handshake
// races CreateKeyValue. The helper must retry the JetStream operation itself.
func TestWaitForJetStreamRetriesTheOperationUntilItIsReady(t *testing.T) {
	t.Parallel()
	attempts := 0
	waitForJetStream(t, func() error {
		attempts++
		if attempts < 3 {
			return errors.New("JetStream is starting")
		}
		return nil
	})
	if attempts != 3 {
		t.Fatalf("JetStream readiness attempts = %d, want 3", attempts)
	}
}

// shortDeadline is how far off TestTheWaitsOnAServersOwnFactEndHalfwayToAShortDeadline puts each
// wait's deadline: less than the shared wait's 30 s margin, so its give-up has passed when the wait
// begins, and less than a minute, so testDeadline is halfway to it.
const shortDeadline = 4 * time.Second

// The waits on a server's own fact keep main's end (testDeadline): with less than a minute of the
// test binary's deadline left they wait halfway to it, where the shared wait has given up 30 s
// before it (testwait.GiveUpAt) and asks once. The row gives each wait a deadline of its own,
// shortDeadline away. until returns a fact that holds 100 ms in. receive takes a value that a
// sender armed just before it sends 100 ms later, so the value comes while receive waits (unless
// the machine holds the goroutine 100 ms between the two), and a receive whose end had passed, as
// the shared give-up has, would find none and fail. The span a request of MaxWait or
// RequestTimeout waits (left) is half of what is left, where the shared give-up would leave a
// millisecond, and Context's deadline lies between halfway to the deadline and the deadline,
// where testwait.Context's has passed. A fact that never holds fails until at its end, halfway to
// the deadline and not before, naming what it waited for and testDeadline. A deadline that has
// already passed puts the wait's end at that deadline itself, never after it.
func TestTheWaitsOnAServersOwnFactEndHalfwayToAShortDeadline(t *testing.T) {
	// Not parallel: a tight wall-clock bound: its waits end halfway to a deadline shortDeadline away,
	// and its receive fails when the machine holds its goroutine 100 ms, as a test running beside it
	// can.
	began := time.Now()
	short := deadlineRecorder{fatalRecorder: &fatalRecorder{TB: t}, deadline: began.Add(shortDeadline)}
	if giveUp, _ := testwait.GiveUpAt(short); giveUp.After(began) {
		t.Fatalf("control: the shared wait gives up at %s, after the row began at %s: the row's deadline leaves it time, and the row proves nothing", giveUp, began)
	}
	// left reads the clock twice: to set its end halfway to the deadline (testDeadline), and to
	// measure what is left to that end. The row calls it in a testing/synctest bubble
	// (testwait.Bubble), on a deadline of the bubble's clock, which nothing between the two reads
	// moves, so the span is exactly half of shortDeadline whatever the machine does.
	testwait.Bubble(t, func(t testing.TB) {
		bubbled := deadlineRecorder{fatalRecorder: &fatalRecorder{TB: t}, deadline: time.Now().Add(shortDeadline)}
		if span := left(bubbled); span != shortDeadline/2 {
			t.Errorf("left gives a request %s with %s of its deadline left, want half of it, %s", span, shortDeadline, shortDeadline/2)
		}
	})
	halfway := began.Add(shortDeadline / 2)
	if deadline, ok := Context(short).Deadline(); !ok || deadline.Before(halfway) || !deadline.Before(short.deadline) {
		t.Errorf("Context with %s of its deadline left has deadline %s (reported %t), want one from halfway to it, %s, to it, %s",
			shortDeadline, deadline.Format(time.RFC3339Nano), ok, halfway.Format(time.RFC3339Nano), short.deadline.Format(time.RFC3339Nano))
	}
	const comes = 100 * time.Millisecond
	waited := make(chan struct{})
	go func() {
		defer close(waited)
		until(short, boundOf(short), "a fact that holds 100 ms in", func() (time.Duration, bool) {
			since := time.Since(began)
			return since, since >= comes
		})
		sent := make(chan struct{})
		time.AfterFunc(comes, func() { close(sent) })
		receive(short, boundOf(short), "a value sent 100 ms into the receive", sent)
	}()
	testwait.Receive(t, "the waits on a fact that comes 100 ms in and a value sent 100 ms into the receive to end", waited)
	if short.message != "" {
		t.Fatalf("a wait with %s of its deadline left failed on a fact that comes 100 ms in or a value sent 100 ms into its wait: %s", shortDeadline, short.message)
	}

	set := time.Now()
	never := deadlineRecorder{fatalRecorder: &fatalRecorder{TB: t}, deadline: set.Add(shortDeadline)}
	end := boundOf(never)
	if halfway := set.Add(shortDeadline / 2); end.end.Before(halfway) {
		t.Errorf("a wait with %s of its deadline left ends at %s, before halfway to it, %s", shortDeadline, end, halfway.Format(time.RFC3339Nano))
	}
	failed := make(chan struct{})
	go func() {
		defer close(failed)
		until(never, end, "a fact that never holds", func() (string, bool) { return "not yet", false })
	}()
	testwait.Receive(t, "the wait on a fact that never holds to fail", failed)
	if never.failedAt.Before(end.end) {
		t.Errorf("the wait on a fact that never holds failed at %s, before its end %s", never.failedAt.Format(time.RFC3339Nano), end)
	}
	for _, want := range []string{"gave up waiting for a fact that never holds at ", "short of the test binary's deadline (testDeadline); last read: not yet"} {
		if !strings.Contains(never.message, want) {
			t.Errorf("the wait on a fact that never holds failed with %q, want it to say %q", never.message, want)
		}
	}

	// A deadline that has already passed, as a stall before the wait begins leaves it: the wait's
	// end is that deadline itself, never after it, so a check that a failure names no moment past
	// the deadline the call was given holds whatever the stall was (testDeadline clamps what is
	// left at zero). The wait gives up at once either way; the clamp decides only the moment the
	// failure names, which TestAwaitReadyWaitsOnTheClustersStateUntilTheTestsDeadline reads.
	passed := time.Now().Add(-time.Second)
	stalled := deadlineRecorder{fatalRecorder: &fatalRecorder{TB: t}, deadline: passed}
	if stalledEnd := boundOf(stalled); !stalledEnd.bounded || !stalledEnd.end.Equal(passed) {
		t.Errorf("a wait whose deadline passed a second ago ends at %s (bounded %t), want the deadline itself, %s",
			stalledEnd, stalledEnd.bounded, passed.Format(time.RFC3339Nano))
	}
}

// noDeadline is t as testwait sees a test binary run under -timeout 0: with no deadline.
type noDeadline struct{ testing.TB }

func (noDeadline) Deadline() (time.Time, bool) { return time.Time{}, false }

// Under -timeout 0 the test binary has no deadline, so testwait.Context has none, and nats.go
// refuses a flush on a context with none. Context refuses nothing there: the flush on it is made.
func TestAFlushOnContextIsMadeWhenTheBinaryHasNoDeadline(t *testing.T) {
	t.Parallel()
	conn := Connect(t, URL(t))
	defer conn.Close()
	timeless := noDeadline{t}
	if err := conn.FlushWithContext(testwait.Context(timeless)); !errors.Is(err, natsgo.ErrNoDeadlineContext) {
		t.Fatalf("a flush on testwait's context under no deadline: %v, want nats.go's refusal %v, which Context is there to spare", err, natsgo.ErrNoDeadlineContext)
	}
	if err := conn.FlushWithContext(Context(timeless)); err != nil {
		t.Fatalf("a flush on Context under no deadline: %v, want it made", err)
	}
}

// A create right after a stream delete can meet nats-server still removing the account's streams
// directory, and is answered with the store failure; RecreateKeyValue tries it again. Every other
// answer is the test's own failure and must not be retried into a slower one or a pass.
func TestRetryStreamStoreFailureRetriesOnlyTheStoreFailure(t *testing.T) {
	t.Parallel()
	storeFailure := &natsgo.APIError{Code: 500, ErrorCode: streamCreateErrorCode, Description: streamStoreFailed}
	t.Run("store failure", func(t *testing.T) {
		attempts := 0
		err := retryStreamStoreFailure(t, func() error {
			attempts++
			if attempts < 3 {
				return storeFailure
			}
			return nil
		})
		if err != nil || attempts != 3 {
			t.Fatalf("err = %v after %d attempts, want nil after 3", err, attempts)
		}
	})
	t.Run("any other error", func(t *testing.T) {
		other := &natsgo.APIError{Code: 500, ErrorCode: streamCreateErrorCode, Description: "insufficient storage resources available"}
		attempts := 0
		err := retryStreamStoreFailure(t, func() error {
			attempts++
			return other
		})
		if err != other || attempts != 1 {
			t.Fatalf("err = %v after %d attempts, want %v after 1", err, attempts, other)
		}
	})
}

// The package's tests share one server, and each gets it as a fresh container was: a stream and its
// messages left by one test are not there when the next asks for the server, which hands it an
// account of its own.
func TestEachTestGetsTheSharedServerEmpty(t *testing.T) {
	t.Parallel()
	// The subtests run in order: the second asks for the server once the first has left a stream
	// and a message on it.
	t.Run("leaves a stream and a message", func(t *testing.T) {
		conn := Connect(t, URL(t))
		defer conn.Close()
		js, err := conn.JetStream(MaxWait(t))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := js.AddStream(&natsgo.StreamConfig{Name: "LEFT_BEHIND", Subjects: []string{"left.>"}}); err != nil {
			t.Fatalf("add stream: %v", err)
		}
		if _, err := js.Publish("left.one", []byte("x")); err != nil {
			t.Fatalf("publish: %v", err)
		}
	})
	t.Run("finds none of it", func(t *testing.T) {
		conn := Connect(t, URL(t))
		defer conn.Close()
		js, err := conn.JetStream(MaxWait(t))
		if err != nil {
			t.Fatal(err)
		}
		info, err := js.AccountInfo()
		if err != nil {
			t.Fatalf("account info: %v", err)
		}
		if info.Streams != 0 {
			t.Errorf("the second subtest's account holds %d streams, want none of the first's", info.Streams)
		}
	})
}

// A test that publishes a burst without waiting for acks leaves messages the server routes after
// the test ends. They land in that test's own account, so the next test, creating a stream on the
// same subjects, finds none of them. The burst is a subtest, and this test is the next test: every
// test has an account of its own (URL), the subtest's apart from this one's, and running this test
// runs the burst first.
func TestABurstLeftInFlightDoesNotReachTheNextTest(t *testing.T) {
	t.Parallel()
	const burst = 20000
	config := &natsgo.StreamConfig{Name: "BURST", Subjects: []string{"burst.>"}}
	var publisher uint64
	if !t.Run("publishes a burst and ends", func(t *testing.T) {
		conn := Connect(t, URL(t))
		defer conn.Close()
		js, err := conn.JetStream(MaxWait(t))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := js.AddStream(config); err != nil {
			t.Fatalf("add stream: %v", err)
		}
		cid, err := conn.GetClientID()
		if err != nil {
			t.Fatalf("read the burst connection's client id: %v", err)
		}
		publisher = cid
		payload := []byte(strings.Repeat("x", 64))
		for i := range burst {
			if err := conn.Publish(fmt.Sprintf("burst.%d", i%16), payload); err != nil {
				t.Fatalf("publish %d: %v", i, err)
			}
		}
	}) {
		return
	}
	if publisher == 0 {
		t.Fatal("the burst's subtest did not run, so no burst was left for this test to find none of; a -run pattern that names a subtest must name that one")
	}
	conn := Connect(t, URL(t))
	defer conn.Close()
	js, err := conn.JetStream(MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	// Every byte of the burst has been routed once the server has let its connection go: the
	// server routes what a client sends from that client's own read loop, and closes the
	// connection after the last of it.
	testwait.Eventually(t, fmt.Sprintf("the shared server to let the burst's connection (cid %d) go", publisher), func() bool {
		return openConnections(t, publisher) == 0
	})
	if _, err := js.AddStream(config); err != nil {
		t.Fatalf("add stream: %v", err)
	}
	// A message of this test's own, published once the burst was routed, is stored after
	// anything the burst left for this stream: one stream appends what reaches it in order.
	ack, err := js.Publish("burst.0", []byte("marker"))
	if err != nil {
		t.Fatalf("publish this test's own message: %v", err)
	}
	if ack.Sequence != 1 {
		t.Errorf("this test's own message is at sequence %d, so %d of the previous test's %d messages reached the recreated stream before it",
			ack.Sequence, ack.Sequence-1, burst)
	}
	info, err := js.StreamInfo(config.Name)
	if err != nil {
		t.Fatalf("stream info: %v", err)
	}
	if info.State.Msgs != 1 {
		t.Errorf("the recreated stream holds %d messages, want only this test's own: %d of the previous test's %d reached it",
			info.State.Msgs, info.State.Msgs-1, burst)
	}
}

// openConnections is how many connections the shared server still holds open under cid, read from
// the server object in this process.
func openConnections(t *testing.T, cid uint64) int {
	t.Helper()
	srv := shared.srv.natsServer()
	if srv == nil {
		t.Fatal("the package's shared NATS server is not running")
	}
	connections, err := srv.Connz(&natsserver.ConnzOptions{CID: cid, State: natsserver.ConnOpen})
	if err != nil {
		t.Fatalf("read the shared server's connections: %v", err)
	}
	return len(connections.Conns)
}

// fatalRecorder is t with Fatal recorded and the goroutine ended, as t.Fatal does, and with its
// test's deadline, which the shared wait and testDeadline read. failedAt is the moment Fatal or
// Fatalf was called, on the goroutine that failed, so a row compares the failure itself with a
// give-up and not the moment its own goroutine saw the failing one end.
type fatalRecorder struct {
	testing.TB
	message  string
	failedAt time.Time
}

func (f *fatalRecorder) Fatal(args ...any) {
	f.failedAt, f.message = time.Now(), fmt.Sprint(args...)
	runtime.Goexit()
}
func (f *fatalRecorder) Fatalf(format string, args ...any) {
	f.failedAt, f.message = time.Now(), fmt.Sprintf(format, args...)
	runtime.Goexit()
}

// recordsOwnFailure marks fatalRecorder as a selfRecorder: its Fatalf records the message, so
// gaveUp need not copy it to stderr.
func (f *fatalRecorder) recordsOwnFailure() {}

func (f *fatalRecorder) Deadline() (time.Time, bool) {
	if timed, ok := f.TB.(interface{ Deadline() (time.Time, bool) }); ok {
		return timed.Deadline()
	}
	return time.Time{}, false
}

// deadlineRecorder is fatalRecorder with a test binary deadline of its own, given when the handle is
// made, which testDeadline and the shared wait read in place of the test's.
type deadlineRecorder struct {
	*fatalRecorder
	deadline time.Time
}

func (d deadlineRecorder) Deadline() (time.Time, bool) { return d.deadline, true }

// A test gets one account however often it asks, so every connection it makes reaches the streams
// any other made; a subtest gets an account of its own, where none of its parent's streams is.
func TestATestGetsOneAccountAndEachSubtestItsOwn(t *testing.T) {
	t.Parallel()
	uri := URL(t)
	if again := URL(t); again != uri {
		t.Fatalf("a second URL for the same test is %q, want its first, %q", again, uri)
	}
	conn := Connect(t, uri)
	defer conn.Close()
	js, err := conn.JetStream(MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddStream(&natsgo.StreamConfig{Name: "PARENT", Subjects: []string{"parent.>"}}); err != nil {
		t.Fatalf("add stream: %v", err)
	}
	t.Run("subtest", func(t *testing.T) {
		subURI := URL(t)
		if subURI == uri {
			t.Fatalf("the subtest got its parent's account, %q", uri)
		}
		sub := Connect(t, subURI)
		defer sub.Close()
		subJS, err := sub.JetStream(MaxWait(t))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := subJS.StreamInfo("PARENT"); !errors.Is(err, natsgo.ErrStreamNotFound) {
			t.Fatalf("the subtest's account answers its parent's stream with %v, want not found", err)
		}
	})
}

// namedTB is a test under another name, so one test can ask a server for accounts as many tests.
type namedTB struct {
	testing.TB
	name string
}

func (n namedTB) Name() string { return n.name }

// Deadline is the deadline of the test n stands in for, when it has one, so a wait of this package
// on a server's own fact - the cleanup of an account handed out under n's name among them - ends
// before that deadline and fails by name (testDeadline) rather than waiting until go test's alarm.
func (n namedTB) Deadline() (time.Time, bool) {
	if timed, ok := n.TB.(interface{ Deadline() (time.Time, bool) }); ok {
		return timed.Deadline()
	}
	return time.Time{}, false
}

// A test under another name keeps its test's deadline, so the waits made under that name, the
// cleanup of each account handed out to it among them, end before that deadline (testDeadline).
func TestANamedTestKeepsItsTestsDeadline(t *testing.T) {
	t.Parallel()
	want, wantBounded := t.Deadline()
	var named testing.TB = namedTB{t, "named"}
	timed, ok := named.(interface{ Deadline() (time.Time, bool) })
	if !ok {
		t.Fatal("namedTB names no deadline, so a wait of the hand-outs it asks for waits until go test's alarm (testDeadline)")
	}
	if got, bounded := timed.Deadline(); bounded != wantBounded || !got.Equal(want) {
		t.Fatalf("namedTB's deadline is %v (bounded %t), want its test's, %v (bounded %t)", got, bounded, want, wantBounded)
	}
}

// ownAccountServer starts an account server of the test's own, which is shut down and removed when
// the test ends.
func ownAccountServer(t *testing.T) *accountServer {
	t.Helper()
	return startAccountServer(t)
}

// A hand-out leaves an account in use as it was: its connection stays connected, and its watcher
// delivers what is put after the hand-outs. Each hand-out names the next account.
func TestAHandOutLeavesAnAccountInUseAsItWas(t *testing.T) {
	t.Parallel()
	server := ownAccountServer(t)
	live := Connect(t, server.url(namedTB{t, "live"}))
	defer live.Close()
	js, err := live.JetStream(MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	kv, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: "live"})
	if err != nil {
		t.Fatalf("create bucket: %v", err)
	}
	watcher, err := kv.WatchAll()
	if err != nil {
		t.Fatalf("watch: %v", err)
	}
	defer func() { _ = watcher.Stop() }()
	if entry := receive(t, boundOf(t), "the empty bucket's scan to deliver its marker", watcher.Updates()); entry != nil {
		t.Fatalf("the empty bucket's scan delivered %v before its marker", entry)
	}

	server.url(namedTB{t, "second"})
	third := server.url(namedTB{t, "third"})
	if want := fmt.Sprintf("nats://t3:t3@%s", server.host); third != want {
		t.Fatalf("the third test's URL is %q, want %q", third, want)
	}
	if _, err := kv.Put("after-the-hand-outs", []byte("1")); err != nil {
		t.Fatalf("put after the hand-outs: %v", err)
	}
	if entry := receive(t, boundOf(t), "the watcher of an account in use to deliver the put made after the hand-outs", watcher.Updates()); entry == nil || entry.Key() != "after-the-hand-outs" {
		t.Fatalf("the watcher delivered %v after the hand-outs, want the put", entry)
	}
	if status := live.Status(); status != natsgo.CONNECTED {
		t.Fatalf("the connection of an account in use is %v after the hand-outs, want CONNECTED", status)
	}
}

// A hand-out lets a client that is part-way through its handshake finish it: the server has sent
// it its INFO and has not yet read its CONNECT when another test is handed an account, and the
// CONNECT it sends after that hand-out is admitted. Its server's auth timeout lasts until the test's
// give-up, so time spent listing the client and handing out the account cannot expire its handshake.
func TestAHandOutLetsAClientPartWayThroughItsHandshakeFinishIt(t *testing.T) {
	t.Parallel()
	end := boundOf(t)
	authTimeout := end.left()
	if !end.bounded {
		// Leave room below MaxInt64 for NATS's float-seconds-to-duration conversion.
		authTimeout -= time.Second
	}
	server := startAccountServerWithConfig(t, fmt.Sprintf("authorization { timeout: %q }\n", authTimeout.String()))
	user, err := url.Parse(server.url(namedTB{t, "first"}))
	if err != nil {
		t.Fatal(err)
	}
	var dialer net.Dialer
	if end.bounded {
		dialer.Deadline = end.end
	}
	conn, err := dialer.Dial("tcp", server.host)
	if err != nil {
		t.Fatalf("dial the server: %v", err)
	}
	defer func() {
		if err := conn.Close(); err != nil {
			t.Errorf("close the raw client: %v", err)
		}
	}()
	if end.bounded {
		if err := conn.SetDeadline(end.end); err != nil {
			t.Fatal(err)
		}
	}
	reader := bufio.NewReader(conn)
	if info, err := reader.ReadString('\n'); err != nil || !strings.HasPrefix(info, "INFO ") {
		t.Fatalf("the server's first line is %q (%v), want its INFO", info, err)
	}
	// nats-server sends a client its INFO before it lists the client among its own (createClientEx,
	// server/server.go:3390 and :3422 in v2.15.1), and a reload checks only the clients it lists.
	// It holds a client in the global account until its CONNECT, which Connz shows as no account,
	// and every other client here has sent one, so the one such client listed is this one. The read
	// lists every client rather than the global account's: Connz reads the id of each client of an
	// account under the account's lock alone, and nats-server adds a client it is creating to the
	// global account before it gives the client its id (Connz, monitor.go:293-300; createClientEx,
	// server/server.go:3313 and :3354), which the race detector reports.
	srv := server.srv.natsServer()
	until(t, end, "the server to list the client in its handshake", func() (string, bool) {
		connz, err := srv.Connz(&natsserver.ConnzOptions{Username: true})
		if err != nil {
			return err.Error(), false
		}
		held := 0
		for _, client := range connz.Conns {
			if client.Account == "" {
				held++
			}
		}
		return fmt.Sprintf("%d of %d clients in no account", held, connz.NumConns), held == 1
	})
	server.url(namedTB{t, "second"})
	password, _ := user.User.Password()
	connect, err := json.Marshal(map[string]any{"user": user.User.Username(), "pass": password, "verbose": false, "pedantic": false})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write([]byte("CONNECT " + string(connect) + "\r\nPING\r\n")); err != nil {
		t.Fatalf("send the CONNECT after the hand-out: %v", err)
	}
	if reply, err := reader.ReadString('\n'); err != nil || reply != "PONG\r\n" {
		t.Fatalf("the server answered the CONNECT sent after the hand-out with %q (%v), want PONG", reply, err)
	}
}

// accountsConfig declares accounts T1 to Tn, each with JetStream and one user, tn, whose password
// is its name.
func accountsConfig(n int) string {
	var config strings.Builder
	config.WriteString("accounts {\n")
	for account := 1; account <= n; account++ {
		fmt.Fprintf(&config, "  T%d: { jetstream: enabled, users: [ { user: t%d, password: t%d } ] }\n", account, account, account)
	}
	config.WriteString("}\n")
	return config.String()
}

// accountsServer starts a server of the test's own whose configuration declares accounts accounts
// (accountsConfig), and returns it with the URL of each account's user, T1's first.
func accountsServer(t *testing.T, accounts int) (*Server, []string) {
	t.Helper()
	server, uri := StartConfig(t, accountsConfig(accounts), []string{"-js"}, false)
	host := strings.TrimPrefix(uri, "nats://")
	users := make([]string, accounts)
	for n := range users {
		user := fmt.Sprintf("t%d", n+1)
		users[n] = fmt.Sprintf("nats://%s:%s@%s", user, user, host)
	}
	return server, users
}

// reloadMoreAccounts reloads server reloads times, each with a configuration that declares one
// account more than the one before (accountsConfig), from accounts, and calls before right before
// each reload.
func reloadMoreAccounts(t *testing.T, server *Server, accounts, reloads int, before func()) {
	t.Helper()
	for n := accounts + 1; n <= accounts+reloads; n++ {
		before()
		if err := server.Reload(t, accountsConfig(n)); err != nil {
			t.Fatalf("NATS refused %d accounts: %v", n, err)
		}
	}
}

// reloadReaders is how many goroutines TestAReloadUnderAnotherAccountsDirectGetsIsNoDataRace reads
// the holder's bucket on.
const reloadReaders = 4

// A reload that declares more accounts while an account on the server reads a bucket by direct get
// is no data race under the race detector: nats-server reads the options a reload replaces without
// the lock as it serves a direct get (Server.Reload). The holder reads its bucket on reloadReaders
// goroutines throughout three reloads, as nats.go's KeyValue Get does on a bucket that allows
// direct gets.
func TestAReloadUnderAnotherAccountsDirectGetsIsNoDataRace(t *testing.T) {
	t.Parallel()
	server, users := accountsServer(t, 1)
	holder := Connect(t, users[0])
	defer holder.Close()
	js, err := holder.JetStream(MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	kv, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: "read"})
	if err != nil {
		t.Fatalf("create bucket: %v", err)
	}
	status, err := kv.Status()
	if err != nil {
		t.Fatalf("read the bucket's status: %v", err)
	}
	if bucket, ok := status.(*natsgo.KeyValueBucketStatus); !ok || !bucket.StreamInfo().Config.AllowDirect {
		t.Fatalf("the bucket's status %T allows no direct get, so its reads say nothing about one", status)
	}
	if _, err := kv.Put("key", []byte("value")); err != nil {
		t.Fatalf("put: %v", err)
	}
	stop := make(chan struct{})
	stopReaders := sync.OnceFunc(func() { close(stop) })
	var reads atomic.Int64
	var readers sync.WaitGroup
	// An early failure still stops the readers and joins them before the test returns: each one
	// reports through t, which it must not do once the test has returned.
	defer func() {
		stopReaders()
		readers.Wait()
	}()
	for r := range reloadReaders {
		readers.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				if _, err := kv.Get("key"); err != nil {
					t.Errorf("reader %d: direct get: %v", r, err)
					return
				}
				reads.Add(1)
			}
		})
	}
	until(t, boundOf(t), "the holder's first direct get to be answered", func() (int64, bool) {
		n := reads.Load()
		return n, n > 0
	})
	before := reads.Load()
	reloadMoreAccounts(t, server, len(users), 3, func() {})
	stopReaders()
	readers.Wait()
	t.Logf("%d direct gets answered across 3 reloads", reads.Load()-before)
}

// reloadCreateHolders is how many accounts
// TestAReloadUnderAnotherAccountsStreamCreatesIsNoDataRace creates streams in, each on a connection
// of its own, and reloadCreates how many stream creates each sends at once before each reload.
const (
	reloadCreateHolders = 4
	reloadCreates       = 50
)

// A reload that declares more accounts while accounts on the server create streams is no data race
// under the race detector. nats-server reads the options a reload replaces without the lock as it
// creates a stream (Server.Reload), on a goroutine of the JetStream API's pool, which the relay's
// barrier does not wait for. Before each of three reloads, each of reloadCreateHolders accounts
// sends reloadCreates stream creates at once, so the pool is still creating streams in several
// accounts when the reload comes: each create holds its account's lock across the read, so creates
// in one account read one at a time. Under -race a Reload that did not wait for the pool
// (awaitServed) drew the race report of setOpts against addStreamWithAssignmentAndMode on most runs,
// not all: the read is a short span of each create. Without -race the test checks that every create
// is answered across the reloads.
func TestAReloadUnderAnotherAccountsStreamCreatesIsNoDataRace(t *testing.T) {
	t.Parallel()
	server, users := accountsServer(t, reloadCreateHolders)
	var answered atomic.Int64
	var refused atomic.Pointer[string]
	answer := func(msg *natsgo.Msg) {
		var answer struct {
			Error *natsgo.APIError `json:"error"`
		}
		if err := json.Unmarshal(msg.Data, &answer); err != nil {
			text := fmt.Sprintf("%s: %v", msg.Data, err)
			refused.CompareAndSwap(nil, &text)
		} else if answer.Error != nil {
			text := answer.Error.Error()
			refused.CompareAndSwap(nil, &text)
		}
		answered.Add(1)
	}
	inbox := natsgo.NewInbox()
	holders := make([]*natsgo.Conn, reloadCreateHolders)
	for h := range holders {
		conn := Connect(t, users[h])
		t.Cleanup(conn.Close)
		if _, err := conn.Subscribe(inbox+".*", answer); err != nil {
			t.Fatalf("subscribe to holder %d's answers: %v", h, err)
		}
		holders[h] = conn
	}
	sent := 0
	reloadMoreAccounts(t, server, len(users), 3, func() {
		for range reloadCreates {
			for h, conn := range holders {
				sent++
				name := fmt.Sprintf("C%d", sent)
				config, err := json.Marshal(natsgo.StreamConfig{Name: name, Subjects: []string{"create." + name}, Storage: natsgo.MemoryStorage})
				if err != nil {
					t.Fatal(err)
				}
				if err := conn.PublishRequest("$JS.API.STREAM.CREATE."+name, fmt.Sprintf("%s.%d", inbox, sent), config); err != nil {
					t.Fatalf("holder %d: send stream create %s: %v", h, name, err)
				}
			}
		}
		// A flush returns once the server has read every create its connection carried, so each
		// is queued for the JetStream API's pool before the reload holds the connection.
		for h, conn := range holders {
			if err := conn.FlushWithContext(Context(t)); err != nil {
				t.Fatalf("holder %d: flush the stream creates: %v", h, err)
			}
		}
	})
	until(t, boundOf(t), fmt.Sprintf("an answer to each of the %d stream creates", sent), func() (int64, bool) {
		n := answered.Load()
		return n, n == int64(sent)
	})
	if text := refused.Load(); text != nil {
		t.Fatalf("a stream create was refused: %s", *text)
	}
	t.Logf("%d stream creates answered across 3 reloads", sent)
}

// StartNkeyAuthorized's readiness wait refuses a server that admits a client with no credential:
// such a server enforces no nkey users, and every refusal a test expects of it would pass for the
// wrong reason. A server started with no configuration, which asks for no credential, stands in
// for one.
func TestTheNkeyReadinessWaitRefusesAServerThatAdmitsAnyone(t *testing.T) {
	t.Parallel()
	_, uri := Start(t)
	wait := &fatalRecorder{TB: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		awaitAuth(wait, uri, false)
	}()
	receive(t, boundOf(t), "the readiness wait on a server that admits anyone to end", done)
	if want := "admitted a client with no credential"; !strings.Contains(wait.message, want) {
		t.Errorf("the readiness wait ended with %q, want it to say %q", wait.message, want)
	}
}

// A restart keeps its server's URL even when something else takes the URL's port while the server is
// stopped, as another test's server or a free-port pick can on a busy host.
func TestARestartKeepsItsURLWhenThePortIsContendedWhileStopped(t *testing.T) {
	t.Parallel()
	server, uri := Start(t)
	server.Stop(t)
	u, err := url.Parse(uri)
	if err != nil {
		t.Fatalf("parse %s: %v", uri, err)
	}
	if taken, err := net.Listen("tcp", u.Host); err == nil {
		t.Cleanup(func() { _ = taken.Close() })
	}
	server.Start(t)
	Connect(t, uri).Close()
}

// Server.Log is everything the server has said, which a test reads to see the server's own account
// of what it did: a server stopped and started again says it is ready twice, once for each server
// that ran behind the one URL.
func TestTheLogHoldsWhatTheServerSaidAcrossARestart(t *testing.T) {
	t.Parallel()
	server, _ := Start(t)
	server.Stop(t)
	server.Start(t)
	if ready := strings.Count(server.Log(), "Server is ready"); ready != 2 {
		t.Errorf("the server said it was ready %d times across a stop and a start, want twice:\n%s", ready, server.Log())
	}
}

// Terminate ends the server for good and gives up the port its URL named, so nothing answers there
// any more; the cleanup that runs at the test's end finds the work done and does it no second time.
func TestTerminateEndsTheServerAndGivesUpItsPort(t *testing.T) {
	t.Parallel()
	server, uri := Start(t)
	Connect(t, uri).Close()
	server.Terminate(t)
	u, err := url.Parse(uri)
	if err != nil {
		t.Fatalf("parse %s: %v", uri, err)
	}
	if conn, err := net.Dial("tcp", u.Host); err == nil {
		// The answered dial already fails this row, regardless of its close.
		_ = conn.Close()
		t.Fatalf("%s still answers after the server was terminated", u.Host)
	}
}

// MonitorURL is where the server's /varz and /connz are, which a test reads to see what the server
// makes of its own state.
func TestTheMonitorURLAnswersVarz(t *testing.T) {
	t.Parallel()
	server, _ := Start(t)
	response, err := http.Get(server.MonitorURL() + "/varz")
	if err != nil {
		t.Fatalf("GET %s/varz: %v", server.MonitorURL(), err)
	}
	defer func() {
		if err := response.Body.Close(); err != nil {
			t.Errorf("close the /varz response: %v", err)
		}
	}()
	if response.StatusCode != http.StatusOK {
		t.Errorf("GET %s/varz: %s, want 200 OK", server.MonitorURL(), response.Status)
	}
}

// A second Grant on one server judges the outcome of its own reload, not the first Grant's: a
// second grant the server refuses fails the test with the server's reason for that grant, which
// comes back from that Grant's own reload.
func TestASecondGrantWaitsForItsOwnReload(t *testing.T) {
	t.Parallel()
	_, public := User(t)
	grant := StartNkeyGranted(t, public, "first.>")
	grant.Grant(t, "second.>")

	refused := &fatalRecorder{TB: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		grant.Grant(refused, "not..a.subject")
	}()
	receive(t, boundOf(t), "the second Grant to return or refuse", done)
	if !strings.Contains(refused.message, "NATS refused the new grant") ||
		!strings.Contains(refused.message, `subject "not..a.subject" is not a valid subject`) {
		t.Fatalf("a second Grant the server refused ended with %q, want the server's refusal", refused.message)
	}
}

// Server.Reload answers with the server's own reason for a configuration the server will not take,
// and the server goes on serving the configuration it had: its user is still admitted and a client
// with no credential still refused.
func TestARefusedReloadAnswersWithTheServersReasonAndKeepsTheOldConfiguration(t *testing.T) {
	t.Parallel()
	seed, public := User(t)
	server, uri := StartConfig(t, publishGrantConfig(public, []string{"first.>"}), []string{"-js"}, false)

	err := server.Reload(t, publishGrantConfig(public, []string{"not..a.subject"}))
	if err == nil {
		t.Fatal("the server took a configuration granting an invalid subject")
	}
	if want := `subject "not..a.subject" is not a valid subject`; !strings.Contains(err.Error(), want) {
		t.Fatalf("the refusal is %v, want it to say %s", err, want)
	}

	conn, err := AwaitConnectSeed(t, uri, seed)
	if err != nil {
		t.Fatalf("the user of the configuration the server kept was refused: %v", err)
	}
	defer conn.Close()
	if err := conn.Publish("first.one", nil); err != nil {
		t.Fatalf("publish to the subject the kept grant allows: %v", err)
	}
	if _, err := AwaitConnectSeed(t, uri, ""); !errors.Is(err, natsgo.ErrAuthorization) {
		t.Fatalf("a client with no credential after the refused reload: %v, want %v", err, natsgo.ErrAuthorization)
	}
}

// reloadRequesters is how many requesters TestAReloadUnderJetStreamRequestsAnswersEveryOne runs on
// each of reloadConnections connections, each keeping one JetStream request in flight, and
// reloadCount how many reloads it makes under them.
const (
	reloadConnections = 4
	reloadRequesters  = 8
	reloadCount       = 200
)

// reloadRequestStep bounds how long each request of TestAReloadUnderJetStreamRequestsAnswersEveryOne
// waits for its answer: a minute, the step main gave it, twice main's connectTimeout of 30 s, which
// there capped each of the two waits through which one Reload holds a connection's bytes
// (relay.hold's wait for every connection to stop at a message boundary, and relay.barrier's wait
// for the server's answers to the relay's PINGs). Here those waits end at testDeadline as the
// Reload begins (relay.await), with no cap of their own, so the step is a hang guard, not a proof
// that an answer was lost: the hold also lasts while the server reloads, and a request can wait
// through more than one reload in a row. Requests the holds only delay are answered far sooner: in
// INFRA-3904's build Jobs, 32,520 runs of a copy of this row with a 15 s wait per request, plain,
// under -race and beside up to 16 busy loops, ran out of that wait only in the one run whose
// answers nats-server had dropped (below).
const reloadRequestStep = time.Minute

// A reload under clients' JetStream requests answers every request and keeps every connection, and
// under the race detector it is no data race. nats-server writes each service import's account on
// an authorization reload and reads it without the lock while it sets up the response to a request
// through that import (Server.Reload), so Reload holds the clients' messages until the server has
// processed the ones it has, and lets them through once it has reloaded. Before Reload held them,
// this test's reloads drew that race report in each of twenty runs under -race, and so did a Reload
// that held the clients without waiting for the server to finish what it had; each reload here
// changes the user's grant, so each one runs the server's authorization reload, and the server's
// log says so.
//
// Each request waits reloadRequestStep for its answer, cut to what is left of the row's end,
// testDeadline read once before the connects (boundOf, left). A request that draws none in its
// step fails the test by name at once, and its requester sends another, so the reloads still run
// under requests; one whose step that end cut fails the test naming the end. No request and no
// reload starts past it, and each Reload's hold and barrier wait until testDeadline as that Reload
// begins, which is no earlier. So a lost answer costs this test about one step, where a request
// with no step of its own waits to that end and holds every later test of the package until then,
// as one that waited to the binary's deadline did before main gave each request a step
// (dispatch://INFRA-3904: CI run 45724862942 lost two answers, this test ran 1,111 s, and the
// package's last tests failed for want of time).
//
// The requesters start 32 first requests from four connections at once. nats-server before 2.15.4
// could drop the answer to one of them: it made the exporting account's prefix for the replies of
// its service imports on the first request through one, released the account's lock, and only
// then subscribed to the prefix (newServiceReply, server/accounts.go 2504-2522 in 2.15.1), so a
// request handled in between had its answer published before the subscription existed. v2.15.4,
// the server this module links, makes every first request wait until that subscription exists
// (server/accounts.go:2702-2711, nats-io/nats-server#8929), so the requesters start at once.
func TestAReloadUnderJetStreamRequestsAnswersEveryOne(t *testing.T) {
	t.Parallel()
	seed, public := User(t)
	grant := func(n int) string {
		return publishGrantConfig(public, []string{"$JS.API.>", "_INBOX.>", fmt.Sprintf("reload%d.>", n)})
	}
	server, uri := StartConfig(t, grant(0), []string{"-js"}, false)
	end := boundOf(t)
	conns := make([]*natsgo.Conn, reloadConnections)
	for c := range conns {
		conn, err := AwaitConnectSeed(t, uri, seed)
		if err != nil {
			t.Fatalf("connect as the user: %v", err)
		}
		t.Cleanup(conn.Close)
		conns[c] = conn
	}
	pastEnd := func() bool { return end.bounded && !time.Now().Before(end.end) }
	stop := make(chan struct{})
	var answered atomic.Int64
	var requesters sync.WaitGroup
	stopRequesters := sync.OnceFunc(func() { close(stop) })
	stopped := func() bool {
		select {
		case <-stop:
			return true
		default:
			return false
		}
	}
	// An early failure (a Reload's t.Fatalf among them) still stops the requesters and joins them
	// before the test returns, closing the connections first so a request need not spend its step;
	// each requester reports through t, which it must not do once the test has returned.
	defer func() {
		stopRequesters()
		for _, conn := range conns {
			conn.Close()
		}
		requesters.Wait()
	}()
	for c, conn := range conns {
		for r := range reloadRequesters {
			requesters.Go(func() {
				for !stopped() {
					if pastEnd() {
						t.Errorf("connection %d, requester %d: the reloads did not end by %s, short of the test binary's deadline (testDeadline)", c, r, end)
						return
					}
					step := min(reloadRequestStep, end.left())
					_, err := conn.Request("$JS.API.INFO", nil, step)
					switch {
					case err == nil:
						answered.Add(1)
					case errors.Is(err, natsgo.ErrTimeout) && step < reloadRequestStep:
						t.Errorf("connection %d, requester %d: a request across the reloads was not answered by %s, short of the test binary's deadline (testDeadline)", c, r, end)
						return
					case errors.Is(err, natsgo.ErrTimeout):
						t.Errorf("connection %d, requester %d: a request across the reloads drew no answer within %s", c, r, step)
					case errors.Is(err, natsgo.ErrConnectionClosed) && stopped():
						return
					default:
						t.Errorf("connection %d, requester %d: a request across the reloads failed: %v", c, r, err)
						return
					}
				}
			})
		}
	}
	for n := 1; n <= reloadCount; n++ {
		if pastEnd() {
			t.Fatalf("completed only %d of %d reloads by %s, short of the test binary's deadline (testDeadline)", n-1, reloadCount, end)
		}
		if err := server.Reload(t, grant(n)); err != nil {
			t.Fatalf("reload %d: %v", n, err)
		}
	}
	stopRequesters()
	requesters.Wait()
	if answered.Load() == 0 {
		t.Fatal("no request was answered; this test says nothing about a reload under requests")
	}
	if reloads := strings.Count(server.Log(), "Reloaded: authorization nkey users"); reloads != reloadCount {
		t.Fatalf("the server reloaded its nkey users %d times, want %d: a reload that changed no grant tests nothing", reloads, reloadCount)
	}
	t.Logf("%d requests answered across %d reloads", answered.Load(), reloadCount)
}

// A Reload holds its server's clients still only while it can reload: when another goroutine holds
// flagsMu once the clients are still, as another server's start or reload does, the Reload lets
// them go while it waits for the lock, and holds them still again once the lock is free
// (reloadHeld). The test takes flagsMu while the Reload's hold waits for a client part-way through
// a PUB (relay.hold), so the test has the lock before the Reload can ask for it, and then ends the
// PUB. A request sent once the Reload's barrier has gone out is answered while the test still holds
// the lock, and the Reload reloads once the test lets it go. A Reload that waited for the lock with
// its clients held would hold that request until the test's waits end, and the test would fail
// naming it.
func TestAReloadLetsItsClientsSendWhileAnotherReloadHoldsTheFlagsLock(t *testing.T) {
	// Not parallel: it holds flagsMu, which every server start and reload in the process waits for.
	server, uri := Start(t)
	conn := Connect(t, uri)
	defer conn.Close()
	sub, err := conn.Subscribe("echo", func(msg *natsgo.Msg) { _ = msg.Respond([]byte("answer")) })
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	defer func() { _ = sub.Unsubscribe() }()
	if err := conn.FlushWithContext(Context(t)); err != nil {
		t.Fatalf("flush the subscription: %v", err)
	}
	partway, err := net.Dial("tcp", strings.TrimPrefix(uri, "nats://"))
	if err != nil {
		t.Fatalf("dial the server's relay: %v", err)
	}
	defer func() { _ = partway.Close() }()
	if _, err := partway.Write([]byte("CONNECT {\"verbose\":false}\r\nPUB partway 2\r\na")); err != nil {
		t.Fatalf("send a CONNECT and the start of a PUB: %v", err)
	}
	relay := server.relay
	relayed := func(read func() bool) bool {
		relay.mu.Lock()
		defer relay.mu.Unlock()
		return read()
	}
	testwait.Until(t, "the relay to have written the start of the PUB to the server", func() (bool, bool) {
		midway := relayed(func() bool {
			for j := range relay.joins {
				if j.sent.connected && j.sent.payload > 0 {
					return true
				}
			}
			return false
		})
		return midway, midway
	})

	ctx := Context(t)
	answered := make(chan error, 1)
	go func() {
		await := func(what string, done func() bool) error {
			for !relayed(done) {
				if err := ctx.Err(); err != nil {
					return fmt.Errorf("%s: %w", what, err)
				}
				time.Sleep(time.Millisecond)
			}
			return nil
		}
		if err := await("the Reload to hold its clients", func() bool { return relay.holds > 0 }); err != nil {
			answered <- err
			return
		}
		flagsMu.Lock()
		defer flagsMu.Unlock()
		if _, err := partway.Write([]byte("b\r\n")); err != nil {
			answered <- fmt.Errorf("end the PUB: %w", err)
			return
		}
		if err := await("the Reload's barrier", func() bool {
			for j := range relay.joins {
				if j.injected > 0 {
					return true
				}
			}
			return false
		}); err != nil {
			answered <- err
			return
		}
		_, err := conn.RequestWithContext(ctx, "echo", nil)
		answered <- err
	}()
	if err := server.Reload(t, hostOnlyConfig); err != nil {
		t.Fatalf("reload: %v", err)
	}
	if err := <-answered; err != nil {
		t.Fatalf("a request sent while the Reload waited for the flags lock another goroutine held: %v, want its answer before the lock was let go", err)
	}
	if reloads := strings.Count(server.Log(), "Reloaded server configuration"); reloads != 1 {
		t.Fatalf("the server reloaded %d times, want once", reloads)
	}
}

func TestAReloadThatFailsAfterTakingTheFlagsLockLetsItGo(t *testing.T) {
	// Not parallel: it holds flagsMu, which every server start and reload in the process waits for.
	server, uri := Start(t)
	conn := Connect(t, uri)
	defer conn.Close()
	flagsMu.Lock()
	unlock := sync.OnceFunc(flagsMu.Unlock)
	t.Cleanup(unlock)
	failed := &fatalRecorder{TB: t}
	returned := false
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = server.reloadHeld(failed, server.natsServer(), nil, boundOf(t))
		returned = true
	}()
	relay := server.relay
	testwait.Until(t, "the Reload to release its first hold while the flags lock is taken", func() (bool, bool) {
		relay.mu.Lock()
		defer relay.mu.Unlock()
		for join := range relay.joins {
			if join.injected > 0 {
				return relay.holds == 0, relay.holds == 0
			}
		}
		return false, false
	})
	// Frozen while the Reload waits for flagsMu, the relay fails the Reload's next hold once it has
	// the lock, before it reads the nil options.
	thaw := server.Freeze(t)
	defer thaw()
	unlock()
	testwait.Receive(t, "the Reload's next hold to fail on the frozen relay", done)
	if !flagsMu.TryLock() {
		flagsMu.Unlock()
		t.Fatal("the failed Reload kept the flags lock")
	}
	flagsMu.Unlock()
	if returned || !strings.Contains(failed.message, "the relay is frozen or holds the server's replies") {
		t.Fatalf("the Reload returned (%t) with failure %q, want its next hold to fail on the frozen relay", returned, failed.message)
	}
}

// A Reload whose barrier gives up leaves no hold in force. The hold succeeds, and the barrier
// (relay.barrier), like awaitServed after it, fails t when its end comes, which ends the goroutine
// inside reloadHeld before its own release of the hold; a hold left in force would stop every
// client of the server at the end of its next operation until the relay closed, the connects of
// the failed test's own cleanups among them. The row runs reloadHeld on a goroutine of its own, on
// a client port's relay with no server behind it whose one connection has sent its CONNECT and
// ends at the end of an operation, so the hold succeeds at once, and whose server answers no PING
// (unansweredConn), under a recorder whose Fatalf ends that goroutine (fatalRecorder) and an end
// that has already come (the zero moment). It requires reloadHeld to have failed at the barrier's
// end without returning, and then the relay to hold nothing: no hold in force, and the
// connection's next write let through enter at once.
//
// The negative control is a reloadHeld that releases the hold only on the paths that reach its
// own release: the relay is left with one hold in force, and the row fails naming it.
func TestAReloadWhoseBarrierGivesUpLeavesNoHoldInForce(t *testing.T) {
	t.Parallel()
	r, j := relayWithConn(unansweredConn{}, "CONNECT {\"verbose\":false}\r\n")
	server := &Server{relay: r}

	failed := &fatalRecorder{TB: t}
	returned := false
	done := make(chan struct{})
	go func() {
		defer close(done)
		// The barrier gives up before awaitServed and the reload, the only readers of srv and opts.
		_ = server.reloadHeld(failed, nil, nil, waitEnd{bounded: true})
		returned = true
	}()
	receive(t, boundOf(t), "the Reload whose barrier's end has already come to end", done)
	if want := "gave up waiting for the server's answer to the relay's PING on every connection"; returned || !strings.Contains(failed.message, want) {
		t.Fatalf("control: the Reload returned (%t) and failed its test with %q, want no return and a failure saying %q", returned, failed.message, want)
	}

	r.mu.Lock()
	holds := r.holds
	r.mu.Unlock()
	if holds != 0 {
		// A hold in force would keep the write below, at the end of an operation, waiting until the
		// shared wait gives up.
		t.Fatalf("the relay has %d hold(s) in force once a Reload whose barrier gave up failed its test, want none", holds)
	}
	publish := []byte("PUB notes.after 2\r\nab\r\n")
	var passed int
	testwait.Returns(t, "enter to let the connection's next write through", func() { passed = r.enter(j, publish) })
	r.leave(j, publish[:passed])
	if passed != len(publish) {
		t.Errorf("enter let %d of the %d bytes of the connection's next PUB through, want all of them", passed, len(publish))
	}
}

// unansweredConn is a relay's connection to a server that answers nothing: it takes each write and
// sends it nowhere, so the relay's own PING on it (relay.barrier) draws no PONG, and it names a TCP
// address, which the relay's waits read of a connection (joined.port).
type unansweredConn struct{ addressedConn }

func (unansweredConn) Write(b []byte) (int, error) { return len(b), nil }

// nats-server takes in a message whose Nats-Trace-Only header asks for a trace alone and whose
// Nats-Trace-Dest is not a subject, and drops it without processing or counting it (msgtrace.go
// 470-475 and parser.go 512-538 in 2.15.1: no in_msgs for it in /connz). A Reload after one still
// reloads: the hold waits for the server's answer to the relay's PING, which the server sends once
// it has read everything before it, and not for a count of messages the server never reaches.
func TestAReloadAfterATraceOnlyMessageTheServerDropsStillReloads(t *testing.T) {
	t.Parallel()
	seed, public := User(t)
	grant := func(subjects ...string) string { return publishGrantConfig(public, subjects) }
	server, uri := StartConfig(t, grant("traced.>"), []string{"-js"}, false)
	conn, err := AwaitConnectSeed(t, uri, seed)
	if err != nil {
		t.Fatalf("connect as the user: %v", err)
	}
	t.Cleanup(conn.Close)
	message := natsgo.NewMsg("traced.one")
	message.Header.Set("Nats-Trace-Dest", "not..a.subject")
	message.Header.Set("Nats-Trace-Only", "true")
	if err := conn.PublishMsg(message); err != nil {
		t.Fatalf("publish the trace-only message: %v", err)
	}
	if err := conn.FlushWithContext(Context(t)); err != nil {
		t.Fatalf("flush the trace-only message: %v", err)
	}
	if !strings.Contains(server.Log(), `Destination "not..a.subject" is not valid`) {
		t.Fatalf("the server did not drop the trace-only message, so this test says nothing about one:\n%s", server.Log())
	}
	if err := server.Reload(t, grant("traced.>", "more.>")); err != nil {
		t.Fatalf("reload after the trace-only message: %v", err)
	}
	if reloads := strings.Count(server.Log(), "Reloaded: authorization nkey users"); reloads != 1 {
		t.Fatalf("the server reloaded its nkey users %d times, want 1", reloads)
	}
	if _, err := conn.RequestWithContext(Context(t), "more.echo", nil); !errors.Is(err, natsgo.ErrNoResponders) {
		t.Fatalf("a request on the subject the reload granted: %v, want %v from the server that took the grant", err, natsgo.ErrNoResponders)
	}
}

// A Restart serves its new configuration under the same URL: the user the first configuration lets
// subscribe to a subject is refused it once the server restarts on one that does not, and has it
// again once the server restarts on the first.
func TestARestartServesItsNewConfiguration(t *testing.T) {
	t.Parallel()
	seed, public := User(t)
	granted := SubscribeGrantConfig(public, "granted.>")
	server, uri := StartConfig(t, granted, []string{"-js"}, false)
	subscribe := func() error {
		t.Helper()
		conn, err := AwaitConnectSeed(t, uri, seed)
		if err != nil {
			t.Fatalf("connect as the user: %v", err)
		}
		defer conn.Close()
		if _, err := conn.SubscribeSync("granted.subject"); err != nil {
			t.Fatalf("subscribe: %v", err)
		}
		if err := conn.FlushWithContext(Context(t)); err != nil {
			t.Fatalf("flush the subscription: %v", err)
		}
		return conn.LastError()
	}
	if err := subscribe(); err != nil {
		t.Fatalf("the first configuration refused the subscription it grants: %v", err)
	}

	server.Restart(t, SubscribeGrantConfig(public, "other.>"))
	if err := subscribe(); !errors.Is(err, natsgo.ErrPermissionViolation) {
		t.Fatalf("after a restart on a configuration that does not grant it, the subscription got %v, want the server's permissions violation", err)
	}

	server.Restart(t, granted)
	if err := subscribe(); err != nil {
		t.Fatalf("after a restart back on the configuration that grants it, the subscription got %v", err)
	}
}

// StartConfig gives the server the arguments it was given and no others, as nats-server's own
// command line does: -DV puts the protocol trace in its log, and without -js among them the server
// has no JetStream, whatever a server started by another helper has.
func TestStartConfigRunsTheArgumentsItWasGivenAndNoOther(t *testing.T) {
	t.Parallel()
	seed, public := User(t)
	config := fmt.Sprintf("authorization {\n  users: [ { nkey: %q } ]\n}\n", public)
	server, uri := StartConfig(t, config, []string{"-DV"}, false)
	conn, err := AwaitConnectSeed(t, uri, seed)
	if err != nil {
		t.Fatalf("connect with the seed: %v", err)
	}
	defer conn.Close()
	js, err := conn.JetStream(MaxWait(t))
	if err != nil {
		t.Fatalf("JetStream context: %v", err)
	}
	if _, err := js.AccountInfo(); !errors.Is(err, natsgo.ErrJetStreamNotEnabled) {
		t.Fatalf("JetStream account info on a server given no -js: %v, want %v", err, natsgo.ErrJetStreamNotEnabled)
	}
	if !strings.Contains(server.Log(), "[TRC]") {
		t.Errorf("the log of a server given -DV holds no protocol trace:\n%s", server.Log())
	}
}

// frozenRequest is how long a request to a frozen server waits before it counts as unanswered:
// nats.go's own request timer is the span that proves the freeze held the bytes, since an answer
// the server never sent leaves no state to read and nothing the test does later orders against
// it. A request the server answers waits on Context, until the end of a wait on a server's own fact
// (testDeadline), so no bound of the test's own decides a slow round trip.
const frozenRequest = time.Second

// A frozen server stops the bytes in either direction without dropping anything: the request times
// out while its connection is still CONNECTED, as a server that has stopped answering leaves it,
// and the traffic resumes when the test thaws it.
func TestAFrozenServerTimesOutARequestWithoutDroppingTheConnection(t *testing.T) {
	t.Parallel()
	server, uri := Start(t)
	conn := Connect(t, uri)
	defer conn.Close()
	sub, err := conn.Subscribe("echo", func(msg *natsgo.Msg) { _ = msg.Respond([]byte("answer")) })
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	defer func() { _ = sub.Unsubscribe() }()
	if _, err := conn.RequestWithContext(Context(t), "echo", nil); err != nil {
		t.Fatalf("request before the freeze: %v", err)
	}

	thaw := server.Freeze(t)
	if _, err := conn.Request("echo", nil, frozenRequest); !errors.Is(err, natsgo.ErrTimeout) {
		t.Fatalf("a request to a frozen server: %v, want %v", err, natsgo.ErrTimeout)
	}
	if status := conn.Status(); status != natsgo.CONNECTED {
		t.Fatalf("the connection to a frozen server is %v, want CONNECTED", status)
	}

	thaw()
	answer, err := conn.RequestWithContext(Context(t), "echo", nil)
	if err != nil {
		t.Fatalf("request after the thaw: %v", err)
	}
	if string(answer.Data) != "answer" {
		t.Errorf("the answer after the thaw is %q, want %q", answer.Data, "answer")
	}
}

// natsDefaultWait is how long nats.go waits for the answer to a JetStream request a test's context
// makes without MaxWait or RequestTimeout: the legacy context's MaxWait default and the
// JetStream client's DefaultTimeout, five seconds each (nats.go v1.55.0).
const natsDefaultWait = 5 * time.Second

// A JetStream request of a context a test makes with MaxWait or RequestTimeout waits past
// nats.go's own five seconds for a server that answers late: each context's account info, sent to
// a frozen server, is answered once the server is thawed a second after nats.go's own wait would
// have ended it, and neither request fails. The second is counted from the moment the connection
// has published both requests (Stats().OutMsgs), and each request's wait began before its publish:
// nats.go makes both contexts' timeouts before it sends (nats.go v1.55.0 jsm.go getJSContextOpts,
// jetstream/jetstream.go wrapContextWithoutDeadline).
func TestAJetStreamRequestOfATestsContextOutwaitsNatsGosFiveSeconds(t *testing.T) {
	t.Parallel()
	server, uri := Start(t)
	conn := Connect(t, uri)
	defer conn.Close()
	legacy, err := conn.JetStream(MaxWait(t))
	if err != nil {
		t.Fatalf("the legacy JetStream context: %v", err)
	}
	client, err := jetstream.New(conn, RequestTimeout(t))
	if err != nil {
		t.Fatalf("the JetStream client: %v", err)
	}

	sentBefore := conn.Stats().OutMsgs
	thaw := server.Freeze(t)
	defer thaw()
	type answer struct {
		context string
		err     error
	}
	answers := make(chan answer, 2)
	go func() {
		_, err := legacy.AccountInfo()
		answers <- answer{"the legacy context (MaxWait)", err}
	}()
	go func() {
		_, err := client.AccountInfo(context.Background())
		answers <- answer{"the JetStream client (RequestTimeout)", err}
	}()
	testwait.Until(t, "the connection to publish both requests", func() (uint64, bool) {
		sent := conn.Stats().OutMsgs - sentBefore
		return sent, sent >= 2
	})
	testwait.Span(t, natsDefaultWait+time.Second, "the row's subject is a request that outlives nats.go's own five-second wait, "+
		"and nothing the server or the client holds shows a timer that has not fired yet")
	thaw()
	for range 2 {
		got := testwait.Receive(t, "the answer to a request sent to the frozen server", answers)
		if got.err != nil {
			t.Errorf("%s: the account info sent to a server thawed %s later: %v, want its answer", got.context, natsDefaultWait+time.Second, got.err)
		}
	}
}

// Two freezes may overlap, and each thaw may be called more than once: neither ends the test
// binary (a second close of one gate panicked it once), a thaw left over from an earlier freeze
// does not end a later one, and the traffic resumes once every thaw has run.
func TestOverlappingFreezesThawInEitherOrderWithoutPanicking(t *testing.T) {
	t.Parallel()
	for _, secondFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("second thawed first %v", secondFirst), func(t *testing.T) {
			t.Parallel()
			server, uri := Start(t)
			conn := Connect(t, uri)
			defer conn.Close()
			sub, err := conn.Subscribe("echo", func(msg *natsgo.Msg) { _ = msg.Respond([]byte("answer")) })
			if err != nil {
				t.Fatalf("subscribe: %v", err)
			}
			defer func() { _ = sub.Unsubscribe() }()

			first, second := server.Freeze(t), server.Freeze(t)
			if secondFirst {
				first, second = second, first
			}
			first()
			second()
			first()
			second()
			if _, err := conn.RequestWithContext(Context(t), "echo", nil); err != nil {
				t.Fatalf("request after every thaw: %v", err)
			}

			later := server.Freeze(t)
			first()
			if _, err := conn.Request("echo", nil, frozenRequest); !errors.Is(err, natsgo.ErrTimeout) {
				t.Fatalf("a request after a stale thaw of an earlier freeze: %v, want %v", err, natsgo.ErrTimeout)
			}
			later()
			if _, err := conn.RequestWithContext(Context(t), "echo", nil); err != nil {
				t.Fatalf("request after the later thaw: %v", err)
			}
		})
	}
}

// A server whose replies the relay holds still takes what its clients send: a JetStream publish is
// stored, which StoredOn reads in the server itself, while its acknowledgement waits in the relay
// on a connection that stays CONNECTED, as an acknowledgement lost on its way back does, and
// reaches the client once the relay passes the server's replies again.
func TestFrozenRepliesKeepAPublishAndHoldItsAcknowledgement(t *testing.T) {
	t.Parallel()
	server, uri := Start(t)
	conn := Connect(t, uri)
	defer conn.Close()
	js, err := conn.JetStream()
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	if _, err := js.AddStream(&natsgo.StreamConfig{Name: "held", Subjects: []string{"held.>"}}, natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatalf("add the stream: %v", err)
	}

	thaw := server.FreezeReplies(t)
	t.Cleanup(thaw)
	ack, err := js.PublishAsync("held.kept", []byte("kept"))
	if err != nil {
		t.Fatalf("publish while the relay holds the server's replies: %v", err)
	}
	// The acknowledgement can reach the client only through the relay, which holds it, so each
	// read of the store, the one that finds the publish stored among them, finds it unanswered on a
	// connection that is still CONNECTED.
	ctx := Context(t)
	testwait.Until(t, "the server to store the publish whose acknowledgement the relay holds", func() (uint64, bool) {
		stored := server.StoredOn(t, ctx, "held", "held.kept")
		select {
		case <-ack.Ok():
			t.Fatal("the publish was acknowledged while the relay held the server's replies")
		case err := <-ack.Err():
			t.Fatalf("the publish failed while the relay held the server's replies: %v", err)
		default:
		}
		if status := conn.Status(); status != natsgo.CONNECTED {
			t.Fatalf("the connection whose replies the relay holds is %v, want CONNECTED", status)
		}
		return stored, stored == 1
	})

	thaw()
	testwait.Receive(t, "the publish's acknowledgement once the relay passes the server's replies again", ack.Ok())
}

// The anonymous wait ends at once, failing the test, on a server that refuses a client with no
// credential: that server is up and has no no_auth_user, so waiting out the deadline would only
// report the same refusal later.
func TestTheAnonymousWaitRefusesAServerThatRefusesAnyone(t *testing.T) {
	t.Parallel()
	_, public := User(t)
	uri := StartNkeyAuthorized(t, public)
	wait := &fatalRecorder{TB: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		awaitAuth(wait, uri, true)
	}()
	receive(t, boundOf(t), "the anonymous wait on a server that refuses anyone to end", done)
	if want := "refused a client with no credential"; !strings.Contains(wait.message, want) {
		t.Errorf("the anonymous wait ended with %q, want it to say %q", wait.message, want)
	}
}
