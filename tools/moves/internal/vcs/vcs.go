// Package vcs is the branch owner's checkout as the carry sees it: a git checkout or a jj
// workspace, colocated or not. Each adapter refuses a tree the carry did not start from, names
// the branch head and the target, and writes the one tree the carry computed, or its conflict,
// into the checkout without a second merge of its own.
package vcs

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/legion/tools/moves/internal/gitx"
)

// Outcome is what a run left in the checkout, for the Next line that tells the author what to do.
type Outcome int

const (
	// Committed is a clean carry's merge, made.
	Committed Outcome = iota
	// Staged is a clean carry's merge left for the author to commit (--no-commit).
	Staged
	// Conflicted is a merge left with conflicts for the author to resolve.
	Conflicted
	// Applied is a move map applied to the checkout's head as uncommitted changes.
	Applied
)

// Checkout is one checkout the carry writes into. Every refusal is a *refuse.Refusal, and every
// failure after the first write is a *refuse.Failure whose Next undoes what was written.
type Checkout interface {
	// Root is the checkout's root directory.
	Root() string
	// Repo reads and writes the checkout's git store.
	Repo() *gitx.Repo
	// DefaultTarget is the target a run names none for: main as the remote has it.
	DefaultTarget() string
	// Refuse refuses a checkout the carry did not start from: changes of its own, a merge, a
	// rebase or another operation in progress, or a conflict.
	Refuse(ctx context.Context) error
	// Head is the branch head H: git's HEAD, or the parent of jj's empty working-copy commit.
	Head(ctx context.Context) (string, error)
	// Heads is H and the commit target names (the default target where target is empty).
	Heads(ctx context.Context, target string) (head, upstream string, err error)
	// WriteTree puts tree into the working copy (and git's index) as uncommitted changes on H.
	WriteTree(ctx context.Context, tree string) error
	// WriteClean makes the merge of head and upstream whose tree is tree, parents [head,
	// upstream]: committed, or with noCommit left for the author to commit.
	WriteClean(ctx context.Context, tree, head, upstream string, noCommit bool) error
	// WriteConflict leaves c's merge in the checkout with its conflicts for the author to
	// resolve: nothing commits or pushes until they do. It returns the paths it left conflicted:
	// under git every path merge-tree conflicted on; under jj those its own merge of git's three
	// versions conflicts on too, the others taking jj's merge where c.Moved says no move reads or writes
	// them. Where it returns none, the merge is written as WriteClean writes it, with c.NoCommit.
	WriteConflict(ctx context.Context, c Conflict) ([]string, error)
	// Next is the command line that tells the author what to do after outcome o; paths are the
	// conflicted paths for Conflicted.
	Next(o Outcome, paths []string) string
}

// Conflict is a carry's merge that git's merge-tree left conflicted.
type Conflict struct {
	// Tree is merge-tree's tree: each conflicted file holds diff3 marker text.
	Tree string
	// Head is H, the branch head commit.
	Head string
	// Upstream is U, the target commit.
	Upstream string
	// Stages is every unmerged entry merge-tree reported, in its numbering: 1 the base, 2 U,
	// 3 the branch.
	Stages []gitx.Stage
	// Moved reports whether a path is inside the reads or writes of a map the carry applied. A
	// path no move reads or writes is the ordinary merge there, so a jj workspace takes jj's own
	// merge of it; a path a move reads or writes keeps git's conflict, or is refused where jj
	// cannot hold it. Nil is a carry with no map.
	Moved func(path string) bool
	// NoCommit leaves the merge for the author to commit where no conflict is left.
	NoCommit bool
}

// Detect finds the innermost checkout that holds dir (gitx.Open): a jj workspace, colocated or
// not, or a git checkout, a git worktree nested in a jj workspace included.
func Detect(ctx context.Context, dir string) (Checkout, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	repo, err := gitx.Open(ctx, abs)
	if err != nil {
		return nil, err
	}
	if repo.JJ {
		colocated := filepath.Dir(repo.GitDir) == repo.Dir && filepath.Base(repo.GitDir) == ".git"
		return &jjCheckout{root: repo.Dir, repo: repo, colocated: colocated}, nil
	}
	return &gitCheckout{root: repo.Dir, repo: repo}, nil
}

// pointing are the caller's GIT_* variables that would point a command at another store, work
// tree or index than the checkout's: run drops them.
var pointing = []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR"}

// run runs a program in dir with the caller's own environment, as the person would run it: their
// identity, their hooks and their filters apply; only the variables of pointing are dropped. It
// returns standard output.
func run(ctx context.Context, dir string, program string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Dir = dir
	for _, kv := range os.Environ() {
		if name, _, _ := strings.Cut(kv, "="); !slices.Contains(pointing, name) {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return stdout.String(), fmt.Errorf("%s %s: %w: %s", program, strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}

// shellQuoted is s as one word of a POSIX shell, so a printed command pastes whatever the path
// holds.
func shellQuoted(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// short is a commit id cut to 12 characters for a message.
func short(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}
