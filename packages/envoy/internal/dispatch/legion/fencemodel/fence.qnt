// The Legion fence of one Dispatch project: the step that each transaction of a daemon write takes
// before its COMMIT, and the raise of the fence, as
// packages/envoy/internal/dispatch/legion/fence.go (TransactionStep, RaiseFence) and
// packages/envoy/internal/dispatch/api/legion_fence.go (fenceDaemonWrites, putLegionFence) run them.
module fence {
  // One daemon write at each epoch, and one raise to each epoch.
  pure val EPOCHS = 1.to(3)
  // The fence a write's step has not read yet.
  pure val UNREAD = -1

  // A daemon write's transaction. phase is "idle" before its request, "open" once the request
  // passed the first check, and "committed" or "rolledBack" once its step decided. gated is whether
  // the step was granted the gate shared, which the transaction holds to its end. seen is the fence
  // the step read, UNREAD before the read. raisedBefore is the highest epoch of the raises that had
  // returned when the transaction committed, 0 where none had.
  type Write = { phase: str, gated: bool, seen: int, raisedBefore: int }

  // The project's fence as committed: 0 until a raise sets it.
  var fence: int
  var writes: int -> Write
  // A raise: "idle" before its request, "waiting" for the gate, "holding" the gate exclusively,
  // "returned" once it answered.
  var raises: int -> str

  action init = all {
    fence' = 0,
    writes' = EPOCHS.mapBy(_ => { phase: "idle", gated: false, seen: UNREAD, raisedBefore: 0 }),
    raises' = EPOCHS.mapBy(_ => "idle"),
  }

  // Whether a raise holds the gate exclusively.
  val raiseHoldsGate = EPOCHS.exists(r => raises.get(r) == "holding")
  // Whether an open write holds the gate shared.
  val writeHoldsGate = EPOCHS.exists(w => writes.get(w).phase == "open" and writes.get(w).gated)
  // The highest epoch of the raises that have returned, 0 where none has.
  val returnedEpoch = EPOCHS.filter(r => raises.get(r) == "returned").fold(0, (top, r) => if (r > top) r else top)

  // The step's comparison: a write passes a fence at or below its epoch, and a fence above it
  // refuses it (STALE_EPOCH).
  pure def passes(epoch: int, seen: int): bool = epoch >= seen

  // The first check (fenceDaemonWrites, legion.JudgeEpoch): the request reads the fence with no
  // lock and passes only at the fence's own epoch. A request it refuses changes nothing, and the
  // write stays idle.
  action check(w: int): bool = all {
    writes.get(w).phase == "idle",
    writes' = if (w == fence) writes.setBy(w, x => { ...x, phase: "open" }) else writes,
    fence' = fence,
    raises' = raises,
  }

  // The step's first statement takes the gate shared, granted only while no raise holds it
  // exclusively.
  action takeGate(w: int): bool = all {
    writes.get(w).phase == "open",
    not(writes.get(w).gated),
    not(raiseHoldsGate),
    writes' = writes.setBy(w, x => { ...x, gated: true }),
    fence' = fence,
    raises' = raises,
  }

  // The step's second statement reads the committed fence, after the gate.
  action readFence(w: int): bool = all {
    writes.get(w).phase == "open",
    writes.get(w).gated,
    writes.get(w).seen == UNREAD,
    writes' = writes.setBy(w, x => { ...x, seen: fence }),
    fence' = fence,
    raises' = raises,
  }

  // The step compares the write's epoch with the fence it read: the transaction commits where the
  // epoch passes and rolls back before its COMMIT where it does not. Either end releases the gate.
  action finish(w: int): bool = all {
    writes.get(w).phase == "open",
    writes.get(w).gated,
    writes.get(w).seen != UNREAD,
    writes' = writes.setBy(w, x =>
      if (passes(w, x.seen)) { ...x, phase: "committed", raisedBefore: returnedEpoch }
      else { ...x, phase: "rolledBack" }
    ),
    fence' = fence,
    raises' = raises,
  }

  // The raise's request (putLegionFence, legion.RaiseAnswersAtOnce) reads the fence with no lock: a
  // raise to an epoch at or below it returns at once, and any other calls RaiseFence, which waits
  // for the gate. A raise that returned may be sent again, as a daemon repeats a raise, and the
  // fence is at or above its epoch then, so it returns at once.
  action ask(r: int): bool = all {
    raises.get(r) == "idle" or raises.get(r) == "returned",
    raises' = raises.set(r, if (r <= fence) "returned" else "waiting"),
    fence' = fence,
    writes' = writes,
  }

  // RaiseFence takes the gate exclusively, granted only while no write holds it shared and no other
  // raise holds it.
  action gateRaise(r: int): bool = all {
    raises.get(r) == "waiting",
    not(writeHoldsGate),
    not(raiseHoldsGate),
    raises' = raises.set(r, "holding"),
    fence' = fence,
    writes' = writes,
  }

  // RaiseFence reads the fence again under the gate, writes its epoch where that is above the fence,
  // and commits, which releases the gate; then the raise returns.
  action commitRaise(r: int): bool = all {
    raises.get(r) == "holding",
    fence' = if (r > fence) r else fence,
    raises' = raises.set(r, "returned"),
    writes' = writes,
  }

  action writeStep = {
    nondet w = EPOCHS.oneOf()
    any { check(w), takeGate(w), readFence(w), finish(w) }
  }

  action raiseStep = {
    nondet r = EPOCHS.oneOf()
    any { ask(r), gateRaise(r), commitRaise(r) }
  }

  action step = any { writeStep, raiseStep }

  // No write whose epoch is below a returned raise's epoch commits after that raise returns.
  invariant noOlderCommitAfterRaise = EPOCHS.forall(w =>
    writes.get(w).phase == "committed" implies writes.get(w).raisedBefore <= w
  )

  // A write at epoch 1 holds the gate shared when the raise to 2 asks, so the raise cannot take it:
  // the raise waits for the write to commit and returns after it.
  run raiseWaitsForTheWriteTest =
    init
      .then(ask(1)).then(gateRaise(1)).then(commitRaise(1))
      .then(check(1))
      .then(ask(2))
      .then(takeGate(1)).expect(writeHoldsGate)
      .then(readFence(1))
      .then(finish(1))
      .then(gateRaise(2))
      .then(commitRaise(2))
      .expect(all {
        noOlderCommitAfterRaise,
        writes.get(1).phase == "committed",
        raises.get(2) == "returned",
        fence == 2,
      })

  // The raise to 2 holds the gate exclusively before the write at epoch 1 takes it, so the write
  // cannot take it: the write waits, reads the raised fence, and rolls back.
  run theWriteAfterTheRaiseRollsBackTest =
    init
      .then(ask(1)).then(gateRaise(1)).then(commitRaise(1))
      .then(check(1))
      .then(ask(2)).then(gateRaise(2)).expect(raiseHoldsGate)
      .then(commitRaise(2))
      .then(takeGate(1)).then(readFence(1)).then(finish(1))
      .expect(all {
        noOlderCommitAfterRaise,
        writes.get(1).phase == "rolledBack",
        raises.get(2) == "returned",
        fence == 2,
      })
}
