---
name: using-dispatch
description: "Use when searching Dispatch for existing work, recording accepted work, choosing a record, reporting a result, tracking a wait or checking who receives a write."
metadata:
  plugins: pi-dispatch pi-envoy claude-code-dispatch claude-envoy codex-dispatch codex-envoy
---

# Using Dispatch

**Done when:** For each item you take on, the record shows an outcome, work in progress or a wait.

## 1. Find the existing record

1. **Search first.**
   Run `dispatch search` and read relevant matches, their parent issues, current status and recent events.
   Open an issue with `dispatch read --issue KEY`.
   If Dispatch cannot complete your search, treat the result as unknown.
   Continue without a result. Do not retry or reword the failed search before continuing.

2. **Reuse the issue that covers the work.**
   A new issue is only for a deliverable that no issue covers.

3. **Fold duplicates into the issue with the spec.**
   Copy what only the duplicate holds, then close it with a link to the kept issue.
   If someone else holds the duplicate's claim or a workflow manages it, report the duplication on the duplicate issue. Do not close it.

Link from the work record to the answer that settled the ask: the person's or their proxy's answer, not a retelling.

- Fix defects where your credentials and security boundaries permit.
  Get the person's approval first if the fix needs it.
  An existing issue or an issue still waiting for its workflow to start is not a reason to delay the fix.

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
For a plan task, find its quoted text in `anchor.quote` and read the replies.
For comments to your role, match `mentions[].target` to `role:<name>`.

1. **Record the work.**
   Record each item you take on in its plan before you start the work.
   To create a plan, run `dispatch artifact --issue KEY --name plan.md --path FILE`.
   To change the plan, see "Change a document" below.
   For architectural work, use `--components-json` on `dispatch issue` or `dispatch issue-update` to attach the affected components.
   Attach the root issue to its components before splitting the work.
   Under `depends_on:`, write each edge on a line of its own with its kind, as in `  api: build`, sorted by target.
   With no edge, write `depends_on: {}`.
   An edge is `build` where the note's code imports or may import the target's code.
   An edge is `runtime` where the component reaches the target only as it runs: events, HTTP calls, a deploy, a wire contract.
   An edge of both kinds is `build`.

2. **Record changes to the work.**
   Handle a person's later request that changes the deliverable as a spec change (`skill://dispatch-writing-specs`).

3. **Answer status questions.**
   Give progress toward the goal, work left and each blocker's cause.

4. **Record check results.**
   Put results on the issue that owns the work.
   Use `dispatch result` for the requested check rather than its prerequisites.
   Record a pass only after the named check finishes and passes at the revision you tested.
   While it is pending, record the wait on that issue without calling `dispatch result`.

### Change a document

Choose the way by what you have:

- **Some words to change:** run `dispatch doc-edit` with `replace` on those words.

- **A file that you keep:** save the whole file under the document's name, with the token of the version that the file came from:
  `dispatch artifact --issue KEY --name plan.md --path FILE --precondition-json '{"document":"sha256:…"}'`.
  The `dispatch doc-read` or the upload of that version printed that token as `Document token:`.
  Keep the token that the upload prints for the next save.

Update your file before the save in each of these cases:

- You do not have that token, or the upload printed none.

- You ran `dispatch doc-edit` since then.
  The token that `dispatch doc-edit` prints is for the next `dispatch doc-edit`.

- The save answered `PRECONDITION_FAILED`: somebody changed the document or commented on it after that token, and nothing was written.

To update your file:

1. Read the document with `dispatch doc-read`.
   Its text ends before the last `Document token:` line above the comments, and the text of a version ends before the last such `Content:` line.

2. Compare it with the version that your file came from.
   That is the read that you made your file from, or `dispatch doc-read --issue KEY --artifact plan.md --version <n>` where an upload printed version `<n>`.
   If you have neither, or your file came from no version of the document, compare the document with your file:
   keep each passage that your file lacks, unless you removed it yourself.
   Where both hold a passage in different words, take the document's, unless you changed it yourself.
   Keep what only your file has, if you wrote it since.

3. Put each difference in your file, deletions too.
   Ignore the state and the answer of an ask, which only a version shows.
   If no text differs, a comment changed the token: leave your file as it is.

4. Save the file with the token of that read.

A new token with your old file removes what others wrote, and Dispatch does not refuse that save.

Leave text that did not change in place.
If you delete it and insert it again, it gets new block ids and its comments lose their place.

## 3. Check who receives the write

Read the audience and delivery state in the response to your write.
If the response omits the audience or says it is unknown, do not infer that nobody will receive the write.
A queued delivery is pending, not received.
A link to an issue does not notify anyone by itself.

## 4. Keep waits visible

- **A person's answer.**
  Check open asks before asking or reporting a wait.
  If an open ask already requests the answer or action, link it from the work record.
  Edit the existing ask to correct the same question.
  Resolve it when no longer needed unless the person asked to keep it open.

- **A service or agent.**
  Track waits for CI, a runtime, an agent or the broker in the tool for that service or agent.
  Use Dispatch asks for people, not for that wait.

- **An issue dependency.**
  Record it with `dispatch issue blocker add` and retain it while the dependency holds.
  When replacing it, add the replacement before running `dispatch issue blocker remove` on the old link.
  For a code dependency, stack the branches instead only if the deployment permits it.

- **Deploy waits and dependencies.**
  Read `skill://using-dispatch/references/deploy-dependencies.md`.
  Also read it before deciding to close a deployment defect or to merge or accept a change after its dependent preview fails.

## 5. Put each file where it belongs

1. Keep code in its repository.
   Read `dispatch artifact --help` for the upload limit for the file type.
   Attach other cited files within that limit to the work's record with `dispatch artifact`.

2. Put text people must find through Dispatch search in a Dispatch Markdown document.

3. For any file larger than 25 MiB, use the storage your deployment names and link it from the work's record.
