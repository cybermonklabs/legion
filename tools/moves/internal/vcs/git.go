package vcs

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/refuse"
)

type gitCheckout struct {
	root string
	repo *gitx.Repo
}

func (g *gitCheckout) Root() string          { return g.root }
func (g *gitCheckout) Repo() *gitx.Repo      { return g.repo }
func (g *gitCheckout) DefaultTarget() string { return "origin/main" }

func (g *gitCheckout) git(ctx context.Context, args ...string) (string, error) {
	return run(ctx, g.root, "git", append([]string{"-C", g.root}, args...)...)
}

func (g *gitCheckout) quotedRoot() string { return ShellQuoted(g.root) }

func (g *gitCheckout) undo() string {
	return fmt.Sprintf("`git -C %s reset --hard HEAD`: the carry began from a tree with no changes, so this drops only what it wrote", g.quotedRoot())
}

func (g *gitCheckout) gitPath(ctx context.Context, name string) (string, error) {
	out, err := g.git(ctx, "rev-parse", "--git-path", name)
	if err != nil {
		return "", err
	}
	p := strings.TrimSpace(out)
	if !filepath.IsAbs(p) {
		p = filepath.Join(g.root, p)
	}
	return p, nil
}

func statusSummary(status string) (string, error) {
	var summary strings.Builder
	for len(status) > 0 {
		end := strings.IndexByte(status, '\x00')
		if end < 0 {
			return "", fmt.Errorf("git status --porcelain=v1 -z printed an unterminated record")
		}
		record, rest := status[:end], status[end+1:]
		status = rest
		if len(record) < 4 || record[2] != ' ' {
			return "", fmt.Errorf("git status --porcelain=v1 -z printed an invalid record")
		}
		if summary.Len() > 0 {
			summary.WriteByte('\n')
		}
		summary.WriteString(record[:2])
		summary.WriteByte(' ')
		summary.WriteString(refuse.Path(record[3:]))
		if strings.ContainsAny(record[:2], "RC") {
			end = strings.IndexByte(status, '\x00')
			if end < 1 {
				return "", fmt.Errorf("git status --porcelain=v1 -z printed an incomplete rename record")
			}
			origin := status[:end]
			status = status[end+1:]
			summary.WriteString(" (from ")
			summary.WriteString(refuse.Path(origin))
			summary.WriteByte(')')
		}
	}
	return summary.String(), nil
}

func (g *gitCheckout) Refuse(ctx context.Context) error {
	if err := g.inProgress(ctx); err != nil {
		return err
	}
	status, err := g.git(ctx, "status", "--porcelain=v1", "-z", "--untracked-files=all")
	if err != nil {
		return err
	}
	if status != "" {
		summary, err := statusSummary(status)
		if err != nil {
			return err
		}
		return &refuse.Refusal{
			Kind:    "dirty-tree",
			Subject: g.root,
			Reason:  "the tree holds changes, and the carry starts from a tree nobody has touched:\n" + summary,
			Next:    fmt.Sprintf("commit them, or stash them with `git -C %s stash -u`, then %s", g.quotedRoot(), refuse.Retry(ctx)),
		}
	}
	return nil
}

func (g *gitCheckout) inProgress(ctx context.Context) error {
	root, retry := g.quotedRoot(), refuse.Retry(ctx)
	rebasing := &refuse.Refusal{
		Kind:    "rebase-in-progress",
		Subject: g.root,
		Reason:  "a rebase is in progress, and a rebase's index stages hold the target where a merge's hold the branch, so a carry now would take the target's side for the branch's",
		Next:    fmt.Sprintf("`git -C %s rebase --abort`, then %s", root, retry),
	}
	for _, state := range []string{"rebase-merge", "rebase-apply"} {
		p, err := g.gitPath(ctx, state)
		if err != nil {
			return err
		}
		if info, err := os.Stat(p); err == nil && info.IsDir() {
			return rebasing
		}
	}
	for _, op := range []struct{ ref, kind, reason, next string }{
		{"REBASE_HEAD", rebasing.Kind, rebasing.Reason, rebasing.Next},
		{"MERGE_HEAD", "merge-in-progress", "a merge is in progress, and the carry makes the merge itself",
			fmt.Sprintf("`git -C %s merge --abort` (a resolution already made in that merge is lost), then %s", root, retry)},
		{"CHERRY_PICK_HEAD", "cherry-pick-in-progress", "a cherry-pick is in progress, and the carry starts from a tree nobody has touched",
			fmt.Sprintf("finish it with `git -C %s cherry-pick --continue` or end it with `git -C %s cherry-pick --abort`, then %s", root, root, retry)},
		{"REVERT_HEAD", "revert-in-progress", "a revert is in progress, and the carry starts from a tree nobody has touched",
			fmt.Sprintf("finish it with `git -C %s revert --continue` or end it with `git -C %s revert --abort`, then %s", root, root, retry)},
	} {
		in, err := g.repo.Exists(ctx, op.ref)
		if err != nil {
			return err
		}
		if in {
			return &refuse.Refusal{Kind: op.kind, Subject: g.root, Reason: op.reason, Next: op.next}
		}
	}
	return nil
}

