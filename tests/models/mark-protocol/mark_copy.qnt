// -*- mode: Bluespec; -*-
module mark_copy {
  pure val PLANTED_FAULT = "none"
  pure val SESSIONS = Set("S", "T")
  pure val MAX_N = 2
  pure val MAX_G = 2
  pure val AGE = 3
  pure val KEEP = 4
  pure val MAX_TIME = 10
  pure val MAX_DISRUPT = 3
  pure val MAX_MSGS = 6
  pure def imax(a: int, b: int): int = if (a > b) a else b

  type MarkRec = {
    has: bool, g: int, n: int, ended: bool, kind: str, endAt: int, ver: int, term: int, rev: int, writeId: int,
    snapshot: Set[Context], priorEnds: Set[EndSnapshot],
  }
  type Prior = { tomb: bool, g: int, n: int, ver: int, term: int, delAt: int }
  type Pend = { has: bool, g: int, n: int, op: str }
  type Held = { has: bool, g: int, n: int, kind: str, endAt: int, ver: int, snapshot: Set[Context] }
  type Copy = {
    key: str, g: int, n: int, ended: bool, kind: str, endAt: int, ver: int, term: int,
    hasPrior: bool, prior: Prior, pend: Pend, heldEnd: Held, delAt: int, rev: int,
    snapshot: Set[Context], priorEnds: Set[EndSnapshot],
  }
  type EndKey = { has: bool, g: int, n: int, at: int, ans: int, kind: str }
  type Marks = { recs: str -> MarkRec, prev: str -> MarkRec, fidSeen: int, fidMid: int, seq: int, id: int }
  type Fan = {
    copies: str -> Copy, prev: str -> Copy, midSeen: int, recMid: int, recFid: int, endsSeen: int,
    seq: int, id: int, okRev: int, ctr: int, cp: int,
  }
  type Ends = { own: str -> EndKey, op: str -> EndKey, id: int }
  type Msg = { s: str, g: int, n: int, at: int }
  type Work = {
    has: bool, s: str, op: str, step: str, recRev: int, copyRev: int, rec: MarkRec, copy: Copy, wb: Copy,
    msg: bool, key: str, mg: int, mn: int,
  }
  type Flight = { kind: str, s: str, rec: MarkRec, copy: Copy, expRev: int, okRev: int, storeId: int }
  type FanOut = { up: bool, okRev: int, term: int, work: Work, recon: str, settled: Set[str], listed: bool, pendv: str -> Pend }
  type Own = { g: int, n: int, phase: str, intent: str, endKind: str, held: bool, wake: bool }
  type Head = { live: bool, g: int }
  type Ans = { s: str, what: str, g: int, n: int, res: str, id: int }
  type Claim = { has: bool, g: int, n: int }
  type RS = { claims: str -> Claim, seenEnd: str -> Claim }
  type Context = { s: str, g: int, seq: int }
  type EndSnapshot = { s: str, g: int, n: int, kind: str, snapshot: Set[Context] }
  type Flow = { source: int, checkpoint: int, elapsed: int, outcome: str, copy: int, takeover: int }
  type World = {
    mk: Marks, fn: Fan, en: Ends, fo: FanOut, ow: str -> Own, heads: str -> Head, stream: List[Msg],
    lane: Set[Ans], flights: Set[Flight], rs: RS, ids: int, nextAns: int, mkFull: bool, moved: Set[str],
    contexts: Set[Context], retiredContexts: Set[Context], retiring: Set[str], retireAtArrival: Set[str],
    retireDone: Set[str], flow: Flow, endWrites: Set[(str, int, int)],
  }
  type Backup = { has: bool, at: int, order: int, mk: Marks, fn: Fan, en: Ends }
  type QP = { hasMk: bool, hasFn: bool, mk: Marks, fn: Fan }
  type Act = { name: str, why: str, s: str, n: int }
  type Ghost = {
    appliedAfterAbandon: bool, appliedNoHead: bool, endedUntrue: bool, recordBeforeKey: bool, versionLowered: bool,
    deposedCopy: bool, releasedWhileStanding: bool, mEndWithHead: bool, refusedForward: bool,
    refused: Set[(str, int, int)], refusedExempt: Set[(str, int, int)], deleted: str -> Set[(int, int)],
    realEnded: str -> Set[(int, int)], copyLost: Set[str], paths: Set[str], acrossRestore: Set[Flight], priorDropped: bool,
    fault: str, conflictWriteBack: bool, retryRewrote: bool,
    replayChanged: bool, replayRetiredNew: bool, copyBlocked: bool, takeoverBlocked: bool,
    order: int, retireOrder: str -> int, allowedId: str -> int, allowedRetire: str -> int, allowedCopy: str -> Copy,
  }

  pure val NOREC: MarkRec = {
    has: false, g: 0, n: 0, ended: false, kind: "", endAt: 0, ver: 0, term: 0, rev: 0, writeId: 0,
    snapshot: Set(), priorEnds: Set(),
  }
  pure val NOPRIOR: Prior = { tomb: false, g: 0, n: 0, ver: 0, term: 0, delAt: 0 }
  pure val NOPEND: Pend = { has: false, g: 0, n: 0, op: "" }
  pure val NOHELD: Held = { has: false, g: 0, n: 0, kind: "", endAt: 0, ver: 0, snapshot: Set() }
  pure val NOCOPY: Copy = {
    key: "none", g: 0, n: 0, ended: false, kind: "", endAt: 0, ver: 0, term: 0,
    hasPrior: false, prior: NOPRIOR, pend: NOPEND, heldEnd: NOHELD, delAt: 0, rev: 0,
    snapshot: Set(), priorEnds: Set(),
  }
  pure val NOEND: EndKey = { has: false, g: 0, n: 0, at: 0, ans: -1, kind: "" }
  pure val NOCLAIM: Claim = { has: false, g: 0, n: 0 }
  pure val NOWORK: Work = {
    has: false, s: "", op: "", step: "", recRev: 0, copyRev: 0, rec: NOREC, copy: NOCOPY, wb: NOCOPY,
    msg: false, key: "", mg: 0, mn: 0,
  }

