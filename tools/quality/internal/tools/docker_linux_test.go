//go:build linux

package tools

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

// shellcheckImageEnv names the tag tools_docker_test's Docker holds ShellCheckImage under, which
// its target passes from bazel/images/tags.bzl: that Docker cannot pull, and a loaded tarball
// records no registry digest, so a container of ShellCheckImage's digest reference would pull.
const shellcheckImageEnv = "LEGION_TEST_SHELLCHECK_IMAGE"

// loadedShellCheckImage returns value, shellcheckImageEnv's value, as the image the cancellation
// proof starts. A loaded tag ends in the first eight hex of its row's digest (bazel/images/tags.bzl),
// so it refuses an empty value, a target that loads no image, and one that ends otherwise, which
// names another image than ShellCheckImage, whose pass would say nothing of the image the report runs.
func loadedShellCheckImage(value string) (string, error) {
	if value == "" {
		return "", fmt.Errorf("%s is unset: the target passes the tag its loader loads ShellCheckImage under (bazel/images/tags.bzl), since its Docker cannot pull %s", shellcheckImageEnv, ShellCheckImage)
	}
	if want := "-" + ShellCheckImage[strings.LastIndex(ShellCheckImage, ":")+1:][:8]; !strings.HasSuffix(value, want) {
		return "", fmt.Errorf("%s is %s, which does not end in %s, the start of ShellCheckImage's digest: the target loads another image than %s", shellcheckImageEnv, value, want, ShellCheckImage)
	}
	return value, nil
}

// This case is deliberately independent of QUALITY_REQUIRE_TOOLS. It runs on GitHub Actions, in
// tools_docker_test, the part of tools_test that starts containers on the test Docker, into which
// its loader puts ShellCheckImage before the test. Real Docker proof runs only there, not in local
// pods or external compilation Jobs.
func TestDockerCancellationRemovesOnlyItsOwnedContainer(t *testing.T) {
	if os.Getenv("GITHUB_ACTIONS") != "true" {
		t.Skip("real Docker cancellation proof runs only on GitHub Actions")
	}
	if !onPath("docker") {
		t.Fatal("GitHub Actions must provide Docker for the owned-container cancellation proof")
	}
	root := t.TempDir()
	ctx, stop := context.WithTimeout(context.Background(), 2*time.Minute)
	defer stop()
	info, err := command(ctx, root, nil, "docker", "info", "--format", "{{.ServerVersion}}")
	if err != nil || info.Exit != 0 || strings.TrimSpace(string(info.Stdout)) == "" {
		t.Fatalf("Docker daemon is unavailable on the required CI surface: %+v, %v", info, err)
	}
	image, err := loadedShellCheckImage(os.Getenv(shellcheckImageEnv))
	if err != nil {
		t.Fatal(err)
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
		last = out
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

func TestLoadedShellCheckImageRefusesATagOfAnotherImage(t *testing.T) {
	for _, tc := range []struct {
		name  string
		value string
		want  string
	}{
		{
			name:  "the tag of the actionlint row, which its loader loads ShellCheckImage under",
			value: "ghcr.io/cybermonklabs/legion/ci:actionlint-1.7.12-b1934ee5",
			want:  "ghcr.io/cybermonklabs/legion/ci:actionlint-1.7.12-b1934ee5",
		},
		{name: "unset"},
		{name: "ShellCheckImage's digest reference, which the test Docker would pull", value: ShellCheckImage},
		{name: "the tag of another row", value: "ghcr.io/cybermonklabs/legion/ci:sqruff-v0.44.0-15cd95b8"},
		{name: "a tag that holds the digest's start but does not end in it", value: "ghcr.io/cybermonklabs/legion/ci:actionlint-b1934ee5-1.7.12"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := loadedShellCheckImage(tc.value)
			if tc.want != "" {
				if err != nil || got != tc.want {
					t.Fatalf("loadedShellCheckImage(%q) = %q, %v, want %q", tc.value, got, err, tc.want)
				}
				return
			}
			if err == nil {
				t.Fatalf("loadedShellCheckImage(%q) = %q, want a refusal", tc.value, got)
			}
			if !strings.Contains(err.Error(), shellcheckImageEnv) {
				t.Fatalf("refusal of %q names no %s: %v", tc.value, shellcheckImageEnv, err)
			}
		})
	}
}
