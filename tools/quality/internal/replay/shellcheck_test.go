package replay

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The json1 output of ShellCheck 0.11.0 over a file whose third line reads `printf '%s\n' "$esc[0m"`,
// captured with: docker run --rm -v "$PWD:/repo" -w /repo --entrypoint shellcheck
// ghcr.io/cybermonklabs/legion/ci@sha256:b1934ee5f1c509618f2508e6eb47ee0d3520686341fec936f3b79331f9315667
// --norc --severity=error --format=json1 e.sh
const json1Error = `{"comments":[{"file":"e.sh","line":3,"endLine":3,"column":16,"endColumn":16,"level":"error","code":1087,"message":"Use braces when expanding arrays, e.g. ${array[idx]} (or ${var}[.. to quiet).","fix":null}]}`

func TestParseJSON1ReadsEachComment(t *testing.T) {
	got, err := parseJSON1([]byte(json1Error))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != (Finding{File: "e.sh", Line: 3, Code: 1087, Message: "Use braces when expanding arrays, e.g. ${array[idx]} (or ${var}[.. to quiet)."}) {
		t.Fatalf("parseJSON1 = %+v", got)
	}
}

func TestParseJSON1RefusesOutputThatIsNotJSON(t *testing.T) {
	if _, err := parseJSON1([]byte("shellcheck: unknown option")); err == nil {
		t.Fatal("parseJSON1 of text that is not JSON gave no error")
	}
}

func TestIntegrationDockerShellCheckFindsTheErrorAlone(t *testing.T) {
	if os.Getenv("QUALITY_REQUIRE_TOOLS") != "1" {
		t.Skip("an integration test: set QUALITY_REQUIRE_TOOLS=1 to run it against the real tools")
	}
	dir := t.TempDir()
	files := map[string]string{
		"0/new/e.sh": "#!/bin/sh\nesc=$(printf '\\033')\nprintf '%s\\n' \"$esc[0m\"\n",
		"0/new/w.sh": "#!/bin/sh\necho $1\n",
	}
	for p, content := range files {
		full := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := DockerShellCheck(TestShellCheckImage)(context.Background(), dir, []string{"0/new/e.sh", "0/new/w.sh"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].File != "0/new/e.sh" || got[0].Line != 3 || got[0].Code != 1087 || !strings.Contains(got[0].Message, "braces") {
		t.Fatalf("DockerShellCheck = %+v, want the SC1087 of 0/new/e.sh:3 alone (SC2086 is below error severity)", got)
	}
}

// TestShellCheckImage is the actionlint copy of .github/ci-images.yaml, which holds ShellCheck 0.11.0.
const TestShellCheckImage = "ghcr.io/cybermonklabs/legion/ci@sha256:b1934ee5f1c509618f2508e6eb47ee0d3520686341fec936f3b79331f9315667"
