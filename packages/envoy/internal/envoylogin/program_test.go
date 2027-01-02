package envoylogin

import (
	"context"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/natslogin"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAFailedTryForTheKeysAsksNoMore(t *testing.T) {
	t.Parallel()
	const tries = 3
	away := func(asked *atomic.Int64) string {
		issuer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			asked.Add(1)
			http.Error(w, "away", http.StatusServiceUnavailable)
		}))
		t.Cleanup(issuer.Close)
		return issuer.URL
	}
	var ofPods, ofMachines atomic.Int64
	given := exampleSettings(t)
	maps.Copy(given, map[string]string{
		"BROKER_K8S_OIDC_ISSUER": away(&ofPods), "BROKER_K8S_OIDC_AUDIENCE": "broker", "BROKER_NATS_K8S_AUDIENCE": "envoy-nats",
		"BROKER_GOOGLE_OIDC_ISSUER": away(&ofMachines), "BROKER_GOOGLE_OIDC_AUDIENCE": "https://broker.example/machines", "BROKER_NATS_GOOGLE_AUDIENCE": "envoy-nats-google",
		"BROKER_NATS_SERVICES": "operator/-/*=google:operator@example-project.iam.gserviceaccount.com",
	})
	settings, err := Load(from(given))
	require.NoError(t, err)
	clock, health := clocktest.New(time.Now()), newHealth(&natslogin.Sets{}, nil)
	ctx, stop := context.WithCancel(t.Context())
	opened := make(chan error, 1)
	go func() {
		_, err := openIdentities(ctx, settings.Login.Identity, health, clock, slog.New(slog.DiscardHandler))
		opened <- err
	}()
	for range tries {
		clock.AwaitArmedAt(t, "the next try", clock.Now().Add(retryEvery))
		clock.Advance(retryEvery)
	}
	clock.AwaitArmedAt(t, "the try after them", clock.Now().Add(retryEvery))
	require.Positive(t, ofMachines.Load())
	before := ofPods.Load()
	require.Positive(t, before)

	testwait.Span(t, 8*time.Second, "a try that goes on asks again 7 seconds after its first question")
	require.Equal(t, before, ofPods.Load(), "the questions to the pods' issuer after the last try failed")
	stop()
	require.ErrorIs(t, testwait.Receive(t, "the end of the tries", opened), context.Canceled)
}
