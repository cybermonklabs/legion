// Package processestest writes, in the server process registry, the row of a process a Dispatch
// test stands in for and does not run (StandIn), such as a process of another build serving the
// same database during a roll. It is an ordinary package rather than a _test.go file so every
// package whose tests stand in for a process can import it; Go cannot share test-only code across
// packages.
package processestest

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// pastTheRun is how far past the database's now() a stand-in's heartbeat is stamped: a day,
// longer than any go test -timeout a CI job gives a package (envoy-go-race-docs runs 60 m), so the
// registry reads the stand-in as live for the whole run on any machine, and no beat moves its
// stamp.
const pastTheRun = 24 * time.Hour

// StandIn writes instance's row in the registry as a process the test stands in for and does not
// run (processes.StandInForTest), its heartbeat stamped pastTheRun past the database's now(), so
// processes.Live counts it for the whole run and nothing beats on it. It fails t naming the
// commit when the write fails, and answers leave, which deletes the row: the process gone. It
// registers no cleanup; its caller does.
func StandIn(t testing.TB, pool *store.Pool, instance processes.Instance) (leave func() error) {
	t.Helper()
	remove, err := processes.StandInForTest(context.Background(), pool, instance, pastTheRun)
	if err != nil {
		t.Fatalf("stand in for a process serving commit %q: %v", instance.Commit, err)
	}
	return func() error { return remove(context.Background()) }
}
