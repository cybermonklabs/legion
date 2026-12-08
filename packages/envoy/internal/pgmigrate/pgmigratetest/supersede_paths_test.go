package pgmigratetest

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
)

func TestSupersedeModulePathUsesTheNativeGoModParser(t *testing.T) {
	t.Parallel()
	for _, text := range []string{
		"module example.com/envoy\n\ngo 1.23\n",
		"module \"example.com/envoy\"//adjacent comment\n\ngo 1.23\n",
	} {
		if module, err := SupersedeModulePath([]byte(text)); err != nil || module != "example.com/envoy" {
			t.Errorf("module = %q, %v", module, err)
		}
	}
	for _, text := range []string{"go 1.23\n", "module \"unterminated\n", "module a\nmodule b\n"} {
		if _, err := SupersedeModulePath([]byte(text)); err == nil {
			t.Errorf("accepted an absent or invalid module directive: %q", text)
		}
	}
}

func TestSupersedeTreeEnvKeepsSpacesAndRefusesMultipleModules(t *testing.T) {
	t.Parallel()
	tree := filepath.Join(t.TempDir(), "module with spaces")
	if err := os.MkdirAll(filepath.Join(tree, "other"), 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(file, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(tree, file), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module example.com/envoy\n\ngo 1.23\n")
	write("go.work", "go 1.23\n\nuse .\n")
	if _, err := SupersedeTreeEnv(tree, os.Environ()); err != nil {
		t.Fatal("a single native module directory containing spaces was refused:", err)
	}
	write("other/go.mod", "module example.com/other\n\ngo 1.23\n")
	write("go.work", "go 1.23\n\nuse (\n .\n ./other\n)\n")
	if _, err := SupersedeTreeEnv(tree, os.Environ()); err == nil || !strings.Contains(err.Error(), "not that tree alone") {
		t.Fatalf("multiple native modules: %v", err)
	}
}

func TestSupersedeCandidateOverlayReachesTheBinaryWithoutChangingOldSource(t *testing.T) {
	// Not parallel: cmdtest and the candidate overlay read ENVOY_TEST_GO_OVERLAY.
	tree := t.TempDir()
	write := func(file, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(tree, file), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module example.com/overlay\n\ngo 1.23\n")
	write("go.work", "go 1.23\n\nuse .\n")
	write("main.go", "package main\nimport \"fmt\"\nfunc main() { fmt.Println(control(), fixture) }\n")
	write("control.go", "package main\nfunc control() string { return \"unchanged-old-source\" }\n")
	scratch := t.TempDir()
	control := filepath.Join(scratch, "control.go")
	if err := os.WriteFile(control, []byte("package main\nfunc control() string { return \"injected-control\" }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// A native inherited overlay may replace candidate production source. The fixture's own
	// additions must survive its composition, while an old-source build must ignore it.
	prior := filepath.Join(scratch, "inherited.json")
	text, err := json.Marshal(map[string]any{"Replace": map[string]string{filepath.Join(tree, "control.go"): control}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(prior, text, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ENVOY_TEST_GO_OVERLAY", prior)
	for _, candidate := range []bool{false, true} {
		writer := WriteSupersedeOverlay
		want := "unchanged-old-source fixture"
		if candidate {
			writer, want = WriteSupersedeCandidateOverlay, "injected-control fixture"
		}
		overlay, err := writer(t.TempDir(), map[string]string{filepath.Join(tree, "fixture.go"): "package main\nconst fixture = \"fixture\"\n"})
		if err != nil {
			t.Fatal(err)
		}
		env, err := SupersedeTreeEnv(tree, os.Environ())
		if err != nil {
			t.Fatal(err)
		}
		binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "supersede-overlay", Dir: tree, Target: ".", Flags: []string{"-overlay", overlay}, Env: env})
		command := exec.Command(binary)
		command.Dir, command.Env = tree, env
		out, err := command.CombinedOutput()
		if err != nil || strings.TrimSpace(string(out)) != want {
			t.Fatalf("candidate %t: %q, %v; want %q", candidate, out, err, want)
		}
	}
}
