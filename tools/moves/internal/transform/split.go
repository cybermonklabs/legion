package transform

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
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

// splitRecord is one <path> <content> pair a splitter wrote.
type splitRecord struct {
	path    string
	content []byte
}

// splitRuns holds each splitter run's standard output by its registry tree, command and input
// blob: a splitter is deterministic, so the carry runs it once on a shared file B and H hold alike.
var splitRuns sync.Map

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

// splitTree runs the map's splitter on the tree's copy of the shared file, Sources[0], from the
// map's registry directory as the revision the map was read from holds it, and puts each entry it
// writes at its own path and the skeleton it writes last at the shared file's. The splitter reads
// the file on standard input and writes, each path and each content followed by a NUL byte, one
// <path> <content> pair per entry and last the skeleton, at the shared path. It runs with
// GOTOOLCHAIN=local, GOPROXY=off, GOSUMDB=off and GOWORK=off, so a Go splitter builds from what
// the machine already has and downloads nothing, and with -trimpath added to GOFLAGS, so a Go
// splitter's build is cached across the scratch directories it runs from. A tree with no shared
// file is left as it is. A shared file that is not a regular file, a splitter that fails, output
// that is not the protocol's, an entry outside the map's destinations or writes, and an entry
// where the tree holds other bytes, a directory, or a file where the entry needs a directory are
// refused, each listing every offending line or path in one refusal.
func splitTree(ctx context.Context, r *gitx.Repo, tree string, m manifest.Manifest) (string, error) {
	if err := checkSplitMap(m); err != nil {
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
			Next:   fmt.Sprintf("make %s a regular file in your branch, commit, and run legion-carry again", shared)}
	}
	records, err := splitRecords(ctx, r, m, source.OID)
	if err != nil {
		return "", err
	}

	files := make(map[string]gitx.Entry, len(entries))
	dirs := map[string]bool{}
	for _, e := range entries {
		files[e.Path] = e
		for dir := path.Dir(e.Path); dir != "." && !dirs[dir]; dir = path.Dir(dir) {
			dirs[dir] = true
		}
	}
	contents := make([][]byte, len(records))
	for n, rec := range records {
		contents[n] = rec.content
	}
	oids, err := r.HashBlobs(ctx, contents)
	if err != nil {
		return "", err
	}
	edits := make([]gitx.Edit, 0, len(records))
	var clashes []string
	subject := ""
	clash := func(p, why string) {
		if subject == "" {
			subject = p
		}
		clashes = append(clashes, p+": "+why)
	}
	for n, rec := range records {
		oid, mode := oids[n], source.Mode
		if n < len(records)-1 {
			mode = "100644"
			if e, ok := files[rec.path]; ok {
				if e.OID != oid || e.Mode != mode {
					clash(rec.path, "the tree holds other bytes there")
				}
				continue
			}
			if dirs[rec.path] {
				clash(rec.path, "the tree holds a directory there")
				continue
			}
			if dir := splitFileAbove(files, rec.path); dir != "" {
				clash(rec.path, "the tree holds a file at "+dir)
				continue
			}
		} else if oid == source.OID {
			continue
		}
		edits = append(edits, gitx.Edit{Path: rec.path, Mode: mode, OID: oid})
	}
	if entryRecords := records[:len(records)-1]; len(entryRecords) > 0 {
		written := make(map[string]bool, len(entryRecords))
		for _, rec := range entryRecords {
			written[rec.path] = true
		}
		paths := make([]string, len(entries))
		for i, e := range entries {
			paths[i] = e.Path
		}
		destinations, err := manifest.Select(ctx, r, m.Destinations, paths)
		if err != nil {
			return "", err
		}
		for _, e := range entries {
			if !written[e.Path] && e.Path != shared && destinations[e.Path] {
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
			Next: fmt.Sprintf("move or remove each path above in your branch, commit, and run legion-carry again: map %s puts an entry of %s there", m.ID, shared),
		}
	}
	return r.EditTree(ctx, treeOID, edits)
}

