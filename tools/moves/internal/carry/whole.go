package carry

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/cybermonklabs/legion/tools/moves/internal/gitx"
	"github.com/cybermonklabs/legion/tools/moves/internal/manifest"
	"github.com/cybermonklabs/legion/tools/moves/internal/refuse"
	"github.com/cybermonklabs/legion/tools/moves/internal/transform"
	"github.com/cybermonklabs/legion/tools/moves/internal/vcs"
)

func mergeWhole(ctx context.Context, r *gitx.Repo, moves []manifest.Loaded, sides splitSides, merged gitx.MergeResult, stdout io.Writer) (gitx.MergeResult, []vcs.SplitRecovery, error) {
	var unsplit []vcs.SplitRecovery
	for i := range moves {
		m := &moves[i]
		if m.Kind != manifest.FileSplit {
			continue
		}
		w, reason, err := mergeMapWhole(ctx, r, m, moves[i+1:], sides, merged)
		switch {
		case err != nil:
			return merged, nil, fmt.Errorf("the whole-file merge of map %s: %w", m.ID, err)
		case reason != "":
			_, _ = fmt.Fprintf(stdout, "legion-carry: NOT MERGED WHOLE: map %s: %s\n", m.ID, reason)
		case w != nil:
			merged = w.result
			outcome := "clean"
			if w.conflict {
				outcome = "conflict"
				unsplit = append(unsplit, vcs.SplitRecovery{ID: m.ID, KindOnly: len(m.Patches) > 0, FormatPending: len(m.Patches) > 0 && (m.BazelFormat || m.BiomeFormat)})
			}
			if w.apart != "" {
				_, _ = fmt.Fprintf(stdout, "legion-carry: PARTS APART: map %s: %s\n", m.ID, w.apart)
			}
			at := fmt.Sprintf("base lines %d-%d", w.lo, w.hi)
			if w.hi < w.lo {
				at = fmt.Sprintf("before base line %d", w.lo)
			}
			_, _ = fmt.Fprintf(stdout, "legion-carry: MERGED WHOLE [%s]: map %s: %s: %s\n", outcome, m.ID, m.Sources[0], at)
		}
	}
	return merged, unsplit, nil
}

type wholeMerge struct {
	result   gitx.MergeResult
	lo, hi   int
	conflict bool
	apart    string
}

type wholeFile struct {
	transform.Joined
	content []byte
}

