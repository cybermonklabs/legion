//go:build onemachine

package singlenodetest

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func (s *scenario) approvalFor(t *testing.T, target string) string {
	t.Helper()
	var approval map[string]any
	for index, argument := range s.adoptArguments {
		if argument == "--approval-file" {
			require.NoError(t, json.Unmarshal([]byte(mustSudo(t, "cat", s.adoptArguments[index+1])), &approval))
		}
	}
	approval["image"] = target
	raw, err := json.Marshal(approval)
	require.NoError(t, err)
	stage := filepath.Join(t.TempDir(), "approval.json")
	require.NoError(t, os.WriteFile(stage, raw, 0o600))
	path := s.binDir + "/approval-" + word(t) + ".json"
	mustSudo(t, "install", "-o", "root", "-g", "root", "-m", "0644", stage, path)
	return path
}

func (s *scenario) adoptTarget(t *testing.T, target string) []string {
	t.Helper()
	arguments := append([]string{}, s.adoptArguments...)
	for index, argument := range arguments {
		if argument == "--approval-file" {
			arguments[index+1] = s.approvalFor(t, target)
		}
	}
	return append(arguments, "--image-tag", target)
}

func (s *scenario) originalServing(t *testing.T, identity string) {
	t.Helper()
	s.refreshDispatchID(t)
	s.waitDispatch(t)
	require.Equal(t, "host", s.dispatchContainer(t).HostConfig.NetworkMode)
	require.Equal(t, identity, s.identityDigest(t))
	updater := s.operatorCommand(t, "systemctl", "--user", "show", s.updaterUnit, "--property=UnitFileState", "--value")
	want := "enabled"
	if !s.updaterEnabled {
		want = "disabled"
	}
	require.Equal(t, want, strings.TrimSpace(updater))
	active := strings.TrimSpace(s.operatorCommand(t, "systemctl", "--user", "show", s.updaterUnit, "--property=ActiveState", "--value"))
	if s.updaterEnabled {
		require.Equal(t, "active", active)
	} else {
		require.Equal(t, "inactive", active)
	}
}

func (s *scenario) adoptionFaults(t *testing.T) {
	t.Helper()
	identity := s.identityDigest(t)
	observations := map[string]any{}
	for _, phase := range []string{"saved", "paused", "stopped"} {
		process := s.startLifecycleAt(t, "adopt", phase, s.adoptArguments...)
		process.stoppedAt(t, phase)
		journal := s.journal(t)
		require.Equal(t, phase, journal["phase"])
		process.kill(t)
		stdout, stderr, err := s.lifecycle(upBound, "recover")
		require.NoError(t, err, "ADOPT recovery at %s: %s%s", phase, stdout, stderr)
		s.originalServing(t, identity)
		observations["interrupted-"+phase] = map[string]any{"before": journal, "after": s.journal(t)}
	}
	for _, fault := range []string{"startup", "health", "signin"} {
		target := s.failureImage(t, fault)
		stdout, stderr, err := s.lifecycle(upBound, "adopt", s.adoptTarget(t, target)...)
		require.Error(t, err, "ADOPT %s fault was accepted", fault)
		journal := s.journal(t)
		require.Equal(t, "rolled-back", journal["phase"], "ADOPT did not safely recover unchanged schema: %s%s", stdout, stderr)
		s.originalServing(t, identity)
		observations["failed-"+fault] = map[string]any{"journal": journal, "replacement_stopped": true, "public_delivery_verified": false}
	}
	for _, schema := range []string{"changed", "unreadable"} {
		process := s.startLifecycleAt(t, "adopt", "stopped", s.adoptArguments...)
		process.stoppedAt(t, "stopped")
		if schema == "changed" {
			s.dispatchQuery(t, "INSERT INTO schema_migrations(version) VALUES (99999999999999)")
		} else {
			mustDocker(t, "stop", "--time", "30", s.dispatchPG)
		}
		process.kill(t)
		stdout, stderr, err := s.lifecycle(upBound, "recover")
		require.Error(t, err)
		require.Contains(t, stdout+stderr, "the updater stays paused")
		require.Equal(t, "forward-recovery", s.journal(t)["phase"])
		unit := strings.TrimSpace(s.operatorCommand(t, "systemctl", "--user", "show", s.updaterUnit, "--property=ActiveState", "--value"))
		require.Equal(t, "inactive", unit, "unsafe-schema recovery resumed updater")
		observations["schema-"+schema] = map[string]any{"journal": s.journal(t), "updater_active": false, "public_delivery_verified": false}
		if schema == "changed" {
			s.dispatchQuery(t, "DELETE FROM schema_migrations WHERE version=99999999999999")
		} else {
			mustDocker(t, "start", s.dispatchPG)
		}
		stdout, stderr, err = s.lifecycle(upBound, "recover")
		require.NoError(t, err, "fixture restores exact unchanged readable baseline then recover: %s%s", stdout, stderr)
		s.originalServing(t, identity)
	}
	s.evidence(t, "adoption-faults.json", observations)
}
