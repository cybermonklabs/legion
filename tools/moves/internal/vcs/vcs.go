package vcs

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/tools/moves/internal/gitx"
	"github.com/cybermonklabs/legion/tools/moves/internal/refuse"
)

type Outcome int

const (
	Committed Outcome = iota
	Staged
	Conflicted
	Applied
	ByHand
)

type Checkout interface {
	Root() string
	Repo() *gitx.Repo
	DefaultTarget() string
	Refuse(ctx context.Context) error
	Head(ctx context.Context) (string, error)
	Heads(ctx context.Context, target string) (head, upstream string, err error)
	WriteTree(ctx context.Context, tree string) error
	WriteClean(ctx context.Context, m Merge, noCommit bool) error
	WriteConflict(ctx context.Context, m Merge) error
	Next(o Outcome, m Merge) string
}

type Merge struct {
	Tree, Head, Upstream, Target string
	Stages                       []gitx.Stage
	Repaired                     []string
	Companions                   []Companion
	Unsplit                      []SplitRecovery
}

type Companion struct {
	Path, Real, Map string
	Settled         bool
}

type SplitRecovery struct {
	ID                      string
	KindOnly, FormatPending bool
}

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

func (m Merge) Paths() []string {
	var paths []string
	for _, s := range m.Stages {
		if !slices.Contains(paths, s.Path) {
			paths = append(paths, s.Path)
		}
	}
	return paths
}

const FormattingRecovery = "finish the pending formatting steps (buildozer, Gazelle and buildifier for bazel_format; biome format --write for biome_format) and the native dependency/build checks as tools/moves/README.md, \"Formatting left pending by a patch conflict\", says, before you commit"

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

var pointing = []string{
	"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR",
	"GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES",
}

func run(ctx context.Context, dir string, program string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Dir = dir
	for _, kv := range append(os.Environ(), gitx.CommandEnv(ctx)...) {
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

func ShellQuoted(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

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
