// -*- mode: Bluespec; -*-
// The both-open check on the read side. Sessions A, B and C. Profile "chain": A was replaced by B (handover at 4) and B
// by C (at 5), and C runs. Profile "older", the second dead end: B was replaced by C (4), and A's handover to B (5) was
// written while B's list did not stand, so it leads to an older handover. From there any order, up to APPEND more log
// entries: a message for A and one for B; sign-ins (a start, an opening again, a move over again); a move back of B or
// C; an end of A's or B's program; C taking B back after the five minutes, or B taking A again; fan-out's copies, which
// may lag; each reader's fetch, hand to its host, receipt and drop; and "finished". A message goes into the mailbox at
// the end of its chain as the log stands at its place; where the chain leads nowhere (a session back on the old path,
// or a handover older than the one before it), into the mailbox of the session that it names. A mailbox is read by the
// session at the end of its chain while that one runs with its list standing. A replaced session's mailbox is read from
// the higher of the others' number and its own place, so a confirmed copy is passed over; the named session shows a
// confirmed copy of its own mailbox as a card. The former reader moves no number; its library drops what it has not
// given to the host, and what the host has open goes on (point 10's case). A replaced session's mailbox is finished for
// its reader once fan-out has passed the newest of the handovers on the way and the reader's last sign-in, and all
// before it is confirmed; then nobody asks for it. Faults: "handover-only" (the named session reads its own mailbox
// only up to its handover), "finished-kept" (a sign-in leaves "finished" as it was), "later-link-ignored" (only the
// replaced session's own handover and the reader's last sign-in count, not a later link) and "link-before-dead".
module wayAOpenBoth {
  import waFault.* from "./way_a_fault"
  type OEnt = { kind: str, sess: str, to: str, num: int }
  // A copy: the session that the message names, the mailbox it lies in, and whether the chain led nowhere.
  type OCopy = { name: str, box: str, dead: bool }
  // The session records: the names that each one holds, whether it is closed, and the open looks (taker, taken).
  // `marks`: for each record, the names in it that came only along with a try that ended "out" and was answered so;
  // P1's check alone reads them. `own`: the names that each record holds by a try of its own.
  type ORec = { names: str -> Set[str], closed: str -> bool, looks: Set[(str, str)], marks: str -> Set[str],
    own: str -> Set[str] }
  type OB = {
    log: int -> OEnt, last: int, base: int,
    fp: int,                                      // fan-out has copied the log up to here
    live: str -> bool,                            // the session's program runs
    copies: int -> OCopy,                         // by the message's place
    lib: Set[(int, str)], open: Set[(int, str)], done: Set[(int, str)], // (message, reader)
    conf: Set[int],                               // the mailbox's record has passed the copy
    dlv: Set[(int, str, str)],                    // (message, agent, "turn" or "card")
    told: Set[int],                               // somebody was told of the message
    words: Set[(str, int, int)],                  // a sign-in's word: (session, its handover's place, the sign-in's)
    openAtChange: Set[(int, str)],                // held (library, host, judged page) when it stopped being the reader
    lateTurn: Set[(int, str)],                    // a turn on a copy that another had confirmed, outside that case
    finAt: (str, str) -> int,                     // (reader, mailbox): the newest place at which it was finished
    prof: str,                                    // the profile; it gates the ways into an older handover
    rec: ORec,
    procSt: (str, str) -> str, procRead: (str, str) -> int, // the service's takeover of s by t, in steps
    ren: str -> int,                              // a renewal of s's last entry in flight: the entry it read
    recAt: int -> ORec,                           // the records as they stood when the log ended at that place
    restored: bool,
    cut: int,                                     // the log's end after a loss of its newest part (0: none)
    tail: int -> OEnt,                            // the entries that that loss took, by their old place
    // The look versions, by (holder, name): each write of a look gives it a new one.
    lookVer: (str, str) -> int,
    procVer: (str, str) -> int,                   // the version of its look that the takeover read
    procPre: (str, str) -> bool,                  // at the note: the holder's last entry was a list (fault F2)
    procVia: (str, str) -> bool,                  // the attempt came from a retry or a pass
    retryHands: Set[int],                         // handovers written by such an attempt
    mv: int -> (str, str, str, int),              // replica r's move under way: (holder, new holder, name, version)
    notices: Set[(str, str, str, bool)],          // pass-moves-held: (asker, name, where it led, whether that one ran)
    took: Set[str],                               // names whose mail a handover took from a live session (P3)
    procAt: (str, str) -> int,                    // pass-moves-held: the log's end when the try read where s leads
    procSnap: (str, str) -> (Set[str], bool),     // t's record as that read found it, for the name's going out
    limit: Set[(str, str)],                       // (session, name): a take that P3's exception allows (case i)
    pend: Set[(str, str)],                        // its notice, which the session gets with its next receipt or heartbeat
    badRead: Set[(int, str)],                     // a page handed to a session that was neither the mailbox's own nor its chain's live end, as judged
    badWrite: Set[(str, str)],                    // (writer, name): an entry for a held name, written with no look of its own, away from the chain's end
    pages: Set[(int, str, bool)],                 // a judged page not handed yet, and if the copy was confirmed then
    resigned: Set[(str, str, int)],               // (B, former reader C, place p of B's sign-in): a look for B owed from then on
  }
  var o: OB

