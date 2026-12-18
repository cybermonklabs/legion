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
	"slices"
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
// Read first fetches every blob of dir the repository lacks, with one request to each promisor
// remote it tries until none is missing (fetchMissing).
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

// fetchMissing fetches every object under tree that repository lacks from the remotes it is a
// partial clone of, one request to each in the order git's own fetch of a missing object tries
// them (promisorRemotes), until none is missing. git rev-list --missing=print lists the missing
// objects without fetching them, and each fetch is the one git makes for a single missing object,
// given every id at once. A repository that lacks none, a full clone among them, fetches nothing.
func fetchMissing(repository, tree string) error {
	missing, err := missingObjects(repository, tree)
	if err != nil || len(missing) == 0 {
		return err
	}
	remotes, err := promisorRemotes(repository)
	if err != nil {
		return fmt.Errorf("%d objects are missing: %w", len(missing), err)
	}
	var failed error
	for _, remote := range remotes {
		if _, err := git(repository, strings.NewReader(strings.Join(missing, "\n")+"\n"),
			"-c", "fetch.negotiationAlgorithm=noop", "fetch", remote,
			"--no-tags", "--no-write-fetch-head", "--recurse-submodules=no", "--filter=blob:none", "--stdin"); err != nil {
			failed = err
			continue
		}
		if missing, err = missingObjects(repository, tree); err != nil || len(missing) == 0 {
			return err
		}
	}
	if failed != nil {
		return fmt.Errorf("%d objects are missing: %w", len(missing), failed)
	}
	return fmt.Errorf("%d objects are missing after a fetch from each promisor remote (%s)", len(missing), strings.Join(remotes, ", "))
}

// missingObjects answers the ids of the objects under tree that repository lacks, which git
// rev-list --missing=print lists with a leading "?" and does not fetch.
func missingObjects(repository, tree string) ([]string, error) {
	listing, err := git(repository, nil, "rev-list", "--objects", "--missing=print", tree)
	if err != nil {
		return nil, err
	}
	var missing []string
	for _, line := range strings.Split(string(listing), "\n") {
		if id, ok := strings.CutPrefix(line, "?"); ok {
			missing = append(missing, id)
		}
	}
	return missing, nil
}

// promisorRemotes answers the remotes repository is a partial clone of, in the order git's own
// fetch of a missing object tries them: each remote whose promisor setting is true as git reads a
// boolean (a bare key, yes and on among the true ones), in the order of the configuration, then
// the remote extensions.partialClone names, which older clones set, where it is not among them.
func promisorRemotes(repository string) ([]string, error) {
	out, err := gitConfig(repository, "--type=bool", "--get-regexp", `^remote\..+\.promisor$`)
	if err != nil {
		return nil, err
	}
	var remotes []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		key, value, _ := strings.Cut(line, " ")
		if value == "true" {
			remotes = append(remotes, strings.TrimSuffix(strings.TrimPrefix(key, "remote."), ".promisor"))
		}
	}
	out, err = gitConfig(repository, "--get", "extensions.partialclone")
	if err != nil {
		return nil, err
	}
	if name := strings.TrimSpace(string(out)); name != "" && !slices.Contains(remotes, name) {
		remotes = append(remotes, name)
	}
	if len(remotes) == 0 {
		return nil, errors.New("the repository names no promisor remote to fetch them from")
	}
	return remotes, nil
}

// gitConfig runs git config with args in repository and answers its output, which is empty where
// no key matches: git config answers that with exit status 1.
func gitConfig(repository string, args ...string) ([]byte, error) {
	out, err := git(repository, nil, append([]string{"config"}, args...)...)
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return nil, nil
	}
	return out, err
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
