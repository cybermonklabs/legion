# controller-feeds.sh

Run this proof in a Linux build Job with the inputs described in [live-rig.sh](lib/live-rig.md).
The run uses the checkout's Envoy listener, Dispatch server and Oh My Pi plugins with a scripted model.

```sh
bash scripts/e2e/controller-feeds.sh
bash scripts/e2e/controller-feeds.sh --control inherited-level
bash scripts/e2e/controller-feeds.sh --control deletion-audience-after
bash scripts/e2e/controller-feeds.sh --control ordinary-route
```

The run creates two projects whose daemons publish no controller session to Dispatch because Priority 0 authority is off.
Each controller still takes its Envoy role.
The driver writes through the Dispatch HTTP application programming interface and counts copies and turns in the controller transcripts.

- Project A gets nine messages: creation, close, own priority level, inherited priority level, priority title, rank, a new member, a departing member and deletion.

- Project B gets four messages: priority title, rank, a new member and deletion.

- A status change to in progress, a comment, a plan write and a priority owner change add no copy.

- An issue created while A's role is unclaimed reaches the next controller once.
  The driver switches project A to operator-started controllers and verifies that the listener reports the role unclaimed.
  It switches back to daemon-started controllers under a short session age limit, so the keeper starts a new session without stopping the architect.

- An issue created while A's holder is unresponsive waits and reaches it once after its process restarts.

Each immediate copy starts a separate turn.
For each retained copy, the driver checks for one transcript card and the same event ID in a request to the model.
A startup turn can include the card.

Each control applies one source edit in a scratch copy and runs the same proof.
It succeeds only when the driver fails at the expected check.

- `creation`, `close`, `own-level`, `inherited-level`, `title`, `rank`, `joining`, `leaving`, `deletion`, `unclaimed-role` and `unresponsive-holder` each remove one copy for project A.

- `deletion-audience-after` reads the audience after deletion.
  Neither project gets a deletion message.

- `copy-twice` sends the same event twice under different delivery keys.
  The controller's inbox contains both copies.

- `no-name` removes the issue name.
  `no-change` leaves the name but omits what happened.

- `ordinary-route` sends a second copy on the ordinary issue topic.
  The driver finds it in the notification stream.

`CONTROLLER_FEEDS_EVIDENCE_DIR`, if set, names an evidence directory for one run.
Use a separate directory per control.
The directory contains the source and server revisions, the proof log, and the source edit for a control.
The normal run prints `controller feeds e2e: PASS` on success.
