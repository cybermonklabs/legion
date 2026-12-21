//go:build linux

package tools

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

// cancellationImageEnv names the tag of the image the cancellation proof's containers run: busybox,
// which //tools/quality/internal/tools:tools_docker_test, a requires-docker test
// (bazel/sh/defs.bzl), loads into its Docker (//bazel/images:ci_busybox) and names here, so no
// start pulls it.
const cancellationImageEnv = "QUALITY_TEST_DOCKER_IMAGE"

// This case is deliberately independent of QUALITY_REQUIRE_TOOLS. tools_docker_test runs it, with
// its image loaded and named in cancellationImageEnv; outside Bazel, where no target names one, it
// skips, and on GitHub Actions it fails instead, since there every run of it is that target's.
func TestDockerCancellationRemovesOnlyItsOwnedContainer(t *testing.T) {
	image := os.Getenv(cancellationImageEnv)
	if image == "" {
		const why = cancellationImageEnv + " names no loaded image: tools_docker_test loads busybox and names its tag there"
		if os.Getenv("GITHUB_ACTIONS") == "true" {
			t.Fatal(why)
		}
		t.Skip(why)
	}
	if !onPath("docker") {
		t.Fatal("tools_docker_test loads its image with docker, so docker must be on PATH for the owned-container cancellation proof")
	}
	root := t.TempDir()
	ctx, stop := context.WithTimeout(context.Background(), 2*time.Minute)
	defer stop()
	info, err := command(ctx, root, nil, "docker", "info", "--format", "{{.ServerVersion}}")
	if err != nil || info.Exit != 0 || strings.TrimSpace(string(info.Stdout)) == "" {
		t.Fatalf("the test's Docker daemon is unavailable: %+v, %v", info, err)
	}
	target := startDockerContainer(t, ctx, root, image)
	sibling := startDockerContainer(t, ctx, root, image)
	targetID := waitDockerContainer(t, ctx, root, target.name)
	siblingID := waitDockerContainer(t, ctx, root, sibling.name)
	if targetID == siblingID {
		t.Fatal("fixture containers have the same ID")
	}
	t.Logf("owned target %s; sibling %s", targetID, siblingID)
	started := time.Now()
	target.cancel()
	target.wait(t)
	returned := time.Since(started)
	if returned >= 10*time.Second {
		t.Fatalf("Docker cancellation took %v, outside the 10s abandonment allowance", returned)
	}
	requireDockerContainerRemoved(t, ctx, root, targetID)
	if got := waitDockerContainer(t, ctx, root, sibling.name); got != siblingID {
		t.Fatalf("cancelling the target changed its sibling: ID %s, want %s", got, siblingID)
	}
	t.Logf("target command returned after %v; exact container absent after %v; sibling still running", returned, time.Since(started))
	sibling.cancel()
	sibling.wait(t)
	requireDockerContainerRemoved(t, ctx, root, siblingID)
}

type dockerContainer struct {
	name   string
	cancel context.CancelFunc
	done   chan struct{}
	err    error
}

func startDockerContainer(t *testing.T, parent context.Context, root, image string) *dockerContainer {
	t.Helper()
	ctx, cancel := context.WithCancel(parent)
	c := &dockerContainer{name: "quality-cancel-" + strings.ToLower(rand.Text()), cancel: cancel, done: make(chan struct{})}
	t.Cleanup(func() {
		cancel()
		c.wait(t)
		// Exact owned name only, including a failure before readiness could record its ID.
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		out, err := command(cleanup, root, nil, "docker", "rm", "-f", "-v", c.name)
		if err != nil || out.Exit != 0 {
			t.Errorf("fixture removal of %s: %+v, %v", c.name, out, err)
		}
	})
	go func() {
		_, c.err = dockerRunNamed(ctx, root, c.name, dockerCleanupWait, "--cpus", "0.25", "--memory", "64m", "--entrypoint", "sh", image,
			"-c", "echo quality-container-ready; exec sleep 300")
		close(c.done)
	}()
	return c
}

