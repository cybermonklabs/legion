//go:build onemachine

package singlenodetest

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/staticcensus"
	"github.com/sjawhar/envoy/topology"
)

func (s *scenario) baseCompose(bound time.Duration, arguments ...string) (string, string, error) {
	args := []string{"-n", "-u", dispatchUser, "--", "docker", "compose", "-p", s.project, "-f", s.stateDir + "/installation/base.start.json"}
	return command(nil, bound, "sudo", append(args, arguments...)...)
}

func (s *scenario) writeHubFile(t *testing.T, directory, name, text string) string {
	t.Helper()
	path := filepath.Join(s.volumePath(t, directory), name)
	stage := filepath.Join(t.TempDir(), name)
	require.NoError(t, os.WriteFile(stage, []byte(text), 0o600))
	mustSudo(t, "install", "-o", s.settings["ENVOY_UID"], "-g", s.settings["ENVOY_GID"], "-m", "0644", stage, path)
	return path
}

func (s *scenario) topologyStorage(t *testing.T) (*nats.Conn, nats.JetStreamContext) {
	t.Helper()
	var conn *nats.Conn
	var lastErr error
	require.True(t, testwait.Holds(readyBound, 250*time.Millisecond, func() bool {
		token := strings.TrimSpace(mustSudo(t, "cat", s.volumePath(t, "provision-token")+"/nats"))
		opened, err := nats.Connect("nats://127.0.0.1:"+s.published(t, "nats", "4222/tcp"),
			nats.UserInfo(natscred.ServiceUser, token), nats.CustomInboxPrefix(natsgrant.TopologyInbox),
			nats.Name("setup-proof-capture-inspection"), nats.NoReconnect(), nats.Timeout(10*time.Second))
		if err != nil {
			lastErr = err
			return false
		}
		conn = opened
		return true
	}), "topology storage did not connect: %v", lastErr)
	js, err := conn.JetStream(nats.MaxWait(10 * time.Second))
	require.NoError(t, err)
	return conn, js
}

func (s *scenario) protectedCaptureState(t *testing.T) map[string]string {
	t.Helper()
	conn, js := s.topologyStorage(t)
	defer conn.Close()
	state := map[string]string{}
	for _, row := range topology.Declared() {
		protected := false
		for _, subject := range row.CreateConfig().Subjects {
			for _, family := range staticcensus.ReleasedFamilies() {
				protected = protected || topology.SubjectsOverlap(subject, family.Capture)
			}
		}
		if !protected {
			continue
		}
		info, err := js.StreamInfo(row.Name())
		if errors.Is(err, nats.ErrStreamNotFound) {
			continue
		}
		require.NoError(t, err)
		raw, err := json.Marshal(info.Config)
		require.NoError(t, err)
		state[row.Name()] = string(raw)
	}
	return state
}

func (s *scenario) canonicalTopology(t *testing.T, action, input string) (string, string, error) {
	t.Helper()
	var invocation []string
	for _, script := range s.config.Services["provision"].Command {
		for _, line := range strings.Split(script, "\n") {
			if strings.Contains(line, "envoy-infra topology apply ") {
				require.Empty(t, invocation, "the provision task has more than one topology apply")
				invocation = strings.Fields(line)
			}
		}
	}
	require.NotEmpty(t, invocation, "the real provision task has no canonical topology command")
	args := []string{"run", "--rm", "-T", "--no-deps"}
	environment := map[string]string{}
	for len(invocation) > 0 && invocation[0] != "envoy-infra" {
		name, value, ok := strings.Cut(invocation[0], "=")
		require.True(t, ok, "the provision task's topology environment is not an assignment")
		environment[name] = value
		invocation = invocation[1:]
	}
	require.Equal(t, "compose", environment["ENVOY_TOPOLOGY_SETUP"])
	require.Equal(t, "own-release", environment["ENVOY_TOPOLOGY_DENIED_FAMILIES"])
	require.Equal(t, "/etc/envoy-hub/rendered.conf", environment["ENVOY_TOPOLOGY_AUTH_CONF_FILE"])
	environment["ENVOY_TOPOLOGY_AUTH_CONF_FILE"] = input
	for _, name := range []string{"ENVOY_TOPOLOGY_SETUP", "ENVOY_TOPOLOGY_DENIED_FAMILIES", "ENVOY_TOPOLOGY_AUTH_CONF_FILE"} {
		args = append(args, "-e", name+"="+environment[name])
	}
	require.GreaterOrEqual(t, len(invocation), 3)
	require.Equal(t, []string{"envoy-infra", "topology", "apply"}, invocation[:3])
	invocation[2] = action
	args = append(args, "--entrypoint", invocation[0], "provision")
	args = append(args, invocation[1:]...)
	return s.baseCompose(upBound, args...)
}

