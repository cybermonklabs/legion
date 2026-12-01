package gitx

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/sjawhar/legion/tools/quality/internal/proc"
)

// Tree is the command-owned execution tree of one caller checkout and its lock. Dir is a
// repository of its own, at ${XDG_STATE_HOME:-$HOME/.local/state}/legion/quality-prepush/<the
// first 16 hex digits of the SHA-256 of CommonDir>/<Registration>/tree: no path component of it
// is .git or .cache, under either of which Biome 2.5 loads only the root biome.json and skips
// every nested one. Its object store borrows the caller's through objects/info/alternates and
// its origin is the caller's origin URL: nothing run in it (a check's own fetch, or a CI step's
// `git fetch --depth=1 origin <sha>`) can write a ref, the shallow file or the configuration of
// the caller's clone.
type Tree struct {
	// Caller is the checkout the tree checks: a clone or one of its worktrees.
	Caller string
	// CommonDir is the caller's absolute common git directory, the clone's own .git.
	CommonDir string
	// Registration is "main" for the clone's own checkout, else the caller's worktree
	// registration below CommonDir (worktrees/<name>).
	Registration string
	// Dir is the execution tree's work tree.
	Dir string

	lock     *os.File
	groupsMu sync.Mutex
}

// Checked is one checked merge: Head the caller's HEAD, TargetRef the fetched branch name,
// Target its fetched tip, MergeBase their merge base, Merge the merge commit (first parent
// Target, second Head) and TreeID Merge's tree.
type Checked struct {
	Head, TargetRef, Target, MergeBase, Merge, TreeID string
}

// ConflictError is a merge of the caller's HEAD into the target that git cannot build without a
// conflict in Paths: there is no merged tree to run the checks on, so the check is incomplete.
type ConflictError struct {
	Head, Target string
	Paths        []string
}

// Error names the two commits and every conflicting path.
func (e *ConflictError) Error() string {
	return fmt.Sprintf("merging HEAD %s into the target %s conflicts in %s, so there is no merged tree to check and the check is incomplete",
		e.Head, e.Target, strings.Join(e.Paths, ", "))
}

// lockPoll is how often OpenTree tries again a lock another run holds.
const lockPoll = 50 * time.Millisecond

// treeOptions go before every git command a Tree runs, so that no hook of the user's
// configuration fires on the command's own fetches, checkouts and ref updates. git commit-tree
// has signed only with -S since Git 2.9.1, whatever commit.gpgSign says; commit.gpgSign=false
// keeps an older git from signing the merge commit too.
var treeOptions = []string{"-c", "core.hooksPath=" + os.DevNull, "-c", "commit.gpgSign=false"}

// repositoryVariables point git at a repository, work tree, index or object store other than the
// one -C finds: the variables git itself clears before it runs a command in another repository
// (local_repo_env in git's environment.c), but for those that carry configuration. A git hook
// runs with GIT_DIR set, and a pre-commit hook with GIT_INDEX_FILE too: kept, they would aim a
// command meant for the execution tree at the caller's own repository, index and work tree.
var repositoryVariables = map[string]bool{
	"GIT_ALTERNATE_OBJECT_DIRECTORIES": true,
	"GIT_COMMON_DIR":                   true,
	"GIT_DIR":                          true,
	"GIT_GRAFT_FILE":                   true,
	"GIT_IMPLICIT_WORK_TREE":           true,
	"GIT_INDEX_FILE":                   true,
	"GIT_NO_REPLACE_OBJECTS":           true,
	"GIT_OBJECT_DIRECTORY":             true,
	"GIT_PREFIX":                       true,
	"GIT_REPLACE_REF_BASE":             true,
	"GIT_SHALLOW_FILE":                 true,
	"GIT_WORK_TREE":                    true,
}

