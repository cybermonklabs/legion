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

	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/refuse"
	"github.com/sjawhar/legion/tools/moves/internal/transform"
	"github.com/sjawhar/legion/tools/moves/internal/vcs"
)

// mergeWhole merges whole the shared file of each file_split map, in the order of the moves,
// whose three versions do not share their entry boundaries where both sides change lines: there
// the merge of the map's entries one by one moves lines between entry files, or between an entry
// and the skeleton, and adds conflicts that the merge before the move does not have. It prints a
// NOT MERGED WHOLE line for each map that keeps the merge entry by entry for a reason, and a
// MERGED WHOLE line for each map merged whole, naming the first run of base lines that decided it.
// It returns the merge and the recovery of each map whose whole files conflicted, in move
// order: the merge holds that map's shared file whole, and none of its entry files.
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
				unsplit = append(unsplit, vcs.SplitRecovery{ID: m.ID, KindOnly: len(m.Patches) > 0, FormatPending: len(m.Patches) > 0 && m.BazelFormat})
			}
			at := fmt.Sprintf("base lines %d-%d", w.lo, w.hi)
			if w.hi < w.lo {
				// The run holds only lines added before the base's first line.
				at = fmt.Sprintf("before base line %d", w.lo)
			}
			_, _ = fmt.Fprintf(stdout, "legion-carry: MERGED WHOLE [%s]: map %s: %s: %s\n", outcome, m.ID, m.Sources[0], at)
		}
	}
	return merged, unsplit, nil
}

// wholeMerge is a map merged whole: the merge result with its paths replaced, the first run of
// base lines that decided it, lo to hi, and whether the merge of its whole files conflicted.
type wholeMerge struct {
	result   gitx.MergeResult
	lo, hi   int
	conflict bool
}

// wholeFile is one side's whole shared file of a map: its blob, its mode and where each entry
// starts in it, and its content.
type wholeFile struct {
	transform.Joined
	content []byte
}

// mergeMapWhole merges m's shared file whole where mergeWhole says, and returns the merge; or nil
// and the reason m keeps the merge entry by entry; or nil and "" where its entry boundaries agree.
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
		// A side that holds T(B)'s whole file changes no lines: no run has both sides change lines.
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
	if err != nil || !decided {
		return nil, "", err
	}
	if reason, err := splitsBack(ctx, r, m, target, upstream[skeleton], files); err != nil || reason != "" {
		return nil, reason, err
	}
	result, conflict, reason, err := mergeShared(ctx, r, m, [3]wholeFile{base, target, branch}, sides, merged)
	if err != nil || reason != "" {
		return nil, reason, err
	}
	return &wholeMerge{result: result, lo: lo, hi: hi, conflict: conflict}, "", nil
}

// writesInto reports whether later's writes hold a path under a literal destination, a path a
// glob destination selects, or any of the precomputed candidate paths. Each later map keeps its
// own manifest.Select call, and takes one more where destinations hold a glob.
func writesInto(ctx context.Context, r *gitx.Repo, later manifest.Loaded, destinations, paths []string) (bool, error) {
	var globs []string
	for _, d := range destinations {
		if manifest.IsGlob(d) {
			globs = append(globs, d)
			continue
		}
		if slices.ContainsFunc(later.Writes, func(w string) bool { return manifest.Under(w, d) }) {
			return true, nil
		}
	}
	selected, err := manifest.Select(ctx, r, globs, later.Writes)
	if err != nil || len(selected) > 0 {
		return len(selected) > 0, err
	}
	selected, err = manifest.Select(ctx, r, later.Writes, paths)
	return len(selected) > 0, err
}

// boundaryRun is the first run of base lines, lo to hi (1-based, inclusive), between two adjacent
// anchors, where target or branch has an entry start that is not one of base's or lacks one of
// base's, and target and branch both change lines. decided is false where there is none. Each side
// is aligned to base from the hunk headers of git's histogram diff of the two blobs.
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

