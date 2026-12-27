//go:build onemachine

package singlenodetest

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testwait"
)

func (s *scenario) installedLifecycle(t *testing.T) {
	state := s.installationState(t)
	require.NotEmpty(t, s.unrecordedProof, "install never checked an existing unrecorded setup")
	require.Equal(t, true, state["committed"])
	require.Equal(t, "public", state["mode"])
	if s.host {
		require.Equal(t, "host", state["topology"])
	} else {
		require.Equal(t, "integrated", state["topology"])
	}
	before := s.dispatchContainer(t)
	image := strings.TrimSpace(mustDocker(t, "image", "inspect", "-f", "{{.Id}}", s.envoyImage))
	require.Equal(t, image, before.Image)
	require.NotContains(t, before.Config.Env, "DISPATCH_REQUIRE_KNOWN_SCHEMA=0")
	config, stderr, err := s.composeRun(commandBound, "config", "--format", "json")
	require.NoError(t, err, "%s", stderr)
	var resolved map[string]any
	require.NoError(t, json.Unmarshal([]byte(config), &resolved))
	services := resolved["services"].(map[string]any)
	for name, value := range services {
		service := value.(map[string]any)
		require.Empty(t, service["build"], "%s in installed release builds from a checkout", name)
	}
	if !s.host {
		require.Equal(t, "910", s.published(t, "dispatch", "8766/tcp"))
		dispatchConfig := s.dispatchConfiguration(t)
		volume := dispatchConfig.Volumes["dispatch-data"]
		require.True(t, volume.External)
		require.Equal(t, s.dispatchData, volume.Name)
	} else {
		require.Equal(t, "host", before.HostConfig.NetworkMode)
		require.Contains(t, strings.Join(before.Config.Env, "\n"), "DATABASE_URL=postgres://postgres:"+s.dispatchPass+"@127.0.0.1:")
	}
	original := mustSudo(t, "cat", s.envFile)
	refused := map[string]any{}
	portKey, portReason := "ENVOY_DISPATCH_PORT", "65534"
	if s.host {
		portKey, portReason = "DISPATCH_PORT", "DISPATCH_PORT"
	}
	for _, change := range []struct {
		name, reason string
		settings     map[string]string
	}{
		{"empty-mode", "ENVOY_PROJECT_ACCESS_MODE", map[string]string{"ENVOY_PROJECT_ACCESS_MODE": ""}},
		{"unknown-mode", "ENVOY_PROJECT_ACCESS_MODE", map[string]string{"ENVOY_PROJECT_ACCESS_MODE": "unknown"}},
		{"same-token-directory", "ENVOY_ACCOUNT_TOKEN_DIR", map[string]string{"ENVOY_ACCOUNT_TOKEN_DIR": s.dispatchDir}},
		{"new-high-port", portReason, map[string]string{portKey: "65534"}},
		{"broader-browser-bind", "DISPATCH_LISTEN_HOST", map[string]string{"DISPATCH_LISTEN_HOST": "0.0.0.0"}},
		{"named-with-authority", "ENVOY_PROJECT_ACCESS_MODE", map[string]string{"ENVOY_PROJECT_ACCESS_MODE": "named-only"}},
		{"missing-authority-database", "DATABASE_URL", map[string]string{"DATABASE_URL": ""}},
	} {
		func() {
			defer s.restoreEnvironment(t, original)
			s.writeEnvironment(t, s.envFile, change.settings)
			stdout, stderr, err := s.lifecycle(commandBound, "start")
			require.Error(t, err, "%s was accepted: %s%s", change.name, stdout, stderr)
			require.Contains(t, stdout+stderr, change.reason, "refused for a reason unrelated to the planted input")
			current := s.dispatchContainer(t)
			require.True(t, current.State.Running, "refused %s stopped existing Dispatch", change.name)
			require.Equal(t, before.State.StartedAt, current.State.StartedAt, "refused %s interrupted existing service", change.name)
			refused[change.name] = map[string]any{"exit": exitCode(err), "output": stdout + stderr}
		}()
	}
	s.schemaPreflight(t)
	s.browserSignIn(t)
	s.signInRedirect(t)
	stdout, stderr, err := s.lifecycle(upBound, "start")
	require.NoError(t, err, "ordinary checked start after refusals: %s%s", stdout, stderr)
	s.waitDispatch(t)
	s.evidence(t, "installed-lifecycle.json", map[string]any{"state": state, "image": image, "refusals": refused, "checked_restart": true, "unrecorded_setup": s.unrecordedProof})
}

