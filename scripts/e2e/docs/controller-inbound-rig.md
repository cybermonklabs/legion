# controller-inbound-rig.sh

The rig starts a scratch Legion stack with a real daemon, the checkout's Envoy listener, and a controller running the checkout's Oh My Pi plugins.
The messages case also starts the checkout's Dispatch server.
The pause/resume case uses the rig's Dispatch stand-in.
The model is the rig's scripted stand-in in both cases.

Install dependencies with `bun install --frozen-lockfile`.
Set `LEGION_TEST_PG_DSN` to a scratch PostgreSQL server on loopback and `LEGION_OMP_PATH` to the native Oh My Pi executable.
Leave `LEGION_E2E_MODEL_KEY_FILE` and `LEGION_E2E_MODEL_KEY_COMMAND` unset.
The [daemon rig guide](../../../packages/daemon/internal/daemon/RIG.md) describes the remaining inputs and evidence files.

```sh
bash scripts/e2e/controller-inbound-rig.sh
bash scripts/e2e/controller-inbound-rig.sh --case messages
bash scripts/e2e/controller-inbound-rig.sh --case pause-resume
```

With no arguments the script runs both cases and reports failure if either fails.
Set `CONTROLLER_INBOUND_EVIDENCE_DIR` to keep evidence in a chosen directory.
A run of both cases uses `messages` and `pause-resume` subdirectories.
The selected test must start and print its own Go pass line.

## Messages

An agent sends a role message and a session message using its session-bound scratch broker credential.
Each listener endpoint first refuses a request from that credential naming a different sender session.
The same agent mentions the controller in Dispatch and replies to its Dispatch thread.
The daemon operator sends a task.
A person sends a direct Dispatch message, mentions the controller role in a comment, and replies to its Dispatch thread.
The proof looks for one transcript input and a model reply on the same branch for each of these eight sends.
It also reads every new receipt in that controller session's inbox.
The listener's direct send must have a stored receipt and a transcript card with the same event ID.
The person's native direct message has no transcript card. The proof joins its stored receipt to the turn by the Dispatch message ID, the destination session and the exact body.
Every new receipt must match one of the eight inputs, at most once per input.

```sh
bash scripts/e2e/controller-inbound-rig.sh --control inbox-only
```

The control stores a second copy of the direct send in the real inbox.
It requires the transcript to retain exactly eight inputs and turns and the inbox assertion to reject that copy.
Use a fresh evidence directory and leave `LIVE_RIG_PREBUILT` unset.

The proof also checks Dispatch's ordinary comment and question-answer copies, an invalid direct-message mode, and the automatic Search intake route.
The Search intake case uses the Dispatch API.
After the same live session takes the controller role, Dispatch refuses the tagged automatic send and the person's separate addressed aside reaches that session as one model input and one turn.

## Pause and resume

The rig waits for the operator pause to stop the controller and verifies that the same controller session returns after resume.
An addressed marker before the pause and another after resume each reach the listener's stream and the controller transcript once.
Neither audience contains a pause or resume notice.

```sh
bash scripts/e2e/controller-inbound-rig.sh --control pause
bash scripts/e2e/controller-inbound-rig.sh --control resume
```

Each control restores one old automatic notice in a separate source copy.
It succeeds only if the proof sees one copy in the listener and one transcript card for that notice, both audience assertions complete, and teardown succeeds.
Give each control a fresh evidence directory and leave `LIVE_RIG_PREBUILT` unset, so it builds the mutated sources.
Its directory includes `mutation.diff`, `install.log`, `control.log` and `proof.log`.

Run [the two-project feed proof](./controller-feeds.md) separately to exercise the three routine feeds and controller-role recovery.
