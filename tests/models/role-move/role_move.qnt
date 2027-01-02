// -*- mode: Bluespec; -*-
/// The move of a group of roles between the two sides that can serve it: the listener and the role service. One role
/// stands for the group. A side is stopped by a cutoff in its stores, and nothing here relies on a time: whoever acts
/// goes by any note that ever stood, and each write can land at any later moment. A process or a mover that dies is one
/// that takes no further step. README.md says what each setting holds, and what the model leaves out.
module role_move {
  /// serves is the side that serves first, or BOTH or MOVED. holder is the session that holds the role then, and mail what lies
  /// there. client is "today" for a holder that takes the mail of the service from its own subject at the listener. messages, sessions
  /// and acts are those that can begin, begins how many of them, and moves how many tries a mover can begin. loses are
  /// the stores that can lose their cutoff, one in all. "twice" among the acts is none: each message of mail lies on both
  /// sides then, as one that its sender sent again on the other side. Of these two only the one where the group is ends.
  type Setting = {
    name: str, serves: str, holder: str, client: str, mail: List[str], messages: Set[str], sessions: Set[str],
    acts: Set[str], begins: int, moves: int, loses: Set[str],
  }
  const SETTINGS: Set[Setting]

  pure val LISTENER = "listener"
  pure val SERVICE = "service"
  pure val MOVING = "moving"
  pure val SIDES = Set(LISTENER, SERVICE)
  pure val NOBODY = "nobody"
  /// Where a message lies: in the lane of the role or on the subject of a session at the listener, or in the mailbox of
  /// the service.
  pure val LANE = "the lane"
  pure val MAILBOX = "the mailbox"
  /// A cutoff that somebody read and that cannot stand again.
  pure val GONE = -1
  pure val NO_MARK = -1
  /// The mark of a copy whose receipt the service has noted.
  pure val RECEIPT = -2
  pure def other(side: str): str = if (side == LISTENER) SERVICE else LISTENER
  /// What serves first where two different records stand under one number, each with a side of its own. With MOVED each
  /// message lies on its side as the copy of a move that was finished.
  pure val BOTH = "both"
  pure val MOVED = "both, after a move"
  pure def servesBoth(s: Setting): bool = Set(BOTH, MOVED).contains(s.serves)
  pure def liesTwice(s: Setting): bool = s.acts.contains("twice")

  /// started says that a move has begun and has not ended. leaves is the side that the group leaves in a stop.
  type Note = { number: int, side: str, leaves: str, started: bool }
  /// The cutoff of the messages. number is the last that was written, stands says whether it can still be read, and high
  /// is the highest that ever was: up to there the store has come.
  type Cutoff = { number: int, stands: bool, high: int }
  /// A value of the cutoff of the holders. number is 0 in an empty one, which counts as none. by is the mover that wrote
  /// it, and nth tells its writes apart, so that the three together stand for the revision.
  type Value = { number: int, by: int, nth: int }
  /// heard says that the caller whose act wrote the record has heard of it. epoch rises with each new holder, and counts
  /// only for the copies of the service and where two records stand under one number.
  type Holder = { who: str, heard: bool, epoch: int }
  /// by is the sender, a mover, or the service, whose copies at the listener are for a holder with today's client. era is
  /// the number of the cutoff behind which the message was stored, and ends the one behind which its end was marked. A copy
  /// of the service has the era of its copy in the mailbox instead, which stands for the id that each try makes anew, and
  /// the epoch of its holder.
  type Entry = { of: str, at: str, era: int, by: str, ends: int, epoch: int }
  /// cutoff and note are the numbers that the process read. The note counts only where a cutoff can be lost.
  type Act = { kind: str, of: str, side: str, cutoff: int, note: int, at: str }
  /// carries is the holder that the mover has read on the leaving side and not written yet. phase is how far it is with a
  /// cutoff of the holders, and over the value that its next write goes over.
  type Mover = { number: int, leaves: str, at: str, carries: Holder, phase: str, over: Value }

  /// last has the number of the newest note that ever named each side as the one that serves, and quiet is the newest
  /// note without a start time: the best that an old note can say. place is up to where the messages at the listener are
  /// done, and done has those messages where the cutoff of the holders can be lost. apart says that two different records
  /// stood under one number, and that no move has opened a side since. told is the session that last heard that it holds
  /// the role. stored has the messages in the order in which they were first stored, and older the pairs of an older and a
  /// newer one. left are the messages that lay on the subject of a former holder. wronged says that a sender heard of an
  /// unread end after the receipt of its message was taken.
  type World = {
    setting: Setting, note: Note, last: str -> int, quiet: Note, place: int, done: List[Entry],
    mailCut: str -> Cutoff, roleCut: str -> List[Value], lost: bool, apart: bool,
    holder: str -> Holder, told: str, box: str -> List[Entry],
    stored: List[str], older: Set[(str, str)], left: Set[str], accepted: Set[str], seen: Set[str], read: Set[str], ended: Set[str],
    disorder: bool, former: bool, aged: bool, wronged: bool, begins: int, moves: int,
  }
  var now: World
  var acts: Set[Act]
  var movers: Set[Mover]
  /// What the look of the last step said, or the side that gave a message out, for a person who reads a trace and for the
  /// replay. Nothing here reads it, and the checker's view leaves it out.
  var said: str
  val view = (now, acts, movers)

  pure val NO_HOLDER: Holder = { who: NOBODY, heard: true, epoch: 0 }
  pure val NONE: Holder = { who: "", heard: true, epoch: 0 }
  pure val NO_VALUE: Value = { number: 0, by: 0, nth: 0 }

  pure def standing(c: Cutoff): int = if (c.stands) c.number else 0
  pure def newest(values: List[Value]): Value = if (values == []) NO_VALUE else values[values.length() - 1]
  /// The leases keep three values of a key, and the holder records of the listener one.
  pure def keeps(side: str): int = if (side == SERVICE) 3 else 1
  pure def higher(a: int, b: int): int = if (a > b) a else b
  pure def least(s: Set[int]): int = s.fold(99, (x, y) => if (x < y) x else y)
  pure def places(box: List[Entry], which: Entry => bool): Set[int] = box.indices().filter(i => which(box[i]))
  pure def own(e: Entry): bool = e.by != "service"
  pure def named(box: List[Entry], which: Entry => bool): Set[str] = places(box, which).map(i => box[i].of)
  pure def firstOf(w: World, those: Set[str]): str =
    w.stored.foldl("", (found, m) => if (found == "" and those.contains(m)) m else found)

