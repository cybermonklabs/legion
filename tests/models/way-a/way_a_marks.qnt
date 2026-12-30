// -*- mode: Bluespec; -*-
// A marked (suspended) session in way A: fan-out's answer to a mark and the wake for a mark without a list. The answer
// is its own key, `mail.<owner>.<session>`, written on the condition of the revision that its writer read, apart from
// the batch of the slice's place. One marked session m follows topic T.
module wayAMarks {
  import waFault.* from "./way_a_fault"

  pure val MREPS = Set("r1", "r2")
  pure val MKEYS = Set("publish", "mark", "handle", "pause", "crash", "takeover", "stop", "logRestore")
  pure val MPROFILES = Set("answer", "longStop")

  // A log entry: a message on T, or m's list.
  type MEnt = { kind: str, uid: int }
  type MLog = { id: int, first: int, last: int, ents: int -> MEnt }
  // A copy in m's mailbox: the log place of its message, with the log's identity, and its number.
  type MCopy = { logId: int, seq: int, uid: int, num: int }
  type MAnswer = { id: int, kind: str, upTo: int }
  // envoy_fanout: the owner key, and the slice's place and newest number, written in one batch on the owner key.
  type MBucket = { rev: int, owner: str, logId: int, pos: int, newest: int }
  // `answer`: the answer in memory; `ansRev`: the revision of the answer key that the replica last read or wrote;
  // `ansDirty`: the answer in memory is not written yet.
  type MRep = {
    role: str, paused: bool, rev: int, logId: int, live: int, newest: int, seenId: int, target: int, answer: MAnswer,
    ansRev: int, ansDirty: bool,
  }
  type MEnv = { profile: str, budget: str -> int, uid: int }

  var menv: MEnv
  var mlg: MLog
  var mcopies: List[MCopy]
  // The read service's place for m: the copy up to which all is handled.
  var mplace: int
  // The owner's mark: its id, whether it stands, and (ghost) the newest message published before it.
  var mark: { id: int, stands: bool, upTo: int }
  var mb: MBucket
  // The answer key `mail.<owner>.<session>` and its revision.
  var mail: { rev: int, answer: MAnswer }
  var mreps: str -> MRep
  // Ghost: each message that m is to get; m follows T throughout, whatever the log still holds of its list.
  var owed: Set[int]

  pure val NOANS: MAnswer = { id: 0, kind: "none", upTo: 0 }
  def mallowed(k: str): bool = menv.budget.get(k) > 0
  def mspend(k: str): MEnv = { ...menv, budget: menv.budget.set(k, menv.budget.get(k) - 1) }
  def newestNum: int = mcopies.foldl(0, (a, c) => if (c.num > a) c.num else a)
  // m's list that counts at q, as the log still holds it.
  def hasList(q: int): bool = mlg.first.to(q - 1).exists(p => p <= mlg.last and mlg.ents.get(p).kind == "list")
  def listInLog: bool = mlg.first.to(mlg.last).exists(p => mlg.ents.get(p).kind == "list")
  def copyOf(u: int): int = mcopies.foldl(0, (a, c) => if (c.uid == u) c.num else a)
  pure def mbudgets(p: str): str -> int =
    val m =
      if (p == "answer") Map("publish" -> 3, "mark" -> 2, "handle" -> 2, "pause" -> 1, "crash" -> 1, "takeover" -> 1)
      else if (p == "longStop") Map("publish" -> 2, "mark" -> 1, "handle" -> 1, "stop" -> 2, "takeover" -> 1, "logRestore" -> 1)
      else Map()
    MKEYS.mapBy(k => if (m.keys().contains(k)) m.get(k) else 0)

  action minit(p: str): bool =
    val rep0 = {
      role: "standby", paused: false, rev: 1, logId: 1, live: 2, newest: 0, seenId: 0, target: 0, answer: NOANS,
      ansRev: 0, ansDirty: false,
    }
    all {
      menv' = { profile: p, budget: mbudgets(p), uid: 1 },
      mlg' = { id: 1, first: 1, last: 1, ents: Map(1 -> { kind: "list", uid: 1 }) },
      mcopies' = [], mplace' = 0, mark' = { id: 0, stands: false, upTo: 0 },
      mb' = { rev: 1, owner: "r1", logId: 1, pos: 1, newest: 0 },
      mail' = { rev: 0, answer: NOANS },
      mreps' = Map("r1" -> { ...rep0, role: "owner" }, "r2" -> rep0),
      owed' = Set(),
    }