  var w: World
  var bk: Backup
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
    contexts: SESSIONS.map(s => { s: s, g: 1, seq: 1 }), retiredContexts: Set(), retiring: Set(), retireAtArrival: Set(),
    retireDone: Set(), flow: { source: 0, checkpoint: 0, elapsed: 0, outcome: "", copy: 0, takeover: 0 }, endWrites: Set(),
  }
  action initWithFault(fault: str): bool = all {
    w' = W0,
    bk' = { has: false, at: 0, order: 0, mk: W0.mk, fn: W0.fn, en: W0.en },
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
      fault: fault, conflictWriteBack: false, retryRewrote: false,
      replayChanged: false, replayRetiredNew: false, copyBlocked: false, takeoverBlocked: false,
      order: 0, retireOrder: SESSIONS.mapBy(s => 0), allowedId: SESSIONS.mapBy(s => 0),
      allowedRetire: SESSIONS.mapBy(s => 0), allowedCopy: SESSIONS.mapBy(s => NOCOPY),
    },
  }
  action init = initWithFault(PLANTED_FAULT)
  def faultIs(name: str): bool = gh.fault == name
  action loadState(x: World, backup: Backup, point: QP, at: int, last: Act, ghost: Ghost, fault: str): bool = all {
    w' = x, bk' = backup, qp' = point, now' = at, act' = last, gh' = { ...ghost, fault: fault }, budget' = 0,
  }

  pure def observedEnd(s: str, r: MarkRec): EndSnapshot =
    { s: s, g: r.g, n: r.n, kind: r.kind, snapshot: r.snapshot }
  pure def keptEnds(s: str, r: MarkRec): Set[EndSnapshot] =
    if (r.has and r.ended) r.priorEnds.union(Set(observedEnd(s, r))) else r.priorEnds
  def ending(s: str, r: MarkRec, n: int, kind: str, ver: int): MarkRec =
    { ...r, n: n, ended: true, kind: kind, endAt: now, ver: ver, term: w.fo.term,
      snapshot: w.contexts.filter(c => c.s == s) }
  def trackedFlow(a: Act, x: World): Flow = {
    val begins = a.name == "fanCreates" or a.name == "fanRaises" or a.name == "fanRewritesRetry"
    val result = if (a.name == "fanRefusedFull") "refused"
                 else if (a.name == "fanRecordConflict" or a.name == "fanCopyRefused" or a.name == "fanWriteBackRefused") "conflict"
                 else if (a.name == "fanWritesRecord") "stored" else ""
    if (begins) { ...x.flow, source: w.fn.cp + 1, elapsed: 0, outcome: "" }
    else if (result != "" and w.fo.work.msg)
      { ...x.flow, outcome: result,
        checkpoint: if (faultIs("checkpoint-held-after-refusal") and result == "refused") x.flow.checkpoint
                    else imax(x.flow.checkpoint, x.flow.source) }
    else x.flow
  }
  def nextWriteId(s: str): int = 2 * (gh.order + 1) + (if (s == "S") 0 else 1)
  def restoredMarks(m: Marks): Marks =
    { ...m, recs: SESSIONS.mapBy(s => { ...m.recs.get(s), writeId: if (m.recs.get(s).has) nextWriteId(s) else 0 }) }
  pure def covers(g: int, n: int, otherG: int, otherN: int): bool = g == otherG and n <= otherN
  pure def endEvidence(m: Marks, f: Fan, e: Ends, s: str, g: int, n: int): bool = {
    val r = m.recs.get(s)
    val c = f.copies.get(s)
    (r.has and r.ended and covers(g, n, r.g, r.n))
    or r.priorEnds.exists(p => covers(g, n, p.g, p.n))
    or ((c.key == "tomb" or (c.key == "live" and c.ended)) and covers(g, n, c.g, c.n))
    or c.priorEnds.exists(p => covers(g, n, p.g, p.n))
    or (c.hasPrior and c.prior.tomb and covers(g, n, c.prior.g, c.prior.n))
    or (c.heldEnd.has and covers(g, n, c.heldEnd.g, c.heldEnd.n))
    or (e.own.get(s).has and covers(g, n, e.own.get(s).g, e.own.get(s).n))
    or (e.op.get(s).has and covers(g, n, e.op.get(s).g, e.op.get(s).n))
  }
  def restoredWithoutEnd(s: str): bool = {
    val r = bk.mk.recs.get(s)
    val c = bk.fn.copies.get(s)
    w.retireDone.contains(s) and bk.order < gh.retireOrder.get(s)
    and ((r.has and not(r.ended) and not(endEvidence(bk.mk, bk.fn, bk.en, s, r.g, r.n)))
      or (not(r.has) and c.key == "live" and not(c.ended) and not(endEvidence(bk.mk, bk.fn, bk.en, s, c.g, c.n))))
  }
  def provenance(a: Act, x: World, g: Ghost): Ghost = {
    val completed = SESSIONS.filter(s =>
      (a.name == "retireAnswersDone" and a.s == s) or (x.retireDone.contains(s) and not(w.retireDone.contains(s))))
    val changed = SESSIONS.filter(s => x.mk.recs.get(s).writeId != rec(s).writeId)
    val granted = if (a.name == "wholeRestore") SESSIONS.filter(s => restoredWithoutEnd(s)) else Set()
    val transferred = SESSIONS.filter(s => a.name == "reconWritesForward" and a.s == s
      and gh.allowedCopy.get(s).key == "live" and gh.allowedCopy.get(s) == cpy(s)
      and gh.allowedRetire.get(s) == gh.retireOrder.get(s) and not(rec(s).has))
    val cleared = changed.union(completed)
    { ...g, order: gh.order + 1,
      retireOrder: SESSIONS.mapBy(s => if (completed.contains(s)) gh.order + 1 else gh.retireOrder.get(s)),
      allowedId: SESSIONS.mapBy(s =>
        if (granted.contains(s) or transferred.contains(s)) x.mk.recs.get(s).writeId
        else if (cleared.contains(s)) 0 else gh.allowedId.get(s)),
      allowedRetire: SESSIONS.mapBy(s =>
        if (granted.contains(s)) gh.retireOrder.get(s)
        else if (completed.contains(s)) 0 else gh.allowedRetire.get(s)),
      allowedCopy: SESSIONS.mapBy(s =>
        if (granted.contains(s) and not(x.mk.recs.get(s).has)) x.fn.copies.get(s)
        else if (cleared.contains(s) or granted.contains(s)) NOCOPY else gh.allowedCopy.get(s)) }
  }
  action emit(a: Act, w2: World, g2: Ghost): bool = all {
    w' = { ...w2, flow: trackedFlow(a, w2) },
    gh' = provenance(a, w2, g2), act' = a, bk' = bk, qp' = qp, now' = now, budget' = budget,
  }
  action emitD(a: Act, w2: World, g2: Ghost): bool = all {
    budget < MAX_DISRUPT,
    w' = w2, gh' = provenance(a, w2, g2), act' = a, bk' = bk, qp' = qp, now' = now, budget' = budget + 1,
  }
  pure def A(name: str, s: str, n: int): Act = { name: name, why: "", s: s, n: n }
  pure def B(name: str, why: str, s: str, n: int): Act = { name: name, why: why, s: s, n: n }
  pure def addPath(g: Ghost, p: str): Ghost = { ...g, paths: g.paths.union(Set(p)) }

  def rec(s: str): MarkRec = w.mk.recs.get(s)
  def cpy(s: str): Copy = w.fn.copies.get(s)
  def ownKey(s: str): EndKey = w.en.own.get(s)
  def opKey(s: str): EndKey = w.en.op.get(s)
  def own(s: str): Own = w.ow.get(s)
  pure def gatedIn(x: World): bool = not(x.fn.recMid == x.mk.id and x.fn.recFid == x.fn.id)
  def gated: bool = gatedIn(w)
  def marksChanged: bool =
    w.fn.midSeen != w.mk.id and (w.mk.fidMid != w.mk.id or faultIs("marks-change-by-marks-identity-alone"))
  def fanoutChanged: bool = w.mk.fidSeen != w.fn.id
  pure def currentIn(x: World): bool = not(gatedIn(x)) and x.fo.recon != "del" and x.fo.recon != "fwd"
  def marksCurrent: bool = currentIn(w)
  pure def endStandsIn(x: World, s: str, g: int, n: int): bool =
    (x.en.own.get(s).has and x.en.own.get(s).g == g and x.en.own.get(s).n == n)
    or (x.en.op.get(s).has and x.en.op.get(s).g == g and x.en.op.get(s).n == n)
  def endStands(s: str, g: int, n: int): bool = endStandsIn(w, s, g, n)
  def liveHead(s: str, g: int): bool = w.heads.get(s).live and w.heads.get(s).g == g
  def heldByStart(s: str): bool = w.fo.recon == "plain" and (not(w.fo.listed) or not(w.fo.settled.contains(s)))
  def canAct(s: str): bool = w.fo.up and not(gated) and w.fo.recon != "del" and w.fo.recon != "fwd" and not(heldByStart(s))
  def free: bool = not(w.fo.work.has)
  def believed(s: str): bool = own(s).phase == "suspended"

  pure def copyOf(r: MarkRec, t: int): Copy =
    { ...NOCOPY, key: "live", g: r.g, n: r.n, ended: r.ended, kind: r.kind, endAt: r.endAt, ver: r.ver, term: t,
      snapshot: r.snapshot, priorEnds: r.priorEnds }
  pure def recOf(c: Copy, t: int, at: int): MarkRec =
    { ...NOREC, has: true, g: c.g, n: c.n, ended: c.ended, kind: c.kind,
      endAt: if (c.ended) at else c.endAt, ver: c.ver, term: t,
      snapshot: c.snapshot, priorEnds: c.priorEnds }
  pure def tombOf(r: MarkRec, ver: int, t: int, at: int): Copy =
    { ...NOCOPY, key: "tomb", g: r.g, n: r.n, ended: true, kind: r.kind, endAt: r.endAt, ver: ver, term: t, delAt: at }
  def priorOf(c: Copy): Prior =
    if (c.key == "tomb") { tomb: true, g: c.g, n: c.n, ver: c.ver, term: c.term, delAt: c.delAt }
    else if (c.key == "live" and c.hasPrior and not(faultIs("prior-of-live-copy-absent"))) c.prior
    else NOPRIOR
  pure def fromPrior(p: Prior, pd: Pend): Copy =
    if (p.tomb) { ...NOCOPY, key: "tomb", g: p.g, n: p.n, ended: true, ver: p.ver, term: p.term, delAt: p.delAt, pend: pd }
    else if (pd.has) { ...NOCOPY, key: "pend", pend: pd }
    else NOCOPY
  pure def raiseBack(r: MarkRec, c: Copy, t: int): Copy =
    if (c.heldEnd.has and c.heldEnd.g == r.g and c.heldEnd.n >= r.n and not(r.ended))
      { ...copyOf(r, t), n: c.heldEnd.n, ended: true, kind: c.heldEnd.kind, endAt: c.heldEnd.endAt,
        ver: c.heldEnd.ver, snapshot: c.heldEnd.snapshot }
    else if (c.key == "live" and c.ended and not(r.ended) and c.g == r.g and c.n >= r.n and c.ver > r.ver)
      { ...c, pend: NOPEND, heldEnd: NOHELD, hasPrior: false }
    else copyOf(r, t)
  pure def heldOf(r: MarkRec, c: Copy): Held =
    if (c.key == "live" and c.ended and not(r.ended) and c.g == r.g and c.n >= r.n and c.ver > r.ver)
      { has: true, g: c.g, n: c.n, kind: c.kind, endAt: c.endAt, ver: c.ver, snapshot: c.snapshot }
    else if (c.heldEnd.has and c.heldEnd.g == r.g and c.heldEnd.n >= r.n and not(r.ended)) c.heldEnd
    else NOHELD
  pure def agree(r: MarkRec, c: Copy): bool =
    if (r.has) c.key == "live" and c.g == r.g and c.n == r.n and c.ended == r.ended and c.kind == r.kind
      and c.ver >= r.ver and c.snapshot == r.snapshot and c.priorEnds == r.priorEnds
    else c.key != "live"
  pure def endAhead(r: MarkRec, c: Copy): bool =
    c.key == "live" and c.ended and r.has and c.g == r.g and (c.ver > r.ver or (c.ver == r.ver and c.term > r.term))
      and ((not(r.ended) and c.n >= r.n) or c.n > r.n or (c.n == r.n and c.kind == "b" and r.kind == "a"))

  def copyOk(f: Fan, s: str, expRev: int, okRev: int): bool =
    f.copies.get(s).rev == expRev and
      (f.okRev == okRev or faultIs("copy-batch-without-owner-key") or faultIs("copy-batch-without-owner-key-after-restore"))
  pure def putCopy(f: Fan, s: str, c: Copy): Fan =
    { ...f, seq: f.seq + 2, okRev: f.seq + 2, copies: f.copies.set(s, { ...c, rev: f.seq + 1 }), prev: f.prev.set(s, f.copies.get(s)) }
  def recOk(m: Marks, s: str, expRev: int, r: MarkRec): bool =
    faultIs("record-put-without-cas") or
      (m.recs.get(s).rev == expRev and (not(m.recs.get(s).has) or r.ver > m.recs.get(s).ver))
  def putRec(m: Marks, s: str, r: MarkRec): Marks =
    { ...m, seq: m.seq + 1, recs: m.recs.set(s, { ...r, rev: m.seq + 1, writeId: nextWriteId(s) }), prev: m.prev.set(s, m.recs.get(s)) }
  pure def delRec(m: Marks, s: str): Marks =
    { ...m, recs: m.recs.set(s, NOREC), prev: m.prev.set(s, m.recs.get(s)) }
  pure def answer(x: World, s: str, what: str, g: int, n: int, res: str): World =
    { ...x, lane: x.lane.union(Set({ s: s, what: what, g: g, n: n, res: res, id: x.nextAns })), nextAns: x.nextAns + 1 }
  def answerKey(x: World, s: str, key: str, res: str): World = {
    val k = if (key == "op") x.en.op.get(s) else x.en.own.get(s)
    val x1 = answer(x, s, "end", k.g, k.n, res)
    if (key == "op") { ...x1, en: { ...x1.en, op: x1.en.op.set(s, { ...k, ans: now }) } }
    else { ...x1, en: { ...x1.en, own: x1.en.own.set(s, { ...k, ans: now }) } }
  }
  pure def withWork(x: World, k: Work): World = { ...x, fo: { ...x.fo, work: k } }
  pure def advance(x: World): World = { ...x, fn: { ...x.fn, cp: x.fn.cp + 1 } }
  def markAnswerGhost(g0: Ghost, s: str, g: int, n: int, res: str): Ghost =
    if (res == "applied")
      { ...g0, appliedAfterAbandon: g0.appliedAfterAbandon or endStands(s, g, n),
        appliedNoHead: g0.appliedNoHead or not(liveHead(s, g)) }
    else if (res == "ended")
      { ...g0, endedUntrue: g0.endedUntrue or not(endStands(s, g, n) or g0.realEnded.get(s).exists(d => d._1 == g and d._2 >= n)
                                                   or (rec(s).has and rec(s).g > g) or (cpy(s).key == "tomb" and cpy(s).g > g)) }
    else if (res == "refused" or res == "not_owner") { ...g0, refused: g0.refused.union(Set((s, g, n))) }
    else g0

  action ownerSuspend(s: str): bool = all {
    own(s).phase == "run", liveHead(s, own(s).g), own(s).n < MAX_N, w.stream.length() < MAX_MSGS,
    val o = { ...own(s), n: own(s).n + 1, phase: "suspending", intent: "mark", held: true }
    emit(A("ownerSuspend", s, o.n), { ...w, ow: w.ow.set(s, o), stream: w.stream.append({ s: s, g: o.g, n: o.n, at: now }) }, gh),
  }
  action ownerRetry(s: str): bool = all {
    own(s).phase == "suspending", own(s).intent == "mark", w.stream.length() < MAX_MSGS,
    emit(A("ownerRetry", s, own(s).n), { ...w, stream: w.stream.append({ s: s, g: own(s).g, n: own(s).n, at: now }) }, gh),
  }
  pure def putOwnEnd(x: World, s: str, g: int, n: int, t: int, kind: str): World =
    { ...x, en: { ...x.en, own: x.en.own.set(s, { has: true, g: g, n: n, at: t, ans: -1, kind: kind }) } }
  action ownerEnd(s: str): bool = all {
    own(s).phase == "suspending" or own(s).phase == "suspended",
    val o = { ...own(s), phase: "run", intent: "end", endKind: "a", held: true }
    emit(A(if (own(s).phase == "suspended") "ownerResume" else "ownerAbandon", s, o.n),
      putOwnEnd({ ...w, ow: w.ow.set(s, o) }, s, o.g, o.n, now, "a"), gh),
  }
  action ownerDeletes(s: str): bool = all {
    w.heads.get(s).live, own(s).n > 0,
    val o = { ...own(s), phase: "run", intent: "end", endKind: "b", held: true }
    emit(A("ownerDeletes", s, o.n),
      putOwnEnd({ ...w, ow: w.ow.set(s, o), heads: w.heads.set(s, { ...w.heads.get(s), live: false }) }, s, o.g, o.n, now, "b"), gh),
  }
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
  action operatorEnd(s: str): bool = all {
    rec(s).has, not(rec(s).ended), not(opKey(s).has),
    emit(A("operatorEnd", s, rec(s).n),
      { ...w, en: { ...w.en, op: w.en.op.set(s, { has: true, g: rec(s).g, n: rec(s).n, at: now, ans: -1, kind: "b" }) } }, gh),
  }
  action headRetires(s: str): bool = all {
    w.heads.get(s).live,
    emit(A("headRetires", s, 0), { ...w, heads: w.heads.set(s, { ...w.heads.get(s), live: false }) }, gh),
  }
  action moveBack(s: str): bool = all {
    w.heads.get(s).live,
    emit(A("moveBack", s, 0), { ...w, heads: w.heads.set(s, { ...w.heads.get(s), live: false }), moved: w.moved.union(Set(s)) }, gh),
  }
  action sessionReturns(s: str): bool = all {
    not(w.heads.get(s).live), w.heads.get(s).g < MAX_G, not(own(s).held), not(w.moved.contains(s)),
    val g = w.heads.get(s).g + 1
    emit(A("sessionReturns", s, g),
      { ...w, heads: w.heads.set(s, { live: true, g: g }),
              contexts: w.contexts.union(Set({ s: s, g: g, seq: g })),
              ow: w.ow.set(s, { ...own(s), g: g, n: 0, phase: "run", intent: "", endKind: "", held: false }) }, gh),
  }

  action retireArrives(s: str): bool = all {
    w.heads.get(s).live,
    emit(A("retireArrives", s, 0),
      { ...w, retiring: w.retiring.union(Set(s)),
        retireAtArrival: if (not(rec(s).has) or rec(s).ended) w.retireAtArrival.union(Set(s)) else w.retireAtArrival }, gh),
  }
  action retireLands(s: str): bool = all {
    w.retiring.contains(s),
    emit(A("retireLands", s, 0),
      { ...w, heads: w.heads.set(s, { ...w.heads.get(s), live: false }), moved: w.moved.union(Set(s)),
        retiring: w.retiring.exclude(Set(s)),
        retireDone: if (faultIs("retire-decides-at-arrival") and w.retireAtArrival.contains(s))
                    w.retireDone.union(Set(s)) else w.retireDone }, gh),
  }
  action retireAnswersDone(s: str): bool = all {
    w.moved.contains(s), w.fo.up, not(gated), not(heldByStart(s)),
    (faultIs("retire-ignores-current-put") or free),
    (faultIs("retire-ignores-deposed-put") or not(w.fo.pendv.get(s).has)),
    not(rec(s).has) or rec(s).ended,
    emit(A("retireAnswersDone", s, 0), { ...w, retireDone: w.retireDone.union(Set(s)) }, gh),
  }

  action replayEnd(e: EndSnapshot): bool = {
    val r = rec(e.s)
    val retained = r.has and
      ((r.ended and observedEnd(e.s, r) == e) or r.priorEnds.contains(e))
    val owed = if (faultIs("replay-retires-new-binding")) w.contexts.filter(c => c.s == e.s)
               else w.contexts.filter(c => e.snapshot.contains(c) and c.g == e.g)
    val after = if (faultIs("replay-rewrites-record")) { ...r, ver: r.ver + 1, endAt: now } else r
    all {
      retained, canAct(e.s),
      emit(A("replayEnd", e.s, e.n),
        { ...w, mk: if (faultIs("replay-rewrites-record")) putRec(w.mk, e.s, after) else w.mk,
          retiredContexts: if (e.kind == "b") w.retiredContexts.union(owed) else w.retiredContexts },
        { ...gh, replayChanged: gh.replayChanged or after != r,
          replayRetiredNew: gh.replayRetiredNew or
            (e.kind == "b" and owed.exists(c => not(e.snapshot.contains(c)) or c.g != e.g)) }),
    }
  }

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
  def recordNewer(s: str): bool =
    rec(s).has and (cpy(s).key == "none" or cpy(s).key == "pend" or (cpy(s).key == "live" and cpy(s).ver < rec(s).ver))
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
        val nr = { ...NOREC, has: true, g: m.g, n: m.n, ver: ver, term: w.fo.term, priorEnds: keptEnds(s, r) }
        val noHead = not(w.heads.get(s).live) and not(faultIs("mark-applies-after-retire"))
          and (d == "create" or d == "raise" or d == "again" or d == "wait")
        if (noHead and r.has and not(r.ended)) {
          val er = ending(s, r, r.n, "m", ver)
          emit(A("fanEndsMNoHead", s, m.n), withWork(w, { ...NOWORK, has: true, s: s, op: "end", step: "copy",
            recRev: r.rev, copyRev: c.rev, rec: er, copy: copyOf(er, w.fo.term), wb: NOCOPY, msg: true, key: "notowner",
            mg: m.g, mn: m.n }), addPath(gh, "mEndNoHead"))
        } else if (noHead)
          emit(A("fanRefusesNotOwner", s, m.n), advance(answer(w, s, "mark", m.g, m.n, "not_owner")),
            addPath(markAnswerGhost(gh, s, m.g, m.n, "not_owner"), "notOwner"))
        else if (d == "stale" or d == "ended")
          emit(B("fanAnswersMark", d, s, m.n), advance(answer(w, s, "mark", m.g, m.n, d)), markAnswerGhost(gh, s, m.g, m.n, d))
        else if (d == "again")
          if (faultIs("retry-writes-second-record"))
            emit(A("fanRewritesRetry", s, m.n),
              withWork(w, { ...NOWORK, has: true, s: s, op: "raise", step: "copy",
                recRev: r.rev, copyRev: c.rev, rec: nr, copy: copyOf(nr, w.fo.term), msg: true }),
              gh)
          else if (liveHead(s, m.g)) {
            val f = if (agree(r, c)) w.fn else putCopy(w.fn, s, copyOf(r, w.fo.term))
            val x = { ...w, fn: f, fo: { ...w.fo, okRev: f.okRev } }
            emit(A("fanAnswersAgain", s, m.n), advance(answer(x, s, "mark", m.g, m.n, "applied")),
              markAnswerGhost(gh, s, m.g, m.n, "applied"))
          } else emit(A("fanAnswersNothing", s, m.n), advance(w), gh)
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
  action fanMarkGated: bool = all {
    free, w.fn.cp < w.stream.length(), w.fo.up, gated or w.fo.recon == "del" or w.fo.recon == "fwd",
    val m = w.stream[w.fn.cp]
    if (w.mkFull and now < m.at + AGE)
      emit(A("fanRefusesFullUnderGate", m.s, m.n), advance(answer(w, m.s, "mark", m.g, m.n, "refused")),
        addPath(markAnswerGhost(gh, m.s, m.g, m.n, "refused"), "refusedFullUnderGate"))
    else emit(A("fanSettlesMarkUnderGate", m.s, m.n), advance(w), gh),
  }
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
        if ((k.op == "create" or k.op == "raise") and faultIs("conflict-writes-back-and-refuses"))
          emit(B("fanRecordRefused", k.op, s, k.rec.n), withWork(w, { ...k, step: "wb" }),
            { ...gh, conflictWriteBack: true })
        else emit(B("fanRecordConflict", k.op, s, k.rec.n), withWork(w, NOWORK), gh)
      else if (w.mk.recs.get(s).rev == k.recRev and w.mkFull)
        if (isEndOp(k)) emit(A("fanEndRefusedFull", s, k.rec.n), withWork(w, NOWORK), addPath(gh, "endRefusedFull"))
        else emit(B("fanRefusedFull", k.op, s, k.rec.n), withWork(w, { ...k, step: "wb" }), gh)
      else
        emit(B("fanWritesRecord", k.op, s, k.rec.n), withWork({ ...w, mk: putRec(w.mk, s, k.rec) }, { ...k, step: "answer" }),
          { ...gh, versionLowered: gh.versionLowered or (rec(s).has and k.rec.ver <= rec(s).ver),
            retryRewrote: gh.retryRewrote or
              (not(k.rec.ended) and rec(s).has and not(rec(s).ended) and rec(s).g == k.rec.g and rec(s).n == k.rec.n),
            realEnded: if (k.rec.ended) gh.realEnded.set(s, gh.realEnded.get(s).union(Set((k.rec.g, k.rec.n)))) else gh.realEnded })
    }
  }
  action fanWriteBack: bool = {
    val k = w.fo.work
    val s = k.s
    all {
      w.fo.up, k.has, k.step == "wb",
      if (copyOk(w.fn, s, k.copyRev, w.fo.okRev)) {
        val wb = if (k.op == "create" and faultIs("writeback-tombstone-of-refused-create"))
                   tombOf(k.rec, k.rec.ver + 1, w.fo.term, now)
                 else if (k.op == "raise" and rec(s).rev != k.recRev)
                   raiseBack(rec(s), { ...NOCOPY, heldEnd: k.copy.heldEnd }, w.fo.term)
                 else k.wb
        val f = putCopy(w.fn, s, wb)
        val x = { ...w, fn: f, fo: { ...w.fo, okRev: f.okRev, work: NOWORK,
                                     pendv: if (k.op == "fence") w.fo.pendv.set(s, NOPEND) else w.fo.pendv } }
        emit(B("fanWritesBack", k.op, s, k.rec.n), if (k.msg) advance(answer(x, s, "mark", k.rec.g, k.rec.n, "refused")) else x,
          addPath(markAnswerGhost(gh, s, k.rec.g, k.rec.n, if (k.msg) "refused" else ""), "refusedWriteBack"))
      } else emit(A("fanWriteBackRefused", s, k.rec.n), withWork(w, NOWORK), gh)
    }
  }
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
  action fanCopyFromRecord(s: str): bool = all {
    free, canAct(s), recordNewer(s), not(w.fo.pendv.get(s).has),
    copyOk(w.fn, s, cpy(s).rev, w.fo.okRev),
    val f = if (faultIs("core-leaves-record-without-copy")) w.fn else putCopy(w.fn, s, copyOf(rec(s), w.fo.term))
    emit(A("fanCopiesFromRecord", s, rec(s).n), { ...w, fn: f, fo: { ...w.fo, okRev: f.okRev } }, addPath(gh, "copyFromRecord")),
  }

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
        val kind = if (ownKey(s).has and ownKey(s).g == pv.g and ownKey(s).n == pv.n) "a"
          else if (faultIs("fence-ends-with-live-head")) "m"
          else if (faultIs("fence-applies-without-head") or liveHead(s, pv.g)) "" else "m"
        val nr0 = { ...NOREC, has: true, g: pv.g, n: pv.n,
                    ver: imax(r.ver, c.ver) + 1, term: w.fo.term, priorEnds: keptEnds(s, r) }
        val nr = if (kind == "") nr0 else ending(s, nr0, pv.n, kind, nr0.ver)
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
          val nr = ending(s, r, k.n, kind, imax(r.ver, c.ver) + 1)
          emit(B("fanAppliesEnd", kind, s, k.n), withWork(w, { ...NOWORK, has: true, s: s, op: "end", step: "copy",
            recRev: r.rev, copyRev: c.rev, rec: nr, copy: copyOf(nr, w.fo.term), wb: NOCOPY, key: key }), gh)
        } else emit(B("fanAnswersEnd", res, s, k.n), answerKey(w, s, key, res), gh)
      },
    }
  }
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
  action fanRetire(s: str): bool = {
    val r = rec(s)
    val c = cpy(s)
    all {
      free, canAct(s), not(w.heads.get(s).live), r.has, not(r.ended), not(w.fo.pendv.get(s).has), not(recordNewer(s)),
      val nr = ending(s, r, r.n, if (w.moved.contains(s)) "m" else "c", imax(r.ver, c.ver) + 1)
      emit(B("fanRetires", nr.kind, s, r.n), withWork(w, { ...NOWORK, has: true, s: s, op: "end", step: "copy",
        recRev: r.rev, copyRev: c.rev, rec: nr, copy: copyOf(nr, w.fo.term), wb: NOCOPY, key: "" }), gh),
    }
  }
  action fanEndKeyGoes(s: str, key: str): bool = {
    val k = if (key == "op") opKey(s) else ownKey(s)
    all {
      canAct(s), k.has, k.ans >= 0, now >= k.ans + KEEP,
      emit(B("fanDeletesEndKey", key, s, k.n),
        if (key == "op") { ...w, en: { ...w.en, op: w.en.op.set(s, NOEND) } } else { ...w, en: { ...w.en, own: w.en.own.set(s, NOEND) } }, gh),
    }
  }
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
  action fanTombGoes(s: str): bool = {
    val c = cpy(s)
    all {
      free, canAct(s), c.key == "tomb", now >= c.delAt + KEEP, copyOk(w.fn, s, c.rev, w.fo.okRev),
      val f = putCopy(w.fn, s, if (c.pend.has) { ...NOCOPY, key: "pend", pend: c.pend } else NOCOPY)
      emit(A("fanPurgesTombstone", s, c.n), { ...w, fn: { ...f, copies: if (c.pend.has) f.copies else f.copies.set(s, NOCOPY) },
        fo: { ...w.fo, okRev: f.okRev } }, addPath(gh, "tombstoneGone")),
    }
  }

  pure def inFlight(x: World): Set[Flight] = {
    val k = x.fo.work
    if (k.has and k.step == "rec" and k.op != "delete")
      x.flights.union(Set({ kind: "rec", s: k.s, rec: k.rec, copy: NOCOPY, expRev: k.recRev, okRev: 0, storeId: x.mk.id }))
    else if (k.has and k.step == "copy")
      x.flights.union(Set({ kind: "copy", s: k.s, rec: k.rec, copy: k.copy, expRev: k.copyRev, okRev: x.fo.okRev, storeId: x.fn.id }))
    else x.flights
  }
  pure def started(x: World, okRev: int, term: int): FanOut =
    { up: true, okRev: okRev, term: term, work: NOWORK, recon: if (gatedIn(x)) "del" else "plain", settled: Set(),
      listed: gatedIn(x), pendv: SESSIONS.mapBy(s => NOPEND) }
  action fanStops: bool = all {
    w.fo.up,
    emitD(A("fanoutStops", "", 0), { ...w, flights: inFlight(w), fo: { ...w.fo, up: false, work: NOWORK, pendv: SESSIONS.mapBy(s => NOPEND) } }, gh),
  }
  action fanStarts: bool = all {
    not(w.fo.up),
    val f = { ...w.fn, seq: w.fn.seq + 1, okRev: w.fn.seq + 1, ctr: w.fn.ctr + 1 }
    emit(A("fanoutStarts", "", 0), { ...w, fn: f, fo: started({ ...w, fn: f }, f.okRev, f.id * 100 + f.ctr) }, gh),
  }
  action takeover: bool = all {
    val blocked = faultIs("takeover-waits-on-mark-write") and
      (w.fo.work.has or w.endWrites != Set() or w.fo.recon != "")
    val f = { ...w.fn, seq: w.fn.seq + 1, okRev: w.fn.seq + 1, ctr: w.fn.ctr + 1 }
    emitD(A("takeover", "", f.ctr),
      if (blocked) w else
        { ...w, fn: f, flights: inFlight(w), fo: started({ ...w, fn: f }, f.okRev, f.id * 100 + f.ctr) },
      { ...gh, takeoverBlocked: gh.takeoverBlocked or blocked }),
  }
  def flightOk(fl: Flight): bool =
    if (fl.kind == "rec") fl.storeId == w.mk.id and recOk(w.mk, fl.s, fl.expRev, fl.rec) and not(w.mkFull)
    else copyOk(w.fn, fl.s, fl.expRev, fl.okRev)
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
  action flightLost(fl: Flight): bool = all {
    emit(A("deposedWriteLost", fl.s, fl.rec.n), { ...w, flights: w.flights.exclude(Set(fl)) },
      { ...gh, acrossRestore: gh.acrossRestore.exclude(Set(fl)) }),
  }

  action fanSeesNewIdentity: bool = all {
    w.fo.up, free, gated, w.fo.recon != "del", w.fo.recon != "fwd",
    emit(A("fanSeesNewIdentity", "", 0), { ...w, fo: { ...w.fo, recon: "del", settled: Set(), listed: true } }, gh),
  }
  action reconLists: bool = all {
    w.fo.up, w.fo.recon == "plain", not(w.fo.listed),
    emit(A("reconListsCopies", "", 0), { ...w, fo: { ...w.fo, listed: true } }, gh),
  }
  def branch(r: MarkRec, c: Copy, mc: bool, fc: bool, plain: bool, t: int): str =
    if (c.pend.has)
      if (r.has and r.g == c.pend.g and r.n >= c.pend.n) "pendcopy" else "again"
    else if (r.has and (c.key == "live" or c.key == "tomb"))
      if (c.ver > r.ver)
        if (c.key == "tomb")
          (if (faultIs("reconcile-without-tombstone")) "copy"
           else if (fc and not(mc) and not(plain) and not(faultIs("fanout-alone-tombstone-deletes"))) "copy" else "delete")
        else if ((c.ended and not(r.ended)) or endAhead(r, c)) "forward"
        else if ((mc or faultIs("fanout-alone-writes-raise-forward")) and not(plain)) "forward"
        else if (plain and c.term == t) ""
        else "back"
      else if (r.ver > c.ver) "copy"
      else if (agree(r, c)) ""
      else if (c.term > r.term) (if (c.key == "tomb") (if (fc and not(mc) and not(plain)) "copy" else "delete") else "forward")
      else "copy"
    else if (c.key == "live")
      if (plain and c.term == t and not(c.ended)) ""
      else if (plain or (fc and not(mc) and not(faultIs("missing-record-forward-whatever-changed"))))
        (if (c.hasPrior) "back" else "tomb")
      else "forward"
    else if (r.has)
      if (mc and not(fc) and not(plain)) "delete"
      else if (faultIs("reconcile-leaves-record-without-copy")) "" else "copy"
    else ""
  action reconSettle(s: str): bool = {
    val r = rec(s)
    val c = cpy(s)
    val plain = w.fo.recon == "plain"
    val b = branch(r, c, marksChanged, fanoutChanged, plain, w.fo.term)
    val pass = if (b == "delete") "del" else "fwd"
    all {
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
  action reconNextPass: bool = all {
    w.fo.up, free, w.fo.recon == "del", w.fo.settled == SESSIONS,
    emit(A("reconForwardPass", "", 0), { ...w, fo: { ...w.fo, recon: "fwd", settled: Set() } }, gh),
  }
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
  action fanSeesNewEnds: bool = all {
    w.fo.up, w.en.id != w.fn.endsSeen,
    emit(A("fanSeesNewEnds", "", w.en.id), { ...w, fn: { ...w.fn, endsSeen: w.en.id },
      ow: w.ow.keys().mapBy(s => { ...own(s), wake: true }) }, addPath(gh, "endsWakeStored")),
  }

  action rsClaims(s: str): bool = all {
    w.heads.get(s).live, not(w.rs.claims.get(s).has),
    emit(A("rsClaims", s, w.heads.get(s).g), { ...w, rs: { ...w.rs, claims: w.rs.claims.set(s, { has: true, g: w.heads.get(s).g, n: 0 }) } }, gh),
  }
  action rsDecides(s: str): bool = {
    val r = rec(s)
    val c = w.rs.claims.get(s)
    val release = (r.has and r.ended and r.g == c.g) or not(r.has)
      or (faultIs("claims-end-by-n-alone") and w.rs.seenEnd.get(s).has and w.rs.seenEnd.get(s).n == r.n)
    all {
      marksCurrent, c.has,
      emit(A(if (release) "rsReleasesClaims" else "rsKeepsClaims", s, c.g),
        { ...w, rs: { ...w.rs, claims: if (release) w.rs.claims.set(s, NOCLAIM) else w.rs.claims,
                                seenEnd: if (r.has and r.ended) w.rs.seenEnd.set(s, { has: true, g: r.g, n: r.n }) else w.rs.seenEnd } },
        { ...(if (release) addPath(gh, if (c.g > 1) "otherBindingReleased" else "claimsReleased") else gh),
          releasedWhileStanding: gh.releasedWhileStanding or (release and r.has and not(r.ended) and r.g == c.g) }),
    }
  }

  action tick: bool = all {
    now < MAX_TIME,
    w' = w, gh' = { ...gh, order: gh.order + 1 }, act' = A("tick", "", now + 1), bk' = bk, qp' = qp, now' = now + 1, budget' = budget,
  }
  action takeBackup: bool = all {
    not(bk.has),
    w' = w, gh' = { ...gh, order: gh.order + 1 }, act' = A("takeBackup", "", now),
    bk' = { has: true, at: now, order: gh.order + 1, mk: w.mk, fn: w.fn, en: w.en },
    qp' = qp, now' = now, budget' = budget,
  }
  action quorumPoint(marks: bool): bool = all {
    if (marks) not(qp.hasMk) else not(qp.hasFn),
    w' = w, gh' = { ...gh, order: gh.order + 1 }, act' = A("quorumPoint", if (marks) "marks" else "fanout", now), bk' = bk,
    qp' = if (marks) { ...qp, hasMk: true, mk: w.mk } else { ...qp, hasFn: true, fn: w.fn },
    now' = now, budget' = budget,
  }
  action fills: bool = all { not(w.mkFull), emitD(A("marksBucketFull", "", 0), { ...w, mkFull: true }, gh) }
  action roomFrees: bool = all { w.mkFull, emit(A("marksBucketHasRoom", "", 0), { ...w, mkFull: false }, gh) }
  pure def stopped(x: World): World =
    { ...x, flights: inFlight(x), fo: { ...x.fo, up: false, work: NOWORK, pendv: SESSIONS.mapBy(s => NOPEND) } }
  def acrossFanout(x: World): Set[Flight] = x.flights.filter(f => f.kind == "copy")
  def deletedRec(s: str, r: MarkRec): bool = r.has and gh.deleted.get(s).exists(d => d._1 == r.g and r.n <= d._2)
  action repairMarks: bool = all {
    bk.has, now <= bk.at + AGE,
    val x = stopped(w)
    emitD(A("repairMarks", "", x.ids + 1), { ...x, mk: restoredMarks({ ...bk.mk, id: x.ids + 1 }), ids: x.ids + 1 },
      { ...addPath(gh, "marksRepaired"), copyLost: gh.copyLost.union(SESSIONS.filter(s =>
          deletedRec(s, bk.mk.recs.get(s)) and not(w.fn.copies.get(s).key == "tomb" and w.fn.copies.get(s).g == bk.mk.recs.get(s).g
                                                and bk.mk.recs.get(s).n <= w.fn.copies.get(s).n))) }),
  }
  action emptyMarks: bool = all {
    val x = stopped(w)
    emitD(A("emptyMarks", "", x.ids + 1),
      { ...x, mk: { recs: SESSIONS.mapBy(s => NOREC), prev: SESSIONS.mapBy(s => NOREC), fidSeen: 0, fidMid: 0, seq: 0,
                    id: x.ids + 1 },
        ids: x.ids + 1 }, gh),
  }
  action repairFanout: bool = all {
    bk.has,
    val x = stopped(w)
    emitD(A("repairFanout", "", x.ids + 1), { ...x, fn: { ...bk.fn, id: x.ids + 1 }, ids: x.ids + 1 },
      { ...addPath(gh, "fanoutRepaired"), acrossRestore: gh.acrossRestore.union(acrossFanout(x)),
        copyLost: gh.copyLost.union(SESSIONS.filter(s =>
          bk.fn.copies.get(s) != w.fn.copies.get(s)
          and (deletedRec(s, w.mk.recs.get(s))
               or (not(faultIs("repair-inside-reconcile-unexempt")) and
                   w.fn.recMid != w.mk.id and deletedRec(s, bk.mk.recs.get(s)) and not(w.mk.recs.get(s).has))))) }),
  }
  action forcedRecovery(marks: bool, fanout: bool): bool = all {
    marks or fanout, not(marks) or qp.hasMk, not(fanout) or qp.hasFn,
    val x = stopped(w)
    val m2 = if (marks) restoredMarks({ ...qp.mk, id: x.ids + 1 }) else x.mk
    val f2 = if (fanout) { ...qp.fn, id: x.ids + (if (marks) 2 else 1) } else x.fn
    emitD(A("forcedRecovery", if (marks and fanout) "both" else if (marks) "marks" else "fanout", 0),
      { ...x, mk: m2, fn: f2, ids: x.ids + (if (marks and fanout) 2 else 1) },
      { ...gh, acrossRestore: if (fanout) gh.acrossRestore.union(acrossFanout(x)) else gh.acrossRestore,
        copyLost: if (fanout) gh.copyLost.union(SESSIONS.filter(s => qp.fn.copies.get(s) != x.fn.copies.get(s))) else gh.copyLost }),
  }
  action wholeRestore: bool = all {
    bk.has,
    val x = stopped(w)
    emitD(A("wholeRestore", "", x.ids + 1),
      { ...x, mk: restoredMarks({ ...bk.mk, id: x.ids + 1 }), fn: { ...bk.fn, id: x.ids + 2 }, en: { ...bk.en, id: x.ids + 3 }, ids: x.ids + 3 },
      { ...gh, copyLost: SESSIONS, acrossRestore: gh.acrossRestore.union(acrossFanout(x)) }),
  }
  action restoreEnds: bool = all {
    bk.has,
    emitD(A("restoreEnds", "", w.ids + 1), { ...w, en: { ...bk.en, id: w.ids + 1 }, ids: w.ids + 1 }, gh),
  }

  action postRestoreOverwrite(s: str): bool = all {
    faultIs("restore-same-n-overwrite"), marksCurrent, rec(s).has, not(rec(s).ended),
    gh.allowedId.get(s) == rec(s).writeId, gh.allowedRetire.get(s) == gh.retireOrder.get(s),
    emit(A("postRestoreOverwrite", s, rec(s).n), { ...w, mk: putRec(w.mk, s, rec(s)) }, gh),
  }

  action flowBatchBound: bool = all {
    w.flow.source > w.flow.checkpoint, w.flow.elapsed < 2,
    val elapsed = w.flow.elapsed + 1
    emit(A("flowBatchBound", "", elapsed),
      { ...w, flow: { ...w.flow, elapsed: elapsed,
        checkpoint: if (elapsed == 2) w.flow.source else w.flow.checkpoint } }, gh),
  }
  action copyMail: bool = all {
    w.fo.up,
    val blocked = faultIs("copy-waits-on-refused-write") and w.flow.outcome == "refused"
    emit(A("copyMail", "", 0),
      { ...w, flow: { ...w.flow, copy: w.flow.copy + (if (blocked) 0 else 1) } },
      { ...gh, copyBlocked: gh.copyBlocked or blocked }),
  }
  action endStoreStarts(s: str): bool = all {
    own(s).n > 0, not(w.endWrites.contains((s, own(s).g, own(s).n))),
    emit(A("endStoreStarts", s, own(s).n),
      { ...w, endWrites: w.endWrites.union(Set((s, own(s).g, own(s).n))) }, gh),
  }
  action endStoreAnswers(s: str): bool = all {
    w.endWrites.exists(e => e._1 == s),
    nondet e = w.endWrites.filter(e => e._1 == s).oneOf()
    emit(A("endStoreAnswers", s, e._3),
      putOwnEnd({ ...w, endWrites: w.endWrites.exclude(Set(e)) }, s, e._2, e._3, now, "a"), gh),
  }

  action fanWork: bool = any { fanCopy, fanRecord, fanWriteBack, fanAnswer, fanMark, fanMarkGated }
  action step: bool = {
    nondet s = SESSIONS.oneOf()
    nondet key = Set("own", "op").oneOf()
    nondet fm = Set(true, false).oneOf()
    nondet ff = Set(true, false).oneOf()
    any {
      any {
        ownerSuspend(s), ownerRetry(s), ownerEnd(s), ownerDeletes(s), ownerRepublish(s, ff), operatorEnd(s), headRetires(s),
        moveBack(s), sessionReturns(s), retireArrives(s), retireLands(s), retireAnswersDone(s),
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
      any {
        rsClaims(s), rsDecides(s),
        all {
          rec(s).has,
          nondet e = rec(s).priorEnds.union(if (rec(s).ended) Set(observedEnd(s, rec(s))) else Set()).oneOf()
          replayEnd(e),
        },
        flowBatchBound, copyMail, endStoreStarts(s), endStoreAnswers(s), postRestoreOverwrite(s),
      },
      any {
        tick, fanStops, takeover, takeBackup, quorumPoint(fm), fills, roomFrees, repairMarks, emptyMarks, repairFanout,
        forcedRecovery(fm, ff), wholeRestore, restoreEnds,
      },
    }
  }

  def readOwed(s: str): bool =
    w.stream.indices().exists(i => i >= w.fn.cp and w.stream[i].s == s)
    or (ownKey(s).has and ownKey(s).ans < 0) or (opKey(s).has and opKey(s).ans < 0)
    or w.lane.exists(a => a.s == s)
  def quiet(s: str): bool =
    w.fo.up and marksCurrent and w.fo.recon == "" and not(w.fo.work.has and w.fo.work.s == s)
    and not(w.flights.exists(f => f.s == s)) and not(w.fo.pendv.get(s).has) and not(cpy(s).pend.has)
    and not(endAhead(rec(s), cpy(s)))
    and not(recordNewer(s) and readOwed(s))
    and not(cpy(s).heldEnd.has)
  val settledAgree = SESSIONS.forall(s => quiet(s) implies agree(rec(s), cpy(s)))
  val appliedOnlyLive = not(gh.appliedAfterAbandon) and not(gh.appliedNoHead)
  val endedIsTrue = not(gh.endedUntrue)
  val believedMarkStands = SESSIONS.forall(s =>
    (believed(s) and marksCurrent and not(own(s).wake) and w.heads.get(s).live) implies
      (rec(s).has and rec(s).g == own(s).g and rec(s).n == own(s).n and (not(rec(s).ended) or rec(s).kind == "b")))
  val clearedEndHolds = SESSIONS.forall(s =>
    (own(s).intent == "end" and not(own(s).held) and not(own(s).wake) and marksCurrent) implies
      not(rec(s).has and rec(s).g == own(s).g and rec(s).n <= own(s).n and not(rec(s).ended)))
  val refusedNeverStands = gh.refused.forall(x => {
    val r = w.mk.recs.get(x._1)
    val k = w.en.own.get(x._1)
    gh.refusedExempt.contains(x) or not(marksCurrent) or not(r.has and r.g == x._2 and r.n == x._3 and not(r.ended))
      or (k.has and k.g == x._2 and k.n == x._3 and k.ans < 0)
      or w.lane.exists(a => a.s == x._1 and a.what == "mark" and a.res == "refused" and a.g == x._2 and a.n == x._3)
      or not(liveHead(x._1, x._2))
      or (own(x._1).intent == "end" and own(x._1).g == x._2 and own(x._1).n == x._3)
  })
  val tombstoneHolds = SESSIONS.forall(s =>
    (marksCurrent and rec(s).has and not(gh.copyLost.contains(s))) implies
      not(gh.deleted.get(s).exists(d => d._1 == rec(s).g and rec(s).n <= d._2)))
  val claimsKeptWhileStanding = not(gh.releasedWhileStanding)
  val recordAfterKey = not(gh.recordBeforeKey)
  val versionRises = not(gh.versionLowered)
  val noDeposedCopy = not(gh.deposedCopy)
  val caseMOnlyWithoutHead = not(gh.mEndWithHead)
  val refusedNotForward = not(gh.refusedForward)
  val priorKeepsTombstone = not(gh.priorDropped)
  val retryAppliesOnce = not(gh.retryRewrote)
  val conflictIsReread = not(gh.conflictWriteBack)
  val coreCopyRewritten = if (act.name == "fanCopiesFromRecord") agree(rec(act.s), cpy(act.s)) else true
  val endReplayIsIdempotent = not(gh.replayChanged) and not(gh.replayRetiredNew)
  val retiredHasNoMark = SESSIONS.forall(s =>
    (w.retireDone.contains(s) and marksCurrent) implies
      not(rec(s).has and not(rec(s).ended) and
        not(gh.allowedId.get(s) == rec(s).writeId and gh.allowedRetire.get(s) == gh.retireOrder.get(s))))
  val copyNeverWaits = not(gh.copyBlocked) and not(gh.takeoverBlocked)
  val checkpointReleased = (w.flow.outcome != "" or w.flow.elapsed >= 2) implies w.flow.checkpoint >= w.flow.source
  val allInvariants = settledAgree and appliedOnlyLive and endedIsTrue and believedMarkStands and clearedEndHolds
    and refusedNeverStands and tombstoneHolds and claimsKeptWhileStanding and recordAfterKey and versionRises
    and noDeposedCopy and caseMOnlyWithoutHead and refusedNotForward and priorKeepsTombstone
    and retryAppliesOnce and conflictIsReread and endReplayIsIdempotent and retiredHasNoMark
    and copyNeverWaits and checkpointReleased and coreCopyRewritten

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
