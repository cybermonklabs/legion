package listenerwire_test

// The listener's Go clients held to its wire package: wirecheck.Check type-checks them over
// the export data of `go list -deps -export`, which it runs in each module's own directory.

import (
	"testing"

	"github.com/sjawhar/envoy/internal/wirecheck"
)

// The listener's Go clients encode every request body and decode every answer with a type this
// package declares, and copy none, whole or in part: the broker's wake, Dispatch's client, the
// load-test rigs' listener client and the refill rig, and the daemon's publisher, controller probe
// and agent registry writer (the agent registry mirror's writes, internal/registrywrite), which are
// another module and so are read by their own directory. A type with the same fields, a map and an
// anonymous struct are each a finding. Each module is a subtest of its own and they run in
// parallel: each loads its own export data with a `go` command of its own (wirecheck.Check), the
// two share no state but the Go build cache, which serves two commands at once, and the row takes
// the time of the slower load rather than the sum of the two.
func TestListenerClientsUseListenerwire(t *testing.T) {
	const wire = "github.com/sjawhar/envoy/listenerwire"
	for _, clients := range []struct {
		module string
		dir    string
		pkgs   []string
	}{
		{module: "the envoy module", dir: "..", pkgs: []string{"./internal/cipher/wake", "./internal/dispatch/envoy", "./loadtest/listenerclient", "./internal/testnats/cmd/refillrig"}},
		{module: "the daemon module", dir: "../../daemon", pkgs: []string{"./internal/notify", "./internal/controller", "./internal/registrywrite"}},
	} {
		t.Run(clients.module, func(t *testing.T) {
			t.Parallel()
			for _, finding := range wirecheck.Check(t, clients.dir, clients.pkgs, wire, nil) {
				t.Errorf("%s: %s", clients.dir, finding)
			}
		})
	}
}