func judgedCapture(output string) bool {
	for _, line := range strings.Split(output, "\n") {
		if strings.HasPrefix(line, "family ") && strings.Contains(line, " of stream ") && strings.Contains(line, ": passed") {
			return true
		}
	}
	return false
}

func (s *scenario) prepareResetCapture(t *testing.T) (func(), func()) {
	t.Helper()
	stdout, stderr, err := s.baseCompose(upBound, "up", "-d", "--no-build", "--wait", "broker")
	require.NoError(t, err, "reset broker before capture controls: %s%s", stdout, stderr)
	for name, c := range s.containers(t) {
		s.ids[name] = c.ID
	}
	s.captureProof = map[string]any{}
	for _, row := range topology.Declared() {
		if row.Name() != topology.ControlStream {
			continue
		}
		if row.Unresolved() {
			s.captureProof["unresolved_control_declaration"] = row.Source
			break
		}
		config := row.CreateConfig().StreamConfig
		config.Subjects = []string{strings.TrimSuffix(topology.ControlSubjects, ">") + "proof"}
		config.Replicas = 1
		conn, js := s.topologyStorage(t)
		_, err := js.AddStream(&config)
		conn.Close()
		require.NoError(t, err, "the existing-stream widening precondition uses the canonical finite declaration")
		s.captureProof["narrow_control_subjects"] = config.Subjects
		break
	}
	good := mustSudo(t, "cat", s.volumePath(t, "hub-config")+"/rendered.conf")
	pair, err := nkeys.CreateUser()
	require.NoError(t, err)
	t.Cleanup(pair.Wipe)
	public, err := pair.PublicKey()
	require.NoError(t, err)
	oldUser := "    # proof-old-only\n    {\"nkey\": \"" + public + "\", \"permissions\": {\"publish\": {\"allow\": [\">\"]}, \"subscribe\": {\"allow\": [\">\"]}}}\n"
	require.Contains(t, good, "  users: [\n")
	require.Contains(t, good, "    auth_users: [")
	planted := strings.Replace(good, "  users: [\n", "  users: [\n"+oldUser, 1)
	planted = strings.Replace(planted, "    auth_users: [", "    auth_users: [\""+public+"\", ", 1)
	s.writeHubFile(t, "hub-config", "rendered.conf", planted)
	stdout, stderr, err = s.baseCompose(commandBound, "restart", "nats")
	require.NoError(t, err, "load the old-only static user: %s%s", stdout, stderr)
	connectOld := func() (*nats.Conn, error) {
		return nats.Connect("nats://127.0.0.1:"+s.published(t, "nats", "4222/tcp"), nats.Nkey(public, pair.Sign), nats.NoReconnect(), nats.Timeout(10*time.Second))
	}
	require.True(t, testwait.Holds(readyBound, time.Second, func() bool {
		conn, err := connectOld()
		if err != nil {
			return false
		}
		conn.Close()
		return true
	}), "the running hub never admitted the planted old-only user")
	beforeStores := s.protectedCaptureState(t)
	stdout, stderr, err = s.canonicalTopology(t, "apply", "/etc/envoy-hub/rendered.conf")
	s.captureProof["prohibited_live_static"] = map[string]any{"stdout": stdout, "stderr": stderr, "exit": exitCode(err), "refused": err != nil && strings.Contains(stdout+stderr, "proof-old-only") && !strings.Contains(stdout+stderr, "not judged"), "no_mutation": reflect.DeepEqual(beforeStores, s.protectedCaptureState(t))}
	stdout, stderr, err = s.baseCompose(commandBound, "up", "--no-build", "--no-deps", "--force-recreate", "init")
	require.NoError(t, err, "init must render the final release without the old-only user: %s%s", stdout, stderr)
	require.Equal(t, good, mustSudo(t, "cat", s.volumePath(t, "hub-config")+"/rendered.conf"))
	oldHub := s.containers(t)["nats"]
	stdout, stderr, err = s.baseCompose(commandBound, "up", "-d", "--no-build", "--no-deps", "nats")
	require.NoError(t, err, "raw Compose control: %s%s", stdout, stderr)
	stillOld, err := connectOld()
	require.NoError(t, err, "without the lifecycle restart the hub must still admit the old-only user")
	stillOld.Close()
	stdout, stderr, err = s.baseCompose(commandBound, "up", "-d", "--no-build", "--no-deps", "--force-recreate", "provision")
	require.NoError(t, err, "create actual provision comparison control: %s%s", stdout, stderr)
	provision := s.containers(t)["provision"]
	waited := strings.TrimSpace(mustDocker(t, "wait", provision.ID))
	logOut, logErr, err := command(nil, commandBound, "docker", "logs", provision.ID)
	require.NoError(t, err)
	logs := logOut + logErr
	require.NotEqual(t, "0", waited, "raw Compose provision accepted an older loaded configuration")
	require.Contains(t, logs, "the hub runs an older configuration than init rendered")
	require.Equal(t, beforeStores, s.protectedCaptureState(t), "the stale-config refusal mutated a capture")
	for _, fixture := range []struct {
		name, text string
		allowed    bool
		caused     func(output string) bool
	}{
		{"no-accounts", good, true, nil},
		{"empty-accounts", good + "\naccounts {}\n", true, nil},
		{"included-static", "include /etc/envoy-hub-rendered/proof-hidden.conf\n", false, func(output string) bool {
			return strings.Contains(output, "include") || strings.Contains(output, "proof-old-only")
		}},
		{"imports-mappings", good + "\naccounts { CLIENTS { users: [{user: probe, password: probe, permissions: {publish: {allow: [harmless.>]}}}] imports: [{service: {account: JETSTREAM, subject: harmless.source}, to: harmless.local}] } JETSTREAM { exports: [{service: harmless.source}] mappings: {harmless.source: notifications.envoy.control.probe} } }\n", false, func(output string) bool {
			return strings.Contains(output, "probe")
		}},
		{"missing-input", "", false, func(output string) bool {
			return strings.Contains(output, "proof-missing-input.conf") || strings.Contains(output, "no such file")
		}},
	} {
		filename := "proof-" + word(t) + ".conf"
		if fixture.name == "missing-input" {
			filename = "proof-missing-input.conf"
		}
		input := "/etc/envoy-hub-rendered/" + filename
		if fixture.name != "missing-input" {
			path := s.writeHubFile(t, "hub-config", filename, fixture.text)
			defer mustSudo(t, "rm", "-f", path)
		}
		if fixture.name == "included-static" {
			path := s.writeHubFile(t, "hub-config", "proof-hidden.conf", planted)
			defer mustSudo(t, "rm", "-f", path)
		}
		stdout, stderr, err := s.canonicalTopology(t, "deny-check", input)
		combined := stdout + stderr
		passed := err == nil && judgedCapture(stdout) && !strings.Contains(combined, "not judged")
		refused := err != nil && !strings.Contains(combined, "not judged") && (fixture.caused == nil || fixture.caused(combined))
		s.captureProof[fixture.name] = map[string]any{"stdout": stdout, "stderr": stderr, "exit": exitCode(err), "allowed": fixture.allowed, "passed": passed, "refused": refused}
	}
	var refusalBeforeCapture time.Time
	observeBeforeCapture := func() {
		require.True(t, testwait.Holds(readyBound, 100*time.Millisecond, func() bool {
			current := s.containers(t)["nats"]
			if current.State.StartedAt == oldHub.State.StartedAt {
				return false
			}
			conn, err := connectOld()
			if conn != nil {
				conn.Close()
			}
			return errors.Is(err, nats.ErrAuthorization)
		}), "the changed configuration did not refuse the old-only user")
		refusalBeforeCapture = time.Now()
		require.Equal(t, beforeStores, s.protectedCaptureState(t), "a protected capture changed before the old-only user was refused")
	}
	return observeBeforeCapture, func() {
		current := s.containers(t)["nats"]
		require.Equal(t, oldHub.ID, current.ID, "the loaded-config case replaced the hub instead of restarting it")
		require.Equal(t, oldHub.Image, current.Image, "the loaded-config case changed the NATS image")
		require.NotEqual(t, oldHub.State.StartedAt, current.State.StartedAt, "the final config did not restart the unchanged-image hub")
		conn, err := connectOld()
		if conn != nil {
			conn.Close()
		}
		require.ErrorIs(t, err, nats.ErrAuthorization, "the actual running hub kept admitting the old-only user")
		newStart, err := time.Parse(time.RFC3339Nano, current.State.StartedAt)
		require.NoError(t, err)
		provisionStart, err := time.Parse(time.RFC3339Nano, s.containers(t)["provision"].State.StartedAt)
		require.NoError(t, err)
		require.False(t, provisionStart.Before(newStart), "capture provisioning started before the new configuration was loaded")
		require.Equal(t, good, mustSudo(t, "cat", s.volumePath(t, "hub-applied")+"/rendered.conf"))
		require.False(t, refusalBeforeCapture.IsZero())
		s.captureProof["loaded_configuration"] = map[string]any{"hub": current.ID, "image": current.Image, "before_start": oldHub.State.StartedAt, "after_start": current.State.StartedAt, "provision_start": provisionStart, "old_only_before": "admitted", "old_only_without_restart": "admitted", "old_only_after": "authorization refused", "refused_before_capture_at": refusalBeforeCapture, "raw_provision_exit": waited, "raw_provision_logs": logs}
	}
}

