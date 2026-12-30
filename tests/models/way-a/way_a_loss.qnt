// -*- mode: Bluespec; -*-
// Profile "premise fails". It is not extended: every hub server runs with `sync_interval: always`, so the model takes
// the premise that a confirmed write is lost only together with a new identity of the store; this module models the
// losses that keep the identity, which the premise rules out. The losses with a new identity are in module wayA. Losses
// that no server reports: the mailbox stream or the log loses its last confirmed writes under the same identity, and
// envoy_fanout can lose its own last writes. One slice with one owner, which can crash and start again from
// envoy_fanout. Module wayA's time margin, privacy, read service and second owner are left out; one step of time is 5
// s, as there. The live path reads the log one entry at a time and copies it for each session that is not behind; a
// session that is behind is copied by the read-back from its mark.
module wayALoss {
  import waFault.* from "./way_a_fault"

  pure val LSESS = Set("s1", "s2")
  pure val LMIN = 12
  pure val TEN = 120
  pure val LKEYS = Set("publish", "mloss", "lloss", "bloss", "crash")
  // The profiles. "lossTwice", "logLoss" and "lateTakeover" lose confirmed writes of a store that keeps its identity,
  // which the hub's setting rules out: wayALossSim's `init` picks only from LHUB, and those three keep their own
  // `init...` and their scripted findings.
  pure val LPROFILES = Set("mboxLoss", "lossTwice", "caughtUp", "logLoss", "lateTakeover")
  pure val LHUB = Set("mboxLoss", "caughtUp")

  // A log entry: its message and its stored time `t`; `uid` stands for the stored time to the nanosecond, which the
  // log's sign compares.
  type LEnt = { uid: int, t: int }
  // `epoch`: the log's leader and its leader_since (ClusterInfo.LeaderSince). A loss of confirmed writes needs an
  // election, so each loss in the model moves it; the model has no loss without one.
  type LLog = { first: int, last: int, ents: int -> LEnt, epoch: int }
  // A copy: its number, session, message (log number, and the log's loss value beside it), the copy before it, and
  // when NATS confirmed it.
  type LCopy = { at: int, sess: str, uid: int, lseq: int, lval: int, prev: int, st: int }
  type LMbox = { last: int, copies: Set[LCopy] }
  // `newest.<session>`: the newest copy's number, its message, and when NATS confirmed it.
  type LKey = { num: int, mseq: int, mval: int, t: int }
  type LMark = { on: bool, from: int }
  // envoy_fanout: the owner key's revision, the loss values of the mailbox stream and of the log, the slice's place
  // with the stored time of the message there, M, and each session's key and behind mark.
  type LBucket = {
    rev: int, mloss: int, lloss: int, pos: int, puid: int, pt: int, m: int, keys: str -> LKey, marks: str -> LMark,
  }
  // The log entry that the live path read, and the sessions it still has to copy it for.
  type LCur = { seq: int, uid: int, t: int, todo: Set[str] }
  // The owner: the live place, its keys and marks, the loss values it knows, the stored time of the last entry the
  // live path finished, the sign it saw ("", "mbox" or "log") and the session that showed it, since when a copy at
  // the owner's number was "not there yet", and whether the round's starting place was checked (fault G2).
  type LOwner = {
    rev: int, live: int, keys: str -> LKey, marks: str -> LMark, mloss: int, lloss: int, puid: int, pt: int,
    cur: LCur, sign: str, signSess: str, since: int, checked: bool, epoch0: int, rread: int -> int,
  }
  type LEnv = { profile: str, budget: str -> int, now: int, uid: int, vals: int }
  // Ghost: who is to get each message, the messages that a stored place passed, the copies that a mailbox loss took
  // and the stream's last number after it, the highest number written under each (session, mailbox loss value), and
  // whether a number was ever written lower under the same value.
  type LGhost = {
    due: int -> Set[str], passed: Set[int], lost: Set[(str, int)], lossAt: int, high: (str, int) -> int,
    lowered: bool,
  }

