package redeliver_test

import (
	"flag"
	"os"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const redeliverTestParallelism = 4

// TestMain sets the default parallelism and prepares the GitHub App key before tests start.
func TestMain(m *testing.M) {
	if err := flag.Set("test.parallel", strconv.Itoa(redeliverTestParallelism)); err != nil {
		panic("set this package's default -parallel: " + err.Error())
	}
	githubtest.WarmKey()
	os.Exit(testwait.Run(m))
}
