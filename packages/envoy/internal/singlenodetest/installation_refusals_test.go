//go:build onemachine

package singlenodetest

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func (s *scenario) unrecordedSetup(t *testing.T) {
	t.Helper()
	volume := s.config.Volumes["nats-data"].Name
	require.NotEmpty(t, volume)
	mustDocker(t, "volume", "create", "--label", "legion-e2e-run="+s.project, volume)
	id := strings.TrimSpace(mustDocker(t, "create", "--label", "com.docker.compose.project="+s.project,
		"--label", "com.docker.compose.service=earlier-setup", "--label", "com.docker.compose.project.config_files=/earlier/single-node.compose.yml",
		"--mount", "type=volume,source="+volume+",target=/retained", "--user", "0", "--entrypoint", "/bin/sh", s.envoyImage, "-c", "printf retained >/retained/proof; exec sleep 600"))
	defer mustDocker(t, "volume", "rm", volume)
	defer func() {
		if id != "" {
			mustDocker(t, "rm", "-f", id)
		}
	}()
	mustDocker(t, "start", id)
	before := mustDocker(t, "inspect", "-f", "{{.State.StartedAt}}", id)
	observed := map[string]any{}
	for _, control := range []string{"container-and-volume", "volume-only"} {
		stdout, stderr, err := s.lifecycle(commandBound, "install", "--retained-generation", "0")
		require.Error(t, err, "install reused an unrecorded setup: %s%s", stdout, stderr)
		require.Contains(t, stdout+stderr, "single-node.sh did not start")
		if control == "container-and-volume" {
			require.Equal(t, before, mustDocker(t, "inspect", "-f", "{{.State.StartedAt}}", id))
			require.Equal(t, "retained", mustDocker(t, "exec", id, "cat", "/retained/proof"))
		}
		mustDocker(t, "volume", "inspect", volume)
		_, _, journalErr := command(nil, commandBound, "sudo", "-n", "test", "-e", s.stateDir+"/installation/journal.json")
		require.Error(t, journalErr, "refused installation wrote its journal")
		if s.dispatchData != "" {
			_, _, identityErr := command(nil, commandBound, "docker", "volume", "inspect", s.dispatchData)
			require.Error(t, identityErr, "refused installation created a Dispatch identity")
		}
		containers := strings.Fields(mustDocker(t, "ps", "-aq", "--no-trunc", "--filter", "label=com.docker.compose.project="+s.project))
		if control == "container-and-volume" {
			require.Equal(t, []string{id}, containers, "refusal started init or another setup container")
			mustDocker(t, "rm", "-f", id)
			id = ""
		} else {
			require.Empty(t, containers, "volume-only refusal started init or another setup container")
		}
		observed[control] = map[string]any{"exit": exitCode(err), "refusal": stdout + stderr, "volume_preserved": true, "no_journal_or_up": true}
	}
	s.unrecordedProof = observed
}

func (s *scenario) legacyProxyImage(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	wrapper := "#!/bin/sh\nunset DISPATCH_TRUSTED_PROXY_RANGES\nexec /usr/local/bin/envoy-dispatch-real \"$@\"\n"
	require.NoError(t, os.WriteFile(filepath.Join(dir, "dispatch"), []byte(wrapper), 0o755))
	dockerfile := "FROM " + s.envoyImage + "\nUSER root\nRUN mv /usr/local/bin/envoy-dispatch /usr/local/bin/envoy-dispatch-real\nCOPY --chmod=755 dispatch /usr/local/bin/envoy-dispatch\nUSER envoy\n"
	require.NoError(t, os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte(dockerfile), 0o644))
	tag := fmt.Sprintf("%040x", time.Now().UnixNano())
	mustDocker(t, "build", "--network", "none", "-t", envoyRepository+":"+tag, dir)
	t.Cleanup(func() { _, _, _ = command(nil, commandBound, "docker", "image", "rm", envoyRepository+":"+tag) })
	return tag
}

