package main

import (
	"bytes"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

const databaseURLEnv = "DISPATCH_TEST_DATABASE_URL"

const coldMigrationBound = 900_000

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
