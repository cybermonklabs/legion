package api

import (
	"testing"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type identityTestOptions struct {
	oidc            ServiceTokenVerifier
	brokerTokens    func(*store.Store) *ciphertoken.Verifier
	agentSecretsURL string
	standing        identity.StandingReader
}

func identityTestBrokerTokens(options identityTestOptions, database *store.Store) *ciphertoken.Verifier {
	if options.brokerTokens == nil {
		return nil
	}
	return options.brokerTokens(database)
}

func identityTestInput(t testing.TB, options identityTestOptions, brokerTokens *ciphertoken.Verifier) IdentityDepsInput {
	agentSecretsTokenFile := ""
	if options.agentSecretsURL != "" {
		agentSecretsTokenFile = accountTokenFile(t, credentialTestAccountToken)
	}
	return IdentityDepsInput{
		OIDC:                  options.oidc,
		BrokerTokens:          brokerTokens,
		AgentSecretsURL:       options.agentSecretsURL,
		AgentSecretsTokenFile: agentSecretsTokenFile,
		Standing:              options.standing,
	}
}
