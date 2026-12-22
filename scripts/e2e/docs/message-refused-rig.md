# message-refused-rig.sh

- `message-refused-rig.sh`

  the daemon ends, at once and with one ERROR line, an outbox row of each of the nine kinds that publish to a role when the Envoy listener refuses the message for the message itself, on the rig the daemon's live proofs run on ([`packages/daemon/internal/daemon/RIG.md`](../../../packages/daemon/internal/daemon/RIG.md)), driven through the whole daemon `legion start` boots, over a PostgreSQL the caller names, with the Envoy listener release production pins, a `nats-server` of the run's own with the grants production renders, and three real `legion worker-shim` processes around real Oh My Pi sessions with this checkout's two plugins, the merger and the architect of one root in merging and the project's controller:
  the three sessions hold their roles at the listener;
  one row of each kind, each larger than the max payload of the rig's NATS and each set up to reach its publish, goes on the outbox;
  the listener answers each row's publish 413 with NATS's refusal, once;
  each row leaves the outbox;
  the daemon's log holds the refusal's ERROR line once for each row, naming its kind, and no `outbox row failed` line of it;
  and a small role message put on the outbox after them reaches the merger's session.
  Run this live rig remotely, on hosted CI or in a `builds` Job, never in an issue pod.
  All issue roles share the pod's CPU and memory, and building the daemon and listener is heavy.
  Each pane runs on the driver's stand-in.

On the remote runner:

```sh
LEGION_OMP_PATH=/opt/omp/bin/omp \
  LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [LEGION_E2E_NATS_BIN=<nats-server>] bash scripts/e2e/message-refused-rig.sh     # → "message refused rig e2e: PASS in <n>s (evidence: <dir>)", exit 0
```

