//go:build onemachine

package singlenodetest

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testwait"
)

func (s *scenario) writeEnvironment(t *testing.T, path string, additions map[string]string) {
	t.Helper()
	text := mustSudo(t, "cat", path)
	settings := parseSettings(text)
	for name, value := range additions {
		settings[name] = value
	}
	names := make([]string, 0, len(settings))
	for name := range settings {
		names = append(names, name)
	}
	slices.Sort(names)
	var output strings.Builder
	for _, name := range names {
		require.NotContains(t, settings[name], "\n")
		fmt.Fprintf(&output, "%s=%s\n", name, settings[name])
	}
	stage := filepath.Join(t.TempDir(), "environment")
	require.NoError(t, os.WriteFile(stage, []byte(output.String()), 0o600))
	mustSudo(t, "install", "-o", dispatchUser, "-g", dispatchUser, "-m", "0640", stage, path)
}

func (s *scenario) preparePublicInstallation(t *testing.T) {
	t.Helper()
	socket := strings.TrimPrefix(os.Getenv("DOCKER_HOST"), "unix://")
	if socket == "" {
		socket = "/var/run/docker.sock"
	}
	info, err := os.Stat(socket)
	require.NoError(t, err)
	gid := strconv.FormatUint(uint64(info.Sys().(*syscall.Stat_t).Gid), 10)
	mustSudo(t, "usermod", "-a", "-G", gid, dispatchUser)
	if s.named {
		s.writeEnvironment(t, s.envFile, map[string]string{"DATABASE_URL": "postgres://unused:" + word(t) + "@127.0.0.1:1/standalone?sslmode=disable"})
		return
	}
	pgImage := os.Getenv("ONEMACHINE_POSTGRES_IMAGE")
	require.True(t, strings.HasPrefix(pgImage, ciRepository+"@sha256:"))
	s.dispatchPass = word(t) + word(t) + word(t) + word(t)
	s.dispatchAuth = word(t) + word(t) + word(t) + word(t)
	s.dispatchData = s.project + "-dispatch-identity"
	s.fixtureNetwork = s.project + "_envoy"
	mustDocker(t, "network", "create", "--label", "legion-e2e-run="+s.project, s.fixtureNetwork)
	s.externalNetwork = true
	s.override = s.protectedFile(t, "network.override.json", []byte(`{"networks":{"envoy":{"external":true,"name":"`+s.fixtureNetwork+`"}}}`), "0644")
	stage := filepath.Join(t.TempDir(), "postgres.env")
	require.NoError(t, os.WriteFile(stage, []byte("POSTGRES_PASSWORD="+s.dispatchPass+"\nPOSTGRES_DB=dispatch_scenario\nPOSTGRES_HOST_AUTH_METHOD=scram-sha-256\n"), 0o600))
	args := []string{"run", "-d", "--name", s.project + "-dispatch-postgres", "--label", "legion-e2e-run=" + s.project,
		"--restart", "unless-stopped", "--cpus", "2", "--memory", "2g", "--shm-size", "1g", "--env-file", stage}
	address := ""
	if s.host {
		args = append(args, "--publish", "127.0.0.1:"+freePort(t)+":5432")
	} else {
		args = append(args, "--network", s.fixtureNetwork, "--network-alias", "dispatch-postgres")
		address = "dispatch-postgres:5432"
	}
	args = append(args, pgImage, "postgres", "-c", "shared_preload_libraries=pg_textsearch", "-c", "pg_textsearch.compress_segments=off")
	s.dispatchPG = strings.TrimSpace(mustDocker(t, args...))
	t.Cleanup(func() {
		_, _, _ = command(nil, commandBound, "docker", "rm", "-f", "-v", s.dispatchPG)
		_, _, _ = command(nil, commandBound, "docker", "volume", "rm", s.dispatchData)
		if s.externalNetwork {
			_, _, _ = command(nil, commandBound, "docker", "network", "rm", s.project+"_envoy")
		}
	})
	require.True(t, testwait.Holds(readyBound, time.Second, func() bool {
		_, _, err := command(nil, 10*time.Second, "docker", "exec", s.dispatchPG, "pg_isready", "-h", "127.0.0.1", "-U", "postgres", "-d", "dispatch_scenario")
		return err == nil
	}), "external Dispatch database did not become ready")
	if s.host {
		address = "127.0.0.1:" + strings.TrimSpace(mustDocker(t, "inspect", "-f", "{{(index (index .NetworkSettings.Ports \"5432/tcp\") 0).HostPort}}", s.dispatchPG))
		host := "100.64.99.13"
		mustSudo(t, "ip", "address", "add", host+"/32", "dev", "lo")
		t.Cleanup(func() {
			_, _, _ = command(nil, commandBound, "sudo", "-n", "ip", "address", "del", host+"/32", "dev", "lo")
		})
		s.dispatchURL = "http://" + host + ":" + freePort(t)
	} else {
		s.dispatchURL = "http://127.0.0.1:910"
		s.authorityFile = s.composeDir + "/single-node.dispatch.compose.yml"
	}
	settings := map[string]string{
		"DATABASE_URL":               "postgres://postgres:" + s.dispatchPass + "@" + address + "/dispatch_scenario?sslmode=disable",
		"DISPATCH_AGENT_TOKEN":       s.dispatchAuth,
		"DISPATCH_SERVER_URL":        s.dispatchURL,
		"DISPATCH_INSECURE_COOKIE":   "1",
		"ENVOY_DISPATCH_DATA_VOLUME": s.dispatchData,
		"DISPATCH_ACCESS_ACCOUNTS":   "system:serviceaccount:envoy:dispatch=machine",
	}
	if !s.host {
		settings["ENVOY_DISPATCH_PORT"] = "910"
	}
	s.writeEnvironment(t, s.envFile, settings)
	s.browserIssuer(t)
}

