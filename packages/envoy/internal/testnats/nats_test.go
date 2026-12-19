//go:build unix

package testnats

import (
	"flag"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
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
// internal/testwait's process-wide clock (testwait.SetUpDone) outside a child test binary, sets
// the environment, or has a wall-clock bound close to what it waits for. Each exception says why
// in a `// Not parallel:` comment on its first line.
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