  // D is the fourth session of the profile "pmhD" (cases e and f); elsewhere it never runs and has no entry.
  pure val OS = Set("A", "B", "C", "D")
  // At most this many log entries after the start: the longest case needs five. With six, a complete run still had a
  // growing queue at depth 11 after two minutes.
  pure val APPEND = 5
  pure val NOENT: OEnt = { kind: "none", sess: "", to: "", num: 0 }
  pure def omax(a: int, b: int): int = if (a > b) a else b
  pure def lastOf(x: OB, s: str, q: int): int =
    1.to(q - 1).fold(0, (a, p) => if (p > a and x.log.get(p).sess == s and x.log.get(p).kind != "msg") p else a)
  pure def kindAt(x: OB, e: int): str = if (e == 0) "none" else x.log.get(e).kind
  pure def numAt(x: OB, e: int): int = if (e == 0) 0 else x.log.get(e).num
  pure def toAt(x: OB, e: int, n: str): str = if (kindAt(x, e) == "hand") x.log.get(e).to else n
  // A link from entry e to its target's entry f leads nowhere where f is an end by a move, or a handover older than e.
  pure def deadLink(x: OB, e: int, f: int): bool =
    kindAt(x, f) == "mend" or (kindAt(x, f) == "hand" and numAt(x, f) < numAt(x, e))
  pure def deadBox(n: str, prev: str): str = if (FAULT == "link-before-dead") prev else n
  // n's chain as the log stands below place q: the mailbox of a message of n there ("old": n is back on the old path,
  // the listener's), the session at its end ("" where it leads nowhere), the newest handover on the way, and n's own.
  // Four sessions make at most three links.
  type OWalk = { box: str, end: str, dead: bool, hands: int, own: int }
  pure def walk(x: OB, n: str, q: int): OWalk =
    val e0 = lastOf(x, n, q)
    val t1 = toAt(x, e0, n)
    val e1 = lastOf(x, t1, q)
    val t2 = toAt(x, e1, t1)
    val e2 = lastOf(x, t2, q)
    val t3 = toAt(x, e2, t2)
    val e3 = lastOf(x, t3, q)
    val h2 = omax(e0, e1)
    val h3 = omax(h2, e2)
    if (kindAt(x, e0) == "mend") { box: "old", end: "", dead: false, hands: 0, own: 0 }
    else if (kindAt(x, e0) != "hand") { box: n, end: n, dead: false, hands: 0, own: 0 }
    else if (deadLink(x, e0, e1)) { box: deadBox(n, n), end: "", dead: true, hands: e0, own: e0 }
    else if (kindAt(x, e1) != "hand") { box: t1, end: t1, dead: false, hands: e0, own: e0 }
    else if (deadLink(x, e1, e2)) { box: deadBox(n, t1), end: "", dead: true, hands: h2, own: e0 }
    else if (kindAt(x, e2) != "hand") { box: t2, end: t2, dead: false, hands: h2, own: e0 }
    else if (deadLink(x, e2, e3)) { box: deadBox(n, t2), end: "", dead: true, hands: h3, own: e0 }
    else if (kindAt(x, e3) != "hand") { box: t3, end: t3, dead: false, hands: h3, own: e0 }
    else { box: n, end: "", dead: true, hands: h3, own: e0 }
  // n's chain meets an end by a move: n, or a session on its way, is back on the old path.
  pure def viaMend(x: OB, n: str): bool =
    val e0 = lastOf(x, n, x.last + 1)
    val t1 = toAt(x, e0, n)
    val e1 = lastOf(x, t1, x.last + 1)
    val t2 = toAt(x, e1, t1)
    val e2 = lastOf(x, t2, x.last + 1)
    val e3 = lastOf(x, toAt(x, e2, t2), x.last + 1)
    Set(e0, e1, e2, e3).exists(e => kindAt(x, e) == "mend")
  pure def isReader(x: OB, s: str): bool =
    OS.contains(s) and x.live.get(s) and kindAt(x, lastOf(x, s, x.last + 1)) == "list"
  // Who reads mailbox y now ("" for nobody): the session at the end of its chain, if its own record names y (the read
  // service does it so).
  pure def readerOf(x: OB, y: str): str =
    val e = walk(x, y, x.last + 1).end
    if (isReader(x, e) and (e == y or x.rec.names.get(e).contains(y))) e else ""
  // A sign-in is a list at its first writing; a renewal keeps the number of the first writing.
  pure def signinOf(x: OB, r: str): int = 1.to(x.last).fold(0, (a, p) =>
    if (p > a and x.log.get(p).sess == r and x.log.get(p).kind == "list" and x.log.get(p).num == p) p else a)
  // The newest place for mailbox y and its reader r.
  pure def newest(x: OB, y: str, r: str): int =
    val w = walk(x, y, x.last + 1)
    val signin = signinOf(x, r)
    if (FAULT == "finished-kept") w.hands
    else if (FAULT == "later-link-ignored") omax(w.own, signin)
    else omax(w.hands, signin)
  pure def finished(x: OB, r: str, y: str): bool = x.finAt.get((r, y)) == newest(x, y, r)
  pure def handOf(x: OB, r: str): int =
    1.to(x.last).fold(0, (a, h) => if (h > a and x.log.get(h).kind == "hand" and x.log.get(h).sess == r) h else a)
  pure def ownReach(x: OB, r: str, p: int): bool = FAULT != "handover-only" or handOf(x, r) == 0 or p <= handOf(x, r)
  pure def held(x: OB, p: int): bool = OS.exists(r => x.lib.contains((p, r)) or x.open.contains((p, r)))
  pure def handledBy(x: OB, p: int, r: str): bool =
    x.lib.contains((p, r)) or x.open.contains((p, r)) or x.done.contains((p, r))
  // The service hands r a page of message p's mailbox: r is at the end of that mailbox's chain and its record names the
  // mailbox (`readerOf`). Fault P2A "read-named-mail" also hands r every copy whose name r's record holds, whatever the
  // chain; fault P2B "judge-by-names" judges by the record's names alone.
  pure def judged(x: OB, r: str, p: int): bool =
    val c = x.copies.get(p)
    if (FAULT == "read-named-mail") readerOf(x, c.box) == r or (isReader(x, r) and x.rec.names.get(r).contains(c.name))
    else if (FAULT == "judge-by-names") isReader(x, r) and (r == c.box or x.rec.names.get(r).contains(c.box))
    else readerOf(x, c.box) == r
  // P2's reader of a page: the mailbox's own session, or the live session at which the mailbox's chain ends.
  pure def rightReader(x: OB, r: str, p: int): bool =
    val b = x.copies.get(p).box
    r == b or (x.live.get(r) and walk(x, b, x.last + 1).end == r)
  // r may take the copy of message p now.
  pure def canRead(x: OB, r: str, p: int): bool =
    val c = x.copies.get(p)
    and {
      c.box != "old", r != "", judged(x, r, p), not(handledBy(x, p, r)),
      if (c.box == r) ownReach(x, r, p) else (not(finished(x, r, c.box)) and not(x.conf.contains(p))),
    }
  pure def reached(x: OB, p: int): bool = OS.exists(a => x.dlv.contains((p, a, "turn")))
  // Who is to get the message now: for a copy that came while its chain led nowhere, the next one who asks for the
  // named session's mail (the session at the end of its chain now); else the reader of its mailbox.
  pure def target(x: OB, p: int): str =
    val c = x.copies.get(p)
    if (c.box == "old") "" else if (c.dead) readerOf(x, c.name) else readerOf(x, c.box)
  // The word to a session that signs in over a handover covers each message stored from that handover until the
  // sign-in, for that session or for a session whose mail led through it as the log stood at the message, also where
  // fan-out copies it later. Fault Z16 covers the session's own name alone; fault Z17 only the copies that stood at the
  // sign-in (`told`).
  pure def ledThrough(x: OB, n: str, s: str, q: int): bool =
    val e0 = lastOf(x, n, q)
    val t1 = toAt(x, e0, n)
    val e1 = lastOf(x, t1, q)
    val t2 = toAt(x, e1, t1)
    val e2 = lastOf(x, t2, q)
    kindAt(x, e0) == "hand" and (t1 == s or (kindAt(x, e1) == "hand" and (t2 == s
      or (kindAt(x, e2) == "hand" and toAt(x, e2, t2) == s))))
  // Faults Z11 and Z12 leave the word at the sign-in out too: it alone tells A what either fault leaves stranded.
  pure val WORDLESS = Set("word-copies-at-signin", "link-before-dead", "handover-only")
  pure def toldOf(x: OB, p: int): bool =
    val n = x.copies.get(p).name
    x.told.contains(p) or (not(WORDLESS.contains(FAULT)) and x.words.exists(w => w._2 < p and p < w._3
      and (n == w._1 or (FAULT != "word-own-only" and ledThrough(x, n, w._1, p)))))
  pure def stranded(x: OB, p: int): bool = and {
    target(x, p) != "", not(reached(x, p)), not(held(x, p)), not(toldOf(x, p)), not(canRead(x, target(x, p), p)),
  }
  // After each change of the log or of a program: the readers that held a copy when they stopped being its reader, in
  // the library, open in the host, or on its way as a page that the service judged for them while they were the reader
  // (point 10: an answer sent to the reader of that moment cannot be called back).
  pure def changed(x: OB, y: OB): OB = { ...y, openAtChange: y.openAtChange.union(x.lib.union(x.open)
    .union(x.pages.map(t => (t._1, t._2))).filter(t =>
    readerOf(x, x.copies.get(t._1).box) == t._2 and readerOf(y, y.copies.get(t._1).box) != t._2)) }
  pure def appended(x: OB, e: OEnt): OB = { ...x, log: x.log.put(x.last + 1, { ...e, num: x.last + 1 }), last: x.last + 1 }
  pure def roomFor(x: OB): bool = x.last < x.base + APPEND
  // The entries of a kind that were written first after the start (not renewals).
  pure def countOf(x: OB, k: str, s: str): int = (x.base + 1).to(x.last)
    .filter(p => x.log.get(p).kind == k and x.log.get(p).sess == s and x.log.get(p).num == p).size()
  pure def lst(s: str): OEnt = { kind: "list", sess: s, to: "", num: 0 }
  pure def hnd(s: str, t: str): OEnt = { kind: "hand", sess: s, to: t, num: 0 }
  pure val PAIRS = Set(("B", "A"), ("C", "B"))
  // In "pmhD" D also takes C and asks for B (case h2), and C asks for A (cases g and h). "pmhDC" is "pmhD" where C may
  // also sign in again (VP3's "the session at the end of the chain runs again").
  pure def heldD(x: OB): bool = Set("pmhD", "pmhDC").contains(x.prof)
  pure def pairsOf(x: OB): Set[(str, str)] =
    if (heldD(x)) Set(("B", "A"), ("C", "B"), ("D", "C"), ("C", "A"), ("D", "B")) else PAIRS
  pure def splitOn(x: OB): bool = Set("wayC", "wayRetry", "wayAll", "pm", "pmD", "pmh", "pmhD", "pmhDC").contains(x.prof)
  // The variant "pass-moves": a look is done only once the chain leads to its holder, read after the handover's write;
  // the pass of each minute moves on a look whose holder was replaced; a look is deleted only on the condition of the
  // version that was read; a sign-in over a handover notes an open look for the former reader. Profile "pmD" also lets
  // B sign in again (case d).
  pure def varOn(x: OB): bool = Set("pm", "pmD", "pmh", "pmhD", "pmhDC").contains(x.prof)
  // The variant "pass-moves-held": after the note the service reads the asking session's record, and then where the
  // name leads; if it leads to another session, live or gone, nothing is written; if the record names that session too,
  // the name and its look stay until the look for that session is done; else the name goes out on the condition that
  // the record has not changed since it was read, the look is done, and the asker is told where the mail went (tHeld,
  // tOut). The look is done once the name leads to a session. Profile "pmhD" adds D, C's and D's ends, B's sign-ins,
  // C's asks for A, D's for B, and a second start from A replaced by B and B by C (cases e and f in fewer entries).
  pure def heldOn(x: OB): bool = Set("pmh", "pmhD", "pmhDC").contains(x.prof)
  pure val NOMV = ("", "", "", 0)
  pure def addLook(x: OB, k: (str, str)): OB =
    { ...x, rec: { ...x.rec, looks: x.rec.looks.union(Set(k)) }, lookVer: x.lookVer.set(k, x.lookVer.get(k) + 1) }
  // Fault F8 "unversioned-delete" deletes without the condition.
  pure def delLook(x: OB, k: (str, str), v: int): OB =
    if (FAULT == "unversioned-delete" or x.lookVer.get(k) == v) { ...x, rec: { ...x.rec, looks: x.rec.looks.exclude(Set(k)) } }
    else x
  pure def renewOn(x: OB): bool = Set("wayRenew", "wayAll").contains(x.prof)
  pure def restoreOn(x: OB): bool = Set("wayRestore", "wayAll").contains(x.prof)
  // The records by log place serve only the restore.
  pure def withRec(x: OB, r: ORec): OB = { ...x, rec: r, recAt: if (restoreOn(x)) x.recAt.put(x.last, r) else x.recAt }
  // A record copied into t's: the mark of each name that comes along goes with it, unless t held the name already; a
  // try of t's own for s takes the mark off s.
  pure def noted(r: ORec, t: str, s: str): ORec =
    { ...r, names: r.names.set(t, r.names.get(t).union(Set(s)).union(r.names.get(s))),
      marks: r.marks.set(t, r.marks.get(t).exclude(Set(s)).union(r.marks.get(s).exclude(r.names.get(t)))),
      own: r.own.set(t, r.own.get(t).union(Set(s))) }
  // s's last entry is a handover that leads to an entry older than itself.
  pure def olderAt(x: OB, s: str): bool =
    val e = lastOf(x, s, x.last + 1)
    val f = lastOf(x, toAt(x, e, s), x.last + 1)
    kindAt(x, e) == "hand" and kindAt(x, f) == "hand" and numAt(x, f) < numAt(x, e)
  // A message waits while its session's chain leads nowhere, and a session that runs with its list standing holds that
  // session in its record.
  pure def orphan(x: OB, p: int): bool =
    val c = x.copies.get(p)
    and {
      c.box != "old", not(reached(x, p)), not(toldOf(x, p)), walk(x, c.name, x.last + 1).dead,
      OS.exists(r => isReader(x, r) and x.rec.names.get(r).contains(c.name)),
    }
  pure def procIdle(x: OB): bool = tuples(OS, OS).forall(t => x.procSt.get(t) == "idle") and Set(1, 2).forall(r => x.mv.get(r) == NOMV)
  // A look waits on purpose while the session it is for runs: that session's end is the step that takes it on. In
  // "pass-moves-held" a look also waits while its name leads to a running session that the holder's record names and
  // the holder's look for that one is open: the name and its look stay until that look is done. Every other open look
  // is active.
  pure def waits(x: OB, l: (str, str)): bool =
    val e = walk(x, l._2, x.last + 1).end
    x.live.get(l._2) or (e != "" and e != l._2 and e != l._1 and x.live.get(e) and x.rec.names.get(l._1).contains(e)
      and x.rec.looks.contains((l._1, e)))
  pure def activeLooks(x: OB): Set[(str, str)] = x.rec.looks.filter(l => not(waits(x, l)))
  pure def quiet(x: OB): bool = activeLooks(x) == Set() and procIdle(x)
  pure def replacedName(x: OB, n: str): bool = x.rec.closed.get(n) or kindAt(x, lastOf(x, n, x.last + 1)) == "hand"
  // P1's three places for an unread message: a mailbox that a live session reads, somebody told, or no live session
  // holds the name. VP1 reads the third place as first written ("so the next one who asks gets it"). P1 is VP1R: "or
  // the session at the end of the name's chain is gone, and whoever replaces it gets the mail: the chain ends at the
  // name itself, or at a gone session whose own record names it. No live session holds the name then, but for one to
  // which it came only along with a try that ended "out" and was answered so." VP1S, kept only as an observation, also
  // counts a chain that leads nowhere.
  pure def replacerGets(x: OB, n: str, nowhere: bool): bool =
    val e = walk(x, n, x.last + 1).end
    e == n or (e != "" and not(x.live.get(e)) and x.rec.names.get(e).contains(n)) or (nowhere and e == "")
  pure def gonePlace(x: OB, n: str): bool =
    val e = walk(x, n, x.last + 1).end
    and {
      e != "", not(x.live.get(e)), e == n or x.rec.names.get(e).contains(n),
      not(OS.exists(h => x.live.get(h) and x.rec.names.get(h).contains(n) and not(x.rec.marks.get(h).contains(n)))),
    }
  // k: 0 the third place as first written, 1 VP1S, 2 VP1R.
  pure def placedBy(x: OB, p: int, k: int): bool =
    val c = x.copies.get(p)
    val r = readerOf(x, c.box)
    or {
      reached(x, p), toldOf(x, p), held(x, p), r != "" and canRead(x, r, p),
      if (k == 2) gonePlace(x, c.name)
      else not(OS.exists(h => x.live.get(h) and x.rec.names.get(h).contains(c.name))) and (k == 0 or replacerGets(x, c.name, true)),
    }
  pure def placed(x: OB, p: int): bool = placedBy(x, p, 0)
  pure def holdsOK(x: OB, s: str): bool =
    OS.forall(r => not(x.live.get(r) and x.rec.names.get(r).contains(s)) or walk(x, s, x.last + 1).end == r)
  // A pass can take the look on now: as an ordinary look of its holder, or (pass-moves) by moving it on.
  pure def passOk(x: OB, t: str, s: str): bool =
    val u = walk(x, t, x.last + 1).end
    or {
      not(x.rec.closed.get(t)) and kindAt(x, lastOf(x, t, x.last + 1)) == "list" and not(x.live.get(s))
        and Set("list", "hand").contains(kindAt(x, lastOf(x, s, x.last + 1))),
      FAULT != "replaced-left-alone" and kindAt(x, lastOf(x, t, x.last + 1)) == "hand" and isReader(x, u),
    }

