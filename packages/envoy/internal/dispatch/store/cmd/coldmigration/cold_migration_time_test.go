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
// read: the 20 s figure of the calibration the store README records (coldmigration --calibrate),
// rounded down to a whole thousand blocks. So a cold migration within it takes at most 20 s on the
// runner class where CI runs store_test, at the cost a block of the calibration's slowest run, the
// one whose 20 s figure is the lowest. The count is the migration's work, not its time, so a loaded
// machine leaves it about as it is: beside 32 busy loops on 16 CPUs it moved by under 3%
// (build-cluster run 20261222T173911Z-492e4ef85236-d740).
const coldMigrationBound = 1_237_000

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
