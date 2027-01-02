package callers

import (
	"testing"

	"authelia.com/provider/oauth2/handler/rfc9449"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/listener/callerstest"
)

func brokerTokens(t *testing.T, broker *ciphertokentest.StubBroker) *Brokers {
	t.Helper()
	return brokerTokensOver(t, broker.Server.URL, &callerstest.ProofsInMemory{})
}

func brokerTokensOver(t *testing.T, brokerURL string, replay rfc9449.DPoPReplayStorage, adjust ...func(*ciphertoken.Options)) *Brokers {
	t.Helper()
	tokens := NewBrokers(BrokerConfig{BrokerURL: brokerURL, AccountTokenFile: "/var/run/secrets/broker/token", Origin: callerstest.Origin})
	callerstest.ServeTokens(t, tokens, brokerURL, replay, adjust...)
	return tokens
}
