// Package gitfs reads the files of one directory of a git repository as a commit holds them, as a
// file system pgmigrate.Load reads: a check that compares a commit's migrations with a tree's
// reads the commit's set here, with git, from a checkout that holds the commit, and needs no
// worktree of it. The edited-migrations command (internal/pgmigrate/cmd/edited-migrations) reads
// the base commit's migrations of each store through it, and the Dispatch store's apply-order test
// reads a commit its caller names (DISPATCH_MIGRATION_BASE, DISPATCH_MIGRATION_HEAD) through it, so
// the git read is written once.
package gitfs

import (
	"bytes"
	"fmt"
	"os/exec"
	"path"
	"strings"
	"testing/fstest"
)

// Read answers the files directly in dir, a directory of repository, as commit holds them, each
// keyed by its path under dir (path.Join(dir, name)), so Load(files, dir) reads them as it reads
// dir in a checkout of commit. It lists dir with git ls-tree and reads each file with git cat-file,
// one level deep: a directory inside dir is not a file, and its read fails. The commit must be in
// the repository; an error names the directory or the file git could not read, and git's reason.
func Read(repository, commit, dir string) (fstest.MapFS, error) {
	listing, err := git(repository, "ls-tree", "-z", "--name-only", commit+":"+dir)
	if err != nil {
		return nil, fmt.Errorf("list %s at %s: %w", dir, commit, err)
	}
	files := fstest.MapFS{}
	for _, name := range strings.Split(strings.TrimRight(string(listing), "\x00"), "\x00") {
		text, err := git(repository, "cat-file", "blob", commit+":"+path.Join(dir, name))
		if err != nil {
			return nil, fmt.Errorf("read %s at %s: %w", name, commit, err)
		}
		files[path.Join(dir, name)] = &fstest.MapFile{Data: text}
	}
	return files, nil
}

// git runs git with args in repository and answers its standard output, or an error carrying its
// standard error. The child stands in repository (cmd.Dir), so no caller's working directory, a
// test's among them, decides where it stands (docs/testing.md, "A test that starts jj or git names
// a working directory"). repository is named there alone: a -C beside it would resolve a relative
// repository again from inside it.
func git(repository string, args ...string) ([]byte, error) {
	var stderr bytes.Buffer
	cmd := exec.Command("git", args...)
	cmd.Dir = repository
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", strings.Join(cmd.Args[1:], " "), err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}
