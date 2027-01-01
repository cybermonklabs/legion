//go:build testhooks

package rest_test

import (
	"flag"
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// TestMain runs the tests under cmdtest.Run, which removes the servers that they built.
func TestMain(m *testing.M) {
	flag.Parse()
	if flag.Lookup("test.run").Value.String() == "^TestRepeatedInsertsCannotGrowADocumentPastWhatOneUploadMayHold$" {
		dir := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
		if dir == "" {
			panic("missing TEST_UNDECLARED_OUTPUTS_DIR for repeated inserts CPU profile")
		}
		if err := flag.Set("test.cpuprofile", filepath.Join(dir, "repeated-inserts.cpu.pprof")); err != nil {
			panic(err)
		}
	}
	os.Exit(cmdtest.Run(func() int { return testserver.RunTests(m) }))
}