func mergeMapWhole(ctx context.Context, r *gitx.Repo, m *manifest.Loaded, later []manifest.Loaded, sides splitSides, merged gitx.MergeResult) (*wholeMerge, string, error) {
	shared := m.Sources[0]
	if m.Joiner == nil {
		return nil, "the map names no joiner", nil
	}
	baseJoined, inBase := sides.baseJoins[m.ID]
	branchJoined, inBranch := sides.branchJoins[m.ID]
	switch {
	case !inBase:
		return nil, "T(B), the merge base with the moves applied, holds no " + shared + " that the split read whole", nil
	case !inBranch:
		return nil, "T(H), the branch with the moves applied, holds no " + shared + " that the split read whole", nil
	}
	upstream, err := r.LsTree(ctx, sides.upstream)
	if err != nil {
		return nil, "", err
	}
	skeleton, files, err := transform.MapEntries(ctx, r, upstream, m.Manifest)
	if err != nil {
		return nil, "", err
	}
	paths := slices.Concat([]string{shared}, m.Destinations)
	for _, e := range files {
		paths = append(paths, e.Path)
	}
	for _, st := range slices.Concat(baseJoined.Starts, branchJoined.Starts) {
		paths = append(paths, st.Path)
	}
	for _, l := range later {
		writes, err := writesInto(ctx, r, l, m.Destinations, paths)
		if err != nil {
			return nil, "", err
		}
		if writes {
			return nil, fmt.Sprintf("map %s, which applies after it, writes its shared file or its destinations", l.ID), nil
		}
	}

	if skeleton < 0 {
		return nil, "the target holds no " + shared + " to join", nil
	}
	if e := upstream[skeleton]; e.Type != "blob" || e.Mode == "120000" {
		return nil, fmt.Sprintf("the target holds %s as a %s of mode %s, not a file", shared, e.Type, e.Mode), nil
	}
	if i := slices.IndexFunc(files, func(e gitx.Entry) bool { return e.Type != "blob" }); i >= 0 {
		return nil, fmt.Sprintf("the target holds %s as a %s, not a file", files[i].Path, files[i].Type), nil
	}
	slices.SortFunc(files, func(a, b gitx.Entry) int { return strings.Compare(a.Path, b.Path) })
	oids := []string{upstream[skeleton].OID, baseJoined.OID, branchJoined.OID}
	for _, e := range files {
		oids = append(oids, e.OID)
	}
	blobs, err := r.Blobs(ctx, oids)
	if err != nil {
		return nil, "", err
	}
	records := make([]transform.Record, 0, len(files)+1)
	for _, e := range files {
		records = append(records, transform.Record{Path: e.Path, Content: blobs[e.OID]})
	}
	records = append(records, transform.Record{Path: shared, Content: blobs[upstream[skeleton].OID]})
	content, starts, err := transform.Join(ctx, r, m.Manifest, records)
	var failed *transform.JoinFailure
	if errors.As(err, &failed) {
		return nil, "the target does not join: " + oneLine(failed.Reason), nil
	}
	if err != nil {
		return nil, "", err
	}
	if branchJoined.OID == baseJoined.OID || bytes.Equal(content, blobs[baseJoined.OID]) {
		return nil, "", nil
	}
	targetOID, err := r.HashBlob(ctx, content)
	if err != nil {
		return nil, "", err
	}
	base := wholeFile{Joined: baseJoined, content: blobs[baseJoined.OID]}
	target := wholeFile{Joined: transform.Joined{OID: targetOID, Mode: upstream[skeleton].Mode, Starts: starts}, content: content}
	branch := wholeFile{Joined: branchJoined, content: blobs[branchJoined.OID]}

	lo, hi, decided, err := boundaryRun(ctx, r, base, target, branch)
	if err != nil {
		return nil, "", err
	}
	apart, err := mergedPartsApart(ctx, r, m, merged)
	if err != nil || !decided && apart == "" {
		return nil, "", err
	}
	if !decided {
		lo, hi = 1, transform.LineCount(base.content)
	}
	reason, err := splitsBack(ctx, r, m, target, upstream[skeleton], files)
	if err != nil {
		return nil, "", err
	}
	w := &wholeMerge{lo: lo, hi: hi, apart: apart}
	if reason == "" {
		if w.result, w.conflict, reason, err = mergeShared(ctx, r, m, [3]wholeFile{base, target, branch}, sides, merged); err != nil {
			return nil, "", err
		}
	}
	switch {
	case reason != "" && apart != "":
		return nil, "", &refuse.Refusal{Kind: "parts-apart", Subject: shared,
			Reason: fmt.Sprintf("the merge part by part leaves files that do not join: %s\n  and the whole file cannot be merged in their place: %s", apart, reason),
			Next: fmt.Sprintf("take the change that keeps them from joining off the branch, commit, %s, then make that change by hand: a //go:build line in %s and in each file that the destinations of map %s select, a declaration in the one file that holds it now",
				refuse.Retry(ctx), shared, m.ID)}
	case reason != "":
		return nil, reason, nil
	}
	return w, "", nil
}

func mergedPartsApart(ctx context.Context, r *gitx.Repo, m *manifest.Loaded, merged gitx.MergeResult) (string, error) {
	conflicted, err := manifest.Select(ctx, r, m.Destinations, merged.Conflicted)
	if err != nil || len(conflicted) > 0 || slices.Contains(merged.Conflicted, m.Sources[0]) {
		return "", err
	}
	_, err = transform.Rejoin(ctx, r, merged.Tree, m.Manifest)
	var refusal *refuse.Refusal
	if errors.As(err, &refusal) {
		return oneLine(refusal.Reason), nil
	}
	return "", err
}

func writesInto(ctx context.Context, r *gitx.Repo, later manifest.Loaded, destinations, paths []string) (bool, error) {
	selected, err := manifest.Select(ctx, r, destinations, later.Writes)
	if err != nil || len(selected) > 0 {
		return len(selected) > 0, err
	}
	selected, err = manifest.Select(ctx, r, later.Writes, paths)
	return len(selected) > 0, err
}