  /// The rules of packages/envoy/rolelease, as far as the model asks them.
  pure def cutOff(side: str, note: Note, cutoff: int): bool =
    cutoff > note.number or (note.side == side and cutoff > 0 and cutoff == note.number)

  pure def mayGoOn(act: str, side: str, note: Note, atLeader: bool, cutoff: int): str =
    val asks = cutoff == 0 and Set("give_out", "answer").contains(act)
    if (cutOff(side, note, cutoff)) { if (atLeader) "unknown" else "read the leader" }
    else if (note.side == MOVING) "wait"
    else if (note.side != side) "elsewhere"
    else if (asks and not(atLeader)) "read the leader"
    else "now"

  pure def lookSays(act: str, sameCutoff: bool, cutoff: int, sameNote: bool, record: str): str =
    if (not(sameCutoff)) "again"
    else if ((act != "renewal" or cutoff == 0) and not(sameNote)) "again"
    else if (record == "replaced" or (record == "renewed" and act == "release")) "replaced"
    else "done"

  pure def mayEnd(side: str, byMover: bool, note: Note, cutoff: int): bool = and {
    note.side != MOVING, not(note.started), not(cutOff(note.side, note, cutoff)), byMover implies note.side == side,
  }

  pure def isDone(place: int, e: Entry): bool = e.era < place

  /// The store compares the cutoff that a message names with the one that stands.
  pure def storeTakes(named: int, stands: int): bool = named == stands

  /// The newest note that named the side is the best of all that did. After a loss no read at the leader is old. Before
  /// one it can be, so that the cutoffs alone have to hold.
  def goesOn(act: str, side: str, cutoff: int): bool =
    val old = { number: now.last.get(side), side: side, leaves: NOBODY, started: true }
    or {
      mayGoOn(act, side, now.note, true, cutoff) == "now",
      old.number > 0 and mayGoOn(act, side, old, not(now.lost), cutoff) == "now",
    }

  def canLose: bool = now.setting.loses != Set()
  /// Whether two different records stand under one number, so that none counts and nobody can say which side serves. The
  /// note is MOVING then, and names no side that the group leaves.
  def isApart: bool = now.note.side == MOVING and now.note.leaves == NOBODY
  def fromTwoRecords: bool = servesBoth(now.setting)
  def roleCutoff(side: str): int = newest(now.roleCut.get(side)).number

  action becomeAndSay(w: World, a: Set[Act], m: Set[Mover], what: str): bool = all { now' = w, acts' = a, movers' = m, said' = what }
  action become(w: World, a: Set[Act], m: Set[Mover]): bool = becomeAndSay(w, a, m, "")

  /// Where both sides serve first, m1 lies at the listener and each other message at the service, and "b" holds the role
  /// at the service under the same epoch as the holder of the setting at the listener.
  pure def startOf(s: Setting): World = {
    val both = servesBoth(s)
    val first = { number: 1, side: if (both) MOVING else s.serves, leaves: NOBODY, started: false }
    pure def holds(x: str): Holder =
      if (both) { who: if (x == SERVICE) "b" else s.holder, heard: x == SERVICE or s.holder != NOBODY, epoch: 1 }
      else if (x == s.serves) { who: s.holder, heard: true, epoch: 0 } else NO_HOLDER
    pure def lies(x: str): str = if (x == SERVICE) MAILBOX else if (s.holder == NOBODY) LANE else s.holder
    pure def isAt(x: str, m: str): bool = if (both) (m == "m1") == (x == LISTENER) else x == s.serves or liesTwice(s)
    {
      setting: s, note: first, last: SIDES.mapBy(x => if (both or x == s.serves) 1 else 0), quiet: if (both) { ...first, side: LISTENER } else first,
      place: 0, done: [], mailCut: SIDES.mapBy(_ => { number: 0, stands: false, high: 0 }), roleCut: SIDES.mapBy(_ => []), lost: false, apart: both,
      holder: SIDES.mapBy(holds), told: if (both) "b" else s.holder,
      box: SIDES.mapBy(x => s.mail.select(m => isAt(x, m))
        .foldl([], (l, m) => l.append({ of: m, at: lies(x), era: 0, by: if (s.serves == MOVED) "mover" else "sender", ends: NO_MARK, epoch: 0 }))),
      stored: s.mail, older: if (both) Set() else s.mail.indices().map(i => s.mail.indices().filter(j => i < j).map(j => (s.mail[i], s.mail[j]))).flatten(),
      left: Set(), accepted: s.mail.indices().map(i => s.mail[i]), seen: Set(), read: Set(), ended: Set(),
      disorder: false, former: false, aged: false, wronged: false, begins: 0, moves: 0,
    }
  }

  action begin(s: Setting): bool = all { now' = startOf(s), acts' = Set(), movers' = Set(), said' = "" }
  action init = {
    nondet s = SETTINGS.oneOf()
    begin(s)
  }

  // Messages.

  /// Where a new message goes: behind whatever of the role does not lie on the holder's subject yet.
  def placeAt(side: str): str =
    val h = now.holder.get(side).who
    if (side == SERVICE) MAILBOX
    else if (h == NOBODY or places(now.box.get(side), e => own(e) and e.at != h) != Set()) LANE else h

  pure def after(older: Set[str], m: str): Set[(str, str)] = older.map(x => (x, m))

