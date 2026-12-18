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
// test can read (the shared server and its cleanup, shared and sharedCleanup), takes
// internal/testwait's process-wide clock (testwait.SetUpDone) outside a child test binary, sets the
// environment, or has a wall-clock bound close to what it waits for. Each exception says why in a
// `// Not parallel:` comment on its first line.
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

func (f *fatalRecorder) Deadline() (time.Time, bool) {
	if timed, ok := f.TB.(interface{ Deadline() (time.Time, bool) }); ok {
		return timed.Deadline()
	}
	return time.Time{}, false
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
	defer conn.Close()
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
