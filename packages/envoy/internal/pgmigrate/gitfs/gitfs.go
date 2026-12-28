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

	"github.com/cybermonklabs/legion/packages/envoy/internal/gitblob"
)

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
		fields := strings.Fields(meta)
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