// OpenTree resolves caller's absolute git directory and common directory, takes the exclusive
// lock of caller's execution tree, and makes the execution repository at its fixed path, or
// brings the one there up to date. The path and the lock are the caller checkout's own: the
// clone's checkout and each of its worktrees have one each. A second OpenTree of the same
// checkout waits until the first's Close, or until ctx ends, and then fails naming the pid that
// holds the lock.
func OpenTree(ctx context.Context, caller string) (*Tree, error) {
	out, err := treeGit(ctx, caller, nil, "rev-parse", "--path-format=absolute", "--absolute-git-dir", "--git-common-dir")
	if err != nil {
		return nil, fmt.Errorf("%s is no git checkout: %w", caller, err)
	}
	dirs := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	if len(dirs) != 2 {
		return nil, fmt.Errorf("git rev-parse in %s printed %q, not a git directory and a common directory", caller, out)
	}
	gitDir, commonDir := filepath.Clean(dirs[0]), filepath.Clean(dirs[1])
	registration := "main"
	if gitDir != commonDir {
		rel, err := filepath.Rel(commonDir, gitDir)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return nil, fmt.Errorf("the git directory %s of %s is not below its common directory %s", gitDir, caller, commonDir)
		}
		registration = rel
	}
	state := os.Getenv("XDG_STATE_HOME")
	if state == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, fmt.Errorf("no state home holds the execution tree: XDG_STATE_HOME is unset and %w", err)
		}
		state = filepath.Join(home, ".local", "state")
	}
	sum := sha256.Sum256([]byte(commonDir))
	home := filepath.Join(state, "legion", "quality-prepush", hex.EncodeToString(sum[:])[:16], registration)
	for _, part := range strings.Split(home, string(filepath.Separator)) {
		if part == ".git" || part == ".cache" {
			return nil, fmt.Errorf("the execution tree's directory %s has a path component %s, under which Biome reads no nested biome.json: set XDG_STATE_HOME to a directory without one", home, part)
		}
	}
	if err := os.MkdirAll(home, 0o755); err != nil {
		return nil, fmt.Errorf("make the execution tree's directory: %w", err)
	}
	lock, err := takeLock(ctx, filepath.Join(home, "lock"))
	if err != nil {
		return nil, err
	}
	t := &Tree{Caller: caller, CommonDir: commonDir, Registration: registration, Dir: filepath.Join(home, "tree"), lock: lock}
	if err := t.endLeftGroups(); err != nil {
		return nil, errors.Join(err, t.Close())
	}
	if err := t.prepare(ctx); err != nil {
		return nil, errors.Join(err, t.Close())
	}
	return t, nil
}

// RunTokenEnv names the variable each step of a run holds its run's token in: the proof that a
// recorded process group is still that run's own.
const RunTokenEnv = "QUALITY_PREPUSH_RUN_TOKEN"

// GroupsFile is the file, beside the tree's lock, that holds the run in progress: its boot, its
// token and the process group of each command it started in the tree, one a line.
func (t *Tree) GroupsFile() string {
	return filepath.Join(filepath.Dir(t.Dir), "groups")
}

// StartRun begins a run's record in GroupsFile and returns its token, which each of the run's
// steps must hold in RunTokenEnv.
func (t *Tree) StartRun() (string, error) {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	token := hex.EncodeToString(raw)
	t.groupsMu.Lock()
	defer t.groupsMu.Unlock()
	return token, os.WriteFile(t.GroupsFile(), []byte("run "+bootID()+" "+token+"\n"), 0o644)
}

// RecordGroup adds a command's process group to GroupsFile, so a run that dies before it ends
// the group leaves it for the next OpenTree of the checkout to end.
func (t *Tree) RecordGroup(pgid int) error {
	t.groupsMu.Lock()
	defer t.groupsMu.Unlock()
	f, err := os.OpenFile(t.GroupsFile(), os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o644)
	if err != nil {
		return err
	}
	_, werr := fmt.Fprintln(f, pgid)
	return errors.Join(werr, f.Close())
}

// EndRun empties GroupsFile: the run ended its own groups.
func (t *Tree) EndRun() error {
	t.groupsMu.Lock()
	defer t.groupsMu.Unlock()
	return os.WriteFile(t.GroupsFile(), nil, 0o644)
}