  action mkeep: bool = all {
    mcopies' = mcopies, mplace' = mplace, mark' = mark, mb' = mb, mail' = mail, mreps' = mreps, owed' = owed,
  }

  action mpublish: bool =
    val u = menv.uid + 1
    all {
      mallowed("publish"),
      mlg' = { ...mlg, last: mlg.last + 1, ents: mlg.ents.put(mlg.last + 1, { kind: "msg", uid: u }) },
      owed' = owed.union(Set(u)),
      menv' = { ...mspend("publish"), uid: u },
      mcopies' = mcopies, mplace' = mplace, mark' = mark, mb' = mb, mail' = mail, mreps' = mreps,
    }
  // The owner suspends the agent: a mark with a new id.
  action msuspend: bool = all {
    mallowed("mark"),
    mark' = { id: mark.id + 1, stands: true, upTo: menv.uid },
    menv' = mspend("mark"),
    mlg' = mlg, mcopies' = mcopies, mplace' = mplace, mb' = mb, mail' = mail, mreps' = mreps, owed' = owed,
  }
  // The agent handles its mail while no mark stands, or once fan-out said that mail waits; that ends the mark.
  action mhandle: bool = all {
    mallowed("handle"), newestNum > mplace,
    not(mark.stands) or (mail.answer.id == mark.id and mail.answer.kind == "waits"),
    mplace' = newestNum, mark' = { ...mark, stands: false },
    menv' = mspend("handle"),
    mlg' = mlg, mcopies' = mcopies, mb' = mb, mail' = mail, mreps' = mreps, owed' = owed,
  }
  // Fan-out stands still past the log's age: the age limit takes m's list, which a suspended session cannot send again.
  action mexpire: bool = all {
    mallowed("stop"), mlg.first <= mlg.last, MREPS.forall(r => mreps.get(r).paused or mreps.get(r).role != "owner"),
    mlg' = { ...mlg, first: mlg.first + 1 },
    menv' = mspend("stop"), mkeep,
  }
  // A restore of the log keeps up to k under a new identity; it can bring back a log from before m's last list.
  action mlogRestore(k: int): bool = all {
    mallowed("logRestore"), mlg.first - 1 <= k, k < mlg.last,
    mlg' = { id: mlg.id + 1, first: mlg.first, last: k, ents: mlg.ents.keys().filter(q => q <= k).mapBy(q => mlg.ents.get(q)) },
    menv' = mspend("logRestore"), mkeep,
  }

  action msetRep(r: str, me: MRep): bool = all {
    mreps' = mreps.set(r, me),
    menv' = menv, mlg' = mlg, mcopies' = mcopies, mplace' = mplace, mark' = mark, mb' = mb, mail' = mail, owed' = owed,
  }
  action mpause(r: str): bool = all {
    mallowed("pause"), not(mreps.get(r).paused),
    mreps' = mreps.set(r, { ...mreps.get(r), paused: true }),
    menv' = mspend("pause"), mlg' = mlg, mcopies' = mcopies, mplace' = mplace, mark' = mark, mb' = mb, mail' = mail,
    owed' = owed,
  }
  action mresume(r: str): bool = all { mreps.get(r).paused, msetRep(r, { ...mreps.get(r), paused: false }) }
  action mcrash(r: str): bool = all {
    mallowed("crash"), mreps.get(r).role == "owner",
    mreps' = mreps.set(r, { ...mreps.get(r), role: "standby", paused: false }),
    menv' = mspend("crash"), mlg' = mlg, mcopies' = mcopies, mplace' = mplace, mark' = mark, mb' = mb, mail' = mail,
    owed' = owed,
  }

  // Rule 2's answer: mail waits when the newest copy is above the place.
  def answerFor(newest: int): MAnswer =
    if (newest > mplace) { id: mark.id, kind: "waits", upTo: newest } else { id: mark.id, kind: "nothing", upTo: newest }