func (s *scenario) lifecycle(bound time.Duration, operation string, extra ...string) (string, string, error) {
	uid := s.settings["ENVOY_DISPATCH_OPERATOR_UID"]
	args := []string{"-n", "-u", dispatchUser, "--", "env", "PG_DUMP_IMAGE=" + os.Getenv("ONEMACHINE_POSTGRES_IMAGE"), "XDG_RUNTIME_DIR=/run/user/" + uid, "DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/" + uid + "/bus", s.composeDir + "/single-node.sh", operation, "--env-file", s.envFile, "--project", s.project}
	if s.override != "" {
		args = append(args, "--override-file", s.override)
	}
	return command(nil, bound, "sudo", append(args, extra...)...)
}

func (s *scenario) startInstalled(t *testing.T) {
	t.Helper()
	if s.host {
		s.startLegacyHost(t)
		return
	}
	s.unrecordedSetup(t)
	stdout, stderr, err := s.installCore(t)
	require.NoError(t, err, "copied release install: %s%s", stdout, stderr)
	s.recordFirstProvision(t)
	s.useInstalledBase(t)
	stdout, stderr, err = s.lifecycle(upBound, "start")
	require.NoError(t, err, "copied release start: %s%s", stdout, stderr)
	s.evidence(t, "installed-start.json", map[string]any{"install": "single-node.sh install", "start": "single-node.sh start", "output": stdout + stderr, "first_provision_logs": s.firstProvision, "selector_omitted": !s.named})
}

func (s *scenario) recordFirstProvision(t *testing.T) {
	t.Helper()
	id := s.containers(t)["provision"].ID
	require.NotEmpty(t, id, "first install created no provision container")
	require.Equal(t, "0", strings.TrimSpace(mustDocker(t, "inspect", "-f", "{{.State.ExitCode}}", id)), "first-install provisioning did not complete")
	stdout, stderr, err := command(nil, commandBound, "docker", "logs", id)
	require.NoError(t, err)
	s.firstProvision = stdout + stderr
	t.Logf("first-install canonical provisioning output:\n%s", s.firstProvision)
	state := json.RawMessage(mustDocker(t, "inspect", "-f", "{{json .State}}", id))
	s.firstProvisionState = state
	s.evidence(t, "first-install-provision.json", map[string]any{"container": id, "state": state, "logs": s.firstProvision})
}

