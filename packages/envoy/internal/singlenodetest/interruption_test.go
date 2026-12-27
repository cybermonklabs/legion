//go:build onemachine

package singlenodetest

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type phaseProcess struct {
	command *exec.Cmd
	phase   chan string
	ended   chan error
	output  syncBuffer
	mu      sync.Mutex
	seen    []string
	pid     int
	started chan int
}

func (s *scenario) startLifecycleAt(t *testing.T, operation, stopAt string, extra ...string) *phaseProcess {
	t.Helper()
	uid := s.settings["ENVOY_DISPATCH_OPERATOR_UID"]
	args := []string{"-n", "-u", dispatchUser, "--", "env", "PG_DUMP_IMAGE=" + os.Getenv("ONEMACHINE_POSTGRES_IMAGE"), "XDG_RUNTIME_DIR=/run/user/" + uid, "DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/" + uid + "/bus", "/usr/bin/setsid", "-w", "/bin/bash", "-c", `printf 'lifecycle-pid %s\n' "$$"; exec "$@"`, "phase-lifecycle", s.composeDir + "/single-node.sh", operation, "--env-file", s.envFile, "--project", s.project}
	if s.override != "" {
		args = append(args, "--override-file", s.override)
	}
	args = append(args, extra...)
	process := &phaseProcess{command: exec.Command("sudo", args...), phase: make(chan string, 16), ended: make(chan error, 1), started: make(chan int, 1)}
	stdout, err := process.command.StdoutPipe()
	require.NoError(t, err)
	process.command.Stderr = &process.output
	require.NoError(t, process.command.Start())
	go func() {
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			line := scanner.Text()
			_, _ = process.output.Write([]byte(line + "\n"))
			if value, ok := strings.CutPrefix(line, "lifecycle-pid "); ok {
				pid, err := strconv.Atoi(value)
				if err == nil {
					process.pid = pid
					process.started <- pid
				}
			}
			if phase, ok := strings.CutPrefix(line, "single-node: "); ok {
				process.mu.Lock()
				process.seen = append(process.seen, phase)
				process.mu.Unlock()
				if phase == stopAt {
					_, _, _ = command(nil, commandBound, "sudo", "-n", "kill", "-STOP", "--", "-"+strconv.Itoa(process.pid))
					process.phase <- phase
				}
			}
		}
		process.ended <- process.command.Wait()
	}()
	select {
	case <-process.started:
	case <-time.After(commandBound):
		t.Fatal("lifecycle process did not identify its process group")
	}
	t.Cleanup(func() {
		_, _, _ = command(nil, commandBound, "sudo", "-n", "kill", "-CONT", "--", "-"+strconv.Itoa(process.pid))
		_, _, _ = command(nil, commandBound, "sudo", "-n", "kill", "-KILL", "--", "-"+strconv.Itoa(process.pid))
	})
	return process
}

func (p *phaseProcess) stoppedAt(t *testing.T, wanted string) {
	t.Helper()
	timer := time.NewTimer(upBound)
	defer timer.Stop()
	select {
	case phase := <-p.phase:
		require.Equal(t, wanted, phase)
	case err := <-p.ended:
		t.Fatalf("lifecycle ended before phase %s: %v\n%s", wanted, err, p.output.String())
	case <-timer.C:
		t.Fatalf("lifecycle did not reach %s\n%s", wanted, p.output.String())
	}
}

func (p *phaseProcess) kill(t *testing.T) {
	t.Helper()
	mustSudo(t, "kill", "-KILL", "--", "-"+strconv.Itoa(p.pid))
	select {
	case <-p.ended:
	case <-time.After(commandBound):
		t.Fatal("interrupted lifecycle did not end")
	}
}

func (s *scenario) journal(t *testing.T) map[string]any {
	t.Helper()
	var journal map[string]any
	require.NoError(t, json.Unmarshal([]byte(mustSudo(t, "cat", s.stateDir+"/installation/journal.json")), &journal))
	return journal
}

