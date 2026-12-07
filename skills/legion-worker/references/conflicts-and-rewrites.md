# Conflicts, retargets, and a wrong pushed commit

Read it when GitHub reports the pull request `CONFLICTING`, a merge-forward message asks you to merge the base forward or to stop writing the workspace, your architect asks you to resolve a conflict another tree reported, the change needs something only the base has, the pull request is retargeted, you read a merge of the base, or a pushed commit is wrong.

## Reintegrating the base

The implementer merges the base into the issue branch only for a conflict GitHub reports, code only the base has that the change or a check needs, a retarget, or a base rule requiring a current head.
The daemon's merge-forward message (*The daemon's ask*, below) or the architect's ask about another tree's reported conflict names such a need.
In `reviewing` or `accepting` alone, the architect's merge request on the implementer's role topic links its record of the base commit and one of two facts: a base rule requiring a current head while GitHub reads the head `BEHIND`, or a retarget lacking the stacked-on issue's merge commit.
For it, merge once, push, and name that fact and base commit in step 4's comment; wait for no acknowledgment, and restart no phase.
In `merging` the merger owns the merge, so the implementer merges then only for an outstanding daemon request or the merger's ask.
Never to refresh CI or pick up the default branch: each merge is a new head that reruns CI and can void a review.
A head behind its base needs no merge without such a need.
A queue entry, re-entry or jump by itself asks for no fresh merge of the base.
Never with `jj rebase`, which rewrites pushed commits (*A wrong pushed commit*, below).

1. Merge the bookmark, never `@`, with the base in one new commit.
   Follow `skill://legion-worker/references/conflicts-and-rewrites-steps.md#the-forward-merge`.
   `@` after a split is an empty commit with no description, which `jj git push` refuses.

2. Resolve any conflict in that one commit, then `jj -R "$LEGION_WORKSPACE" new` to move off it.

3. Push the merge as any code push and build the branch: a clean merge can change a function's signature under the branch's own callers.
   Run affected checks again as *Reading a merge of the base*, below, says, each with its negative control where you record its result.
   Record each unaffected pass at the merge head as carried, naming its earlier head and why it still holds (`skill://legion-worker/references/results.md#what-a-result-is`).
   A `ci_check` check is read again from its CI run at the merge head.
   The merger records none itself (*Reading a merge of the base*, below).

4. Post one PR comment with the Legion footer: `forward merge <old-tip-sha> → <new-tip-sha>; <the condition it meets>`.

After a retarget, do the same merge onto the new base, and cite the new head's run in the PR body.
Recover a jj mistake forward (`jj new`, `jj restore <paths>`), never with `jj undo`, `jj abandon` or `jj op restore`.

## Reading a merge of the base

Every role reads a merge of the base the same way:

- Read the resolution with `git show --remerge-diff <merge>`.
  `git diff --stat <merge>^1 <merge>` lists the files the base brought in.
  Compare the pull request's own change before (`git diff <base tip>...<old head>`) and after the merge (`git diff <base tip> <merge>`).

- Run a check again where the merge changes what it drives or an input it reads; the role that records its result runs its negative control too.
  This includes the resolution and code the base brought in that the check's path calls or reads through an untouched file.
  File overlap alone proves neither that a check is affected nor that it is not.
  A check the merge was made for has no pass to carry.

- A merge of the base restarts no phase, and a missing carried record restarts none.
  The merger or the architect asks the finished worker of the step that decides each check to judge its earlier pass, as `skill://legion-worker/references/results.md#what-a-result-is` says.

- A clean merge needs no new approval.
  A merge that resolved a conflict needs an agent that made neither the merge nor an implementation commit of the change.
  That agent reads the resolution, compares the change before and after as above, and approves the new head by its SHA: no new review round.
  Its approval is a GitHub `APPROVE` review with `commit_id` that SHA and a Legion footer whose `head` is it, as the reviewer submits one.
  A tester or an architect-named reader approves so too, with no handoff or completion; one whose identity cannot approve asks the architect for another.
  Where neither the behaviour nor an input of an existing check changed, that read is the whole review.
  Otherwise, the affected checks run again first, and the reader reviews the changed part before approving.
  Code that no reviewer has read still gets its first review.

For a reviewer, this lists your session's reviews, oldest first; no line, or `no head` on the last one, means you read the whole diff:

```bash
gh api --paginate repos/<o>/<r>/pulls/<n>/reviews --jq '.[] | {id, state, submitted_at, footer: ([.body // "" | scan("<!-- legion: (\\{.*?\\}) -->")] | last | .[0]? // "" | try fromjson catch {})} | select(.footer.phase == "review" and .footer.session == "<your session id>") | [.id, .state, .submitted_at, (.footer.head // "no head")] | @tsv'
```

## The daemon's ask

A head that conflicts with its base keeps the issue in its phase.
The daemon reads GitHub twice, at least a minute apart, and acts only on a conflict both reads report.
It acts only when the next step needs a mergeable head, which is so in four cases.
The issue stands in `merging`.
A check the base requires has no green result on the head once the head's checks end: the daemon waits while a check of the head runs, since a merge pushed then would cancel it, and the ask names each required check with no pass.
The base requires a pull request to be current with it.
The daemon could not read the base's rules.
Where every step of the task has run, in `accepting` with no step after it, or in `retro` on a run started before this release (which keeps the retro before the merge), the conflict waits for the merger.

- Before `merging` the implementer gets a merge-forward message on its role topic, and in `merging` the merger does.
  Merge the base forward in `$LEGION_WORKSPACE`, which every role of the issue but the reviewer shares, as *Reintegrating the base* says, and push the issue branch, with no handoff or completion for the merge.
  In `implementing` the phase is the implementer's, and its assignment and its completion stand.

- In `testing` and `reviewing`, the phase's worker is told to stop:
  the tester stops writing the workspace, and the reviewer, whose `$LEGION_WORKSPACE` is its own clone, stops its review.
  Stop at once and complete nothing at the old head.
  The tester keeps its turn and its jobs.
  The reviewer keeps its session but is relaunched in a clone at the new head before it is told that head, which ends its process and its turn's jobs.
  When the push lands you are told the new head: read the merge as above and go on there.

- `HANDOFF_HEAD_MERGED_FORWARD`: a merge forward the daemon asked for landed above your completion's head, or your completion names no head; it moved nothing, and the daemon keeps the refusal, so the same call again is answered `HANDOFF_ALREADY_RECORDED`.
  Read the merge (*Reading a merge of the base*), then complete again at the new head with a handoff that names it.

## A wrong pushed commit

Never rewrite a pushed commit: no `jj squash --into` it, no new description, no backward bookmark move, no force push.
A rewrite moves every commit built on it and leaves reviews, CI runs and links naming a commit GitHub no longer holds.
Answer a wrong commit with a follow-up commit on top, and a wrong message with a line in the PR body.
A base frozen for others to stack on takes its fixes the same way; the body's `Chain` line records it.