  /// m1 begins first, since the two stand for any two. A message is newer than each one whose sender has heard "stored"
  /// before the first of its own sends began. Two that are sent at the same time have no order yet. After a start with two
  /// different records no message has one.
  action beginSend(m: str, side: str): bool =
    val f = standing(now.mailCut.get(side))
    val again = now.stored.indices().exists(i => now.stored[i] == m) or acts.exists(a => a.of == m)
    all {
      m == "m2" implies (now.stored != [] or acts.exists(a => a.of == "m1")),
      not(Set(now.accepted, now.read, now.ended).flatten().contains(m)),
      now.begins < now.setting.begins, now.setting.acts.contains("send"), goesOn("message", side, f),
      become({
        ...now, begins: now.begins + 1, older: if (again or fromTwoRecords) now.older else now.older.union(after(now.accepted, m)),
      }, acts.union(Set({ kind: "send", of: m, side: side, cutoff: f, note: 0, at: placeAt(side) })), movers),
    }

  /// It is newer too than each such message that it is stored behind in the same place.
  pure def putIn(w: World, side: str, e: Entry): World =
    val known = w.stored.indices().exists(i => w.stored[i] == e.of)
    {
      ...w, box: w.box.set(side, w.box.get(side).append(e)),
      stored: if (known) w.stored else w.stored.append(e.of),
      older: if (known or servesBoth(w.setting)) w.older else w.older.union(after(w.accepted.intersect(named(w.box.get(side), x => own(x) and x.at == e.at)), e.of)),
      left: if (side == LISTENER and not(Set(LANE, w.holder.get(LISTENER).who).contains(e.at))) w.left.union(Set(e.of)) else w.left,
    }

  /// hears is false if the answer to the write is lost. A copy that lies there already is not stored twice.
  action writeSend(a: Act, hears: bool): bool =
    val c = now.mailCut.get(a.side)
    val there = named(now.box.get(a.side), e => e.by == "sender").contains(a.of)
    val w = if (there) now else putIn(now, a.side, { of: a.of, at: a.at, era: c.high, by: "sender", ends: NO_MARK, epoch: 0 })
    all {
      a.kind == "send", storeTakes(a.cutoff, standing(c)),
      become({ ...w, accepted: if (hears) w.accepted.union(Set(a.of)) else w.accepted }, acts.exclude(Set(a)), movers),
    }

  /// Whether the record names a session that has heard "held", though another one heard it last, or nobody did.
  pure def isFormer(w: World, h: Holder): bool = h.heard and h.who != w.told

  pure def given(w: World, m: str, h: Holder): World = {
    ...w, seen: w.seen.union(Set(m)),
    disorder: w.disorder or (not(w.seen.contains(m)) and not(w.left.contains(m)) and w.older.exists(p => p._1 == m and w.seen.contains(p._2))),
    former: w.former or (isFormer(w, h) and (w.note.side != MOVING or w.note.leaves != NOBODY)),
  }

  /// What a message waits for: the earlier ones in its place that nobody has seen. The copies of the service and the
  /// listener's own messages never wait for each other.
  pure def waitsFor(w: World, side: str, i: int): Set[Entry] =
    val b = w.box.get(side)
    b.indices().filter(j => and {
      j < i, b[j].at == b[i].at, b[j].ends == NO_MARK, not(w.seen.contains(b[j].of)),
      own(b[j]) == own(b[i]),
    }).map(j => b[j])

  /// A message comes to the holder that the store names, for the first time, or once more to a wrong one.
  action give(side: str, i: int): bool =
    val h = now.holder.get(side)
    val e = now.box.get(side)[i]
    all {
      h.who != NOBODY, side == SERVICE implies now.setting.client != "today",
      side == SERVICE or e.at == h.who, own(e), e.ends == NO_MARK,
      goesOn("give_out", side, roleCutoff(side)),
      not(now.seen.contains(e.of)) or (h.heard and h.who != now.told), waitsFor(now, side, i) == Set(),
      becomeAndSay(given(now, e.of, h), acts, movers, side),
    }

  /// A listener that goes by an old note does not know the place. Only the cutoff keeps it from giving out what is done.
  action giveDone(i: int): bool =
    val h = now.holder.get(LISTENER)
    val old = { number: now.last.get(LISTENER), side: LISTENER, leaves: NOBODY, started: true }
    all {
      now.note.side != LISTENER, h.who == now.done[i].at, now.done[i].ends == NO_MARK,
      mayGoOn("give_out", LISTENER, old, not(now.lost), roleCutoff(LISTENER)) == "now",
      not(now.seen.contains(now.done[i].of)) or (h.heard and h.who != now.told),
      becomeAndSay(given(now, now.done[i].of, h), acts, movers, LISTENER),
    }

  /// The listener hands the first message that is not on the holder's subject to it. The record of a takeover shows that
  /// the message has gone on from its first place, so it lies in one place at a time here.
  action forward: bool =
    val h = now.holder.get(LISTENER).who
    val b = now.box.get(LISTENER)
    val waits = named(b, e => own(e) and e.at != h and e.ends == NO_MARK)
    val m = firstOf(now, waits)
    val c = now.mailCut.get(LISTENER)
    all {
      h != NOBODY, waits != Set(),
      goesOn("give_out", LISTENER, roleCutoff(LISTENER)), goesOn("message", LISTENER, standing(c)),
      become({
        ...now, box: now.box.set(LISTENER, b.select(e => e.of != m or e.at == h or not(own(e)))
          .append({ of: m, at: h, era: c.high, by: "sender", ends: NO_MARK, epoch: 0 })),
      }, acts, movers),
    }

  /// The holder confirms a message at any moment, also in a stop. What is left of it could only come once more, so all
  /// of it goes. Where the setting has "receipt", the service notes the receipt first, as the mark RECEIPT, and deletes the
  /// copy later.
  action confirm(m: str): bool = all {
    now.seen.contains(m), not(now.read.contains(m)),
    val noted = now.box.get(SERVICE).foldl([], (l, e) =>
      if (e.of != m) l.append(e) else if (now.setting.acts.contains("receipt")) l.append({ ...e, ends: RECEIPT }) else l)
    become({
      ...now, read: now.read.union(Set(m)), box: Map(SERVICE -> noted, LISTENER -> now.box.get(LISTENER).select(e => e.of != m)),
      done: now.done.select(e => e.of != m),
    }, acts.filter(a => a.of != m), movers),
  }
  action deleteRead(i: int): bool =
    val e = now.box.get(SERVICE)[i]
    all { e.ends == RECEIPT, become({ ...now, box: now.box.setBy(SERVICE, b => b.select(x => x != e)) }, acts, movers) }

