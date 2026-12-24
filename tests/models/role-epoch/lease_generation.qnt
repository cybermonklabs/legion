// The holder generation behind the object interface: the start serves only when the object's and
// the bucket's stamps agree and otherwise raises the generation above every generation the
// bucket's keys name; the move puts its moving stamp, copies from the highest complete
// generation, acknowledges complete and a unique serving stamp, and writes the object serving.
// A writer outside the protocol rolls the object back, the bucket is recreated empty or restored
// from a copy, and an attempt that started under the old generation writes and answers only after
// a stamp read.
module lease_generation {
  import role_epoch.* from "./role_epoch"
  import lease_log.* from "./lease_log"
  import lease_replica.* from "./lease_replica"

  pure val HELPERS = Set(1, 2)

  pure def keyGenerations(b: Bucket): Set[int] = b.generations.keys()
  // The start's raise: one Replace of the object to a generation above the object's and above
  // every generation that the bucket's keys name.
  pure def raisedGeneration(o: GenObject, b: Bucket): int = max2(o.generation, maxOf(keyGenerations(b))) + 1
  // A move's source: the highest generation below g whose complete key the bucket holds, or 0.
  pure def moveSource(b: Bucket, g: int): int = maxOf(keyGenerations(b).filter(k => k < g and b.generations.get(k).complete))
  pure def movingStamp(g: int): Stamp = { kind: "moving", gen: g, nonce: 0 }
  // The serving stamp that helper h of the move to generation g puts: unique to that attempt.
  pure def servingStamp(g: int, h: int): Stamp = { kind: "serving", gen: g, nonce: h }
  pure def keysOf(b: Bucket, g: int): Keys =
    if (b.generations.keys().contains(g)) b.generations.get(g) else { lease: false, complete: false, writes: Set(), rev: 0 }
  pure def withObject(w: World, o: GenObject): World = { ...w, object: o, objects: w.objects.union(Set(o)) }

  // A replica starts serving: the object is serving and the bucket's stamp equals the object's.
  action startServe: bool = all {
    not(replicas.serving),
    world.object.state == "serving",
    bucket.stamp == world.object.stamp,
    commit({ ...now, replicas: { ...replicas, serving: true }, outcome: outcomeOf("startServe", "serving", lease) }),
  }

  // The object is serving and the bucket's stamp differs or is absent: the bucket was recreated or
  // restored, and the start raises the generation and leaves the object moving.
  action startRaise: bool = {
    val o = { generation: raisedGeneration(world.object, bucket), state: "moving", from: 0, stamp: world.object.stamp }
    all {
      not(replicas.serving),
      world.object.state == "serving",
      bucket.stamp != world.object.stamp,
      commit({ ...now, world: withObject(world, o), outcome: { ...outcomeOf("startRaise", "moving", lease), generation: o.generation } }),
    }
  }

  // The move's first steps: after its leader listing it raises the object when the bucket's keys
  // name a generation at or above the object's (apart from the object's own) or when from is not
  // set, choosing from among the complete generations; then it puts its moving stamp.
  action moveBegin: bool = {
    val o = world.object
    val highest = maxOf(keyGenerations(bucket).exclude(Set(o.generation)))
    val raise = highest >= o.generation or o.from == 0
    val g = if (raise) max2(o.generation, highest + 1) else o.generation
    val o2 = if (raise) { ...o, generation: g, from: moveSource(bucket, g) } else o
    all {
      o.state == "moving",
      bucket.stamp != movingStamp(g) or o2 != o,
      commit({
        ...now,
        world: withObject(world, o2),
        bucket: { ...bucket, stamp: movingStamp(g), seq: bucket.seq + 1 },
        replicas: { ...replicas, serving: false },
        outcome: { ...outcomeOf("moveBegin", "moving", lease), generation: g },
      }),
    }
  }

  // A copy that stops after the records of its source: the new generation's keys hold the
  // source's writes and no lease key.
  action moveCopyPartial: bool = {
    val g = world.object.generation
    val source = keysOf(bucket, world.object.from)
    all {
      world.object.state == "moving",
      bucket.stamp == movingStamp(g),
      world.object.from > 0 or moveSource(bucket, g) == 0,
      not(keysOf(bucket, g).complete),
      commit({
        ...now,
        bucket: { ...bucket, seq: bucket.seq + 1, generations: bucket.generations.put(g, { ...keysOf(bucket, g), writes: keysOf(bucket, g).writes.union(source.writes) }) },
        outcome: { ...outcomeOf("moveCopyPartial", "partial", lease), generation: g },
      }),
    }
  }

