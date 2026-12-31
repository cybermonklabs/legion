package legion

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
)

func TestATakeOverReadsTheDaemonWithNoWakeAndNoMessage(t *testing.T) {
	t.Parallel()
	asked := make(chan struct{}, 1)
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		select {
		case asked <- struct{}{}:
		default:
		}
		http.Error(w, "no state", http.StatusServiceUnavailable)
	}))
	t.Cleanup(daemon.Close)
	database := storetest.Open(t)
	seedLegionProject(t, database, "TAKE", daemon.URL)
	urls := []string{testnats.URL(t)}
	envoybustest.ProvisionStream(t, urls, testnatsstream.Settings{})
	callers, err := database.Pool.Leases()
	if err != nil {
		t.Fatalf("open the lease pool: %v", err)
	}
	leases, err := ReserveLeases(callers)
	if err != nil {
		t.Fatalf("reserve the intake's callers of the lease pool: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	stop, err := StartIntake(ctx, func(string) (*envoybustest.Client, error) { return envoybustest.Connect(urls) },
		database.Pool, leases, nil, StateReaders{})
	if err != nil {
		cancel()
		t.Fatalf("start the intake: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		stop()
	})
	testwait.Receive(t, "the read of the daemon that the take-over queues", asked)
}