func (s *scenario) hubConfigReload(t *testing.T) {
	s.resetIdentity(t)
	require.NotEmpty(t, s.captureProof["loaded_configuration"])
	s.evidence(t, "hub-config-reload.json", s.captureProof["loaded_configuration"])
}

func (s *scenario) captureAuthority(t *testing.T) {
	require.NotEmpty(t, s.captureProof, "the shared reset did not run the capture controls")
	s.captureProof["first_install"] = s.firstInstallPayment()
	s.evidence(t, "capture-authority.json", s.captureProof)
	require.NotEmpty(t, s.firstProvision, "first installation recorded no provision output")
	require.Empty(t, s.captureProof["unresolved_control_declaration"], "the canonical finite ENVOY_CONTROL declaration is required; a fixture capacity cannot prove production capture")
	require.NotEmpty(t, s.captureProof["narrow_control_subjects"], "no actual existing-stream widening precondition")
	conn, js := s.topologyStorage(t)
	defer conn.Close()
	control, err := js.StreamInfo(topology.ControlStream)
	require.NoError(t, err)
	require.Contains(t, control.Config.Subjects, topology.ControlSubjects, "actual provisioning did not widen the existing stream")
	var captured []string
	for _, row := range topology.Declared() {
		if row.Stream == nil {
			continue
		}
		info, err := js.StreamInfo(row.Name())
		if err == nats.ErrStreamNotFound {
			continue
		}
		require.NoError(t, err)
		captured = append(captured, info.Config.Subjects...)
	}
	applied := mustSudo(t, "cat", s.volumePath(t, "hub-applied")+"/rendered.conf")
	census, err := staticcensus.StaticUserCensus(applied, staticcensus.ReleasedFamilies(), captured)
	require.NoError(t, err)
	require.NotEmpty(t, census, "the actual store captures no protected family")
	for _, name := range []string{"no-accounts", "empty-accounts", "included-static", "imports-mappings", "missing-input"} {
		observation := s.captureProof[name].(map[string]any)
		if observation["allowed"] == true {
			require.Equal(t, true, observation["passed"], "%s was not actually judged and passed: %v", name, observation)
		} else {
			require.Equal(t, true, observation["refused"], "%s did not refuse the pending protected capture: %v", name, observation)
		}
	}
	live := s.captureProof["prohibited_live_static"].(map[string]any)
	require.Equal(t, true, live["refused"], "a prohibited loaded static user did not refuse creation and widening: %v", live)
	require.Equal(t, true, live["no_mutation"])
	require.Equal(t, "0", strings.TrimSpace(mustDocker(t, "inspect", "-f", "{{.State.ExitCode}}", s.ids["provision"])), "actual provisioning did not exit 0")
	logOut, logErr, err := command(nil, commandBound, "docker", "logs", s.ids["provision"])
	require.NoError(t, err)
	logs := logOut + logErr
	require.False(t, strings.Contains(logs, "not judged"), "actual provisioning left a protected capture unjudged: %s", logs)
	s.captureProof["applied_census"] = census
	s.captureProof["provision_logs"] = logs
	s.captureProof["control_subjects"] = control.Config.Subjects
	s.evidence(t, "capture-authority.json", s.captureProof)
	t.Logf("canonical capture created and widened protected stores: %s", fmt.Sprint(captured))
}
