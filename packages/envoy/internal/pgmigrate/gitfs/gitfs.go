// Package gitfs reads the files of one directory of a git repository as a commit holds them, as a
// file system pgmigrate.Load reads: a check that compares a commit's migrations with a tree's
// reads the commit's set here, with git, from a checkout that holds the commit, and needs no
// worktree of it. The edited-migrations command (internal/pgmigrate/cmd/edited-migrations) reads
// the base commit's migrations of each store through it, and the Dispatch store's apply-order test
// reads the base's set through it, so the git read is written once.
package gitfs

import (
	"bytes"
	"errors"
	"fmt"
	"io"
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
// Read first fetches every blob of dir the repository lacks in one request (fetchMissing).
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
	if err := fetchMissing(repository, tree); err != nil {
		return nil, fmt.Errorf("fetch %s at %s: %w", dir, commit, err)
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

// fetchMissing fetches, in one request, every object under tree that repository lacks, from the
// remote it is a partial clone of. git rev-list --missing=print lists those objects without
// fetching them, and the fetch is the one git makes for a single missing object, given every id
// at once. A repository that lacks none, a full clone among them, fetches nothing.
func fetchMissing(repository, tree string) error {
	listing, err := git(repository, nil, "rev-list", "--objects", "--missing=print", tree)
	if err != nil {
		return err
	}
	var missing []string
	for _, line := range strings.Split(string(listing), "\n") {
		if id, ok := strings.CutPrefix(line, "?"); ok {
			missing = append(missing, id)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	remote, err := promisorRemote(repository)
	if err != nil {
		return fmt.Errorf("%d objects are missing: %w", len(missing), err)
	}
	_, err = git(repository, strings.NewReader(strings.Join(missing, "\n")+"\n"),
		"-c", "fetch.negotiationAlgorithm=noop", "fetch", remote,
		"--no-tags", "--no-write-fetch-head", "--recurse-submodules=no", "--filter=blob:none", "--stdin")
	return err
}

// promisorRemote answers the remote repository is a partial clone of, where git's own fetch of
// a missing object looks: extensions.partialClone, which older clones set, else the first remote
// whose promisor setting is true, which a fetch with --filter sets.
func promisorRemote(repository string) (string, error) {
	out, err := git(repository, nil, "config", "--get-regexp", `^(extensions\.partialclone|remote\..+\.promisor)$`)
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		out, err = nil, nil // git config's answer when no key matches
	}
	if err != nil {
		return "", err
	}
	var promisors []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		key, value, _ := strings.Cut(line, " ")
		if key == "extensions.partialclone" && value != "" {
			return value, nil
		}
		if name, ok := strings.CutPrefix(strings.TrimSuffix(key, ".promisor"), "remote."); ok {
			if on, err := strconv.ParseBool(value); err == nil && on {
				promisors = append(promisors, name)
			}
		}
	}
	if len(promisors) == 0 {
		return "", errors.New("the repository names no promisor remote to fetch them from")
	}
	return promisors[0], nil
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
