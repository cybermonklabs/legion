package conflicts

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// StackNotUpToDatePrefix identifies an answer whose head does not contain its lower layer.
const StackNotUpToDatePrefix = "the stack is not up to date:"

// errStackNotUpToDate answers a question whose Below is not an ancestor of its Head: the upper
// layer does not hold the lower layer's last commits, so how its landing lands is not judged.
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

// merge preserves the script's named refs, conflict entries and conflict-message
// paths. Private refs let comparisons run concurrently without moving a name
// another comparison is using, including the labels written into conflict text.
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
	if err != nil && !exitOne(err) {
		return mergeResult{}, err
	}
	fields := bytes.Split(out, []byte{0})
	if len(fields) == 0 || !shaRule.Match(fields[0]) {
		return mergeResult{}, fmt.Errorf("git merge-tree returned no tree")
	}
	result := mergeResult{tree: string(fields[0]), conflicted: err != nil, paths: make(map[string]bool), marked: make(map[string]bool), stages: make(map[string][]string)}
	if err == nil {
		return result, nil
	}
	i := 1
	for ; i < len(fields) && len(fields[i]) > 0; i++ {
		meta, path, ok := bytes.Cut(fields[i], []byte{'\t'})
		parts := bytes.Fields(meta)
		if !ok || len(parts) != 3 {
			return mergeResult{}, fmt.Errorf("git merge-tree returned an unread conflict entry")
		}
		p := string(path)
		result.paths[p] = true
		result.stages[p] = append(result.stages[p], string(parts[2])+" "+string(parts[0])+" "+string(parts[1]))
	}
	binaryPaths := make(map[string]bool)
	for i++; i < len(fields) && len(fields[i]) > 0; {
		count, err := strconv.Atoi(string(fields[i]))
		if err != nil || count < 0 || count > len(fields)-i-3 {
			return mergeResult{}, fmt.Errorf("git merge-tree returned an unread conflict message")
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
	return result, nil
}

// squash writes tree as one commit on parent. The runner fixes the author, the committer and the
// date, so a squash of the same tree on the same parent has the same SHA every time.
func (g *gitRunner) squash(ctx context.Context, parent, tree string) (string, error) {
	out, err := g.run(ctx, []byte("priority-conflicts\n"), "commit-tree", "-p", parent, "--", tree)
	return strings.TrimSpace(string(out)), err
}

// judge answers whether landing q.Head on base adds a conflict to q.Protected: the change lands
// as the queue lands it (land), then the script's three steps judge it (steps).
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

// land answers the change the queue lands for q and its parent. A bottom layer's parent is base.
// A stacked layer's parent is the squash of Below on base, and the change merges Head onto it
// over Below, the commit Head's own layer starts from: the squash holds none of Below's ancestry,
// so git's own merge base would judge from an older fork point. Where a landing conflicts, land
// answers its files, sorted and never nil, and no commits.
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

// land resolves and caches the landing of (base, below, head) in r's kept-landing cache.
// Callers must hold r.objects.RLock().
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

// beforeStep resolves and caches Step 2's merge of (parent, protected) and, when conflicted,
// its squash onto parent. Callers must hold r.objects.RLock().
func (r *repository) beforeStep(ctx context.Context, g *gitRunner, parent, protected string) (beforeEntry, error) {
	key := beforeKey{parent: parent, protected: protected}
	return r.befores.get(ctx, key, func() (beforeEntry, error) {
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
	})
}

// step1Batch runs one git merge-tree --stdin invocation to find which (change, protected) pairs
// merge cleanly. On any error or unexpected output shape it returns ok=false so the caller falls
// back to individual steps for every question in the sub-batch.
func (g *gitRunner) step1Batch(ctx context.Context, items []pendingStep, questions []Question) ([]bool, bool) {
	var stdin bytes.Buffer
	stdin.Grow(len(items) * 82)
	for _, item := range items {
		stdin.WriteString(item.change)
		stdin.WriteByte(' ')
		stdin.WriteString(questions[item.index].Protected)
		stdin.WriteByte('\n')
	}
	out, err := g.run(ctx, stdin.Bytes(), "merge-tree", "--write-tree", "--no-messages", "--name-only", "-z", "--stdin")
	if err != nil {
		return nil, false
	}
	return parseMergeTreeStdin(out, len(items))
}

// parseMergeTreeStdin parses the NUL-delimited output of
//
//	git merge-tree --write-tree --no-messages --name-only -z --stdin
//
// for n pairs. Each record terminates with \0\0: "1\0<tree>\0\0" for a clean merge and
// "0\0<tree>\0[<path>\0...]\0" for a conflicted merge.
func parseMergeTreeStdin(out []byte, n int) ([]bool, bool) {
	if n == 0 {
		return nil, len(out) == 0
	}
	if !bytes.HasSuffix(out, []byte{0, 0}) {
		return nil, false
	}
	records := bytes.Split(out[:len(out)-2], []byte{0, 0})
	if len(records) != n {
		return nil, false
	}
	clean := make([]bool, n)
	for i, rec := range records {
		fields := bytes.Split(rec, []byte{0})
		if len(fields) < 2 || !shaRule.Match(fields[1]) {
			return nil, false
		}
		switch string(fields[0]) {
		case "1":
			if len(fields) != 2 {
				return nil, false
			}
			clean[i] = true
		case "0":
			clean[i] = false
		default:
			return nil, false
		}
	}
	return clean, true
}

// steps is the script's judge: whether change, one commit on base, adds a conflict to protected,
// by the script's three steps.
func (g *gitRunner) steps(ctx context.Context, base, change, protected string) (Verdict, []string, error) {
	// Step 1: merge the change with the priority head, using git's merge base.
	ours, err := g.merge(ctx, nil, "change", change, "priority", protected)
	if err != nil {
		return "", nil, err
	}
	if !ours.conflicted {
		return VerdictClean, []string{}, nil
	}
	// Step 2: an already-stale priority head owns its conflicts with the base.
	var before mergeResult
	var landed string
	if g.unchanged {
		before, err = g.merge(ctx, nil, "change", base, "priority", protected)
		if err != nil {
			return "", nil, err
		}
		if !before.conflicted {
			return VerdictConflict, normalNames(ours.paths), nil
		}
		// Step 3: apply the change's edits to the priority head merged into the base.
		// Retry at 1% rename similarity. The retry may only clear the verdict; the
		// first attempt keeps the paths when neither attempt clears it.
		landed, err = g.squash(ctx, base, before.tree)
		if err != nil {
			return "", nil, err
		}
	} else {
		b, err := g.repo.beforeStep(ctx, g, base, protected)
		if err != nil {
			return "", nil, err
		}
		if !b.before.conflicted {
			return VerdictConflict, normalNames(ours.paths), nil
		}
		// Step 3: apply the change's edits to the priority head merged into the base.
		// Retry at 1% rename similarity. The retry may only clear the verdict; the
		// first attempt keeps the paths when neither attempt clears it.
		before = b.before
		landed = b.landed
	}
	comparison := comparison{g: g, entries: make(map[treePath]treeEntry), blobs: make(map[string][]byte)}
	var first map[string]bool
	for attempt := range 2 {
		options := []string{"--merge-base=" + base}
		if attempt == 1 {
			options = append(options, "--strategy-option=find-renames=1%")
		}
		applied, err := g.merge(ctx, options, "change", change, "landed", landed)
		if err != nil {
			return "", nil, err
		}
		caused := applied.paths
		if !applied.conflicted {
			caused, err = comparison.compare(ctx, base, change, ours, before, applied)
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

// normalNames is the script's unaside: each path without the ~change, ~priority or ~landed git
// adds to a path it moves aside, once each, sorted.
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
	// renamed is the change's renames, read once as the script reads them; nil until read.
	renamed map[string]string
}

func (c *comparison) entry(ctx context.Context, tree, path string) (treeEntry, error) {
	key := treePath{tree, path}
	if entry, ok := c.entries[key]; ok {
		return entry, nil
	}
	data, err := c.g.run(ctx, nil, "--literal-pathspecs", "ls-tree", "-z", tree, "--", path)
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

// unlabelled is the script's unlabelled: the file at path in tree with the label taken off each
// conflict marker line, and nil for a path that is no file in tree.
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
	blob, err := c.g.run(ctx, nil, "cat-file", "blob", entry.oid)
	if err != nil {
		return nil, err
	}
	// sed's rule removes labels, not marker lines or frame boundaries. Preserve
	// a missing final newline, binary bytes and literal marker-like content.
	var result bytes.Buffer
	for len(blob) > 0 {
		line, rest, newline := bytes.Cut(blob, []byte{'\n'})
		for _, prefix := range []string{"<<<<<<< ", ">>>>>>> ", "||||||| "} {
			if bytes.HasPrefix(line, []byte(prefix)) {
				line = []byte(prefix[:7])
				break
			}
		}
		result.Write(line)
		if newline {
			result.WriteByte('\n')
		}
		blob = rest
	}
	c.blobs[entry.oid] = result.Bytes()
	return c.blobs[entry.oid], nil
}

// readRenames is the script's read_renames: each path the change renamed, mapped to the path it
// renamed it from.
func (c *comparison) readRenames(ctx context.Context, base, change string) (map[string]string, error) {
	out, err := c.g.run(ctx, nil, "diff", "--find-renames", "--name-status", "-z", base, change, "--")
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

// compare is the script's compare: after a clean step 3, each file where step 1's result differs
// from step 3's, the labels of conflict markers aside, and each conflict git writes no markers for
// whose stages differ from step 2's for the same path and for the path the change renamed it from.
func (c *comparison) compare(ctx context.Context, base, change string, ours, before, applied mergeResult) (map[string]bool, error) {
	out, err := c.g.run(ctx, nil, "diff", "--no-renames", "--name-only", "-z", applied.tree, ours.tree, "--")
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
		if c.renamed, err = c.readRenames(ctx, base, change); err != nil {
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
