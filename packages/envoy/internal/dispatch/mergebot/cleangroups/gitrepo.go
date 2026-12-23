package cleangroups

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Repository is Git over one local clone, run with the git binary. Its merges and commits write
// trees and commits into the clone's object store; it moves no ref and pushes nothing.
type Repository struct {
	dir      string
	probeDir string
	probeEnv []string
}

var _ Git = (*Repository)(nil)

var gitConfig = []string{
	"-c", "core.hooksPath=/dev/null",
	"-c", "core.fsmonitor=false",
	"-c", "core.attributesFile=/dev/null",
	"-c", "gc.auto=0",
	"-c", "maintenance.auto=false",
	"-c", "merge.renormalize=false",
	"-c", "merge.renames=true",
	"-c", "merge.directoryRenames=conflict",
}

// gitEnvironment is git's whole environment: none of the process's own variables reaches git, so
// an inherited GIT_DIR or a person's configuration cannot change what it reads, and the commits
// it writes have one author, committer and date, so the chain of one input is the same commits
// every time. git finds its own helpers through its exec path.
var gitEnvironment = []string{
	"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_ATTR_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0", "LC_ALL=C",
	"GIT_AUTHOR_NAME=merge groups", "GIT_AUTHOR_EMAIL=merge-groups@example.com",
	"GIT_COMMITTER_NAME=merge groups", "GIT_COMMITTER_EMAIL=merge-groups@example.com",
	"GIT_AUTHOR_DATE=2000-01-01T00:00:00Z", "GIT_COMMITTER_DATE=2000-01-01T00:00:00Z",
}

// gitWaitDelay bounds how long a git command takes to return once its context has ended or git
// has exited, even where a process git started, such as a lazy fetch of a partial clone, still
// holds its output open.
const gitWaitDelay = 10 * time.Second

// OpenRepository shares the clone's objects with a private bare repository, so a local
// merge driver or attributes file cannot resolve a conflict on the planner's behalf.
func OpenRepository(ctx context.Context, dir string) (*Repository, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	out, err := runGit(ctx, abs, gitEnvironment, nil, "rev-parse", "--show-object-format", "--path-format=absolute", "--git-path", "objects")
	if err != nil {
		return nil, fmt.Errorf("read the git object store of %s: %w", abs, err)
	}
	format, objects, ok := strings.Cut(strings.TrimSuffix(string(out), "\n"), "\n")
	if !ok || !filepath.IsAbs(objects) {
		return nil, fmt.Errorf("git rev-parse did not name an absolute object directory in %s: %q", abs, out)
	}
	probeDir, err := os.MkdirTemp("", "merge-groups-")
	if err != nil {
		return nil, err
	}
	r := &Repository{dir: abs, probeDir: probeDir, probeEnv: append(slices.Clone(gitEnvironment), "GIT_OBJECT_DIRECTORY="+objects)}
	if _, err := runGit(ctx, probeDir, gitEnvironment, nil, "init", "--quiet", "--bare", "--template=", "--object-format="+format, "."); err != nil {
		return nil, errors.Join(err, r.Close())
	}
	if err := r.copyPromisors(ctx); err != nil {
		return nil, errors.Join(err, r.Close())
	}
	return r, nil
}

func (r *Repository) Close() error {
	return os.RemoveAll(r.probeDir)
}

// Git reads promisor remotes from repository config, not the object store. Do not copy
// unrelated remotes or any clone setting that can change a merge.
func (r *Repository) copyPromisors(ctx context.Context) error {
	out, err := runGit(ctx, r.dir, gitEnvironment, nil, "config", "--local", "--includes", "--null", "--get-regexp",
		`^(extensions\.partialclone|core\.repositoryformatversion|remote\..*\.(url|promisor|partialclonefilter))$`)
	if exitOne(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read promisor configuration: %w", err)
	}
	entries := splitNull(out)
	promisors := map[string]bool{}
	for _, entry := range entries {
		key, value, _ := strings.Cut(entry, "\n")
		switch {
		case key == "extensions.partialclone" && value != "":
			promisors["remote."+value] = true
		case strings.HasSuffix(key, ".promisor"):
			enabled, err := runGit(ctx, r.dir, gitEnvironment, nil, "config", "--local", "--includes", "--type=bool", "--get", "--", key)
			if err != nil {
				return fmt.Errorf("read whether %s is enabled: %w", key, err)
			}
			if strings.TrimSpace(string(enabled)) == "true" {
				promisors[strings.TrimSuffix(key, ".promisor")] = true
			}
		}
	}
	if len(promisors) == 0 {
		return nil
	}
	for _, entry := range entries {
		key, value, hasValue := strings.Cut(entry, "\n")
		write := "--replace-all"
		if strings.HasPrefix(key, "remote.") {
			remote := key[:strings.LastIndexByte(key, '.')]
			if !promisors[remote] {
				continue
			}
			write = "--add"
			if !hasValue && strings.HasSuffix(key, ".promisor") {
				value = "true"
			}
			if strings.HasSuffix(key, ".url") && value != "" && !filepath.IsAbs(value) && !strings.Contains(value, ":") {
				value = filepath.Join(r.dir, value)
			}
		}
		if _, err := runGit(ctx, r.probeDir, gitEnvironment, nil, "config", "--local", write, "--", key, value); err != nil {
			return fmt.Errorf("configure %s in the probe repository: %w", key, err)
		}
	}
	return nil
}

