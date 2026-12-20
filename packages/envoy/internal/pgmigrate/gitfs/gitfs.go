// Package gitfs reads the files of one directory of a git repository as a commit holds them, as a
// file system pgmigrate.Load reads: a check that compares a commit's migrations with a tree's
// reads the commit's set here, with git, from a checkout that holds the commit, and needs no
// worktree of it. The edited-migrations command (internal/pgmigrate/cmd/edited-migrations) reads
// the base commit's migrations of each store through Read, and the file names each commit it
// judges the migration order at holds through Names.
package gitfs

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"strconv"
	"strings"
	"testing/fstest"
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
// So Read first runs git diff --stat from the empty tree to dir, which reads every file of dir: git
// fetches the blobs a diff needs and the repository lacks together, before it reads any, from the
// remotes git itself fetches missing objects from, and a repository that lacks none fetches
// nothing. The batch read after it finds every blob present.
func Read(repository, commit, dir string) (fstest.MapFS, error) {
	tree := commit + ":" + dir
	listing, err := git(repository, nil, "ls-tree", "-z", tree)
	if err != nil {
		return nil, fmt.Errorf("list %s at %s: %w", dir, commit, err)
	}
	var names, ids []string
	for _, entry := range strings.Split(strings.TrimRight(string(listing), "\x00"), "\x00") {
		if entry == "" {
			continue
		}
		meta, name, _ := strings.Cut(entry, "\t")
		fields := strings.Fields(meta) // mode, type, object id
		if len(fields) != 3 || fields[1] != "blob" {
			return nil, fmt.Errorf("read %s at %s: git ls-tree lists %q, not a file", name, commit, meta)
		}
		names = append(names, name)
		ids = append(ids, fields[2])
	}
	empty, err := git(repository, nil, "hash-object", "-t", "tree", os.DevNull)
	if err != nil {
		return nil, fmt.Errorf("name the empty tree: %w", err)
	}
	if _, err := git(repository, nil, "diff", "--stat", "--no-color", "--no-ext-diff", "--no-textconv", "--no-renames",
		strings.TrimSpace(string(empty)), tree); err != nil {
		return nil, fmt.Errorf("fetch %s at %s with git diff: %w", dir, commit, err)
	}
	texts, err := readBlobs(repository, ids)
	if err != nil {
		return nil, fmt.Errorf("read %s at %s: %w", dir, commit, err)
	}
	files := fstest.MapFS{}
	for i, name := range names {
		files[path.Join(dir, name)] = &fstest.MapFile{Data: texts[i]}
	}
	return files, nil
}

// Names answers the names of the files directly in dir, a directory of repository, as commit
// holds them, in git's order, and whether commit holds dir at all: a commit from before the
// directory existed, or from before a set moved there, holds none, which is no error. A commit
// the repository cannot read is an error, and so is a tree on the way to dir it cannot read, never
// a commit that holds no dir, so neither a mistyped commit nor a partial clone's failed fetch of a
// tree can read as an empty set. A dir that commit holds as anything but a directory is an error
// too. It reads trees alone, never a file, so it fetches no blob in a partial clone: a check that
// reads versions from file names, as the migration order's does, costs a few git calls for each
// commit it reads. A directory inside dir is listed by its name.
func Names(repository, commit, dir string) ([]string, bool, error) {
	root, err := git(repository, nil, "rev-parse", "--verify", "--quiet", "--end-of-options", commit+"^{tree}")
	if err != nil {
		return nil, false, fmt.Errorf("read %s: %w", commit, err)
	}
	tree := strings.TrimSpace(string(root))
	if clean := path.Clean(dir); clean != "." {
		// git rev-parse <commit>:<dir> exits 1, saying nothing, both where the commit holds no dir
		// and where it cannot read a tree on the way, while git ls-tree prints nothing for the first
		// and fails for the second. --full-tree reads clean from the root, as <commit>:<dir> does,
		// wherever in the worktree repository stands; ls-tree reads a path as it is, never as a glob.
		entry, err := git(repository, nil, "ls-tree", "-z", "--full-tree", tree, "--", clean)
		if err != nil {
			return nil, false, fmt.Errorf("find %s at %s: %w", dir, commit, err)
		}
		if len(entry) == 0 {
			return nil, false, nil
		}
		meta, name, _ := strings.Cut(strings.TrimSuffix(string(entry), "\x00"), "\t")
		fields := strings.Fields(meta) // mode, type, object id
		if len(fields) != 3 || fields[1] != "tree" || name != clean {
			return nil, false, fmt.Errorf("find %s at %s: git ls-tree lists %q, not the directory", dir, commit, entry)
		}
		tree = fields[2]
	}
	listing, err := git(repository, nil, "ls-tree", "-z", "--name-only", tree)
	if err != nil {
		return nil, false, fmt.Errorf("list %s at %s: %w", dir, commit, err)
	}
	var names []string
	for _, name := range strings.Split(strings.TrimRight(string(listing), "\x00"), "\x00") {
		if name != "" {
			names = append(names, name)
		}
	}
	return names, true, nil
}

// readBlobs reads each object of ids with one git cat-file --batch, in the order of ids.
func readBlobs(repository string, ids []string) ([][]byte, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	out, err := git(repository, strings.NewReader(strings.Join(ids, "\n")+"\n"), "cat-file", "--batch")
	if err != nil {
		return nil, err
	}
	texts := make([][]byte, len(ids))
	for i, id := range ids {
		header, rest, _ := bytes.Cut(out, []byte("\n"))
		fields := strings.Fields(string(header)) // object id, type, size
		if len(fields) != 3 || fields[0] != id {
			return nil, fmt.Errorf("git cat-file --batch answered %q for %s", header, id)
		}
		size, err := strconv.Atoi(fields[2])
		if err != nil || size < 0 || len(rest) < size+1 {
			return nil, fmt.Errorf("git cat-file --batch answered %q for %s and %d bytes after it", header, id, len(rest))
		}
		texts[i], out = rest[:size], rest[size+1:]
	}
	return texts, nil
}

// git runs git with args in repository, with stdin on its standard input where it is not nil, and
// answers its standard output, or an error carrying its standard error. The child stands in
// repository (cmd.Dir), so no caller's working directory, a test's among them, decides where it
// stands (docs/testing.md, "A test that starts jj or git names a working directory"). repository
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
