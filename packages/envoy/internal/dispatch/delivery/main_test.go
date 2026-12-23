package delivery_test

import (
	"flag"
	"os"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
)

<<<<<<< d00d0711341df8d9c0551ca3261a506646c8ac75
||||||| 31582146
// deliveryTestParallelism is how many of this package's tests run at once when the command line
// names no -parallel. Every test calls t.Parallel except those that change or read back something
// the whole process shares, which stay serial and run before the rest: a package variable a test
// shortens (decodeEnvelope), t.Setenv, the process's goroutines, a select on
// a short time.After or a quiet window close to what it waits for, a measurement of the machine's
// speed, or a read of Postgres's whole-server views. Each test that stays serial says why in a
// `//nolint:paralleltest` directive above the function. No test reads the default logger: an
// intake's own timers, hooks and logger are its tuning (tuningFor, captureIntakeLogs), which no
// other test's intake reads, the duty leases and holds an intake takes write to that logger too,
// and a NATS client's logger is the one the test gives it (bus.WithLogger, captureTestLogs).
// Each parallel test has a database of its own (storetest.Open's clone) and a JetStream account of
// its own (testnats.URL). The number is the one measured fastest, with the fewest leaves over 1 s:
// a build-cluster Job at 65fe1e56b957 (one node, 4 CPUs for the tests, envoy-go-race leg 4's
// command, run twice for each number, the numbers interleaved) read the package at 55.6 and 63.2 s
// with 8 (33 and 58 leaves over 1 s), 53.6 and 61.1 s with 6 (25 and 27), and 53.0 and 54.4 s with 4
// (15 and 18); with 16 the package alone took longer than with 8
// (dispatch://INFRA-6347/comment/3d82073d-b38b-40d7-91f7-c0f2aec02cac).
// In CI the tests share the runner's cores with the other targets of their test leg, so above
// about one test a core each test only takes longer. A fixed number rather than go test's default,
// GOMAXPROCS: that is hundreds on a dev box, where every test's database and pools at once would
// open more connections than the test server allows.
//
// storetest.Run parses the command line after TestMain sets it, so a -parallel there still wins.
=======
// deliveryTestParallelism is how many of this package's tests run at once when the command line
// names no -parallel. Every test calls t.Parallel except those that change or read back something
// the whole process shares, which stay serial and run before the rest: a package variable a test
// shortens (decodeEnvelope), t.Setenv, the process's goroutines, a select on
// a short time.After or a quiet window close to what it waits for, a measurement of the machine's
// speed, or a read of Postgres's whole-server views. Each test that stays serial says why in a
// `//nolint:paralleltest` directive above the function. No parallel test reads the default
// logger: an intake's own timers, hooks and logger are its tuning (tuningFor, captureIntakeLogs),
// which no other test's intake reads, the duty leases and holds an intake takes write to that
// logger too, and a NATS client's logger is the one the test gives it (bus.WithLogger,
// captureTestLogs).
// Each parallel test has a database of its own (storetest.Open's clone) and a JetStream account of
// its own (testnats.URL). The number is the one measured fastest, with the fewest leaves over 1 s:
// a build-cluster Job at 65fe1e56b957 (one node, 4 CPUs for the tests, envoy-go-race leg 4's
// command, run twice for each number, the numbers interleaved) read the package at 55.6 and 63.2 s
// with 8 (33 and 58 leaves over 1 s), 53.6 and 61.1 s with 6 (25 and 27), and 53.0 and 54.4 s with 4
// (15 and 18); with 16 the package alone took longer than with 8
// (dispatch://INFRA-6347/comment/3d82073d-b38b-40d7-91f7-c0f2aec02cac).
// In CI the tests share the runner's cores with the other targets of their test leg, so above
// about one test a core each test only takes longer. A fixed number rather than go test's default,
// GOMAXPROCS: that is hundreds on a dev box, where every test's database and pools at once would
// open more connections than the test server allows.
//
// storetest.Run parses the command line after TestMain sets it, so a -parallel there still wins.
>>>>>>> f18118e6
const deliveryTestParallelism = 4

func TestMain(m *testing.M) {
	if err := flag.Set("test.parallel", strconv.Itoa(deliveryTestParallelism)); err != nil {
		panic("set this package's default -parallel: " + err.Error())
	}
	os.Exit(storetest.Run(func() int { return mergewindowtest.Run(func() int { return testnats.Main(m) }) }))
}
