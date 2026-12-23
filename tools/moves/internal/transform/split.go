package transform

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/refuse"
)

func init() { Register(manifest.FileSplit, splitTree) }

// The settle rules a file_split map may declare.
const (
	SettleRemoved  = "removed"
	SettleReason   = "reason"
	SettleAppended = "appended"
)

// SettleRules are the rules a file_split map may declare, in the order the carry tries them.
var SettleRules = []string{SettleRemoved, SettleReason, SettleAppended}

// Record is one <path> <content> pair of the split protocol: an entry, or, last, the skeleton at
// the shared path.
type Record struct {
	Path    string
	Content []byte
}

// splitRuns holds each splitter run's standard output by its registry tree, command and input
// blob: a splitter is deterministic, so the carry runs it once on a shared file B and H hold alike.
var splitRuns sync.Map

// joinRuns holds each joiner run's standard output by its registry tree, command and input, as
// splitRuns holds the splitter's: the carry joins a split B and H hold alike once.
var joinRuns sync.Map

// SplitEntries holds paths emitted as entries by each map that declares settle rules.
type SplitEntries map[string]map[string]bool

type splitEntriesKey struct{}

// WithSplitEntries records split entries during transformation for use after the merge.
func WithSplitEntries(ctx context.Context, entries SplitEntries) context.Context {
	return context.WithValue(ctx, splitEntriesKey{}, entries)
}

func (entries SplitEntries) tracksWriteOf(ctx context.Context, r *gitx.Repo, m manifest.Manifest) (bool, error) {
	var candidates []string
	for owner, paths := range entries {
		if owner != m.ID {
			for p := range paths {
				candidates = append(candidates, p)
			}
		}
	}
	selected, err := manifest.Select(ctx, r, m.Writes, candidates)
	return len(selected) > 0, err
}

func (entries SplitEntries) invalidateChangedPaths(ctx context.Context, r *gitx.Repo, before, after string, m manifest.Manifest) error {
	if before == after {
		return nil
	}
	tracks, err := entries.tracksWriteOf(ctx, r, m)
	if err != nil || !tracks {
		return err
	}
	changed, err := r.DiffPaths(ctx, before, after)
	if err != nil {
		return err
	}
	for owner, paths := range entries {
		if owner != m.ID {
			for _, p := range changed {
				delete(paths, p)
			}
		}
	}
	return nil
}

// EntryStart is where a run of an entry starts in its shared file: the entry's path, and the
// 1-based line of the shared file at which the run starts.
type EntryStart struct {
	Path string
	Line int
}

// Joined is a whole shared file that a map with a joiner split: the blob and the mode the splitter
// read, and the start of each run of each entry in it, in the split's order of the entries, as the
// join check read them from the joiner; none where the file holds no entry.
type Joined struct {
	OID, Mode string
	Starts    []EntryStart
}

// SplitJoins holds, by map ID, the whole shared file each map with a joiner split.
type SplitJoins map[string]Joined

type splitJoinsKey struct{}

// WithSplitJoins records, during transformation, the whole shared file each map with a joiner
// splits, for the carry's whole-file merge after the merge.
func WithSplitJoins(ctx context.Context, joins SplitJoins) context.Context {
	return context.WithValue(ctx, splitJoinsKey{}, joins)
}

