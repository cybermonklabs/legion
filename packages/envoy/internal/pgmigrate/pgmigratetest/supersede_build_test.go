package pgmigratetest

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/fixtureenv"
)

func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }

// Both commits have identical migrations. Only the application's reader changes, so migration
// checks cannot tell the sources apart. An old-side build must report the source it compiled,
// even when the caller selects the candidate's tree while the fixture still expects the base.
func TestSupersedeOldBuildReportsTheSourceItCompiles(t *testing.T) {
	// Not parallel: Build and ExtractSupersedeSource inherit the process's environment. Give
	// every git child, including theirs, no repository, credentials or session store of the pod.
	var inherited []string
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(name, "GIT_") || strings.HasPrefix(name, "JJ_") ||
			strings.HasPrefix(name, "GH_") || strings.HasPrefix(name, "GITHUB_") ||
			strings.HasPrefix(name, "LEGION_") || strings.HasPrefix(name, "OMP_SESSION_") ||
			name == "SSH_AUTH_SOCK" || name == "SSH_ASKPASS" {
			inherited = append(inherited, name)
		}
	}
	fixtureenv.Unset(t, inherited...)
	// Keep Go's actual cache when HOME changes, including an explicit GOCACHE=off.
	cache, err := exec.Command("go", "env", "GOCACHE").Output()
	if err != nil {
		t.Fatalf("read the Go build cache before isolating HOME: %v", err)
	}
	t.Setenv("GOCACHE", strings.TrimSpace(string(cache)))
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("XDG_STATE_HOME", home)
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_ALLOW_PROTOCOL", "file")
	t.Setenv("GIT_TERMINAL_PROMPT", "0")

	repository := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		command := exec.Command("git", append([]string{"-c", "user.name=ACME", "-c", "user.email=ci@example.com",
			"-c", "core.hooksPath=" + os.DevNull, "-c", "commit.gpgsign=false"}, args...)...)
		command.Dir = repository
		out, err := command.CombinedOutput()
		if err != nil {
			t.Fatalf("git %s in %s: %v\n%s", strings.Join(args, " "), repository, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(name, text string) {
		t.Helper()
		file := filepath.Join(repository, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	application := func(reader string) string {
		return fmt.Sprintf("package main\n\nimport \"fmt\"\n\nvar buildCommit string\n\nfunc main() { fmt.Printf(%q, buildCommit) }\n", reader+" %s\n")
	}
	write("packages/envoy/go.mod", "module example.com/envoy\n\ngo 1.23\n")
	write("packages/envoy/go.work", "go 1.23\n\nuse .\n")
	const migrationName = "20261201000000_widgets.up.sql"
	write("packages/envoy/"+SupersedeStoreMigrations+"/"+migrationName, widgets)
	write("packages/envoy/internal/dispatch/store/store.go", supersedeStore)
	write("packages/envoy/cmd/dispatch/main.go", application("base-reader"))
	git("init", "--quiet")
	git("add", ".")
	git("commit", "--quiet", "-m", "base reader")
	base := git("rev-parse", "HEAD")
	write("packages/envoy/cmd/dispatch/main.go", application("candidate-reader"))
	git("add", ".")
	git("commit", "--quiet", "-m", "candidate reader, unchanged migrations")
	candidate := git("rev-parse", "HEAD")

	f, err := NewSupersedeFixture(
		supersedeTree(base, map[string]string{migrationName: widgets}),
		supersedeTree(candidate, map[string]string{migrationName: widgets}), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	baseArchive, candidateArchive := t.TempDir(), t.TempDir()
	baseTree, err := ExtractSupersedeSource(repository, base, baseArchive)
	if err != nil {
		t.Fatal(err)
	}
	candidateTree, err := ExtractSupersedeSource(repository, candidate, candidateArchive)
	if err != nil {
		t.Fatal(err)
	}
	nestedArchive := filepath.Join(repository, "archives", "base")
	if err := os.MkdirAll(nestedArchive, 0o755); err != nil {
		t.Fatal(err)
	}
	nestedTree, err := ExtractSupersedeSource(repository, base, nestedArchive)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, tree, want string
	}{
		{"unchanged base archive", baseTree, "base-reader " + base},
		{"recorded archive below another checkout", nestedTree, "base-reader " + base},
		{"candidate checkout substituted for old source", filepath.Join(repository, "packages", "envoy"), "candidate-reader " + candidate},
		{"candidate archive substituted for old source", candidateTree, "candidate-reader " + candidate},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan, err := f.Build(SupersedeLanded, tc.tree, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			binary := cmdtest.BuildCommand(t, cmdtest.Command{
				Name: "supersede-source", Dir: plan.Dir, Target: plan.Target, Flags: plan.Flags, Env: plan.Env,
			})
			command := exec.Command(binary)
			command.Dir, command.Env = plan.Dir, plan.Env
			out, err := command.CombinedOutput()
			if err != nil {
				t.Fatalf("the old build from %s: %v\n%s", tc.tree, err, out)
			}
			if got := strings.TrimSpace(string(out)); got != tc.want {
				t.Fatalf("the old build from %s reports %q, want %q: its reader and commit must both identify the compiled source, not the expected base %s", tc.tree, got, tc.want, base)
			}
		})
	}
	t.Run("source without identity is refused", func(t *testing.T) {
		if err := os.Remove(filepath.Join(baseArchive, "COMMIT")); err != nil {
			t.Fatal(err)
		}
		if _, err := f.Build(SupersedeLanded, baseTree, t.TempDir()); err == nil || !strings.Contains(err.Error(), SupersedeLanded+" build") {
			t.Fatalf("the old build of a source with no commit identity: %v; want a refusal naming the landed build, not a stamp copied from %s", err, base)
		}
	})
	t.Run("unrecorded archive cannot borrow an enclosing checkout", func(t *testing.T) {
		if err := os.Remove(filepath.Join(nestedArchive, "COMMIT")); err != nil {
			t.Fatal(err)
		}
		if _, err := f.Build(SupersedeLanded, nestedTree, t.TempDir()); err == nil {
			t.Fatal("the archive without COMMIT borrowed the enclosing candidate checkout's HEAD")
		}
	})
}
