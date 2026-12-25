# Check (b): not proven, no contender answers success after its send gave up (scratch, not for merge)

Check (b) is the post-answer clause of the head's release step in `runOnce`: the second writer's answer came at or after its send deadline (`entrant.ranOut`) and is a success, and the released write's check was seen before the send deadline. This kit tried to force it in `TestLastSeqFaultTheRoleClaimBeforeLanding/transient/envoy` (row A4, the role claim, before landing) on the hooked nats-server 2.15.4, against revert arm R(b), the head with only that clause removed from the switch. The uncounted look (below) shows that the role claim answers an error there, not a success, and no other contender of the rig can answer a success after its send gave up. So (b) is not forced, and this file records why.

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
2. **`api.worker`, the subject `$JS.API.STREAM.MSG.GET.KV_<role claim bucket>`.** The writer's cleanup read is a `STREAM.MSG.GET` (`js.GetLastMsg` with no direct get, `internal/bus/kv_leader_read.go:181-183`), which only the leader answers. It reaches member 0 over a route, so member 0's API worker takes it (hooked `jetstream_api.go:1069`). The writer sends it only once its send has given up, so the forcing took its arrival as the event that the send gave up; the look shows that another reader's request can arrive first (below).

Once the read is held, the forcing lets the apply go. Once member 0's own store holds the write (its last sequence moved past the one read at the release, `Server.Jsz`), it lets the read go. The read then returns the writer's own claim.

**Match fields.** `stream.apply` events carry the subject, the stream, the server's store and the event's number. After the first claim landed, the released write is the only write to the subject, and a resend of it is refused before the proposal while it is in flight (`jetstream_batching.go:830-832`). So the first matching apply on member 0 after the mark is that write, as all 6 runs of the look showed. `api.worker` events carry only the API subject and the server, and another reader of that bucket's last message can reach member 0 after the mark before the writer's cleanup read, as one run of the look showed (below). The forcing logs both held events, and the count of each kind after the mark: `forcing: apply hold: member 0's applies of the subject after the release: …` and `forcing: apply hold: member 0's API worker reads of the stream after the release: …`.

## What was expected, as stated before the look

- The second writer's send deadline, as the head computes it in `begin()`, is `store.ClaimTriesDeadline(deadline, start) - bus.NoStreamMargin`. In this trial the writer's budget is `writeWait`, 15 s, so the send deadline is 13.9 s after the write's start. The release comes about 30-55 ms after the start, far outside the 100 ms margin, so (c) passes.
- The check is seen about 1 ms after the release, before the send deadline, so (a) passes.
- Head: the writer answers success after its send deadline, and the trial fails at (b).

## What the uncounted look showed

Run `20261225T032152Z-4e0bf62153d2-513b` (kit `4e0bf62153d2b12579dd50da4f2b19c4b3f71557`, node `gke-theorem-us-centr-nap-e2-highmem-8-920c3360-sqmr`); every tree matched the table. No run reached (b).

- In 5 of 6 runs (head 1, 5; R(b) 2, 4, 6) the forcing did what it was built to do. Member 0 held the released write's apply (`stream.apply … subject=$KV.envoy_roles.lastseq-fault-role seq=2`, the first matching apply after the mark in every run). The writer's cleanup read reached member 0's API worker at +13.90 s, just after the send deadline at +13.9 s; member 0 stored the write; the read was let go. The read returned the writer's own claim, and the claim answered an error: "role lastseq-fault-role is held by session-b". The trial then failed at the judge's "Envoy's code shows harm: lost, and the case expects harm: two_holders, lost", in both arms.
  - Why an error: the claim counts a read-back of its own claim as held only through `RoleClaim.HeldByProcess(req.ClientInstanceID)`, which answers false for an empty id (`internal/store/roles.go:50-52`). The rig's claimant sets no `ClientInstanceID` (`role_claim_test.go:152-158`), so `SetRoleWithPrevious` goes on to `if req.Soft && holder != ""` and answers `ErrRoleHeld` naming its own session (`internal/store/role_claim.go:200-205`).
- In head run 3, another `STREAM.MSG.GET` of `KV_envoy_roles` reached member 0's API worker 4 ms after the release, before the cleanup read. The forcing took it for the cleanup read and let the apply go early; the writer got its acknowledgement before its send deadline, and the trial passed with two holders and lost. So `api.worker`'s match fields (the API subject, the server, `After`) cannot pick out the cleanup read; only a condition on the event's time (at or after the send deadline) could.

## Why no other contender can answer a success after its send gave up (source at d00aca34)

- Row A1, the takeover record: `writeTakeoverClaim` runs the whole `bus.Client.WriteTakeoverRecord` under `sendRequestBound(takeoverRecordWindow)`, 1 s. Its read-back, `heldTakeoverClaim` → `LastStoredMessage(ctx)` (`internal/bus/takeover.go:110-117`), runs on that context once the send is unacknowledged, which has then ended, so the answer is an error.
- Row A2, the handover record: `publishHandover` runs `WriteHandoverRecord` under the same 1 s context (`cmd/listener/role_handover.go:38-43`); its read-back (`takeover.go:137-139`) answers an error for the same reason. Its nil for a refusal is the server's own answer, which comes before the send gives up.
- Row A3, the kept cursor: the publish the trial holds is the walk's first cursor write, the claiming one (`cmd/listener/role_keep.go:961`), whose failure ends the walk with an error (`roleKeepWriteFailed`). Only the walk's later confirm write reads its cursor back (`role_keep.go:153-177`, called at 998).

## The hook

`stream.apply` on member 0 sits after the released write's check and before its acknowledgement: the check runs before the proposal (`jetstream_batching.go:843`, from `processClusteredInboundMsg`), and the leader sends the acknowledgement from `processJetStreamMsg` (`stream.go:6672`, `canAck … && isLeader`), which the apply calls just after the point (hooked `jetstream_cluster.go:6269-6271`). Matched on the subject, the stream, the server and `After(mark)`, it held the one released write in all 6 runs. So a hook between the check and the acknowledgement exists; what is missing is a contender whose read-back outlives its send, such as the role claim with a `ClientInstanceID`, which would change the trial's contender rather than add a forcing.
