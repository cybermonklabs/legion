package gitx

import (
	"bytes"
	"context"
	"fmt"
	"path"
	"slices"
	"strings"
)

type Edit struct {
	Path   string
	Mode   string
	OID    string
	Delete bool
}

type directory struct {
	entries  map[string]Entry
	children map[string]*directory
}

func newDirectory() *directory {
	return &directory{entries: map[string]Entry{}, children: map[string]*directory{}}
}

// EditTree makes the deletions of edits in tree, then its other edits, and returns the new tree. A
// file takes the place of a directory and the reverse, as in an index. It refuses an unclean path and
// the usual forms of .git, which an index leaves out too. Unlike an index, it keeps an empty directory
// of the tree and each mode as it is given, and it writes an entry whose object the repository lacks,
// since a partial clone can lack the blobs beside an edited path. It reads and writes only the
// directories of the edited paths, since an index holds every path of the tree and takes many times as
// long.
func (r *Repo) EditTree(ctx context.Context, tree string, edits []Edit) (string, error) {
	treeOID, err := r.Tree(ctx, tree)
	if err != nil {
		return "", err
	}
	if len(edits) == 0 {
		return treeOID, nil
	}
	root, err := r.readDirectories(ctx, treeOID, edits)
	if err != nil {
		return "", err
	}
	for _, e := range edits {
		if e.Delete {
			root.remove(strings.Split(e.Path, "/"))
		}
	}
	for _, e := range edits {
		if !e.Delete {
			root.put(strings.Split(e.Path, "/"), e)
		}
	}
	return r.writeDirectories(ctx, root)
}

func indexHolds(e Edit) bool {
	for name := range strings.SplitSeq(e.Path, "/") {
		if name == "" || name == "." || name == ".." || strings.Contains(name, "\x00") {
			return false
		}
		for part := range strings.SplitSeq(name, `\`) {
			stem, _, _ := strings.Cut(part, ":")
			stem = strings.TrimRight(stem, " .")
			if strings.EqualFold(stem, ".git") || strings.EqualFold(stem, "git~1") || e.Mode == "120000" && strings.EqualFold(stem, ".gitmodules") {
				return false
			}
		}
	}
	return true
}

func (r *Repo) readDirectories(ctx context.Context, treeOID string, edits []Edit) (*directory, error) {
	above := map[string]bool{}
	for _, e := range edits {
		if !indexHolds(e) {
			return nil, fmt.Errorf("%+q is no path that an index can hold", e.Path)
		}
		for dir := path.Dir(e.Path); dir != "." && !above[dir]; dir = path.Dir(dir) {
			above[dir] = true
		}
	}
	listings := [][]string{nil}
	if len(above) > 0 {
		dirs := make([]string, 0, len(above))
		for dir := range above {
			dirs = append(dirs, dir+"/")
		}
		slices.Sort(dirs)
		listings = append(listings, dirs)
	}
	root := newDirectory()
	read := map[string]*directory{".": root}
	for _, dirs := range listings {
		out, err := r.Run(ctx, nil, append([]string{"--literal-pathspecs", "ls-tree", "-z", "-t", "--full-tree", "--", treeOID}, dirs...)...)
		if err != nil {
			return nil, err
		}
		entries, err := treeEntries(treeOID, out)
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			dir, name := read[path.Dir(e.Path)], path.Base(e.Path)
			if dir == nil {
				return nil, fmt.Errorf("git ls-tree %s printed %+q before its directory", treeOID, e.Path)
			}
			dir.entries[name] = e
			if e.Type == "tree" && above[e.Path] && dir.children[name] == nil {
				child := newDirectory()
				dir.children[name], read[e.Path] = child, child
			}
		}
	}
	return root, nil
}

func (d *directory) remove(names []string) {
	name, rest := names[0], names[1:]
	if len(rest) == 0 {
		if d.entries[name].Type != "tree" {
			delete(d.entries, name)
		}
		return
	}
	child := d.children[name]
	if child == nil {
		return
	}
	child.remove(rest)
	if len(child.entries) == 0 {
		delete(d.entries, name)
		delete(d.children, name)
	}
}

func (d *directory) put(names []string, e Edit) {
	name, rest := names[0], names[1:]
	if len(rest) == 0 {
		kind := "blob"
		if e.Mode == "160000" {
			kind = "commit"
		}
		d.entries[name] = Entry{Mode: e.Mode, Type: kind, OID: e.OID}
		delete(d.children, name)
		return
	}
	child := d.children[name]
	if child == nil {
		child = newDirectory()
		d.entries[name], d.children[name] = Entry{Mode: "040000", Type: "tree"}, child
	}
	child.put(rest, e)
}

func (r *Repo) writeDirectories(ctx context.Context, root *directory) (string, error) {
	type place struct {
		above *directory
		name  string
		dir   *directory
	}
	levels := [][]place{{{dir: root}}}
	for {
		var next []place
		for _, p := range levels[len(levels)-1] {
			for name, child := range p.dir.children {
				next = append(next, place{above: p.dir, name: name, dir: child})
			}
		}
		if len(next) == 0 {
			break
		}
		levels = append(levels, next)
	}
	var written []string
	for _, level := range slices.Backward(levels) {
		var input bytes.Buffer
		for _, p := range level {
			for name, e := range p.dir.entries {
				fmt.Fprintf(&input, "%s %s %s\t%s\x00", e.Mode, e.Type, e.OID, name)
			}
			input.WriteByte(0)
		}
		out, err := r.Run(ctx, input.Bytes(), "mktree", "-z", "--batch", "--missing")
		if err != nil {
			return "", err
		}
		if written = strings.Fields(string(out)); len(written) != len(level) {
			return "", fmt.Errorf("git mktree wrote %d trees of %d", len(written), len(level))
		}
		for i, p := range level {
			if p.above != nil {
				p.above.entries[p.name] = Entry{Mode: "040000", Type: "tree", OID: written[i]}
			}
		}
	}
	return written[0], nil
}
