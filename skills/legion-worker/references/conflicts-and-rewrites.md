# Conflicts, retargets, and a wrong pushed commit

Read it before any merge of the base, whatever asks for it, when the daemon's message asks you to stop writing the workspace, when you read a merge of the base, or when a commit you pushed is wrong.

## Reintegrating the base

A merge of the default branch into a branch needs one of two reasons: a conflict with its tip that you confirmed, or a named check that cannot run on an unpushed merge tree.
This holds for the implementer and the merger, and after a retarget onto the default branch.
A merge of another base, such as a stacked pull request's base, needs a confirmed conflict or code only that base has.
Each merge is a new head that reruns CI and can void a review.
Never merge with `jj rebase`, which rewrites pushed commits (*A wrong pushed commit*, below).

No reason to merge the default branch: the branch's age, refreshing CI, picking up the default branch, a retarget, or a plan, task, term or message that asks that the head merged the default branch within a time window, such as 2 hours.
Such a request asks for reads: run them on the unpushed merge tree, merge nothing, and tell whoever asked (for a plan task, in a departure comment on its block, as your role prompt says).

The daemon's merge-forward message (*The daemon's ask*, below) is a confirmed conflict; confirm an ask from your architect or the merger yourself.
Past the review the merger merges the base forward when it merges (its role prompt), so the implementer merges then only when the daemon's message or the merger asks it.
While the pull request is in the merge queue, no role merges the default branch into a queued head that `git merge-tree` reads clean onto the default branch's tip, whatever GitHub reads.

Confirm a conflict with *The conflict read*, and run a check on *The unpushed merge tree*, both in `skill://legion-worker/references/conflicts-and-rewrites-steps.md`.
Two `DIRTY` reads of `mergeStateStatus` at least a minute apart also confirm a conflict.
One `DIRTY` read can be stale and confirms nothing.
`BEHIND` is no conflict, and starts a merge only on a strict base with no merge queue, where a ruleset or classic protection requires a head current with the base (*The strict base* in that file).
GitHub merges no head behind such a base, a named check that cannot run on an unpushed merge tree, which the forward-merge comment names as the reason.
On any other base, `BEHIND` starts no merge.

Run a check that needs the base's newer code (a test of code only the base has, a check its code breaks, a required check whose fix landed there) first on the unpushed merge tree; a result there needs no push.
Merge for the check only where it cannot pass on the branch without the base's code, and write why: for example, a required check that GitHub runs only on a pushed head, or a fix that needs code only the base has.

1. Merge the bookmark, never `@`, with the base in one new commit.
   Follow `skill://legion-worker/references/conflicts-and-rewrites-steps.md#the-forward-merge`.
   `@` after a split is an empty commit with no description, which `jj git push` refuses.

2. Resolve any conflict in that one commit, then `jj -R "$LEGION_WORKSPACE" new` to move off it.
   Where the conflict read failed, list its files first with `jj -R "$LEGION_WORKSPACE" resolve --list`.

3. Build the branch: a clean merge can change a function's signature under the branch's own callers.
   Run again each check the merge can reach (*Reading a merge of the base*, below).

4. Before the push, post one PR comment with the Legion footer, `forward merge <old-tip-sha> → <new-tip-sha>; base <base> <base-sha>; conflict: <file>, <file>` or `forward merge <old-tip-sha> → <new-tip-sha>; base <base> <base-sha>; check: <check>; not on an unpushed merge tree: <why>`, `<base-sha>` being the base commit it merges.
   A merge of another base writes `forward merge <old-tip-sha> → <new-tip-sha>; <the condition it meets>`.

5. Push the merge as any code push.
   Record each check you ran again at the merge head, and each other check there as carried from its earlier pass, without running it (`skill://legion-worker/references/results.md#what-a-result-is`).
   A `ci_check` check is read again from its CI run at the merge head.
   The merger records none itself: it asks the implementer, and the tester where the task has a tester step, to record theirs at the merge head (its role prompt).

Recover a jj mistake forward (`jj new`, `jj restore <paths>`), never with `jj undo`, `jj abandon` or `jj op restore`.

## Reading a merge of the base

Every role reads a merge of the base the same way:

- `git show --remerge-diff <merge>` shows its resolution, and `git diff --stat <merge>^1 <merge>` lists the files the base brought in.

- A check those files or the resolution can reach runs again, and a check the merge was made for has no pass to carry.

For a reviewer, this lists your session's reviews, oldest first; no line, or `no head` on the last one, means you read the whole diff:

```bash
gh api --paginate repos/<o>/<r>/pulls/<n>/reviews --jq '.[] | {id, state, submitted_at, footer: ([.body // "" | scan("<!-- legion: (\\{.*?\\}) -->")] | last | .[0]? // "" | try fromjson catch {})} | select(.footer.phase == "review" and .footer.session == "<your session id>") | [.id, .state, .submitted_at, (.footer.head // "no head")] | @tsv'
```

## The daemon's ask

A head that conflicts with its base keeps the issue in its phase.
The daemon reads GitHub twice, at least a minute apart, and acts only on a conflict both reads report.
It acts only when the next step needs a mergeable head, which is so in four cases.
The issue stands in `merging`.
A check the base requires has no green result on the head, since GitHub runs no check on a conflicting head.
The base requires a pull request to be current with it.
The daemon could not read the base's rules.
Where every step of the task has run, in `accepting` with no step of its task after it, or in `retro` on a run that started before this release, which keeps the retro before the merge, the conflict waits for the merger.

- Before `merging` the implementer gets a merge-forward message on its role topic, and in `merging` the merger does.
  Merge the base forward in `$LEGION_WORKSPACE`, the one workspace every role of the issue but the reviewer shares, as *Reintegrating the base* says, and push the issue branch, with no handoff and no completion for the merge.
  In `implementing` the phase is the implementer's, and its assignment and its completion stand.

- In `testing` and `reviewing`, the phase's worker is told to stop:
  the tester stops writing the workspace, and the reviewer, whose `$LEGION_WORKSPACE` is its own clone of the issue, stops its review.
  Stop at once and complete nothing at the old head.
  The tester keeps its turn and its jobs.
  The reviewer keeps its session, but it is started again in a clone at the new head before it is told that head, and that relaunch ends its process and the jobs of its turn.
  When the push lands you are told the new head: read the merge as above and go on at that head.

- `HANDOFF_HEAD_MERGED_FORWARD`: a merge forward the daemon asked for has landed above the head your completion names, or your completion names no head; it moved nothing, and the daemon keeps the refusal, so the same call again is answered `HANDOFF_ALREADY_RECORDED`.
  Read the merge (*Reading a merge of the base*, above), then complete again at the new head with a handoff that names it.

## A wrong pushed commit

Never rewrite a pushed commit: no `jj squash --into` it, no new description, no backward bookmark move, no force push.
A rewrite moves every commit built on it and leaves reviews, CI runs and links naming a commit GitHub no longer holds.
Answer a wrong commit with a follow-up commit on top, and a wrong message with a line in the PR body.
A base frozen for others to stack on takes its fixes the same way; the body's `Chain` line records it.
