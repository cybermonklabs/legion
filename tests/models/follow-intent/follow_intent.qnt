// The follow intent of Envoy's native session libraries: R10 and R5 of INFRA-9025's spec v17, with
// INFRA-7180's decided place rules (catch-up places, a revision-guarded host write) and its echo rule.
// This core keeps only bounded current state: no event, write or settle history; the records of past
// decisions are the checker's sets of lost-head decisions and of 2b(i) adoptions.
// The sizes are parameters: the module follow_intent at the end of this file sets the model's own, and
// follow_intent_checks.qnt sets smaller ones for the exhaustive stage. Hosts, contexts and instances are
// numbered from 0, INSTANCES is 0 to |HOSTS| * |CONTEXTS| - 1, and instance i is the library of host
// i / |CONTEXTS| for context i % |CONTEXTS|.
module follow_intent_core {
  const HOSTS: Set[int]
  const CONTEXTS: Set[int]
  const INSTANCES: Set[int]
  pure val TOPICS = Set("O", "T1", "X")
  // The bound on each host's own follow/unfollow operations, and the change-id pool.
  const MAX_OPS: int
  pure val OPS = 0.to(MAX_OPS - 1)
  const IDS: Set[int]
  // The external-work budget of the initial state: each environment step and host operation spends one.
  const BUDGET: int
  pure def host(i: int): int = i / CONTEXTS.size()
  pure def ctx(i: int): int = i % CONTEXTS.size()
  // Generation 2 removes T1 and adds X, so a newer transfer can replace an older one's topics.
  // Generations 3 and 4 exist only after restore R3, which brings back the chain and transfers from
  // before T2's activation: transfer 3 answers a place below T2's, transfer 4 the place of T2.
  pure def transferSet(t: int): Set[str] = if (t == 2) Set("O", "X") else Set("O", "T1")
  // The `place` catch-up answers beside a transfer id (and `session_place` beside `session_transfer`).
  // It rises per later transfer; a retry of one activation answers the same place.
  pure def placeOf(t: int): int = if (t == 0) 0 else if (t == 1) 2 else if (t == 3) 3 else 4
  type Op = { topic: str, add: bool, cause: str }
  // base is an index into the host's operation log; position is a host record position.
  // place is the place of the transfer whose set the snapshot is, or the latch place it was adopted under.
  type Snapshot = { present: bool, topics: Set[str], base: int, position: int, pair: int, transfer: int, place: int }
  // A transfer the host recorded, or a latch under which it adopted, with its place; and the latch that
  // a begun entry's read saw ({ t: 0, place: 0 } where it saw none).
  type Seen = { t: int, place: int }
  // latchAtBegin is the latch that the read of the entry's registration saw, by transfer id and place.
  // The entry can explain any latch but that one: an entry begun under the latch an answer names cannot
  // have activated it.
  type Entry = { i: int, change: int, topics: Set[str], base: int, position: int, latchAtBegin: Seen }
  // kind: "absent" (no value: R5 asks contextIsNew over it), "lost" (catch-up's lost mark, or a
  // registration that resolves unknown: reported without that question), "live" or "retired". rev is
  // the head key's revision: every write of the key raises it (a commit, a follow or unfollow, a
  // retirement, a loss). A challenge's binding carries it. norm keeps it as a rank within its context.
  type Head = { kind: str, registration: int, accepted: Set[str], transfer: int, place: int,
               follows: Set[str], newest: int, collected: Set[str], rev: int }
  // known: the contexts the host holds a record of (a settle or a lost-head decision of its own),
  // which makes it answer `known` to contextIsNew. A begun entry does not.
  type Host = { session: Snapshot, adopted: int -> Snapshot, log: List[Op],
                recorded: Set[int], unknown: Set[int], position: int, revision: int,
                seen: Set[Seen], known: Set[int] }
  // restored: a challenge answer whose session_transfer, session_place and transfer_topics catch-up
  // took from the transfer key because the latch was absent or below the chain's newest move.
  type Answer = { echo: bool, head: Head, latch: int, sessionPlace: int, hasTopics: bool, topics: Set[str],
                  restored: bool }
  // revision, seenHigh, readPlace (the session snapshot's place) and readOps are read from the host
  // in the same step as the tail answer: the library decides on them, and the host guards the write.
  // place is the place of the transfer the library settles, or of the latch it adopts under.
  // faultSignalled is the store fault ("rollback" or "conflict") that this run signalled for the
  // context and that no answer since has stopped showing, or "". askedAt and newAt are the challenge
  // bindings (head revisions) on which this run asked contextIsNew and on which the host answered
  // `new`, or -1. decidedBlocked and latchRecorded are the checker's records of the last decision:
  // whether the rule blocked it, and whether the host had recorded the answer's latch.
  type Lib = { phase: str, answer: Answer, requested: Set[str], requestedThrough: int, change: int,
               expected: int, flagged: bool, ack: bool, base: int, position: int, pair: int,
               resolved: Set[str], transfer: int, adopt: bool, after: str,
               hold: bool, starting: bool, failedTexts: bool, deltas: str -> str, lossTopics: Set[str],
               registered: int, revision: int, decidedBlocked: bool, readOps: int,
               place: int, seenHigh: int, readPlace: int, newContext: bool, released: bool,
               faultSignalled: str, askedAt: int, newAt: int, latchRecorded: bool }
  type Obligation = { c: int, t: int, topic: str }
  type Held = { h: int, c: int, t: int, topic: str }
  // A loss signal, with the host's operation count when it was given and the session place answered
  // with it.
  type Signal = { h: int, c: int, t: int, topic: str, at: int, place: int }
  // A store-fault signal of host h for context c: kind "rollback" or "conflict".
  type FaultSignal = { h: int, c: int, kind: str }
  // A lost-head decision of host h for context c, on an answer whose latch is transfer t at place place.
  // Checker state only: under the replace rule and 2b(i) it ends h's obligations on c under each lower
  // transfer, unless R3 erased t.
  type LossDecision = { h: int, c: int, t: int, place: int }
  // A 2b(i) adoption: host h adopted a set for context c under a latch (transfer t) at place place,
  // above every place h had seen; recorded is the set of transfers h had recorded then. Checker state
  // only: the adoption ended h's obligations under those transfers, unless R3 erased t.
  type EndingAdoption = { h: int, c: int, t: int, place: int, recorded: Set[int] }
  // One service call per operation key (instance, operation index). attempt 0 means not yet sent.
  // through is the host operation count when the call's change was composed.
  type Call = { i: int, n: int, attempt: int, retry: bool, resend: bool, committedPair: int, through: int }
  type Ack = { h: int, c: int, n: int, pair: int }
  // key is the state of the transfer key of the newest move (generation): "open", "activated", or
  // "deleted" (the move tool deleted it while that move is still the newest). A newer move's
  // compare-and-set replaces it with that move's open key.
  type State = { heads: int -> Head, hosts: int -> Host, libs: int -> Lib, entries: Set[Entry],
    latch: int, key: str, generation: int, echo: bool, storeFault: bool,
    owed: Set[Obligation], held: Set[Held], signals: Set[Signal], storeFaultSignals: Set[FaultSignal],
    calls: Set[Call], acked: Set[Ack],
    lossDecisions: Set[LossDecision], endingAdoptions: Set[EndingAdoption],
    failures: Set[str], tags: Set[str], lastEvent: str, budget: int, moving: bool,
    // The context records as they stood before each generation's activation, for the restores.
    before: int -> (int -> Head) }
  pure val EMPTY_SNAPSHOT: Snapshot = { present: false, topics: Set(), base: 0, position: 0, pair: 0, transfer: 0, place: 0 }
  pure val EMPTY_HEAD: Head = { kind: "absent", registration: 0, accepted: Set(), transfer: 0, place: 0,
    follows: Set(), newest: 0, collected: Set(), rev: 0 }
  pure val OLD_HEAD: Head = { ...EMPTY_HEAD, kind: "live", registration: 1,
    accepted: Set("O"), follows: Set("O"), newest: 1, rev: 1 }
  pure val EMPTY_ANSWER: Answer = { echo: true, head: EMPTY_HEAD, latch: 0, sessionPlace: 0, hasTopics: false, topics: Set(),
    restored: false }
  pure val NO_DELTAS: str -> str = TOPICS.mapBy(_ => "unchanged")
  pure val DOWN: Lib = { phase: "down", answer: EMPTY_ANSWER, requested: Set(), requestedThrough: 0, change: 0,
    expected: 0, flagged: false, ack: false, base: 0, position: 0, pair: 0,
    resolved: Set(), transfer: 0, adopt: false, after: "begin", hold: false, starting: false,
    failedTexts: false, deltas: NO_DELTAS, lossTopics: Set(), registered: 0, revision: 0, decidedBlocked: false, readOps: 0,
    place: 0, seenHigh: 0, readPlace: 0, newContext: false, released: false,
    faultSignalled: "", askedAt: -1, newAt: -1, latchRecorded: false }
  // Both hosts ran context 1 before; context 0 is new to both.
  pure val INITIAL_HOST: Host = {
    session: { ...EMPTY_SNAPSHOT, present: true, topics: Set("O") },
    adopted: CONTEXTS.mapBy(_ => EMPTY_SNAPSHOT), log: List(), recorded: Set(), unknown: Set(), position: 0, revision: 0,
    seen: Set(), known: Set(1) }
  var s: State

