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
)

// ReadsContent reports whether resolution reads the content of the file at path, so that a
// skeleton must hold it: a .json file, as package.json and tsconfig.json are. Resolution reads only
// whether any other file exists, so a skeleton holds it empty.
func ReadsContent(path string) bool { return strings.HasSuffix(path, ".json") }

// TreeFile is a file of a skeleton: its tree-relative slash path, and its content, nil for an
// empty file.
type TreeFile struct {
	Path    string
	Content []byte
}

// Tree is a skeleton of a tree written under its bridge's temporary directory, at a root no
// earlier tree of the bridge had: neither TypeScript nor Bun in the bridge has read anything at
// that path, so no cache of theirs holds an answer about another tree.
type Tree struct {
	bridge *Bridge
	root   string
}

// Root is the absolute path of the tree's root, which a Query names. It is "" for a tree that was
// moved or removed.
func (t *Tree) Root() string { return t.root }

// newRoot is a path under the bridge's temporary directory that nothing of the bridge used before.
func (b *Bridge) newRoot() string {
	return filepath.Join(b.dir, "tree-"+strconv.FormatUint(b.trees.Add(1), 10))
}

// WriteTree writes files under a fresh root, creating each directory once.
func (b *Bridge) WriteTree(files []TreeFile) (*Tree, error) {
	dirs := map[string]bool{}
	for _, f := range files {
		if err := checkPath(f.Path); err != nil {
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
	// A directory's path sorts before every path under it, so each parent is made first.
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

// Move returns the tree with each path of moved, a map of old tree-relative slash paths to new
// ones, renamed to its new path. It first renames the root to a fresh path, so that no cache in
// the bridge holds an answer about the tree before the move; the receiver is no longer valid.
// Every moved path leaves its old place before any takes its new one, so a path may move to where
// another moved path stood; each directory the moves left empty is removed, and the new paths'
// parents are created. A moved path whose new place a file or directory holds, or lies under a
// file, is left out of the moved tree: the carry refuses such a tree as occupied-destination. On an
// error, the tree is removed.
func (t *Tree) Move(moved map[string]string) (*Tree, error) {
	if t.root == "" {
		return nil, errors.New("tsbridge: Move of a tree that was moved or removed")
	}
	for from, to := range moved {
		if err := errors.Join(checkPath(from), checkPath(to)); err != nil {
			return nil, err
		}
	}
	out := &Tree{bridge: t.bridge, root: t.bridge.newRoot()}
	if err := os.Rename(t.root, out.root); err != nil {
		return nil, err
	}
	t.root = ""
	if err := out.move(moved); err != nil {
		return nil, errors.Join(err, out.Remove())
	}
	return out, nil
}

// move renames the paths of moved in t in two passes, through a staging directory beside the
// tree.
func (t *Tree) move(moved map[string]string) (err error) {
	olds := slices.Sorted(maps.Keys(moved))
	staging := t.bridge.newRoot()
	if err := os.Mkdir(staging, 0o755); err != nil {
		return err
	}
	// What is left in staging at the end is each moved path that was left out.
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
		_, statErr := os.Lstat(dst)
		if statErr == nil || errors.Is(statErr, syscall.ENOTDIR) {
			continue
		}
		if !errors.Is(statErr, fs.ErrNotExist) {
			return statErr
		}
		if parent := filepath.Dir(dst); !made[parent] {
			if err := os.MkdirAll(parent, 0o755); err != nil {
				if errors.Is(err, syscall.ENOTDIR) || errors.Is(err, fs.ErrExist) {
					continue
				}
				return err
			}
			made[parent] = true
		}
		if err := os.Rename(staged(i), dst); err != nil {
			return err
		}
	}
	return nil
}

// removeEmptied removes each directory above a path of olds that holds nothing now, deepest
// first, so a directory whose only content was directories the moves emptied goes too.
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

// Remove removes the tree.
func (t *Tree) Remove() error {
	if t.root == "" {
		return nil
	}
	err := os.RemoveAll(t.root)
	t.root = ""
	return err
}

// path is the absolute path of the tree-relative slash path p.
func (t *Tree) path(p string) string { return filepath.Join(t.root, filepath.FromSlash(p)) }

// checkPath refuses a path that is not a clean tree-relative slash path of a file, which a
// skeleton could not hold under its root. Any bytes are a path's name, as git's tree holds them:
// a path need not be valid UTF-8.
func checkPath(p string) error {
	if p == "" || p == "." || path.IsAbs(p) || path.Clean(p) != p || p == ".." || strings.HasPrefix(p, "../") {
		return fmt.Errorf("tsbridge: %q is not a tree-relative slash path", p)
	}
	return nil
}