// Resolve answers the whole id of the commit rev names.
func (r *Repository) Resolve(ctx context.Context, rev string) (string, error) {
	out, err := runGit(ctx, r.dir, gitEnvironment, nil, "rev-parse", "--verify", "--quiet", "--end-of-options", rev+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("%s names no commit of %s: %w", rev, r.dir, err)
	}
	return strings.TrimSpace(string(out)), nil
}

// Missing answers each of ids that the clone does not hold as a commit, in their order. Only whole
// object ids reach git's newline-separated batch, so no id can split a line of it; anything else
// is missing.
func (r *Repository) Missing(ctx context.Context, ids []string) ([]string, error) {
	var asked []string
	for _, id := range ids {
		if objectID(id) {
			asked = append(asked, id)
		}
	}
	kinds := map[string]string{}
	if len(asked) > 0 {
		out, err := runGit(ctx, r.dir, gitEnvironment, []byte(strings.Join(asked, "\n")+"\n"), "cat-file", "--batch-check=%(objectname) %(objecttype)")
		if err != nil {
			return nil, err
		}
		lines := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
		if len(lines) != len(asked) {
			return nil, fmt.Errorf("git cat-file answered %d lines for %d objects", len(lines), len(asked))
		}
		for k, line := range lines {
			_, kinds[asked[k]], _ = strings.Cut(line, " ")
		}
	}
	var missing []string
	for _, id := range ids {
		if kinds[id] != "commit" {
			missing = append(missing, id)
		}
	}
	return missing, nil
}

// Merge merges head onto onto over mergeBase with git merge-tree, over the merge bases git finds
// where mergeBase is empty.
func (r *Repository) Merge(ctx context.Context, onto, head, mergeBase string) (Merge, error) {
	return r.mergeTree(ctx, mergeBase, onto, head)
}

// MergeTrees merges the trees ours and theirs over base with git merge-tree, which takes trees
// where it is given the merge base.
func (r *Repository) MergeTrees(ctx context.Context, base, ours, theirs string) (Merge, error) {
	return r.mergeTree(ctx, base, ours, theirs)
}

func (r *Repository) mergeTree(ctx context.Context, base, ours, theirs string) (Merge, error) {
	args := []string{"merge-tree", "--write-tree", "-z", "--name-only"}
	if base != "" {
		args = append(args, "--merge-base="+base)
	}
	out, err := r.run(ctx, nil, append(args, "--", ours, theirs)...)
	conflicted := exitOne(err)
	if err != nil && !conflicted {
		return Merge{}, err
	}
	return parseMergeTree(out, conflicted)
}

