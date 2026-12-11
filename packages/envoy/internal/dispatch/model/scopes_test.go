package model

import (
	"slices"
	"testing"
)

func TestScopesListsTheScopesOfB1ThenP0(t *testing.T) {
	want := []string{
		"inbox",
		"asks",
		"messages",
		"people",
		"subscribers",
		"documents",
		"comments",
		"credentials",
		"claims",
		"results",
		"approve",
		"p0",
	}
	if !slices.Equal(Scopes, want) {
		t.Fatalf("Scopes = %v, want %v", Scopes, want)
	}
}

func TestACredentialThatActsAsNoPersonHoldsNoScopeOfB1NorP0(t *testing.T) {
	for _, scope := range Scopes {
		t.Run(scope, func(t *testing.T) {
			marked := *BrowserActor("alice@example.com").Credential
			marked.Scopes = []string{scope}
			absent := marked
			absent.Scopes = []string{ScopeLegionStatus}

			for _, tc := range []struct {
				name       string
				credential *Credential
				want       bool
			}{
				{
					name:       "without a person",
					credential: &Credential{Scopes: []string{scope}},
					want:       false,
				},
				{
					name:       "acting as a person with the scope",
					credential: &marked,
					want:       true,
				},
				{
					name:       "acting as a person without the scope",
					credential: &absent,
					want:       false,
				},
				{
					name:       "nil credential",
					credential: nil,
					want:       false,
				},
			} {
				t.Run(tc.name, func(t *testing.T) {
					if got := tc.credential.Holds(scope); got != tc.want {
						t.Fatalf("Holds(%q) = %v, want %v", scope, got, tc.want)
					}
				})
			}
		})
	}

	t.Run("legion-status without a person", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			credential *Credential
			want       bool
		}{
			{
				name:       "with the scope",
				credential: &Credential{Scopes: []string{ScopeLegionStatus}},
				want:       true,
			},
			{
				name:       "without the scope",
				credential: &Credential{},
				want:       false,
			},
			{
				name:       "nil credential",
				credential: nil,
				want:       false,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if got := tc.credential.Holds(ScopeLegionStatus); got != tc.want {
					t.Fatalf("Holds(%q) = %v, want %v", ScopeLegionStatus, got, tc.want)
				}
			})
		}
	})
}
