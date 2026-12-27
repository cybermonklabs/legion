//go:build onemachine

package singlenodetest

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testwait"
)

func (s *scenario) installedDispatchCompose(t *testing.T, file string, arguments ...string) (string, string, error) {
	t.Helper()
	state := s.installationState(t)
	args := []string{"-n", "-u", dispatchUser, "--", "docker", "compose", "-p", state["dispatch_project"].(string), "-f", file}
	return command(nil, commandBound, "sudo", append(args, arguments...)...)
}

func (s *scenario) directRefused(t *testing.T, file, cause string) {
	t.Helper()
	stdout, stderr, err := s.installedDispatchCompose(t, file, "up", "-d", "--no-build", "--no-deps", "--force-recreate", "dispatch")
	require.NoError(t, err, "direct Compose could not create the planted configuration: %s%s", stdout, stderr)
	s.refreshDispatchID(t)
	require.True(t, testwait.Holds(readyBound, 200*time.Millisecond, func() bool {
		logs, errors, _ := command(nil, 10*time.Second, "docker", "logs", s.dispatchID)
		text := logs + errors
		c := s.dispatchContainer(t)
		return strings.Contains(text, "refused") && strings.Contains(text, cause) && (!c.State.Running || c.RestartCount > 0)
	}), "direct start bypassed %s preflight", cause)
}

func (s *scenario) directPreflight(t *testing.T) {
	state := s.installationState(t)
	file := state["dispatch_config"].(string)
	original := mustSudo(t, "cat", file)
	controls := map[string]any{}
	for _, planted := range []struct {
		name, cause string
		change      func(map[string]any)
	}{
		{"credential-mount", "/run/dispatch-nats", func(service map[string]any) {
			for _, value := range service["volumes"].([]any) {
				mount := value.(map[string]any)
				if mount["target"] == "/run/dispatch-nats" {
					mount["source"] = s.settings["ENVOY_ACCOUNT_TOKEN_DIR"]
				}
			}
		}},
		{"same-directory", "/run/envoy-listener", func(service map[string]any) {
			for _, value := range service["volumes"].([]any) {
				mount := value.(map[string]any)
				if mount["target"] == "/run/envoy-listener" {
					mount["source"] = s.dispatchDir
				}
			}
		}},
		{"unapproved-port", "browser", func(service map[string]any) {
			service["environment"].(map[string]any)["ENVOY_INSTALLATION_PUBLICATION"] = "127.0.0.1:65534"
		}},
		{"broader-bind", "browser", func(service map[string]any) {
			service["environment"].(map[string]any)["ENVOY_INSTALLATION_PUBLICATION"] = "0.0.0.0:65534"
		}},
	} {
		func() {
			defer func() {
				stdout, stderr, err := s.installedDispatchCompose(t, file, "up", "-d", "--no-build", "--no-deps", "--force-recreate", "dispatch")
				require.NoError(t, err, "%s%s", stdout, stderr)
				s.refreshDispatchID(t)
				s.waitDispatch(t)
			}()
			var config map[string]any
			require.NoError(t, json.Unmarshal([]byte(original), &config))
			planted.change(config["services"].(map[string]any)["dispatch"].(map[string]any))
			raw, err := json.Marshal(config)
			require.NoError(t, err)
			stage := filepath.Join(t.TempDir(), "direct.json")
			require.NoError(t, os.WriteFile(stage, raw, 0o600))
			path := s.stateDir + "/installation/direct-" + planted.name + ".json"
			mustSudo(t, "install", "-o", dispatchUser, "-g", dispatchUser, "-m", "0600", stage, path)
			s.directRefused(t, path, planted.cause)
			controls[planted.name] = map[string]any{"refused": true, "cause": planted.cause}
		}()
	}
	s.dispatchQuery(t, "INSERT INTO schema_migrations(version) VALUES (99999999999999)")
	func() {
		defer s.dispatchQuery(t, "DELETE FROM schema_migrations WHERE version=99999999999999")
		s.directRefused(t, file, "versions")
		stdout, stderr, err := s.installedDispatchCompose(t, file, "restart", "dispatch")
		require.NoError(t, err, "%s%s", stdout, stderr)
		require.True(t, testwait.Holds(readyBound, 200*time.Millisecond, func() bool { c := s.dispatchContainer(t); return !c.State.Running || c.RestartCount > 0 }))
	}()
	stdout, stderr, err := s.installedDispatchCompose(t, file, "up", "-d", "--no-build", "--no-deps", "--force-recreate", "dispatch")
	require.NoError(t, err, "%s%s", stdout, stderr)
	s.refreshDispatchID(t)
	s.waitDispatch(t)
	s.signInRedirect(t)
	s.evidence(t, "direct-preflight.json", map[string]any{"controls": controls, "compose_start_schema_refused": true, "compose_restart_schema_refused": true, "exact_recorded_browser_restart": true})
}
