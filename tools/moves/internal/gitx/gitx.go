// Package gitx runs git for the carry: one runner with a fixed environment, reads of trees and
// blobs, edits of a tree through a temporary index, and the carry's one merge-tree run. Every
// command reads git's store by --git-dir, so it works in a git checkout and in a jj workspace,
// colocated or not.
package gitx

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/tools/moves/internal/refuse"
)

// Repo is one checkout: Dir is its root, and GitDir is git's store for it, which in a jj
// workspace is the store jj names (`jj git root`), since jj keeps each of its commits there. JJ
// says the checkout is a jj workspace, and Colocated that it is one git checks out too: its
// root is git's toplevel, and its store git's own.
type Repo struct {
	Dir, GitDir   string
	JJ, Colocated bool
}

type quotedCause struct{ error }

func (e quotedCause) Error() string { return refuse.Path(e.error.Error()) }
func (e quotedCause) Unwrap() error { return e.error }

// Open finds the innermost checkout that holds dir. A jj workspace is chosen when `jj root`
// answers for dir and its root is the git toplevel or lies below it (a colocated workspace is a
// git checkout too); a git checkout nested inside a jj workspace, such as a git worktree made
// there, is that git checkout. A colocated workspace's store is git's own --absolute-git-dir:
// Open runs no jj command there that loads the repository, since one would import git's moved
// HEAD and clear a rebase in progress before the carry's checks read it. Only a workspace that is
// not colocated asks jj for its store (`jj git root`).
func Open(ctx context.Context, dir string) (*Repo, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("make absolute path %s: %w", refuse.Path(dir), quotedCause{err})
	}
	cmd := exec.CommandContext(ctx, "git", "rev-parse", "--show-toplevel", "--absolute-git-dir")
	cmd.Dir = abs
	cmd.Env = environment(nil)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, gitErr := cmd.Output()
	var lines []string
	if gitErr == nil {
		if lines = strings.Split(strings.TrimSpace(string(out)), "\n"); len(lines) != 2 {
			return nil, fmt.Errorf("git rev-parse --show-toplevel --absolute-git-dir in %s answered %s", refuse.Path(abs), refuse.Path(string(out)))
		}
	}
	if root, err := jjLine(ctx, abs, "root"); err == nil && root != "" && (gitErr != nil || within(root, lines[0])) {
		if gitErr == nil && within(lines[0], root) {
			return &Repo{Dir: root, GitDir: lines[1], JJ: true, Colocated: true}, nil
		}
		store, err := jjLine(ctx, root, "git", "root")
		if err != nil {
			return nil, fmt.Errorf("%s is a jj workspace whose git store jj does not name: %w", refuse.Path(root), err)
		}
		return &Repo{Dir: root, GitDir: store, JJ: true}, nil
	}
	if gitErr != nil {
		return nil, fmt.Errorf("%s is in no git checkout or jj workspace: %w", refuse.Path(abs), commandError("git", cmd.Args[1:], gitErr, stderr.String()))
	}
	return &Repo{Dir: lines[0], GitDir: lines[1]}, nil
}

// within reports whether directory inner is outer or lies below it, symbolic links resolved.
func within(inner, outer string) bool {
	if resolved, err := filepath.EvalSymlinks(inner); err == nil {
		inner = resolved
	}
	if resolved, err := filepath.EvalSymlinks(outer); err == nil {
		outer = resolved
	}
	return inner == outer || strings.HasPrefix(inner, outer+string(filepath.Separator))
}

func jjLine(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "jj", args...)
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", commandError("jj", args, err, stderr.String())
	}
	return strings.TrimSpace(string(out)), nil
}

// keptGit are the prefixes of the caller's GIT_* variables a git command of the carry keeps: how
// to reach a remote (a lazy fetch in a partial clone), tracing, and an identity. Every other GIT_*
// variable could point git at another store, index or configuration, or change what a pathspec
// or an object name means (GIT_LITERAL_PATHSPECS, GIT_REPLACE_REF_BASE), so it is dropped.
var keptGit = []string{"GIT_SSH", "GIT_ASKPASS", "GIT_TERMINAL_PROMPT", "GIT_TRACE", "GIT_AUTHOR_", "GIT_COMMITTER_"}

