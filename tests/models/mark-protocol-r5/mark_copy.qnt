// -*- mode: Bluespec; -*-
/// The mark core's records and fan-out's copies (round 5b), on INFRA-7055's mark contract v3, INFRA-9512's spec v19
/// and INFRA-9512's copy rules v7, which replace the copy design for every core rule (spec v19 governs where they
/// differ). It models fan-out's two stores, `envoy_session_marks` (the records) and `envoy_fanout` (the copies, the
/// owner key and `marks-reconciled`), and `envoy_session_ends`: the copy written before its record with the version and
/// the writer's term, the tombstone, the refused write's write-back to `prior`, the reconcile's branches, the gate, the
/// pending view and its fenced decision, the restore wake, the three sources of case m, and INFRA-9512's deposed
/// partition owner, whose writes land after a takeover or a restart. Contract v3 removed rows 4, 6, 8, 9, 11 and 13
/// (INFRA-6725 v30), so no `limit.<sid>`, `taken.<sid>`, flag or anchor is modelled; the role service is a minimal reader
/// of `mark.<sid>` that releases a binding's claims (contract v3 row 10). README.md names the actors, the invariants and
/// what this module leaves out; r5b-differences.md names each rule's source line.
module mark_copy {
  // ===== Bounds =====
  pure val SESSIONS = Set("S", "T")
  /// Suspend numbers of one binding; a returned session's new binding starts again at 1.
  pure val MAX_N = 2
  pure val MAX_G = 2
  /// A tick is 24 hours. ENVOY_NOTIFICATIONS' age: 72 hours.
  pure val AGE = 3
  /// EndKeyKeep and the tombstone keep: 96 hours.
  pure val KEEP = 4
  pure val MAX_TIME = 10
  pure val MAX_DISRUPT = 3
  pure val MAX_MSGS = 6
  pure def imax(a: int, b: int): int = if (a > b) a else b

  // ===== Types =====
  /// mark.<sid>. `kind` is the end's case, "" while the mark stands; `endAt` the stored time of the write that ended
  /// it; `rev` the stream sequence of its last write, 0 where the key is absent.
  type MarkRec = { has: bool, g: int, n: int, ended: bool, kind: str, endAt: int, ver: int, term: int, rev: int }
  /// What a create's copy replaced: no copy (tomb false) or an older tombstone.
  type Prior = { tomb: bool, g: int, n: int, ver: int, term: int, delAt: int }
  /// The written-back mark that a start's or takeover's write-back keeps in the copy.
  type Pend = { has: bool, g: int, n: int, op: str }
  /// An end of the record's N that the copy holds and the record lacks, which a raise's copy carries on.
  type Held = { has: bool, g: int, n: int, kind: str, endAt: int, ver: int }
  /// markcopy.<sid>: key "none" (absent), "live", "tomb" or "pend" (a key that holds only `pending`).
  type Copy = {
    key: str, g: int, n: int, ended: bool, kind: str, endAt: int, ver: int, term: int,
    hasPrior: bool, prior: Prior, pend: Pend, heldEnd: Held, delAt: int, rev: int,
  }
  /// end.<owner>.<sid> and end.<owner>.<sid>.op: `at` when written, `ans` the time of fan-out's answer (-1 none).
  type EndKey = { has: bool, g: int, n: int, at: int, ans: int, kind: str }
  /// envoy_session_marks. `prev` is each record before its last write, which a forced recovery can fall back to.
  /// `fidSeen` is `fanout-identity`, and `fidMid` the identity of `envoy_session_marks` under which partition 0 wrote it
  /// (INFRA-9512's architect, dispatch://INFRA-8633/comment/1d565e7a-688c-48a8-b022-c1942ff69dea, Q2).
  type Marks = { recs: str -> MarkRec, prev: str -> MarkRec, fidSeen: int, fidMid: int, seq: int, id: int }
  /// envoy_fanout: the copies, `marks-identity` (midSeen), `marks-reconciled` (recMid, recFid), the ends identity it
  /// last saw, the partition's owner key (its revision `okRev`, its takeover counter `ctr`) and its checkpoint `cp`.
  type Fan = {
    copies: str -> Copy, prev: str -> Copy, midSeen: int, recMid: int, recFid: int, endsSeen: int,
    seq: int, id: int, okRev: int, ctr: int, cp: int,
  }
  type Ends = { own: str -> EndKey, op: str -> EndKey, id: int }
  /// A mark message on ENVOY_NOTIFICATIONS.
  type Msg = { s: str, g: int, n: int, at: int }
  /// One write sequence of the partition's owner: op "create", "raise", "end", "fence" or "delete"; step "copy",
  /// "rec", "wb" or "answer". `wb` is the copy that a refusal writes back. `msg` says the work answers the message at
  /// the checkpoint; `key` names the end key it answers ("own", "op", "" or "notowner", a mark refused `not_owner`
  /// once the record is ended with case m); `mg` and `mn` the mark it answers then.
  type Work = {
    has: bool, s: str, op: str, step: str, recRev: int, copyRev: int, rec: MarkRec, copy: Copy, wb: Copy,
    msg: bool, key: str, mg: int, mn: int,
  }
  /// A write that an old or deposed process issued and that can still land: a record put ("rec"), or a copy batch
  /// ("copy") with the owner key at the revision that process held.
  type Flight = { kind: str, s: str, rec: MarkRec, copy: Copy, expRev: int, okRev: int }
  /// The partition's owner process. recon: "" (none), "plain" (a start's or takeover's reconcile), "del" and "fwd"
  /// (the two passes of a reconcile under a new identity). pendv: the pending view of each session.
  type FanOut = { up: bool, okRev: int, term: int, work: Work, recon: str, settled: Set[str], listed: bool, pendv: str -> Pend }
  /// The session's owner: its binding, suspend number, phase ("run", "suspending", "suspended"), last intent
  /// ("", "mark", "end"), whether it waits for an answer to it, and whether a restore wake waits for it.
  type Own = { g: int, n: int, phase: str, intent: str, endKind: str, held: bool, wake: bool }
  /// The heads view: a live head names the session's binding.
  type Head = { live: bool, g: int }
  /// An answer on the owner's lane; it echoes the request.
  type Ans = { s: str, what: str, g: int, n: int, res: str, id: int }
  /// The role service's minimal reader (contract v3 row 10): the claims each session holds under its binding, and the
  /// last ended record it read for each session.
  type Claim = { has: bool, g: int, n: int }
  type RS = { claims: str -> Claim, seenEnd: str -> Claim }
  type World = {
    mk: Marks, fn: Fan, en: Ends, fo: FanOut, ow: str -> Own, heads: str -> Head, stream: List[Msg],
    lane: Set[Ans], flights: Set[Flight], rs: RS, ids: int, nextAns: int, mkFull: bool, moved: Set[str],
  }
  type Backup = { has: bool, at: int, mk: Marks, fn: Fan, en: Ends }
  /// The points that lagging replicas of the two buckets hold.
  type QP = { hasMk: bool, hasFn: bool, mk: Marks, fn: Fan }
  type Act = { name: str, why: str, s: str, n: int }
  type Ghost = {
    appliedAfterAbandon: bool, appliedNoHead: bool, endedUntrue: bool, recordBeforeKey: bool, versionLowered: bool,
    deposedCopy: bool, releasedWhileStanding: bool, mEndWithHead: bool, refusedForward: bool,
    refused: Set[(str, int, int)], refusedExempt: Set[(str, int, int)], deleted: str -> Set[(int, int)],
    realEnded: str -> Set[(int, int)], copyLost: Set[str], paths: Set[str], acrossRestore: Set[Flight], priorDropped: bool,
  }

  pure val NOREC: MarkRec = { has: false, g: 0, n: 0, ended: false, kind: "", endAt: 0, ver: 0, term: 0, rev: 0 }
  pure val NOPRIOR: Prior = { tomb: false, g: 0, n: 0, ver: 0, term: 0, delAt: 0 }
  pure val NOPEND: Pend = { has: false, g: 0, n: 0, op: "" }
  pure val NOHELD: Held = { has: false, g: 0, n: 0, kind: "", endAt: 0, ver: 0 }
  pure val NOCOPY: Copy = {
    key: "none", g: 0, n: 0, ended: false, kind: "", endAt: 0, ver: 0, term: 0,
    hasPrior: false, prior: NOPRIOR, pend: NOPEND, heldEnd: NOHELD, delAt: 0, rev: 0,
  }
  pure val NOEND: EndKey = { has: false, g: 0, n: 0, at: 0, ans: -1, kind: "" }
  pure val NOCLAIM: Claim = { has: false, g: 0, n: 0 }
  pure val NOWORK: Work = {
    has: false, s: "", op: "", step: "", recRev: 0, copyRev: 0, rec: NOREC, copy: NOCOPY, wb: NOCOPY,
    msg: false, key: "", mg: 0, mn: 0,
  }

  // ===== State =====
  var w: World
  var bk: Backup
  /// The point that a lagging replica holds: a forced recovery after a lost quorum falls back to it.
  var qp: QP
  var now: int
  var act: Act
  var budget: int
  var gh: Ghost

