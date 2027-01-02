# host-records-relay

`host-records-relay.sh` drives packed Oh My Pi, Claude Code and Codex relay delivery against isolated PostgreSQL, NATS, two listeners and scratch Dispatch.
It runs the real pinned executables: Oh My Pi from `.omp-pin` (verified against `OMP_SHA256` in `packages/daemon/docker/worker.Dockerfile`), the worker's Claude Code from `packages/daemon/docker/claude-code` under production `legion claude-bridge`, and Codex 0.171.0.
The model backends are scripted.
No stand-in replaces a host or its packed plugin.

## Local keeper startup check

Run this command before an image build or a scratch branch push.
It works in an issue pod without Docker, kind or Kubernetes.
Use the same command on a native Linux job runner before building the image.

```sh
bash scripts/e2e/host-records-startup.sh --evidence-dir /work/out/host-records-startup
```

Set `LEGION_TEST_PG_DSN` to the isolated loopback PostgreSQL server with pgvector.
Install the checked-out frozen Bun workspace first.
The command uses the driver's production plugin packaging and the pinned installation of the host.
Only the model provider is scripted.
It runs `startup/waiting-mail` of Oh My Pi, which the [start check](lib/host-records-pi-startup.md) describes.

With `--host claude` it runs `startup/keeper-message` of Claude Code, which `npm ci --ignore-scripts` installs.
That schedule starts the production `legion launcher` on loopback and sends real launcher hello and start frames.
The launcher's own keeper saves the actual Claude transcript and HostRecords in a new session database.
The schedule sends one relay message.
It holds the production boundary after row confirmation and requires exactly one eligible row in SQL without completion or settlement.
It then holds the completion append and requires exactly one completion in SQL while the relay remains unsettled.
The completion must contain the real keeper's receipt, not local-file confirmation.
Only after both SQL captures does the schedule release the hold and require `done`.
A keeper request naming a different session must return `unavailable`.
Its evidence includes `claude/startup/keeper-message/startup-proof.json`, the rejected request, SQL captures, raw launcher frames and process logs.

The root retains source identity, the working-copy patch, executable hashes and install logs.
The stack removes only its own databases and processes.
This startup check does not replace the pod conformance schedules or the receipt workload.

## Run one schedule

Use a Linux runner with the checked-out frozen Bun workspace installed.
Set `LEGION_TEST_PG_DSN` to an isolated loopback PostgreSQL server with pgvector.
The driver creates separate Dispatch and session databases and deletes only those databases on exit.
Never use `OMP_SESSION_SQL_DSN_FILE` as the test database.

```sh
bash scripts/e2e/host-records-relay.sh \
  --host claude --case handled --schedule effect-before-record \
  --evidence-dir /work/out/host-records-one
```

Required tools are Bun, Go, npm, psql, jq, curl, Python 3, setsid, sha256sum, tar, Git and tmux.
The driver builds and packs each selected host's production plugin and checks each host binary's pinned version and digest.
No model credential is needed.

- `HOST_RECORDS_PREBUILT_DIR` can supply the source-matched executables `natsd`, `fixturebuckets`, `envoy-listener`, `envoy-dispatch`, `dev-oidc-issuer`, `legion`, `cipher-fake` (when `pi` or `codex` is selected) and `calloutd` (when `codex` is selected).
  The driver records their hashes; the caller must retain the build source identity for supplied binaries.

- `HOST_RECORDS_PI_OMP_ARCHIVE` can point to a local copy of the pinned Oh My Pi Linux x64 release archive.
  The installer still verifies it against `OMP_SHA256` before extraction.

- Codex requires `XDG_CACHE_HOME` (or `$HOME/.cache`) outside `/tmp` and `$TMPDIR`, because Codex refuses helper links under a temporary directory.

## Selectors

Options are `--case`, `--schedule`, `--host`, `--base`, `--claude-version` and `--evidence-dir`.
Cases are `startup`, `conformance`, `handled`, `repeat`, `outage`, `upgrade`, `lost-record`, `follows`, `origin`, `stop`, `gap`, `expiry`, `receipt-time`, `event-restore` and `all`.
Hosts are `pi`, `claude` and `codex`.
Omitting `--host` runs every applicable host for the selected case and schedule; omitting `--case` defaults to `all`.
`--case all` orders `receipt-time` schedules after correctness schedules.
Unknown or inapplicable host, case or schedule combinations exit 2 without starting the stack.
`HOST_RECORDS_VALIDATE_ONLY=1` checks CLI selection and prints the resolved schedule list as JSON without requiring PostgreSQL or starting services.

