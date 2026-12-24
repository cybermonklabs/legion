# message-refused-rig.sh

- `message-refused-rig.sh`

  checks how `legion start` handles a notice Envoy refuses because the message is too large. It uses PostgreSQL on loopback, the checkout's Envoy listener, a NATS server with the rendered grants, and three Oh My Pi sessions: a merger, an architect and the controller.
  the three sessions hold their roles at the listener;
  one row of each kind, each larger than the max payload of the rig's NATS and each set up to reach its publish, goes on the outbox;
  the listener answers each row's publish 413 with NATS's refusal, once;
  each row leaves the outbox;
  the issue holds one Dispatch message per refused row, and no operator alert or controller fallback copy was sent;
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

The daemon treats Envoy's own 400 or 413 as a refusal of that message. It leaves one post on the Dispatch issue for the current architect. It does not queue the same live launch another copy while it finishes the row.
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

- `LIVE_RIG_PREBUILT`, optional: a directory containing `driver` from the checkout and `grants.json` for the pinned grants revision.
  The entry point does not require `envoy-listener` in this bundle.

A run that names a model key (`LEGION_E2E_MODEL_KEY_FILE` or `LEGION_E2E_MODEL_KEY_COMMAND`) is refused at `prerequisites` with exit 2, since nothing would read it.
Any argument is refused with exit 2.
Without a prebuilt bundle, the run fetches the grants pin from the checkout when available, otherwise from the public repository without credentials.
It neither fetches nor builds the pinned listener.
The five checks below are [`lib/live-rig.sh`](./lib/live-rig.md#liblive-rigsh)'s.

| check | what it holds |
| :--- | :--- |
| `prerequisites` | `LEGION_TEST_PG_DSN` on a loopback host, the tools on PATH, the checkout's `node_modules`, an executable `LEGION_OMP_PATH`, a `nats-server` named or built, and the model the run takes, `standin` for this script |
| `pinned-grants` | grants rendered at `testenvoy.PinnedGrantsRevision` or read from a prebuilt `grants.json` with that revision; no pinned listener binary |
| `driver` | a test binary of `TestTheListenersRefusalEndsEveryKindThatPublishesToARoleLive` (`internal/daemon/message_refused_live_test.go`, `-tags e2e`); the proof starts a listener built from the checkout only after checking its revision and clean build |
| `proof` | the eight steps below, each printing what it read between its own `== <step>` and `ok <step> (<s>s)`; a step that fails prints `FAIL <step> at <assertion> (<s>s>)`. The next step still runs. |
| `teardown` | after the driver exits, whatever its status, no process carries the run's mark |

The driver boots the whole daemon through `run`, the function `legion start` calls, on the rig [`RIG.md`](../../../packages/daemon/internal/daemon/RIG.md) describes.
The daemon trades its own project-scoped credential with the scratch broker, and the listener verifies it before accepting the requested keep time.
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
| `the-listener-answers-each-large-publish-413-once` | within 5 minutes each original row publishes under its own key to its intended role and the listener answers 413 with NATS's refusal, not the listener's 4 MiB limit; the proof records each answer in `refused-publishes.json`; 70 s after the last first answer it finds only the nine marked publishes across all keys |
| `each-large-row-leaves-the-outbox` | none of the nine rows is on the outbox, each read by its id |
| `each-refused-notice-goes-on-its-issue-once` | one message on the issue for each original row, carrying its marker and naming the issue architect, and no additional issue post carrying the refusal marker |
| `a-small-role-message-reaches-the-mergers-session` | a role message to the merger put on the outbox after the nine: within 3 minutes exactly one Envoy card of the merger's session's transcript holds its marker, and the claim still names that session |
| `no-operator-alerts` | no requests reached the operator alert endpoint |
| `the-controller-got-only-its-explicit-request` | the controller received no publish for any other row and holds no fallback copy |

What the proof stands in for lies outside the rig:
GitHub is the REST stand-in the whole-daemon drivers share, so the two pull requests are records the driver writes rather than GitHub's; the alert topic is a Pub/Sub stand-in the driver serves (`pubsubStandin`); the update round is one the driver posts, since the rig's runtime reads no drift of any pod; and each pane's model is the stand-in.
The daemon, its store and its outbox, the shims, the Oh My Pi sessions with their plugins, the listener and the nats-server with its grants are the real ones.
`MESSAGE_REFUSED_RIG_EVIDENCE_DIR` keeps what [`lib/live-rig.sh`](./lib/live-rig.md#liblive-rigsh) lists, with the third step's `refused-publishes.json`;
the run's work directory, the listener and the driver among it, is under `TMPDIR` too.
Set `TMPDIR` on the remote runner to storage with room for its builds and caches.
