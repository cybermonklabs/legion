package gitx

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// PatchApplyFailure is a native apply rejection with no unmerged stages. A caller that has
// validated a deletion against its declared base may use Git's tree merge to represent its
// modify/delete conflict; Git applies deletion entries directly even with --3way.
type PatchApplyFailure struct{ Cause error }

func (e *PatchApplyFailure) Error() string { return e.Cause.Error() }
func (e *PatchApplyFailure) Unwrap() error { return e.Cause }

// gitHeaderLines are the extended header lines git diff writes after a "diff --git" line
// (git-diff(1), "Generating patch text with -p"). Any other line ends that section's header.
var gitHeaderLines = [][]byte{
	[]byte("old mode "), []byte("new mode "), []byte("deleted file mode "), []byte("new file mode "),
	[]byte("copy from "), []byte("copy to "), []byte("rename from "), []byte("rename to "),
	[]byte("similarity index "), []byte("dissimilarity index "), []byte("index "),
}

// PatchRenames lists each rename a patch's diff --git sections declare, source then destination,
// in patch order. git apply follows a declared rename at any similarity, so this reads the
// section headers' "rename from" and "rename to" paths, which git apply takes as written at its
// default -p1. It reads nothing else of the patch.
func PatchRenames(patch []byte) ([][2]string, error) {
	var renames [][2]string
	var from, to string
	end := func() error {
		if (from == "") != (to == "") {
			return fmt.Errorf("a diff section names only one path of its rename")
		}
		if from != "" {
			renames = append(renames, [2]string{from, to})
		}
		from, to = "", ""
		return nil
	}
	header := false
	for line := range bytes.SplitSeq(patch, []byte{'\n'}) {
		if bytes.HasPrefix(line, []byte("diff --git ")) {
			if err := end(); err != nil {
				return nil, err
			}
			header = true
			continue
		}
		header = header && slices.ContainsFunc(gitHeaderLines, func(prefix []byte) bool { return bytes.HasPrefix(line, prefix) })
		if !header {
			continue
		}
		side := &from
		value, found := bytes.CutPrefix(line, []byte("rename from "))
		if !found {
			side = &to
			if value, found = bytes.CutPrefix(line, []byte("rename to ")); !found {
				continue
			}
		}
		path, err := headerPath(value)
		if err != nil {
			return nil, err
		}
		if *side != "" || path == "" {
			return nil, fmt.Errorf("%+q is not the one path of its side of a rename", line)
		}
		*side = path
	}
	if err := end(); err != nil {
		return nil, err
	}
	return renames, nil
}

// headerPath reads a path as git diff writes it in a header line: as it is, or, where it starts
// with a double quote, in the C-style quoting that Git's unquote_c_style (quote.c) reverses.
func headerPath(s []byte) (string, error) {
	if len(s) == 0 || s[0] != '"' {
		return string(s), nil
	}
	path := make([]byte, 0, len(s))
	for i := 1; i < len(s); i++ {
		c := s[i]
		if c == '"' {
			if i != len(s)-1 {
				break
			}
			return string(path), nil
		}
		if c == '\\' {
			if i++; i == len(s) {
				break
			}
			switch c = s[i]; c {
			case 'a':
				c = '\a'
			case 'b':
				c = '\b'
			case 'f':
				c = '\f'
			case 'n':
				c = '\n'
			case 'r':
				c = '\r'
			case 't':
				c = '\t'
			case 'v':
				c = '\v'
			case '\\', '"':
			case '0', '1', '2', '3':
				if i+2 >= len(s) || s[i+1] < '0' || s[i+1] > '7' || s[i+2] < '0' || s[i+2] > '7' {
					return "", fmt.Errorf("%+q is not a path Git quoted", s)
				}
				c = (c-'0')<<6 | (s[i+1]-'0')<<3 | (s[i+2] - '0')
				i += 2
			default:
				return "", fmt.Errorf("%+q is not a path Git quoted", s)
			}
		}
		path = append(path, c)
	}
	return "", fmt.Errorf("%+q is not a path Git quoted", s)
}

