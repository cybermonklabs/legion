//go:build linux && !android

package testport

//ci:builds packages/envoy ./internal/testport/ ./internal/testnats/cmd/loopbackhost/ CGO_ENABLED=0 GOOS=solaris GOARCH=amd64 TestLoopbackCommandsBuildAcrossPlatforms compiles both for this target with go build in packages/envoy
//ci:builds packages/envoy ./internal/testport/ ./internal/testnats/cmd/loopbackhost/ CGO_ENABLED=0 GOOS=aix GOARCH=ppc64 TestLoopbackCommandsBuildAcrossPlatforms compiles both for this target with go build in packages/envoy
//ci:builds packages/envoy ./internal/testport/ ./internal/testnats/cmd/loopbackhost/ CGO_ENABLED=0 GOOS=windows GOARCH=amd64 TestLoopbackCommandsBuildAcrossPlatforms compiles both for this target with go build in packages/envoy
//ci:builds packages/envoy ./internal/testport/ ./internal/testnats/cmd/loopbackhost/ CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 TestLoopbackCommandsBuildAcrossPlatforms compiles both for this target with go build in packages/envoy
//ci:builds packages/envoy ./internal/testport/ ./internal/testnats/cmd/loopbackhost/ CGO_ENABLED=0 GOOS=freebsd GOARCH=amd64 TestLoopbackCommandsBuildAcrossPlatforms compiles both for this target with go build in packages/envoy
//ci:builds packages/envoy ./internal/testport/ ./internal/testnats/cmd/loopbackhost/ CGO_ENABLED=0 GOOS=illumos GOARCH=amd64 TestLoopbackCommandsBuildAcrossPlatforms compiles both for this target with go build in packages/envoy

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// The claim API and the script's loopbackhost consumer must compile off Linux. Build each package
// for every listed target without running foreign code. Keep the builds serial so cold target
// caches do not start several standard-library builds at once.
func TestLoopbackCommandsBuildAcrossPlatforms(t *testing.T) {
	t.Parallel()
	const testportPackage, loopbackhostPackage = "./internal/testport/", "./internal/testnats/cmd/loopbackhost/"
	// envoyModule is the module's directory, packages/envoy, two levels above the one go test runs
	// this test in, so go there uses the toolchain the module selects.
	envoyModule := filepath.Join("..", "..")
	targets := []struct{ goos, goarch string }{
		{"solaris", "amd64"}, {"aix", "ppc64"}, {"windows", "amd64"},
		{"darwin", "arm64"}, {"freebsd", "amd64"}, {"illumos", "amd64"},
	}

	list := exec.CommandContext(testwait.Context(t), "go", "tool", "dist", "list")
	list.Dir = envoyModule
	out, err := list.Output()
	if err != nil {
		var exit *exec.ExitError
		stderr := ""
		if errors.As(err, &exit) {
			stderr = string(exit.Stderr)
		}
		t.Fatalf("go tool dist list: %v\n%s", err, stderr)
	}
	known := strings.Fields(string(out))
	for _, target := range targets {
		if name := target.goos + "/" + target.goarch; !slices.Contains(known, name) {
			t.Fatalf("go tool dist list names no target %s, which the table names", name)
		}
	}

	for _, target := range targets {
		name := target.goos + "/" + target.goarch
		t.Run(name, func(t *testing.T) {
			for _, pkg := range []string{testportPackage, loopbackhostPackage} {
				t.Run(filepath.Base(pkg), func(t *testing.T) {
					ctx := testwait.Context(t)
					args := []string{"build", "-buildvcs=false", "-o", os.DevNull}
					// Controls use the same overlay as cmdtest. Its path must be absolute
					// because the build runs in envoyModule.
					if overlay := os.Getenv("ENVOY_TEST_GO_OVERLAY"); overlay != "" {
						args = append(args, "-overlay", overlay)
					}
					build := exec.CommandContext(ctx, "go", append(args, pkg)...)
					build.Dir = envoyModule
					build.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS="+target.goos, "GOARCH="+target.goarch)
					out, err := build.CombinedOutput()
					if ctx.Err() != nil {
						t.Fatalf("go build for %s of %s and %s was still running where this test's waits give up, so it was killed (%v):\n%s",
							name, testportPackage, loopbackhostPackage, err, out)
					}
					if err != nil {
						t.Fatalf("go build for %s refused %s and %s (%v):\n%s", name, testportPackage, loopbackhostPackage, err, out)
					}
				})
			}
		})
	}
}