  /// The listener passes over a message without a word only if it is done by the place. The step that opens a side takes
  /// those away, so none is left here.
  action passOver(i: int): bool =
    val e = now.box.get(LISTENER)[i]
    all {
      own(e), isDone(now.place, e),
      become({ ...now, box: now.box.setBy(LISTENER, b => b.select(x => x != e)) }, acts, movers),
    }

  // Ends by age.

  /// The sender hears that nobody has read the message, and the side that ended it has it no more.
  pure def endedAt(w: World, side: str, m: str): World =
    { ...w, ended: w.ended.union(Set(m)), wronged: w.wronged or w.read.contains(m), box: w.box.setBy(side, b => b.select(e => e.of != m or not(own(e)))) }
  def withoutSends(m: str): Set[Act] = acts.filter(a => a.kind != "send" or a.of != m)
  def isMarked(m: str): bool = named(now.box.get(LISTENER), e => e.ends != NO_MARK).contains(m)

  def endsBy(side: str, e: Entry): Set[Note] =
    Set(now.note, now.quiet).filter(n => and {
      mayEnd(side, e.by == "mover", n, standing(now.mailCut.get(side))), liesTwice(now.setting) implies n.side == side,
    })

  /// At the listener an end is a mark in the lane first, and then the notice.
  action beginEnd(i: int): bool =
    val e = now.box.get(LISTENER)[i]
    all {
      e.at == LANE, e.ends == NO_MARK, not(acts.exists(a => a.kind == "end" and a.of == e.of)),
      now.setting.acts.contains("end"), now.begins < now.setting.begins,
      endsBy(LISTENER, e) != Set(),
      become({ ...now, begins: now.begins + 1, aged: now.aged or endsBy(LISTENER, e).forall(n => n.started) }, acts.union(Set({
        kind: "end", of: e.of, side: LISTENER, cutoff: standing(now.mailCut.get(LISTENER)), note: 0, at: "marks",
      })), movers),
    }

  /// The mark has a condition of its own, and none on the cutoff.
  action mark(a: Act): bool =
    val b = now.box.get(LISTENER)
    val here = places(b, e => e.of == a.of and e.at == LANE and e.ends == NO_MARK)
    all {
      a.kind == "end", a.at == "marks", here != Set(),
      become({
        ...now, box: now.box.set(LISTENER, b.replaceAt(least(here), { ...b[least(here)], ends: now.mailCut.get(LISTENER).high })),
      }, acts.exclude(Set(a)).union(Set({ ...a, at: "tells" })), movers),
    }

  action notice(a: Act): bool = all {
    a.kind == "end", a.at == "tells", storeTakes(a.cutoff, standing(now.mailCut.get(LISTENER))),
    become(endedAt(now, LISTENER, a.of), withoutSends(a.of).exclude(Set(a)), movers),
  }

  /// While the listener serves it sends each notice that is missing.
  action missingNotice(m: str): bool = all {
    isMarked(m), goesOn("message", LISTENER, standing(now.mailCut.get(LISTENER))),
    become(endedAt(now, LISTENER, m), withoutSends(m), movers),
  }

  /// At the service an end is one step.
  action endAtService(i: int): bool =
    val e = now.box.get(SERVICE)[i]
    all {
      now.setting.acts.contains("end"), now.begins < now.setting.begins, e.ends == NO_MARK, endsBy(SERVICE, e) != Set(),
      become({
        ...endedAt(now, SERVICE, e.of), begins: now.begins + 1, aged: now.aged or endsBy(SERVICE, e).forall(n => n.started),
      }, withoutSends(e.of), movers),
    }

  // Copies of the service for a holder with today's client.

  pure def sameCopy(x: Entry, y: Entry): bool = x.of == y.of and x.era == y.era
  pure def isFor(x: Entry, h: Holder): bool = x.at == h.who and x.epoch == h.epoch
  def isCopied(e: Entry, h: Holder): bool = places(now.box.get(LISTENER), x => not(own(x)) and isFor(x, h) and sameCopy(x, e)) != Set()
  /// Whether the copy in the mailbox still stands of which the listener has this one.
  def stillStands(e: Entry): bool = places(now.box.get(SERVICE), x => sameCopy(x, e) and x.ends == NO_MARK) != Set()

  /// The listener stores them on the holder's subject in the order of the mailbox, by any note that names the service.
  action storeCopy(i: int): bool =
    val b = now.box.get(SERVICE)
    val h = now.holder.get(SERVICE)
    all {
      now.setting.client == "today", h.who != NOBODY, now.last.get(SERVICE) > 0,
      b[i].ends == NO_MARK, not(isCopied(b[i], h)), b.indices().forall(j => (j < i and b[j].ends == NO_MARK) implies isCopied(b[j], h)),
      become({ ...now, box: now.box.setBy(LISTENER, l => l.append({
        of: b[i].of, at: h.who, era: b[i].era, by: "service", ends: NO_MARK, epoch: h.epoch,
      })) }, acts, movers),
    }

  action dropCopy(e: Entry): bool = become({ ...now, box: now.box.setBy(LISTENER, b => b.select(x => x != e)) }, acts, movers)

  /// The listener asks the service before it gives one out. It passes over one whose copy has left the mailbox, and that
  /// copy never comes back. It also passes over one whose session no longer holds the role, but only on an answer that the
  /// service may give. Else the copy waits.
  action giveCopy(i: int): bool =
    val e = now.box.get(LISTENER)[i]
    val h = now.holder.get(SERVICE)
    all {
      not(own(e)),
      if (not(stillStands(e))) dropCopy(e)
      else all {
        goesOn("give_out", SERVICE, roleCutoff(SERVICE)),
        if (not(isFor(e, h))) dropCopy(e)
        else all {
          not(now.seen.contains(e.of)), waitsFor(now, LISTENER, i) == Set(),
          becomeAndSay(given(now, e.of, h), acts, movers, SERVICE),
        },
      },
    }

  // Claims, renewals and releases.

