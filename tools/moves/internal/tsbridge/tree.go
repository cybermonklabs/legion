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

// Root is the absolute path of the tree's root, which a Query and a Place name. It is "" for a
// tree that was moved or removed.
func (t *Tree) Root() string { return t.root }

// newRoot is a path under the bridge's temporary directory that nothing of the bridge used before.
func (b *Bridge) newRoot() string {
	return filepath.Join(b.dir, "tree-"+strconv.FormatUint(b.trees.Add(1), 10))
}

// WriteTree writes files under a fresh root, creating each directory once. Each path must be a
// clean tree-relative slash path (manifest.CheckPath), which a skeleton can hold under its root.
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
// ones, renamed to its new path, and with each content of contents, by the old tree-relative
// slash path of its file, at that file's path in the moved tree: its new path, or its own for a
// file that does not move. It first renames the root to a fresh path, so that no cache in the
// bridge holds an answer about the tree before the move; the receiver is no longer valid,
// whatever Move returns. Every moved path leaves its old place before any takes its new one, so a
// path may move to where another moved path stood; each directory the moves left empty is
// removed, and the new paths' parents are created. A moved path whose new place a file holds is
// left out, its content of contents with it, and that file stays: the carry takes it for the move
// already made where the bytes agree, and refuses the tree as occupied-destination where they do
// not. A moved path whose new place a directory holds, or lies under a file, is an error: the
// carry refuses such a tree before it writes a skeleton. On an error, the tree is removed.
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

// move renames the paths of moved in t in two passes, through a staging directory beside the
// tree, and then writes each content of contents at its file's path in the moved tree.
func (t *Tree) move(moved map[string]string, contents map[string][]byte) (err error) {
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
		info, statErr := os.Lstat(dst)
		switch {
		case statErr == nil && info.IsDir():
			return fmt.Errorf("tsbridge: Move of %q to %q, where the tree holds a directory", old, moved[old])
		case statErr == nil:
			// A file holds the new place: it stays, and the moved path is left out.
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

// Remove removes the tree. A nil tree is none, whose Remove removes nothing.
func (t *Tree) Remove() error {
	if t == nil || t.root == "" {
		return nil
	}
	err := os.RemoveAll(t.root)
	t.root = ""
	return err
}

// path is the absolute path of the tree-relative slash path p.
func (t *Tree) path(p string) string { return filepath.Join(t.root, filepath.FromSlash(p)) }
