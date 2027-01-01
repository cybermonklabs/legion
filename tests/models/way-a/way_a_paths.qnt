// -*- mode: Bluespec; -*-
// Point 3's "A session can be behind" and point 6's "A successor follows the direct name". Copies are appended by point
// 3's rule alone (a copy of a message at or below the session's last copy is there already), which module wayA checks.
module wayAPaths {
  import waFault.* from "./way_a_fault"

  pure val PSESS = Set("a", "b", "c")
  // The chain: b replaces a, then c replaces b. c moves to this path.
  pure val PRED = Map("a" -> "", "b" -> "a", "c" -> "b")
  pure val SUCC = Map("a" -> "b", "b" -> "c", "c" -> "")
  pure val DNAME = Map("a" -> "Da", "b" -> "Db", "c" -> "Dc")
  pure val DOWNER = Map("Da" -> "a", "Db" -> "b", "Dc" -> "c")
  pure val PTOPICS = Set("T", "Da", "Db", "Dc")
  pure val PREPS = Set("r1", "r2")
  pure val PKEYS = Set("publish", "move", "list", "replace", "names", "signin", "crash", "takeover", "readOld", "end", "new")
  pure val PPROFILES = Set("behind", "chain", "fastChain", "newSession")

  // A log entry: a message; a program's list ("list"); a move to this path with the place it is owed from ("move");
  // a sign-in that replaces the session's predecessor ("replace"); predecessors' names that the read service adds
  // after its link check ("names"); a replaced session that signs in again ("signin"); the end of a session's list
  // ("end").
  type PEnt = { kind: str, topic: str, sess: str, topics: Set[str], start: int, names: Set[str] }
  type PMark = { on: bool, from: int }
  // envoy_fanout: the slice's place and each session's behind mark.
  type PBucket = { pos: int, marks: str -> PMark }
  // A replica: owner or standby; the live path's place; the read-back reader's place; the marks in memory.
  type PRep = { role: str, live: int, rb: int, marks: str -> PMark }
  type PEnv = { profile: str, budget: str -> int }

  var penv: PEnv
  var plog: int -> PEnt
  var plast: int
  // Each session's mailbox: the log places of its copies in stored order.
  var boxes: str -> List[int]
  var pb: PBucket
  var preps: str -> PRep
  // What each successor read once from its predecessor's mailbox, and whether it has read.
  var oldRead: Set[(str, int)]
  var readDone: Set[(str, str)]

  pure val NOENT: PEnt = { kind: "none", topic: "", sess: "", topics: Set(), start: -1, names: Set() }
  pure val OFF: PMark = { on: false, from: 0 }
  pure def lastOf(l: List[int]): int = l.foldl(0, (a, x) => if (x > a) x else a)

  pure def pbudgets(p: str): str -> int =
    val m =
      if (p == "behind") Map("publish" -> 4, "move" -> 1, "list" -> 1, "crash" -> 1, "takeover" -> 1)
      else if (p == "chain" or p == "fastChain")
        Map("publish" -> 4, "move" -> 1, "list" -> 1, "replace" -> 2, "names" -> 2, "signin" -> 1, "readOld" -> 3, "end" -> 1)
      // c starts here as a new session while direct mail for it waits in the log.
      else if (p == "newSession") Map("publish" -> 3, "new" -> 1, "list" -> 1, "crash" -> 1, "takeover" -> 1)
      else Map()
    PKEYS.mapBy(k => if (m.keys().contains(k)) m.get(k) else 0)

