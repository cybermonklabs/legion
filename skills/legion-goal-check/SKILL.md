---
name: legion-goal-check
description: "Use when a goal-check notice arrives for the root issue you own."
metadata:
  plugins: pi-legion
---

# Goal check

The council offers outside perspectives to help your team work better and deliver approved outcomes sooner.
The council studies the plan Legion runs, not a draft.

**Done when:** both rounds are complete, Dispatch has saved a new `goal-check.md` version, and any plan change has a registration result.

## Steps

1. **Read the records.**
   Read the notice's links.
   Use `dispatch doc-read --issue <ROOT>` to find the version in the `Approval: approved v<N>` line.
   If that line has no standing approval, read `primary_artifact_id` with `dispatch api --path '/api/v2/issues/<ROOT>?exclude=artifacts'`.
   Use `dispatch api --path '/api/v2/artifacts/<ID>/reviews?limit=200'` for its approval history: `items` holds the verdicts, newest first.
   While you hold fewer than `total`, read the next page with `&offset=<verdicts held>`.
   For each version, use the latest person verdict (`actor.kind` is `user`, `kind` is `person` or absent).
   Choose the highest version with an approving verdict.
   Read it with `dispatch doc-read --issue <ROOT> --version <N>`.
   If no approved version is readable, record `Spec version: unavailable` and why.
   Base plan changes on an approved version you have read.
   Recurse from the root with `dispatch read --ref dispatch://<ISSUE>/children`.
   Use `read_record` with `plan_in_force: true` on each issue to find the plan Legion runs in `record.plan.document` and `record.plan.version`.
   Read that version with `dispatch doc-read --issue <ISSUE> --artifact <DOCUMENT> --version <VERSION>`.
   Use `record.tasks` for task states and a confirmed default task.
   Without `plan_in_force` the read answers the daemon's own record, which does not learn a natively registered version, so it can name a plan Legion is not running.
   If that read fails, record the plan as unavailable and say why; do not read again without `plan_in_force` and treat that answer as the plan in force.
   If you cannot verify either a plan or a default task, record the plan as unavailable.
   Run `dispatch steps --issue <ISSUE>` for each issue's step states and runs.

2. **Start the council.**
   Start three `task(agent="goal-council")` subagents together, one per perspective.
   Give each member its perspective, the root key, goal, and approved spec document and version, or why they are unavailable.
   List each issue by key with its running plan document and version, and each pull request by repository and number.
   Give record references only.
   Members read them to judge the work directly.
   Each member reads each pull request and its change itself.
   So give each member the **GitHub App budget** and **CI reads** sections of your role prompt, or the exact path of a file that holds them and that members can read.
   Do not read a pull request in place of a member, and do not tell a member to make no GitHub call.
   Use `wait` until all three return findings.

   - **Read pull requests in both rounds.**
     Find running tasks' pull requests in the issue and step records.
     For each, run `gh pr view <PR> --json state,statusCheckRollup,reviewDecision,reviews,baseRefOid,headRefOid`.
     Read its change in the clone with `git diff <BASE>...<HEAD>`, where `<BASE>` is its `baseRefOid` and `<HEAD>` its `headRefOid`.

   - **Critical-path skeptic.**
     What is the smallest usable next result that serves the goal?
     Which work could you remove, combine or run in parallel while delivering every approved outcome?
     Name the wait that most delays the result, the evidence for that dependency, and what can proceed before it clears.
     Which `needs` entries lack evidence of a dependency?

   - **Dropped-work check.**
     Compare the approved requirements with the running plans across the tree.
     Which requirement has no task, no active worker or no next step?
     Compare each running plan with its two preceding saved versions in Dispatch, where available.
     Name outcomes that disappeared or were deferred without a way to restart.
     Distinguish missing work from an approved decision, work a child issue carries, delivered work and work that is still scheduled.
     Name missing `serves` links and links on tasks that no longer deliver their requirement.
     Which task is recorded as running with no step run, commit, review or message since the last goal check?
     For each open task with no worker, why is it not running now?
     If it waits, has the wait cleared, has its own result been delivered, or is the wait unnecessary?
     Weigh starting it against work in progress.
     Name it if it can start without rework.

   - **Loop breaker.**
     Which earlier shortcut causes repeated work, lost results or a longer wait?
     Name the repeated step and its observed cost, or say how to measure it.
     Compare fixing it now with delivering the next result first.
     For a continuous integration failure or merge conflict, show where it recurred and how it affected delivery.