// alignment maps a side's lines to the base's, as git's diff of the two aligns them. sideOf[b] is
// base line b's line in the side, 0 where the side changed it; baseOf[s] is side line s's line in
// the base, 0 where the side wrote it, and at[s] is then the base point of the hunk that wrote it;
// points are the base points of all the side's hunks. A hunk's base point is the first base line
// it removes, or, for a hunk that only adds lines, the base line they follow (0 at the top).
type alignment struct {
	sideOf, baseOf, at, points []int
}

// alignedSide is a side aligned to the base, with where its entries start.
type alignedSide struct {
	alignment
	starts []transform.EntryStart
}

var hunkHeader = regexp.MustCompile(`(?m)^@@ -([0-9]+)(?:,([0-9]+))? \+([0-9]+)(?:,([0-9]+))? @@`)

// align reads the hunk headers of git diff -U0 of a base of baseLines lines and a side of
// sideLines lines.
func align(diff []byte, baseLines, sideLines int) (alignment, error) {
	a := alignment{sideOf: make([]int, baseLines+1), baseOf: make([]int, sideLines+1), at: make([]int, sideLines+1)}
	b, s := 1, 1 // the first base line and side line not aligned yet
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

// hunkRange is a hunk header's start and count; a count git leaves out is 1.
func hunkRange(start, count []byte) (int, int) {
	first, _ := strconv.Atoi(string(start))
	if len(count) == 0 {
		return first, 1
	}
	n, _ := strconv.Atoi(string(count))
	return first, n
}

// firstMovedRun is boundaryRun's decision on the target and the branch aligned to a base of
// baseLines lines whose entries start at base. Two starts at one line with different paths are two
// starts.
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
	// run is the index of the run of base point x: the last anchor at or before it.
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

// splitsBack says why splitting target, U's whole file, does not give back U's paths under m,
// skeleton and files, with their bytes and modes, or "" where it does. A map whose target does not
// split back keeps the merge entry by entry: splitting its merged whole file would undo a layout
// change main made, such as a renamed entry file or an entry made executable, with no conflict to
// show it.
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

// wholePatch holds a whole-file patch replay and the entry paths whose earlier classifications
// it replaces, only after mergeShared accepts that whole-file result.
type wholePatch struct {
	transform.PatchCarry
	replaced map[string]bool
}

// restoreWholePatch reuses the native patch replay on joined ancestors and postimages, so a
// whole-file merge cannot discard a patch choice or leave its conflict at an old entry.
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
				// The real conflict is now the whole file; retain the original entry's native
				// patch stages, rather than replacing them with a joined head probe.
				// Their original paths still select the companion's native merge attributes.
				c.Path = shared
				replay.Unresolved = append(replay.Unresolved, c)
			}
		}
	}
	return restored, replay, "", nil
}

// mergeShared merges the whole files of m, sides T(B), U and T(H), as three one-file trees in one
// git merge-tree run, T(B) the base and U first, so its stages number as the carry's own merge
// numbers them. It replays native patch choices before replacing m's paths, and returns whether
// the whole file conflicted, or why it keeps the entry merge: patch inputs that do not join or a
// clean result the splitter refuses.
func mergeShared(ctx context.Context, r *gitx.Repo, m *manifest.Loaded, sides [3]wholeFile, splitState splitSides, merged gitx.MergeResult) (gitx.MergeResult, bool, string, error) {
	shared := m.Sources[0]
	empty, err := r.Line(ctx, "mktree")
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
		// Replace the entry classifications only after accepting the whole-file result.
		replaced := func(c transform.PatchConflict) bool { return c.MapID == m.ID && patch.replaced[c.Path] }
		splitState.patches.Repaired = slices.DeleteFunc(splitState.patches.Repaired, replaced)
		splitState.patches.Unresolved = slices.DeleteFunc(splitState.patches.Unresolved, replaced)
		splitState.patches.Repaired = append(splitState.patches.Repaired, patch.Repaired...)
		splitState.patches.Unresolved = append(splitState.patches.Unresolved, patch.Unresolved...)
	}
	return out, !one.Clean, "", nil
}

// oneLine is s on one line, for a printed line: its lines trimmed, each joined to the one before
// by "; ", or by a space after a line that ends with a colon.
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
