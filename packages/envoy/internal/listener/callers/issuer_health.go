package callers

import (
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	issuerCluster = "cluster"
	issuerGoogle  = "google"
)

func registerIssuerGauge(met *metrics.Registry, auth Auth) {
	met.NewGaugeSetFunc("envoy_listener_oidc_issuer_discovered",
		"1 once the listener has read the identity token issuer's discovery document, 0 while it has not and answers that issuer's tokens 503, by issuer (cluster, google)",
		func() []metrics.GaugeSample {
			var samples []metrics.GaugeSample
			add := func(issuer string, verifier *oidc.LazyVerifier) {
				var value int64
				if verifier.Discovered() {
					value = 1
				}
				samples = append(samples, metrics.GaugeSample{Labels: [][2]string{{"issuer", issuer}}, Value: value})
			}
			if auth.Verifier != nil {
				add(issuerCluster, auth.Verifier)
			}
			if auth.Google != nil {
				add(issuerGoogle, auth.Google.Verifier)
			}
			return samples
		})
}

// RegisterMetrics gives auth the counters that Admit counts on, so it comes before Admit. The metrics
// page shows series in the order of their registration. The gauges of the broker tokens are apart, in
// Brokers.RegisterMetrics.
func (a *Auth) RegisterMetrics(met *metrics.Registry) {
	registerIssuerGauge(met, *a)
	a.requests = newListenerRequests(met)
	a.proxyRefusals = newProxyRefusals(met)
	a.directRefusals = newDirectRefusals(met)
}

// IssuerHealth reports for each identity-token issuer of auth whether its discovery document has been
// read. Until then a token of that issuer is answered 503.
func IssuerHealth(auth Auth, health *listenerwire.Health) {
	if auth.Verifier != nil {
		read := auth.Verifier.Discovered()
		health.OIDC = &read
	}
	if auth.Google != nil {
		read := auth.Google.Verifier.Discovered()
		health.Google = &read
	}
}
