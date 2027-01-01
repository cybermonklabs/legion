package conflicts

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/commitid"
)

const StackNotUpToDatePrefix = "the stack is not up to date:"

const LateAnswerPrefix = "the worker had not answered this "

var errStackNotUpToDate = errors.New(StackNotUpToDatePrefix + " below is not an ancestor of head, so head's landing is not judged until head holds below")

type landingKey struct {
	base, below, head string
}

type landing struct {
	parent     string
	change     string
	conflicts  []string
	conflicted bool
	stale      bool
}

type beforeKey struct {
	parent, protected string
}

type beforeEntry struct {
	before mergeResult
	landed string
}

type renameKey struct {
	base, change string
}

type changeDiffKey struct {
	parent, change string
}

type diffSummary struct {
	eligible bool
	entries  []diffTreeEntry
	dirs     map[string]bool
}

type protSummary struct {
	eligible   bool
	side2Paths map[string]bool
	side2Dirs  map[string]bool
}

var (
	emptySHA256         = sha256.Sum256(nil)
	conflictLeftPrefix  = []byte("<<<<<<< ")
	conflictRightPrefix = []byte(">>>>>>> ")
	conflictBasePrefix  = []byte("||||||| ")
	conflictLeftMarker  = []byte("<<<<<<<")
	conflictRightMarker = []byte(">>>>>>>")
	conflictBaseMarker  = []byte("|||||||")
)

type pendingStep struct {
	index  int
	parent string
	change string
}

type judgeResult struct {
	verdict Verdict
	files   []string
	err     error
}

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

func (g *gitRunner) judge(ctx context.Context, base string, q Question) (Verdict, []string, error) {
	parent, change, conflicts, err := g.land(ctx, base, q)
	if err != nil {
		return "", nil, err
	}
	if conflicts != nil {
		return VerdictChangeConflictsBase, conflicts, nil
	}
	return g.steps(ctx, parent, change, q.Protected)
}

func (g *gitRunner) land(ctx context.Context, base string, q Question) (parent, change string, conflicts []string, err error) {
	parent = base
	var options []string
	if q.Below != "" {
		upToDate, err := g.isAncestor(ctx, q.Below, q.Head)
		if err != nil {
			return "", "", nil, err
		}
		if !upToDate {
			return "", "", nil, errStackNotUpToDate
		}
		below, err := g.merge(ctx, nil, "change", base, "priority", q.Below)
		if err != nil {
			return "", "", nil, err
		}
		if below.conflicted {
			return "", "", normalNames(below.paths), nil
		}
		if parent, err = g.squash(ctx, base, below.tree); err != nil {
			return "", "", nil, err
		}
		options = []string{"--merge-base=" + q.Below}
	}
	head, err := g.merge(ctx, options, "change", parent, "priority", q.Head)
	if err != nil {
		return "", "", nil, err
	}
	if head.conflicted {
		return "", "", normalNames(head.paths), nil
	}
	change, err = g.squash(ctx, parent, head.tree)
	if err != nil {
		return "", "", nil, err
	}
	return parent, change, nil, nil
}

func (r *repository) land(ctx context.Context, g *gitRunner, base, below, head string) (landing, error) {
	key := landingKey{base: base, below: below, head: head}
	return r.landings.get(ctx, key, func() (landing, error) {
		parent := base
		var options []string
		if below != "" {
			upToDate, err := g.isAncestor(ctx, below, head)
			if err != nil {
				return landing{}, err
			}
			if !upToDate {
				return landing{stale: true}, nil
			}
			lower, err := r.land(ctx, g, base, "", below)
			if err != nil {
				return landing{}, err
			}
			if lower.conflicted {
				return landing{conflicts: lower.conflicts, conflicted: true}, nil
			}
			parent = lower.change
			options = []string{"--merge-base=" + below}
		}
		merged, err := g.merge(ctx, options, "change", parent, "priority", head)
		if err != nil {
			return landing{}, err
		}
		if merged.conflicted {
			return landing{conflicts: normalNames(merged.paths), conflicted: true}, nil
		}
		change, err := g.squash(ctx, parent, merged.tree)
		if err != nil {
			return landing{}, err
		}
		return landing{parent: parent, change: change}, nil
	})
}