// environment is what every git command of the carry runs with: the caller's environment with
// only the GIT_* variables keptGit names; no system or global configuration and no system or
// global attributes file, so a merge driver, a rename setting or a conflict style of the person's
// own cannot change what the carry computes; no replace refs; and C messages, so what git prints
// parses the same everywhere. The repository's own configuration and .gitattributes still apply:
// they are the repository's, and reviewed.
func environment(extra []string) []string {
	env := make([]string, 0, len(os.Environ())+len(extra)+5)
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(name, "GIT_") && !slices.ContainsFunc(keptGit, func(prefix string) bool { return strings.HasPrefix(name, prefix) }) {
			continue
		}
		env = append(env, kv)
	}
	env = append(env, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_ATTR_NOSYSTEM=1", "GIT_NO_REPLACE_OBJECTS=1", "LC_ALL=C")
	return append(env, extra...)
}

// exitError describes a subprocess that ran but exited unsuccessfully.
type exitError struct {
	program string
	args    []string
	exit    *exec.ExitError
	stderr  string
}

func (e *exitError) Error() string {
	return fmt.Sprintf("%s %s: %s: %s", e.program, refuse.Paths(e.args), e.exit, refuse.Path(e.stderr))
}

func (e *exitError) Unwrap() error { return e.exit }

func commandError(program string, args []string, err error, stderr string) error {
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return &exitError{program: program, args: args, exit: exit, stderr: strings.TrimSpace(stderr)}
	}
	return fmt.Errorf("%s %s: %w", program, refuse.Paths(args), quotedCause{err})
}

// exec runs git with args, stdin as its standard input, and extra appended to the environment.
func (r *Repo) exec(ctx context.Context, extra []string, stdin []byte, args ...string) ([]byte, error) {
	full := append([]string{"--git-dir=" + r.GitDir, "-c", "core.attributesFile=" + os.DevNull}, args...)
	cmd := exec.CommandContext(ctx, "git", full...)
	cmd.Dir = r.Dir
	cmd.Env = environment(extra)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return stdout.Bytes(), commandError("git", args, err, stderr.String())
	}
	return stdout.Bytes(), nil
}

// Run runs git with args against this Repo's store, from its root, with stdin (nil for none) as
// its standard input, and returns its standard output. A failure names the command, its exit and
// its standard error.
func (r *Repo) Run(ctx context.Context, stdin []byte, args ...string) ([]byte, error) {
	return r.exec(ctx, nil, stdin, args...)
}

// Line runs git and returns its output with surrounding space removed.
func (r *Repo) Line(ctx context.Context, args ...string) (string, error) {
	out, err := r.Run(ctx, nil, args...)
	return strings.TrimSpace(string(out)), err
}

// exitCode is the exit status of a subprocess that ran and failed, or -1.
func exitCode(err error) int {
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode()
	}
	return -1
}

// Commit is the SHA of the commit rev names, or an error where rev names none.
func (r *Repo) Commit(ctx context.Context, rev string) (string, error) {
	return r.Line(ctx, "rev-parse", "--verify", "--end-of-options", rev+"^{commit}")
}

// Tree is the SHA of the tree rev names (a commit's tree, or a tree).
func (r *Repo) Tree(ctx context.Context, rev string) (string, error) {
	return r.Line(ctx, "rev-parse", "--verify", "--end-of-options", rev+"^{tree}")
}

// Exists reports whether rev names an object, such as MERGE_HEAD in a merge in progress.
func (r *Repo) Exists(ctx context.Context, rev string) (bool, error) {
	_, err := r.Run(ctx, nil, "rev-parse", "-q", "--verify", "--end-of-options", rev)
	if exitCode(err) == 1 {
		return false, nil
	}
	return err == nil, err
}

