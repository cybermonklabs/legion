//go:build onemachine

package singlenodetest

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func (s *scenario) namedSettings(t *testing.T) {
	require.True(t, s.named)
	original := mustSudo(t, "cat", s.envFile)
	unused := parseSettings(original)["DATABASE_URL"]
	require.NotEmpty(t, unused)
	before := s.containers(t)
	for _, name := range []string{"role-service", "broker", "provision"} {
		for _, entry := range before[name].Config.Env {
			key, value, _ := strings.Cut(entry, "=")
			require.NotEqual(t, "DATABASE_URL", key, "%s received the unused standalone database setting", name)
			require.False(t, strings.Contains(value, unused), "%s received the unused standalone database address", name)
			if key == "ENVOY_ROLE_PROJECT_ACCESS_MODE" && name == "role-service" {
				require.Equal(t, "named-only", value)
			} else {
				require.False(t, strings.HasPrefix(key, "ENVOY_ROLE_PROJECT_ACCESS_"), "%s retained project authority", name)
			}
		}
	}
	require.Equal(t, map[string]string{"ENVOY_ROLE_PROJECT_ACCESS_MODE": "named-only"}, before["role-service"].projectAccess())
	observed := map[string]int{}
	for _, planted := range []struct{ name, key, value string }{
		{"authority-url", "ENVOY_ROLE_PROJECT_ACCESS_URL", "http://unreachable.invalid"},
		{"authority-credential", "ENVOY_ROLE_PROJECT_ACCESS_TOKEN_FILE", "/run/envoy/token/dispatch"},
		{"authority-socket", "ENVOY_ROLE_PROJECT_ACCESS_SOCKET", "/run/envoy/project-authority/dispatch.sock"},
		{"authority-proxy", "ENVOY_ROLE_PROJECT_ACCESS_PROXY_URL", "socks5h://127.0.0.1:1055"},
		{"dispatch-identity", "ENVOY_DISPATCH_DATA_VOLUME", s.project + "-forbidden-dispatch"},
	} {
		func() {
			defer s.restoreEnvironment(t, original)
			s.writeEnvironment(t, s.envFile, map[string]string{planted.key: planted.value})
			stdout, stderr, err := s.lifecycle(commandBound, "start")
			require.Error(t, err, "named-only accepted %s", planted.name)
			require.Contains(t, stdout+stderr, planted.key)
			require.NotContains(t, stdout+stderr, unused, "refusal disclosed an unused database secret")
			for _, name := range []string{"role-service", "broker", "listener"} {
				require.Equal(t, before[name].State.StartedAt, s.containers(t)[name].State.StartedAt)
			}
			observed[planted.name] = exitCode(err)
		}()
	}
	for _, planted := range []struct{ key, value string }{
		{"ENVOY_ROLE_PROJECT_ACCESS_URL", "http://unreachable.invalid"},
		{"ENVOY_ROLE_PROJECT_ACCESS_TOKEN_FILE", "/run/envoy/token/dispatch"},
		{"ENVOY_ROLE_PROJECT_ACCESS_SOCKET", "/run/envoy/project-authority/dispatch.sock"},
		{"ENVOY_ROLE_PROJECT_ACCESS_PROXY_URL", "socks5h://127.0.0.1:1055"},
		{"ENVOY_ROLE_PROJECT_ACCESS_OTHER", "forbidden"},
		{"ENVOY_ROLE_PROJECT_ACCESS_URL", ""},
		{"ENVOY_ROLE_PROJECT_ACCESS_TOKEN_FILE", ""},
		{"ENVOY_ROLE_PROJECT_ACCESS_SOCKET", ""},
		{"ENVOY_ROLE_PROJECT_ACCESS_PROXY_URL", ""},
		{"ENVOY_ROLE_PROJECT_ACCESS_OTHER", ""},
		{"ENVOY_ROLE_PROJECT_ACCESS_MODE", "public"},
		{"ENVOY_ROLE_PROJECT_ACCESS_MODE", ""},
	} {
		override, err := json.Marshal(map[string]any{"services": map[string]any{"role-service": map[string]any{
			"environment": map[string]string{planted.key: planted.value},
		}}})
		require.NoError(t, err)
		path := s.protectedFile(t, "named-authority-override.json", override, "0644")
		stdout, stderr, err := s.lifecycle(commandBound, "start", "--override-file", path)
		require.Error(t, err, "named-only accepted override %s=%s", planted.key, planted.value)
		require.Contains(t, stdout+stderr, planted.key)
		require.NotContains(t, stdout+stderr, unused)
		for _, name := range []string{"role-service", "broker", "listener"} {
			require.Equal(t, before[name].State.StartedAt, s.containers(t)[name].State.StartedAt)
		}
		observed["override-"+planted.key+"="+planted.value] = exitCode(err)
	}
	s.evidence(t, "named-settings.json", map[string]any{"unused_database_present": true, "unused_database_forwarded": false, "authority_refusals": observed})
}
