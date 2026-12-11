---
name: legion-pr-state
description: "Use when you read a pull request's state on GitHub: its merge state, a conflict, its required checks or reviews, a missing check, its merge queue entry, or why GitHub refused a merge. Also when merging the base into a Legion issue branch, qualify check evidence, or make a tester or reviewer cleanup."
---

# A pull request's state

Read what GitHub says about a pull request, and act on what it means, not on how it looks. A missing check, a refused merge or a `BLOCKED` head each has one cause that the reads below find.

**Done when:**
- you named the cause that holds the pull request, with the reads that show it
- you took the act that the cause calls for, or told the architect

## 1. Read the pull request

Read in one GraphQL query: `state`, `headRefOid`, `baseRefName`, `mergeable`, `mergeStateStatus`, `reviewDecision` and the merge queue entry. Pass `-f owner=<owner>` on every `gh api graphql` call, including mutations whose only other input is a node id: Legion's `gh` selects the owner's credential from command arguments or the working repository before `GH_CONFIG_DIR`, never from opaque node ids or query text alone, and GitHub accepts an extra `owner` field. Then take the row of its merge state.

Read a committed file with `git show <commit>:<path>`.
Use a checkout to run code, not merely read a file.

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

Read `skill://legion-pr-state/references/red-at-the-head.md` before classifying or rerunning a failed head check.
For an assigned fix, beside step or fix/CI hold, read `skill://legion-pr-state/references/fix-work.md`.
Its approval exceptions apply only to that assigned running fix. Required merge gates remain unchanged.
Fix mode remains off until separately enabled.

Before judging required checks or reviews, read `skill://legion-pr-state/references/required-checks.md`.
It holds both protection reads, strictness, every-page head reads, the `merge-window` run selection, missing-run causes and applicable approvals.

## 3. A refused merge or a queue entry

- **A refused merge:** GitHub's refusal text can name the wrong cause. Read the merge state, the review decision and the base's rules, and take the row of part 1.
- **An open conversation:** only `required_review_thread_resolution` holds a merge for an open thread. Legion reads no thread. Merge nothing on that refusal. Send it to the reviewer and architect. Use `skill://legion-pr-state/references/step-protocol.md` for the actual implementation recipient and author's resolution. A repository using this gate sets `dismiss_stale_reviews_on_push` and `require_last_push_approval` off.
- **A queue entry:** read `skill://legion-pr-state/references/merge-queue.md` when the pull request is queued, the queue removed it, or its merge group failed.
- **A base that is not the default branch:** read `skill://legion-pr-state/references/stacked-base.md` before you merge or enqueue.

## 4. Merge the base

A merge keeps each pushed commit that reviews, CI runs and stacked branches name. Merge the base only for one of these triggers:

- a conflict of a head that is not queued, which `git merge-tree` of the head and the base's tip shows, or two `DIRTY` reads a minute apart
- a named check that needs the base's newer code and cannot pass on an unpushed merge in a scratch worktree
- a `BEHIND` head on a strict base with no merge queue, once the head is approved

For a head that is not queued, the daemon's merge-forward message confirms a conflict too. A `BEHIND` state, a retarget, the branch's age, a time window or a queue jump alone starts no merge. Merge nothing into a queued head, clean or conflicting, and push no merge of the base to it: part 3's queue reference decides. A merge of the base keeps the issue in its phase, starts no tester or reviewer step and moves no work back.

Read `skill://legion-pr-state/references/merge-the-base.md` to make, check or request a base merge, carry or judge results at its new head, judge a moved-base head, or answer a merge-forward hold.

A forward merge of the default branch needs no read of its resolution and no new Legion approval, and no step runs again for it: each pass that counted at the head before it counts at the head after it. A merge of another issue's branch joins that work, so the tester and the reviewer work again on what it changed, as that reference says. A review that the repository requires stays required.

## 5. Read and record check results

Read `skill://legion-pr-state/references/check-results.md` whole before you decide, qualify, record or carry a check's result, make a tester or reviewer cleanup, or write or mark a live check.
It holds this part's steps 1 to 7.
For enabled branch scope, read `skill://legion-pr-state/references/check-scope.md`.

## 6. Other assigned work

- Before a first commit or reviewer push, read `skill://legion-pr-state/references/working-copies.md`.
- Before reports, agent messages or update answers, read `skill://legion-pr-state/references/step-protocol.md`.
- For an enabled joined round, read `skill://legion-pr-state/references/joined-steps.md`.
- For enabled no-PR work, read `skill://legion-pr-state/references/no-pull-request.md`.
- Before parent acceptance, read `skill://legion-pr-state/references/parent-evidence.md`.
- For a pod/agent hold, read `skill://legion-pr-state/references/agent-recovery.md`.
- For a persistent owner failure, read `skill://legion-pr-state/references/owner-recovery.md`.
