package main

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"strconv"
	"strings"
)

// A repository is the git repository of a checkout, whose top level every git command runs in,
// with env added to the environment the command inherits.
type repository struct {
	dir string
	env []string
}

// openRepository is the repository of the checkout dir is in, rooted at the checkout's top level.
// Every path the commands give git, a pathspec or an index path, is from the repository's root,
// and git reads one relative to the directory it runs in: run from packages/envoy, a grep of
// packages/envoy/ would search packages/envoy/packages/envoy/.
func openRepository(dir string) (repository, error) {
	out, err := repository{dir: dir}.git("", "rev-parse", "--show-toplevel")
	if err != nil {
		return repository{}, fmt.Errorf("find the checkout %s is in: %w", dir, err)
	}
	return repository{dir: strings.TrimSpace(string(out))}, nil
}

func (r repository) git(stdin string, args ...string) ([]byte, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = r.dir
	if r.env != nil {
		cmd.Env = append(os.Environ(), r.env...)
	}
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return out, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

// commit is the commit rev names.
func (r repository) commit(rev string) (string, error) {
	out, err := r.git("", "rev-parse", "--verify", "--end-of-options", rev+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("%s names no commit: %w", rev, err)
	}
	return strings.TrimSpace(string(out)), nil
}

// An entry is one line of git ls-tree.
type entry struct {
	mode, kind, object, path string
}

// entries lists commit's tree with git ls-tree: each file under paths where recursive, else each
// entry of paths, a directory's own entries for "<dir>/".
func (r repository) entries(commit string, recursive bool, paths ...string) ([]entry, error) {
	args := []string{"ls-tree", "-z", "--full-tree"}
	if recursive {
		args = append(args, "-r")
	}
	out, err := r.git("", append(append(args, commit, "--"), paths...)...)
	if err != nil {
		return nil, err
	}
	var entries []entry
	for _, line := range strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00") {
		if line == "" {
			continue
		}
		meta, file, ok := strings.Cut(line, "\t")
		fields := strings.Fields(meta)
		if !ok || len(fields) != 3 {
			return nil, fmt.Errorf("git ls-tree printed %q", line)
		}
		entries = append(entries, entry{mode: fields[0], kind: fields[1], object: fields[2], path: file})
	}
	return entries, nil
}

// blobs reads each object of objects with git cat-file --batch.
func (r repository) blobs(objects []string) (map[string][]byte, error) {
	blobs := map[string][]byte{}
	if len(objects) == 0 {
		return blobs, nil
	}
	out, err := r.git(strings.Join(objects, "\n")+"\n", "cat-file", "--batch")
	if err != nil {
		return nil, err
	}
	in := bufio.NewReader(bytes.NewReader(out))
	for range objects {
		header, err := in.ReadString('\n')
		if err != nil {
			return nil, fmt.Errorf("git cat-file --batch: %w", err)
		}
		fields := strings.Fields(header)
		if len(fields) != 3 {
			return nil, fmt.Errorf("git cat-file --batch printed %q", strings.TrimSpace(header))
		}
		size, err := strconv.Atoi(fields[2])
		if err != nil {
			return nil, fmt.Errorf("git cat-file --batch printed %q", strings.TrimSpace(header))
		}
		body := make([]byte, size+1)
		if _, err := io.ReadFull(in, body); err != nil {
			return nil, fmt.Errorf("git cat-file --batch: %w", err)
		}
		blobs[fields[0]] = body[:size]
	}
	return blobs, nil
}

// goSources are the Go files of dir at commit but its tests and the files the go command ignores,
// keyed by their paths from the repository's root.
func (r repository) goSources(commit, dir string) (map[string][]byte, error) {
	entries, err := r.entries(commit, false, dir+"/")
	if err != nil {
		return nil, err
	}
	var objects []string
	for _, e := range entries {
		if goSource(e) {
			objects = append(objects, e.object)
		}
	}
	blobs, err := r.blobs(objects)
	if err != nil {
		return nil, err
	}
	sources := map[string][]byte{}
	for _, e := range entries {
		if goSource(e) {
			sources[e.path] = blobs[e.object]
		}
	}
	return sources, nil
}

func goSource(e entry) bool {
	name := path.Base(e.path)
	return e.kind == "blob" && strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go") &&
		!strings.HasPrefix(name, ".") && !strings.HasPrefix(name, "_")
}

// exitCode is the status git exited with, or -1 where err is no exit of git's.
func exitCode(err error) int {
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode()
	}
	return -1
}