  pure def ostart(p: str, es: List[OEnt], live: str -> bool, r: ORec): OB = {
    log: 1.to(es.length()).mapBy(q => { ...es[q - 1], num: q }), last: es.length(), base: es.length(),
    fp: es.length(), live: live, copies: Map(), lib: Set(), open: Set(), done: Set(), conf: Set(), dlv: Set(),
    told: Set(), words: Set(), openAtChange: Set(), lateTurn: Set(), finAt: tuples(OS, OS).mapBy(t => -1), prof: p, rec: r,
    procSt: tuples(OS, OS).mapBy(t => "idle"), procRead: tuples(OS, OS).mapBy(t => -1), ren: OS.mapBy(s => -1),
    recAt: Map(es.length() -> r), restored: false, cut: 0, tail: Map(), lookVer: tuples(OS, OS).mapBy(t => 0),
    procVer: tuples(OS, OS).mapBy(t => 0), procPre: tuples(OS, OS).mapBy(t => false),
    procVia: tuples(OS, OS).mapBy(t => false), retryHands: Set(), mv: Map(1 -> NOMV, 2 -> NOMV), notices: Set(),
    took: Set(), procAt: tuples(OS, OS).mapBy(t => 0), procSnap: tuples(OS, OS).mapBy(t => (Set(), false)), limit: Set(),
    pend: Set(), badRead: Set(), badWrite: Set(), pages: Set(), resigned: Set(),
  }
  // A was replaced by B and B by C: B's record holds A, C's holds B and A, and A's and B's are closed. In the second
  // dead end too, since A's handover to B can only stand where A was noted in B's record before C closed it.
  pure val REPLACED: ORec = { names: Map("A" -> Set(), "B" -> Set("A"), "C" -> Set("B", "A"), "D" -> Set()),
    closed: Map("A" -> true, "B" -> true, "C" -> false, "D" -> false), looks: Set(), marks: OS.mapBy(s => Set()),
    own: Map("A" -> Set(), "B" -> Set("A"), "C" -> Set("B"), "D" -> Set()) }
  action oinitWith(older: bool): bool = o' = ostart(if (older) "older" else "chain",
    if (older) [lst("A"), lst("B"), lst("C"), hnd("B", "C"), hnd("A", "B")]
    else [lst("A"), lst("B"), lst("C"), hnd("A", "B"), hnd("B", "C")],
    Map("A" -> false, "B" -> false, "C" -> true, "D" -> false), REPLACED)
  action oinit: bool = nondet older = Set(true, false).oneOf() oinitWith(older)
  // The ways into an older handover start from the three lists, with A gone and B and C running.
  pure val NOREC: ORec = { names: OS.mapBy(s => Set()), closed: OS.mapBy(s => false), looks: Set(), marks: OS.mapBy(s => Set()),
    own: OS.mapBy(s => Set()) }
  action oinitWay(p: str): bool = o' = ostart(p, [lst("A"), lst("B"), lst("C")],
    Map("A" -> false, "B" -> true, "C" -> true, "D" -> false), NOREC)
  // "pmhD" starts from the four lists with A gone (cases d and g), or from A replaced by B and B by C, with C and D
  // running.
  action oinitHeldP(p: str, chain: bool): bool = o' = if (chain)
      ostart(p, [lst("A"), lst("B"), lst("C"), lst("D"), hnd("A", "B"), hnd("B", "C")],
        Map("A" -> false, "B" -> false, "C" -> true, "D" -> true), REPLACED)
    else ostart(p, [lst("A"), lst("B"), lst("C"), lst("D")],
      Map("A" -> false, "B" -> true, "C" -> true, "D" -> true), NOREC)
  action oinitHeld(chain: bool): bool = oinitHeldP("pmhD", chain)
  action oinitHeldD: bool = nondet chain = Set(true, false).oneOf() oinitHeld(chain)
  // A message for A or for B, at most one each.
  action omsg(n: str): bool = all {
    roomFor(o), n != "C", n != "D", 1.to(o.last).forall(p => not(o.log.get(p).kind == "msg" and o.log.get(p).sess == n)),
    o' = appended(o, { kind: "msg", sess: n, to: "", num: 0 }),
  }
  // A sign-in: a program starts or is opened again, or a session on the old path moves over again. It writes the
  // session's own list, also over a handover; over a handover the session is told where its mail went meanwhile, and in
  // the variants an open look is noted for the former reader, the session at the end of its chain. B signs in at most
  // twice, A and C once (C twice in "pmhDC"), D never.
  action osignin(s: str): bool =
    val over = kindAt(o, lastOf(o, s, o.last + 1)) == "hand"
    val f = walk(o, s, o.last + 1).end
    val y0 = appended({ ...o, live: o.live.set(s, true) }, lst(s))
    val y = if (varOn(o) and over and f != "" and f != s) addLook(y0, (f, s)) else y0
    val went = y.copies.keys().filter(p => y.copies.get(p).name == s and not(y.copies.get(p).dead) and y.copies.get(p).box != s)
    all {
      roomFor(o), s != "D", countOf(o, "list", s) < (if (s == "B" or (s == "C" and o.prof == "pmhDC")) 2 else 1),
      not(o.live.get(s)) or kindAt(o, lastOf(o, s, o.last + 1)) == "mend",
      o' = changed(o, withRec({ ...y, told: if (over) y.told.union(went) else y.told,
        resigned: if (varOn(o) and over and f != "" and f != s) y.resigned.union(Set((s, f, o.last + 1))) else y.resigned,
        words: if (over) y.words.union(Set((s, lastOf(o, s, o.last + 1), o.last + 1))) else y.words },
        { ...y.rec, closed: y.rec.closed.set(s, false) })),
    }
  // A move back to the old path: the end by the move. The unread mail of the mailboxes that the session read does not
  // go back, and its agent is told (the way back's letter, which module wayAWayBack checks).
  action oback(s: str): bool =
    val y = appended(o, { kind: "mend", sess: s, to: "", num: 0 })
    val unread = o.copies.keys().filter(p => readerOf(o, o.copies.get(p).box) == s and not(reached(o, p)))
    all {
      roomFor(o), s != "A", countOf(o, "mend", s) < 1, isReader(o, s),
      o' = changed(o, { ...y, told: y.told.union(unread) }),
    }
  // A's or B's program ends, in "pmhD" also C's and D's. Its library forgets what it holds; what its host has open
  // stays unconfirmed.
  action oend(s: str): bool = all {
    s != "D" or heldD(o), s != "C" or heldD(o), o.live.get(s),
    o' = changed(o, { ...o, live: o.live.set(s, false), lib: o.lib.filter(t => t._2 != s), pages: o.pages.filter(t => t._2 != s) }),
  }
  // t takes s over once s has gone, in one step: C takes B back after the five minutes; in the ways' profiles also B
  // takes A.
  action otake(t: str, s: str): bool = all {
    not(splitOn(o)), roomFor(o), PAIRS.contains((t, s)), countOf(o, "hand", s) < 1,
    (t, s) == ("C", "B") or not(Set("chain", "older").contains(o.prof)),
    not(o.live.get(s)), kindAt(o, lastOf(o, s, o.last + 1)) == "list", isReader(o, t),
    o' = changed(o, withRec({ ...appended(o, hnd(s, t)), badWrite: if (badW(o, t, s)) o.badWrite.union(Set((t, s))) else o.badWrite,
        resigned: o.resigned.filter(r => r._1 != s or not(takenAbove(appended(o, hnd(s, t)), s, r._3))) },
      { ...noted(o.rec, t, s), closed: o.rec.closed.set(s, true) })),
  }
  // The ways into a handover that leads to an older entry: the takeover in its steps, a replica going through an open
  // look again, a renewal that keeps its first number, and a restore of the log and of the records from different
  // moments. Step 1: t's own list stands; the service reads s's last entry, sees s gone, notes an open look and closes
  // s's record.
  action tStart(t: str, s: str): bool =
    val e = lastOf(o, s, o.last + 1)
    val y = addLook(o, (t, s))
    all {
      splitOn(o), pairsOf(o).contains((t, s)), o.procSt.get((t, s)) == "idle", not(o.rec.looks.contains((t, s))),
      not(o.live.get(s)),
      // In the variant B's service may go on after B's program ended (the late look), and a session that signed in
      // again asks for a name whose chain does not lead to it.
      if (varOn(o)) and {
        kindAt(o, lastOf(o, t, o.last + 1)) == "list", Set("list", "hand").contains(kindAt(o, e)),
        walk(o, s, o.last + 1).end != t,
      } else and { isReader(o, t), kindAt(o, e) == "list", countOf(o, "hand", s) < 1 },
      o' = withRec({ ...y, procSt: o.procSt.set((t, s), "closed"), procRead: o.procRead.set((t, s), e),
          procVia: o.procVia.set((t, s), false), procVer: o.procVer.set((t, s), y.lookVer.get((t, s))) },
        { ...y.rec, closed: o.rec.closed.set(s, true) }),
    }
  // Step 2: the name, with every name of the closed record, goes into t's record; a closed record takes no more names.
  // In the variants the refusal ends the attempt and the look stays.
  action tNote(t: str, s: str): bool =
    val refused = o.rec.closed.get(t) and not(o.rec.names.get(t).contains(s))
    all {
      o.procSt.get((t, s)) == "closed", varOn(o) or not(refused),
      o' = if (refused) { ...o, procSt: o.procSt.set((t, s), "idle") }
        else withRec({ ...o, procSt: o.procSt.set((t, s), "noted"), procPre: if (FAULT == "chain-before-write")
          o.procPre.set((t, s), kindAt(o, lastOf(o, t, o.last + 1)) == "list") else o.procPre }, noted(o.rec, t, s)),
    }
  // "pass-moves-held", before the write: the service reads t's record, and then where the name leads. To t: the look is
  // done. To another session, live or gone: nothing is written; if t's record names that session too, the name and its
  // look stay until t's look for that one is done; else the name is to go out (tOut). Else the write follows, and the
  // log's end is kept for P3's exception. Faults: F9 "write-over-live" writes where the name leads to another live
  // session; F10 "out-whatever" lets the name go out whatever else the record holds; F11 "done-while-named" ends the
  // look while the record names that session; F12 "older-left" ends the look where the name leads nowhere by an older
  // handover, and writes nothing.
  action tHeld(t: str, s: str): bool =
    val end = walk(o, s, o.last + 1).end
    val other = end != "" and end != s and end != t
    val named = o.rec.names.get(t).contains(end) and FAULT != "out-whatever"
    val y = { ...o, procSt: o.procSt.set((t, s), "idle") }
    all {
      heldOn(o), o.procSt.get((t, s)) == "noted",
      o' = if (end == t) delLook(y, (t, s), o.procVer.get((t, s)))
        else if (other and FAULT == "write-over-live" and o.live.get(end))
          { ...o, procSt: o.procSt.set((t, s), "checked"), procAt: o.procAt.set((t, s), o.last) }
        else if (other and named) (if (FAULT == "done-while-named") delLook(y, (t, s), o.procVer.get((t, s))) else y)
        else if (other) { ...o, procSt: o.procSt.set((t, s), "out"),
          procSnap: o.procSnap.set((t, s), (o.rec.names.get(t), o.rec.closed.get(t))) }
        else if (end == "" and FAULT == "older-left") delLook(y, (t, s), o.procVer.get((t, s)))
        else { ...o, procSt: o.procSt.set((t, s), "checked"), procAt: o.procAt.set((t, s), o.last) },
    }
  // The name goes out of t's record on the condition that the record has not changed since it was read; then the look
  // is done, and t is told once where the mail went. Else the attempt ends and the look stays. A name that came only
  // along with s's record gets the mark of P1's check (`marks`); one that t also holds by a try of its own, or that
  // came along with another try of t's that stands, gets none. Fault P1N "out-unanswered" leaves t unanswered, so no
  // mark.
  action tOut(t: str, s: str): bool =
    val end = walk(o, s, o.last + 1).end
    val same = o.procSnap.get((t, s)) == (o.rec.names.get(t), o.rec.closed.get(t))
    val y = { ...o, procSt: o.procSt.set((t, s), "idle"), procSnap: o.procSnap.set((t, s), (Set(), false)) }
    val left = o.rec.names.get(t).exclude(Set(s))
    val own = o.rec.own.get(t).exclude(Set(s))
    val also = own.union(own.map(m => o.rec.names.get(m)).flatten())
    val mk = if (FAULT == "out-unanswered") o.rec.marks.get(t).exclude(Set(s))
      else o.rec.marks.get(t).exclude(Set(s)).union(o.rec.names.get(s).intersect(left).exclude(also))
    all {
      o.procSt.get((t, s)) == "out",
      o' = if (same) delLook(withRec({ ...y, notices: o.notices.union(Set((t, s, end, end != "" and o.live.get(end)))) },
          { ...o.rec, names: o.rec.names.set(t, left), marks: o.rec.marks.set(t, mk), own: o.rec.own.set(t, own) }),
          (t, s), o.procVer.get((t, s)))
        else y,
    }
  // The notice of P3's exception: r gets it with its next receipt or heartbeat.
  action obeat(r: str, n: str): bool =
    val end = walk(o, n, o.last + 1).end
    all {
      o.pend.contains((r, n)), o.live.get(r),
      o' = { ...o, pend: o.pend.exclude(Set((r, n))), notices: o.notices.union(Set((r, n, end, end != "" and o.live.get(end)))) },
    }
  // Step 3: the handover, on the condition that s's last entry is still the one read. In the design the look is then
  // done; in the variant step 4 reads the chain first (fault F7 "done-at-write" keeps the design's step). If the write
  // fails, the look stays open.
  action tWrite(t: str, s: str): bool =
    val ok = lastOf(o, s, o.last + 1) == o.procRead.get((t, s))
    val doneNow = not(varOn(o)) or FAULT == "done-at-write"
    val w0 = { ...appended(o, hnd(s, t)), procSt: o.procSt.set((t, s), if (doneNow) "idle" else "written"),
      retryHands: if (o.procVia.get((t, s))) o.retryHands.union(Set(o.last + 1)) else o.retryHands,
      badWrite: if (badW(o, t, s)) o.badWrite.union(Set((t, s))) else o.badWrite,
      resigned: o.resigned.filter(r => r._1 != s or not(takenAbove(appended(o, hnd(s, t)), s, r._3))) }
    val moved = tookFrom(o, w0)
    // P3's exception: the session that the mail is taken from signed in after this try read where the name leads (case
    // i). That session gets a notice.
    val exc = moved.filter(n => heldOn(o) and signinOf(o, walk(o, n, o.last + 1).end) > o.procAt.get((t, s)))
    val told = exc.map(n => (walk(o, n, o.last + 1).end, n))
    val w = { ...w0, took: o.took.union(moved.exclude(exc)), limit: o.limit.union(told), pend: o.pend.union(told),
      procAt: o.procAt.set((t, s), 0) }
    all {
      o.procSt.get((t, s)) == (if (heldOn(o)) "checked" else "noted"), roomFor(o) or not(ok),
      o' = if (ok) changed(o, if (doneNow) withRec(w, { ...o.rec, looks: o.rec.looks.exclude(Set((t, s))) }) else w)
        else { ...o, procSt: o.procSt.set((t, s), "idle"), procAt: o.procAt.set((t, s), 0) },
    }
  // Variant step 4 (rule 1): read s's chain at the leader; the look is done only once it leads to t itself. In
  // "pass-moves-held" it is done only once s's newest entry is a handover whose chain leads to a running session, or to
  // a gone session whose own record names s (`takenAbove`): s's own running, or its own list as its newest entry, does
  // not end it, and the next pass goes on, for t or for the session at the end of t's chain. There the read at the
  // leader and the delete of the look are two operations, between which a sign-in can note the look again: a look
  // judged done waits in "judged" for `tDelete`, on the version read at the start; one judged not done ends the try at
  // once. Faults F1 "done-anybody" (to anybody, on "pass-moves"), F2 "chain-before-write" (the holder's last entry as
  // read at the note) and "own-list-ends-look" (on "pass-moves-held", a chain that ends at any session, s itself too).
  action tCheck(t: str, s: str): bool =
    val end = walk(o, s, o.last + 1).end
    val done = if (FAULT == "chain-before-write") o.procPre.get((t, s))
      else if (heldOn(o)) (if (FAULT == "own-list-ends-look") end != "" else takenAbove(o, s, 0))
      else if (FAULT == "done-anybody") end != "" else end == t
    val y = { ...o, procSt: o.procSt.set((t, s), "idle") }
    all {
      varOn(o), o.procSt.get((t, s)) == "written",
      o' = if (done and heldOn(o)) { ...o, procSt: o.procSt.set((t, s), "judged") }
        else if (done) delLook(y, (t, s), o.procVer.get((t, s))) else y,
    }
  action tDelete(t: str, s: str): bool = all {
    o.procSt.get((t, s)) == "judged",
    o' = delLook({ ...o, procSt: o.procSt.set((t, s), "idle") }, (t, s), o.procVer.get((t, s))),
  }
  // A replica goes through an open look once a minute: it reads s's last entry again and goes on from step 2.
  action tRetry(t: str, s: str): bool =
    val e = lastOf(o, s, o.last + 1)
    all {
      Set("wayRetry", "wayAll").contains(o.prof), o.rec.looks.contains((t, s)), o.procSt.get((t, s)) == "idle",
      not(o.live.get(s)), kindAt(o, e) == "list",
      o' = { ...o, procSt: o.procSt.set((t, s), "closed"), procRead: o.procRead.set((t, s), e),
        procVia: o.procVia.set((t, s), true) },
    }
  // The service stops in the middle of a takeover; its open look stays.
  action tStop(t: str, s: str): bool = all {
    varOn(o) or Set("wayRetry", "wayAll").contains(o.prof), o.procSt.get((t, s)) != "idle",
    o' = { ...o, procSt: o.procSt.set((t, s), "idle"), procAt: o.procAt.set((t, s), 0),
      procSnap: o.procSnap.set((t, s), (Set(), false)) },
  }
  // Variant: the pass takes an open look of a holder that was not replaced as an ordinary look, from step 2.
  action pStart(t: str, s: str): bool =
    val e = lastOf(o, s, o.last + 1)
    all {
      varOn(o), o.rec.looks.contains((t, s)), o.procSt.get((t, s)) == "idle", not(o.rec.closed.get(t)),
      kindAt(o, lastOf(o, t, o.last + 1)) == "list", not(o.live.get(s)), Set("list", "hand").contains(kindAt(o, e)),
      o' = { ...o, procSt: o.procSt.set((t, s), "closed"), procRead: o.procRead.set((t, s), e),
        procVia: o.procVia.set((t, s), true), procVer: o.procVer.set((t, s), o.lookVer.get((t, s))) },
    }
  // Variant: replica r moves on a look whose holder was replaced and whose entry leads to a session that runs: it
  // writes the new holder's look, then deletes the old one on the condition of the version it read. Faults F3
  // "replaced-left-alone" (no move) and F4 "delete-before-write" (the other order).
  action pMove1(r: int, t: str, s: str): bool =
    val u = walk(o, t, o.last + 1).end
    val v = o.lookVer.get((t, s))
    val y = if (FAULT == "delete-before-write") delLook(o, (t, s), v) else addLook(o, (u, s))
    all {
      varOn(o), FAULT != "replaced-left-alone", o.mv.get(r) == NOMV, o.rec.looks.contains((t, s)),
      kindAt(o, lastOf(o, t, o.last + 1)) == "hand", isReader(o, u),
      o' = { ...y, mv: o.mv.set(r, (t, u, s, v)) },
    }
  action pMove2(r: int): bool =
    val m = o.mv.get(r)
    val y = if (FAULT == "delete-before-write") addLook(o, (m._2, m._3)) else delLook(o, (m._1, m._3), m._4)
    all { m != NOMV, o' = { ...y, mv: o.mv.set(r, NOMV) } }
  action mStop(r: int): bool = all { o.mv.get(r) != NOMV, o' = { ...o, mv: o.mv.set(r, NOMV) } }
  // A renewal reads s's last entry, a handover whose chain leads to a session that runs, or a list (also once more
  // after the session has gone), and writes it again with the number of its first writing if it is still the last.
  // Fault "renewal-new-number" gives the renewal a new number.
  action renRead(s: str): bool =
    val e = lastOf(o, s, o.last + 1)
    all {
      renewOn(o), o.ren.get(s) < 0,
      kindAt(o, e) == "list" or (kindAt(o, e) == "hand" and isReader(o, walk(o, s, o.last + 1).end)),
      o' = { ...o, ren: o.ren.set(s, e) },
    }
  action renWrite(s: str): bool =
    val e = o.ren.get(s)
    val ok = e > 0 and lastOf(o, s, o.last + 1) == e
    val again = if (e <= 0) NOENT else if (FAULT == "renewal-new-number") { ...o.log.get(e), num: o.last + 1 }
      else o.log.get(e)
    all {
      e > 0, roomFor(o) or not(ok),
      o' = if (ok) changed(o, { ...o, log: o.log.put(o.last + 1, again), last: o.last + 1, ren: o.ren.set(s, -1) })
        else { ...o, ren: o.ren.set(s, -1) },
    }
  // A restore of the log to its first k entries, under a new identity whose numbers go on after k, and of the records
  // as they stood when the log ended at j, which may be another moment. Every writer is held, so no step in flight
  // lands after it; an open look in the restored records is gone through again. At most once, before any message.
  action orestore(k: int, j: int): bool = all {
    restoreOn(o), not(o.restored), 1.to(o.last).forall(p => o.log.get(p).kind != "msg"), o.recAt.keys().contains(j),
    3 <= k, k <= o.last,
    o' = changed(o, { ...o, log: 1.to(k).mapBy(p => o.log.get(p)), last: k, fp: if (o.fp < k) o.fp else k,
      rec: o.recAt.get(j), procSt: tuples(OS, OS).mapBy(t => "idle"), procRead: tuples(OS, OS).mapBy(t => -1),
      ren: OS.mapBy(s => -1), restored: true }),
  }
  // A list that the read service writes back from its copy counts from its own new number: the library sends it again
  // with first_write. An end or a handover keeps the number of its first writing where that lies at or below the end
  // that the log had after the loss, also under a new identity of the log, and gets its new number otherwise. They go
  // back in the order of their first writings. Fault WB1 "writeback-order" writes them back in the other order; WB2
  // "writeback-keeps-number" keeps every number.
  pure def byFirst(es: List[OEnt]): List[OEnt] =
    range(1, es.foldl(0, (a, e) => omax(a, e.num)) + 1).foldl([], (l, n) => l.concat(es.select(e => e.num == n)))
  pure def writtenBack(x: OB, es: List[OEnt], end: int): OB =
    val order = if (FAULT == "writeback-order") byFirst(es).foldl([], (l, e) => [e].concat(l)) else byFirst(es)
    order.foldl(x, (y, e) => if (FAULT == "writeback-keeps-number" or (e.kind != "list" and e.num <= end))
      { ...y, log: y.log.put(y.last + 1, e), last: y.last + 1 } else appended(y, e))
  // A loss of the whole log: the log comes back under a new identity whose numbers go on after the old ones, with the
  // session records standing; the read service writes back each session's newest list-subject entry, as what it was (a
  // list, an end by a move, a handover). The end after the loss is the old last number, so each end and handover keeps
  // its number, and each list takes its new one. Fan-out has copied every message first, and no step is under way (the
  // loss of messages and the service's own races stay out). At most once (`restored`).
  pure def newestOf(x: OB, s: str): int = lastOf(x, s, x.last + 1)
  action ologLoss: bool =
    val es = OS.filter(s => newestOf(o, s) > 0).fold([], (l, s) => l.append(o.log.get(newestOf(o, s))))
    all {
      not(o.restored), o.cut == 0, o.fp == o.last, procIdle(o), o.last + es.length() <= o.base + APPEND,
      o' = changed(o, { ...writtenBack(o, es, o.last), restored: true }),
    }
  // A loss of the log's newest part without a new identity (scripted only, outside TLC's step): the log keeps its first
  // k entries and gives the numbers above k again, with the session records standing. Messages may be stored before the
  // read service writes the lost entries back (`owriteBack`). The loss of messages and the service's own races stay
  // out, as above.
  action olose(k: int): bool = all {
    not(o.restored), o.cut == 0, o.fp == o.last, procIdle(o), 3 <= k, k < o.last,
    (k + 1).to(o.last).forall(p => o.log.get(p).kind != "msg"),
    o' = changed(o, { ...o, log: 1.to(k).mapBy(p => o.log.get(p)), last: k, fp: k, cut: k,
      tail: (k + 1).to(o.last).mapBy(p => o.log.get(p)) }),
  }
  // Each session's newest list-subject entry that the loss took, unless the log holds a newer one of it by now.
  action owriteBack: bool =
    val lostOf = OS.filter(s => o.tail.keys().exists(p => o.tail.get(p).sess == s)
      and (o.cut + 1).to(o.last).forall(p => o.log.get(p).sess != s or o.log.get(p).kind == "msg"))
    val es = lostOf.fold([], (l, s) =>
      l.append(o.tail.get(o.tail.keys().filter(p => o.tail.get(p).sess == s).fold(0, (a, p) => omax(a, p)))))
    all {
      o.cut > 0, not(o.restored), procIdle(o), o.last + es.length() <= o.base + APPEND,
      o' = changed(o, { ...writtenBack(o, es, o.cut), restored: true }),
    }
  // Fan-out copies the next entry of the log; a message goes where its chain led at its place.
  action ofan: bool =
    val e = if (o.fp < o.last) o.log.get(o.fp + 1) else NOENT
    val w = walk(o, e.sess, o.fp + 1)
    all {
      o.fp < o.last,
      o' = { ...o, fp: o.fp + 1,
        copies: if (e.kind == "msg") o.copies.put(o.fp + 1, { name: e.sess, box: w.box, dead: w.dead }) else o.copies },
    }
  // P2's writes: a live session t writes an entry for s while it holds s, with no look of its own for s, and s's chain
  // ends elsewhere. A gone session's service writing on a try still under way is no such write (P2 speaks of a live
  // session).
  pure def badW(x: OB, t: str, s: str): bool = x.live.get(t) and x.rec.names.get(t).contains(s)
    and not(x.rec.looks.contains((t, s))) and walk(x, s, x.last + 1).end != t
  // The service hands r a page that it has judged (`olook` then `opage`, or both at once here): a reader's library
  // takes a copy; a copy that was confirmed when the service judged the page (`c`) is a card.
  pure def handed(x: OB, r: str, p: int, c: bool): OB =
    if (c) { ...x, done: x.done.union(Set((p, r))), dlv: x.dlv.union(Set((p, r, "card"))) }
    else { ...x, lib: x.lib.union(Set((p, r))) }
  pure def lookedAt(x: OB, r: str, p: int): OB =
    if (rightReader(x, r, p)) x else { ...x, badRead: x.badRead.union(Set((p, r))) }
  action ofetch(r: str, p: int): bool = all {
    o.copies.keys().contains(p), canRead(o, r, p),
    o' = handed(lookedAt(o, r, p), r, p, o.conf.contains(p)),
  }
  // The service judges the page, and the chain may change before the page is handed; the receipt is judged anew
  // (`orcpt`). A page goes only to the connection that asked: none after its program ended. The page keeps what the
  // service judged at the look, whether the copy was confirmed then; it is handed by that word.
  action olook(r: str, p: int): bool = all {
    o.copies.keys().contains(p), canRead(o, r, p), not(o.pages.exists(t => t._1 == p and t._2 == r)),
    o' = { ...lookedAt(o, r, p), pages: o.pages.union(Set((p, r, o.conf.contains(p)))) },
  }
  action opage(r: str, p: int): bool = all {
    o.pages.exists(t => t._1 == p and t._2 == r), o.live.get(r), not(handledBy(o, p, r)),
    o' = { ...handed(o, r, p, o.pages.exists(t => t._1 == p and t._2 == r and t._3)),
      pages: o.pages.filter(t => not(t._1 == p and t._2 == r)) },
  }
  // The library gives the copy to the host, which acts on it: a turn of the agent.
  action ogive(r: str, p: int): bool = all {
    o.lib.contains((p, r)),
    o' = { ...o, lib: o.lib.exclude(Set((p, r))), open: o.open.union(Set((p, r))), dlv: o.dlv.union(Set((p, r, "turn"))),
      lateTurn: if (o.conf.contains(p) and not(o.openAtChange.contains((p, r)))) o.lateTurn.union(Set((p, r)))
        else o.lateTurn },
  }
  // The receipt: it moves the record's number only while its sender reads that mailbox.
  action orcpt(r: str, p: int): bool = all {
    o.open.contains((p, r)), o.live.get(r),
    o' = { ...o, open: o.open.exclude(Set((p, r))), done: o.done.union(Set((p, r))),
      conf: if (readerOf(o, o.copies.get(p).box) == r) o.conf.union(Set(p)) else o.conf },
  }
  // A former reader's library drops what it has not given to the host.
  action odrop(r: str, p: int): bool = all {
    o.lib.contains((p, r)), readerOf(o, o.copies.get(p).box) != r,
    o' = { ...o, lib: o.lib.exclude(Set((p, r))) },
  }
  action ofinish(r: str, y: str): bool =
    val n = newest(o, y, r)
    all {
      y != r, readerOf(o, y) == r, o.fp >= n, o.finAt.get((r, y)) != n,
      o.copies.keys().forall(p => o.copies.get(p).box != y or p >= n or o.conf.contains(p)),
      o' = { ...o, finAt: o.finAt.set((r, y), n) },
    }

  // No message is left where the one who is to get it cannot, unless it reached an agent or somebody was told.
  val NoStranded: bool = o.copies.keys().forall(p => not(stranded(o, p)))
  // Two agents act on a message only in point 10's case: all but one of them held it (library, host, or a page judged
  // for it) at a change of reader.
  val BothOnlyOpen: bool = o.copies.keys().forall(p =>
    OS.filter(a => o.dlv.contains((p, a, "turn")) and not(o.openAtChange.contains((p, a)))).size() <= 1)
  // Where one has confirmed a message, another sees that (a card or nothing), outside that case.
  val ConfirmedShown: bool = o.lateTurn == Set()
  val OpenBothCheck: bool = NoStranded and BothOnlyOpen and ConfirmedShown
  val NamedSessionRule: bool =
    o.copies.keys().forall(p => not(o.copies.get(p).dead) or o.copies.get(p).box == o.copies.get(p).name)
  // Observations of the cases, each the negation of what a complete run is to reach.
  val noBoth: bool = o.copies.keys().forall(p => OS.filter(a => o.dlv.contains((p, a, "turn"))).size() <= 1)
  val noCard: bool = not(o.dlv.exists(d => d._3 == "card"))
  // C finds a message that came while the chain led nowhere, after a later handover of B to C.
  val noLinkAgain: bool = not(o.copies.keys().exists(p => o.copies.get(p).dead and o.dlv.contains((p, "C", "turn"))
    and (o.base + 1).to(o.last).exists(h => h > p and o.log.get(h).kind == "hand" and o.log.get(h).sess == "B")))
  // C moved over again and found such a message.
  val noOverAgain: bool = not(countOf(o, "mend", "C") == 1 and countOf(o, "list", "C") >= 1
    and o.copies.keys().exists(p => o.copies.get(p).dead and o.dlv.contains((p, "C", "turn"))))
  // In the second dead end, B or A starts and gets the message.
  val noOlderB: bool = not(o.prof == "older" and o.copies.keys().exists(p => o.copies.get(p).dead
    and o.dlv.contains((p, "B", "turn"))))
  val noOlderA: bool = not(o.prof == "older" and o.copies.keys().exists(p => o.copies.get(p).dead
    and o.dlv.contains((p, "A", "turn"))))
  // A handover leads to an entry older than itself (the second dead end).
  val noOlderTarget: bool = not(OS.exists(s => olderAt(o, s)))
  // A message waits while its chain leads nowhere, and a session that runs holds its session by record.
  val noOrphan: bool = not(o.copies.keys().exists(p => orphan(o, p)))
  // An older handover written by a retry (or, in the variant, by a pass).
  val noRetryOlder: bool = not(OS.exists(s => olderAt(o, s) and o.retryHands.contains(lastOf(o, s, o.last + 1))))
  val allChecks: bool = OpenBothCheck and NamedSessionRule and noBoth and noCard and noLinkAgain and noOverAgain
    and noOlderB and noOlderA and noOlderTarget and noOrphan
  // The variant's properties. P1 and P2 in quiet states: no look open, no step under way.
  val VP1: bool = not(quiet(o)) or o.copies.keys().forall(p => not(replacedName(o, o.copies.get(p).name)) or placed(o, p))
  val VP2: bool = not(quiet(o)) or OS.forall(s => o.live.get(s) or holdsOK(o, s))
  // P2 as written: only the looks for that name are asked about.
  val VP2Literal: bool = OS.forall(s => o.live.get(s) or o.rec.looks.exists(l => l._2 == s) or holdsOK(o, s))
  // VP3: "When no step is under way, each open look can be taken on, or its holder's chain ends at a session that is
  // gone; then the look moves on as soon as a running session replaces that session." The chain ends as in P1: an older
  // handover leads nowhere, and a session that is back on the old path ends it.
  pure def holderEndGone(x: OB, h: str): bool =
    val e = walk(x, h, x.last + 1).end
    e == "" or not(x.live.get(e)) or viaMend(x, h)
  val VP3: bool = not(procIdle(o)) or activeLooks(o).forall(l => passOk(o, l._1, l._2) or holderEndGone(o, l._1))
  // The repair behind P2's narrowing (a stopped session's late write is no P2 write): when no step is under way, a name
  // whose chain leads nowhere by an older handover has an open look, so whoever replaces the end of its chain writes
  // the name over and reads its mail (lateWriteRepairedCaseTest). A chain that meets a session back on the old path is
  // left out, as in P1. Fault F12 "older-left" ends such a look without the write.
  val LateWriteRepaired: bool = not(quiet(o)) or OS.forall(n => viaMend(o, n) or not(walk(o, n, o.last + 1).dead)
    or o.rec.looks.exists(l => l._2 == n))
  // The rule for the look of a former reader: "When B signs in at place p and a former reader C is noted, an open look
  // for B stands from then on, for C or for the session at which C's chain ends. It goes only once a handover of B that
  // stands above p leads to a running session, or once all mail of B has ended by age. B's own running does not end it,
  // and a try that read an older version of the look does not either." `resigned` holds (B, C, p); a handover write
  // that meets the first condition takes it out; it is widened to "a handover of B above p leads to a running session,
  // or to a gone session whose own record names B" (P1's third place then gives B's mail to whoever replaces that
  // session). Module wayAOpenBoth has no ageing, so the second never comes.
  pure def takenAbove(x: OB, b: str, p: int): bool =
    val e = lastOf(x, b, x.last + 1)
    val end = walk(x, b, x.last + 1).end
    e > p and kindAt(x, e) == "hand" and end != "" and (x.live.get(end) or x.rec.names.get(end).contains(b))
  val ResignedLookKept: bool = o.resigned.forall(r =>
    o.rec.looks.exists(l => l._2 == r._1 and (l._1 == r._2 or l._1 == walk(o, r._2, o.last + 1).end)))
  // Observations of the cases: (a) an older handover; (b) a handover written by a pass; (c) a look whose holder's
  // record is closed and lacks the name; (d) a move under way whose look got a newer version meanwhile.
  val noPassWrite: bool = o.retryHands == Set()
  val noLateLook: bool = not(o.rec.looks.exists(l => o.rec.closed.get(l._1) and not(o.rec.names.get(l._1).contains(l._2))
    and o.procSt.get(l) == "idle"))
  val noNewLookKept: bool = not(Set(1, 2).exists(r => o.mv.get(r) != NOMV
    and o.rec.looks.contains((o.mv.get(r)._1, o.mv.get(r)._3)) and o.lookVer.get((o.mv.get(r)._1, o.mv.get(r)._3)) > o.mv.get(r)._4))
  val varChecks: bool = VP1 and VP2 and VP2Literal and VP3 and noOlderTarget and noPassWrite and noLateLook
    and noNewLookKept and noRetryOlder
  // P2: "When no look is open: nobody reads A's mailbox but A itself and the live session at which A's chain ends. If
  // A's chain ends at a live session, that session holds the name A and reads A's mailbox. A live session that holds
  // the name A and is not at the end of A's chain reads nothing of A, and writes no entry for it." A read is a page
  // handed to a session, judged by the chain when the service judges it (`badRead`, at every moment); a write is judged
  // when it is written (`badWrite`). Left out on purpose: n's chain meets a session back on the old path.
  pure def heldByLive(x: OB, n: str): bool = OS.exists(h => x.live.get(h) and x.rec.names.get(h).contains(n))
  pure def selfBack(x: OB, n: str): bool = x.live.get(n) and walk(x, n, x.last + 1).end == n
  pure def endReads(x: OB, n: str): bool =
    val e = walk(x, n, x.last + 1).end
    e == "" or not(x.live.get(e)) or readerOf(x, n) == e
  val VP2R: bool = o.badRead == Set() and o.badWrite == Set()
    and (not(quiet(o)) or OS.forall(n => viaMend(o, n) or endReads(o, n)))
  // P3 (with one exception): no handover takes a name's mail from the live session at the end of its chain, to another
  // session or to nowhere, unless that session signed in after the service had read where the name leads, for this same
  // write; only a sign-in does that.
  pure def tookName(x: OB, y: OB, n: str): bool =
    val b = walk(x, n, x.last + 1).end
    b != "" and x.live.get(b) and walk(y, n, y.last + 1).end != b
  pure def tookFrom(x: OB, y: OB): Set[str] = OS.filter(n => tookName(x, y, n))
  val NoTakeLive: bool = o.took == Set()
  // Observations of the cases of "pass-moves-held", each the negation of what a run is to reach: (d) B's try finds A
  // leading to live C and stops, or C's finds A at live B; (e) B ends after it took A back, and a later message of A
  // reaches C or D; (f) C→D was written while A's chain ended at B, D holds A, and D gets a message of A; (g) C asked
  // for A while A led to B, gone. And the two states that P2 leaves out, in a quiet state where a live session holds
  // the name.
  val noHeldB: bool = not(o.notices.exists(m => m._1 == "B" and m._2 == "A" and m._4))
  val noHeldC: bool = not(o.notices.exists(m => m._1 == "C" and m._2 == "A" and m._4))
  pure def bTookA(x: OB): bool =
    val g = signinOf(x, "B")
    g > x.base and (walk(x, "A", g + 1).end == "B"
      or (g + 1).to(x.last).exists(h => x.log.get(h).kind == "hand" and x.log.get(h).sess == "A" and x.log.get(h).to == "B"))
  val noE: bool = not(bTookA(o) and not(o.live.get("B")) and o.copies.keys().exists(p => o.copies.get(p).name == "A"
    and p > signinOf(o, "B") and (o.dlv.contains((p, "C", "turn")) or o.dlv.contains((p, "D", "turn")))))
  val noF: bool = not(o.rec.names.get("D").contains("A") and (o.base + 1).to(o.last).exists(h =>
      o.log.get(h).kind == "hand" and o.log.get(h).sess == "C" and o.log.get(h).to == "D" and walk(o, "A", h).end == "B")
    and o.copies.keys().exists(p => o.copies.get(p).name == "A" and o.dlv.contains((p, "D", "turn"))))
  val noG: bool = not(o.notices.exists(m => m._1 == "C" and m._2 == "A" and not(m._4)))
  val noSelfOut: bool = not(quiet(o) and OS.exists(n => selfBack(o, n)
    and OS.exists(h => h != n and o.live.get(h) and o.rec.names.get(h).contains(n))))
  val noBackOut: bool = not(quiet(o) and OS.exists(n => viaMend(o, n) and heldByLive(o, n)))
  // (h) A's look stays because its holder's record names the gone session to which A leads, and the holder's look for
  // that one is open; (h2) B and A both went out of C's record, to D; (i) a take that P3's exception allows, and its
  // notice given.
  pure def stays(x: OB, l: (str, str)): bool =
    val e = walk(x, l._2, x.last + 1).end
    and {
      x.procSt.get(l) == "idle", e != "", e != l._2, e != l._1, not(x.live.get(e)), x.rec.names.get(l._1).contains(e),
      x.rec.looks.contains((l._1, e)),
    }
  val noHStay: bool = not(o.rec.looks.exists(l => stays(o, l)))
  val noH2: bool = not(o.notices.exists(m => m._1 == "C" and m._2 == "B" and m._3 == "D")
    and o.notices.exists(m => m._1 == "C" and m._2 == "A" and m._3 == "D"))
  val noLimit: bool = o.limit == Set()
  val noLimitTold: bool = not(o.limit.exists(l => o.notices.exists(m => m._1 == l._1 and m._2 == l._2)))
  pure def p1With(x: OB, k: int): bool = not(quiet(x)) or x.copies.keys().forall(p =>
    not(replacedName(x, x.copies.get(p).name)) or placedBy(x, p, k))
  val VP1R: bool = p1With(o, 2)
  val VP1S: bool = p1With(o, 1)
  // A quiet state where an unread message counts as placed only because its chain leads nowhere.
  val noNowhereOnly: bool = not(VP1S and not(VP1R))
  val heldChecks: bool = VP1R and VP1 and VP1S and VP2R and VP3 and LateWriteRepaired and ResignedLookKept and NoTakeLive
    and VP2 and noOlderTarget and noPassWrite
    and noLateLook and noNewLookKept and noHeldB and noHeldC and noE and noF and noG and noSelfOut and noBackOut
    and noHStay and noH2 and noLimit and noLimitTold and noNowhereOnly
  action ostep: bool = any {
    nondet n = OS.oneOf()
      if (varOn(o)) any { oend(n), omsg("A"), all { Set("pmD", "pmhD", "pmhDC").contains(o.prof), osignin("B") },
        all { o.prof == "pmhDC", osignin("C") } }
      else any { omsg(n), osignin(n), oback(n), oend(n), renRead(n), renWrite(n) },
    nondet t = OS.oneOf() nondet s = OS.oneOf()
      any { otake(t, s), tStart(t, s), tNote(t, s), tHeld(t, s), tOut(t, s), tWrite(t, s), tRetry(t, s), tStop(t, s),
        tCheck(t, s), tDelete(t, s), pStart(t, s), obeat(t, s), nondet r = Set(1, 2).oneOf() pMove1(r, t, s) },
    nondet r = Set(1, 2).oneOf() any { pMove2(r), mStop(r) },
    nondet k = 3.to(o.last).oneOf() nondet j = 3.to(o.last).oneOf() orestore(k, j),
    ofan,
    nondet r = OS.oneOf() nondet y = OS.oneOf() ofinish(r, y),
    nondet r = OS.oneOf() nondet p = (o.base + 1).to(o.base + APPEND).oneOf()
      any { ofetch(r, p), ogive(r, p), orcpt(r, p), odrop(r, p), olook(r, p), opage(r, p) },
  }
}

