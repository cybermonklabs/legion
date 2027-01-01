package conflicts

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/commitid"
)

type mergeResult struct {
	tree          string
	conflicted    bool
	paths, marked map[string]bool
	stages        map[string][]string
}

func (g *gitRunner) merge(ctx context.Context, options []string, leftName, leftSHA, rightName, rightSHA string) (mergeResult, error) {
	if g.unchanged {
		for _, ref := range [][2]string{{leftName, leftSHA}, {rightName, rightSHA}} {
			if _, err := g.run(ctx, nil, "update-ref", "--", "refs/heads/"+ref[0], ref[1]); err != nil {
				return mergeResult{}, err
			}
		}
	} else {
		for _, ref := range [][2]string{{leftName, leftSHA}, {rightName, rightSHA}} {
			if err := os.WriteFile(filepath.Join(g.dir, "refs", "heads", ref[0]), []byte(ref[1]+"\n"), 0o600); err != nil {
				return mergeResult{}, err
			}
		}
	}
	args := append([]string{"merge-tree", "--write-tree", "-z"}, options...)
	args = append(args, "--", leftName, rightName)
	out, err := g.run(ctx, nil, args...)
	if err != nil && !ExitedOne(err) {
		return mergeResult{}, err
	}
	fields := bytes.Split(out, []byte{0})
	tree := string(fields[0])
	if !commitid.Valid(tree) {
		return mergeResult{}, fmt.Errorf("git merge-tree returned no tree")
	}
	result := newMergeResult(tree, err != nil)
	if err == nil {
		return result, nil
	}
	i, ok := parseConflictEntries(&result, fields, 1)
	if !ok {
		return mergeResult{}, fmt.Errorf("git merge-tree returned an unread conflict entry")
	}
	if _, ok := parseConflictMessages(&result, fields, i+1); !ok {
		return mergeResult{}, fmt.Errorf("git merge-tree returned an unread conflict message")
	}
	return result, nil
}

func newMergeResult(tree string, conflicted bool) mergeResult {
	return mergeResult{tree: tree, conflicted: conflicted, paths: make(map[string]bool), marked: make(map[string]bool), stages: make(map[string][]string)}
}

func parseConflictEntries(result *mergeResult, fields [][]byte, i int) (int, bool) {
	for ; i < len(fields) && len(fields[i]) > 0; i++ {
		meta, path, ok := bytes.Cut(fields[i], []byte{'\t'})
		parts := bytes.Fields(meta)
		if !ok || len(parts) != 3 {
			return 0, false
		}
		p := string(path)
		result.paths[p] = true
		result.stages[p] = append(result.stages[p], string(parts[2])+" "+string(parts[0])+" "+string(parts[1]))
	}
	return i, true
}

func parseConflictMessages(result *mergeResult, fields [][]byte, i int) (int, bool) {
	binaryPaths := make(map[string]bool)
	for i < len(fields) && len(fields[i]) > 0 {
		count, err := strconv.Atoi(string(fields[i]))
		if err != nil || count < 0 || count > len(fields)-i-3 {
			return 0, false
		}
		kind := string(fields[i+count+1])
		if strings.HasPrefix(kind, "CONFLICT") {
			for _, path := range fields[i+1 : i+1+count] {
				p := string(path)
				result.paths[p] = true
				if kind == "CONFLICT (contents)" {
					result.marked[p] = true
				}
				if kind == "CONFLICT (binary)" {
					binaryPaths[p] = true
				}
			}
		}
		i += count + 3
	}
	for path := range binaryPaths {
		delete(result.marked, path)
	}
	for _, stages := range result.stages {
		slices.Sort(stages)
	}
	return i, true
}

func (g *gitRunner) squash(ctx context.Context, parent, tree string) (string, error) {
	return g.squashMessage(ctx, parent, tree, "merge window landing\n")
}

func (g *gitRunner) squashMessage(ctx context.Context, parent, tree, message string) (string, error) {
	out, err := g.run(ctx, []byte(message), "commit-tree", "-p", parent, "--", tree)
	return strings.TrimSpace(string(out)), err
}

func (g *gitRunner) mergeTreeFullBatch(ctx context.Context, stdin []byte) ([]mergeResult, bool) {
	out, err := g.run(ctx, stdin, "merge-tree", "--write-tree", "-z", "--stdin")
	if err != nil {
		return nil, false
	}
	return parseMergeTreeFullStdin(out, bytes.Count(stdin, []byte{'\n'}))
}

func parseMergeTreeFullStdin(out []byte, n int) ([]mergeResult, bool) {
	if n == 0 {
		return nil, len(out) == 0
	}
	if len(out) < 2 || !bytes.HasSuffix(out, []byte{0, 0}) {
		return nil, false
	}
	fields := bytes.Split(out[:len(out)-1], []byte{0})
	results := make([]mergeResult, 0, n)
	idx := 0
	for range n {
		if idx+2 >= len(fields) {
			return nil, false
		}
		status := string(fields[idx])
		tree := string(fields[idx+1])
		idx += 2
		if !commitid.Valid(tree) {
			return nil, false
		}
		switch status {
		case "1":
			if len(fields[idx]) != 0 {
				return nil, false
			}
			idx++
			results = append(results, mergeResult{tree: tree})
		case "0":
			res := newMergeResult(tree, true)
			end, ok := parseConflictEntries(&res, fields, idx)
			if !ok || end >= len(fields) {
				return nil, false
			}
			end, ok = parseConflictMessages(&res, fields, end+1)
			if !ok || end >= len(fields) {
				return nil, false
			}
			idx = end + 1
			results = append(results, res)
		default:
			return nil, false
		}
	}
	if idx != len(fields) {
		return nil, false
	}
	return results, true
}

func hasMovedAsideSuffix(r mergeResult, leftRef, rightRef string) bool {
	leftSuffix, rightSuffix := "~"+leftRef, "~"+rightRef
	leftInfix, rightInfix := leftSuffix+"_", rightSuffix+"_"
	for p := range r.paths {
		if strings.HasSuffix(p, leftSuffix) || strings.HasSuffix(p, rightSuffix) ||
			strings.Contains(p, leftInfix) || strings.Contains(p, rightInfix) {
			return true
		}
	}
	return false
}
