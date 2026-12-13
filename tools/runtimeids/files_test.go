package main

import (
	"context"
	"crypto/sha256"
	"debug/elf"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// Tests in this package are serial: their executable fixture writes have no
// concurrent fork in this process (docs/testing/a-file-a-test-runs.md).
func fixtureFile(t *testing.T, path, data string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), mode); err != nil {
		t.Fatal(err)
	}
}

func copyFile(t *testing.T, source, destination string) {
	t.Helper()
	input, err := os.Open(source)
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	output, err := os.OpenFile(destination, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		t.Fatal(err)
	}
	_, copyErr := io.Copy(output, input)
	closeErr := output.Close()
	if copyErr != nil || closeErr != nil {
		t.Fatalf("copy fixture: %v; close: %v", copyErr, closeErr)
	}
}

func fixtureMeasurement(t *testing.T, directory string) *measurement {
	t.Helper()
	return &measurement{
		cwd: directory, env: []string{"PATH=" + directory, "HOME=" + directory, "LC_ALL=C"},
		digests: make(map[string]string), zshShare: filepath.Join(directory, "share", "zsh"),
		localeArchive: filepath.Join(directory, "locale-archive"),
	}
}

func appendFileByte(t *testing.T, path string) {
	t.Helper()
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, writeErr := file.Write([]byte{'\n'})
	closeErr := file.Close()
	if writeErr != nil || closeErr != nil {
		t.Fatalf("mutate fixture: %v; close: %v", writeErr, closeErr)
	}
}

func claudeFixture(t *testing.T, directory string) (entry, dependency string) {
	t.Helper()
	root := filepath.Join(directory, "claude-code-fixture")
	entry = filepath.Join(root, "node_modules", ".bin", "claude")
	cli := filepath.Join(root, "node_modules", "@anthropic-ai", "claude-code", "cli")
	dependency = filepath.Join(root, "node_modules", "dependency", "payload")
	fixtureFile(t, cli, "#!/bin/sh\nexit 0\n", 0o755)
	fixtureFile(t, dependency, "acquired dependency bytes", 0o644)
	fixtureFile(t, filepath.Join(root, "manifest"), "installed package metadata", 0o644)
	if err := os.MkdirAll(filepath.Dir(entry), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../@anthropic-ai/claude-code/cli", entry); err != nil {
		t.Fatal(err)
	}
	return entry, dependency
}

