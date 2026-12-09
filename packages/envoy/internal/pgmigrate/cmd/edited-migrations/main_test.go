package main

import (
	"bytes"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"testing"
)

// repository makes a git repository of files, each a path below its root and its text, commits
// them and runs the test from its root, as the check target runs the command from the checkout.
func repository(t *testing.T, files map[string]string) string {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	root := t.TempDir()
	for name, text := range files {
		file := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{
		{"init", "-q", "-b", "main"},
		{"add", "-A"},
		{"-c", "user.name=edited-migrations", "-c", "user.email=edited-migrations@example.invalid", "-c", "commit.gpgsign=false", "commit", "-q", "-m", "base"},
	} {
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %q: %v: %s", args, err, out)
		}
	}
	t.Chdir(root)
	return root
}

// storeFiles is one forward migration of each store.
func storeFiles() map[string]string {
	files := map[string]string{}
	for _, store := range stores {
		files[path.Join(store.dir, "0001_init.up.sql")] = "create table " + store.name + "_things (id int);\n"
	}
	return files
}

// TestFlagsTakeABaseOrNoBase: the command takes --base <commit> or --no-base, and refuses before
// it reads the repository a blank --base, --no-base beside --base, given even empty, and an
// argument.
func TestFlagsTakeABaseOrNoBase(t *testing.T) {
	for _, args := range [][]string{
		{},
		{"--base", ""},
		{"--base", "  "},
		{"--no-base", "--base", "HEAD"},
		{"--no-base", "--base", ""},
		{"--no-base=false"},
		{"--no-base", "extra"},
	} {
		var stdout, stderr bytes.Buffer
		if status := run(args, &stdout, &stderr); status != 2 || stdout.Len() != 0 {
			t.Errorf("%q: exit %d, stdout %q; want 2 and no verdict", args, status, stdout.String())
		}
	}
}

// TestNoBaseComparesNothingAndLoadsTheHead: with --no-base the command compares no migration and
// invents no base set: it exits 0 where both stores' sets load, and 2 where a set does not load.
// The same tree with a base, here itself, compares each store's migration and exits 0.
func TestNoBaseComparesNothingAndLoadsTheHead(t *testing.T) {
	root := repository(t, storeFiles())
	var stdout, stderr bytes.Buffer
	if status := run([]string{"--no-base"}, &stdout, &stderr); status != 0 {
		t.Fatalf("--no-base: exit %d: %s%s", status, &stdout, &stderr)
	}
	stdout.Reset()
	stderr.Reset()
	if status := run([]string{"--base", "HEAD"}, &stdout, &stderr); status != 0 {
		t.Fatalf("--base HEAD: exit %d: %s%s", status, &stdout, &stderr)
	}

	// A file of no migration's name in one store: that set does not load.
	if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(stores[0].dir), "notes.txt"), []byte("notes\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	if status := run([]string{"--no-base"}, &stdout, &stderr); status != 2 {
		t.Errorf("--no-base over a set that does not load: exit %d, want 2: %s%s", status, &stdout, &stderr)
	}
}
