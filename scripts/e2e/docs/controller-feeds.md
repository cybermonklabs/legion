# controller-feeds.sh

Run this proof in a Linux build Job with the inputs described in [live-rig.sh](lib/live-rig.md).
The run uses the checkout's Envoy listener, Dispatch server and Oh My Pi plugins with a scripted model.
`LIVE_RIG_LISTENER=checkout` and `LIVE_RIG_DISPATCH=checkout` give the Go driver the listener at `LEGION_E2E_ENVOY_LISTENER` and the server at `LEGION_E2E_RIG_DISPATCH_BINARY`.
The driver runs `TestControllerFeedsLive`.
The scratch Dispatch server needs `DISPATCH_CONTROLLER_FEED_WRITES=on` to create feed rows.

```sh
bash scripts/e2e/controller-feeds.sh
bash scripts/e2e/controller-feeds.sh --control inherited-level
bash scripts/e2e/controller-feeds.sh --control deletion-audience-after
bash scripts/e2e/controller-feeds.sh --control ordinary-route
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

Each control applies one source edit in a scratch copy and runs the same proof.
The driver must exit 1 at the expected Go assertion, and the rig must finish teardown.

- `creation` drops the role delivery of A's creation copy.
  The row stays in Dispatch, and no controller input carries its event ID.

- `close`, `own-level`, `inherited-level`, `title`, `rank`, `joining`, `leaving`, `unclaimed-role` and `unresponsive-holder` each remove one row for project A.
  The lookup for that case must report a missing row.

- `deletion` removes the deletion row for A alone.
  A must report zero copies of the deletion, and B must still report four feed messages that each started a turn.

- `deletion-audience-after` reads the audience after deletion.
  Both projects must report zero copies of the deletion.

- `copy-twice` sends the same event twice under different delivery keys.
  The controller's inbox contains both copies.

- `no-name` removes the issue name.
  `no-change` leaves the name but omits what happened.

- `ordinary-route` sends a second copy on the ordinary issue topic.
  The driver finds it in the notification stream.

`CONTROLLER_FEEDS_EVIDENCE_DIR`, if set, names an evidence directory for one run.
Use a separate directory per control.
The directory contains the source and server revisions, the proof log, and the source edit for a control.
Each control prints its scratch checkout path and removes the checkout at exit.
The normal run prints `controller feeds e2e: PASS` on success.