  def pallowed(k: str): bool = penv.budget.get(k) > 0
  def pspend(k: str): PEnv = { ...penv, budget: penv.budget.set(k, penv.budget.get(k) - 1) }
  def pe(q: int): PEnt = plog.get(q)
  def placesBefore(q: int): Set[int] = 1.to(q - 1).filter(p => p <= plast)
  def recOf(s: str, kind: str, q: int): Set[int] = placesBefore(q).filter(p => pe(p).kind == kind and pe(p).sess == s)
  // A list in which the program writes another session's direct name is refused whole: it counts for nobody, and the
  // session's list before it stays.
  def refusedList(p: int): bool = pe(p).kind == "list" and pe(p).topics.exists(t => t != "T" and t != DNAME.get(pe(p).sess))
  // The records of s that count at q: its list and move records before q; for the read-back, also the move record whose
  // start lies before q, since the mark holds the list that counted at the session's place. Fault S1 takes a refused
  // list; fault P1 takes it with the foreign names filtered out.
  def recsAt(s: str, q: int, back: bool): Set[int] =
    1.to(plast).filter(p => pe(p).sess == s and
      (FAULT == "unchecked-direct-name" or FAULT == "list-filtered" or not(refusedList(p))) and (
      ((pe(p).kind == "list" or pe(p).kind == "move" or pe(p).kind == "end" or pe(p).kind == "new") and p < q) or
      (back and (pe(p).kind == "move" or (pe(p).kind == "new" and pe(p).start >= 0)) and pe(p).start < q)))
  def onPath(s: str, q: int): bool = recsAt(s, q, false) != Set()

  // The program's topics of s that count at q.
  def progTopics(s: str, q: int, back: bool): Set[str] =
    val newest = recsAt(s, q, back).fold(0, (a, p) => if (p > a) p else a)
    // Before a new session's first list the read-back copies its direct mail alone.
    val ts = if (newest == 0 or (pe(newest).kind == "new" and newest >= q)) Set() else pe(newest).topics
    if (FAULT == "list-filtered") ts.filter(t => t == "T" or t == DNAME.get(s)) else ts
  // The names that the read service added for s before q, less each replaced session that signed in again since, and
  // less each name that came to s through such a session. Fault S3 keeps the names of a session that signed in again;
  // fault C1 keeps the names that came through it.
  def addedNames(s: str, q: int): Set[str] =
    val ns = recOf(s, "names", q).fold(Set(), (acc, p) => acc.union(pe(p).names))
    ns.filter(x => FAULT == "woken-name-kept" or (recOf(x, "signin", q) == Set() and
      (FAULT == "through-names-kept" or throughSessions(x, s).forall(y => recOf(y, "signin", q) == Set()))))
      .map(x => DNAME.get(x))
  // The sessions of the chain between replaced session x and its successor s, through which x's name came to s.
  pure def throughSessions(x: str, s: str): Set[str] =
    if (SUCC.get(x) == s or SUCC.get(x) == "") Set() else Set(SUCC.get(x))
  // An ended list keeps every direct name, its own and those it inherited, until a later list (another session's names)
  // takes the name. Fault S5 drops the inherited names at the end.
  def endedAt(s: str, q: int): bool =
    val rs = 1.to(plast).filter(p => p < q and pe(p).sess == s and
      (pe(p).kind == "list" or pe(p).kind == "move" or pe(p).kind == "end" or pe(p).kind == "new"))
    rs != Set() and pe(rs.fold(0, (a, p) => if (p > a) p else a)).kind == "end"
  // A later list takes x's name from s only while that list's session still holds it: a name that the read service
  // added and that went back when x signed in again was not taken.
  def takenFrom(s: str, x: str, q: int): bool =
    1.to(plast).exists(p => p < q and pe(p).kind == "names" and pe(p).sess != s and pe(p).names.contains(x)
      and addedNames(pe(p).sess, q).contains(DNAME.get(x)))
  // What fan-out copies to s at place q, on the live path or on the read-back.
  def follows(s: str, q: int, back: bool): Set[str] =
    if (recsAt(s, q, back) == Set()) Set()
    else if (endedAt(s, q))
      (if (takenFrom(s, s, q) or FAULT == "ended-drops-own") Set() else Set(DNAME.get(s)))
        .union(if (FAULT == "ended-drops-inherited") Set() else addedNames(s, q).filter(d => not(takenFrom(s, DOWNER.get(d), q))))
    else progTopics(s, q, back).union(Set(DNAME.get(s))).union(addedNames(s, q))

