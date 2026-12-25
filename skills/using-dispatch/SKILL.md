---
name: using-dispatch
description: "Use when searching Dispatch for existing work, recording accepted work, choosing a record, reporting results, keeping a wait visible or checking who a write notifies."
---

# Using Dispatch

Keep the request, decisions and outcome in the work's record, so another reader can continue from it.

**Done when:** Each accepted item has an outcome, work in progress or a recorded wait.
Each needed answer, approval or action from a person has an open ask.

## 1. Find the existing record

1. **Search first.** Read relevant `dispatch search` matches, their parent issues, current status and recent events.
   Read the related items Dispatch suggests after you write a record.
   For an issue, use `dispatch read --issue KEY`.
   If Dispatch could not search for related items, do not run the search it suggests now.
   If Dispatch cannot complete the search, its result is unknown, not empty.
   Continue without it. Do not retry or reword it now.
2. **Reuse the issue that covers the work.** Create an issue only when none covers the deliverable.
   If you ruled out related issues, link the nearest one from the new issue.
3. **Fold duplicates into the issue with the spec.** Copy what only the duplicate holds, then close it with a link to the kept issue.
   If someone else holds the duplicate's claim or a workflow manages it, report the duplication on that issue instead of closing it.

Cite the answer on the ask that settled the question, the person's or their proxy's, not someone else's account of it.
Ask again only when the facts that decided the answer change.

- Do not delay a fix just because an issue already exists. Fix it in any repository your credentials reach.

- Tell agents already changing the same files what you intend to change.

## 2. Put each item where it belongs

| Record | When and why to use it |
| --- | --- |
| Issue | One deliverable, its goal and current state. Reuse it rather than creating a second work list. |
| Document | The spec and other text a person needs to understand or decide the work. Keep the current design here. |
| Plan task | Accepted work on the issue, its applicable skills and guides, and later decisions that change that task. |
| Comment | A finding, evidence summary or discussion tied to the issue or a document's relevant block; an answer to a person, or information they need now. Link recorded decisions instead of making a comment their only record. |
| Ask | A question, approval or act needed from a person. Read `skill://asking-well` before sending it. |
| Result | The observed outcome of a check at the revision you examined. |

A comment reaches each agent session or role it mentions in the mode that `dispatch comment --delivery btw|aside|steer` names; Dispatch steers when the call names none.
To write to one agent session in its own conversation, which belongs to no issue, use `dispatch comment --session <id>`: it needs a credential holding the person scope, and it mentions that session alone.
`dispatch comment --reply-to <id>`, a whole comment id with no issue, project or ref, posts in the conversation of the comment it names, a direct conversation's included.

Record accepted work in its plan before you start.
If a new issue's creation reply suggests related issues, run `dispatch read --issue KEY` for each before creating the plan.
Create a new plan with `dispatch artifact --issue KEY --name plan.md --path FILE`.
To edit it, use `dispatch doc-edit` with `--artifact plan-md`.
A phase handoff does not change the issue's plan.
Attach architectural work to its components with `--components-json`.
Attach the root issue before splitting the work.
Write `depends_on` on one line, each edge with its kind, as in `{api: build, bus: runtime}` or `{}`.
An edge is `build` where the note's code imports or may import the target's code.
An edge is `runtime` where the component reaches the target only as it runs: events, HTTP calls, a deploy, a wire contract.
An edge of both kinds is `build`.
Follow the issue's workflow for claims and status changes.
Answer a status question with progress toward the goal, work left and blockers.
Keep results on the issue that owns the work.
Use `dispatch result` for the requested check, not for completed prerequisites.
Record a pass only after the named check finishes and passes at the revision you tested.
When that check is still waiting, record the wait on its issue without calling `dispatch result`.

Before ending a turn, check the plan, your issues and open asks.

## 3. Check who receives the write

Read the write's audience and delivery state.
If the audience is missing or unknown, do not infer that nobody will be notified.
A queued delivery is not a receipt.
A link to an issue does not notify anyone by itself.

## 4. Keep waits visible

- **A person's answer.** Check open asks before asking or reporting a wait.
  If an open ask already requests the needed answer or action, link it from the work record.
  Edit the ask to correct the same question, not to send a reminder.
  Resolve it when it is no longer needed, unless the person asked you to keep it open.

- **A service or agent.** Use the tool that already tracks the CI, runtime, agent or broker wait.
  Do not open a Dispatch ask for that wait.

- **An issue dependency.** Record it with `dispatch issue blocker add`.
  Do not remove a blocker to end the wait.
  When replacing a blocker, add the replacement before removing the original.
  Use `dispatch issue blocker remove` to remove the old link. Neither command requires a list read first.
  For a code dependency, stack the branches instead only if the deployment permits it.

- **A deploy dependency.** When the same workflows deploy both changes and only the deploy needs the other change, order the deploys by the resource dependency.
  Add no blocker and no start, merge or acceptance hold.
  For other deploy waits, use the same route as for the issue, the person or the service you wait on.
  If one update orders both changes, use a resource input or `dependsOn` instead of a separate read.
  For a read across programs, use the same reviewed read of the actual resource property in preview and update.
  Preserve the credential scope, missing-value handling, secret marking and existing preview exceptions for credentials.
  A separately reviewed stack reference within that scope is optional.
  With a stack reference, require the actual resource output.
  If that output is absent, leave it unknown in preview and refuse the update.
  Do not use an output change as proof the producer applied successfully.
  For a new stack reference, configure the deployment workflow to initialize the producer's empty stack before every allowed dependent preview, including stacked changes.
  Use the producer's authorized identity and declared secrets provider in that step.
  Declare every resource in the dependent preview without writing stack state.
  If the property is stale, keep the preview read and refuse the update until the producer applies.
  If preview fails because the resource is absent, keep the failed read.
  Investigate and report the actual program or workflow defect.
  Report missing stack initialization as a workflow defect.
  Do the same if a change needs an earlier change to the same program to succeed in a separate update.
  Do not skip the read, fake a value, broaden access or waive checks.
  Close an absent-resource defect only when an authorized repair passes preview while the resource is still absent.
  Use the dependent change's existing merge checks to decide whether it can merge.
  Do not hold its acceptance for the defect's repair.

## 5. Put each file where it belongs

Keep code in its repository.
Attach other cited files to the work's Dispatch record with `dispatch artifact`.
Read `dispatch artifact --help` for upload limits by file type.
Put text people must find through Dispatch search in a Dispatch document written in Markdown.
If a file is larger than 25 MiB, put it in the storage your deployment names and link it from the work's record.
