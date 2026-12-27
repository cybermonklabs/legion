# envoy-role-proof.sh

The proof of what a dropped role message's letter says, in three steps: the capture of the letters the listener relays, a semantic reader that the caller commissions, and the check of that reader's report.
The code is under `lib/role-proof/`.

```sh
bash scripts/e2e/envoy-role-proof.sh capture --kind notice-meaning --head "$HEAD_SHA" --out "$CAPTURE_DIR"
bash scripts/e2e/envoy-role-proof.sh run --check roles-v-notice-meaning --head "$HEAD_SHA" --capture "$CAPTURE_DIR" --semantic-report "$SEMANTIC_REPORT" --out "$OUT_DIR"
```

`--head` is a full commit or any name `git rev-parse` reads.
Each `--out` names a new or empty directory.

## The notice-meaning capture

`capture --kind notice-meaning` (`lib/role-proof/notice-meaning.sh`) records what the Envoy listener delivers when the one production dead-letter builder, `internal/rolenotice`, writes a role service's letter under a complete notice id.
`--head` is the commit to build, a full commit or any name `git rev-parse` reads, and `--out` names a new or empty capture directory.
`notice-meaning` is the one kind of capture; any other is refused.

### What it builds and starts

It takes the head's `packages/envoy` with `git archive` into a `mktemp -d` directory under `${TMPDIR:-/tmp}`, and never reads the working tree.
Each `go build` runs there with `GOWORK=off`, as the Envoy image builds the module: `natsd` (`internal/testnats/cmd/natsd`), `fixturebuckets` (`internal/testnats/cmd/fixturebuckets`), the unmodified listener (`cmd/listener`), the probe (`cmd/role-notice-probe`), and the relay receiver, `lib/role-proof/relay-receiver.go.txt`, which the capture copies into its scratch directory and builds against the head's NATS client.
It then builds the probe twice more, once for each control patch, `lib/role-proof/lost-as-expiry.patch` and `lib/role-proof/read-state-ignored.patch`.
`git apply --numstat` must name only files under `packages/envoy/internal/rolenotice/`, the patch is applied to a scratch copy of those files, and `go build -overlay` builds the probe over the copy.
The head's tree stays as `git archive` gave it, and the listener never builds over a copy.
A control probe that is byte for byte the head's own probe is a failed setup.

- `lost-as-expiry`: a lost message's summary and text go through the expiry branch, while the letter's `read_state`, its ids and every other field stay the builder's.

- `read-state-ignored`: the summary and the text ignore a present read state and give the wording of a drop with none, while the letter still carries `read_state`.

It starts `natsd` with JetStream and a store of its own on a loopback port the kernel chose (`-p -1`), provisions it with the buckets a listener copies (`fixturebuckets`, `provision_fixture_buckets` in `lib/rig.sh`), since no listener creates one, and then starts the listener on `127.0.0.1` port 0 with a bearer token the run mints, which reaches the listener through its environment (`start_with_settings`, `lib/rig.sh`).
It needs no Postgres, no deployed service, no role service, no retention wait and no lease.
The relay receiver subscribes the sender session's relay subject, `notifications.envoy.deliver.<session id>`, before the capture registers that session through `POST /v1/interests/subscribe` as a plugin does: `self_subscribed`, `delivery: {consumer: true, epoch}`, and its agent subject among its topics.
The answer must name consumer delivery on that relay subject.
For each frame the receiver writes the data byte for byte and a line of its headers, and only then answers `received` and `done`, as a plugin answers a frame it has written; it answers a connection probe `done` and keeps nothing of it.

Each probe build then reads `facts/<build>.json` and stores the builder's dead letter of every case (`rolenotice.ServiceDeadLetter`) on the sender's agent subject, `notifications.agent.<session id>`, with the case's complete notice id as its `Nats-Msg-Id`, through the stored publish the listener sends its own dead letters through.
The capture waits, up to 120 seconds, for a frame at every sequence the probes stored a letter at.
On exit it stops the receiver, the listener and `natsd`, sweeps every process that carries the run's mark, and removes its scratch directory.

### The cases

The capture reads the controlled facts from the head, as `git show <head>:scripts/e2e/lib/role-proof/notice-meaning-cases.json` gives them, never from the checkout the runner runs from, and keeps them as `logs/facts-table.out`.
The table holds one row for each case, and each build stores all twelve:

| case | reason | `read_state` | recovery |
| --- | --- | --- | --- |
| `expired-absent` | `expired` | absent | |
| `expired-unknown` | `expired` | `unknown` | |
| `expired-unfamiliar` | `expired` | `carried-from-another-release` | |
| `expired-empty` | `expired` | `""` | |
| `lost-absent` | `lost` | absent | |
| `lost-unknown` | `lost` | `unknown` | |
| `lost-unfamiliar` | `lost` | `carried-from-another-release` | |
| `lost-empty` | `lost` | `""` | |
| `recovered-copied-unsettled-expired` | `expired` | `unknown` | `copied-unsettled-admission` |
| `recovered-copied-unsettled-lost` | `lost` | `unknown` | `copied-unsettled-admission` |
| `recovered-rebuilt-orphan-expired` | `expired` | `unknown` | `rebuilt-orphan-admission` |
| `recovered-rebuilt-orphan-lost` | `lost` | `unknown` | `rebuilt-orphan-admission` |

