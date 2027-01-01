//go:build testhooks

package access_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestAPersonalTokenThatHoldsReadIsAReadOnlyCredential(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name     string
		row      []string
		scopes   []string
		readOnly bool
	}{
		{"read alone", []string{model.ScopeRead}, nil, true},
		{"read beside person", []string{model.ScopeRead, model.ScopePerson}, []string{model.ScopePerson}, true},
		{"person", []string{model.ScopePerson}, []string{model.ScopePerson}, false},
		{"no scope", []string{}, nil, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			row := slices.Clone(test.row)
			credential := core.PersonalTokenCredential(identity.KeptToken{Scopes: row})
			if credential.ReadOnly != test.readOnly || !slices.Equal(credential.Scopes, test.scopes) {
				t.Errorf("a token row of %q gives the credential read only %v with scopes %q, want %v with %q",
					test.row, credential.ReadOnly, credential.Scopes, test.readOnly, test.scopes)
			}
			if !slices.Equal(row, test.row) {
				t.Errorf("the credential changed the kept row's scopes from %q to %q", test.row, row)
			}
		})
	}
}
