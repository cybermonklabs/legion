# Notice delivery model

This model states how one notice reaches someone.
The daemon's notice core decides the notice, the outbox executor publishes each attempt to Envoy, Envoy's listener forwards it to a live session or keeps it for the lane's next session, and then either hands that copy over and sends the sender a receipt or drops it at the keep's end and sends a dead letter. The role's and the controller's holders come and go.
It starts from the delivery part of the conflict-notice model of cybermonklabs/legion#9473, and states the notice core of the notice-core branch (`packages/daemon/internal/core/notice`, `Cores/Notice/` in the Lean) in place of the outbox's own routing.

Each behaviour chooses one of two protocols at its start:

- today's publish, which asks Envoy to keep nothing (`notify.HTTPPublisher.Publish`, `packages/daemon/internal/notify/notify.go:214-223`): a role with no live holder answers 404, and the core publishes again;
- the keep-time publish of cybermonklabs/legion#10289, where the daemon asks Envoy to keep the notice for the core's keep (`keep_for`), Envoy answers 202, and the core waits on Envoy's copy: the copy's receipt ends the notice as reached, and its dead letter moves it on, from the role to the controller and from the controller into the outage item.

## Files

| File | What it holds |
| --- | --- |
| `notice_delivery.qnt` | The model, with its environment budget as the constant `BUDGET`. |
| `notice_delivery_checks.qnt` | The instances the checks run: `notice_delivery_ci` and `notice_delivery_deep`. |
| `faults/` | The planted faults, each a patch of `notice_delivery.qnt` that breaks the one property the manifest names. |

## The bounds each depth checks

The model's environment is bounded by `BUDGET`, the constant each instance sets: how often the
role's session, startability or eligibility changes, how often the controller's session or its
project's pause changes, and how many answers, forwards and dead letters are lost.

| Depth | Bounds | What it takes |
| --- | --- | --- |
| `ci` | 2 changes of the role's holder, none of the controller's, 2 losses | 178 s wall (TLC over 1,845,127 states) |
| `deep` | 3 changes of the role's holder, 2 of the controller's, 2 losses; simulation only, no exhaustive check | 200,000 samples of 80 steps |

The `ci` bounds hold each planted fault's counterexample: the dedupe fault needs two losses (a lost
answer to one carry and a failed forward to the next), and each other fault needs one change of the
role's holder. A controller that comes and goes, and a project pause, make the state space too
large for the five-minute `ci` limit, so `deep` checks them.

## What the model states

| Model action | What it states |
| --- | --- |
| `raise` | A producer raises the notice to a role (`Rules.apply`'s raise, `Notice/Step.lean:135-138`): the core publishes it when the role's holder takes it, and moves it on at once otherwise. The core is told each holder before the raise (NT-18). |
| `settle` | The core moves a waiting notice on (`settle` and `moveOn`, `Notice/Step.lean:63-86`), from the role to the controller when the controller takes it, else into the outage item; from the controller into the outage item. |
| `carry` | The executor publishes a row to Envoy (`POST /v1/messages/publish`, `notify.go:269`). Envoy stores it for a live holder (200, `confirmed.go:28-58`), or the forward fails (504, `roleSend.deliveryFailed`); with no live holder it keeps it under the row's key (202, `keepForNextHolder`, `role_keep.go:1154-1189`), answering a repeat of a key whose copy is inside its window with that copy, or, asked to keep nothing, keeps nothing and answers 404. A repeat of a key a holder already took is answered 200 and forwarded to no one (`beforeForward`'s repeat, `api.go:770-776`). The answer can be lost. |
| `answer` | The answer reaches the executor, which gives the core the attempt's result (`onResult`, `Notice/Step.lean:89-93`). |
| `handOver` | Envoy hands a kept copy inside its window to the lane's live session (`drainKeptRole`) and sends the sender a receipt, which can come late. |
| `drop` | A walk drops a copy past its window (`keptCopyExpired`, `role_keep.go:77-83`; `judgeKeptRoleCopy`) and sends the sender a dead letter, which can be lost or come late. |
| `report` | A receipt or a dead letter reaches the daemon. A receipt of the current publish ends the notice as reached, as Envoy's 200 does. A dead letter of the current publish moves the notice on: from the role to the controller, and from the controller's own kept copy into the outage item. A report of another publish changes nothing. |
| `roleChanges`, `ctrlChanges`, `tellHolder` | The role's session starts or ends, Legion's ability to start one changes, its issue's eligibility changes; the controller starts or ends, or its project is paused. The core hears each as a holder event, mapped to its holder states (`Holder`, `Notice/State.lean:62-77`; NT-17: Envoy's live session is `running`, none is `startable` or `notStartable`), any time later. |
| `tick` | One time unit passes. |