func (g *gitRunner) computeBefore(ctx context.Context, parent, protected string) (beforeEntry, error) {
	before, err := g.merge(ctx, nil, "change", parent, "priority", protected)
	if err != nil {
		return beforeEntry{}, err
	}
	if !before.conflicted {
		return beforeEntry{before: before}, nil
	}
	landed, err := g.squash(ctx, parent, before.tree)
	if err != nil {
		return beforeEntry{}, err
	}
	return beforeEntry{before: before, landed: landed}, nil
}

func (r *repository) beforeStep(ctx context.Context, g *gitRunner, parent, protected string) (beforeEntry, error) {
	key := beforeKey{parent: parent, protected: protected}
	return r.befores.get(ctx, key, func() (beforeEntry, error) {
		return g.computeBefore(ctx, parent, protected)
	})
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

func (g *gitRunner) steps(ctx context.Context, base, change, protected string) (Verdict, []string, error) {
	ours, err := g.merge(ctx, nil, "change", change, "priority", protected)
	if err != nil {
		return "", nil, err
	}
	if !ours.conflicted {
		return VerdictClean, []string{}, nil
	}
	var b beforeEntry
	if g.unchanged {
		b, err = g.computeBefore(ctx, base, protected)
	} else {
		b, err = g.repo.beforeStep(ctx, g, base, protected)
	}
	if err != nil {
		return "", nil, err
	}
	if !b.before.conflicted {
		return VerdictConflict, normalNames(ours.paths), nil
	}
	comparison := comparison{g: g}
	if g.unchanged {
		comparison.entries = make(map[treePath]treeEntry)
		comparison.blobs = make(map[string][]byte)
	}
	var first map[string]bool
	for attempt := range 2 {
		options := []string{"--merge-base=" + base}
		if attempt == 1 {
			options = append(options, "--strategy-option=find-renames=1%")
		}
		applied, err := g.merge(ctx, options, "change", change, "landed", b.landed)
		if err != nil {
			return "", nil, err
		}
		caused := applied.paths
		if !applied.conflicted {
			caused, err = comparison.compare(ctx, base, change, ours, b.before, applied)
			if err != nil {
				return "", nil, err
			}
			if len(caused) == 0 {
				return VerdictClean, []string{}, nil
			}
		}
		if attempt == 0 {
			first = caused
		}
	}
	return VerdictConflict, normalNames(first), nil
}

func normalNames(paths map[string]bool) []string {
	names := make(map[string]bool, len(paths))
	for path := range paths {
		for _, suffix := range []string{"~change", "~priority", "~landed"} {
			if trimmed, ok := strings.CutSuffix(path, suffix); ok {
				path = trimmed
				break
			}
		}
		names[path] = true
	}
	out := slices.AppendSeq(make([]string, 0, len(names)), maps.Keys(names))
	slices.Sort(out)
	return out
}

type treePath struct{ tree, path string }
type treeEntry struct{ oid, kind string }
type comparison struct {
	g       *gitRunner
	entries map[treePath]treeEntry
	blobs   map[string][]byte
	renamed map[string]string
}

func (c *comparison) entry(ctx context.Context, tree, path string) (treeEntry, error) {
	key := treePath{tree, path}
	if entry, ok := c.entries[key]; ok {
		return entry, nil
	}
	data, err := c.g.run(ctx, nil, "--literal-pathspecs", "ls-tree", "-z", "--", tree, path)
	if err != nil {
		return treeEntry{}, err
	}
	var entry treeEntry
	if len(data) > 0 {
		meta, _, ok := bytes.Cut(data, []byte{'\t'})
		fields := bytes.Fields(meta)
		if !ok || len(fields) != 3 {
			return entry, fmt.Errorf("git ls-tree returned an unread entry")
		}
		entry = treeEntry{kind: string(fields[1]), oid: string(fields[2])}
	}
	c.entries[key] = entry
	return entry, nil
}

func (c *comparison) unlabelled(ctx context.Context, tree, path string) ([]byte, error) {
	entry, err := c.entry(ctx, tree, path)
	if err != nil {
		return nil, err
	}
	if entry.kind != "blob" {
		return nil, nil
	}
	if blob, ok := c.blobs[entry.oid]; ok {
		return blob, nil
	}
	blob, err := c.g.run(ctx, nil, "cat-file", "blob", "--", entry.oid)
	if err != nil {
		return nil, err
	}
	c.blobs[entry.oid] = stripConflictLabels(blob)
	return c.blobs[entry.oid], nil
}

func stripConflictLabels(blob []byte) []byte {
	if !bytes.Contains(blob, conflictLeftPrefix) &&
		!bytes.Contains(blob, conflictRightPrefix) &&
		!bytes.Contains(blob, conflictBasePrefix) {
		return blob
	}
	var result bytes.Buffer
	result.Grow(len(blob))
	for len(blob) > 0 {
		line, rest, newline := bytes.Cut(blob, []byte{'\n'})
		switch {
		case bytes.HasPrefix(line, conflictLeftPrefix):
			line = conflictLeftMarker
		case bytes.HasPrefix(line, conflictRightPrefix):
			line = conflictRightMarker
		case bytes.HasPrefix(line, conflictBasePrefix):
			line = conflictBaseMarker
		}
		result.Write(line)
		if newline {
			result.WriteByte('\n')
		}
		blob = rest
	}
	return result.Bytes()
}

func (g *gitRunner) readRenames(ctx context.Context, base, change string) (map[string]string, error) {
	out, err := g.run(ctx, nil, "diff", "--find-renames", "--name-status", "-z", "--end-of-options", base, change, "--")
	if err != nil {
		return nil, err
	}
	fields := bytes.Split(out, []byte{0})
	renamed := make(map[string]string)
	for i := 0; i < len(fields) && len(fields[i]) > 0; {
		status := fields[i][0]
		i++
		if i >= len(fields) {
			return nil, fmt.Errorf("git diff returned an unread path")
		}
		old := string(fields[i])
		i++
		if status == 'R' || status == 'C' {
			if i >= len(fields) {
				return nil, fmt.Errorf("git diff returned an unread rename")
			}
			if status == 'R' {
				renamed[string(fields[i])] = old
			}
			i++
		}
	}
	return renamed, nil
}

func (r *repository) readRenames(ctx context.Context, g *gitRunner, base, change string) (map[string]string, error) {
	key := renameKey{base: base, change: change}
	return r.renames.get(ctx, key, func() (map[string]string, error) {
		return g.readRenames(ctx, base, change)
	})
}

type diffTreeEntry struct {
	path    string
	oldMode string
	newMode string
	oldOID  string
	newOID  string
	status  byte
}

func isBlobMode(mode string) bool {
	return isPlainFileMode(mode) || mode == "120000"
}

func isPlainFileMode(mode string) bool {
	return mode == "100644" || mode == "100755"
}

func addAncestorDirs(dst map[string]bool, path string) {
	for i := range len(path) {
		if path[i] == '/' {
			dst[path[:i]] = true
		}
	}
}

func parseDiffTreeRaw(out []byte) ([]diffTreeEntry, error) {
	if len(out) == 0 {
		return nil, nil
	}
	if out[len(out)-1] != 0 {
		return nil, fmt.Errorf("git diff-tree output missing NUL terminator")
	}
	fields := bytes.Split(out[:len(out)-1], []byte{0})
	if len(fields)%2 != 0 {
		return nil, fmt.Errorf("git diff-tree returned an odd number of fields")
	}
	entries := make([]diffTreeEntry, 0, len(fields)/2)
	for i := 0; i < len(fields); i += 2 {
		meta := fields[i]
		if len(meta) == 0 || meta[0] != ':' {
			return nil, fmt.Errorf("git diff-tree returned an unread header")
		}
		parts := bytes.Fields(meta[1:])
		if len(parts) != 5 {
			return nil, fmt.Errorf("git diff-tree returned an unread header")
		}
		oldOID, newOID := string(parts[2]), string(parts[3])
		if !commitid.Valid(oldOID) || !commitid.Valid(newOID) || len(parts[4]) == 0 {
			return nil, fmt.Errorf("git diff-tree returned an unread header")
		}
		if parts[4][0] == 'R' || parts[4][0] == 'C' {
			return nil, fmt.Errorf("git diff-tree returned an unexpected rename/copy status")
		}
		if len(fields[i+1]) == 0 {
			return nil, fmt.Errorf("git diff-tree returned an empty path")
		}
		entries = append(entries, diffTreeEntry{
			oldMode: string(parts[0]),
			newMode: string(parts[1]),
			oldOID:  oldOID,
			newOID:  newOID,
			status:  parts[4][0],
			path:    string(fields[i+1]),
		})
	}
	return entries, nil
}

func (g *gitRunner) diffTreeRaw(ctx context.Context, oldTree, newTree string) ([]diffTreeEntry, error) {
	if oldTree == newTree {
		return nil, nil
	}
	out, err := g.run(ctx, nil, "diff-tree", "-r", "--no-renames", "--raw", "--no-abbrev", "-z", "--end-of-options", oldTree, newTree, "--")
	if err != nil {
		return nil, err
	}
	return parseDiffTreeRaw(out)
}

func (g *gitRunner) diffTreeRawBatch(ctx context.Context, pairs [][2]string) ([][]diffTreeEntry, error) {
	results := make([][]diffTreeEntry, len(pairs))
	var asked []int
	var stdin bytes.Buffer
	for k, p := range pairs {
		if p[0] == p[1] {
			continue
		}
		if !commitid.Valid(p[0]) || !commitid.Valid(p[1]) {
			return nil, fmt.Errorf("git diff-tree --stdin given a tree that is not an object name")
		}
		asked = append(asked, k)
		stdin.WriteString(p[0])
		stdin.WriteByte(' ')
		stdin.WriteString(p[1])
		stdin.WriteByte('\n')
	}
	if len(asked) == 0 {
		return results, nil
	}
	out, err := g.run(ctx, stdin.Bytes(), "diff-tree", "-r", "--no-renames", "--raw", "--no-abbrev", "-z", "--stdin")
	if err != nil {
		return nil, err
	}
	headers := make([]string, len(asked))
	for i, k := range asked {
		headers[i] = pairs[k][0] + " " + pairs[k][1]
	}
	parsed, err := parseDiffTreeRawStdin(out, headers)
	if err != nil {
		return nil, err
	}
	for i, k := range asked {
		results[k] = parsed[i]
	}
	return results, nil
}

func parseDiffTreeRawStdin(out []byte, headers []string) ([][]diffTreeEntry, error) {
	results := make([][]diffTreeEntry, len(headers))
	rest := out
	for i, header := range headers {
		line, after, ok := bytes.Cut(rest, []byte{'\n'})
		if !ok || string(line) != header {
			return nil, fmt.Errorf("git diff-tree --stdin returned an unexpected pair line")
		}
		rest = after
		end := 0
		for end < len(rest) && rest[end] == ':' {
			meta := bytes.IndexByte(rest[end:], 0)
			if meta < 0 {
				return nil, fmt.Errorf("git diff-tree output missing NUL terminator")
			}
			name := bytes.IndexByte(rest[end+meta+1:], 0)
			if name < 0 {
				return nil, fmt.Errorf("git diff-tree output missing NUL terminator")
			}
			end += meta + 1 + name + 1
		}
		entries, err := parseDiffTreeRaw(rest[:end])
		if err != nil {
			return nil, err
		}
		results[i] = entries
		rest = rest[end:]
	}
	if len(rest) != 0 {
		return nil, fmt.Errorf("git diff-tree --stdin returned unexpected trailing bytes")
	}
	return results, nil
}

func hasDisallowedStatus(entries []diffTreeEntry) bool {
	for _, e := range entries {
		if e.status != 'A' && e.status != 'M' && e.status != 'T' {
			return true
		}
	}
	return false
}

func (r *repository) changeDiff(ctx context.Context, g *gitRunner, parent, change string) (*diffSummary, error) {
	key := changeDiffKey{parent: parent, change: change}
	return r.changeDiffs.get(ctx, key, func() (*diffSummary, error) {
		entries, err := g.diffTreeRaw(ctx, parent, change)
		if err != nil {
			return nil, err
		}
		summary := &diffSummary{eligible: true, entries: entries, dirs: make(map[string]bool)}
		for _, e := range entries {
			addAncestorDirs(summary.dirs, e.path)
			if base := path.Base(e.path); base == ".gitattributes" || base == ".gitmodules" {
				summary.eligible = false
			}
			switch e.status {
			case 'M':
				if e.oldMode != e.newMode || !isPlainFileMode(e.oldMode) {
					summary.eligible = false
				}
			case 'A':
				if !isPlainFileMode(e.newMode) {
					summary.eligible = false
				}
			default:
				summary.eligible = false
			}
		}
		return summary, nil
	})
}

func (r *repository) protSummary(ctx context.Context, g *gitRunner, parent, protected string) (*protSummary, error) {
	key := beforeKey{parent: parent, protected: protected}
	return r.protMeta.get(ctx, key, func() (*protSummary, error) {
		out, err := g.run(ctx, nil, "merge-base", "--all", "--", parent, protected)
		if err != nil {
			if ExitedOne(err) {
				return &protSummary{eligible: false}, nil
			}
			return nil, err
		}
		mbs := strings.Fields(strings.TrimSpace(string(out)))
		if len(mbs) != 1 || !commitid.Valid(mbs[0]) {
			return &protSummary{eligible: false}, nil
		}
		mb := mbs[0]

		dr, err := g.diffTreeRaw(ctx, mb, protected)
		if err != nil {
			return nil, err
		}
		if hasDisallowedStatus(dr) {
			return &protSummary{eligible: false}, nil
		}

		dp, err := g.diffTreeRaw(ctx, mb, parent)
		if err != nil {
			return nil, err
		}
		if hasDisallowedStatus(dp) {
			return &protSummary{eligible: false}, nil
		}

		b, err := r.beforeStep(ctx, g, parent, protected)
		if err != nil {
			return nil, err
		}
		bdiff, err := g.diffTreeRaw(ctx, parent, b.before.tree)
		if err != nil {
			return nil, err
		}
		if hasDisallowedStatus(bdiff) {
			return &protSummary{eligible: false}, nil
		}

		side2Paths := make(map[string]bool, len(dr)+len(bdiff)+len(b.before.paths))
		for _, e := range dr {
			side2Paths[e.path] = true
		}
		for _, e := range bdiff {
			side2Paths[e.path] = true
		}
		for p := range b.before.paths {
			side2Paths[p] = true
		}
		for _, p := range normalNames(b.before.paths) {
			side2Paths[p] = true
		}
		side2Dirs := make(map[string]bool)
		for p := range side2Paths {
			addAncestorDirs(side2Dirs, p)
		}

		return &protSummary{
			eligible:   true,
			side2Paths: side2Paths,
			side2Dirs:  side2Dirs,
		}, nil
	})
}

func canShortCircuitClean(cd *diffSummary, ps *protSummary) bool {
	if !ps.eligible {
		return false
	}
	for _, e := range cd.entries {
		if ps.side2Paths[e.path] || ps.side2Dirs[e.path] {
			return false
		}
	}
	for d := range cd.dirs {
		if ps.side2Paths[d] {
			return false
		}
	}
	return true
}

type catFileHasher struct {
	want   []string
	next   int
	buf    []byte
	hashes map[string][32]byte
	err    error
}

func newCatFileHasher(want []string) *catFileHasher {
	return &catFileHasher{want: want, hashes: make(map[string][32]byte, len(want))}
}

func (h *catFileHasher) Write(p []byte) (int, error) {
	if h.err != nil {
		return len(p), nil
	}
	h.buf = append(h.buf, p...)
	consumed := 0
	for h.err == nil {
		n := h.object(h.buf[consumed:])
		if n == 0 {
			break
		}
		consumed += n
	}
	if consumed > 0 {
		h.buf = append([]byte(nil), h.buf[consumed:]...)
	}
	return len(p), nil
}

func (h *catFileHasher) object(b []byte) int {
	header, afterHeader, ok := bytes.Cut(b, []byte{'\n'})
	if !ok {
		return 0
	}
	if h.next == len(h.want) {
		h.err = fmt.Errorf("git cat-file --batch returned unexpected trailing bytes")
		return 0
	}
	fields := bytes.Fields(header)
	if len(fields) == 2 && string(fields[1]) == "missing" {
		h.err = fmt.Errorf("git cat-file --batch reported a missing blob")
		return 0
	}
	if len(fields) != 3 {
		h.err = fmt.Errorf("git cat-file --batch returned an unread header")
		return 0
	}
	gotOID := string(fields[0])
	kind := string(fields[1])
	size, err := strconv.ParseInt(string(fields[2]), 10, 64)
	if err != nil || size < 0 {
		h.err = fmt.Errorf("git cat-file --batch returned an unread object size")
		return 0
	}
	if gotOID != h.want[h.next] {
		h.err = fmt.Errorf("git cat-file --batch returned an unexpected object")
		return 0
	}
	if kind != "blob" {
		h.err = fmt.Errorf("git cat-file --batch returned non-blob object type %q", kind)
		return 0
	}
	if size >= int64(len(afterHeader)) {
		return 0
	}
	if afterHeader[size] != '\n' {
		h.err = fmt.Errorf("git cat-file --batch missing trailing newline after blob")
		return 0
	}
	h.hashes[gotOID] = sha256.Sum256(stripConflictLabels(afterHeader[:size]))
	h.next++
	return len(header) + 1 + int(size) + 1
}

func (h *catFileHasher) result() (map[string][32]byte, error) {
	switch {
	case h.err != nil:
		return nil, h.err
	case h.next < len(h.want) && !bytes.Contains(h.buf, []byte{'\n'}):
		return nil, fmt.Errorf("git cat-file --batch output truncated")
	case h.next < len(h.want):
		return nil, fmt.Errorf("git cat-file --batch output truncated reading blob")
	case len(h.buf) != 0:
		return nil, fmt.Errorf("git cat-file --batch returned unexpected trailing bytes")
	}
	return h.hashes, nil
}

func (r *repository) unlabelledBlobHashes(ctx context.Context, g *gitRunner, oids []string) (map[string][32]byte, error) {
	hashes, missing := r.unlabelledHashes.lookupBatch(oids)
	if len(missing) == 0 {
		return hashes, nil
	}
	var stdin bytes.Buffer
	for _, oid := range missing {
		stdin.WriteString(oid)
		stdin.WriteByte('\n')
	}
	hasher := newCatFileHasher(missing)
	if err := g.runTo(ctx, stdin.Bytes(), hasher, "cat-file", "--batch"); err != nil {
		return nil, err
	}
	fetched, err := hasher.result()
	if err != nil {
		return nil, err
	}
	r.unlabelledHashes.putBatch(fetched)
	maps.Copy(hashes, fetched)
	return hashes, nil
}

func (c *comparison) compare(ctx context.Context, base, change string, ours, before, applied mergeResult) (map[string]bool, error) {
	if c.g.unchanged {
		return c.compareUnchanged(ctx, base, change, ours, before, applied)
	}
	return c.compareOptimized(ctx, base, change, ours, before, applied)
}

func (c *comparison) compareOptimized(ctx context.Context, base, change string, ours, before, applied mergeResult) (map[string]bool, error) {
	entries, err := c.g.diffTreeRaw(ctx, applied.tree, ours.tree)
	if err != nil {
		return nil, err
	}
	pending, neededOIDs := blobDiffsOf(entries, nil)
	var hashes map[string][32]byte
	if len(pending) > 0 {
		if hashes, err = c.g.repo.unlabelledBlobHashes(ctx, c.g, neededOIDs); err != nil {
			return nil, err
		}
	}
	return c.causedBy(ctx, base, change, ours, before, pending, hashes)
}

type blobDiff struct {
	path      string
	oldIsBlob bool
	newIsBlob bool
	oldOID    string
	newOID    string
}

func blobDiffsOf(entries []diffTreeEntry, neededOIDs []string) ([]blobDiff, []string) {
	var pending []blobDiff
	for _, e := range entries {
		oldIsBlob := isBlobMode(e.oldMode)
		newIsBlob := isBlobMode(e.newMode)
		if !oldIsBlob && !newIsBlob {
			continue
		}
		if oldIsBlob && newIsBlob && e.oldOID == e.newOID {
			continue
		}
		pending = append(pending, blobDiff{
			path:      e.path,
			oldIsBlob: oldIsBlob,
			newIsBlob: newIsBlob,
			oldOID:    e.oldOID,
			newOID:    e.newOID,
		})
		if oldIsBlob {
			neededOIDs = append(neededOIDs, e.oldOID)
		}
		if newIsBlob {
			neededOIDs = append(neededOIDs, e.newOID)
		}
	}
	return pending, neededOIDs
}

func (c *comparison) causedBy(ctx context.Context, base, change string, ours, before mergeResult, pending []blobDiff, hashes map[string][32]byte) (map[string]bool, error) {
	caused := make(map[string]bool)
	for _, p := range pending {
		oldHash := emptySHA256
		if p.oldIsBlob {
			oldHash = hashes[p.oldOID]
		}
		newHash := emptySHA256
		if p.newIsBlob {
			newHash = hashes[p.newOID]
		}
		if oldHash != newHash {
			caused[p.path] = true
		}
	}
	for path := range ours.paths {
		if ours.marked[path] {
			continue
		}
		stages := ours.stages[path]
		if slices.Equal(stages, before.stages[path]) {
			continue
		}
		if c.renamed == nil {
			var err error
			if c.renamed, err = c.g.repo.readRenames(ctx, c.g, base, change); err != nil {
				return nil, err
			}
		}
		old := path
		if from, ok := c.renamed[path]; ok {
			old = from
		}
		if slices.Equal(stages, before.stages[old]) {
			continue
		}
		caused[path] = true
	}
	return caused, nil
}

type step3Compare struct {
	parent, change        string
	ours, before, applied mergeResult
}

type compareOutcome struct {
	caused map[string]bool
	err    error
}

func (r *repository) compareAll(ctx context.Context, g *gitRunner, items []step3Compare) []compareOutcome {
	outcomes := make([]compareOutcome, len(items))
	each := func() []compareOutcome {
		for k, it := range items {
			outcomes[k].caused, outcomes[k].err = (&comparison{g: g}).compare(ctx, it.parent, it.change, it.ours, it.before, it.applied)
		}
		return outcomes
	}
	pairs := make([][2]string, len(items))
	for k, it := range items {
		pairs[k] = [2]string{it.applied.tree, it.ours.tree}
	}
	entriesList, err := g.diffTreeRawBatch(ctx, pairs)
	if err != nil {
		return each()
	}
	pendings := make([][]blobDiff, len(items))
	var neededOIDs []string
	for k, entries := range entriesList {
		pendings[k], neededOIDs = blobDiffsOf(entries, neededOIDs)
	}
	var hashes map[string][32]byte
	if len(neededOIDs) > 0 {
		if hashes, err = r.unlabelledBlobHashes(ctx, g, neededOIDs); err != nil {
			return each()
		}
	}
	for k, it := range items {
		outcomes[k].caused, outcomes[k].err = (&comparison{g: g}).causedBy(ctx, it.parent, it.change, it.ours, it.before, pendings[k], hashes)
	}
	return outcomes
}

func (c *comparison) compareUnchanged(ctx context.Context, base, change string, ours, before, applied mergeResult) (map[string]bool, error) {
	out, err := c.g.run(ctx, nil, "diff", "--no-renames", "--name-only", "-z", "--end-of-options", applied.tree, ours.tree, "--")
	if err != nil {
		return nil, err
	}
	caused := make(map[string]bool)
	for _, path := range bytes.Split(out, []byte{0}) {
		if len(path) == 0 {
			continue
		}
		p := string(path)
		a, err := c.unlabelled(ctx, applied.tree, p)
		if err != nil {
			return nil, err
		}
		b, err := c.unlabelled(ctx, ours.tree, p)
		if err != nil {
			return nil, err
		}
		if !bytes.Equal(a, b) {
			caused[p] = true
		}
	}
	if c.renamed == nil {
		if c.renamed, err = c.g.readRenames(ctx, base, change); err != nil {
			return nil, err
		}
	}
	for path := range ours.paths {
		if ours.marked[path] {
			continue
		}
		stages := ours.stages[path]
		if slices.Equal(stages, before.stages[path]) {
			continue
		}
		old := path
		if from, ok := c.renamed[path]; ok {
			old = from
		}
		if slices.Equal(stages, before.stages[old]) {
			continue
		}
		caused[path] = true
	}
	return caused, nil
}
