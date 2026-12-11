package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// sourceRepo reads commits of this repository with native Git: trees and the few BUILD files a
// profile names, never a checkout. A proof fetches each commit's tree alone from the public
// repository and fetches a named blob only when it reads it. A diagnostic reads a local
// repository and never fetches: commit, tree and blob ids are content hashes, so a local object
// answers as GitHub's would.
type sourceRepo struct {
	dir     string
	live    bool
	fetched map[string]bool
	commits map[string]commitInfo
}

type commitInfo struct {
	Tree    string
	Parents []string
}

type treeEntry struct {
	Mode, Type, OID, Path string
}

func newSourceRepo(ctx context.Context, scratch, local string, live bool) (*sourceRepo, error) {
	r := &sourceRepo{live: live, fetched: make(map[string]bool), commits: make(map[string]commitInfo)}
	if live {
		r.dir = filepath.Join(scratch, "source.git")
		for _, args := range [][]string{
			{"init", "--bare", "--quiet", r.dir},
			{"--git-dir=" + r.dir, "remote", "add", "origin", "https://github.com/" + proofRepository + ".git"},
			{"--git-dir=" + r.dir, "config", "remote.origin.promisor", "true"},
			{"--git-dir=" + r.dir, "config", "remote.origin.partialclonefilter", "blob:none"},
		} {
			if _, err := r.git(ctx, args...); err != nil {
				return nil, err
			}
		}
		return r, nil
	}
	if local == "" {
		return r, nil
	}
	dir, err := filepath.Abs(local)
	if err != nil {
		return nil, err
	}
	r.dir = dir
	if _, err := r.git(ctx, "--git-dir="+r.dir, "rev-parse", "--git-dir"); err != nil {
		return nil, fmt.Errorf("source-repository is not a Git directory: %w", err)
	}
	return r, nil
}

