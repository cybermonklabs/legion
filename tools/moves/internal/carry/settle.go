package carry

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/tools/moves/internal/gitx"
	"github.com/cybermonklabs/legion/tools/moves/internal/manifest"
	"github.com/cybermonklabs/legion/tools/moves/internal/transform"
)

func settle(ctx context.Context, r *gitx.Repo, moves []manifest.Loaded, entries splitSides, merged gitx.MergeResult, stdout io.Writer) (gitx.MergeResult, error) {
	if merged.Clean {
		return merged, nil
	}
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