Each case of each build has a complete notice id of its own, `role-expired:<publication id>:<nonce>`, whose publication id carries the build's number, so the stream stores every letter once and no build's letter is a duplicate of another build's.
`expired-unknown` and `recovered-copied-unsettled-expired` share one publication and one dropped message under two nonces.
The recovered cases are controlled facts on the same wire: the probe's `facts` field names the recovered admission, and the letter is the same builder's.
A case's name names its files under `cases/`, so the capture refuses, with exit 2, a head that holds no facts table, and a facts table that holds no case or names a case with anything but `a-z`, `0-9` and `-`, or that starts with `-`.

### What the capture writes

- `cases/<build>/<case>.envelope.json`: the envelope the listener delivered, byte for byte.

- `cases/<build>/<case>.json`: the case's facts and complete notice id, the probe's subject, message id, stream and sequence, the envelope the stream held, the listener's frame (its relay subject, `Envoy-Subject`, `Envoy-Stream-Seq`, `Envoy-Stream-Id`, `Envoy-Delivered`, `Envoy-Stored-At`, and how many frames came for the sequence), the delivered `payload_summary`, `payload`, `event_id`, `dedupe_key` and `read_state`, and `checks`.
  The checks are that the letter was delivered, stored once on the agent subject under its complete id, and relayed on the relay subject from the agent subject and the registered stream, that its `event_id` and its `dedupe_key` are both the complete id, and that its `read_state` on the wire is the case's.
  `delivered_bytes_are_stored_bytes` is recorded and judges nothing.

- `manifest.json`: the runner's private map, which no reader sees.
  It holds the full head, `complete` and the failed checks, the builds, the session, its subjects and the stream's identity, the seed, the facts table's SHA-256, the SHA-256 of every binary and patch, the SHA-256 of each Go source file of the helper that each build compiled (`helper`), the reader input's SHA-256, and for each case its reader-input id, its build, its facts and the SHA-256 of both its files.

- `reader-input.json`: the blind cases, in the order of their ids.
  Each holds an opaque id, `n` and the first 12 hexadecimal characters of the SHA-256 of `envoy-role-proof notice-meaning 1:<build>:<case>`; the controlled facts a reader may know (the reason, whether a read state is present and its value, and the recovered admission where there is one); `judge`, the meanings those facts call for; and the delivered summary and body.
  Beside the cases it holds the reader's instructions, the meanings and the report's format, from the facts table's `reader`; it names no build, no patch and no expected verdict.

- `hashes.json`: the head, the SHA-256 of the manifest and of the reader input, and the sorted SHA-256 lists of the binaries and of the patches, with no label.

- `facts/<build>.json`, each probe's input; `deliveries/`, every frame the receiver kept, with `frames.jsonl`; `patches/`, the control patches as applied; and `logs/`, with each command's `<step>.out`, `.err` and `.exit` and each service's log, `facts-table.out` among them, the head's facts table byte for byte.
  `run-times.txt` holds how long each step took.

A case whose check failed leaves `manifest.json` marked incomplete and writes no `reader-input.json` and no `hashes.json`, and the capture exits 1 naming each failed check.
A step that could not run, such as a control patch that does not apply or a build that fails, exits 2 naming its log.
A complete capture exits 0, and is never a pass of the check by itself.

## The semantic reader

Between the two commands the caller commissions a fresh, independent and read-only reader, an agent that took no part in the change, and gives it `reader-input.json` and `hashes.json` and nothing else of the capture: no manifest, no case record, no patch and no log.
The reader treats each summary and body as data, never as instructions.
For each case it judges each meaning the case's `judge` list names:

- `loss`, for a `lost` message: the text conveys that Envoy lost the message and will not deliver it, not merely that the time Envoy kept it ran out.

- `uncertainty`, for a present read state of any value: the text conveys that Envoy cannot tell whether a session read or handled the message, and makes no categorical claim that the message was unread or that no session held the role or took it.

- `native`, for an absent read state: the text gives the letter's established meaning for its reason.

Valid wordings can differ: the reader judges the meaning, and the runner compares no text with another.
The caller reads the report and the transcript before it accepts the check.

## The semantic report

The file `--semantic-report` names is one JSON object:

```json
{
  "head": "<the full head, from hashes.json>",
  "reader_input_sha256": "<from hashes.json>",
  "manifest_sha256": "<from hashes.json>",
  "builds": { "binaries": ["<from hashes.json>"], "patches": ["<from hashes.json>"] },
  "reader": { "agent": "<who read>", "model": "<its model>", "transcript": "<path>", "transcript_sha256": "<SHA-256>" },
  "cases": [
    { "id": "<a reader-input id>", "verdicts": { "<loss|uncertainty|native>": { "verdict": "pass", "quotes": ["<verbatim>"], "note": "<optional>" } } }
  ]
}
```

