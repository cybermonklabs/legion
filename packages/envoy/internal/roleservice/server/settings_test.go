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

func TestSettingsProjectAccessRequiresPairedHTTPAuthority(t *testing.T) {
	const urlSetting = "ENVOY_ROLE_PROJECT_ACCESS_URL"
	const fileSetting = "ENVOY_ROLE_PROJECT_ACCESS_TOKEN_FILE"
	values, err := ReadSettings(settingsEnvironment(
		urlSetting+"= https://dispatch.example/base/// ",
		fileSetting+"= /run/role/project-access-token ",
	))
	if err != nil {
		t.Fatal(err)
	}
	if values.ProjectAccessURL != "https://dispatch.example/base" || values.ProjectAccessTokenFile != "/run/role/project-access-token" {
		t.Fatalf("project access settings = %q, %q", values.ProjectAccessURL, values.ProjectAccessTokenFile)
	}
	for _, extra := range [][]string{
		{urlSetting + "=https://dispatch.example"},
		{fileSetting + "=/run/role/project-access-token"},
		{urlSetting + "=https://dispatch.example", fileSetting + "= "},
		{urlSetting + "= ", fileSetting + "=/run/role/project-access-token"},
	} {
		if _, err := ReadSettings(settingsEnvironment(extra...)); err == nil || !strings.Contains(err.Error(), urlSetting) || !strings.Contains(err.Error(), fileSetting) {
			t.Fatalf("unpaired settings accepted or not named: %v", err)
		}
	}
	for _, bad := range []string{
		"dispatch.example", "file:///run/authority", "ftp://dispatch.example", "https:///membership",
		"https://user:do-not-print@dispatch.example", "https://dispatch.example?token=do-not-print",
		"https://dispatch.example#fragment", "https://dispatch.example:\n80",
	} {
		_, err := ReadSettings(settingsEnvironment(urlSetting+"="+bad, fileSetting+"=/run/role/project-access-token"))
		if err == nil || !strings.Contains(err.Error(), urlSetting) {
			t.Fatalf("invalid project authority was not refused: %v", err)
		}
		if strings.Contains(err.Error(), "do-not-print") {
			t.Fatal("invalid project authority leaked credentials")
		}
	}
}

func TestSettingsProjectAccessTransport(t *testing.T) {
	const authority = "ENVOY_ROLE_PROJECT_ACCESS_URL=https://dispatch.example"
	const token = "ENVOY_ROLE_PROJECT_ACCESS_TOKEN_FILE=/run/role/dispatch"
	const socket = "ENVOY_ROLE_PROJECT_ACCESS_SOCKET"
	const proxy = "ENVOY_ROLE_PROJECT_ACCESS_PROXY_URL"
	for _, row := range []struct {
		name       string
		extra      []string
		wantSocket string
		wantProxy  string
	}{
		{"direct", nil, "", ""},
		{"socket", []string{socket + "=/run/dispatch/public.sock"}, "/run/dispatch/public.sock", ""},
		{"proxy", []string{proxy + "=socks5h://127.0.0.1:1055"}, "", "socks5h://127.0.0.1:1055"},
		{"socks5", []string{proxy + "=socks5://localhost:1080"}, "", "socks5://localhost:1080"},
	} {
		t.Run(row.name, func(t *testing.T) {
			values, err := ReadSettings(settingsEnvironment(append([]string{authority, token}, row.extra...)...))
			if err != nil {
				t.Fatal(err)
			}
			if values.ProjectAccessSocket != row.wantSocket || values.ProjectAccessProxyURL != row.wantProxy {
				t.Fatalf("transport settings = %q, %q", values.ProjectAccessSocket, values.ProjectAccessProxyURL)
			}
		})
	}
	for _, extra := range [][]string{
		{socket + "=/run/dispatch/public.sock"},
		{proxy + "=socks5h://127.0.0.1:1055"},
		{authority, socket + "=/run/dispatch/public.sock"},
		{token, proxy + "=socks5h://127.0.0.1:1055"},
		{authority, token, socket + "="},
		{authority, token, proxy + "="},
		{authority, token, socket + "=relative/public.sock"},
		{authority, token, socket + "=/run/dispatch/public.sock", proxy + "=socks5h://127.0.0.1:1055"},
		{authority, token, proxy + "=http://127.0.0.1:1055"},
		{authority, token, proxy + "=socks5h://"},
		{authority, token, proxy + "=socks5h://127.0.0.1"},
		{authority, token, proxy + "=socks5h://127.0.0.1:0"},
		{authority, token, proxy + "=socks5h://127.0.0.1:65536"},
		{authority, token, proxy + "=socks5h://127.0.0.1:1055/path"},
		{authority, token, proxy + "=socks5h://127.0.0.1:1055?secret=do-not-print"},
		{authority, token, proxy + "=socks5h://127.0.0.1:1055#fragment"},
		{authority, token, proxy + "=socks5h://user:do-not-print@127.0.0.1:1055"},
		{"ENVOY_ROLE_PROJECT_ACCESS_URL=https://dispatch.example:0", token},
		{"ENVOY_ROLE_PROJECT_ACCESS_MODE=named-only"},
	} {
		if _, err := ReadSettings(settingsEnvironment(extra...)); err == nil || strings.Contains(err.Error(), "do-not-print") {
			t.Fatalf("invalid transport configuration = %v", err)
		}
	}
}
