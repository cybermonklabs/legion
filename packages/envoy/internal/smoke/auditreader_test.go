//go:build smoke

package smoke

import (
	"io"
	"testing"

	"github.com/testcontainers/testcontainers-go"
	tcexec "github.com/testcontainers/testcontainers-go/exec"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const makersDigest = "sha256:911169ddaaf146aff539f58c26c489af3b892dff0fe283c1c264c65ae5aa59a2\n"

func TestAuditReaderInImage(t *testing.T) {
	args := []string{"--digest", "--maker", "b", "--maker", "a"}
	if underBazel() {
		printed, err := openSmokeArchive(t).Command(t, "/usr/local/bin/envoy-audit-reader", args...).CombinedOutput()
		if err != nil || string(printed) != makersDigest {
			t.Fatalf("packaged envoy-audit-reader --digest ended with %v and printed %q, want %q", err, printed, makersDigest)
		}
		return
	}

	image := smokeImage(t)
	ctx := testwait.Context(t)
	container, err := testcontainers.Run(ctx, image, testcontainers.WithEntrypoint("sleep", "300"), capped(1, 256))
	testcontainers.CleanupContainer(t, container, testcontainers.StopTimeout(0))
	if err != nil {
		t.Fatalf("start the image: %v", err)
	}
	code, output, err := container.Exec(ctx, append([]string{"envoy-audit-reader"}, args...), tcexec.Multiplexed())
	if err != nil {
		failInContainer(t, ctx, container, "run envoy-audit-reader in the image: %v", err)
	}
	printed, err := io.ReadAll(output)
	if err != nil {
		t.Fatalf("read envoy-audit-reader's output: %v", err)
	}
	if code != 0 || string(printed) != makersDigest {
		t.Fatalf("envoy-audit-reader --digest exited %d and printed %q, want 0 and %q", code, printed, makersDigest)
	}
}