  var le: LEnv
  var llog: LLog
  var lmb: LMbox
  var lb: LBucket
  var lo: LOwner
  // envoy_fanout as it stood before the last declared mailbox loss, which a loss of its own last writes brings back.
  var lsnap: LBucket
  var lg: LGhost

  pure val LZERO: LKey = { num: 0, mseq: 0, mval: 0, t: 0 }
  pure val LOFF: LMark = { on: false, from: 0 }
  pure val NOCUR: LCur = { seq: 0, uid: 0, t: 0, todo: Set() }
  pure val LNONE: LCopy = { at: 0, sess: "", uid: 0, lseq: 0, lval: 0, prev: 0, st: 0 }
  pure def lmax(xs: Set[int]): int = xs.fold(0, (a, b) => if (b > a) b else a)
  pure def lmin2(a: int, b: int): int = if (a < b) a else b
  pure def keyOf(c: LCopy): LKey = { num: c.at, mseq: c.lseq, mval: c.lval, t: c.st }
  pure def highOf(g: LGhost, s: str, v: int): int = if (g.high.keys().contains((s, v))) g.high.get((s, v)) else 0
  // The ghost record of keys written under the mailbox loss value v.
  pure def written(g: LGhost, ks: str -> LKey, v: int): LGhost = {
    ...g,
    lowered: g.lowered or LSESS.exists(s => ks.get(s).num < highOf(g, s, v)),
    high: LSESS.fold(g.high, (h, s) => h.put((s, v), if (ks.get(s).num > highOf(g, s, v)) ks.get(s).num else highOf(g, s, v))),
  }
  pure def lbudgets(p: str): str -> int =
    val m =
      if (p == "mboxLoss") Map("publish" -> 3, "mloss" -> 1)
      else if (p == "lossTwice") Map("publish" -> 3, "mloss" -> 2, "bloss" -> 1)
      else if (p == "caughtUp") Map("publish" -> 2, "mloss" -> 1)
      else if (p == "logLoss") Map("publish" -> 5, "lloss" -> 1)
      else if (p == "lateTakeover") Map("publish" -> 4, "lloss" -> 1, "crash" -> 1)
      else Map()
    LKEYS.mapBy(k => if (m.keys().contains(k)) m.get(k) else 0)

  def lallowed(k: str): bool = le.budget.get(k) > 0
  def lspend(k: str): LEnv = { ...le, budget: le.budget.set(k, le.budget.get(k) - 1) }
  def lcopiesOf(s: str): Set[LCopy] = lmb.copies.filter(c => c.sess == s)
  def lcopyAt(a: int): LCopy = lmb.copies.filter(c => c.at == a).fold(LNONE, (x, c) => c)
  def llast(s: str): int = lmax(lcopiesOf(s).map(c => c.at))
  def inLog(u: int): bool = llog.first.to(llog.last).exists(q => llog.ents.get(q).uid == u)
  def seqOf(u: int): int = llog.first.to(llog.last).fold(0, (a, q) => if (llog.ents.get(q).uid == u) q else a)
  def uidAt(q: int): int = if (q >= llog.first and q <= llog.last) llog.ents.get(q).uid else 0
  def tAt(q: int): int = if (q >= llog.first and q <= llog.last) llog.ents.get(q).t else 0
  def lastBefore(t: int): int = llog.first.to(llog.last).filter(q => llog.ents.get(q).t < t).fold(llog.first - 1, (a, q) => if (q > a) q else a)
  // Step 2's newest-message rule: a message counts as copied for a session when its newest copy names it or a later
  // one under the same log loss value. Fault T8B compares log numbers without the loss value.
  def copiedL(k: LKey, q: int): bool = (FAULT == "no-log-loss-value" or k.mval == lo.lloss) and q <= k.mseq
  def lpassedUpTo(p: int): Set[int] = llog.first.to(p).filter(q => q <= llog.last).map(q => llog.ents.get(q).uid)