func TestIdentityChangesOnlyMeasuredInput(t *testing.T) {
	for _, test := range []struct{ input, owner string }{
		{"CLAUDE_CODE", "CLAUDE_CODE"}, {"CODEX", "CODEX"}, {"COREUTILS", "COREUTILS"}, {"TMUX", "TMUX"}, {"ZSH", "ZSH"},
		{"BUILDX", "BUILDX"}, {"BUILDKIT", "BUILDKIT"}, {"COMPOSE", "COMPOSE"}, {"SKOPEO", "SKOPEO"}, {"LOCALE", "LOCALE"},
		{"PULUMI", "PULUMI"}, {"PULUMI_DOCKER_PLUGIN", "PULUMI_DOCKER_PLUGIN"},
		{"GH", "GH"}, {"PYTHON", "PYTHON"}, {"PLATSTDLIB", "PYTHON"}, {"python3", "PYTHON"}, {"LIBPQ", "LIBPQ"},
		{"PERL", "PERL"}, {"ARCHLIB", "PERL"}, {"perl", "PERL"}, {"OPENSSL", "OPENSSL"},
		{"SETPRIV", "NAMESPACES"}, {"UNSHARE", "NAMESPACES"}, {"MOUNT", "NAMESPACES"}, {"sudo", "NAMESPACES"},
		{"sudo-status", "NAMESPACES"}, {"apparmor_restrict_unprivileged_userns", "NAMESPACES"},
		{"uname", "KERNEL"}, {"clock-ticks", "KERNEL"}, {"pid_max", "KERNEL"}, {"yama/ptrace_scope", "KERNEL"},
		{"BUSYBOX", "BUSYBOX"}, {"DISPATCH_WEB_DIST", "DISPATCH_WEB_DIST"},
	} {
		t.Run(test.input, func(t *testing.T) {
			dir := t.TempDir()
			producers := producerFixture(t, dir, "amd64")
			runtimePaths := runtimeFixture(t, dir, "amd64")
			native, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"codex", "tmux", "head"} {
				copyFile(t, native, filepath.Join(dir, name))
			}
			// A synthetic executable fixture, not a native zsh capture. Its
			// selected version chooses the real temporary share tree below.
			fixtureFile(t, filepath.Join(dir, "zsh"), "#!/bin/sh\n[ \"$1\" = --version ] || exit 9\nprintf 'zsh 5.9 (synthetic fixture)\\n'\n", 0o755)
			share := filepath.Join(dir, "share", "zsh", "5.9", "functions", "completion")
			fixtureFile(t, share, "selected zsh functions", 0o644)
			claude, dependency := claudeFixture(t, dir)
			if test.input == "PLATSTDLIB" {
				// Synthetic split of the native capture's one root into two trees.
				replaceProducerFile(t, runtimePaths["python-sysconfig"], `"platstdlib": "`+filepath.Dir(runtimePaths["PYTHON"]), `"platstdlib": "`+filepath.Dir(runtimePaths["PLATSTDLIB"]))
			}
			measure := func() map[string]string {
				m := producerMeasurement(t, dir)
				m.procSys = filepath.Join(dir, "proc-sys")
				m.env = append(m.env, "LEGION_TEST_CODEX="+filepath.Join(dir, "codex"), "LEGION_TEST_CLAUDE="+claude)
				result := make(map[string]string)
				for _, name := range []string{"CLAUDE_CODE", "CODEX", "COREUTILS", "TMUX", "ZSH", "USER", "DOCKER_SERVER", "BUILDX", "BUILDKIT", "COMPOSE", "SKOPEO", "LOCALE", "PULUMI", "PULUMI_DOCKER_PLUGIN",
					"GH", "PYTHON", "LIBPQ", "PERL", "OPENSSL", "NAMESPACES", "KERNEL", "BUSYBOX", "DISPATCH_WEB_DIST"} {
					value, err := m.measure(context.Background(), name)
					if err != nil {
						t.Fatalf("%s: %v", name, err)
					}
					result[name] = identityOf(t, value)
				}
				return result
			}
			before := measure()
			path := map[string]string{"CLAUDE_CODE": dependency, "CODEX": filepath.Join(dir, "codex"), "COREUTILS": filepath.Join(dir, "head"), "TMUX": filepath.Join(dir, "tmux"), "ZSH": share}[test.input]
			if path == "" {
				path = producers[test.input]
			}
			if path == "" {
				path = runtimePaths[test.input]
			}
			if path == "" {
				path = filepath.Join(dir, test.input)
			}
			// The kernel, namespace and builder cases modify native captured values
			// synthetically; they are not further native observations.
			switch test.input {
			case "BUILDKIT":
				replaceProducerFile(t, path, "sha256:c", "sha256:d")
			case "uname":
				replaceProducerFile(t, path, "7.0.0-1020-azure", "7.0.0-1021-azure")
			case "clock-ticks":
				fixtureFile(t, path, "250\n", 0o644)
			case "pid_max":
				fixtureFile(t, path, "4194305\n", 0o644)
			case "sudo-status", "apparmor_restrict_unprivileged_userns", "yama/ptrace_scope":
				fixtureFile(t, path, "2\n", 0o644)
			default:
				appendFileByte(t, path)
			}
			after := measure()
			for name, previous := range before {
				if changed := previous != after[name]; changed != (name == test.owner) {
					t.Fatalf("mutating %s changed %s = %v; its owner is %s", test.input, name, changed, test.owner)
				}
			}
		})
	}
}

