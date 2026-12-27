# Run or carry at aced53b6, Verification v43

Head `aced53b6c783dffd516572d49191c9d500d350f6`, tree `ae3773f283d75548cf593640a4a2c692f523d734`. One commit after `565b5de3`, where my last runs were. The diff is `diffs/last-fixes.diff`. The architect asked for the full run at `565b5de3` and for the carries here (messages of 20:53Z and 21:09Z).

What the diff changes in product code: when an event is noted as sent (`outbox/prior_sends.go`, `publisher.go`, `batch.go`, `lane_batch.go`), `OneAtATime` (`lease.go`) and its use in /healthz (`cmd/dispatch`), where the shared inbox is worked out (`bus/reply_path.go`), and one clause of `BatchesNotAllowed` (`bus/window_batch.go`).

| Part | Decision | Reason |
| --- | --- | --- |
| c-order: outbox cases, bus window and reply-path cases, cmd/dispatch cases | run | Every pass of the outbox settles through the changed `settleAndRecord`; the bus files changed; /healthz changed |
| c-order: the 29 controls, the 2.10 row, the roll with control 27 | run | They run that code. 22 and 23 have a new place |
| c-order: my whole-Dispatch start without the variable, and the real programs with a kill, a pause and the five settings | run | They read the note's effect and /healthz |
| c-order: the containment render's two cases | run | They dial `bus.DialReplyPath` and send a batch through `WindowUntil`, which changed. My first draft carried them for a wrong reason |
| c-order: the AWS container health check | carry from 565b5de3 | `infra/aws` unchanged. It reads the rendered task definition |
| c-order: natsgrant cases | run | One sends a fast batch through `bus/window_batch.go`, a changed file |
| c-order: duty cases, and the two GCP cases of the component's input | carry from 565b5de3 | `internal/dispatch/duty` is unchanged and imports none of the changed code. The GCP cases read the rendered component, and the diff only deletes another test there |
| c-order: NATS restarts under Dispatch, a start with NATS down (real programs) | run, short | /healthz changed |
| c-stream: 10 cases, 2.10 row, 3 controls | carry from 565b5de3 | `bus/stream.go`, `stream_batched.go`, `reconnecting.go`, their tests and `legacycap` unchanged. The changed bus lines are the outbox's window and reply path, which the listener's stream writer does not use |
| c-import: label and control | run | The check reads every Go file, and Go files changed |
| c-burst: pod test and window of 1 | run | The send path changed |
| c-burst: feedback pair | open | INFRA-7159's reports are not in |