  // The move copies the source's writes and lease key into the new generation and both helpers
  // acknowledge its complete key. With no complete source, the move rebuilds a vacant lease.
  action moveCopy: bool = {
    val o = world.object
    val g = o.generation
    val source = keysOf(bucket, o.from)
    val rebuilt = o.from == 0
    val carried = rebuilt or source.lease
    val l = if (rebuilt) activeLease("", { generation: g, count: 0 })
      else if (source.lease) { ...lease, pair: { generation: g, count: lease.pair.count }, rev: 1 }
      else ABSENT_LEASE
    val frozen = if (o.from > 0 and bucket.generations.keys().contains(o.from)) bucket.generations.setBy(o.from, k => { ...k, rev: lease.rev }) else bucket.generations
    val n = {
      ...now,
      lease: l,
      bucket: { ...bucket, seq: bucket.seq + 1, generations: frozen.put(g, { lease: carried, complete: true, writes: keysOf(bucket, g).writes.union(source.writes), rev: 0 }) },
      replicas: { ...replicas, helpers: HELPERS.mapBy(_ => g) },
      outcome: { ...outcomeOf("moveCopy", if (carried) "copied" else "empty", lease), generation: g },
    }
    all {
      o.state == "moving",
      bucket.stamp == movingStamp(g),
      o.from > 0 or moveSource(bucket, g) == 0,
      not(keysOf(bucket, g).complete),
      if (carried) grant(n) else commit(n),
    }
  }

  // A helper that resumes a move whose generation's complete key the bucket holds copies nothing
  // and acknowledges that key again. The service then reads that generation's lease key, which
  // holds the last pair granted at that generation.
  action moveResume: bool = {
    val g = world.object.generation
    val held = ledger.pairs.select(p => p.generation == g)
    all {
      world.object.state == "moving",
      bucket.stamp == movingStamp(g),
      keysOf(bucket, g).complete,
      commit({
        ...now,
        lease: if (held.length() > 0) { ...lease, pair: held[held.length() - 1] } else lease,
        replicas: { ...replicas, helpers: HELPERS.mapBy(_ => g) },
        outcome: { ...outcomeOf("moveResume", "resumed", lease), generation: g },
      }),
    }
  }

  // Helper h puts its serving stamp and writes the object serving; only then does the replica serve.
  action moveServe(h: int): bool = {
    val g = world.object.generation
    val stamp = servingStamp(g, h)
    all {
      world.object.state == "moving",
      replicas.helpers.keys().contains(h),
      replicas.helpers.get(h) == g,
      keysOf(bucket, g).complete,
      commit({
        ...now,
        bucket: { ...bucket, stamp: stamp, seq: bucket.seq + 1 },
        world: withObject(world, { ...world.object, state: "serving", stamp: stamp }),
        replicas: { ...replicas, serving: true, helpers: replicas.helpers.keys().exclude(Set(h)).mapBy(k => replicas.helpers.get(k)) },
        outcome: { ...outcomeOf("moveServe", "serving", lease), generation: g },
      }),
    }
  }

  // A helper whose object write lost puts its serving stamp late.
  action lateStamp(h: int): bool = {
    val g = if (replicas.helpers.keys().contains(h)) replicas.helpers.get(h) else 0
    all {
      g > 0,
      world.object.state == "serving",
      commit({
        ...now,
        bucket: { ...bucket, stamp: servingStamp(g, h), seq: bucket.seq + 1 },
        replicas: { ...replicas, helpers: replicas.helpers.keys().exclude(Set(h)).mapBy(k => replicas.helpers.get(k)) },
        outcome: { ...outcomeOf("lateStamp", "stamped", lease), generation: g },
      }),
    }
  }

  // A writer outside the protocol puts back a value the object held before; a serving replica
  // reads the changed object and stops serving. The protocol excludes such a rollback together
  // with a loss of the lease bucket.
  action rollbackObject(o: GenObject): bool = all {
    o != world.object,
    world.outside != "loss",
    commit({
      ...now,
      world: { ...world, object: o, outside: "rollback" },
      replicas: { ...replicas, serving: false },
      outcome: { ...outcomeOf("rollbackObject", "rolled back", lease), generation: o.generation },
    }),
  }

