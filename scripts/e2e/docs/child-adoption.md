# child-adoption.sh

- `child-adoption.sh`

  a labelled root still queued in admission, which a person then makes a child of a live tree, joins that tree and runs there, driven through the whole daemon `legion start` boots, over a PostgreSQL the caller names and a `nats-server` of the run's own:
  Dispatch's re-parent event adopts the queued root into the tree without freeing a slot.
  The adopted child waits in `admission.waiting` until a person moves the seeded child to backlog.
  It then starts planning on that freed slot, with its own architect;
  `release_children` adopts one the daemon saw no re-parent of before it answers, from todo, from backlog (writing todo, whose event runs it) and from the state INFRA-214 reached (backlog, label off, todo), each then waiting for a slot of its own, and the old linger's close stops none of it;
  a todo root under an unreleased child of the live tree is recorded but waits in no line, even with a slot free and a root of its own parked between it and the tree, until its release, and its own todo child waits with it, is refused 409 `CHILD_IN_OTHER_TREE` naming it and the held root when released alone, and joins the tree with it;
  such a root takes the free slot once a person moves an ancestor out from under the tree, unrecorded or recorded;
  a root that ran as a tree of its own is never held so, and takes the free slot;
  and a child recorded in another live tree is refused 409 `CHILD_IN_OTHER_TREE` naming it and that tree, with nothing changed or written

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [LEGION_E2E_NATS_BIN=<nats-server>] bash scripts/e2e/child-adoption.sh     # → "child adoption e2e: PASS in <n>s", exit 0
```

Runs on any Linux host with `go`, `git`, `jj` 0.38 or later (the daemon's boot refuses to start without them), `awk` and `python3` (for [`lib/loopback-dsn.py`](./lib/loopback-dsn.md#libloopback-dsnpy)) — no Docker, no cluster.
`LEGION_TEST_PG_DSN` is required and names the PostgreSQL the daemon migrates and runs on;
the script starts none, so CI's service, a devbox container and a pod's own embedded PostgreSQL all satisfy it on a loopback address.
The DSN's host must be loopback: `prerequisites` refuses one that is not with exit 2, before the driver is built and before the broker starts.
The broker is the run's own: the `nats-server` `LEGION_E2E_NATS_BIN` names, or the `v2.15.4` that `packages/envoy` pins, which the script builds into a directory of its own, started with JetStream on a port the kernel picks for it (`-p -1`, read back from its log) and stopped on any exit.
The four checks below are [`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh)'s.

