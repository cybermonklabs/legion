package vcs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/refuse"
)

// jjCheckout is a jj workspace, colocated or not. jj keeps no index, so the carry makes its
// commits from trees with git in jj's store and lets jj see them through refs under
// refs/heads/legion-carry/, which it deletes again (as jj bookmarks, then `jj git export`) on
// every way out. A conflict is left as jj's own first-class conflict, which jj git push refuses,
// never as marker text, which it would push.
type jjCheckout struct {
	root, target, head string
	repo               *gitx.Repo
	made               []string
}

func (j *jjCheckout) Root() string          { return j.root }
func (j *jjCheckout) Repo() *gitx.Repo      { return j.repo }
func (j *jjCheckout) DefaultTarget() string { return "main@origin" }

func (j *jjCheckout) jj(ctx context.Context, args ...string) (string, error) {
	return run(ctx, j.root, nil, "jj", append([]string{"-R", j.root, "--color=never", "--no-pager"}, args...)...)
}

// one runs a jj log template that names one value per line and returns the one line it printed.
func (j *jjCheckout) one(ctx context.Context, revset, template string) (string, error) {
	out, err := j.jj(ctx, "log", "--no-graph", "-r", revset, "-T", template+` ++ "\n"`)
	if err != nil {
		return "", err
	}
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(lines) != 1 || lines[0] == "" {
		return "", fmt.Errorf("jj revset %s names %d commits, not one", revset, len(lines))
	}
	return lines[0], nil
}

func (j *jjCheckout) quotedRoot() string { return shellQuoted(j.root) }

// Refuse refuses a working-copy commit with a conflict, one that is a merge already, one that
// holds changes of its own (jj keeps no uncommitted state: every change is in @, so a working
// copy nobody touched is an empty @), and a branch head with a conflict.
func (j *jjCheckout) Refuse(ctx context.Context) error {
	root := j.quotedRoot()
	state, err := j.one(ctx, "@", `conflict ++ " " ++ empty ++ " " ++ parents.len() ++ " " ++ parents.map(|c| c.commit_id()).join(",")`)
	if err != nil {
		return err
	}
	fields := strings.Fields(state)
	if len(fields) != 4 {
		return fmt.Errorf("jj answered %q for the working-copy commit's state", state)
	}
	conflict, empty, parents := fields[0] == "true", fields[1] == "true", strings.Split(fields[3], ",")
	switch {
	case conflict:
		return &refuse.Refusal{Kind: "conflicted-working-copy", Subject: j.root,
			Reason: "the working-copy commit @ holds a conflict, and the carry starts from an empty working copy on the branch",
			Next:   fmt.Sprintf("`jj -R %s resolve --list` names each conflict: resolve them, or drop them with `jj -R %s abandon @`, then run legion-carry again", root, root)}
	case len(parents) > 1:
		return &refuse.Refusal{Kind: "merge-in-progress", Subject: j.root,
			Reason: "the working-copy commit @ is a merge already, and the carry makes the merge itself",
			Next:   fmt.Sprintf("`jj -R %s abandon @`, then `jj -R %s new %s`, and run legion-carry again", root, root, short(parents[0]))}
	case !empty:
		changed, err := j.jj(ctx, "diff", "--summary", "-r", "@")
		if err != nil {
			return err
		}
		return &refuse.Refusal{Kind: "dirty-working-copy", Subject: j.root,
			Reason: "the working-copy commit @ holds changes of its own, and the carry starts from an empty working copy on the branch:\n" + strings.TrimRight(changed, "\n"),
			Next:   fmt.Sprintf("describe them with `jj -R %s describe -m <message>` and run `jj -R %s new`, then run legion-carry again", root, root)}
	}
	if headConflict, err := j.one(ctx, "@-", "conflict"); err != nil {
		return err
	} else if headConflict == "true" {
		return &refuse.Refusal{Kind: "conflicted-head", Subject: short(parents[0]),
			Reason: "the branch head @- holds a conflict, and its tree is not the branch's content",
			Next:   fmt.Sprintf("resolve it (`jj -R %s resolve --list -r @-`), then run legion-carry again", root)}
	}
	return nil
}

func (j *jjCheckout) Head(ctx context.Context) (string, error) {
	head, err := j.one(ctx, "@-", "commit_id")
	if err == nil {
		j.head = head
	}
	return head, err
}

