package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func compilerEnvironmentVariable(name string) bool {
	return strings.HasPrefix(name, "GO") || strings.HasPrefix(name, "CGO_") || name == "CC" || name == "CXX" || name == "ENVOY_TEST_GO_OVERLAY"
}

// A Go transport is built natively with the holder's configured registry tags, then run with
// the test's environment. Giving GOOS/GOFLAGS/overlays to go run itself would change how the
// transport is built (or try to execute a cross binary), rather than describe the real build.
// Shell transports use their actual constructors and preparation directly.
func describeCommands(root string, h hostCompile, c hostCommand) ([]byte, error) {
	env := append(append(inventoryEnvironment(), h.Environment...), c.Env...)
	if c.Describe[0] != "go" {
		return commandOutput(root, c.Directory, c.Describe, env)
	}
	if len(c.Describe) != 3 || c.Describe[1] != "run" {
		return nil, fmt.Errorf("%s: unsupported Go metadata transport %q", h.Target, c.Describe)
	}
	dir, err := os.MkdirTemp("", "bazel-tags-describe-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	binary := filepath.Join(dir, "describe")
	argv := []string{"go", "build", "-o", binary}
	if len(h.Config.Tags) > 0 {
		argv = append(argv, "-tags="+strings.Join(h.Config.Tags, ","))
	}
	argv = append(argv, c.Describe[2])
	if _, err := commandOutput(root, c.Directory, argv, inventoryEnvironment()); err != nil {
		return nil, err
	}
	return commandOutput(root, c.Directory, []string{binary}, env)
}