func boundaryRun(ctx context.Context, r *gitx.Repo, base, target, branch wholeFile) (lo, hi int, decided bool, err error) {
	baseLines := transform.LineCount(base.content)
	var sides [2]alignedSide
	for i, s := range [2]wholeFile{target, branch} {
		diff, err := r.Run(ctx, nil, "diff", "--no-color", "--no-ext-diff", "--no-textconv", "--text", "--histogram",
			"--inter-hunk-context=0", "-U0", base.OID, s.OID)
		if err != nil {
			return 0, 0, false, err
		}
		sideLines := transform.LineCount(s.content)
		a, err := align(diff, baseLines, sideLines)
		if err != nil {
			return 0, 0, false, fmt.Errorf("git diff %s %s: %w", gitx.Short(base.OID), gitx.Short(s.OID), err)
		}
		sides[i] = alignedSide{alignment: a, starts: s.Starts}
	}
	lo, hi, decided = firstMovedRun(baseLines, base.Starts, sides)
	return lo, hi, decided, nil
}

type alignment struct {
	sideOf, baseOf, at, points []int
}

type alignedSide struct {
	alignment
	starts []transform.EntryStart
}

var hunkHeader = regexp.MustCompile(`(?m)^@@ -([0-9]+)(?:,([0-9]+))? \+([0-9]+)(?:,([0-9]+))? @@`)

func align(diff []byte, baseLines, sideLines int) (alignment, error) {
	a := alignment{sideOf: make([]int, baseLines+1), baseOf: make([]int, sideLines+1), at: make([]int, sideLines+1)}
	b, s := 1, 1
	unchanged := func(to int) {
		for ; b < to; b, s = b+1, s+1 {
			a.sideOf[b], a.baseOf[s] = s, b
		}
	}
	for _, h := range hunkHeader.FindAllSubmatch(diff, -1) {
		baseStart, baseCount := hunkRange(h[1], h[2])
		sideStart, sideCount := hunkRange(h[3], h[4])
		baseFirst, sideFirst := baseStart, sideStart
		if baseCount == 0 {
			baseFirst++
		}
		if sideCount == 0 {
			sideFirst++
		}
		if baseFirst < b || baseFirst-b != sideFirst-s || baseFirst+baseCount-1 > baseLines || sideFirst+sideCount-1 > sideLines {
			return alignment{}, fmt.Errorf("hunk %q does not follow the lines before it", h[0])
		}
		unchanged(baseFirst)
		a.points = append(a.points, baseStart)
		for ; s < sideFirst+sideCount; s++ {
			a.at[s] = baseStart
		}
		b += baseCount
	}
	if baseLines-b != sideLines-s {
		return alignment{}, fmt.Errorf("the hunks leave %d base lines and %d side lines after them", baseLines-b+1, sideLines-s+1)
	}
	unchanged(baseLines + 1)
	return a, nil
}

func hunkRange(start, count []byte) (int, int) {
	first, _ := strconv.Atoi(string(start))
	if len(count) == 0 {
		return first, 1
	}
	n, _ := strconv.Atoi(string(count))
	return first, n
}

func firstMovedRun(baseLines int, base []transform.EntryStart, sides [2]alignedSide) (lo, hi int, decided bool) {
	isBase := make(map[transform.EntryStart]bool, len(base))
	for _, st := range base {
		isBase[st] = true
	}
	var has [2]map[transform.EntryStart]bool
	for i, s := range sides {
		has[i] = make(map[transform.EntryStart]bool, len(s.starts))
		for _, st := range s.starts {
			has[i][st] = true
		}
	}
	keeps := func(i int, st transform.EntryStart) bool {
		line := sides[i].sideOf[st.Line]
		return line > 0 && has[i][transform.EntryStart{Path: st.Path, Line: line}]
	}
	anchors := []int{0}
	for _, st := range base {
		if keeps(0, st) && keeps(1, st) {
			anchors = append(anchors, st.Line)
		}
	}
	slices.Sort(anchors)
	anchors = slices.Compact(anchors)
	run := func(x int) int {
		k, _ := slices.BinarySearch(anchors, x+1)
		return k - 1
	}
	moved := make([]bool, len(anchors))
	var changed [2][]bool
	for i, s := range sides {
		changed[i] = make([]bool, len(anchors))
		for _, x := range s.points {
			changed[i][run(x)] = true
		}
		for _, st := range s.starts {
			switch {
			case s.baseOf[st.Line] == 0:
				moved[run(s.at[st.Line])] = true
			case !isBase[transform.EntryStart{Path: st.Path, Line: s.baseOf[st.Line]}]:
				moved[run(s.baseOf[st.Line])] = true
			}
		}
		for _, st := range base {
			if !keeps(i, st) {
				moved[run(st.Line)] = true
			}
		}
	}
	for k := range anchors {
		if !moved[k] || !changed[0][k] || !changed[1][k] {
			continue
		}
		lo, hi = max(anchors[k], 1), baseLines
		if k+1 < len(anchors) {
			hi = anchors[k+1] - 1
		}
		return lo, hi, true
	}
	return 0, 0, false
}

