package api

import (
	"testing"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type identityTestOptions struct {
	// oidc is the service-account token verifier; nil is the unconfigured
	// deployment, whose bearer handling is untouched by that feature.
	oidc ServiceTokenVerifier
	// brokerTokens decides a caller presenting an access token the secrets broker issued, under
	// the DPoP scheme. It is built from the test's own database, as the persistence seam below
	// is, because the verifier's DPoP replay store is a table of it (dpopreplay.NewDPoPProofs); nil
	// is the deployment with no broker, which is every test but broker_token_test.go's and
	// project_scope_test.go's, and answers such a presentation 401 UNAUTHORIZED.
	brokerTokens func(*store.Store) *ciphertoken.Verifier
	// agentSecretsURL points Deps' broker relay for the credential pages at a fake secrets broker
	// (DISPATCH_AGENT_SECRETS_URL), and the server presents the account token
	// credentialTestAccountToken there from a file newRegisteredTestServer writes, as envoyURL's
	// is; empty is the deployment with no broker, whose credential routes answer FEATURE_OFF. The
	// route tour points it at its own fake broker (newTourSecretsBroker).
	agentSecretsURL string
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
	}
}
