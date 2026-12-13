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
5. Cite an answered ask when it settles the question. Ask again only when its underlying facts changed.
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
`GET /api/v2` lists that version's routes; `GET /api/v1` lists the older version's routes.
Never guess a route.
The raw `dispatch api` command accepts only `/api/v1` paths; use a named command for a v2-only operation.
Branch on an error's `code`, not its text.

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

Read the write's answer for the people, roles and sessions it reaches and their delivery state.
A known empty audience says the write has no recipients at that reading.
An absent or unknown audience does not mean nobody.
The answer is a snapshot: a claim or route can change before publication.
The recorded delivery says what arrived.
Read the live command's help when you need its notification rules.
A textual issue reference notifies nobody by itself.
A mention targets the role or session it names, not the owner of an issue mentioned nearby.
Do not assume a stored or queued message was delivered.

Dispatch shows the author. Start with the content, without introducing yourself or your role.
Read `skill://plain-words` for descriptive links and text a reader can understand without your context.
Dispatch resolves a unique id prefix of at least eight hex digits, both in a `dispatch` command and in the text it renders.
Give a person a link and words that describe it, never a bare id or an invented deep link.
When a repeated agent habit could work through product support, fix Dispatch rather than inventing another prose restriction.

## 4. Keep waits visible

A wait on a person's answer or approval needs an open ask.
Check your open asks before reporting that wait.
A question buried in prose, a thread reply or a resolved ask is not an open ask.
Keep an existing open ask current instead of repeating it in a message.
Resolve your ask when it becomes unnecessary, unless the person asked to keep it open.

CI, a runtime and another agent use their own wait protocols, not asks.
A pending broker request already uses the broker's approval protocol.
Do not create a duplicate Dispatch ask for it.
Link a blocking issue when the work depends on it.

## 5. Store files outside Dispatch

Dispatch holds what a person reads.
Code and scripts belong on a branch of their repository, under that repository's rules.
Logs, evidence files, data, HTML, build inputs and outputs, and large files belong in storage the deployment names.
Link those files from the work's Dispatch record.
Neither a Dispatch upload nor a public gist substitutes for the repository branch or deployment storage.

## 6. Force start

1. Use `dispatch force-start --issue <KEY>` to request one eligible run outside capacity.
   `legion issue force-start <KEY>` calls the same Dispatch operation.
   Dispatch authorizes the credential through its explicit `force-start` scope.
   The daemon decides whether the run meets every other start prerequisite.
   The scope bypasses only the admission ceiling and measured capacity signals.
   It bypasses no design gate, dependency, project pause or other start prerequisite.
   It changes neither board rank nor merge preference.
   A numeric P0 classification grants no Force start permission, capacity bypass or merge preference.

2. Use a credential with an explicit grant.
   Deployment configuration seeds one owner's stored explicit grant through `DISPATCH_FORCE_START_OWNER`.
   An unset setting seeds nobody.
   Every other person or token needs an explicit grant or delegation from a current holder.
   Credential kind, controller status and ordinary defaults grant no `force-start` scope.
   A read-only credential cannot use it.

3. Read the command's request id and state.
   Only `started` exits 0.
   `refused` exits nonzero and names the prerequisite.
   `pending` exits nonzero and reports no outcome.
   Recover a pending request with `dispatch force-start --issue <KEY> --request <id>`.
   After an unsettled transport failure, retry with the printed `--key` to recover the same request.
