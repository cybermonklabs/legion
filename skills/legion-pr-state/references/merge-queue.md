# A merge queue entry

Read it when the pull request is queued, the queue removed it, or its merge group failed.

## Read the entry

Read its state, its position and the head of its merge group. Read its removals in the pull request's timeline: each `RemovedFromMergeQueueEvent`'s `id`, `createdAt`, `reason` and `beforeCommit`. Use only a removal after the newest entry, because an older one belongs to an entry that no longer stands. A removal's `beforeCommit` is its merge group's commit, never the head. The head is the one that the daemon's message names.

## When an entry comes out or enters again

Take a queued entry out only right before you push a new head that the host refuses while the pull request is queued (GitHub's `GH006`), or to close the pull request. Where a push takes the entry out itself, take nothing out. This holds for every role. A change in Dispatch, such as a new spec or Verification version, a design gate or a review round, takes no entry out. Never take an entry out to change its place. Never take one out and enter the same head again, except in INFRA-5218's two cases, each a row below: a confirmed conflict with the base, where you take the entry out, merge the base forward and push the new head; and an entry that GitHub keeps `UNMERGEABLE` with no merge group and no conflict, where you take it out and enter the same head again. A removal makes GitHub rebuild merge groups behind it, passed ones included. After GitHub itself removes an entry, enter the same head again only as the rows below say: after a failed check at most twice, recording the flake as your project's flake rule says, and after an entry ahead that it conflicted with left without merging.

| What you read | Do |
| --- | --- |
| A finding, the change's own failure or a confirmed conflict needs a new head | Push the checked new head, taking the entry out right before the push where the host refuses it while queued. Enqueue the new head once its required reviews and checks pass. |
| `DIRTY`, or the daemon's merge-forward message, for a queued head | Neither shows a conflict alone. Test the head with `git merge-tree` against the base's tip. A confirmed conflict is the merger's to resolve through `skill://legion-pr-state` part 4, in the current phase. Push the checked resolution as the preceding row says. A clean tree: take nothing out and push nothing. End that wait with a `WAITING` line about the queue entry. |
| A `merge_conflict` removal | Test the head the same way. A conflict: merge the base. A clean tree: the conflict was with an entry ahead. Enqueue the same head once more, once for each head, and record it as below. |
| `UNMERGEABLE` with no merge group, and a clean tree | Wait while an entry ahead conflicts with the head. Then take the entry out and enqueue the same head again, once for each head (INFRA-5218). |
| `UNMERGEABLE` on a merge group | Take nothing out. Decide the failed check's cause as below. The change's own fault and the base's newer code each get a new head. For another cause, tell the architect once. |
| A `failed_checks` removal | Decide its cause as below. |
| A `manual` removal | Follow the recorded cause, or ask the architect. |

Before the take-out of an `UNMERGEABLE` entry, post a comment on the issue that names the cause. Its first line starts `Merge queue entry UNMERGEABLE at <head>:`. That comment also records the further enqueue. A further enqueue after a `merge_conflict` removal has no take-out: record it in a comment whose first line starts `Merge queue entry enqueued once more at <head>:`. Before a further enqueue, read these comments. Where one already records a further enqueue of this head, enqueue nothing, and tell the architect.

## A merge group that failed

Nothing reruns a merge group's job. Outside the queue, a job that failed outside the repository keeps its one more run.

1. **Read the issue's comments once for each removal message.** A comment of step 3, 4 or 5 that names this removal's `id` means you handled it. Then do nothing more.
2. **Find the deciding job.** List the required checks that failed on the group's commit, and when each ended. Before you read any log, leave out a check that the removal itself ended. It ended `cancelled` at or after the removal's `createdAt`. Leave out also a check that its own run's cancel ended. The deciding job is the job whose failure is not such a cancel. A verdict check that only reports another job's failure, such as `ci-ok`, is decided by that job.
3. **Read the deciding job's log, and the same check on the base.** Take the first cause that holds:
   - It fails on the base too: fix its cause in a separate pull request against the base, as `skill://legion-pr-state` part 2 says, never in this issue's approved change. Post a comment whose first line starts `Merge queue failure sent to a fix on the base for removal <id>:` and that names that pull request. Once the architect tells you that the fix merged, enter the head again. Do not hand the repair itself to the architect.
   - The change itself fails the check: move the work back to implementing.
   - The base's newer code breaks the change: make a merge of the base that adapts the change (`skill://legion-pr-state` part 4). Git's own merge of the head and the base's tip adapts nothing. Push the checked resolution as the new-head row above says.
   - Its sign is not the entry's fault: `runner shutdown`, `lost communication`, `cancelled from outside` or `flaky test`. A cancel from outside comes before the job's time limit, with no failed step. A flaky test fails at random, in code that the change does not reach. Go on to step 4.
4. **Stop entering the same head again at the third removal of the same failure.** The same failure is the same deciding job with the same sign. When two comments of step 5 for this head already name it, enqueue nothing. Post a comment whose first line starts `Merge queue entry not entered again at <head> for removal <id>:`. Name in it the three removals' `id`s, the job and the sign. A repeated `flaky test` is a defect of code that the change does not reach: fix its cause in a separate pull request against the base, as for a check that fails on the base too. For a sign outside the repository, tell the architect once.
5. **Else enter the same head again, once for this removal.** Enqueue the head that the daemon's message names, as `expectedHeadOid`. Then post a comment whose first line starts `Merge queue entry entered again at <head> for removal <id>:`. Name in it the deciding job and the sign, by the names above.