// splitTree runs the map's splitter on the tree's copy of the shared file, Sources[0], from the
// map's registry directory as the revision the map was read from holds it, and puts each entry it
// writes at its own path and the skeleton it writes last at the shared file's. The splitter reads
// the file on standard input and writes, each path and each content followed by a NUL byte, one
// <path> <content> pair per entry and last the skeleton, at the shared path. It runs with
// GOTOOLCHAIN=local, GOPROXY=off, GOSUMDB=off and GOWORK=off, so a Go splitter builds from what
// the machine already has and downloads nothing, and with -trimpath added to GOFLAGS, so a Go
// splitter's build is cached across the scratch directories it runs from. Where the map names a
// joiner, the joiner must join the split back into the file's own bytes (checkJoin), unless the
// split writes the skeleton alone beside files the map's destinations select: the tree is split
// already, and its skeleton joins only with those files. A tree with no shared file is left as it
// is. A shared file that is not a regular file, a splitter that fails, output that is not the
// protocol's, a split its joiner does not join back, an entry outside the map's destinations or
// writes, and an entry where the tree holds other bytes, a directory, or a file where the entry
// needs a directory are refused, each listing every offending line or path in one refusal.
func splitTree(ctx context.Context, r *gitx.Repo, tree string, m manifest.Manifest) (string, error) {
	if err := checkSplitMap(ctx, r, m); err != nil {
		return "", err
	}
	treeOID, err := r.Tree(ctx, tree)
	if err != nil {
		return "", err
	}
	entries, err := r.LsTree(ctx, treeOID)
	if err != nil {
		return "", err
	}
	shared := m.Sources[0]
	i := slices.IndexFunc(entries, func(e gitx.Entry) bool { return e.Path == shared })
	if i < 0 {
		return treeOID, nil
	}
	source := entries[i]
	if source.Type != "blob" || source.Mode == "120000" {
		return "", &refuse.Refusal{Kind: "malformed-split", Subject: shared,
			Reason: fmt.Sprintf("map %s splits %s, and this tree holds it as a %s of mode %s, not a file", m.ID, shared, source.Type, source.Mode),
			Next:   fmt.Sprintf("make %s a regular file in your branch, commit, and %s", shared, refuse.Retry(ctx))}
	}
	records, err := SplitRecords(ctx, r, m, source.OID)
	if err != nil {
		return "", err
	}
	var under []gitx.Entry
	if m.Joiner != nil || len(records) > 1 {
		if _, under, err = MapEntries(ctx, r, entries, m); err != nil {
			return "", err
		}
	}
	joined := m.Joiner != nil && (len(records) > 1 || len(under) == 0)
	var starts []EntryStart
	if joined {
		if starts, err = checkJoin(ctx, r, m, source.OID, records); err != nil {
			return "", err
		}
	}
	if joins, _ := ctx.Value(splitJoinsKey{}).(SplitJoins); joins != nil && joined {
		joins[m.ID] = Joined{OID: source.OID, Mode: source.Mode, Starts: starts}
	}

	files := make(map[string]gitx.Entry, len(entries))
	dirs := map[string]bool{}
	for _, e := range entries {
		files[e.Path] = e
		for dir := path.Dir(e.Path); dir != "." && !dirs[dir]; dir = path.Dir(dir) {
			dirs[dir] = true
		}
	}
	placed, err := SplitEdits(ctx, r, records, source.Mode)
	if err != nil {
		return "", err
	}
	edits := placed[:0]
	var clashes []string
	subject := ""
	clash := func(p, why string) {
		if subject == "" {
			subject = p
		}
		clashes = append(clashes, p+": "+why)
	}
	for n, edit := range placed {
		if n < len(placed)-1 {
			if e, ok := files[edit.Path]; ok {
				if e.OID != edit.OID || e.Mode != edit.Mode {
					clash(edit.Path, "the tree holds other bytes there")
				}
				continue
			}
			if dirs[edit.Path] {
				clash(edit.Path, "the tree holds a directory there")
				continue
			}
			if dir := splitFileAbove(files, edit.Path); dir != "" {
				clash(edit.Path, "the tree holds a file at "+dir)
				continue
			}
		} else if edit.OID == source.OID {
			continue
		}
		edits = append(edits, edit)
	}
	if entryRecords := records[:len(records)-1]; len(entryRecords) > 0 {
		written := make(map[string]bool, len(entryRecords))
		for _, rec := range entryRecords {
			written[rec.Path] = true
		}
		for _, e := range under {
			if !written[e.Path] {
				clash(e.Path, "the tree holds a file there that is no entry of the split, and the map's destinations hold its entries alone")
			}
		}
		if tracked, _ := ctx.Value(splitEntriesKey{}).(SplitEntries); tracked != nil && len(m.Settle) > 0 {
			tracked[m.ID] = written
		}
	}
	if len(clashes) > 0 {
		return "", &refuse.Refusal{
			Kind:    "occupied-destination",
			Subject: subject,
			Reason: fmt.Sprintf("map %s splits %s into per-entry files, and the tree already holds other content where %d of them go:\n  %s",
				m.ID, shared, len(clashes), strings.Join(clashes, "\n  ")),
			Next: fmt.Sprintf("move or remove each path above in your branch, commit, and %s: map %s puts an entry of %s there", refuse.Retry(ctx), m.ID, shared),
		}
	}
	return r.EditTree(ctx, treeOID, edits)
}

