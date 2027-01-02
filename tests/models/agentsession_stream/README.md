# Agent session stream

This model covers how the harness gateway streams one session's committed events to a client that attaches while a writer commits: the replay that `session/load` sends, the switch from the replay to the live stream, a reload with `afterSeq` after a disconnect, and `session/resume`.
Its manifest id is `agentsession-stream`; the manifest refuses an underscore in an id, so the directory keeps the name the plan gives it and the id does not.

## What the gateway does

- One `LISTEN` connection serves the whole gateway ([`gateway.go`](../../../packages/daemon/internal/agentsession/gateway/gateway.go) `New` calls `log.Follow`, and `follow` reads its notices).
  A commit's notice only kicks the session's attached streams (`kickNotice`, line 123).
  The stream then reads the log itself, so a notice carries no event.
- When the `LISTEN` connection drops, the notices it had not read are lost.
  The redial yields a notice with no session ([`sessionlog/wake.go`](../../../packages/daemon/internal/agentsession/sessionlog/wake.go) line 79), and `kickNotice` kicks every attached stream of every session for it (the `uuid.Nil` branch).
- `session/load` ([`conn.go`](../../../packages/daemon/internal/agentsession/gateway/conn.go) `LoadSession`, line 392) reads one snapshot in one transaction (line 409), sends the replay that `replayPlan` (line 466) chooses, then calls `c.stream(sid, snap.Head.HeadSeq+1)` (line 453) and answers with the snapshot's head in `_meta["dev.theorem.legion/load"]`.
  `replayPlan` replays from `afterSeq + 1` when `afterSeq` is at or past what the newest checkpoint covers (line 473); otherwise it sends the checkpoint's window and then every event after what the checkpoint covers.
- `c.stream` (line 244) makes the stream: `newStream` ([`stream.go`](../../../packages/daemon/internal/agentsession/gateway/stream.go) line 70) kicks it, `c.g.attach` registers it for notices, and its pump starts.
  A kick makes the pump drain: `drain` (line 322) reads the log from the stream's next seq in pages until a short page, and `send` (line 429) moves the next seq past each event it sends (line 481).
- `session/resume` is written against plan Task E3: it reads the head, answers, replays nothing and streams the events after that head.
  Main answers `session/resume` with method-not-found (`conn.go` line 681) until E3 merges.

## The model

`stream.qnt` has one session with a log of `MAX_COMMITS` = 4 events, the newest checkpoint's coverage (at most one checkpoint), the gateway's `LISTEN` connection with its unread notices (at most one loss), and two clients, `a` and `b`, with at most one disconnect between them.
A client is `idle`, `replaying`, `live` or `gone`.
For each client the model keeps the snapshot head it replays to, the first seq it must get (`start`), the stream's next seq (`streamAt`), whether the stream has an unconsumed kick, whether the load was answered, the last seq it got (`seen`), the seqs it got (`shown`), and whether a seq ever arrived out of order (`gapped` for a gap, `doubled` for a repeat).
A checkpoint event in the log takes a seq but shows the client no update and the replay leaves it out, so the model gives it no seq.
The plan's `DeliverFromNotify` is the pair `notice` and `drain`, because the gateway pulls from the log on a kick and does not push from the notice.