func (s *scenario) refusedAdoptionInputs(t *testing.T) {
	t.Helper()
	before := s.dispatchContainer(t)
	identity := s.identityDigest(t)
	restartLegacy := func(extra string) {
		args := []string{"compose", "-p", s.project + "-dispatch", "--env-file", s.legacyEnv}
		for _, file := range s.legacyFiles {
			args = append(args, "-f", file)
		}
		if extra != "" {
			args = append(args, "-f", extra)
		}
		stdout, stderr, err := command(nil, commandBound, "sudo", append([]string{"-n", "-u", dispatchUser, "--", "docker"}, append(args, "up", "-d", "--no-build", "--pull", "never", "--no-deps", "--force-recreate", "dispatch")...)...)
		require.NoError(t, err, "legacy Dispatch fixture: %s%s", stdout, stderr)
		s.refreshDispatchID(t)
		s.waitDispatch(t)
	}
	updater := strings.TrimSpace(s.operatorCommand(t, "systemctl", "--user", "show", s.updaterUnit, "--property=ActiveState", "--value"))
	observations := map[string]any{}
	refuse := func(name, cause string, args ...string) {
		t.Helper()
		stdout, stderr, err := s.lifecycle(commandBound, "adopt", args...)
		require.Error(t, err, "adoption accepted %s: %s%s", name, stdout, stderr)
		require.Contains(t, stdout+stderr, cause, "%s refused for an unrelated reason", name)
		current := s.dispatchContainer(t)
		require.True(t, current.State.Running)
		require.Equal(t, before.State.StartedAt, current.State.StartedAt, "%s stopped the original Dispatch", name)
		require.Equal(t, identity, s.identityDigest(t))
		require.Equal(t, updater, strings.TrimSpace(s.operatorCommand(t, "systemctl", "--user", "show", s.updaterUnit, "--property=ActiveState", "--value")))
		observations[name] = map[string]any{"exit": exitCode(err), "cause": cause, "service_preserved": true, "updater_preserved": true}
	}
	for _, planted := range []struct {
		name, cause string
		environment map[string]string
		image       string
		running     bool
	}{
		{"issuer-conflict", "already gives the name machine another value", map[string]string{"DISPATCH_OIDC_ISSUER": "machine=https://legacy.invalid"}, "", true},
		{"unnamed-issuer", "one unnamed issuer", map[string]string{"DISPATCH_OIDC_ISSUER": "https://legacy.invalid", "DISPATCH_OIDC_ISSUER_SOCKETS": "", "DISPATCH_ACCESS_ACCOUNTS": ""}, "", true},
		{"audience-conflict", "another audience than envoy-dispatch", map[string]string{"DISPATCH_OIDC_AUDIENCE": "legacy-audience"}, "", true},
		{"running-config-mismatch", "the running Dispatch has another DISPATCH_TRUSTED_PROXY_RANGES", map[string]string{"DISPATCH_TRUSTED_PROXY_RANGES": "100.64.0.0/10"}, "", false},
		{"image-dependent-proxies", "adoption would change Dispatch's DISPATCH_TRUSTED_PROXY_RANGES", map[string]string{"DISPATCH_TRUSTED_PROXY_RANGES": "${ENVOY_DISPATCH_IMAGE_TAG:+0.0.0.0/1,}100.64.7.0/24"}, "", true},
		{"unsafe-proxies", "DISPATCH_TRUSTED_PROXY_RANGES: invalid", map[string]string{"DISPATCH_TRUSTED_PROXY_RANGES": "0.0.0.0/0"}, envoyRepository + ":" + s.legacyProxyImage(t), true},
		{"changed-hub", "must already use this setup's hub", map[string]string{"NATS_URLS": "nats://127.0.0.1:65534"}, "", true},
		{"changed-listener", "must already use this setup's hub", map[string]string{"ENVOY_URL": "http://127.0.0.1:65534"}, "", true},
		{"unprotected-origin", "no TLS and no tailnet", map[string]string{"DISPATCH_SERVER_URL": "http://public.example"}, "", true},
	} {
		func() {
			service := map[string]any{"environment": planted.environment}
			if planted.image != "" {
				service["image"] = planted.image
			}
			raw, err := json.Marshal(map[string]any{"services": map[string]any{"dispatch": service}})
			require.NoError(t, err)
			path := s.protectedFile(t, planted.name+".json", raw, "0644")
			if planted.running {
				restartLegacy(path)
				before = s.dispatchContainer(t)
				defer func() { restartLegacy(""); before = s.dispatchContainer(t) }()
			}
			refuse(planted.name, planted.cause, append(append([]string{}, s.adoptArguments...), "--dispatch-file", path)...)
		}()
	}
	s.dispatchQuery(t, "INSERT INTO schema_migrations(version) VALUES (99999999999999)")
	func() {
		defer s.dispatchQuery(t, "DELETE FROM schema_migrations WHERE version=99999999999999")
		refuse("missing-migration", "99999999999999", s.adoptArguments...)
	}()
	func() {
		path := s.stateDir + "/installation/state.json"
		moved := path + ".held"
		mustSudo(t, "mv", path, moved)
		defer mustSudo(t, "mv", moved, path)
		refuse("unidentified-state", "single-node.sh did not start", s.adoptArguments...)
	}()
	func() {
		path := s.stateDir + "/installation/state.json"
		moved := path + ".held"
		mustSudo(t, "mv", path, moved)
		defer func() { mustSudo(t, "rm", "-f", path); mustSudo(t, "mv", moved, path) }()
		stage := s.protectedFile(t, "malformed-state.json", []byte("{"), "0644")
		mustSudo(t, "install", "-o", dispatchUser, "-g", dispatchUser, "-m", "0600", stage, path)
		refuse("unreadable-state", "Expecting property name", s.adoptArguments...)
	}()
	for _, planted := range []struct {
		name, cause string
		service     map[string]any
	}{
		{"unrepresentable-network", "keeps a Dispatch on the host's network", map[string]any{"network_mode": "none"}},
		{"unverified-identity", "/home/envoy/.local/share/dispatch", map[string]any{"volumes": []map[string]any{{"type": "bind", "source": s.stateDir, "target": "/home/envoy/.local/share/dispatch"}}}},
	} {
		raw, err := json.Marshal(map[string]any{"services": map[string]any{"dispatch": planted.service}})
		require.NoError(t, err)
		path := s.protectedFile(t, planted.name+".json", raw, "0644")
		refuse(planted.name, planted.cause, append(append([]string{}, s.adoptArguments...), "--dispatch-file", path)...)
	}
	for _, dir := range []string{s.settings["DISPATCH_PROJECT_VISIBILITY_SOCKET_DIR"], s.settings["ENVOY_ISSUER_PUBLIC_SOCKET_DIR"]} {
		func() {
			mode := strings.TrimSpace(mustSudo(t, "stat", "-c", "%a", dir))
			defer mustSudo(t, "chmod", mode, dir)
			mustSudo(t, "chmod", "2770", dir)
			refuse("unsafe-"+filepath.Base(dir), dir, s.adoptArguments...)
		}()
	}
	s.evidence(t, "adoption-input-refusals.json", observations)
}
