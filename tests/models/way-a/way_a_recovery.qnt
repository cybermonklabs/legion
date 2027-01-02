// -*- mode: Bluespec; -*-
// Module wayARecovery: a recovery of the log with lists and marks ("a number counts only together with the log's
// identity"). Two sessions: U, unmarked, whose copies the slice makes, and M, marked (behind), whose copies the pass
// makes from its mark's owed position. Topic T, and each session's direct name as a topic (dU, dM). The log before the
// recovery (identity 1):
//   1 direct mail to U                      5 U's list {T, dU}
//   2 M's list {T, dM}: the stay's first    6 M's list {dM}
//     list, counting from the move's start  7 U's list {dU}
//     (0)                                   8 M's renewal of list 6, counting from its first writing (6)
//   3 U's list {dU}: a new session's first list, counting from its first direct mail (1)
//   4 a T message
// U's row names 7 and 5, M's names 8 and 6, and M's mark owes from 8 with list 8. Fan-out had copied 1 to U and 4 to M.
// The recovery gives the log identity 2 and keeps entries 1 to THROUGH (6): 7 and 8 are lost, and the numbers from 7
// are given again. The mailboxes lose every copy above the resume point R (3), which lies below U's two list changes (5
// and 7). Then: the place write at R, after which the slice notes U if its row names an entry above the place, and
// before it routes the message at p resolves U's list at p, while the followers answer `withheld` for U; the pass
// copies M's mail from the mark's effective owed position (the stored one where the ancestry rule holds and it lies at
// or below R, else R); a T message can come at a reused number; the read service writes back each session's newest lost
// entry, in the order of their first writings; one takeover after the place write drops what the owner held in memory
// and reads the rows and the mark again. The position rule: the list at p is the newest applicable entry, among the
// row's two entries (and the mark's list, for the pass) and the session's entries that stand in the log, whose counting
// position is at or below p. An entry under identity 1 applies only through the ancestry bound, its number at or below
// THROUGH. A renewal counts from its first writing, and a written-back list from its new number, since the library
// sends it again with first_write; the stay's first list counts from the move's start, a new session's first list from
// its first direct mail, for direct mail alone, any other entry from its own number. A message's ghost `to` names the sessions whose list at
// its place follows its topic, by the rule on the entries that stand in the log when it is written. A second start
// (`initAged`) has the log begin at 2, after U's list first written at 1 has ended by age, with U's renewal of it at 3
// and a T message at 2 between them; no recovery follows it. Not modelled: other topics and sessions, the mark's
// rewrite by the pass, ageing as a step. Faults: RC1 "plain-number" lets an identity-1 entry apply by its plain number;
// RC2 "eager-cap-list" has the recovery's cap write the mark's stored list with the owed position, as if current; RC3
// "answer-from-unresolved-list" has the followers answer with the row's list while U's list is unresolved; RC4
// "renewal-by-own-number" counts a renewal from its own number instead of its first writing; RC5
// "union-of-candidate-lists" takes the topics of every list that applies, whatever its counting position; RC6
// "literal-old-mark-position" starts the pass at the mark's stored owed position, untranslated.
module wayARecovery {
  import waFault.* from "./way_a_fault"

  pure val THROUGH = 6
  pure val R = 3
  // `ren`: a renewal (written again for its age), also when it is written back.
  type Ent = { kind: str, sess: str, tps: Set[str], lid: int, cnt: int, first: int, ren: bool, to: Set[str] }
  // A list entry as a row, the mark or the owner's memory names it: its own number and identity, its counting
  // position, its first writing and its topics.
  type Ref = { num: int, lid: int, cnt: int, first: int, ren: bool, tps: Set[str] }
  type Row = { newest: Ref, prev: Ref }
  type MarkM = { owed: int, olid: int, lst: Ref }
  type RS = {
    log: int -> Ent, lo: int, last: int, lid: int, recovered: bool, // `lo`: the log's first number
    prep: bool,                   // the recovery's place write is still to come
    rows: str -> Row, mark: MarkM,
    mbox: str -> Set[(int, int)], // (identity, number) of each copy's message
    sl: int,                      // the slice's place
    noted: Set[str],              // sessions whose list the slice resolves before each message
    heldAt: str -> int,           // the place at which the owner holds the session's resolved list (0: none)
    pp: int,                      // the pass's place for M
    pubs: int, wb: bool, tk: int,
    ans: (str, str, bool),        // the followers' last answer: session, answer, whether its list was unresolved
    picks: Set[(int, Ref)],       // ghost: each list that a reader took, with the log's identity then
  }
  var x: RS

