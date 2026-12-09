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
| `DIRTY` (`mergeable` reads `CONFLICTING`) | The head may conflict with its base. GitHub starts no pull-request workflow on a conflicting head. | A missing check or status is the conflict, not broken CI or GitHub. Confirm the conflict, then merge the base (part 4). For a queued head, part 3's queue reference decides instead. |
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
   A base is strict where a ruleset's `strict_required_status_checks_policy` is `true`, or protection's `enforcement_level` is not `off` and `repos/<o>/<r>/branches/<base>/protection/required_status_checks` reads `strict: true`. A refused `strict` read holds no approval and starts no merge.
2. **Read what the head has:** every page of its check runs and commit statuses. The newest run of a name decides. Read the list, not the combined `state`, which reads `pending` for a head with no status at all. A skipped check ran nothing.
3. **A run that has not concluded** (`queued`, `requested`, `waiting`, `pending` or `in_progress`) decides nothing yet. Legion wakes you when CI settles. A run that waits for an environment's approval does not settle: tell the architect.
   While any head check still runs, push no merge of the base for a required check with no pass: its push would cancel that run.
4. **A required check with no run:** take the first row that fits.

   | What you read | Why no run starts | Do |
   | --- | --- | --- |
   | `DIRTY` | No pull-request run on a conflicting head. | Confirm the conflict, then merge the base, unless the head is queued (part 3). |
   | Runs of a fork's head stand `action_required` | A maintainer must approve them. | Tell the architect. |
   | Only a commit status, or a workflow of another repository, reports the check | Nothing in this repository starts it. | Tell the architect. |
   | A required workflow whose path filter skips each changed file | No push starts it. | Tell the architect, with the filter. |
   | A passed run while another pull request's check suites are on the head commit | Those suites hold the check. | Tell the architect. It names that other PR in a role-topic request to the implementer for one empty commit on the issue branch. The same tree clears the hold. Keep the phase and deciding-step non-CI carries. |
   | `BLOCKED`, with no fork and nothing `action_required`. Its workflow is `on: pull_request`, with `types` absent or holding `reopened` | The pull-request event started no run. | Close the pull request and reopen it at the same head, once for each head. First wait as long as the repository's docs say, or one minute. |
   | Anything else | | Tell the architect, with each read. |

5. **Reviews.** `reviewDecision` reads `REVIEW_REQUIRED` or `CHANGES_REQUESTED` when a required review is missing. A base that sets `require_last_push_approval` needs an approval after the last push. A code owner's rule needs that owner's review.

## 3. A refused merge or a queue entry

- **A refused merge:** GitHub's refusal text can name the wrong cause. Read the merge state, the review decision and the base's rules, and take the row of part 1.
- **An open conversation:** only the base's rule `required_review_thread_resolution` holds a merge for an open review thread. Legion reads no thread. Merge nothing, and send GitHub's refusal to the reviewer and the architect. Only the pull request's author can resolve a thread: the reviewer names each settled thread to the implementer by node id, and the implementer resolves it. A repository that wants this gate sets the rule, with `dismiss_stale_reviews_on_push` and `require_last_push_approval` off.
- **A queue entry:** read `skill://legion-pr-state/references/merge-queue.md` when the pull request is queued, the queue removed it, or its merge group failed.
- **A base that is not the default branch:** read `skill://legion-pr-state/references/stacked-base.md` before you merge or enqueue.

## 4. Merge the base

A merge keeps each pushed commit that reviews, CI runs and stacked branches name. Merge the base only for one of these triggers:

- a conflict of a head that is not queued, which `git merge-tree` of the head and the base's tip shows, or two `DIRTY` reads a minute apart
- a named check that needs the base's newer code and cannot pass on an unpushed merge in a scratch worktree
- a `BEHIND` head on a strict base with no merge queue, once the head is approved

For a head that is not queued, the daemon's merge-forward message confirms a conflict too. A `BEHIND` state, a retarget, the branch's age, a time window or a queue jump alone starts no merge. Merge nothing into a queued head, clean or conflicting, and push no merge of the base to it: part 3's queue reference decides. A merge of the base keeps the issue in its phase, starts no tester or reviewer step and moves no work back.

Read `skill://legion-pr-state/references/merge-the-base.md` to make, check, read, approve or request a base merge, judge a moved-base head, or answer a merge-forward hold.

An approval carries to the new head only where the merge is clean: one parent is the approved head, the other is on the base, and the remerge diff is empty. A merge that resolved a conflict needs an independent approving review of the exact new head, which is no new round, as that reference says. A review that the repository requires stays required.

## 5. Read and record check results

Read `skill://legion-pr-state/references/check-results.md` whole before you decide, qualify, record or carry a check's result, make a tester or reviewer cleanup, or write or mark a live check.
It holds this part's steps 1 to 7.

Read a committed file with `git show <commit>:<path>`.
Use a checkout when you need to run the code, not merely read that file.