| check | what it holds |
| :--- | :--- |
| `prerequisites` | `LEGION_TEST_PG_DSN` is set (the DSN itself is not printed), `go`, `awk` and `python3` are on PATH, the DSN names a loopback host ([`lib/loopback-dsn.sh`](./lib/loopback-dsn.md#libloopback-dsnsh)'s `require_loopback_dsn` reads it, and a host that is not `127.0.0.1`, `localhost` or `::1` ends the run with exit 2 before the driver is built), and a `nats-server` is named or built |
| `broker` | that `nats-server`, with JetStream, listening on a loopback address of the run's own and ready |
| `driver` | a test binary of `TestAQueuedRootUnderALiveTreeJoinsItLive` (`internal/daemon/child_adoption_live_test.go`, `-tags e2e`) |
| `proof` | the eleven steps below, each printing what it drove and what it read back between its own `== <name>` and `ok <name>` |

The driver boots the whole daemon through `run`, the function `legion start` calls, with an admission cap of 3 and a linger of eight seconds.
It seeds T, the live tree, in `awaiting_children` with no slot.
The default task has a saved, undelivered planning start held on T's seeded child.
T's design gate is approved, and its planner and architect have that version recorded as their baseline.
The boot relaunches T's unfinished architect claim, which the driver registers over the worker stream and HTTP routes.
The seeded child and two other roots, X and Y, occupy all three slots.
Step 1 moves the seeded child to backlog, step 2 moves Y to backlog, and step 5 moves X to backlog.
The cap counts every issue the daemon has started, a child's first phase among them, so each queued root waits in `admission.waiting` while every slot is held, and each child a release adopts into T waits there for a slot of its own.
Adopting C does not interrupt active work or free a slot.
C waits for the seeded child's slot, then keeps T's saved planning start held until step 4 moves C, the last open child, to backlog.
T then takes a slot and returns to `planning`.
C stays open through steps 2 to 4.
No re-parent event puts D or E under T in the daemon's Dispatch mirror, and each release reads an older issue sequence than the mirror has.
Without C, T could take a freed slot ahead of the newly adopted child.
In step 2 D takes Y's slot.
In steps 3 and 4 the newly adopted child takes the slot of the child that T's architect moves to backlog.
At the end of step 4 only T and X hold slots.
Once step 5 frees X's slot, only T holds a slot, leaving two free.
Each of steps 5 to 7 starts its children on free slots and moves them to backlog.
Steps 9 to 11 each free the slot that the preceding step's root took.
The daemon records the issues it adopts from their Dispatch envelopes on the `ENVOY_NOTIFICATIONS` stream.
T's architect calls each release with a grant from its registered session.
For a backlog move by that architect, the driver delivers the Dispatch event with the architect's session as actor.
A step reads `GET /legion/v1/state` for `admission.waiting` and each issue's phase, generation, slot, architect and planner claim;
`POST /legion/v1/children/rerun` answering 409 `CHILD_RUNNING`, not 403 `ISSUE_OUTSIDE_TREE`, as the route-visible proof that a running issue is in T;
what the daemon wrote to the Dispatch stand-in; and, for tree membership, which no route shows, the daemon's own record of the issue in its PostgreSQL.
Step 4 also reads the outbox table, for the rows the old linger queued.
Each child a step reads back as running in T is in `planning` with its planner's claim, on a slot of its own and out of `admission.waiting`, and holds its own architect's claim, which the fake runtime was asked to launch:
a child's first phase start starts its own architect beside the worker of its first step.
A child read back as waiting for a slot is `admitted` in `admission.waiting`, with no slot, no architect and no launch of one.
For each of its backlog moves, T's architect first calls `POST /legion/v1/children/rerun`.
The route returns 409 `CHILD_RUNNING` and the stand-in takes no write.
The driver then delivers the architect's `backlog` event at the next sequence and observes the child at `done` with no slot.

| step | driven by | read back as |
| :--- | :--- | :--- |
| `queued-root-leaves-the-line` | C labelled todo with no parent, then re-parented under T, each by a `notifications.dispatch.issue.…` envelope; a person then moves T's seeded child to backlog | C first queues as a root, then is recorded in T's tree at the same generation it later runs; it remains `admitted` and in `admission.waiting` with no slot and no architect launch until the seeded child is `done` and has no slot; C starts planning with its own architect, and `admission.active` is exactly C, X and Y; T remains in `awaiting_children` with no slot; over three seconds C keeps its slot and architect, stays out of the line and remains in T's tree; T's architect receives a `child-status` notice that C joined T's tree from the admission queue |
| `release-adopts-from-todo` | D labelled todo; the stand-in alone shows it todo under T; T's architect's `POST /legion/v1/waves/release` of D; then Y moved to backlog by envelope, which frees its slot | 200, and as it answers, before any further envelope, D recorded in T's tree and waiting for a slot; no status write taken by the Dispatch stand-in; once Y's slot is free, D running in T |
| `release-adopts-from-backlog` | F labelled todo, then moved to backlog by envelope (it lingers); the stand-in alone shows it in backlog under T; the release of F; then the echo of the release's write (actor `legion-daemon:<project>`, status todo, the next sequence); then T's architect's backlog of D | 200, and as it answers F recorded in T's tree, at `done` in backlog with no linger, and the stand-in took the release's PATCH to `todo`; after the echo, F waiting for a slot in T; once D is in backlog, F running in T on D's slot |
| `release-adopts-infra-214-state` | E labelled todo, moved to backlog (it lingers), its label taken off and moved back to todo, each by envelope; the stand-in alone shows it todo under T; the release of E inside its linger; then T's architect's backlog of F; at the step's end, its backlog of E, then its backlog of C | E todo at `done` and out of the line before the release (INFRA-214's state); 200, E recorded in T's tree and waiting for a slot; once F is in backlog, E running in T on F's slot; past its old linger's deadline plus an outbox poll, the old `linger_close` row run and gone, E still in `planning` with its planner's claim at the generation the release gave it, no `tree_close` supervise row and no `workspace_remove` row of E queued after the release, and no suspension, release or tree cleanup of E asked of the fake runtime; once E and C are in backlog, T takes a slot for its saved planning start |
| `held-under-an-unreleased-child` | P on the stand-in alone, backlog under T, never recorded; H labelled todo under P, by envelope; then X moved to backlog by envelope, which frees its slot; then the release of H; then T's architect's backlog of H | H recorded as a root of its own but not in `admission.waiting`, with no slot and no architect; once X's slot is free, over three seconds, `admission.active` T's alone of cap 3, nothing waiting, and H still with no slot and no architect; then 200, H recorded in T's tree under P, running in T; then H at `done` with no slot |
| `child-of-an-ancestry-held-root-waits-with-it` | P3 on the stand-in alone, backlog under T, never recorded; H3 labelled todo under P3, then K3 labelled todo under H3, each by envelope; then the release of K3 alone; then the release of H3; then T's architect's backlog of K3; then its backlog of H3 | H3 recorded as a root of its own, T on the Dispatch chain it records; K3 recorded in H3's tree under H3; over three seconds, with two slots standing free (`admission.active` T's alone of cap 3), H3 and K3 each out of `admission.waiting`, with no slot, no architect and no launch of one; the release of K3 409 `CHILD_IN_OTHER_TREE` whose message names K3 and H3, K3's record as it was (H3's tree, parent, phase, status, generation, sequence) and no status write taken by the Dispatch stand-in; then the release of H3 200, and as it answers H3 and K3 both recorded in T's tree, H3 under P3 and K3 under H3; K3 runs in T on a free slot while H3's default task waits at its first start; H3 stays `admitted` out of `admission.waiting` with no slot, architect or architect launch; once K3 is in backlog, H3 runs in T on a slot of its own |
| `ancestry-held-past-a-parked-root-on-its-chain` | Q6 seeded as a root of its own in backlog (phase `done`, no parent recorded), shown on the stand-in backlog under T; P6 on the stand-in alone, backlog under Q6, never recorded; R6 labelled todo under P6, by envelope; then the release of R6; then T's architect's backlog of R6 | Q6 recorded in its own tree; over three seconds, with two slots standing free (`admission.active` T's alone of cap 3), R6 not in `admission.waiting`, with no slot, no architect and no launch of one; R6 recorded as a root of its own, T on the Dispatch chain it records, past Q6; then 200, and as it answers R6 recorded in T's tree under P6, then running in T; then R6 at `done` with no slot |
| `ancestry-held-root-queues-once-its-parent-leaves` | P2 on the stand-in alone, backlog under T, never recorded; H2 labelled todo under P2, by envelope; then P2 moved to no parent, on the stand-in and by P2's own envelope (status backlog, no parent, unlabelled) | H2 recorded as a root of its own, T on the Dispatch chain it records; over three seconds, with two slots standing free (`admission.active` T's alone of cap 3), H2 not in `admission.waiting`, with no slot, no architect and no launch of one; after P2's envelope, within the bounded wait, H2 holding one of those slots with its architect's claim, the fake runtime asked to launch H2's architect, H2 in `admission.active` and out of `admission.waiting`, recorded in its own tree with T on no chain it records, and P2 still unrecorded |
| `a-root-that-ran-keeps-queueing` | H2 moved to backlog by envelope, which frees its slot; a tree lifecycle seeded under R's key, as R's own run would have left it, R never recorded; P4 on the stand-in alone, backlog under T, never recorded; R labelled todo under P4, by envelope | H2 with no slot; within the bounded wait, R holding a free slot with its architect's claim, the fake runtime asked to launch R's architect, R in `admission.active` and out of `admission.waiting`, recorded in its own tree with T on no chain it records: not held under T, whose release would refuse it |
| `ancestry-held-root-queues-once-a-recorded-ancestor-leaves` | R moved to backlog by envelope, which frees its slot; Q seeded as T's child in backlog (phase `done`), shown on the stand-in backlog under T; P5 on the stand-in alone, backlog under Q, never recorded; H5 labelled todo under P5, by envelope; then Q moved to no parent, on the stand-in and by Q's own envelope (status backlog, no parent, unlabelled) | R with no slot; Q recorded in T's tree; H5 recorded as a root of its own, T on the Dispatch chain it records, through Q; over three seconds, with two slots free, H5 not in `admission.waiting`, with no slot, no architect and no launch of one; after Q's envelope, within the bounded wait, H5 holding one of those slots with its architect's claim, the fake runtime asked to launch H5's architect, H5 in `admission.active` and out of `admission.waiting`, recorded in its own tree with T on no chain it records, and P5 still unrecorded |
| `release-refuses` | H5 moved to backlog by envelope, which frees its slot; U seeded as a second live tree in a free slot, with G recorded as its child in backlog; the stand-in shows G in backlog under T; the release of G | H5 with no slot; 409 `CHILD_IN_OTHER_TREE` whose message names G and U; G's record as it was (U's tree, parent, phase, status, generation, sequence); no status write taken by the Dispatch stand-in |

What the proof stands in for lies outside the change:
the broker is a native `nats-server`, Dispatch is the board the whole-daemon drivers share (`liveDispatch`, in `internal/daemon/dispatch_board_test.go`), which holds each issue's status, parent and labels, answers the issue reads the release and the event preparation make, 404s an issue it does not hold, lists no issues at boot and records every write the daemon makes, Envoy's listener is the package's `noticeListener`, GitHub knows each repository's default branch, takes each issue branch the workflow creates and knows no pull request, the two Apps' tokens are placeholders, and no agent runs:
each claim is launched by the package's fake runtime, which provisions each claim's workspace in its own pod, so no host clone is made.
T's saved planning wait, its slotted child, X and Y, step 7's Q6, step 9's tree lifecycle under R, step 10's Q and step 11's U and G are seeded through the store.
The configuration load, the store and its migrations, the HTTP API, the claim supervision, `openWorkflow`, the JetStream consumers and the outbox lanes are the real ones.
`CHILD_ADOPTION_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, kept and printed) keeps the transcript, the `nats-server`'s log and the daemon's own, which the driver writes through `LEGION_E2E_DAEMON_LOG`.