// endLeftGroups ends each process group GroupsFile records that still holds a process of the run
// that recorded it (a run that died, SIGKILL included, left it running in the tree): one whose
// environment holds that run's token, since the same boot. A number the kernel has given another
// program since holds no such process, and is left alone. Then it empties the file.
func (t *Tree) endLeftGroups() error {
	raw, err := os.ReadFile(t.GroupsFile())
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("read the groups an earlier run started: %w", err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if fields := strings.Fields(lines[0]); len(fields) == 3 && fields[0] == "run" && fields[1] == bootID() {
		mark := RunTokenEnv + "=" + fields[2]
		for _, line := range lines[1:] {
			if pgid, err := strconv.Atoi(strings.TrimSpace(line)); err == nil && proc.GroupAlive(pgid) && proc.GroupHoldsEnv(pgid, mark) {
				proc.EndGroup(pgid)
			}
		}
	}
	return os.WriteFile(t.GroupsFile(), nil, 0o644)
}

// bootID is this boot's identity, or "" where the kernel gives none.
func bootID() string {
	raw, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

// takeLock opens the lock file at path and takes its exclusive flock, trying again every
// lockPoll until ctx ends, and writes this process's pid into it for a run that waits on it to
// name. The kernel releases the lock when its holder ends, so a run that died holds none.
func takeLock(ctx context.Context, path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return nil, fmt.Errorf("open the execution tree's lock: %w", err)
	}
	ticker := time.NewTicker(lockPoll)
	defer ticker.Stop()
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			return nil, errors.Join(fmt.Errorf("lock %s: %w", path, err), f.Close())
		}
		select {
		case <-ctx.Done():
			holder, readErr := os.ReadFile(path)
			pid := strings.TrimSpace(string(holder))
			if readErr != nil || pid == "" {
				pid = "unknown"
			}
			return nil, errors.Join(fmt.Errorf("the execution tree's lock %s is held by pid %s, another check of the same checkout: %w", path, pid, context.Cause(ctx)), f.Close())
		case <-ticker.C:
		}
	}
	if err := f.Truncate(0); err != nil {
		return nil, errors.Join(fmt.Errorf("write the pid into the lock %s: %w", path, err), f.Close())
	}
	if _, err := f.WriteAt([]byte(strconv.Itoa(os.Getpid())+"\n"), 0); err != nil {
		return nil, errors.Join(fmt.Errorf("write the pid into the lock %s: %w", path, err), f.Close())
	}
	return f, nil
}

// Close releases the tree's lock. A second Close does nothing.
func (t *Tree) Close() error {
	if t.lock == nil {
		return nil
	}
	lock := t.lock
	t.lock = nil
	if err := lock.Close(); err != nil {
		return fmt.Errorf("release the execution tree's lock %s: %w", lock.Name(), err)
	}
	return nil
}

// prepare makes the execution repository at Dir, or brings the one there up to date: git init
// (which changes nothing of a repository already there), the caller's object store as its one
// alternate, and the caller's origin URL as its origin, with the refspec git clone writes. A
// caller that is a partial clone (a blobless clone lacks the blobs of every commit it never
// checked out, the merge base's among them) makes the execution repository a partial clone of
// the same origin and filter, so git fetches a blob it needs from origin as the caller would.
func (t *Tree) prepare(ctx context.Context) error {
	url, err := treeGit(ctx, t.Caller, nil, "config", "--get", "remote.origin.url")
	if err != nil {
		return fmt.Errorf("%s has no origin URL to fetch the target from: %w", t.Caller, err)
	}
	if _, err := treeGit(ctx, t.Caller, nil, "init", "--quiet", t.Dir); err != nil {
		return err
	}
	// A step of an earlier run may have written the execution repository's configuration (a
	// core.fsmonitor command, core.autocrlf): it starts again from what git init writes, and the
	// settings below.
	if err := os.WriteFile(filepath.Join(t.Dir, ".git", "config"), []byte("[core]\n\trepositoryformatversion = 0\n\tfilemode = true\n\tbare = false\n\tlogallrefupdates = true\n"), 0o644); err != nil {
		return fmt.Errorf("reset the execution repository's configuration: %w", err)
	}
	alternates := filepath.Join(t.Dir, ".git", "objects", "info", "alternates")
	if err := os.WriteFile(alternates, []byte(filepath.Join(t.CommonDir, "objects")+"\n"), 0o644); err != nil {
		return fmt.Errorf("point the execution repository at the caller's objects: %w", err)
	}
	settings := [][2]string{
		{"remote.origin.url", strings.TrimSpace(string(url))},
		{"remote.origin.fetch", "+refs/heads/*:refs/remotes/origin/*"},
	}
	if remote, filter := promisorRemote(ctx, t.Caller); remote != "" {
		if filter == "" {
			filter = "blob:none"
		}
		settings = append(settings,
			[2]string{"core.repositoryformatversion", "1"},
			[2]string{"remote.origin.promisor", "true"},
			[2]string{"remote.origin.partialclonefilter", filter},
		)
	}
	for _, setting := range settings {
		if _, err := treeGit(ctx, t.Dir, nil, "config", "--replace-all", setting[0], setting[1]); err != nil {
			return err
		}
	}
	return nil
}

