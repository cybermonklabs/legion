---
name: using-dispatch
description: "Use when searching Dispatch for existing work, recording accepted work, choosing a record, reporting a result, tracking a wait or checking who receives a write."
---

# Using Dispatch

Keep the request, decisions and outcome in the work's record, so another reader can continue from it.

**Done when:** For each item you take on, the record shows an outcome, work in progress or a wait.
Each needed answer, approval or action from a person has an open ask.

## 1. Find the existing record

1. **Search first.**
   Run `dispatch search` and read relevant matches, their parent issues, current status and recent events.
   Open an issue with `dispatch read --issue KEY`.
   Read related items Dispatch suggests after a write.
   If Dispatch suggests a search it could not complete, skip that search.
   If Dispatch cannot complete your search, treat the result as unknown.
   Continue without a result. Do not retry or reword the failed search before continuing.

2. **Reuse the issue that covers the work.**
   Create an issue only when none covers the deliverable.
   If you ruled out related issues, link the one closest to the deliverable from the new issue.

3. **Fold duplicates into the issue with the spec.**
   Copy what only the duplicate holds, then close it with a link to the kept issue.
   If someone else holds the duplicate's claim or a workflow manages it, report the duplication on the duplicate issue. Do not close it.

Link from the work record to the answer that settled the ask: the person's or their proxy's answer, not a retelling.
Ask again only if the facts that decided it change.

- Fix defects where your credentials and security boundaries permit.
  Get the person's approval first if the fix needs it.
  An existing issue or an issue still waiting for its workflow to start is not a reason to delay the fix.

- Tell agents already changing the same files what you intend to change.

## 2. Put each item where it belongs

| Record | When and why to use it |
| --- | --- |
| Issue | One deliverable, its goal and current state. |
| Document | The current spec or design and other text a person needs to understand or decide the work. |
| Plan task | Accepted work and its skills and guides; keep decisions in the task's thread. |
| Comment | A finding, evidence summary or discussion tied to an issue or document block. |
| Message | An answer to a person or information they need now; link to the recorded decisions. |
| Ask | A question, approval or act needed from a person; read `skill://asking-well` before sending. |
| Result | The observed outcome of a check at the revision you examined. |

To read a plan task's thread or comments for your role, use `dispatch api --path /api/v1/issues/KEY/comments`.
The response includes open and resolved threads.
For a plan task, find its quoted text in `anchor.quote` and read the replies.
For comments to your role, match `mentions[].target` to `role:<name>`.

1. **Record the work.**
   Record each item you take on in its plan before you start the work.
   If issue creation suggests related issues, read each with `dispatch read --issue KEY` before creating the plan.
   To create a plan, run `dispatch artifact --issue KEY --name plan.md --path FILE`.
   To edit the plan, run `dispatch doc-edit` with `--artifact plan-md`.
   Do not change the plan just because the work passes to the next phase.
   For architectural work, use `--components-json` on `dispatch issue` or `dispatch issue-update` to attach the affected components.
   Attach the root issue to its components before splitting the work.
   Follow the issue's workflow for claims and status changes.

2. **Record changes to the work.**
   Handle a person's later request that changes the deliverable as a spec change (`skill://dispatch-writing-specs`).
   Open a separate issue only if the person needs to see or decide that work separately.

3. **Answer status questions.**
   Give progress toward the goal, work left and each blocker's cause.
   Include a revised plan only if asked.
   If you report the same state again, explain why it persists or what has changed since your last update.

4. **Record check results.**
   Put results on the issue that owns the work.
   Use `dispatch result` for the requested check rather than its prerequisites.
   Record a pass only after the named check finishes and passes at the revision you tested.
   While it is pending, record the wait on that issue without calling `dispatch result`.

5. **Check the record before ending a turn.**
   Read the plan, the issues you own and the open asks for your work.

## 3. Check who receives the write

Read the audience and delivery state in the response to your write.
If the response omits the audience or says it is unknown, do not infer that nobody will receive the write.
A queued delivery is pending, not received.
A link to an issue does not notify anyone by itself.

## 4. Keep waits visible

- **A person's answer.**
  Check open asks before asking or reporting a wait.
  If an open ask already requests the answer or action, link it from the work record.
  Edit the existing ask to correct the same question; leave it alone if it needs only a reminder.
  Resolve it when no longer needed unless the person asked to keep it open.

- **A service or agent.**
  Track waits for CI, a runtime, an agent or the broker in the tool for that service or agent.
  Use Dispatch asks for people, not for that wait.

- **An issue dependency.**
  Record it with `dispatch issue blocker add` and retain it while the dependency holds.
  When replacing it, add the replacement before running `dispatch issue blocker remove` on the old link.
  Both commands work without a prior list read.
  For a code dependency, stack the branches instead only if the deployment permits it.

- **Deploy waits and dependencies.**
  Read `skill://using-dispatch/references/deploy-dependencies.md` for deploy waits, resource dependencies within or across updates, cross-program reads, stack references and dependent previews.
  Also read it before deciding to close a deployment defect or to merge or accept a change after its dependent preview fails.

## 5. Put each file where it belongs

1. Keep code in its repository.
   Read `dispatch artifact --help` for the upload limit for the file type.
   Attach other cited files within that limit to the work's record with `dispatch artifact`.

2. Put text people must find through Dispatch search in a Dispatch Markdown document.

3. For any file larger than 25 MiB, use the storage your deployment names and link it from the work's record.
