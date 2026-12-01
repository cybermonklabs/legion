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
	colocated          bool
	made               []string
}

func (j *jjCheckout) Root() string          { return j.root }
func (j *jjCheckout) Repo() *gitx.Repo      { return j.repo }
func (j *jjCheckout) DefaultTarget() string { return "main@origin" }

func (j *jjCheckout) jj(ctx context.Context, args ...string) (string, error) {
	return run(ctx, j.root, "jj", append([]string{"-R", j.root, "--color=never", "--no-pager"}, args...)...)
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

// Refuse refuses, in a colocated workspace, a git operation in progress, checked before any jj
// command that loads the workspace (jj's own snapshot can clear git's rebase state); then a
// working-copy commit with a conflict, one that is a merge already, one that holds changes of its
// own (jj keeps no uncommitted state: every change is in @, so a working copy nobody touched is an
// empty @), and a branch head with a conflict.
func (j *jjCheckout) Refuse(ctx context.Context) error {
	if j.colocated {
		if err := (&gitCheckout{root: j.root, repo: j.repo}).inProgress(ctx); err != nil {
			return err
		}
	}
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

// WriteConflict makes jj hold each path merge-tree left conflicted. Helper commits b, h (parent
// b) and u (parent b) hold merge-tree's tree with each conflicted path at its stage-1, stage-3 and
// stage-2 version (absent where merge-tree reported none): git's own three versions at the path
// git put the conflict, which a rename can make a path the base or a side never held. `jj new h u`
// merges them. The carry's merge, parents [H, U], is merge-tree's tree with each conflicted path
// at the branch's version, so no commit holding marker text exists at any point; @ moves onto it,
// and each conflicted path is restored from jj's merge: a jj conflict where jj conflicts too, and
// jj's merged content where it does not.
//
// A path jj merges clean that no move reads or writes is the ordinary merge there, and takes jj's
// merge, as `jj new H U` would. One that a move reads or writes is refused before @ moves: jj cannot hold the
// conflict git found inside a move. Where jj merges every path clean, the merge is written as
// WriteClean writes it: a new empty @ on it, or with c.NoCommit the merge itself as @.
func (j *jjCheckout) WriteConflict(ctx context.Context, c Conflict) ([]string, error) {
	if err := j.sameHead(ctx, c.Head); err != nil {
		return nil, err
	}
	env, err := j.identity(ctx)
	if err != nil {
		return nil, err
	}
	var paths []string
	versions := map[string]*[3]*gitx.Stage{}
	for i := range c.Stages {
		s := &c.Stages[i]
		if versions[s.Path] == nil {
			versions[s.Path] = &[3]*gitx.Stage{}
			paths = append(paths, s.Path)
		}
		versions[s.Path][s.Number-1] = s
	}
	// treeAt is merge-tree's tree with each conflicted path at its version of stage n.
	treeAt := func(n int) (string, error) {
		var edits []gitx.Edit
		for _, p := range paths {
			if s := versions[p][n-1]; s != nil {
				edits = append(edits, gitx.Edit{Path: p, Mode: s.Mode, OID: s.OID})
			} else {
				edits = append(edits, gitx.Edit{Path: p, Delete: true})
			}
		}
		return j.repo.EditTree(ctx, c.Tree, edits)
	}
	var trees [3]string
	for n := 1; n <= 3; n++ {
		if trees[n-1], err = treeAt(n); err != nil {
			return nil, err
		}
	}
	b, err := j.repo.CommitTree(ctx, env, trees[0], nil, "legion-carry: the merge base with the moves applied\n")
	if err != nil {
		return nil, err
	}
	h, err := j.repo.CommitTree(ctx, env, trees[2], []string{b}, branchLabel+"\n")
	if err != nil {
		return nil, err
	}
	u, err := j.repo.CommitTree(ctx, env, trees[1], []string{b}, j.targetLabel()+"\n")
	if err != nil {
		return nil, err
	}
	merge, err := j.repo.CommitTree(ctx, env, trees[2], []string{c.Head, c.Upstream}, j.message(c.Upstream))
	if err != nil {
		return nil, err
	}
	helpers := []string{b, h, u}
	if err := j.visible(ctx, b, h, u, merge); err != nil {
		return nil, errors.Join(err, j.cleanup(ctx, append(helpers, merge)))
	}
	if _, err := j.jj(ctx, "new", "--no-edit", h, u); err != nil {
		return nil, errors.Join(err, j.cleanup(ctx, append(helpers, merge)))
	}
	jjMerge, err := j.one(ctx, "children("+h+") & children("+u+")", "commit_id")
	if err != nil {
		return nil, errors.Join(err, j.cleanup(ctx, append(helpers, merge)))
	}
	helpers = append(helpers, jjMerge)
	listed, err := j.jj(ctx, "file", "list", "-r", jjMerge, "-T", `if(conflict, path ++ "\n")`)
	if err != nil {
		return nil, errors.Join(err, j.cleanup(ctx, append(helpers, merge)))
	}
	jjConflicts := strings.Split(strings.TrimRight(listed, "\n"), "\n")
	var remaining, refused []string
	for _, p := range paths {
		switch {
		case slices.Contains(jjConflicts, p):
			remaining = append(remaining, p)
		case c.Moved != nil && c.Moved(p):
			refused = append(refused, p)
		}
	}
	if len(refused) > 0 {
		if err := j.cleanup(ctx, append(helpers, merge)); err != nil {
			return nil, err
		}
		return nil, &refuse.Refusal{Kind: "jj-merges-clean", Subject: strings.Join(refused, ", "),
			Reason: "a move reads or writes these paths, git's merge-tree left them conflicted and jj's merge of the same three versions merges them clean, so jj cannot hold the conflict git found inside the move",
			Next: fmt.Sprintf("carry this branch in a git worktree outside this workspace: "+
				"`git --git-dir=%[1]s worktree add -b legion-carry-merge <dir> %[2]s`, then `legion-carry -C <dir> %[3]s`; "+
				"resolve the conflicts it leaves, `git -C <dir> add` each path and `git -C <dir> commit --no-edit`; "+
				"then `git --git-dir=%[1]s worktree remove <dir>`, `jj -R %[4]s git import`, `jj -R %[4]s new legion-carry-merge`, "+
				"`jj -R %[4]s bookmark delete legion-carry-merge` and `jj -R %[4]s git export`",
				shellQuoted(j.repo.GitDir), c.Head, c.Upstream, j.quotedRoot())}
	}
	if _, err := j.jj(ctx, "edit", merge); err != nil {
		return nil, &refuse.Failure{What: "move the workspace onto the merge", Err: errors.Join(err, j.cleanup(ctx, helpers)), Next: j.leave(merge)}
	}
	restore := []string{"restore", "--from", jjMerge, "--into", "@"}
	for _, p := range paths {
		restore = append(restore, filesetPath(p))
	}
	if _, err := j.jj(ctx, restore...); err != nil {
		return nil, &refuse.Failure{What: "carry jj's merge of the conflicted paths into @", Err: errors.Join(err, j.cleanup(ctx, helpers)), Next: j.leave(merge)}
	}
	if err := j.cleanup(ctx, helpers); err != nil {
		return nil, &refuse.Failure{What: "remove the carry's helper commits and refs", Err: err, Next: "the merge is @; remove what the error names"}
	}
	conflicted, err := j.one(ctx, "@", "conflict")
	if want := strconv.FormatBool(len(remaining) > 0); err != nil || conflicted != want {
		return nil, &refuse.Failure{What: "check @'s conflict state", Err: fmt.Errorf("jj reads @'s conflict as %q (%v), and %d path(s) were left conflicted", conflicted, err, len(remaining)), Next: j.leave(merge)}
	}
	if len(remaining) == 0 && !c.NoCommit {
		if _, err := j.jj(ctx, "new"); err != nil {
			return nil, &refuse.Failure{What: "start a new empty @ on the merge", Err: err, Next: fmt.Sprintf("the merge is @: run `jj -R %s new`", j.quotedRoot())}
		}
	}
	return remaining, nil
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
		return fmt.Sprintf("@ is the merge, with jj conflicts in %s; in jj's markers the side labelled %q is the target and the other side is your branch with the moves applied; resolve them (`jj -R %s resolve --list`), then `jj -R %s new`; nothing pushes until they are resolved. To drop the carry, `jj -R %s abandon @` and `jj -R %s new %s`",
			strings.Join(quoted, ", "), j.targetLabel(), root, root, root, root, short(j.head))
	case Applied:
		return fmt.Sprintf("review the moved files in @, then `jj -R %s describe -m <message>` and `jj -R %s new`", root, root)
	}
	return ""
}

// branchLabel describes the helper commit holding the branch's side of each conflict. Once the
// conflict is restored into @, jj labels that side by @'s own description instead.
const branchLabel = "legion-carry: your branch with the moves applied"

// targetLabel describes the helper commit holding the target's side: jj keeps it as that side's
// label in the markers of the conflict restored into @.
func (j *jjCheckout) targetLabel() string {
	return "legion-carry: the target, " + j.target
}