  // An append of message u (log number q) for session s on the condition of its number. Below the owner's number the
  // owner reads its own copy at the leader: another session's copy, or a copy of another message, there means lost
  // confirmed writes for certain; nothing above the stream's last copy is "not there yet", and after a minute lost
  // confirmed writes. Fault T8A is the damage rule alone (it appends on the refusal's number, naming its own number
  // before); fault T8M is the minute rule alone (another session's copy at the number counts as damage).
  type LApp = { stores: bool, sign: bool, wait: bool, copy: LCopy }
  def appendL(s: str, q: int, u: int): LApp =
    val k = lo.keys.get(s)
    val nl = llast(s)
    val own = lcopyAt(k.num)
    val foreign = k.num > 0 and own != LNONE and (own.sess != s or own.lseq != k.mseq or own.lval != k.mval)
    val notThere = k.num > lmb.last
    val damage = nl < k.num and (FAULT == "damage-rule" or (FAULT == "minute-only" and foreign))
    val stores = nl == k.num or damage
    {
      stores: stores,
      sign: not(stores) and (foreign or (notThere and lo.since >= 0 and le.now >= lo.since + LMIN)),
      wait: not(stores) and notThere and not(foreign),
      copy: { at: lmb.last + 1, sess: s, uid: u, lseq: q, lval: lo.lloss, prev: k.num, st: le.now },
    }