  pure def applyOp(topics: Set[str], op: Op): Set[str] =
    if (op.add) topics.union(Set(op.topic)) else topics.exclude(Set(op.topic))
  pure def replay(topics: Set[str], ops: List[Op], base: int): Set[str] =
    ops.slice(base, ops.length()).foldl(topics, (acc, op) => applyOp(acc, op))
  pure def snapshotOf(h: Host, c: int): Snapshot =
    if (h.adopted.get(c).present) h.adopted.get(c) else h.session
  pure def follows(h: Host, c: int): Set[str] = {
    val snap = snapshotOf(h, c)
    replay(snap.topics, h.log, snap.base)
  }
  pure def dropped(h: Host): Set[str] = h.log.foldl(Set(), (acc, op) =>
    if (op.add) acc.exclude(Set(op.topic)) else acc.union(Set(op.topic)))
  pure def compose(topics: Set[str], deltas: str -> str): Set[str] =
    TOPICS.filter(t => deltas.get(t) == "add" or (deltas.get(t) == "unchanged" and topics.contains(t)))

  // Change ids are names: equality only. The ids that a retained record can still compare.
  pure def liveIds(st: State): Set[int] = {
    val inHeads = CONTEXTS.map(c => Set(st.heads.get(c).registration, st.heads.get(c).newest)).flatten()
    val inLibs = INSTANCES.map(i => {
      val l = st.libs.get(i)
      Set(l.change, l.expected, l.pair, l.answer.head.registration, l.answer.head.newest)
    }).flatten()
    val inCalls = st.calls.map(k => Set(k.attempt, k.committedPair)).flatten()
    val inSnapshots = HOSTS.map(h => {
      val ho = st.hosts.get(h)
      CONTEXTS.map(c => ho.adopted.get(c).pair).union(Set(ho.session.pair))
    }).flatten()
    inHeads.union(inLibs).union(st.entries.map(e => e.change)).union(inCalls).union(inSnapshots)
  }
  def freshId: int = IDS.exclude(liveIds(s).union(s.acked.map(a => a.pair)))
    .fold(0, (m, x) => if (m == 0 or x < m) x else m)

  // Host record positions are compared only for order and equality, within one host. After each
  // step every retained position is replaced by its rank among that host's retained positions.
  pure def retainedPositions(st: State, h: int): Set[int] = {
    val ho = st.hosts.get(h)
    Set(ho.position, ho.session.position).union(CONTEXTS.map(c => ho.adopted.get(c).position))
      .union(st.entries.filter(e => host(e.i) == h).map(e => e.position))
      .union(INSTANCES.filter(i => host(i) == h).map(i => st.libs.get(i).position))
  }
  pure def rankIn(r: Set[int], p: int): int = r.filter(q => q < p).size()
  // Head revisions are compared only for equality, within one context: a registration's binding with
  // the head it writes over, a challenge binding with askedAt and newAt, a restore's head with the head
  // kept from before an activation. After each step every retained revision of a context is replaced
  // by its rank among that context's retained revisions; -1 (no binding) stays. The head's own
  // revision is the highest of its context, so a write's rev + 1 is never a retained one.
  pure def retainedRevs(st: State, c: int): Set[int] =
    Set(st.heads.get(c).rev).union(st.before.keys().map(g => st.before.get(g).get(c).rev))
      .union(INSTANCES.filter(i => ctx(i) == c).map(i => {
        val l = st.libs.get(i)
        Set(l.answer.head.rev, l.askedAt, l.newAt)
      }).flatten()).exclude(Set(-1))
  pure def revRank(r: Set[int], v: int): int = if (v < 0) v else rankIn(r, v)
  pure def norm(st: State): State = {
    val r = HOSTS.mapBy(h => retainedPositions(st, h))
    val revs = CONTEXTS.mapBy(c => retainedRevs(st, c))
    val ids = liveIds(st)
    { ...st,
      hosts: HOSTS.mapBy(h => {
        val ho = st.hosts.get(h)
        { ...ho, position: rankIn(r.get(h), ho.position),
          session: { ...ho.session, position: rankIn(r.get(h), ho.session.position) },
          adopted: CONTEXTS.mapBy(c => { ...ho.adopted.get(c), position: rankIn(r.get(h), ho.adopted.get(c).position) }) }
      }),
      entries: st.entries.map(e => { ...e, position: rankIn(r.get(host(e.i)), e.position) }),
      libs: INSTANCES.mapBy(i => {
        val l = st.libs.get(i)
        val rv = revs.get(ctx(i))
        { ...l, position: rankIn(r.get(host(i)), l.position),
          answer: { ...l.answer, head: { ...l.answer.head, rev: rankIn(rv, l.answer.head.rev) } },
          askedAt: revRank(rv, l.askedAt), newAt: revRank(rv, l.newAt) }
      }),
      heads: CONTEXTS.mapBy(c => { ...st.heads.get(c), rev: rankIn(revs.get(c), st.heads.get(c).rev) }),
      before: st.before.keys().mapBy(g => CONTEXTS.mapBy(c =>
        { ...st.before.get(g).get(c), rev: rankIn(revs.get(c), st.before.get(g).get(c).rev) })),
      acked: st.acked.filter(a => ids.contains(a.pair)),
    }
  }

  def entriesOf(i: int): Set[Entry] = s.entries.filter(e => e.i == i)
  // Whether an entry could explain the answer's latch: unless its read saw that same latch (id and
  // place). An answer with no latch names no transfer to explain.
  pure def explains(e: Entry, a: Answer): bool = a.latch > 0 and e.latchAtBegin != { t: a.latch, place: a.sessionPlace }
  // The entries and pending activation settles of the host that could explain the answer's latch,
  // apart from the entries the library released.
  def blockersFor(i: int, a: Answer, released: Set[Entry]): Set[int] = INSTANCES.filter(j => host(j) == host(i) and
    (s.entries.exclude(released).exists(e => e.i == j and explains(e, a)) or s.libs.get(j).hold))
  // This instance's own entries that could explain the latch, which the library may release where no
  // later answer can resolve them against a head.
  def releasable(i: int, a: Answer): Set[Entry] = s.entries.filter(e => e.i == i and explains(e, a))
  // Checker: whether the rule blocked instance i's decision on answer a. R10 waits only on the latch
  // branches: an answer whose head names a transfer the host has not recorded goes to the transfer
  // branch, which resolves the set from the head and waits for nothing, so nothing blocks it. On the
  // other branches that do not wait (no echo, a store fault, a recorded latch) the decision adopts
  // nothing and decides no loss, so no check reads the record. Elsewhere the rule blocks where the
  // host held a pending activation settle, another instance of the host held an entry that could
  // explain the latch, or i held such an entry of its own that the rule does not release (over a head
  // with no value every one; over a live or retired head each whose change is not the registration
  // in force, and each whose change is where the head names no transfer). It states the rule itself,
  // never the library's comparison or the entries the library chose to release.
  def blockedByRule(i: int, a: Answer): bool = {
    val resolves = a.head.transfer > 0 and not(s.hosts.get(host(i)).recorded.contains(a.head.transfer))
    val counts = INSTANCES.exists(j => host(j) == host(i) and
      (s.libs.get(j).hold or s.entries.exists(e => e.i == j and a.latch > 0 and
        e.latchAtBegin != { t: a.latch, place: a.sessionPlace } and
        not(j == i and (Set("absent", "lost").contains(a.head.kind) or
          (Set("live", "retired").contains(a.head.kind) and (e.change != a.head.registration or a.head.transfer == 0)))))))
    not(resolves) and counts
  }
  // The highest place among transfers the host recorded and latches under which it adopted.
  pure def highestSeen(h: Host): int = h.seen.fold(0, (m, x) => if (x.place > m) x.place else m)
  // The host saw place p under a transfer id other than t.
  pure def conflict(h: Host, t: int, p: int): bool = h.seen.exists(x => x.place == p and x.t != t)
  // Point 6: the base from which a settled snapshot, and a new context's request, compose the host's
  // own changes. "read": the operation count read with the set; "older": the base of the snapshot
  // replaced; any other value: the base that the start or recovery read, which is the snapshot's own
  // base, since the host keeps no acknowledgement.
  pure val BASE_RULE = "older"
  // A challenge (a read over a head that is not live) with the key activated and the latch absent or
  // below the chain's newest move answers session_transfer and session_place from the key, marked
  // restored; catch-up writes nothing. Every other answer echoes the latch. An answer over a retired
  // head whose ended registration activated a transfer carries that transfer, its place and accepted
  // set in the head, and no transfer_topics (catch-up v44 R2); every other answer with a latch of the
  // current generation carries them while the transfer key is held (open or activated): a deleted key
  // gives none.
  def answer(c: int, challenge: bool): Answer = {
    val h = s.heads.get(c)
    val restored = challenge and s.echo and s.key == "activated" and
      (s.latch == 0 or placeOf(s.latch) < placeOf(s.generation))
    val latch = if (restored) s.generation else s.latch
    val retiredActivating = h.kind == "retired" and h.transfer > 0
    { echo: s.echo, head: h, latch: if (s.echo) latch else 0, sessionPlace: if (s.echo) placeOf(latch) else 0,
      hasTopics: s.echo and latch > 0 and s.key != "deleted" and latch == s.generation and not(retiredActivating),
      topics: if (latch > 0 and not(retiredActivating)) transferSet(latch) else Set(), restored: restored }
  }
  // A loss signal for (c, t, topic).
  def signalled(c: int, t: int, topic: str): bool =
    s.signals.exists(g => g.c == c and g.t == t and g.topic == topic)
  // The replace rule and 2b(i): a lost-head decision of host w for c under a latch at a place above t's
  // takes that latch's transfer set as c's set, which ends w's obligations on c under t, whether or not
  // w recorded t. A decision under a latch whose move R3 erased ends nothing after R3.
  def endedByLossDecision(w: int, c: int, t: int): bool =
    s.lossDecisions.exists(d => d.h == w and d.c == c and d.place > placeOf(t) and not(erasedByR3(d.t)))
  // 2b(i), already decided: host w adopted for c under a latch above every place it had seen and above
  // t's place, having recorded t, which ended w's obligations on c under t. An adoption under a latch
  // whose move R3 erased ends nothing after R3.
  def endedByAdoption(w: int, c: int, t: int): bool =
    s.endingAdoptions.exists(d => d.h == w and d.c == c and d.place > placeOf(t) and d.recorded.contains(t) and
      not(erasedByR3(d.t)))
  // R3 brings back the chain from before T2's activation, so the chain resumes from T1's place and the
  // move of each earlier transfer (generations 1 and 2) at a place above it is erased. The loss of an
  // erased transfer's topics is the store fault that the hosts which saw that place signal, not a
  // silent drop, whatever host writes. Generations 3 and 4 exist only after R3.
  def erasedByR3(t: int): bool = s.generation >= 3 and t < 3 and placeOf(t) > placeOf(1)
  pure def replacing(l: Lib, topics: Set[str], t: int, adopted: bool, after: str): Lib =
    { ...l, phase: "resolve", resolved: topics, transfer: t, adopt: adopted, after: after,
      lossTopics: Set() }
  // A store fault that this run already signalled for the context, shown again, is signalled no second
  // time: the context stays unknown and the library reads again.
  pure def faultPhase(l: Lib, kind: str): Lib = { ...l, phase: if (l.faultSignalled == kind) "unknown" else kind }
  // The failure bits that a write of topics over head old by instance i sets. A write may add a topic
  // its host dropped only where it is an activation and the topic is one of transferKeys, or where the
  // drop was recorded after the write's change was composed (through host operations). carried is the
  // set of host unfollows that a registration's request composed and its write commits.
  def writeFailures(i: int, old: Head, topics: Set[str], transferKeys: Set[str], through: int,
                    carried: Set[str]): Set[str] = {
    val h = s.hosts.get(host(i))
    // A topic the writing host durably dropped, and has not followed again, is a host change, not a
    // silent drop, whether or not that host recorded the transfer. This holds with BASE_RULE "older".
    // So is an unfollow that the write carries, though the host followed the topic again after its
    // request was composed. A session snapshot of a transfer whose move R3 erased is no newer transfer.
    // An activation commits its transfer's set, which replaces the set of each transfer at a lower
    // place (R10's replace rule), so the topics of those transfers that it lacks leave by design.
    val silent = s.owed.exists(o => o.c == ctx(i) and not(topics.contains(o.topic)) and
      not(signalled(o.c, o.t, o.topic)) and not(dropped(h).contains(o.topic)) and not(carried.contains(o.topic)) and
      not(placeOf(h.session.transfer) > placeOf(o.t) and not(erasedByR3(h.session.transfer))) and
      not(endedByLossDecision(host(i), o.c, o.t)) and not(endedByAdoption(host(i), o.c, o.t)) and
      not(erasedByR3(o.t)) and not(transferKeys != Set() and placeOf(o.t) < placeOf(s.generation)))
    val returned = topics.exclude(old.follows).exclude(transferKeys).intersect(dropped(h))
      .exists(t => lastOp(h, t) < through)
    (if (silent) Set("noSilentDrop") else Set()).union(if (returned) Set("noDroppedHostTopicReturns") else Set())
  }
  // A committed host unfollow of a topic on a context, by any host, ends the context's owed obligations
  // for that topic, as the writing host's own drop excuses its write in writeFailures. Checker state
  // only: held obligations stay per host. A call commits its own operation; a full-set registration
  // commits each unfollow it carries (the operations before through) that is the latest on its topic
  // among them and whose topic its set leaves out.
  def endObligations(c: int, topics: Set[str]): Set[Obligation] =
    s.owed.filter(o => not(o.c == c and topics.contains(o.topic)))
  def carriedUnfollows(i: int, topics: Set[str], through: int): Set[str] = {
    val log = s.hosts.get(host(i)).log
    TOPICS.exclude(topics).filter(t => {
      val n = log.indices().filter(m => m < through and log[m].topic == t).fold(-1, (a, b) => if (b > a) b else a)
      n >= 0 and not(log[n].add)
    })
  }