// checkSplitMap refuses a file_split map the transform cannot run: one that names other than one
// shared file, no splitter, or a settle rule that is none of SettleRules or is named twice. A map
// with no registry tree was never read by manifest.Read, a defect of the caller's: an error.
func checkSplitMap(m manifest.Manifest) error {
	var problems []string
	if len(m.Sources) != 1 {
		problems = append(problems, fmt.Sprintf("sources names %d paths, and a file_split splits one shared file", len(m.Sources)))
	}
	if len(m.Splitter) == 0 || m.Splitter[0] == "" {
		problems = append(problems, "splitter is empty: a file_split names the command that splits the shared file")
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

// splitRecords runs m's splitter on the blob oid and returns the records it wrote, checked
// against the protocol and the map.
func splitRecords(ctx context.Context, r *gitx.Repo, m manifest.Manifest, oid string) ([]splitRecord, error) {
	shared := m.Sources[0]
	dir := manifest.RegistryDir + "/" + m.ID
	next := fmt.Sprintf("where blob %s is your branch's copy (`git rev-parse HEAD:%s` prints it), fix each line above in it, commit, and run legion-carry again; "+
		"where it is the merge base's, first merge the target's last commit before the move with an ordinary merge "+
		"(`git merge \"$(git log -1 --format=%%H --diff-filter=A origin/main -- %s)^\"`), then run legion-carry; "+
		"where the copy is right, the splitter of map %s (%s) is at fault, and its move's author fixes it with a new move",
		gitx.Short(oid), shared, dir, m.ID, dir)
	out, err := runSplitter(ctx, r, m, oid)
	if err != nil {
		var failed *splitterFailure
		if !errors.As(err, &failed) {
			return nil, err
		}
		return nil, &refuse.Refusal{Kind: "splitter-failed", Subject: shared,
			Reason: fmt.Sprintf("the splitter of map %s (%s) failed on %s as blob %s holds it: %v; it wrote:\n  %s",
				m.ID, strings.Join(m.Splitter, " "), shared, gitx.Short(oid), failed.err, strings.Join(failed.lines, "\n  ")),
			Next: next}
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
			Next: next}
	}
	return records, nil
}

// splitterFailure is a splitter that ran and failed: how, and the lines it wrote on standard
// error.
type splitterFailure struct {
	err   error
	lines []string
}

func (f *splitterFailure) Error() string { return f.err.Error() }

// runSplitter runs m's splitter on the blob oid, from a scratch directory holding m's registry
// tree, and returns what it wrote on standard output. A splitter is deterministic, so a second
// run on one blob with one registry tree and command in one store is served from splitRuns. A
// splitter that ran and exited non-zero is a *splitterFailure; one that could not start is an
// error naming its command.
func runSplitter(ctx context.Context, r *gitx.Repo, m manifest.Manifest, oid string) ([]byte, error) {
	key := r.GitDir + "\x00" + m.Registry + "\x00" + strings.Join(m.Splitter, "\x00") + "\x00" + oid
	if out, ok := splitRuns.Load(key); ok {
		return out.([]byte), nil
	}
	input, err := r.Blob(ctx, oid)
	if err != nil {
		return nil, err
	}
	scratch, err := os.MkdirTemp("", "legion-carry-splitter-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(scratch) }()
	if err := writeRegistry(ctx, r, m, scratch); err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, m.Splitter[0], m.Splitter[1:]...)
	cmd.Dir = scratch
	cmd.Env = append(os.Environ(), "GOTOOLCHAIN=local", "GOPROXY=off", "GOSUMDB=off", "GOWORK=off",
		"GOFLAGS="+strings.TrimSpace(os.Getenv("GOFLAGS")+" -trimpath"))
	cmd.Stdin = bytes.NewReader(input)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			return nil, fmt.Errorf("start the splitter of map %s (%s) from its registry directory: %w", m.ID, strings.Join(m.Splitter, " "), err)
		}
		lines := strings.FieldsFunc(stderr.String(), func(c rune) bool { return c == '\n' })
		if len(lines) == 0 {
			lines = []string{"(the splitter wrote nothing on standard error)"}
		}
		return nil, &splitterFailure{err: err, lines: lines}
	}
	splitRuns.Store(key, stdout.Bytes())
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
				Reason: fmt.Sprintf("the map's registry directory holds a %s, which the carry cannot write to run the splitter from", e.Type),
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
func parseSplit(ctx context.Context, r *gitx.Repo, out []byte, m manifest.Manifest) (records []splitRecord, problems, outside []string, err error) {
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
		case slices.ContainsFunc(records, func(r splitRecord) bool { return r.path == p }):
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
		if clash := slices.IndexFunc(records, func(r splitRecord) bool {
			return strings.HasPrefix(p, r.path+"/") || strings.HasPrefix(r.path, p+"/")
		}); clash >= 0 {
			problems = append(problems, fmt.Sprintf("%s: a file where record %d (%s) needs a directory, or the other way", name, clash+1, records[clash].path))
			continue
		}
		if !writes[p] {
			outside = append(outside, fmt.Sprintf("%s: outside the map's writes (%s)", name, strings.Join(m.Writes, ", ")))
		}
		records = append(records, splitRecord{path: p, content: fields[i+1]})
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