func (s *scenario) startLegacyHost(t *testing.T) {
	t.Helper()
	additions := parseSettings(mustSudo(t, "cat", s.envFile))
	for _, key := range []string{"DATABASE_URL", "DISPATCH_AGENT_TOKEN", "DISPATCH_SERVER_URL", "DISPATCH_INSECURE_COOKIE", "ENVOY_DISPATCH_DATA_VOLUME", "DISPATCH_ACCESS_ACCOUNTS"} {
		delete(additions, key)
	}
	additions["ENVOY_PROJECT_ACCESS_MODE"] = "named-only"
	var preEnvironment strings.Builder
	for key, value := range additions {
		fmt.Fprintf(&preEnvironment, "%s=%s\n", key, value)
	}
	publicEnvironment := mustSudo(t, "cat", s.envFile)
	stage := filepath.Join(t.TempDir(), "named-only.env")
	require.NoError(t, os.WriteFile(stage, []byte(preEnvironment.String()), 0o600))
	mustSudo(t, "install", "-o", "root", "-g", dispatchUser, "-m", "0640", stage, s.envFile)
	s.unrecordedSetup(t)
	stdout, stderr, err := s.installCore(t)
	require.NoError(t, err, "existing named-only Envoy installation: %s%s", stdout, stderr)
	s.recordFirstProvision(t)
	stdout, stderr, err = s.lifecycle(upBound, "start")
	require.NoError(t, err, "existing Envoy start: %s%s", stdout, stderr)
	require.NoError(t, os.WriteFile(stage, []byte(publicEnvironment), 0o600))
	mustSudo(t, "install", "-o", "root", "-g", dispatchUser, "-m", "0640", stage, s.envFile)
	s.ids = map[string]string{}
	for name, c := range s.containers(t) {
		s.ids[name] = c.ID
	}
	browser, err := url.Parse(s.dispatchURL)
	require.NoError(t, err)
	port := browser.Port()
	legacyEnv := s.envFile
	s.writeEnvironment(t, legacyEnv, map[string]string{
		"DISPATCH_PORT": port, "DISPATCH_LISTEN_HOST": browser.Hostname(),
		"NATS_URLS": "nats://127.0.0.1:" + s.published(t, "nats", "4222/tcp"),
		"ENVOY_URL": s.listenerURL(t, ""),
	})
	legacyFile := s.composeDir + "/dispatch.compose.yml"
	legacyExtra := s.protectedFile(t, "legacy-production.json", []byte(`{"services":{"dispatch":{"environment":{"DISPATCH_OIDC_ISSUER":"machine=http://issuer:8080","DISPATCH_OIDC_AUDIENCE":"envoy-dispatch","DISPATCH_ACCESS_ACCOUNTS":"system:serviceaccount:envoy:dispatch=machine","DISPATCH_OIDC_ISSUER_SOCKETS":"machine=/run/envoy/issuer-public/issuer.sock"},"volumes":[{"type":"bind","source":"`+s.settings["ENVOY_ISSUER_PUBLIC_SOCKET_DIR"]+`","target":"/run/envoy/issuer-public","read_only":true,"bind":{"create_host_path":false}}],"group_add":["`+s.settings["ENVOY_ISSUER_PUBLIC_GID"]+`"]}}}`), "0644")
	stdout, stderr, err = command(nil, upBound, "sudo", "-n", "-u", dispatchUser, "--", "docker", "compose", "-p", s.project+"-dispatch",
		"-f", legacyFile, "-f", legacyExtra, "--env-file", legacyEnv, "up", "-d", "--no-build", "--pull", "never")
	require.NoError(t, err, "existing host Dispatch start: %s%s", stdout, stderr)
	s.dispatchID = strings.TrimSpace(mustDocker(t, "ps", "-aq", "--filter", "label=com.docker.compose.project="+s.project+"-dispatch", "--filter", "label=com.docker.compose.service=dispatch"))
	require.NotEmpty(t, s.dispatchID)
	s.waitDispatch(t)
	before := s.dispatchContainer(t)
	require.Equal(t, "host", before.HostConfig.NetworkMode)
	approval, err := json.Marshal(map[string]any{"installation": s.project + "-dispatch", "browser_host": browser.Hostname(), "browser_port": integer(t, port), "image": s.imageTag(t)})
	require.NoError(t, err)
	approvalFile := s.protectedFile(t, "adoption-approval.json", approval, "0644")
	rootApproval := s.binDir + "/adoption-approval.json"
	mustSudo(t, "install", "-o", "root", "-g", "root", "-m", "0644", approvalFile, rootApproval)
	approvalFile = rootApproval
	s.adoptionRefusals(t, legacyEnv, legacyFile, legacyExtra, approvalFile)
	s.authorityFile = s.composeDir + "/single-node.host-authority.compose.yml"
	oldOverride := s.override
	s.override = ""
	resolved, resolveErr, err := s.composeRun(commandBound, "config", "--format", "json")
	require.NoError(t, err, "host authority config: %s", resolveErr)
	require.NoError(t, json.Unmarshal([]byte(resolved), &s.config))
	s.override = oldOverride
	s.writeOverride(t)
	updater := s.installUpdater(t, s.updaterEnabled)
	s.updaterUnit = updater
	s.legacyEnv, s.legacyFiles = legacyEnv, []string{legacyFile, legacyExtra}
	s.adoptArguments = []string{"--dispatch-project", s.project + "-dispatch", "--dispatch-env-file", legacyEnv,
		"--dispatch-file", legacyFile, "--dispatch-file", legacyExtra, "--approval-file", approvalFile, "--updater-unit", updater}
	s.refusedAdoptionInputs(t)
	s.serializeAdoption(t)
	s.adoptionFaults(t)
	process := s.startLifecycleAt(t, "adopt", "committed", s.adoptArguments...)
	process.stoppedAt(t, "committed")
	require.Equal(t, true, s.journal(t)["next"].(map[string]any)["state"].(map[string]any)["committed"])
	process.kill(t)
	stdout, stderr, err = s.lifecycle(upBound, "recover")
	require.NoError(t, err, "committed host adoption before updater resume: %s%s", stdout, stderr)
	s.useInstalledBase(t)
	s.settings = parseSettings(mustSudo(t, "cat", s.envFile))
	s.dispatchID = strings.TrimSpace(mustDocker(t, "ps", "-aq", "--filter", "label=com.docker.compose.project="+s.project+"-dispatch", "--filter", "label=com.docker.compose.service=dispatch"))
	s.waitDispatch(t)
	after := s.dispatchContainer(t)
	require.Equal(t, "host", after.HostConfig.NetworkMode)
	for _, mount := range before.Mounts {
		if mount.Destination == "/home/envoy/.local/share/dispatch" {
			found := false
			for _, kept := range after.Mounts {
				found = found || kept.Destination == mount.Destination && kept.Name == mount.Name && kept.Source == mount.Source
			}
			require.True(t, found, "adoption replaced the signing/data identity")
		}
	}
	s.evidence(t, "host-adoption.json", map[string]any{"before": before.ID, "after": after.ID, "network": after.HostConfig.NetworkMode,
		"browser": s.dispatchURL, "database_loopback": true, "output": stdout + stderr, "state": s.installationState(t)})
}