  pure def isRole(a: Act): bool = Set("claim", "renewal", "release").contains(a.kind)

  pure def wrote(w: World, side: str, h: Holder): World =
    val leaves = named(w.box.get(LISTENER), e => not(Set(LANE, h.who).contains(e.at)))
    { ...w, holder: w.holder.set(side, h), left: if (side == LISTENER) w.left.union(leaves) else w.left }

  /// An act that read the record before another one wrote it can write no more. One that waits for its look finds the
  /// record renewed or replaced. One that wrote nothing, since it found its session there, begins again once that changes.
  pure def afterWrite(those: Set[Act], side: str, kind: str, by: str): Set[Act] =
    those.filter(a => not(isRole(a)) or a.side != side or (a.at != "reads" and (a.at != "found" or (by == a.of and kind != "release")))).map(a =>
      if (not(isRole(a)) or a.side != side or a.at == "found") a
      else { ...a, at: if (a.at == "replaced" or by != a.of or kind == "release") "replaced" else "renewed" })

  /// f is the cutoff that the process read: the one that stands, or none. An older one that can never stand again is GONE.
  /// c claims after b, since the two stand for any two. At the service a session that the record names writes nothing.
  /// A session that asks again waits no longer for the answer to its last call, whose write can still land.
  action beginRole(kind: str, who: str, side: str, f: int): bool =
    val h = now.holder.get(side)
    val c = roleCutoff(side)
    all {
      now.begins < now.setting.begins, now.setting.acts.contains(kind),
      if (kind == "claim") who != now.told else (who == now.told and h.who == who),
      who == "c" implies (Set(now.told, h.who).contains("b") or acts.exists(a => a.of == "b")),
      Set(c, 0).contains(f), goesOn(kind, side, f),
      become({ ...now, begins: now.begins + 1 }, acts.filter(a => a.of != who or a.at == "reads").union(Set({
        kind: kind, of: who, side: side, cutoff: if (f == c or canLose) f else GONE, note: if (canLose) now.last.get(side) else 0,
        at: if (h.who == who and side == SERVICE and kind == "claim") "found" else "reads",
      })), movers),
    }

  /// An act whose cutoff is GONE fails at its look, so its caller hears nothing. The epoch of a new holder comes from the
  /// clock, so where two records stand it is above that of the other side too.
  action writeRole(a: Act): bool = all {
    isRole(a), a.at == "reads",
    val h = now.holder.get(a.side)
    val counts = now.setting.client == "today" or servesBoth(now.setting)
    val last = if (isApart) higher(h.epoch, now.holder.get(other(a.side)).epoch) else h.epoch
    val epoch = if (counts and a.kind != "release" and h.who != a.of) last + 1 else h.epoch
    val writes = if (a.kind == "release") { who: NOBODY, heard: false, epoch: epoch } else { who: a.of, heard: h.who == a.of and h.heard, epoch: epoch }
    val rest = afterWrite(acts.exclude(Set(a)), a.side, a.kind, a.of)
    become(wrote(now, a.side, writes), if (a.cutoff == GONE) rest else rest.union(Set({ ...a, at: "stands" })), movers),
  }

  /// The record is read before the cutoff and the note, so the three can be one step. Where two records stand, a session
  /// can hear "held" on each side. The claim with the higher epoch is the newer one then, and what the session hears on the
  /// other side counts no more, also if it released the role there.
  action look(a: Act): bool = all {
    isRole(a), a.at != "reads",
    val c = roleCutoff(a.side)
    val beside = now.holder.get(other(a.side))
    val isOlder = isApart and beside.heard and beside.epoch > now.holder.get(a.side).epoch
    val says = lookSays(a.kind, a.cutoff == c, c, not(now.lost) or a.note == now.note.number, a.at)
    all {
      says != "again",
      becomeAndSay(
        if (says == "done") {
          ...now, told: if (isOlder) now.told else if (a.kind == "release") NOBODY else a.of,
          holder: now.holder.setBy(a.side, h => { ...h, heard: true }),
        } else { ...now, told: if (a.kind == "release" and now.told == a.of) NOBODY else now.told },
        acts.exclude(Set(a)), movers, says),
    },
  }

  // The mover.

  pure def opened(w: World, n: Note): World = {
    ...w, note: n, last: if (n.side == MOVING) w.last else w.last.set(n.side, n.number), quiet: if (n.started) w.quiet else n,
  }

  /// The numbers of a start that holds back both sides after two different records are its own. They go with a minus where
  /// they name the writer of a value, since step 1 of another one can have the same.
  pure def signs(p: Mover): int =
    if (Set("hold back the roles there", "hold back the roles here", "settle").contains(p.at)) 0 - p.number else p.number
  def highestNumber: int = SIDES.map(s => higher(standing(now.mailCut.get(s)), roleCutoff(s))).fold(now.note.number, (x, y) => higher(x, y))

  /// Step 1. A start first ends step 9 of the move that opened the listener, if that has not been done.
  action beginMove: bool =
    val n = highestNumber + 1
    val left = if (now.note.started and now.note.side == LISTENER and not(now.apart))
      now.box.setBy(SERVICE, b => b.select(e => not(own(e)) or e.era >= now.note.number)) else now.box
    all {
      now.moves < now.setting.moves, now.note.side != MOVING,
      become({ ...opened(now, { ...now.note, number: n, started: true }), moves: now.moves + 1, box: left }, acts,
        movers.union(Set({ number: n, leaves: now.note.side, at: "cut off the mail there", carries: NONE, phase: "reads", over: NO_VALUE }))),
    }

  /// A start after two different records under one number. Its first number stands above each other one. A store tells it
  /// which value it wrote, so a second start that chose the same number counts as one with another number here.
  action beginAnew(goal: str): bool =
    val n = movers.map(p => p.number).fold(highestNumber, (x, y) => higher(x, y)) + 1
    all {
      now.moves < now.setting.moves, now.note.side == MOVING, now.note.leaves == NOBODY,
      become({ ...now, moves: now.moves + 1 }, acts,
        movers.union(Set({ number: n, leaves: other(goal), at: "hold back the mail there", carries: NONE, phase: "reads", over: NO_VALUE }))),
    }

