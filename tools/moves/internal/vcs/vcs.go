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
	"slices"
	"strings"

	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/refuse"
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
	// ByHand is a carry legion-carry cannot make: the author merges the target by hand.
	ByHand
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
	// Heads is H and the commit target names.
	Heads(ctx context.Context, target string) (head, upstream string, err error)
	// WriteTree puts tree into the working copy (and git's index) as uncommitted changes on H.
	WriteTree(ctx context.Context, tree string) error
	// WriteClean makes m's merge, tree m.Tree and parents [m.Head, m.Upstream]: committed, or
	// with noCommit left for the author to commit.
	WriteClean(ctx context.Context, m Merge, noCommit bool) error
	// WriteConflict leaves m's merge in the checkout with exactly the paths m.Stages names
	// conflicted, for the author to resolve: nothing commits or pushes until they do.
	WriteConflict(ctx context.Context, m Merge) error
	// Next is the command line that tells the author what to do after outcome o on m.
	Next(o Outcome, m Merge) string
}

// Merge is one merge the carry writes: its tree, the branch head H and the target commit U it
// joins, the target as the run named it, and, for a merge git's merge-tree left conflicted,
// every unmerged entry it reported and the move maps whose shared file it holds whole. For a
// conflict, Tree's conflicted files hold diff3 marker text.
type Merge struct {
	Tree, Head, Upstream, Target string
	// Stages is every unmerged entry merge-tree reported, in its numbering: 1 the base, 2 U,
	// 3 the branch.
	Stages []gitx.Stage
	// Repaired lists the conflicted paths whose patch conflict carry.Run repaired: their stage 3
	// holds the target with the patch's change at each patched hunk where the target had the
	// branch's line or already held the patch's change. Next says so.
	Repaired []string
	// Companions are the paths carry.Run added to hold patch conflicts that the final conflict of
	// their real path does not keep. Their own unmerged entries are in Stages; Next gives their
	// recovery.
	Companions []Companion
	// Unsplit lists, in move order, the maps whose shared file the merge holds whole and
	// conflicted, and the apply and formatting steps that put each into its moved layout.
	Unsplit []SplitRecovery
}

// Companion is a path at the repository root that holds the original native conflict the patch
// of map Map left at the real path Real. In merge-tree's numbering its stage 1 is the patch
// preimage, its stage 2, the target slot, the patch postimage, and its stage 3, the branch slot,
// your branch's input; a side the patch conflict lacks is missing. Settled is true when a settle
// rule resolved the final conflict at Real, leaving Real settled while the companion still holds
// the patch's conflict.
type Companion struct {
	Path, Real, Map string
	Settled         bool
}

// SplitRecovery is the recovery of one map merged whole. Patched maps split with KindOnly to
// avoid replaying a patch into an entry whose boundary moved. FormatPending requires the
// standard formatter and dependency checks before the split result is committed.
type SplitRecovery struct {
	ID                      string
	KindOnly, FormatPending bool
}

// Merge-tree's stage numbers, as m.Stages holds them: it merged U first, so stage 2 is the
// target and stage 3 the branch. Git's index names the branch ours (stage 2) and the target
// theirs (stage 3), so those stages have distinct names below.
const (
	mergeTreeBaseStage   = 1
	mergeTreeTargetStage = 2
	mergeTreeBranchStage = 3

	indexBaseStage   = 1
	indexOursStage   = 2
	indexTheirsStage = 3
)

func invalidMergeTreeStage(number int, path string) error {
	return fmt.Errorf("merge-tree reported stage %d for %s; expected 1, 2, or 3", number, refuse.Path(path))
}

// Paths lists the distinct paths of m.Stages, in their order.
func (m Merge) Paths() []string {
	var paths []string
	for _, s := range m.Stages {
		if !slices.Contains(paths, s.Path) {
			paths = append(paths, s.Path)
		}
	}
	return paths
}

// FormattingRecovery names the standard-tool steps shared by patch-conflict reports and the
// instructions for a patched map's kind-only whole-file recovery.
const FormattingRecovery = "finish the standard buildozer, native Gazelle and buildifier steps and the native dependency/build checks as tools/moves/README.md, \"Formatting left pending by a patch conflict\", says, before you commit"

