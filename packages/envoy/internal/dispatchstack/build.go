package dispatchstack

import (
	"context"
	"debug/buildinfo"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

// The binaries a run of the launcher starts, which `dispatch-stack build --out <dir>` builds into
// one directory: the one build command of CI and of a local run. CI's binaries job builds it once
// and hands the directory to every browser leg as DISPATCH_E2E_BIN_DIR, since the browser image has
// no Go; a local run builds it under packages/envoy/out. Each is built with CGO_ENABLED=0, so it
// runs in any image the directory is copied into.
const (
	binaryDispatchStack = "dispatch-stack"
	binaryDispatchdTest = "dispatchd-test"
	binaryDevOIDCIssuer = "dev-oidc-issuer"
	binaryCipherd       = "cipherd"
	binaryRequestseed   = "requestseed"
)

// launcherBinary is one binary of the directory: its name there, the package it is built from,
// relative to packages/envoy, and its build tags.
type launcherBinary struct {
	name, target, tags string
}

// launcherBinaries are the binaries `dispatch-stack build` writes, in the order it builds them.
var launcherBinaries = []launcherBinary{
	// The launcher itself, which the TypeScript starter and the shell callers run from the
	// directory.
	{binaryDispatchStack, "./cmd/dispatch-stack", ""},
	// Dispatch with its test hooks, the only build that mounts them (cybermonklabs/legion#6852).
	{binaryDispatchdTest, "./cmd/dispatch", "testhooks"},
	// The sign-in issuer and the real broker's issuer.
	{binaryDevOIDCIssuer, "./cmd/dev-oidc-issuer", ""},
	// The real broker.
	{binaryCipherd, "./cmd/cipherd", ""},
	// The seeding step e2e/real-broker.ts runs against the real broker (DISPATCH_E2E_REQUESTSEED_BIN).
	{binaryRequestseed, "./internal/cipher/ciphertest/requestseed", ""},
}

// buildLock is the file in the output directory whose lock a build holds, so two builds into one
// directory at once (two harnesses starting together) run one after the other, and the second
// rebuilds from the first's cache.
const buildLock = ".build.lock"

// Build builds every binary of launcherBinaries from the module in moduleDir, packages/envoy, into
// outDir, made if it does not exist, writing the go command's output to stderr. Each binary is
// built into a temporary directory in outDir and renamed over its name, so a reader of outDir sees
// a whole binary or none, and a process still running the old one keeps its own file; a binary
// already up to date there is not linked again (buildBinary). Builds into one directory hold its
// lock (buildLock) in turn.
func Build(ctx context.Context, moduleDir, outDir string, stderr io.Writer) error {
	module, err := os.ReadFile(filepath.Join(moduleDir, "go.mod"))
	if err != nil || !strings.Contains(string(module), "module github.com/sjawhar/envoy\n") {
		return fmt.Errorf("%s is not packages/envoy, the module the launcher's binaries build from: run the build from there", moduleDir)
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return fmt.Errorf("make the output directory: %w", err)
	}
	out, err := filepath.Abs(outDir)
	if err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(out, buildLock), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return fmt.Errorf("open the build lock: %w", err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return fmt.Errorf("take the build lock %s: %w", lock.Name(), err)
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	for _, binary := range launcherBinaries {
		if err := buildBinary(ctx, moduleDir, out, binary, stderr); err != nil {
			return err
		}
	}
	return nil
}

// buildArgs are the go command's arguments that build binary into the file at path.
func buildArgs(binary launcherBinary, path string) []string {
	args := []string{"build", "-o", path}
	if binary.tags != "" {
		args = append(args, "-tags", binary.tags)
	}
	return append(args, binary.target)
}

// buildBinary builds binary into a temporary directory in out and renames it over its name there.
// Where out holds a Go binary of that name, the temporary path starts as a hard link to it: go
// build reads the build ID of the target -o names and leaves a target whose ID is the build's own
// as it is (cmd/go's Builder.useCache), and links anew only a stale one, which it moves or copies
// into the link's place as a new file, never into the file the link shares (Shell.moveOrCopyFile).
// Any other file of that name is left unlinked, since go refuses to replace a target that is not
// an object file; with no link, as with one the file system refuses, go links the binary anew.
func buildBinary(ctx context.Context, moduleDir, out string, binary launcherBinary, stderr io.Writer) error {
	temporary, err := os.MkdirTemp(out, "."+binary.name+".")
	if err != nil {
		return fmt.Errorf("build %s: %w", binary.name, err)
	}
	defer os.RemoveAll(temporary)
	path := filepath.Join(temporary, binary.name)
	built := filepath.Join(out, binary.name)
	if _, err := buildinfo.ReadFile(built); err == nil {
		_ = os.Link(built, path)
	}
	build := exec.CommandContext(ctx, "go", buildArgs(binary, path)...)
	build.Dir = moduleDir
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	build.Stdout, build.Stderr = stderr, stderr
	if err := build.Run(); err != nil {
		return fmt.Errorf("build %s (go %s in %s): %w", binary.name, strings.Join(buildArgs(binary, binary.name), " "), moduleDir, err)
	}
	if err := os.Rename(path, built); err != nil {
		return fmt.Errorf("build %s: %w", binary.name, err)
	}
	fmt.Fprintf(stderr, "dispatch-stack: built %s\n", built)
	return nil
}