// checkSplitMap refuses a file_split map the transform cannot run: one that names other than one
// shared file, a shared file with a glob character, no splitter, an empty joiner, a settle rule
// that is none of SettleRules or is named twice, or a glob destination that is not one pattern of
// the shared file's own directory, which selects that directory's files beside the shared file. A
// map with no registry tree was never read by manifest.Read, a defect of the caller's: an error.
func checkSplitMap(ctx context.Context, r *gitx.Repo, m manifest.Manifest) error {
	var problems []string
	if len(m.Sources) != 1 {
		problems = append(problems, fmt.Sprintf("sources names %d paths, and a file_split splits one shared file", len(m.Sources)))
	}
	for _, source := range m.Sources {
		if manifest.IsGlob(source) {
			problems = append(problems, fmt.Sprintf("source %s holds a glob character (*, ? or [), and a file_split names its shared file", source))
		}
	}
	if len(m.Sources) == 1 {
		globs, err := globDestinationProblems(ctx, r, m.Sources[0], m.Destinations)
		if err != nil {
			return err
		}
		problems = append(problems, globs...)
	}
	if len(m.Splitter) == 0 || m.Splitter[0] == "" {
		problems = append(problems, "splitter is empty: a file_split names the command that splits the shared file")
	}
	if m.Joiner != nil && (len(m.Joiner) == 0 || m.Joiner[0] == "") {
		problems = append(problems, "joiner is empty: a file_split that names a joiner names the command that joins its split back into the shared file")
	}
	for i, rule := range m.Settle {
		if !slices.Contains(SettleRules, rule) {
			problems = append(problems, fmt.Sprintf("settle rule %q is none of %s", rule, strings.Join(SettleRules, ", ")))
		} else if slices.Contains(m.Settle[:i], rule) {
			problems = append(problems, fmt.Sprintf("settle rule %q is named twice", rule))
		}
	}
	if len(problems) > 0 {
		file := manifest.RegistryDir + "/" + m.ID + "/manifest.json"
		return &refuse.Refusal{Kind: "bad-move-map", Subject: file, Reason: strings.Join(problems, "; "), Next: "fix " + file + " and run the command again"}
	}
	if m.Registry == "" {
		return fmt.Errorf("map %s has no registry tree to run its splitter from: read it with manifest.Read, which sets Manifest.Registry", m.ID)
	}
	return nil
}

// globDestinationProblems names each destination of a split of shared that holds a glob character
// and is not a pattern of shared's own directory: one with no ** and no glob character outside its
// last segment, which path.Match takes and which does not select shared as git's glob pathspec
// reads it. Git's reading decides, since git's pathspec is what selects a destination's files:
// it reads [!...] as a negated class and [[:lower:]] as a POSIX class, and path.Match reads neither.
func globDestinationProblems(ctx context.Context, r *gitx.Repo, shared string, destinations []string) ([]string, error) {
	var problems []string
	for _, d := range destinations {
		dir, pattern := path.Split(d)
		dir = path.Clean(dir)
		switch {
		case !manifest.IsGlob(d):
		case strings.Contains(d, "**"):
			problems = append(problems, fmt.Sprintf("destination %s holds **, and a glob destination selects files of the shared file's directory alone", d))
		case manifest.IsGlob(dir):
			problems = append(problems, fmt.Sprintf("destination %s holds a glob outside its last segment, and a glob destination selects files of the shared file's directory alone", d))
		case dir != path.Dir(shared):
			problems = append(problems, fmt.Sprintf("destination %s is a glob outside %s, the shared file's directory: a glob destination selects files beside the shared file", d, path.Dir(shared)))
		default:
			if _, err := path.Match(pattern, path.Base(shared)); err != nil {
				problems = append(problems, fmt.Sprintf("destination %s is no valid glob: %v", d, err))
				continue
			}
			selected, err := manifest.Select(ctx, r, []string{d}, []string{shared})
			if err != nil {
				return nil, err
			}
			if selected[shared] {
				problems = append(problems, fmt.Sprintf("destination %s selects the shared file %s itself, which holds the skeleton", d, shared))
			}
		}
	}
	return problems, nil
}