  // ---- Who is to get a message (ghost) ----
  // The session's own topics at q: the newest list record before q, or the move record whose start lies before q.
  // A moved session's arrears before its move record fall due once the slice's place passes that record.
  def trueRecs(s: str, q: int): Set[int] = 1.to(plast).filter(p => pe(p).sess == s and not(refusedList(p)) and
    ((pe(p).kind == "list" and p < q) or (pe(p).kind == "end" and p < q) or (pe(p).kind == "new" and p < q) or
      (pe(p).kind == "move" and pe(p).start < q and (p < q or p <= pb.pos))))
  // A new session gets the direct mail that waits for it, due once the slice's place passes its first list.
  def newWaits(s: str, q: int): bool = 1.to(plast).exists(p => pe(p).kind == "new" and pe(p).sess == s and q < p and p <= pb.pos)
  def trueTopics(s: str, q: int): Set[str] =
    val newest = trueRecs(s, q).fold(0, (a, p) => if (p > a) p else a)
    if (newest == 0) Set() else pe(newest).topics.filter(t => t == "T")
  // Direct mail of x at q belongs to the newest session of x's chain whose replacing sign-in came before q, unless the
  // replaced one signed in again.
  def replacedBefore(x: str, q: int): bool =
    SUCC.get(x) != "" and recOf(SUCC.get(x), "replace", q) != Set() and recOf(x, "signin", q) == Set()
  def chainOwner(x: str, q: int): str =
    if (not(replacedBefore(x, q))) x
    else
      val y = SUCC.get(x)
      if (not(replacedBefore(y, q))) y else SUCC.get(y)
  def chainPath(x: str, q: int): Set[str] =
    if (not(replacedBefore(x, q))) Set(x)
    else if (not(replacedBefore(SUCC.get(x), q))) Set(x, SUCC.get(x))
    else Set(x, SUCC.get(x), SUCC.get(SUCC.get(x)))
  def toGetP(s: str, q: int): bool =
    val e = pe(q)
    if (e.topic == "T") trueTopics(s, q).contains("T")
    else chainOwner(DOWNER.get(e.topic), q) == s and (trueRecs(s, q) != Set() or newWaits(s, q))
  // Held: a copy in the session's mailbox, or one it read from its predecessor's mailbox; until it has read that
  // mailbox, a copy there below the place where its name was added waits for that one read. A successor inherits every
  // replaced session of its chain and reads each one's old mailbox up to that one's place.
  def namesFor(y: str, x: str): int =
    recOf(y, "names", plast + 1).filter(p => pe(p).names.contains(x)).fold(0, (a, p) => if (a == 0 or p < a) p else a)
  def inherited(s: str): Set[str] = Set(PRED.get(s), if (PRED.get(s) == "") "" else PRED.get(PRED.get(s))).exclude(Set(""))
  // A copy of inherited direct mail in an inherited session's mailbox counts until the successor has read it, while the
  // read service has added no names for the successor yet, or added that session's name above the copy.
  def heldP(s: str, q: int): bool =
    boxes.get(s).indices().exists(i => boxes.get(s)[i] == q) or oldRead.contains((s, q)) or
      (pe(q).topic != "T" and recOf(s, "replace", plast + 1) != Set() and
        inherited(s).exists(x => not(readDone.contains((s, x))) and
          (recOf(s, "names", plast + 1) == Set() or (namesFor(s, x) > 0 and q < namesFor(s, x))) and
          boxes.get(x).indices().exists(i => boxes.get(x)[i] == q)))