  /// Any replica of the service gives a stop up at any moment, but never after two different records.
  action giveUp: bool = all {
    now.note.side == MOVING, now.note.leaves != NOBODY,
    become(opened(now, { number: now.note.number + 1, side: now.note.leaves, leaves: NOBODY, started: false }), acts, movers),
  }

  action goes(p: Mover, at: str, w: World, a: Set[Act]): bool =
    become(w, a, movers.exclude(Set(p)).union(Set({ ...p, at: at, carries: NONE, phase: "reads", over: NO_VALUE })))

  /// The cutoff goes over a lower number or over the mover's own. What the store would refuse from then on is left out at
  /// once, unless the cutoff can be lost: then "none stands" can be true again.
  action cutOffMail(p: Mover, side: str, n: int, at: str): bool = all {
    standing(now.mailCut.get(side)) <= n,
    goes(p, at, { ...now, mailCut: now.mailCut.setBy(side, c => { number: n, stands: true, high: higher(n, c.high) }) },
      acts.filter(a => a.kind != "send" or a.side != side or canLose or storeTakes(a.cutoff, n))),
  }
  action cutOffRoles(p: Mover, side: str, n: int, at: str): bool = all {
    roleCutoff(side) <= n,
    goes(p, at, { ...now, roleCut: now.roleCut.set(side, [{ number: n, by: signs(p), nth: 1 }]) },
      if (canLose) acts
      else acts.filter(a => not(isRole(a)) or a.side != side or a.at == "reads")
        .map(a => if (isRole(a) and a.side == side) { ...a, cutoff: GONE } else a)),
  }

  action turnsTo(p: Mover, phase: str, over: Value, w: World): bool =
    become(w, acts, movers.exclude(Set(p)).union(Set({ ...p, phase: phase, over: over })))
  /// A revision that neither stands nor is known to a mover.
  def freshValue(p: Mover, side: str, number: int): Value =
    val known = now.roleCut.get(side).indices().map(i => now.roleCut.get(side)[i]).union(movers.map(q => q.over))
    { number: number, by: signs(p), nth: least(1.to(9).filter(k => not(known.contains({ number: number, by: signs(p), nth: k })))) }
  pure def withValue(values: List[Value], side: str, v: Value): List[Value] =
    val all_ = values.append(v)
    if (all_.length() > keeps(side)) all_.slice(1, all_.length()) else all_

  /// Where the cutoff of the holders can be lost, a mover that finds no number may be a late one that nothing holds back.
  /// So it first writes an empty value of its own, also over an empty one that it finds. Then it reads the note, and ends
  /// if that has gone on. Only then it writes its number, over just that value. Each write goes over the value that the
  /// mover has seen last. A mover whose write is refused reads again. It goes on once each value that the store keeps is
  /// its own. Before a loss the note that it reads can be old. While a mover holds back both sides, its note has not gone
  /// on as long as the two records differ.
  action cutOffRolesWithCare(p: Mover, side: str, n: int, at: str): bool =
    val values = now.roleCut.get(side)
    val found = newest(values)
    if (p.phase == "reads") all { found.number <= n, turnsTo(p, if (found.number == 0) "empties" else "writes", found, now) }
    else if (p.phase == "asks")
      all { not(now.lost) or (if (signs(p) < 0) isApart else now.note.number == n), turnsTo(p, "writes", p.over, now) }
    else if (found != p.over) turnsTo(p, "reads", NO_VALUE, now)
    else if (p.phase == "empties")
      val v = freshValue(p, side, 0)
      turnsTo(p, "asks", v, { ...now, roleCut: now.roleCut.set(side, withValue(values, side, v)) })
    else
      val v = freshValue(p, side, n)
      val after = withValue(values, side, v)
      val w = { ...now, roleCut: now.roleCut.set(side, after) }
      if (after.length() == keeps(side) and after.indices().forall(i => after[i].number == n)) goes(p, at, w, acts)
      else turnsTo(p, "writes", v, w)

  action cutOffHolders(p: Mover, side: str, n: int, at: str): bool =
    if (now.setting.loses.contains("roles")) cutOffRolesWithCare(p, side, n, at) else cutOffRoles(p, side, n, at)

  /// The messages whose end has begun on the leaving side. In the stop only a mark before its cutoff counts. On a way back
  /// the ones that senders stored at the listener count too, since the next place covers them.
  def hasEnded(p: Mover): Set[str] =
    named(now.box.get(p.leaves), e => own(e) and e.ends != NO_MARK and (p.at == "copy ahead" or e.ends <= p.number))
      .union(named(covered(p), e => e.ends != NO_MARK and e.ends < p.number))
  /// Of these the sender still has to hear, but for the ones whose receipt was taken.
  def untold(p: Mover): Set[str] = hasEnded(p).exclude(named(now.box.get(p.leaves), e => e.ends == RECEIPT))
  def covered(p: Mover): List[Entry] =
    if (p.leaves == SERVICE) now.box.get(LISTENER).select(e => e.by == "sender" and e.era < p.number) else []

  /// What an earlier mover copied counts as nothing. Of a message that lies at the listener alone, the outcome at the
  /// service can say that it has ended there.
  def toCopy(p: Mover): Set[str] =
    val there = other(p.leaves)
    named(now.box.get(p.leaves), own).union(named(covered(p), own).exclude(now.ended)).exclude(hasEnded(p))
      .exclude(named(now.box.get(there), e => own(e) and (e.era >= p.number or (there == SERVICE and e.by == "sender"))))
  /// The copies whose message has ended meanwhile, or was read by a receipt that the service has noted.
  def voids(p: Mover): Set[str] =
    val there = now.box.get(other(p.leaves))
    named(there, own).intersect(now.ended.union(hasEnded(p)))
      .union(named(there, e => e.by == "mover" and e.era >= p.number and e.ends == RECEIPT))

