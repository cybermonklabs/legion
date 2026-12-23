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
   Use `dispatch doc-read --issue <ROOT>` to find the version in the `Approval: approved v<N>` line.
   If there is no standing approval on that line, read `primary_artifact_id` with `dispatch api --path /api/v1/issues/<ROOT>`.
   Use `dispatch api --path /api/v1/artifacts/<ID>/reviews` for its approval history.
   For each version, use the latest person verdict (`actor.kind` is `user`, `kind` is `person` or absent).
   Choose the highest version with an approving verdict.
   Read that version with `dispatch doc-read --issue <ROOT> --version <N>`.
   If no approved version is readable, record `Spec version: unavailable` and why.
   Base plan changes on an approved version you have read.
   Start at the root and recurse with `dispatch read --ref dispatch://<ISSUE>/children`.
   Use `read_record` on each issue to find the running plan in `record.plan.document` and `record.plan.version`.
   Read that version with `dispatch doc-read --issue <ISSUE> --artifact <DOCUMENT> --version <VERSION>`.
   Use `record.tasks` for task states and for a confirmed default task.
   If you cannot verify either a plan or a default task, record the plan as unavailable.
   Run `dispatch steps --issue <ISSUE>` for each issue's step states and runs.

2. **Start the council.**
   Start three `task(agent="goal-council")` subagents together, one per perspective.
   Give each member the root key, goal, and approved spec document and version, or why they are unavailable.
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
     Which `needs` entries lack evidence of a dependency?

   - **Dropped-work check.**
     Compare the approved requirements with the running plans across the tree.
     Which requirement has no task, no active worker or no next step?
     Compare each running plan with its two preceding saved versions in Dispatch, where available.
     Name any outcome that disappeared or was deferred without a way to restart it.
     Distinguish missing work from an approved decision, work a child issue carries, delivered work and work that is still scheduled.
     Name missing `serves` links and links on tasks that no longer deliver their requirement.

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
   Reread the approved spec and running plans as in step 1.
   Read any version that changed.
   Choose a change if it helps the team deliver the approved spec in full.
   If a person asks for work outside the approved spec, send that person a proposed spec change.

5. **Register at most one plan change.**
   If you choose a change, start from the plan Legion runs.
   If its live document has unrelated draft task edits, keep the draft as it is and record why no change took.
   Pass `--summary '<what changed>, <finding it serves>, <why>'` when you save.
   Use one `dispatch doc-edit` batch with the live `--precondition-json '{"document":"<TOKEN>"}'`.
   If no plan document exists, use `dispatch artifact` to create `plan.md` with the same summary flag.
   If the token is stale, reread the plan before saving.
   Read the exact saved version and compare its task changes with the running plan.
   Reread the approved spec and running plan before registration.
   If they still support the change and the saved version contains only the intended task changes, give it to Legion.
   Pass `issue`, `artifactId` and the saved `version` to `register_plan`.
   Confirm the result with `read_record`.

6. **Read the current state.**
   Use the running plan and current records after any registration attempt.
   List the next required results and each hold on the work.
   Give each hold one line with its evidence link, its start time from the record (or `unknown`) and who can act.
   For a list you confirm is empty, write `None`.

7. **Write `goal-check.md`.**
   Save one version with the spec and plan versions the council read.
   If the decision uses a newer spec, add `Decision spec version: <N>\` below `Spec version:`.
   Read `date -u` for `Checked at`.
   Keep `Outcome` at or below 800 characters.
   In `Outcome`, name the plan version Legion took, what changed, the finding and why.
   If nothing changed, write `No change: <reason>`, including any refusal.
   If you could not confirm the result, say what remains unconfirmed and why.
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