  pure val NOREF: Ref = { num: 0, lid: 0, cnt: 0, first: 0, ren: false, tps: Set() }
  pure def lent(s: str, tps: Set[str], cnt: int, first: int): Ent =
    { kind: "list", sess: s, tps: tps, lid: 1, cnt: cnt, first: first, ren: false, to: Set() }
  pure def ment(tp: str, p: int, owed: Set[str]): Ent =
    { kind: "msg", sess: "", tps: Set(tp), lid: 1, cnt: p, first: p, ren: false, to: owed }
  pure val LOG0: int -> Ent = Map(
    1 -> ment("dU", 1, Set("U")), 2 -> lent("M", Set("T", "dM"), 0, 2), 3 -> lent("U", Set("dU"), 1, 3),
    4 -> ment("T", 4, Set("M")), 5 -> lent("U", Set("T", "dU"), 5, 5), 6 -> lent("M", Set("dM"), 6, 6),
    7 -> lent("U", Set("dU"), 7, 7), 8 -> { ...lent("M", Set("dM"), 6, 6), ren: true })
  pure val LOGAGED: int -> Ent = Map(
    2 -> ment("T", 2, Set("U")), 3 -> { ...lent("U", Set("T", "dU"), 1, 1), ren: true }, 4 -> lent("M", Set("dM"), 4, 4))
  pure def refIn(l: int -> Ent, p: int): Ref =
    { num: p, lid: l.get(p).lid, cnt: l.get(p).cnt, first: l.get(p).first, ren: l.get(p).ren, tps: l.get(p).tps }
  pure def ord(r: Ref): int = r.lid * 100 + r.num
  pure def ancestry(r: Ref, cur: int): bool = r.lid == cur or (r.lid == 1 and r.num <= THROUGH)
  pure def standingIn(l: int -> Ent, lo: int, n: int, s: str): Set[Ref] =
    lo.to(n).filter(p => l.get(p).kind == "list" and l.get(p).sess == s).map(p => refIn(l, p))
  pure def newestOf(rs: Set[Ref]): Ref = rs.fold(NOREF, (a, r) => if (ord(r) > ord(a)) r else a)
  // The ghost's rule, on the entries that stand in the log alone.
  pure def owedSet(l: int -> Ent, lo: int, n: int, tp: str, p: int): Set[str] =
    Set("U", "M").filter(s => newestOf(standingIn(l, lo, n, s).filter(r => r.cnt <= p)).tps.contains(tp))
  pure def applies(y: RS, r: Ref): bool = r.num > 0 and (ancestry(r, y.lid) or FAULT == "plain-number")
  pure def candidates(y: RS, s: str): Set[Ref] =
    Set(y.rows.get(s).newest, y.rows.get(s).prev).union(if (s == "M") Set(y.mark.lst) else Set())
  pure def countsFrom(r: Ref): int = if (r.ren and FAULT == "renewal-by-own-number") r.num else r.cnt
  pure def listAt(y: RS, s: str, p: int): Ref =
    val rs = candidates(y, s).union(standingIn(y.log, y.lo, y.last, s)).filter(r => applies(y, r))
    val r = newestOf(rs.filter(q => countsFrom(q) <= p))
    if (FAULT == "union-of-candidate-lists") { ...r, tps: rs.fold(Set(), (a, q) => a.union(q.tps)) } else r
  pure def effOwed(m: MarkM, cur: int): int =
    if (FAULT == "literal-old-mark-position") m.owed
    else if (ancestry({ ...NOREF, num: m.owed, lid: m.olid }, cur) and m.owed <= R) m.owed else R
  pure def notedOf(y: RS): Set[str] =
    val r = y.rows.get("U").newest
    if ((r.lid < y.lid and r.num > R) or (r.lid == y.lid and r.num > y.sl)) Set("U") else Set()
  pure def wbOne(y: RS, s: str): RS =
    val r = y.rows.get(s).newest
    val n = y.last + 1
    { ...y, last: n, log: y.log.put(n, { kind: "list", sess: s, tps: r.tps, lid: y.lid, first: r.first, ren: r.ren,
      cnt: n, to: Set() }) }

