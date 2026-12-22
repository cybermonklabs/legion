# controller-feeds.sh

Run this proof in a Linux build Job with the inputs described in [live-rig.sh](lib/live-rig.md).
The run uses the checkout's Envoy listener, Dispatch server and Oh My Pi plugins with a scripted model.

```sh
bash scripts/e2e/controller-feeds.sh
bash scripts/e2e/controller-feeds.sh --control no-role
bash scripts/e2e/controller-feeds.sh --control post-delete
bash scripts/e2e/controller-feeds.sh --control ordinary-route
```

The run creates two projects whose daemons publish no controller session to Dispatch because Priority 0 authority is off.
Each controller still takes its Envoy role.
The driver writes through the Dispatch HTTP application programming interface and counts copies and turns in the controller transcripts.

- Project A gets six messages: issue creation, issue close, priority level, priority title, priority membership and priority deletion.
- Project B gets three messages: priority title, priority membership and priority deletion.
- A status change to in progress, a comment, a plan write and a priority owner change add no copy.
- An issue created while A's role is unclaimed reaches the next controller once. The operator forgets the suspended session and retires the claim. The daemon's keeper launches its replacement.
- An issue created while A's holder is unresponsive waits and reaches it once after its process restarts.

Each immediate copy starts a separate turn. For each retained copy, the driver checks for one transcript card and the same event ID in a request to the model. A startup turn can include the card.

Each control makes a scratch copy of the checkout, applies one source edit and builds Dispatch again.
`no-role` removes the role destination and the driver's first issue starts no controller turn.
`post-delete` calculates the deleted priority's audience from the live graph and the deletion reaches neither project.
`ordinary-route` adds a second send on the ordinary issue subject and the driver finds it in the notification stream.
A control succeeds only when the driver fails for that reason, not when a build or the rig fails.

`CONTROLLER_FEEDS_EVIDENCE_DIR`, if set, names an evidence directory for one run.
Use a separate directory per control.
The directory contains the source and server revisions, the proof log, and the source edit for a control.
The normal run prints `controller feeds e2e: PASS` on success.