  // The comparison of rule 5: an answer "nothing waits up to N" below the newest number becomes "waits", and a standing
  // mark without a list gets one wake (rule 10). Fault K3 leaves the comparison out of a slice start; fault M1 never
  // stores the wake.
  def compared(a: MAnswer, n: int, atStart: bool): MAnswer =
    val stale = a.kind == "nothing" and a.id == mark.id and n > a.upTo
    val noList = mark.stands and not(listInLog)
    if (stale and not(atStart and FAULT == "start-without-compare")) { id: mark.id, kind: "waits", upTo: n }
    else if (noList and FAULT != "no-wake-without-list") { id: mark.id, kind: "waits", upTo: n }
    else a
  pure def withAnswer(me: MRep, a: MAnswer): MRep = { ...me, answer: a, ansDirty: me.ansDirty or a != me.answer }

  // A slice start, at a takeover or after a restore: the new owner reads the bucket and the answer key, raises the
  // newest number from the mailbox's tail, and compares.
  def started(me: MRep, rev: int): MRep =
    val n = newestNum
    val a = compared(mail.answer, n, true)
    {
      ...me, role: "owner", paused: false, rev: rev, logId: mlg.id,
      live: (if (mb.logId == mlg.id) mb.pos else mlg.first - 1) + 1,
      newest: n, seenId: mark.id, target: mlg.last, answer: a, ansRev: mail.rev, ansDirty: a != mail.answer,
    }

  // Rule 5's comparison once a minute, by the running owner.
  action mcompare(r: str): bool =
    val me = mreps.get(r)
    all {
      me.role == "owner", not(me.paused), me.logId == mlg.id, compared(me.answer, me.newest, false) != me.answer,
      msetRep(r, withAnswer(me, compared(me.answer, me.newest, false))),
    }

  action mtakeover(r: str): bool = all {
    mallowed("takeover"), mreps.get(r).role != "owner", not(mreps.get(r).paused),
    mb' = { ...mb, rev: mb.rev + 1, owner: r },
    mreps' = mreps.set(r, started(mreps.get(r), mb.rev + 1)),
    menv' = mspend("takeover"), mlg' = mlg, mcopies' = mcopies, mplace' = mplace, mark' = mark, mail' = mail, owed' = owed,
  }
  action mrestart(r: str): bool = all {
    mreps.get(r).role == "owner", not(mreps.get(r).paused), mreps.get(r).logId != mlg.id,
    msetRep(r, started(mreps.get(r), mreps.get(r).rev)),
  }

  // The live path copies each message that m follows by its list in the log. Every rise of a marked session's newest
  // number, also because the copy is found stored already, makes the answer "waits" (rule 4).
  action mlive(r: str): bool =
    val me = mreps.get(r)
    val q = me.live
    val e = mlg.ents.get(q)
    val found = if (e.kind == "msg") copyOf(e.uid) else 0
    val copy = e.kind == "msg" and hasList(q) and found == 0
    val n = if (copy) newestNum + 1 else if (found > me.newest) found else me.newest
    val a = if (n > me.newest and mark.stands and n > mplace) { id: mark.id, kind: "waits", upTo: n } else me.answer
    all {
      me.role == "owner", not(me.paused), me.logId == mlg.id, q <= mlg.last,
      mcopies' = if (copy) mcopies.append({ logId: mlg.id, seq: q, uid: e.uid, num: n }) else mcopies,
      mreps' = mreps.set(r, withAnswer({ ...me, live: q + 1, newest: n }, a)),
      menv' = menv, mlg' = mlg, mplace' = mplace, mark' = mark, mb' = mb, mail' = mail, owed' = owed,
    }

  // Rule 2: on a new id, fan-out reads the log's last message and answers once the slice and the session have passed
  // it. Fault K1 answers at once.
  action mseeMark(r: str): bool =
    val me = mreps.get(r)
    all { me.role == "owner", not(me.paused), mark.stands, me.seenId != mark.id, msetRep(r, { ...me, seenId: mark.id, target: mlg.last }) }
  action manswer(r: str): bool =
    val me = mreps.get(r)
    all {
      me.role == "owner", not(me.paused), mark.stands, me.seenId == mark.id, me.answer.id != mark.id,
      FAULT == "answer-before-passing" or me.live > me.target,
      msetRep(r, withAnswer(me, compared(answerFor(me.newest), me.newest, false))),
    }

