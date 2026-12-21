//go:build smoke

package smoke

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/testcontainers/testcontainers-go"
	tcexec "github.com/testcontainers/testcontainers-go/exec"
)

func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }

// rdsBundleInImage is where the Envoy image ships the RDS CA bundle (docker/Dockerfile).
const rdsBundleInImage = "/etc/ssl/rds/global-bundle.pem"

// TestRDSBundle checks the RDS CA bundle in the image: the file at rdsBundleInImage is the one the
// repository vendors, byte for byte, and Go's system root pool, loaded inside the image as every
// binary there loads it, holds none of its certificates, while a pool made from the bundle holds
// all of them. A bundle copied under /etc/ssl/certs, which crypto/x509 reads file by file, would
// make every binary in the image trust each RDS CA for every TLS connection. The probe is a small
// static program (systemroots) for the image's architecture, which is this host's.
func TestRDSBundle(t *testing.T) {
	t.Parallel()
	image := smokeImage(t)
	ctx := context.Background()

	probe := cmdtest.BuildCommand(t, systemrootsCommand())

	container, err := testcontainers.Run(ctx, image,
		testcontainers.WithEntrypoint("sleep", "300"),
		testcontainers.WithFiles(testcontainers.ContainerFile{HostFilePath: probe, ContainerFilePath: "/tmp/systemroots", FileMode: 0o755}),
		// The image only sleeps while the probe reads its root pool.
		capped(1, 256),
	)
	// PID 1 is sleep, which installs no handler for SIGTERM, and the kernel ignores such a signal
	// for a PID 1: a default stop waits out its whole 10-s grace (testcontainers.NewTerminateOptions)
	// before it kills the container, and a stop timeout of 0 kills it at once.
	testcontainers.CleanupContainer(t, container, testcontainers.StopTimeout(0))
	if err != nil {
		t.Fatalf("start the image: %v", err)
	}

	shipped, err := container.CopyFileFromContainer(ctx, rdsBundleInImage)
	if err != nil {
		t.Fatalf("read %s from the image: %v", rdsBundleInImage, err)
	}
	defer shipped.Close()
	got, err := io.ReadAll(shipped)
	if err != nil {
		t.Fatalf("read %s from the image: %v", rdsBundleInImage, err)
	}
	want, err := os.ReadFile("../../docker/rds-global-bundle.pem")
	if err != nil {
		t.Fatalf("read the vendored bundle: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("%s in the image (%d bytes) is not docker/rds-global-bundle.pem (%d bytes)", rdsBundleInImage, len(got), len(want))
	}

	code, output, err := container.Exec(ctx, []string{"/tmp/systemroots", rdsBundleInImage}, tcexec.Multiplexed())
	if err != nil {
		t.Fatalf("run the systemroots probe in the image: %v", err)
	}
	printed, err := io.ReadAll(output)
	if err != nil {
		t.Fatalf("read the probe's output: %v", err)
	}
	report := strings.TrimSpace(string(printed))
	t.Logf("systemroots in the image: %s", report)
	if code != 0 {
		t.Fatalf("the systemroots probe exited %d: %s", code, report)
	}
	var system, bundle, total int
	if _, err := fmt.Sscanf(report, "system=%d bundle=%d total=%d", &system, &bundle, &total); err != nil {
		t.Fatalf("the probe printed %q: %v", report, err)
	}
	if total == 0 || bundle != total {
		t.Fatalf("a pool made from the bundle holds %d of its %d certificates; the probe cannot tell whether the system pool holds any", bundle, total)
	}
	if system != 0 {
		t.Fatalf("Go's system root pool in the image holds %d of the RDS bundle's %d certificates: every binary there trusts them for every TLS connection", system, total)
	}
}

// systemrootsCommand is the probe's build: under Bazel the declared go_binary, pure Go
// (ENVOY_TEST_BINARIES, which refuses an environment beside it); elsewhere the host go builds it
// static, for linux and this host's architecture.
func systemrootsCommand() cmdtest.Command {
	command := cmdtest.Command{Name: "systemroots", Target: "./systemroots"}
	if _, declared := os.LookupEnv("ENVOY_TEST_BINARIES"); !declared {
		command.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+runtime.GOARCH)
	}
	return command
}