func (s *scenario) restoreEnvironment(t *testing.T, original string) {
	t.Helper()
	stage := filepath.Join(t.TempDir(), "original.env")
	require.NoError(t, os.WriteFile(stage, []byte(original), 0o600))
	mustSudo(t, "install", "-o", dispatchUser, "-g", dispatchUser, "-m", "0640", stage, s.envFile)
}

func (s *scenario) schemaPreflight(t *testing.T) {
	t.Helper()
	before := s.dispatchContainer(t)
	baseline := s.dispatchQuery(t, "SELECT coalesce(json_agg(m ORDER BY version)::text,'[]') FROM schema_migrations m")
	s.dispatchQuery(t, "INSERT INTO schema_migrations(version) VALUES (99999999999999)")
	defer s.dispatchQuery(t, "DELETE FROM schema_migrations WHERE version=99999999999999")
	stdout, stderr, err := s.lifecycle(commandBound, "start")
	require.Error(t, err, "installed start accepted a target lacking an applied migration: %s%s", stdout, stderr)
	require.Equal(t, before.State.StartedAt, s.dispatchContainer(t).State.StartedAt, "schema preflight stopped serving Dispatch")
	updateTarget := s.taggedImage(t, "schema-refused-update")
	updateOut, updateErrText, updateErr := s.lifecycle(commandBound, "update", "--image-tag", updateTarget)
	require.Error(t, updateErr, "installed update accepted a target lacking an applied migration: %s%s", updateOut, updateErrText)
	require.Contains(t, updateOut+updateErrText, "99999999999999", "update schema preflight refused for an unrelated reason")
	require.True(t, s.dispatchContainer(t).State.Running)
	require.Equal(t, before.State.StartedAt, s.dispatchContainer(t).State.StartedAt, "update schema preflight stopped serving Dispatch")
	updaterRefused := false
	var updaterLogs string
	if s.host && s.updaterEnabled && s.updaterUnit != "" {
		updaterLogs = s.updaterRun(t, updateTarget, false)
		require.Contains(t, updaterLogs, "99999999999999", "updater schema preflight refused for an unrelated reason")
		require.True(t, s.dispatchContainer(t).State.Running)
		require.Equal(t, before.State.StartedAt, s.dispatchContainer(t).State.StartedAt, "updater schema preflight stopped serving Dispatch")
		s.assertUpdater(t)
		updaterRefused = true
	}
	mustDocker(t, "restart", "--time", "30", s.dispatchID)
	var refused container
	require.True(t, testwait.Holds(readyBound, time.Second, func() bool {
		refused = s.dispatchContainer(t)
		return !refused.State.Running || refused.RestartCount > before.RestartCount
	}), "Docker-only restart bypassed the same-image schema guard")
	s.dispatchQuery(t, "DELETE FROM schema_migrations WHERE version=99999999999999")
	mustDocker(t, "restart", "--time", "30", s.dispatchID)
	s.waitDispatch(t)
	require.Equal(t, baseline, s.dispatchQuery(t, "SELECT coalesce(json_agg(m ORDER BY version)::text,'[]') FROM schema_migrations m"))
	s.evidence(t, "schema-preflight.json", map[string]any{
		"installed_refusal": stdout + stderr, "update_refusal": updateOut + updateErrText,
		"updater_refused": updaterRefused, "updater_logs": updaterLogs,
		"docker_restart_refused": true, "baseline_restored": true,
	})
}

func (s *scenario) signInRedirect(t *testing.T) {
	t.Helper()
	client := &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Get(s.dispatchURL + "/auth/start")
	require.NoError(t, err)
	require.NoError(t, response.Body.Close())
	require.Contains(t, []int{302, 303, 307}, response.StatusCode)
	location, err := url.Parse(response.Header.Get("Location"))
	require.NoError(t, err)
	require.Equal(t, s.dispatchURL+"/auth/callback", location.Query().Get("redirect_uri"), "preserved browser sign-in callback")
}