// promisorRemote is the caller's promisor remote and its filter, or "" when the caller is no
// partial clone: git marks one with remote.<name>.promisor (and, before git 2.24 or so, with
// extensions.partialClone naming the remote).
func promisorRemote(ctx context.Context, caller string) (remote, filter string) {
	remote = strings.TrimSpace(Value(ctx, caller, "config", "--get", "extensions.partialClone"))
	if remote == "" {
		for _, line := range strings.Split(Value(ctx, caller, "config", "--get-regexp", `^remote\..*\.promisor$`), "\n") {
			key, value, ok := strings.Cut(strings.TrimSpace(line), " ")
			if ok && value == "true" {
				remote = strings.TrimSuffix(strings.TrimPrefix(key, "remote."), ".promisor")
				break
			}
		}
	}
	if remote == "" {
		return "", ""
	}
	return remote, strings.TrimSpace(Value(ctx, caller, "config", "--get", "remote."+remote+".partialclonefilter"))
}

// Value is the standard output of git with args in repo, as Run runs it, or "" when git fails (a
// configuration key that is not set, a detached HEAD).
func Value(ctx context.Context, repo string, args ...string) string {
	out, err := Run(ctx, repo, nil, args...)
	if err != nil {
		return ""
	}
	return string(out)
}

// Check records H, the caller's HEAD; fetches targetRef, a branch name, from origin into the
// execution repository and records its tip T and the merge base M of T and H; builds the merge
// commit C (first parent T, second H) of git merge-tree --write-tree's tree; and resets the
// execution tree, and only it, to C. A conflict is a *ConflictError, and leaves the execution
// tree as it was.
//
// C is a function of T and H alone: its author and committer are fixed, both dated the later
// committer date of T and H, and its message names H and T, so the same T and H build the same
// C in any execution tree. The reset is git checkout --force --detach C, then git clean -ffd
// without -x: untracked residue goes, and ignored files (node_modules, build caches) stay.
//
// A step that ran in the tree may have left it shallow (CI steps fetch with --depth=1): the
// fetch then takes --unshallow, so the merge base and the merge read the whole history.
func (t *Tree) Check(ctx context.Context, targetRef string) (Checked, error) {
	return t.check(ctx, targetRef, "")
}

// CheckCommit is Check with the target held to commit, a commit of targetRef's history that
// origin holds, rather than targetRef's tip: the base a CI run's merge was built on.
func (t *Tree) CheckCommit(ctx context.Context, targetRef, commit string) (Checked, error) {
	if commit == "" {
		return Checked{}, fmt.Errorf("CheckCommit names no commit of %s", targetRef)
	}
	return t.check(ctx, targetRef, commit)
}

