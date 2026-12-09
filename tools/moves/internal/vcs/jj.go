package vcs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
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
	root      string
	repo      *gitx.Repo
	colocated bool
	made      []string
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

func (j *jjCheckout) quotedRoot() string { return ShellQuoted(j.root) }

func nulPaths(listed string) []string {
	var paths []string
	for path := range strings.SplitSeq(listed, "\x00") {
		if path != "" {
			paths = append(paths, path)
		}
	}
	return paths
}

func (j *jjCheckout) changed(ctx context.Context, rev string) ([]string, error) {
	listed, err := j.jj(ctx, "log", "--no-graph", "-r", rev, "-T", `diff.files().map(|entry| entry.path() ++ "\0").join("")`)
	if err != nil {
		return nil, err
	}
	return nulPaths(listed), nil
}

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
			Next:   fmt.Sprintf("`jj -R %s resolve --list` names each conflict: resolve them, or drop them with `jj -R %s abandon @`, then %s", root, root, refuse.Retry(ctx))}
	case len(parents) > 1:
		return &refuse.Refusal{Kind: "merge-in-progress", Subject: j.root,
			Reason: "the working-copy commit @ is a merge already, and the carry makes the merge itself",
			Next:   fmt.Sprintf("`jj -R %s abandon @`, then `jj -R %s new %s`, and %s", root, root, gitx.Short(parents[0]), refuse.Retry(ctx))}
	case !empty:
		changed, err := j.changed(ctx, "@")
		if err != nil {
			return err
		}
		return &refuse.Refusal{Kind: "dirty-working-copy", Subject: j.root,
			Reason: "the working-copy commit @ holds changes of its own, and the carry starts from an empty working copy on the branch:\n" + refuse.Paths(changed),
			Next:   fmt.Sprintf("describe them with `jj -R %s describe -m <message>` and run `jj -R %s new`, then %s", root, root, refuse.Retry(ctx))}
	}
	if headConflict, err := j.one(ctx, "@-", "conflict"); err != nil {
		return err
	} else if headConflict == "true" {
		return &refuse.Refusal{Kind: "conflicted-head", Subject: gitx.Short(parents[0]),
			Reason: "the branch head @- holds a conflict, and its tree is not the branch's content",
			Next:   fmt.Sprintf("resolve it (`jj -R %s resolve --list -r @-`), then %s", root, refuse.Retry(ctx))}
	}
	return nil
}

func (j *jjCheckout) Head(ctx context.Context) (string, error) {
	return j.one(ctx, "@-", "commit_id")
}

