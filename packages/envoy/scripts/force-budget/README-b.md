# Forced case of the head's check (b) (scratch, not for merge)

Check (b) is the post-answer clause of the head's release step in `runOnce`: the second writer's answer came at or after its send deadline (`entrant.ranOut`) and is a success, and the released write's check was seen before the send deadline. The forced case is `TestLastSeqFaultTheRoleClaimBeforeLanding/transient/envoy` (row A4, the role claim, before landing) on the hooked nats-server 2.15.4. Revert arm R(b) is the head with only that clause removed from the switch; the (a) clause and the rest of the release step stay.

| Arm | Commit | `packages/envoy/internal` tree |
|---|---|---|
| Head e17921e5 | `e17921e51f90edad38dd44b9123275b34af184fd` | `af740c78bc91655da7da74764513c11582fba3c0` |
| R(b) | `7bb279e5aa634395f65242de9da9afb935726998` | `c686e1b82ddc7ba50d475959d0ef32e765566e54` |
| Head + (b) forcing | `4b2cefcac1f8ca9ee220c8a91a12f225697f5f34` | `71d836884bbb8425a9ce17ac721533cb5d4cf921` |
| R(b) + (b) forcing | `c4ab079009456a8c8356cee533560e55d2dd5a98` | `4c729674174a56e94a1cb1078c2a66e451ad709a` |

`pair-b.sh` builds the hooked binaries from this commit, applying `forcing-b.patch` (and `rb.patch` for R(b)), stops unless each tree matches the table, and runs head, R(b), head, R(b), head, R(b) with `LASTSEQFAULT_FORCE_APPLY_HOLD=1`.

## The contender

As the architect ruled, the claimant names a client instance, as production's role claims do (the listener's `api.go:2187` takes the request body's `ClientInstanceID`, which claude-envoy, codex and envoy-probe send). e17921e5 gives `role_claim_test.go`'s claimant `ClientInstanceID: "instance-" + session` and renews with it in its Gate. A role claim whose send gave up then reads its record back on its cleanup context, which runs to the caller's deadline (`store.Registry.SetRoleWithPrevious`, `claimCleanupContext`); where the record is its own claim by its own instance (`RoleClaim.HeldByProcess`, `internal/store/roles.go:50-52`), the claim answers success (`heldByClaimant`: `return item, current, nil`). Without the instance id that read answers `ErrRoleHeld` naming its own session, which the look at d00aca34 showed (run `20261225T032152Z-4e0bf62153d2-513b`).

Takeover, handover and kept cursor stay as they are: their read-backs cannot answer a success after their send gave up (the takeover's and the handover's run on the 1 s context that has ended, `internal/bus/takeover.go:110-117` and `137-139`, `cmd/listener/role_handover.go:38-43`; the kept cursor's held write is the walk's claiming write, `cmd/listener/role_keep.go:961`, whose failure ends the walk).

## The forcing (`force_apply.go`)

It acts only in the trial above, under the transient fault, which fails the leader's check of the released write once and leaves every read whole. Two holds are armed just before the release, each matched on `After(the mark taken there)`:

1. **`stream.apply` on member 0, the subject `$KV.<role claim bucket>.lastseq-fault-role` and the stream.** The point sits just before `processJetStreamMsg` in `applyStreamMsgOp` (hooked `jetstream_cluster.go:6269-6271`), which sends the acknowledgement only on the leader (`stream.go:6672`, `canAck … && isLeader`). The check runs before the proposal (`jetstream_batching.go:843`, from `processClusteredInboundMsg`). So the check has run, and the acknowledgement is held, while the apply is held. The hold holds no stream lock, and Raft's heartbeats run in their own goroutine.
2. **`client.publish` of `$JS.API.STREAM.MSG.GET.KV_<role claim bucket>` from the second writer's own connection** (`ClientNamed`, the name the trial's own hold matches). The claim's cleanup read is a `STREAM.MSG.GET` (`js.GetLastMsg` with no direct get, `internal/bus/kv_leader_read.go:181-183`) that the writer's connection sends, and the claim sends it only once its send has given up. The writer's reads before its write came before the trial's hold, so the first such publish from that connection after the mark is the cleanup read.

Once the read is held at the writer's server, the forcing lets the apply go; once member 0's own store holds the write (its last sequence moved past the one read at the release, `Server.Jsz`), it lets the read go. The read then returns the writer's own claim. The acknowledgement the apply then sends goes to a request the writer has already stopped waiting on.

**Not a timing margin.** No hold is let go on a clock. The apply is let go on an event, the writer's cleanup read reaching its server, which comes only after its send gave up; the read is let go on another, member 0's store holding the write. So the order the case needs, the send's give-up, then the write stored, then the read-back, holds whatever the timing. The forcing logs both held events and the count of each kind after the mark, for the reviewer: `forcing: apply hold: member 0's applies of the subject after the release: …` and `forcing: apply hold: the second writer's reads of the stream after the release: …`.

## Expected, stated before any counted run

- The second writer's budget is `writeWait`, 15 s. Its send deadline, as the head computes it in `begin()`, is `store.ClaimTriesDeadline(deadline, start) - bus.NoStreamMargin`: 13.9 s after the write's start. The release comes about 30-55 ms after the start, far outside the 100 ms margin, so (c) passes; the check is seen about 1 ms after the release, so (a) passes.
- **Head + (b) forcing:** the claim answers success after its send deadline, and the trial fails at (b): "the second writer's send gave up 13.9s after the write's start, and its answer after that is a success, which Envoy's read-back of the record gives whether or not the write landed".
- **R(b) + (b) forcing:** the claim's late success is recorded as success. Both sessions were told their claims landed, and the first's record was replaced, so the trial shows the case's declared harms, two_holders and lost, and passes.
- **The plain trial at e17921e5** (no forcing): unchanged. The write is acknowledged before its send deadline, as at d00aca34, and the trial passes with two_holders and lost.
