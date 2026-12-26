package server

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/listenerwire/native"
)

func settingsEnvironment(extra ...string) []string {
	return append([]string{"NATS_URLS=nats://127.0.0.1:4222", "NATS_SERVICE_TOKEN_FILE=/run/role/token"}, extra...)
}

func TestSettingsKeepMissingAuthorityNotReadyRatherThanExit(t *testing.T) {
	values, err := ReadSettings(settingsEnvironment())
	if err != nil {
		t.Fatal(err)
	}
	if values.GenerationObject != "" || values.Listen != ":9040" {
		t.Fatalf("settings = %+v", values)
	}
}

func TestSettingsRefuseAlternateCredentialsAndSetupControls(t *testing.T) {
	for _, setting := range []string{
		"NATS_NKEY_SEED=not-printed", "NATS_NKEY_SEED_FILE=/secret", "NATS_SERVICE_GOOGLE_AUDIENCE=audience",
		"STORAGE_EMULATOR_HOST=http://localhost:9000", "ENVOY_ROLE_SETUP_MODE=true", "ENVOY_ROLE_FIRST_USE_MOVES=true",
		"ENVOY_ROLE_GENERATION_OBJECT=file:///tmp/authority", "NATS_URLS=nats://user:secret@localhost:4222",
		"ENVOY_ROLE_LISTEN_ADDR=:0", "ENVOY_ROLE_TRUSTED_SCOPES=[{}]",
	} {
		t.Run(strings.SplitN(setting, "=", 2)[0], func(t *testing.T) {
			if _, err := ReadSettings(settingsEnvironment(setting)); err == nil {
				t.Fatalf("accepted forbidden setting %s", strings.SplitN(setting, "=", 2)[0])
			}
		})
	}
}

func TestTrustedScopesAuthenticateOnlyConfiguredExactIdentity(t *testing.T) {
	const table = `[{"kind":"dispatch","identity":"dispatch-a","scope":{"scope":"all","read_only":false,"approve_only":false,"projects":[],"owner":"","binding_generation":0}}]`
	values, err := ReadSettings(settingsEnvironment("ENVOY_ROLE_TRUSTED_SCOPES=" + table))
	if err != nil {
		t.Fatal(err)
	}
	caller := native.RoleServiceCaller{Kind: "dispatch", Identity: "dispatch-a"}
	scope := native.CanonicalScope{Scope: "all", Projects: []string{}}
	authority := native.RoleRequestAuthority{Scope: &scope}
	if _, err := native.ValidateRoleAuthority(caller, authority, values.trustedScope(caller)); err != nil {
		t.Fatal(err)
	}
	caller.Identity = "dispatch-b"
	if _, err := native.ValidateRoleAuthority(caller, authority, values.trustedScope(caller)); err == nil {
		t.Fatal("a foreign identity inherited dispatch-a's authority")
	}
	for _, bad := range []string{
		`[{"kind":"session","identity":"ses_a","scope":{"scope":"all","projects":[]}}]`,
		`[{"kind":"dispatch","identity":"a","scope":{"scope":"all","projects":[],"unknown":true}}]`,
		table[:len(table)-1] + "," + table[1:],
		`[{"kind":"dispatch","kind":"daemon","identity":"a","scope":{"scope":"all","projects":[]}}]`,
	} {
		if _, err := ReadSettings(settingsEnvironment("ENVOY_ROLE_TRUSTED_SCOPES=" + bad)); err == nil {
			t.Fatal("accepted an ambiguous or untrusted scope table")
		}
	}
}
