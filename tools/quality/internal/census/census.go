package census

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/cybermonklabs/legion/tools/quality/internal/gitx"
)

const Attribute = "quality-class"

const emptyTree = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"

func ClassifyAt(ctx context.Context, repo, source string, paths []string) (map[string]string, error) {
	return checkAttr(ctx, repo, nil, source, paths)
}

func ClassifyUnder(ctx context.Context, repo, attrs string, paths []string) (map[string]string, error) {
	return checkAttr(ctx, repo, []string{"-c", "core.attributesFile=" + attrs}, emptyTree, paths)
}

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

type Census struct {
	Tracked      int
	Counts       map[string]int
	Unclassified []string
	Unknown      map[string][]string
}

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

func (c Census) UnknownPaths() int {
	n := 0
	for _, ps := range c.Unknown {
		n += len(ps)
	}
	return n
}

func (c Census) Failed() bool {
	return c.Tracked == 0 || len(c.Unclassified) > 0 || c.UnknownPaths() > 0
}

func (c Census) Line() string {
	return fmt.Sprintf("tracked %d, unclassified %d, unknown %d", c.Tracked, len(c.Unclassified), c.UnknownPaths())
}

func known(name string) bool {
	_, ok := Lookup(name)
	return ok
}