// SplitRecords runs m's splitter on the blob oid and returns the records it wrote, checked
// against the protocol and the map: each entry, then the skeleton at the shared path. A splitter
// that fails, or writes output the carry cannot place, is refused as splitTree refuses it.
func SplitRecords(ctx context.Context, r *gitx.Repo, m manifest.Manifest, oid string) ([]Record, error) {
	shared := m.Sources[0]
	out, err := runSplitter(ctx, r, m, oid)
	if err != nil {
		var failed *commandFailure
		if !errors.As(err, &failed) {
			return nil, err
		}
		return nil, &refuse.Refusal{Kind: "splitter-failed", Subject: shared,
			Reason: fmt.Sprintf("the splitter of map %s (%s) failed on %s as blob %s holds it: %v; it wrote:\n  %s",
				m.ID, strings.Join(m.Splitter, " "), shared, gitx.Short(oid), failed.err, strings.Join(failed.lines, "\n  ")),
			Next: splitNext(ctx, m, oid, "splitter")}
	}
	records, problems, outside, err := parseSplit(ctx, r, out, m)
	if err != nil {
		return nil, err
	}
	if len(problems) > 0 || len(outside) > 0 {
		kind, all := "split-outside-writes", outside
		if len(problems) > 0 {
			kind, all = "malformed-split", append(problems, outside...)
		}
		return nil, &refuse.Refusal{Kind: kind, Subject: shared,
			Reason: fmt.Sprintf("the splitter of map %s (%s) wrote, for %s as blob %s holds it, output the carry cannot place:\n  %s",
				m.ID, strings.Join(m.Splitter, " "), shared, gitx.Short(oid), strings.Join(all, "\n  ")),
			Next: splitNext(ctx, m, oid, "splitter")}
	}
	return records, nil
}

// SplitEdits writes the blobs of records, the split of a shared file of mode mode, and returns the
// edit that puts each where the split transform puts it: an entry at mode 100644, and the
// skeleton, last, at the shared file's mode.
func SplitEdits(ctx context.Context, r *gitx.Repo, records []Record, mode string) ([]gitx.Edit, error) {
	contents := make([][]byte, len(records))
	for i, rec := range records {
		contents[i] = rec.Content
	}
	oids, err := r.HashBlobs(ctx, contents)
	if err != nil {
		return nil, err
	}
	edits := make([]gitx.Edit, len(records))
	for i, rec := range records {
		edits[i] = gitx.Edit{Path: rec.Path, Mode: "100644", OID: oids[i]}
	}
	edits[len(edits)-1].Mode = mode
	return edits, nil
}

// splitNext is what the author does where m's program role (its splitter or its joiner) fails on
// the copy of the shared file the blob oid holds: fix the branch's copy, carry the merge base's
// copy to the target's last commit before the move first, or, where the copy is right, leave it
// to the move's author.
func splitNext(ctx context.Context, m manifest.Manifest, oid, role string) string {
	shared := m.Sources[0]
	dir := manifest.RegistryDir + "/" + m.ID
	retry := refuse.Retry(ctx)
	return fmt.Sprintf("where blob %s is your branch's copy (`git rev-parse HEAD:%s` prints it), fix each line above in it, commit, and %s; "+
		"where it is the merge base's, first merge the target's last commit before the move with an ordinary merge "+
		"(`git merge \"$(git log -1 --format=%%H --diff-filter=A origin/main -- %s)^\"`), then %s; "+
		"where the copy is right, the %s of map %s (%s) is at fault, and its move's author fixes it with a new move",
		gitx.Short(oid), shared, retry, dir, strings.TrimSuffix(retry, " again"), role, m.ID, dir)
}

// checkJoin runs m's joiner on the records m's splitter wrote for the blob oid, and refuses the
// split as malformed-split unless the joiner gives back the blob's bytes and names the split's
// entries in their order. It returns where each run of each entry starts in the blob.
func checkJoin(ctx context.Context, r *gitx.Repo, m manifest.Manifest, oid string, records []Record) ([]EntryStart, error) {
	whole, starts, err := Join(ctx, r, m, records)
	var failed *JoinFailure
	if err != nil && !errors.As(err, &failed) {
		return nil, err
	}
	if failed == nil {
		input, err := r.Blob(ctx, oid)
		if err != nil {
			return nil, err
		}
		if bytes.Equal(whole, input) {
			return starts, nil
		}
		failed = &JoinFailure{Reason: fmt.Sprintf("it gave back %d bytes for the file's %d, which differ from line %d on", len(whole), len(input), firstDifference(whole, input))}
	}
	shared := m.Sources[0]
	return nil, &refuse.Refusal{Kind: "malformed-split", Subject: shared,
		Reason: fmt.Sprintf("the joiner of map %s (%s) does not join the split of %s, as blob %s holds it, back into that file: %s",
			m.ID, strings.Join(m.Joiner, " "), shared, gitx.Short(oid), failed.Reason),
		Next: splitNext(ctx, m, oid, "joiner")}
}