func (g *gitCheckout) Head(ctx context.Context) (string, error) {
	return g.repo.Commit(ctx, "HEAD")
}

func (g *gitCheckout) Heads(ctx context.Context, target string) (string, string, error) {
	head, err := g.Head(ctx)
	if err != nil {
		return "", "", err
	}
	upstream, err := g.repo.Commit(ctx, target)
	if err != nil {
		next := "name a branch, tag or commit this checkout holds, and " + refuse.Retry(ctx)
		if strings.HasPrefix(target, "origin/") {
			next = fmt.Sprintf("`git -C %s fetch origin`, then %s", g.quotedRoot(), refuse.Retry(ctx))
		}
		return "", "", &refuse.Refusal{Kind: "unknown-target", Subject: target, Reason: "it names no commit this checkout holds", Next: next}
	}
	return head, upstream, nil
}

func (g *gitCheckout) checkout(ctx context.Context, tree string) error {
	_, err := g.git(ctx, "read-tree", "-u", "-m", "HEAD", tree)
	return err
}

func (g *gitCheckout) sameHead(ctx context.Context, head string) error {
	current, err := g.Head(ctx)
	if err != nil {
		return err
	}
	if current != head {
		return fmt.Errorf("HEAD moved from %s to %s while the carry ran, so its merge is no longer of this branch; nothing was written", gitx.Short(head), gitx.Short(current))
	}
	return nil
}

func (g *gitCheckout) mergeState(ctx context.Context, m Merge, conflicted []string) error {
	head, err := g.gitPath(ctx, "MERGE_HEAD")
	if err != nil {
		return err
	}
	if err := os.WriteFile(head, []byte(m.Upstream+"\n"), 0o644); err != nil {
		return err
	}
	mode, err := g.gitPath(ctx, "MERGE_MODE")
	if err != nil {
		return err
	}
	if err := os.WriteFile(mode, []byte("no-ff"), 0o644); err != nil {
		return err
	}
	branch, _ := g.git(ctx, "symbolic-ref", "--short", "-q", "HEAD")
	branch = strings.TrimSpace(branch)
	if branch == "" {
		branch = "HEAD"
	}
	var msg strings.Builder
	fmt.Fprintf(&msg, "Merge %s into %s\n\nCarried by legion-carry: %s is %s.\n", m.Target, branch, m.Target, m.Upstream)
	if len(conflicted) > 0 {
		msg.WriteString("\n# Conflicts:\n")
		for _, p := range conflicted {
			fmt.Fprintf(&msg, "#\t%s\n", refuse.Path(p))
		}
	}
	file, err := g.gitPath(ctx, "MERGE_MSG")
	if err != nil {
		return err
	}
	return os.WriteFile(file, []byte(msg.String()), 0o644)
}

func (g *gitCheckout) WriteTree(ctx context.Context, tree string) error {
	if err := g.checkout(ctx, tree); err != nil {
		return &refuse.Failure{What: "write the tree into the index and the work tree", Err: err, Next: g.undo()}
	}
	return nil
}

func (g *gitCheckout) WriteClean(ctx context.Context, m Merge, noCommit bool) error {
	if err := g.sameHead(ctx, m.Head); err != nil {
		return err
	}
	if err := g.checkout(ctx, m.Tree); err != nil {
		return &refuse.Failure{What: "write the merged tree into the index and the work tree", Err: err, Next: g.undo()}
	}
	if err := g.mergeState(ctx, m, nil); err != nil {
		return &refuse.Failure{What: "record the merge", Err: err, Next: g.undo()}
	}
	if noCommit {
		return nil
	}
	if _, err := g.git(ctx, "commit", "-q", "--no-edit"); err != nil {
		return &refuse.Failure{What: "commit the merge", Err: err,
			Next: fmt.Sprintf("the merge is staged: commit it with `git -C %s commit --no-edit`, or drop it with %s", g.quotedRoot(), g.undo())}
	}
	return nil
}

