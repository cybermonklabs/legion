---
name: legion-pr-state
description: "Use when you read a pull request's state on GitHub: its merge state, a conflict, its required checks or reviews, a missing check, its merge queue entry, or why GitHub refused a merge. Also when you merge the base into a Legion issue branch."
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

1. **Read the applicable heads** with `dispatch results --issue <issue>`, without `--at`.
   A `branches` entry names a branch in every repository, or `<owner>/<repo>:<branch>` in that repository only.
   A scoped check needs a standing pass at every matching open head.
   With none open, use the final head of the last matching pull request to merge.
   An unscoped check needs passes at every open head across its repositories.
   With none open, use the final head of the last pull request to merge.
   Defer an unscoped check while a pull request on a branch another check names remains open.
   A check that reads `not_yet_due` is not part of this round.
   An unordered merged set leaves the answer unknown.
   A result decides nothing outside its repository or at a head the check does not require.
   A child's result against this issue's check proves nothing at this issue's head.
   Read `after_merge` and `default_branch` checks only when they are due.
   Use `--at` only to diagnose one commit's history.
   It bypasses branch scope and deferral, so it is not a decision read.

2. **Qualify the evidence** before a tester decision, a reviewer decision or architect acceptance.
   Read each result's recorder session in `dispatch results --issue <issue> --json`.
   Read the change's commit trailers:

   ```sh
   git log --format='%h %(trailers:key=Legion-Role,valueonly) %(trailers:key=Omp-Session,valueonly)' <merge base>..<head>
   ```

   `Legion-Role: implementer` marks an implementation commit.
   Exclude every pass from a session that made an implementation commit for this change.
   An implementation author's pass is not independent evidence, even when its recorded role differs.
   If your session made such a commit, decide no check or review at that head.
   Tell the architect instead.
   For these decisions, a qualifying pass also needs current check words, the required repository and no retraction.
   A pass and a fail at one required head leave the answer unknown until one is retracted.
   Use the standing-pass answer only after this qualification.
   A CI-derived pass counts for both implementer and tester.
   No role runs or records a result for a `ci_check`.

3. **Record a real run** with `dispatch result` at the head it tested.
   For an unpushed parent integration check, use the result commit that the architect's final-round instructions name.
   Name the surface, exact command or run id, observation, commit and negative control.
   Record observed values from that head's output, never an external expected list or file.
   Expected values can come from outside the head.
   A negative control breaks the behaviour proved.
   Remove its rule or property, or give an input that rule must refuse.
   Merely wrong, empty or missing input is insufficient.
   Record a failure with its evidence, whatever another role recorded.
   A unit or integration test is not a result of a non-CI surface check.

4. **Use the check owner for the round.**
   The tester owns applicable non-CI `before_merge` checks.
   At its first tested head, it runs every such check with its control, whoever ran it before.
   At later heads, it follows step 5.
   A reviewer with no tester step runs every applicable non-CI check with its control at the reviewed head.
   This includes the reviewer's own cleanup head.
   With a tester step, the reviewer uses qualifying tester passes or its own qualifying results at that head.
   If the tester never tested that head, or supplies no qualifying evidence there, the reviewer decides each check.
   It carries only unaffected qualifying tester passes.
   It runs every other applicable non-CI check with its control and records the result as reviewer.
   An implementer's results remain its own required proof, not evidence that replaces these independent decisions.

5. **Decide run or carry before checking a later head.**
   List each applicable non-CI check as `run` or `carry`.
   Give its reason from the diff since that check's qualifying pass: `git diff <earlier head> <new head>`.
   Mark a check `run` if it lacks a qualifying pass or the change can affect its surface.
   A live-system check runs again.
   For a base merge, inspect its remerge diff and the files the base adds.
   A check that those files or the resolution can affect runs again.
   The check that required the merge has no pass to carry.
   The tester gives its list, each diff and each check's words to a subagent of its own.
   It uses `wait` to read the report before execution.
   It changes each affected `carry` to `run`.
   Run exactly the checks marked `run`, with their controls.
   Record the others without rerunning them or their controls.
   Preserve each carried pass's repository scope and evidence.
   Copy its `negative_control` verbatim from `dispatch results --issue <issue> --json` into `--negative-control`.
   Use `--observed` to name the earlier pass, its commit and why the diff cannot affect it.
   A real rerun is a new result, never a carry.

6. **Review your own cleanup before passing its head.**
   A tester or reviewer may make every behaviour-neutral cleanup, including a misspelled code name.
   Put the round's cleanup fixes in one commit.
   Keep your role's order for the push and the review below.
   Give a subagent of your own its SHA, `git show <sha>` and the applicable non-CI `before_merge` checks.
   Ask whether the commit changes behaviour and which checks it can affect.
   Use `wait` to read its report.
   A commit that can affect such a check changes behaviour.
   For uncertainty, disagreement or changed behaviour, send the change to the implementer.
   Run no check on that rejected cleanup commit.
   The cleanup must reach GitHub through your role's normal push route before you decide its head.
   Decide its head under steps 2, 4 and 5 without an implementer-answer wait.
   Each carry's `--observed` names the earlier qualifying pass, the cleanup commit and the subagent report.
   Read CI at the cleanup head.

7. **Copy each head's printed `Pull request line`** into that head's own pull request body.

Read a committed file with `git show <commit>:<path>`.
Use a checkout when you need to run the code, not merely read that file.
