//go:build smoke

package smoke

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/testcontainers/testcontainers-go"
	tcexec "github.com/testcontainers/testcontainers-go/exec"
)

func TestMain(m *testing.M) {
	if os.Getenv("TEST_SRCDIR") != "" {
		os.Exit(testwait.Run(m))
	}
	os.Exit(cmdtest.Main(m))
}

// rdsBundleInImage is where the Envoy image ships the RDS CA bundle (docker/Dockerfile).
const rdsBundleInImage = "/etc/ssl/rds/global-bundle.pem"

// TestRDSBundle checks the RDS CA bundle in the image: the file at rdsBundleInImage is the one the
// repository vendors, byte for byte, and Go's system root pool, loaded inside the image as every
// binary there loads it, holds none of its certificates, while a pool made from the bundle holds
// all of them. A bundle copied under /etc/ssl/certs, which crypto/x509 reads file by file, would
// make every binary in the image trust each RDS CA for every TLS connection.
func TestRDSBundle(t *testing.T) {
	t.Parallel()
	image := smokeImage(t)
	ctx := context.Background()

	probe, err := os.Open(systemrootsProbe(t))
	if err != nil {
		t.Fatalf("open the systemroots probe: %v", err)
	}
	defer probe.Close()

	container, err := testcontainers.Run(ctx, image,
		testcontainers.WithEntrypoint("sleep", "300"),
		testcontainers.WithFiles(testcontainers.ContainerFile{Reader: probe, ContainerFilePath: "/tmp/systemroots", FileMode: 0o755}),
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
		failInContainer(t, ctx, container, "read %s from the image: %v", rdsBundleInImage, err)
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
		failInContainer(t, ctx, container, "run the systemroots probe in the image: %v", err)
	}
	printed, err := io.ReadAll(output)
	if err != nil {
		t.Fatalf("read the probe's output: %v", err)
	}
	t.Logf("systemroots in the image: %s", printed)
	if code != 0 {
		failInContainer(t, ctx, container, "the systemroots probe exited %d: %s", code, printed)
	}
	var report struct {
		System *int `json:"system"`
		Bundle int  `json:"bundle"`
		Total  int  `json:"total"`
	}
	if err := json.Unmarshal(printed, &report); err != nil {
		t.Fatalf("decode the probe's output %q: %v", printed, err)
	}
	if report.Total <= 0 || report.Bundle != report.Total {
		t.Fatalf("a pool made from the bundle holds %d of its %d certificates; the probe cannot tell whether the system pool holds any", report.Bundle, report.Total)
	}
	if report.System == nil {
		t.Fatal("the probe did not report a system root count")
	}
	if *report.System != 0 {
		t.Fatalf("Go's system root pool in the image holds %d of the RDS bundle's %d certificates; the system pool must hold none", *report.System, report.Total)
	}
}

func systemrootsProbe(t *testing.T) string {
	t.Helper()
	if root := os.Getenv("TEST_SRCDIR"); root != "" {
		path := os.Getenv("ENVOY_SMOKE_SYSTEMROOTS")
		if path == "" {
			t.Fatal("Bazel did not set ENVOY_SMOKE_SYSTEMROOTS to the probe runfile")
		}
		return filepath.Join(root, path)
	}
	// Direct go test in the release workflow has no Bazel runfiles. Build only the probe,
	// not the already-built release image.
	return cmdtest.BuildCommand(t, cmdtest.Command{
		Name:   "systemroots",
		Target: "./systemroots",
		Env:    append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+runtime.GOARCH),
	})
}
