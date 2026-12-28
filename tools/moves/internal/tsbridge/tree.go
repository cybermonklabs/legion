package tsbridge

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/cybermonklabs/legion/tools/moves/internal/manifest"
)

func ReadsContent(path string) bool { return strings.HasSuffix(path, ".json") }

type TreeFile struct {
	Path    string
	Content []byte
}

type Tree struct {
	bridge *Bridge
	root   string
}

func (t *Tree) Root() string { return t.root }

func (b *Bridge) newRoot() string {
	return filepath.Join(b.dir, "tree-"+strconv.FormatUint(b.trees.Add(1), 10))
}

func (b *Bridge) WriteTree(files []TreeFile) (*Tree, error) {
	dirs := map[string]bool{}
	for _, f := range files {
		if err := manifest.CheckPath(f.Path); err != nil {
			return nil, err
		}
		for d := path.Dir(f.Path); d != "." && !dirs[d]; d = path.Dir(d) {
			dirs[d] = true
		}
	}
	t := &Tree{bridge: b, root: b.newRoot()}
	if err := os.Mkdir(t.root, 0o755); err != nil {
		return nil, err
	}
	for _, d := range slices.Sorted(maps.Keys(dirs)) {
		if err := os.Mkdir(t.path(d), 0o755); err != nil {
			return nil, errors.Join(err, t.Remove())
		}
	}
	for _, f := range files {
		if err := os.WriteFile(t.path(f.Path), f.Content, 0o644); err != nil {
			return nil, errors.Join(err, t.Remove())
		}
	}
	return t, nil
}

func (t *Tree) Move(moved map[string]string, contents map[string][]byte) (*Tree, error) {
	if t.root == "" {
		return nil, errors.New("tsbridge: Move of a tree that was moved or removed")
	}
	for from, to := range moved {
		if err := errors.Join(manifest.CheckPath(from), manifest.CheckPath(to)); err != nil {
			return nil, errors.Join(err, t.Remove())
		}
	}
	for p := range contents {
		if err := manifest.CheckPath(p); err != nil {
			return nil, errors.Join(err, t.Remove())
		}
	}
	out := &Tree{bridge: t.bridge, root: t.bridge.newRoot()}
	if err := os.Rename(t.root, out.root); err != nil {
		return nil, errors.Join(err, t.Remove())
	}
	t.root = ""
	if err := out.move(moved, contents); err != nil {
		return nil, errors.Join(err, out.Remove())
	}
	return out, nil
}

func (t *Tree) move(moved map[string]string, contents map[string][]byte) (err error) {
	olds := slices.Sorted(maps.Keys(moved))
	staging := t.bridge.newRoot()
	if err := os.Mkdir(staging, 0o755); err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(staging)) }()
	staged := func(i int) string { return filepath.Join(staging, strconv.Itoa(i)) }
	for i, old := range olds {
		if err := os.Rename(t.path(old), staged(i)); err != nil {
			return err
		}
	}
	if err := t.removeEmptied(olds); err != nil {
		return err
	}
	made := map[string]bool{}
	for i, old := range olds {
		dst := t.path(moved[old])
		info, statErr := os.Lstat(dst)
		switch {
		case statErr == nil && info.IsDir():
			return fmt.Errorf("tsbridge: Move of %q to %q, where the tree holds a directory", old, moved[old])
		case statErr == nil:
			continue
		case errors.Is(statErr, syscall.ENOTDIR):
			return fmt.Errorf("tsbridge: Move of %q to %q, which lies under a file of the tree", old, moved[old])
		case !errors.Is(statErr, fs.ErrNotExist):
			return statErr
		}
		if parent := filepath.Dir(dst); !made[parent] {
			if err := os.MkdirAll(parent, 0o755); err != nil {
				return err
			}
			made[parent] = true
		}
		if err := os.Rename(staged(i), dst); err != nil {
			return err
		}
		if content, ok := contents[old]; ok {
			if err := os.WriteFile(dst, content, 0o644); err != nil {
				return err
			}
		}
	}
	for p, content := range contents {
		if _, isMoved := moved[p]; !isMoved {
			if err := os.WriteFile(t.path(p), content, 0o644); err != nil {
				return err
			}
		}
	}
	return nil
}

func (t *Tree) removeEmptied(olds []string) error {
	dirs := map[string]bool{}
	for _, old := range olds {
		for d := path.Dir(old); d != "." && !dirs[d]; d = path.Dir(d) {
			dirs[d] = true
		}
	}
	deepestFirst := slices.SortedFunc(maps.Keys(dirs), func(a, b string) int {
		return cmp.Compare(strings.Count(b, "/"), strings.Count(a, "/"))
	})
	for _, d := range deepestFirst {
		if err := os.Remove(t.path(d)); err != nil && !errors.Is(err, syscall.ENOTEMPTY) && !errors.Is(err, syscall.EEXIST) {
			return err
		}
	}
	return nil
}

func (t *Tree) Remove() error {
	if t == nil || t.root == "" {
		return nil
	}
	err := os.RemoveAll(t.root)
	t.root = ""
	return err
}

func (t *Tree) path(p string) string { return filepath.Join(t.root, filepath.FromSlash(p)) }
