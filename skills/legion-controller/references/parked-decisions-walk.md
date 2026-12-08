# The parked-root walk

Read this at every start and on each `tick`.
Before step 1, read the definitions this walk uses in `skill://legion-controller/references/parked-decisions.md`.
Its first paragraph defines a parked tree.
Step 2 of its [Deciding](skill://legion-controller/references/parked-decisions.md#deciding) section defines a root's park and your own hold.

1. List the parked roots: `dispatch issues --project <PROJECT> --status backlog --label legion --all`, then with `--status icebox`.
   Keep those `read_state` records at `phase: done`.

2. Read each root, then each issue under it, level by level (`dispatch issues --project <PROJECT> --parent <KEY> --all`).

3. A decision is an event by a `user`, newer than the root's park and every `Parked decision read:` comment on its issue, of type `artifact.approved`, `artifact.changes_requested`, `ask.answered`, `ask.resolved` or `comment.created`.
   Skip an `artifact.approved` that is the person's own handover.
   It is the person's own handover when each of these holds:

   - The event's `actor.kind` is `user`, and its `actor.id` is not empty.

   - Its `payload.kind` is `person`, or its payload has no `kind`.

   - Its `payload.carries_version` is `null`, or its payload has no `carries_version`.

   - The root has no parent or a parent of another project, and the event's `payload.artifact_id` is the root's `primary_artifact_id`.
     Read `primary_artifact_id` with `dispatch api --path '/api/v1/issues/<root>'`.
     Use section "Reading Dispatch's API" of `skill://legion-controller/references/session.md`.

   Read no words of `payload.reason` to decide this.
   When a read this needs fails, judge the event.
   Find an ask or comment's id under `Open asks:` or with `dispatch search`; `dispatch read --ref dispatch://<KEY>/ask/<id>` prints its `Ask id:`.

4. Decide each tree's decisions as [Deciding](skill://legion-controller/references/parked-decisions.md#deciding) says.

5. For each root that is your own hold and had no decision this walk, check its wait:
   for an event's key, in either form, read what its reference names;
   for any other mark, judge the cause by step 3 of `skill://legion-controller/references/escalation.md#an-escalated-hold` (a missing `capabilities` row proves nothing, since a parked tree runs no session).
   When the event has happened or the cause is gone, `set_status` the root to `todo`, at its `sequence` (`skill://legion-controller/references/session.md#sequence`), with a comment that cites the mark and what you checked.
   Otherwise move nothing, and name the root and its wait in your summary.
