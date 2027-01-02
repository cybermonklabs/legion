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

type PatchApplyFailure struct{ Cause error }

func (e *PatchApplyFailure) Error() string { return e.Cause.Error() }
func (e *PatchApplyFailure) Unwrap() error { return e.Cause }

var gitHeaderLines = [][]byte{
	[]byte("old mode "), []byte("new mode "), []byte("deleted file mode "), []byte("new file mode "),
	[]byte("copy from "), []byte("copy to "), []byte("rename from "), []byte("rename to "),
	[]byte("similarity index "), []byte("dissimilarity index "), []byte("index "),
}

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

var emptyTrees = []string{
	"4b825dc642cb6eb9a060e54bf8d69288fbee4904",
	"6ef19b41225c5369f1c104d45d8d85efa9b057b53b14b4b9b939dd74decc5321",
}

func (r *Repo) ApplyPatch(ctx context.Context, tree string, patch []byte) (MergeResult, error) {
	scratch, err := os.MkdirTemp("", "legion-carry-patch-")
	if err != nil {
		return MergeResult{}, err
	}
	defer func() { _ = os.RemoveAll(scratch) }()
	env := scratchIndex(filepath.Join(scratch, "index"))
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
	if err == nil && slices.Contains(emptyTrees, result.Tree) {
		return MergeResult{}, fmt.Errorf("the patch on %s leaves a tree with no file", tree)
	}
	return result, err
}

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

// MergeFile merges three blobs through files, since Git 2.53 aborts on `merge-file --object-id` in a repository that --git-dir names:
// https://github.com/git/git/commit/57246b7c626c18bad5f7a36b9479dea58b73242d
func (r *Repo) MergeFile(ctx context.Context, ours, base, theirs, favor string) (string, error) {
	sides := []string{ours, base, theirs}
	blobs, err := r.Blobs(ctx, sides)
	if err != nil {
		return "", err
	}
	scratch, err := os.MkdirTemp("", "legion-carry-merge-file-")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.RemoveAll(scratch) }()
	args := make([]string, 0, 6)
	args = append(args, "merge-file", "-p")
	if favor != "" {
		args = append(args, favor)
	}
	for i, oid := range sides {
		file := filepath.Join(scratch, strconv.Itoa(i))
		if err := os.WriteFile(file, blobs[oid], 0o600); err != nil {
			return "", err
		}
		args = append(args, file)
	}
	out, err := r.Run(ctx, nil, args...)
	if err == nil {
		return r.HashBlob(ctx, out)
	}
	code := exitCode(err)
	if code > 0 && code <= 127 {
		return "", nil
	}
	if code != 255 {
		return "", err
	}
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
