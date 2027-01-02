package conflicts

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"slices"
)

var emptySHA256 = sha256.Sum256(nil)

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