3. **Cross-check findings.**
   Start three new `task(agent="goal-council")` subagents together, one per perspective.
   Give each the same record references, role prompt sections, pull request step and perspective.
   Paste all three members' round-one findings directly into each prompt.
   Ask each to read the spec, plans, steps and pull requests again as in round one, and then answer the others from the records and explain which approved outcomes each proposal delivers.
   Use `wait` until all three respond.

4. **Decide from the evidence.**
   Reread the approved spec and running plans as in step 1.
   Read any version that changed.
   Choose a change if it helps the team deliver the approved spec in full.
   Name the record that contradicts each council finding you set aside.
   Keep a `needs` entry only when a record shows the dependency, and remove unsupported entries from the plan you register.
   A change adds only work covered by the approved spec.
   If a person asks for work outside the approved spec, send that person a proposed spec change.

5. **Register at most one plan change.**
   If you choose a change, start from the plan Legion runs.
   If its live document has unrelated draft edits, keep the draft and record why no change took.
   Pass `--summary '<what changed>, <finding it serves>, <why>'` when you save.
   Use one `dispatch doc-edit` batch with the live `--precondition-json '{"document":"<TOKEN>"}'`.
   If no plan document exists, use `dispatch artifact` to create `plan.md` with the same summary flag.
   If the token is stale, reread the plan before saving.
   Compare the exact saved version with the running plan, including tasks and plan-defined roles.
   After the council's last reply, and before `register_plan`, read the spec's `Approval:` line and `read_record` with `plan_in_force: true` on each issue under the root, and the plan version each record names: a version approved while the council ran changes what you register.
   If they still support the change and the saved version contains only the intended changes, give it to Legion.
   Pass `issue`, `artifactId` and the saved `version` to `register_plan`.
   Confirm the result with `read_record` with `plan_in_force: true`.

6. **Read the current state.**
   Use the running plan and current records after any registration attempt.
   List the next required results and each hold on the work.
   Give each hold one line with a link to its evidence, its start time and who can act.
   The evidence link is a `dispatch://` reference or a URL.
   For an issue's record or step runs, the link is `dispatch://<KEY>`.
   For a hold where one issue blocks another, link the record of the blocking issue, `dispatch://<BLOCKER>`, not the record of the blocked issue.
   The start time is when the hold began, as Dispatch records it.
   Write it in RFC 3339 to the second, such as `2026-12-24T16:41:37Z`.
   For an issue that another issue blocks, the start time is when Dispatch last added the blocker to the blocked issue's `blocked_by`:

   - Read the blocked issue's events with `dispatch api --path '/api/v2/issues/<KEY>/events?limit=200'`.
     `items` holds them oldest first, at most 200 at a time; while you hold fewer than `total`, read the next page with `&offset=<events held>`.

   - Keep only the `issue.created`, `issue.updated` and `issue.closed` events, and drop each `issue.updated` or `issue.closed` whose `payload.changed` is present and does not list `blocked_by`.
     Each event you keep holds in `payload.blocked_by` the issue's blockers after that event.

   - Go through the kept events of all pages in `seq` order, and find the last one whose `payload.blocked_by` names the blocker when the kept event before it did not.
     Before `issue.created` the list is empty.
     The `created_at` of the event you find is the start time.

   Write `unknown` only if no record gives the time.
   For a list you confirm is empty, write `None`.

7. **Write `goal-check.md`.**
   Use the form in `skill://legion-goal-check/assets/goal-check.md` and name the spec and plan versions the council read.
   Use `Plan: default task\` for a confirmed default task, or `Plan: unavailable\` if you could not read the plan.
   If the decision uses a newer spec, add `Decision spec version: <N>\` below `Spec version:`.
   Read `date -u` for `Checked at`.
   Keep `Outcome` at or below 800 characters.
   In `Outcome`, name the plan version Legion took, the change, the finding and why.
   If nothing changed, write `No change: <reason>`, including any refusal.
   If you could not confirm the result, say what remains unconfirmed and why.
   Use `dispatch artifact --issue <ROOT> --name goal-check.md --content-file <FILE>` for a first write.
   The first creation can appear to people or sessions that follow the issue.
   To replace a version, read its `Document token:` with `dispatch doc-read --issue <ROOT> --artifact goal-check-md`.
   Add `--force --precondition-json '{"document":"<TOKEN>"}'` to the upload.
   Leave recipients unspecified and read the recipients line after each write.
   Upload the replacement without `--summary`.
   A summary names the version, and Dispatch shows named versions to subscribers.
   If a replacement names recipients or gives no audience, report the response.