func TestProgramFollowsSymlinkBytesAndBindsMode(t *testing.T) {
	dir := t.TempDir()
	m := fixtureMeasurement(t, dir)
	native, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(dir, "program")
	copyFile(t, native, program)
	link := filepath.Join(dir, "link")
	if err := os.Symlink("program", link); err != nil {
		t.Fatal(err)
	}
	one, err := m.program(context.Background(), program)
	if err != nil {
		t.Fatal(err)
	}
	two, err := m.program(context.Background(), link)
	if err != nil || identityOf(t, one) != identityOf(t, two) {
		t.Fatalf("ordinary symlink did not identify its actual bytes: %v", err)
	}
	if err := os.Chmod(program, 0o700); err != nil {
		t.Fatal(err)
	}
	three, err := m.program(context.Background(), link)
	if err != nil || identityOf(t, one) == identityOf(t, three) {
		t.Fatalf("executable permissions were not bound: %v", err)
	}
}

func TestProgramBindsActualLoaderAndResolvedLibraryBytes(t *testing.T) {
	// Use the host's real native ELF and loader, never a Docker daemon or a
	// stand-in that prints a dependency list. Only copies under TempDir change.
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	program := filepath.Join(dir, "tmux")
	copyFile(t, sh, program)
	m := fixtureMeasurement(t, dir)
	original, err := m.program(context.Background(), program)
	if err != nil {
		t.Fatal(err)
	}
	record := original.(map[string]any)
	if record["loader"] == nil {
		t.Fatal("native shell fixture has no ELF interpreter to exercise")
	}
	binary, err := elf.Open(program)
	if err != nil {
		t.Fatal(err)
	}
	defer binary.Close()
	var loaderPath string
	for _, segment := range binary.Progs {
		if segment.Type == elf.PT_INTERP {
			data, err := io.ReadAll(segment.Open())
			if err != nil {
				t.Fatal(err)
			}
			loaderPath = strings.TrimRight(string(data), "\x00")
		}
	}
	loaderBytes, err := os.ReadFile(loaderPath)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := record["loader"].(map[string]any)["sha256"], fmt.Sprintf("%x", sha256.Sum256(loaderBytes)); got != want {
		t.Fatalf("interpreter bytes were not bound: %v; want %s", got, want)
	}
	libraries := record["libraries"].(map[string]any)
	var mutated string
	for name, value := range libraries {
		path := value.(map[string]any)["path"].(string)
		copyFile(t, path, filepath.Join(dir, name))
		if strings.HasPrefix(name, "libc.so.") {
			mutated = filepath.Join(dir, name)
		}
	}
	if mutated == "" {
		t.Fatal("native shell fixture has no libc dependency to mutate")
	}
	measure := func() string {
		m := fixtureMeasurement(t, dir)
		m.env = append(m.env, "LD_LIBRARY_PATH="+dir)
		value, err := m.measure(context.Background(), "TMUX")
		if err != nil {
			t.Fatal(err)
		}
		return identityOf(t, value)
	}
	before := measure()
	appendFileByte(t, mutated)
	if after := measure(); before == after {
		t.Fatal("a byte change in the actually resolved libc did not change TMUX")
	}
	fixtureFile(t, mutated, "not an ELF library", 0o755)
	m = fixtureMeasurement(t, dir)
	m.env = append(m.env, "LD_LIBRARY_PATH="+dir)
	if _, err := m.measure(context.Background(), "TMUX"); err == nil {
		t.Fatal("failed dynamic-loader query became an empty dependency set")
	}
}

func TestClaudeTreeIgnoresInstallationPrefix(t *testing.T) {
	measure := func(directory string, absoluteLink bool) string {
		entry, _ := claudeFixture(t, directory)
		if absoluteLink {
			target := filepath.Join(filepath.Dir(filepath.Dir(entry)), "@anthropic-ai", "claude-code", "cli")
			link := filepath.Join(filepath.Dir(entry), "absolute-entry")
			if err := os.Symlink(target, link); err != nil {
				t.Fatal(err)
			}
		}
		m := fixtureMeasurement(t, directory)
		m.env = append(m.env, "LEGION_TEST_CLAUDE="+entry)
		value, err := m.measure(context.Background(), "CLAUDE_CODE")
		if err != nil {
			t.Fatal(err)
		}
		return identityOf(t, value)
	}
	for _, absolute := range []bool{false, true} {
		if one, two := measure(t.TempDir(), absolute), measure(t.TempDir(), absolute); one != two {
			t.Fatalf("temporary installation prefix leaked into identity (absolute link %v)", absolute)
		}
	}
}