func (s *scenario) interruptedLifecycle(t *testing.T) {
	require.True(t, s.host)
	identity := s.identityDigest(t)
	before := s.installationState(t)
	observations := map[string]any{}
	for _, phase := range []string{"saved", "paused", "stopped", "committed"} {
		target := s.taggedImage(t, "interrupted-"+phase)
		process := s.startLifecycleAt(t, "update", phase, "--image-tag", target)
		process.stoppedAt(t, phase)
		journal := s.journal(t)
		require.Equal(t, phase, journal["phase"])
		process.kill(t)
		stdout, stderr, err := s.lifecycle(upBound, "recover")
		require.NoError(t, err, "recover interrupted %s: %s%s", phase, stdout, stderr)
		s.refreshDispatchID(t)
		s.waitDispatch(t)
		require.Equal(t, identity, s.identityDigest(t))
		require.Equal(t, before["updater"], s.installationState(t)["updater"])
		observations[phase] = map[string]any{"interrupted": journal, "recovered": s.journal(t), "image": s.runningDispatchImage(t)}
	}
	s.evidence(t, "interrupted-lifecycle.json", observations)
}

func (s *scenario) failedReplacement(t *testing.T) {
	require.True(t, s.host)
	before := s.installationState(t)
	identity := s.identityDigest(t)
	observations := map[string]any{}
	for _, fault := range []string{"startup", "health", "signin"} {
		image := s.failureImage(t, fault)
		stdout, stderr, err := s.lifecycle(upBound, "update", "--image-tag", image)
		require.Error(t, err, "failed %s replacement committed", fault)
		journal := s.journal(t)
		require.Equal(t, "rolled-back", journal["phase"], "failure %s did not safely recover: %s%s", fault, stdout, stderr)
		s.refreshDispatchID(t)
		s.waitDispatch(t)
		require.Equal(t, identity, s.identityDigest(t))
		require.Equal(t, before["updater"], s.installationState(t)["updater"])
		observations[fault] = map[string]any{"journal": journal, "output": stdout + stderr, "delivery_claim": false}
	}
	for _, schema := range []string{"changed", "unreadable"} {
		target := s.taggedImage(t, "schema-"+schema)
		process := s.startLifecycleAt(t, "update", "stopped", "--image-tag", target)
		process.stoppedAt(t, "stopped")
		if schema == "changed" {
			s.dispatchQuery(t, "INSERT INTO schema_migrations(version) VALUES (99999999999999)")
		} else {
			mustDocker(t, "stop", "--time", "30", s.dispatchPG)
		}
		process.kill(t)
		stdout, stderr, err := s.lifecycle(upBound, "recover")
		require.Error(t, err, "%s schema restarted previous image", schema)
		require.Equal(t, "forward-recovery", s.journal(t)["phase"])
		observations[schema] = map[string]any{"journal": s.journal(t), "output": stdout + stderr, "delivery_claim": false}
		if schema == "changed" {
			s.dispatchQuery(t, "DELETE FROM schema_migrations WHERE version=99999999999999")
		} else {
			mustDocker(t, "start", s.dispatchPG)
		}
		stdout, stderr, err = s.lifecycle(upBound, "recover")
		require.NoError(t, err, "safe test fixture recovery after restoring readable unchanged schema: %s%s", stdout, stderr)
		s.refreshDispatchID(t)
		s.waitDispatch(t)
	}
	s.evidence(t, "failed-replacement.json", observations)
}

func (s *scenario) failureImage(t *testing.T, fault string) string {
	t.Helper()
	dir := t.TempDir()
	wrapper := `#!/bin/sh
case "${1-}" in config|versions|migrate) exec /usr/local/bin/envoy-dispatch-real "$@";; esac
`
	switch fault {
	case "startup":
		wrapper += "exit 78\n"
	case "health":
		wrapper += "exec sleep 600\n"
	case "signin":
		wrapper += "export DISPATCH_SERVER_URL=http://127.0.0.1:1\nexec /usr/local/bin/envoy-dispatch-real \"$@\"\n"
	default:
		t.Fatalf("unknown replacement fault %s", fault)
	}
	require.NoError(t, os.WriteFile(filepath.Join(dir, "dispatch"), []byte(wrapper), 0o755))
	dockerfile := "FROM " + s.envoyImage + "\nUSER root\nRUN mv /usr/local/bin/envoy-dispatch /usr/local/bin/envoy-dispatch-real\nCOPY --chmod=755 dispatch /usr/local/bin/envoy-dispatch\nUSER envoy\n"
	require.NoError(t, os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte(dockerfile), 0o644))
	tag := fmt.Sprintf("%040x", time.Now().UnixNano())
	mustDocker(t, "build", "--network", "none", "-t", envoyRepository+":"+tag, dir)
	t.Cleanup(func() { _, _, _ = command(nil, commandBound, "docker", "image", "rm", envoyRepository+":"+tag) })
	return tag
}
