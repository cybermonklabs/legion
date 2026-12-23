package redeliver_test

import (
	"flag"
	"os"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
)

const redeliverTestParallelism = 4

// TestMain sets the package's default -parallel, and runs the tests through testnats.Main, which
// shuts down the one NATS server they share, each test in a JetStream account of its own
// (openState).
//
// The shared fake's App key (githubtest.Key) is made here too, before any test runs, so no test's
// own time carries it. An error making it stays with the key, and fails each test whose harness
// asks for it (newHarnessWithoutClient).
func TestMain(m *testing.M) {
	if err := flag.Set("test.parallel", strconv.Itoa(redeliverTestParallelism)); err != nil {
		panic("set this package's default -parallel: " + err.Error())
	}
	githubtest.WarmKey()
	os.Exit(testnats.Main(m))
}
