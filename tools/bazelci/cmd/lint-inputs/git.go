package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"
)

// gitReader never passes the caller's Git configuration, index or worktree to a read.
// The source repository supplies object files only. Its configuration is not copied.
type gitReader struct {
	program string
	dir     string
	env     []string
	trees   map[string][]entry
}

func cleanEnvironment(home string) []string {
	return []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + home, "XDG_CONFIG_HOME=" + home,
		"LANG=C", "LC_ALL=C", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_SYSTEM=/dev/null",
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_ATTR_NOSYSTEM=1", "GIT_NO_LAZY_FETCH=1",
		"GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0", "GIT_ALLOW_PROTOCOL=file",
	}
}

func (g *gitReader) run(input []byte, args ...string) ([]byte, error) {
	cmd := exec.Command(g.program, args...)
	cmd.Dir, cmd.Env = g.dir, g.env
	cmd.Stdin = bytes.NewReader(input)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

// Bazel runs the producer from its runfiles tree, not the source checkout.
func sourceRoot() string {
	if dir := os.Getenv("BUILD_WORKSPACE_DIRECTORY"); dir != "" {
		return dir
	}
	return "."
}

func newGitReader(scratch string) (*gitReader, string, error) {
	program, err := exec.LookPath("git")
	if err != nil {
		return nil, "", err
	}
	program, err = filepath.Abs(program)
	if err != nil {
		return nil, "", err
	}
	home := filepath.Join(scratch, "home")
	if err := os.Mkdir(home, 0700); err != nil {
		return nil, "", err
	}
	// rev-parse only locates the object database. None of this repository's config is
	// used for the subsequent object, tree, diff or attribute reads.
	source := &gitReader{program: program, dir: sourceRoot(), env: cleanEnvironment(home)}
	objects, err := source.run(nil, "rev-parse", "--path-format=absolute", "--git-path", "objects")
	if err != nil {
		return nil, "", err
	}
	objectDir := strings.TrimSuffix(string(objects), "\n")
	if strings.ContainsAny(objectDir, "\n\r") {
		return nil, "", fmt.Errorf("object directory contains a line delimiter")
	}
	format, err := source.run(nil, "rev-parse", "--show-object-format")
	if err != nil {
		return nil, "", err
	}
	worktree := filepath.Join(scratch, "worktree")
	g := &gitReader{program: program, dir: scratch, env: cleanEnvironment(home)}
	if _, err := g.run(nil, "init", "--quiet", "--template=", "--object-format="+strings.TrimSpace(string(format)), worktree); err != nil {
		return nil, "", err
	}
	gitDir := filepath.Join(worktree, ".git")
	if err := writeFile(filepath.Join(gitDir, "objects/info/alternates"), []byte(objectDir+"\n"), 0600); err != nil {
		return nil, "", err
	}
	g.dir = worktree
	g.env = append(g.env, "GIT_DIR="+gitDir, "GIT_WORK_TREE="+worktree, "GIT_INDEX_FILE="+filepath.Join(gitDir, "index"))
	// Committed names and attributes must not depend on filesystem defaults.
	for _, setting := range [][2]string{
		{"core.attributesFile", "/dev/null"},
		{"core.ignorecase", "false"},
		{"core.precomposeunicode", "false"},
	} {
		if _, err := g.run(nil, "config", setting[0], setting[1]); err != nil {
			return nil, "", err
		}
	}
	version, err := g.run(nil, "--version")
	return g, strings.TrimSpace(string(version)), err
}

func (g *gitReader) resolve(ref, purpose string) (string, error) {
	if ref == "" || strings.HasPrefix(ref, "-") {
		return "", fmt.Errorf("%s: empty or invalid commit %q", purpose, ref)
	}
	data, err := g.run(nil, "rev-parse", "--verify", "--end-of-options", ref+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("%s object %q is not prepared: %w", purpose, ref, err)
	}
	return strings.TrimSpace(string(data)), nil
}

// Resolve names against the source's refs, under the same clean environment, then
// use only immutable object IDs in the private repository.
func resolveSource(g *gitReader, ref, purpose string) (string, error) {
	source := &gitReader{program: g.program, dir: sourceRoot(), env: cleanEnvironment(filepath.Join(filepath.Dir(g.dir), "home"))}
	return source.resolve(ref, purpose)
}

func nulRecords(data []byte, command string) ([]string, error) {
	if len(data) == 0 {
		return []string{}, nil
	}
	if data[len(data)-1] != 0 || !utf8.Valid(data) {
		return nil, fmt.Errorf("%s: expected UTF-8 NUL-terminated Git records", command)
	}
	return strings.Split(string(data[:len(data)-1]), "\x00"), nil
}

func (g *gitReader) entries(commit string) ([]entry, error) {
	if entries, found := g.trees[commit]; found {
		return entries, nil
	}
	data, err := g.run(nil, "ls-tree", "-r", "-z", "--full-tree", commit)
	if err != nil {
		return nil, err
	}
	records, err := nulRecords(data, "ls-tree "+commit)
	if err != nil {
		return nil, err
	}
	entries := make([]entry, 0, len(records))
	for _, record := range records {
		meta, path, ok := strings.Cut(record, "\t")
		fields := strings.Fields(meta)
		if !ok || len(fields) != 3 || (fields[0] != "100644" && fields[0] != "100755" && fields[0] != "120000") || fields[1] != "blob" {
			return nil, fmt.Errorf("%s: unsupported or malformed committed entry %q", commit, record)
		}
		// Git names can contain backslashes. They are metadata, not imported labels.
		if path == "" || strings.HasPrefix(path, "/") || filepath.Clean(path) != path || strings.HasPrefix(path, "../") {
			return nil, fmt.Errorf("%s: unsafe committed path %q", commit, path)
		}
		entries = append(entries, entry{Path: path, Mode: fields[0], Blob: fields[2]})
	}
	if g.trees == nil {
		g.trees = make(map[string][]entry)
	}
	g.trees[commit] = entries
	return entries, nil
}

type blobReader struct {
	cmd    *exec.Cmd
	in     io.WriteCloser
	stdout io.ReadCloser
	out    *bufio.Reader
	stderr bytes.Buffer
}

func (g *gitReader) blobs() (*blobReader, error) {
	b := &blobReader{cmd: exec.Command(g.program, "cat-file", "--batch")}
	b.cmd.Dir, b.cmd.Env, b.cmd.Stderr = g.dir, g.env, &b.stderr
	var err error
	b.in, err = b.cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	b.stdout, err = b.cmd.StdoutPipe()
	if err != nil {
		_ = b.in.Close()
		return nil, err
	}
	b.out = bufio.NewReader(b.stdout)
	if err := b.cmd.Start(); err != nil {
		_ = b.in.Close()
		_ = b.stdout.Close()
		return nil, err
	}
	return b, nil
}

func (b *blobReader) size(oid string) (int64, error) {
	if _, err := io.WriteString(b.in, oid+"\n"); err != nil {
		return 0, err
	}
	header, err := b.out.ReadString('\n')
	if err != nil {
		return 0, fmt.Errorf("object %s: %w", oid, err)
	}
	fields := strings.Fields(header)
	if len(fields) != 3 || fields[0] != oid || fields[1] != "blob" {
		return 0, fmt.Errorf("blob object %s is not prepared: %s", oid, strings.TrimSpace(header))
	}
	size, err := strconv.ParseInt(fields[2], 10, 64)
	if err != nil || size < 0 || size >= int64(int(^uint(0)>>1)) {
		return 0, fmt.Errorf("blob object %s has invalid size %q", oid, fields[2])
	}
	return size, nil
}

func (b *blobReader) read(oid string) ([]byte, error) {
	size, err := b.size(oid)
	if err != nil {
		return nil, err
	}
	data := make([]byte, int(size)+1)
	if _, err := io.ReadFull(b.out, data); err != nil || data[len(data)-1] != '\n' {
		return nil, fmt.Errorf("blob object %s is incomplete: %v", oid, err)
	}
	return data[:len(data)-1], nil
}

func (b *blobReader) write(oid, path string) (err error) {
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	file, err := os.Create(path)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	size, err := b.size(oid)
	if err != nil {
		return err
	}
	if _, err := io.CopyN(file, b.out, size); err != nil {
		return fmt.Errorf("blob object %s is incomplete: %w", oid, err)
	}
	if end, err := b.out.ReadByte(); err != nil || end != '\n' {
		return fmt.Errorf("blob object %s is not terminated: %v", oid, err)
	}
	return nil
}

func (b *blobReader) close() error {
	// A failed destination write can leave cat-file blocked on the unread blob.
	// Close the read end before Wait so that exact child gets EPIPE and exits.
	pipeErr := errors.Join(b.in.Close(), b.stdout.Close())
	if err := b.cmd.Wait(); err != nil {
		return errors.Join(pipeErr, fmt.Errorf("cat-file: %w: %s", err, b.stderr.String()))
	}
	return pipeErr
}

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func fileDigest(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}
