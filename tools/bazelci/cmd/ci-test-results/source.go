package main

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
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
	layouts map[string]moduleLayout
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

// prefetch fetches the blobs a proof is about to read in one request, the request Git's lazy fetch
// of a partial clone makes for one object at a time. A diagnostic reads only local objects.
func (r *sourceRepo) prefetch(ctx context.Context, oids []string) error {
	if !r.live || len(oids) == 0 {
		return nil
	}
	cmd := exec.CommandContext(ctx, "git", "--git-dir="+r.dir, "-c", "fetch.negotiationAlgorithm=noop", "fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "--recurse-submodules=no", "--filter=blob:none", "--stdin", "origin")
	cmd.Env = childEnv("GIT_TERMINAL_PROMPT=0")
	cmd.Stdin = strings.NewReader(strings.Join(oids, "\n") + "\n")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("git fetch of %d blobs: %w: %s", len(oids), err, strings.TrimSpace(stderr.String()))
	}
	return nil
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

// fileAt reads the file at a path of the commit's tree.
func (r *sourceRepo) fileAt(ctx context.Context, sha, file string) ([]byte, error) {
	if path.Dir(file) == "." {
		// entries lists a directory's entries, and the tree's root is no directory it can name.
		if err := r.have(ctx, sha); err != nil {
			return nil, err
		}
		if !validMember(file) {
			return nil, fmt.Errorf("invalid source file %q", file)
		}
		out, err := r.git(ctx, "--git-dir="+r.dir, "cat-file", "blob", sha+":"+file)
		if err != nil {
			return nil, fmt.Errorf("commit %s has no file %s: %w", sha, file, err)
		}
		return out, nil
	}
	entries, err := r.entries(ctx, sha, path.Dir(file))
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if e.Path == file && e.Type == "blob" {
			return r.blob(ctx, e.OID)
		}
	}
	return nil, fmt.Errorf("commit %s has no file %s", sha, file)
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
