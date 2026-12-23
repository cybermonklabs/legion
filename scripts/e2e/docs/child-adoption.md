# child-adoption.sh

A queued root joins a live tree when a person changes its Dispatch parent.
The proof also checks when an issue stays out of the admission line because a Dispatch ancestor belongs to a live tree.

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  bash scripts/e2e/child-adoption.sh
```

Run on Linux with Go, Git, jj, awk and Python 3.
The PostgreSQL URL must name a loopback server.
The script starts a native NATS server using `LEGION_E2E_NATS_BIN` when provided.
It uses the [shared live-daemon harness](./lib/live-daemon-proof.md#liblive-daemon-proofsh) to run `TestAQueuedRootUnderALiveTreeJoinsItLive` with the `e2e` build tag.

The driver seeds live tree T and two other roots X and Y, filling a cap of three.
It reads the state API for slots, waiting issues and architect claims, and PostgreSQL for tree membership.
Dispatch events go through the daemon's real consumer.

| Step | What it checks |
| :--- | :--- |
| `queued-root-leaves-the-line` | A Dispatch parent change adopts queued root C into T; T gives up its slot, C starts on it with its own architect, and T's architect hears that C joined. |
| `reparented-root-waits-for-a-slot` | D joins T without a slot or an architect until Y goes to backlog; T resumes after both C and D go to backlog. |
| `held-under-an-unreleased-child` | H remains out of the line without an architect because its ancestor in T is unrecorded, even after X frees a slot. |
| `child-of-an-ancestry-held-root-waits-with-it` | K3 records in H3's tree; neither takes a slot while H3 remains held under T through an unrecorded parent. |
| `ancestry-held-past-a-parked-root-on-its-chain` | An intermediate parked root does not hide T, so R6 stays out of the line with no slot or architect. |
| `ancestry-held-root-queues-once-its-parent-leaves` | H2 takes a slot and starts as its own root once the unrecorded parent leaves T in Dispatch. |
| `a-root-that-ran-keeps-queueing` | R, which has run as its own tree before, takes a free slot with its own architect. |
| `ancestry-held-root-queues-once-a-recorded-ancestor-leaves` | H5 takes a free slot as its own root when a recorded ancestor leaves T in Dispatch. |

`CHILD_ADOPTION_EVIDENCE_DIR` names the directory for the transcript and the daemon and NATS logs.
The runner creates a fresh directory if the variable is unset.