  action linit(p: str): bool =
    val caught = p == "caughtUp"
    val k2 = { num: 2, mseq: 2, mval: 0, t: 0 }
    val keys0 = if (caught) Map("s1" -> LZERO, "s2" -> k2) else LSESS.mapBy(s => LZERO)
    val marks0 = if (caught) Map("s1" -> { on: true, from: 1 }, "s2" -> LOFF) else LSESS.mapBy(s => LOFF)
    val b0 = {
      rev: 1, mloss: 0, lloss: 0, pos: if (caught) 2 else 0, puid: if (caught) 2 else 0, pt: 0,
      m: if (caught) 2 else 0, keys: keys0, marks: marks0,
    }
    all {
      // caughtUp: u1 and u2 were stored three hours ago; s2 holds them; s1 moved here and is behind from u1.
      le' = { profile: p, budget: lbudgets(p), now: if (caught) 180 * LMIN else 0, uid: if (caught) 2 else 0, vals: 0 },
      llog' = {
        first: 1, last: if (caught) 2 else 0, ents: if (caught) Map(1 -> { uid: 1, t: 0 }, 2 -> { uid: 2, t: 0 }) else Map(),
        epoch: 0,
      },
      lmb' =
        if (caught) { last: 2, copies: Set({ at: 1, sess: "s2", uid: 1, lseq: 1, lval: 0, prev: 0, st: 0 },
                                           { at: 2, sess: "s2", uid: 2, lseq: 2, lval: 0, prev: 1, st: 0 }) }
        else { last: 0, copies: Set() },
      lb' = b0, lsnap' = b0,
      lo' = {
        rev: 1, live: b0.pos + 1, keys: keys0, marks: marks0, mloss: 0, lloss: 0, puid: b0.puid, pt: 0, cur: NOCUR,
        sign: "", signSess: "", since: -1, checked: false, epoch0: 0, rread: Map(),
      },
      lg' = {
        due: if (caught) Map(1 -> LSESS, 2 -> LSESS) else Map(), passed: if (caught) Set(1, 2) else Set(), lost: Set(),
        lossAt: 0, high: Map(), lowered: false,
      },
    }

  action lpublish: bool =
    val u = le.uid + 1
    val q = llog.last + 1
    all {
      lallowed("publish"),
      llog' = { ...llog, last: q, ents: llog.ents.put(q, { uid: u, t: le.now }) },
      lg' = { ...lg, due: lg.due.put(u, LSESS) },
      le' = { ...lspend("publish"), uid: u },
      lmb' = lmb, lb' = lb, lo' = lo, lsnap' = lsnap,
    }
  action ltick(d: int): bool = all {
    le' = { ...le, now: le.now + d },
    llog' = llog, lmb' = lmb, lb' = lb, lo' = lo, lsnap' = lsnap, lg' = lg,
  }
  // The mailbox stream loses its copies above k under the same identity.
  action lmboxLoss(k: int): bool = all {
    lallowed("mloss"), k >= 0, k < lmb.last,
    lmb' = { last: k, copies: lmb.copies.filter(c => c.at <= k) },
    lg' = { ...lg, lost: lg.lost.union(lmb.copies.filter(c => c.at > k).map(c => (c.sess, c.uid))), lossAt: k },
    le' = lspend("mloss"), llog' = llog, lb' = lb, lo' = lo, lsnap' = lsnap,
  }
  // The log loses its entries above k under the same identity; new messages take their numbers.
  action llogLoss(k: int): bool = all {
    lallowed("lloss"), k >= llog.first - 1, k < llog.last,
    llog' = { ...llog, last: k, ents: llog.ents.keys().filter(q => q <= k).mapBy(q => llog.ents.get(q)), epoch: llog.epoch + 1 },
    le' = lspend("lloss"), lmb' = lmb, lb' = lb, lo' = lo, lsnap' = lsnap, lg' = lg,
  }

  // A new owner starts from envoy_fanout: the place, the marks, and the keys raised by the tail read from M + 1. It
  // reads the log's message at the highest log number that a copy above M names (step 2 as edited): another message
  // there, or none, is the log's sign. Fault T8E leaves that check out.
  def restartedFrom(b: LBucket): LOwner =
    val above = lmb.copies.filter(c => c.at > b.m)
    val ks = LSESS.mapBy(s =>
      val cs = above.filter(c => c.sess == s)
      if (cs == Set()) b.keys.get(s) else keyOf(lcopyAt(lmax(cs.map(c => c.at)))))
    val named = above.filter(c => c.lval == b.lloss)
    val h = lmax(named.map(c => c.lseq))
    val hc = named.filter(c => c.lseq == h).fold(LNONE, (x, c) => c)
    val sign = FAULT != "no-takeover-log-check" and h >= llog.first and (h > llog.last or llog.ents.get(h).uid != hc.uid)
    {
      rev: b.rev + 1, live: b.pos + 1, keys: ks, marks: b.marks, mloss: b.mloss, lloss: b.lloss, puid: b.puid, pt: b.pt,
      cur: NOCUR, sign: if (sign) "log" else "", signSess: "", since: -1, checked: false, epoch0: llog.epoch, rread: Map(),
    }
  action lcrash: bool = all {
    lallowed("crash"),
    lo' = restartedFrom(lb), lb' = { ...lb, rev: lb.rev + 1 },
    le' = lspend("crash"), llog' = llog, lmb' = lmb, lsnap' = lsnap, lg' = lg,
  }
  // envoy_fanout loses its own last writes and stands as before the last declared mailbox loss. The owner key's
  // revision goes back too, so the owner's next batch is refused and it reads its stored state again; the model takes
  // that sentence as given.
  action lbktLoss: bool = all {
    lallowed("bloss"), lsnap != lb,
    lb' = { ...lsnap, rev: lb.rev + 1 }, lo' = restartedFrom({ ...lsnap, rev: lb.rev }),
    le' = lspend("bloss"), llog' = llog, lmb' = lmb, lsnap' = lsnap, lg' = lg,
  }

  // The live path reads the entry at its place, for every session that is not behind. Fault G2 first needs the check
  // at the round's start.
  action lread: bool =
    val e = llog.ents.get(lo.live)
    val todo = LSESS.filter(s => not(lo.marks.get(s).on))
    all {
      lo.sign == "", lo.cur.todo == Set(), lo.live >= llog.first, lo.live <= llog.last,
      FAULT != "log-check-at-start" or lo.checked,
      lo' =
        if (todo == Set()) { ...lo, live: lo.live + 1, puid: e.uid, pt: e.t, rread: lo.rread.put(lo.live, e.uid) }
        else { ...lo, cur: { seq: lo.live, uid: e.uid, t: e.t, todo: todo }, rread: lo.rread.put(lo.live, e.uid) },
      le' = le, llog' = llog, lmb' = lmb, lb' = lb, lsnap' = lsnap, lg' = lg,
    }
  // One session's copy of the entry that the live path read. A refusal at a number above the owner's raises it to
  // that copy (step 3).
  action lappend(s: str): bool =
    val cu = lo.cur
    val nl = llast(s)
    val upper = nl > lo.keys.get(s).num
    val skip = not(upper) and copiedL(lo.keys.get(s), cu.seq)
    val a = appendL(s, cu.seq, cu.uid)
    val done = cu.todo.exclude(Set(s))
    val fin = done == Set()
    val moved = {
      ...lo, since: -1, cur: if (fin) NOCUR else { ...cu, todo: done },
      live: if (fin) cu.seq + 1 else lo.live, puid: if (fin) cu.uid else lo.puid, pt: if (fin) cu.t else lo.pt,
    }
    all {
      lo.sign == "", cu.todo.contains(s),
      upper or skip or a.stores or a.sign or (a.wait and lo.since < 0),
      if (upper) all { lmb' = lmb, lo' = { ...lo, keys: lo.keys.set(s, keyOf(lcopyAt(nl))) } }
      else if (skip) all { lmb' = lmb, lo' = moved }
      else if (a.stores) all {
        lmb' = { last: lmb.last + 1, copies: lmb.copies.union(Set(a.copy)) }, lo' = { ...moved, keys: lo.keys.set(s, keyOf(a.copy)) },
      }
      else if (a.sign) all { lmb' = lmb, lo' = { ...lo, sign: "mbox", signSess: s } }
      else all { lmb' = lmb, lo' = { ...lo, since: le.now } },
      le' = le, llog' = llog, lb' = lb, lsnap' = lsnap, lg' = lg,
    }
  // The read-back copies a behind session's entries from its mark; the mark goes once it reaches the live place.
  action lrb(s: str): bool =
    val mk = lo.marks.get(s)
    val q = mk.from
    val nl = llast(s)
    val upper = nl > lo.keys.get(s).num
    val skip = not(upper) and copiedL(lo.keys.get(s), q)
    val a = appendL(s, q, uidAt(q))
    val advanced = { ...lo, since: -1, marks: lo.marks.set(s, { on: true, from: q + 1 }) }
    all {
      lo.sign == "", mk.on,
      if (q >= lo.live) all { lo.cur.todo == Set(), lmb' = lmb, lo' = { ...lo, marks: lo.marks.set(s, LOFF) } }
      else all {
        q >= llog.first, q <= llog.last,
        upper or skip or a.stores or a.sign or (a.wait and lo.since < 0),
        if (upper) all { lmb' = lmb, lo' = { ...lo, keys: lo.keys.set(s, keyOf(lcopyAt(nl))) } }
        else if (skip) all { lmb' = lmb, lo' = advanced }
        else if (a.stores) all {
          lmb' = { last: lmb.last + 1, copies: lmb.copies.union(Set(a.copy)) }, lo' = { ...advanced, keys: lo.keys.set(s, keyOf(a.copy)) },
        }
        else if (a.sign) all { lmb' = lmb, lo' = { ...lo, sign: "mbox", signSess: s } }
        else all { lmb' = lmb, lo' = { ...lo, since: le.now } },
      },
      le' = le, llog' = llog, lb' = lb, lsnap' = lsnap, lg' = lg,
    }

  // The round's end: after the round's read the owner reads the message at the round's starting place again at the
  // log's leader (the log's sign as edited); another stored time there, or nothing above the first number, means the
  // log lost confirmed writes. Else one batch writes the place, its message's stored time, M, and every key and mark,
  // on the owner key. Fault G2 checks only at the round's start (`lstartRound`).
  action lbatch: bool =
    val p = lb.pos
    // Variant V8 (the repair asked for after lossInsideRoundFindingTest): the round's read counts only if the log's
    // leader and leader_since are the same as at the round's start; else each number the round read is read again, and
    // another message there, or none, is the log's sign (a round read again with the same messages is the same).
    val moved = FAULT == "leader-since-check" and llog.epoch != lo.epoch0
    val roundLost = moved and lo.rread.keys().exists(q => q > llog.last or llog.ents.get(q).uid != lo.rread.get(q))
    val sign = roundLost or
      (FAULT != "log-check-at-start" and p >= llog.first and (p > llog.last or llog.ents.get(p).uid != lb.puid))
    val np = lo.live - 1
    all {
      lo.sign == "", lo.cur.todo == Set(), lo.rev == lb.rev,
      sign or np != lb.pos or lo.keys != lb.keys or lo.marks != lb.marks,
      if (sign) all { lb' = lb, lo' = { ...lo, sign: "log" }, lg' = lg }
      else all {
        lb' = { ...lb, pos: np, puid: lo.puid, pt: lo.pt, m: lmb.last, keys: lo.keys, marks: lo.marks },
        lo' = { ...lo, checked: false, epoch0: llog.epoch, rread: Map() },
        lg' = { ...written(lg, lo.keys, lb.mloss), passed: lg.passed.union(lpassedUpTo(np)) },
      },
      le' = le, llog' = llog, lmb' = lmb, lsnap' = lsnap,
    }
  action lstartRound: bool =
    val p = lb.pos
    val sign = p >= llog.first and (p > llog.last or llog.ents.get(p).uid != lb.puid)
    all {
      FAULT == "log-check-at-start", lo.sign == "", not(lo.checked),
      lo' = if (sign) { ...lo, sign: "log" } else { ...lo, checked: true },
      le' = le, llog' = llog, lmb' = lmb, lb' = lb, lsnap' = lsnap, lg' = lg,
    }

  // A mailbox loss is declared (per-session rule): a new random loss value, written on the condition of the value read;
  // for each session the higher of the stored and the remembered number; a session whose last copy at the leader is not
  // the counted one has lost copies and is behind from its surviving copy's message (from the log's first where none
  // survives or it names another log pair), with its number cut down to that copy. The model reads every session (the
  // surviving end by time only filters which ones). Fault T8C writes a count, not a random value; fault T8D takes the
  // old rule: the slice goes back by time to the last message stored ten minutes before the lost copy was confirmed,
  // and the numbers are cut down, with no session behind.
  action declareMbox: bool =
    val nv = if (FAULT == "loss-count") lb.mloss + 1 else le.vals + 1
    val counted = LSESS.mapBy(s => if (lo.keys.get(s).num >= lb.keys.get(s).num) lo.keys.get(s) else lb.keys.get(s))
    val surv = LSESS.mapBy(s => lcopyAt(llast(s)))
    val harmed = LSESS.filter(s => llast(s) != counted.get(s).num)
    val from = LSESS.mapBy(s => if (surv.get(s) == LNONE or surv.get(s).lval != lo.lloss) llog.first else surv.get(s).lseq + 1)
    val byTime = FAULT == "slice-back-by-time"
    val back = lastBefore(counted.get(lo.signSess).t - TEN)
    val ks = LSESS.mapBy(s => if (byTime or harmed.contains(s)) keyOf(surv.get(s)) else counted.get(s))
    val ms = LSESS.mapBy(s =>
      if (byTime or not(harmed.contains(s))) lo.marks.get(s)
      else if (lo.marks.get(s).on and lo.marks.get(s).from < from.get(s)) lo.marks.get(s)
      else { on: true, from: from.get(s) })
    val live2 = if (byTime) lmin2(lo.live, back + 1) else lo.live
    all {
      lb.mloss == lo.mloss,
      lb' =
        if (byTime) { ...lb, mloss: nv, keys: ks, marks: ms, pos: live2 - 1, puid: uidAt(live2 - 1), pt: tAt(live2 - 1) }
        else { ...lb, mloss: nv, keys: ks, marks: ms },
      lsnap' = lb,
      lo' = {
        ...lo, keys: ks, marks: ms, mloss: nv, live: live2, cur: NOCUR, sign: "", signSess: "", since: -1,
        puid: if (byTime) uidAt(live2 - 1) else lo.puid, pt: if (byTime) tAt(live2 - 1) else lo.pt,
      },
      le' = { ...le, vals: le.vals + 1 },
      lg' = written(lg, ks, nv),
      llog' = llog, lmb' = lmb,
    }
  // The log's loss is declared: a new loss value for the log; the slice's place goes back to the last message stored
  // before the stored time of the message that stood at it, less ten minutes (with no time, the log's first message),
  // and each behind mark goes back the same way. Messages copied before are copied again under the new pair.
  action declareLog: bool =
    val nv = le.vals + 1
    val back = lastBefore(lb.pt - TEN)
    val ms = LSESS.mapBy(s => if (lo.marks.get(s).on and lo.marks.get(s).from > back + 1) { on: true, from: back + 1 } else lo.marks.get(s))
    all {
      lb' = { ...lb, lloss: nv, pos: back, puid: uidAt(back), pt: tAt(back), marks: ms },
      lo' = {
        ...lo, lloss: nv, live: back + 1, marks: ms, puid: uidAt(back), pt: tAt(back), cur: NOCUR, sign: "", since: -1,
        checked: true, epoch0: llog.epoch, rread: Map(),
      },
      le' = { ...le, vals: le.vals + 1 },
      lsnap' = lsnap, lg' = lg, llog' = llog, lmb' = lmb,
    }
  action ldeclare: bool = all { lo.sign != "", lo.rev == lb.rev, if (lo.sign == "mbox") declareMbox else declareLog }

  action lstep: bool = any {
    lpublish,
    nondet d = Set(1, LMIN, TEN).oneOf() ltick(d),
    nondet k = 0.to(lmb.last).oneOf() lmboxLoss(k),
    nondet k = (llog.first - 1).to(llog.last).oneOf() llogLoss(k),
    lbktLoss, lcrash, lread, lbatch, lstartRound, ldeclare,
    nondet s = LSESS.oneOf() any { lappend(s), lrb(s) },
  }

  def owedByMark(s: str, u: int): bool = lb.marks.get(s).on and seqOf(u) >= lb.marks.get(s).from
  def exemptL(s: str, u: int): bool = lg.lost.contains((s, u)) and not(lcopiesOf(s).exists(c => c.at > lg.lossAt))
  // P1 after a loss: each message that a stored place passed, that the log still holds and that the stored place
  // passes now (a loss of envoy_fanout's last writes takes the place back), is held by each session that is to get
  // it, by a copy or by its stored behind mark. The exception: a copy that a mailbox loss took, until a later copy of
  // that session is stored (its next append shows the loss: "No other session's copy can land below a harmed
  // session's place before the owner looks").
  val AtLeastOnceL: bool = lg.passed.forall(u => not(inLog(u)) or seqOf(u) > lb.pos or lg.due.get(u).forall(s =>
    lcopiesOf(s).exists(c => c.uid == u) or owedByMark(s, u) or exemptL(s, u)))
  // "A number is never lowered under one pair, and goes down only with a new one."
  val NumberNeverLowered: bool = not(lg.lowered)
  // Each copy names the session's copy before it.
  val ChainIntactL: bool = LSESS.forall(s =>
    val cs = lcopiesOf(s)
    cs.forall(b =>
      val before = cs.filter(a => a.at < b.at)
      before == Set() or b.prev == lmax(before.map(x => x.at))))

  val mboxLossDeclaredSeen: bool = lb.mloss != 0
  val logLossDeclaredSeen: bool = lb.lloss != 0
}

module wayALossSim {
  import wayALoss.*
  action init = nondet p = LHUB.oneOf() linit(p)
  action initMboxLoss = linit("mboxLoss")
  action initLossTwice = linit("lossTwice")
  action initCaughtUp = linit("caughtUp")
  action initLogLoss = linit("logLoss")
  action initLateTakeover = linit("lateTakeover")
  action step = lstep
}
