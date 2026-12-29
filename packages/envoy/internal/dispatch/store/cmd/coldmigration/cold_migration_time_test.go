package main

import (
	"bytes"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// databaseURLEnv names the server the target's postgres service starts (bazel/go/services.bzl).
const databaseURLEnv = "DISPATCH_TEST_DATABASE_URL"

// coldMigrationBound is the most shared-buffer blocks a cold migration of the whole set may hit or
// read: what the set does in 20 s on an ubuntu-24.04-arm runner. In the slowest job of the
// calibration (https://github.com/cybermonklabs/legion/actions/runs/52123040831) the whole set
// without its baselines took 13.407 s for 744,304 blocks, and its newest 300 files took 5.739 s for
// 285,296 blocks. At the rate of those newest files 20 s are reached at 1,072,053 blocks, here
// rounded down to a whole thousand. The count is the migration's work, not its time, so a loaded
// machine leaves it about as it is: beside 32 busy loops on 16 CPUs it moved by under 3%
// (build-cluster run 20261222T173911Z-492e4ef85236-d740).
const coldMigrationBound = 1_072_000

// A cold migration of Dispatch's whole set, on an empty database the command makes from
// template1, hits or reads at most coldMigrationBound shared-buffer blocks. The count is the
// migration's work, which a loaded machine leaves about as it is, so the test runs beside others.
// Its log prints the count of migrations, the blocks and the bound.
func TestAColdMigrationOfTheWholeSetStaysUnderTheBound(t *testing.T) {
	server := os.Getenv(databaseURLEnv)
	if server == "" {
		testdb.SkipOutsideCI(t, "set %s to the server to migrate on, as the target's postgres service does", databaseURLEnv)
	}
	var stdout, stderr bytes.Buffer
	code := run([]string{urlFlag, server, "--bound", strconv.Itoa(coldMigrationBound)}, &stdout, &stderr)
	for _, out := range []*bytes.Buffer{&stdout, &stderr} {
		for line := range strings.Lines(out.String()) {
			t.Log(strings.TrimSuffix(line, "\n"))
		}
	}
	if code != exitWithin {
		t.Fatalf("cold migration exited %d: the lines above give the blocks and the bound, or why no measurement was taken", code)
	}
}
