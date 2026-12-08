---
name: legion-pr-state
description: "Use when you read a pull request's state on GitHub: its merge state, a conflict, its required checks or reviews, a missing check, its merge queue entry, or why GitHub refused a merge. Also when you merge the base into a Legion issue branch, qualify check evidence, or make a tester or reviewer cleanup."
---

# A pull request's state

Read what GitHub says about a pull request, and act on what it means, not on how it looks. A missing check, a refused merge or a `BLOCKED` head each has one cause that the reads below find.

**Done when:**
- you named the cause that holds the pull request, with the reads that show it
- you took the act that the cause calls for, or told the architect

## 1. Read the pull request

Read in one GraphQL query: `state`, `headRefOid`, `baseRefName`, `mergeable`, `mergeStateStatus`, `reviewDecision` and the merge queue entry. Then take the row of its merge state.

| `mergeStateStatus` | What it means | What follows |
| --- | --- | --- |
| `CLEAN` or `HAS_HOOKS` | It can merge. | Merge it, or wait for the step that merges it. |
| `DIRTY` (`mergeable` reads `CONFLICTING`) | The head may conflict with its base. GitHub starts no pull-request workflow on a conflicting head. | A missing check or status is the conflict, not broken CI or GitHub. Confirm the conflict, then merge the base (part 4). |
| `BEHIND` | The base moved, and the base's rules require an up-to-date head. | It starts no merge, except on a base with no merge queue once the head is approved. Then merge the base (part 4). |
| `BLOCKED` | A required check or review is missing or failed. | Read part 2. |
| `UNSTABLE` | A check that the base does not require failed. | It can merge. Read the log: the failure is a finding where it shows that the change breaks something. |
| `UNKNOWN` | GitHub did not compute it yet, or the read failed. | Read again at a later wake. Do not poll. |
| `DRAFT` | The pull request is a draft. | Its author marks it ready. |

## 2. Read the required checks and reviews

1. **Read what the base requires,** from both sources, because a repository can use either or both:
   - the rulesets, `repos/<o>/<r>/rules/branches/<base>`: each entry of type `required_status_checks`, `workflows` or `code_scanning`
   - the branch protection, `repos/<o>/<r>/branches/<base>`: `protection.required_status_checks.checks`

   URL-encode each part of the base name between its slashes. When GitHub refuses either read, the required set is unknown: tell the architect.
2. **Read what the head has:** every page of its check runs and commit statuses. The newest run of a name decides. Read the list, not the combined `state`, which reads `pending` for a head with no status at all. A skipped check ran nothing.
3. **A run that has not concluded** (`queued`, `requested`, `waiting`, `pending` or `in_progress`) decides nothing yet. Legion wakes you when CI settles. A run that waits for an environment's approval does not settle: tell the architect.
   While any head check still runs, push no merge of the base for a required check with no pass: its push would cancel that run.
4. **A required check with no run:** take the first row that fits.

   | What you read | Why no run starts | Do |
   | --- | --- | --- |
   | `DIRTY` | No pull-request run on a conflicting head. | Confirm the conflict, then merge the base. |
   | Runs of a fork's head stand `action_required` | A maintainer must approve them. | Tell the architect. |
   | Only a commit status, or a workflow of another repository, reports the check | Nothing in this repository starts it. | Tell the architect. |
   | A required workflow whose path filter skips each changed file | No push starts it. | Tell the architect, with the filter. |
   | A passed run while another pull request's check suites are on the head commit | Those suites hold the check. | Tell the architect: a new commit of the same tree clears it. |
   | `BLOCKED`, with no fork and nothing `action_required`. Its workflow is `on: pull_request`, with `types` absent or holding `reopened` | The pull-request event started no run. | Close the pull request and reopen it at the same head, once for each head. First wait as long as the repository's docs say, or one minute. |
   | Anything else | | Tell the architect, with each read. |

5. **Reviews.** `reviewDecision` reads `REVIEW_REQUIRED` or `CHANGES_REQUESTED` when a required review is missing. A base that sets `require_last_push_approval` needs an approval after the last push. A code owner's rule needs that owner's review.

## 3. A refused merge or a queue entry

- **A refused merge:** GitHub's refusal text can name the wrong cause. Read the merge state, the review decision and the base's rules, and take the row of part 1.
- **An open conversation:** only the base's rule `required_review_thread_resolution` holds a merge for an open review thread. Legion reads no thread. Merge nothing, and send GitHub's refusal to the reviewer and the architect. Only the pull request's author can resolve a thread: the reviewer names each settled thread to the implementer by node id, and the implementer resolves it. A repository that wants this gate sets the rule, with `dismiss_stale_reviews_on_push` and `require_last_push_approval` off.
- **A queue entry:** read `skill://legion-pr-state/references/merge-queue.md` when the pull request is queued, the queue removed it, or its merge group failed.

## 4. Merge the base

A merge keeps each pushed commit that reviews, CI runs and stacked branches name. Merge the base only for one of these triggers:

- a conflict that `git merge-tree` of the head and the base's tip shows. For a head that is not queued, two `DIRTY` reads a minute apart show it too.
- a named check that needs the base's newer code and cannot pass on an unpushed merge in a scratch worktree
- a `BEHIND` head on a strict base with no merge queue, once the head is approved

For a head that is not queued, the daemon's merge-forward message confirms a conflict too. A `BEHIND` state, a retarget, the branch's age or a time window alone starts no merge. Merge nothing into a queued head that merges cleanly. A merge of the base keeps the issue in its phase, starts no tester or reviewer step and moves no work back.

Read `skill://legion-pr-state/references/merge-the-base.md` when you make the merge, check it and record its results.

