# controller-feeds.sh

Run this proof in a Linux build Job with the inputs described in [live-rig.sh](lib/live-rig.md).
The run uses the checkout's Envoy listener, Dispatch server and Oh My Pi plugins with a scripted model.
`LIVE_RIG_LISTENER=checkout` and `LIVE_RIG_DISPATCH=checkout` give the Go driver the listener at `LEGION_E2E_ENVOY_LISTENER` and the server at `LEGION_E2E_RIG_DISPATCH_BINARY`.
The driver runs `TestControllerFeedsLive`.
Dispatch writes a project's feed rows only after the project's daemon publishes its controller with a revision (`project_controllers.publication_revision`).
Before the first write the driver waits for that revision in both projects; without it the run fails with `feed switch:`, which is a rig fault and not a control result.

```sh
bash scripts/e2e/controller-feeds.sh
bash scripts/e2e/controller-feeds.sh --control inherited-level
bash scripts/e2e/controller-feeds.sh --control deletion-audience-after
bash scripts/e2e/controller-feeds.sh --control ordinary-route
bash scripts/e2e/controller-feeds.sh --control title --fixture
```

The run creates two projects with Priority 0 authority off.
Each controller holds its Envoy role, and Dispatch refuses a Priority 0 write under that session's credential.
The driver writes through the Dispatch HTTP API and joins the resulting event IDs to the controller inboxes, transcripts and model requests.

- Project A gets nine messages: creation, close, own priority level, inherited priority level, priority title, rank, a new member, a departing member and deletion.

- Project B gets four messages: priority title, rank, a new member and deletion.

- A status change to in progress, a comment, a plan write and a priority owner change add no copy.

- An issue created while A's role is unclaimed reaches the next controller once.
  The driver switches project A to operator-started controllers and verifies that the listener reports the role unclaimed.
  It switches back to daemon mode under a short session age limit and verifies that a different session takes the role.

- An issue created while A's holder is unresponsive waits and reaches it once after its process restarts.

Each immediate copy starts exactly one turn and appears in a model request.
For each retained copy, the driver checks for one inbox envelope, one transcript card and the same event ID in a model request.
A startup turn can include the card.

Each control applies one source edit (`controller-feeds/mutate.py`) and runs the same proof.
Without `--fixture` it edits a scratch copy; with `--control NAME --fixture` the checkout is a commit that already carries that one edit on its parent, and the proof runs on it as it is.
A control whose edit cannot be applied exits 2 (no result): without `--fixture`, when `mutate.py` finds no single site; with `--fixture`, when the commit changes any file other than the one `mutate.py --path NAME` names.
The driver must exit 1 at the expected Go assertion, and the rig must finish teardown.
Dispatch writes feed rows in PostgreSQL: `events_controller_feed()` composes them and `append_controller_feed()` stores them.
The trigger's body is in the newest migration that defines the function (`20270102103936_controller_feed_says_what_changed.up.sql`); `mutate.py` edits that file.
A feed names issues by key and the kind of change, and names no strategic priority.
A priority's line names the issues of the project that serve it and says that the priority was renamed, moved to another rank or deleted (`changes[].field` is `title`, `rank` or `deleted`).
A membership line says that an issue now serves another strategic priority or no longer serves one (`changes[].after` is `serves` or `does not serve`).
The driver matches each row to the write it reports (`payload.write.event_id`), by the write's type, its priority, its change kind and its place between the fixture steps.

- `creation`, `close`, `own-level`, `title`, `rank`, `joining`, `leaving` and `deletion` each stop the trigger from writing one row for project A.
  The lookup for that case must report a missing row.
  `deletion` must also leave B its four feed messages, each of which started a turn.

- `inherited-level` drops the line for the child whose inherited level changed, and keeps the parent's own line.
  The fourth row of A must not match the inherited change.

- `deletion-audience-after` reads the audience of the deleted priority as after its deletion.
  Both projects must report zero copies of the deletion.

- `unclaimed-role` and `unresponsive-holder` settle the held copy as sent, with nothing sent, in the outbox's hold (`waitForHolders` in `outbox/publisher.go`) for a vacant role or a holder that does not answer.
  The driver must find the copy not held for retry after an attempt.

- `copy-twice` sends the creation copy twice under different delivery keys.
  The controller's inbox contains both copies.

- `no-name` removes the issue key and title from the creation line.
  `no-change` leaves them but omits what happened.

- `ordinary-route` sends the creation copy on the ordinary issue topic too.
  The driver finds it in the notification stream.

- `names-priority` adds the priority's id to A's line for the title change.
  The driver must find the priority named in that feed (`feed form:`): a feed names issues and the kind of change, never a strategic priority's id or title.

- `no-kind` leaves "was renamed" out of A's line for the title change.
  The content check of that copy must report the missing words.

`CONTROLLER_FEEDS_EVIDENCE_DIR`, if set, names an evidence directory for one run.
Use a separate directory per control.
The directory contains the source and server revisions, the proof log, and the source edit for a control.
A control without `--fixture` prints its scratch checkout path and removes the checkout at exit.
The normal run prints `controller feeds e2e: PASS` on success.
