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
// read. 725 migrations hit or read 609,307 and 609,310 blocks in two runs alone, and 624,256 beside
// 32 busy loops on 16 CPUs (build-cluster run 20261222T173911Z-492e4ef85236-d740), about 840 a
// migration. With the key columns, the claims and the generated triggers of row security the set
// hits or reads 908,313, of which the largest file that they add takes about 1 in 25. The bound
// leaves room for about 220 more migrations of 840 blocks, or for one that does 190,000 blocks of
// work on an empty database; past it, a migration does more than a cold start of the store's tests
// should pay.
const coldMigrationBound = 1_100_000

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
