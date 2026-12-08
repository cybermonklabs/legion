package carry

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/transform"
)

func init() { afterMerge = append(afterMerge, settle) }

// settle applies the settle rules a file_split map declares to each per-entry file of that map
// that the merge left in conflict: a path under the map's destinations, never its skeleton. The
// map that owns a path is the first of the moves, in their order, whose destinations hold it.
// Each such path is settled by the first declared rule, in transform.SettleRules' order, that
// applies, and is then written as the rule says and is no longer unmerged; every other conflict
// stays. A comment line is one whose first byte is #, as in the shell, Python and YAML entries
// these rules were written for: a map whose entries are in another language declares none.
//
//   - removed: one side removed the entry and the other changed only its comment lines. The
//     entry is removed, its comments with it.
//   - reason: both sides added the entry with the same lines other than comments, and only one
//     of them wrote comment lines. That side's copy is kept.
//   - appended: one side only added comment lines to the entry, and in every copy the comment
//     lines come before all other lines. The other side's copy is kept, with the added lines
//     after its own comment lines. The branch's addition is tried first.
//
// Stage 1 is T(B), stage 2 U (main) and stage 3 T(H) (the branch), as merge-tree numbers them.
func settle(ctx context.Context, r *gitx.Repo, moves []manifest.Loaded, entries splitSides, merged gitx.MergeResult, stdout io.Writer) (gitx.MergeResult, error) {
	if merged.Clean {
		return merged, nil
	}
	// Each conflicted per-entry file of a map with settle rules, its stages by number, and every
	// stage's blob, read in one git cat-file.
	type candidate struct {
		path  string
		owner *manifest.Loaded
		sides [4]*gitx.Stage
	}
	byPath := map[string]*candidate{}
	owners, err := settleOwners(ctx, r, moves, merged.Conflicted)
	if err != nil {
		return merged, err
	}
	var candidates []*candidate
	for _, p := range merged.Conflicted {
		if m := owners[p]; m != nil && len(m.Settle) > 0 {
			c := &candidate{path: p, owner: m}
			byPath[p] = c
			candidates = append(candidates, c)
		}
	}
	for i, s := range merged.Stages {
		if c := byPath[s.Path]; c != nil {
			c.sides[s.Number] = &merged.Stages[i]
		}
	}
	emittedBySplit := func(c *candidate) bool {
		return (c.sides[1] == nil || entries.base[c.owner.ID][c.path]) &&
			(c.sides[3] == nil || entries.branch[c.owner.ID][c.path]) &&
			(c.sides[1] != nil || c.sides[3] != nil)
	}
	nonRegular := func(s *gitx.Stage) bool { return s != nil && s.Mode != "100644" && s.Mode != "100755" }
	candidates = slices.DeleteFunc(candidates, func(c *candidate) bool {
		return !emittedBySplit(c) || slices.ContainsFunc(c.sides[1:], nonRegular)
	})
	if len(candidates) == 0 {
		return merged, nil
	}
	var oids []string
	for _, c := range candidates {
		for _, s := range c.sides[1:] {
			if s != nil {
				oids = append(oids, s.OID)
			}
		}
	}
	blobs, err := r.Blobs(ctx, oids)
	if err != nil {
		return merged, err
	}

	var edits []gitx.Edit
	settled := map[string]bool{}
	for _, c := range candidates {
		copyOf := func(n int) *settleCopy {
			if c.sides[n] == nil {
				return nil
			}
			return &settleCopy{mode: c.sides[n].Mode, oid: c.sides[n].OID, lines: settleLines(blobs[c.sides[n].OID])}
		}
		rule, kept, why := settleRule(c.owner.Settle, copyOf(1), copyOf(2), copyOf(3))
		if rule == "" {
			continue
		}
		settled[c.path] = true
		switch {
		case kept == nil:
			edits = append(edits, gitx.Edit{Path: c.path, Delete: true})
		case kept.oid != "":
			edits = append(edits, gitx.Edit{Path: c.path, Mode: kept.mode, OID: kept.oid})
		default:
			oid, err := r.HashBlob(ctx, []byte(strings.Join(kept.lines, "")))
			if err != nil {
				return merged, err
			}
			edits = append(edits, gitx.Edit{Path: c.path, Mode: kept.mode, OID: oid})
		}
		_, _ = fmt.Fprintf(stdout, "legion-carry: SETTLED [%s]: %s: %s (map %s)\n", rule, c.path, why, c.owner.ID)
	}
	if len(settled) == 0 {
		return merged, nil
	}
	tree, err := r.EditTree(ctx, merged.Tree, edits)
	if err != nil {
		return merged, err
	}
	out := gitx.MergeResult{Tree: tree}
	for _, s := range merged.Stages {
		if !settled[s.Path] {
			out.Stages = append(out.Stages, s)
		}
	}
	for _, p := range merged.Conflicted {
		if !settled[p] {
			out.Conflicted = append(out.Conflicted, p)
		}
	}
	out.Clean = len(out.Stages) == 0
	return out, nil
}