// firstDifference is the 1-based line at which a and b first differ.
func firstDifference(a, b []byte) int {
	n := 0
	for n < len(a) && n < len(b) && a[n] == b[n] {
		n++
	}
	return bytes.Count(a[:n], []byte{'\n'}) + 1
}

// JoinFailure is a join that m's joiner ran and failed: it exited non-zero, wrote output that is
// not the protocol's, or named other entries than it was given, as Reason says.
type JoinFailure struct{ Reason string }

func (f *JoinFailure) Error() string { return f.Reason }

// Join runs m's joiner on records, in the splitter's form: each entry in the order given, then,
// last, the skeleton at the shared path. The joiner writes, each part followed by a NUL byte, the
// shared file, then, for each entry in the order of records, one <path> <start line> pair for each
// run of the entry, in ascending line order, the start line a line of the shared file, 1-based and
// decimal. Join returns the shared file and the runs' starts. A joiner that exits non-zero, writes
// output that is not this form, or names other entries than records', in their order, has failed
// the join: a *JoinFailure. One that cannot start is an error naming its command.
func Join(ctx context.Context, r *gitx.Repo, m manifest.Manifest, records []Record) ([]byte, []EntryStart, error) {
	if len(records) == 0 {
		return nil, nil, fmt.Errorf("join map %s's split: the records end with the skeleton, and there are none", m.ID)
	}
	var input bytes.Buffer
	for _, rec := range records {
		input.WriteString(rec.Path)
		input.WriteByte(0)
		input.Write(rec.Content)
		input.WriteByte(0)
	}
	out, err := runJoiner(ctx, r, m, input.Bytes())
	if err != nil {
		var failed *commandFailure
		if !errors.As(err, &failed) {
			return nil, nil, err
		}
		return nil, nil, &JoinFailure{Reason: fmt.Sprintf("it failed: %v; it wrote:\n  %s", failed.err, strings.Join(failed.lines, "\n  "))}
	}
	whole, starts, problems := parseJoin(out, records[:len(records)-1])
	if len(problems) > 0 {
		return nil, nil, &JoinFailure{Reason: "it wrote output that is not the joiner protocol's:\n  " + strings.Join(problems, "\n  ")}
	}
	return whole, starts, nil
}

// parseJoin reads a joiner's output, for the split's entries, as the shared file and the start of
// each run of each entry: problems are parts that break the protocol, a start named by its number,
// from 1, and its path.
func parseJoin(out []byte, entries []Record) (whole []byte, starts []EntryStart, problems []string) {
	if len(out) == 0 {
		return nil, nil, []string{"the joiner wrote nothing: its output starts with the shared file"}
	}
	if out[len(out)-1] != 0 {
		problems = append(problems, "the output does not end with a NUL byte after its last part")
		out = append(slices.Clip(out), 0)
	}
	fields := bytes.Split(out[:len(out)-1], []byte{0})
	whole, pairs := fields[0], fields[1:]
	if len(pairs)%2 != 0 {
		problems = append(problems, fmt.Sprintf("start %d (%s): a path with no start line after it", len(pairs)/2+1, pairs[len(pairs)-1]))
		pairs = pairs[:len(pairs)-1]
	}
	lines := LineCount(whole)
	named := make([]string, 0, len(pairs)/2)
	last := map[string]int{}
	for i := 0; i < len(pairs); i += 2 {
		p, line := string(pairs[i]), string(pairs[i+1])
		if len(named) == 0 || named[len(named)-1] != p {
			named = append(named, p)
		}
		name := fmt.Sprintf("start %d (%s)", i/2+1, p)
		number, err := strconv.Atoi(line)
		switch {
		case err != nil || strconv.Itoa(number) != line:
			problems = append(problems, fmt.Sprintf("%s: %q is no decimal line number", name, line))
		case number < 1 || number > lines:
			problems = append(problems, fmt.Sprintf("%s: line %d is outside the shared file's %d lines", name, number, lines))
		case number <= last[p]:
			problems = append(problems, fmt.Sprintf("%s: line %d does not follow line %d, the start of %s before it", name, number, last[p], p))
		default:
			last[p] = number
			starts = append(starts, EntryStart{Path: p, Line: number})
		}
	}
	given := make([]string, len(entries))
	for i, e := range entries {
		given[i] = e.Path
	}
	if !slices.Equal(named, given) {
		problems = append(problems, fmt.Sprintf("the starts name the entries [%s], and the joiner was given [%s], in that order", refuse.Paths(named), refuse.Paths(given)))
	}
	return whole, starts, problems
}