func (j *jjCheckout) Heads(ctx context.Context, target string) (string, string, error) {
	if target == "" {
		target = j.DefaultTarget()
	}
	j.target = target
	head, err := j.Head(ctx)
	if err != nil {
		return "", "", err
	}
	upstream, err := j.one(ctx, target, "commit_id")
	if err != nil {
		next := "name a bookmark, tag or commit jj knows, and run legion-carry again"
		if strings.Contains(target, "@") {
			next = fmt.Sprintf("`jj -R %s git fetch`, then run legion-carry again", j.quotedRoot())
		}
		return "", "", &refuse.Refusal{Kind: "unknown-target", Subject: target, Reason: "it names no one commit jj knows: " + err.Error(), Next: next}
	}
	return head, upstream, nil
}

// identity is the person's jj identity as git's environment, for the commits the carry makes:
// the merge is theirs, as jj's own merge would be.
func (j *jjCheckout) identity(ctx context.Context) ([]string, error) {
	name, _ := j.jj(ctx, "config", "get", "user.name")
	email, _ := j.jj(ctx, "config", "get", "user.email")
	name, email = strings.TrimSpace(name), strings.TrimSpace(email)
	if name == "" || email == "" {
		return nil, &refuse.Refusal{Kind: "no-identity", Subject: j.root,
			Reason: "jj names no user.name or no user.email, and the carry's merge is made as the person's commit",
			Next:   fmt.Sprintf("`jj -R %s config set --user user.name '<name>'` and `jj -R %s config set --user user.email '<email>'`, then run legion-carry again", j.quotedRoot(), j.quotedRoot())}
	}
	return []string{"GIT_AUTHOR_NAME=" + name, "GIT_AUTHOR_EMAIL=" + email, "GIT_COMMITTER_NAME=" + name, "GIT_COMMITTER_EMAIL=" + email}, nil
}

var refCount atomic.Int64

// visible makes each commit visible to jj: a ref refs/heads/legion-carry/<pid>-<n> for it, then
// `jj git import`, which also makes a bookmark of each. cleanup deletes them.
func (j *jjCheckout) visible(ctx context.Context, commits ...string) error {
	for _, c := range commits {
		ref := fmt.Sprintf("refs/heads/legion-carry/%d-%d", os.Getpid(), refCount.Add(1))
		if _, err := j.repo.Run(ctx, nil, "update-ref", ref, c); err != nil {
			return err
		}
		j.made = append(j.made, ref)
	}
	_, err := j.jj(ctx, "git", "import")
	return err
}

// cleanup abandons the helper commits, deletes every bookmark the run made and exports that to
// git, which deletes the refs. It never deletes a ref with git and imports: jj would then abandon
// every commit only that ref reached, the branch and the target among them, and rebase @.
func (j *jjCheckout) cleanup(ctx context.Context, helpers []string) error {
	var errs []error
	if len(helpers) > 0 {
		if _, err := j.jj(ctx, append([]string{"abandon"}, helpers...)...); err != nil {
			errs = append(errs, err)
		}
	}
	if len(j.made) > 0 {
		listed, err := j.jj(ctx, "bookmark", "list", "-T", `name ++ "\n"`)
		if err != nil {
			errs = append(errs, err)
		}
		var names []string
		for name := range strings.Lines(listed) {
			name = strings.TrimSpace(name)
			if slices.Contains(j.made, "refs/heads/"+name) {
				names = append(names, name)
			}
		}
		if len(names) > 0 {
			if _, err := j.jj(ctx, append([]string{"bookmark", "delete"}, names...)...); err != nil {
				errs = append(errs, err)
			}
		}
		if _, err := j.jj(ctx, "git", "export"); err != nil {
			errs = append(errs, err)
		}
		var left []string
		for _, ref := range j.made {
			if in, err := j.repo.Exists(ctx, ref); err != nil {
				errs = append(errs, err)
			} else if in {
				left = append(left, ref)
			}
		}
		if len(left) > 0 {
			errs = append(errs, fmt.Errorf("the carry's refs are left after jj git export: %s (delete each with `jj -R %s bookmark delete <name>` and `jj -R %s git export`)", strings.Join(left, ", "), j.quotedRoot(), j.quotedRoot()))
		}
		j.made = nil
	}
	return errors.Join(errs...)
}

// leave is how to return the workspace after a failure once @ moved to the carry's merge: the
// carry began on an empty commit on the branch head.
func (j *jjCheckout) leave(merge string) string {
	return fmt.Sprintf("`jj -R %s abandon %s`, then `jj -R %s new %s`", j.quotedRoot(), short(merge), j.quotedRoot(), short(j.head))
}

func (j *jjCheckout) sameHead(ctx context.Context, head string) error {
	current, err := j.one(ctx, "@-", "commit_id")
	if err != nil {
		return err
	}
	if current != head {
		return fmt.Errorf("@- moved from %s to %s while the carry ran, so its merge is no longer of this branch; nothing was written", short(head), short(current))
	}
	j.head = head
	return nil
}

