package gitx

import (
	"bytes"
	"context"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
)

type Edit struct {
	Path   string
	Mode   string
	OID    string
	Delete bool
}

type directory map[string]*node

type node struct {
	Entry
	below directory
}

// EditTree makes the deletions of edits in tree, then its other edits, and returns the new tree. A
// file takes the place of a directory and the reverse, as in an index. It refuses an unclean path and
// the usual forms of .git, which an index leaves out too. Unlike an index, it keeps each mode as it is
// given and an empty directory that holds no edited path, and it writes an entry whose object the
// repository lacks, since a partial clone can lack the blobs beside an edited path. It reads and writes
// only the directories of the edited paths, since an index holds every path of the tree and takes many
// times as long.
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

// EmptyTree returns the id of the tree with no entry, which the repository's object format decides.
func (r *Repo) EmptyTree(ctx context.Context) (string, error) {
	return r.Line(ctx, "mktree")
}

var gitmodules = regexp.MustCompile(`(?is)(?:^|/)\.gitmodules/|(?:^|[/\\])(?:\.gitmodules|gitmod~[1-4])[ .]*(?::.*)?$`)

func indexHolds(e Edit) bool {
	if e.Mode == "120000" && gitmodules.MatchString(e.Path) {
		return false
	}
	for name := range strings.SplitSeq(e.Path, "/") {
		if name == "" || name == "." || name == ".." || strings.Contains(name, "\x00") {
			return false
		}
		for part := range strings.SplitSeq(name, `\`) {
			stem, _, _ := strings.Cut(part, ":")
			stem = strings.TrimRight(stem, " .")
			if strings.EqualFold(stem, ".git") || strings.EqualFold(stem, "git~1") {
				return false
			}
		}
	}
	return true
}

func (r *Repo) readDirectories(ctx context.Context, treeOID string, edits []Edit) (directory, error) {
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
	root := directory{}
	read := map[string]directory{".": root}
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
			if dir[name] != nil {
				continue
			}
			dir[name] = &node{Entry: e}
			if e.Type == "tree" && above[e.Path] {
				dir[name].below = directory{}
				read[e.Path] = dir[name].below
			}
		}
	}
	return root, nil
}

func (d directory) remove(names []string) {
	name, rest := names[0], names[1:]
	n := d[name]
	if n == nil {
		return
	}
	if len(rest) == 0 {
		if n.Type != "tree" {
			delete(d, name)
		}
		return
	}
	if n.below == nil {
		return
	}
	n.below.remove(rest)
	if len(n.below) == 0 {
		delete(d, name)
	}
}

func (d directory) put(names []string, e Edit) {
	name, rest := names[0], names[1:]
	if len(rest) == 0 {
		kind := "blob"
		if e.Mode == "160000" {
			kind = "commit"
		}
		d[name] = &node{Entry: Entry{Mode: e.Mode, Type: kind, OID: e.OID}}
		return
	}
	n := d[name]
	if n == nil || n.below == nil {
		n = &node{Entry: Entry{Mode: "040000", Type: "tree"}, below: directory{}}
		d[name] = n
	}
	n.below.put(rest, e)
}

func (r *Repo) writeDirectories(ctx context.Context, top directory) (string, error) {
	root := &node{below: top}
	levels := [][]*node{{root}}
	for {
		var next []*node
		for _, n := range levels[len(levels)-1] {
			for _, child := range n.below {
				if child.below != nil {
					next = append(next, child)
				}
			}
		}
		if len(next) == 0 {
			break
		}
		levels = append(levels, next)
	}
	for _, level := range slices.Backward(levels) {
		var input bytes.Buffer
		for _, n := range level {
			for name, e := range n.below {
				fmt.Fprintf(&input, "%s %s %s\t%s\x00", e.Mode, e.Type, e.OID, name)
			}
			input.WriteByte(0)
		}
		out, err := r.Run(ctx, input.Bytes(), "mktree", "-z", "--batch", "--missing")
		if err != nil {
			return "", err
		}
		written := strings.Fields(string(out))
		if len(written) != len(level) {
			return "", fmt.Errorf("git mktree wrote %d trees of %d", len(written), len(level))
		}
		for i, n := range level {
			n.OID = written[i]
		}
	}
	return root.OID, nil
}
