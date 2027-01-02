package nativeclient_test

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/nativeclient"
)

func signIn(t testing.TB, owner string, binding int) (text string, answer native.TokenAnswer) {
	t.Helper()
	if owner != "" {
		owner = fmt.Sprintf(`"owner":%q,`, owner)
	}
	text = fmt.Sprintf(`{"scope":"named","read_only":false,"approve_only":false,"projects":["ACME","OPS"],%s"binding_generation":%d,"on_behalf_of":"service:builder"}`, owner, binding)
	if err := json.Unmarshal([]byte(text), &answer); err != nil {
		t.Fatalf("the sign-in's answer %s: %v", text, err)
	}
	return text, answer
}

func TestTheRightsAreThoseOfTheSignIn(t *testing.T) {
	t.Parallel()
	contexts := map[string]string{}
	for _, owner := range []string{"", "agent-7"} {
		for _, binding := range []int{0, 7} {
			text, answer := signIn(t, owner, binding)
			got, err := nativeclient.NewRights(mySession, answer)
			if err != nil {
				t.Fatalf("NewRights(%s): %v", text, err)
			}
			if want := `{"scope":` + text + `}`; got.Authority != want {
				t.Errorf("the calls state %s, want %s", got.Authority, want)
			}
			if want, err := answer.ContextID(mySession); err != nil || got.Context != want {
				t.Errorf("the context of %s is %s, want %s (%v)", text, got.Context, want, err)
			}
			if before, seen := contexts[got.Context]; seen {
				t.Errorf("%s and %s have one context", before, text)
			}
			contexts[got.Context] = text
		}
	}
}

func TestRightsNameTheirProjectsAlsoWhereNoneIsLeft(t *testing.T) {
	t.Parallel()
	for scope, want := range map[string]bool{
		native.RoleScopeNamed: true, native.RoleScopeNone: true, native.RoleScopeResults: true,
		native.RoleScopePerson: false, native.RoleScopePublic: false, native.RoleScopeAll: false,
	} {
		got, err := nativeclient.NewRights(mySession, native.TokenAnswer{Scope: scope, Projects: []string{}, OnBehalfOf: "service:builder"})
		if err != nil {
			t.Fatalf("the rights of the kind %s: %v", scope, err)
		}
		if got.NamesProjects != want {
			t.Errorf("rights of the kind %s without a project name their projects: %t, want %t", scope, got.NamesProjects, want)
		}
	}
}

func TestASignInThatStatesNoRightsGivesNone(t *testing.T) {
	t.Parallel()
	if got, err := nativeclient.NewRights(mySession, native.TokenAnswer{}); err == nil {
		t.Errorf("NewRights of an empty answer is %+v, want an error", got)
	}
}