`--base <40-hex commit>` is required whenever `upgrade/legacy-takeover`, `upgrade/return-and-back`, `upgrade/return-on-the-database`, `upgrade/over-an-older-build`, `upgrade/over-an-older-build-on-the-database`, `upgrade/cut-command`, `upgrade/pasted-card`, `upgrade/waiting-message`, `upgrade/card-in-a-turn`, `upgrade/older-bridge`, `gap/told-on-return`, `stop/released-plugin-stop` or `lost-record/unseen-post` is selected (including `--case upgrade`, `--case stop`, `--case lost-record` and `--case all`).

`--claude-version <version>` runs a [locked Claude Code](lib/host-records-claude-version.md) other than the worker's, and requires `--host claude`.
A schedule that needs a newer version than the one that runs is not selected, and `report.json` names the version that ran under `hostPins.claude`.

### Claude Code schedules

- `startup`: `keeper-message` (local only, with the production launcher and SQL keeper).

- `conformance`: `store-unavailable`, `read-failure`, `effect-before-record`, `queue-operation-only` (pod also runs `replacement-fence`).

- `handled`: `effect-before-record`, `record-before-answer`, `after-answer` (including a Retry-within-72h frame handed directly to the host), `before-effect`, `message-kinds`, `side-question`, `answer-not-taken`, `answer-not-taken-by-bridge`, `answer-waits`, `answer-waits-by-bridge`, `kill-at-the-row`, `burst-admission`, `over-20000-records`, `source-collisions`, `two-routes`, `later-attempts`, `retry-in-the-other-mode`, `retry-in-the-other-mode-by-bridge`, `nats-restore`, `terminal-retained-handle`, `bridge-repeat-echo`, `outage-line`, `cut-off-turn`, `saved-cards-kill`, `saved-cards-clear`, `saved-cards-resume`, and from Claude Code 2.1.326 on `held-card` (pod also runs `answer-behind-a-proxy`).
  The first four run for a session message and for a person's message.
  The [kill at the row](lib/host-records-kill-at-the-row.md) describes `kill-at-the-row` for all three hosts.
  The [Retry in the other mode](lib/host-records-retry-in-the-other-mode.md) describes `retry-in-the-other-mode` for all three hosts, and `retry-killed-at-the-row` for Oh My Pi.
  The [cut-off turns](lib/host-records-claude-cut-off.md) describe `cut-off-turn`.
  The [held card](lib/host-records-claude-held-card.md) describes `held-card`, which kills the host while Claude Code keeps a card back.
  The [saved cards](lib/host-records-claude-saved-cards.md) describe `saved-cards-kill`, `saved-cards-clear` and `saved-cards-resume`: ten messages during one tool call, and then a kill, a `/clear` or a `/resume`.
  The [answer schedules](lib/host-records-answers.md) describe those that begin with `answer-`; each `answer-waits` takes more than twelve minutes.
  The [Claude handled helper](lib/host-records-claude-handled.md) describes `message-kinds`, `side-question`, `over-20000-records`, `two-routes`, `later-attempts` and `nats-restore`.
  The [outage step](lib/host-records-outage-line.md) describes `outage-line`, which runs in a terminal, because the notice of an outage starts a turn in a Legion pane.

- `outage`: `before-admission`, `after-exposure`, `records-silent`, `records-damaged`, `line-stops-nothing`, `line-stops-nothing-by-bridge`.
  The [unanswered records](lib/host-records-unanswered-records.md) describe `records-silent` and `records-damaged`, which run in a terminal for the same reason.
  The [line that stops nothing](lib/host-records-line-stops-nothing.md) describes the last two, one in a terminal and one behind the bridge of a Legion pane.

- `upgrade`: `legacy-takeover`, `return-and-back`, `return-on-the-database`, `cut-command`, `pasted-card`, `keeper-blank-line`, `older-bridge`, from Claude Code 2.1.326 on `card-in-a-turn`, and from 2.1.333 on `waiting-message`.
  The [return schedule](lib/host-records-return.md) goes from the base release to the head, back, and forward again.
  The [cut command](lib/host-records-cut-command.md) goes the same way while a command runs.
  The [pasted card](lib/host-records-pasted-cards.md) brings the message of a card that a person had posted before the upgrade.
  The [older bridge](lib/host-records-older-bridge.md) runs the plugin of the head behind the bridge of the base release.
  The [waiting message](lib/host-records-claude-waiting.md) describes `waiting-message`, whose base release must keep a message that waits for the running turn.
  The [card in a turn](lib/host-records-card-in-a-turn.md) describes `card-in-a-turn`, whose cards the base release handled during a turn.