// parseMergeTree reads the answer of git merge-tree --write-tree -z --name-only: the tree, and
// for a conflicted merge the files whose index entries conflict, an empty field, then each
// message as its path count, its paths, its kind and its text. A conflicted merge's files are
// those of its conflicting entries and the paths of each message whose kind is a CONFLICT, since
// a conflict such as a file moved into a directory another side renamed names its old path only
// in its message.
func parseMergeTree(out []byte, conflicted bool) (Merge, error) {
	fields := strings.Split(string(out), "\x00")
	if !objectID(fields[0]) {
		return Merge{}, fmt.Errorf("git merge-tree printed no tree: %q", out)
	}
	if !conflicted {
		return Merge{Tree: fields[0]}, nil
	}
	files := map[string]bool{}
	i := 1
	for ; i < len(fields) && fields[i] != ""; i++ {
		files[fields[i]] = true
	}
	for i++; i < len(fields) && fields[i] != ""; {
		count, err := strconv.Atoi(fields[i])
		if err != nil || count < 0 || count > len(fields)-i-3 {
			return Merge{}, fmt.Errorf("git merge-tree printed a message it could not be read from: %q", out)
		}
		if strings.HasPrefix(fields[i+count+1], "CONFLICT") {
			for _, file := range fields[i+1 : i+1+count] {
				files[file] = true
			}
		}
		i += count + 3
	}
	if len(files) == 0 {
		return Merge{}, fmt.Errorf("git merge-tree reported a conflict in no file: %q", out)
	}
	return Merge{Conflicts: slices.Sorted(maps.Keys(files)), Marked: fields[0]}, nil
}

// Changes lists the paths that differ between from and to, with no rename detection, so a rename
// lists both its paths.
func (r *Repository) Changes(ctx context.Context, from, to string) ([]Change, error) {
	out, err := r.run(ctx, nil, "diff-tree", "-r", "--no-renames", "--name-status", "-z", "--end-of-options", from, to, "--")
	if err != nil {
		return nil, err
	}
	fields := splitNull(out)
	if len(fields)%2 != 0 {
		return nil, fmt.Errorf("git diff-tree printed a status without a path: %q", out)
	}
	changes := make([]Change, 0, len(fields)/2)
	for k := 0; k < len(fields); k += 2 {
		changes = append(changes, Change{Path: fields[k+1], Added: fields[k] == "A"})
	}
	return changes, nil
}

// Files lists the path of every file under dir in treeish.
func (r *Repository) Files(ctx context.Context, treeish, dir string) ([]string, error) {
	out, err := r.run(ctx, nil, "ls-tree", "-r", "--name-only", "-z", "--end-of-options", treeish, "--", dir)
	if err != nil {
		return nil, err
	}
	return splitNull(out), nil
}