// MergeBases lists every merge base of a and b (git merge-base --all), none for unrelated
// histories.
func (r *Repo) MergeBases(ctx context.Context, a, b string) ([]string, error) {
	out, err := r.Run(ctx, nil, "merge-base", "--all", a, b)
	if exitCode(err) == 1 && len(bytes.TrimSpace(out)) == 0 {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return strings.Fields(string(out)), nil
}

// SingleMergeBase returns the sole merge base of head and target. It preserves unreadable or
// incomplete history, unrelated histories and criss-cross histories as distinct refusals, so
// callers do not report a failed history read as a verified tree difference.
func (r *Repo) SingleMergeBase(ctx context.Context, head, target string) (string, error) {
	bases, err := r.MergeBases(ctx, head, target)
	if err != nil {
		return "", &refuse.Refusal{
			Kind:    "cannot-read-merge-base",
			Subject: Short(head),
			Reason:  fmt.Sprintf("cannot read one merge base of %s and %s (shallow history: %s): %v", head, target, r.shallowState(ctx), err),
			Next:    r.HistoryRecovery(ctx),
		}
	}
	switch len(bases) {
	case 1:
		return bases[0], nil
	case 0:
		if shallow := r.shallowState(ctx); shallow != "false" {
			history := "shallow"
			if shallow != "true" {
				history = "of unknown completeness"
			}
			return "", &refuse.Refusal{
				Kind:    "incomplete-history",
				Subject: Short(head),
				Reason:  fmt.Sprintf("the branch %s and target %s have no visible merge base in this checkout, whose history is %s", Short(head), Short(target), history),
				Next:    r.HistoryRecovery(ctx),
			}
		}
		return "", &refuse.Refusal{
			Kind:    "no-merge-base",
			Subject: Short(head),
			Reason:  fmt.Sprintf("the branch %s and the target %s share no history", Short(head), Short(target)),
			Next:    "rerun this command with a target that shares the branch's history",
		}
	default:
		return "", &refuse.Refusal{
			Kind:    "multiple-merge-bases",
			Subject: strings.Join(bases, ", "),
			Reason:  fmt.Sprintf("the branch and the target have %d merge bases (a criss-cross history), and choosing one can silently drop changes", len(bases)),
			Next:    "merge or rebuild the branch's edits onto the target by hand, then run the command again",
		}
	}
}

func (r *Repo) shallowState(ctx context.Context) string {
	shallow, err := r.Line(ctx, "rev-parse", "--is-shallow-repository")
	if err != nil {
		return "unknown"
	}
	return shallow
}

// HistoryRecovery names a way to recover missing history. A jj fetch cannot deepen
// a shallow non-colocated store, so that workspace needs a complete checkout.
func (r *Repo) HistoryRecovery(ctx context.Context) string {
	jjStore := r.JJ && !r.Colocated
	if jjStore && r.shallowState(ctx) == "true" {
		return "run the command again from a complete Git checkout or a colocated jj workspace; Jujutsu cannot unshallow this non-colocated workspace's Git store"
	}

	remotes, err := r.Line(ctx, "remote")
	checkout := "this checkout"
	if jjStore {
		checkout = "this jj workspace"
	}
	if err != nil {
		return "run the command again from a checkout with complete history; " + checkout + "'s remote configuration could not be read"
	}
	if remotes == "" {
		return "run the command again from a checkout with complete history; " + checkout + " has no configured remote that can provide the missing history"
	}
	if jjStore {
		return "run `jj git fetch --all-remotes` with a configured remote that holds both histories, then run the command again"
	}
	if r.shallowState(ctx) == "true" {
		return "run `git fetch --unshallow <remote>` with a configured remote that holds both histories, then run the command again"
	}
	return "run `git fetch --all`; if Git still cannot read the history, use a fresh checkout with complete history"
}

// IsAncestor reports whether commit a is an ancestor of commit b, or b itself.
func (r *Repo) IsAncestor(ctx context.Context, a, b string) (bool, error) {
	_, err := r.Run(ctx, nil, "merge-base", "--is-ancestor", a, b)
	if exitCode(err) == 1 {
		return false, nil
	}
	return err == nil, err
}

// Entry is one entry of a tree, as git ls-tree prints it: its mode, its type (blob, or commit for
// a submodule), its object and its full path.
type Entry struct {
	Mode, Type, OID, Path string
}

// LsTree lists every non-tree entry of tree, recursively, in git's order.
func (r *Repo) LsTree(ctx context.Context, tree string) ([]Entry, error) {
	out, err := r.Run(ctx, nil, "ls-tree", "-r", "-z", "--full-tree", tree)
	if err != nil {
		return nil, err
	}
	var entries []Entry
	for record := range strings.SplitSeq(string(out), "\x00") {
		if record == "" {
			continue
		}
		meta, path, ok := strings.Cut(record, "\t")
		fields := strings.Fields(meta)
		if !ok || len(fields) != 3 {
			return nil, fmt.Errorf("git ls-tree %s printed %+q, which is no entry", tree, record)
		}
		entries = append(entries, Entry{Mode: fields[0], Type: fields[1], OID: fields[2], Path: path})
	}
	return entries, nil
}

// Blob is the content of the blob oid.
func (r *Repo) Blob(ctx context.Context, oid string) ([]byte, error) {
	return r.Run(ctx, nil, "cat-file", "blob", oid)
}

// Blobs reads the content of each blob of oids in one git cat-file --batch, keyed by its id.
func (r *Repo) Blobs(ctx context.Context, oids []string) (map[string][]byte, error) {
	if len(oids) == 0 {
		return map[string][]byte{}, nil
	}
	var in bytes.Buffer
	for _, oid := range oids {
		in.WriteString(oid)
		in.WriteByte('\n')
	}
	out, err := r.Run(ctx, in.Bytes(), "cat-file", "--batch")
	if err != nil {
		return nil, err
	}
	blobs := make(map[string][]byte, len(oids))
	reader := bufio.NewReader(bytes.NewReader(out))
	for _, oid := range oids {
		header, err := reader.ReadString('\n')
		if err != nil {
			return nil, fmt.Errorf("git cat-file --batch ended before %s: %w", oid, err)
		}
		fields := strings.Fields(header)
		if len(fields) != 3 || fields[1] != "blob" {
			return nil, fmt.Errorf("git cat-file --batch answered %+q for %s, which is no blob", strings.TrimSpace(header), oid)
		}
		size, err := strconv.Atoi(fields[2])
		if err != nil {
			return nil, fmt.Errorf("git cat-file --batch answered %+q for %s: %w", strings.TrimSpace(header), oid, quotedCause{err})
		}
		content := make([]byte, size)
		if _, err := io.ReadFull(reader, content); err != nil {
			return nil, fmt.Errorf("git cat-file --batch: the content of %s: %w", oid, err)
		}
		if _, err := reader.Discard(1); err != nil {
			return nil, fmt.Errorf("git cat-file --batch: after %s: %w", oid, err)
		}
		blobs[oid] = content
	}
	return blobs, nil
}

// Short is a commit id cut to 12 characters for a message.
func Short(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

// HashBlob writes data into the store as a blob and returns its id.
func (r *Repo) HashBlob(ctx context.Context, data []byte) (string, error) {
	out, err := r.Run(ctx, data, "hash-object", "-w", "--stdin")
	return strings.TrimSpace(string(out)), err
}

// HashBlobs writes each of contents into the store as a blob in one git process and returns their
// ids in the same order: each is written to a file of a temporary directory, and git
// hash-object --stdin-paths reads them with --no-filters, so the ids are HashBlob's.
func (r *Repo) HashBlobs(ctx context.Context, contents [][]byte) ([]string, error) {
	if len(contents) == 0 {
		return nil, nil
	}
	scratch, err := os.MkdirTemp("", "legion-carry-blobs-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(scratch) }()
	var paths bytes.Buffer
	for i, content := range contents {
		file := filepath.Join(scratch, strconv.Itoa(i))
		if err := os.WriteFile(file, content, 0o600); err != nil {
			return nil, err
		}
		paths.WriteString(file)
		paths.WriteByte('\n')
	}
	out, err := r.Run(ctx, paths.Bytes(), "hash-object", "-w", "--no-filters", "--stdin-paths")
	if err != nil {
		return nil, err
	}
	ids := strings.Fields(string(out))
	if len(ids) != len(contents) {
		return nil, fmt.Errorf("git hash-object --stdin-paths named %d objects for %d files", len(ids), len(contents))
	}
	return ids, nil
}

// Edit is one change to a tree's entry: Delete removes Path, otherwise Path is set to the object
// OID with mode Mode.
type Edit struct {
	Path   string
	Mode   string
	OID    string
	Delete bool
}

// EditTree applies edits to tree through a temporary index file, deletions first, and returns
// the new tree. The checkout's own index and work tree are not read or written. Every edit goes
// through one git update-index --index-info, which a bare store (jj's own, when not colocated)
// takes as a checkout does: a deletion is a mode-0 entry.
func (r *Repo) EditTree(ctx context.Context, tree string, edits []Edit) (string, error) {
	treeOID, err := r.Tree(ctx, tree)
	if err != nil {
		return "", err
	}
	if len(edits) == 0 {
		return treeOID, nil
	}
	scratch, err := os.MkdirTemp("", "legion-carry-index-")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.RemoveAll(scratch) }()
	env := []string{"GIT_INDEX_FILE=" + filepath.Join(scratch, "index")}
	if _, err := r.exec(ctx, env, nil, "read-tree", treeOID); err != nil {
		return "", err
	}
	null := strings.Repeat("0", len(treeOID))
	var info bytes.Buffer
	for _, e := range edits {
		if e.Delete {
			fmt.Fprintf(&info, "0 %s\t%s\x00", null, e.Path)
		}
	}
	for _, e := range edits {
		if !e.Delete {
			fmt.Fprintf(&info, "%s %s\t%s\x00", e.Mode, e.OID, e.Path)
		}
	}
	if _, err := r.exec(ctx, env, info.Bytes(), "update-index", "-z", "--index-info"); err != nil {
		return "", err
	}
	out, err := r.exec(ctx, env, nil, "write-tree")
	return strings.TrimSpace(string(out)), err
}

// CheckoutTree materializes tree in an empty directory through a temporary index. Neither
// the checkout's own index nor its work tree is read or written.
func (r *Repo) CheckoutTree(ctx context.Context, tree, dir string) error {
	scratch, err := os.MkdirTemp("", "legion-carry-checkout-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(scratch) }()
	env := []string{"GIT_INDEX_FILE=" + filepath.Join(scratch, "index"), "GIT_WORK_TREE=" + dir}
	if _, err := r.exec(ctx, env, nil, "read-tree", tree); err != nil {
		return err
	}
	_, err = r.exec(ctx, env, nil, "checkout-index", "-a", "--prefix="+dir+string(filepath.Separator))
	return err
}

// SelectPaths returns the paths selected by git's pathspecs, using temporary indexes and the
// empty blob without reading or writing the checkout's index or files. Paths are split into
// layers by the number of their ancestors also in paths: update-index --index-info replaces a
// file/directory conflict, so a path and its ancestor must never share an index. Each layer uses
// one update-index and one ls-files. With no pathspecs, git selects every path.
func (r *Repo) SelectPaths(ctx context.Context, pathspecs, paths []string) (map[string]bool, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	selected := map[string]bool{}
	present := make(map[string]bool, len(paths))
	for _, p := range paths {
		present[p] = true
	}
	var layers [][]string
	for _, p := range paths {
		layer := 0
		for dir := path.Dir(p); dir != "." && dir != "/"; dir = path.Dir(dir) {
			if present[dir] {
				layer++
			}
		}
		for len(layers) <= layer {
			layers = append(layers, nil)
		}
		layers[layer] = append(layers[layer], p)
	}
	empty, err := r.HashBlob(ctx, []byte{})
	if err != nil {
		return nil, err
	}
	scratch, err := os.MkdirTemp("", "legion-carry-select-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(scratch) }()
	args := append([]string{"ls-files", "-z", "--"}, pathspecs...)
	for i, layer := range layers {
		if len(layer) == 0 {
			continue
		}
		env := []string{"GIT_INDEX_FILE=" + filepath.Join(scratch, strconv.Itoa(i))}
		var info bytes.Buffer
		for _, p := range layer {
			fmt.Fprintf(&info, "100644 %s\t%s\x00", empty, p)
		}
		if _, err := r.exec(ctx, env, info.Bytes(), "update-index", "-z", "--index-info"); err != nil {
			return nil, err
		}
		out, err := r.exec(ctx, env, nil, args...)
		if err != nil {
			return nil, err
		}
		for p := range strings.SplitSeq(string(out), "\x00") {
			if p != "" {
				selected[p] = true
			}
		}
	}
	return selected, nil
}

// scratchIdentity is the author and committer of the parentless commits MergeTree wraps a tree
// in. The date is fixed, so one tree is always wrapped in one commit.
var scratchIdentity = []string{
	"GIT_AUTHOR_NAME=legion-carry", "GIT_AUTHOR_EMAIL=legion-carry@localhost.invalid", "GIT_AUTHOR_DATE=1700000000 +0000",
	"GIT_COMMITTER_NAME=legion-carry", "GIT_COMMITTER_EMAIL=legion-carry@localhost.invalid", "GIT_COMMITTER_DATE=1700000000 +0000",
}

// CommitTree makes a commit of tree with parents and message, with env (an identity, say) added
// to the environment, and returns its id. No ref names it.
func (r *Repo) CommitTree(ctx context.Context, env []string, tree string, parents []string, message string) (string, error) {
	args := []string{"commit-tree", tree}
	for _, p := range parents {
		args = append(args, "-p", p)
	}
	out, err := r.exec(ctx, env, []byte(message), args...)
	return strings.TrimSpace(string(out)), err
}

// asCommit is a commit merge-tree can take for rev: rev's commit, or, where rev names a tree, a
// parentless commit of that tree. git 2.43's merge-tree refuses a tree for any of its arguments.
func (r *Repo) asCommit(ctx context.Context, rev string) (string, error) {
	kind, err := r.Line(ctx, "cat-file", "-t", rev)
	if err != nil {
		return "", err
	}
	if kind != "tree" {
		return r.Commit(ctx, rev)
	}
	return r.CommitTree(ctx, scratchIdentity, rev, nil, "legion-carry: a tree for merge-tree\n")
}

// Stage is one unmerged entry merge-tree reports: its mode, object, path and stage number. The
// number is merge-tree's representation (1 base, 2 first input, 3 second input), not a Git index
// role; an adapter translates it before writing the index.
type Stage struct {
	Mode   string
	OID    string
	Number int
	Path   string
}

// MergeResult is what the one merge-tree run gives: the merged tree (conflicted files holding
// diff3 marker text), whether it merged clean, every unmerged entry, and the distinct paths of
// those entries.
type MergeResult struct {
	Tree       string
	Clean      bool
	Conflicted []string
	Stages     []Stage
}

// MergeTree merges ours and theirs over base in one run of
//
//	git -c merge.conflictStyle=diff3 -c merge.directoryRenames=conflict merge-tree --write-tree -z --no-messages --merge-base=<base> <ours> <theirs>
//
// Each argument may name a commit or a tree. Without --name-only, the run prints the tree and
// then a "<mode> <object> <stage>\t<path>" record for each unmerged entry, which is exactly what
// git update-index --index-info takes, so the stages come from the run itself.
func (r *Repo) MergeTree(ctx context.Context, base, ours, theirs string) (MergeResult, error) {
	var commits [3]string
	for i, rev := range []string{base, ours, theirs} {
		c, err := r.asCommit(ctx, rev)
		if err != nil {
			return MergeResult{}, err
		}
		commits[i] = c
	}
	out, err := r.Run(ctx, nil, "-c", "merge.conflictStyle=diff3", "-c", "merge.directoryRenames=conflict",
		"merge-tree", "--write-tree", "-z", "--no-messages", "--merge-base="+commits[0], commits[1], commits[2])
	clean := err == nil
	if err != nil && exitCode(err) != 1 {
		return MergeResult{}, err
	}
	records := strings.Split(string(out), "\x00")
	result := MergeResult{Tree: records[0], Clean: clean}
	if result.Tree == "" {
		return MergeResult{}, fmt.Errorf("git merge-tree printed no tree: %+q", out)
	}
	for _, record := range records[1:] {
		if record == "" {
			break
		}
		meta, path, ok := strings.Cut(record, "\t")
		fields := strings.Fields(meta)
		if !ok || len(fields) != 3 {
			return MergeResult{}, fmt.Errorf("git merge-tree printed %+q, which is no unmerged entry", record)
		}
		number, err := strconv.Atoi(fields[2])
		if err != nil || number < 1 || number > 3 {
			return MergeResult{}, fmt.Errorf("git merge-tree printed %+q, whose stage is not 1, 2 or 3", record)
		}
		result.Stages = append(result.Stages, Stage{Mode: fields[0], OID: fields[1], Number: number, Path: path})
		if !slices.Contains(result.Conflicted, path) {
			result.Conflicted = append(result.Conflicted, path)
		}
	}
	if !clean && len(result.Stages) == 0 {
		return MergeResult{}, fmt.Errorf("git merge-tree reported a conflict and named no unmerged path")
	}
	if clean && len(result.Stages) > 0 {
		return MergeResult{}, fmt.Errorf("git merge-tree exited 0 and named unmerged paths: %s", refuse.Paths(result.Conflicted))
	}
	return result, nil
}

// Grep lists the paths of tree whose content holds any of the fixed strings, among the paths
// pathspecs selects (every path for none). Binary files are skipped.
func (r *Repo) Grep(ctx context.Context, tree string, fixed []string, pathspecs []string) ([]string, error) {
	if len(fixed) == 0 {
		return nil, nil
	}
	args := []string{"grep", "-l", "-z", "-I", "-F", "--no-color"}
	for _, f := range fixed {
		args = append(args, "-e", f)
	}
	args = append(args, tree, "--")
	args = append(args, pathspecs...)
	out, err := r.Run(ctx, nil, args...)
	if exitCode(err) == 1 && len(out) == 0 {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var paths []string
	for record := range strings.SplitSeq(string(out), "\x00") {
		if record == "" {
			continue
		}
		_, path, ok := strings.Cut(record, ":")
		if !ok {
			return nil, fmt.Errorf("git grep printed %+q, which names no path of %s", record, tree)
		}
		paths = append(paths, path)
	}
	return paths, nil
}

// DiffPaths lists every path whose entry differs between the trees of a and b, with no rename
// detection.
func (r *Repo) DiffPaths(ctx context.Context, a, b string) ([]string, error) {
	out, err := r.Run(ctx, nil, "diff-tree", "-r", "-z", "--no-renames", "--name-only", a, b)
	if err != nil {
		return nil, err
	}
	var paths []string
	for record := range strings.SplitSeq(string(out), "\x00") {
		if record != "" {
			paths = append(paths, record)
		}
	}
	return paths, nil
}

// DiffNames compares a and b with git diff --no-renames --exit-code, restricted to pathspecs.
// Exit 0 means no paths differ, exit 1 names the differing paths, and any other failure remains
// an error rather than a verified difference.
func (r *Repo) DiffNames(ctx context.Context, a, b string, pathspecs []string) ([]string, error) {
	args := append([]string{"diff", "--no-renames", "--exit-code", "--name-only", "-z", a, b, "--"}, pathspecs...)
	out, err := r.Run(ctx, nil, args...)
	if err == nil {
		return nil, nil
	}
	if exitCode(err) != 1 {
		return nil, err
	}
	var paths []string
	for p := range strings.SplitSeq(string(out), "\x00") {
		if p != "" {
			paths = append(paths, p)
		}
	}
	return paths, nil
}