// LineCount is the number of lines of content, a last line with no newline included, as git's
// diff counts them.
func LineCount(content []byte) int {
	n := bytes.Count(content, []byte{'\n'})
	if len(content) > 0 && content[len(content)-1] != '\n' {
		n++
	}
	return n
}

// MapEntries partitions entries, a tree's listing, by m: skeleton is the index of m's shared file,
// Sources[0], or -1 where entries hold none, and files are the other entries m's destinations
// select, in listing order. One manifest.Select reads which entries the destinations select.
func MapEntries(ctx context.Context, r *gitx.Repo, entries []gitx.Entry, m manifest.Manifest) (skeleton int, files []gitx.Entry, err error) {
	paths := make([]string, len(entries))
	for i, e := range entries {
		paths[i] = e.Path
	}
	destinations, err := manifest.Select(ctx, r, m.Destinations, paths)
	if err != nil {
		return -1, nil, err
	}
	shared := m.Sources[0]
	skeleton = -1
	for i, e := range entries {
		switch {
		case e.Path == shared:
			skeleton = i
		case destinations[e.Path]:
			files = append(files, e)
		}
	}
	return skeleton, files, nil
}

// Rejoin is tree with m's split joined back: where m is a file_split that names a joiner and tree
// holds files the map's destinations select beside the skeleton at its shared file, the joiner
// joins those files, in path order, and the skeleton, and the file it writes takes their place at
// the shared path, with the skeleton's mode. Any other tree is returned as it is. legion-carry
// apply runs it before it splits, so the entries a tree holds are split again from the file they
// make. A skeleton or an entry that is not a regular file, and a joiner that fails the join, are
// refused as malformed-split.
func Rejoin(ctx context.Context, r *gitx.Repo, tree string, m manifest.Manifest) (string, error) {
	if m.Kind != manifest.FileSplit || m.Joiner == nil {
		return tree, nil
	}
	if err := checkSplitMap(ctx, r, m); err != nil {
		return "", err
	}
	entries, err := r.LsTree(ctx, tree)
	if err != nil {
		return "", err
	}
	shared := m.Sources[0]
	skeleton, split, err := MapEntries(ctx, r, entries, m)
	if err != nil {
		return "", err
	}
	if skeleton < 0 || len(split) == 0 {
		return tree, nil
	}
	slices.SortFunc(split, func(a, b gitx.Entry) int { return strings.Compare(a.Path, b.Path) })
	split = append(split, entries[skeleton])
	var irregular []string
	oids := make([]string, len(split))
	for i, e := range split {
		if e.Type != "blob" || e.Mode == "120000" {
			irregular = append(irregular, fmt.Sprintf("%s: a %s of mode %s", e.Path, e.Type, e.Mode))
		}
		oids[i] = e.OID
	}
	if len(irregular) > 0 {
		return "", &refuse.Refusal{Kind: "malformed-split", Subject: shared,
			Reason: fmt.Sprintf("map %s joins %s and the files its destinations select before it splits them again, and these are no regular files:\n  %s",
				m.ID, shared, strings.Join(irregular, "\n  ")),
			Next: "make each path above a regular file, commit, and " + refuse.Retry(ctx)}
	}
	contents, err := r.Blobs(ctx, oids)
	if err != nil {
		return "", err
	}
	records := make([]Record, len(split))
	for i, e := range split {
		records[i] = Record{Path: e.Path, Content: contents[e.OID]}
	}
	whole, _, err := Join(ctx, r, m, records)
	var failed *JoinFailure
	if errors.As(err, &failed) {
		return "", &refuse.Refusal{Kind: "malformed-split", Subject: shared,
			Reason: fmt.Sprintf("the joiner of map %s (%s) does not join %s and the files its destinations select (%s) in this tree: %s",
				m.ID, strings.Join(m.Joiner, " "), shared, strings.Join(m.Destinations, ", "), failed.Reason),
			Next: fmt.Sprintf("make %s and the entry files its destinations (%s) select join again, each entry where the skeleton names it, commit, and %s", shared, strings.Join(m.Destinations, ", "), refuse.Retry(ctx))}
	}
	if err != nil {
		return "", err
	}
	oid, err := r.HashBlob(ctx, whole)
	if err != nil {
		return "", err
	}
	edits := make([]gitx.Edit, 0, len(split))
	for _, e := range split[:len(split)-1] {
		edits = append(edits, gitx.Edit{Path: e.Path, Delete: true})
	}
	edits = append(edits, gitx.Edit{Path: shared, Mode: entries[skeleton].Mode, OID: oid})
	return r.EditTree(ctx, tree, edits)
}

