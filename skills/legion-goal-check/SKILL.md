---
name: legion-goal-check
description: "Use when a goal-check notice arrives for your root: run the council, write goal-check.md, then change the plan if needed."
---

# Goal check

Deliver the approved spec as fast as possible without compromising its goals.
The council checks the plan Legion runs, not a draft of yours or a change you propose.

**Done when:** both rounds are complete, Dispatch has saved a new `goal-check.md` version, and any plan change has a registration result.
The check is not finished without that document version.

## Steps

1. **Read the records.**
   Read the notice's links.
   Use `dispatch doc-read --issue <ROOT>` to find the approved version in the `Approval:` line.
   If the line gives no approved version, use the root's `read_record` in the `legion` tool.
   Take its document and version from `record.designGate.artifactId` and `record.designGate.approvedVersion`.
   Read the approved text with `dispatch doc-read --issue <ROOT> --version <N>`, not the latest draft.
   For that fallback, add `--artifact <SPEC_DOCUMENT>` to the version read.
   Start at the root and recurse with `dispatch read --ref dispatch://<ISSUE>/children`.
   Use `read_record` on each issue to get its plan in force from `record.plan.document` and `record.plan.version`.
   Read that version with `dispatch doc-read --issue <ISSUE> --artifact <DOCUMENT> --version <VERSION>`.
   Use `record.tasks` for current task states and in place of a default task's plan document.
   Run `dispatch steps --issue <ISSUE>` for each issue's step states and runs.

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
   Add only work that serves the approved spec.
   Send a person's request outside the approved spec to the person as a proposed spec change, not as plan work.
   Do not change the approved spec.
   Repeat step 1's reads of the `Approval:` line and of each issue's plan version.
   If a version changed, read its new text before you decide.
   Remove each `needs` without a recorded technical reason, such as an output, interface or file the later task uses,
   so independent tasks have no `needs` between them even when the edge delays nothing.

5. **Read the current state.**
   Read the running plan and current records after the plan decision.
   List the next required results and each hold on the work.
   Give each hold one line with its evidence link, its start time from the record and who can act.
   If the start time is unknown, say so.
   Write `None` only if you confirmed that a list is empty.

6. **Write `goal-check.md` first.**
   Save the whole document below.
   Do not edit or register the plan until Dispatch confirms the new `goal-check.md` version.
   Name the spec and plan versions the council read.
   If the decision uses a newer spec, add `Decision spec version: <N>\` below `Spec version:`.
   Read `date -u` for `Checked at`.
   Keep `Outcome` at or below 800 characters.
   In `Outcome`, write `No change: <reason>` or name the planned change, its finding and why.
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
   Keep the Markdown hard line breaks in the header so Dispatch does not join its lines.

7. **Register at most one plan change.**
   If `Outcome` says no change, stop without editing the plan.
   Recheck the approved spec and running plan before saving.
   Stop if the records no longer support the change you recorded.
   Pass `--summary '<what changed>, <finding it serves>, <why>'` when you save the plan version.
   Use one `dispatch doc-edit` batch with the live document token as `--precondition-json`.
   If no plan document exists, use `dispatch artifact` to create `plan.md` with the same summary flag.
   Do not carry unregistered draft changes into the plan.
   If the token is stale, reread the plan before saving.
   Do not register a version saved without that summary.
   Pass `issue`, `artifactId` and the exact saved `version` to `register_plan` in the `legion` tool.
   Confirm the document and version with `read_record`.
   Report any refusal or uncertainty rather than claiming registration.
