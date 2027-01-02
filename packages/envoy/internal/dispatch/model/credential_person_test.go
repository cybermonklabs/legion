package model

import "testing"

func TestIsPersonIsThePersonsOwnCredentialAlone(t *testing.T) {
	t.Parallel()
	personScoped := &Credential{Scopes: []string{ScopePerson, ScopeApprove}}
	pod := *personScoped
	pod.PersonPod = true
	for _, c := range []struct {
		name       string
		credential *Credential
		want       bool
	}{
		{"a browser's cookie", &Credential{Scopes: Scopes}, true},
		{"a person-scoped token", personScoped, true},
		{"a person's pod's token", &pod, false},
		{"an agent's token", &Credential{Scopes: []string{ScopeP0}}, false},
		{"no credential", nil, false},
	} {
		if got := c.credential.IsPerson(); got != c.want {
			t.Errorf("IsPerson of %s = %t, want %t", c.name, got, c.want)
		}
	}
}