func (s *scenario) installationState(t *testing.T) map[string]any {
	t.Helper()
	var state map[string]any
	require.NoError(t, json.Unmarshal([]byte(mustSudo(t, "cat", s.stateDir+"/installation/state.json")), &state))
	return state
}

func (s *scenario) useInstalledBase(t *testing.T) {
	t.Helper()
	state := s.installationState(t)
	path, ok := state["base_config"].(string)
	require.True(t, ok)
	require.NotEmpty(t, path)
	s.composeFile = path
	s.authorityFile = ""
	resolved, stderr, err := s.composeRun(commandBound, "config", "--format", "json")
	require.NoError(t, err, "selected installed composition: %s", stderr)
	require.NoError(t, json.Unmarshal([]byte(resolved), &s.config))
}

func (s *scenario) dispatchConfiguration(t *testing.T) composeConfig {
	t.Helper()
	state := s.installationState(t)
	path, ok := state["dispatch_config"].(string)
	require.True(t, ok)
	var config composeConfig
	require.NoError(t, json.Unmarshal([]byte(mustSudo(t, "cat", path)), &config))
	return config
}

func (s *scenario) finishPublicInstallation(t *testing.T) {
	t.Helper()
	if !s.host {
		s.dispatchID = s.ids["dispatch"]
	}
	require.NotEmpty(t, s.dispatchID)
	s.waitDispatch(t)
	state := s.installationState(t)
	require.Equal(t, true, state["committed"])
	wanted := "integrated"
	if s.host {
		wanted = "host"
	}
	require.Equal(t, wanted, state["topology"])
	require.Equal(t, "public", state["mode"])
	wantedAccess := map[string]string{
		"ENVOY_ROLE_PROJECT_ACCESS_URL":        "http://dispatch:8766",
		"ENVOY_ROLE_PROJECT_ACCESS_TOKEN_FILE": "/run/envoy/token/dispatch",
	}
	if s.host {
		wantedAccess["ENVOY_ROLE_PROJECT_ACCESS_URL"] = "http://dispatch"
		wantedAccess["ENVOY_ROLE_PROJECT_ACCESS_SOCKET"] = "/run/envoy/project-authority/dispatch.sock"
	}
	require.Equal(t, wantedAccess, s.containers(t)["role-service"].projectAccess())
	s.dispatchOld = strings.TrimSpace(mustDocker(t, "exec", s.dispatchID, "cat", "/run/envoy-listener/token"))
	s.dispatchEnd = tokenEnd(t, s.dispatchOld)
	s.firstDispatchEnd = tokenEnd(t, s.roleDispatchToken(t))
	s.dispatchQuery(t, "INSERT INTO people(email,member_kind) VALUES ('setup-owner@example.com','full') ON CONFLICT(email) DO NOTHING")
	actor := map[string]string{"kind": "session", "id": "setup-proof"}
	var project struct {
		Key string `json:"key"`
	}
	s.dispatchRequest(t, "/api/v2/projects", map[string]any{"key": proofProject, "name": "Setup proof", "default_assignee": "setup-owner@example.com", "actor": actor}, &project)
	require.Equal(t, proofProject, project.Key)
	var issue struct {
		Key string `json:"key"`
	}
	s.dispatchRequest(t, "/api/v2/issues", map[string]any{"project": proofProject, "title": "Dispatch credential renewal", "actor": actor}, &issue)
	require.NotEmpty(t, issue.Key)
	s.dispatchIssue = issue.Key
	s.visibility(t, proofProject, "public")
}

