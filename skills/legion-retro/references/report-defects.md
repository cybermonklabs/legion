# Report the retro's defects

Read it at step 6 of `skill://legion-retro`, before your first report.

## Where each report goes

While the issue is open, beside the merge too, report each defect with the `legion` tool's `report_defect`.
After the issue's close, or where its pull request merged into another issue's branch, your task names the tree's root architect's topic: publish each finding there instead.
That architect puts an unmet requirement to the person as one decision.

## What you report

- each requirement that step 2 found unmet, except one another open sibling carries, which stays pending

- a `before_merge` check with no pass at the last step's head, other than a failed `ci_check`, or with a unit suite as its only evidence, with the result that stands

- a defect that you see in the work, such as a bot thread that needs a fix, with the thread's URL

- work that an approved new version of the design makes stale, with that version and the change

- a finding that a review named as a defect of the change and that the work did not fix

A name that no run answers, other than a held-back job's, and a check whose `run` is a whole test suite have wrong words.
Send each wording correction to the architect's topic on your `Legion addressing` line as a finding.
That correction replaces no missing-pass defect above.
A smaller finding is no defect, since a defect holds the close: step 7 of the skill records it in the learnings comment.

## The call and its answer

1. Give the issue, the defect with its evidence (a file and line, or a command and what it printed), and the last step's head as 40 lower-case hex.
   For a defect about a check, give the check's block id.

2. An answer of `recorded`, `same` or `joined` records the defect for the issue's next change.
   The report starts no change and moves no phase.

3. On a bot thread that you reported, reply `Reported as defect <id>: <one line>` with the id of the answer, and resolve the thread with GitHub's `resolveReviewThread`.

4. `DEFECT_ISSUE_CLOSED` is no failed step: the issue closed meanwhile.
   Publish that defect to the root architect's topic.
   If your task names no root topic, send it to the architect on your `Legion addressing` line for forwarding to the root.
   Any other refusal is a failed step, as the skill's "When the retro stops" says.