func (c *dockerContainer) wait(t *testing.T) {
	t.Helper()
	select {
	case <-c.done:
		if !errors.Is(c.err, context.Canceled) {
			t.Errorf("container command %s = %v, want context.Canceled", c.name, c.err)
		}
	case <-time.After(10 * time.Second):
		t.Errorf("container command %s did not finish cancellation within 10s", c.name)
	}
}

func waitDockerContainer(t *testing.T, parent context.Context, root, name string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	var last output
	for ctx.Err() == nil {
		out, err := command(ctx, root, nil, "docker", "inspect", "--format", "{{.Id}} {{.State.Running}}", name)
		// An inspect the bound cut off says nothing of the container, so the failure below names
		// the last one that finished.
		if ctx.Err() == nil {
			last = out
		}
		if err == nil && out.Exit == 0 {
			fields := strings.Fields(string(out.Stdout))
			if len(fields) == 2 && len(fields[0]) == 64 && fields[1] == "true" {
				logs, err := command(ctx, root, nil, "docker", "logs", fields[0])
				if err == nil && logs.Exit == 0 && strings.Contains(string(logs.Stdout), "quality-container-ready") {
					return fields[0]
				}
			}
		}
		select {
		case <-ctx.Done():
		case <-time.After(25 * time.Millisecond):
		}
	}
	t.Fatalf("owned container %s did not become ready: %+v, %v", name, last, ctx.Err())
	return ""
}

// requireDockerContainerRemoved waits for Docker to report the container absent. A cancellation's
// `docker rm -f` can outlast the cleanup's allowance (dockerCleanupWait) on a loaded machine, and
// the daemon finishes the removal it began after the client gave up, so a single read right after
// the run returns finds a container that is on its way out.
func requireDockerContainerRemoved(t *testing.T, parent context.Context, root, id string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	var (
		last    output
		lastErr error
	)
	for ctx.Err() == nil {
		out, err := command(ctx, root, nil, "docker", "inspect", id)
		if dockerInspectReportsContainerAbsent(out, err, id) {
			return
		}
		// An inspect the bound cut off says nothing of the container, so the failure below names
		// the last one that finished.
		if ctx.Err() == nil {
			last, lastErr = out, err
		}
		select {
		case <-ctx.Done():
		case <-time.After(25 * time.Millisecond):
		}
	}
	state, stateErr := command(parent, root, nil, "docker", "inspect", "--format", "{{.State.Status}}", id)
	t.Fatalf("owned container %s was not removed within 30 s: at the bound Docker read its state as %q (stderr %q, %v); the last inspect that finished before it: %+v, %v",
		id, strings.TrimSpace(string(state.Stdout)), strings.TrimSpace(string(state.Stderr)), stateErr, last, lastErr)
}

// dockerInspectReportsContainerAbsent reports whether a failed inspect printed Docker's not-found
// diagnostic for exactly id on a line of its own: plain, after "Error: ", or after
// "Error response from daemon: ", in any letter case.
func dockerInspectReportsContainerAbsent(out output, err error, id string) bool {
	if err != nil || out.Exit == 0 {
		return false
	}
	for line := range strings.Lines(string(out.Stderr)) {
		line = strings.TrimSpace(line)
		if len(line) < len(id) || !strings.EqualFold(line[len(line)-len(id):], id) {
			continue
		}
		diagnostic := line[:len(line)-len(id)]
		for _, prefix := range [...]string{"Error: ", "Error response from daemon: "} {
			if len(diagnostic) > len(prefix) && strings.EqualFold(diagnostic[:len(prefix)], prefix) {
				diagnostic = diagnostic[len(prefix):]
				break
			}
		}
		if strings.EqualFold(diagnostic, "No such object: ") || strings.EqualFold(diagnostic, "No such container: ") {
			return true
		}
	}
	return false
}

