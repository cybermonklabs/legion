//go:build onemachine

package singlenodetest

import (
	"bufio"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testwait"
)

func (s *scenario) operatorCommand(t *testing.T, args ...string) string {
	t.Helper()
	uid := strconv.Itoa(s.uid(t, dispatchUser))
	prefix := []string{"-n", "-u", dispatchUser, "--", "env", "XDG_RUNTIME_DIR=/run/user/" + uid, "DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/" + uid + "/bus"}
	return must(t, "sudo", append(prefix, args...)...)
}

func (s *scenario) installUpdater(t *testing.T, enabled bool) string {
	t.Helper()
	uid := strconv.Itoa(s.uid(t, dispatchUser))
	mustSudo(t, "loginctl", "enable-linger", dispatchUser)
	mustSudo(t, "systemctl", "start", "user@"+uid+".service")
	jj, err := exec.LookPath("jj")
	require.NoError(t, err, "the actual updater uses the repository's pinned jj")
	mustSudo(t, "install", "-o", "root", "-g", "root", "-m", "0755", jj, s.binDir+"/jj")
	repo := s.root + "/updater-repository"
	mustSudo(t, "install", "-d", "-o", dispatchUser, "-g", dispatchUser, "-m", "0700", repo)
	s.operatorCommand(t, s.binDir+"/jj", "git", "init", repo)
	unit := s.project + "-autodeploy.service"
	dir := "/home/" + dispatchUser + "/.config/systemd/user"
	mustSudo(t, "install", "-d", "-o", dispatchUser, "-g", dispatchUser, "-m", "0700", dir)
	content := "[Unit]\nDescription=Dispatch automatic deployer\n[Service]\nType=simple\nEnvironment=HOME=/home/" + dispatchUser + "\nEnvironment=PATH=" + s.binDir + ":/usr/local/bin:/usr/bin:/bin\nEnvironment=REPO=" + repo + "\nEnvironment=COMPOSE_DIR=" + s.composeDir + "\nEnvironment=COMPOSE_PROJECT=" + s.project + "-dispatch\nEnvironment=BACKUPS=" + s.composeDir + "/updater-backups\nEnvironment=PG_DUMP_IMAGE=" + os.Getenv("ONEMACHINE_POSTGRES_IMAGE") + "\nEnvironment=ENVOY_INSTALLATION_STATE=" + s.stateDir + "/installation/state.json\nExecStart=/bin/bash " + s.root + "/release/scripts/autodeploy.sh\n[Install]\nWantedBy=default.target\n"
	stage := filepath.Join(t.TempDir(), unit)
	require.NoError(t, os.WriteFile(stage, []byte(content), 0o600))
	mustSudo(t, "install", "-o", dispatchUser, "-g", dispatchUser, "-m", "0644", stage, dir+"/"+unit)
	s.operatorCommand(t, "systemctl", "--user", "daemon-reload")
	if enabled {
		s.operatorCommand(t, "systemctl", "--user", "enable", "--now", unit)
	} else {
		s.operatorCommand(t, "systemctl", "--user", "disable", "--now", unit)
	}
	t.Cleanup(func() {
		_, _, _ = command(nil, commandBound, "sudo", "-n", "-u", dispatchUser, "--", "env", "XDG_RUNTIME_DIR=/run/user/"+uid, "systemctl", "--user", "disable", "--now", unit)
		_, _, _ = command(nil, commandBound, "sudo", "-n", "loginctl", "disable-linger", dispatchUser)
		_, _, _ = command(nil, commandBound, "sudo", "-n", "systemctl", "stop", "user@"+uid+".service")
	})
	return unit
}

func (s *scenario) updaterPolicy(t *testing.T) {
	require.True(t, s.host)
	state := s.installationState(t)
	s.assertUpdater(t)
	configured := s.operatorCommand(t, "systemctl", "--user", "cat", s.updaterUnit)
	require.Contains(t, configured, "/release/scripts/autodeploy.sh")
	require.NotContains(t, configured, "sleep infinity")
	s.updaterMove(t)
	s.assertUpdater(t)
	s.evidence(t, "updater-policy.json", map[string]any{"updater": state["updater"], "preserved": true, "actual_program": "autodeploy.sh"})
}