func (t *Tree) check(ctx context.Context, targetRef, at string) (Checked, error) {
	if t.lock == nil {
		return Checked{}, fmt.Errorf("the execution tree %s is closed: Check runs only under the lock OpenTree takes", t.Dir)
	}
	if _, err := treeGit(ctx, t.Dir, nil, "check-ref-format", "refs/heads/"+targetRef); err != nil {
		return Checked{}, fmt.Errorf("the target %q is no branch name: %w", targetRef, err)
	}
	head, err := t.CallerHead(ctx)
	if err != nil {
		return Checked{}, err
	}
	shallow, err := treeGit(ctx, t.Dir, nil, "rev-parse", "--is-shallow-repository")
	if err != nil {
		return Checked{}, err
	}
	remote := "refs/remotes/origin/" + targetRef
	fetch := []string{"fetch", "--quiet", "--no-tags"}
	if strings.TrimSpace(string(shallow)) == "true" {
		fetch = append(fetch, "--unshallow")
	}
	if _, err := fetchGit(ctx, t.Dir, append(fetch, "origin", "+refs/heads/"+targetRef+":"+remote)...); err != nil {
		return Checked{}, fmt.Errorf("fetch the target %s from origin: %w", targetRef, err)
	}
	target, err := commitOf(ctx, t.Dir, remote)
	if err != nil {
		return Checked{}, err
	}
	if at != "" {
		if _, err := fetchGit(ctx, t.Dir, "fetch", "--quiet", "--no-tags", "origin", at); err != nil {
			return Checked{}, fmt.Errorf("fetch the target commit %s from origin: %w", at, err)
		}
		if target, err = commitOf(ctx, t.Dir, at); err != nil {
			return Checked{}, err
		}
		if _, err := treeGit(ctx, t.Dir, nil, "merge-base", "--is-ancestor", target, remote); err != nil {
			return Checked{}, fmt.Errorf("the target commit %s is not in the history of %s: %w", at, targetRef, err)
		}
	}
	base, err := t.mergeBase(ctx, target, head)
	if err != nil {
		return Checked{}, err
	}
	tree, err := t.mergeTree(ctx, target, head)
	if err != nil {
		return Checked{}, err
	}
	merge, err := t.commitMerge(ctx, tree, target, head)
	if err != nil {
		return Checked{}, err
	}
	if _, err := treeGit(ctx, t.Dir, nil, "checkout", "--quiet", "--force", "--detach", merge); err != nil {
		return Checked{}, err
	}
	if _, err := treeGit(ctx, t.Dir, nil, "clean", "-ffd", "--quiet"); err != nil {
		return Checked{}, err
	}
	return Checked{Head: head, TargetRef: targetRef, Target: target, MergeBase: base, Merge: merge, TreeID: tree}, nil
}

// CallerHead re-reads the caller's HEAD, for the check before success that the caller did not
// move while the checks ran.
func (t *Tree) CallerHead(ctx context.Context) (string, error) {
	return commitOf(ctx, t.Caller, "HEAD")
}

// mergeBase is git merge-base of target and head in the execution repository.
func (t *Tree) mergeBase(ctx context.Context, target, head string) (string, error) {
	r, err := run(ctx, t.Dir, treeEnv(), nil, append(treeOptions, "merge-base", target, head)...)
	if err != nil {
		return "", err
	}
	switch r.ExitCode {
	case 0:
		return strings.TrimSpace(r.Stdout), nil
	case 1:
		return "", fmt.Errorf("HEAD %s and the target %s share no commit, so there is no merge to check", head, target)
	default:
		return "", fmt.Errorf("git merge-base %s %s: exit status %d: %s", target, head, r.ExitCode, strings.TrimSpace(r.Stderr))
	}
}

// mergeTree is the tree git merge-tree --write-tree writes for the merge of head into target. Its
// -z --name-only --no-messages output is the tree, a NUL, and on a conflict (exit 1) each
// conflicting path once, each followed by a NUL.
func (t *Tree) mergeTree(ctx context.Context, target, head string) (string, error) {
	args := append(treeOptions, "merge-tree", "--write-tree", "-z", "--name-only", "--no-messages", target, head)
	r, err := run(ctx, t.Dir, treeEnv(), nil, args...)
	if err != nil {
		return "", err
	}
	fields := strings.Split(r.Stdout, "\x00")
	if r.ExitCode > 1 || len(fields) < 2 || fields[len(fields)-1] != "" {
		return "", fmt.Errorf("git merge-tree --write-tree %s %s: exit status %d, output %q: %s", target, head, r.ExitCode, r.Stdout, strings.TrimSpace(r.Stderr))
	}
	if r.ExitCode == 1 {
		return "", &ConflictError{Head: head, Target: target, Paths: fields[1 : len(fields)-1]}
	}
	return fields[0], nil
}

