---
name: legion-goal-check
description: "Use when a goal-check notice arrives for the root issue you own."
---

# Goal check

The council offers outside perspectives to help your team work more effectively and deliver the approved outcomes sooner.
Its findings concern the plan Legion is running.

**Done when:** both rounds are complete, Dispatch has saved a new `goal-check.md` version, and any plan change has a registration result.

## Steps

1. **Read the records.**
   Read the notice's links.
   Use `dispatch doc-read --issue <ROOT>` to find the approved version in the `Approval:` line.
   If that line gives no approved version, use the root's `read_record` in the `legion` tool.
   Take the document and version from `record.designGate.artifactId` and `record.designGate.approvedVersion`.
   Read the approved text with `dispatch doc-read --issue <ROOT> --version <N>`.
   If you got the version from `read_record`, add `--artifact <SPEC_DOCUMENT>` to that command.
   Start at the root and recurse with `dispatch read --ref dispatch://<ISSUE>/children`.
   Use `read_record` on each issue to find the running plan in `record.plan.document` and `record.plan.version`.
   Read that version with `dispatch doc-read --issue <ISSUE> --artifact <DOCUMENT> --version <VERSION>`.
   Use `record.tasks` for task states and in place of a plan document for a confirmed default task.
   The notice names a default task when the root is running one.
   If you cannot verify either a plan or a default task, record the plan as unavailable.
   Run `dispatch steps --issue <ISSUE>` for each issue's step states and runs.

2. **Start the council.**
   Start three `task(agent="goal-council")` subagents together, one per perspective.
   Brief each with the root key, its goal of delivering the approved spec, and the spec document and version.
   List each issue by key with its running plan document and version, confirmed default task, or unavailable plan record.
   Include the pull request step and the member's perspective.
   Each member draws its own conclusions from those sources.
   Use `wait` until all three return findings.

   - **Read pull requests in both rounds.**
     Find running tasks' pull requests in the issue and step records.
     For each one, use `gh pr view <PR> --json state,statusCheckRollup,reviewDecision,reviews`.

   - **Critical-path skeptic.**
     What is the smallest result someone can use next that serves the goal?
     Which work could you remove, combine or run in parallel while delivering every approved outcome?
     Name the wait that most delays the result, the evidence for that dependency, and what can proceed before it clears.

   - **Dropped-work check.**
     Compare the approved requirements with the running plans across the tree.
     Which requirement has no task, no active worker or no next step?
     Compare each running plan with its two preceding saved versions in Dispatch, where available.
     Name any outcome that disappeared or was deferred without a way to restart it.
     Distinguish missing work from an approved decision, work a child issue carries, delivered work and work that is still scheduled.
     Find missing or outdated `serves` links from tasks to the requirements they deliver.

   - **Loop breaker.**
     Which earlier shortcut causes repeated work, lost results or a longer wait?
     Name the repeated step and its observed cost, or say how to measure that cost.
     Compare fixing it now with delivering the next result first.
     For a continuous integration failure or merge conflict, show where it recurred and how it affected delivery.

3. **Cross-check findings.**
   Start three new `task(agent="goal-council")` subagents together, one per perspective.
   Give each member the same record references, pull request step and perspective.
   Paste all three members' round-one findings directly into each prompt.
   Ask each member to answer the others from the records and explain which approved outcomes each proposal would deliver.
   Use `wait` until all three respond.

4. **Decide from the evidence.**
   Reread the `Approval:` line for the root spec and the plan versions of the root and every descendant as in step 1.
   Read the new text for any version that changed.
   Choose a change if it helps the team deliver the approved spec in full.
   If a person asks for work outside the approved spec, send that person a proposed spec change.
   Keep `needs` between tasks with a recorded technical dependency, such as an output, interface or file the later task uses.
   Remove the other `needs` so independent tasks can proceed on their own.

5. **Read the current state.**
   Read the running plan and current records after the plan decision.
   List the next required results and each hold on the work.
   Give each hold one line with its evidence link, its start time from the record (or `unknown`) and who can act.
   For a list you confirm is empty, write `None`.

6. **Write `goal-check.md` before changing the plan.**
   Save the document below with the spec and root plan versions the council read.
   Wait for Dispatch to confirm the new `goal-check.md` version before you edit or register the plan.
   If the decision uses a newer spec, add `Decision spec version: <N>\` below `Spec version:`.
   Read `date -u` for `Checked at`.
   Keep `Outcome` at or below 800 characters.
   In `Outcome`, write `No change: <reason>` or name the plan to change, what changes, the finding and why.
   Write the findings and remaining disagreements as ordinary Markdown, by perspective.
   Use `dispatch artifact --issue <ROOT> --name goal-check.md --content-file <FILE>` for a first write.
   The first creation can appear to people or sessions that follow the issue.
   To replace an existing version, read its `Document token:` with `dispatch doc-read --issue <ROOT> --artifact goal-check-md`.
   Add `--force --precondition-json '{"document":"<TOKEN>"}'` to the upload.
   Leave recipients unspecified and read the recipients line after each write.
   The replacement is confirmed quiet when the line says nobody.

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
   Keep Markdown hard breaks so Dispatch preserves header lines.

7. **Register at most one plan change.**
   When `Outcome` records a change, recheck the approved spec and running plan.
   If those records still support the change, apply it to the running plan identified in `Outcome`.
   Pass `--summary '<what changed>, <finding it serves>, <why>'` when you save the plan version.
   Use one `dispatch doc-edit` batch with the live document token as `--precondition-json`.
   If no plan document exists, use `dispatch artifact` to create `plan.md` with the same summary flag.
   If the token is stale, reread the plan before saving.
   Take the exact version number from the save that included `--summary`.
   Pass `issue`, `artifactId` and that `version` to `register_plan` in the `legion` tool.
   Confirm the document and version with `read_record`.
   In your reply, report the confirmed registration, any refusal, or what you could not verify.
