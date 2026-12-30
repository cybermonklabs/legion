package api

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
)

type canonicalUseBroker struct {
	*ciphertokentest.StubBroker
}

func newCanonicalUseBroker(t testing.TB) *canonicalUseBroker {
	t.Helper()
	return &canonicalUseBroker{StubBroker: ciphertokentest.NewStubBroker(t)}
}

func (b *canonicalUseBroker) Says(token string, answer ciphertoken.Introspection) {
	b.StubBroker.Says(token, canonicalUseAnswer(answer))
}

func (b *canonicalUseBroker) SaysWithoutSessionUse(token string, answer ciphertoken.Introspection) {
	answer.SessionUse = nil
	b.StubBroker.Says(token, answer)
}

func canonicalUseAnswer(answer ciphertoken.Introspection) ciphertoken.Introspection {
	if !answer.Active || answer.Session == "" || answer.SessionUse != nil {
		return answer
	}
	var projects *[]string
	if answer.Projects != nil {
		projects = new(slices.Clone(answer.Projects))
	}
	answer.SessionUse = &oauthwire.NumberedUse{
		Kind: oauthwire.UseRecord, Session: answer.Session,
		Principal: new("api-fixture:" + answer.Person + ":" + answer.Service),
		TokenUse: oauthwire.TokenUse{
			Person: new(answer.Person), Service: new(answer.Service), HeldFor: new("api-fixture-holder"),
			ProjectScope: new(answer.ProjectScope), Projects: projects,
		},
	}
	return answer
}