// settleOwners gives each path the first file_split map whose destinations hold it, excluding
// each map's shared file. Selection is batched once per map, not once per conflicted path.
func settleOwners(ctx context.Context, r *gitx.Repo, moves []manifest.Loaded, paths []string) (map[string]*manifest.Loaded, error) {
	owners := map[string]*manifest.Loaded{}
	for i := range moves {
		m := &moves[i]
		if m.Kind != manifest.FileSplit {
			continue
		}
		selected, err := manifest.Select(ctx, r, m.Destinations, paths)
		if err != nil {
			return nil, err
		}
		for p := range selected {
			if owners[p] == nil && p != m.Sources[0] {
				owners[p] = m
			}
		}
	}
	return owners, nil
}

// settleCopy is one side's copy of an entry: its mode, its lines, each with its newline, and its
// blob, which a copy built by a rule has none of.
type settleCopy struct {
	mode, oid string
	lines     []string
}

func settleLines(content []byte) []string {
	lines := strings.SplitAfter(string(content), "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

func settleComment(line string) bool { return strings.HasPrefix(line, "#") }

// body is c's lines that are not comments, without their newlines and without the empty lines it
// ends with: an entry in the middle of the shared file ends with the blank line before the next
// one, which is no part of what the entry says.
func (c *settleCopy) body() []string {
	var body []string
	for _, l := range c.lines {
		if !settleComment(l) {
			body = append(body, strings.TrimSuffix(l, "\n"))
		}
	}
	for len(body) > 0 && body[len(body)-1] == "" {
		body = body[:len(body)-1]
	}
	return body
}

func (c *settleCopy) sameBodyAndMode(other *settleCopy) bool {
	return c.mode == other.mode && slices.Equal(c.body(), other.body())
}

func (c *settleCopy) commented() bool { return slices.ContainsFunc(c.lines, settleComment) }

// leading reports whether every comment line of c comes before its first other line.
func (c *settleCopy) leading() bool {
	other := false
	for _, l := range c.lines {
		if !settleComment(l) {
			other = true
		} else if other {
			return false
		}
	}
	return true
}

// added is the lines of c that base does not have, where c holds every line of base in its order
// (base's lines matched to c's from the left), and false where it does not.
func (c *settleCopy) added(base *settleCopy) ([]string, bool) {
	var extra []string
	i := 0
	for _, l := range c.lines {
		if i < len(base.lines) && strings.TrimSuffix(l, "\n") == strings.TrimSuffix(base.lines[i], "\n") {
			i++
			continue
		}
		extra = append(extra, l)
	}
	return extra, i == len(base.lines)
}

// settleRule is the first of the declared rules that settles an entry whose copies are base
// (T(B)), main (U) and branch (T(H)), nil for a side that has no copy: the rule's name, the copy
// to write (nil to remove the entry) and why, or "" where none applies.
func settleRule(declared []string, base, main, branch *settleCopy) (string, *settleCopy, string) {
	sides := []struct {
		name        string
		this, other *settleCopy
	}{{"your branch", branch, main}, {"main", main, branch}}
	for _, rule := range transform.SettleRules {
		if !slices.Contains(declared, rule) {
			continue
		}
		for _, s := range sides {
			switch rule {
			case transform.SettleRemoved:
				if base != nil && s.this == nil && s.other != nil && s.other.sameBodyAndMode(base) {
					return rule, nil, s.name + " removed this entry and the other side changed only its comment lines: it is removed, with them"
				}
			case transform.SettleReason:
				if base == nil && s.this != nil && s.other != nil && s.this.sameBodyAndMode(s.other) && s.this.commented() && !s.other.commented() {
					return rule, s.this, "both sides added this entry, and only " + s.name + " wrote comment lines for it: that copy is kept"
				}
			case transform.SettleAppended:
				if base == nil || s.this == nil || s.other == nil || !s.this.sameBodyAndMode(base) ||
					!base.leading() || !s.this.leading() || !s.other.leading() {
					continue
				}
				// Only comment lines added: a trailing blank line the body comparison ignores is no
				// comment, and an empty addition settles nothing.
				extra, ok := s.this.added(base)
				if !ok || len(extra) == 0 || slices.ContainsFunc(extra, func(l string) bool { return !settleComment(l) }) {
					continue
				}
				at := slices.IndexFunc(s.other.lines, func(l string) bool { return !settleComment(l) })
				if at < 0 {
					at = len(s.other.lines)
				}
				lines := slices.Clone(s.other.lines[:at])
				if at > 0 && !strings.HasSuffix(lines[at-1], "\n") {
					lines[at-1] += "\n"
				}
				for _, l := range extra {
					if !strings.HasSuffix(l, "\n") {
						l += "\n"
					}
					lines = append(lines, l)
				}
				lines = append(lines, s.other.lines[at:]...)
				return rule, &settleCopy{mode: s.other.mode, lines: lines},
					s.name + " only added comment lines to this entry: the other side's copy is kept, with those lines after its own comment lines; read them where they landed"
			}
		}
	}
	return "", nil, ""
}