// Every order, for the search and for TLC: the two profiles of the both-open check.
module wayAOpenBothSim {
  import wayAOpenBoth.*
  action init = oinit
  action step = ostep
  // Named here so that the TLA+ that Quint compiles keeps each property for TLC's configuration.
  val checks: bool = allChecks
}

// Ways into an older handover, one profile each: the takeover in steps (c), with the replicas' retries too, renewals
// with one-step takeovers (b), a restore with one-step takeovers (a), and all of them together.
module wayAWayCSim {
  import wayAOpenBoth.*
  action init = oinitWay("wayC")
  action step = ostep
  val checks: bool = allChecks
}

module wayAWayRetrySim {
  import wayAOpenBoth.*
  action init = oinitWay("wayRetry")
  action step = ostep
  val checks: bool = allChecks and noRetryOlder
}

module wayAWayRenewSim {
  import wayAOpenBoth.*
  action init = oinitWay("wayRenew")
  action step = ostep
  val checks: bool = allChecks
}

module wayAWayRestoreSim {
  import wayAOpenBoth.*
  action init = oinitWay("wayRestore")
  action step = ostep
  val checks: bool = allChecks
}

module wayAWayAllSim {
  import wayAOpenBoth.*
  action init = oinitWay("wayAll")
  action step = ostep
  val checks: bool = allChecks
}

