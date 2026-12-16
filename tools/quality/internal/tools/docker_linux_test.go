//go:build linux

package tools

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"
)

// This case is deliberately independent of QUALITY_REQUIRE_TOOLS. The Bazel route runs it in
// tools_docker_test, the requires-docker part of tools_test: it runs in the sandbox on the Docker
// CI's runner gives such a test, which cannot pull and whose containers reach nothing, and
// //bazel/images loads its one image there before it runs (BUILD.bazel, images). A run in CI
// without that Docker fails; any other run, a build-cluster pod among them, skips.
func TestDockerCancellationRemovesOnlyItsOwnedContainer(t *testing.T) {
	image := dockerProofImage()
	if !onPath("docker") {
		skipOrFail(t, "the owned-container cancellation proof needs docker on PATH")
	}
	root := t.TempDir()
	ctx, stop := context.WithTimeout(context.Background(), 2*time.Minute)
	defer stop()
	info, err := command(ctx, root, nil, "docker", "info", "--format", "{{.ServerVersion}}")
	if err != nil || info.Exit != 0 || strings.TrimSpace(string(info.Stdout)) == "" {
		skipOrFail(t, "no Docker daemon answers the owned-container cancellation proof: %+v, %v", info, err)
	}
	loaded, err := command(ctx, root, nil, "docker", "image", "inspect", "--format", "{{.Id}}", image)
	if err != nil || loaded.Exit != 0 {
		skipOrFail(t, "the fixture image %s is not loaded, and this test pulls none: under Bazel //bazel/images loads it before the test (exit %d, %v)", image, loaded.Exit, err)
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

// dockerProofImageVar names the image the fixture containers run: the tag //bazel/images loads
// into the test's Docker, which tools_docker_test sets (BUILD.bazel, images). A loaded image
// carries no registry digest, so a run under Bazel must name that tag: a digest reference would
// make the start a pull, and the Docker a requires-docker test gets cannot pull. A run outside
// Bazel sets nothing and takes ShellCheckImage, the digest the report itself runs, which such a
// run may already hold.
const dockerProofImageVar = "LEGION_TEST_SHELLCHECK_IMAGE"

func dockerProofImage() string {
	if image := os.Getenv(dockerProofImageVar); image != "" {
		return image
	}
	return ShellCheckImage
}

// skipOrFail ends the test with reason: as a failure in CI, where a requires-docker test runs on
// the Docker its runner gives it (.github/actions/setup-bazel/test-docker.sh) and a missing one
// is the runner's fault, and as a skip anywhere else, since a build-cluster pod and a checkout
// with no Docker run this package's other tests and must not fail on this one.
func skipOrFail(t *testing.T, reason string, args ...any) {
	t.Helper()
	if os.Getenv("CI") == "true" || os.Getenv("GITHUB_ACTIONS") == "true" {
		t.Fatalf(reason, args...)
	}
	t.Skipf(reason, args...)
}

type dockerContainer struct {
	name   string
	cancel context.CancelFunc
	done   chan struct{}
	err    error
}

// dockerRemovalRunning is the daemon's answer to a removal of a container it is already removing,
// which the cancellation path's own `docker rm -f` leaves running (docker.go, removeContainer).
var dockerRemovalRunning = regexp.MustCompile(`removal of container \S+ is already in progress`)

func startDockerContainer(t *testing.T, parent context.Context, root, image string) *dockerContainer {
	t.Helper()
	ctx, cancel := context.WithCancel(parent)
	c := &dockerContainer{name: "quality-cancel-" + strings.ToLower(rand.Text()), cancel: cancel, done: make(chan struct{})}
	t.Cleanup(func() {
		cancel()
		c.wait(t)
		// Exact owned name only, including a failure before readiness could record its ID. The
		// cancellation path's own removal may still be running, which the daemon answers with
		// "removal of container <name> is already in progress" (dockerRemovalRunning): the
		// container is going, so that answer is no failure of this test's cleanup.
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		out, err := command(cleanup, root, nil, "docker", "rm", "-f", "-v", c.name)
		if err != nil || (out.Exit != 0 && !dockerRemovalRunning.Match(out.Stderr)) {
			t.Errorf("fixture removal of %s: exit %d, %v\n%s", c.name, out.Exit, err, lastLines(out.Stderr, 5))
		}
	})
	go func() {
		_, c.err = dockerRunNamed(ctx, root, c.name, "--pull", "never", "--network", "none", "--cpus", "0.25", "--memory", "64m",
			"--entrypoint", "sh", image, "-c", "echo quality-container-ready; exec sleep 300")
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

// requireDockerContainerRemoved fails t unless the container id is gone within the five seconds
// the cancellation path gives its own removal (dockerCleanupWait). It reads until then rather
// than once: `docker rm -f` returns while the daemon is still removing the container, which a
// single read of a loaded machine catches as "removal is already in progress" and reads as a
// container that was never removed.
func requireDockerContainerRemoved(t *testing.T, parent context.Context, root, id string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(parent, dockerCleanupWait)
	defer cancel()
	var last output
	var lastErr error
	for ctx.Err() == nil {
		out, err := command(ctx, root, nil, "docker", "inspect", id)
		if dockerInspectReportsContainerAbsent(out, err, id) {
			return
		}
		last, lastErr = out, err
		select {
		case <-ctx.Done():
		case <-time.After(25 * time.Millisecond):
		}
	}
	t.Fatalf("owned container %s was still there %s after its removal: exit %d, %v\n%s\n%s",
		id, dockerCleanupWait, last.Exit, lastErr, lastLines(last.Stdout, 5), lastLines(last.Stderr, 5))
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
