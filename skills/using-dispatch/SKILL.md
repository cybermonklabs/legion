---
name: using-dispatch
description: "Use when searching Dispatch for existing work, recording accepted work, choosing a record, reporting a result, tracking a wait or checking who receives a write."
---

# Using Dispatch

Keep the request, decisions and outcome in the work's record, so another reader can continue from it.

**Done when:** Every accepted item has an outcome, work in progress or a recorded wait.
Each needed answer, approval or action from a person has an open ask.

## 1. Find the existing record

1. **Search first.**
   Run `dispatch search` and read relevant matches, their parent issues, current status and recent events.
   Open an issue with `dispatch read --issue KEY`.
   Read related items Dispatch suggests after a write.
   If Dispatch could not search for related items, skip its suggested search for now.
   If Dispatch cannot complete the search, treat the result as unknown and continue without it.
   Skip retries and rewording for now.

2. **Reuse the issue that covers the work.**
   Create an issue only when none covers the deliverable.
   If you ruled out related issues, link the nearest one from the new issue.

3. **Fold duplicates into the issue with the spec.**
   Copy what only the duplicate holds, then close it with a link to the kept issue.
   If someone else holds the duplicate's claim or a workflow manages it, report the duplication on that issue instead of closing it.

Cite the person's or their proxy's answer on the ask that settled the question.
Ask again only if the facts that decided it change.

- Fix a defect where your credentials, the person's approval and security boundaries permit, even if an issue already exists or waits for admission.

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

**Read issue threads.**
Use `dispatch api --path /api/v1/issues/KEY/comments` for open and resolved threads.
For a plan task, match the task under `anchor.quote` and read its replies.
For comments addressed to you, match `mentions[].target` to your role in the same response.

1. **Record the work.**
   Record each accepted item in its plan before starting work on it.
   If issue creation suggests related issues, read each with `dispatch read --issue KEY` before creating the plan.
   To create a plan, run `dispatch artifact --issue KEY --name plan.md --path FILE`.
   To edit the plan, run `dispatch doc-edit` with `--artifact plan-md`.
   Leave the plan unchanged by a phase handoff.
   Attach architectural work to its components with `--components-json`, and attach the root issue before splitting the work.
   Follow the issue's workflow for claims and status changes.

2. **Record changes to the work.**
   Treat a person's later request that changes the deliverable as a change to the spec.
   Open a separate issue only if the person needs to see or decide that work separately.

3. **Answer status questions.**
   Give progress toward the goal, work left and each blocker's cause.
   Include a replan in the answer only if asked.
   If you repeat a line from your last update, give its cause or say what changed.

4. **Record check results.**
   Put results on the issue that owns the work.
   Use `dispatch result` for the requested check rather than its prerequisites.
   Record a pass only after the named check finishes and passes at the revision you tested.
   While it is pending, record the wait on that issue without calling `dispatch result`.

5. **Check the record before ending a turn.**
   Read the plan, your issues and open asks.

## 3. Check who receives the write

Read the write's audience and delivery state.
Treat a missing or unknown audience as unknown, and a queued delivery as pending rather than received.
A link to an issue does not notify anyone by itself.

## 4. Keep waits visible

- **A person's answer.**
  Check open asks before asking or reporting a wait.
  If an open ask already requests the answer or action, link it from the work record.
  Edit the existing ask to correct the same question; leave it alone if it needs only a reminder.
  Resolve it when no longer needed unless the person asked to keep it open.

- **A service or agent.**
  Use the tool that already tracks the CI, runtime, agent or broker wait.
  Use Dispatch asks for people, not for that wait.

- **An issue dependency.**
  Record it with `dispatch issue blocker add` and retain it while the dependency holds.
  When replacing it, add the replacement before running `dispatch issue blocker remove` on the old link.
  Both commands work without a prior list read.
  For a code dependency, stack the branches instead only if the deployment permits it.

- **Deploy waits and dependencies.**
  Read `skill://using-dispatch/references/deploy-dependencies.md` for any deploy wait, for resource dependencies within or across updates, or for cross-program reads, stack references and dependent previews.
  It also covers defect closure, merge and acceptance after a dependent preview fails.

## 5. Put each file where it belongs

1. Keep code in its repository.
   Attach other cited files to the work's record with `dispatch artifact`; read `dispatch artifact --help` for the upload limit for the file type.

2. Put text people must find through Dispatch search in a Dispatch Markdown document.

3. For any file larger than 25 MiB, use the storage your deployment names and link it from the work's record.