func TestTreeRefusesEscapesDanglingLinksAndSpecialFiles(t *testing.T) {
	for _, kind := range []string{"outside", "dangling", "cycle", "fifo"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			root := filepath.Join(dir, "installed")
			fixtureFile(t, filepath.Join(root, "entry"), "installed bytes", 0o644)
			fixtureFile(t, filepath.Join(dir, "outside"), "outside bytes", 0o644)
			if kind == "fifo" {
				if err := syscall.Mkfifo(filepath.Join(root, "fifo"), 0o600); err != nil {
					t.Fatal(err)
				}
			} else {
				target := map[string]string{"outside": "../outside", "dangling": "missing", "cycle": "link"}[kind]
				if err := os.Symlink(target, filepath.Join(root, "link")); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := fixtureMeasurement(t, dir).tree(root); err == nil {
				t.Fatalf("accepted %s installation entry", kind)
			}
		})
	}
}

func TestDigestCacheIsPerInvocationAndUsesRealFiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "library")
	fixtureFile(t, path, "first bytes", 0o644)
	link := filepath.Join(dir, "library-link")
	if err := os.Symlink("library", link); err != nil {
		t.Fatal(err)
	}
	m := fixtureMeasurement(t, dir)
	before, err := m.digest(path)
	if err != nil {
		t.Fatal(err)
	}
	viaLink, err := m.digest(link)
	if err != nil || before != viaLink || len(m.digests) != 1 {
		t.Fatalf("shared file was not cached by real path: %v", err)
	}
	appendFileByte(t, path)
	after, err := fixtureMeasurement(t, dir).digest(path)
	if err != nil || before == after {
		t.Fatalf("digest cache escaped its invocation: %v", err)
	}
}

func TestClaudeBindsLauncherOutsideItsInstallationTree(t *testing.T) {
	dir := t.TempDir()
	entry, _ := claudeFixture(t, dir)
	cli, err := filepath.EvalSymlinks(entry)
	if err != nil {
		t.Fatal(err)
	}
	// Synthetic env-shebang entry: its selected launcher is outside the tree.
	fixtureFile(t, cli, "#!/usr/bin/env launcher\n", 0o755)
	launcher := filepath.Join(dir, "launcher")
	fixtureFile(t, launcher, "#!/bin/sh\nexit 0\n", 0o755)
	fixtureFile(t, filepath.Join(dir, "tmux"), "#!/bin/sh\nexit 0\n", 0o755)
	measure := func() map[string]any {
		m := fixtureMeasurement(t, dir)
		m.env = append(m.env, "LEGION_TEST_CLAUDE="+entry)
		value, err := m.measure(context.Background(), "CLAUDE_CODE")
		if err != nil {
			t.Fatal(err)
		}
		return value.(map[string]any)
	}
	before := measure()
	tmuxBefore, err := fixtureMeasurement(t, dir).measure(context.Background(), "TMUX")
	if err != nil {
		t.Fatal(err)
	}
	appendFileByte(t, launcher)
	after := measure()
	if identityOf(t, before["tree"]) != identityOf(t, after["tree"]) {
		t.Fatal("external launcher mutation changed the installation tree")
	}
	if identityOf(t, before) == identityOf(t, after) {
		t.Fatal("external launcher bytes were not bound by CLAUDE_CODE")
	}
	tmuxAfter, err := fixtureMeasurement(t, dir).measure(context.Background(), "TMUX")
	if err != nil || identityOf(t, tmuxBefore) != identityOf(t, tmuxAfter) {
		t.Fatalf("launcher mutation changed unrelated TMUX: %v", err)
	}
}