| Action | Enabled when | What it does |
| --- | --- | --- |
| `commit` | `logHead < MAX_COMMITS` | appends the next event; adds one unread notice when `LISTEN` is connected, else marks it missed |
| `notice` | `notices > 0` | reads one notice and kicks every live client |
| `lose` | `LISTEN` is connected and no loss yet | drops the connection and its unread notices |
| `redial` | `LISTEN` is not connected | connects again and kicks every live client |
| `checkpoint(upTo)` | no checkpoint yet and `covers < upTo <= logHead` | the newest checkpoint now covers `upTo` |
| `load(id)` | the client is idle | reads the snapshot: it replays from `covers + 1` (from the checkpoint's window when `covers > 0`) up to the current head |
| `replay(id)` | the client is replaying and `seen < snap` | sends the next replayed seq |
| `listen(id)` | the client is replaying and `seen >= snap` | attaches the stream at `snap + 1` with a kick |
| `respond(id)` | the client is live and not yet answered | answers the load |
| `drain(id)` | the client is live and kicked | sends `streamAt .. logHead` and moves `streamAt` past them |
| `disconnect(id)` | no disconnect yet and the client is replaying or live | the client goes away, keeping the last seq it got |
| `reload(id)` | the client is gone | `session/load` with `afterSeq` = the last seq it got: from `afterSeq + 1`, or from the checkpoint's window when `afterSeq < covers` |
| `resume(id)` | the client is gone | `session/resume`: nothing to replay, and the stream starts after the head it read |

`CaughtUp` reads the states where no `commit`, `notice`, `drain`, `redial`, `replay` or `listen` can change what a live client gets: the log is full, `LISTEN` is connected, no notice is unread, no client is replaying and no live client is kicked (`quiet`).

## Properties

- `StreamContiguous`: every client gets the seqs from its `start` in order, with no gap and no repeat.
- `ReplayBeforeResponse`: a client's load is answered only after it got every seq from its `start` to its snapshot head.
- `CaughtUp`: in a quiet state every live client has got the log's head.
- `StreamContiguousInTheGateway`: the Go check `attach`, below.

Witnesses, checked at the `deep` depth only, where TLC decides any that simulation misses:

- `listenedBehindTheLog`: a client whose snapshot fell behind during its replay got the rest from the live stream.
- `reloadedFromTheCheckpoint`: a reload below the checkpoint's coverage opened from the checkpoint's window and got the events after it.
- `reloadedAfterTheLastSeen`: a reload at or past the checkpoint's coverage replayed from its last seq + 1.
- `resumedAndStreamed`: a resumed client got a live event after the head it resumed at.
- `caughtUpAfterALostNotice`: a client caught up after a lost notice or a commit while `LISTEN` was down.

The `run` definitions in `stream.qnt` reach each witness with a fixed sequence of actions.

Planted faults, each applied alone with `git apply -p1` from the repository root:

- `snapshot-before-listen.patch`: the stream starts at the head it reads when it attaches, not at the snapshot's head + 1, so the events committed during the replay are lost, which breaks `StreamContiguous` with a gap.
- `no-dedupe.patch`: a drain does not move the stream past what it sent (in Go, `s.next = ev.Seq + 1` removed from `send`), which breaks `StreamContiguous` with a repeat.
- `redial-no-catchup.patch`: a redial kicks no stream (in Go, the `uuid.Nil` branch of `kickNotice` removed), which breaks `CaughtUp`.
- `respond-before-replay.patch`: the load is answered before its replay ends, which breaks `ReplayBeforeResponse`.

## Go checks

`StreamContiguousInTheGateway` names the Go check `attach`, which runs [`attach_test.go`](../../../packages/daemon/internal/agentsession/e2e/attach_test.go) against the real `legion-harness` binary over standard input and output, with PostgreSQL.
Each client's standard output passes through a recorder ([`wire_test.go`](../../../packages/daemon/internal/agentsession/e2e/wire_test.go)) that keeps every frame in the order it arrived.
A check closes the client's standard input, waits for the gateway to exit and for its standard output to end, and then reads the frames, so a repeat sent after the last expected seq still fails it.
The `session/load` answer is a frame in the same order, so "replayed before the answer" is read at the answer's position.

- `TestAttachMidTurn/load`: a writer that holds the session's lease commits 500 `model_reply` events of about 2 KB each; one client sends `session/load` after seq 1 and another after seq 250.
  The writer stops at seq 250 until the second client's recorder has read the replay of seq 1 and stopped reading.
  The replay of 250 events is larger than the pipe, so the gateway then waits in its replay, after its snapshot and before `c.stream`.
  The writer commits seq 251 and only then lets the recorder read on.
  The second answer must give head 250, and the check fails if that answer arrives before the recorder stopped.
  Each client must get seqs 1 to 500 in order with no gap and no repeat, no window, and every replayed seq up to the answer's head before the answer.
- `TestAttachMidTurn/resume`: a client loads at seq 1 and must get exactly seqs 1 to 150 while the writer waits at seq 150; it leaves.
  A second client then sends `session/resume`, and the writer stays at seq 150 until the answer arrives.
  The resumed client must get exactly seqs 151 to 500.
  It needs `session/resume` from plan Task E3 and fails on main until E3 merges.
- `TestReconnectReplaysFromLast/after_last`, in both modes: a client reads to event N and disconnects, the writer commits to M with no checkpoint, and `session/load` with `afterSeq` N must answer `fromCheckpoint: false` and replay from N + 1 to M and on into live events.
- `TestReconnectReplaysFromLast/after_checkpoint`, in both modes: while the client is away the writer also commits a checkpoint that covers past N, and the reload must answer `fromCheckpoint: true`, send the checkpoint's window first, then the events from the checkpoint's coverage + 1 to the head.
  The window holds one item, so exactly one window update must open the replay; the first load of both subtests checks the same for the opening checkpoint.

The model keeps the window as one flag; the count of window updates is a Go check only.

Controls, each a one-line change in `gateway/conn.go` that the named subtest must fail:

| Change | Fails |
| --- | --- |
| line 453: `c.stream(sid, snap.Head.HeadSeq+1)` becomes `if h, err := c.g.log.Head(ctx, sid); err == nil { c.stream(sid, h.HeadSeq+1) }` | `TestAttachMidTurn/load`: a client that loaded during the writes misses the seqs committed between its snapshot and its stream, a gap |
| line 476: `ev.Seq > *afterSeq` becomes `ev.Seq > snap.Head.HeadSeq` | `TestReconnectReplaysFromLast/after_last`, N + 1 missing |
| line 473: `if afterSeq != nil && *afterSeq >= covers {` becomes `if _ = covers; afterSeq != nil {` | `TestReconnectReplaysFromLast/after_checkpoint`: no window, `fromCheckpoint: false`, and the seqs from N + 1 to the checkpoint's coverage are missing |

## Run it

The model's Bazel target runs the `agentsession-stream/quint` leg at the `ci` depth (typecheck and simulation) with the pinned Quint tools and no network:

```sh
bazel test //tests/models:formal_model_agentsession_stream
```

The Go checks run in their own Bazel target, with PostgreSQL and a writable `/dev/shm`:

```sh
bazel test //packages/daemon/internal/agentsession/e2e:e2e_stream_test
```

`//packages/daemon/internal/agentsession/e2e:e2e_test` skips these tests, so `--test_filter` on it runs nothing.

Outside Bazel, from the repository root, with `go` and `git` on `PATH`:

```sh
go -C tools run ./models/cmd/models validate
go -C tools run ./models/cmd/models run agentsession-stream --depth ci
```

`run` needs absolute paths in `QUINT`, `QUINT_HOME` (which holds `rust-evaluator-v<version>/quint_evaluator`), `QUINT_ROW` and `QUINT_EVALUATOR_ROW`, as the `quint` tool of `//bazel/tools` gives them (see [Tools](../README.md#tools)).
The `go-tests` leg needs `LEGION_TEST_PG_DSN`.
The `deep` depth adds TLC and needs `MODELS_JAVA=1`, `JAVA_HOME`, `APALACHE_ROW` and `apalache-dist-<version>/apalache/lib/apalache.jar` under `QUINT_HOME`, as the `model_tools` tool set gives them:

```sh
MODELS_JAVA=1 go -C tools run ./models/cmd/models run agentsession-stream --depth deep
```

The Go checks alone, from `packages/daemon` with `LEGION_TEST_PG_DSN` set:

```sh
go test -count=1 -run '^(TestAttachMidTurn|TestReconnectReplaysFromLast)$' ./internal/agentsession/e2e
```

## What the model leaves out

- The checkpoint event's own seq, which shows no update.
- The quarantine path of `LoadSession`, which replays up to the first unreadable event.
- Deltas streamed during a model call, which carry no seq.
- The `LISTEN` connection of each standard-input gateway process: one shared connection stands for each of them.
- A second `session/load` of the same session on one connection: `c.stream` returns the stream that connection already has, whose pump can run during the new replay.
- Drains are atomic: a real drain reads pages, and a commit after its read sends a notice that kicks it again, which the model's next `notice` covers.
