package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTheScrubKeepsOnlyTheFieldsTheReadersParse(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	input := filepath.Join(dir, "input.json")
	output := filepath.Join(dir, "output.json")
	if e := os.WriteFile(input, []byte(`[{"timestamp":"2026-12-08T00:00:00Z","resource":{"project_id":"private-project"},"jsonPayload":{"msg":"github_rate_reading","owner":"private-owner","installations":3}}]`), 0600); e != nil {
		t.Fatal(e)
	}
	t.Run("scrub writes projected output", func(t *testing.T) {
		var err bytes.Buffer
		if code := run([]string{"scrub", "-kind", "logging-json", "-in", input, "-out", output}, &err); code != 0 {
			t.Fatalf("exit %d: %s", code, &err)
		}
		b, e := os.ReadFile(output)
		if e != nil {
			t.Fatal(e)
		}
		if strings.Contains(string(b), "private-") || !strings.Contains(string(b), "installations") {
			t.Fatalf("unsafe output %s", b)
		}
	})
	for _, row := range []struct {
		name string
		args []string
		exit int
	}{{"no command", nil, 2}, {"unknown command", []string{"other"}, 2}, {"missing flags", []string{"scrub"}, 2}, {"unknown flag", []string{"scrub", "-no-such-flag"}, 2}, {"missing file", []string{"scrub", "-kind", "logging-json", "-in", filepath.Join(dir, "absent"), "-out", output}, 1}, {"unknown kind", []string{"scrub", "-kind", "unknown", "-in", input, "-out", output}, 1}, {"help", []string{"--help"}, 0}} {
		t.Run(row.name, func(t *testing.T) {
			var err bytes.Buffer
			if code := run(row.args, &err); code != row.exit {
				t.Fatalf("exit %d want %d: %s", code, row.exit, &err)
			}
		})
	}
}
