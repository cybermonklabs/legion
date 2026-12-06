---
name: legion-pr-state
description: "Use when you read a pull request's state on GitHub: its merge state, a conflict, its required checks or reviews, a missing check, its merge queue entry, or why GitHub refused a merge. Also when you merge the base into a Legion issue branch."
---

# A pull request's state

Read what GitHub says about a pull request, and act on what it means, not on how it looks. A missing check, a refused merge or a `BLOCKED` head each has one cause that the reads below find.

**Done when:** you named the cause that holds the pull request, with the reads that show it, and you took the act that the cause calls for or told the architect.

## 1. Read the pull request

Read in one GraphQL query: `state`, `headRefOid`, `baseRefName`, `mergeable`, `mergeStateStatus`, `reviewDecision` and the merge queue entry. Then take the row of its merge state.

| `mergeStateStatus` | What it means | What follows |
| --- | --- | --- |
| `CLEAN` or `HAS_HOOKS` | It can merge. | Merge it, or wait for the step that merges it. |
| `DIRTY` (`mergeable` reads `CONFLICTING`) | The head conflicts with its base. GitHub starts no pull-request workflow on a conflicting head. | A missing check or status is the conflict, not broken CI or GitHub. Merge the base (part 4). |
| `BEHIND` | The base moved, and the base's rules require an up-to-date head. | Merge the base, because the rule requires it. Without such a rule, a base that moved is no reason to merge. |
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
4. **A required check with no run:** take the first row that fits.

   | What you read | Why no run starts | Do |
   | --- | --- | --- |
   | `DIRTY` | No pull-request run on a conflicting head. | Merge the base. |
   | Runs of a fork's head stand `action_required` | A maintainer must approve them. | Tell the architect. |
   | Only a commit status, or a workflow of another repository, reports the check | Nothing in this repository starts it. | Tell the architect. |
   | A required workflow whose path filter skips each changed file | No push starts it. | Tell the architect, with the filter. |
   | A passed run at the head while another pull request's check suites are on the same commit | Those suites hold the check. | Tell the architect: a new commit of the same tree clears it. |
   | `BLOCKED`, no fork, nothing `action_required`, and the check comes from an `on: pull_request` workflow whose `types` are absent or hold `reopened` | The pull-request event started no run. | Close the pull request and reopen it at the same head, once for each head, after the wait that the repository's docs give, or one minute. |
   | Anything else | | Tell the architect, with each read. |

5. **Reviews.** `reviewDecision` reads `REVIEW_REQUIRED` or `CHANGES_REQUESTED` when a required review is missing. A base that sets `require_last_push_approval` needs an approval after the last push, and a code owner's rule needs that owner's review.

## 3. A refused merge or a queue entry

- **A refused merge:** GitHub's refusal text can name the wrong cause. Read the merge state, the review decision and the base's rules, and take the row of part 1.
- **A queue entry:** read its state, its position and the head of its merge group. Read only a removal after the newest entry, because an older one belongs to an entry that no longer stands.
  - `merge_conflict`: the head conflicts with its base, or with an entry ahead of it. Test it: have `git merge-tree` write git's merge of the head and the exact base. A conflict: merge the base. A clean tree: the conflict is with another entry, so wait until that group leaves or merges, and enqueue the same head once more.
  - `failed_checks`: read the merge group's log. A failure outside the repository allows one more enqueue of the same head.
  - `manual`: follow the recorded cause, or ask the architect.
  - `UNMERGEABLE` while queued: read every check of its merge group's head against the base's required checks, as part 2 says. Record the cause in an issue comment before you take it out of the queue.

## 4. Merge the base

Merge, never rebase: a merge keeps each pushed commit that reviews, CI runs and stacked branches name.

1. **Use the issue's bookmark, not `@`,** which may hold another role's edits.
2. **Follow the repository's own procedure** where one applies, such as one across a structural move. Else fetch only the pull request's base branch, by its exact name, and make the merge with `jj new` from the issue's bookmark and the base at `origin`. Quote the base's name as a string in the revset. Write the merge's message in the repository's commit convention.
3. **Resolve in the merge commit.** Keep the intent of both sides. Where the base changed code that the change uses, make the change fit it, also where no text conflict shows. Restore a generated file from the base, and run the repository's generator on the merged source.
4. **Check the merged tree, not each side.** Build with each build tag that CI uses. Run by name each test that the base added and each test of the files that the merge changed. Read each reader of a record or schema that either side changed. Compare your resolution with git's own merge of the two parents (`git merge-tree`): each line that it drops or restores is on purpose.
5. **Push the checked merge,** and ask the roles that record checks to record them at the new head. A check that the merge can reach runs again. Another check is recorded again with the old head, why the merge cannot reach it, and its earlier negative control.
