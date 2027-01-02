package callers

import (
	"testing"

	"authelia.com/provider/oauth2/handler/rfc9449"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/listener/callerstest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func listenerBrokerTokens(t *testing.T, broker *ciphertokentest.StubBroker) *Brokers {
	t.Helper()
	return listenerBrokerTokensOver(t, broker.Server.URL, &callerstest.ProofsInMemory{})
}

func listenerBrokerTokensOver(t *testing.T, brokerURL string, replay rfc9449.DPoPReplayStorage, adjust ...func(*ciphertoken.Options)) *Brokers {
	t.Helper()
	tokens := NewBrokers(BrokerConfig{
		BrokerURL:        brokerURL,
		AccountTokenFile: "/var/run/secrets/broker/token",
		Origin:           callerstest.Origin,
	})
	options := ciphertoken.Options{
		BrokerURL: brokerURL,
		Account:   callerstest.Account("listener-account-token"),
		Origins:   []string{callerstest.Origin},
		Replay:    replay,
		WaitArm:   testwait.BoundArm(t),
	}
	for _, change := range adjust {
		change(&options)
	}
	if err := tokens.Serve(options); err != nil {
		t.Fatalf("build the broker-token verifier: %v", err)
	}
	return tokens
}