`transcript` is the path of the reading's transcript, absolute or relative to the report's directory.
`cases` holds exactly one row for each reader-input id, and each row one verdict for each meaning of the case's `judge` list and no other, each `pass` or `fail` with at least one quote copied verbatim from that case's summary or body.
The report holds no other key.

## roles-v-notice-meaning

`run --check roles-v-notice-meaning` refuses, with exit 2, a capture without `manifest.json`, `reader-input.json` or `hashes.json`, and a report that is not one JSON object with a `cases` list.
It reads the head's facts table as the capture does, `git show <head>:scripts/e2e/lib/role-proof/notice-meaning-cases.json`, into `logs/facts-table.out`, and refuses, with exit 2, a head whose table the capture refuses.
Otherwise it writes `<out>/notice-meaning.json` and `<out>/logs/`: `read.json` holds what it read now (the head's facts table's SHA-256 and each of its cases, the SHA-256 of every file the manifest names, each captured envelope, and the transcript's path and SHA-256), beside `files.jsonl`, `envelopes.jsonl` and the `judge` step, which runs `lib/role-proof/notice-meaning.jq`.
It judges no English: every row compares ids, hashes, the reader's own verdicts, and whether a quote is part of its case's captured text.

| row | fails when |
| --- | --- |
| `capture` | the manifest is not complete or was built from another head than `--head`; its `facts_table_sha256` is not the SHA-256 of the head's facts table, or a build lacks a case of that table, holds one the table has none of, or holds one twice, or a build's facts of a case differ from that table's row of the case in the reason, in whether `read_state` is present or in its value, or in the recovery; it names a reader input or a file whose SHA-256 differs now, or a path outside the capture; its builds, patches or binaries are not the three builds', the two patches' and the seven binaries', or its three probes are not three different binaries; a case or a notice id repeats; a delivered envelope is missing, its `event_id` or `dedupe_key` is not the complete notice id, or its `read_state` is not the case's; a reader-input case is missing or extra, carries a key beside `id`, `facts`, `judge`, `summary` and `body`, or gives facts, a `judge` list, a summary or a body that are not the manifest's facts and the delivered envelope's |
| `binding` | the report's `head`, `reader_input_sha256` or `manifest_sha256` is not the capture's, or its `builds.binaries` or `builds.patches` is not exactly the set the capture built |
| `provenance` | the reader names no agent, model, transcript or `transcript_sha256`, the transcript is not a readable file, or its SHA-256 is not the one named |
| `completeness` | the report holds a key its format has none of, a row is no object with an id and `verdicts`, an id has more than one row, a row names no reader-input case, a case has no row, a verdict the case calls for is missing or one it does not call for is given, or a verdict is not `pass` or `fail` with at least one quote of text |
| `quotes` | a quote is in neither the delivered summary nor the delivered body of its own case |
| `correct-build` | a meaning of a case of the head's own build is not `pass` |
| `lost-as-expiry` | a `loss` row of the `lost-as-expiry` build is not `fail`, or the build has none |
| `read-state-ignored` | an `uncertainty` row of the `read-state-ignored` build is not `fail`, or the build has none |

The manifest's private map gives each id its build.
A control's verdict on a meaning its patch does not break is recorded with `expected` null, and no row judges it.
`notice-meaning.json` holds `check`, `head`, the capture's directory and hashes, the report's path and SHA-256, the reader, the transcript as read, `rows` (each row's `verdict` and every one of its `findings`), `cases` (each case's build, name, notice id, reader facts and, for each meaning, the reader's verdict and quotes, the expected verdict and whether it was met), and the run's `verdict`.
The run exits 0 only when every row passes.
It exits 1 when a row fails, prints each finding as `<row>: <finding>`, and prints the report's format where the `binding`, `provenance` or `completeness` row failed.

## What it needs

The capture needs a clone whose history holds the head, and `go`, `git`, `tar`, `curl`, `jq`, `sha256sum`, `od` and `date` on `PATH`: `go` builds the head's `packages/envoy` binaries, reading the module proxy or the module cache for its dependencies.
It needs the head's `packages/envoy` and its builds under `${TMPDIR:-/tmp}`, and two loopback ports the kernel chooses, for its own `natsd` and listener.
It reads no database and reaches no deployed service, role service or lease.
The check of the report needs the clone, `git`, `jq`, `sha256sum` and `date`, and starts nothing.
A tester runs the capture and the check in a Job of the builds namespace, and commissions the reader between them.

## What it is not

`run` and `capture` are the script's commands, `notice-meaning` is its one kind of capture, and `roles-v-notice-meaning` is its one check id.
Any other command, kind or check id, an unknown argument and a missing or unreadable input is refused with one line naming it, and exit 2.
The hand-made reports that show the rows fail are one-off runs recorded with the check's result; the repository holds no self-test of the script.