An approval carries to the new head only where the merge adds nothing of its own. That is so where one parent is the approved head, the other is on the base, and the remerge diff is empty. Else the role that holds the phase reads the remerge diff at the new head. That read is its approval, not a new round.

## 5. Read and record check results

1. **Decide from the ordinary read:** `dispatch results --issue <issue>`, without `--at`.
   Use `--json` for recording sessions and original controls.
   `--at` substitutes one named commit for the issue's required heads, including its supported repository scope.
   Use it only for diagnosis, then return to the ordinary read for decisions.
   A `before_merge` check needs a pass at every open issue pull-request head.
   With none open, it needs a pass at the final head of the last pull request to merge.
   `ci_repo` limits a CI check to that repository's heads.
   No pull request is not a pass.
   An unordered merged set or a failed read leaves the answer unknown.
   Results at other heads do not decide those gates.
   `after_merge` and `default_branch` checks run at their own times, not in a testing round.
   Copy each head's printed `Pull request line` into that head's own pull request body.

2. **Qualify the evidence before using a pass.**
   Require current check words, correct placement, no retraction and no exclusion.
   An ordinary pass and fail at one required head leave the answer unknown until the false evidence is retracted.
   Read recording sessions in `dispatch results --issue <issue> --json`.
   Plain output hides the session of a result that names a role.
   Read implementation sessions with `git log --format='%h %(trailers:key=Legion-Role,valueonly) %(trailers:key=Omp-Session,valueonly)' <merge base>..<head>`.
   `Legion-Role: implementer` marks implementation commits, and `Omp-Session:` names their sessions.
   Exclude those sessions' passes from tester and reviewer decisions and from architect acceptance.
   Dispatch does not enforce that exclusion.
   Neither a role name nor an aggregate standing-pass answer proves independence.
   If your deciding session authored implementation, disqualify yourself at that head.
   Decide no check, review or acceptance there, and tell the architect responsible for independent acceptance.
   Judge implementation proof separately from independent evidence.
   A `ci_check` remains CI's: read its derived result, and never manually run or record it.
   A CI-derived pass counts for both implementer and tester.

3. **Record what the run observed.**
   Read observed values from the tested head's own output, never an external expected list or file.
   Expected values can come from outside the head.
   A negative control breaks the behaviour proved: remove its rule or property, or give an input the rule must refuse.
   Merely wrong, empty or missing input is insufficient.

4. **At a changed head, run each check whose inputs the change can affect.**
   Use the diff from each check's own qualifying prior pass.
   With no qualifying prior pass, run the check.
   Carry only an unaffected pass to the new head.
   In `--observed`, identify the earlier pass, its head and why the change cannot affect it.
   Preserve that pass's exact `negative_control` from the ordinary JSON read in `--negative-control`.
   Do not rerun an unaffected carried check, its control, or its work inside another run.
   A quick or sanity run is still a new run, not a carry.
   For a base merge, follow the impact procedure in `skill://legion-pr-state/references/merge-the-base.md`.

5. **Use this neutral-cleanup procedure for tester and reviewer fixes.**
   Any proven behaviour-neutral cleanup is eligible, including a misspelled code identifier, a comment, wording, formatting or a document.
   Put all cleanup of the round in one commit.
   The tester first runs its checks at the original head.
   Before passing the cleanup head, give an independent subagent the SHA, `git show <sha>` and every applicable non-CI `before_merge` check.
   Ask whether behaviour changes and which checks the commit can affect.
   Read its report with `wait` before proceeding.
   A cleanup that can affect one of those checks is not neutral for this procedure.
   If neutrality is uncertain or disputed, or behaviour changes, return the change to implementation.
   The tester fails the round, and the reviewer requests changes.
   Run no check on that rejected own commit as a substitute for returning it.
   After independent neutrality and impact review, record your own valid carries at the cleanup head.
   Each `--observed` identifies the earlier qualifying pass, cleanup SHA and independent report.
   Preserve each original negative control, and read CI at the new head.
   With no preceding tester, the reviewer runs its non-CI checks at the resulting head instead of borrowing implementation passes.
   The next deciding role that did not create the cleanup head assesses the carries.
   This is the reviewer after tester cleanup, or the architect after reviewer cleanup or when no reviewer precedes acceptance.
   The subagent's neutrality review does not replace that decision.
   An accepted neutral cleanup needs neither an implementer-answer round nor an invented red regression test.
   It never permits approval of behaviour implemented by the deciding session.
   Keep each repository's workflow-file, protection and last-push-approval restrictions.

6. **Mark live checks only where compatible.**
   For a live `after_merge` or `default_branch` check, use `subject=production`, or `subject=graph` for Dispatch's stored graph.
   Add `program` only when `dispatch deploys --repo <repo>` lists the applicable program.
   If none is listed, or either attribute is refused, write neither attribute.
   Unmarked checks keep ordinary branch semantics.

7. **Record a live observation at the current program deploy commit shown by `dispatch results`.**
   A live pass requires that deploy to contain the merge.
   If no deploy exists or none contains the merge, record a failed live result at the merge commit.
   State the missing deploy evidence, not an unobserved behaviour failure.
   Dispatch then reads the live check as not known.
   The look verdict is separate: production missing the merge can mean `pending`.
   With no `after_merge` check, invent no result for one, and name the gap.
   The newest eligible observation at the current program deploy decides, including fail after pass.
   Keep earlier valid observations: supersession needs no retraction.
   Retraction remains available to correct false evidence.
   Other `after_merge` results need a commit containing the merge on a compared branch.
   A new deployment or changed observation input requires a new live observation.
   Unchanged pre-merge inputs retain the unaffected-carry rule of step 4.

Read a committed file with `git show <commit>:<path>`.
Use a checkout when you need to run the code, not merely read that file.