- `lost-record`: `record-deleted`, `marked-card-fork`, `quoted-native-line`, `unseen-post` (pod also runs `old-pod-saves` and `old-launcher-saves`).
  The [unseen post](lib/host-records-unseen-post.md) goes from the base release to the head without the base release's record.

- `follows`: `restart-backlog`, `new-session`, `role-message`.
  The [session helper](lib/host-records-claude-sessions.md) describes `new-session`, which types `/clear` in the running terminal and brings one event to both sessions.

- `origin`: `session-dispatch-collision`.

- `stop`: `stop-not-known-retry`, `released-plugin-stop`, `stop-unechoed`.
  The [released plugin](lib/host-records-released-plugin-stop.md) runs behind the bridge of the head, as in a pod between two releases.
  The [unechoed Stop](lib/host-records-claude-stop.md) stops a message that the bridge has written and Claude Code has not echoed.

- `expiry`: `two-losses-quiet-control`, `reconnect-losses`, `unread-losses` (each refuses unless the tested head's `envoy-listener` implements `Envoy-Gap-Stream-Id` / `confirmed_gap`).

- `receipt-time`: `requested-save`, which goes through the bridge of a Legion pane, `terminal-save`, which goes to a terminal, and `database-save`, which runs the real launcher and keeper against the isolated PostgreSQL.
  `periodic-save-control` is the negative control of `database-save`: it runs on a build whose launcher leaves each requested save to its periodic tick, and must exceed the limit.
  It fails on an ordinary build.

- `event-restore`: `database-restore`.

### Oh My Pi schedules

- `startup`: `waiting-mail` (local only).
  The [start check](lib/host-records-pi-startup.md) times a resume with mail waiting against one without.

- `conformance`: `store-unavailable`, `read-failure`, `effect-before-record`.

- `handled`: `effect-before-record`, `record-before-answer`, `after-answer`, `before-effect`, `message-kinds`, `side-question`, `shell-command`, `answer-not-taken`, `answer-waits`, `answer-behind-a-proxy`, `kill-at-the-row`, `burst-admission`, `over-20000-records`, `source-collisions`, `two-routes`, `later-attempts`, `retry-in-the-other-mode`, `retry-killed-at-the-row`, `nats-restore`, `outage-line`, `cannot-tell-saves`.
  The [answer schedules](lib/host-records-answers.md) describe the three that begin with `answer-`.
  The [outage step](lib/host-records-outage-line.md) describes `outage-line`.
  The [program that cannot tell a save](lib/host-records-pi-cannot-tell-saves.md) describes `cannot-tell-saves`.

- `repeat`: `killed-after-the-note`, `killed-before-the-note` (these two with the journal in PostgreSQL), `killed-while-a-picture-loads`.
  The [repeat schedules](lib/host-records-pi-repeat.md) kill the program with a message that its store does not have.

- `outage`: `before-admission`, `after-exposure`, `records-silent`, `database-answers-again`, `killed-in-the-save` (these two with the journal in PostgreSQL), `line-stops-nothing`.
  In `database-answers-again` the store gives no answer until the plugin has given up its wait and for 35 seconds more, and `killed-in-the-save` [kills the program while a save is under way](lib/host-records-pi-kill-in-save.md).
  The [line that stops nothing](lib/host-records-line-stops-nothing.md) describes the last.

- `upgrade`: `legacy-takeover`, `return-and-back`, `over-an-older-build`, `over-an-older-build-on-the-database`, `cut-command`.
  The [return schedule](lib/host-records-return.md) goes from the base release to the head, back, and forward again.
  The [older build](lib/host-records-pi-cannot-tell-saves.md) goes from the base release to the head on a program that cannot tell a save, and then to the head on the pinned one.
  The [cut command](lib/host-records-cut-command.md) returns to the base release while a command runs, and goes forward again.

- `follows`: `restart-backlog`, `new-session`, `session-switch`, `listener-only-topic`, `role-kept`, `role-message`, `role-moved`, `role-released`, `role-without-holder`, `role-claim-refused`, `access-changed`, `access-changed-role-moved`.

- `origin`: `session-dispatch-collision` (the forged-before-upgrade half runs inside `upgrade/legacy-takeover`).

- `stop`: `stop-not-known-retry`, `still-in-envoy` (also in a pod).
  The [Stop that leaves Envoy's mail](lib/host-records-pi-envoy-only-stop.md) describes the second.

- `gap`: `told-on-return`.
  The [notice of missing mail](lib/host-records-pi-gap.md) comes from the listener of the head, when a session comes back to another or an emptied stream.

- `expiry`: `two-losses-quiet-control`, `reconnect-losses`, `unread-losses`.

- `receipt-time`: `requested-save`.

- `event-restore`: `database-restore`.

Excluded for Oh My Pi: `lost-record` (Pi stores records in the conversation journal itself), and Claude-specific keeper/row schedules (`periodic-save-control`, `replacement-fence`, `queue-operation-only`, `keeper-blank-line`).

### Codex schedules

- `conformance`: `store-unavailable`, `read-failure`, `effect-before-record`.

- `handled`: `effect-before-record`, `record-before-answer`, `after-answer`, `before-effect`, `topic-message`, `hook-context`, `spilled-message`, `shared-server`, `custom-endpoint`, `kill-at-the-row`, `burst-admission`, `nats-restore`, `outage-line`, `later-attempts`, `retry-in-the-other-mode`, `over-20000-records`, `source-collisions`, `side-question`, `answer-not-taken`, `answer-waits`, `codex-delayed-person`, `codex-first-row-only`, `codex-queue-refused`, `codex-go-back`, `new-thread-interrupted`, `new-thread-unloaded`, `new-thread-unloaded-shared`, `new-thread-unloaded-queued`, `turn-interrupted`, `pod-restart-and-kills`, `pod-new-thread`, `pod-new-thread-interrupted`, `pod-new-thread-queued`, `pod-thread-unloaded`, `pod-thread-unloaded-own-process`, `pod-thread-unloaded-queued`, `pod-thread-unloaded-queued-shared`, `pod-thread-deleted`, `pod-thread-archived`, `pod-turn-interrupted`, `pod-thread-unreadable`.
  The [answer schedules](lib/host-records-answers.md) describe `answer-not-taken` and `answer-waits`, which put side questions only.
  The [outage step](lib/host-records-outage-line.md) describes `outage-line`.
  The [pod session](lib/host-records-codex-pod.md) describes the `pod-*` rows, in which one session id that a pod gives stands over several threads.

- `outage`: `before-admission`, `after-exposure`, `records-silent`, `records-damaged`, `line-stops-nothing`.
  The [unanswered records](lib/host-records-unanswered-records.md) describe the third and the fourth, and the [line that stops nothing](lib/host-records-line-stops-nothing.md) the last.

- `upgrade`: `legacy-takeover`, `return-and-back`.

- `lost-record`: `marked-card-fork`, `record-deleted`, `quoted-native-line`, `unseen-post`.
  The [unseen post](lib/host-records-unseen-post.md) goes from the base release to the head without the base release's record.

- `follows`: `restart-backlog`, `new-session`, `role-message`.
  `new-session` types `/new` in the running terminal, and brings one event to the session before it and to the new one.

- `origin`: `session-dispatch-collision`.

- `expiry`: `two-losses-quiet-control`, `reconnect-losses`, `unread-losses`.

- `event-restore`: `database-restore`.

Excluded for Codex: `stop`, `receipt-time` and pod placement.

## Scoped broker fixture

When `pi` or `codex` is selected, the [stack helper](lib/host-records-stack.md) starts `packages/envoy/cmd/cipher-fake` on loopback.
The isolated listener and scratch Dispatch verify broker DPoP tokens there using the run's `dev-oidc-issuer` account token.
For Codex, the [hub helper](lib/host-records-codex-hub.md) writes the NATS auth-callout configuration.
The stack starts `calloutd` against the isolated broker's `/v1/oauth/introspect` and exports `natsMonitor` in `rig.json`.
Broker-authenticated Codex sessions connect through the callout while no-auth proof peers use `no_auth_user`.
Each Codex start requires its own authorized NATS identity and the listener's `broker_token: true` registration.

Pi's `access-changed` and `access-changed-role-moved` schedules use the [access helper](lib/host-records-access.md).
It writes two scoped DPoP token-file credentials with overlapping project lists and verifies both through `/v1/oauth/introspect`.
The schedule rotates credentials across restart and compares the listener's recorded projects with each phase.
The helper reads `projects` and `broker_token` directly from the listener's `envoy_sessions` JetStream KV entry.

## A plugin whose steps can be held

A schedule that holds or refuses a step of the plugin, or reads its events, needs a plugin that is built with the patch of its host, and is refused with exit 2 on any other.
[`controls/host-records/`](../controls/host-records) holds the patches, and [a test](../host-records-controls.test.ts) keeps them applying.
Apply one in a checkout of its own, and run the schedule there:

```sh
git apply scripts/e2e/controls/host-records/pi.patch
```

Such a build reads `LEGION_HOST_RECORDS_PROOF_DIR`; the plugin as it ships names no such variable, and every other schedule runs on it.
`patchedLines` in `report.json` names the lines of `packages/` that the checkout changes on top of `testedCommit`, so a run on a patched build says so.

## Faults and evidence

The driver writes `control.json` with `operation`, `action` and an optional `eventId`, and reads sanitized `events.jsonl` from the production seam.
For Oh My Pi, `PiModelDoor` checks every schedule and fails if the model provider receives a marked message before the session's store holds it.
The messages of the receipt replay carry no marker, so this check does not cover them.

Each schedule writes its evidence under `<evidence-dir>/<host>/<case>/<schedule>/`, including raw host output, transcript or journal, records, source-bound hook events, NATS frames and replies, process termination records, negative-control records and `verdict.json`.
The root retains `invocation.json`, `source.patch`, `source.json`, `verdicts.jsonl`, binary hashes, model requests, host pins (`hostPins`) and `report.json`.
Exit 0 means every selected schedule passed.
Exit 1 means a failure or incomplete schedule run.
Exit 2 means a refused prerequisite or invalid selector.
Keep this evidence private.

The [runtime helper](lib/host-records-runtime.md) bounds command and polling reads and reports the operation and last observed state on timeout.
Its command cleanup kills the subprocess tree and bounds stream settlement.
The [host helper](lib/host-records-host.md) adds session, generation and pod diagnostics, retains partial captures and attempts every cleanup step before reporting failures.
For pod runs, if a host's first pod fails before opening its control endpoint (a 120-second timeout, a launcher's reported child exit or another startup failure), no later schedule starts.
The driver retains that process's `pod-<generation>.log` before deleting the pod.
`report.json` names `startupGate` and `notRun`, and each failed startup verdict records `startupFailure` and `startupLog`.
Ordinary scenario failures still aggregate.

## Receipt workload

Set `HOST_RECORDS_WORKLOAD_FILE` to the content-free JSON of ten measured minutes: `source` and `events[{offsetMs, sizeBytes, source, kind, event, route}]`.
A missing or invalid field is a refusal.
Do not include message contents, session ids or credentials, and keep the file outside the repository.

`requested-save` replays the ten minutes once.
It then repeats the window's quiet part until at least 100 messages count.
A message counts when the agent was free and no earlier message waited as the stream stored it.
The p99 from storage to durable receipt must be at most 2,000 ms, each loud event must show once, and the host must be current again after the peak minute.

A run takes at least ten minutes, and each repeat of the quiet part adds its length.
See the [receipt replay](lib/host-records-receipt-workload.md) for the input fields, the message shapes and the evidence.

## External prerequisites

- `expiry`: listener head with keyed expiry gaps (`Envoy-Gap-Stream-Id`, `confirmed_gap`).

- `event-restore`: Dispatch startup sequence repair for restored event IDs.
  Each host's schedule waits more than three minutes, which is the least time between two starts that the repair covers.

- Oh My Pi: the `.omp-pin` release, whose session manager has `flushSyncThenConfirm`.

## Runner placement

Use the subprocess-capable remote runner for relay work:

```sh
"$LEGION_REMOTE_TEST" --ref "$commit" --class build-nosandbox --omp \
  --artifacts /work/out/host-records \
  --script scripts/e2e/host-records-relay.sh \
  --host claude --case handled --schedule effect-before-record \
  --evidence-dir /work/out/host-records
```

The runner owns `--out`.
The driver uses `--evidence-dir`.
Pod proofs require the privileged Linux VM route described in [host-records-pod-kind](host-records-pod-kind.md).
