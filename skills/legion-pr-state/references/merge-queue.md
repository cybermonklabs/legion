# A merge queue entry

Read it when the pull request is queued, the queue removed it, or its merge group failed.

For `cybermonklabs/legion` on `main`, Dispatch's merge bot alone enters and removes queue entries (INFRA-7964). Do not take the queue actions below there. Make the current head ready and wait for the bot. Report a defect to the architect.

## Read the entry

Read its state, its position and the head of its merge group. Read its removals in the pull request's timeline: each `RemovedFromMergeQueueEvent`'s `id`, `createdAt`, `reason` and `beforeCommit`. Use only a removal after the newest entry, because an older one belongs to an entry that no longer stands. A removal's `beforeCommit` is its merge group's commit, never the head. The head is the one that the daemon's message names.

## When an entry comes out or enters again

Take a queued entry out, or enter its head again, only as the rows below say. Never do either to change the entry's place: an entry entered again goes to the back.

| What you read | Do |
| --- | --- |
| A finding, the change's own failure or a confirmed conflict needs a new head | For a retained `UNMERGEABLE` entry that conflicts with the base, follow the next row without a push. Otherwise push the new head: the push takes its entry out. Enqueue it once its required reviews and checks pass. |
| `DIRTY`, or the daemon's merge-forward message, for a queued head | Neither shows a conflict alone. Test the head with `git merge-tree` against the base's tip. If the entry remains `UNMERGEABLE` and the head conflicts, publish the entry's pull request or head, the base commit and every conflicting file to the architect's topic. End with a `WAITING` line about that queue entry. Do not push, dequeue, enqueue or call `request_backward_move`. Otherwise a confirmed conflict: merge the base (`skill://legion-pr-state` part 4). A clean tree: take nothing out and push nothing. |
| A `merge_conflict` removal | Test the head the same way. A conflict: merge the base. A clean tree: the conflict was with an entry ahead. Enqueue the same head once more, once for each head, and record it as below. |
| `UNMERGEABLE` with no merge group, and a clean tree | Wait while an entry ahead conflicts with the head. Then take the entry out and enqueue the same head again, once for each head. |
| `UNMERGEABLE` on a merge group | Take nothing out. Decide the failed check's cause as below. The change's own fault and the base's newer code each get a new head. For another cause, tell the architect once. |
| A `failed_checks` removal | Decide its cause as below. |
| A `manual` removal | Follow the recorded cause, or ask the architect. |

Before each take-out, post a comment on the issue that names the cause. Its first line starts `Merge queue entry UNMERGEABLE at <head>:`. That comment also records the further enqueue. A further enqueue after a `merge_conflict` removal has no take-out: record it in a comment whose first line starts `Merge queue entry enqueued once more at <head>:`. Before a further enqueue, read these comments. Where one already records a further enqueue of this head, enqueue nothing, and tell the architect.

## A merge group that failed

Nothing reruns a merge group's job. Outside the queue, a job that failed outside the repository keeps its one more run.

1. **Read the issue's comments once for each removal message.** A comment of step 4 or 5 that names this removal's `id` means you handled it. Then do nothing more.
2. **Find the deciding job.** List the required checks that failed on the group's commit, and when each ended. Before you read any log, leave out a check that the removal itself ended. It ended `cancelled` at or after the removal's `createdAt`. Leave out also a check that its own run's cancel ended. The deciding job is the job whose failure is not such a cancel. A verdict check that only reports another job's failure, such as `ci-ok`, is decided by that job.
3. **Read the deciding job's log, and the same check on the base.** Take the first cause that holds:
   - The change itself fails the check: move the work back to implementing.
   - The base's newer code breaks the change: make a merge of the base that adapts the change (`skill://legion-pr-state` part 4). Git's own merge of the head and the base's tip adapts nothing. Never push it into a queued head.
   - Its sign is not the entry's fault: `runner shutdown`, `lost communication`, `cancelled from outside` or `flaky test`. A cancel from outside comes before the job's time limit, with no failed step. A flaky test fails at random, in code that the change does not reach. Go on to step 4.
4. **Stop at the third removal of the same failure.** The same failure is the same deciding job with the same sign. When two comments of step 5 for this head already name it, enqueue nothing. Post a comment whose first line starts `Merge queue entry not entered again at <head> for removal <id>:`. Name in it the three removals' `id`s, the job and the sign. Tell the architect once.
5. **Else enter the same head again, once for this removal.** Enqueue the head that the daemon's message names, as `expectedHeadOid`. Then post a comment whose first line starts `Merge queue entry entered again at <head> for removal <id>:`. Name in it the deciding job and the sign, by the names above.
