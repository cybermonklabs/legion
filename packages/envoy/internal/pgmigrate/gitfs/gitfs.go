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
		fields := strings.Fields(meta)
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
		fields := strings.Fields(string(header))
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