func (s *scenario) standaloneCredential(t *testing.T) {
	t.Helper()
	copy := *s
	copy.dispatchID, copy.dispatchPG, copy.dispatchIssue = "", "", ""
	copy.host, copy.named = false, false
	copy.project = s.project
	copy.startDispatch(t)
	dispatch := copy.dispatchContainer(t)
	binds := map[string]string{}
	for _, mount := range dispatch.Mounts {
		if mount.Type == "bind" {
			require.False(t, mount.RW, "standalone Dispatch credential bind is writable")
			binds[mount.Destination] = mount.Source
		} else {
			require.Equal(t, "/home/envoy/.local/share/dispatch", mount.Destination)
		}
	}
	require.Equal(t, map[string]string{
		"/run/dispatch-nats":             s.dispatchDir,
		"/run/envoy-listener":            s.settings["ENVOY_ACCOUNT_TOKEN_DIR"],
		"/run/envoy-listener-file/token": "/dev/null",
	}, binds)
	require.Equal(t, "/run/dispatch-nats/token", strings.TrimSpace(mustDocker(t, "exec", copy.dispatchID, "printenv", "NATS_SERVICE_TOKEN_FILE")))
	require.Equal(t, "/run/envoy-listener/token", strings.TrimSpace(mustDocker(t, "exec", copy.dispatchID, "sh", "-c", `tr '\0' '\n' </proc/1/environ | while IFS= read -r entry; do case "$entry" in ENVOY_ACCOUNT_TOKEN_FILE=*) printf '%s\n' "${entry#*=}";; esac; done`)))
	copy.evidence(t, "standalone-token-binds.json", binds)
	s.standalone = &copy
	copy.evidence(t, "standalone-dispatch-credential.json", map[string]any{"container": copy.dispatchID, "image": copy.dispatchContainer(t).Image, "separate": true})
	t.Cleanup(func() {
		if copy.dispatchID != "" {
			_, _, _ = command(nil, commandBound, "docker", "rm", "-f", "-v", copy.dispatchID)
		}
		if copy.dispatchPG != "" {
			_, _, _ = command(nil, commandBound, "docker", "rm", "-f", "-v", copy.dispatchPG)
		}
	})
	waitPast(t, copy.dispatchEnd.Add(5*time.Second), "standalone Dispatch's first listener token")
	copy.dispatchRenewal(t, s.startSession(t), "standalone-renewal-"+word(t))
}
