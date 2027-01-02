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
file it writes says `"synthetic": true`.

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
- `answer-orders/build.sh`, `job.sh`: the Job's build and body.

## Reuse

The driver runs as the copy's COMMAND and reads `AGENT_SYSTEM`. The model front reuses `serve` and
`askedOfAnthropic` from `scripts/e2e/lib/scripted-model.ts`. The stock check is the C18 one.
