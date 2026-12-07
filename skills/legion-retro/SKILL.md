---
name: legion-retro
description: "Use when the Legion daemon gives you, the implementer, an issue's retro: before or beside its merge, or after its close."
---

# Legion retro

The task's last step (the architect's acceptance only where the task names `acceptance:owner`) starts the merger and the retro together: the retro is your task with no phase, in your own session.
The retro moves no work back and holds neither the merge nor the close.
A run that started before this release keeps the retro before the merge: its `Steps:` line ends `then Legion's retro and merge.`, and its task never says `This issue is not closed`.
Every step below holds there too, and after a close.
`<issue>` is your `LEGION_ISSUE`.
Run every step, even on a mechanical change.

Retro commits nothing and pushes nothing: the merger merges the branch's head, and a push would put a commit above the head the last worker step passed.
No Legion check compares the head that merges with a review's head.
Never rebase the branch or make another branch or bookmark.
Retro writes no handoff.
In the workspace it changes nothing; outside it, it writes only step 4's `mktemp -d` directory, the PR body, the Dispatch comment and message, the `report_defect` calls, and, with no reviewer step, the review-thread replies and resolutions of step 1.
It sets no GitHub or Dispatch label; the daemon keeps phase state.
What the work taught is a `dispatch comment` for the skill librarian; no role writes to `docs/solutions/`.

## Defects

Retro returns no task, for any cause: no `request_backward_move`, no wait for an answer.
A defect in the change goes to the issue's next change: call `report_defect` with `issue`, `head` (step 1's) and `defect`: what is wrong, with its file and line or command and output.
So do an unmet requirement, a check that step 1 sends here (its block id in `check`), and work that a news task's approved version makes stale.
Then finish and complete.
After your issue's close, or where its pull request merged into another issue's branch, each goes instead to the tree's root architect with your other findings, as your task says.
`DEFECT_ISSUE_CLOSED` from `report_defect` is no failed step.
Name each defect in step 5's message.

## When retro stops

When a step fails, do not call `handoff_complete`.
A failure includes a body you cannot compute, read or write, a refused Dispatch write, or a refused `report_defect`.
`DEFECT_ISSUE_CLOSED` is the exception (*Defects*).
Send the command and its output to the architect's topic on your `Legion addressing` line.

## Steps

1. **Read the evidence**: the issue, its check results (`dispatch results --issue <issue>`), the pull request, and each plan task's thread in `plan.md`.
   Also read the tester's handoff (`dispatch handoff-read --issue <issue> --phase test`) where it has a tester step.
   Read the GitHub review of the last worker step's head where it has a reviewer step.
   A pass must stand at the last worker step's head for every `before_merge` check, and the body's `Checks` block carries each.

   - A check carrying `ci_check` is CI's: its derived result is the pass it needs (`skill://legion-worker/references/ci-checks.md`).
     A `ci_check` check has no pass standing at that head when its derived result is a fail, its run concluded `skipped`, `neutral` or `cancelled`, or it names a job held back without its label, whose run is `absent` or `skipped` until the label is on.
     A run that has not concluded, or one GitHub could not be read for, is neither a pass nor a fail yet: never wait for, watch or poll it, as your role prompt says of CI.
     Name each run that has not concluded, with the time you read it, in step 5's `Runs still going` line, and go on; when CI settles, the daemon tells the architect and the worker of the phase the issue then stands in.
     Send any other name that no run answers (`absent`) to the architect as a finding, since the check's words are wrong, and the same for a check whose `run` is a whole test suite.

   - A `ci_check` check whose derived result is a fail is the merger's: the change passed every step of its task, and the merger decides at the merge whether the base or the change broke it.
     Name it in your retro message and complete.

   - Any other check with no pass standing, or a check with no `ci_check` whose only evidence is a unit suite:
     `report_defect` with the check's block id in `check`, as *Defects* says.
     Name the result that stands.

   - With no acceptance step, read each requirement of the spec against the pull request.

   - With no reviewer step, list the unresolved bot threads and answer the ones you find, as `skill://legion-worker/references/review-threads.md` says.
     For a thread that needs a fix, call `report_defect` with the thread's URL in its `defect`.
     Reply `Reported as defect <id>: <one line>` on the thread, with the id that the call answered, and resolve it.

2. **Get a second reading.**
   First list in your session the constraints the issue did not state, choices between two working options, abandoned approaches and reusable code.
   Then run `task(agent="oracle")` with the issue, the pull request body and the diff, asking for reusable learnings, and `wait` for its answer.
   Drop a point that cites no file, symbol, quoted text or commit of this pull request.

3. **Record the learnings** as one `dispatch comment` on the issue, per `skill://legion-retro/references/learnings.md`.
   When no point qualifies, write no comment and say so in step 5's message.

4. **Update the PR body** per `skill://legion-retro/references/pr-body-content.md`: the lines the repository derives from changed paths, where it derives any.
   With no reviewer step, also record step 1's bot threads in `Threads` at the head you found, and bring `Not proven / risk` up to date from the tester's handoff where the task has one, naming each check whose run has not concluded (`skill://legion-worker/references/pr-body.md`, "The brief for the human").

5. **Post one Dispatch message on the issue**, at most 32,000 characters (never a `gh issue` write):

   ```bash
   dispatch message --issue '<KEY>' --body-file - <<'EOF'
   ## Retro Complete

   **Learnings:** The retro comment records <what agents should do differently, in plain words> (dispatch://<KEY>/comment/<id>), or none: <why no point qualified>.

   **Key takeaways:**
   - <one to three reusable lessons>

   **Results read:** implementer <check and result>, tester <check and result, where the task has a tester step>.

   **Declined threads:** <with no reviewer step, each bot thread step 1 declined, by node id with its reason, or none>

   **Runs still going:** <each run whose check had not concluded when you read the results in step 1, by its name with the time you read it, and that it may open more bot threads; or none>

   **Defects reported:** <each defect you sent, and to whom; or none>

   **Production check:** <the command or user action that will show the change working in production>
   **Carried by:** <the deploy or restart that carries the merge there>
   **Run by:** <the agent or role your system prompt's deployment instructions name; when none, the person to ask>
   EOF
   ```

   A Dispatch comment or message never carries the `<!-- legion: … -->` footer; only a pull-request comment or review needs it.

6. **Complete** as `skill://legion-retro/references/pr-body-content.md`, "Completing the retro", says.

## Before you complete

- `jj -R "$LEGION_WORKSPACE" diff --from "legion/${LEGION_ISSUE:?}@origin" --to @ --name-only` lists nothing.

- Each body line you added or changed that says work was done names work this pull request did.

- The comment and the message are posted, and the pull request's head is the head you found, or one the merger's `forward merge <old> → <new>` PR comments lead to from it.

- Your `handoff_complete` carries `plan_rating` and `plan_reason`, or neither where the tool takes neither.