  // a and b follow T; c starts on another path.
  action pinit(p: str): bool = all {
    penv' = { profile: p, budget: pbudgets(p) },
    plog' = Map(1 -> { ...NOENT, kind: "list", sess: "a", topics: Set("T") }, 2 -> { ...NOENT, kind: "list", sess: "b", topics: Set("T") }),
    plast' = 2,
    boxes' = PSESS.mapBy(s => []),
    pb' = { pos: 0, marks: PSESS.mapBy(s => OFF) },
    preps' = Map("r1" -> { role: "owner", live: 1, rb: 1, marks: PSESS.mapBy(s => OFF) },
                 "r2" -> { role: "standby", live: 1, rb: 1, marks: PSESS.mapBy(s => OFF) }),
    oldRead' = Set(), readDone' = Set(),
  }

  action pappend(k: str, e: PEnt): bool = all {
    pallowed(k),
    plog' = plog.put(plast + 1, e), plast' = plast + 1, penv' = pspend(k),
    boxes' = boxes, pb' = pb, preps' = preps, oldRead' = oldRead, readDone' = readDone,
  }
  action ppublish(t: str): bool = pappend("publish", { ...NOENT, kind: "msg", topic: t })
  // A program writes its list; it may name another session's direct name.
  action plist(s: str, ts: Set[str]): bool = all { onPath(s, plast + 1), pappend("list", { ...NOENT, kind: "list", sess: s, topics: ts }) }
  // c moves to this path; its old path confirmed up to `start`.
  action pmove(start: int): bool = all {
    not(onPath("c", plast + 1)), start < plast,
    pappend("move", { ...NOENT, kind: "move", sess: "c", topics: Set("T"), start: start }),
  }
  // y signs in as the successor of its predecessor, which is no longer live. In the "chain" profile c replaces b only
  // after b's names were added and b read a's old mailbox; "fastChain" drops that order.
  action preplace(y: str): bool = all {
    PRED.get(y) != "", recOf(y, "replace", plast + 1) == Set(), onPath(y, plast + 1),
    PRED.get(y) == "a" or recOf(PRED.get(y), "replace", plast + 1) != Set(),
    penv.profile != "chain" or PRED.get(y) == "a" or (namesFor(PRED.get(y), "a") > 0 and readDone.contains((PRED.get(y), "a"))),
    pappend("replace", { ...NOENT, kind: "replace", sess: y, names: Set(PRED.get(y)) }),
  }
  // The read service checks the whole chain and adds to the newest session the names of every replaced predecessor;
  // fault S2 adds only the direct one.
  action pnames(y: str): bool =
    val preds = Set(PRED.get(y)).union(
      if (FAULT != "direct-predecessor-only" and PRED.get(PRED.get(y)) != "" and recOf(PRED.get(y), "replace", plast + 1) != Set())
        Set(PRED.get(PRED.get(y))) else Set())
    all {
      recOf(y, "replace", plast + 1) != Set(), not(replacedBefore(y, plast + 1)),
      recOf(y, "names", plast + 1).forall(p => pe(p).names != preds),
      pappend("names", { ...NOENT, kind: "names", sess: y, names: preds }),
    }
  // A replaced session signs in again.
  action psignin(x: str): bool = all {
    SUCC.get(x) != "", recOf(SUCC.get(x), "replace", plast + 1) != Set(),
    pappend("signin", { ...NOENT, kind: "signin", sess: x }),
  }
  // A session's list ends (its own end, or its age).
  action plistEnd(s: str): bool = all { onPath(s, plast + 1), not(endedAt(s, plast + 1)), pappend("end", { ...NOENT, kind: "end", sess: s }) }
  // A new session's first list: it is behind only if NATS says that messages lie under one of its direct names, and
  // then from the first of them.
  action pnew(s: str): bool =
    val waiting = 1.to(plast).filter(p => pe(p).kind == "msg" and pe(p).topic == DNAME.get(s))
    val start = if (waiting == Set()) -1 else waiting.fold(plast, (a, p) => if (p < a) p else a) - 1
    all { not(onPath(s, plast + 1)), pappend("new", { ...NOENT, kind: "new", sess: s, topics: Set("T"), start: start }) }

  // The successor reads each inherited session's old mailbox once, with its own number: every copy below the place P
  // where that session's name was added, once fan-out's slice has passed P. Fault S4 reads first, up to the slice's
  // place, before the name is added.
  action preadOld(y: str, x: str): bool =
    val p0 = namesFor(y, x)
    val upTo = if (FAULT == "read-before-name") pb.pos + 1 else p0
    all {
      pallowed("readOld"), inherited(y).contains(x), not(readDone.contains((y, x))), recOf(y, "replace", plast + 1) != Set(),
      if (FAULT == "read-before-name") true else p0 > 0 and pb.pos >= p0,
      oldRead' = oldRead.union(boxes.get(x).foldl(Set(), (acc, q) =>
        if (q < upTo and pe(q).topic != "T") acc.union(Set((y, q))) else acc)),
      readDone' = readDone.union(Set((y, x))),
      penv' = pspend("readOld"),
      plog' = plog, plast' = plast, boxes' = boxes, pb' = pb, preps' = preps,
    }

  def addTo(bs: str -> List[int], s: str, q: int): str -> List[int] =
    if (lastOf(bs.get(s)) >= q) bs else bs.set(s, bs.get(s).append(q))

  // The live path handles the entry at its place for every session that is not behind; a behind session is skipped.
  // Fault R1 copies to it too. A move record starts the session's mark, and so does a new session's first list when
  // direct mail waits for it; fault D1 starts none for a new session.
  action pliveStep(r: str): bool =
    val me = preps.get(r)
    val q = me.live
    val e = pe(q)
    val gets = PSESS.filter(s => e.kind == "msg" and follows(s, q, false).contains(e.topic) and
      (FAULT == "live-copies-behind" or not(me.marks.get(s).on)))
    val anyOn = PSESS.exists(s => me.marks.get(s).on)
    val startsMark = e.kind == "move" or (e.kind == "new" and e.start >= 0 and FAULT != "new-no-mark")
    all {
      me.role == "owner", q <= plast,
      boxes' = gets.fold(boxes, (bs, s) => addTo(bs, s, q)),
      preps' = preps.set(r, {
        ...me, live: q + 1,
        marks: if (startsMark) me.marks.set(e.sess, { on: true, from: e.start + 1 }) else me.marks,
        rb: if (not(startsMark)) me.rb else if (not(anyOn) or e.start + 1 < me.rb) e.start + 1 else me.rb,
      }),
      penv' = penv, plog' = plog, plast' = plast, pb' = pb, oldRead' = oldRead, readDone' = readDone,
    }

  // One read-back reader for the slice, from the lowest mark, for every behind session, by the topics that counted at
  // each place, applying list changes in the log's order. Fault R4 uses the session's newest topics.
  action prbStep(r: str): bool =
    val me = preps.get(r)
    val q = me.rb
    val e = pe(q)
    val gets = PSESS.filter(s => me.marks.get(s).on and me.marks.get(s).from <= q and e.kind == "msg" and
      follows(s, if (FAULT == "newest-list-behind") me.live else q, true).contains(e.topic))
    all {
      me.role == "owner", PSESS.exists(s => me.marks.get(s).on), q < me.live,
      boxes' = gets.fold(boxes, (bs, s) => addTo(bs, s, q)),
      preps' = preps.set(r, { ...me, rb: q + 1 }),
      penv' = penv, plog' = plog, plast' = plast, pb' = pb, oldRead' = oldRead, readDone' = readDone,
    }

  // The mark goes only once the read-back has reached the live path's place. Fault R3 lets it go earlier.
  action pclear(r: str, s: str): bool =
    val me = preps.get(r)
    all {
      me.role == "owner", me.marks.get(s).on,
      me.rb >= me.live or (FAULT == "mark-cleared-early" and me.rb > me.marks.get(s).from),
      preps' = preps.set(r, { ...me, marks: me.marks.set(s, OFF) }),
      penv' = penv, plog' = plog, plast' = plast, boxes' = boxes, pb' = pb, oldRead' = oldRead, readDone' = readDone,
    }

  // The place and the marks go into one batch conditional on the owner key. Fault R2 writes the place first and the
  // marks in a later write.
  action pbatch(r: str): bool =
    val me = preps.get(r)
    all {
      me.role == "owner",
      pb' = { pos: me.live - 1, marks: if (FAULT == "place-before-mark") pb.marks else me.marks },
      penv' = penv, plog' = plog, plast' = plast, boxes' = boxes, preps' = preps, oldRead' = oldRead, readDone' = readDone,
    }
  action pmarks(r: str): bool = all {
    preps.get(r).role == "owner", FAULT == "place-before-mark",
    pb' = { ...pb, marks: preps.get(r).marks },
    penv' = penv, plog' = plog, plast' = plast, boxes' = boxes, preps' = preps, oldRead' = oldRead, readDone' = readDone,
  }

  action pcrash(r: str): bool = all {
    pallowed("crash"), preps.get(r).role == "owner",
    preps' = preps.set(r, { role: "standby", live: 1, rb: 1, marks: PSESS.mapBy(s => OFF) }),
    penv' = pspend("crash"), plog' = plog, plast' = plast, boxes' = boxes, pb' = pb, oldRead' = oldRead, readDone' = readDone,
  }
  // A new owner goes on from the bucket's place, with its marks; its read-back starts at the lowest mark.
  action ptakeover(r: str): bool =
    val low = PSESS.fold(pb.pos + 1, (a, s) => if (pb.marks.get(s).on and pb.marks.get(s).from < a) pb.marks.get(s).from else a)
    all {
      pallowed("takeover"), preps.get(r).role != "owner", not(PREPS.exists(x => preps.get(x).role == "owner")),
      preps' = preps.set(r, { role: "owner", live: pb.pos + 1, rb: low, marks: pb.marks }),
      penv' = pspend("takeover"), plog' = plog, plast' = plast, boxes' = boxes, pb' = pb, oldRead' = oldRead, readDone' = readDone,
    }

  action pstep: bool = any {
    nondet t = PTOPICS.oneOf() ppublish(t),
    nondet s = PSESS.oneOf() nondet ts = PTOPICS.powerset().oneOf() plist(s, ts),
    nondet st = 0.to(plast).oneOf() pmove(st),
    nondet y = PSESS.oneOf() any {
      preplace(y), pnames(y), psignin(y), plistEnd(y), pnew(y), nondet x = PSESS.oneOf() preadOld(y, x),
    },
    nondet r = PREPS.oneOf() any {
      pliveStep(r), prbStep(r), pbatch(r), pmarks(r), pcrash(r), ptakeover(r),
      nondet s = PSESS.oneOf() pclear(r, s),
    },
  }

  // P1 for behind sessions and successors: each message at or below the slice's place that a session is to get is in
  // its mailbox, or was read from its predecessor's, or the session's mark in the bucket still owes it.
  val AtLeastOnceP: bool = 1.to(pb.pos).forall(q =>
    q > plast or pe(q).kind != "msg" or PSESS.forall(s =>
      toGetP(s, q) implies (heldP(s, q) or (pb.marks.get(s).on and pb.marks.get(s).from <= q))))

  // A session's direct mail is copied only into its own mailbox and those of its proven successors: the sessions of
  // its chain whose replacing sign-in came before the message, while it has not signed in again.
  val DirectMailPrivate: bool = PSESS.forall(y => boxes.get(y).indices().forall(i =>
    val q = boxes.get(y)[i]
    pe(q).topic == "T" or chainPath(DOWNER.get(pe(q).topic), q).contains(y)))

  // Observations.
  val behindCaughtUpSeen: bool = PSESS.exists(s => pe(1.to(plast).fold(1, (a, p) => if (pe(p).kind == "move") p else a)).kind == "move")
    and boxes.get("c").length() >= 2 and not(pb.marks.get("c").on) and pb.pos >= plast
  val chainMoveSeen: bool = recOf("c", "names", plast + 1).exists(p => pe(p).names.size() == 2) and
    boxes.get("c").indices().exists(i => pe(boxes.get("c")[i]).topic == "Da")
  val newBehindSeen: bool = 1.to(plast).exists(p => pe(p).kind == "new" and pe(p).start >= 0) and pb.marks.get("c").on
  val signinSeen: bool = 1.to(plast).exists(p => pe(p).kind == "signin") and pb.pos >= plast
  val oldReadSeen: bool = oldRead != Set()
}

module wayAPathsSim {
  import wayAPaths.*
  action init = nondet p = PPROFILES.oneOf() pinit(p)
  action initBehind = pinit("behind")
  action initChain = pinit("chain")
  action initFastChain = pinit("fastChain")
  action initNewSession = pinit("newSession")
  action step = pstep
}