// commandFailure is a splitter or a joiner that ran and failed: how, and the lines it wrote on
// standard error.
type commandFailure struct {
	err   error
	lines []string
}

func (f *commandFailure) Error() string { return f.err.Error() }

// runSplitter runs m's splitter on the blob oid (runFromRegistry) and returns what it wrote on
// standard output. A splitter is deterministic, so a second run on one blob with one registry tree
// and command in one store is served from splitRuns.
func runSplitter(ctx context.Context, r *gitx.Repo, m manifest.Manifest, oid string) ([]byte, error) {
	key := r.GitDir + "\x00" + m.Registry + "\x00" + strings.Join(m.Splitter, "\x00") + "\x00" + oid
	if out, ok := splitRuns.Load(key); ok {
		return out.([]byte), nil
	}
	input, err := r.Blob(ctx, oid)
	if err != nil {
		return nil, err
	}
	out, err := runFromRegistry(ctx, r, m, "splitter", m.Splitter, input)
	if err != nil {
		return nil, err
	}
	splitRuns.Store(key, out)
	return out, nil
}

// runJoiner runs m's joiner on input (runFromRegistry) and returns what it wrote on standard
// output. A joiner is deterministic, so a second run on one input with one registry tree and
// command in one store is served from joinRuns.
func runJoiner(ctx context.Context, r *gitx.Repo, m manifest.Manifest, input []byte) ([]byte, error) {
	sum := sha256.Sum256(input)
	key := r.GitDir + "\x00" + m.Registry + "\x00" + strings.Join(m.Joiner, "\x00") + "\x00" + hex.EncodeToString(sum[:])
	if out, ok := joinRuns.Load(key); ok {
		return out.([]byte), nil
	}
	out, err := runFromRegistry(ctx, r, m, "joiner", m.Joiner, input)
	if err != nil {
		return nil, err
	}
	joinRuns.Store(key, out)
	return out, nil
}

// runFromRegistry runs argv, m's program role (its splitter or its joiner), on input, from a
// scratch directory holding m's registry tree, with GOTOOLCHAIN=local, GOPROXY=off, GOSUMDB=off,
// GOWORK=off and -trimpath added to GOFLAGS, and returns what it wrote on standard output. A
// program that ran and exited non-zero is a *commandFailure; one that could not start is an error
// naming its command.
func runFromRegistry(ctx context.Context, r *gitx.Repo, m manifest.Manifest, role string, argv []string, input []byte) ([]byte, error) {
	scratch, err := os.MkdirTemp("", "legion-carry-"+role+"-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(scratch) }()
	if err := writeRegistry(ctx, r, m, scratch); err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = scratch
	cmd.Env = append(os.Environ(), "GOTOOLCHAIN=local", "GOPROXY=off", "GOSUMDB=off", "GOWORK=off",
		"GOFLAGS="+strings.TrimSpace(os.Getenv("GOFLAGS")+" -trimpath"))
	cmd.Stdin = bytes.NewReader(input)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			return nil, fmt.Errorf("start the %s of map %s (%s) from its registry directory: %w", role, m.ID, strings.Join(argv, " "), err)
		}
		lines := strings.FieldsFunc(stderr.String(), func(c rune) bool { return c == '\n' })
		if len(lines) == 0 {
			lines = []string{"(the " + role + " wrote nothing on standard error)"}
		}
		return nil, &commandFailure{err: err, lines: lines}
	}
	return stdout.Bytes(), nil
}