func splitsBack(ctx context.Context, r *gitx.Repo, m *manifest.Loaded, target wholeFile, skeleton gitx.Entry, files []gitx.Entry) (string, error) {
	shared := m.Sources[0]
	records, err := transform.SplitRecords(ctx, r, m.Manifest, target.OID)
	var refusal *refuse.Refusal
	if errors.As(err, &refusal) {
		return fmt.Sprintf("the target's joined %s does not split: [%s] %s", shared, refusal.Kind, oneLine(refusal.Reason)), nil
	}
	if err != nil {
		return "", err
	}
	edits, err := transform.SplitEdits(ctx, r, records, target.Mode)
	if err != nil {
		return "", err
	}
	written := make(map[string]gitx.Edit, len(edits))
	for _, e := range edits {
		written[e.Path] = e
	}
	held := map[string]gitx.Entry{shared: skeleton}
	paths := []string{shared}
	for _, e := range files {
		held[e.Path] = e
		paths = append(paths, e.Path)
	}
	for p := range written {
		if _, ok := held[p]; !ok {
			paths = append(paths, p)
		}
	}
	slices.Sort(paths)
	var differ []string
	for _, p := range paths {
		got, writes := written[p]
		want, holds := held[p]
		switch {
		case !holds:
			differ = append(differ, p+": the split writes it, and the target does not hold it")
		case !writes:
			differ = append(differ, p+": the target holds it, and the split does not write it")
		case got.Mode != want.Mode:
			differ = append(differ, fmt.Sprintf("%s: the target holds it with mode %s, and the split writes mode %s", p, want.Mode, got.Mode))
		case got.OID != want.OID:
			differ = append(differ, p+": the target holds other bytes there than the split writes")
		}
	}
	if len(differ) > 0 {
		return "splitting the target's joined " + shared + " does not give the target back: " + strings.Join(differ, "; "), nil
	}
	return "", nil
}

type wholePatch struct {
	transform.PatchCarry
	replaced map[string]bool
}

func restoreWholePatch(ctx context.Context, r *gitx.Repo, m *manifest.Loaded, sides splitSides, merged gitx.MergeResult) (gitx.MergeResult, *wholePatch, string, error) {
	if sides.patches == nil {
		return merged, nil, "", nil
	}
	var paths []string
	for _, c := range sides.patches.Conflicts {
		if c.MapID == m.ID {
			paths = append(paths, c.Path)
		}
	}
	if len(paths) == 0 {
		return merged, nil, "", nil
	}
	replaced, err := manifest.Select(ctx, r, m.Destinations, paths)
	if err != nil {
		return merged, nil, "", err
	}
	shared := m.Sources[0]
	if slices.Contains(paths, shared) {
		replaced[shared] = true
	}
	if len(replaced) == 0 {
		return merged, nil, "", nil
	}
	var trees [2]string
	for i, tree := range [2]string{sides.patchBase, sides.patchedBase} {
		trees[i], err = transform.Rejoin(ctx, r, tree, m.Manifest)
		var refusal *refuse.Refusal
		if errors.As(err, &refusal) {
			return merged, nil, "the patch conflict's ancestor or postimage does not join: " + oneLine(refusal.Reason), nil
		}
		if err != nil {
			return merged, nil, "", err
		}
	}
	replay := &wholePatch{
		PatchCarry: transform.PatchCarry{Conflicts: []transform.PatchConflict{{MapID: m.ID, Path: shared}}},
		replaced:   replaced,
	}
	restored, err := replay.RestoreConflicts(ctx, r, trees[0], trees[1], merged)
	if err != nil {
		return restored, nil, "", err
	}
	if len(replay.Unresolved) > 0 {
		replay.Unresolved = nil
		for _, c := range sides.patches.Conflicts {
			if c.MapID == m.ID && replaced[c.Path] {
				c.Path = shared
				replay.Unresolved = append(replay.Unresolved, c)
			}
		}
	}
	return restored, replay, "", nil
}