func (j *jjCheckout) Heads(ctx context.Context, target string) (string, string, error) {
	head, err := j.Head(ctx)
	if err != nil {
		return "", "", err
	}
	upstream, err := j.one(ctx, target, "commit_id")
	if err != nil {
		next := "name a bookmark, tag or commit jj knows, and " + refuse.Retry(ctx)
		if strings.Contains(target, "@") {
			next = fmt.Sprintf("`jj -R %s git fetch`, then %s", j.quotedRoot(), refuse.Retry(ctx))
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
			Next:   fmt.Sprintf("`jj -R %s config set --user user.name '<name>'` and `jj -R %s config set --user user.email '<email>'`, then %s", j.quotedRoot(), j.quotedRoot(), refuse.Retry(ctx))}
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
// every commit only that ref reached, the branch and the target among them, and rebase @. The
// helpers are the carry's own commits, so their abandon ignores the person's immutable_heads():
// a configuration that makes every commit without a session's trailer immutable covers them.
func (j *jjCheckout) cleanup(ctx context.Context, helpers []string) error {
	var errs []error
	if len(helpers) > 0 {
		if _, err := j.jj(ctx, append([]string{"abandon", "--ignore-immutable"}, helpers...)...); err != nil {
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
			errs = append(errs, fmt.Errorf("the carry's refs are left after jj git export: %s", strings.Join(left, ", ")))
		}
		j.made = nil
	}
	return errors.Join(errs...)
}

// failed is an error after the carry's first write into the workspace (a ref, an import, a
// commit jj sees): it removes what the carry made, commits among them, and returns a Failure
// (exit 3) whose Next names what is left and how to remove it, never an exit that says nothing
// was written.
func (j *jjCheckout) failed(ctx context.Context, what string, err error, commits []string) error {
	made := slices.Clone(j.made)
	cleanupErr := j.cleanup(ctx, commits)
	next := "the carry removed the commits and refs it made, and nothing else in the workspace changed: fix the cause above and " + refuse.Retry(ctx)
	if cleanupErr != nil {
		root := j.quotedRoot()
		var names []string
		for _, ref := range made {
			names = append(names, strings.TrimPrefix(ref, "refs/heads/"))
		}
		next = fmt.Sprintf("remove what the carry made: `jj -R %s abandon --ignore-immutable %s`, `jj -R %s bookmark delete %s` and `jj -R %s git export`, then %s",
			root, strings.Join(commits, " "), root, strings.Join(names, " "), root, refuse.Retry(ctx))
	}
	return &refuse.Failure{What: what, Err: errors.Join(err, cleanupErr), Next: next}
}

// leave is how to return the workspace after a failure once @ moved to the carry's merge: the
// carry began on an empty commit on the branch head. The merge is the carry's own commit, so its
// abandon ignores the person's immutable_heads().
func (j *jjCheckout) leave(merge, head string) string {
	return fmt.Sprintf("`jj -R %s abandon --ignore-immutable %s`, then `jj -R %s new %s`", j.quotedRoot(), gitx.Short(merge), j.quotedRoot(), gitx.Short(head))
}

func (j *jjCheckout) sameHead(ctx context.Context, head string) error {
	current, err := j.Head(ctx)
	if err != nil {
		return err
	}
	if current != head {
		return fmt.Errorf("@- moved from %s to %s while the carry ran, so its merge is no longer of this branch; nothing was written", gitx.Short(head), gitx.Short(current))
	}
	return nil
}

// message is the description of m's merge commit.
func message(m Merge) string {
	return fmt.Sprintf("Merge %s into the branch\n\nCarried by legion-carry: %s is %s.\n", m.Target, m.Target, m.Upstream)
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
		return j.failed(ctx, "show the applied tree to jj", err, []string{helper})
	}
	if _, err := j.jj(ctx, "restore", "--from", helper, "--into", "@"); err != nil {
		return j.failed(ctx, "restore the tree into @", err, []string{helper})
	}
	if err := j.cleanup(ctx, []string{helper}); err != nil {
		return &refuse.Failure{What: "remove the carry's helper commit and refs", Err: err,
			Next: fmt.Sprintf("the tree is in @; remove the helper with `jj -R %s abandon --ignore-immutable %s`, and each bookmark the error names with `jj -R %s bookmark delete <name>` and `jj -R %s git export`", j.quotedRoot(), helper, j.quotedRoot(), j.quotedRoot())}
	}
	return nil
}

// WriteClean makes m's merge with git commit-tree, parents [m.Head, m.Upstream], and puts the
// workspace on it: a new empty @ on the merge, or with noCommit the merge itself as @.
func (j *jjCheckout) WriteClean(ctx context.Context, m Merge, noCommit bool) error {
	if err := j.sameHead(ctx, m.Head); err != nil {
		return err
	}
	env, err := j.identity(ctx)
	if err != nil {
		return err
	}
	merge, err := j.repo.CommitTree(ctx, env, m.Tree, []string{m.Head, m.Upstream}, message(m))
	if err != nil {
		return err
	}
	if err := j.visible(ctx, merge); err != nil {
		return j.failed(ctx, "show the merge to jj", err, []string{merge})
	}
	// The merge is the carry's own commit: editing it ignores the person's immutable_heads().
	move := []string{"new", merge}
	if noCommit {
		move = []string{"edit", "--ignore-immutable", merge}
	}
	if _, err := j.jj(ctx, move...); err != nil {
		return j.failed(ctx, "move the workspace onto the merge", err, []string{merge})
	}
	if err := j.cleanup(ctx, nil); err != nil {
		return &refuse.Failure{What: "remove the carry's refs", Err: err,
			Next: fmt.Sprintf("the merge is made; remove each bookmark the error names with `jj -R %s bookmark delete <name>` and `jj -R %s git export`", j.quotedRoot(), j.quotedRoot())}
	}
	return nil
}

// filesetPath is a jj fileset naming exactly one path from the workspace root.
func filesetPath(p string) string {
	return `root-file:"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(p) + `"`
}

// WriteConflict makes jj hold exactly the paths merge-tree left conflicted, and lets jj's merge
// decide no path's content. jj merges helper commits holding conflictTrees: b the base, h the
// branch (parent b) and u the target (parent b). Where that merge comes out clean on a conflicted
// path, a second round rebuilds the base with that path at a sentinel, so jj records the conflict.
// The carry's merge, parents [H, U], is m.Tree with each conflicted path at the branch's
// version, so no commit holding marker text exists at any point; @ moves onto it, each conflicted
// path is restored from jj's merge, which carries the conflict into @, and @'s conflicted paths
// must then be exactly merge-tree's.
func (j *jjCheckout) WriteConflict(ctx context.Context, m Merge) error {
	if err := j.sameHead(ctx, m.Head); err != nil {
		return err
	}
	env, err := j.identity(ctx)
	if err != nil {
		return err
	}
	paths := m.Paths()
	base, branch, target, err := conflictTrees(ctx, j.repo, m, nil)
	if err != nil {
		return err
	}
	merge, err := j.repo.CommitTree(ctx, env, branch, []string{m.Head, m.Upstream}, message(m))
	if err != nil {
		return err
	}
	if err := j.visible(ctx, merge); err != nil {
		return j.failed(ctx, "show the merge to jj", err, []string{merge})
	}
	jjMerge, helpers, err := j.mergeSides(ctx, env, m, base, branch, target)
	var clean []string
	if err == nil {
		clean, err = j.mergedClean(ctx, jjMerge, paths)
	}
	if err == nil && len(clean) > 0 {
		if base, err = conflictTree(ctx, j.repo, m, mergeTreeBaseStage, clean); err == nil {
			var made []string
			jjMerge, made, err = j.mergeSides(ctx, env, m, base, branch, target)
			helpers = append(helpers, made...)
		}
		if err == nil {
			clean, err = j.mergedClean(ctx, jjMerge, paths)
		}
	}
	if err == nil && len(clean) > 0 {
		err = fmt.Errorf("jj merges %s clean even over a base that differs from both sides, so it cannot hold the conflict git found there: carry this branch in a git checkout of the same store", refuse.Paths(clean))
	}
	if err != nil {
		return j.failed(ctx, "hold merge-tree's conflicts in jj", err, append(helpers, merge))
	}
	// The merge is the carry's own commit: editing it, and restoring into it as @, ignore the
	// person's immutable_heads().
	if _, err := j.jj(ctx, "edit", "--ignore-immutable", merge); err != nil {
		return j.failed(ctx, "move the workspace onto the merge", err, append(helpers, merge))
	}
	restore := []string{"restore", "--ignore-immutable", "--from", jjMerge, "--into", "@"}
	for _, p := range paths {
		restore = append(restore, filesetPath(p))
	}
	if _, err := j.jj(ctx, restore...); err != nil {
		return &refuse.Failure{What: "carry jj's conflicts into @", Err: errors.Join(err, j.cleanup(ctx, helpers)), Next: j.leave(merge, m.Head)}
	}
	if err := j.cleanup(ctx, helpers); err != nil {
		return &refuse.Failure{What: "remove the carry's helper commits and refs", Err: err,
			Next: fmt.Sprintf("the conflicted merge is @; remove the helpers with `jj -R %s abandon --ignore-immutable %s`, and each bookmark the error names with `jj -R %s bookmark delete <name>` and `jj -R %s git export`", j.quotedRoot(), strings.Join(helpers, " "), j.quotedRoot(), j.quotedRoot())}
	}
	held, err := j.conflicted(ctx, "@")
	if want := slices.Sorted(slices.Values(paths)); err != nil || !slices.Equal(held, want) {
		return &refuse.Failure{What: "check that @ holds exactly merge-tree's conflicts", Err: fmt.Errorf("@ holds jj conflicts at %s and merge-tree conflicted at %s: %v", refuse.Paths(held), refuse.Paths(want), err), Next: j.leave(merge, m.Head)}
	}
	return nil
}

// mergeSides commits the trees base, branch (on base) and target (on base), shows them to jj and
// has jj merge the branch and target commits. It returns jj's merge and every commit it made that
// jj sees, jj's merge among them, also on an error, for the caller's cleanup.
func (j *jjCheckout) mergeSides(ctx context.Context, env []string, m Merge, base, branch, target string) (string, []string, error) {
	b, err := j.repo.CommitTree(ctx, env, base, nil, "legion-carry: the merge base with the moves applied\n")
	if err != nil {
		return "", nil, err
	}
	h, err := j.repo.CommitTree(ctx, env, branch, []string{b}, branchLabel+"\n")
	if err != nil {
		return "", nil, err
	}
	u, err := j.repo.CommitTree(ctx, env, target, []string{b}, targetLabel(m)+"\n")
	if err != nil {
		return "", nil, err
	}
	made := []string{b, h, u}
	if err := j.visible(ctx, made...); err != nil {
		return "", made, err
	}
	if _, err := j.jj(ctx, "new", "--no-edit", h, u); err != nil {
		return "", made, err
	}
	jjMerge, err := j.one(ctx, "children("+h+") & children("+u+")", "commit_id")
	if err != nil {
		return "", made, err
	}
	return jjMerge, append(made, jjMerge), nil
}

// mergedClean lists the paths of paths that jj's merge jjMerge does not hold conflicted.
func (j *jjCheckout) mergedClean(ctx context.Context, jjMerge string, paths []string) ([]string, error) {
	conflicts, err := j.conflicted(ctx, jjMerge)
	if err != nil {
		return nil, err
	}
	var clean []string
	for _, p := range paths {
		if !slices.Contains(conflicts, p) {
			clean = append(clean, p)
		}
	}
	return clean, nil
}

// conflicted lists the paths jj holds conflicted in revision rev, sorted.
func (j *jjCheckout) conflicted(ctx context.Context, rev string) ([]string, error) {
	listed, err := j.jj(ctx, "file", "list", "-r", rev, "-T", `if(conflict, path ++ "\0")`)
	if err != nil {
		return nil, err
	}
	paths := nulPaths(listed)
	slices.Sort(paths)
	return paths, nil
}

func (j *jjCheckout) Next(o Outcome, m Merge) string {
	root := j.quotedRoot()
	switch o {
	case Committed:
		return fmt.Sprintf("the merge is @-: point your bookmark at it (`jj -R %s bookmark set <bookmark> -r @-`) and push it (`jj -R %s git push --bookmark <bookmark>`)", root, root)
	case Staged:
		return fmt.Sprintf("the merge is @, the working-copy commit: change it as you need, then `jj -R %s new`, set your bookmark to it and push it", root)
	case Conflicted:
		var split strings.Builder
		for _, id := range m.Unsplit {
			fmt.Fprintf(&split, " && legion-carry -C %s apply %s && jj -R %s describe -m 'legion-carry apply %s' && jj -R %s new", root, id, root, id, root)
		}
		var next strings.Builder
		fmt.Fprintf(&next, "@ is the merge, with jj conflicts in %s; in jj's markers the target is the side labelled %q, and your branch with the moves applied is the side labelled %q or with @'s own description %q (restore destination); jj picks per conflict which side it shows as the +++++++ snapshot and which as the %%%%%%%%%%%%%% diff; `jj -R %s resolve --tool :ours <path>` takes your branch's version and `--tool :theirs` the target's, or edit the markers",
			refuse.Paths(m.Paths()), targetLabel(m), branchLabel, mergeTitle(m), root)
		if len(m.Repaired) > 0 {
			fmt.Fprintf(&next, "; at %s, whose patch conflict the carry repaired, the side labelled %q holds the target with the patch's change at each patched hunk where the target had your branch's line or already held the patch's change", refuse.Paths(m.Repaired), targetLabel(m))
		}
		if len(m.Companions) > 0 {
			remove := make([]string, 0, len(m.Companions))
			for _, c := range m.Companions {
				remove = append(remove, ShellQuoted(filepath.Join(j.root, c.Path)))
			}
			fmt.Fprintf(&next, "; each companion holds the original conflict of a patch (%s): there the side labelled %q is the patch postimage, not the target, so `--tool :theirs` takes the patch postimage, the base is the patch preimage, and your branch's side is your branch's input; %s, then remove only the companions (`rm -- %s`) and describe the merge (`jj -R %s describe -m <message>`)",
				companionSummary(m.Companions), targetLabel(m), companionReconcile(m.Companions, " in @"), strings.Join(remove, " "), root)
		}
		fmt.Fprintf(&next, "; `jj -R %s resolve --list` lists what is left, then `jj -R %s new%s`%s; nothing pushes until they are resolved. To drop the carry, `jj -R %s abandon --ignore-immutable @` and `jj -R %s new %s`", root, root, split.String(), unsplitNote(m), root, root, gitx.Short(m.Head))
		return next.String()
	case Applied:
		return fmt.Sprintf("review the moved files in @, then `jj -R %s describe -m <message>` and `jj -R %s new`", root, root)
	case ByHand:
		return fmt.Sprintf("merge %s by hand (`jj -R %s new %s %s`) and resolve the conflicts", m.Target, root, gitx.Short(m.Head), ShellQuoted(m.Target))
	}
	return ""
}

// branchLabel describes the helper commit holding the branch's side of each conflict. jj labels
// that side with it, or, for some conflicts restored into @, with @'s own description.
const branchLabel = "legion-carry: your branch with the moves applied"

// targetLabel describes the helper commit holding the target's side: jj keeps it as that side's
// label in the markers of the conflict restored into @.
func targetLabel(m Merge) string {
	return "legion-carry: the target, " + m.Target
}

// mergeTitle is the first line of m's merge commit's description.
func mergeTitle(m Merge) string {
	title, _, _ := strings.Cut(message(m), "\n")
	return title
}