func (s *scenario) serializeAdoption(t *testing.T) {
	t.Helper()
	before := s.dispatchContainer(t)
	original := mustSudo(t, "cat", s.envFile)
	var legacy strings.Builder
	for _, line := range strings.Split(original, "\n") {
		if !strings.HasPrefix(line, "ENVOY_INSTALLATION_STATE=") {
			legacy.WriteString(line + "\n")
		}
	}
	s.restoreEnvironment(t, legacy.String())
	defer s.restoreEnvironment(t, original)
	blocker := exec.Command("docker", "exec", "-i", s.dispatchPG, "psql", "-X", "-q", "-v", "ON_ERROR_STOP=1", "-U", "postgres", "-d", "dispatch_scenario", "-c", "SET application_name='setup-old-deploy-barrier'; BEGIN; LOCK schema_migrations IN ACCESS EXCLUSIVE MODE; SELECT pg_sleep(600)")
	var blocked syncBuffer
	blocker.Stdout, blocker.Stderr = &blocked, &blocked
	require.NoError(t, blocker.Start())
	defer func() {
		s.dispatchQuery(t, "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE application_name='setup-old-deploy-barrier'")
		_ = blocker.Wait()
	}()
	require.True(t, testwait.Holds(commandBound, 50*time.Millisecond, func() bool {
		return s.dispatchQuery(t, "SELECT count(*) FROM pg_locks l JOIN pg_stat_activity a USING(pid) WHERE a.application_name='setup-old-deploy-barrier' AND l.mode='AccessExclusiveLock' AND l.granted") == "1"
	}))
	script := `printf 'old-deploy-pid %s\n' "$$"; . "$1"; deploy "$2" "$3" "$4"`
	target := s.taggedImage(t, "old-autodeploy")
	args := []string{"-n", "-u", dispatchUser, "--", "/usr/bin/setsid", "-w", "env", "COMPOSE_DIR=" + s.composeDir, "COMPOSE_PROJECT=" + s.project + "-dispatch", "BACKUPS=" + s.composeDir + "/updater-backups", "PG_DUMP_IMAGE=" + os.Getenv("ONEMACHINE_POSTGRES_IMAGE"), "bash", "-c", script, "old-autodeploy", s.root + "/release/scripts/autodeploy.sh", target, s.imageTag(t), ""}
	old := exec.Command("sudo", args...)
	stdout, err := old.StdoutPipe()
	require.NoError(t, err)
	var output syncBuffer
	old.Stderr = &output
	require.NoError(t, old.Start())
	reader := bufio.NewReader(stdout)
	line, err := reader.ReadString('\n')
	require.NoError(t, err)
	pid := integer(t, strings.TrimSpace(strings.TrimPrefix(line, "old-deploy-pid ")))
	ended := make(chan error, 1)
	go func() {
		scanner := bufio.NewScanner(reader)
		for scanner.Scan() {
			_, _ = output.Write(append(scanner.Bytes(), '\n'))
		}
		ended <- old.Wait()
	}()
	defer func() {
		_, _, _ = command(nil, commandBound, "sudo", "-n", "kill", "-KILL", "--", "-"+strconv.Itoa(pid))
	}()
	require.True(t, testwait.Holds(commandBound, 50*time.Millisecond, func() bool {
		return s.dispatchQuery(t, "SELECT count(*) FROM pg_stat_activity WHERE pid <> pg_backend_pid() AND wait_event_type='Lock' AND query LIKE '%select version from schema_migrations%'") != "0"
	}), "actual autodeploy never entered its real schema read: %s", output.String())
	process := s.startLifecycleAt(t, "adopt", "paused", s.adoptArguments...)
	require.True(t, testwait.Holds(commandBound, 50*time.Millisecond, func() bool {
		return strings.Contains(process.output.String(), "single-node: saved\n")
	}), "adoption never saved intended updater state: %s", process.output.String())
	_, _, err = command(nil, commandBound, "sudo", "-n", "-u", dispatchUser, "--", "flock", "--nonblock", "--conflict-exit-code", "73", s.composeDir, "true")
	require.Equal(t, 73, exitCode(err), "actual autodeploy did not hold the shared directory lock")
	require.Equal(t, "saved", s.journal(t)["phase"], "adoption reached compatibility while the old deploy held its lock")
	process.mu.Lock()
	require.NotContains(t, process.seen, "paused")
	process.mu.Unlock()
	require.Equal(t, before.State.StartedAt, s.dispatchContainer(t).State.StartedAt)
	mustSudo(t, "kill", "-KILL", "--", "-"+strconv.Itoa(pid))
	select {
	case <-ended:
	case <-time.After(commandBound):
		t.Fatal("cancelled old autodeploy did not stop")
	}
	s.dispatchQuery(t, "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE application_name='setup-old-deploy-barrier'")
	process.stoppedAt(t, "paused")
	process.kill(t)
	stdoutText, stderr, err := s.lifecycle(upBound, "recover")
	require.NoError(t, err, "%s%s", stdoutText, stderr)
	s.refreshDispatchID(t)
	s.waitDispatch(t)
	s.concurrentProof = map[string]any{"old_program": "autodeploy.sh deploy", "blocked_at": "real schema read", "journal_before_old_cancelled": "saved", "serving_process_preserved": true, "output": output.String()}
	s.evidence(t, "concurrent-deploy.json", s.concurrentProof)
}

func (s *scenario) concurrentDeploy(t *testing.T) {
	require.NotEmpty(t, s.concurrentProof, "host adoption never exercised an actual in-flight autodeploy")
}