func (j *jjCheckout) message(upstream string) string {
	target := j.target
	if target == "" {
		target = short(upstream)
	}
	return fmt.Sprintf("Merge %s into the branch\n\nCarried by legion-carry: %s is %s.\n", target, target, upstream)
}

// WriteTree restores tree into the empty working-copy commit @, from a helper commit of it on
// the branch head.
func (j *jjCheckout) WriteTree(ctx context.Context, tree string) error {
	head, err := j.Head(ctx)
	if err != nil {
		return err
	}
	env, err := j.identity(ctx)
	if err != nil {
		return err
	}
	helper, err := j.repo.CommitTree(ctx, env, tree, []string{head}, "legion-carry: the applied tree\n")
	if err != nil {
		return err
	}
	if err := j.visible(ctx, helper); err != nil {
		return errors.Join(err, j.cleanup(ctx, nil))
	}
	if _, err := j.jj(ctx, "restore", "--from", helper, "--into", "@"); err != nil {
		return &refuse.Failure{What: "restore the tree into @", Err: errors.Join(err, j.cleanup(ctx, []string{helper})),
			Next: fmt.Sprintf("`jj -R %s restore --from @- --into @` empties @ again", j.quotedRoot())}
	}
	if err := j.cleanup(ctx, []string{helper}); err != nil {
		return &refuse.Failure{What: "remove the carry's helper commit and refs", Err: err, Next: "the tree is in @; remove what the error names"}
	}
	return nil
}

// WriteClean makes the merge with git commit-tree, parents [head, upstream], and puts the
// workspace on it: a new empty @ on the merge, or with noCommit the merge itself as @.
func (j *jjCheckout) WriteClean(ctx context.Context, tree, head, upstream string, noCommit bool) error {
	if err := j.sameHead(ctx, head); err != nil {
		return err
	}
	env, err := j.identity(ctx)
	if err != nil {
		return err
	}
	merge, err := j.repo.CommitTree(ctx, env, tree, []string{head, upstream}, j.message(upstream))
	if err != nil {
		return err
	}
	if err := j.visible(ctx, merge); err != nil {
		return errors.Join(err, j.cleanup(ctx, []string{merge}))
	}
	move := []string{"new", merge}
	if noCommit {
		move = []string{"edit", merge}
	}
	if _, err := j.jj(ctx, move...); err != nil {
		return &refuse.Failure{What: "move the workspace onto the merge", Err: errors.Join(err, j.cleanup(ctx, nil)), Next: j.leave(merge)}
	}
	if err := j.cleanup(ctx, nil); err != nil {
		return &refuse.Failure{What: "remove the carry's refs", Err: err, Next: "the merge is made; remove what the error names"}
	}
	return nil
}

// filesetPath is a jj fileset naming exactly one path from the workspace root.
func filesetPath(p string) string {
	return `root-file:"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(p) + `"`
}

