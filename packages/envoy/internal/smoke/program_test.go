//go:build smoke

package smoke

import (
	"io"
	"testing"

	"github.com/testcontainers/testcontainers-go"
	tcexec "github.com/testcontainers/testcontainers-go/exec"

	"github.com/sjawhar/envoy/internal/testwait"
)

// runPackaged runs a program of the image and returns what it printed. It fails the test unless the program exits 0.
func runPackaged(t *testing.T, program string, args ...string) string {
	t.Helper()
	if underBazel() {
		printed, err := openSmokeArchive(t).Command(t, "/usr/local/bin/"+program, args...).CombinedOutput()
		if err != nil {
			t.Fatalf("packaged %s %q ended with %v and printed %q", program, args, err, printed)
		}
		return string(printed)
	}

	image := smokeImage(t)
	ctx := testwait.Context(t)
	container, err := testcontainers.Run(ctx, image, testcontainers.WithEntrypoint("sleep", "300"), capped(1, 256))
	testcontainers.CleanupContainer(t, container, testcontainers.StopTimeout(0))
	if err != nil {
		t.Fatalf("start the image: %v", err)
	}
	code, output, err := container.Exec(ctx, append([]string{program}, args...), tcexec.Multiplexed())
	if err != nil {
		failInContainer(t, ctx, container, "run %s in the image: %v", program, err)
	}
	printed, err := io.ReadAll(output)
	if err != nil {
		t.Fatalf("read %s's output: %v", program, err)
	}
	if code != 0 {
		t.Fatalf("%s %q exited %d and printed %q", program, args, code, printed)
	}
	return string(printed)
}
