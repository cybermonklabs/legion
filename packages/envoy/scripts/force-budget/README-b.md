# Forced case of the head's check (b) (scratch, not for merge)

Check (b) is the post-answer clause of the head's release step in `runOnce`: the second writer's answer came at or after its send deadline (`entrant.ranOut`) and is a success, and the released write's check was seen before the send deadline. The forced case is `TestLastSeqFaultTheRoleClaimBeforeLanding/transient/envoy` (row A4, the role claim, before landing) on the hooked nats-server 2.15.4. Revert arm R(b) is the head with only that clause removed from the switch; the (a) clause and the rest of the release step stay.

| Arm | Commit | `packages/envoy/internal` tree |
|---|---|---|
| Head d00aca34 | `d00aca349d8bf2298158507cafc9238a2e572a64` | `bec22280bad2754e1d6dd01e309ebdbfccdf0e7a` |
| R(b) | `5a64ac7c2b898cdfaf76fcce3e5d960f274b5e70` | `00d78ee477f8f0b63d7b4ed55a390be6a0d47416` |
| Head + (b) forcing | `53842928d062f40303cdc1e606cebef29f3e45bc` | `1e2529c383a075b1291405465072a06f8e925e91` |
| R(b) + (b) forcing | `6ef24d56346087d0fc40722c80ed76bf6e92017f` | `e6a9747dc53dc909b9918479ac869569de628b46` |

`pair-b.sh` builds the hooked binaries from this commit, applying `forcing-b.patch` (and `rb.patch` for R(b)), stops unless each tree matches the table, and runs head, R(b), head, R(b), head, R(b) with `LASTSEQFAULT_FORCE_APPLY_HOLD=1`.

## Why the role claim, and not a takeover writer

A takeover writer cannot answer a success after its send gave up. At d00aca34, `writeTakeoverClaim` runs the whole `bus.Client.WriteTakeoverRecord` under `sendRequestBound(takeoverRecordWindow)`, 1 s, as `publishTakeover` did (`role_takeover.go:265-268` at 7b427f8d). That includes its read-back, `heldTakeoverClaim` → `LastStoredMessage(ctx)` (`internal/bus/takeover.go:110-117`), so once the send is unacknowledged the read-back runs on an expired context and fails, and the answer is an error. `WriteHandoverRecord`'s read-back (`takeover.go:137-139`) is the same, and its answer of a refusal as nil comes back before the send gives up.

The role claim's read-back runs on its cleanup context, which runs to the caller's deadline, after its tries have ended (`store.Registry.SetRoleWithPrevious`, `claimCleanupContext`). Where that read shows the claim as the session's own, the claim answers success (`heldByClaimant`: `return item, current, nil`).

## The forcing (`force_apply.go`)

It acts only in the trial above, under the transient fault, which fails the leader's check of the released write once and leaves every read whole. Two holds are armed on the stream leader, member 0, just before the release, each matched on `After(the mark taken there)` and `OnServer(member 0)`:

1. **`stream.apply`, the subject `$KV.<role claim bucket>.lastseq-fault-role` and the stream.** The point sits just before `processJetStreamMsg` in `applyStreamMsgOp` (hooked `jetstream_cluster.go:6269-6271`), which sends the acknowledgement only on the leader (`stream.go:6672`, `canAck … && isLeader`). The check runs before the proposal (`jetstream_batching.go:843`, from `processClusteredInboundMsg`). So the check has run, and the acknowledgement is held, while the apply is held. The hold holds no stream lock (`applyStreamMsgOp` released its read lock at line 6229), and Raft's heartbeats run in their own goroutine, so the check, the leader's reads and the trial's other waits go on.
2. **`api.worker`, the subject `$JS.API.STREAM.MSG.GET.KV_<role claim bucket>`.** The writer's cleanup read is a `STREAM.MSG.GET` (`js.GetLastMsg` with no direct get, `internal/bus/kv_leader_read.go:181-183`), which only the leader answers. It reaches member 0 over a route, so member 0's API worker takes it (hooked `jetstream_api.go:1069`). The writer sends it only once its send has given up, so its arrival is the event that the send gave up, and no timing margin is used.

Once the read is held, the forcing lets the apply go. Once member 0's own store holds the write (its last sequence moved past the one read at the release, `Server.Jsz`), it lets the read go. The read then returns the writer's own claim.

**Match fields.** `stream.apply` events carry the subject, the stream, the server's store and the event's number. After the first claim landed, the released write is the only write to the subject, and a resend of it is refused before the proposal while it is in flight (`jetstream_batching.go:830-832`). So the first matching apply on member 0 after the mark is that write. `api.worker` events carry the API subject and the server. The second writer's own reads come before its hold, and no other reader reads that bucket's last message on member 0 until the writer's cleanup, so the first matching event after the mark is the writer's cleanup read. The forcing logs both held events, and the count of each kind after the mark, for the reviewer: `forcing: apply hold: member 0's applies of the subject after the release: …` and `forcing: apply hold: member 0's API worker reads of the stream after the release: …`.

## Expected, stated before any counted run

- The second writer's budget is 11 s. Its send deadline, as the head computes it in `begin()`, is `store.ClaimTriesDeadline(deadline, start) - bus.NoStreamMargin`: 9.9 s after the write's start. The release comes a few hundred milliseconds after the start, far outside the 100 ms margin, so (c) passes.
- The check is seen about 1 ms after the release, before the send deadline, so (a) passes.
- **Head:** the writer answers success after its send deadline, and the trial fails at (b): "the second writer's send gave up 9.9s after the write's start, and its answer after that is a success, which Envoy's read-back of the record gives whether or not the write landed".
- **R(b):** to be stated after the uncounted look.
