# answer-orders: the held orders of one answer (INFRA-204)

`scripts/e2e/answer-orders.ts` drives one answer through Dispatch in a copy of the whole system
(`scripts/e2e/agent-system.ts`, guide `scripts/e2e/docs/agent-system.md`) with two writers: the
engine writer, which answers for a stopped session, and the successor, the live session that holds
the same role after a retry moves the answer. It holds the writers in a fixed order and keeps the
evidence that a reader needs to say whether Dispatch stored exactly one answer.

It runs in a cluster Job: `scripts/e2e/answer-orders/job.sh OUT` clones the commits, builds the copy,
runs the driver and the readers, and packs `OUT/answer-orders.tar.gz` without tokens.

## Matrices

Each matrix writes its own evidence directory and is recorded on its own.

| Matrix | Engine writer | Dispatch build | Transfer evidence |
|---|---|---|---|
| `release-qualification` | legiond built by `agent-system-build.sh` from the merged tree | `-tags answergate`, and `answergate,answercontrols` for the controls | production `AnswerTransferEvidence` |
| `stock-interoperability` | the stock 60b21e0b pair | `-tags answergate,answerfixture` | the test adapter with fixture inventories |
| `refusal-control` | the stock 60b21e0b pair | `-tags answergate` | production `AnswerTransferEvidence` |
| `route` | the stock pair, and the built pair | no overlay | none; the synthetic stand-in posts |

A `stock-interoperability` record says "stock writer interoperability, fixture inventories; not
release qualification". `route` only proves that the Job can build, start and return a copy; every
file it writes says `"synthetic": true`. It runs a duplicate control first. Dispatch keeps one reply
for each delivery attempt and gives a repeat to the same attempt the reply it already holds, so the
control (`message/duplicate-control`) makes two real top-level replies under one origin: the stand-in
answers attempt 1, the person asks for a second delivery attempt of the same message to the same
recipient, and the stand-in answers that attempt. The count check must see 2 stored replies and
refuse them. Only then does the clean leg's count of 1 (`message/engine-held`) show that the check
can see a duplicate.

The stock pair runs with the plugins of its own commit. `build.sh --stock-archive` packs pi-envoy,
pi-legion, pi-dispatch and claude-envoy from 60b21e0b as that commit's worker image packs them, and
stops unless the contract that pi-legion then declares (`scripts/daemon-contract.sh` at 60b21e0b)
is the one the stock `legion version --contracts` prints. The stock modes install them over
`/opt/legion`; the route's built-pair leg gets back the built ones, which `DIR/built/plugins` keeps.
`plugins.json` names what each plugin declares, and `stock-members.txt` lists the archive. The other
programs of `/opt/legion/bin` (legion-harness, legion-toolwrap, agent-secrets, legion-carry) are
built from the checkout for every pair; the manifest gives their digests.

## Cells

Each cell is a kind (message or comment) and an order, with a fresh origin:

- `engine-held`: the gate holds the engine's keyed post before its first reply lock; the retry moves
  the answer; the successor's keyed post gets 201; the during snapshot is taken; the engine post is
  released and gets 200 with `Dispatch-Answer-Replayed: ?1`.
- `harness-held`: the model front holds the engine's model answer; the retry moves the answer; the
  gate holds the successor's keyed post; the model is released and the engine post gets 201; the
  during snapshot is taken; the successor post is released and gets the replay.
- `simultaneous`: the gate holds both keyed posts after the move; the during snapshot shows both
  arrivals and no stored answer; one barrier releases both.

## One case

`answer-orders/matrix.ts` runs each case in this order. The driver takes an ordinal for each gate
event and each action of its own, in the order it sees them.

1. A stopped session S1 holds role R (`holders.ts`, `stopped`).
2. The driver writes the model front's `hold-ID`, posts a message (or a comment that mentions R)
   whose body carries `[answer-orders case ID]`, arms the gate with the origin, and reads `before`.
3. Dispatch sends attempt 1 to S1's engine with the answer origin in its frame; the engine's turn
   reaches the model front and waits there.
4. A new live session S2 becomes the holder of R (`live`).
5. The order's holds: the model is released now (engine-held, simultaneous) or later
   (harness-held). The driver sends the retry with the grant's delivery mode, waits for the
   transfer record (S2's runtime binding and an authorized attempt of 2 or more), and runs
   `TestMessageTurnRepliesAtTheOrigin` as S2 with the frame of that attempt (`runSuccessor`).
6. `during` is read while the selected writer is held; the gate releases it (one barrier for
   simultaneous); `after` is read; the engine's binding, its frame and the count of
   terminal-evidence reads go into `trace.json`.

A case that cannot run writes `unknown.txt` with the missing input, and the readers call it UNKNOWN.

## Controls

`bypass-answer-key` runs before any clean cell and must show 2 stored replies. The other controls are
`drop-held-post`, `drain-keyed-post`, `post-without-key`, `wrong-original-recipient`,
`stock-release-gate` (the stock pair declares no `answer_key/v1`, so the move is refused) and
`target-gate`. `verify_controls.py` names the assertion each control must fail.

## Files

- `answer-orders/dispatch-evidence.sql`: one read-only, repeatable-read snapshot of an origin.
- `answer-orders/verify_orders.py`, `verify_controls.py`: the readers; exit 0 PASS, 1 FAIL, 3 UNKNOWN.
  A synthetic case is UNKNOWN. `verify_orders_test.py` holds their fixtures.
- `answer-orders/verify_stock.py`: checks the stock archive and the installed pair.
- `answer-orders/model-front.ts`: the model the copy calls. It answers a case's turn with one reply
  tool call and holds that answer while the driver says so; other turns go to
  `scripts/e2e/lib/scripted-model.ts`.
- `answer-orders/synthetic-writer.ts`: the stand-in writer, for runner development and controls only.
- `answer-orders/overlay/`: the gate observer and the controls, copied into the Dispatch build.
- `answer-orders/matrix.ts`, `holders.ts`: the cases of a matrix, and the seam for the sessions of R.
- `answer-orders/stock-route-settings.yaml`: what the stock pair needs laid over the copy's
  `legion.yaml` to start (`acp_roles: []`, the design gate off). The stock loader takes a role in
  `acp_roles` only on the claude backend with no `model_key_command`, and the copy runs Oh My Pi.
- `answer-orders/build.sh`, `job.sh`: the Job's build and body. `PHASE=build` and `PHASE=run` split
  them across an image with Go and the worker image. The evidence is packed from an allowlist: the
  run directory without tokens, keys or certificates, and of each copy only its logs, `legion.yaml`,
  `addresses.json`, `broker/broker.log` and the GitHub stand-in's log.

## Reuse

The driver runs as the copy's COMMAND and reads `AGENT_SYSTEM`. The model front reuses `serve` and
`askedOfAnthropic` from `scripts/e2e/lib/scripted-model.ts`. The stock check is the C18 one.