  pure val W0: World = {
    mk: { recs: SESSIONS.mapBy(s => NOREC), prev: SESSIONS.mapBy(s => NOREC), fidSeen: 1, fidMid: 1, seq: 0, id: 1 },
    fn: { copies: SESSIONS.mapBy(s => NOCOPY), prev: SESSIONS.mapBy(s => NOCOPY), midSeen: 1, recMid: 1, recFid: 1,
          endsSeen: 1, seq: 0, id: 1, okRev: 0, ctr: 0, cp: 0 },
    en: { own: SESSIONS.mapBy(s => NOEND), op: SESSIONS.mapBy(s => NOEND), id: 1 },
    fo: { up: true, okRev: 0, term: 100, work: NOWORK, recon: "", settled: Set(), listed: true,
          pendv: SESSIONS.mapBy(s => NOPEND) },
    ow: SESSIONS.mapBy(s => { g: 1, n: 0, phase: "run", intent: "", endKind: "", held: false, wake: false }),
    heads: SESSIONS.mapBy(s => { live: true, g: 1 }),
    stream: List(), lane: Set(), flights: Set(),
    rs: { claims: SESSIONS.mapBy(s => NOCLAIM), seenEnd: SESSIONS.mapBy(s => NOCLAIM) },
    ids: 1, nextAns: 1, mkFull: false, moved: Set(),
  }
  action init = all {
    w' = W0,
    bk' = { has: false, at: 0, mk: W0.mk, fn: W0.fn, en: W0.en },
    qp' = { hasMk: false, hasFn: false, mk: W0.mk, fn: W0.fn },
    now' = 0,
    act' = { name: "init", why: "", s: "", n: 0 },
    budget' = 0,
    gh' = {
      appliedAfterAbandon: false, appliedNoHead: false, endedUntrue: false, recordBeforeKey: false,
      versionLowered: false, deposedCopy: false, releasedWhileStanding: false, mEndWithHead: false,
      refusedForward: false,
      refused: Set(), refusedExempt: Set(), deleted: SESSIONS.mapBy(s => Set()), realEnded: SESSIONS.mapBy(s => Set()),
      copyLost: Set(), paths: Set(), acrossRestore: Set(), priorDropped: false,
    },
  }

  action emit(a: Act, w2: World, g2: Ghost): bool = all {
    w' = w2, gh' = g2, act' = a, bk' = bk, qp' = qp, now' = now, budget' = budget,
  }
  /// A disruptive environment event, within the trace's budget.
  action emitD(a: Act, w2: World, g2: Ghost): bool = all {
    budget < MAX_DISRUPT,
    w' = w2, gh' = g2, act' = a, bk' = bk, qp' = qp, now' = now, budget' = budget + 1,
  }
  pure def A(name: str, s: str, n: int): Act = { name: name, why: "", s: s, n: n }
  pure def B(name: str, why: str, s: str, n: int): Act = { name: name, why: why, s: s, n: n }
  pure def addPath(g: Ghost, p: str): Ghost = { ...g, paths: g.paths.union(Set(p)) }

  // ===== Reads =====
  def rec(s: str): MarkRec = w.mk.recs.get(s)
  def cpy(s: str): Copy = w.fn.copies.get(s)
  def ownKey(s: str): EndKey = w.en.own.get(s)
  def opKey(s: str): EndKey = w.en.op.get(s)
  def own(s: str): Own = w.ow.get(s)
  /// Section 3: a partition is gated while `marks-reconciled` does not name both current identities.
  pure def gatedIn(x: World): bool = not(x.fn.recMid == x.mk.id and x.fn.recFid == x.fn.id)
  def gated: bool = gatedIn(w)
  /// The store whose identity changed decides (section 2). Where `fanout-identity` was written under the current
  /// identity of `envoy_session_marks`, that store counts as unchanged whatever `marks-identity` says (the Q2 decision).
  def marksChanged: bool = w.fn.midSeen != w.mk.id and w.mk.fidMid != w.mk.id
  def fanoutChanged: bool = w.mk.fidSeen != w.fn.id
  /// The readers' marks are current: the gate is open and no reconcile under a new identity runs.
  pure def currentIn(x: World): bool = not(gatedIn(x)) and x.fo.recon != "del" and x.fo.recon != "fwd"
  def marksCurrent: bool = currentIn(w)
  /// An end of that binding and N stands, by the owner's key or the operator's.
  pure def endStandsIn(x: World, s: str, g: int, n: int): bool =
    (x.en.own.get(s).has and x.en.own.get(s).g == g and x.en.own.get(s).n == n)
    or (x.en.op.get(s).has and x.en.op.get(s).g == g and x.en.op.get(s).n == n)
  def endStands(s: str, g: int, n: int): bool = endStandsIn(w, s, g, n)
  def liveHead(s: str, g: int): bool = w.heads.get(s).live and w.heads.get(s).g == g
  /// At a start or a takeover the reconcile holds the ends and `retire`'s end (m) of every session until its
  /// listing returns, and then of each listed session until it is settled.
  def heldByStart(s: str): bool = w.fo.recon == "plain" and (not(w.fo.listed) or not(w.fo.settled.contains(s)))
  /// The partition may do the gate's acts for this session.
  def canAct(s: str): bool = w.fo.up and not(gated) and w.fo.recon != "del" and w.fo.recon != "fwd" and not(heldByStart(s))
  def free: bool = not(w.fo.work.has)
  def believed(s: str): bool = own(s).phase == "suspended"

  pure def copyOf(r: MarkRec, t: int): Copy =
    { ...NOCOPY, key: "live", g: r.g, n: r.n, ended: r.ended, kind: r.kind, endAt: r.endAt, ver: r.ver, term: t }
  /// The record written from a copy: by the reconcile's forward write or the end's retry. An ended record's clock is
  /// the stored time of the write that ended it, which a forward write moves later (spec v19 line 122).
  pure def recOf(c: Copy, t: int, at: int): MarkRec =
    { has: true, g: c.g, n: c.n, ended: c.ended, kind: c.kind, endAt: if (c.ended) at else c.endAt, ver: c.ver, term: t, rev: 0 }
  pure def tombOf(r: MarkRec, ver: int, t: int, at: int): Copy =
    { ...NOCOPY, key: "tomb", g: r.g, n: r.n, ended: true, kind: r.kind, endAt: r.endAt, ver: ver, term: t, delAt: at }
  /// A create's `prior`: the older tombstone (one that holds `pending` too), or, over a live create copy with no
  /// record, that copy's own `prior`; a key that holds only `pending` counts as no copy (the Q1 decision,
  /// dispatch://INFRA-8633/comment/1d565e7a-688c-48a8-b022-c1942ff69dea).
  pure def priorOf(c: Copy): Prior =
    if (c.key == "tomb") { tomb: true, g: c.g, n: c.n, ver: c.ver, term: c.term, delAt: c.delAt }
    else if (c.key == "live" and c.hasPrior) c.prior
    else NOPRIOR
  /// The copy that a write-back to `prior` leaves; a reconcile's write-back keeps `pending` in it.
  pure def fromPrior(p: Prior, pd: Pend): Copy =
    if (p.tomb) { ...NOCOPY, key: "tomb", g: p.g, n: p.n, ended: true, ver: p.ver, term: p.term, delAt: p.delAt, pend: pd }
    else if (pd.has) { ...NOCOPY, key: "pend", pend: pd }
    else NOCOPY
  /// A refused raise rewrites the copy from the record, but keeps an end that the copy holds and the record lacks,
  /// at its own version, above the record's.
  pure def raiseBack(r: MarkRec, c: Copy, t: int): Copy =
    if (c.heldEnd.has and c.heldEnd.g == r.g and c.heldEnd.n >= r.n and not(r.ended))
      { ...copyOf(r, t), n: c.heldEnd.n, ended: true, kind: c.heldEnd.kind, endAt: c.heldEnd.endAt, ver: c.heldEnd.ver }
    else if (c.key == "live" and c.ended and not(r.ended) and c.g == r.g and c.n >= r.n and c.ver > r.ver)
      { ...c, pend: NOPEND, heldEnd: NOHELD, hasPrior: false }
    else copyOf(r, t)
  /// The end that a raise's copy carries on: the one the copy holds, or holds on.
  pure def heldOf(r: MarkRec, c: Copy): Held =
    if (c.key == "live" and c.ended and not(r.ended) and c.g == r.g and c.n >= r.n and c.ver > r.ver)
      { has: true, g: c.g, n: c.n, kind: c.kind, endAt: c.endAt, ver: c.ver }
    else if (c.heldEnd.has and c.heldEnd.g == r.g and c.heldEnd.n >= r.n and not(r.ended)) c.heldEnd
    else NOHELD
  /// The record and its copy hold the same state, the copy at the record's version or above: where a deposed create
  /// lands before this process's own create of the same mark, this process's record put is refused, fan-out reads
  /// again and answers the mark again, and its copy keeps the higher version (copy rules v7: no rule rewrites a copy
  /// from an older record).
  pure def agree(r: MarkRec, c: Copy): bool =
    if (r.has) c.key == "live" and c.g == r.g and c.n == r.n and c.ended == r.ended and c.kind == r.kind and c.ver >= r.ver
    else c.key != "live"
  /// The copy holds an end that its record lacks, as `fanEnd` applies one: an end of a standing record at its N or
  /// above, an end of a higher N over an ended record, or an end (b) over a recorded end (a) of the same N (B item). The
  /// copy is the later write: a higher version, or the same version of a later term (copy rules v7: the later term wins),
  /// as where a deposed raise lands between an end's copy and its record write, which is then refused and applied again.
  pure def endAhead(r: MarkRec, c: Copy): bool =
    c.key == "live" and c.ended and r.has and c.g == r.g and (c.ver > r.ver or (c.ver == r.ver and c.term > r.term))
      and ((not(r.ended) and c.n >= r.n) or c.n > r.n or (c.n == r.n and c.kind == "b" and r.kind == "a"))

  // ===== Writes =====
  /// The copy, by compare-and-set on the copy's revision, in an atomic batch with the partition's owner key at the
  /// revision that the owner holds; the batch writes the owner key, so the owner then holds the batch's revision.
  pure def copyOk(f: Fan, s: str, expRev: int, okRev: int): bool = f.copies.get(s).rev == expRev and f.okRev == okRev
  pure def putCopy(f: Fan, s: str, c: Copy): Fan =
    { ...f, seq: f.seq + 2, okRev: f.seq + 2, copies: f.copies.set(s, { ...c, rev: f.seq + 1 }), prev: f.prev.set(s, f.copies.get(s)) }
  /// The record, by compare-and-set on the record's revision, with the version only rising.
  pure def recOk(m: Marks, s: str, expRev: int, r: MarkRec): bool =
    m.recs.get(s).rev == expRev and (not(m.recs.get(s).has) or r.ver > m.recs.get(s).ver)
  pure def putRec(m: Marks, s: str, r: MarkRec): Marks =
    { ...m, seq: m.seq + 1, recs: m.recs.set(s, { ...r, rev: m.seq + 1 }), prev: m.prev.set(s, m.recs.get(s)) }
  /// Row 5(v): the record is deleted by sequence.
  pure def delRec(m: Marks, s: str): Marks =
    { ...m, recs: m.recs.set(s, NOREC), prev: m.prev.set(s, m.recs.get(s)) }
  pure def answer(x: World, s: str, what: str, g: int, n: int, res: str): World =
    { ...x, lane: x.lane.union(Set({ s: s, what: what, g: g, n: n, res: res, id: x.nextAns })), nextAns: x.nextAns + 1 }
  /// Fan-out's answer to an end key: the answer time starts the key's keep.
  def answerKey(x: World, s: str, key: str, res: str): World = {
    val k = if (key == "op") x.en.op.get(s) else x.en.own.get(s)
    val x1 = answer(x, s, "end", k.g, k.n, res)
    if (key == "op") { ...x1, en: { ...x1.en, op: x1.en.op.set(s, { ...k, ans: now }) } }
    else { ...x1, en: { ...x1.en, own: x1.en.own.set(s, { ...k, ans: now }) } }
  }
  pure def withWork(x: World, k: Work): World = { ...x, fo: { ...x.fo, work: k } }
  pure def advance(x: World): World = { ...x, fn: { ...x.fn, cp: x.fn.cp + 1 } }
  /// The ghost record of a fan-out answer to a mark.
  def markAnswerGhost(g0: Ghost, s: str, g: int, n: int, res: str): Ghost =
    if (res == "applied")
      { ...g0, appliedAfterAbandon: g0.appliedAfterAbandon or endStands(s, g, n),
        appliedNoHead: g0.appliedNoHead or not(liveHead(s, g)) }
    else if (res == "ended")
      { ...g0, endedUntrue: g0.endedUntrue or not(endStands(s, g, n) or g0.realEnded.get(s).exists(d => d._1 == g and d._2 >= n)
                                                   or (rec(s).has and rec(s).g > g) or (cpy(s).key == "tomb" and cpy(s).g > g)) }
    else if (res == "refused" or res == "not_owner") { ...g0, refused: g0.refused.union(Set((s, g, n))) }
    else g0

  // ===== The owner (rows 1 to 3, the end's answer and the restore wake) =====
  /// Suspend: the mark with the next N of the actor's binding goes on the stream.
  action ownerSuspend(s: str): bool = all {
    own(s).phase == "run", liveHead(s, own(s).g), own(s).n < MAX_N, w.stream.length() < MAX_MSGS,
    val o = { ...own(s), n: own(s).n + 1, phase: "suspending", intent: "mark", held: true }
    emit(A("ownerSuspend", s, o.n), { ...w, ow: w.ow.set(s, o), stream: w.stream.append({ s: s, g: o.g, n: o.n, at: now }) }, gh),
  }
  /// A retry within the suspend republishes the same mark.
  action ownerRetry(s: str): bool = all {
    own(s).phase == "suspending", own(s).intent == "mark", w.stream.length() < MAX_MSGS,
    emit(A("ownerRetry", s, own(s).n), { ...w, stream: w.stream.append({ s: s, g: own(s).g, n: own(s).n, at: now }) }, gh),
  }
  pure def putOwnEnd(x: World, s: str, g: int, n: int, t: int, kind: str): World =
    { ...x, en: { ...x.en, own: x.en.own.set(s, { has: true, g: g, n: n, at: t, ans: -1, kind: kind }) } }
  /// Abandon at the suspend bound, or resume: end (a) for that N.
  action ownerEnd(s: str): bool = all {
    own(s).phase == "suspending" or own(s).phase == "suspended",
    val o = { ...own(s), phase: "run", intent: "end", endKind: "a", held: true }
    emit(A(if (own(s).phase == "suspended") "ownerResume" else "ownerAbandon", s, o.n),
      putOwnEnd({ ...w, ow: w.ow.set(s, o) }, s, o.g, o.n, now, "a"), gh),
  }
  /// The owner deletes the actor: end (b) for its last N, and the session's heads go.
  action ownerDeletes(s: str): bool = all {
    w.heads.get(s).live, own(s).n > 0,
    val o = { ...own(s), phase: "run", intent: "end", endKind: "b", held: true }
    emit(A("ownerDeletes", s, o.n),
      putOwnEnd({ ...w, ow: w.ow.set(s, o), heads: w.heads.set(s, { ...w.heads.get(s), live: false }) }, s, o.g, o.n, now, "b"), gh),
  }
  /// The owner clears its held intent on an answer whose echo matches it.
  action ownerHears(a: Ans): bool = {
    val o = own(a.s)
    val same = a.g == o.g and a.n == o.n
    val o2 =
      if (a.what == "mark" and same and o.intent == "mark" and a.res == "applied") { ...o, phase: "suspended", held: false }
      else if (a.what == "mark" and same and o.intent == "mark" and (a.res == "refused" or a.res == "not_owner"))
        { ...o, phase: "run", intent: "end", endKind: "a", held: true }
      else if (a.what == "mark" and same and o.intent == "mark") { ...o, phase: "run", held: false }
      else if (a.what == "end" and same and o.intent == "end") { ...o, held: false }
      else o
    val x = { ...w, lane: w.lane.exclude(Set(a)), ow: w.ow.set(a.s, o2) }
    emit(B("ownerHears", a.res, a.s, a.n),
      if (a.what == "mark" and same and o.intent == "mark" and (a.res == "refused" or a.res == "not_owner"))
        putOwnEnd(x, a.s, o.g, o.n, now, "a") else x, gh)
  }
  /// The restore wake, or the owner's own restart: it republishes the last intent for each actor with its N (row 3's
  /// restart rule).
  action ownerRepublish(s: str, wake: bool): bool = all {
    if (wake) own(s).wake else own(s).intent != "", w.stream.length() < MAX_MSGS,
    val o = own(s)
    val x0 = { ...w, ow: w.ow.set(s, { ...o, wake: false, held: o.intent != "",
                                       phase: if (o.intent == "mark") "suspending" else o.phase }) }
    val x =
      if (o.intent == "mark") { ...x0, stream: x0.stream.append({ s: s, g: o.g, n: o.n, at: now }) }
      else if (o.intent == "end") putOwnEnd(x0, s, o.g, o.n, now, o.endKind)
      else x0
    emit(A("ownerRepublish", s, o.n), x, addPath(gh, "restoreWakeRepublished")),
  }
  /// The released-phase operator reads `mark.<sid>` and puts (b) of its N under the `.op` key.
  action operatorEnd(s: str): bool = all {
    rec(s).has, not(rec(s).ended), not(opKey(s).has),
    emit(A("operatorEnd", s, rec(s).n),
      { ...w, en: { ...w.en, op: w.en.op.set(s, { has: true, g: rec(s).g, n: rec(s).n, at: now, ans: -1, kind: "b" }) } }, gh),
  }
  /// The session ends by its own stored retirement of its contexts (end (c), spec v19 line 131), or comes back under a
  /// new binding once its owner holds no intent of the old one.
  action headRetires(s: str): bool = all {
    w.heads.get(s).live,
    emit(A("headRetires", s, 0), { ...w, heads: w.heads.set(s, { ...w.heads.get(s), live: false }) }, gh),
  }
  /// A move back of the session to the listener (row 14): `retire` retires its contexts, so it is never marked again,
  /// and its mark ends with case m (spec v19 line 137).
  action moveBack(s: str): bool = all {
    w.heads.get(s).live,
    emit(A("moveBack", s, 0), { ...w, heads: w.heads.set(s, { ...w.heads.get(s), live: false }), moved: w.moved.union(Set(s)) }, gh),
  }
  action sessionReturns(s: str): bool = all {
    not(w.heads.get(s).live), w.heads.get(s).g < MAX_G, not(own(s).held),
    val g = w.heads.get(s).g + 1
    emit(A("sessionReturns", s, g),
      { ...w, heads: w.heads.set(s, { live: true, g: g }),
              ow: w.ow.set(s, { ...own(s), g: g, n: 0, phase: "run", intent: "", endKind: "", held: false }) }, gh),
  }

  // ===== Fan-out: the apply step (rows 2 and 3, section 1) =====
  /// The decision for a mark that meets no pending view. A mark at or below the N of its owner's ended record does not
  /// take that record again and is answered ended (contract v3, row 3); a mark of an older binding than the record's
  /// or a kept tombstone's takes nothing and is answered ended (spec v19 component 5, line 139).
  pure def markDecision(r: MarkRec, c: Copy, m: Msg, endN: bool): str =
    if (r.has and r.g == m.g)
      if (r.ended and m.n <= r.n) "ended"
      else if (m.n < r.n) "stale"
      else if (m.n == r.n) (if (endN) "wait" else "again")
      else if (endN) "ended" else "raise"
    else if (r.has) (if (m.g < r.g) "ended" else if (endN) "ended" else "raise")
    else if (c.key == "tomb" and c.g == m.g and m.n <= c.n) "ended"
    else if (c.key == "tomb" and c.g > m.g) "ended"
    else if (endN) "ended"
    else "create"
  /// A record newer than its copy, or with no copy key: fan-out writes the copy wherever it reads such a record.
  def recordNewer(s: str): bool =
    rec(s).has and (cpy(s).key == "none" or cpy(s).key == "pend" or (cpy(s).key == "live" and cpy(s).ver < rec(s).ver))
  /// The replay at P (and every mark after it): the partition takes the mark at its checkpoint. At a plain start or
  /// takeover only the ends and `retire`'s end wait for the reconcile, not marks (spec v19 line 135). A mark that would
  /// take the record, the record's own N and a raise included, meets a leader listing of the session's heads first;
  /// where it finds no live head, a standing record is first written ended with case m, and the mark is answered
  /// `not_owner` (spec v19 line 139).
  action fanMark: bool = all {
    free, w.fn.cp < w.stream.length(),
    val m = w.stream[w.fn.cp]
    val s = m.s
    all {
      w.fo.up, not(gated), w.fo.recon != "del", w.fo.recon != "fwd", not(w.fo.pendv.get(s).has),
      if (now >= m.at + AGE)
        emit(A("fanSkipsGoneMark", s, m.n), advance(w), gh)
      else all {
        not(recordNewer(s)),
        val r = rec(s)
        val c = cpy(s)
        val d = markDecision(r, c, m, endStands(s, m.g, m.n))
        val ver = imax(r.ver, c.ver) + 1
        val nr = { has: true, g: m.g, n: m.n, ended: false, kind: "", endAt: 0, ver: ver, term: w.fo.term, rev: 0 }
        val noHead = not(w.heads.get(s).live) and (d == "create" or d == "raise" or d == "again" or d == "wait")
        if (noHead and r.has and not(r.ended)) {
          val er = { ...r, ended: true, kind: "m", endAt: now, ver: ver, term: w.fo.term }
          emit(A("fanEndsMNoHead", s, m.n), withWork(w, { ...NOWORK, has: true, s: s, op: "end", step: "copy",
            recRev: r.rev, copyRev: c.rev, rec: er, copy: copyOf(er, w.fo.term), wb: NOCOPY, msg: true, key: "notowner",
            mg: m.g, mn: m.n }), addPath(gh, "mEndNoHead"))
        } else if (noHead)
          emit(A("fanRefusesNotOwner", s, m.n), advance(answer(w, s, "mark", m.g, m.n, "not_owner")),
            addPath(markAnswerGhost(gh, s, m.g, m.n, "not_owner"), "notOwner"))
        else if (d == "stale" or d == "ended")
          emit(B("fanAnswersMark", d, s, m.n), advance(answer(w, s, "mark", m.g, m.n, d)), markAnswerGhost(gh, s, m.g, m.n, d))
        else if (d == "again")
          if (liveHead(s, m.g))
            emit(A("fanAnswersAgain", s, m.n), advance(answer(w, s, "mark", m.g, m.n, "applied")),
              markAnswerGhost(gh, s, m.g, m.n, "applied"))
          else emit(A("fanAnswersNothing", s, m.n), advance(w), gh)
        else if (d == "wait") all { false, emit(A("wait", s, 0), w, gh) }
        else if (d == "create")
          emit(A("fanCreates", s, m.n), withWork(w, { ...NOWORK, has: true, s: s, op: "create", step: "copy",
            recRev: 0, copyRev: c.rev, rec: nr, copy: { ...copyOf(nr, w.fo.term), hasPrior: true, prior: priorOf(c) },
            wb: fromPrior(priorOf(c), NOPEND), msg: true }), gh)
        else
          emit(A("fanRaises", s, m.n), withWork(w, { ...NOWORK, has: true, s: s, op: "raise", step: "copy",
            recRev: r.rev, copyRev: c.rev, rec: nr, copy: { ...copyOf(nr, w.fo.term), heldEnd: heldOf(r, c) },
            wb: raiseBack(r, c, w.fo.term), msg: true }), gh)
      },
    },
  }
  /// Under the gate a mark is answered `refused: full` where the bucket is full, and otherwise settled with no answer;
  /// the owner's retry of that N is decided once the gate opens (spec v19 line 135).
  action fanMarkGated: bool = all {
    free, w.fn.cp < w.stream.length(), w.fo.up, gated or w.fo.recon == "del" or w.fo.recon == "fwd",
    val m = w.stream[w.fn.cp]
    if (w.mkFull and now < m.at + AGE)
      emit(A("fanRefusesFullUnderGate", m.s, m.n), advance(answer(w, m.s, "mark", m.g, m.n, "refused")),
        addPath(markAnswerGhost(gh, m.s, m.g, m.n, "refused"), "refusedFullUnderGate"))
    else emit(A("fanSettlesMarkUnderGate", m.s, m.n), advance(w), gh),
  }
  /// Step 1: the copy batch. A refused batch drops the work, and fan-out reads again.
  action fanCopy: bool = {
    val k = w.fo.work
    all {
      w.fo.up, k.has, k.step == "copy",
      if (copyOk(w.fn, k.s, k.copyRev, w.fo.okRev)) {
        val f = putCopy(w.fn, k.s, k.copy)
        val old = cpy(k.s)
        emit(B("fanCopies", k.op, k.s, k.copy.n),
          { ...w, fn: f, fo: { ...w.fo, okRev: f.okRev, work: { ...k, step: "rec", copyRev: f.copies.get(k.s).rev } } },
          { ...gh, priorDropped: gh.priorDropped or (k.copy.hasPrior and old.key == "live" and old.hasPrior and old.prior.tomb
                                                     and k.copy.prior != old.prior) })
      } else emit(B("fanCopyRefused", k.op, k.s, k.copy.n), withWork(w, NOWORK), gh)
    }
  }
  pure def isEndOp(k: Work): bool = k.op == "end" or (k.op == "fence" and k.rec.ended)
  /// Step 2: the record, or its delete by sequence. Wherever the store refuses a create's or a raise's write, by a full
  /// bucket or by its compare-and-set (as where a deposed record landed first), fan-out first writes back its copy
  /// (spec v19 line 125) and then answers the mark refused with its reason (contract v3 rows 2 and 3, lines 16-17; the
  /// model's answer carries no reason). An end's write is retried in the background from its copy.
  action fanRecord: bool = {
    val k = w.fo.work
    val s = k.s
    all {
      w.fo.up, k.has, k.step == "rec",
      if (k.op == "delete")
        if (rec(s).rev == k.recRev and rec(s).has)
          emit(A("fanDeletesRecord", s, rec(s).n), withWork({ ...w, mk: delRec(w.mk, s) }, NOWORK),
            { ...addPath(gh, "recordDeleted"), deleted: gh.deleted.set(s, gh.deleted.get(s).union(Set((rec(s).g, rec(s).n)))),
              recordBeforeKey: gh.recordBeforeKey or
                (rec(s).kind == "a" and ownKey(s).has and ownKey(s).g == rec(s).g and ownKey(s).n == rec(s).n and (ownKey(s).ans < 0 or now < ownKey(s).ans + KEEP))
                or (rec(s).kind == "b" and opKey(s).has and opKey(s).g == rec(s).g and opKey(s).n == rec(s).n and (opKey(s).ans < 0 or now < opKey(s).ans + KEEP)) })
        else emit(A("fanDeleteRefused", s, rec(s).n), withWork(w, NOWORK), gh)
      else if (not(recOk(w.mk, s, k.recRev, k.rec)))
        if (k.op == "create" or k.op == "raise")
          emit(B("fanRecordRefused", k.op, s, k.rec.n), withWork(w, { ...k, step: "wb" }), gh)
        else emit(B("fanRecordRefused", k.op, s, k.rec.n), withWork(w, NOWORK), gh)
      else if (w.mk.recs.get(s).rev == k.recRev and w.mkFull)
        if (isEndOp(k)) emit(A("fanEndRefusedFull", s, k.rec.n), withWork(w, NOWORK), addPath(gh, "endRefusedFull"))
        else emit(B("fanRefusedFull", k.op, s, k.rec.n), withWork(w, { ...k, step: "wb" }), gh)
      else
        emit(B("fanWritesRecord", k.op, s, k.rec.n), withWork({ ...w, mk: putRec(w.mk, s, k.rec) }, { ...k, step: "answer" }),
          { ...gh, versionLowered: gh.versionLowered or (rec(s).has and k.rec.ver <= rec(s).ver),
            realEnded: if (k.rec.ended) gh.realEnded.set(s, gh.realEnded.get(s).union(Set((k.rec.g, k.rec.n)))) else gh.realEnded })
    }
  }
  /// A refused create or raise writes its copy back, in a batch with the owner key, and only then answers refused. A
  /// raise rewrites the copy "from the record as it stands" (spec v19 line 125): where a deposed write changed the
  /// record since this raise read it, from that record, keeping the end the raise's copy holds.
  action fanWriteBack: bool = {
    val k = w.fo.work
    val s = k.s
    all {
      w.fo.up, k.has, k.step == "wb",
      if (copyOk(w.fn, s, k.copyRev, w.fo.okRev)) {
        val wb = if (k.op == "raise" and rec(s).rev != k.recRev) raiseBack(rec(s), { ...NOCOPY, heldEnd: k.copy.heldEnd }, w.fo.term)
                 else k.wb
        val f = putCopy(w.fn, s, wb)
        val x = { ...w, fn: f, fo: { ...w.fo, okRev: f.okRev, work: NOWORK,
                                     pendv: if (k.op == "fence") w.fo.pendv.set(s, NOPEND) else w.fo.pendv } }
        emit(B("fanWritesBack", k.op, s, k.rec.n), if (k.msg) advance(answer(x, s, "mark", k.rec.g, k.rec.n, "refused")) else x,
          addPath(markAnswerGhost(gh, s, k.rec.g, k.rec.n, if (k.msg) "refused" else ""), "refusedWriteBack"))
      } else emit(A("fanWriteBackRefused", s, k.rec.n), withWork(w, NOWORK), gh)
    }
  }
  /// Step 3: only then does fan-out answer. A mark is answered applied only where a live head names its owner and
  /// binding and no end of that N stands.
  action fanAnswer: bool = {
    val k = w.fo.work
    val s = k.s
    all {
      w.fo.up, k.has, k.step == "answer",
      val x0 = { ...w, fo: { ...w.fo, work: NOWORK, pendv: if (k.op == "fence") w.fo.pendv.set(s, NOPEND) else w.fo.pendv } }
      if (k.op == "end" and k.key == "notowner") {
        emit(A("fanRefusesNotOwner", s, k.mn), advance(answer(x0, s, "mark", k.mg, k.mn, "not_owner")),
          addPath(markAnswerGhost(gh, s, k.mg, k.mn, "not_owner"), "notOwner"))
      } else if (k.op == "end") {
        emit(A("fanAnswersEnd", s, k.rec.n), if (k.key == "") x0 else answerKey(x0, s, k.key, "ended"), addPath(gh, "endApplied"))
      } else if (k.op == "fence")
        emit(A("fanFenceLands", s, k.rec.n), x0,
          addPath(gh, if (k.rec.ended) "fencedEndLanded" else "fencedApplyLanded"))
      else {
        val ok = liveHead(s, k.rec.g) and not(endStands(s, k.rec.g, k.rec.n))
        val x1 = if (ok) answer(x0, s, "mark", k.rec.g, k.rec.n, "applied") else x0
        emit(A(if (ok) "fanAnswersApplied" else "fanAnswersNothing", s, k.rec.n), if (k.msg) advance(x1) else x1,
          if (ok) markAnswerGhost(gh, s, k.rec.g, k.rec.n, "applied") else gh)
      }
    }
  }
  /// A record newer than its copy, or with no copy key: fan-out writes the copy from it, which removes `pending`.
  action fanCopyFromRecord(s: str): bool = all {
    free, canAct(s), recordNewer(s), not(w.fo.pendv.get(s).has),
    copyOk(w.fn, s, cpy(s).rev, w.fo.okRev),
    val f = putCopy(w.fn, s, copyOf(rec(s), w.fo.term))
    emit(A("fanCopiesFromRecord", s, rec(s).n), { ...w, fn: f, fo: { ...w.fo, okRev: f.okRev } }, addPath(gh, "copyFromRecord")),
  }

  // ===== Fan-out: the pending view and its fenced decision (sections 2 and 3) =====
  /// The leader re-read of a pending session. Where the record holds the pending N, or a later N of that owner, the
  /// deposed write landed: fan-out writes the copy from it and ends the pending view, and the replay decides the mark
  /// from the record. Otherwise it writes the decided state, copy first, by compare-and-set at the revision it read
  /// (0 where the record is absent): the owner's stored end of that N, else applied where a live head names the owner
  /// and binding, else case m, the third source of m: where the record does not stand and the view is pending for a
  /// create or raise that a start's or takeover's reconcile wrote back (spec v19 line 139).
  action fanDecide(s: str): bool = {
    val pv = w.fo.pendv.get(s)
    val r = rec(s)
    val c = cpy(s)
    all {
      free, pv.has, w.fo.up, not(gated), w.fo.recon != "del", w.fo.recon != "fwd", w.fo.settled.contains(s) or w.fo.recon == "",
      if (r.has and r.g == pv.g and r.n >= pv.n) all {
        copyOk(w.fn, s, c.rev, w.fo.okRev),
        val f = putCopy(w.fn, s, copyOf(r, w.fo.term))
        emit(A("fanDecideCopiesRecord", s, r.n), { ...w, fn: f, fo: { ...w.fo, okRev: f.okRev, pendv: w.fo.pendv.set(s, NOPEND) } },
          addPath(gh, if (r.n == pv.n) "deposedWriteCopied" else "laterNCopied"))
      } else {
        val kind = if (ownKey(s).has and ownKey(s).g == pv.g and ownKey(s).n == pv.n) "a" else if (liveHead(s, pv.g)) "" else "m"
        val nr = { has: true, g: pv.g, n: pv.n, ended: kind != "", kind: kind, endAt: if (kind != "") now else 0,
                   ver: imax(r.ver, c.ver) + 1, term: w.fo.term, rev: 0 }
        emit(B("fanDecidesFenced", kind, s, pv.n), withWork(w, { ...NOWORK, has: true, s: s, op: "fence", step: "copy",
          recRev: r.rev, copyRev: c.rev, rec: nr,
          copy: if (r.has) { ...copyOf(nr, w.fo.term), heldEnd: heldOf(r, c) } else { ...copyOf(nr, w.fo.term), hasPrior: true, prior: priorOf(c) },
          wb: if (r.has) raiseBack(r, c, w.fo.term) else fromPrior(priorOf(c), NOPEND),
          key: if (kind == "a") "own" else "" }),
          { ...gh, mEndWithHead: gh.mEndWithHead or (kind == "m" and liveHead(s, pv.g)),
            appliedNoHead: gh.appliedNoHead or (kind == "" and not(liveHead(s, pv.g))) })
      }
    }
  }

  // ===== Fan-out: ends, retirement, removal (rows 3, 6, 13; section 1) =====
  /// The end reader takes an end key. An end of N ends a record of its binding whose N is at or below N, and sets
  /// the record's N to N (contract v88, row 3); an older one is answered stale; with no record of its binding it waits
  /// for its mark until the stream's age has passed, and is then answered absent.
  action fanEnd(s: str, key: str): bool = {
    val k = if (key == "op") opKey(s) else ownKey(s)
    val r = rec(s)
    val c = cpy(s)
    all {
      free, canAct(s), k.has, k.ans < 0, not(w.fo.pendv.get(s).has), not(recordNewer(s)), heldOf(rec(s), cpy(s)) == NOHELD,
      val kind = if (key == "op") "b" else k.kind
      val res =
        if (r.has and r.g == k.g)
          if (k.n < r.n) "stale"
          else if (k.n == r.n and r.ended) (if (kind == "b" and r.kind == "a") "apply" else "ended")
          else "apply"
        else if (r.has and k.g < r.g) "stale"
        else if (r.has) (if (now >= k.at + AGE) "absent" else "wait")
        else if (c.key == "tomb" and c.g == k.g and k.n <= c.n) "removed"
        else if (now >= k.at + AGE) "absent"
        else "wait"
      all {
        res != "wait",
        if (res == "apply") {
          val nr = { ...r, n: k.n, ended: true, kind: kind, endAt: now, ver: imax(r.ver, c.ver) + 1, term: w.fo.term }
          emit(B("fanAppliesEnd", kind, s, k.n), withWork(w, { ...NOWORK, has: true, s: s, op: "end", step: "copy",
            recRev: r.rev, copyRev: c.rev, rec: nr, copy: copyOf(nr, w.fo.term), wb: NOCOPY, key: key }), gh)
        } else emit(B("fanAnswersEnd", res, s, k.n), answerKey(w, s, key, res), gh)
      },
    }
  }
  /// An end that the full bucket refused, and the reconcile's forward write of an ended copy, are retried until they
  /// land; the end key is then answered. A fenced ended write where the record is absent is retried the same way.
  action fanEndRetry(s: str): bool = {
    val r = rec(s)
    val c = cpy(s)
    all {
      free, canAct(s), not(w.mkFull), c.key == "live", c.ended, not(c.pend.has), endAhead(r, c) or not(r.has),
      recOk(w.mk, s, r.rev, recOf(c, w.fo.term, now)),
      val x = { ...w, mk: putRec(w.mk, s, recOf(c, w.fo.term, now)) }
      val key = if (ownKey(s).has and ownKey(s).g == c.g and ownKey(s).n == c.n and ownKey(s).ans < 0) "own" else "op"
      val k = if (key == "op") opKey(s) else ownKey(s)
      emit(A("fanEndRetryLands", s, c.n),
        if (k.has and k.g == c.g and k.n == c.n and k.ans < 0) answerKey(x, s, key, "ended") else x,
        { ...addPath(gh, "endRetryLanded"), realEnded: gh.realEnded.set(s, gh.realEnded.get(s).union(Set((c.g, c.n)))) }),
    }
  }
  /// The session's own stored retirement of its contexts ends its standing mark with (c) (spec v19 line 131); a move
  /// back's `retire` ends it with case m (spec v19 line 137).
  action fanRetire(s: str): bool = {
    val r = rec(s)
    val c = cpy(s)
    all {
      free, canAct(s), not(w.heads.get(s).live), r.has, not(r.ended), not(w.fo.pendv.get(s).has), not(recordNewer(s)),
      val nr = { ...r, ended: true, kind: if (w.moved.contains(s)) "m" else "c", endAt: now, ver: imax(r.ver, c.ver) + 1, term: w.fo.term }
      emit(B("fanRetires", nr.kind, s, r.n), withWork(w, { ...NOWORK, has: true, s: s, op: "end", step: "copy",
        recRev: r.rev, copyRev: c.rev, rec: nr, copy: copyOf(nr, w.fo.term), wb: NOCOPY, key: "" }), gh),
    }
  }
  /// An answered end key goes `EndKeyKeep` after fan-out's answer.
  action fanEndKeyGoes(s: str, key: str): bool = {
    val k = if (key == "op") opKey(s) else ownKey(s)
    all {
      canAct(s), k.has, k.ans >= 0, now >= k.ans + KEEP,
      emit(B("fanDeletesEndKey", key, s, k.n),
        if (key == "op") { ...w, en: { ...w.en, op: w.en.op.set(s, NOEND) } } else { ...w, en: { ...w.en, own: w.en.own.set(s, NOEND) } }, gh),
    }
  }
  /// The record goes when its time has passed (contract v3 row 3): for (a) and (b) the later of `EndKeyKeep` after the
  /// write that ended it and fan-out's delete of the end's key; for (c) and (m) the stream's age. The copy becomes a
  /// tombstone first, then the record is deleted.
  def keyGone(s: str, g: int, n: int): bool =
    not(ownKey(s).has and ownKey(s).g == g and ownKey(s).n == n) and not(opKey(s).has and opKey(s).g == g and opKey(s).n == n)
  action fanDelete(s: str): bool = {
    val r = rec(s)
    val c = cpy(s)
    all {
      free, canAct(s), r.has, r.ended, not(w.fo.pendv.get(s).has), not(recordNewer(s)),
      if (r.kind == "a" or r.kind == "b") now >= r.endAt + KEEP and keyGone(s, r.g, r.n) else now >= r.endAt + AGE,
      emit(A("fanRemoves", s, r.n), withWork(w, { ...NOWORK, has: true, s: s, op: "delete", step: "copy",
        recRev: r.rev, copyRev: c.rev, rec: r, copy: tombOf(r, imax(r.ver, c.ver) + 1, w.fo.term, now), wb: NOCOPY }), gh),
    }
  }
  /// A tombstone goes 96 hours after the record's delete, by a purge; one that still holds `pending` is replaced by a
  /// key that holds only `pending`.
  action fanTombGoes(s: str): bool = {
    val c = cpy(s)
    all {
      free, canAct(s), c.key == "tomb", now >= c.delAt + KEEP, copyOk(w.fn, s, c.rev, w.fo.okRev),
      val f = putCopy(w.fn, s, if (c.pend.has) { ...NOCOPY, key: "pend", pend: c.pend } else NOCOPY)
      emit(A("fanPurgesTombstone", s, c.n), { ...w, fn: { ...f, copies: if (c.pend.has) f.copies else f.copies.set(s, NOCOPY) },
        fo: { ...w.fo, okRev: f.okRev } }, addPath(gh, "tombstoneGone")),
    }
  }

  // ===== Fan-out: restarts, takeovers and the deposed owner (R5; section 1) =====
  /// A record put that the old process issued before it stopped, or that the deposed owner issued before the
  /// takeover, stays in flight; so does a copy batch it had decided.
  pure def inFlight(x: World): Set[Flight] = {
    val k = x.fo.work
    if (k.has and k.step == "rec" and k.op != "delete")
      x.flights.union(Set({ kind: "rec", s: k.s, rec: k.rec, copy: NOCOPY, expRev: k.recRev, okRev: 0 }))
    else if (k.has and k.step == "copy")
      x.flights.union(Set({ kind: "copy", s: k.s, rec: k.rec, copy: k.copy, expRev: k.copyRev, okRev: x.fo.okRev }))
    else x.flights
  }
  /// A start's or takeover's reconcile: under a new identity the gated passes, otherwise the plain one.
  pure def started(x: World, okRev: int, term: int): FanOut =
    { up: true, okRev: okRev, term: term, work: NOWORK, recon: if (gatedIn(x)) "del" else "plain", settled: Set(),
      listed: gatedIn(x), pendv: SESSIONS.mapBy(s => NOPEND) }
  action fanStops: bool = all {
    w.fo.up,
    emitD(A("fanoutStops", "", 0), { ...w, flights: inFlight(w), fo: { ...w.fo, up: false, work: NOWORK, pendv: SESSIONS.mapBy(s => NOPEND) } }, gh),
  }
  /// A plain start: the new process's activation writes the owner key at one above the highest term it reads
  /// (copy rules v7, lines 7 and 77), so a batch of the old one is refused and no earlier copy carries its term.
  action fanStarts: bool = all {
    not(w.fo.up),
    val f = { ...w.fn, seq: w.fn.seq + 1, okRev: w.fn.seq + 1, ctr: w.fn.ctr + 1 }
    emit(A("fanoutStarts", "", 0), { ...w, fn: f, fo: started({ ...w, fn: f }, f.okRev, f.id * 100 + f.ctr) }, gh),
  }
  /// A takeover raises the owner term; the deposed owner's record put can still land.
  action takeover: bool = all {
    val f = { ...w.fn, seq: w.fn.seq + 1, okRev: w.fn.seq + 1, ctr: w.fn.ctr + 1 }
    emitD(A("takeover", "", f.ctr), { ...w, fn: f, flights: inFlight(w), fo: started({ ...w, fn: f }, f.okRev, f.id * 100 + f.ctr) }, gh),
  }
  /// A late record put lands only by its compare-and-set on the revision it read, with the version only rising; a
  /// late copy batch only where the owner key is still at the revision that its process held.
  def flightOk(fl: Flight): bool =
    if (fl.kind == "rec") recOk(w.mk, fl.s, fl.expRev, fl.rec) and not(w.mkFull) else copyOk(w.fn, fl.s, fl.expRev, fl.okRev)
  action flightLands(fl: Flight): bool = all {
    flightOk(fl),
    if (fl.kind == "rec")
      emit(A("deposedRecordLands", fl.s, fl.rec.n), { ...w, mk: putRec(w.mk, fl.s, fl.rec), flights: w.flights.exclude(Set(fl)) },
        { ...addPath(gh, "deposedLanded"), versionLowered: gh.versionLowered or (rec(fl.s).has and fl.rec.ver <= rec(fl.s).ver),
          realEnded: if (fl.rec.ended) gh.realEnded.set(fl.s, gh.realEnded.get(fl.s).union(Set((fl.rec.g, fl.rec.n)))) else gh.realEnded })
    else
      emit(A("deposedCopyLands", fl.s, fl.copy.n), { ...w, fn: putCopy(w.fn, fl.s, fl.copy), flights: w.flights.exclude(Set(fl)) },
        { ...addPath(gh, "deposedCopyLanded"), deposedCopy: gh.deposedCopy or (w.fo.up and not(gh.acrossRestore.contains(fl))),
          acrossRestore: gh.acrossRestore.exclude(Set(fl)) }),
  }
  action flightRefused(fl: Flight): bool = all {
    not(flightOk(fl)),
    emit(A("deposedWriteRefused", fl.s, fl.rec.n), { ...w, flights: w.flights.exclude(Set(fl)) },
      { ...addPath(gh, "deposedRefused"), acrossRestore: gh.acrossRestore.exclude(Set(fl)) }),
  }
  /// The old process's write never reaches the server.
  action flightLost(fl: Flight): bool = all {
    emit(A("deposedWriteLost", fl.s, fl.rec.n), { ...w, flights: w.flights.exclude(Set(fl)) },
      { ...gh, acrossRestore: gh.acrossRestore.exclude(Set(fl)) }),
  }

  // ===== Fan-out: the reconcile (section 2) =====
  /// The reconcile under a new identity starts when a running owner sees it.
  action fanSeesNewIdentity: bool = all {
    w.fo.up, free, gated, w.fo.recon != "del", w.fo.recon != "fwd",
    emit(A("fanSeesNewIdentity", "", 0), { ...w, fo: { ...w.fo, recon: "del", settled: Set(), listed: true } }, gh),
  }
  /// The start's listing of `markcopy.*` returns.
  action reconLists: bool = all {
    w.fo.up, w.fo.recon == "plain", not(w.fo.listed),
    emit(A("reconListsCopies", "", 0), { ...w, fo: { ...w.fo, listed: true } }, gh),
  }
  /// The branch of section 2's table for one session: "" (nothing), "delete", "forward", "copy" (from the record),
  /// "back" (a write-back to `prior` or from the record), "tomb" (a tombstone over the copy), "again" (the pending
  /// view set again from `pending`), "pendcopy" (a record of the pending N or later: copy from it). `t` is this
  /// activation's term: at a plain start or takeover a copy of that term, a create or raise this process wrote after
  /// its activation, stays as written; whatever its term, a copy holding an end the record lacks is written forward
  /// and a tombstone deletes its record (copy rules v7, lines 75-80).
  pure def branch(r: MarkRec, c: Copy, mc: bool, fc: bool, plain: bool, t: int): str =
    if (c.pend.has)
      if (r.has and r.g == c.pend.g and r.n >= c.pend.n) "pendcopy" else "again"
    else if (r.has and (c.key == "live" or c.key == "tomb"))
      if (c.ver > r.ver)
        // After a new identity of envoy_fanout alone the records are current: the copy is rewritten from the record,
        // a restored tombstone among them, and no record is deleted (copy rules v7, line 55).
        if (c.key == "tomb") (if (fc and not(mc) and not(plain)) "copy" else "delete")
        else if ((c.ended and not(r.ended)) or endAhead(r, c)) "forward"
        else if (mc and not(plain)) "forward"
        else if (plain and c.term == t) ""
        else "back"
      else if (r.ver > c.ver) "copy"
      else if (agree(r, c)) ""
      else if (c.term > r.term) (if (c.key == "tomb") (if (fc and not(mc) and not(plain)) "copy" else "delete") else "forward")
      else "copy"
    else if (c.key == "live")
      if (plain and c.term == t and not(c.ended)) ""
      else if (plain or (fc and not(mc))) (if (c.hasPrior) "back" else "tomb")
      else "forward"
    else if (r.has)
      if (mc and not(fc) and not(plain)) "delete" else "copy"
    else ""
  action reconSettle(s: str): bool = {
    val r = rec(s)
    val c = cpy(s)
    val plain = w.fo.recon == "plain"
    val b = branch(r, c, marksChanged, fanoutChanged, plain, w.fo.term)
    val pass = if (b == "delete") "del" else "fwd"
    all {
      // The reconcile runs beside the core: a write in progress, its copy already written, is met as a copy of this
      // activation's term (copy rules v7, lines 75-80).
      w.fo.up, w.fo.recon != "", w.fo.listed, not(w.fo.settled.contains(s)),
      val done = { ...w.fo, settled: w.fo.settled.union(Set(s)) }
      if (not(plain) and w.fo.recon != pass and b != "")
        emit(B("reconDefers", b, s, 0), { ...w, fo: done }, gh)
      else if (b == "")
        emit(A("reconFindsSettled", s, 0), { ...w, fo: done }, gh)
      else if (b == "delete")
        emit(A("reconDeletesRecord", s, r.n), { ...w, mk: delRec(w.mk, s), fo: done },
          { ...addPath(gh, "reconDeletedRecord"),
            deleted: gh.deleted.set(s, gh.deleted.get(s).union(Set((r.g, r.n)))) })
      else if (b == "forward")
        if (w.mkFull) emit(A("reconForwardRefusedFull", s, c.n), w, addPath(gh, "forwardWaitsFull"))
        else all {
          recOk(w.mk, s, r.rev, recOf(c, w.fo.term, now)),
          emit(A("reconWritesForward", s, c.n), { ...w, mk: putRec(w.mk, s, recOf(c, w.fo.term, now)), fo: done },
            { ...addPath(gh, if (plain) "plainForwardEnd" else "forwardUnderGate"),
              refusedExempt: if (marksChanged) gh.refusedExempt.union(Set((s, c.g, c.n))) else gh.refusedExempt,
              refusedForward: gh.refusedForward or (not(marksChanged) and not(c.ended) and gh.refused.contains((s, c.g, c.n))),
              realEnded: if (c.ended) gh.realEnded.set(s, gh.realEnded.get(s).union(Set((c.g, c.n)))) else gh.realEnded })
        }
      else all {
        copyOk(w.fn, s, c.rev, w.fo.okRev),
        val pd = if (plain and b == "back") { has: true, g: c.g, n: c.n, op: if (r.has) "raise" else "create" } else NOPEND
        val nc =
          if (b == "copy" or b == "pendcopy") copyOf(r, w.fo.term)
          else if (b == "back") (if (r.has) { ...raiseBack(r, c, w.fo.term), pend: pd } else fromPrior(c.prior, pd))
          else if (b == "tomb")
            // The tombstone takes the copy's case where the copy shows the record ended, and case b where it shows it
            // standing; its deleted_at is the reconcile's time (copy rules v7, line 60).
            { ...NOCOPY, key: "tomb", g: c.g, n: c.n, ended: true, kind: if (c.ended) c.kind else "b", ver: c.ver + 1,
              term: w.fo.term, delAt: now }
          else c
        val f = if (b == "again") w.fn else putCopy(w.fn, s, nc)
        val pv = if (b == "again") c.pend else pd
        emit(B("recon", b, s, c.n), { ...w, fn: { ...f, copies: if (nc.key == "none" and b != "again") f.copies.set(s, NOCOPY) else f.copies },
          fo: { ...done, okRev: f.okRev, pendv: if (pv.has) w.fo.pendv.set(s, pv) else w.fo.pendv } },
          addPath(gh, if (b == "again") "pendingSetAgain" else if (b == "back" and r.has) "raiseWrittenBack"
                      else if (b == "back") "createWrittenBack" else if (b == "tomb") "reconTombstone" else "reconCopy"))
      }
    }
  }
  /// The gated reconcile does every delete before any forward write.
  action reconNextPass: bool = all {
    w.fo.up, free, w.fo.recon == "del", w.fo.settled == SESSIONS,
    emit(A("reconForwardPass", "", 0), { ...w, fo: { ...w.fo, recon: "fwd", settled: Set() } }, gh),
  }
  /// Under a new identity of `envoy_session_marks` partition 0 stores the restore wake first, then writes
  /// `marks-identity`, `fanout-identity` and last `marks-reconciled`.
  action reconFinishes: bool = all {
    w.fo.up, free, w.fo.recon == "fwd", w.fo.settled == SESSIONS,
    val wake = marksChanged
    emit(A("reconWritesMarksReconciled", "", w.mk.id * 10 + w.fn.id),
      { ...w, fn: { ...w.fn, midSeen: w.mk.id, recMid: w.mk.id, recFid: w.fn.id },
              mk: { ...w.mk, fidSeen: w.fn.id, fidMid: w.mk.id }, fo: { ...w.fo, recon: "", settled: Set() },
              ow: if (wake) w.ow.keys().mapBy(s => { ...own(s), wake: true }) else w.ow },
      if (wake) addPath(gh, "restoreWakeStored") else gh),
  }
  action plainFinishes: bool = all {
    w.fo.up, w.fo.recon == "plain", w.fo.listed, w.fo.settled == SESSIONS,
    emit(A("reconPlainDone", "", 0), { ...w, fo: { ...w.fo, recon: "" } }, gh),
  }
  /// A new identity of `envoy_session_ends` alone gates nothing: on its first read partition 0's owner stores the
  /// restore wake.
  action fanSeesNewEnds: bool = all {
    w.fo.up, w.en.id != w.fn.endsSeen,
    emit(A("fanSeesNewEnds", "", w.en.id), { ...w, fn: { ...w.fn, endsSeen: w.en.id },
      ow: w.ow.keys().mapBy(s => { ...own(s), wake: true }) }, addPath(gh, "endsWakeStored")),
  }

  // ===== The role service's minimal reader (contract v3 row 10) =====
  /// A session holds role claims under its binding while its head is live.
  action rsClaims(s: str): bool = all {
    w.heads.get(s).live, not(w.rs.claims.get(s).has),
    emit(A("rsClaims", s, w.heads.get(s).g), { ...w, rs: { ...w.rs, claims: w.rs.claims.set(s, { has: true, g: w.heads.get(s).g, n: 0 }) } }, gh),
  }
  /// Contract v3 row 10: nothing records the end for the role service. A decision on S's claims reads `mark.<sid>`
  /// afresh under a current `marks-reconciled`: it releases the claims of a binding only where the read shows that
  /// binding's mark ended, or the record absent with the leader's confirmation; otherwise they stay. Presence is left
  /// out: a suspended session has no live presence by the time its mark reads ended.
  action rsDecides(s: str): bool = {
    val r = rec(s)
    val c = w.rs.claims.get(s)
    val release = (r.has and r.ended and r.g == c.g) or not(r.has)
    all {
      marksCurrent, c.has,
      emit(A(if (release) "rsReleasesClaims" else "rsKeepsClaims", s, c.g),
        { ...w, rs: { ...w.rs, claims: if (release) w.rs.claims.set(s, NOCLAIM) else w.rs.claims,
                                seenEnd: if (r.has and r.ended) w.rs.seenEnd.set(s, { has: true, g: r.g, n: r.n }) else w.rs.seenEnd } },
        { ...(if (release) addPath(gh, if (c.g > 1) "otherBindingReleased" else "claimsReleased") else gh),
          releasedWhileStanding: gh.releasedWhileStanding or (release and r.has and not(r.ended) and r.g == c.g) }),
    }
  }

  // ===== Time and the stores (row 15, INFRA-7052's repairs, section 4) =====
  action tick: bool = all {
    now < MAX_TIME,
    w' = w, gh' = gh, act' = A("tick", "", now + 1), bk' = bk, qp' = qp, now' = now + 1, budget' = budget,
  }
  action takeBackup: bool = all {
    not(bk.has),
    w' = w, gh' = gh, act' = A("takeBackup", "", now), bk' = { has: true, at: now, mk: w.mk, fn: w.fn, en: w.en },
    qp' = qp, now' = now, budget' = budget,
  }
  action quorumPoint(marks: bool): bool = all {
    if (marks) not(qp.hasMk) else not(qp.hasFn),
    w' = w, gh' = gh, act' = A("quorumPoint", if (marks) "marks" else "fanout", now), bk' = bk,
    qp' = if (marks) { ...qp, hasMk: true, mk: w.mk } else { ...qp, hasFn: true, fn: w.fn },
    now' = now, budget' = budget,
  }
  action fills: bool = all { not(w.mkFull), emitD(A("marksBucketFull", "", 0), { ...w, mkFull: true }, gh) }
  action roomFrees: bool = all { w.mkFull, emit(A("marksBucketHasRoom", "", 0), { ...w, mkFull: false }, gh) }
  /// A store restore or repair takes a writer hold, during which fan-out writes nothing: it stops first.
  pure def stopped(x: World): World =
    { ...x, flights: inFlight(x), fo: { ...x.fo, up: false, work: NOWORK, pendv: SESSIONS.mapBy(s => NOPEND) } }
  /// A copy batch in flight across a restore, repair or forced recovery of `envoy_fanout` can land on a reused revision
  /// of the owner key, since the new stream's sequences start again from the backup's (copy rules v7 line 151, CR3):
  /// the term then settles it, and `noDeposedCopy` does not count that batch. The exemption names those batches and
  /// ends when each lands, is refused or is lost; a later deposed copy of the session counts (copy rules line 16).
  def acrossFanout(x: World): Set[Flight] = x.flights.filter(f => f.kind == "copy")
  /// A record of session s at or below the N of one of s's records that fan-out deleted before.
  def deletedRec(s: str, r: MarkRec): bool = r.has and gh.deleted.get(s).exists(d => d._1 == r.g and r.n <= d._2)
  /// A repair of `envoy_session_marks` alone, from a backup at most 72 hours older than the hold's start. Where an
  /// earlier repair of `envoy_fanout` already lost the tombstone of a record that this repair brings back, the copy
  /// store is not current, the premise of the copy rules' repair, and the loss counts as the copy's.
  action repairMarks: bool = all {
    bk.has, now <= bk.at + AGE,
    val x = stopped(w)
    emitD(A("repairMarks", "", x.ids + 1), { ...x, mk: { ...bk.mk, id: x.ids + 1 }, ids: x.ids + 1 },
      { ...addPath(gh, "marksRepaired"), copyLost: gh.copyLost.union(SESSIONS.filter(s =>
          deletedRec(s, bk.mk.recs.get(s)) and not(w.fn.copies.get(s).key == "tomb" and w.fn.copies.get(s).g == bk.mk.recs.get(s).g
                                                and bk.mk.recs.get(s).n <= w.fn.copies.get(s).n))) }),
  }
  /// The stand-up path: an empty `envoy_session_marks`.
  action emptyMarks: bool = all {
    val x = stopped(w)
    emitD(A("emptyMarks", "", x.ids + 1),
      { ...x, mk: { recs: SESSIONS.mapBy(s => NOREC), prev: SESSIONS.mapBy(s => NOREC), fidSeen: 0, fidMid: 0, seq: 0,
                    id: x.ids + 1 },
        ids: x.ids + 1 }, gh),
  }
  /// A repair of `envoy_fanout` alone. Its loss of a tombstone counts as the copy's where an earlier repair of
  /// `envoy_session_marks` brought back a record that fan-out deleted, and that repair's reconcile has not finished:
  /// either the record still stands, or that reconcile already deleted it again by its tombstone. The two repairs are
  /// then a real change of both stores (accepted by INFRA-9512's architect, case CR76,
  /// dispatch://INFRA-8633/comment/d9d7f5c6-1fa2-423a-8429-bc73e8c1017b; REPORT-r5b.md, finding A).
  action repairFanout: bool = all {
    bk.has,
    val x = stopped(w)
    emitD(A("repairFanout", "", x.ids + 1), { ...x, fn: { ...bk.fn, id: x.ids + 1 }, ids: x.ids + 1 },
      { ...addPath(gh, "fanoutRepaired"), acrossRestore: gh.acrossRestore.union(acrossFanout(x)),
        copyLost: gh.copyLost.union(SESSIONS.filter(s =>
          bk.fn.copies.get(s) != w.fn.copies.get(s)
          and (deletedRec(s, w.mk.recs.get(s))
               or (w.fn.recMid != w.mk.id and deletedRec(s, bk.mk.recs.get(s)) and not(w.mk.recs.get(s).has))))) }),
  }
  /// A forced recovery after a lost quorum: a new identity, and the store falls back to the quorum point.
  action forcedRecovery(marks: bool, fanout: bool): bool = all {
    marks or fanout, not(marks) or qp.hasMk, not(fanout) or qp.hasFn,
    val x = stopped(w)
    val m2 = if (marks) { ...qp.mk, id: x.ids + 1 } else x.mk
    val f2 = if (fanout) { ...qp.fn, id: x.ids + (if (marks) 2 else 1) } else x.fn
    emitD(A("forcedRecovery", if (marks and fanout) "both" else if (marks) "marks" else "fanout", 0),
      { ...x, mk: m2, fn: f2, ids: x.ids + (if (marks and fanout) 2 else 1) },
      { ...gh, acrossRestore: if (fanout) gh.acrossRestore.union(acrossFanout(x)) else gh.acrossRestore,
        copyLost: if (fanout) gh.copyLost.union(SESSIONS.filter(s => qp.fn.copies.get(s) != x.fn.copies.get(s))) else gh.copyLost }),
  }
  /// The whole-store restore: the three stores from one backup, at one point.
  action wholeRestore: bool = all {
    bk.has,
    val x = stopped(w)
    emitD(A("wholeRestore", "", x.ids + 1),
      { ...x, mk: { ...bk.mk, id: x.ids + 1 }, fn: { ...bk.fn, id: x.ids + 2 }, en: { ...bk.en, id: x.ids + 3 }, ids: x.ids + 3 },
      { ...gh, copyLost: SESSIONS, acrossRestore: gh.acrossRestore.union(acrossFanout(x)) }),
  }
  action restoreEnds: bool = all {
    bk.has,
    emitD(A("restoreEnds", "", w.ids + 1), { ...w, en: { ...bk.en, id: w.ids + 1 }, ids: w.ids + 1 }, gh),
  }

  // ===== Steps =====
  action fanWork: bool = any { fanCopy, fanRecord, fanWriteBack, fanAnswer, fanMark, fanMarkGated }
  /// The step draws a group first, so fan-out's writes are not starved by the environment's many choices.
  action step: bool = {
    nondet s = SESSIONS.oneOf()
    nondet key = Set("own", "op").oneOf()
    nondet fm = Set(true, false).oneOf()
    nondet ff = Set(true, false).oneOf()
    any {
      any {
        ownerSuspend(s), ownerRetry(s), ownerEnd(s), ownerDeletes(s), ownerRepublish(s, ff), operatorEnd(s), headRetires(s),
        moveBack(s), sessionReturns(s),
        all { w.lane != Set(), nondet a = w.lane.oneOf() ownerHears(a) },
      },
      any {
        fanWork, fanCopyFromRecord(s), fanDecide(s), fanEnd(s, key), fanEndRetry(s), fanRetire(s),
        fanEndKeyGoes(s, key), fanDelete(s), fanTombGoes(s),
      },
      any {
        fanSeesNewIdentity, reconLists, reconSettle(s), reconNextPass, reconFinishes, plainFinishes, fanSeesNewEnds,
        fanStarts,
        all { w.flights != Set(), nondet fl = w.flights.oneOf() any { flightLands(fl), flightRefused(fl), flightLost(fl) } },
      },
      any { rsClaims(s), rsDecides(s) },
      any {
        tick, fanStops, takeover, takeBackup, quorumPoint(fm), fills, roomFrees, repairMarks, emptyMarks, repairFanout,
        forcedRecovery(fm, ff), wholeRestore, restoreEnds,
      },
    }
  }

  // ===== Invariants =====
  /// A fan-out read of s's record is still owed: a mark of s past the checkpoint, an end key of s not yet answered, or an
  /// answer to s on the lane that the owner has not heard (it answers it with an end or a retry). Each such act reads the
  /// record, and wherever fan-out reads a record newer than its copy, "a record with no copy key among them", it
  /// rewrites the copy from the record first (spec v19 line 135; contract v3 row 3, line 17).
  def readOwed(s: str): bool =
    w.stream.indices().exists(i => i >= w.fn.cp and w.stream[i].s == s)
    or (ownKey(s).has and ownKey(s).ans < 0) or (opKey(s).has and opKey(s).ans < 0)
    or w.lane.exists(a => a.s == s)
  /// Outside every write in progress, the record and its copy agree. A record newer than its copy, or one with no copy
  /// key, as a refused create's write-back leaves where the deposed create landed first, is left out only while a read
  /// that rewrites its copy is still owed; once none is owed, the copy must agree (copy rules v7 line 67 has a repair of
  /// `envoy_session_marks` alone delete a record with neither a copy nor a tombstone, CR6 and CR43).
  def quiet(s: str): bool =
    w.fo.up and marksCurrent and w.fo.recon == "" and not(w.fo.work.has and w.fo.work.s == s)
    and not(w.flights.exists(f => f.s == s)) and not(w.fo.pendv.get(s).has) and not(cpy(s).pend.has)
    and not(endAhead(rec(s), cpy(s)))
    and not(recordNewer(s) and readOwed(s))
    and not(cpy(s).heldEnd.has)
  val settledAgree = SESSIONS.forall(s => quiet(s) implies agree(rec(s), cpy(s)))
  /// A mark is answered applied only where a live head names its owner and binding and no end of that N stands.
  val appliedOnlyLive = not(gh.appliedAfterAbandon) and not(gh.appliedNoHead)
  /// An answer "ended" to a mark names an end that a record took, or an end key of that N.
  val endedIsTrue = not(gh.endedUntrue)
  /// A mark that the owner was told applied, and has not ended, stands while the marks are current.
  val believedMarkStands = SESSIONS.forall(s =>
    (believed(s) and marksCurrent and not(own(s).wake) and w.heads.get(s).live) implies
      (rec(s).has and rec(s).g == own(s).g and rec(s).n == own(s).n and (not(rec(s).ended) or rec(s).kind == "b")))
  /// An end that the owner saw answered leaves no standing mark of its N or below.
  val clearedEndHolds = SESSIONS.forall(s =>
    (own(s).intent == "end" and not(own(s).held) and not(own(s).wake) and marksCurrent) implies
      not(rec(s).has and rec(s).g == own(s).g and rec(s).n <= own(s).n and not(rec(s).ended)))
  /// A mark answered refused never stands, unless the owner's end (a) of its N is still to apply (a retry sent before
  /// the refusal reached the owner can apply when room frees, and that end then ends it), or a new identity of
  /// `envoy_session_marks` came since (the five ways), or no live head names its binding: a deposed create can land
  /// after the replay at P answered its mark `not_owner` with no write, and the session's own retirement (c) or a move
  /// back's `retire` (m), held until the reconcile settles the session, then ends it as it ends every such mark; or the
  /// owner still holds its end intent of that N, whose key a restore of `envoy_session_ends` lost: each owner puts its
  /// last intents again on the new identity (contract v3 row 15, line 29; spec v19 line 305).
  val refusedNeverStands = gh.refused.forall(x => {
    val r = w.mk.recs.get(x._1)
    val k = w.en.own.get(x._1)
    gh.refusedExempt.contains(x) or not(marksCurrent) or not(r.has and r.g == x._2 and r.n == x._3 and not(r.ended))
      or (k.has and k.g == x._2 and k.n == x._3 and k.ans < 0)
      or w.lane.exists(a => a.s == x._1 and a.what == "mark" and a.res == "refused" and a.g == x._2 and a.n == x._3)
      or not(liveHead(x._1, x._2))
      or (own(x._1).intent == "end" and own(x._1).g == x._2 and own(x._1).n == x._3)
  })
  /// A record that fan-out deleted does not come back, and no late mark of its binding at or below its N creates one,
  /// but where a recovery of `envoy_fanout` lost the copy's writes.
  val tombstoneHolds = SESSIONS.forall(s =>
    (marksCurrent and rec(s).has and not(gh.copyLost.contains(s))) implies
      not(gh.deleted.get(s).exists(d => d._1 == rec(s).g and rec(s).n <= d._2)))
  /// Contract v3 row 10: the role service never takes another state as the end of a standing mark of the claims'
  /// binding, so it keeps those claims while that mark stands.
  val claimsKeptWhileStanding = not(gh.releasedWhileStanding)
  /// A record never goes before its end key, and no write of fan-out lowers a record's version.
  val recordAfterKey = not(gh.recordBeforeKey)
  val versionRises = not(gh.versionLowered)
  /// A copy batch of a process that no longer holds the owner key never lands.
  val noDeposedCopy = not(gh.deposedCopy)
  /// A fenced decision writes case m only where no live head names the owner and binding.
  val caseMOnlyWithoutHead = not(gh.mEndWithHead)
  /// A refused mark's copy is never written forward unless `envoy_session_marks` has a new identity.
  val refusedNotForward = not(gh.refusedForward)
  /// A create over a live create copy keeps the older tombstone that copy holds as its `prior` (the Q1 decision).
  val priorKeepsTombstone = not(gh.priorDropped)
  val allInvariants = settledAgree and appliedOnlyLive and endedIsTrue and believedMarkStands and clearedEndHolds
    and refusedNeverStands and tombstoneHolds and claimsKeptWhileStanding and recordAfterKey and versionRises
    and noDeposedCopy and caseMOnlyWithoutHead and refusedNotForward and priorKeepsTombstone

  // ===== Witnesses =====
  val deposedWriteCopied = gh.paths.contains("deposedWriteCopied")
  val fencedEndLanded = gh.paths.contains("fencedEndLanded")
  val fencedApplyLanded = gh.paths.contains("fencedApplyLanded")
  val createWrittenBack = gh.paths.contains("createWrittenBack")
  val raiseWrittenBack = gh.paths.contains("raiseWrittenBack")
  val refusedWriteBack = gh.paths.contains("refusedWriteBack")
  val forwardUnderGate = gh.paths.contains("forwardUnderGate")
  val reconDeletedRecord = gh.paths.contains("reconDeletedRecord")
  val tombstoneGone = gh.paths.contains("tombstoneGone")
  val restoreWakeRepublished = gh.paths.contains("restoreWakeRepublished")
  val pendingSetAgain = gh.paths.contains("pendingSetAgain")
  val endRetryLanded = gh.paths.contains("endRetryLanded")
  val deposedLanded = gh.paths.contains("deposedLanded")
  val mEndNoHead = gh.paths.contains("mEndNoHead")
  val notOwner = gh.paths.contains("notOwner")
  val refusedFullUnderGate = gh.paths.contains("refusedFullUnderGate")
  val otherBindingReleased = gh.paths.contains("otherBindingReleased")
}
