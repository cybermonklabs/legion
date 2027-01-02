package health

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/listener/healthtest"
	"github.com/sjawhar/envoy/internal/listener/parttest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestHealthzAnswersAJetStreamThatStoppedAnsweringInsideItsBudget(t *testing.T) {
	t.Parallel()
	relay := parttest.StartStallRelay(t, testnats.URL(t))
	client, err := bus.ConnectOwningStream([]string{relay.Relayed}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the listener's bus through the relay: %v", err)
	}
	t.Cleanup(client.Close)
	bustest.Fixture(client.Conn)
	ci := healthtest.OpenReadyCIStore(t, client)
	fake := clocktest.New(time.Unix(0, 0))
	handler := healthzOf(&Parts{Client: client, clock: fake, CIStore: ci, Caches: Caches(ci, nil)}, nil)
	wantHealthy(t, handler, "with JetStream answering")

	relay.Stall("$JS.", "$KV.")
	arrived := fake.Now()
	answered := routeAnswer(t, handler, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	fake.AwaitArmed(t, "the /healthz budget", 1)
	testwait.Next(t, "the relay to swallow a read of the CI bucket", &relay.Swallowed, func(subject string) bool {
		return subject == "$JS.API.STREAM.INFO.KV_"+bus.CIStateBucket
	})
	select {
	case early := <-answered:
		code, health := readHealth(t, early)
		t.Fatalf("/healthz with JetStream stalled answered %d %+v before its budget ended", code, health)
	default:
	}
	fake.Set(arrived.Add(healthzBudget))
	code, health := readHealth(t, testwait.Receive(t, "/healthz with JetStream stalled to answer at its budget", answered))
	if want := "CI KV unavailable: " + context.DeadlineExceeded.Error(); code != http.StatusServiceUnavailable || health.Status != listenerwire.HealthUnhealthy || health.Error != want {
		t.Fatalf("/healthz with JetStream stalled = %d %+v, want 503 unhealthy with the error %q", code, health, want)
	}
}