// writeRegistry writes every file of m's registry tree under dir, as the tree holds it: a file's
// executable bit and a symbolic link are kept.
func writeRegistry(ctx context.Context, r *gitx.Repo, m manifest.Manifest, dir string) error {
	entries, err := r.LsTree(ctx, m.Registry)
	if err != nil {
		return err
	}
	oids := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.Type != "blob" {
			return &refuse.Refusal{Kind: "bad-move-map", Subject: manifest.RegistryDir + "/" + m.ID + "/" + e.Path,
				Reason: fmt.Sprintf("the map's registry directory holds a %s, which the carry cannot write to run the splitter or the joiner from", e.Type),
				Next:   "keep only files in the registry directory"}
		}
		oids = append(oids, e.OID)
	}
	contents, err := r.Blobs(ctx, oids)
	if err != nil {
		return err
	}
	for _, e := range entries {
		full := filepath.Join(dir, filepath.FromSlash(e.Path))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return err
		}
		switch e.Mode {
		case "120000":
			err = os.Symlink(string(contents[e.OID]), full)
		case "100755":
			err = os.WriteFile(full, contents[e.OID], 0o755)
		default:
			err = os.WriteFile(full, contents[e.OID], 0o644)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// parseSplit reads a splitter's output as the protocol's records and checks each against the
// map: problems are records that break the protocol, outside the entries outside the map's
// writes. A record is named by its number, from 1, and its path.
func parseSplit(ctx context.Context, r *gitx.Repo, out []byte, m manifest.Manifest) (records []Record, problems, outside []string, err error) {
	shared := m.Sources[0]
	if len(out) == 0 {
		return nil, []string{fmt.Sprintf("the splitter wrote nothing: its output ends with the skeleton, at %s", shared)}, nil, nil
	}
	if out[len(out)-1] != 0 {
		problems = append(problems, "the output does not end with a NUL byte after the last content")
		out = append(slices.Clip(out), 0)
	}
	fields := bytes.Split(out[:len(out)-1], []byte{0})
	var paths []string
	for i := 0; i+1 < len(fields); i += 2 {
		p := string(fields[i])
		if manifest.CheckPath(p) == nil {
			paths = append(paths, p)
		}
	}
	destinations, err := manifest.Select(ctx, r, m.Destinations, paths)
	if err != nil {
		return nil, nil, nil, err
	}
	writes, err := manifest.Select(ctx, r, m.Writes, paths)
	if err != nil {
		return nil, nil, nil, err
	}
	for i := 0; i < len(fields); i += 2 {
		n, p := i/2+1, string(fields[i])
		name := fmt.Sprintf("record %d (%s)", n, p)
		if i+1 == len(fields) {
			problems = append(problems, name+": a path with no content after it")
			break
		}
		last := i+2 == len(fields)
		switch {
		case manifest.CheckPath(p) != nil:
			problems = append(problems, name+": not a clean repository-relative path")
			continue
		case slices.ContainsFunc(records, func(r Record) bool { return r.Path == p }):
			problems = append(problems, name+": the path of an earlier record again")
			continue
		case last && p != shared:
			problems = append(problems, fmt.Sprintf("%s: the last record is the skeleton, at %s", name, shared))
			continue
		case !last && (p == shared || strings.HasPrefix(p, shared+"/")):
			problems = append(problems, fmt.Sprintf("%s: an entry at or under the shared file %s, where only the last record, the skeleton, goes", name, shared))
			continue
		case !last && !destinations[p]:
			problems = append(problems, fmt.Sprintf("%s: an entry outside the map's destinations (%s)", name, strings.Join(m.Destinations, ", ")))
			continue
		}
		if clash := slices.IndexFunc(records, func(r Record) bool {
			return strings.HasPrefix(p, r.Path+"/") || strings.HasPrefix(r.Path, p+"/")
		}); clash >= 0 {
			problems = append(problems, fmt.Sprintf("%s: a file where record %d (%s) needs a directory, or the other way", name, clash+1, records[clash].Path))
			continue
		}
		if !writes[p] {
			outside = append(outside, fmt.Sprintf("%s: outside the map's writes (%s)", name, strings.Join(m.Writes, ", ")))
		}
		records = append(records, Record{Path: p, Content: fields[i+1]})
	}
	return records, problems, outside, nil
}

// splitFileAbove is the path of a file of files where p needs a directory, or "" for none.
func splitFileAbove(files map[string]gitx.Entry, p string) string {
	for dir := path.Dir(p); dir != "."; dir = path.Dir(dir) {
		if _, ok := files[dir]; ok {
			return dir
		}
	}
	return ""
}