// commitMerge writes the merge commit of tree with parents target and head: a fixed author and
// committer, both dated the later committer date of the two parents, and a message naming them.
func (t *Tree) commitMerge(ctx context.Context, tree, target, head string) (string, error) {
	out, err := treeGit(ctx, t.Dir, nil, "rev-list", "--no-walk=unsorted", "--no-commit-header", "--format=%ct", target, head)
	if err != nil {
		return "", err
	}
	var date int64
	for _, field := range strings.Fields(string(out)) {
		seconds, err := strconv.ParseInt(field, 10, 64)
		if err != nil {
			return "", fmt.Errorf("git rev-list printed the committer date %q for %s and %s: %w", field, target, head, err)
		}
		date = max(date, seconds)
	}
	stamp := "@" + strconv.FormatInt(date, 10) + " +0000"
	identity := []string{
		"GIT_AUTHOR_NAME=legion prepush", "GIT_AUTHOR_EMAIL=prepush@example.invalid", "GIT_AUTHOR_DATE=" + stamp,
		"GIT_COMMITTER_NAME=legion prepush", "GIT_COMMITTER_EMAIL=prepush@example.invalid", "GIT_COMMITTER_DATE=" + stamp,
	}
	message := fmt.Sprintf("prepush: merge HEAD %s into the target %s", head, target)
	out, err = treeGit(ctx, t.Dir, identity, "commit-tree", tree, "-p", target, "-p", head, "-m", message)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// commitOf is the SHA of the commit rev names in dir.
func commitOf(ctx context.Context, dir, rev string) (string, error) {
	out, err := treeGit(ctx, dir, nil, "rev-parse", "--verify", "--quiet", rev+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("%s names no commit in %s: %w", rev, dir, err)
	}
	return strings.TrimSpace(string(out)), nil
}

// treeGit runs git for a Tree in dir: treeOptions before args, and treeEnv with extra (later
// entries win) as its environment.
func treeGit(ctx context.Context, dir string, extra []string, args ...string) ([]byte, error) {
	return output(ctx, dir, append(treeEnv(), extra...), nil, append(treeOptions, args...)...)
}

// repoEnv is this process's environment without repositoryVariables, where git never prompts:
// no terminal prompt for a credential, and no graphical askpass for ssh. Each git runs in a session
// of its own (proc.RunCommand), so ssh has no terminal to prompt on and fails at once. The ssh it
// runs is the person's own: GIT_SSH_COMMAND, GIT_SSH or a global core.sshCommand (the execution
// repository's configuration is rewritten each run, and the system's is not read, so a setting of
// the caller's repository is not seen). A run's git works in the
// background, where a prompt would stop it with nothing to answer it.
func repoEnv() []string {
	env := []string{"GIT_TERMINAL_PROMPT=0", "SSH_ASKPASS_REQUIRE=never"}
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if repositoryVariables[name] || name == "GIT_TERMINAL_PROMPT" || name == "SSH_ASKPASS_REQUIRE" {
			continue
		}
		env = append(env, kv)
	}
	return env
}

// treeEnv is the environment of every git command a Tree runs but its fetches: repoEnv, without
// the system's or the user's git configuration, so a setting there (core.autocrlf,
// merge.renames, a merge driver) cannot change the checked merge from the one GitHub builds.
func treeEnv() []string {
	return append(fetchEnv(), "GIT_CONFIG_GLOBAL="+os.DevNull)
}

// fetchEnv is the environment of a Tree's fetch from origin: repoEnv without the system's git
// configuration, and with the user's, where the URL rewrites and credentials that reach origin
// live.
func fetchEnv() []string {
	return append(repoEnv(), "GIT_CONFIG_NOSYSTEM=1")
}

// fetchGit runs a fetch for a Tree in dir, as treeGit does, in fetchEnv.
func fetchGit(ctx context.Context, dir string, args ...string) ([]byte, error) {
	return output(ctx, dir, fetchEnv(), nil, append(treeOptions, args...)...)
}