func mergeShared(ctx context.Context, r *gitx.Repo, m *manifest.Loaded, sides [3]wholeFile, splitState splitSides, merged gitx.MergeResult) (gitx.MergeResult, bool, string, error) {
	shared := m.Sources[0]
	empty, err := r.EmptyTree(ctx)
	if err != nil {
		return merged, false, "", err
	}
	var trees [3]string
	for i, f := range sides {
		if trees[i], err = r.EditTree(ctx, empty, []gitx.Edit{{Path: shared, Mode: f.Mode, OID: f.OID}}); err != nil {
			return merged, false, "", err
		}
	}
	one, err := r.MergeTree(ctx, trees[0], trees[1], trees[2])
	if err != nil {
		return merged, false, "", err
	}
	one, patch, reason, err := restoreWholePatch(ctx, r, m, splitState, one)
	if err != nil || reason != "" {
		return merged, false, reason, err
	}
	oneFile, err := r.LsTree(ctx, one.Tree)
	if err != nil {
		return merged, false, "", err
	}
	i := slices.IndexFunc(oneFile, func(e gitx.Entry) bool { return e.Path == shared })
	if i < 0 {
		return merged, false, "", fmt.Errorf("the merge of the three whole files of %s holds no %s", shared, shared)
	}
	result := oneFile[i]

	held, err := r.LsTree(ctx, merged.Tree)
	if err != nil {
		return merged, false, "", err
	}
	paths := make([]string, 0, len(held)+len(merged.Stages))
	for _, e := range held {
		paths = append(paths, e.Path)
	}
	for _, s := range merged.Stages {
		paths = append(paths, s.Path)
	}
	destinations, err := manifest.Select(ctx, r, m.Destinations, paths)
	if err != nil {
		return merged, false, "", err
	}
	inMap := func(p string) bool { return p == shared || destinations[p] }
	var edits []gitx.Edit
	for _, e := range held {
		if e.Path != shared && inMap(e.Path) {
			edits = append(edits, gitx.Edit{Path: e.Path, Delete: true})
		}
	}
	if one.Clean {
		records, err := transform.SplitRecords(ctx, r, m.Manifest, result.OID)
		var refusal *refuse.Refusal
		if errors.As(err, &refusal) {
			return merged, false, fmt.Sprintf("the clean merge of the whole %s does not split: [%s] %s", shared, refusal.Kind, oneLine(refusal.Reason)), nil
		}
		if err != nil {
			return merged, false, "", err
		}
		splitEdits, err := transform.SplitEdits(ctx, r, records, result.Mode)
		if err != nil {
			return merged, false, "", err
		}
		edits = append(edits, splitEdits...)
	} else {
		edits = append(edits, gitx.Edit{Path: shared, Mode: result.Mode, OID: result.OID})
	}
	tree, err := r.EditTree(ctx, merged.Tree, edits)
	if err != nil {
		return merged, false, "", err
	}
	out := gitx.MergeResult{Tree: tree}
	for _, s := range merged.Stages {
		if !inMap(s.Path) {
			out.Stages = append(out.Stages, s)
		}
	}
	out.Stages = append(out.Stages, one.Stages...)
	slices.SortStableFunc(out.Stages, func(a, b gitx.Stage) int { return strings.Compare(a.Path, b.Path) })
	for _, s := range out.Stages {
		if !slices.Contains(out.Conflicted, s.Path) {
			out.Conflicted = append(out.Conflicted, s.Path)
		}
	}
	out.Clean = len(out.Stages) == 0
	if patch != nil {
		replaced := func(c transform.PatchConflict) bool { return c.MapID == m.ID && patch.replaced[c.Path] }
		splitState.patches.Repaired = slices.DeleteFunc(splitState.patches.Repaired, replaced)
		splitState.patches.Unresolved = slices.DeleteFunc(splitState.patches.Unresolved, replaced)
		splitState.patches.Repaired = append(splitState.patches.Repaired, patch.Repaired...)
		splitState.patches.Unresolved = append(splitState.patches.Unresolved, patch.Unresolved...)
	}
	return out, !one.Clean, "", nil
}

func oneLine(s string) string {
	var b strings.Builder
	for line := range strings.Lines(s) {
		t := strings.TrimSpace(line)
		switch {
		case t == "":
			continue
		case b.Len() == 0:
		case strings.HasSuffix(b.String(), ":"):
			b.WriteByte(' ')
		default:
			b.WriteString("; ")
		}
		b.WriteString(t)
	}
	return b.String()
}