  // The lease bucket is made again, empty, while the object serves; the acknowledged writes it
  // held are lost.
  action recreateBucket: bool = all {
    bucket.generations.keys() != Set() or bucket.stamp != NO_STAMP,
    world.object.state == "serving",
    world.outside != "rollback",
    commit({
      ...now,
      lease: ABSENT_LEASE,
      bucket: { ...bucket, records: Map(), generations: Map(), stamp: NO_STAMP, seq: 0 },
      world: { ...world, outside: "loss" },
      ledger: { ...ledger, answered: Set() },
      replicas: { ...replicas, serving: false },
      outcome: outcomeOf("recreateBucket", "recreated", lease),
    }),
  }

  // A copy of the lease bucket, which a later restore brings back.
  action copyBucket: bool = all {
    replicas.serving,
    commit({ ...now, world: { ...world, snapshot: { lease: lease, bucket: bucket, decisions: ledger.decisions } }, outcome: outcomeOf("copyBucket", "copied", lease) }),
  }

  // The supported restore puts the copy back and the operator advances the object with the
  // restore's own recovery id, so the start makes a move before it serves.
  action restoreBucket: bool = {
    val back = world.snapshot.bucket
    val o = { generation: raisedGeneration(world.object, back), state: "moving", from: 0, stamp: world.object.stamp }
    all {
      replicas.serving,
      world.outside != "rollback",
      commit({
        ...now,
        lease: world.snapshot.lease,
        bucket: { ...back, nonce: bucket.nonce, pubs: bucket.pubs },
        world: { ...withObject(world, o), outside: "loss" },
        ledger: { ...ledger, answered: ledger.answered.filter(w => back.generations.keys().exists(g => back.generations.get(g).writes.contains(w))) },
        replicas: { ...replicas, serving: false },
        outcome: outcomeOf("restoreBucket", "restored", lease),
      }),
    }
  }

  // An attempt starts on the serving replica: it reads its generation's lease key and the stamp.
  action attemptStart: bool = all {
    replicas.serving,
    replicas.attempt.state == "none",
    lease.state == "active",
    commit({
      ...now,
      replicas: { ...replicas, attempt: { state: "started", generation: lease.pair.generation, rev: lease.rev, stamp: bucket.stamp, write: 0, ack: 0 } },
      outcome: { ...outcomeOf("attemptStart", "started", lease), generation: lease.pair.generation },
    }),
  }

  // The attempt's conditional write on the lease key of its own generation, at the revision it read.
  action attemptWrite: bool = {
    val a = replicas.attempt
    val target = a.generation
    val current = lease.state == "active" and target == lease.pair.generation
    val rev = if (current) lease.rev else if (bucket.generations.keys().contains(target) and bucket.generations.get(target).lease) bucket.generations.get(target).rev else -1
    val w = bucket.nonce + 1
    val applied = rev == a.rev
    all {
      a.state == "started",
      commit({
        ...now,
        lease: if (applied and current) { ...lease, rev: lease.rev + 1 } else lease,
        bucket: if (applied) {
          ...bucket,
          nonce: w,
          seq: bucket.seq + 1,
          generations: bucket.generations.setBy(target, k => { ...k, writes: k.writes.union(Set(w)), rev: if (current) k.rev else k.rev + 1 }),
        } else bucket,
        replicas: { ...replicas, attempt: { ...a, state: if (applied) "wrote" else "refused", write: if (applied) w else 0, ack: if (applied) bucket.seq + 1 else 0 } },
        outcome: {
          ...outcomeOf("attemptWrite", if (not(applied)) "refused" else if (target == world.object.generation) "current" else "old", lease),
          generation: a.generation,
          seq: w,
        },
      }),
    }
  }

  // The attempt answers its caller only after a stamp read, at least as new as its write's
  // acknowledgement, that equals the stamp it started under.
  action attemptAnswer: bool = {
    val a = replicas.attempt
    val permitted = bucket.seq >= a.ack and bucket.stamp == a.stamp
    all {
      a.state == "wrote",
      commit({
        ...now,
        ledger: if (permitted) { ...ledger, answered: ledger.answered.union(Set(a.write)) } else ledger,
        replicas: { ...replicas, attempt: { ...a, state: if (permitted) "answered" else "refused" } },
        outcome: { ...outcomeOf("attemptAnswer", if (permitted) "answered" else "retry", lease), generation: a.generation, seq: a.write },
      }),
    }
  }

  action generationStep = any {
    any { startServe, startRaise, moveBegin, moveCopy, moveCopyPartial, moveResume },
    nondet helper = HELPERS.oneOf()
    any { moveServe(helper), lateStamp(helper) },
    nondet copy = world.objects.oneOf()
    any { rollbackObject(copy), recreateBucket, copyBucket, restoreBucket },
    any { attemptStart, attemptWrite, attemptAnswer },
  }
}
