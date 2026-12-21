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
| Comment | A finding, evidence summary or discussion tied to the issue or a document's relevant block; an answer to a person, or information they need now. Link recorded decisions instead of making a comment their only record. |
| Ask | A question, approval or act needed from a person. Read `skill://asking-well` before sending it. |
| Result | Evidence for a check at the head examined. Include the actual outcome, not an intended run. |

A comment reaches each agent session or role it mentions in the mode that `dispatch comment --delivery btw|aside|steer` names; Dispatch steers when the call names none.
To write to one agent session in its own conversation, which belongs to no issue, use `dispatch comment --session <id>`: it needs a credential holding the person scope, and it mentions that session alone.
`dispatch comment --reply-to <id>`, a whole comment id with no issue, project or ref, posts in the conversation of the comment it names, a direct conversation's included.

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
Do not assume a stored post or a queued delivery reached its recipient.

Dispatch shows the author. Start with the content, without introducing yourself or your role.
Read `skill://plain-words` for descriptive links and text a reader can understand without your context.
Dispatch resolves a unique id prefix of at least eight hex digits, both in a `dispatch` command and in the text it renders.
Give a person a link and words that describe it, never a bare id or an invented deep link.
When a repeated agent habit could work through product support, fix Dispatch rather than inventing another prose restriction.

## 4. Keep waits visible

A wait on a person's answer or approval needs an open ask.
Check your open asks before reporting that wait.
A question buried in prose, a thread reply or a resolved ask is not an open ask.
Keep an existing open ask current instead of repeating it in a comment.
Resolve your ask when it becomes unnecessary, unless the person asked to keep it open.

CI, a runtime and another agent use their own wait protocols, not asks.
A pending broker request already uses the broker's approval protocol.
Do not create a duplicate Dispatch ask for it.

A wait on another issue goes in a `blocked_by` link, which holds the dependent's start until that issue is `done`.
No agent removes a link to end the wait.
For code the work builds on, a branch stacked on the other issue's unmerged branch can replace the link where your deployment's instructions allow it.
Add a link with `dispatch issue blocker add --issue <KEY> --blocked-by <KEY>`, and remove one with `dispatch issue blocker remove`.
Each changes only the links it names and keeps every other link, so read no list first.
To move a wait to another issue, add the new link first, then remove the old one, so the issue always has a blocker.

A wait that only another change's deploy needs, where the same deployment workflows apply both changes, is the one exception: it takes no `blocked_by` link and holds no start, merge or acceptance.
The dependent starts at once and merges when its own work is done.
A wait on any other deploy, such as another project's release or a vendor's deploy of its own service, keeps its usual route.
A data dependency inside the existing credential authority boundary orders the two deploys:

- Keep a reviewed scoped provider or secret-store read with its real preview, missing-value handling and secret marking, one mechanism in preview and update, and only the credential-preview skips the code has now (such as a helper whose preview makes no credential call).
  No publication stack or broader producer-state or key access replaces it.
  A future or unlisted read keeps the same boundary, and a common state store or a plain output grants no access.

- The read checks the actual resource property the dependent needs, never a literal or a code marker.
  While that property is stale, preview still reads it, and only the update refuses it until the producer applies.
  Supply no fake value and no missing-resource fallback.

- A separately reviewed stack reference inside that boundary is permitted, never required.
  Read it with a required getter such as `GetStringOutput`: an absent output is unknown at preview and refused at update.
  The producer exports the resource's actual property, because outputs can change even when an update fails.

- For a new producer read through such a reference, code waits keep their rules.
  The deployment initializes the producer's empty stack, as an authorized identity with its declared secrets provider, before every dependent preview those rules permit, stacked work included.
  That preview has only reviewed reads and no stack write, declares every resource and supplies no fake value.
  Report missing initialization as a defect of the deployment workflow, and add no hold: the red preview is its symptom.

- A real scoped read whose preview fails because the resource is absent keeps the read and its failure.
  Add no unknown value, read skip, omitted resource, broader access, CI waiver, link, park, scheduled wait, merge or acceptance hold, or defect-closure gate.
  Record and investigate the actual program or workflow defect.
  Ordinary CI and merge rules decide the dependent's merge: a preview that turns green once the producer deploys can let it merge, but proves no preview independence and closes no defect.
  Only an authorized repair whose real preview passes while the resource is still absent closes it.
  Research the concrete path before you escalate a design, scope, authority or check choice; a hypothetical case supplies none.

- Two changes of one program need no read where one update orders them: the second builds on the first's code by the rules for code, and Pulumi orders the update by an input, or `dependsOn` where no input shows the order.
  Where the second needs the first applied in an earlier, successful update, report that as a defect of the deployment workflow, and add no hold.

A reported defect's fix is its own delivery: ordinary CI, not the fix, decides the dependent's merge, and the dependent's acceptance does not wait on it.

## 5. Put each file where it belongs

Code and scripts belong on a branch of their repository, under that repository's rules.
Attach any other file the work cites to its Dispatch record with `dispatch artifact`, within the size limits that `dispatch artifact --help` gives.
Search reads Markdown documents and no other file, so put text that a reader should find by search in a Markdown document.
Put a file larger than the most Dispatch takes for any file (25 MiB) in storage the deployment names, and link it from the work's Dispatch record.
A public gist substitutes for neither the repository branch nor the Dispatch record.
