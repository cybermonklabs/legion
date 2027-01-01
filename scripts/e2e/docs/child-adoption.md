# child-adoption.sh

`//scripts:child_adoption_test` boots the daemon through the same `run` function as `legion start`.
The driver uses the real HTTP API, PostgreSQL store, outbox, and JetStream consumers.
It supplies a Dispatch stand-in, an Envoy listener stand-in that accepts and records notices, GitHub responses, and a runtime that records launch requests.

The driver seeds three slotted trees and holds controller ticks.
The live tree's Dispatch plan names its two adopting children with `child_issue`.
For each update it publishes, the driver advances the Dispatch issue's row and event history together, then publishes the committed event to JetStream.
From `two-roots-fill-the-slots` on, the Dispatch stand-in also answers the listing of the project, which a boot reads, and of an issue's children, which a stop reads.

| Step | What the driver checks |
| :--- | :--- |
| `queued-root-leaves-the-line` | The labelled root first waits for a slot. A parent-only update moves its record to the live tree at the new parent. The typed parent keeps its original slot, and the child waits while all three slots are held. Parking the spare tree frees the slot that the child takes. The child moves to `in_progress` and gets its own architect claim and launch. Any remaining admission line entry shows that the child already holds its slot. The parent architect's topic gets no `child-status` notice. |
| `reparented-root-waits-for-a-slot` | A second re-parented root joins the same tree and waits in `admission.waiting` with neither slot nor architect. Parking the first child frees the slot the second child takes. The second child gets its own architect and releases its slot when parked. The parent keeps its original slot throughout. |
| `held-under-an-unreleased-child` | A labelled issue under a parked, unrecorded descendant stays in its own tree, outside the admission line, with neither slot nor architect even after a slot frees. |
| `child-of-an-ancestry-held-root-waits-with-it` | A child joins the ancestry-held root's tree. Both remain outside the line, and neither gets a slot or architect while slots are free. |
| `ancestry-held-past-a-parked-root-on-its-chain` | The recorded chain crosses a parked root that has its own tree. The new root stays outside the line with neither slot nor architect while slots are free. |
| `ancestry-held-root-queues-once-its-parent-leaves` | Detaching an unrecorded ancestor removes the live tree from the waiting root's chain. The root keeps its own tree, takes a free slot, and gets its own architect. The ancestor stays unrecorded. |
| `a-root-that-ran-keeps-queueing` | A root with an existing workflow lifecycle takes a free slot in its own tree even though its Dispatch parent sits under the live tree. |
| `ancestry-held-root-queues-once-a-recorded-ancestor-leaves` | Detaching a recorded ancestor frees the held root to take a slot in its own tree with its own architect. The intermediate ancestor stays unrecorded. |
| `ancestry-held-root-queues-when-its-parent-closes-and-leaves` | One ordinary `issue.closed` event closes and detaches an unrecorded ancestor. When the close is stored, its queued descendant is still at revision 1 in Dispatch and in the local record. After delivery the descendant keeps its own tree, drops the old live tree from its chain, takes a free slot, and launches its own architect. The worker reads the stored close event once. |
| `committed-descendant-stop-survives-close-and-detach` | One write closes and detaches a labelled ancestor, removes its label, and records the descendant's stop. The driver delivers only the close event. The daemon recovers the stop from the descendant's history. The descendant stays `todo` with no slot, architect launch, or `in_progress` write throughout the settling window. |
| `descendant-label-removal-survives-close-and-detach` | Two label-only updates remove the queued descendant's Legion label at revision 2 and restore it at revision 3. The driver withholds both notifications and delivers the ordinary close and detach of its unlabelled ancestor. The worker takes the descendant's own stop from revision 2. The descendant stays `todo` with no slot, architect launch, or `in_progress` write. |
| `two-roots-fill-the-slots` | Two labelled roots take the two free slots, so every slot is held. |
| `a-todo-read-before-the-park-above-it` | An issue without the label stands under one of the two roots. The driver parks that root, which stores the `issue.stopped` notice on the issue, then labels the issue and sets it to `todo`. It delivers only the event of the `todo`, and the events of the park and the notice after the issue starts. The issue keeps its own tree, takes the slot that the parked root left, and gets one architect launch. |
| `a-park-that-dispatch-cannot-show-at-a-restart` | The same park and `todo` below the other root, with the daemon down. When the daemon starts again, the Dispatch stand-in answers 503 for the workflow of the parked root. The issue gets no architect launch. Once Dispatch answers, the daemon's timed retry takes the park, and the issue starts in its own tree in the slot that the parked root left. |
| `a-park-and-a-todo-in-each-order-during-a-restart` | Two new roots hold slots while the daemon is down. Under one of them the park comes before the `todo` of the issue below it, and that issue starts in its own tree in a free slot. Under the other the park comes after the `todo`, and that issue gets no slot, no architect launch and no `in_progress` write while a slot stands free. |

The Bazel target starts PostgreSQL and supplies its address to the script.
For a direct run, supply a [loopback PostgreSQL](lib/loopback-dsn.md) address.
The script exits 2 during prerequisites if the address is outside loopback.
The script starts a NATS server of its own with JetStream on a loopback port.

```sh
bazel test //scripts:child_adoption_test
```

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  bash scripts/e2e/child-adoption.sh
```

The [proof script](../child-adoption.sh) runs `TestAQueuedRootUnderALiveTreeJoinsItLive` with the `e2e` build tag.
The Bazel target supplies the driver and NATS binary.
For a direct run, the script builds the driver and uses `LEGION_E2E_NATS_BIN` when supplied.
Otherwise it builds the NATS version pinned by Envoy.
The script prints the evidence directory and accepts `CHILD_ADOPTION_EVIDENCE_DIR` to set it explicitly.
The directory holds the transcript, proof output, NATS log and daemon log from the [shared runner](lib/live-daemon-proof.md).
