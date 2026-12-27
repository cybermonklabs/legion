//go:build onemachine

package singlenodetest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testwait"
)

func (s *scenario) updaterRun(t *testing.T, target string, wantSuccess bool) string {
	t.Helper()
	state := s.installationState(t)
	updater := state["updater"].(map[string]any)
	unit := updater["unit"].(string)
	require.NotEmpty(t, unit)
	require.Equal(t, true, updater["active"], "only an opted-in updater runs the updater-started proof")
	directory := "/home/" + dispatchUser + "/.config/systemd/user/" + unit + ".d"
	mustSudo(t, "install", "-d", "-o", dispatchUser, "-g", dispatchUser, "-m", "0700", directory)
	dropin := filepath.Join(directory, "proof-command.conf")
	resultFile := s.stateDir + "/installation/updater-proof-" + word(t)
	driver := s.binDir + "/updater-proof.sh"
	script := "#!/bin/bash\n. \"$1\"\nstatus=0\n\"$2\" update --state-file \"$3\" --image-tag \"$4\" --from-updater || status=$?\numask 077\nprintf '%s\\n' \"$status\" >\"$5\"\nexit \"$status\"\n"
	driverStage := filepath.Join(t.TempDir(), "updater-proof.sh")
	require.NoError(t, os.WriteFile(driverStage, []byte(script), 0o600))
	mustSudo(t, "install", "-o", "root", "-g", "root", "-m", "0644", driverStage, driver)
	content := "[Service]\nType=simple\nExecStart=\nExecStart=/bin/bash " + driver + " " + s.root + "/release/scripts/autodeploy.sh " + s.composeDir + "/single-node.sh " + s.stateDir + "/installation/state.json " + target + " " + resultFile + "\n"
	stage := filepath.Join(t.TempDir(), "proof-command.conf")
	require.NoError(t, os.WriteFile(stage, []byte(content), 0o600))
	s.operatorCommand(t, "systemctl", "--user", "stop", unit)
	mustSudo(t, "install", "-o", dispatchUser, "-g", dispatchUser, "-m", "0644", stage, dropin)
	s.operatorCommand(t, "systemctl", "--user", "daemon-reload")
	defer func() {
		s.operatorCommand(t, "systemctl", "--user", "stop", unit)
		mustSudo(t, "rm", "-f", dropin, driver, resultFile)
		s.operatorCommand(t, "systemctl", "--user", "daemon-reload")
		_, _, _ = command(nil, commandBound, "sudo", "-n", "-u", dispatchUser, "--", "env",
			"XDG_RUNTIME_DIR=/run/user/"+s.settings["ENVOY_DISPATCH_OPERATOR_UID"],
			"DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/"+s.settings["ENVOY_DISPATCH_OPERATOR_UID"]+"/bus",
			"systemctl", "--user", "reset-failed", unit)
		s.operatorCommand(t, "systemctl", "--user", "start", unit)
	}()
	s.operatorCommand(t, "systemctl", "--user", "start", unit)
	var result string
	require.True(t, testwait.Holds(upBound, 200*time.Millisecond, func() bool {
		out, _, err := command(nil, 10*time.Second, "sudo", "-n", "cat", resultFile)
		if err != nil {
			return false
		}
		result = strings.TrimSpace(out)
		return result != ""
	}), "installed updater did not finish its real lifecycle update")
	logs := s.operatorCommand(t, "journalctl", "--user", "-u", unit, "--no-pager", "-n", "100", "-o", "cat")
	if wantSuccess {
		require.Equal(t, "0", result, "installed updater failed: %s", logs)
	} else {
		require.NotEqual(t, "0", result, "installed updater accepted a refused update: %s", logs)
	}
	return logs
}

func (s *scenario) updaterMove(t *testing.T) {
	t.Helper()
	state := s.installationState(t)
	updater := state["updater"].(map[string]any)
	unit := updater["unit"].(string)
	before := s.imagePins(t)
	target := s.taggedImage(t, "actual-updater-command")
	logs := ""
	if updater["active"] == true {
		logs = s.updaterRun(t, target, true)
	} else {
		stdout, stderr, err := s.lifecycle(upBound, "update", "--image-tag", target)
		require.NoError(t, err, "disabled-updater manual update: %s%s", stdout, stderr)
		logs = stdout + stderr
	}
	s.refreshDispatchID(t)
	s.waitDispatch(t)
	require.Equal(t, envoyRepository+":"+target, s.runningDispatchImage(t))
	unchangedPins(t, before, s.imagePins(t), "dispatch")
	require.Equal(t, updater, s.installationState(t)["updater"])
	require.Contains(t, logs, "single-node: committed")
	s.evidence(t, "actual-updater-movement.json", map[string]any{"unit": unit, "target": target, "actual_installed_updater_command": updater["active"] == true, "disabled_updater_manual_update": updater["active"] != true, "published_main_selection_tested": false})
}

func (s *scenario) assertUpdater(t *testing.T) {
	t.Helper()
	state := s.installationState(t)
	updater := state["updater"].(map[string]any)
	unit := updater["unit"].(string)
	wantEnabled, wantActive := "disabled", "inactive"
	if updater["enabled"] == true {
		wantEnabled = "enabled"
	}
	if updater["active"] == true {
		wantActive = "active"
	}
	require.True(t, testwait.Holds(30*time.Second, 100*time.Millisecond, func() bool {
		enabled := strings.TrimSpace(s.operatorCommand(t, "systemctl", "--user", "show", unit, "--property=UnitFileState", "--value"))
		active := strings.TrimSpace(s.operatorCommand(t, "systemctl", "--user", "show", unit, "--property=ActiveState", "--value"))
		return enabled == wantEnabled && active == wantActive
	}), "intended updater mode not restored")
}