func (g *gitCheckout) WriteConflict(ctx context.Context, m Merge) error {
	paths := m.Paths()
	null := strings.Repeat("0", len(m.Head))
	var info bytes.Buffer
	for _, p := range paths {
		fmt.Fprintf(&info, "0 %s\t%s\x00", null, p)
	}
	for _, s := range m.Stages {
		var number int
		switch s.Number {
		case mergeTreeBaseStage:
			number = indexBaseStage
		case mergeTreeTargetStage:
			number = indexTheirsStage
		case mergeTreeBranchStage:
			number = indexOursStage
		default:
			return invalidMergeTreeStage(s.Number, s.Path)
		}
		fmt.Fprintf(&info, "%s %s %d\t%s\x00", s.Mode, s.OID, number, s.Path)
	}
	if err := g.sameHead(ctx, m.Head); err != nil {
		return err
	}
	upstreamEntries, err := g.repo.LsTree(ctx, m.Upstream)
	if err != nil {
		return err
	}
	changed, err := g.repo.DiffPaths(ctx, m.Upstream, m.Tree)
	if err != nil {
		return err
	}
	var edits []gitx.Edit
	for _, path := range changed {
		conflicted := false
		for _, conflict := range paths {
			conflicted = conflicted || conflict == path
		}
		if conflicted {
			continue
		}
		edit := gitx.Edit{Path: path, Delete: true}
		for _, entry := range upstreamEntries {
			if entry.Path == path {
				edit = gitx.Edit{Path: path, Mode: entry.Mode, OID: entry.OID}
			}
		}
		edits = append(edits, edit)
	}
	if m.Tree, err = g.repo.EditTree(ctx, m.Tree, edits); err != nil {
		return err
	}
	if err := g.checkout(ctx, m.Tree); err != nil {
		return &refuse.Failure{What: "write the merged tree into the index and the work tree", Err: err, Next: g.undo()}
	}
	if _, err := g.repo.Run(ctx, info.Bytes(), "update-index", "-z", "--index-info"); err != nil {
		return &refuse.Failure{What: "stage the conflicted paths", Err: err, Next: g.undo()}
	}
	if err := g.mergeState(ctx, m, paths); err != nil {
		return &refuse.Failure{What: "record the merge", Err: err, Next: g.undo()}
	}
	return nil
}

func (g *gitCheckout) Next(o Outcome, m Merge) string {
	root := g.quotedRoot()
	switch o {
	case Committed:
		return fmt.Sprintf("push the merge as you push the branch (`git -C %s push`)", root)
	case Staged:
		return fmt.Sprintf("the merge is staged: commit it with `git -C %s commit --no-edit`", root)
	case Conflicted:
		split, note := unsplitRecovery(m, root, false)
		var next strings.Builder
		fmt.Fprintf(&next, "in each file's markers the first side (<<<<<<<) is %s, the middle (|||||||) the merge base with the moves applied, and the last (>>>>>>>) your branch with the moves applied (in the index, stage 2 is your branch and stage 3 is %s)", m.Target, m.Target)
		if len(m.Repaired) > 0 {
			fmt.Fprintf(&next, "; at %s, whose patch conflict the carry repaired, stage 3 and the first side hold %s with the patch's change at each patched hunk where %s had your branch's line or already held the patch's change", refuse.Paths(m.Repaired), m.Target, m.Target)
		}
		if len(m.Companions) == 0 {
			fmt.Fprintf(&next, "; resolve the listed paths, `git -C %s add` each one, then `git -C %s commit --no-edit%s`%s", root, root, split, note)
		} else {
			remove := make([]string, 0, len(m.Companions))
			for _, c := range m.Companions {
				remove = append(remove, ShellQuoted(c.Path))
			}
			fmt.Fprintf(&next, "; each companion holds the original conflict of a patch (%s): there the first side and stage 3 hold the patch postimage, not %s, the middle and stage 1 the patch preimage, and the last side and stage 2 your branch's input; resolve any other listed paths and %s, `git -C %s add` each resolved path (`git -C %s rm` one you intend to delete), remove only the companions with `git -C %s rm -q -- %s`, then `git -C %s commit --no-edit%s`%s", companionSummary(m.Companions), m.Target, companionReconcile(m.Companions, ""), root, root, root, strings.Join(remove, " "), root, split, note)
		}
		fmt.Fprintf(&next, "; to drop the carry, `git -C %s merge --abort`", root)
		return next.String()
	case Applied:
		return fmt.Sprintf("review the moved files, then commit them with `git -C %s commit`", root)
	case ByHand:
		return fmt.Sprintf("merge %s by hand (`git -C %s merge %s`) and resolve the conflicts", m.Target, root, ShellQuoted(m.Target))
	}
	return ""
}
