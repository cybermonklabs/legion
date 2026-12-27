//go:build onemachine

package singlenodetest

import (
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
			require.False(t, strings.HasPrefix(key, "ENVOY_ROLE_PROJECT_ACCESS_"), "%s retained project authority", name)
		}
	}
	observed := map[string]int{}
	for _, planted := range []struct{ name, key, value string }{
		{"authority-url", "ENVOY_ROLE_PROJECT_ACCESS_URL", "http://unreachable.invalid"},
		{"authority-credential", "ENVOY_ROLE_PROJECT_ACCESS_TOKEN_FILE", "/run/envoy/token/dispatch"},
		{"authority-socket", "ENVOY_ROLE_PROJECT_ACCESS_SOCKET", "/run/envoy/project-authority/dispatch.sock"},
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
	s.evidence(t, "named-settings.json", map[string]any{"unused_database_present": true, "unused_database_forwarded": false, "authority_refusals": observed})
}