func TestDockerInspectReportsContainerAbsent(t *testing.T) {
	const id = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	for _, tc := range []struct {
		name string
		out  output
		err  error
		want bool
	}{
		{
			name: "capitalized object not found",
			out:  output{Exit: 1, Stderr: []byte("No such object: " + id + "\n")},
			want: true,
		},
		{
			name: "capitalized container not found",
			out:  output{Exit: 1, Stderr: []byte("No such container: " + id + "\n")},
			want: true,
		},
		{
			name: "lower-case error-prefixed object not found",
			out:  output{Exit: 1, Stderr: []byte("error: no such object: " + id + "\n")},
			want: true,
		},
		{
			name: "error-prefixed object not found",
			out:  output{Exit: 1, Stderr: []byte("Error: No such object: " + id + "\n")},
			want: true,
		},
		{
			name: "daemon-prefixed object not found",
			out:  output{Exit: 1, Stderr: []byte("Error response from daemon: No such object: " + id + "\n")},
			want: true,
		},
		{
			name: "daemon-prefixed container not found",
			out:  output{Exit: 1, Stderr: []byte("Error response from daemon: No such container: " + id + "\n")},
			want: true,
		},
		{
			name: "mixed-case container not found",
			out:  output{Exit: 1, Stderr: []byte("ErRoR: nO sUcH cOnTaInEr: " + strings.ToUpper(id) + "\n")},
			want: true,
		},
		{
			name: "not found among diagnostic lines",
			out:  output{Exit: 1, Stderr: []byte("warning: inspect diagnostic follows\nNo such object: " + id + " \r\n")},
			want: true,
		},
		{
			name: "unrelated inspect failure",
			out:  output{Exit: 1, Stderr: []byte("permission denied while trying to connect to the Docker daemon socket\n")},
		},
		{
			name: "unrelated text before not-found diagnostic",
			out:  output{Exit: 1, Stderr: []byte("permission denied while opening No such object: " + id + "\n")},
		},
		{
			name: "successful inspect",
			out:  output{Stdout: []byte(`[{"Id":"` + id + `","State":{"Status":"running","Running":true}}]`)},
		},
		{
			name: "successful inspect of removing container",
			out:  output{Stdout: []byte(`[{"Id":"` + id + `","State":{"Status":"removing","Running":false}}]`)},
		},
		{
			name: "successful inspect with not-found stderr",
			out:  output{Stderr: []byte("No such object: " + id + "\n")},
		},
		{
			name: "another container ID",
			out:  output{Exit: 1, Stderr: []byte("No such object: " + id[:len(id)-1] + "0\n")},
		},
		{
			name: "partial container ID",
			out:  output{Exit: 1, Stderr: []byte("No such object: " + id[:12] + "\n")},
		},
		{
			name: "container ID with extra suffix",
			out:  output{Exit: 1, Stderr: []byte("No such object: " + id + "0\n")},
		},
		{
			name: "container ID with extra prefix",
			out:  output{Exit: 1, Stderr: []byte("No such object: 0" + id + "\n")},
		},
		{
			name: "not-found text only on stdout",
			out:  output{Exit: 1, Stdout: []byte("No such object: " + id + "\n")},
		},
		{
			name: "command error with not-found stderr",
			out:  output{Exit: 1, Stderr: []byte("No such object: " + id + "\n")},
			err:  errors.New("inspect could not start"),
		},
		{
			name: "deadline error with not-found stderr",
			out:  output{Exit: 1, Stderr: []byte("No such object: " + id + "\n")},
			err:  context.DeadlineExceeded,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := dockerInspectReportsContainerAbsent(tc.out, tc.err, id); got != tc.want {
				t.Fatalf("inspect absence = %t, want %t: %+v, %v", got, tc.want, tc.out, tc.err)
			}
		})
	}
}