  action init = s' = {
    heads: CONTEXTS.mapBy(c => if (c == 0) EMPTY_HEAD else OLD_HEAD),
    hosts: HOSTS.mapBy(_ => INITIAL_HOST), libs: INSTANCES.mapBy(_ => DOWN), entries: Set(),
    latch: 0, key: "open", generation: 1, echo: true, storeFault: false,
    owed: Set(), held: Set(), signals: Set(), storeFaultSignals: Set(), calls: Set(), acked: Set(), lossDecisions: Set(),
    endingAdoptions: Set(),
    failures: Set(), tags: Set(), lastEvent: "init", budget: BUDGET, moving: false,
    before: Set(1, 2, 3, 4).mapBy(_ => CONTEXTS.mapBy(c => if (c == 0) EMPTY_HEAD else OLD_HEAD)) }

  action start(i: int): bool = all {
    s.libs.get(i).phase == "down",
    s' = norm({ ...s, libs: s.libs.set(i, { ...DOWN, phase: "read", starting: true,
      base: snapshotOf(s.hosts.get(host(i)), ctx(i)).base, position: s.hosts.get(host(i)).position }), lastEvent: "start" })
  }
  action readTail(i: int): bool = {
    val l = s.libs.get(i)
    val a = answer(ctx(i), s.heads.get(ctx(i)).kind != "live")
    val h = s.hosts.get(host(i))
    all {
      Set("read", "unknown", "wait").contains(l.phase),
      s' = norm({ ...s, libs: s.libs.set(i, { ...l, phase: "decide", answer: a,
        expected: a.head.newest, pair: a.head.registration, flagged: true,
        revision: h.revision, seenHigh: highestSeen(h), readPlace: h.session.place, readOps: h.log.length() }),
        lastEvent: "tail" })
    }
  }
  action decide(i: int): bool = {
    val l = s.libs.get(i)
    val a = l.answer
    val h = s.hosts.get(host(i))
    val recovery = a.head.kind != "live"
    val after = if (recovery) "ack" else "begin"
    val lp = a.sessionPlace
    val noValue = Set("absent", "lost").contains(a.head.kind)
    // This instance's own entries that could explain the latch but that no later answer can resolve
    // explain nothing: over a head with no value every one; over a live or retired head each whose
    // change is not the registration in force (its expects_change refuses a later landing), and each
    // whose change is where the head names no transfer (the entry activated nothing). The library
    // settles them with no set and decides as an instance with no entry would. Other instances' entries
    // and every hold still block.
    val freed = if (noValue) releasable(i, a)
      else releasable(i, a).filter(e => e.change != a.head.registration or a.head.transfer == 0)
    val own = entriesOf(i).exclude(freed).filter(e => e.change == a.head.registration)
    val blockers = blockersFor(i, a, freed)
    val decision = if (not(a.echo)) { ...l, phase: if (recovery) "echoChallenge" else "unknown", after: "ack" }
      // A latch below a place the host saw: catch-up rolled back.
      else if (lp > 0 and lp < l.seenHigh) faultPhase(l, "rollback")
      // An equal place under another transfer id.
      else if ((lp > 0 and conflict(h, a.latch, lp)) or (a.head.transfer > 0 and conflict(h, a.head.transfer, a.head.place)))
        faultPhase(l, "conflict")
      // Over a head with no value, released entries go by transfer_topics where the host has not
      // recorded the latch's transfer; under a recorded latch, to the settle with no set below.
      else if (noValue and freed != Set() and not(h.recorded.contains(a.latch))) {
        if (blockers != Set()) { ...l, phase: "wait" }
        else { ...l, phase: "loss", resolved: a.topics, lossTopics: a.topics, after: "ack" }
      } else if (a.head.transfer > 0 and not(h.recorded.contains(a.head.transfer))) {
        val topics = if (own != Set() or recovery) a.head.accepted else a.head.follows
        val base = if (own != Set()) own.fold(l.base, (_, e) => e.base) else l.base
        { ...replacing(l, topics, a.head.transfer, false, after), base: base, place: a.head.place,
          position: if (own != Set()) own.fold(l.position, (_, e) => e.position) else l.position }
      } else if (a.latch > 0 and not(h.recorded.contains(a.latch))) {
        if (blockers != Set()) { ...l, phase: "wait" }
        else if (a.head.kind == "live" or a.head.kind == "retired")
          { ...replacing(l, a.head.follows, 0, true, after), place: lp }
        else { ...l, phase: "loss", resolved: a.topics, lossTopics: a.topics, after: "ack", newContext: true }
      } else { ...l, phase: "settle", transfer: 0, adopt: false, resolved: Set(), after: after }
    val hh = if (not(a.echo)) { ...h, unknown: h.unknown.union(Set(ctx(i))),
      position: if (h.unknown.contains(ctx(i))) h.position else h.position + 1 } else h
    // An answer with its echo that no longer shows the signalled store fault ends that fault's record.
    val faultShown = Set("rollback", "conflict").contains(decision.phase) or (a.echo and decision.phase == "unknown")
    val releaseTag = if (a.head.kind == "live") "liveRelease" else if (a.head.kind == "retired") "retiredRelease"
      else "recordedLatchRelease"
    all {
      l.phase == "decide",
      s' = norm({ ...s, hosts: s.hosts.set(host(i), hh), lastEvent: "decide",
        libs: s.libs.set(i, { ...decision, decidedBlocked: blockedByRule(i, a), latchRecorded: h.recorded.contains(a.latch),
          faultSignalled: if (not(a.echo) or faultShown) l.faultSignalled else "",
          newContext: decision.phase == "loss", released: decision.phase == "loss" and freed != Set() }),
        failures: s.failures.union(if (Set("rollback", "conflict").contains(decision.phase) and decision.phase == l.faultSignalled)
          Set("storeFaultSignalledOnce") else Set())
          .union(if (decision.phase == "wait" and not(blockedByRule(i, a))) Set("waitOnlyWhenBlocked") else Set()),
        tags: s.tags.union(if (freed != Set() and Set("resolve", "settle").contains(decision.phase)) Set(releaseTag) else Set())
          .union(if (a.restored) Set("restoredSeen") else Set())
          .union(if (not(a.echo)) Set("echoMissingChallenge") else Set())
          .union(if (decision.phase == "wait") Set("waited") else Set()) })
    }
  }
  // A challenge answer without its echo registers nothing for the context until an answer with its
  // echo: the follow state stays unknown and the library reads the flagged tail check again after its
  // retry period. Over a head with no value (R5's missing head) the library asks contextIsNew once for
  // that challenge binding in a run, and the answer decides only whether a gap shows: on `new` no
  // report, on `known` the scope report. A `new` stands for that binding for the rest of the run: a
  // later answer without its echo gets no question and no report on its account. Over any other head
  // (a lost mark, an unknown resolution, a retirement) it asks nothing and sends the scope report.
  // decide has counted the missing echo.
  action echoChallenge(i: int): bool = {
    val l = s.libs.get(i)
    val h = s.hosts.get(host(i))
    val hd = l.answer.head
    val asks = hd.kind == "absent" and l.askedAt != hd.rev
    val isNew = asks and not(h.known.contains(ctx(i)))
    val stands = not(asks) and hd.kind == "absent" and l.newAt == hd.rev
    all {
      l.phase == "echoChallenge",
      s' = norm({ ...s, libs: s.libs.set(i, { ...l, phase: "unknown", askedAt: if (asks) hd.rev else l.askedAt,
          newAt: if (isNew) hd.rev else l.newAt }),
        tags: s.tags.union(Set(if (isNew) "echoNewNoReport" else if (stands) "echoNewStands" else "scopeGap")),
        failures: s.failures.union(if (asks and hd.kind != "absent") Set("contextIsNewOnlyOverAbsent") else Set())
          .union(if (asks and l.askedAt == hd.rev) Set("contextIsNewOncePerBinding") else Set()),
        lastEvent: if (isNew) "host answers new: no report; reads again"
          else if (stands) "new stands: no report; reads again" else "scope gap; reads again" })
    }
  }
  action resolve(i: int): bool = {
    val l = s.libs.get(i)
    val h = s.hosts.get(host(i))
    val retired = l.answer.head.kind == "retired"
    val missing = if (retired) l.resolved.intersect(s.heads.get(ctx(i)).collected) else Set()
    val lost = missing.exclude(follows(h, ctx(i)))
    all {
      l.phase == "resolve",
      if (not(retired) and s.storeFault and l.resolved != Set())
        s' = norm({ ...s, hosts: s.hosts.set(host(i), { ...h, unknown: h.unknown.union(Set(ctx(i))),
          position: if (h.unknown.contains(ctx(i))) h.position else h.position + 1 }),
          libs: s.libs.set(i, { ...l, phase: "unknown", failedTexts: true }), tags: s.tags.union(Set("textsFault")),
          lastEvent: "texts fault" })
      else s' = norm({ ...s, libs: s.libs.set(i, { ...l, phase: "settle",
        resolved: l.resolved.exclude(missing).union(missing.intersect(follows(h, ctx(i)))), lossTopics: lost }),
        tags: s.tags.union(if (retired) Set("retiredAdoption") else Set()), lastEvent: "texts resolved" })
    }
  }
  // R10 retries a failed texts read while the unknown state lasts, beside the tail check it reads again
  // and decides again on, so the retry stays enabled while that re-read waits or decides.
  action retryTexts(i: int): bool = {
    val l = s.libs.get(i)
    all {
      Set("unknown", "wait", "decide").contains(l.phase), l.failedTexts,
      s' = norm({ ...s, libs: s.libs.set(i, { ...l, phase: "resolve" }), lastEvent: "retry texts" })
    }
  }
  action settle(i: int): bool = {
    val l = s.libs.get(i)
    val h = s.hosts.get(host(i))
    // R10: the activation's own settle (hold) settles the head's current follows as the session's
    // intent, so a host change that another host committed since the activation counts; over a head
    // that is no longer live it settles the activation's accepted set.
    val settledSet = if (l.hold and s.heads.get(ctx(i)).kind == "live") s.heads.get(ctx(i)).follows else l.resolved
    val composed = compose(settledSet, l.deltas)
    val supplied = if (l.failedTexts) composed else settledSet
    val tid = if (l.transfer > 0) l.transfer else l.answer.latch
    val base = if (BASE_RULE == "read") l.readOps
      else if (BASE_RULE == "older") (if (l.transfer > 0) h.session.base else snapshotOf(h, ctx(i)).base)
      else l.base
    val snap: Snapshot = { present: true, topics: supplied, base: base, position: l.position,
      pair: l.pair, transfer: l.transfer, place: l.place }
    val fresh = l.transfer > 0 and not(h.recorded.contains(l.transfer))
    // A transfer's set replaces the session snapshot only at a place above the one the library read;
    // a lower place records the id. The revision guard makes the read place the stored one.
    val applies = fresh and l.place > l.readPlace
    val lower = fresh and not(applies)
    // The writes that the host guards by its revision: a replacement, an id recorded alone, an adoption.
    val writes = fresh or l.adopt
    val hh = { ...h,
      session: if (applies) snap else h.session,
      // A session settle clears only adoptions taken under a latch place at or below its own.
      adopted: if (applies) CONTEXTS.mapBy(c => if (h.adopted.get(c).place <= l.place) EMPTY_SNAPSHOT else h.adopted.get(c))
        else if (l.adopt) h.adopted.set(ctx(i), snap) else h.adopted,
      revision: if (writes) h.revision + 1 else h.revision,
      recorded: if (fresh) h.recorded.union(Set(l.transfer)) else h.recorded,
      seen: if (writes) h.seen.union(Set({ t: tid, place: l.place })) else h.seen,
      known: h.known.union(Set(ctx(i))),
      unknown: h.unknown.exclude(Set(ctx(i))), position: h.position + 1 }
    val owed = if (l.adopt or fresh) supplied.map(t => { c: ctx(i), t: tid, topic: t }) else Set()
    // The host holds a set because of a transfer only where the settle records it as intent: an
    // adopted context set, or a transfer snapshot that applies. A late settle that only records its
    // transfer id changes the intent no more and creates no host obligation.
    // A settle owes only the topics it leaves in the host's composed intent.
    val intent = follows(hh, ctx(i))
    val held = if (l.adopt or applies)
      supplied.intersect(intent).map(t => { h: host(i), c: ctx(i), t: tid, topic: t }) else Set()
    // A newer transfer's applied snapshot ends this host's obligations of older generations, by
    // catch-up's true places, never by the place the library was told. A settle after R3 under a
    // transfer whose move R3 erased ends nothing; endings made before R3 stand, since that replace was
    // a real activation then and the host that saw it signals the whole rollback.
    val kept1 = if (applies and not(erasedByR3(l.transfer)))
      s.held.filter(o => not(o.h == host(i) and placeOf(o.t) < placeOf(l.transfer))) else s.held
    // 2b(i): an adoption under a latch above every place the host saw ends its obligations under the
    // transfers it recorded, unless R3 erased the latch's move.
    val ends = l.adopt and l.place > highestSeen(h) and not(erasedByR3(tid))
    val kept = if (ends) kept1.filter(o => not(o.h == host(i) and h.recorded.contains(o.t))) else kept1
    // The settle reconciles; it does not resend history. For each topic that an unacknowledged host
    // operation touches, where the head as the settled registration left it differs from the composed
    // intent, it queues one change, carried by that topic's latest such operation, in place of that
    // topic's queued calls. Where they agree it queues nothing and records those operations
    // acknowledged under the pair. A lower place registers the intent again instead.
    val open = h.log.indices().filter(n => (applies or l.adopt) and
      not(s.acked.exists(a => a.h == host(i) and a.c == ctx(i) and a.n == n and a.pair == l.pair)) and
      not(s.calls.exists(k => k.i == i and k.n == n and (k.retry or k.resend))))
    val headSet = l.answer.head.follows
    val differ = open.map(n => h.log[n].topic).filter(t => headSet.contains(t) != intent.contains(t))
    val replay = differ.map(t => open.filter(n => h.log[n].topic == t).fold(-1, (m, n) => if (n > m) n else m))
      .filter(n => h.log[n].add == intent.contains(h.log[n].topic))
    val agreed = open.filter(n => not(differ.contains(h.log[n].topic)))
      .map(n => { h: host(i), c: ctx(i), n: n, pair: l.pair })
    val failed = Set(
      if (l.adopt and l.transfer != 0) "latchAdoptionDoesNotRecordTransfer" else "",
      if (l.adopt and l.decidedBlocked) "adoptionWaitsForExplanations" else "",
      if (l.adopt and l.place < highestSeen(h)) "noStaleAdoption" else "",
      if ((fresh or l.adopt) and supplied != composed) "resolvedReadKeepsCommittedDeltas" else "",
    ).exclude(Set(""))
    all {
      l.phase == "settle",
      // The host applies a write only if its revision is still the one the library read.
      if (writes and l.revision != h.revision) s' = norm({ ...s, libs: s.libs.set(i, { ...l, phase: "read" }),
        tags: s.tags.union(Set("revisionMoved")), lastEvent: "revision moved" })
      else s' = norm({ ...s, hosts: s.hosts.set(host(i), hh), entries: s.entries.filter(e => e.i != i),
        owed: s.owed.union(owed), held: kept.union(held), acked: s.acked.union(agreed),
        endingAdoptions: if (ends) s.endingAdoptions.union(Set({ h: host(i), c: ctx(i), t: tid, place: l.place, recorded: h.recorded }))
          else s.endingAdoptions,
        calls: s.calls.filter(k => not(k.i == i and not(k.retry) and not(k.resend) and open.contains(k.n)))
          .union(replay.map(n => { i: i, n: n, attempt: 0, retry: false, resend: false, committedPair: 0, through: n + 1 })),
        libs: s.libs.set(i, { ...l, phase: if (l.lossTopics != Set()) "loss" else if (l.after == "run" and not(lower)) "run" else "begin",
          ack: l.after == "ack", hold: false, failedTexts: false, deltas: NO_DELTAS,
          starting: if (l.after == "run") false else l.starting, revision: hh.revision }),
        failures: s.failures.union(failed),
        tags: s.tags.union(if (fresh) Set("settled") else if (l.adopt) Set("adopted") else Set()),
        lastEvent: "settle" })
    }
  }
  // The host refuses a guarded write after its compare (its lease was lost before the commit); the
  // library treats it as not applied and reads again.
  action settleRefused(i: int): bool = {
    val l = s.libs.get(i)
    all {
      l.phase == "settle", l.transfer > 0 or l.adopt, s.budget > 0,
      s' = norm({ ...s, libs: s.libs.set(i, { ...l, phase: "read" }), budget: s.budget - 1,
        tags: s.tags.union(Set("writeRefused")), lastEvent: "host write refused" })
    }
  }
  // What a registration requests. A new context (absent-head branch) takes the session snapshot
  // composed with the host's changes from the base that BASE_RULE names; otherwise the host's intent.
  def requestOf(l: Lib, h: Host, c: int): Set[str] =
    if (l.newContext) {
      val snap = snapshotOf(h, c)
      val b = if (BASE_RULE == "read") l.readOps else if (BASE_RULE == "older") snap.base
        else if (l.base > snap.base) l.base else snap.base
      replay(snap.topics, h.log, b)
    } else follows(h, c)
  action begin(i: int): bool = {
    val l = s.libs.get(i)
    val h = s.hosts.get(host(i))
    val topics = requestOf(l, h, ctx(i))
    val id = freshId
    all {
      l.phase == "begin",
      if (id == 0) s' = { ...s, failures: s.failures.union(Set("idPoolExhausted")), lastEvent: "id pool exhausted" }
      else s' = norm({ ...s, entries: s.entries.union(Set({ i: i, change: id, topics: topics, base: l.base, position: l.position,
          latchAtBegin: { t: l.answer.latch, place: l.answer.sessionPlace } })),
        hosts: s.hosts.set(host(i), { ...h, position: h.position + 1 }),
        libs: s.libs.set(i, { ...l, phase: "send", change: id, requested: topics, requestedThrough: h.log.length() }),
        lastEvent: "begin" })
    }
  }
  action register(i: int): bool = {
    val l = s.libs.get(i)
    val old = s.heads.get(ctx(i))
    // An acknowledged registration writes conditionally on its binding's revision: a head that became
    // live, or any write of the key since the read, answers a new challenge.
    val bindingMoved = old.kind == "live" or old.rev != l.answer.head.rev
    val moved = if (l.ack) bindingMoved else old.newest != l.expected
    val challenge = not(l.ack) and old.kind != "live"
    val equal = old.kind == "live" and old.accepted == l.requested and old.follows == l.requested
    // The latch stays until a later activation replaces it: a generation above the latch's.
    val activates = not(equal) and s.key == "open" and s.latch < s.generation
    val effective = if (activates) transferSet(s.generation) else l.requested
    val committed: Head = { kind: "live", registration: l.change, accepted: effective,
      transfer: if (activates) s.generation else 0, place: if (activates) placeOf(s.generation) else 0,
      follows: effective, newest: l.change, collected: Set(), rev: old.rev + 1 }
    val result = if (equal) old else committed
    val newOwed = if (activates) effective.map(t => { c: ctx(i), t: s.generation, topic: t }) else Set()
    val unread = if (l.ack) bindingMoved else not(l.flagged) or old.newest != l.expected
    // An ordinary full-set registration carries every host operation that its request composed. An
    // activation does not: the head follows the transfer's topic keys, not the request.
    val carried = if (activates) Set()
      else 0.to(l.requestedThrough - 1).map(n => { h: host(i), c: ctx(i), n: n, pair: result.registration })
    // The host unfollows that a committing full-set registration carries; an equal one writes nothing.
    val unfollowed = if (activates or equal) Set() else carriedUnfollows(i, result.follows, l.requestedThrough)
    // Variant V2c: on a registration that reaches the commit branch (one that commits, or finds its set
    // equal to the head), where the key is activated and the latch is absent or below the key's place,
    // catch-up writes the latch from the key in the registration's batch; a refused registration
    // (transfer_pending, a moved binding or a challenge) writes no latch.
    val repaired = if (s.key == "activated" and (s.latch == 0 or placeOf(s.latch) < placeOf(s.generation))) s.generation
      else s.latch
    // Catch-up reads the session's transfer key before the latch: a missing key is refused
    // transfer_pending and raises its missing-key alert, and nothing commits; the library retries the
    // registration under the same change.
    all {
      l.phase == "send",
      if (s.key == "deleted") s' = norm({ ...s, tags: s.tags.union(Set("keyMissingAlerted")),
        lastEvent: "transfer_pending: transfer key missing" })
      else if (s.moving) s' = norm({ ...s, lastEvent: "transfer_pending" })
      else if (moved or challenge) s' = norm({ ...s, libs: s.libs.set(i, { ...l, phase: "read", ack: false }),
        entries: s.entries.filter(e => e.change != l.change), lastEvent: "registration_moved/challenge" })
      else s' = norm({ ...s, heads: s.heads.set(ctx(i), result),
        before: if (activates) s.before.set(s.generation, s.heads) else s.before,
        latch: if (activates) s.generation else repaired, key: if (activates) "activated" else s.key,
        owed: endObligations(ctx(i), unfollowed).union(newOwed),
        acked: s.acked.union(carried),
        failures: s.failures.union(writeFailures(i, old, result.follows, if (activates) effective else Set(), l.requestedThrough,
          unfollowed))
          .union(if (unread) Set("registrationReadWhatItReplaced") else Set()),
        // An activation's own answer gets the place checks: a place below the highest place the
        // registration's read saw, or an equal place under another transfer id, is a store fault. An
        // equal registration commits nothing; its head's transfer goes through the settle rules.
        libs: s.libs.set(i, if (activates and result.place < l.seenHigh)
          { ...l, phase: "rollback", pair: result.registration, registered: result.registration }
          else if (activates and conflict(s.hosts.get(host(i)), result.transfer, result.place))
          { ...l, phase: "conflict", pair: result.registration, registered: result.registration }
          else if (result.transfer > 0 and not(s.hosts.get(host(i)).recorded.contains(result.transfer)))
          { ...replacing(l, result.accepted, result.transfer, false, "run"), hold: true,
            pair: result.registration, registered: result.registration, place: result.place,
            revision: s.hosts.get(host(i)).revision, readOps: s.hosts.get(host(i)).log.length(),
            seenHigh: highestSeen(s.hosts.get(host(i))), readPlace: s.hosts.get(host(i)).session.place,
            answer: { ...l.answer, head: result, latch: if (activates) s.generation else s.latch,
              sessionPlace: placeOf(if (activates) s.generation else s.latch), restored: false } }
          else { ...l, phase: "settle", transfer: 0, adopt: false, resolved: Set(), after: "run",
            pair: result.registration, registered: result.registration }),
        tags: s.tags.union(if (activates) Set("activated") else Set()), lastEvent: "register" })
    }
  }
  action loss(i: int): bool = {
    val l = s.libs.get(i)
    val h = s.hosts.get(host(i))
    val held = requestOf(l, h, ctx(i))
    val missing = l.lossTopics.exclude(held)
    // A decision on a head that gives no set; the loss of a retired head's collected follows is not one.
    val lostHead = Set("absent", "lost").contains(l.answer.head.kind)
    // Over a retired head the library compares only the collected digests with the host's intent and
    // signals those the intent lacks. Over a head that gives no set, transfer_topics decide, or, where
    // the answer has none, a loss naming the latch's transfer.
    val byDigests = l.answer.head.kind == "retired" or l.answer.hasTopics
    val signal = missing != Set() or not(byDigests)
    val topics = if (byDigests) missing else transferSet(l.answer.latch)
    // A decision over a head with no value under a latch whose transfer the host had recorded compares
    // no transfer_topics, so a signal there is wrong.
    val wrong = l.answer.head.kind == "live" or l.decidedBlocked or (lostHead and l.latchRecorded) or
      (byDigests and (topics == Set() or topics.intersect(held) != Set()))
    // Over a retired head whose ended registration activated a transfer, the collected digests are of
    // that registration's accepted set, so the signal names that transfer; otherwise session_transfer.
    val named = l.answer.head.kind == "retired" and l.answer.head.transfer > 0
    val given = if (signal) topics.map(t => { h: host(i), c: ctx(i), t: if (named) l.answer.head.transfer else l.answer.latch,
        topic: t, at: h.log.length(), place: if (named) l.answer.head.place else l.answer.sessionPlace }) else Set()
    all {
      l.phase == "loss",
      s' = norm({ ...s,
        entries: if (l.released) s.entries.exclude(releasable(i, l.answer)) else s.entries,
        signals: s.signals.union(given),
        lossDecisions: if (lostHead) s.lossDecisions.union(Set({ h: host(i), c: ctx(i), t: l.answer.latch, place: l.answer.sessionPlace }))
          else s.lossDecisions,
        failures: if (signal and wrong) s.failures.union(Set("lossOnlyForMissingTopics"))
          else s.failures,
        hosts: s.hosts.set(host(i), { ...h, unknown: h.unknown.exclude(Set(ctx(i))), position: h.position + 1,
          known: h.known.union(Set(ctx(i))) }),
        libs: s.libs.set(i, { ...l, phase: "begin", ack: true, lossTopics: Set(), released: false }),
        tags: s.tags.union(if (missing == Set()) Set("lostNoMissing") else Set("lostMissing")),
        lastEvent: "lost-head decision" })
    }
  }
  action userChange(h: int, t: str, add: bool): bool = {
    val hh = s.hosts.get(h)
    val n = hh.log.length()
    val added = INSTANCES.filter(i => host(i) == h and s.libs.get(i).phase != "down").map(i =>
      { i: i, n: n, attempt: 0, retry: false, resend: false, committedPair: 0, through: n + 1 })
    all {
      s.budget > 0, n < MAX_OPS,
      s' = norm({ ...s, hosts: s.hosts.set(h, { ...hh, log: hh.log.append({ topic: t, add: add, cause: "user" }),
        position: hh.position + 1 }), calls: s.calls.union(added), budget: s.budget - 1,
        lastEvent: if (add) "host follow" else "host unfollow" })
    }
  }
  // The library sends the call of operation key (k.i, k.n). Original sends run in operation order
  // within one context; an explicit superseded resend is the only call that bypasses that order.
  // A queued call sends only the topics on which its operation is still the host's latest; a later
  // host change of the same topic empties it, and it sends nothing.
  action sendChange(k: Call, lost: bool): bool = {
    val i = k.i
    val l = s.libs.get(i)
    val old = s.heads.get(ctx(i))
    val h = s.hosts.get(host(i))
    val op = h.log[k.n]
    val topics = applyOp(old.follows, op)
    val id = if (k.attempt == 0) freshId else k.attempt
    val unknown = h.unknown.contains(ctx(i))
    val early = (l.starting and not(unknown)) or (l.hold and not(unknown))
    val reversed = not(k.resend) and lastOp(h, op.topic) != k.n
    all {
      s.calls.contains(k), not(k.retry), old.kind == "live", id > 0,
      k.resend or not(s.calls.exists(q => q.i == i and not(q.retry) and not(q.resend) and q.n < k.n)),
      Set("run", "unknown").contains(l.phase), not(early),
      if (reversed) s' = norm({ ...s, calls: s.calls.exclude(Set(k)), lastEvent: "reversed change sends nothing" })
      else s' = norm({ ...s, heads: s.heads.set(ctx(i), { ...old, follows: topics, newest: id, rev: old.rev + 1 }),
        owed: endObligations(ctx(i), if (op.add) Set() else Set(op.topic)),
        calls: s.calls.exclude(Set(k)).union(if (lost)
          Set({ ...k, attempt: id, retry: true, committedPair: old.registration }) else Set()),
        acked: if (lost) s.acked else s.acked.union(h.log.indices().filter(n => n <= k.n and h.log[n].topic == op.topic)
          .map(n => { h: host(i), c: ctx(i), n: n, pair: old.registration })),
        libs: s.libs.set(i, { ...l, deltas: if (l.failedTexts)
          l.deltas.set(op.topic, if (op.add) "add" else "remove") else l.deltas }),
        failures: s.failures.union(writeFailures(i, old, topics, Set(), k.through, Set()))
          .union(if (early) Set("changesWaitForStartAndSettle") else Set()),
        lastEvent: if (lost) "change lost answer" else "change committed" })
    }
  }
  // A retry of a lost answer finds the attempt's own commit. A commit under a pair that is no longer
  // in force was superseded: it is sent again only while the host's intent still holds the change.
  action retryChange(k: Call): bool = {
    val current = s.heads.get(ctx(k.i))
    val h = s.hosts.get(host(k.i))
    val op = h.log[k.n]
    val superseded = k.committedPair != current.registration
    val wanted = follows(h, ctx(k.i)).contains(op.topic) == op.add
    val resend = superseded and wanted
    all {
      s.calls.contains(k), k.retry, current.kind == "live",
      s' = norm({ ...s, calls: s.calls.exclude(Set(k)).union(if (resend)
          Set({ ...k, attempt: 0, retry: false, resend: true, committedPair: 0, through: h.log.length() }) else Set()),
        acked: if (superseded) s.acked else s.acked.union(h.log.indices().filter(n => n <= k.n and h.log[n].topic == op.topic)
          .map(n => { h: host(k.i), c: ctx(k.i), n: n, pair: k.committedPair })),
        tags: s.tags.union(if (superseded) Set(if (resend) "resent" else "notResent") else Set()),
        lastEvent: if (resend) "superseded resend" else "retry resolved/superseded refusal" })
    }
  }
  def firstCall(i: int, t: str, add: bool, retry: bool): Set[Call] = {
    val log = s.hosts.get(host(i)).log
    val matches = s.calls.filter(k => k.i == i and k.retry == retry and log[k.n].topic == t and log[k.n].add == add)
    matches.filter(k => matches.forall(q => k.n <= q.n))
  }
  action sendTopic(i: int, t: str, add: bool, lost: bool): bool = {
    nondet k = firstCall(i, t, add, false).oneOf()
    sendChange(k, lost)
  }
  action retryTopic(i: int, t: str, add: bool): bool = {
    nondet k = firstCall(i, t, add, true).oneOf()
    retryChange(k)
  }
  action sendKey(i: int, n: int): bool = {
    nondet k = s.calls.filter(k => k.i == i and k.n == n and not(k.retry)).oneOf()
    sendChange(k, false)
  }
  action retryKey(i: int, n: int): bool = {
    nondet k = s.calls.filter(k => k.i == i and k.n == n and k.retry).oneOf()
    retryChange(k)
  }
  // A refusal recovery (R10: "a recovery that a refusal rather than a challenge starts") runs only on a
  // refusal: catch-up refuses this library's queued or retried follow or unfollow over a head that is
  // not live, and the refusal starts the recovery in the same step. A scope registration follows a host
  // call, which the model leaves free.
  action recover(i: int, refusal: bool): bool = {
    val l = s.libs.get(i)
    all {
      l.phase == "run", not(s.hosts.get(host(i)).unknown.contains(ctx(i))), not(l.hold),
      not(refusal) or (s.calls.exists(k => k.i == i) and s.heads.get(ctx(i)).kind != "live"),
      s' = norm({ ...s, libs: s.libs.set(i, { ...l, phase: "read", ack: false, flagged: false,
        base: snapshotOf(s.hosts.get(host(i)), ctx(i)).base, position: s.hosts.get(host(i)).position }),
        lastEvent: if (refusal) "refusal recovery" else "scope registration" })
    }
  }
  // Acknowledgements live only in the library's memory, so a crash of the host's libraries loses them.
  action crash(h: int): bool = all {
    s.budget > 0,
    s' = norm({ ...s, libs: INSTANCES.mapBy(i => if (host(i) == h) DOWN else s.libs.get(i)),
      calls: s.calls.filter(k => host(k.i) != h), acked: s.acked.filter(a => a.h != h), budget: s.budget - 1,
      tags: s.tags.union(Set("crashed")), lastEvent: "crash" })
  }
  action retire(c: int): bool = all {
    s.budget > 0, s.heads.get(c).kind == "live",
    s' = norm({ ...s, heads: s.heads.set(c, { ...s.heads.get(c), kind: "retired", rev: s.heads.get(c).rev + 1 }), budget: s.budget - 1,
      lastEvent: "retire" })
  }
  action collect(c: int, t: str): bool = all {
    s.budget > 0, s.heads.get(c).kind == "retired", s.heads.get(c).follows.contains(t),
    s' = norm({ ...s, heads: s.heads.set(c, { ...s.heads.get(c),
      collected: s.heads.get(c).collected.union(Set(t)) }), budget: s.budget - 1, lastEvent: "collect retired text" })
  }
  action lose(c: int): bool = all {
    s.budget > 0, s.heads.get(c).kind != "absent",
    s' = norm({ ...s, heads: s.heads.set(c, { ...EMPTY_HEAD, kind: "lost", rev: s.heads.get(c).rev + 1 }), budget: s.budget - 1,
      lastEvent: "lose" })
  }
  action availability(echo: bool, store: bool): bool = all {
    s.budget > 0,
    s' = norm({ ...s, echo: echo, storeFault: store, budget: s.budget - 1, lastEvent: "availability" })
  }
  // A rolled-back latch, or an equal place under another transfer id: the library replaces nothing,
  // ends no obligation, signals the store fault (naming the transfer whose topics it keeps) and acts
  // no further on that answer. The context's follow state is then unknown: follows and unfollows go
  // on, and the library reads the flagged tail check again after its retry period and decides again,
  // signalling that fault once until an answer no longer shows it.
  action signalStoreFault(i: int): bool = {
    val l = s.libs.get(i)
    val h = s.hosts.get(host(i))
    all {
      Set("rollback", "conflict").contains(l.phase),
      s' = norm({ ...s, libs: s.libs.set(i, { ...l, phase: "unknown", faultSignalled: l.phase }),
        storeFaultSignals: s.storeFaultSignals.union(Set({ h: host(i), c: ctx(i), kind: l.phase })),
        hosts: s.hosts.set(host(i), { ...h, unknown: h.unknown.union(Set(ctx(i))),
          position: if (h.unknown.contains(ctx(i))) h.position else h.position + 1 }),
        tags: s.tags.union(Set(if (l.phase == "rollback") "rollbackSignalled" else "conflictSignalled")),
        failures: s.failures.union(if (s.tags.contains("restored")) Set() else Set("storeFaultOnlyAfterRestore")),
        lastEvent: if (l.phase == "rollback") "rollback: store fault signalled" else "equal place: store fault signalled" })
    }
  }
  // Catch-up restores (INFRA-8632's three cases): R1 and R3 after T2's activation, R2 after T1's or T2's.
  // A restore keeps each head that it proves unchanged since the restored point, the records as they
  // stood before generation g's activation, and writes only the lost mark of every other head.
  def restoredHeads(g: int): int -> Head = CONTEXTS.mapBy(c => {
    val h = s.heads.get(c)
    if (h == s.before.get(g).get(c)) h else { ...EMPTY_HEAD, kind: "lost", rev: h.rev + 1 }
  })
  // R1: the bucket comes back from before T2's activation while T2's key stays activated: tail answers
  // echo the older latch (T1, a lower place), challenges answer from the key, and nothing can activate
  // again.
  action restoreR1 = all {
    s.latch == 2, s.key == "activated", s.budget > 0,
    s' = norm({ ...s, heads: restoredHeads(2), latch: 1, budget: s.budget - 1,
      tags: s.tags.union(Set("restored")), lastEvent: "restore R1: latch T1 echoed, T2's key stays" })
  }
  // R2: the bucket comes back from before T1's activation while the transfer key stays activated: no
  // latch, so no tail answer carries session_transfer or session_place, as after the collector deleted
  // the record.
  action restoreR2 = all {
    s.latch >= 1, s.key == "activated", s.budget > 0,
    s' = norm({ ...s, heads: restoredHeads(1), latch: 0, budget: s.budget - 1,
      tags: s.tags.union(Set("restored", "restoredR2")), lastEvent: "restore R2: no latch, the key stays" })
  }
  // R3: the chain, the transfers and the bucket come back from before T2's activation; the next
  // activation, of transfer g, answers place 3 (below T2's) or place 4 (T2's) again.
  action restoreR3(g: int): bool = all {
    s.latch == 2, s.budget > 0,
    s' = norm({ ...s, heads: restoredHeads(2), latch: 1, generation: g, key: "open", moving: false, budget: s.budget - 1,
      tags: s.tags.union(Set("restored")), lastEvent: if (g == 3) "restore R3: next place lower" else "restore R3: next place equal" })
  }
  // The move back: the latch stays; a registration is refused transfer_pending and the library
  // retries it under the same change, with no new read.
  action nextTransfer = all {
    s.generation == 1, s.latch == 1, not(s.moving), s.budget > 0,
    s' = norm({ ...s, moving: true, budget: s.budget - 1, lastEvent: "move back" })
  }
  // The second forward move opens generation 2's key. Only its activation replaces the latch.
  action forwardAgain = all {
    s.moving, s.budget > 0,
    s' = norm({ ...s, moving: false, generation: 2, key: "open", budget: s.budget - 1,
      lastEvent: "second forward transfer" })
  }
  // The move tool deletes the activated transfer key while its move is still the newest: catch-up
  // refuses every registration of the session transfer_pending, with its missing-key alert, until a
  // newer move's compare-and-set writes that move's key (forwardAgain, or R3's restored chain).
  action deleteTransferKey = all {
    s.key == "activated", s.budget > 0,
    s' = norm({ ...s, key: "deleted", budget: s.budget - 1, lastEvent: "transfer key deleted" })
  }
  // The collector deletes the session's latch record only once the transfer key holds a delete marker
  // (read twice an hour apart, catch-up's latchExpired): while the key is activated the latch stays. No
  // tail answer then carries session_transfer or session_place until an activation writes the latch.
  action collectLatch = all {
    s.latch >= 1, s.key == "deleted", s.budget > 0,
    s' = norm({ ...s, latch: 0, budget: s.budget - 1, tags: s.tags.union(Set("latchCollected")),
      lastEvent: "collector deleted the latch" })
  }
  action protocol(i: int): bool = any {
    start(i), readTail(i), decide(i), echoChallenge(i), resolve(i), retryTexts(i), settle(i), begin(i), register(i), loss(i),
    signalStoreFault(i), recover(i, true), recover(i, false) }
  action step = any {
    nondet i = INSTANCES.oneOf()
    any { protocol(i), settleRefused(i) },
    nondet k = s.calls.oneOf()
    nondet lost = Set(true, false).oneOf()
    any { sendChange(k, lost), retryChange(k) },
    nondet h = HOSTS.oneOf()
    nondet t = TOPICS.oneOf()
    nondet add = Set(true, false).oneOf()
    any { userChange(h, t, add), crash(h) },
    nondet c = CONTEXTS.oneOf()
    nondet e = Set(true, false).oneOf()
    nondet f = Set(true, false).oneOf()
    nondet topic = TOPICS.oneOf()
    nondet g = Set(3, 4).oneOf()
    any { retire(c), collect(c, topic), lose(c), availability(e, f), nextTransfer, forwardAgain, deleteTransferKey,
      collectLatch, restoreR1, restoreR2, restoreR3(g) },
    s' = s }

  // Each property is a bounded state predicate: a sticky failure bit that the violating transition
  // set from its own pre-state and result, and, where needed, a check of the current state. A held
  // obligation under a transfer whose move R3 erased is met by the store fault, as at a write.
  val noSilentDrop = not(s.failures.contains("noSilentDrop")) and s.held.forall(o => {
    val h = s.hosts.get(o.h)
    follows(h, o.c).contains(o.topic) or signalled(o.c, o.t, o.topic) or dropped(h).contains(o.topic) or
      endedByLossDecision(o.h, o.c, o.t) or erasedByR3(o.t)
  })
  val registrationReadWhatItReplaced = not(s.failures.contains("registrationReadWhatItReplaced"))
  val changesWaitForStartAndSettle = not(s.failures.contains("changesWaitForStartAndSettle"))
  val latchAdoptionDoesNotRecordTransfer = not(s.failures.contains("latchAdoptionDoesNotRecordTransfer"))
  val adoptionWaitsForExplanations = not(s.failures.contains("adoptionWaitsForExplanations"))
  val resolvedReadKeepsCommittedDeltas = not(s.failures.contains("resolvedReadKeepsCommittedDeltas"))
  val lossOnlyForMissingTopics = not(s.failures.contains("lossOnlyForMissingTopics"))
  val noDroppedHostTopicReturns = not(s.failures.contains("noDroppedHostTopicReturns")) and
    HOSTS.forall(h => CONTEXTS.forall(c => follows(s.hosts.get(h), c).intersect(dropped(s.hosts.get(h))) == Set()))
  // A host's own follow stays followed unless a later own operation on the topic, a loss signal
  // given after that follow, or a transfer snapshot that absorbed the follow removed it.
  val noFollowedHostTopicLeaves = HOSTS.forall(h => CONTEXTS.forall(c => {
    val hh = s.hosts.get(h)
    val snap = snapshotOf(hh, c)
    hh.log.indices().forall(n => {
      val op = hh.log[n]
      val later = hh.log.indices().exists(k => k > n and hh.log[k].topic == op.topic)
      not(op.add) or op.cause != "user" or later or follows(hh, c).contains(op.topic) or
        (snap.transfer > 0 and n < snap.base) or
        s.signals.exists(g => g.h == h and g.c == c and g.topic == op.topic and g.at > n)
    })
  }))
  val idPoolNeverExhausted = not(s.failures.contains("idPoolExhausted"))
  val noStaleAdoption = not(s.failures.contains("noStaleAdoption"))
  val storeFaultOnlyAfterRestore = not(s.failures.contains("storeFaultOnlyAfterRestore"))
  val storeFaultSignalledOnce = not(s.failures.contains("storeFaultSignalledOnce"))
  val contextIsNewOnlyOverAbsent = not(s.failures.contains("contextIsNewOnlyOverAbsent"))
  val contextIsNewOncePerBinding = not(s.failures.contains("contextIsNewOncePerBinding"))
  // A decision waits only where blockedByRule holds: a wait for an entry that the rule releases, or for
  // nothing the rule names, is never justified.
  val waitOnlyWhenBlocked = not(s.failures.contains("waitOnlyWhenBlocked"))
  pure def lastOp(h: Host, t: str): int = h.log.indices().filter(n => h.log[n].topic == t).fold(-1, (m, n) => if (n > m) n else m)
  // Once an instance's registration in force has settled, each topic in the head that its host
  // dropped, and has not followed again, has a pending call of that host operation for that context,
  // unless that operation's own commit under the registration's pair was recorded.
  val addedDropsHaveUnfollowCalls = INSTANCES.forall(i => {
    val l = s.libs.get(i)
    val hd = s.heads.get(ctx(i))
    val h = s.hosts.get(host(i))
    // The window is the instance's own write: the registration its registration committed or found
    // equal, once settled. A library that signalled a store fault, and has decided no answer since that
    // no longer shows it, settled nothing.
    val window = hd.kind == "live" and l.registered != 0 and hd.registration == l.registered and
      Set("run", "unknown").contains(l.phase) and not(l.hold) and l.faultSignalled == ""
    not(window) or hd.follows.intersect(dropped(h)).forall(t => {
      val n = lastOp(h, t)
      s.calls.exists(k => k.i == i and k.n == n) or
        s.acked.contains({ h: host(i), c: ctx(i), n: n, pair: hd.registration })
    })
  })
  val allSafety = noSilentDrop and registrationReadWhatItReplaced and changesWaitForStartAndSettle and
    latchAdoptionDoesNotRecordTransfer and adoptionWaitsForExplanations and resolvedReadKeepsCommittedDeltas and
    lossOnlyForMissingTopics and noDroppedHostTopicReturns and noFollowedHostTopicLeaves and idPoolNeverExhausted and
    addedDropsHaveUnfollowCalls and noStaleAdoption and storeFaultOnlyAfterRestore and storeFaultSignalledOnce and
    contextIsNewOnlyOverAbsent and contextIsNewOncePerBinding and waitOnlyWhenBlocked

  // Property 2 under its assumptions: every protocol step of each instance and every call of each
  // operation key, with a delivered answer, is weakly fair; echo and stores eventually stay healthy.
  // The external-work budget bounds crashes, so each instance eventually stays up. Every temporal
  // property also assumes that a move back eventually ends and that a transfer key deleted under the
  // newest move is eventually replaced: while either lasts catch-up refuses each registration
  // transfer_pending (the deleted key with its alert), an environment that no library can outlast.
  // Checked only by TLC.
  def keyDeletedUnderNewestMove: bool = s.key == "deleted"
  def refusalsEnd: bool = not(s.moving) and not(keyDeletedUnderNewestMove)
  temporal fairProtocol = INSTANCES.forall(i =>
    weakFair(start(i), s) and weakFair(readTail(i), s) and weakFair(decide(i), s) and
    weakFair(echoChallenge(i), s) and weakFair(resolve(i), s) and weakFair(retryTexts(i), s) and
    weakFair(settle(i), s) and weakFair(loss(i), s) and weakFair(begin(i), s) and weakFair(register(i), s) and
    weakFair(signalStoreFault(i), s) and
    OPS.forall(n => weakFair(sendKey(i, n), s) and weakFair(retryKey(i, n), s)))
  // What a read by instance i would show now: a latch place below the highest place its host saw (a
  // rollback), or an equal place under another transfer id (a conflict).
  def storeFaultShows(i: int): bool = {
    val a = answer(ctx(i), s.heads.get(ctx(i)).kind != "live")
    val h = s.hosts.get(host(i))
    a.echo and ((a.sessionPlace > 0 and (a.sessionPlace < highestSeen(h) or conflict(h, a.latch, a.sessionPlace))) or
      (a.head.transfer > 0 and conflict(h, a.head.transfer, a.head.place)))
  }
  // Property 2 also assumes that a rollback or conflicting place that each new read shows eventually
  // stops showing to the instance: each ends when its cause ends, which a lasting R1 (a latch below a
  // place the host saw, with no activation to come) never does.
  temporal unknownEventuallyResolves =
    (fairProtocol and eventually(always(s.echo and not(s.storeFault) and refusalsEnd))) implies
    INSTANCES.forall(i => eventually(always(not(storeFaultShows(i)))) implies
      always((s.hosts.get(host(i)).unknown.contains(ctx(i)) and s.libs.get(i).phase != "down") implies
        eventually(not(s.hosts.get(host(i)).unknown.contains(ctx(i))))))
  // The head of an activation eventually drops a topic its host dropped and has not followed again,
  // where from some point on no host's intent for the context holds the topic: under R10 each host's
  // registration brings the head to that host's own intent, so between hosts the last writer wins. A
  // running library reads the flagged check again after its retry period (fairTailCheck), so the
  // dropping host's intent reaches the head. Checked only by TLC, under the same assumptions.
  temporal droppedTopicEventuallyLeavesHead =
    (fairProtocol and fairTailCheck and eventually(always(s.echo and not(s.storeFault) and refusalsEnd))) implies
    INSTANCES.forall(i => TOPICS.forall(t =>
      eventually(always(HOSTS.forall(h => not(follows(s.hosts.get(h), ctx(i)).contains(t))))) implies
        always((s.heads.get(ctx(i)).follows.contains(t) and dropped(s.hosts.get(host(i))).contains(t) and
          s.libs.get(i).phase != "down") implies
          eventually(not(s.heads.get(ctx(i)).follows.contains(t)) or not(dropped(s.hosts.get(host(i))).contains(t))))))
  // R1 with two hosts: a topic that a host's intent holds for a transfer is eventually in the context's
  // live head, or signalled, unless the host's intent stops holding it for that transfer (a newer
  // transfer replaced it, the host dropped it, or a lost-head decision above its place ended it) or R3
  // erased that transfer's move. The fairness it needs: fairProtocol; fairTailCheck, the periodic tail
  // check (a running library reads the flagged check again after its retry period); echo and stores
  // eventually always healthy. The external-work budget bounds crashes and every other environment
  // step. Checked only by TLC.
  temporal fairTailCheck = INSTANCES.forall(i => weakFair(recover(i, false), s))
  def heldInIntent(h: int, c: int, t: int, topic: str): bool =
    s.held.contains({ h: h, c: c, t: t, topic: topic }) and follows(s.hosts.get(h), c).contains(topic) and
      not(endedByLossDecision(h, c, t)) and not(erasedByR3(t))
  temporal heldTopicEventuallyInHeadOrSignalled =
    (fairProtocol and fairTailCheck and eventually(always(s.echo and not(s.storeFault) and refusalsEnd))) implies
      HOSTS.forall(h => CONTEXTS.forall(c => Set(1, 2, 3, 4).forall(t => TOPICS.forall(topic =>
        always(heldInIntent(h, c, t, topic) implies eventually((s.heads.get(c).kind == "live" and
          s.heads.get(c).follows.contains(topic)) or signalled(c, t, topic) or not(heldInIntent(h, c, t, topic))))))))
  // An instance that waits for an entry or a pending settle that could explain a latch eventually
  // stops waiting. A waiting library reads again and decides again, so its decide steps belong to the
  // wait. Checked only by TLC.
  temporal waitEventuallyEnds = (fairProtocol and fairTailCheck and eventually(always(refusalsEnd))) implies
    INSTANCES.forall(i => always(s.libs.get(i).phase == "wait" implies
      eventually(not(Set("wait", "decide").contains(s.libs.get(i).phase)))))
  // After R3, a restore that removes the latch (R2), the collector's deletion of the latch, or the
  // deletion of the transfer key can take away every answer that carries a place before the host that
  // saw the erased place reads again, and a library cannot signal what no answer shows. True while none
  // has followed R3 (R2 cannot come before R3).
  def placesShownSinceR3: bool = not(s.tags.contains("restoredR2")) and not(s.tags.contains("latchCollected")) and
    s.key != "deleted"
  // A host that recorded, or adopted under, a transfer whose move R3 erased, and that runs, eventually
  // signals the store fault at a read: the rollback, or, where the restored chain's next activation
  // answers the erased place again (transfer 4 after R3(4)), the equal place under another id. A read
  // without the echo shows no place, so the echo must eventually stay on. Premise: no R2, latch
  // collection or key deletion follows R3 before that host's read; the model keeps no record of a
  // host's reads, so the property holds the host to its signal only until such a step. Checked only
  // by TLC.
  temporal erasedTransferSignalled = (fairProtocol and fairTailCheck and eventually(always(s.echo and refusalsEnd))) implies
    HOSTS.forall(h => always((s.hosts.get(h).seen.exists(x => erasedByR3(x.t)) and placesShownSinceR3 and
      INSTANCES.exists(i => host(i) == h and s.libs.get(i).phase != "down")) implies
      eventually(s.storeFaultSignals.exists(f => f.h == h) or not(placesShownSinceR3))))

  observation activationAndSettle = s.tags.contains("activated") and s.tags.contains("settled")
  observation crashBeforeSettleRecovery = s.tags.contains("crashed") and s.tags.contains("settled")
  observation latchOnlyAdoption = s.tags.contains("adopted")
  observation lostHeadWithMissing = s.tags.contains("lostMissing")
  observation lostHeadWithoutMissing = s.tags.contains("lostNoMissing")
  observation challengeWithoutEcho = s.tags.contains("echoMissingChallenge")
  observation retiredHeadAdoption = s.tags.contains("retiredAdoption")
  observation supersededResent = s.tags.contains("resent")
  observation supersededNotResent = s.tags.contains("notResent")
  observation restoredAnswerSeen = s.tags.contains("restoredSeen")
}

// The model at its own sizes: two hosts, two contexts, their four instances, 12 operations per host, 48
// change ids and an external-work budget of 12. The witness rows import follow_intent_core with these
// arguments, which generate_witnesses.py reads from here.
module follow_intent {
  import follow_intent_core(HOSTS = Set(0, 1), CONTEXTS = Set(0, 1), INSTANCES = Set(0, 1, 2, 3), MAX_OPS = 12,
    IDS = 1.to(48), BUDGET = 12).*
}
