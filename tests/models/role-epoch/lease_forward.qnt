// A send of a role with no lease as a forward to the holder's agent subject, and the generation's
// forward record: the count of outstanding legacy-form forwards and the barrier, the last time that
// another writer's copy settled one. Each forward settles once, on its own copy or on another
// writer's under its id, by its execution or by a move. The switch to the prefixed id form waits for
// a count of zero and 72 hours after the barrier; a prefixed forward leaves count and barrier alone.
module lease_forward {
  import role_epoch.* from "./role_epoch"
  import lease_log.* from "./lease_log"
  import lease_replica.* from "./lease_replica"

  pure val MAX_FORWARDS = 3
  // Evidence that is not the forward's own: a binding of another action, a copy whose subject does
  // not verify, or a result whose copy has another target or no verified forward digest.
  pure val WRONG_EVIDENCE = Set("binding", "copy", "result", "digest")

  action forwarded(f: Forward, name: str, result: str, pub: int): bool =
    commit({ ...now, forward: { ...f, turn: forward.turn + 1 }, outcome: { ...outcomeOf(name, result, lease), pub: pub } })

  // A forward's step in a move, whose write checks the lease and writes it again.
  action movedForward(f: Forward, name: str, result: str, pub: int): bool =
    commit({ ...now, lease: { ...lease, rev: lease.rev + 1 }, forward: { ...f, turn: forward.turn + 1 }, outcome: { ...outcomeOf(name, result, lease), pub: pub } })

  def isOpen(pub: int): bool = forward.sends.keys().contains(pub) and forward.sends.get(pub).state == "accepting"

  // f once pub's forward settled on frame, which the settlement at reading seen shows is another
  // writer's copy (0 for the forward's own). A counted forward leaves the count, and only it raises
  // the barrier.
  pure def settled(f: Forward, pub: int, frame: int, seen: int): Forward = {
    val x = f.sends.get(pub)
    val counted = x.form == "legacy"
    {
      ...f,
      count: if (counted) f.count - 1 else f.count,
      barrier: if (counted) max2(f.barrier, seen) else f.barrier,
      sends: f.sends.set(pub, { ...x, state: "stored", frame: frame }),
    }
  }

  // The copy under pub's id: the stream answers every later one as its duplicate.
  def frameOf(pub: int): int = maxOf(forward.frames.keys().filter(n => forward.frames.get(n).id == pub))
  // The reading at which a step now sees that frame is another writer's, 0 for the forward's own.
  def seenNow(frame: int): int = if (forward.frames.get(frame).own) 0 else forward.turn + 1
  pure def noted(f: Forward, pub: int, frame: int): Forward =
    if (f.frames.get(frame).own) f else { ...f, observed: f.observed.union(Set({ pub: pub, at: f.turn + 1 })) }

  // A send of a role with no lease records its forward before it runs, in the generation's id form.
  action admitForward: bool = {
    val pub = bucket.pubs + 1
    val form = if (forward.switched) "prefixed" else "legacy"
    val f = {
      ...forward,
      turn: forward.turn + 1,
      count: if (form == "legacy") forward.count + 1 else forward.count,
      sends: forward.sends.put(pub, { form: form, state: "accepting", frame: 0, moved: NOT_MOVED }),
    }
    all {
      lease.state == "absent",
      forward.sends.keys().size() < MAX_FORWARDS,
      commit({ ...now, bucket: { ...bucket, pubs: pub }, forward: f, outcome: { ...outcomeOf("admitForward", form, lease), pub: pub } }),
    }
  }

  // Another writer stores its copy under pub's id first.
  action foreignForward(pub: int): bool = all {
    isOpen(pub),
    frameOf(pub) == 0,
    forwarded({ ...forward, frames: forward.frames.put(forward.frames.keys().size() + 1, { id: pub, own: false }) }, "foreignForward", "stored", pub),
  }

  // The execution publishes pub's forward, and its answer is lost.
  action loseForward(pub: int): bool = all {
    isOpen(pub),
    lease.state == "absent",
    frameOf(pub) == 0,
    forwarded({ ...forward, frames: forward.frames.put(forward.frames.keys().size() + 1, { id: pub, own: true }) }, "loseForward", "lost", pub),
  }

  // The execution settles pub's forward: on the copy that its id already has, or on the one that it
  // publishes now.
  action runForward(pub: int): bool = {
    val n = frameOf(pub)
    val fresh = forward.frames.keys().size() + 1
    all {
      isOpen(pub),
      lease.state == "absent",
      if (n > 0) forwarded(settled(noted(forward, pub, n), pub, n, seenNow(n)), "runForward", "stored", pub)
      else forwarded(settled({ ...forward, frames: forward.frames.put(fresh, { id: pub, own: true }) }, pub, fresh, 0), "runForward", "stored", pub),
    }
  }

  // The same settlement again, after a lost acknowledgement, changes nothing.
  action repeatForward(pub: int): bool = all {
    forward.sends.keys().contains(pub),
    forward.sends.get(pub).state == "stored",
    forwarded(forward, "repeatForward", "unchanged", pub),
  }

  // Evidence that is not the forward's own settles nothing.
  action wrongForward(pub: int, evidence: str): bool = all {
    isOpen(pub),
    commit({ ...now, forward: { ...forward, turn: forward.turn + 1 }, outcome: { ...outcomeOf("wrongForward", "refused", lease), pub: pub, proof: evidence } }),
  }

  // A quiesced move's scan decides pub's open forward from the copy that it found, and notes when it
  // saw that the copy is another writer's. The decision is stored under the move's lease, which that
  // write checks and writes again.
  action decideForwardMove(pub: int): bool = {
    val n = frameOf(pub)
    all {
      isOpen(pub),
      n > 0,
      lease.state == "activating",
      lease.activation.phase == "quiesced",
      not(lease.activation.expired),
      forward.sends.get(pub).moved == NOT_MOVED,
      movedForward({ ...noted(forward, pub, n), sends: forward.sends.setBy(pub, x => { ...x, moved: { frame: n, seen: seenNow(n) } }) }, "decideForwardMove", "decided", pub),
    }
  }

  // Once the move committed, its decision settles the forward and is removed, under the committed
  // lease.
  action applyForwardMove(pub: int): bool = {
    val d = forward.sends.get(pub).moved
    all {
      isOpen(pub),
      lease.state == "active",
      d != NOT_MOVED,
      movedForward(settled(forward, pub, d.frame, d.seen), "applyForwardMove", "stored", pub),
    }
  }

  // The generation takes the prefixed id form, 72 hours or more after the barrier.
  action switchForward: bool = all {
    lease.state != "activating",
    forward.started,
    not(forward.switched),
    forward.count == 0,
    forwarded({ ...forward, switched: true }, "switchForward", "switched", 0),
  }

  action forwardStep = any {
    any { admitForward, switchForward },
    nondet pub = forward.sends.keys().oneOf()
    any { foreignForward(pub), loseForward(pub), runForward(pub), repeatForward(pub), decideForwardMove(pub), applyForwardMove(pub) },
    nondet pub = forward.sends.keys().oneOf()
    nondet evidence = WRONG_EVIDENCE.oneOf()
    wrongForward(pub, evidence),
  }
}
