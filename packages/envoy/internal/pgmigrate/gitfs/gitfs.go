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
	"io"
	"os"
	"os/exec"
	"path"
	"strings"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/gitblob"
)

// Read answers the files directly in dir, a directory of repository, as commit holds them, each
// keyed by its path under dir (path.Join(dir, name)), so Load(files, dir) reads them as it reads
// dir in a checkout of commit. It lists dir with git ls-tree and reads every file in one git
// cat-file --batch, one level deep: a directory inside dir is not a file, and its read fails. The
// commit must be in the repository; an error names the directory or the file git could not read,
// and git's reason.
//
// In a partial clone, which CI's checkout is (.github/scripts/fetch-main-history.sh), git fetches
// a blob the repository lacks when a read reaches it, one request to the remote per blob: a base
// whose files a change edits by the hundred would cost as many requests, each of which can fail.
// So Read first runs git diff-tree --stat from the empty tree to dir, which reads every file of
// dir: git fetches the blobs a diff needs and the repository lacks together, before it reads any,
// from the remotes git itself fetches missing objects from, and a repository that lacks none
// fetches nothing. The batch read after it finds every blob present. It is the plumbing
// git diff-tree, which reads no diff.orderFile, a setting that fails a diff when git cannot read
// its file.
func Read(repository, commit, dir string) (fstest.MapFS, error) {
	tree := commit + ":" + dir
	listing, err := git(repository, nil, "ls-tree", "-z", tree)
	if err != nil {
		return nil, fmt.Errorf("list %s at %s: %w", dir, commit, err)
	}
	var paths, ids []string
	for _, entry := range strings.Split(strings.TrimRight(string(listing), "\x00"), "\x00") {
		if entry == "" {
			continue
		}
		meta, name, _ := strings.Cut(entry, "\t")
		fields := strings.Fields(meta) // mode, type, object id
		if len(fields) != 3 || fields[1] != "blob" {
			return nil, fmt.Errorf("read %s at %s: git ls-tree lists %q, not a file", name, commit, meta)
		}
		paths = append(paths, path.Join(dir, name))
		ids = append(ids, fields[2])
	}
	empty, err := git(repository, nil, "hash-object", "-t", "tree", os.DevNull)
	if err != nil {
		return nil, fmt.Errorf("fetch %s at %s: name the empty tree: %w", dir, commit, err)
	}
	if _, err := git(repository, nil, "diff-tree", "-r", "--stat", "--end-of-options", strings.TrimSpace(string(empty)), tree, "--"); err != nil {
		return nil, fmt.Errorf("fetch %s at %s: %w", dir, commit, err)
	}
	texts, err := gitblob.Read(func(stdin io.Reader, args ...string) ([]byte, error) {
		return git(repository, stdin, args...)
	}, paths, ids)
	if err != nil {
		return nil, fmt.Errorf("read %s at %s: %w", dir, commit, err)
	}
	files := fstest.MapFS{}
	for i, file := range paths {
		files[file] = &fstest.MapFile{Data: texts[i]}
	}
	return files, nil
}

// git runs git with args in repository, with stdin on its standard input where it is not nil, and
// answers its standard output, or an error carrying its standard error. The child stands in
// repository (cmd.Dir), so no caller's working directory, a test's among them, decides where it
// stands (docs/testing/a-test-that-starts-jj-or-git-names-a-working-directory.md, "A test that starts jj or git names a working directory"). repository
// is named there alone: a -C beside it would resolve a relative repository again from inside it.
func git(repository string, stdin io.Reader, args ...string) ([]byte, error) {
	var stderr bytes.Buffer
	cmd := exec.Command("git", args...)
	cmd.Dir = repository
	cmd.Stdin = stdin
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", strings.Join(cmd.Args[1:], " "), err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}
