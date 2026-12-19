package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// writeGenerated writes each file that the case's optional `generated` file names, one
// `<lines> <path>` a line, as that many lines, so that a case passes the 5,000-line limit without a
// checked-in file of that size.
func writeGenerated(t *testing.T, dir, repo string) {
	t.Helper()
	for _, line := range readLines(t, filepath.Join(dir, "generated")) {
		n, path, _ := strings.Cut(line, " ")
		count, err := strconv.Atoi(n)
		if err != nil || path == "" {
			t.Fatalf("generated: %q is not `<lines> <path>`", line)
		}
		full := filepath.Join(repo, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(strings.Repeat("generated\n", count)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}