  /// Every copy carries the condition that the mover's own cutoff still stands.
  action copies(p: Mover, side: str, those: Set[str]): bool = all {
    those != Set(), standing(now.mailCut.get(side)) == p.number,
    become(putIn(now, side, {
      of: firstOf(now, those), at: if (side == SERVICE) MAILBOX else LANE, era: now.mailCut.get(side).high, by: "mover", ends: NO_MARK, epoch: 0,
    }), acts, movers),
  }
  /// Steps 4 and 7.
  action copyMail(p: Mover): bool = copies(p, other(p.leaves), toCopy(p))

  def differs(p: Mover): bool =
    val here = now.holder.get(p.leaves)
    val there = now.holder.get(other(p.leaves))
    here.who != there.who or (here.who != NOBODY and here.epoch != there.epoch)

  action carry(p: Mover, h: Holder): bool = become(now, acts, movers.exclude(Set(p)).union(Set({ ...p, carries: h })))
  action readHolder(p: Mover): bool = all { differs(p), carry(p, now.holder.get(p.leaves)) }
  /// The write carries the condition that the mover's own value still stands, and not only its number.
  action writeHolder(p: Mover, side: str): bool =
    val c = newest(now.roleCut.get(side))
    all {
      c.number == p.number, c.by == signs(p),
      goes(p, p.at, wrote(now, side, p.carries), afterWrite(acts, side, "copy", "a mover")),
    }

  action stop(p: Mover): bool = all {
    now.note.number == p.number,
    goes(p, "cut off the mail here", opened(now, { number: p.number + 1, side: MOVING, leaves: p.leaves, started: true }), acts),
  }

  /// Step 7 sends the notice of an end that had begun before the stop, and deletes the void copies in the mailbox.
  action endForThem(those: Set[str]): bool = become(endedAt(now, LISTENER, firstOf(now, those)), withoutSends(firstOf(now, those)), movers)
  action deleteVoids(p: Mover): bool =
    become({ ...now, box: now.box.setBy(SERVICE, b => b.select(e => not(voids(p).contains(e.of)))) }, acts, movers)

  /// Step 8. The place covers what was carried over, and on the way back it names the void copies too.
  action open(p: Mover): bool =
    val there = other(p.leaves)
    val place = if (p.leaves == LISTENER) p.number + 1 else p.number
    val w = opened(now, { number: p.number + 2, side: there, leaves: NOBODY, started: true })
    val rest = now.box.get(LISTENER).select(e => not(own(e)) or (not(isDone(place, e)) and not(voids(p).contains(e.of))))
    val gone = now.box.get(LISTENER).select(e => own(e) and isDone(place, e))
    val after = {
      ...w, place: place, done: if (p.leaves == LISTENER and w.setting.loses.contains("roles")) gone else [], box: w.box.set(LISTENER, rest), apart: false,
      holder: w.holder.setBy(there, h => { ...h, heard: now.holder.get(p.leaves).heard }),
    }
    all {
      now.note.number == p.number + 1,
      if (now.setting.client == "today" and p.leaves == SERVICE) goes(p, "empty here", after, acts)
      else become(after, acts, movers.exclude(Set(p))),
    }

  /// Step 3 removes only what an earlier try copied. What a sender stored there is unread: it was never copied to the
  /// side that the group leaves. Step 9 removes all that the move has read, and leaves a noted receipt to the service.
  action empty(p: Mover, side: str, which: Entry => bool, at: str): bool =
    goes(p, at, { ...now, box: now.box.setBy(side, b => b.select(e => not(which(e)))) }, acts)

  // Two different records under one number.

  /// The copies of earlier moves that lie on the side there alone. Where such a move was finished, no other copy is left,
  /// and this move takes away or covers each copy of an earlier one.
  def alone(p: Mover): List[Entry] =
    now.box.get(other(p.leaves)).select(e => e.by == "mover" and not(named(now.box.get(p.leaves), own).contains(e.of)))
  pure def endsBefore(e: Entry, n: int): bool = e.ends != NO_MARK and e.ends < n

  /// Who holds the role is settled on the side that the group leaves, before a record counts again: the one with the
  /// higher epoch, and nobody where the two sides say different things under one. So are the copies of alone: the sender of
  /// each one that has ended hears of it, and the others come to that side. Then the mover writes step 1. Where nobody
  /// holds the role, a session may have heard "held" on the other side under the same epoch. It learns at its next call that
  /// this counts no more.
  action settle(p: Mover): bool =
    val here = now.holder.get(p.leaves)
    val there = now.holder.get(other(p.leaves))
    val n = p.number + 1
    val tells = named(alone(p), e => endsBefore(e, p.number) and e.ends != RECEIPT)
    val lacks = named(alone(p), e => not(endsBefore(e, p.number)))
    if (p.carries != NONE) writeHolder(p, p.leaves)
    else if (there.epoch > here.epoch) all { isApart, carry(p, there) }
    else if (there.epoch == here.epoch and here.who != NOBODY and here.who != there.who)
      all { isApart, carry(p, { ...here, who: NOBODY, heard: false }) }
    else if (tells != Set()) all { isApart, standing(now.mailCut.get(LISTENER)) == p.number, endForThem(tells) }
    else if (lacks != Set()) all { isApart, copies(p, p.leaves, lacks) }
    else all {
      isApart,
      val w = { ...now, holder: now.holder.setBy(p.leaves, h => { ...h, heard: h.heard and h.who != NOBODY }) }
      become(opened(w, { number: n, side: p.leaves, leaves: NOBODY, started: true }), acts,
        movers.exclude(Set(p)).union(Set({ ...p, number: n, at: "cut off the mail there" }))),
    }