// The variant "pass-moves": cases (a), (b) and (c) with stops and two replicas in "pm"; with B's sign-in in "pmD".
module wayAPmSim {
  import wayAOpenBoth.*
  action init = oinitWay("pm")
  action step = ostep
  val checks: bool = varChecks
}

module wayAPmDSim {
  import wayAOpenBoth.*
  action init = oinitWay("pmD")
  action step = ostep
  val checks: bool = varChecks
}

// The variant "pass-moves-held": cases (a) to (c) with stops and two replicas in "pmh"; in "pmhD" also D, C's end, B's
// sign-ins, C's ask for A alone and the second start, for cases (d) to (g).
module wayAPmhSim {
  import wayAOpenBoth.*
  action init = oinitWay("pmh")
  action step = ostep
  val checks: bool = heldChecks
}

// "pmhD" from the chain of three (A→B, B→C; A and B gone; C and D running) with a loss of the whole log, whose entries
// the read service writes back from its copies.
module wayAPmhDWSim {
  import wayAOpenBoth.*
  action init = oinitHeld(true)
  action step = any { ostep, ologLoss }
  val checks: bool = heldChecks
}

// "pmhD" where C may also sign in again: VP3's look goes over once the session at the end of the chain runs again.
module wayAPmhDCSim {
  import wayAOpenBoth.*
  action init = nondet chain = Set(true, false).oneOf() oinitHeldP("pmhDC", chain)
  action step = ostep
  val checks: bool = heldChecks
}

module wayAPmhDSim {
  import wayAOpenBoth.*
  action init = oinitHeldD
  action step = ostep
  val checks: bool = heldChecks
}
