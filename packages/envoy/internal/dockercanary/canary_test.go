// Package dockercanary checks what a requires-docker test is given and what it is denied
// (bazel/sh/defs.bzl): the images its target declared start, an image no target declared does
// not, and neither the test nor a container it starts reaches the internet. Without those, a
// container test's result is no function of its declared inputs, and caching it would serve a
// pass that the runner, not the tree, earned. It is the Docker counterpart of
// tools/testservices/sandboxcanary, which checks the sandbox of every other test.
package dockercanary

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

// The image the target loads, and one its target does not: both are rows of
// .github/ci-images.yaml, so the second is a reference the registry would serve, and only the
// closed daemon stops it. The BUILD file names both, so no test reads an image name of its own.
const (
	declaredEnv   = "LEGION_TEST_CANARY_IMAGE"
	undeclaredEnv = "LEGION_TEST_CANARY_UNDECLARED_IMAGE"
)

// closedCgroup names the cgroup whose only route out is loopback, which with-tools.sh joins
// before the test (.github/actions/setup-bazel/test-docker.sh). Outside CI a developer's Docker
// has none, and the two tests of the closed network say so rather than fail.
const closedCgroup = "LEGION_TEST_NET_CGROUP"

// Each attempt to reach something outside: a rejected packet answers at once, and a runner that
// dropped it instead answers no later than this.
const reachTimeout = 5 * time.Second

func image(t *testing.T, variable string) string {
	t.Helper()
	reference := os.Getenv(variable)
	if reference == "" {
		t.Fatalf("%s names no image: the target declares it (bazel/sh/defs.bzl, images)", variable)
	}
	return reference
}

// start runs the declared image as a server on its port 80 and returns the address Docker
// published it on, which is the address a Testcontainers test reads.
func start(t *testing.T) (testcontainers.Container, string) {
	t.Helper()
	ctx := t.Context()
	container, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		Started: true,
		ContainerRequest: testcontainers.ContainerRequest{
			Image:        image(t, declaredEnv),
			Cmd:          []string{"httpd", "-f", "-p", "80", "-h", "/etc"},
			ExposedPorts: []string{"80/tcp"},
			WaitingFor:   wait.ForListeningPort("80/tcp").WithStartupTimeout(time.Minute),
		},
	})
	if err != nil {
		t.Fatalf("start the declared image: %v", err)
	}
	t.Cleanup(func() { _ = container.Terminate(context.WithoutCancel(ctx)) })
	endpoint, err := container.PortEndpoint(ctx, "80/tcp", "http")
	if err != nil {
		t.Fatalf("read the published port: %v", err)
	}
	return container, endpoint
}

func TestTheDeclaredImageStartsAndItsPublishedPortAnswers(t *testing.T) {
	_, endpoint := start(t)
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, endpoint+"/hostname", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("read %s, the port Docker published: %v", endpoint, err)
	}
	defer func() { _ = response.Body.Close() }()
	if _, err := io.ReadAll(response.Body); err != nil {
		t.Fatalf("read the body of %s: %v", endpoint, err)
	}
	if response.StatusCode != http.StatusOK {
		t.Errorf("%s/hostname answered %s, not 200: the container serves /etc", endpoint, response.Status)
	}
}

// An image the target did not declare is in no test's key, so a test that could start one could
// pass on bytes nothing pinned. The daemon of a requires-docker test cannot pull, so the start
// fails; the reference is a real one, which that same daemon would serve had a target loaded it.
func TestAnImageNoTargetDeclaredCannotStart(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	reference := image(t, undeclaredEnv)
	container, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		Started:          true,
		ContainerRequest: testcontainers.ContainerRequest{Image: reference},
	})
	if err == nil {
		_ = container.Terminate(context.WithoutCancel(ctx))
		t.Fatalf("started %s, which no target declared: this Docker pulls, so an image outside the test's inputs decides its result", reference)
	}
	t.Logf("the start of the undeclared %s failed, as it must: %v", reference, err)
}

// closed reports whether this machine is the closed platform CI gives a requires-docker test. In
// CI it must be; on a developer's machine the tests below say what they did not check.
func closed(t *testing.T) bool {
	t.Helper()
	if os.Getenv(closedCgroup) != "" {
		return true
	}
	if os.Getenv("CI") != "" {
		t.Fatalf("%s is unset in CI: with-tools.sh had no cgroup to join, so nothing closed this test's network", closedCgroup)
	}
	t.Skipf("%s is unset, so this machine runs the test on its own Docker with its own network", closedCgroup)
	return false
}

func TestTheInternetIsClosedToTheTest(t *testing.T) {
	closed(t)
	for _, address := range []string{"1.1.1.1:443", "8.8.8.8:53"} {
		if conn, err := net.DialTimeout("tcp", address, reachTimeout); err == nil {
			_ = conn.Close()
			t.Errorf("reached %s: this test reaches the internet, so its result is no function of its inputs", address)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), reachTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://example.com", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := http.DefaultClient.Do(request)
	if err == nil {
		_ = response.Body.Close()
		t.Errorf("fetched https://example.com (%s): this test reaches the internet", response.Status)
	}
}

// A container reaches the internet through the daemon's own routing, which the test's cgroup does
// not bound: the daemon of a requires-docker test runs with no NAT for its bridge, so a container
// has no route out either.
func TestTheInternetIsClosedToAContainer(t *testing.T) {
	closed(t)
	container, _ := start(t)
	for _, command := range [][]string{
		{"nc", "-w", "5", "-z", "1.1.1.1", "443"},
		{"wget", "-T", "5", "-q", "-O", "-", "https://example.com"},
	} {
		code, reader, err := container.Exec(t.Context(), command)
		if err != nil {
			t.Fatalf("run %s in the container: %v", strings.Join(command, " "), err)
		}
		output, err := io.ReadAll(reader)
		if err != nil {
			t.Fatalf("read the output of %s: %v", strings.Join(command, " "), err)
		}
		if code == 0 {
			t.Errorf("%s succeeded in the container: a container of this test reaches the internet\n%s",
				strings.Join(command, " "), trimmed(output))
		}
	}
}

func trimmed(output []byte) string {
	text := strings.TrimSpace(string(output))
	if len(text) > 200 {
		return fmt.Sprintf("%s… (%d bytes)", text[:200], len(output))
	}
	return text
}
