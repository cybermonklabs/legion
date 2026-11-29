package census

import (
	"bytes"
	"errors"
	"fmt"
	"os/exec"
	"sort"
	"strings"
)

// Attribute is the Git attribute that holds a path's class.
const Attribute = "quality-class"

// Classify maps each path to its class, as git check-attr reads the attributes of the work tree
// of repo. A path with no class maps to "". A path count of 0 returns an empty map.
func Classify(repo string, paths []string) (map[string]string, error) {
	return ClassifyAt(repo, "", paths)
}

// ClassifyAt is Classify with the attributes of the tree-ish source (git check-attr --source),
// or of the work tree when source is "".
func ClassifyAt(repo, source string, paths []string) (map[string]string, error) {
	out := make(map[string]string, len(paths))
	if len(paths) == 0 {
		return out, nil
	}
	args := []string{"-C", repo, "check-attr", "-z", "--stdin"}
	if source != "" {
		args = append(args, "--source", source)
	}
	args = append(args, Attribute)
	cmd := exec.Command("git", args...)
	var stdin bytes.Buffer
	for _, p := range paths {
		stdin.WriteString(p)
		stdin.WriteByte(0)
	}
	cmd.Stdin = &stdin
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("git check-attr %s: %v: %s", Attribute, err, strings.TrimSpace(stderr.String()))
	}
	// Each record is three NUL-terminated fields: the path, the attribute and its value.
	fields := bytes.Split(stdout.Bytes(), []byte{0})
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
	if len(out) != len(paths) {
		return nil, fmt.Errorf("git check-attr answered for %d of %d paths", len(out), len(paths))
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

// Check classifies every path git ls-files lists in repo.
func Check(repo string) (Census, error) {
	cmd := exec.Command("git", "-C", repo, "ls-files", "-z")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return Census{}, fmt.Errorf("git ls-files: %v: %s", err, strings.TrimSpace(stderr.String()))
	}
	var paths []string
	for _, p := range bytes.Split(stdout.Bytes(), []byte{0}) {
		if len(p) > 0 {
			paths = append(paths, string(p))
		}
	}
	if len(paths) == 0 {
		return Census{}, errors.New("UNKNOWN: git ls-files listed no path")
	}
	classes, err := Classify(repo, paths)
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

// Line is the census line the command and the report print.
func (c Census) Line() string {
	return fmt.Sprintf("tracked %d, unclassified %d, unknown %d", c.Tracked, len(c.Unclassified), c.UnknownPaths())
}

func known(name string) bool {
	_, ok := Lookup(name)
	return ok
}
