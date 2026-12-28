//go:build smoke

package smoke

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testbridge"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testimage"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/testcontainers/testcontainers-go"
	tcexec "github.com/testcontainers/testcontainers-go/exec"
)

func TestMain(m *testing.M) {
	if underBazel() {
		os.Exit(testwait.Run(m))
	}
	os.Exit(cmdtest.Main(m))
}

const rdsBundleInImage = "/etc/ssl/rds/global-bundle.pem"

func TestRDSBundle(t *testing.T) {
	t.Parallel()
	if underBazel() {
		testArchiveRDSBundle(t)
		return
	}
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
		capped(1, 256),
		testbridge.NoPublish(),
	)
	testcontainers.CleanupContainer(t, container, testcontainers.StopTimeout(0))
	if err != nil {
		t.Fatalf("start the image: %v", err)
	}

	assertRDSBundle(t, readContainerFile(t, container, rdsBundleInImage), "../../docker/rds-global-bundle.pem")

	code, output, err := container.Exec(ctx, []string{"/tmp/systemroots", rdsBundleInImage}, tcexec.Multiplexed())
	if err != nil {
		failInContainer(t, ctx, container, "run the systemroots probe in the image: %v", err)
	}
	printed, err := io.ReadAll(output)
	if err != nil {
		t.Fatalf("read the probe's output: %v", err)
	}
	t.Logf("systemroots in the release image: %s", printed)
	if code != 0 {
		t.Fatalf("the systemroots probe exited %d: %s", code, printed)
	}
	assertRDSNotInSystemRoots(t, readSystemRootsReport(t, printed))
}

func testArchiveRDSBundle(t *testing.T) {
	t.Helper()
	image := openSmokeArchive(t)
	bundle := image.Path(t, rdsBundleInImage)
	assertRDSBundle(t, readArchiveFile(t, image, rdsBundleInImage), testimage.Runfile(t, "ENVOY_SMOKE_RDS_BUNDLE"))

	// Make the RDS bundle visible through an absolute link, like Debian's
	// certificate links. The probe must detect the leak before we remove it.
	root := openArchiveRoot(t, image)
	defer root.Close()
	control := strings.TrimPrefix(publicCADir, "/") + "/smoke-rds-control.pem"
	if err := root.Symlink(rdsBundleInImage, control); err != nil {
		t.Fatalf("create an absolute RDS link in the extracted certificate directory: %v", err)
	}

	probe := testimage.Runfile(t, "ENVOY_SMOKE_SYSTEMROOTS")
	testimage.AssertStatic(t, probe, runtime.GOARCH)
	env := archiveEnv(t, image, slices.Clone(image.Config.Env))
	systemRoots := func(path string) systemRootsReport {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), probe, path)
		cmd.Env = env
		printed, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("systemroots probe for %s: %v\n%s", path, err, printed)
		}
		t.Logf("systemroots probe for %s: %s", path, printed)
		return readSystemRootsReport(t, printed)
	}

	injected := systemRoots(bundle)
	if *injected.System != injected.Total {
		t.Fatalf("the extracted system pool trusts %d of the %d RDS certificates linked from %s", *injected.System, injected.Total, publicCADir)
	}
	if err := root.Remove(control); err != nil {
		t.Fatalf("remove the RDS control link before probing the unmodified trust store: %v", err)
	}
	public := systemRoots(image.Path(t, publicCAFile))
	if *public.System != public.Total {
		t.Fatalf("the extracted system pool trusts %d of the %d shipped public certificates", *public.System, public.Total)
	}
	assertRDSNotInSystemRoots(t, systemRoots(bundle))
}

func assertRDSBundle(t *testing.T, shipped []byte, vendored string) {
	t.Helper()
	want, err := os.ReadFile(vendored)
	if err != nil {
		t.Fatalf("read the vendored bundle: %v", err)
	}
	if !bytes.Equal(shipped, want) {
		t.Fatalf("%s in the image (%d bytes) is not docker/rds-global-bundle.pem (%d bytes)", rdsBundleInImage, len(shipped), len(want))
	}
}

type systemRootsReport struct {
	System *int `json:"system"`
	Bundle int  `json:"bundle"`
	Total  int  `json:"total"`
}

func readSystemRootsReport(t *testing.T, printed []byte) systemRootsReport {
	t.Helper()
	var report systemRootsReport
	if err := json.Unmarshal(printed, &report); err != nil {
		t.Fatalf("decode the probe's output %q: %v", printed, err)
	}
	if report.Total <= 0 || report.Bundle != report.Total {
		t.Fatalf("a pool made from the bundle holds %d of its %d certificates; the probe cannot tell whether the system pool holds any", report.Bundle, report.Total)
	}
	if report.System == nil {
		t.Fatal("the probe did not report a system root count")
	}
	return report
}

func assertRDSNotInSystemRoots(t *testing.T, report systemRootsReport) {
	t.Helper()
	if *report.System != 0 {
		t.Fatalf("Go's system root pool holds %d of the RDS bundle's %d certificates; the system pool must hold none", *report.System, report.Total)
	}
}

func systemrootsProbe(t *testing.T) string {
	t.Helper()
	return cmdtest.BuildCommand(t, cmdtest.Command{
		Name:   "systemroots",
		Target: "./systemroots",
		Env:    append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+runtime.GOARCH),
	})
}
