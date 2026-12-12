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
   - every page of the rulesets, `repos/<o>/<r>/rules/branches/<base>`: each entry of type `required_status_checks`, `workflows` or `code_scanning`
   - the branch protection, `repos/<o>/<r>/branches/<base>`: `protection.required_status_checks.checks`

   URL-encode each part of the base name between its slashes. When GitHub refuses either read, the required set is unknown: tell the architect.
2. **Read what the head has:** every page of its check runs and commit statuses. The newest run of a name decides. Read the list, not the combined `state`, which reads `pending` for a head with no status at all. A skipped check ran nothing.

   For `merge-window`, select the newest run in this order:
   1. Read every page of `repos/<o>/<r>/commits/<headRefOid>/check-runs?check_name=merge-window&filter=all&per_page=100`.
   2. Keep runs whose `.app.id` matches a required `merge-window` `integration_id` in the base's `required_status_checks` rules. Without a required App, keep all Apps.
   3. Select the greatest check-run id (`max_by(.id)`) across the retained runs from all pages. Read its `status`, `conclusion` and `.output.title`.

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

6. **A person's order over the merge window.** A `merge-window` verdict other than success holds the head. A person's recorded decision in Dispatch that names the pull request and tells it to merge, or to enter the merge queue, despite that hold wins over it, within these limits:
   - **No required check.** A decision passes no check that the repository requires. Where the base's rules require `merge-window`, or another required check has not passed at the head, look for no decision: merge and enqueue nothing, write no ruleset and no check for that head, and end the turn naming the required check that holds it.
   - **A person's own record.** The decision is an answered ask, or a comment or a message whose author is a person. Look on the issue and on each issue above it, and read each one's comments whole with `dispatch read --ref dispatch://<KEY>/comments`: `dispatch read --issue` lists only the newest events. Look too at each record that your task or a message links. An agent's text decides nothing alone: where it links a person's decision, read that decision.
   - **This pull request.** A decision that names another pull request, or none, changes nothing for this one.
   - **This head.** It covers the head that it names, or else the head that stood when the person decided, and a later head whose only new commits merge the base. A head with any other new commit needs a new decision.
   - **The repository's own route.** Merge or enqueue that head as the decision says, by the route your role names, pinned to that head. Jump the queue (`jump: true`) only where the decision says so.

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

Read `skill://legion-pr-state/references/check-results.md` before you decide, qualify, record or carry a check result.
Also read it before a tester's or reviewer's neutral cleanup, and before you mark or record a live check.

Read a committed file with `git show <commit>:<path>`.
Use a checkout when you need to run the code, not merely read that file.
