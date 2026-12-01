package gitx

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/quality/internal/testgit"
)

// script is long enough that git's rename detection pairs it with its renamed copy.
var script = strings.Repeat("echo one line of a script\n", 12)

func TestChangesReportsARenameWithItsOldPath(t *testing.T) {
	repo := testgit.Init(t, map[string]string{"a/old.sh": script})
	base := testgit.Git(t, repo, "rev-parse", "HEAD")
	// The head moves the file and edits it: git's rename detection still pairs the two.
	head := testgit.Commit(t, repo, map[string]string{"b/new.sh": script + "echo an edit\n"}, []string{"a/old.sh"}, "rename")
	got, err := Changes(context.Background(), repo, base, head)
	if err != nil {
		t.Fatal(err)
	}
	want := []Change{{Status: 'R', Path: "b/new.sh", OldPath: "a/old.sh"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Changes = %+v, want %+v", got, want)
	}
}

func TestChangesReportsDeleteWithTheBasePath(t *testing.T) {
	repo := testgit.Init(t, map[string]string{"gone.sh": script, "kept.sh": "echo kept\n"})
	base := testgit.Git(t, repo, "rev-parse", "HEAD")
	head := testgit.Commit(t, repo, nil, []string{"gone.sh"}, "delete")
	got, err := Changes(context.Background(), repo, base, head)
	if err != nil {
		t.Fatal(err)
	}
	want := []Change{{Status: 'D', Path: "gone.sh"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Changes = %+v, want %+v", got, want)
	}
}

func TestChangesReportsAddsAndModificationsByTheirLiteralPaths(t *testing.T) {
	repo := testgit.Init(t, map[string]string{"docs/a[1] b.md": "# A\n"})
	base := testgit.Git(t, repo, "rev-parse", "HEAD")
	head := testgit.Commit(t, repo, map[string]string{"docs/a[1] b.md": "# B\n", "scripts/ä.sh": "echo\n"}, nil, "edit")
	got, err := Changes(context.Background(), repo, base, head)
	if err != nil {
		t.Fatal(err)
	}
	want := []Change{{Status: 'M', Path: "docs/a[1] b.md"}, {Status: 'A', Path: "scripts/ä.sh"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Changes = %+v, want %+v", got, want)
	}
}

func TestChangesOfAnUnknownRevisionIsAnError(t *testing.T) {
	repo := testgit.Init(t, map[string]string{"a.sh": "echo\n"})
	if _, err := Changes(context.Background(), repo, "HEAD", "0000000000000000000000000000000000000001"); err == nil {
		t.Fatal("Changes against an unknown revision returned no error")
	}
}

func TestBlobsReadsEachPathAndLeavesOutOneTheRevisionLacks(t *testing.T) {
	files := map[string]string{"a.sh": "echo a\n", "dir/b c.sql": "select 1;\n", "new\nline.txt": "odd name\n", "empty.txt": ""}
	repo := testgit.Init(t, files)
	rev := testgit.Git(t, repo, "rev-parse", "HEAD")
	testgit.Commit(t, repo, map[string]string{"a.sh": "echo changed\n"}, nil, "later")
	got, err := Blobs(context.Background(), repo, rev, []string{"a.sh", "dir/b c.sql", "new\nline.txt", "empty.txt", "absent.sh", "dir"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(files) {
		t.Errorf("Blobs read %d paths, want %d: %q", len(got), len(files), keys(got))
	}
	for path, want := range files {
		if content, ok := got[path]; !ok || string(content) != want {
			t.Errorf("Blobs[%q] = %q (present %v), want %q", path, content, ok, want)
		}
	}
	for _, absent := range []string{"absent.sh", "dir"} {
		if _, ok := got[absent]; ok {
			t.Errorf("Blobs holds %q, which the revision holds as no file", absent)
		}
	}
}

func TestAddWorktreeChecksOutTheRevisionAndRemoveWorktreeRemovesIt(t *testing.T) {
	repo := testgit.Init(t, map[string]string{"a.sh": "echo base\n"})
	base := testgit.Git(t, repo, "rev-parse", "HEAD")
	testgit.Commit(t, repo, map[string]string{"a.sh": "echo head\n"}, nil, "head")
	dir := filepath.Join(t.TempDir(), "base")
	if err := AddWorktree(context.Background(), repo, base, dir); err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(filepath.Join(dir, "a.sh"))
	if err != nil || string(content) != "echo base\n" {
		t.Fatalf("the worktree's a.sh = %q, %v; want the base's", content, err)
	}
	if err := RemoveWorktree(repo, dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("the worktree directory is still there after RemoveWorktree: %v", err)
	}
	if list := testgit.Git(t, repo, "worktree", "list", "--porcelain"); strings.Contains(list, dir) {
		t.Fatalf("git still lists the removed worktree:\n%s", list)
	}
}

func TestCommitResolvesARevisionToItsSHA(t *testing.T) {
	repo := testgit.Init(t, map[string]string{"a.sh": "echo\n"})
	first := testgit.Git(t, repo, "rev-parse", "HEAD")
	testgit.Commit(t, repo, map[string]string{"a.sh": "echo 2\n"}, nil, "second")
	got, err := Commit(context.Background(), repo, "HEAD~1")
	if err != nil || got != first {
		t.Fatalf("Commit(HEAD~1) = %q, %v; want %q", got, err, first)
	}
	if _, err := Commit(context.Background(), repo, "no-such-branch"); err == nil {
		t.Fatal("Commit of an unknown revision returned no error")
	}
}

func TestRunPassesStdinAndNamesAFailure(t *testing.T) {
	repo := testgit.Init(t, map[string]string{"a.sh": "echo\n"})
	out, err := Run(context.Background(), repo, strings.NewReader("echo\n"), "hash-object", "--stdin")
	if err != nil || strings.TrimSpace(string(out)) != testgit.Git(t, repo, "rev-parse", "HEAD:a.sh") {
		t.Fatalf("Run(hash-object --stdin) = %q, %v; want the blob id of a.sh's content", out, err)
	}
	_, err = Run(context.Background(), repo, nil, "cat-file", "-e", "no-such-object")
	if err == nil || !strings.Contains(err.Error(), "git cat-file -e no-such-object") {
		t.Fatalf("err = %v, want one naming the git command", err)
	}
}

func TestRunNamesTheCauseOfAnEndedContext(t *testing.T) {
	repo := testgit.Init(t, map[string]string{"a.sh": "echo\n"})
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(errors.New("the report's deadline passed"))
	_, err := Run(ctx, repo, nil, "status")
	if err == nil || !strings.Contains(err.Error(), "git status") || !strings.Contains(err.Error(), "the report's deadline passed") {
		t.Fatalf("Run with an ended context = %v, want an error naming git status and the context's cause", err)
	}
}

func keys(m map[string][]byte) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

// The tool's own git never prompts: no terminal prompt for a credential, and no graphical askpass
// for ssh (each git runs in a session of its own, so ssh has no terminal to prompt on). The ssh
// it runs is the person's own: a core.sshCommand in their global configuration is the one a fetch
// runs.
func TestGitNeverPromptsAndRunsThePersonsSSH(t *testing.T) {
	for _, name := range []string{"GIT_SSH_COMMAND", "GIT_SSH"} {
		if old, ok := os.LookupEnv(name); ok {
			t.Cleanup(func() { os.Setenv(name, old) })
			os.Unsetenv(name)
		}
	}
	env := strings.Join(repoEnv(), "\n")
	for _, want := range []string{"GIT_TERMINAL_PROMPT=0", "SSH_ASKPASS_REQUIRE=never"} {
		if !strings.Contains(env, want) {
			t.Errorf("git's environment holds no %s", want)
		}
	}
	dir := t.TempDir()
	marker := filepath.Join(dir, "ran")
	ssh := filepath.Join(dir, "my-ssh")
	if err := os.WriteFile(ssh, []byte("#!/bin/sh\ntouch "+marker+"\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(dir, "gitconfig")
	if err := os.WriteFile(config, []byte("[core]\n\tsshCommand = "+ssh+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", config)
	repo := testgit.Init(t, map[string]string{"a.txt": "a\n"})
	_, _ = output(context.Background(), repo, fetchEnv(), nil, "ls-remote", "ssh://git@example.invalid/x.git")
	if _, err := os.Stat(marker); err != nil {
		t.Fatal("the fetch did not run the core.sshCommand of the person's configuration")
	}
}
