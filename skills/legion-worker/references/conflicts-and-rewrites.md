# Conflicts, retargets, and a wrong pushed commit

Read it when GitHub reports the pull request `CONFLICTING`, the daemon's merge-forward message asks you to merge the base forward or to stop writing the workspace, your own architect asks you to resolve a conflict another tree reported, the change needs something only the base has, the pull request is retargeted, you read a merge of the base, or a commit you pushed is wrong.

## Reintegrating the base

A merge of the base, its conflict resolution included, keeps the issue in its phase, starts no tester or reviewer step, moves no work back and makes no `dequeuePullRequest`: where its push takes a queued entry out, the merger enqueues the new head once its required reviews and checks pass.
Push a merge of the base only for one of these triggers:

- A conflict that `git merge-tree` of the head onto the base's tip shows. For a head that is not in the merge queue, two `DIRTY` reads a minute apart show it too, as the daemon's merge-forward message does (`skill://legion-worker/references/conflicts-and-rewrites-steps.md#confirming-a-conflict`).

- A named check that needs the base's newer code and cannot pass on a scratch merge (`skill://legion-worker/references/conflicts-and-rewrites-steps.md#a-scratch-merge`).

- A `BEHIND` head on a strict base (strict required status checks) with no merge queue, once the head is approved.

A `BEHIND` state, a retarget, the branch's age or a time window alone starts no merge, and no merge goes into a queued head that merges cleanly.
In `implementing` the implementer merges for a trigger.
In another phase it merges only for the daemon's merge-forward message, or when the merger or, in `reviewing`, its architect asks, naming the trigger.
In `merging` the merger merges for its own trigger (its role prompt, "A head that conflicts with its base").
Never merge to refresh CI or pick up newer base code: each merge is a new head that reruns CI.
Never with `jj rebase`, which rewrites pushed commits (*A wrong pushed commit*, below).

1. Merge the bookmark, never `@`, with the base in one new commit.
   First fetch the base and read the base's own agent guide from the fetched base, not from your checkout: `AGENTS.md`, or `CLAUDE.md` where the base has none.
   Where that guide names a forward-merge procedure, follow it; else make the plain merge.
   Follow `skill://legion-worker/references/conflicts-and-rewrites-steps.md#the-forward-merge`.
   `@` after a split is an empty commit with no description, which `jj git push` refuses.

2. Resolve any conflict in that one commit, then `jj -R "$LEGION_WORKSPACE" new` to move off it.

3. Before the push, post one PR comment with the Legion footer: `forward merge <old-tip-sha> → <new-tip-sha> onto <base-sha>; <the trigger>`.
   Name the conflict's files, the two reads, or the check.

4. Push the merge as any code push and build the branch: a clean merge can change a function's signature under the branch's own callers.
   Run again each check the merge can reach (*Reading a merge of the base*, below), and record each other check again at the merge head as carried from its earlier pass, without running it (`skill://legion-worker/references/results.md#what-a-result-is`).
   A `ci_check` check is read again from its CI run at the merge head.
   The role that made the merge records these, the merger in its own step, and asks no other role for a result or a round.

After a retarget, run the checks that need the new base's code on a scratch merge, and record each result at the head with that base commit.
Recover a jj mistake forward (`jj new`, `jj restore <paths>`), never with `jj undo`, `jj abandon` or `jj op restore`.

## Reading a merge of the base

Every role reads a merge of the base the same way:

- `git show --remerge-diff <merge>` shows its resolution, and `git diff --stat <merge>^1 <merge>` lists the files the base brought in.

- A check those files or the resolution can reach runs again, and a check the merge was made for has no pass to carry.

- An approval carries to the merge head by itself only where one parent is the approved head, the other is on the base, and the remerge diff is empty.
  Else the role that holds the phase reads the remerge diff at the merge head: that read is its approval, not a new round.
  The repository's required reviews and checks still apply.

For a reviewer, this lists your session's reviews, oldest first; no line, or `no head` on the last one, means you read the whole diff:

```bash
gh api --paginate repos/<o>/<r>/pulls/<n>/reviews --jq '.[] | {id, state, submitted_at, footer: ([.body // "" | scan("<!-- legion: (\\{.*?\\}) -->")] | last | .[0]? // "" | try fromjson catch {})} | select(.footer.phase == "review" and .footer.session == "<your session id>") | [.id, .state, .submitted_at, (.footer.head // "no head")] | @tsv'
```

## The daemon's ask

A head that conflicts with its base keeps the issue in its phase.
The daemon reads GitHub twice, at least a minute apart, and acts only on a conflict both reads report.
It acts only when the next step needs a mergeable head, which is so in four cases.
The issue stands in `merging`.
A check the base requires has no green result on the head once the head's checks end: while a check of the head still runs, the daemon waits, since a merge pushed then would cancel that run, and the ask names each required check with no pass.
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
