package sweep_test

//ci:builds packages/envoy ./internal/intake/sweep TestASweepWritesNoDispatchTable goList reads the sweep's dependencies with go list -deps

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
)

// goList runs go list with args in the module's directory, packages/envoy, as
// internal/intake/importtest runs it, with -mod=readonly added to the caller's GOFLAGS, and
// answers each line it prints; a list that prints nothing fails the test.
func goList(t *testing.T, args ...string) []string {
	t.Helper()
	command := exec.Command("go", append([]string{"list"}, args...)...)
	command.Dir = testcheckout.In(t, filepath.Join("..", "..", ".."))
	command.Env = append(os.Environ(), "GOFLAGS="+strings.TrimSpace(os.Getenv("GOFLAGS")+" -mod=readonly"))
	out, err := command.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			t.Fatalf("go list %s: %v: %s", strings.Join(args, " "), err, exit.Stderr)
		}
		t.Fatalf("go list %s: %v", strings.Join(args, " "), err)
	}
	lines := strings.Fields(strings.TrimSpace(string(out)))
	if len(lines) == 0 {
		t.Fatalf("go list %s printed nothing, so the test read nothing", strings.Join(args, " "))
	}
	return lines
}

// A sweep writes no Dispatch table (R12): no package the sweep links, its own and each it depends
// on, is one of Dispatch's (internal/dispatch/...), whose stores are Postgres tables, nor a client
// of any SQL database, so its records, its cursor and its backoff can go nowhere but the NATS
// buckets it is given. The listing is go list -deps of the sweep's package, which names the
// sweep itself, so a list that misses it fails too.
func TestASweepWritesNoDispatchTable(t *testing.T) {
	t.Parallel()
	const sweepPackage = "github.com/sjawhar/envoy/internal/intake/sweep"
	deps := goList(t, "-deps", "./internal/intake/sweep")
	found := false
	for _, dep := range deps {
		found = found || dep == sweepPackage
		switch {
		case strings.HasPrefix(dep, "github.com/sjawhar/envoy/internal/dispatch/"):
			t.Errorf("the sweep links %s, a package of Dispatch's", dep)
		case dep == "database/sql", strings.HasPrefix(dep, "github.com/jackc/pgx"), strings.HasPrefix(dep, "github.com/lib/pq"):
			t.Errorf("the sweep links %s, a client of a SQL database", dep)
		}
	}
	if !found {
		t.Fatalf("go list -deps did not name %s itself, so it read no sweep: %q", sweepPackage, deps)
	}
}
