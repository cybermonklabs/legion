// Command genbytealg writes testdata/bytealgcount, the overlay of GOROOT's internal/bytealg that
// pmdoc's counted test build compiles (buildCounted). Run it from packages/envoy, with the Go
// toolchain go.work selects; the counted build refuses a GOROOT whose internal/bytealg differs from
// the one it was written from, and names this command.
package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const outputDir = "internal/dispatch/pmdoc/testdata/bytealgcount"

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "genbytealg:", err)
		os.Exit(1)
	}
}

func run() error {
	env, err := exec.Command("go", "env", "GOROOT", "GOVERSION").Output()
	if err != nil {
		return fmt.Errorf("go env GOROOT GOVERSION: %w", err)
	}
	lines := strings.Split(strings.TrimSpace(string(env)), "\n")
	if len(lines) != 2 {
		return fmt.Errorf("go env GOROOT GOVERSION printed %q, want two lines", env)
	}
	files, err := generate(filepath.Join(lines[0], "src", "internal", "bytealg"), lines[1])
	if err != nil {
		return err
	}
	if err := os.RemoveAll(outputDir); err != nil {
		return err
	}
	if err := os.MkdirAll(outputDir, 0o755); err != nil {
		return err
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(outputDir, name), content, 0o644); err != nil {
			return err
		}
	}
	return nil
}
