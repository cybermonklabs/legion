package testlimits

import (
	"flag"
	"os"
	"strconv"
	"strings"
	"testing"
)

// ciConnections is the path of .github/scripts/pg-connections-needed.txt, the number of
// connections .github/scripts/pg-connection-ceiling.sh checks each CI Postgres service against
// (beyond its superuser reserve). The script reads that file instead of building this package, so
// a CI leg builds nothing to check its server; this test keeps the file equal to the code. The
// default is the file's place from this package's directory, which is the test's working
// directory under go test in the checkout and under Bazel in its runfiles (BUILD.bazel's data).
var ciConnections = flag.String("ci-connections", "../../../../../.github/scripts/pg-connections-needed.txt",
	"path of .github/scripts/pg-connections-needed.txt")

func TestTheNumberTheCICeilingCheckReadsIsFullSizeServerConnections(t *testing.T) {
	data, err := os.ReadFile(*ciConnections)
	if err != nil {
		t.Fatalf("read the number the CI ceiling check reads: %v", err)
	}
	got, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatalf("%s holds %q, which is no number: %v", *ciConnections, data, err)
	}
	if got != FullSizeServerConnections {
		t.Fatalf("%s holds %d, and testlimits.FullSizeServerConnections is %d: write %d there, "+
			"and check that every CI Postgres service allows it plus its superuser reserve "+
			"(max_connections in .github/scripts/postgres-service-settings.sh)",
			*ciConnections, got, FullSizeServerConnections, FullSizeServerConnections)
	}
}
