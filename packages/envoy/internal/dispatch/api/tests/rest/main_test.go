//go:build testhooks

package rest_test

import (
	"os"
	"path/filepath"
	"runtime/pprof"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// TestMain runs the tests under cmdtest.Run, which removes the servers that they built.
func TestMain(m *testing.M) {
	os.Exit(cmdtest.Run(func() int {
		// The wrapper lists this shard before it runs it.
		if os.Getenv("TEST_TOTAL_SHARDS") == "3" && os.Getenv("TEST_SHARD_INDEX") == "1" && !slices.Contains(os.Args[1:], "-test.list") {
			file, err := os.Create(filepath.Join(os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR"), "repeated-inserts-packed.cpu.pprof"))
			if err != nil {
				panic(err)
			}
			defer file.Close()
			if err := pprof.StartCPUProfile(file); err != nil {
				panic(err)
			}
			defer pprof.StopCPUProfile()
		}
		return testserver.RunTests(m)
	}))
}