### The protocol the checks pass

The model's core, executor and listener differ from the Lean core, today's outbox and today's listener in four rules.
Each is the smallest change under which the exactly-one pair holds outside its named exception; the planted faults remove them one at a time.

1. A notice whose current attempt has no result yet stays at its target: Envoy may still store or keep that publish.
2. The core's own point for a notice Envoy keeps is the held answer's time plus the keep plus Envoy's longest expiry lag (the stream clock's lead, the sweep and the report's delivery), so it comes only after Envoy dropped the copy, or after the receipt of a copy a holder took.
3. Each publish carries its attempt as its dedupe key, and the executor gives the core `held` for an attempt any carry of which asked for a keep and lost its answer: a 504 answered to a later carry does not show that the earlier carry left no copy.
4. Envoy sends the sender a receipt when a later holder takes a kept copy, and the core ends the notice as reached on it. Today's listener sends a dead letter for a dropped copy and nothing for a taken one.

R14's at-once move stays as the spec states it: a notice whose holder no longer takes it goes to the controller at once, held copy or not.
So Envoy's copy of it can outlive the move, and the role's next holder inside that copy's window can take it after the controller did.
That pair is the named exception of `exactlyOnePair`, and `keptCopyAfterAtOnceMove` is its witness.
Envoy's listener has no route by which a sender withdraws a kept copy, so no rule of the core alone removes the exception; holding the notice until the dead letter would remove it, at the cost of delaying the controller by the keep and Envoy's lag, which R14 does not allow.

## Properties

| Property | Kind | Claim |
| --- | --- | --- |
| `reachesSomeone` | hold | G6: each notice reaches a session of its recipient, or the controller, or the outage item, within the bound: no notice waits at its recipient longer than `BOUND` after its raise, or at the controller longer than `BOUND` after it went there, with no session there having taken it. |
| `exactlyOnePair` | hold | No role session takes a copy of the notice after a controller session took one, and no controller session takes one after a role session took one, except after R14's at-once move from the role. |
| `reachedMeansTaken` | hold | NT-12: the core ends no notice as reached that no session took. |
| `keptCopyTaken` | witness (`ci` alone) | A session took a copy Envoy kept for it: the keep path is reachable. Its fault, `keep-false-publish`, is the one check that needs an exhaustive search to pass (no trace reaches it), so both run at `ci`, whose bounds TLC decides. |
| `receiptEndedIt` | witness | The receipt of a taken copy ended the notice, and the controller got no copy. |
| `keptCopyAfterAtOnceMove` | witness | The named exception: the core moved the notice on from the role at once, the controller took it, and the role's next holder then took Envoy's copy. |
| `outageOnControllerLetter` | witness | The dead letter of the controller's own kept copy wrote the notice into the outage item. |
| `fellBackWithoutLetter` | witness | With the report missing or late, the core moved a held notice on at its own point, and the controller took it. |
| `lateLetterIgnored` | witness | A report came after the core had moved the notice on, and changed nothing. |
| `deliveredOnRepublish` | witness | Under today's publish, a role session took a later attempt: delivery rests on a failed answer and a publish again. |

## Planted faults