// WriteConflict makes jj hold each path merge-tree left conflicted as jj's own conflict. Helper
// commits b (T(B)), h (T(H), parent b) and u (U's tree, parent b) are merged by `jj new h u`,
// which records each conflicted path as a conflict over T(B). The carry's merge, parents [H, U],
// is merge-tree's tree with each conflicted path taken from T(H), so no commit holding marker
// text exists at any point; @ moves onto it, and each conflicted path is restored from jj's
// merge, which carries the conflict into @. A path merge-tree left conflicted and jj merged clean
// is refused before @ moves.
func (j *jjCheckout) WriteConflict(ctx context.Context, c Conflict) error {
	if err := j.sameHead(ctx, c.Head); err != nil {
		return err
	}
	env, err := j.identity(ctx)
	if err != nil {
		return err
	}
	var paths []string
	for _, s := range c.Stages {
		if !slices.Contains(paths, s.Path) {
			paths = append(paths, s.Path)
		}
	}
	headEntries, err := j.repo.LsTree(ctx, c.HeadTree)
	if err != nil {
		return err
	}
	var edits []gitx.Edit
	for _, p := range paths {
		i := slices.IndexFunc(headEntries, func(e gitx.Entry) bool { return e.Path == p })
		if i < 0 {
			edits = append(edits, gitx.Edit{Path: p, Delete: true})
		} else {
			edits = append(edits, gitx.Edit{Path: p, Mode: headEntries[i].Mode, OID: headEntries[i].OID})
		}
	}
	mergeTree, err := j.repo.EditTree(ctx, c.Tree, edits)
	if err != nil {
		return err
	}
	upstreamTree, err := j.repo.Tree(ctx, c.Upstream)
	if err != nil {
		return err
	}
	b, err := j.repo.CommitTree(ctx, env, c.Base, nil, "legion-carry: the transformed merge base\n")
	if err != nil {
		return err
	}
	h, err := j.repo.CommitTree(ctx, env, c.HeadTree, []string{b}, "legion-carry: the transformed branch\n")
	if err != nil {
		return err
	}
	u, err := j.repo.CommitTree(ctx, env, upstreamTree, []string{b}, "legion-carry: the target\n")
	if err != nil {
		return err
	}
	merge, err := j.repo.CommitTree(ctx, env, mergeTree, []string{c.Head, c.Upstream}, j.message(c.Upstream))
	if err != nil {
		return err
	}
	helpers := []string{b, h, u}
	if err := j.visible(ctx, b, h, u, merge); err != nil {
		return errors.Join(err, j.cleanup(ctx, append(helpers, merge)))
	}
	if _, err := j.jj(ctx, "new", "--no-edit", h, u); err != nil {
		return errors.Join(err, j.cleanup(ctx, append(helpers, merge)))
	}
	jjMerge, err := j.one(ctx, "children("+h+") & children("+u+")", "commit_id")
	if err != nil {
		return errors.Join(err, j.cleanup(ctx, append(helpers, merge)))
	}
	helpers = append(helpers, jjMerge)
	listed, err := j.jj(ctx, "file", "list", "-r", jjMerge, "-T", `if(conflict, path ++ "\n")`)
	if err != nil {
		return errors.Join(err, j.cleanup(ctx, append(helpers, merge)))
	}
	jjConflicts := strings.Split(strings.TrimRight(listed, "\n"), "\n")
	var clean []string
	for _, p := range paths {
		if !slices.Contains(jjConflicts, p) {
			clean = append(clean, p)
		}
	}
	if len(clean) > 0 {
		if err := j.cleanup(ctx, append(helpers, merge)); err != nil {
			return err
		}
		return &refuse.Refusal{Kind: "jj-merges-clean", Subject: strings.Join(clean, ", "),
			Reason: "git's merge-tree left these paths conflicted and jj's merge of the same three sides merges them clean, so jj cannot hold the conflict git found",
			Next: fmt.Sprintf("carry this branch in a git worktree of the same store (`git --git-dir=%s worktree add <dir> %s`, then legion-carry there), resolve and commit there, and take that merge here with `jj -R %s new <merge commit>`",
				shellQuoted(j.repo.GitDir), short(c.Head), j.quotedRoot())}
	}
	if _, err := j.jj(ctx, "edit", merge); err != nil {
		return &refuse.Failure{What: "move the workspace onto the merge", Err: errors.Join(err, j.cleanup(ctx, helpers)), Next: j.leave(merge)}
	}
	restore := []string{"restore", "--from", jjMerge, "--into", "@"}
	for _, p := range paths {
		restore = append(restore, filesetPath(p))
	}
	if _, err := j.jj(ctx, restore...); err != nil {
		return &refuse.Failure{What: "carry jj's conflicts into @", Err: errors.Join(err, j.cleanup(ctx, helpers)), Next: j.leave(merge)}
	}
	if err := j.cleanup(ctx, helpers); err != nil {
		return &refuse.Failure{What: "remove the carry's helper commits and refs", Err: err, Next: "the conflicted merge is @; remove what the error names"}
	}
	conflicted, err := j.one(ctx, "@", "conflict")
	if err != nil || conflicted != "true" {
		return &refuse.Failure{What: "check that @ holds the conflict", Err: fmt.Errorf("jj reads @'s conflict as %q: %v", conflicted, err), Next: j.leave(merge)}
	}
	return nil
}

func (j *jjCheckout) Next(o Outcome, paths []string) string {
	root := j.quotedRoot()
	switch o {
	case Committed:
		return fmt.Sprintf("the merge is @-: point your bookmark at it (`jj -R %s bookmark set <bookmark> -r @-`) and push it (`jj -R %s git push --bookmark <bookmark>`)", root, root)
	case Staged:
		return fmt.Sprintf("the merge is @, the working-copy commit: change it as you need, then `jj -R %s new`, set your bookmark to it and push it", root)
	case Conflicted:
		quoted := make([]string, len(paths))
		for i, p := range paths {
			quoted[i] = strconv.Quote(p)
		}
		return fmt.Sprintf("@ is the merge, with jj conflicts in %s: resolve them (`jj -R %s resolve --list`), then `jj -R %s new`; nothing pushes until they are resolved. To drop the carry, `jj -R %s abandon @` and `jj -R %s new %s`",
			strings.Join(quoted, ", "), root, root, root, root, short(j.head))
	case Applied:
		return fmt.Sprintf("review the moved files in @, then `jj -R %s describe -m <message>` and `jj -R %s new`", root, root)
	}
	return ""
}
