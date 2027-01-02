# controller-inbound-rig.sh

The rig starts a scratch Legion stack with a real daemon, the checkout's Envoy listener, and a controller running the checkout's Oh My Pi plugins.
Every case also starts the checkout's Dispatch server (`startControllerInboundRig`), so the controller's claim comes from edge authority, as in production.
The rig runs Dispatch and the listener with the controller delivery gate on (`DISPATCH_CONTROLLER_DELIVERY_GATE=on`), creates the `ENVOY_CONTROLLER_FEED_RECEIPTS` stream from the topology's declaration, and reads a probe receipt back before any step, as production runs them.
That Dispatch reads the receipt stream, a right no released grants hold, so the script sets `LIVE_RIG_GRANTS=checkout` unless the caller sets it, and the rig renders the checkout's own grants.
The branch needs legion #16278 (Task A), which adds the gate and the stream; it does not build on a main without it.
The model is the rig's scripted stand-in in every case.

Install dependencies with `bun install --frozen-lockfile`.
Set `LEGION_TEST_PG_DSN` to a scratch PostgreSQL server on loopback and `LEGION_OMP_PATH` to the native Oh My Pi executable.
Leave `LEGION_E2E_MODEL_KEY_FILE` and `LEGION_E2E_MODEL_KEY_COMMAND` unset.
[`lib/live-rig.sh`](./lib/live-rig.md#liblive-rigsh) describes the remaining inputs and evidence files, and how the run builds the checkout's listener and Dispatch server.

```sh
bash scripts/e2e/controller-inbound-rig.sh
bash scripts/e2e/controller-inbound-rig.sh --case delivery-gate
bash scripts/e2e/controller-inbound-rig.sh --case messages
bash scripts/e2e/controller-inbound-rig.sh --case pause-resume
```

With no arguments the script runs every case and keeps their verdicts: it exits 1 if any case failed, else 2 if any case refused to run (a missing input, for example), else 0.
Set `CONTROLLER_INBOUND_EVIDENCE_DIR` to keep evidence in a chosen directory.
A run of every case uses `delivery-gate`, `messages` and `pause-resume` subdirectories.
The selected test must start and print its own Go pass line.

## Delivery gate

`TestControllerRigDeliveryGateOnLive` starts the rig and nothing else, so it proves the rig itself comes up with the gate on and the receipt stream readable.
Its control is the same run with `CONTROLLER_INBOUND_FEED_RECEIPTS=off`, which leaves the stream out: the rig must fail at its start-up receipt read (`receipt read: ENVOY_CONTROLLER_FEED_RECEIPTS is not readable at rig start`).
`CONTROLLER_INBOUND_DELIVERY_GATE=off` starts Dispatch and the listener without the gate, for diagnosis only; no proof runs with it.

## Messages

An agent sends a role message and a session message, mentions the controller in Dispatch, and replies to its Dispatch thread.
The daemon operator sends a task.
A person sends a direct Dispatch message, mentions the controller role in a comment, and replies to its Dispatch thread.
The proof looks for one transcript input and a model reply on the same branch for each of these eight sends.

The proof also checks Dispatch's ordinary comment and question-answer copies, an invalid direct-message mode, and the automatic Search intake route.
The Search intake case uses the Dispatch API, with a separate addressed send to the same session after that session becomes the controller.

## Pause and resume

An operator pause holds new launches and leaves the running controller alone: the rig checks that the pause records no stop and waits on nothing, that the same controller session holds its claim during the pause, and that it registers the same session again after resume.
An addressed marker before the pause, one during it and one after resume each reach the listener's stream and the controller transcript once.
Neither audience contains a pause or resume notice.

```sh
bash scripts/e2e/controller-inbound-rig.sh --control pause
bash scripts/e2e/controller-inbound-rig.sh --control resume
bash scripts/e2e/controller-inbound-rig.sh --control pause --fixture
```

Each control restores one old automatic notice, the patch `controls/controller-inbound-s7/<control>.patch`, in a separate source copy.
With `--fixture`, the checkout itself must be a clean commit whose change over its parent is exactly that patch, and the proof runs on it as it is.
It succeeds only if the proof fails, with its own `--- FAIL` line, after it sees one copy in the listener and one transcript card for that notice and both audience assertions complete, and teardown succeeds.
A patch that does not apply, or a fixture commit that is not exactly the patch, runs nothing: the control prints `control could not be applied` and exits 2, not 1, so a stale patch never reads as a blind proof.
A run that refuses (exit 2) leaves the control at exit 2 too.
Give each control a fresh evidence directory and leave `LIVE_RIG_PREBUILT` unset, so it builds the mutated sources.
Its directory includes `mutation.diff`, `install.log` (not with `--fixture`), `fixture.txt` (with it), `control.log` and `proof.log`.
[`lib/controller-rig.sh`](./lib/controller-rig.md#libcontroller-rigsh)'s `controller_rig_control` runs each control, as it runs the feed proof's.

Run [the two-project feed proof](./controller-feeds.md) separately to exercise the three routine feeds and controller-role recovery.
