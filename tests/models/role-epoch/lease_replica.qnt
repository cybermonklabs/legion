// The views a replica of the role service keeps beside the lease bucket: whether it serves, a
// paused expiry decision, a private prefix continuation, an attempt that started under an older
// view of the generation, the move helpers, whether recovery holds admission, and the suspend mark
// with its leader, follower and snapshot views.
module lease_replica {
  import role_epoch.* from "./role_epoch"
  import lease_log.* from "./lease_log"
  import lease_mark_log.* from "./lease_mark_log"

  // An expiry decision that read the lease at revision rev and has not made its compare-and-set
  // (seq 0 when none).
  type Paused = { project: str, seq: int, rev: int }
  // A private read-only prefix continuation of a receipt for target: the project, the position
  // the scan started from and the last position it scanned, the project state, stream history and
  // lease revision it read (target 0 when none).
  type Scan = { project: str, target: int, start: int, position: int, base: Project, history: int, rev: int }
  // An attempt that read the lease key of its generation at rev under the stamp that won the
  // object's compare-and-set, then writes (its write id, and the bucket sequence that acknowledged
  // it) and answers: state "none", "started", "wrote", "answered" or "refused".
  type Run = { state: str, generation: int, rev: int, stamp: Stamp, write: int, ack: int }
  // A move helper that acknowledged its generation's complete key: the serving stamp it puts, with
  // its own attempt's nonce, the object token it read, and the revision of the moving stamp that its
  // put replaces.
  type Helper = { stamp: Stamp, token: int, rev: int }
  // serving: the replica serves the role. helpers: each move helper's acknowledgement. marks: the suspend-mark concern.
  type Replicas = { serving: bool, recovering: bool, expiry: Paused, scan: Scan, attempt: Run, helpers: int -> Helper, marks: Marks }

  var replicas: Replicas

  pure val NO_PAUSED: Paused = { project: "", seq: 0, rev: 0 }
  pure val NO_RUN: Run = { state: "none", generation: 0, rev: 0, stamp: NO_STAMP, write: 0, ack: 0 }
  pure val IDLE: Replicas = { serving: true, recovering: false, expiry: NO_PAUSED, scan: NO_SCAN, attempt: NO_RUN, helpers: Map(), marks: initialMarks("", 0) }
  pure val NO_SCAN: Scan = { project: "", target: 0, start: 0, position: 0, base: FRESH_PROJECT, history: 0, rev: 0 }

  // Every lease variable at once, which each lease action changes as one value.
  type Now = { lease: Lease, bucket: Bucket, mailbox: Mailbox, world: World, ledger: Ledger, outcome: Outcome, replicas: Replicas, forward: Forward }

  def now: Now = {
    lease: lease, bucket: bucket, mailbox: mailbox, world: world, ledger: ledger, outcome: outcome, replicas: replicas, forward: forward,
  }

  action apply(n: Now): bool = all {
    lease' = n.lease,
    bucket' = n.bucket,
    mailbox' = n.mailbox,
    world' = n.world,
    ledger' = n.ledger,
    outcome' = n.outcome,
    replicas' = n.replicas,
    forward' = n.forward,
  }

  // The start assigns every lease variable. Quint turns these assignments into equations for TLA+,
  // so the start cannot use apply, which steps use.
  action startLease(n: Now): bool = all {
    lease' = n.lease,
    bucket' = n.bucket,
    mailbox' = n.mailbox,
    world' = n.world,
    ledger' = n.ledger,
    outcome' = n.outcome,
    replicas' = n.replicas,
    forward' = n.forward,
  }

  action keepClaims: bool = all {
    store' = store,
    backup' = backup,
    clock' = clock,
    phase' = phase,
    given' = given,
    raises' = raises,
    stored' = stored,
    inflight' = inflight,
    committed' = committed,
    routeCommits' = routeCommits,
    lastCommit' = NO_ATTEMPT,
  }

  // A lease action that grants no epoch.
  action commit(n: Now): bool = all { apply(n), keepClaims, answered' = answered }

  // A lease action that grants the epoch pair of n's lease: the history records the pair, and a
  // holder's epoch becomes one that destinations fence.
  action grant(n: Now): bool = {
    val l = n.lease
    val h = { session: l.holder, process: l.process, generation: l.pair.generation, epoch: l.pair.count, tenure: highestAnswered(LEASE_ROLE) + 1 }
    all {
      apply({ ...n, ledger: { ...n.ledger, pairs: n.ledger.pairs.append(l.pair) } }),
      keepClaims,
      answered' = if (l.holder == "") answered else answered.setBy(LEASE_ROLE, a => a.union(Set(h))),
    }
  }

  pure val FIRST_PAIR: Pair = { generation: 1, count: 1 }
  pure val FIRST_STAMP: Stamp = { kind: "serving", gen: 1, nonce: 1 }
  pure val FIRST_OBJECT: GenObject = { generation: 1, state: "serving", from: 0, stamp: FIRST_STAMP }
  pure val EMPTY_MAILBOX: Mailbox = { history: 1, base: 0, tail: 0, entries: Map(), notices: Set(), deadLetters: Set() }
  pure val EMPTY_HOST: Host = { position: PROJECTS.mapBy(_ => 0), log: [], ranges: Set() }
  pure val FIRST_BUCKET: Bucket = {
    purged: Set(),
    left: Set(),
    silent: Set(),
    records: Map(),
    generations: Map(1 -> { lease: true, complete: true, writes: Set(), rev: 0 }),
    stamp: FIRST_STAMP,
    stampRev: 0,
    seq: 0,
    nonce: 1,
    pubs: 0,
  }

  // The lease state of a role whose lease is Active with holder s1 at the first pair, with the
  // given mailbox and records: the start of every lease concern but activation and generations.
  pure def servingNow(l: Lease, m: Mailbox, records: int -> Record, pubs: int): Now = {
    val b = { ...FIRST_BUCKET, records: records, pubs: pubs }
    {
      lease: l,
      bucket: b,
      mailbox: m,
      world: {
        object: FIRST_OBJECT,
        token: 1,
        objects: Set(FIRST_OBJECT),
        snapshot: { lease: l, bucket: b, decisions: Set() },
        attempts: Map(),
        gate: "closed",
        exposed: Set(),
        listener: "closed",
        outside: "",
        host: EMPTY_HOST,
      },
      ledger: { decisions: Set(), erased: Set(), older: Set(), pairs: [l.pair], answers: Map(), answered: Set(), pages: 0, span: 0 },
      outcome: NO_OUTCOME,
      replicas: IDLE,
      forward: NO_FORWARD,
    }
  }
}
