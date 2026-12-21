---
name: using-dispatch
description: "Use when searching Dispatch for existing work, recording accepted work, choosing a record, reporting results, keeping a wait visible or checking who a write notifies."
---

# Using Dispatch

Keep the request, decisions and outcome in the work's record, so another reader can continue from it.

**Done when:** accepted work has a record, its state is current, and each needed answer has an open ask.

## 1. Find the existing record

1. Search Dispatch before planning, starting work, filing an issue, asking a person or posting a finding.
2. Read relevant hits and their parent issues, including status and recent events.
3. Read related records suggested by a write's answer.
4. Use the existing issue when it covers the work. Record what you found or fixed there.
5. Cite an answered ask when it answered your question, and ask again only when its underlying facts or factors changed.
   An answer settles only the question it answered. Never call the person's words a rule unless they did.
   Cite the person's own words, never a spec's or a proxy's restatement of them: link them, and quote them only outside a spec.
   An answer the person's proxy gives on an ask settles that ask's question. Where it quotes the person's earlier words, cite those words for what they say, not the proxy's reading of them.
6. Create an issue only when no existing issue covers the deliverable. Link the nearest issue you ruled out.

If search fails on Dispatch's side or gets no answer (`SEARCH_BUSY`, `SEARCH_TIMEOUT`, `SEARCH_ITEMS_NOT_FILLED`, `INTERNAL`, another 5xx, or a timeout), the result is unknown: go on without it.
Do not repeat or reword that search now.
`dispatch issue` and `dispatch ask` check for related items on their own.
If that check says its search failed or did not answer, do not run the search it offers now either.
Fix a refusal of your input (exit 2, or a code such as `INVALID_QUERY`) and run again.

An existing issue is not, by itself, a reason to wait or leave a defect unfixed: fix it in any repository your credentials reach.
Coordinate with an agent working on the same files through its supported message route.

For duplicates, keep the issue with the spec.
Copy what only the duplicate holds before closing it with a link to the kept issue.
For an issue under managed workflow or another holder's claim, report the duplicate there instead of closing it yourself.

Use the `dispatch` command for operations it supports.
Read each command's `--help` for query patterns, arguments, calling forms, limits and errors.
Use the API only for an operation the command does not offer.

## 2. Put each item where it belongs

| Record | When and why to use it |
| --- | --- |
| Issue | One deliverable, its goal and current state. Reuse it rather than creating a second work list. |
| Document | The spec and other text a person needs to understand or decide the work. Keep the current design here. |
| Plan task | Accepted work on the issue, its applicable skills and guides, and later decisions that change that task. |
| Comment | A finding, evidence summary or discussion tied to the issue or a document's relevant block. |
| Message | An answer to a person or information they need now. Link recorded decisions instead of making messages their only record. |
| Ask | A question, approval or act needed from a person. Read `skill://asking-well` before sending it. |
| Result | Evidence for a check at the head examined. Include the actual outcome, not an intended run. |

Record each accepted request before work starts.
For work on an issue, add or update its plan task.
For a separate deliverable, use an issue.
Use an ask only when a person's answer is needed.
Attach architectural work to its components, the root issue first.
Update a component's note front matter (`paths`, `parent`, `depends_on`) when its code layout or dependencies change.

Put results and done reports in the work's own record, not in an ask or a thread reply.
Summarize evidence there and link its stored files.
A status answer says progress against the goal, remaining work and blockers.
Read the plan, your issues and open asks before ending the turn.
Each accepted item needs a current outcome, work in progress or a recorded wait.
Follow the issue's workflow for claims and status changes.

## 3. Check who receives the write

Read `skill://using-dispatch/references/write-audience.md` before a Dispatch write or when you check who received one.
Read it also when you pass an identifier to a `dispatch` command.
When a repeated agent habit could work through product support, fix Dispatch rather than inventing another prose restriction.

## 4. Keep waits visible

Read `skill://using-dispatch/references/waits.md` when you record, report or resolve a wait.
Read it before you open an ask, contact someone about a pending answer or approval, or change a `blocked_by` link.
Read it for release or deploy dependencies between changes, including defects in the workflow that applies them.

## 5. Put each file where it belongs

Read `skill://using-dispatch/references/files.md` when you choose where to put a work file or how to make it searchable in Dispatch.
