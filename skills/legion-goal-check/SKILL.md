---
name: legion-goal-check
description: "Use when a goal-check notice arrives for your root: run the council on the plan Legion runs, change the plan once or not, and write goal-check.md."
---

# Goal check

Deliver the approved spec as fast as possible without compromising its goals.
The council checks the plan Legion runs, not a draft of yours or a change you propose.

**Done when:** the two council rounds are complete, Legion has at most one new plan version, and the outcome is recorded.

## Steps

1. **Read the records.**
   Read the links in the notice.
   Use `dispatch doc-read --issue <ROOT>` to find the approved version in the `Approval:` line.
   If that line gives no approved version, use the `legion` tool's `read_record` operation on the root.
   In that case, use `record.designGate.artifactId` and `record.designGate.approvedVersion` for the document and version.
   Read the approved text with `dispatch doc-read --issue <ROOT> --version <N>`, not the latest draft.
   If the approval came from `read_record`, include `--artifact <SPEC_DOCUMENT>` in the version read.
   Start at the root and repeat `dispatch read --ref dispatch://<ISSUE>/children` at each level until every descendant is found.
   Use `read_record` on each issue to get its plan in force from `record.plan.document` and `record.plan.version`.
   Read that version with `dispatch doc-read --issue <ISSUE> --artifact <DOCUMENT> --version <VERSION>`.
   If `read_record` shows the default task with no plan document, use its task records instead.
   Use `record.tasks` for current task states.
   Read the root's and each descendant's step states and run history with `dispatch steps --issue <ISSUE>`.

2. **Start the council.**
   Start three `task(agent="goal-council")` subagents together, one for each perspective below.
   Give each the root key, the goal sentence and the approved spec document and version.
   Give one row per issue: its key and selected plan document and version, confirmed default task, or unavailable plan record.
   Include the pull request step and its perspective.
   Give no summary, status report or check-in of your own.
   Use `wait` until all three return findings.

   - **Read pull requests in both rounds.**
     For each running task with a pull request, use `gh pr view <PR> --json state,statusCheckRollup,reviewDecision,reviews`.
     A diff alone does not show these facts.

   - **Critical-path skeptic.**
     What is the smallest result someone can use next that serves the goal?
     Start from the goal, not the current pull requests.
     Which work can you remove, combine or run in parallel without losing an approved outcome?
     Name the wait that most delays the result, the fact that proves the dependency, and what can proceed before it clears.

   - **Dropped-work check.**
     Read the approved spec before comparing its requirements with the plan Legion runs across the tree.
     Which requirement has no task, no active worker or no next step?
     Compare the plan with its last two earlier versions.
     Name any outcome that disappeared or was deferred without a way to restart it.
     Distinguish missing work from an approved decision, work a child issue carries, delivered work and ordinary ordering.
     Find work that serves a requirement without a link, and links that remain on tasks that no longer deliver their requirement.

   - **Loop breaker.**
     Which earlier shortcut causes repeated work, lost results or a longer wait?
     Name the repeated step and its observed cost, or say how to measure that cost.
     Compare fixing it now with delivering the next result first.
     An ordinary continuous integration failure or merge conflict is not enough: show the repeated cost and its effect on the goal.

3. **Test the findings against each other.**
   Start three new `task(agent="goal-council")` subagents together, one per perspective.
   Give each the same references, pull request step and perspective, plus the findings from all three members.
   Ask each to answer the other findings against the records, especially any speed proposal that would remove an approved outcome.
   Use `wait` until all three respond.

4. **Decide from the evidence.**
   An approved outcome outranks speed.
   Never narrow or drop an approved outcome to save time.
   Add only work that serves the approved spec, regardless of who proposes it.
   Send a person's request outside the approved spec to the person as a proposed spec change, not as plan work.
   Do not change the approved spec.
   Before you save or register a change, repeat the approval and plan-selection reads in step 1.
   Read the versions those calls return, not just the versions the council read.
   Fit the change to the current records.
   If the records no longer support the change, register nothing.

5. **Register at most one plan version.**
   If no finding warrants a change, register nothing.
   Edit an existing plan in one `dispatch doc-edit` batch with the live plan's document token as `--precondition-json`.
   Check that the saved text does not carry changes from an unregistered draft into the running plan.
   If the edit reports a stale token, read the plan again before you decide whether to save.
   If the issue has no plan document, create `plan.md` with `dispatch artifact`.
   Set Dispatch's `--summary` to say what changed, the finding it serves and why.
   Use `register_plan` in the `legion` tool with `issue`, `artifactId` and the exact `version` the write returned.
   Use `read_record` on that issue to confirm the exact plan document and version in force.
   If Legion refuses the version, record no change and give the reason.
   If you cannot confirm the exact version, record that registration is unconfirmed and say why.

6. **Read the current state.**
   Read the running plan and current records after the plan decision.
   List the next required results and each hold on the work.
   Give each hold one line with its evidence link, its start time from the record and who can act.
   If the start time is unknown, say so.
   Write `None` only if you confirmed that a list is empty.

7. **Record the check.**
   Write the whole document below to a file.
   Name the spec and plan versions the council read, not the new plan version it prompted.
   Read `date -u` for `Checked at`.
   Keep `Outcome` at or below 800 characters.
   Record the plan decision as in step 5: confirmed change, no change, or unconfirmed registration.
   Write the findings and remaining disagreements as ordinary Markdown, by perspective.
   Use `dispatch artifact --issue <ROOT> --name goal-check.md --content-file <FILE>` for a first write.
   The first creation can appear to people or sessions that follow the issue.
   To replace an existing version, read its `Document token:` with `dispatch doc-read --issue <ROOT> --artifact goal-check-md`.
   Add `--force --precondition-json '{"document":"<TOKEN>"}'` to the upload.
   Do not address the write to anyone.
   Read the recipients line after each write.
   For a replacement version, the line must say nobody.
   A missing recipients line does not confirm a quiet write.

   ```markdown
   # Goal check of <ROOT>
   Spec version: <N>\
   Plan: <DOCUMENT>@v<VERSION>\
   Checked at: <date -u output>

   ## Outcome
   <plan decision and its reason>

   ## State

   ### Next required results
   - <next required result>

   ### Holds
   - <hold>. Evidence: <link>. Since: <recorded time or unknown>. Who can act: <person or role>.

   ## Critical-path skeptic
   <findings and evidence>

   ## Dropped-work check
   <findings and evidence>

   ## Loop breaker
   <findings and evidence>
   ```

   When Legion confirms the root runs its default task, write `Plan: default task\`.
   If the root's plan cannot be read, write `Plan: unavailable\` and explain why in `Outcome`.
   Keep the two Markdown hard line breaks so Dispatch does not join the three header lines.
