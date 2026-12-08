package testgit_test

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/quality/internal/testgit"
)

func TestAFixtureLeavesTheRepositoryItsEnvironmentNamesUntouched(t *testing.T) {
	// Clear the caller's entire Git environment before setup, including any quoted
	// configuration parameters, and let the test cleanups restore it afterward.
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(name, "GIT_") {
			t.Setenv(name, "")
			if err := os.Unsetenv(name); err != nil {
				t.Fatalf("setup: unset %s: %v", name, err)
			}
		}
	}
	t.Chdir(t.TempDir())

	// Setup and inspection use plain Git, independently of the helper being tested.
	// They run only before the deliberate poison is set or after it is removed.
	runGit := func(dir string, args ...string) (string, string, error) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_CONFIG_NOSYSTEM=1",
			"GIT_CONFIG_GLOBAL="+os.DevNull,
			"GIT_AUTHOR_NAME=quality test",
			"GIT_AUTHOR_EMAIL=quality@example.invalid",
			"GIT_COMMITTER_NAME=quality test",
			"GIT_COMMITTER_EMAIL=quality@example.invalid",
		)
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		err := cmd.Run()
		return stdout.String(), stderr.String(), err
	}
	setupGit := func(t *testing.T, dir string, args ...string) {
		t.Helper()
		stdout, stderr, err := runGit(dir, args...)
		if err != nil {
			t.Fatalf("setup: git %s: %v\nstdout: %s\nstderr: %s", strings.Join(args, " "), err, stdout, stderr)
		}
	}

	type pathState struct {
		mode os.FileMode
		data []byte
	}
	// Read the whole decoy directly, including .git, without Git refreshing its index.
	// Modes and bytes matter; access and modification times do not.
	snapshot := func(root string) (map[string]pathState, error) {
		state := make(map[string]pathState)
		err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			var data []byte
			if !info.IsDir() {
				data, err = os.ReadFile(path)
				if err != nil {
					return err
				}
			}
			state[rel] = pathState{mode: info.Mode(), data: data}
			return nil
		})
		return state, err
	}

	// These cases cover routing and hooks, not every GIT_* variable. An inherited
	// GIT_DIR overrides both Dir and -C.
	for _, name := range []string{"routing_poison", "config_poison"} {
		t.Run(name, func(t *testing.T) {
			decoy := t.TempDir()
			setupGit(t, decoy, "init", "-q", "-b", "main")
			if err := os.WriteFile(filepath.Join(decoy, "decoy.txt"), []byte("decoy\n"), 0o644); err != nil {
				t.Fatalf("setup: write decoy file: %v", err)
			}
			setupGit(t, decoy, "add", "--", "decoy.txt")
			setupGit(t, decoy, "commit", "-q", "-m", "decoy")

			var hooks, marker string
			if name == "config_poison" {
				hooks = t.TempDir()
				var err error
				marker, err = filepath.Abs(filepath.Join(t.TempDir(), "post-commit-ran"))
				if err != nil {
					t.Fatalf("setup: absolute hook marker path: %v", err)
				}
				quotedMarker := "'" + strings.ReplaceAll(marker, "'", "'\\''") + "'"
				hook := "#!/bin/sh\nprintf 'ran\\n' > " + quotedMarker + "\nexit 0\n"
				if err := os.WriteFile(filepath.Join(hooks, "post-commit"), []byte(hook), 0o755); err != nil {
					t.Fatalf("setup: write post-commit hook: %v", err)
				}

				// post-commit still runs with --no-verify. Prove that capability on
				// disposable state before using its marker to check fixture isolation.
				witness := t.TempDir()
				setupGit(t, witness, "init", "-q", "-b", "main")
				setupGit(t, witness, "-c", "core.hooksPath="+hooks, "commit", "-q", "--allow-empty", "--no-verify", "-m", "hook capability")
				if _, err := os.Stat(marker); err != nil {
					t.Fatalf("setup: post-commit hook capability unavailable: marker %s: %v", marker, err)
				}
				if err := os.Remove(marker); err != nil {
					t.Fatalf("setup: remove hook capability marker: %v", err)
				}
			}

			before, err := snapshot(decoy)
			if err != nil {
				t.Fatalf("setup: snapshot decoy: %v", err)
			}
			var poison []string
			if name == "routing_poison" {
				t.Setenv("GIT_DIR", filepath.Join(decoy, ".git"))
				t.Setenv("GIT_WORK_TREE", decoy)
				t.Setenv("GIT_INDEX_FILE", filepath.Join(decoy, ".git", "index"))
				poison = []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE"}
			} else {
				t.Setenv("GIT_CONFIG_COUNT", "1")
				t.Setenv("GIT_CONFIG_KEY_0", "core.hooksPath")
				t.Setenv("GIT_CONFIG_VALUE_0", hooks)
				poison = []string{"GIT_CONFIG_COUNT", "GIT_CONFIG_KEY_0", "GIT_CONFIG_VALUE_0"}
			}

			fixture := testgit.Init(t, map[string]string{"base.txt": "base\n"})
			when := time.Date(2026, 11, 15, 12, 34, 56, 0, time.UTC)
			head := testgit.CommitAt(t, fixture, map[string]string{
				"base.txt":  "changed\n",
				"added.txt": "added\n",
			}, nil, "change", when)

			for _, name := range poison {
				if err := os.Unsetenv(name); err != nil {
					t.Errorf("isolation: fixture read unavailable: unset %s: %v", name, err)
				}
			}

			after, err := snapshot(decoy)
			if err != nil {
				t.Errorf("isolation: decoy changed: snapshot %s: %v", decoy, err)
			} else {
				for path, want := range before {
					got, ok := after[path]
					if !ok {
						t.Errorf("isolation: decoy changed: missing path %s", path)
					} else if got.mode != want.mode || !bytes.Equal(got.data, want.data) {
						t.Errorf("isolation: decoy changed: mode or bytes differ at %s", path)
					}
				}
				for path := range after {
					if _, ok := before[path]; !ok {
						t.Errorf("isolation: decoy changed: new path %s", path)
					}
				}
			}
			if marker != "" {
				if _, err := os.Lstat(marker); err == nil {
					t.Errorf("isolation: hook marker present: %s", marker)
				} else if !os.IsNotExist(err) {
					t.Errorf("isolation: fixture read unavailable: stat hook marker %s: %v", marker, err)
				}
			}

			gitDir := filepath.Join(fixture, ".git")
			if _, err := os.Stat(gitDir); os.IsNotExist(err) {
				t.Errorf("isolation: fixture repository missing: %s", gitDir)
			} else if err != nil {
				t.Errorf("isolation: fixture read unavailable: stat %s: %v", gitDir, err)
			}
			readFixture := func(args ...string) (string, bool) {
				t.Helper()
				stdout, stderr, err := runGit(fixture, args...)
				if err != nil {
					t.Errorf("isolation: fixture read unavailable: git %s: %v\n%s", strings.Join(args, " "), err, stderr)
					return "", false
				}
				return stdout, true
			}
			if got, ok := readFixture("rev-parse", "--absolute-git-dir"); ok {
				resolvedGitDir, err := filepath.EvalSymlinks(gitDir)
				if err != nil {
					t.Errorf("isolation: fixture read unavailable: resolve %s: %v", gitDir, err)
				} else if got != resolvedGitDir+"\n" {
					t.Errorf("isolation: fixture Git directory mismatch: got %q, want %q", got, resolvedGitDir+"\n")
				}
			}
			if got, ok := readFixture("rev-parse", "HEAD"); ok && got != head+"\n" {
				t.Errorf("isolation: returned HEAD mismatch: got %q, CommitAt returned %q", got, head)
			}
			if got, ok := readFixture("rev-list", "--count", "HEAD"); ok && got != "2\n" {
				t.Errorf("isolation: commit count mismatch: got %q, want 2", got)
			}
			if got, ok := readFixture("ls-tree", "-r", "--name-only", "HEAD"); ok && got != "added.txt\nbase.txt\n" {
				t.Errorf("isolation: committed file set mismatch: got %q, want %q", got, "added.txt\nbase.txt\n")
			}
			for _, file := range []struct{ path, data string }{
				{path: "base.txt", data: "changed\n"},
				{path: "added.txt", data: "added\n"},
			} {
				if got, ok := readFixture("show", "HEAD:"+file.path); ok && got != file.data {
					t.Errorf("isolation: committed file bytes mismatch: %s: got %q, want %q", file.path, got, file.data)
				}
			}
			for _, rev := range []string{"HEAD^", "HEAD"} {
				want := "quality test <quality@example.invalid>\nquality test <quality@example.invalid>\n"
				if got, ok := readFixture("show", "-s", "--format=%an <%ae>%n%cn <%ce>", rev); ok && got != want {
					t.Errorf("isolation: commit identity mismatch: %s: got %q, want %q", rev, got, want)
				}
			}
			wantDates := fmt.Sprintf("%d\n%d\n", when.Unix(), when.Unix())
			if got, ok := readFixture("show", "-s", "--format=%at%n%ct", "HEAD"); ok && got != wantDates {
				t.Errorf("isolation: commit date mismatch: got %q, want %q", got, wantDates)
			}
			if got, ok := readFixture("status", "--porcelain"); ok && got != "" {
				t.Errorf("isolation: work tree dirty: %q", got)
			}
		})
	}
}