func (s *scenario) adoptionRefusals(t *testing.T, legacyEnv, legacyFile, legacyExtra, approval string) {
	t.Helper()
	before := s.dispatchContainer(t)
	browser, err := url.Parse(s.dispatchURL)
	require.NoError(t, err)
	base := []string{"--dispatch-project", s.project + "-dispatch", "--dispatch-env-file", legacyEnv, "--dispatch-file", legacyFile, "--dispatch-file", legacyExtra}
	observations := map[string]any{}
	cases := []struct{ name, approval string }{{"missing-approval", ""}}
	for _, change := range []struct {
		name   string
		fields map[string]any
	}{
		{"wrong-installation", map[string]any{"installation": "other", "browser_host": browser.Hostname(), "browser_port": integer(t, browser.Port()), "image": s.imageTag(t)}},
		{"wrong-port", map[string]any{"installation": s.project + "-dispatch", "browser_host": browser.Hostname(), "browser_port": 65534, "image": s.imageTag(t)}},
		{"wrong-bind", map[string]any{"installation": s.project + "-dispatch", "browser_host": "0.0.0.0", "browser_port": integer(t, browser.Port()), "image": s.imageTag(t)}},
	} {
		raw, err := json.Marshal(change.fields)
		require.NoError(t, err)
		path := s.protectedFile(t, change.name+".json", raw, "0644")
		rootPath := s.binDir + "/" + change.name + ".json"
		mustSudo(t, "install", "-o", "root", "-g", "root", "-m", "0644", path, rootPath)
		cases = append(cases, struct{ name, approval string }{change.name, rootPath})
	}
	unprotected := s.protectedFile(t, "unprotected-approval.json", []byte(mustSudo(t, "cat", approval)), "0666")
	cases = append(cases, struct{ name, approval string }{"unprotected-approval", unprotected})
	for _, control := range cases {
		args := append([]string{}, base...)
		if control.approval != "" {
			args = append(args, "--approval-file", control.approval)
		}
		stdout, stderr, err := s.lifecycle(commandBound, "adopt", args...)
		require.Error(t, err, "adoption accepted %s: %s%s", control.name, stdout, stderr)
		if strings.HasPrefix(control.name, "wrong-") {
			require.Contains(t, stdout+stderr, "explicit approval must match")
		}
		current := s.dispatchContainer(t)
		require.True(t, current.State.Running)
		require.Equal(t, before.State.StartedAt, current.State.StartedAt, "refused adoption %s stopped original process", control.name)
		observations[control.name] = map[string]any{"exit": exitCode(err), "output": stdout + stderr}
	}
	s.evidence(t, "adoption-refusals.json", observations)
}

func (s *scenario) identityDigest(t *testing.T) string {
	t.Helper()
	raw := mustDocker(t, "exec", s.dispatchID, "cat", "/home/envoy/.local/share/dispatch/signing-key")
	digest := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(digest[:])
}