| Fault | Ledger row | What it removes | Property it breaks |
| --- | --- | --- | --- |
| `keep-false-publish` | NT-10 | The keep-time publish: the executor sends keep false, as `Publish` does today. | `keptCopyTaken` becomes unreachable. |
| `dedupe-by-row` | NT-14 | Rule 3: the executor gives the core the last carry's answer, as if an answer named only the outbox row (`record.OutboxKey(row.ID)`, `outbox.go:3086` and `:3864`), so an attempt Envoy keeps reads as one it kept nothing of. | `exactlyOnePair` |
| `keeps-on-two-clocks` | NT-16 | Rules 1 and 2: the core keeps the notice at its recipient to its own sent plus keep on runner time (`mustMove`, `Notice/Step.lean:81-82`), while Envoy keeps its copy from the stream's store time on its own clock. | `exactlyOnePair` |
| `fallback-at-sent-plus-keep` | NT-16 | Rule 2: the core waits on the report, but its own point is sent plus keep. | `exactlyOnePair` |
| `no-receipt` | — | Rule 4: Envoy sends no receipt of a taken copy, as today, so the core waits out its own point and sends the controller a second copy after the recipient took one. | `exactlyOnePair` |
| `earlier-listener-reached` | NT-12 | A listener of an earlier release answers 200 once NATS took the publish, before its forward. | `reachedMeansTaken` |

Each fault's counterexample is a move the core makes on a timer of its own while Envoy's copy stands, never R14's at-once move: the named exception does not hide one.

## Assumptions

### Clock

- Every time of the protocol is a parameter, not a constant of the code. The deployed keep is one hour (`roleholder.KeptRoleWindow`), and the core's keep equals it (NT-16). Envoy's lag is its sweep interval, the delivery of a receipt or a dead letter, and the stream clock's lead over the listener's.
- One time unit stands for the longest of those lags, and the keep is one unit: the model checks the order of events around the keep's end, not its length. The core's own point is `KEEP + MAX_SKEW + SWEEP + LETTER` units after the held answer, so the deployed point is the hour plus Envoy's deployed lag.
- The daemon's runner clock and the listener's clock are one clock in the model: a duration the core counts from an instant on its own clock, and Envoy's window counted from the stream's store time, differ by the stream clock's lead (`skew`, 0 or 1 unit, chosen per behaviour) and by when the store happened, and both are stated.
- The executor carries a row within one unit of its ready time, and Envoy's answers take no time. A publish again after a failed one waits for the next unit (the executor paces it, NT-15).
- A receipt or a dead letter can come late by any time, and a dead letter can be lost.

### Delivery

- One claimant carries a row at a time, and carries it again only once the last carry's answer is lost: the outbox lease is longer than the publish's own window (`publishDeliveryWindow`, `confirmed.go:28`). The model does not check two claimants of one row at once.
- Envoy's 200 means a live session took the publish (this release stores it for that session, `confirmed.go:41-58`); the session's own read of its subject is not stated.
- A session that registers takes every copy inside its window that Envoy hands it; a handover may also never come.
- Envoy tells the sender of a copy it dropped (a dead letter) and of a copy it handed over (a receipt). The receipt is rule 4: today's listener sends no receipt.

### Recovery

- The core's state, the outbox rows and Envoy's kept copies survive a restart of either process; the model has no restart beyond the lost answers and lost reports it states.
- Holder events may lag the world by any time.

## What the model leaves out

One notice, one role and the controller; upgrade notices, the issue write and the alert (R42's exception), which the Lean core proves; refusals (403), which keep nothing; a project pause as one event (NT-19); the outage item's own write.

## Run it

From the repository root, with the pinned tools on `PATH` (see [Tools](../README.md#tools)):

```sh
go -C tools run ./models/cmd/models run notice-delivery --depth ci
```

With `MODELS_JAVA=1`, the run checks each property and fault in TLC as well.

## Results

`models run notice-delivery --depth ci --enforce-limit` with `MODELS_JAVA=1`, at the bounds above:
178.2 s of wall time against the five-minute limit, all 20 checks passing.
TLC decides the three holds over 1,845,127 states in 144.4 s; simulation reaches each of the seven
witnesses; TLC finds no trace reaching `keptCopyTaken` under `keep-false-publish`; and simulation
catches each of the other five faults within 4.2 s.

`models run notice-delivery --depth deep` with `MODELS_JAVA=1`: all 15 checks pass in 287.3 s.
Simulation of 200,000 samples finds no violation of the three holds, reaches each of its six
witnesses, and catches each of its five faults within 6.2 s. The `deep` depth runs no exhaustive
check: TLC over those bounds reached 32,133,438 states in a 30-minute bound without deciding, and
a check that does not finish proves nothing. The holds, the keep-path witness and its fault
`keep-false-publish`, which an exhaustive search alone can pass, are decided at `ci`, the CI target.
