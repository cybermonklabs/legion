package tsbridge

import (
	"errors"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/tools/moves/internal/manifest"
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
// tree that was removed.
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