// ForkPoints lists every merge base of main and head, none where they share no history.
func (r *Repository) ForkPoints(ctx context.Context, main, head string) ([]string, error) {
	out, err := r.run(ctx, nil, "merge-base", "--all", "--", main, head)
	if exitOne(err) && len(out) == 0 {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return strings.Fields(string(out)), nil
}

// Unique lists the commits commit reaches that base does not.
func (r *Repository) Unique(ctx context.Context, commit, base string) ([]string, error) {
	out, err := r.run(ctx, nil, "rev-list", "--end-of-options", commit, "^"+base, "--")
	if err != nil {
		return nil, err
	}
	return strings.Fields(string(out)), nil
}

// Contains reports whether ancestor is commit or one of its ancestors.
func (r *Repository) Contains(ctx context.Context, commit, ancestor string) (bool, error) {
	_, err := r.run(ctx, nil, "merge-base", "--is-ancestor", "--", ancestor, commit)
	if err == nil {
		return true, nil
	}
	if exitOne(err) {
		return false, nil
	}
	return false, err
}

// Edited lists, with git rev-list --full-history, every commit head reaches and none of bases
// reaches that differs from one of its parents in path, so the history behind a merge counts
// whichever parent's version the merge kept. It answers true for any of them but a merge whose
// entry for path, its mode and object both, is one of its parents'.
func (r *Repository) Edited(ctx context.Context, head string, bases []string, path string) (bool, error) {
	args := []string{"rev-list", "--full-history", "--end-of-options", head}
	for _, base := range bases {
		args = append(args, "^"+base)
	}
	out, err := r.run(ctx, nil, append(args, "--", ":(literal)"+path)...)
	if err != nil {
		return false, err
	}
	commits := strings.Fields(string(out))
	if len(commits) == 0 {
		return false, nil
	}
	// Without a path, rev-list prints each commit's own parents, not those of the path's history.
	// The lines hold object ids alone, so a path's bytes cannot split them.
	out, err = r.run(ctx, []byte(strings.Join(commits, "\n")+"\n"), "rev-list", "--stdin", "--no-walk=unsorted", "--parents")
	if err != nil {
		return false, err
	}
	for line := range strings.Lines(string(out)) {
		ids := strings.Fields(line)
		if len(ids) < 3 {
			return true, nil
		}
		kept := false
		for _, parent := range ids[1:] {
			if kept, err = r.sameEntry(ctx, parent, ids[0], path); err != nil || kept {
				break
			}
		}
		if err != nil {
			return false, err
		}
		if !kept {
			return true, nil
		}
	}
	return false, nil
}

// sameEntry reports whether the commits a and b hold the same entry for path, mode and object, or
// neither holds one: git diff-tree compares whole entries, and takes path as an argument.
func (r *Repository) sameEntry(ctx context.Context, a, b, path string) (bool, error) {
	_, err := r.run(ctx, nil, "diff-tree", "--quiet", "-r", "--end-of-options", a, b, "--", ":(literal)"+path)
	if err == nil {
		return true, nil
	}
	if exitOne(err) {
		return false, nil
	}
	return false, err
}

// splitNull splits git's -z output into its fields.
func splitNull(out []byte) []string {
	var fields []string
	for _, field := range strings.Split(string(out), "\x00") {
		if field != "" {
			fields = append(fields, field)
		}
	}
	return fields
}

// Commit writes tree as a commit on parent, its message naming the candidate.
func (r *Repository) Commit(ctx context.Context, parent, tree string, number int, head string) (string, error) {
	message := fmt.Sprintf("merge group: #%d at %s\n", number, head)
	out, err := r.run(ctx, []byte(message), "commit-tree", "-p", parent, "--", tree)
	if err != nil {
		return "", err
	}
	commit := strings.TrimSpace(string(out))
	if !objectID(commit) {
		return "", fmt.Errorf("git commit-tree printed no commit: %q", out)
	}
	return commit, nil
}

// SameTree lists the commits base reaches and main does not with their trees, and answers the
// first whose tree is main's.
func (r *Repository) SameTree(ctx context.Context, base, main string) (string, error) {
	tree, err := r.run(ctx, nil, "rev-parse", "--verify", "--end-of-options", main+"^{tree}")
	if err != nil {
		return "", err
	}
	out, err := r.run(ctx, nil, "rev-list", "--no-commit-header", "--format=%H %T", "--end-of-options", base, "^"+main, "--")
	if err != nil {
		return "", err
	}
	want := strings.TrimSpace(string(tree))
	for line := range strings.Lines(string(out)) {
		if commit, commitTree, ok := strings.Cut(strings.TrimSpace(line), " "); ok && commitTree == want {
			return commit, nil
		}
	}
	return "", nil
}

// Bridge writes base's tree as a commit on the parents base and main.
func (r *Repository) Bridge(ctx context.Context, base, main string) (string, error) {
	message := fmt.Sprintf("merge group: bridge the default branch's tip %s into %s, which holds its tree (no change)\n", main, base)
	out, err := r.run(ctx, []byte(message), "commit-tree", "-p", base, "-p", main, "--", base+"^{tree}")
	if err != nil {
		return "", err
	}
	commit := strings.TrimSpace(string(out))
	if !objectID(commit) {
		return "", fmt.Errorf("git commit-tree printed no commit: %q", out)
	}
	return commit, nil
}

func (r *Repository) run(ctx context.Context, stdin []byte, args ...string) ([]byte, error) {
	return runGit(ctx, r.probeDir, r.probeEnv, stdin, args...)
}

func runGit(ctx context.Context, dir string, env []string, stdin []byte, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", append(slices.Clone(gitConfig), args...)...)
	cmd.Dir = dir
	cmd.Env = env
	cmd.WaitDelay = gitWaitDelay
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return stdout.Bytes(), ctx.Err()
		}
		return stdout.Bytes(), &gitError{args: args, cause: err, message: strings.TrimSpace(stderr.String())}
	}
	return stdout.Bytes(), nil
}

type gitError struct {
	args    []string
	cause   error
	message string
}

func (e *gitError) Error() string {
	subcommand := ""
	if len(e.args) > 0 {
		subcommand = e.args[0] + " "
	}
	if e.message == "" {
		return "git " + subcommand + e.cause.Error()
	}
	return "git " + subcommand + e.message
}

func (e *gitError) Unwrap() error { return e.cause }

func exitOne(err error) bool {
	var exit *exec.ExitError
	return errors.As(err, &exit) && exit.ExitCode() == 1
}

// objectID reports whether s is a whole object id: 40 lowercase hex digits, or 64.
func objectID(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	return strings.Trim(s, "0123456789abcdef") == ""
}