  action initMain = x' = {
    log: LOG0, lo: 1, last: 8, lid: 1, recovered: false, prep: false,
    rows: Map("U" -> { newest: refIn(LOG0, 7), prev: refIn(LOG0, 5) }, "M" -> { newest: refIn(LOG0, 8), prev: refIn(LOG0, 6) }),
    mark: { owed: 8, olid: 1, lst: refIn(LOG0, 8) },
    mbox: Map("U" -> Set((1, 1)), "M" -> Set((1, 4))), sl: 8, noted: Set(), heldAt: Map("U" -> 0, "M" -> 0), pp: 8,
    pubs: 0, wb: false, tk: 0, ans: ("", "none", false), picks: Set(),
  }
  action initAged = x' = {
    log: LOGAGED, lo: 2, last: 4, lid: 1, recovered: false, prep: false,
    rows: Map("U" -> { newest: refIn(LOGAGED, 3), prev: NOREF }, "M" -> { newest: refIn(LOGAGED, 4), prev: NOREF }),
    mark: { owed: 4, olid: 1, lst: refIn(LOGAGED, 4) },
    mbox: Map("U" -> Set(), "M" -> Set()), sl: 1, noted: Set(), heldAt: Map("U" -> 0, "M" -> 0), pp: 4,
    pubs: 0, wb: false, tk: 0, ans: ("", "none", false), picks: Set(),
  }
  action init = any { initMain, initAged }
  action recover: bool =
    val eager = FAULT == "eager-cap-list"
    all {
      not(x.recovered), x.lo == 1,
      x' = { ...x, recovered: true, prep: true, lid: 2, log: x.lo.to(THROUGH).mapBy(p => x.log.get(p)), last: THROUGH,
        mbox: x.mbox.keys().mapBy(s => x.mbox.get(s).filter(c => c._2 <= R)),
        mark: if (eager) { owed: R, olid: 2, lst: { ...x.mark.lst, lid: 2, cnt: 0 } } else x.mark,
        pp: if (eager) R else effOwed(x.mark, 2), noted: Set(), heldAt: Map("U" -> 0, "M" -> 0) },
    }
  action placeWrite: bool = all { x.prep, x' = { ...x, prep: false, sl: R, noted: notedOf({ ...x, sl: R }) } }
  action takeover: bool = all {
    x.recovered, not(x.prep), x.tk < 1,
    x' = { ...x, tk: x.tk + 1, noted: notedOf(x), heldAt: Map("U" -> 0, "M" -> 0), pp: effOwed(x.mark, x.lid) },
  }
  action publish: bool =
    val n = x.last + 1
    all {
      x.recovered, x.pubs < 1,
      x' = { ...x, pubs: x.pubs + 1, last: n,
        log: x.log.put(n, { ...ment("T", n, owedSet(x.log, x.lo, x.last, "T", n)), lid: x.lid }) },
    }
  action writeBack: bool =
    val lost = Set("M", "U").filter(s => x.rows.get(s).newest.lid < x.lid and x.rows.get(s).newest.num > THROUGH)
    val order = if (x.rows.get("M").newest.first <= x.rows.get("U").newest.first) ["M", "U"] else ["U", "M"]
    all { x.recovered, not(x.wb), x' = order.select(s => lost.contains(s)).foldl({ ...x, wb: true }, (y, s) => wbOne(y, s)) }
  action resolve: bool =
    val q = x.sl + 1
    all {
      x.recovered, not(x.prep), q <= x.last, x.noted.contains("U"), x.heldAt.get("U") != q,
      x' = { ...x, heldAt: x.heldAt.set("U", q), picks: x.picks.union(Set((x.lid, listAt(x, "U", q)))) },
    }
  action sliceStep: bool =
    val q = x.sl + 1
    val e = x.log.get(q)
    val r = listAt(x, "U", q)
    val passes = e.kind == "list" and e.sess == "U" and ord(refIn(x.log, q)) > ord(x.rows.get("U").newest)
    all {
      not(x.prep), q <= x.last, not(x.noted.contains("U")) or x.heldAt.get("U") == q,
      x' = { ...x, sl: q,
        mbox: if (e.kind == "msg" and e.tps.subseteq(r.tps)) x.mbox.set("U", x.mbox.get("U").union(Set((e.lid, q)))) else x.mbox,
        rows: if (passes) x.rows.set("U", { newest: refIn(x.log, q), prev: x.rows.get("U").newest }) else x.rows,
        noted: if (passes) x.noted.exclude(Set("U")) else x.noted,
        picks: x.picks.union(Set((x.lid, r))) },
    }
  action passStep: bool =
    val q = x.pp + 1
    val e = x.log.get(q)
    val r = listAt(x, "M", q)
    all {
      not(x.prep), q <= x.last,
      x' = { ...x, pp: q,
        mbox: if (e.kind == "msg" and e.tps.subseteq(r.tps)) x.mbox.set("M", x.mbox.get("M").union(Set((e.lid, q)))) else x.mbox,
        picks: x.picks.union(Set((x.lid, r))) },
    }
  action answer: bool =
    val open = x.noted.contains("U") and x.heldAt.get("U") != x.sl + 1
    x' = { ...x, ans: ("U", if (open and FAULT != "answer-from-unresolved-list") "withheld" else "list", open) }
  action step = any { recover, placeWrite, takeover, publish, writeBack, resolve, sliceStep, passStep, answer }

  def passedBy(s: str): int = if (s == "M") x.pp else if (x.prep) R else x.sl
  // R1: each message reaches every mailbox that the session's list at its place requires, once its reader has
  // passed it.
  val RecOwedCopied: bool = x.lo.to(x.last).forall(p => x.log.get(p).kind != "msg" or
    x.log.get(p).to.forall(s => p > passedBy(s) or x.mbox.get(s).contains((x.log.get(p).lid, p))))
  // R1: a list applies from its own place; no copy is made that the session's list at the message's place does not
  // ask for.
  val RecNoUnaskedCopy: bool = Set("U", "M").forall(s => x.mbox.get(s).forall(c =>
    not(c._2 >= x.lo and c._2 <= x.last and x.log.get(c._2).lid == c._1 and x.log.get(c._2).kind == "msg")
      or x.log.get(c._2).to.contains(s)))
  // A number counts only together with the log's identity.
  val RecListApplies: bool = x.picks.forall(pk => pk._2.num == 0 or ancestry(pk._2, pk._1))
  // While U's list at the place is unresolved, the followers answer `withheld`.
  val RecWithheld: bool = not(x.ans._3) or x.ans._2 == "withheld"
  val recChecks: bool = RecOwedCopied and RecNoUnaskedCopy and RecListApplies and RecWithheld
}
