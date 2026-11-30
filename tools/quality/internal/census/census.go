package census

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/sjawhar/legion/tools/quality/internal/gitx"
)

// Attribute is the Git attribute that holds a path's class.
const Attribute = "quality-class"

// emptyTree is Git's empty tree: check-attr with it as --source reads no .gitattributes of the
// work tree or of any commit.
const emptyTree = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"

// ClassifyAt maps each path to its class, as git check-attr reads the attributes of the tree-ish
// source (--source), or of the work tree of repo when source is "". A path with no class maps to
// "". A path count of 0 returns an empty map.
func ClassifyAt(ctx context.Context, repo, source string, paths []string) (map[string]string, error) {
	return checkAttr(ctx, repo, nil, source, paths)
}

// ClassifyUnder maps each path to its class under the attributes file attrs alone: git check-attr
// reads it as core.attributesFile, with the empty tree as its source, so no .gitattributes of the
// work tree or of any commit counts.
func ClassifyUnder(ctx context.Context, repo, attrs string, paths []string) (map[string]string, error) {
	return checkAttr(ctx, repo, []string{"-c", "core.attributesFile=" + attrs}, emptyTree, paths)
}

// checkAttr runs git check-attr -z --stdin for Attribute over paths, with config (git -c options)
// before the command, and reads its answer: one record of three NUL-terminated fields (the path,
// the attribute and its value) for each distinct path. An answer that does not end in a NUL, that
// is not whole records, or that names another count of paths is an error, never a shorter map.
func checkAttr(ctx context.Context, repo string, config []string, source string, paths []string) (map[string]string, error) {
	out := make(map[string]string, len(paths))
	if len(paths) == 0 {
		return out, nil
	}
	args := append(append([]string(nil), config...), "check-attr", "-z", "--stdin")
	if source != "" {
		args = append(args, "--source", source)
	}
	args = append(args, Attribute)
	var stdin bytes.Buffer
	asked := make(map[string]bool, len(paths))
	for _, p := range paths {
		if !asked[p] {
			asked[p] = true
			stdin.WriteString(p)
			stdin.WriteByte(0)
		}
	}
	answer, err := gitx.Run(ctx, repo, &stdin, args...)
	if err != nil {
		return nil, err
	}
	fields := bytes.Split(answer, []byte{0})
	if n := len(fields); n == 0 || len(fields[n-1]) != 0 {
		return nil, errors.New("git check-attr: its output does not end in a NUL")
	}
	fields = fields[:len(fields)-1]
	if len(fields)%3 != 0 {
		return nil, fmt.Errorf("git check-attr: %d fields, not records of three", len(fields))
	}
	for i := 0; i < len(fields); i += 3 {
		value := string(fields[i+2])
		if value == "unspecified" {
			value = ""
		}
		out[string(fields[i])] = value
	}
	if len(out) != len(asked) {
		return nil, fmt.Errorf("git check-attr answered for %d of %d paths", len(out), len(asked))
	}
	return out, nil
}

// Census is every tracked path's class at once.
type Census struct {
	Tracked      int
	Counts       map[string]int      // paths of each class of Table
	Unclassified []string            // paths with no class
	Unknown      map[string][]string // a value Table does not hold, to the paths that carry it
}

// Check classifies every path git ls-files lists in repo, by the work tree's attributes.
func Check(ctx context.Context, repo string) (Census, error) {
	listed, err := gitx.Run(ctx, repo, nil, "ls-files", "-z")
	if err != nil {
		return Census{}, err
	}
	var paths []string
	for _, p := range bytes.Split(listed, []byte{0}) {
		if len(p) > 0 {
			paths = append(paths, string(p))
		}
	}
	if len(paths) == 0 {
		return Census{}, errors.New("UNKNOWN: git ls-files listed no path")
	}
	classes, err := ClassifyAt(ctx, repo, "", paths)
	if err != nil {
		return Census{}, err
	}
	c := Census{Tracked: len(paths), Counts: map[string]int{}, Unknown: map[string][]string{}}
	for _, p := range paths {
		switch v := classes[p]; {
		case v == "":
			c.Unclassified = append(c.Unclassified, p)
		case known(v):
			c.Counts[v]++
		default:
			c.Unknown[v] = append(c.Unknown[v], p)
		}
	}
	sort.Strings(c.Unclassified)
	for _, ps := range c.Unknown {
		sort.Strings(ps)
	}
	return c, nil
}

// UnknownPaths is the count of paths whose value Table does not hold.
func (c Census) UnknownPaths() int {
	n := 0
	for _, ps := range c.Unknown {
		n += len(ps)
	}
	return n
}

// Failed reports whether the census fails the report: a path with no class, a class value the
// table does not hold, or no path read at all.
func (c Census) Failed() bool {
	return c.Tracked == 0 || len(c.Unclassified) > 0 || c.UnknownPaths() > 0
}

// Line is the census line the command and the report print.
func (c Census) Line() string {
	return fmt.Sprintf("tracked %d, unclassified %d, unknown %d", c.Tracked, len(c.Unclassified), c.UnknownPaths())
}

func known(name string) bool {
	_, ok := Lookup(name)
	return ok
}