// ApplyPatch applies a full-index diff with Git's native three-way application in a temporary
// index. On a conflict, Stages holds Git's unmerged entries and Tree is a marker-free probe
// view that favors input conflict hunks while retaining clean hunks. Neither the checkout nor
// its index is read or written.
func (r *Repo) ApplyPatch(ctx context.Context, tree string, patch []byte) (MergeResult, error) {
	scratch, err := os.MkdirTemp("", "legion-carry-patch-")
	if err != nil {
		return MergeResult{}, err
	}
	defer func() { _ = os.RemoveAll(scratch) }()
	env := []string{"GIT_INDEX_FILE=" + filepath.Join(scratch, "index")}
	if _, err := r.exec(ctx, env, nil, "read-tree", tree); err != nil {
		return MergeResult{}, err
	}
	_, applyErr := r.exec(ctx, env, patch, "apply", "--cached", "--3way", "--whitespace=nowarn", "-")
	if applyErr != nil && exitCode(applyErr) != 1 {
		return MergeResult{}, applyErr
	}
	out, err := r.exec(ctx, env, nil, "ls-files", "--unmerged", "-z")
	if err != nil {
		return MergeResult{}, err
	}
	result := MergeResult{Clean: applyErr == nil}
	for record := range strings.SplitSeq(string(out), "\x00") {
		if record == "" {
			continue
		}
		meta, path, ok := strings.Cut(record, "\t")
		fields := strings.Fields(meta)
		if !ok || len(fields) != 3 {
			return MergeResult{}, fmt.Errorf("git ls-files --unmerged printed no stage: %+q", record)
		}
		number, err := strconv.Atoi(fields[2])
		if err != nil || number < 1 || number > 3 {
			return MergeResult{}, fmt.Errorf("git ls-files --unmerged printed an invalid stage: %+q", record)
		}
		result.Stages = append(result.Stages, Stage{Mode: fields[0], OID: fields[1], Number: number, Path: path})
		if !slices.Contains(result.Conflicted, path) {
			result.Conflicted = append(result.Conflicted, path)
		}
	}
	if applyErr != nil && len(result.Stages) == 0 {
		return MergeResult{}, &PatchApplyFailure{Cause: applyErr}
	}
	if len(result.Stages) > 0 {
		// Resolve only the probe index, never the conflict metadata. Later patches need
		// the applied clean hunks as well as valid source, not Git's marker text.
		var info bytes.Buffer
		null := strings.Repeat("0", len(result.Stages[0].OID))
		for _, p := range result.Conflicted {
			fmt.Fprintf(&info, "0 %s\t%s\x00", null, p)
		}
		for i := 0; i < len(result.Stages); {
			end := i + 1
			for end < len(result.Stages) && result.Stages[end].Path == result.Stages[i].Path {
				end++
			}
			probe, err := r.patchProbe(ctx, result.Stages[i:end])
			if err != nil {
				return MergeResult{}, err
			}
			if probe.OID != "" {
				fmt.Fprintf(&info, "%s %s\t%s\x00", probe.Mode, probe.OID, probe.Path)
			}
			i = end
		}
		if _, err := r.exec(ctx, env, info.Bytes(), "update-index", "-z", "--index-info"); err != nil {
			return MergeResult{}, err
		}
	}
	out, err = r.exec(ctx, env, nil, "write-tree")
	result.Tree = strings.TrimSpace(string(out))
	return result, err
}

// patchProbe retains clean text hunks with Git's input-favoring file merge, without changing
// the actual conflict stages. Missing or non-regular sides retain the native input entry.
func (r *Repo) patchProbe(ctx context.Context, stages []Stage) (Stage, error) {
	var sides [3]Stage
	for _, s := range stages {
		sides[s.Number-1] = s
	}
	probe := sides[1]
	for _, s := range sides {
		if s.Mode != "100644" && s.Mode != "100755" {
			return probe, nil
		}
	}
	oid, err := r.MergeFile(ctx, sides[1].OID, sides[0].OID, sides[2].OID, "--ours")
	if err != nil {
		return Stage{}, err
	}
	if oid != "" {
		probe.OID = oid
	}
	return probe, nil
}

// MergeFile returns the blob from a clean native file merge, or an empty ID for a text
// conflict or a binary blob. favor is empty, "--ours" or "--theirs"; a favored intermediate
// is not a conflict stage. Every other native failure is returned to the caller.
func (r *Repo) MergeFile(ctx context.Context, ours, base, theirs, favor string) (string, error) {
	args := make([]string, 0, 6)
	args = append(args, "merge-file", "--object-id")
	if favor != "" {
		args = append(args, favor)
	}
	out, err := r.Run(ctx, nil, append(args, ours, base, theirs)...)
	if err == nil {
		return strings.TrimSpace(string(out)), nil
	}
	if code := exitCode(err); code > 0 && code <= 127 {
		return "", nil
	} else if code != 255 {
		return "", err
	}
	// merge-file rejects binary blobs even with a favor flag. Confirm with Git's
	// numstat before retaining the input; propagate any other native failure.
	for _, other := range []string{base, theirs} {
		stat, statErr := r.Run(ctx, nil, "diff", "--no-ext-diff", "--no-textconv", "--numstat", ours, other)
		if statErr != nil {
			return "", statErr
		}
		if bytes.HasPrefix(stat, []byte("-\t-\t")) {
			return "", nil
		}
	}
	return "", err
}