  // The answer key is written on the condition of the revision that its writer read. A refused writer reads the key:
  // an answer to a newer id stands; one to the same id is compared again (rule 4). Fault K2 writes without the
  // condition.
  action mwrite(r: str): bool =
    val me = mreps.get(r)
    val ok = FAULT == "answer-without-condition" or mail.rev == me.ansRev
    val again =
      if (mail.answer.id > me.answer.id) mail.answer
      else if (mail.answer.id == me.answer.id) compared(mail.answer, me.newest, false)
      else me.answer
    all {
      me.role == "owner", not(me.paused), me.ansDirty,
      if (ok) all {
        mail' = { rev: mail.rev + 1, answer: me.answer },
        mreps' = mreps.set(r, { ...me, ansRev: mail.rev + 1, ansDirty: false }),
      } else all {
        mail' = mail,
        mreps' = mreps.set(r, { ...me, answer: again, ansRev: mail.rev, ansDirty: again != mail.answer }),
      },
      menv' = menv, mlg' = mlg, mcopies' = mcopies, mplace' = mplace, mark' = mark, mb' = mb, owed' = owed,
    }

  // The place and the newest number go into one batch conditional on the owner key, after the answer that the owner
  // holds is written (both go in one batch; with the place first, a crash between the two would leave "nothing waits"
  // past a copy until the next start's comparison).
  action mbatch(r: str): bool =
    val me = mreps.get(r)
    all {
      me.role == "owner", not(me.paused), not(me.ansDirty), mb.rev == me.rev,
      mb' = { ...mb, logId: me.logId, pos: me.live - 1, newest: me.newest },
      menv' = menv, mlg' = mlg, mcopies' = mcopies, mplace' = mplace, mark' = mark, mail' = mail, mreps' = mreps,
      owed' = owed,
    }

  action mstep: bool = any {
    mpublish, msuspend, mhandle, mexpire,
    nondet k = (mlg.first - 1).to(mlg.last).oneOf() mlogRestore(k),
    nondet r = MREPS.oneOf() any {
      mpause(r), mresume(r), mcrash(r), mtakeover(r), mrestart(r), mlive(r), mseeMark(r), manswer(r), mwrite(r),
      mbatch(r), mcompare(r),
    },
  }

  // If a marked session has a copy above its place, its answer is not "nothing waits" once the slice has passed that
  // copy's message.
  val MarkedNotFrozenWithMail: bool =
    not(mark.stands) or mail.answer.id != mark.id or mail.answer.kind != "nothing" or
      not(mcopies.indices().exists(i => mcopies[i].num > mplace and mcopies[i].logId == mb.logId and mcopies[i].seq <= mb.pos))
  // A marked session that holds no copy of a message it is to get is woken once the slice has passed that message.
  // Checked once fan-out has written an answer to the standing mark's id.
  val MarkedWokenForMail: bool =
    not(mark.stands) or mail.answer.id != mark.id or mail.answer.kind == "waits" or
      not(mlg.first.to(mb.pos).exists(q => mb.logId == mlg.id and q <= mlg.last and mlg.ents.get(q).kind == "msg" and
        copyOf(mlg.ents.get(q).uid) == 0 and owed.contains(mlg.ents.get(q).uid)))
  // R8, "What waited before the agent suspends is handled before the suspend completes": "nothing waits" answers the
  // standing mark only when each message that m is to get, published before the mark and still in the log, has a copy
  // that m has handled.
  val NothingMeansHandled: bool =
    not(mark.stands) or mail.answer.id != mark.id or mail.answer.kind != "nothing" or
      mlg.first.to(mlg.last).forall(q =>
        val u = mlg.ents.get(q).uid
        mlg.ents.get(q).kind != "msg" or u > mark.upTo or not(owed.contains(u)) or (copyOf(u) > 0 and copyOf(u) <= mplace))

  val answerSeen: bool = mark.stands and mail.answer.id == mark.id and mail.answer.kind == "waits" and mark.id >= 1
  val nothingSeen: bool = mark.stands and mail.answer.id == mark.id and mail.answer.kind == "nothing"
  val listLostSeen: bool = mark.stands and not(listInLog) and mlg.last > mlg.first
}

module wayAMarksSim {
  import wayAMarks.*
  action init = nondet p = MPROFILES.oneOf() minit(p)
  action initAnswer = minit("answer")
  action initLongStop = minit("longStop")
  action step = mstep
}