func (r *sourceRepo) git(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Env = childEnv("GIT_TERMINAL_PROMPT=0")
	if !r.live {
		cmd.Env = append(cmd.Env, "GIT_NO_LAZY_FETCH=1")
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		command := ""
		for _, arg := range args {
			if !strings.HasPrefix(arg, "--git-dir=") {
				command = arg
				break
			}
		}
		return nil, fmt.Errorf("git %s: %w: %s", command, err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

// have makes the commit and its tree readable: a proof fetches them, a diagnostic requires them.
func (r *sourceRepo) have(ctx context.Context, sha string) error {
	if !commitPattern.MatchString(sha) {
		return fmt.Errorf("source commit %q is not 40 lowercase hexadecimal characters", sha)
	}
	if r.dir == "" {
		return fmt.Errorf("commit %s: diagnose needs --source-repository to read source commits", sha)
	}
	if r.fetched[sha] {
		return nil
	}
	if r.live {
		if _, err := r.git(ctx, "--git-dir="+r.dir, "fetch", "--quiet", "--depth=1", "--no-tags", "--filter=blob:none", "origin", sha); err != nil {
			return fmt.Errorf("fetch source commit: %w", err)
		}
	} else if _, err := r.git(ctx, "--git-dir="+r.dir, "cat-file", "-e", sha+"^{commit}"); err != nil {
		return fmt.Errorf("source-repository lacks commit %s: %w", sha, err)
	}
	r.fetched[sha] = true
	return nil
}

func (r *sourceRepo) commit(ctx context.Context, sha string) (commitInfo, error) {
	if c, ok := r.commits[sha]; ok {
		return c, nil
	}
	if err := r.have(ctx, sha); err != nil {
		return commitInfo{}, err
	}
	out, err := r.git(ctx, "--git-dir="+r.dir, "cat-file", "commit", sha)
	if err != nil {
		return commitInfo{}, err
	}
	header, _, _ := bytes.Cut(out, []byte("\n\n"))
	var c commitInfo
	for _, line := range strings.Split(string(header), "\n") {
		if tree, ok := strings.CutPrefix(line, "tree "); ok {
			c.Tree = tree
		} else if parent, ok := strings.CutPrefix(line, "parent "); ok {
			c.Parents = append(c.Parents, parent)
		}
	}
	if c.Tree == "" {
		return commitInfo{}, fmt.Errorf("commit %s has no tree", sha)
	}
	r.commits[sha] = c
	return c, nil
}

// entries lists the directory's own entries at the commit; a directory the commit lacks has none.
func (r *sourceRepo) entries(ctx context.Context, sha, directory string) ([]treeEntry, error) {
	if err := r.have(ctx, sha); err != nil {
		return nil, err
	}
	if !validMember(directory) {
		return nil, fmt.Errorf("invalid source directory %q", directory)
	}
	out, err := r.git(ctx, "--git-dir="+r.dir, "ls-tree", "-z", sha, "--", directory+"/")
	if err != nil {
		return nil, err
	}
	var entries []treeEntry
	for _, record := range strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00") {
		if record == "" {
			continue
		}
		meta, name, ok := strings.Cut(record, "\t")
		fields := strings.Fields(meta)
		if !ok || len(fields) != 3 {
			return nil, fmt.Errorf("unexpected ls-tree entry %q", record)
		}
		entries = append(entries, treeEntry{fields[0], fields[1], fields[2], name})
	}
	return entries, nil
}

func (r *sourceRepo) blob(ctx context.Context, oid string) ([]byte, error) {
	return r.git(ctx, "--git-dir="+r.dir, "cat-file", "blob", oid)
}

type buildFile struct {
	path    string
	content []byte
}

// buildFiles reads the BUILD.bazel and BUILD files of a directory's entries, in tree order.
func (r *sourceRepo) buildFiles(ctx context.Context, entries []treeEntry) ([]buildFile, error) {
	var files []buildFile
	for _, e := range entries {
		if name := path.Base(e.Path); e.Type == "blob" && (name == "BUILD.bazel" || name == "BUILD") {
			content, err := r.blob(ctx, e.OID)
			if err != nil {
				return nil, err
			}
			files = append(files, buildFile{e.Path, content})
		}
	}
	return files, nil
}

// testTargetEvidence names what makes the directory hold a Go test at the commit: a _test.go file
// of the directory itself, or a BUILD file of it that names a go_test rule or macro. No evidence
// is the provider's own reading that the package has no test target at that commit.
func (r *sourceRepo) testTargetEvidence(ctx context.Context, sha, directory string) ([]string, error) {
	entries, err := r.entries(ctx, sha, directory)
	if err != nil {
		return nil, err
	}
	var evidence []string
	for _, e := range entries {
		if e.Type == "blob" && strings.HasSuffix(e.Path, "_test.go") {
			evidence = append(evidence, e.Path)
		}
	}
	builds, err := r.buildFiles(ctx, entries)
	if err != nil {
		return nil, err
	}
	for _, b := range builds {
		if bytes.Contains(b.content, []byte("go_test")) {
			evidence = append(evidence, b.path+" names go_test")
		}
	}
	return evidence, nil
}

// goAttribute is a race or gotags attribute of a rule in a BUILD file, which the canonical
// command line does not show.
var goAttribute = regexp.MustCompile(`(?m)^\s*(race|gotags)\s*=`)

// targetAttributes refuses a target package whose BUILD file sets race or gotags on a rule: the
// provider reads the race detector and tags from the command line alone.
func (r *sourceRepo) targetAttributes(ctx context.Context, sha, directory string) error {
	entries, err := r.entries(ctx, sha, directory)
	if err != nil {
		return err
	}
	builds, err := r.buildFiles(ctx, entries)
	if err != nil {
		return err
	}
	if len(builds) == 0 {
		return fmt.Errorf("%s has no BUILD file at %s", directory, sha)
	}
	for _, b := range builds {
		if m := goAttribute.FindSubmatch(b.content); m != nil {
			return fmt.Errorf("%s at %s sets %s on a rule, which this provider does not read", b.path, sha, m[1])
		}
	}
	return nil
}

// changed lists the paths whose entries differ between two commits' trees, with their status.
func (r *sourceRepo) changed(ctx context.Context, from, to string) ([]string, error) {
	for _, sha := range []string{from, to} {
		if err := r.have(ctx, sha); err != nil {
			return nil, err
		}
	}
	out, err := r.git(ctx, "--git-dir="+r.dir, "diff-tree", "-r", "-z", "--no-renames", "--name-status", from, to)
	if err != nil {
		return nil, err
	}
	fields := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	if len(fields) == 1 && fields[0] == "" {
		return nil, nil
	}
	if len(fields)%2 != 0 {
		return nil, errors.New("unexpected diff-tree output")
	}
	var changes []string
	for i := 0; i < len(fields); i += 2 {
		changes = append(changes, fields[i]+" "+fields[i+1])
	}
	return changes, nil
}

// localCandidate reads, in a diagnostic, the pull request's head and its merge base from the local
// repository: refs/pull/<number>/head and refs/remotes/origin/<baseRef>, as a fetch left them.
func (r *sourceRepo) localCandidate(ctx context.Context, number int64, baseRef string) (head, mergeBase string, err error) {
	if r.live || r.dir == "" {
		return "", "", fmt.Errorf("diagnose needs --source-repository to read the pull request's head and merge base")
	}
	out, err := r.git(ctx, "--git-dir="+r.dir, "rev-parse", fmt.Sprintf("refs/pull/%d/head^{commit}", number), "refs/remotes/origin/"+baseRef+"^{commit}")
	if err != nil {
		return "", "", err
	}
	refs := strings.Fields(string(out))
	if len(refs) != 2 {
		return "", "", fmt.Errorf("source-repository lacks the pull request head or its base branch")
	}
	base, err := r.git(ctx, "--git-dir="+r.dir, "merge-base", refs[1], refs[0])
	if err != nil {
		return "", "", err
	}
	return refs[0], strings.TrimSpace(string(base)), nil
}

// hunkRecord is one hunk of a measurement commit's diff against its base and the class the
// provider gives it: an `external` test-selection tag in a BUILD file, the go-test-events-upload
// step added to a workflow, or other.
type hunkRecord struct {
	Path  string `json:"path"`
	Class string `json:"class"`
}

// measurementHunks reads the complete diff from base to commit and classifies every hunk.
func (r *sourceRepo) measurementHunks(ctx context.Context, base, commit string) ([]hunkRecord, error) {
	for _, sha := range []string{base, commit} {
		if err := r.have(ctx, sha); err != nil {
			return nil, err
		}
	}
	out, err := r.git(ctx, "--git-dir="+r.dir, "diff", "--no-color", "--no-renames", "--no-ext-diff", "--unified=0", base, commit)
	if err != nil {
		return nil, err
	}
	return diffHunks(out), nil
}

// diffHunks classifies each hunk of a `git diff --unified=0`. A file change that has no text
// hunk, such as a mode change or a binary file, is other.
func diffHunks(diff []byte) []hunkRecord {
	var hunks []hunkRecord
	var file string
	var removed, added []string
	inHunk, fileHunks := false, 0
	flush := func() {
		if inHunk {
			hunks = append(hunks, hunkRecord{file, classifyHunk(file, removed, added)})
			fileHunks++
		}
		inHunk, removed, added = false, nil, nil
	}
	endFile := func() {
		flush()
		if file != "" && fileHunks == 0 {
			hunks = append(hunks, hunkRecord{file, "other"})
		}
		fileHunks = 0
	}
	for _, line := range strings.Split(string(diff), "\n") {
		switch {
		case strings.HasPrefix(line, "diff --git "):
			endFile()
			_, b, _ := strings.Cut(line, " b/")
			file = b
		case strings.HasPrefix(line, "@@"):
			flush()
			inHunk = true
		case inHunk && strings.HasPrefix(line, "-"):
			removed = append(removed, line[1:])
		case inHunk && strings.HasPrefix(line, "+"):
			added = append(added, line[1:])
		}
	}
	endFile()
	return hunks
}

// otherPaths names, once each and in diff order, the paths of the hunks classified other.
func otherPaths(hunks []hunkRecord) []string {
	var paths []string
	for _, h := range hunks {
		if h.Class == "other" && !slices.Contains(paths, h.Path) {
			paths = append(paths, h.Path)
		}
	}
	return paths
}

// uploadLines are the lines of the go-test-events-upload step a measurement may add to a job.
var uploadLines = regexp.MustCompile(`^(|#.*|- name: .*|if: .*|uses: \./\.github/actions/go-test-events-upload|with:|check-run-id: \$\{\{ job\.check_run_id \}\})$`)

func classifyHunk(file string, removed, added []string) string {
	if name := path.Base(file); name == "BUILD.bazel" || name == "BUILD" {
		strip := func(lines []string) (string, bool) {
			s := strings.Join(lines, "")
			had := strings.Contains(s, `"external"`)
			s = strings.ReplaceAll(s, `"external"`, "")
			s = strings.Map(func(r rune) rune {
				if r == ' ' || r == '\t' || r == ',' {
					return -1
				}
				return r
			}, s)
			// A tags attribute added for the tag alone, and Gazelle's `# keep` marker on it, are part
			// of the tag change.
			return strings.ReplaceAll(strings.ReplaceAll(s, "#keep", ""), "tags=[]", ""), had
		}
		r, rh := strip(removed)
		a, ah := strip(added)
		if r == a && (rh || ah) {
			return "external-tag"
		}
	}
	if strings.HasPrefix(file, ".github/workflows/") && len(removed) == 0 && len(added) > 0 {
		uses := 0
		for _, l := range added {
			t := strings.TrimSpace(l)
			if !uploadLines.MatchString(t) {
				return "other"
			}
			if strings.HasPrefix(t, "uses: ") {
				uses++
			}
		}
		if uses == 1 {
			return "upload-overlay"
		}
	}
	return "other"
}
