package main

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/tools/bazelci/ciruns"
)

// tree is what ci-size reads: a git work tree's index, or a plain directory's files.
type tree interface {
	ciruns.Tree
	close() error
}

// gitTree reads the tree of git's index in the working directory: membership and modes from
// `git ls-files -s -z`, contents from `git cat-file --batch` of the index's blobs, read when a rule
// needs a file. So an unstaged edit of the working tree changes nothing it reads.
type gitTree struct {
	files []ciruns.File
	blobs map[string]string
	modes map[string]string
	batch *exec.Cmd
	in    io.WriteCloser
	out   *bufio.Reader
}

// gitEnv is the process environment without any inherited GIT_* variable: a GIT_DIR names
// another repository and outranks the working directory.
func gitEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "GIT_") {
			env = append(env, kv)
		}
	}
	return env
}

func git(args ...string) ([]byte, error) {
	cmd := exec.Command("git", args...)
	cmd.Env = gitEnv()
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

// errRefused is a tree or a graph that ci-size refuses to read, with exit status 2.
type errRefused struct{ msg string }

func (e errRefused) Error() string { return e.msg }

func refuse(format string, args ...any) error { return errRefused{fmt.Sprintf(format, args...)} }

// openTree reads the working directory: git's index where it is a git work tree, else its plain
// files.
func openTree() (tree, error) {
	probe := exec.Command("git", "rev-parse", "--is-inside-work-tree")
	probe.Env = gitEnv()
	var stderr bytes.Buffer
	probe.Stderr = &stderr
	out, err := probe.Output()
	var exit *exec.ExitError
	switch {
	case errors.Is(err, exec.ErrNotFound),
		errors.As(err, &exit) && strings.Contains(stderr.String(), "not a git repository"),
		err == nil && strings.TrimSpace(string(out)) != "true":
		return openPlain()
	case err != nil:
		return nil, fmt.Errorf("git rev-parse --is-inside-work-tree: %v: %s", err, strings.TrimSpace(stderr.String()))
	}
	return openGit()
}

func openGit() (*gitTree, error) {
	out, err := git("ls-files", "-s", "-z")
	if err != nil {
		return nil, err
	}
	t := &gitTree{blobs: map[string]string{}, modes: map[string]string{}}
	for _, rec := range strings.Split(string(out), "\x00") {
		if rec == "" {
			continue
		}
		meta, file, ok := strings.Cut(rec, "\t")
		fields := strings.Fields(meta)
		if !ok || len(fields) != 3 {
			return nil, fmt.Errorf("git ls-files -s: unreadable record %q", rec)
		}
		switch fields[0] {
		case "160000":
			return nil, refuse("%s is a submodule (mode 160000), whose files ci-size cannot read", file)
		case "100644", "100755", "120000":
		default:
			return nil, refuse("%s has mode %s, which is neither regular, executable nor a symlink", file, fields[0])
		}
		if fields[2] != "0" {
			return nil, refuse("%s is unmerged in the index", file)
		}
		t.files = append(t.files, ciruns.File{Path: file, Mode: fields[0]})
		t.blobs[file] = fields[1]
		t.modes[file] = fields[0]
	}
	diff := exec.Command("git", "diff-index", "--cached", "--quiet", "HEAD", "--")
	diff.Env = gitEnv()
	if err := diff.Run(); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 1 {
			return nil, refuse("the index differs from HEAD: commit or reset the staged changes first")
		}
		return nil, fmt.Errorf("git diff-index: %v", err)
	}
	return t, nil
}

func (t *gitTree) Files() []ciruns.File { return t.files }

// Read gives a file's bytes from the index; a symlink's are its target's.
func (t *gitTree) Read(p string) ([]byte, error) {
	for range 8 {
		blob, ok := t.blobs[p]
		if !ok {
			return nil, fmt.Errorf("%s is not tracked", p)
		}
		data, err := t.cat(blob)
		if err != nil {
			return nil, err
		}
		if t.modes[p] != "120000" {
			return data, nil
		}
		p = path.Clean(path.Join(path.Dir(p), string(data)))
	}
	return nil, fmt.Errorf("%s: too many symlinks", p)
}

func (t *gitTree) cat(blob string) ([]byte, error) {
	if t.batch == nil {
		t.batch = exec.Command("git", "cat-file", "--batch")
		t.batch.Env = gitEnv()
		var err error
		if t.in, err = t.batch.StdinPipe(); err != nil {
			return nil, err
		}
		stdout, err := t.batch.StdoutPipe()
		if err != nil {
			return nil, err
		}
		t.out = bufio.NewReader(stdout)
		if err := t.batch.Start(); err != nil {
			return nil, err
		}
	}
	if _, err := fmt.Fprintln(t.in, blob); err != nil {
		return nil, err
	}
	header, err := t.out.ReadString('\n')
	if err != nil {
		return nil, err
	}
	fields := strings.Fields(header)
	if len(fields) != 3 {
		return nil, fmt.Errorf("git cat-file: %s", strings.TrimSpace(header))
	}
	size, err := strconv.Atoi(fields[2])
	if err != nil {
		return nil, err
	}
	data := make([]byte, size+1)
	if _, err := io.ReadFull(t.out, data); err != nil {
		return nil, err
	}
	return data[:size], nil
}

func (t *gitTree) close() error {
	if t.batch == nil {
		return nil
	}
	return errors.Join(t.in.Close(), t.batch.Wait())
}

func treeID() (string, error) {
	out, err := git("rev-parse", "HEAD^{tree}")
	return strings.TrimSpace(string(out)), err
}

// plainTree is the plain files under the working directory; a link to a file reads as that file,
// as a runfiles tree links each file it holds.
type plainTree struct {
	files []ciruns.File
}

func openPlain() (*plainTree, error) {
	t := &plainTree{}
	err := filepath.WalkDir(".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		info, err := os.Stat(p)
		if err != nil {
			return err
		}
		mode := "100644"
		switch {
		case !info.Mode().IsRegular():
			return nil
		case info.Mode()&0o111 != 0:
			mode = "100755"
		}
		t.files = append(t.files, ciruns.File{Path: filepath.ToSlash(p), Mode: mode})
		return nil
	})
	return t, err
}

func (t *plainTree) Files() []ciruns.File { return t.files }

func (t *plainTree) Read(p string) ([]byte, error) { return os.ReadFile(filepath.FromSlash(p)) }

func (t *plainTree) close() error { return nil }
