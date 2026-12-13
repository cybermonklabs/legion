package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func assertCommand(t *testing.T, args []string, wantCode int, wantOut, wantErr string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := execute(context.Background(), args, &stdout, &stderr)
	if code != wantCode || stdout.String() != wantOut || stderr.String() != wantErr {
		t.Fatalf("%v = (%d, %q, %q), want (%d, %q, %q)", args, code, stdout.String(), stderr.String(), wantCode, wantOut, wantErr)
	}
}

func TestExecuteUsageAndUnknownNames(t *testing.T) {
	assertCommand(t, nil, 2, "", usage+"\n")
	assertCommand(t, []string{"--help"}, 0, usage+"\n", "")
	assertCommand(t, []string{"DOCKER_SERVER", "BUILD_KIT"}, 2, "", "runtimeids: unknown identity \"BUILD_KIT\"\n"+usage+"\n")
}

func testOptionalAbsenceIsTheJSONValueAbsent(t *testing.T) {
	m := fixtureMeasurement(t, t.TempDir())
	for _, name := range []string{"CLAUDE_CODE", "CODEX", "TMUX", "ZSH", "GH", "PYTHON", "PERL", "OPENSSL", "BUSYBOX"} {
		value, err := m.measure(context.Background(), name)
		if err != nil || value != "absent" {
			t.Fatalf("%s missing = %#v, %v; want JSON string absent", name, value, err)
		}
	}
	m.env = append(m.env, "LEGION_TEST_CODEX="+filepath.Join(m.cwd, "missing"), "LEGION_TEST_CLAUDE="+filepath.Join(m.cwd, "missing"))
	for _, name := range []string{"CODEX", "CLAUDE_CODE"} {
		value, err := m.measure(context.Background(), name)
		if err != nil || value != "absent" {
			t.Fatalf("%s named missing tool = %#v, %v", name, value, err)
		}
	}
	value, err := m.measure(context.Background(), "COREUTILS")
	if err != nil {
		t.Fatal(err)
	}
	for name, program := range value.(map[string]any) {
		if program != "absent" {
			t.Fatalf("missing optional program %s = %#v", name, program)
		}
	}
}

func TestExecuteEmitsSortedVersionedAssignmentsOnlyForRequestedNames(t *testing.T) {
	dir := t.TempDir()
	unrelated := filepath.Join(dir, "unbounded-installation")
	fixtureFile(t, unrelated, "not an installation boundary", 0o755)
	t.Setenv("PATH", dir)
	t.Setenv("LEGION_TEST_CODEX", "")
	t.Setenv("LEGION_TEST_CLAUDE", unrelated)
	absent := fmt.Sprintf("v1:sha256:%x", sha256.Sum256([]byte(`"absent"`)))
	assertCommand(t, []string{"ZSH", "CODEX", "TMUX", "CODEX"}, 0,
		"LEGION_ID_CODEX="+absent+"\nLEGION_ID_TMUX="+absent+"\nLEGION_ID_ZSH="+absent+"\n", "")
}

func TestExecuteMeasurementFailureEmitsNoSuccessfulPrefix(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	t.Setenv("LEGION_TEST_CODEX", "")
	assertCommand(t, []string{"CODEX", "DOCKER_SERVER"}, 1, "", "runtimeids: DOCKER_SERVER: Docker is required to measure its server\n")
}

func TestClaudeRefusesUnboundedOrUnreadableInstallation(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(dir, "claude")
	fixtureFile(t, outside, "an entry alone is not an installed tree", 0o755)
	m := fixtureMeasurement(t, dir)
	m.env = append(m.env, "LEGION_TEST_CLAUDE="+outside)
	if _, err := m.measure(context.Background(), "CLAUDE_CODE"); err == nil || !strings.Contains(err.Error(), "boundary") {
		t.Fatalf("unbounded installation accepted: %v", err)
	}
	entry, _ := claudeFixture(t, dir)
	root := filepath.Dir(filepath.Dir(filepath.Dir(entry)))
	m = fixtureMeasurement(t, dir)
	m.env = append(m.env, "LEGION_TEST_CLAUDE="+entry, "HOME="+root)
	if _, err := m.measure(context.Background(), "CLAUDE_CODE"); err == nil || !strings.Contains(err.Error(), "boundary") {
		t.Fatalf("an entire home directory was accepted as an installation: %v", err)
	}
	if err := os.Symlink("missing-dependency", filepath.Join(root, "broken")); err != nil {
		t.Fatal(err)
	}
	m = fixtureMeasurement(t, dir)
	m.env = append(m.env, "LEGION_TEST_CLAUDE="+entry)
	if _, err := m.measure(context.Background(), "CLAUDE_CODE"); err == nil {
		t.Fatal("named but unreadable installation became an absent or successful identity")
	}
}

func TestZshVersionSelectsActualVersionNotAnUnrelatedPin(t *testing.T) {
	for _, test := range []struct{ output, want string }{
		{"zsh 5.9 (x86_64-ubuntu-linux-gnu)\n", "5.9"},
		{"zsh 5.9.0.1-dev (aarch64-unknown-linux-gnu)\n", "5.9.0.1-dev"},
	} {
		if version, err := zshVersion(test.output); err != nil || version != test.want {
			t.Fatalf("selected zsh version = %q, %v; want %q", version, err, test.want)
		}
	}
	for _, output := range []string{"", "bash 5.9", "zsh ../../home", "zsh /tmp", "zsh 5.9/other"} {
		if _, err := zshVersion(output); err == nil {
			t.Fatalf("accepted invalid zsh version %q", output)
		}
	}
}

func TestZshVersionNativeArm64(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "zsh-version-arm64.txt"))
	if err != nil {
		t.Fatal(err)
	}
	header, payload, ok := bytes.Cut(data, []byte("\n"))
	if !ok || string(header) != "# command: '/usr/bin/zsh' '--version'" {
		t.Fatalf("capture has no original zsh command: %q", header)
	}
	version, err := zshVersion(string(payload))
	if err != nil || version != "5.9" {
		t.Fatalf("native arm64 zsh version = %q, %v; want 5.9", version, err)
	}
}