The live proof of the daemon's answer to a message the listener refuses for the message itself (`notify.ErrMessageRefused`, a 400 or a 413 that carries the listener's own error): the row ends at that run, with the one line `outbox row's message refused by the listener and dropped; no retry of the same message is taken, since the listener refuses it however often it is sent` at ERROR, and is never retried (`messageRefused` and `finishRefused` in `packages/daemon/internal/daemon/outbox.go`, which each such kind's descriptor reads through `validated` in `outbox_descriptors.go`).
The remote Linux runner needs `go`, `git`, `jj` 0.38 or later (the daemon's boot refuses to start without them), `awk`, `tar`, `python3` and `bun` (after `bun install --frozen-lockfile` at the checkout's root).
It also needs an executable Oh My Pi (`LEGION_OMP_PATH`) and a loopback test PostgreSQL (`LEGION_TEST_PG_DSN`), never the live sessions database the file `OMP_SESSION_SQL_DSN_FILE` names.
The rig itself needs no Docker, kube context or tmux.

Every pane's turns go to the driver's own scripted stand-in (`rigModelStandin`), which needs no key and no base URL, so the hosted runner, which takes no secret, runs it, and this starts one run of its row at a branch's head:

```sh
gh workflow run e2e.yaml -R cybermonklabs/legion --ref <branch> -f script=message-refused-rig
```

The nightly run makes it on `main` too, since its row sets no `dispatch_only`.

Its inputs:

- `LEGION_TEST_PG_DSN`, required: the PostgreSQL the daemon migrates and runs on, on a loopback host, refused with exit 2 otherwise; the script starts none and prints none of it.

- `LEGION_OMP_PATH`, required: the Oh My Pi every pane runs, an executable.

- `LEGION_E2E_NATS_BIN`, optional: the nats-server to run; when it is unset, the run builds the nats-server version that [`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh) and `packages/envoy` both pin.

- `MESSAGE_REFUSED_RIG_EVIDENCE_DIR`, optional: the evidence directory, kept and printed, by default a fresh one under `TMPDIR` (or `/tmp` when it is unset).

- `LIVE_RIG_TEST_TIMEOUT`, optional: the driver's `-test.timeout`, `90m` when it is unset.

A run that names a model key (`LEGION_E2E_MODEL_KEY_FILE` or `LEGION_E2E_MODEL_KEY_COMMAND`) is refused at `prerequisites` with exit 2, since nothing would read it.
Any argument is refused with exit 2.
The run fetches the two pinned commits from the checkout's git when it holds them, else from the public repository with no credential, into a git repository of its own, and writes nothing to the checkout's git.
The five checks below are [`lib/live-rig.sh`](./lib/live-rig.md#liblive-rigsh)'s.

| check | what it holds |
| :--- | :--- |
| `prerequisites` | `LEGION_TEST_PG_DSN` on a loopback host, the tools on PATH, the checkout's `node_modules`, an executable `LEGION_OMP_PATH`, a `nats-server` named or built, and the model the run takes, `standin` for this script |
| `pinned-listener` | the listener of `testenvoy.PinnedRevision` built as its image builds it, and the grants of `testenvoy.PinnedGrantsRevision` read into `grants.json` |
| `driver` | a test binary of `TestTheListenersRefusalEndsEveryKindThatPublishesToARoleLive` (`internal/daemon/message_refused_live_test.go`, `-tags e2e`) |
| `proof` | the six steps below, each printing what it read between its own `== <step>` and `ok <step> (<s>s)`; a step that fails prints `FAIL <step> at <assertion> (<s>s)`, naming the assertion `fails` gave, or `FAIL <step> at none of its named assertions (a wait or a read of its own) (<s>s)` where a read of the rig's, the runtime's, the daemon's or the nats-server's failed it, and the next step still runs |
| `teardown` | after the driver exits, whatever its status, no process carries the run's mark |

The driver boots the whole daemon through `run`, the function `legion start` calls, on the rig [`RIG.md`](../../../packages/daemon/internal/daemon/RIG.md) describes.
It seeds one root in `merging`, its merger's claim mid-launch with the task `Reply with the one word READY and nothing else. Call no tool.` pending on it, and its architect's claim mid-launch with no task, as an architect's start leaves it.
It sets `controller: daemon`, so the daemon launches the project's controller through the rig's runtime itself.
Every row addressed to a worker goes to the merger, the notice to the architect and the controller notice to the controller.

Each large row carries one field padded past the max payload the rig's `nats-server` answers its clients: a notice's and a controller notice's reason, a hook prompt's words, a phase-ended message's reason, a cap prompt's body and an update ask's text, and, for the three rows whose executor publishes a message it builds from the pull request's record, that pull request's head.
The listener's forward of such a message to its holder is refused whole, and the listener answers the publish 413 with NATS's refusal (`too large to publish whole: an envelope of <n> bytes against the server's max payload of <m> bytes`).
Every request stays under the listener's own bound on a request's body, 4 MiB, past which it would answer 413 with a text of its own, and the third step holds each answer to NATS's text.
The front every pane and the daemon reach the listener through records every publish and the real listener's answer to it, and the steps count those, so a run whose publishes never reach the listener cannot pass.

| step | read back as |
| :--- | :--- |
| `the-merger-the-architect-and-the-controller-hold-their-roles` | within 3 minutes each of the three claims' sessions has a row of the listener's own session list, `live` and seen since the daemon's boot, and `GET /v1/roles/<token>` names it the role's live holder; the merger and the architect are `ready` or `idle` |
| `each-kind-is-set-up-to-reach-its-publish-past-the-max-payload` | the max payload the rig's `nats-server` answers (`Conn.MaxPayload`); each padded field that plus 64 KiB, and its request under 4 MiB; the merger's claim records an update round, posted to its machine as the daemon's sweep posts a round it opens; pull request 86 recorded open on the issue's own branch, conflicting at a padded head, with a merge forward asked of the merger in `merging` there, and pull request 87 open at another padded head that conflicts, with no merge forward and its conflict notice assigned to the merger; then one row of each of `notice`, `controller_notice`, `merge_queue_removal`, `merge_forward`, `hook_prompt`, `phase_ended`, `cap_prompt`, `role_message` (the conflict notice) and `update_ask`, due at once; the notes name each row, its kind, the topic it publishes to and the size of its padded field |
| `the-listener-answers-each-large-publish-413-once` | within 5 minutes each row has a publish the front carried under its own key, to the topic of the role it is for, a request under 4 MiB, which the listener answered 413 with NATS's refusal; the note quotes each answer, and the evidence keeps every publish of the rows with its answer as `refused-publishes.json`; 70 s after the last of those answers, each row was published once |
| `each-large-row-leaves-the-outbox` | none of the nine rows is on the outbox, each read by its id |
| `the-daemon-logs-each-refusal-once-at-error-and-no-failure` | the daemon's log, read as JSON, holds the refusal's line at ERROR once for each row, naming the row, its kind, the issue, its attempts and an error that carries NATS's refusal, and no `outbox row failed` line naming any of them |
| `a-small-role-message-reaches-the-mergers-session` | a role message to the merger put on the outbox after the nine: within 3 minutes exactly one Envoy card of the merger's session's transcript holds its marker, and the claim still names that session |

The negative control is a run on a copy of the head in which `validated` (`packages/daemon/internal/daemon/outbox_descriptors.go`) does not call `messageRefused`, started on the hosted runner at a branch that holds that copy.
Each large row is then retried on its backoff, and the run fails at the third step, printing `FAIL the-listener-answers-each-large-publish-413-once at 413-once`, at the fourth, printing `FAIL each-large-row-leaves-the-outbox at row-left`, and at the fifth, printing `FAIL the-daemon-logs-each-refusal-once-at-error-and-no-failure at refusal-line`.
Its last line is `message refused rig e2e: FAIL at proof after <n>s (evidence: <dir>)`.

What the proof stands in for lies outside the rig:
GitHub is the REST stand-in the whole-daemon drivers share, so the two pull requests are records the driver writes rather than GitHub's; the daemon's own Dispatch is their board (`liveDispatch`); the update round is one the driver posts, since the rig's runtime reads no drift of any pod; and each pane's model is the stand-in.
The daemon, its store and its outbox, the shims, the Oh My Pi sessions with their plugins, the listener and the nats-server with its grants are the real ones.
`MESSAGE_REFUSED_RIG_EVIDENCE_DIR` keeps what [`lib/live-rig.sh`](./lib/live-rig.md#liblive-rigsh) lists, with the third step's `refused-publishes.json`;
the run's work directory, the listener and the driver among it, is under `TMPDIR` too.
Set `TMPDIR` on the remote runner to storage with room for its builds and caches.