  action moverStep(p: Mover): bool =
    val there = other(p.leaves)
    if (p.at == "cut off the mail there") cutOffMail(p, there, p.number, "cut off the roles there")
    else if (p.at == "cut off the roles there") cutOffHolders(p, there, p.number, "look")
    else if (p.at == "look") all { not(now.lost) or now.note.number == p.number, goes(p, if (there == SERVICE) "empty" else "copy ahead", now, acts) }
    else if (p.at == "empty") empty(p, there, e => e.by == "mover" and e.era < p.number, "copy ahead")
    else if (p.at == "empty here") empty(p, p.leaves, e => own(e) and e.era < p.number + 2 and e.ends != RECEIPT, "done")
    else if (p.at == "done") become(now, acts, movers.exclude(Set(p)))
    else if (p.at == "hold back the mail there") cutOffMail(p, there, p.number, "hold back the mail here")
    else if (p.at == "hold back the mail here") cutOffMail(p, p.leaves, p.number, "hold back the roles there")
    else if (p.at == "hold back the roles there") cutOffHolders(p, there, p.number, "hold back the roles here")
    else if (p.at == "hold back the roles here") cutOffHolders(p, p.leaves, p.number, "settle")
    else if (p.at == "settle") settle(p)
    else if (p.carries != NONE) writeHolder(p, there)
    else if (p.at == "copy ahead") any { copyMail(p), all { now.holder.get(p.leaves).who != NOBODY, readHolder(p) }, stop(p) }
    else if (p.at == "cut off the mail here") cutOffMail(p, p.leaves, p.number + 1, "cut off the roles here")
    else if (p.at == "cut off the roles here") cutOffHolders(p, p.leaves, p.number + 1, "copy the rest")
    else if (untold(p) != Set()) endForThem(untold(p))
    else if (toCopy(p) != Set()) copyMail(p)
    else if (there == SERVICE and voids(p) != Set()) deleteVoids(p)
    else if (differs(p)) readHolder(p)
    else open(p)

  /// The newest value of a cutoff is lost: one of the holders at any moment, one of the messages only while no move runs.
  /// Where a store keeps more values, the one before shows again. What was under way then for a message is left out, but
  /// for the store "mail and its sends", which shows the loss that the design accepts. From then on nobody goes by an old
  /// note. A mover that stands still can still go on.
  action lose(store: str, side: str): bool = all {
    not(now.lost), now.setting.loses.contains(store),
    if (store == "roles") all {
      now.roleCut.get(side) != [],
      become({ ...now, roleCut: now.roleCut.setBy(side, l => l.slice(0, l.length() - 1)), lost: true }, acts, movers),
    } else all {
      now.note.side != MOVING, now.mailCut.get(side).stands,
      become({
        ...now, mailCut: now.mailCut.setBy(side, c => { ...c, stands: false }), lost: true, last: now.last.set(other(now.note.side), 0), quiet: now.note,
      }, if (store == "mail") Set() else acts, movers),
    },
  }

  action step = any {
    { nondet side = SIDES.oneOf() any {
      { nondet m = now.setting.messages.oneOf() beginSend(m, side) },
      { nondet kind = Set("claim", "renewal", "release").oneOf()
        nondet who = now.setting.sessions.union(Set("a")).oneOf()
        nondet f = Set(roleCutoff(side), 0).oneOf()
        beginRole(kind, who, side, f) },
      { nondet i = now.box.get(side).indices().oneOf() give(side, i) },
      { nondet store = now.setting.loses.oneOf() lose(store, side) },
    } },
    { nondet a = acts.oneOf() any {
      { nondet hears = Set(true, false).oneOf() writeSend(a, hears) },
      writeRole(a), look(a), mark(a), notice(a),
    } },
    { nondet i = now.box.get(LISTENER).indices().oneOf() any { giveCopy(i), passOver(i), beginEnd(i), missingNotice(now.box.get(LISTENER)[i].of) } },
    { nondet i = now.box.get(SERVICE).indices().oneOf() any { endAtService(i), deleteRead(i), storeCopy(i) } },
    { nondet i = now.done.indices().oneOf() giveDone(i) },
    { nondet m = now.seen.oneOf() confirm(m) },
    { nondet p = movers.oneOf() moverStep(p) },
    { nondet goal = SIDES.oneOf() beginAnew(goal) },
    forward, beginMove, giveUp,
  }

  // What has to hold.

  def servedBy: str = if (now.note.side == MOVING) now.note.leaves else now.note.side

  /// Whether a message at the listener waits for a copy that the service keeps from going out.
  def isStuck(i: int): bool = now.note.side == LISTENER and waitsFor(now, LISTENER, i).exists(e => not(own(e)) and stillStands(e))

  /// Each message that was accepted, that nobody has read and whose sender has heard of no end stands on the side that
  /// serves, or in a stop on the one that the group leaves. A mark there counts, since its notice still goes out. After
  /// two records under one number it may stand on either side, until a move has opened one. A move that is given up before
  /// that leaves it where it is: the status of the group names it, and it waits for a later move that opens the other side.
  def stands(side: str, m: str): bool =
    places(now.box.get(side), e => own(e) and e.of == m).exists(i => side == SERVICE or not(isStuck(i)))
  val noMessageIsLost = now.accepted.exclude(now.read).exclude(now.ended).forall(m =>
    if (now.apart) SIDES.exists(side => stands(side, m)) else stands(servedBy, m))
  /// No message comes for the first time after a newer one. The mail of a former holder is left out. After a start with two
  /// different records no message is older than another one, as beginSend says.
  val noMessageComesLate = not(now.disorder)
  /// The session that last heard "held" is the holder where the group is served.
  val oneHolder = now.note.side != MOVING implies not(isFormer(now, now.holder.get(now.note.side)))
  val noMessageAtAFormerHolder = not(now.former)
  /// No message whose sender heard of an unread end lies unread on the side that serves. After a start with two different
  /// records one can: the other side had a copy of its own, and the mover does not ask the one side what the other ended.
  val noMessageEndsAndGoesOn = now.note.side != MOVING implies
    (fromTwoRecords or now.ended.intersect(named(now.box.get(now.note.side), own)) == Set())
  /// No end begins by a note with a start time.
  val noMessageEndsDuringAMove = not(now.aged)
  /// No sender hears of an unread end of a message whose receipt was taken.
  val noReadMessageEnds = not(now.wronged)

  val moved = now.note.side == SERVICE and now.setting.serves == LISTENER and now.read != Set()
  val cameBack = now.note.side == LISTENER and now.place > 0 and now.last.get(SERVICE) > 0 and now.last.get(LISTENER) > now.last.get(SERVICE)
  val newHolder = now.note.side == SERVICE and now.setting.serves == LISTENER and now.told == "b"
  val toldOfAnEnd = now.note.side != now.setting.serves and now.ended != Set()
}