// unsplitRecovery keeps the automatic split-and-commit chain for maps with no pending formatter.
// If any map needs manual formatting, each map's apply and commit are separate commands, in
// move order, so no command commits a kind-only result before those standard steps.
func unsplitRecovery(m Merge, root string, jj bool) (chain, note string) {
	if len(m.Unsplit) == 0 {
		return "", ""
	}
	pending := slices.ContainsFunc(m.Unsplit, func(split SplitRecovery) bool { return split.FormatPending })
	var steps, names strings.Builder
	for i, split := range m.Unsplit {
		option := ""
		if split.KindOnly {
			option = " --kind-only"
		}
		if pending {
			fmt.Fprintf(&steps, "; map %s: run `", split.ID)
		} else {
			if i > 0 {
				names.WriteString(", ")
			}
			names.WriteString(split.ID)
			steps.WriteString(" && ")
		}
		fmt.Fprintf(&steps, "legion-carry -C %s apply%s %s", root, option, split.ID)
		if pending {
			steps.WriteString("`, ")
			if split.FormatPending {
				steps.WriteString(FormattingRecovery + ", ")
			}
			steps.WriteString("then `")
		} else {
			steps.WriteString(" && ")
		}
		if jj {
			fmt.Fprintf(&steps, "jj -R %s describe -m 'legion-carry apply %s' && jj -R %s new", root, split.ID, root)
		} else {
			// A resolution with no entries makes apply a no-op, so its commit may be empty.
			fmt.Fprintf(&steps, "git -C %s commit --allow-empty -m 'legion-carry apply %s'", root, split.ID)
		}
		if pending {
			steps.WriteByte('`')
		}
	}
	if pending {
		return "", ", which finishes the merge; split the resolved whole files in the following map order before pushing" + steps.String()
	}
	return steps.String(), fmt.Sprintf(", which finishes the merge and then, for each map merged whole (%s), splits its whole shared file into the move's layout with legion-carry apply and commits that; push nothing before it has run: the merge alone holds each such file whole, as before its move", names.String())
}

// Detect finds the innermost checkout that holds dir (gitx.Open): a jj workspace, colocated or
// not, or a git checkout, a git worktree nested in a jj workspace included.
func Detect(ctx context.Context, dir string) (Checkout, error) {
	repo, err := gitx.Open(ctx, dir)
	if err != nil {
		return nil, err
	}
	if repo.JJ {
		return &jjCheckout{root: repo.Dir, repo: repo, colocated: repo.Colocated}, nil
	}
	return &gitCheckout{root: repo.Dir, repo: repo}, nil
}

// pointing are the caller's GIT_* variables that would point a command at another store, work
// tree or index than the checkout's: run drops them.
var pointing = []string{
	"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR",
	"GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES",
}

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
		return stdout.String(), fmt.Errorf("%s %s: %w: %s", program, refuse.Paths(args), err, refuse.Path(strings.TrimSpace(stderr.String())))
	}
	return stdout.String(), nil
}

// ShellQuoted is s as one word of a POSIX shell, so a printed command pastes whatever the path
// holds.
func ShellQuoted(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// companionSummary describes each companion in cs and whether its real path stayed conflicted or
// was settled by a settle rule.
func companionSummary(cs []Companion) string {
	held := make([]string, 0, len(cs))
	for _, c := range cs {
		state := "real path conflicted"
		if c.Settled {
			state = "settled by a settle rule"
		}
		held = append(held, fmt.Sprintf("%s holds map %s's at %s (%s)", refuse.Path(c.Path), c.Map, refuse.Path(c.Real), state))
	}
	return strings.Join(held, "; ")
}

// companionReconcile says how to reconcile the companions in cs into their real paths, in place
// (empty in git, " in @" in jj).
func companionReconcile(cs []Companion, inPlace string) string {
	var settled, conflicted bool
	for _, c := range cs {
		if c.Settled {
			settled = true
		} else {
			conflicted = true
		}
	}
	switch {
	case settled && !conflicted:
		return "reconcile each companion's patch conflict into its settled real path" + inPlace
	case settled && conflicted:
		return "reconcile the choices and clean hunks of both conflicts into each conflicted real path" + inPlace + ", and reconcile each settled path's companion into that real file"
	default:
		return "reconcile the choices and clean hunks of both conflicts into each real path" + inPlace
	}
}