func (s *scenario) resetIdentity(t *testing.T) {
	if s.resetProof != nil {
		s.evidence(t, "reset-identity.json", s.resetProof)
		return
	}
	client := s.startSession(t)
	session := "reset-before-" + word(t)
	_, record := s.answeredRole(t, client, session, "reset-role-"+word(t), "reset-before-"+word(t))
	maximum := max(record.Generation, s.maxGeneration(t))
	identity := s.identityDigest(t)
	project := s.dispatchQuery(t, "SELECT row_to_json(p)::text FROM projects p WHERE key='SETUP'")
	stateBefore := s.installationState(t)
	stdout, stderr, err := s.lifecycle(upBound, "stop")
	require.NoError(t, err, "checked stop: %s%s", stdout, stderr)
	stdout, stderr, err = s.composeRun(upBound, "down", "-v", "--remove-orphans", "--timeout", "30")
	require.NoError(t, err, "setup-owned reset: %s%s", stdout, stderr)
	if !s.host {
		mustDocker(t, "volume", "inspect", s.dispatchData)
	}
	observeBeforeCapture, finishCapture := s.prepareResetCapture(t)
	process := s.startLifecycleAt(t, "start", "", "--retained-generation", strconv.FormatUint(maximum, 10))
	observeBeforeCapture()
	select {
	case err := <-process.ended:
		require.NoError(t, err, "checked reset/start above retained generation %d: %s", maximum, process.output.String())
	case <-time.After(upBound):
		t.Fatalf("reset/start did not complete: %s", process.output.String())
	}
	for name, c := range s.containers(t) {
		s.ids[name] = c.ID
	}
	if !s.host {
		s.dispatchID = s.ids["dispatch"]
	}
	s.waitDispatch(t)
	s.waitReady(t, readyBound, "after reset with retained Dispatch state")
	finishCapture()
	_, authority := s.authorityVersion(t)
	require.Greater(t, uint64(authority.Generation), maximum)
	require.Equal(t, identity, s.identityDigest(t))
	require.Equal(t, project, s.dispatchQuery(t, "SELECT row_to_json(p)::text FROM projects p WHERE key='SETUP'"))
	stateAfter := s.installationState(t)
	require.Equal(t, stateBefore["data_volume"], stateAfter["data_volume"])
	s.resetProof = map[string]any{"retained_maximum": maximum, "generation": authority.Generation, "identity_sha256": identity, "before": stateBefore, "after": stateAfter,
		"delivery": s.delivery(t, s.startSession(t), "reset-after-"+word(t), proofProject, "reset-held-"+word(t), "reset-public")}
	provisionOut, provisionErr, err := command(nil, commandBound, "docker", "logs", s.ids["provision"])
	require.NoError(t, err)
	s.resetProof["retirement_paid_by"] = t.Name()
	s.evidence(t, "paid-waits.json", map[string]any{"first_install": s.firstInstallPayment(),
		"cold_reset": map[string]any{"paid_by": t.Name(), "rehydrated": false, "logs": provisionOut + provisionErr,
			"state": json.RawMessage(mustDocker(t, "inspect", "-f", "{{json .State}}", s.ids["provision"]))}})
	s.evidence(t, "reset-identity.json", s.resetProof)
}

func (s *scenario) releasePins(t *testing.T) {
	before := s.installationState(t)
	original := parseSettings(mustSudo(t, "cat", s.envFile))
	first := s.taggedImage(t, "setup-release")
	events := s.observedUpgrade(t, first)
	after := s.installationState(t)
	if s.host {
		require.Equal(t, before["dispatch_pin"], after["dispatch_pin"])
		require.Equal(t, before["dispatch_schema"], after["dispatch_schema"])
	} else {
		require.Equal(t, envoyRepository+":"+first, s.runningDispatchImage(t))
	}
	setupPins := s.imagePins(t)
	dispatch := s.taggedImage(t, "dispatch-release")
	stdout, stderr, err := s.lifecycle(upBound, "update", "--image-tag", dispatch)
	require.NoError(t, err, "Dispatch-only update: %s%s", stdout, stderr)
	s.refreshDispatchID(t)
	s.waitDispatch(t)
	require.Equal(t, envoyRepository+":"+dispatch, s.runningDispatchImage(t))
	current := parseSettings(mustSudo(t, "cat", s.envFile))
	require.Equal(t, first, current["ENVOY_IMAGE_TAG"])
	unchangedPins(t, setupPins, s.imagePins(t), "dispatch")
	second := s.taggedImage(t, "setup-release-after-dispatch-pin")
	s.observedUpgrade(t, second)
	require.Equal(t, envoyRepository+":"+dispatch, s.runningDispatchImage(t), "explicit Dispatch pin moved during setup upgrade")
	state := s.installationState(t)
	require.Equal(t, before["updater"], state["updater"], "release commands changed intended updater mode")
	s.evidence(t, "release-pins.json", map[string]any{"before": before, "original_setup_pin": original["ENVOY_IMAGE_TAG"],
		"after_setup": after, "after_dispatch": state, "setup_release": second, "dispatch_release": dispatch, "events": events})
}
