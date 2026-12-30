// -*- mode: Bluespec; -*-
/// The mark that an owner sets on the session of a suspended agent, the answers of fan-out and of
/// the role service to it, and what each reader concludes from it. README.md names what the model
/// leaves out.
///
/// Every act of more than one step is an `Op`: `at` counts its steps, and each step makes one read
/// or one write. A process that pauses is an op that no step picks. A process that stops loses its
/// ops and its memory.
module suspended_marks {
  // Session a has an owner of two processes, P and its successor Q. Session b's owner is S.
  pure val SESSIONS = Set("a", "b")
  pure val OWNERS = Set("P", "Q", "S")
  pure val SLICES = Set("F", "G")
  // Each thread and the process that it belongs to.
  pure val PROCESS_OF = Map(
    "P" -> "P", "Q" -> "Q", "S" -> "S", "F" -> "F", "G" -> "G",
    "judge" -> "R", "send" -> "R", "claim" -> "R",
    "renew" -> "D", "sign" -> "D", "leave" -> "D",
    "O" -> "O"
  )
  pure val STORES = Set("marks", "fanout", "roles", "mailbox", "log", "places")
  pure val SENDS = 2
  pure val LOSSES = 2

  // st is missing, stands, ended or damaged: a value that nobody can decode. stays says of an end that somebody else than the
  // owner wrote it: it does not go by its age. word is the time of an operator's end, 0 for each other value.
  type Mark = { st: str, id: int, gen: int, rev: int, stays: bool, word: int }
  type Answer = { st: str, id: int, upTo: int, stores: int, rev: int }
  // gone says that an operator wrote it for an owner that never comes back.
  type Complete = { store: int, rev: int, gone: bool }
  // The last entry on the subject of a session's list: st is missing, list or end, sig the sign-in
  // that it names, gen the agent, and log the identity of the log at that sign-in or end, which a renewal
  // keeps. age is 0 when written, 1 once it must be written again, and 2 once the read service judged at
  // serial `judged` that no mark keeps it.
  type Entry = { st: str, sig: int, gen: int, n: int, log: int, age: int, judged: int }
  type Place = { box: int, n: int }
  // A message that its agent has not handled: n is its number in the log, 0 for a role message, and
  // c the number of its copy, 0 before it is copied.
  type Post = { s: str, sent: int, n: int, c: int, role: bool }
  // The owner's durable record: st is running, suspending, suspended, starting (the owner decided to
  // start the agent) or started (it runs, and has not reported back). id is the mark in force and store the store of
  // marks in which it stands. open is a mark that the owner is about to write in openStore, or has written without
  // knowing yet that it stands. So the record names each mark that a process can write, and an end of either one ends
  // the suspend. mail and roles are the answers "nothing waits" to the mark in force, on which the agent is frozen.
  // isEnded says that the owner has seen an end by somebody else, isOver that the store has taken the owner's own end.
  // While an agent runs with a mark that is not over, its end is owed. It names one that is over until both answers are
  // gone. unmarked is the store that has refused its mark for good. word is the time of the last operator's end that the
  // owner has answered, which stays over each later suspend. mustReport says that an agent runs whose mark ends only after its
  // next report: a mark stood that the record did not name. debts are the marks that somebody else has ended, an operator apart, and
  // whose end the owner has yet to write again. drains says that an answer can be left, and asks that two looks that
  // find none may prove from here on that none is. Each answer that anybody finds takes asks away.
  type Record = { st: str, id: int, gen: int, mail: Answer, roles: Answer, isEnded: bool, isOver: bool, store: int, open: int, openStore: int,
    unmarked: int, word: int, drains: bool, asks: bool, found: int, mustReport: bool, debts: Set[int] }
  // isStale says that the record has changed since the act judged it. The act may still write its end, and no longer the record.
  type Op = {
    kind: str, at: int, s: str, id: int, gen: int, n: int, mark: Mark, answer: Answer, was: int,
    complete: Complete,
    verdict: str, newest: int, serial: int, isTold: bool, isStale: bool
  }
  type World = {
    ids: str -> int, seqs: str -> int,
    marks: str -> Mark, complete: str -> Complete,
    // The store of marks has no leader that answers fan-out. Its servers cannot read a value there, and the
    // owners' readers stop before it, so they bring no mark.
    isMute: bool, isDeaf: bool,
    mail: str -> Answer, roles: str -> Answer,
    lists: str -> Entry, places: str -> Place, posts: Set[Post],
    // Fan-out's store: the slice's term, how far it has read the log, and each session's newest copy (-1
    // while it is not known).
    slice: int, passed: int, newest: str -> int,
    lease: str -> { held: bool, rev: int },
    records: str -> Record, room: bool,
    // What the runtime shows, whatever the record says: the sessions whose agent is suspended, and those whose suspend
    // from before a restore of the record has yet to take effect.
    // isBlind says that the runtime gives the owners no answer.
    // reported holds the sessions whose agent has sent a call since the record asked it for a report.
    sleeping: Set[str], dozing: Set[str], isBlind: bool, reported: Set[str],
    // The older values of each key, which a server that lags still gives.
    oldMarks: str -> Set[Mark], oldMail: str -> Set[Answer], oldRoles: str -> Set[Answer],
    // What each owner's reader still has to bring, and what each process holds in memory: the store of marks that an
    // owner's process last read the identity of, 0 before that, a slice owner's term, the last number that a process
    // of fan-out has asked the store of marks for and the marks that it knows, and the sessions that fan-out and the
    // role service have to look at.
    news: str -> Set[str], knows: str -> int, terms: str -> int, asked: str -> { store: int, n: int },
    follows: str -> str -> Mark, todo: str -> Set[str],
    ops: str -> Op, down: Set[str],
    // The agent: silent without a heartbeat since `beat`, awake since its last sign-in, signed the sign-in
    // it runs under, left the one it ended.
    silent: str -> bool, beat: str -> int, awake: str -> int, signed: str -> int, left: str -> int,
    nextId: int, nextSig: int, serial: int, sends: int, losses: int,
    // The scene and its sessions, and how many steps the search has made.
    scene: str, scope: Set[str], age: int,
    // Ghosts. broken names each property that a step broke; seen names each situation reached.
    // cut is when the mark of the present suspend was written, since when a session last began to be kept, freed
    // whether an end or an operator let its roles go, ended the id of every mark that ended, gap whether mail was
    // lost that the agent has not heard of, owed the agents that a loss starts, quiet the sessions
    // whose confirmed mark the servers lost without a word, or an end that two such losses let through
    // took away, until the next mark, lostWakes those whose "waits since" was lost so, and told those whose
    // owner has seen the present mark ended. strays holds the sessions whose standing mark their owner has
    // yet to find, since what said that it is over was lost: the servers lost its end without a word, a store of marks
    // was lost with an end of the session in it (lostEnds, until the key is written again) and the mark came late, a mark landed
    // over an end on whose number it was decided, since the servers had given that number out twice, or the record came back
    // from before (restored). closed holds the sessions whose present suspend somebody else has ended,
    // for as long as the store holds that end. replaced holds the ends by somebody else over which their owner's mark has gone.
    // mustEnd holds the sessions whose suspend is over although a mark has gone over the end of it. givenAway holds the sessions
    // whose owner an operator has called gone during their present suspend, until its owner writes a mark again.
    broken: Set[str], seen: Set[str], cut: str -> int, since: str -> int, freed: str -> bool,
    ended: Set[(int, str, int)], gap: str -> bool, owed: Set[str], quiet: Set[str], lostWakes: Set[str], told: Set[str], replaced: str -> Set[int], mustEnd: Set[str], strays: Set[str], closed: Set[str],
    lostEnds: Set[str], restored: Set[str], givenAway: Set[str],
    // The mark that an owner has found beside a record that did not name it, until the agent has sent a call after that. The
    // agent can sleep under it. 0 is none.
    strange: str -> int,
  }

  pure val NO_MARK: Mark = { st: "missing", id: 0, gen: 0, rev: 0, stays: false, word: 0 }
  pure val NO_ANSWER: Answer = { st: "missing", id: 0, upTo: 0, stores: 0, rev: 0 }
  pure val KNOWS_NONE: str -> Mark = SESSIONS.mapBy(_ => NO_MARK)
  // The store that an act names whose connection has closed.
  pure val CLOSED = 0
  pure val NO_COMPLETE: Complete = { store: 0, rev: 0, gone: false }
  // The id of an operator's end where no mark can be named, and that of the owner's own end over it.
  pure val NO_NAME = -1
  // What the record has for a mark that nobody can decode.
  pure val DAMAGED = 10000
  pure val NO_ENTRY: Entry = { st: "missing", sig: 0, gen: 0, n: 0, log: 0, age: 0, judged: 0 }
  pure val IDLE: Op = {
    kind: "idle", at: 0, s: "a", id: 0, gen: 0, n: 0, mark: NO_MARK, answer: NO_ANSWER, was: 0,
    complete: NO_COMPLETE, verdict: "", newest: 0, serial: 0, isTold: false, isStale: false
  }

  pure def sessionOf(p: str): str = if (p == "S") "b" else "a"
  pure def isUp(x: World, p: str): bool = not(x.down.contains(p))
  pure def isIdle(x: World, t: str): bool = x.ops.get(t).kind == "idle" and isUp(x, PROCESS_OF.get(t))
  pure def begin(x: World, t: str, op: Op): World =
    if (isIdle(x, t)) { ...x, ops: x.ops.set(t, { ...op, at: 1 }) } else x
  pure def go(x: World, t: str, op: Op): World = { ...x, ops: x.ops.set(t, { ...op, at: op.at + 1 }) }
  pure def drop(x: World, t: str): World = { ...x, ops: x.ops.set(t, IDLE) }
  pure def breaks(x: World, property: str, isBroken: bool): World =
    if (isBroken) { ...x, broken: x.broken.union(Set(property)) } else x
  pure def sees(x: World, situation: str, isReached: bool): World =
    if (isReached) { ...x, seen: x.seen.union(Set(situation)) } else x
  pure def isOfTheMailbox(x: World, place: Place): bool = place.box == x.ids.get("mailbox")
  pure def frozen(x: World, s: str): bool = x.sleeping.contains(s)
  // A suspended agent is away until it has signed in again. A heartbeat before that is an old one.
  pure def isAway(x: World, s: str): bool = frozen(x, s) or (x.records.get(s).st == "started" and x.signed.get(s) == 0)

  // A value that nobody can decode counts as a mark that stands.
  pure def isOn(mark: Mark): bool = mark.st == "stands" or mark.st == "damaged"
  // An end lets the roles and the answers of a suspended session go. An operator's word that its owner is gone does so only while no
  // mark stands.
  pure def isLetGo(x: World, s: str): bool = x.freed.get(s) or (x.givenAway.contains(s) and not(isOn(x.marks.get(s))))
  // What a reader concludes from the mark and `complete`, read in the store `store`.
  pure def keeps(mark: Mark, complete: Complete, store: int): bool =
    isOn(mark) or (mark.st == "missing" and complete.store != store)
  // Whether a mark of s can stand, by what is in the store and not by what a service concludes from it: anything but an end, and
  // nothing at all only where `complete` names this store.
  pure def kept(x: World, s: str): bool =
    if (x.marks.get(s).st == "missing") x.complete.get(s).store != x.ids.get("marks") else x.marks.get(s).st != "ended"

  // A change of a key is news to the owner's reader, from which any process of the owner may take it.
  pure def tell(x: World, s: str, key: str): World = { ...x, news: x.news.setBy(s, old => old.union(Set(key))) }
  pure def lookAt(x: World, p: str, sessions: Set[str]): World =
    if (isUp(x, p)) { ...x, todo: x.todo.setBy(p, old => old.union(sessions)) } else x
  pure def tellSlice(x: World, s: str): World = SLICES.fold(x, (y, f) =>
    if (y.terms.get(f) == y.slice) lookAt(y, f, Set(s).intersect(known(y, f))) else y)
  pure def since(x: World, y: World): World = { ...y, serial: y.serial + 1,
    since: SESSIONS.mapBy(s => if (kept(y, s) and not(kept(x, s))) y.serial + 1 else y.since.get(s)) }
  pure def putMark(x: World, s: str, mark: Mark): World = {
    val rev = x.seqs.get("marks") + 1
    val y = { ...x, seqs: x.seqs.set("marks", rev), marks: x.marks.set(s, { ...mark, rev: rev }),
      oldMarks: x.oldMarks.setBy(s, old => old.union(Set(x.marks.get(s)))) }
    since(x, lookAt(tell(y, s, "mark"), "R", Set(s)))
  }
  // Its owner's end goes under the record's own mark, and else under the one that it was found to have.
  pure def ownId(r: Record): int = if (r.id > 0) r.id else r.open
  pure def endId(r: Record): int = if (ownId(r) > 0) ownId(r) else r.found
  pure def isMarkOwed(r: Record): bool = ownId(r) > 0 and not(r.isOver)
  // The mark whose end goes out next: the record's own, then one that somebody else has ended.
  pure def dueId(r: Record): int = if (isMarkOwed(r)) ownId(r) else r.debts.fold(0, (id, debt) => if (id == 0) debt else id)
  pure def nextEnd(r: Record): int = if (dueId(r) > 0) dueId(r) else endId(r)
  pure def names(r: Record, id: int): bool = id > 0 and (id == r.id or id == r.open)
  // An operator means the session, whatever mark that end names, and also before the first mark of a suspend. One that the
  // owner has answered says nothing any more.
  pure def isUnanswered(r: Record, mark: Mark): bool = mark.st == "ended" and mark.word > 0 and mark.word != r.word
  pure def isEndedBy(r: Record, mark: Mark): bool =
    if (mark.word > 0) isUnanswered(r, mark) else mark.st == "ended" and mark.stays and names(r, mark.id)
  pure def isOwed(r: Record): bool = r.st == "running" and (dueId(r) > 0 or (r.found > 0 and not(r.mustReport)))
  // Only answers to its last marks can be left of an agent that runs and is owed no end. It is at rest without them.
  pure def isOwedNothing(r: Record): bool = r.st == "running" and not(isOwed(r))
  pure def isAtRest(r: Record): bool = r.st == "running" and endId(r) == 0 and r.debts == Set() and not(r.drains)
  // A mark stands that no record expects. No act of an owner's process may lead there, whatever the process has read.
  pure def isStray(x: World, s: str): bool = {
    val r = x.records.get(s)
    x.marks.get(s).st == "stands" and x.marks.get(s).id != r.found and (isOwedNothing(r) or (r.st == "suspending" and endId(r) == 0))
  }
  pure def leavesNoStray(x: World, s: str): World =
    breaks(x, "endNotRefusedForGood", isStray(x, s) and not(x.strays.contains(s)))
  // wasTold says that the owner had seen the present mark ended before it judged that this one is due. isLate says that it
  // was decided in a store before this one. Such a mark is one to find later only where an end that would have refused it
  // was lost, with that store or without a word, and any mark is after a restore of the record.
  pure def putStands(x: World, s: str, id: int, gen: int, wasTold: bool, isLate: bool): World = {
    val key = (x.ids.get("marks"), s, id)
    val isUnexpected = isLate or x.records.get(s).st == "running" or not(names(x.records.get(s), id))
    val y = breaks(x, "endHolds", x.ended.contains(key) or wasTold or x.closed.contains(s))
    leavesNoStray(putMark({ ...y, cut: if (names(x.records.get(s), id)) y.cut.set(s, y.serial + 1) else y.cut, freed: y.freed.set(s, false), givenAway: y.givenAway.exclude(Set(s)),
      quiet: y.quiet.exclude(Set(s)), lostEnds: y.lostEnds.exclude(Set(s)),
      strays: if (y.restored.contains(s) or (isUnexpected and y.lostEnds.contains(s))) y.strays.union(Set(s)) else y.strays.exclude(Set(s)) }, s, { st: "stands", id: id, gen: gen, rev: 0, stays: false, word: 0 }), s)
  }
  pure def putEnded(x: World, s: str, mark: Mark, reason: str): World = {
    val now = x.marks.get(s)
    val r = x.records.get(s)
    val hitsAnother = now.st == "stands" and now.rev == mark.rev and now.id != mark.id
    val closes = (r.st != "running" or frozen(x, s)) and (reason == "operator" or (reason != "resumed" and names(r, mark.id)))
    putMark({ ...x, freed: x.freed.set(s, reason != "resumed"), ended: x.ended.union(Set((x.ids.get("marks"), s, mark.id))),
      replaced: if (reason == "resumed") x.replaced.setBy(s, old => old.exclude(Set(mark.id))) else x.replaced,
      quiet: if (hitsAnother) x.quiet.union(Set(s)) else x.quiet, strays: x.strays.exclude(Set(s)), lostEnds: x.lostEnds.exclude(Set(s)),
      closed: if (closes) x.closed.union(Set(s)) else x.closed },
      s, { ...mark, st: "ended", stays: reason != "resumed", word: if (reason == "operator") x.serial + 1 else 0 })
  }

  // ---- The owner. Its record is durable, and each change of it is one conditional write.
  // A process that has judged the record before is refused its own change after it.
  pure def setRecord(x: World, s: str, record: Record): World = if (x.records.get(s) == record) x else { ...x, records: x.records.set(s, record),
    ops: OWNERS.fold(x.ops, (ops, p) => if (ops.get(p).s == s and ops.get(p).at > 1) ops.setBy(p, op => { ...op, isStale: true }) else ops) }
  // A look asks any server for one key: it brings the key's value, an older one, or nothing. What the reader
  // brings is one of these too, and says nothing about a key that it does not bring. The owner judges each value
  // by its record alone, and holds no key in memory.
  pure def lookAtMark(x: World, p: str, seen: Mark): World =
    begin(x, p, { ...IDLE, kind: "mark", s: sessionOf(p), n: x.ids.get("marks"), mark: seen })
  pure def lookAtAnswer(x: World, p: str, key: str, seen: Answer): World =
    begin(x, p, { ...IDLE, kind: key, s: sessionOf(p), answer: seen })
  pure def answerOf(x: World, s: str, key: str): Answer = if (key == "mail") x.mail.get(s) else x.roles.get(s)
  pure def ownerLook(x: World, p: str, key: str): World =
    if (key == "mark") lookAtMark(x, p, x.marks.get(sessionOf(p)))
    else lookAtAnswer(x, p, key, answerOf(x, sessionOf(p), key))
  pure def deliver(x: World, p: str, key: str): World = {
    val s = sessionOf(p)
    val y = { ...x, news: x.news.setBy(s, old => old.exclude(Set(key))) }
    if (not(isIdle(x, p)) or not(x.news.get(s).contains(key)) or (key == "mark" and x.isDeaf)) x
    else if (key == "mark" and x.marks.get(s).st == "missing") y
    else ownerLook(y, p, key)
  }
  pure def breakReader(x: World, s: str): World = { ...x, news: x.news.set(s, Set()) }

  // While the end of its last mark is owed, an agent is not suspended again: the record would lose that mark. Nor is it while
  // an answer to that mark is left.
  pure def suspend(x: World, p: str): World = {
    val s = sessionOf(p)
    val r = x.records.get(s)
    if (not(isIdle(x, p)) or not(isAtRest(r)) or x.signed.get(s) == 0) x
    else setRecord({ ...x, told: x.told.exclude(Set(s)), closed: x.closed.exclude(Set(s)), mustEnd: x.mustEnd.exclude(Set(s)), restored: x.restored.exclude(Set(s)), givenAway: x.givenAway.exclude(Set(s)) }, s,
      { ...r, st: "suspending" })
  }
  // The record without its last mark. What is owed for others stays: the way to the last answer, and the end of a mark that
  // was found beside the record.
  pure def bare(r: Record): Record =
    { ...r, id: 0, store: 0, open: 0, openStore: 0, isEnded: false, isOver: false, unmarked: 0, mail: NO_ANSWER, roles: NO_ANSWER }
  pure def rest(r: Record): Record = { ...bare(r), drains: false, asks: false }
  // The suspend is over with that, and what somebody ended of it says nothing about the next one.
  pure def restsFor(x: World, s: str): World =
    setRecord({ ...x, told: x.told.exclude(Set(s)), closed: x.closed.exclude(Set(s)) }, s, rest(x.records.get(s)))
  // Nobody writes the only mark of a suspend again once the record has left that state.
  pure def leaves(r: Record): Record =
    if (r.st == "suspending" and r.open > 0) { ...r, id: r.open, store: 0, open: 0, openStore: 0 } else r
  // The record asks for a report. None from before that counts.
  pure def asksAnew(x: World, s: str): World = { ...x, reported: x.reported.exclude(Set(s)) }

  // The runtime shows the agent suspended, and no suspend of the record explains that: the agent is started, also once more
  // where a start had no effect. "Suspending" explains nothing, since the freeze is one with the record that allows it. An
  // end by somebody else stays recorded. Else the agent gets a mark again, under a new id: the owner's own end of the last
  // one says nothing about this one. In each pass the owner compares the two before anything else of the pass reads the
  // record, and so does each reading of a record that says that the agent runs or is suspending.
  pure def found(x: World, s: str): World = {
    val r = x.records.get(s)
    val z = if (r.isOver and not(r.isEnded)) bare(r) else leaves(r)
    val y = if (z.openStore == 0) { ...z, open: 0 } else z
    if (not(x.isBlind) and frozen(x, s) and Set("running", "suspending", "started").contains(r.st))
      setRecord(asksAnew(x, s), s, { ...y, st: "starting", drains: true, asks: false, mustReport: false })
    else x
  }
  // What a reading of the record brings. An error, where the runtime does not say that the agent runs, stops the act.
  pure def isUnsure(x: World, s: str): bool = x.isBlind and Set("running", "suspending").contains(x.records.get(s).st)
  pure def compareAgent(x: World, p: str): World = if (isIdle(x, p)) found(x, sessionOf(p)) else x
  pure def giveUp(x: World, p: str): World = {
    val s = sessionOf(p)
    if (not(isIdle(x, p)) or x.records.get(s).st != "suspending") x
    else setRecord(x, s, { ...leaves(x.records.get(s)), st: "running" })
  }
  // The owner decides to start an agent that sleeps. One that is not frozen yet goes on.
  pure def wake(x: World, s: str): World = {
    val r = x.records.get(s)
    setRecord(x, s, { ...leaves(r), st: if (r.st == "suspended") "starting" else if (r.st == "suspending") "running" else r.st })
  }

  // The open mark comes into force once the store has taken it, which a look or an answer to it tells. An agent that is
  // away is started then.
  pure def inForce(r: Record): Record = { ...r, id: r.open, store: r.openStore, open: 0, openStore: 0,
    st: if (r.st == "suspended") "starting" else r.st }

  // While it suspends, the owner keeps each "nothing waits" to its mark, and the second one freezes the agent. A
  // frozen agent sleeps on only while both answers are the kept ones, by content and by number. The design looks
  // twice at a missing or an older one before it starts the agent. The model starts it at once, which allows more.
  // Each answer that is found is in the record before anything else is judged by it. A look at the mark and at both answers
  // follows, which finds out whose end its service has not found.
  pure def hears(r: Record): Record = { ...r, drains: true, asks: false }
  // The owner then owes that end. The record does not name every mark that it knows: it keeps the answers on which it froze the
  // agent, and the look at the key can have shown that end. The agent can sleep under any other mark, so that one waits for a
  // report as one that a look has found does. The other mark of the suspend stays in open, without a store: nobody writes that
  // one again.
  pure def knows(r: Record, id: int): bool = names(r, id) or r.mail.id == id or r.roles.id == id
  pure def isKnown(r: Record, seen: Mark, id: int): bool = knows(r, id) or (seen.st == "ended" and seen.id == id)
  pure def owesKnown(r: Record, id: int): Record =
    if (r.id == id) { ...hears(r), st: "running", openStore: 0, isOver: false }
    else { ...bare(r), st: "running", id: id, open: if (id == r.open) r.id else ownId(r), mail: r.mail, roles: r.roles, drains: true, asks: false }
  pure def owesFor(x: World, s: str, id: int, seen: Mark): World = {
    val r = x.records.get(s)
    if (id == 0) setRecord(x, s, { ...hears(r), st: "running" })
    else if (isKnown(r, seen, id)) setRecord(x, s, owesKnown(r, id))
    else setRecord(asksAnew(x, s), s, { ...adopts(bare(r), id), st: "running" })
  }
  pure def answerStep(from: World, p: str, op: Op): World = if (isUnsure(from, op.s)) drop(from, p) else {
    val x = if (Set("running", "suspending").contains(from.records.get(op.s).st)) found(from, op.s) else from
    val was = x.records.get(op.s)
    val isOfOpen = was.st != "running" and was.open > 0 and op.answer.st != "missing" and op.answer.id == was.open
    val r = if (isOfOpen) inForce(was) else was
    val y = setRecord(x, op.s, r)
    val kept = if (op.kind == "mail") { ...r, mail: op.answer } else { ...r, roles: op.answer }
    val isFull = kept.mail.st == "none" and kept.roles.st == "none"
    if (op.answer.st != "missing" and (not(r.drains) or r.asks)) drop(setRecord(x, op.s, hears(r)), p)
    else if (r.st == "suspended") drop(if (kept == r) y else wake(y, op.s), p)
    else if (r.st != "suspending" or op.answer.st == "missing" or op.answer.id != r.id) drop(y, p)
    else if (op.answer.st == "waits") drop(wake(y, op.s), p)
    else drop(if (isFull) freeze(y, op.s, kept) else setRecord(y, op.s, kept), p)
  }
  pure def freeze(x: World, s: str, record: Record): World = {
    val mark = x.marks.get(s)
    val isLost = mark.st != "stands" or mark.id != record.id or record.mail.stores != storesOf(x)
    breaks(setRecord({ ...x, sleeping: x.sleeping.union(Set(s)), owed: if (isLost) x.owed.union(Set(s)) else x.owed }, s, { ...record, st: "suspended" }),
      "frozenMissedNothing", x.posts.exists(m => m.s == s and m.sent < x.cut.get(s)))
  }

  // Each process reads the identity of the store of marks at the start of a pass, before it reads a record.
  pure def askStore(x: World, p: str): World =
    if (isIdle(x, p)) { ...x, knows: x.knows.set(p, x.ids.get("marks")) } else x

  // An end written over an end keeps what the first one said of the role, also where only the record still has the first one.
  pure def keepsFreed(x: World, y: World, s: str): World =
    { ...y, freed: if (x.marks.get(s).st == "ended" or x.records.get(s).isEnded) x.freed else y.freed, quiet: x.quiet }

  // An agent without a mark takes the id of the operator's end for the one that its owner owes over it, since an answer to
  // that mark waits for such an end. Where that one names none, the id is new. The record has that end and the debt before
  // anything is written over it.
  pure def named(x: World, s: str, end: Mark): World = {
    val r = x.records.get(s)
    if (ownId(r) > 0) x
    else if (end.id > 0) setRecord(x, s, { ...r, id: end.id })
    else setRecord({ ...x, nextId: x.nextId + 1 }, s, { ...r, id: x.nextId + 1 })
  }

  // What the owner does with a value of its mark's key. The value comes first, then the record, then a write
  // on the value's revision. So a newer mark is either judged with its own record, or it refuses the write.
  //   - A mark that stands beside the record of a running agent and that the record does not name is noted in it, and ends
  //     once the agent has reported back after that. A look can also show one that ended long ago, so the agent is neither
  //     started nor given another mark, and what is owed for the record's own mark goes on.
  //   - The record's own mark is ended once its agent runs, and an owed end is over once the store has taken one. That
  //     holds too where the owner finds no mark that stands, or another one than its own: the end that an answer can wait
  //     for is written over what it found. The design looks twice before that where no mark stands. The model looks once,
  //     which allows more.
  //   - A mark that its owner has not written yet, that is not one of the record's, or that the record has in another
  //     store, is written. The record names it before, as its open one, and a second process writes the same one.
  //   - An agent that is suspending has one mark, which the process that has opened it writes once. Where a look does not
  //     show it, the suspend is given up, at the first look here and at the second in the design. Else an answer to that
  //     mark from before a loss of it could freeze the agent after a second write.
  //   - An end of one of the record's marks was somebody's will: the agent starts, and no mark is written again. The end
  //     of the owner itself stays owed until the agent runs, and is then written over that one. So an older act of the
  //     owner that has yet to write is refused before another suspend begins.
  // Right before it writes a mark, the process asks for the store's identity again, and finds a loss from before its look.
  // One from after the look can also come behind that question. Then the mark arrives in the next store, which takes it only
  // where the look has found nothing and the key is empty.
  pure def adopts(r: Record, id: int): Record = { ...r, found: id, mustReport: true, drains: true, asks: false }
  // The store has taken the owner's own end of the mark with id. No mark of the agent stands from then on. The record goes on
  // naming the other mark of the suspend, since an answer to that one can still wait for its end.
  pure def other(r: Record, id: int): int = if (r.id != id) r.id else r.open
  pure def over(r: Record, id: int): Record =
    { ...(if (ownId(r) == 0 or ownId(r) == id) { ...r, id: id, open: other(r, id), openStore: 0, isOver: true } else r),
      found: 0, mustReport: false, drains: true, asks: false, debts: r.debts.exclude(Set(id)) }
  // The end by somebody else, an operator apart, that its owner has not written again, and one that the record does not have yet.
  pure def isOthers(mark: Mark): bool = mark.st == "ended" and mark.stays and mark.word == 0
  pure def isNews(r: Record, mark: Mark): bool = isOthers(mark) and not(r.debts.contains(mark.id))
  pure def owesOthers(r: Record, mark: Mark): Record = { ...hears(r), debts: r.debts.union(Set(mark.id)) }
  // A write of the owner's lands over such an end, which it has read. replaced holds that mark until the owner's own end of it has
  // landed, whatever its record says.
  //
  // After a loss without a word the servers can give the number that it has read to another value. A write of the owner's, a mark or an end,
  // then lands on an end that it has not read. An operator's end that no process of the owner has saved is lost with that, and ends no
  // suspend any more. Each other end still counts: mustEnd holds the session until the suspend is over.
  pure def isOnAnotherValue(x: World, op: Op): bool = op.mark.rev > 0 and op.mark.rev == x.marks.get(op.s).rev and op.mark != x.marks.get(op.s)
  pure def isUnsaved(x: World, s: str): bool = x.marks.get(s).st == "ended" and x.marks.get(s).word > 0 and x.marks.get(s).word != x.records.get(s).word
  pure def coversEnd(x: World, op: Op): World =
    if (not(isOnAnotherValue(x, op))) x
    else { ...x, closed: x.closed.exclude(Set(op.s)), mustEnd: if (x.closed.contains(op.s) and not(isUnsaved(x, op.s))) x.mustEnd.union(Set(op.s)) else x.mustEnd }
  pure def replaces(x: World, op: Op): World =
    if (isOnAnotherValue(x, op)) { ...coversEnd(x, op), ended: x.ended.exclude(Set((x.ids.get("marks"), op.s, op.id))),
      lostEnds: if (x.marks.get(op.s).st == "ended") x.lostEnds.union(Set(op.s)) else x.lostEnds }
    else if (isOthers(op.mark) and isOthers(x.marks.get(op.s)) and op.mark.id == x.marks.get(op.s).id and op.id != op.mark.id)
      { ...x, replaced: x.replaced.setBy(op.s, old => old.union(Set(op.mark.id))) } else x
  pure def isAwaited(x: World, s: str, id: int): bool = id > 0 and
    ((x.mail.get(s).st != "missing" and x.mail.get(s).id == id) or (x.roles.get(s).st != "missing" and x.roles.get(s).id == id))
  // A value that nobody can decode has no name. The record tells it from any other one by its number.
  pure def shownId(mark: Mark): int = if (mark.st == "damaged") DAMAGED + mark.rev else mark.id
  // An agent can sleep under a mark that its record did not name. So whatever a look finds, no end of its owner goes out
  // before the agent has reported. stranger is the mark that a look has shown so, by what it has found alone: the mark itself, or
  // where none stands the one that an answer names. Beside an end by somebody else, which the owner answers first, nobody has
  // looked at the answers yet.
  pure def stranger(x: World, op: Op): int = {
    val r = x.records.get(op.s)
    val left = leftOf(x, op.s)
    val shown = shownId(op.mark)
    val isAnsweredFirst = isOthers(op.mark) or (op.mark.stays and isUnanswered(r, op.mark))
    if (r.st == "running" and isOn(op.mark)) (if (names(r, shown) or shown == r.found) 0 else shown)
    else if (left > 0 and not(isAnsweredFirst) and not(isKnown(r, op.mark, left)) and left != r.found and
      ((r.st == "running" and not(isOwed(r)) and not(r.mustReport) and r.drains) or (r.st == "suspending" and endId(r) == 0 and op.mark.word == 0))) left
    else 0
  }
  pure def leftOf(x: World, s: str): int = if (x.mail.get(s).st != "missing") x.mail.get(s).id else x.roles.get(s).id
  pure def markStep(from: World, p: str, op: Op): World = {
    val x = if (op.at == 1 and Set("running", "suspending").contains(from.records.get(op.s).st)) found(from, op.s) else from
    val shown = if (op.at == 1 and not(isUnsure(x, op.s))) stranger(x, op) else 0
    val y = judgeMark(if (shown > 0) { ...x, strange: x.strange.set(op.s, shown) } else x, p, op)
    breaks(y, "foundEndsAfterAReport", op.at == 1 and y.strange.get(op.s) > 0 and Set("end", "over", "again").contains(y.ops.get(p).verdict))
  }
  pure def judgeMark(x: World, p: str, op: Op): World = {
    val r = x.records.get(op.s)
    val store = x.knows.get(p)
    val stands = op.mark.st == "stands"
    val isIts = stands and names(r, op.mark.id)
    val itsStore = if (op.mark.id == r.open) r.openStore else r.store
    val left = leftOf(x, op.s)
    val shown = shownId(op.mark)
    // The owner's own end over a mark that has no name takes a new one.
    val isNameless = nextEnd(r) >= DAMAGED
    val own = if (isNameless) x.nextId + 1 else nextEnd(r)
    val y = if (isNameless) { ...x, nextId: x.nextId + 1 } else x
    if (op.at == 1) {
      if (isUnsure(x, op.s)) drop(x, p)
      else if (r.st == "running" and isOn(op.mark) and not(isIts) and shown != r.found)
        drop(setRecord(asksAnew(x, op.s), op.s, adopts(r, shown)), p)
      else if (r.st == "running" and isNews(r, op.mark) and names(r, op.mark.id))
        drop(setRecord(x, op.s, { ...owesOthers(r, op.mark), id: op.mark.id, open: other(r, op.mark.id), openStore: 0, isEnded: true, isOver: false }), p)
      else if (r.st == "running" and isNews(r, op.mark)) drop(setRecord(x, op.s, owesOthers(r, op.mark)), p)
      else if (r.st == "running" and r.mustReport and not(isUnanswered(r, op.mark))) drop(x, p)
      // An end by somebody else of a mark that the record does not name is written again in its place, before any other end.
      else if (r.st == "running" and isOthers(op.mark)) go(x, p, { ...op, was: nextEnd(r), id: op.mark.id, verdict: "again" })
      else if (r.st == "running" and isOn(op.mark))
        go(y, p, { ...op, was: nextEnd(r), id: own, verdict: if (own == op.mark.id) "end" else "over" })
      else if (r.st == "running" and isUnanswered(r, op.mark)) {
        val z = named(x, op.s, op.mark)
        val answers = { ...z.records.get(op.s), word: op.mark.word, isEnded: true, isOver: false, drains: true, asks: false }
        if (r.mustReport or (op.mark.id != endId(answers) and isAwaited(x, op.s, op.mark.id))) drop(setRecord(z, op.s, answers), p)
        else go(setRecord(z, op.s, answers), p, { ...op, was: endId(answers), id: endId(answers), verdict: "over" })
      }
      // The last end that the store has taken stays there while an answer waits for it.
      else if (isOwed(r) and op.mark.st == "ended" and op.mark.id != nextEnd(r) and isAwaited(x, op.s, op.mark.id))
        drop(if (r.isOver and op.mark.id == r.id) x else setRecord(x, op.s, owesKnown(r, op.mark.id)), p)
      else if (isOwed(r)) go(y, p, { ...op, was: nextEnd(r), id: own, verdict: "over" })
      else if (r.st == "running" and not(r.drains)) drop(x, p)
      else if (r.st == "running" and left == 0) (if (r.asks) go(x, p, { ...op, verdict: "rest" }) else drop(setRecord(x, op.s, { ...r, asks: true }), p))
      else if (r.st == "running" and op.mark.st == "ended" and (op.mark.id == left or op.mark.id == x.roles.get(op.s).id)) drop(setRecord(x, op.s, hears(r)), p)
      else if (r.st == "running") drop(owesFor(x, op.s, left, op.mark), p)
      else if (r.isEnded) drop(x, p)
      else if (isEndedBy(r, op.mark)) {
        val z = named(wake(x, op.s), op.s, op.mark)
        val told = z.records.get(op.s)
        drop(setRecord({ ...z, told: x.told.union(Set(op.s)) }, op.s,
          { ...(if (isOthers(op.mark)) owesOthers(told, op.mark) else hears(told)), isEnded: true, isOver: false, id: if (r.open > 0 and op.mark.id == r.open) r.open else ownId(told), open: 0, openStore: 0,
            word: if (op.mark.word > 0) op.mark.word else r.word }), p)
      }
      else if (isIts and (store == 0 or itsStore == store))
        drop(if (op.mark.id == r.open and store > 0) setRecord(x, op.s, inForce(r)) else x, p)
      else if (r.st == "suspending" and endId(r) > 0) drop(wake(x, op.s), p)
      // The end of a mark that the record does not name says nothing of this suspend. A mark goes over it only once it is noted, and a
      // suspend that has no mark yet is given up, since that end comes first.
      else if (isNews(r, op.mark)) drop(setRecord(x, op.s, { ...owesOthers(r, op.mark), st: if (r.st == "suspending") "running" else r.st }), p)
      else if (store == 0 or store != x.ids.get("marks")) drop(x, p)
      else if (r.st == "suspending" and endId(r) == 0 and left != 0) drop(owesFor(x, op.s, left, op.mark), p)
      else if (r.st == "suspending" and endId(r) == 0 and r.drains and not(r.asks)) drop(setRecord(x, op.s, { ...r, asks: true }), p)
      else if (r.open > 0 and r.openStore == store)
        go(x, p, { ...op, was: r.id, id: r.open, gen: r.gen, verdict: "mark", isTold: x.told.contains(op.s) })
      else go(setRecord({ ...x, nextId: x.nextId + 1 }, op.s, { ...r, open: x.nextId + 1, openStore: store, drains: true, asks: false }), p,
        { ...op, was: r.id, id: x.nextId + 1, gen: r.gen, verdict: "mark", isTold: x.told.contains(op.s) })
    } else if (op.verdict == "rest") drop(if (op.isStale) x else restsFor(x, op.s), p)
    else if (op.at == 2) {
      val isLate = op.n != x.ids.get("marks")
      if (op.n == CLOSED or (op.verdict == "mark" and not(isLate) and store != op.n)) drop(x, p)
      else if (op.mark.rev != x.marks.get(op.s).rev)
        drop(if (op.verdict == "mark" and op.mark.st == "missing") withoutMark(x, op, store) else x, p)
      else if (op.verdict == "end") go(putEnded(coversEnd(x, op), op.s, op.mark, "resumed"), p, op)
      else if (op.verdict == "again") go(keepsFreed(x, putEnded(coversEnd(x, op), op.s, op.mark, "resumed"), op.s), p, op)
      else if (op.verdict == "over") go(keepsFreed(x, putEnded(breaks(coversEnd(x, op), "othersEndStays", isOthers(op.mark) and op.mark.id != op.id), op.s, { ...op.mark, id: op.id }, "resumed"), op.s), p, op)
      else go(breaks(putStands(replaces(x, op), op.s, op.id, op.gen, op.isTold, isLate), "startsForCause",
        r.st == "suspended" and op.mark.id == r.id and r.store == op.n and op.mark.st == "stands" and op.mark == x.marks.get(op.s)), p, op)
    } else if (op.verdict == "mark")
      drop(if (r.st != "running" and r.open == op.id) setRecord(x, op.s, inForce(r)) else x, p)
    else
      drop(if (op.isStale) x else leavesNoStray(setRecord(x, op.s, over(r, op.id)), op.s), p)
  }
  // The record of an agent that is away, once the store has refused its mark although its key looks empty.
  pure def withoutMark(x: World, op: Op, store: int): World = {
    val r = x.records.get(op.s)
    if (r.id != op.was or r.isEnded or not(Set("suspended", "starting", "started").contains(r.st))) x
    else setRecord(x, op.s, { ...wake(x, op.s).records.get(op.s), unmarked: store })
  }

  // `complete` is written after a loss, and the record decides: its agent works, somebody has ended its mark, it was found
  // standing in the store that the process knows, or that store refuses it. The only mark of an agent that is suspending
  // counts from when the record names it. That store and the old value of `complete` are read first.
  pure def allowsComplete(r: Record, store: int): bool =
    r.st == "running" or r.isEnded or r.store == store or r.unmarked == store or (r.st == "suspending" and (endId(r) == 0 or r.openStore == store))
  pure def completes(x: World, p: str): World = {
    val s = sessionOf(p)
    if (x.knows.get(p) == 0 or (x.complete.get(s).store == x.knows.get(p) and not(x.complete.get(s).gone))) x
    else begin(x, p, { ...IDLE, kind: "complete", s: s, n: x.ids.get("marks"), complete: x.complete.get(s) })
  }
  // An operator's word that the owner is gone. While it stands for this store, no service says that nothing waits, so no
  // agent freezes: the word takes the answers away once the servers lose the mark. An owner that is back takes it away
  // whatever its records say, since the store stays the one that the operator has named.
  pure def saysGone(op: Op, store: int): bool = op.complete.gone and op.complete.store == store
  pure def completeStep(x: World, p: str, op: Op): World = {
    val store = x.knows.get(p)
    val y = found(x, op.s)
    if (op.at == 1) (if (saysGone(op, store) or (not(x.isBlind) and allowsComplete(y.records.get(op.s), store))) go(y, p, op) else drop(y, p))
    else drop(if (op.n == store) writeComplete(x, op, false) else x, p)
  }
  pure def writeComplete(x: World, op: Op, isGone: bool): World = {
    val rev = x.seqs.get("marks") + 1
    if (op.complete.rev != x.complete.get(op.s).rev) x
    else since(x, { ...x, seqs: x.seqs.set("marks", rev), complete: x.complete.set(op.s, { store: op.n, rev: rev, gone: isGone }) })
  }

  // A start does nothing to an agent that runs, but it too has to report back.
  pure def startAgent(x: World, p: str): World = {
    val s = sessionOf(p)
    val y = setRecord({ ...asksAnew(x, s), owed: x.owed.exclude(Set(s)) }, s, { ...x.records.get(s), st: "started" })
    if (not(isIdle(x, p)) or not(x.room) or x.records.get(s).st != "starting") x
    else if (not(frozen(x, s))) y
    else { ...y, signed: x.signed.set(s, 0), sleeping: x.sleeping.exclude(Set(s)) }
  }
  // An agent that runs sends a call after the record has asked for its report. A sign-in is one too.
  pure def awaits(r: Record): bool = r.st == "started" or r.mustReport
  pure def report(x: World, s: str): World =
    if (frozen(x, s) or x.signed.get(s) == 0 or not(awaits(x.records.get(s)))) x
    else { ...x, reported: x.reported.union(Set(s)), strange: x.strange.set(s, 0) }
  // The owner hears of that report, and finds the agent running. Answers to a mark that its record had forgotten can be left.
  pure def seeAgent(x: World, p: str): World = {
    val s = sessionOf(p)
    val r = x.records.get(s)
    if (not(isIdle(x, p)) or not(awaits(r)) or not(x.reported.contains(s)) or x.isBlind or frozen(x, s)) x
    else setRecord(asksAnew(x, s), s, { ...r, st: "running", unmarked: 0, mustReport: false, drains: true, asks: false })
  }
  // The owner ends the old agent's mark before it starts a new agent for the session. A look can miss that
  // mark, so here the new agent may start under it.
  pure def newAgent(x: World, p: str): World = {
    val s = sessionOf(p)
    val r = x.records.get(s)
    if (not(isIdle(x, p)) or r.st != "running" or x.left.get(s) == 0 or r.gen > 1) x
    else setRecord({ ...x, signed: x.signed.set(s, 0) }, s, { ...r, gen: 2 })
  }

  // ---- The operator ends the suspend of a session, whose mark the servers can have lost, or writes `complete` for an owner that
  // is gone.
  pure def operatorEnds(x: World, s: str): World = begin(x, "O", { ...IDLE, kind: "end", s: s })
  pure def endStep(x: World, op: Op): World = {
    val mark = x.marks.get(op.s)
    if (op.at == 1) go(x, "O", { ...op, mark: if (mark.st == "missing") { ...mark, id: NO_NAME } else mark })
    else if (op.mark.rev != x.marks.get(op.s).rev) drop(x, "O")
    else drop(putEnded(x, op.s, op.mark, "operator"), "O")
  }
  pure def operatorCloses(x: World): World =
    if (isUp(x, "P") or isUp(x, "Q")) x
    else begin(x, "O", { ...IDLE, kind: "close", s: "a", n: x.ids.get("marks"), complete: x.complete.get("a") })
  pure def closeStep(x: World, op: Op): World = {
    val y = writeComplete(x, op, true)
    drop(if (y == x or not(isAway(x, op.s))) y else { ...y, givenAway: y.givenAway.union(Set(op.s)) }, "O")
  }

  // ---- Fan-out. A slice has one owner at a time, by the term on its key.
  pure def leads(x: World, f: str): bool = isUp(x, f) and x.terms.get(f) == x.slice
  // Each process of fan-out asks for the marks after the number that it has seen, and for all of them at
  // the start of a slice, in a new store, and where the store's last number is below its own. News is a
  // mark that is not the one it knows, or that is gone.
  pure def ask(x: World, f: str): World = {
    val last = x.asked.get(f)
    val isAll = last.store != x.ids.get("marks") or last.n > x.seqs.get("marks")
    val heard = SESSIONS.filter(s => if (isAll) x.marks.get(s) != x.follows.get(f).get(s) else x.marks.get(s).rev > last.n)
    val y = { ...x, asked: x.asked.set(f, { store: x.ids.get("marks"), n: x.seqs.get("marks") }),
      follows: x.follows.setBy(f, old => SESSIONS.mapBy(s => if (heard.contains(s)) x.marks.get(s) else old.get(s))) }
    if (not(isUp(x, f)) or x.isMute) x else if (leads(x, f)) lookAt(y, f, heard) else y
  }
  // The slice lists its own answers too. Each one counts as a standing mark until the end of that mark is found.
  pure def known(x: World, f: str): Set[str] = SESSIONS.filter(s =>
    x.follows.get(f).get(s).st != "missing" or x.mail.get(s).st != "missing")
  // At the start of a slice, after a loss, and once a minute.
  pure def compare(x: World, f: str): World = if (leads(x, f)) lookAt(x, f, known(x, f)) else x
  pure def takeOver(x: World, f: str): World =
    if (not(isUp(x, f)) or leads(x, f)) x
    else {
      val y = { ...x, slice: x.slice + 1, terms: x.terms.set(f, x.slice + 1), ops: x.ops.set(f, IDLE),
        asked: x.asked.set(f, { store: 0, n: 0 }) }
      sees(compare(y, f), "takeoverBesidePausedOwner",
        SLICES.exists(g => g != f and x.terms.get(g) == x.slice and x.ops.get(g).at > 1))
    }
  // The session has stated its topics in the present log. A list can come back with an older log.
  pure def isListed(x: World, s: str): bool = x.lists.get(s).st == "list" and x.lists.get(s).log == x.ids.get("log")
  // The session's last agent ended it, and no other has signed in.
  pure def hasEnded(x: World, s: str): bool = x.left.get(s) > 0 and x.records.get(s).gen == 1 and
    (x.signed.get(s) == 0 or x.signed.get(s) == x.left.get(s))
  // One step copies a message and raises the session's newest number.
  pure def copy(x: World, f: str): World = {
    val waiting = x.posts.filter(m => m.n > x.passed and m.c == 0)
    if (not(leads(x, f))) x
    else if (waiting == Set()) { ...x, passed: x.seqs.get("log") }
    else {
      val n = waiting.fold(x.seqs.get("log"), (low, m) => if (m.n < low) m.n else low)
      val now = waiting.filter(m => m.n == n)
      val isCopied = now.forall(m => x.lists.get(m.s).st == "list")
      val c = x.seqs.get("mailbox") + 1
      if (isCopied) now.fold({ ...x, passed: n, seqs: x.seqs.set("mailbox", c) }, (y, m) =>
        tellSlice({ ...y, posts: y.posts.exclude(now).union(Set({ ...m, c: c })), newest: y.newest.set(m.s, c) }, m.s))
      else now.fold({ ...x, passed: n, posts: x.posts.exclude(now) }, (y, m) =>
        { ...y, gap: y.gap.set(m.s, y.gap.get(m.s) or (y.lists.get(m.s).st == "missing" and not(hasEnded(y, m.s)))) })
    }
  }
  // After a start without a session's newest number the slice reads it from the mailbox.
  pure def readTail(x: World, f: str, s: str): World =
    if (not(leads(x, f)) or x.newest.get(s) >= 0) x
    else { ...x, newest: x.newest.set(s,
      x.posts.filter(m => m.s == s and not(m.role)).fold(0, (top, m) => if (m.c > top) m.c else top)) }
  pure def putMail(x: World, op: Op, st: str): World = {
    val rev = x.seqs.get("fanout") + 1
    tell({ ...keepsNote(x, op, st), seqs: x.seqs.set("fanout", rev), oldMail: x.oldMail.setBy(op.s, old => old.union(Set(x.mail.get(op.s)))), mail: x.mail.set(op.s,
      { st: st, id: if (st == "missing") 0 else about(op), upTo: op.newest, stores: op.id, rev: rev }) }, op.s, "mail")
  }
  // The mark that an answer is about: that of the stored answer for as long as there is one, whatever mark stands.
  pure def about(op: Op): int = if (op.answer.st != "missing") op.answer.id else if (op.mark.st == "stands") op.mark.id else 0
  // What a service has read ends the mark that its answer is about: an end that names it, or an owner that is gone and no
  // mark that stands.
  pure def isProvenEnd(op: Op, store: int): bool = (op.mark.st == "ended" and op.mark.id == op.answer.id) or
    (not(isOn(op.mark)) and saysGone(op, store))
  // The answer is the last note of a suspend whose mark the servers have lost. It goes only with that suspend. isTold says
  // that somebody had let it go when the service read the mark: an owner that was gone can set a mark again before the removal,
  // and that mark gets an answer of its own.
  pure def keepsNote(x: World, op: Op, st: str): World =
    breaks(x, "answerStays", st == "missing" and frozen(x, op.s) and not(isLetGo(x, op.s)) and not(op.isTold) and not(hasEnded(x, op.s)) and
      not(op.mark.st == "ended" and op.mark.id == op.answer.id))
  // An answer is removed by a marker, which itself goes after an hour. Then the key is as empty as at first, and takes a
  // write that expects no value.
  pure def expireMarker(x: World, s: str): World =
    if (x.mail.get(s).st != "missing" or x.mail.get(s).rev == 0) x else { ...x, mail: x.mail.set(s, NO_ANSWER) }
  // The mailbox, the log and the store of places under which an answer holds, as one number.
  pure def storesOf(x: World): int = 100 * x.ids.get("mailbox") + 10 * x.ids.get("log") + x.ids.get("places")
  // The key that a look will write is read first, and the mark after it.
  pure def look(x: World, f: str, s: str): World =
    if (not(isIdle(x, f)) or not(leads(x, f)) or not(x.todo.get(f).contains(s))) x
    else begin({ ...x, todo: x.todo.setBy(f, old => old.exclude(Set(s))) }, f,
      { ...IDLE, kind: "look", s: s, id: storesOf(x), answer: x.mail.get(s) })
  // What the slice's owner answers to the mark that op is about. "Nothing waits" names the newest
  // copy that it was judged by, not the newest at the time of the write, and the stores that it holds
  // under. After a loss of one of them it becomes "waits since". A place of a lost mailbox
  // always means that mail waits, and a missing place counts as 0. An end counts only in its own log, and where the store
  // of marks answers.
  pure def judgeMail(x: World, op: Op): str = {
    val entry = x.lists.get(op.s)
    val place = x.places.get(op.s)
    val newest = x.newest.get(op.s)
    val isNone = op.answer.st == "none"
    if (about(op) == 0 or (op.serial >= 0 and op.answer.st != "missing" and isProvenEnd(op, x.ids.get("marks")))) "missing"
    else if (op.serial >= 0 and op.mark.st == "damaged") (if (isNone) "waits" else op.answer.st)
    else if (op.serial >= 0 and entry.st == "end" and entry.log == x.ids.get("log")) "ended"
    else if (not(isNone) and op.answer.st != "missing") op.answer.st
    else if (not(isListed(x, op.s))) "waits"
    else if (isNone and op.answer.stores != op.id) "waits"
    else if (isNone and op.answer.upTo == newest) "none"
    else if (place.box != 0 and not(isOfTheMailbox(x, place))) "waits"
    else if (newest > place.n and x.posts.exists(m => m.s == op.s and m.c == newest)) "waits"
    else "none"
  }
  // serial is the end of the log that the slice has to reach before its first answer to a mark, and -1 where the store of
  // marks gives no answer.
  pure def lookStep(x: World, f: str, op: Op): World = {
    if (op.at == 1 and x.isMute) (if (op.answer.st != "none") drop(x, f) else go(x, f, { ...op, at: 2, serial: -1 }))
    else if (op.at == 1) go(x, f, { ...op, mark: x.marks.get(op.s), complete: x.complete.get(op.s), isTold: isLetGo(x, op.s) })
    else if (op.at == 2) go(x, f, { ...op, serial: if (op.mark.st == "stands" and op.answer.st == "missing") x.seqs.get("log") else 0 })
    else if (op.at == 3) {
      val verdict = judgeMail(x, op)
      if (verdict != "ended" and (x.passed < op.serial or x.newest.get(op.s) < 0)) x
      else sees(go(x, f, { ...op, verdict: verdict, newest: x.newest.get(op.s), gen: x.lists.get(op.s).gen }),
        "markEndsBeforeTheLogIsRead", verdict == "ended" and x.passed < op.serial)
    } else if (op.verdict == "ended" and op.mark.st == "stands") {
      if (op.mark.rev == x.marks.get(op.s).rev)
        drop(lookAt(breaks(putEnded(x, op.s, op.mark, "session"), "lateEndHarmless", op.gen != x.marks.get(op.s).gen), f, Set(op.s)), f)
      else drop(lookAt(x, f, Set(op.s)), f)
    } else {
      val st = if (op.verdict == "ended") "missing" else op.verdict
      if (st == op.answer.st or (st == "none" and saysGone(op, x.ids.get("marks")))) drop(x, f)
      else if (op.answer.rev != x.mail.get(op.s).rev) drop(lookAt(x, f, Set(op.s)), f)
      else drop(putMail(x, op, st), f)
    }
  }
  // ---- The role service.
  pure def putRoles(x: World, op: Op, st: str): World = {
    val rev = x.seqs.get("roles") + 1
    tell({ ...keepsNote(x, op, st), seqs: x.seqs.set("roles", rev), oldRoles: x.oldRoles.setBy(op.s, old => old.union(Set(x.roles.get(op.s)))), roles: x.roles.set(op.s,
      { st: st, id: if (st == "missing") 0 else about(op), upTo: 0, stores: 0, rev: rev }) }, op.s, "roles")
  }
  pure def compareRoles(x: World): World = lookAt(x, "R", x.scope)
  pure def judge(x: World, s: str): World =
    if (not(isIdle(x, "judge")) or not(x.todo.get("R").contains(s))) x
    else begin({ ...x, todo: x.todo.setBy("R", old => old.exclude(Set(s))) }, "judge",
      { ...IDLE, kind: "judge", s: s, answer: x.roles.get(s) })
  pure def judgeStep(x: World, op: Op): World = {
    val waits = x.posts.exists(m => m.s == op.s and m.role)
    if (op.at == 1) go(x, "judge", { ...op, mark: x.marks.get(op.s), complete: x.complete.get(op.s), isTold: isLetGo(x, op.s) })
    else if (op.at == 2) go(x, "judge", { ...op, verdict:
      if (about(op) == 0 or (op.answer.st != "missing" and isProvenEnd(op, x.ids.get("marks")))) "missing"
      else if (op.answer.st == "waits" or waits or (op.answer.st == "none" and op.mark.st == "damaged")) "waits" else "none" })
    else if (op.verdict == op.answer.st or (op.verdict == "none" and saysGone(op, x.ids.get("marks")))) drop(x, "judge")
    else if (op.answer.rev != x.roles.get(op.s).rev) drop(lookAt(x, "R", Set(op.s)), "judge")
    else drop(putRoles(x, op, op.verdict), "judge")
  }
  // A send writes the message, and only then reads the mark. A claim that gives the session
  // a role whose mailbox holds a message is the same act.
  pure def send(x: World, s: str): World =
    if (x.sends >= SENDS) x else begin(x, "send", { ...IDLE, kind: "send", s: s })
  pure def addRolePost(x: World, s: str): World = { ...x, serial: x.serial + 1, sends: x.sends + 1,
    seqs: x.seqs.setBy("mailbox", n => n + 1),
    posts: x.posts.union(Set({ s: s, sent: x.serial + 1, n: 0, c: x.seqs.get("mailbox") + 1, role: true })) }
  pure def sendStep(x: World, op: Op): World = {
    if (op.at == 1) go(addRolePost(x, op.s), "send", op)
    else if (op.at == 2) go(x, "send", { ...op, answer: x.roles.get(op.s) })
    else if (op.at == 3) go(x, "send", { ...op, mark: x.marks.get(op.s), complete: x.complete.get(op.s) })
    else if (about(op) == 0 or op.answer.st == "waits" or (op.answer.st != "missing" and isProvenEnd(op, x.ids.get("marks")))) drop(x, "send")
    else if (op.answer.rev != x.roles.get(op.s).rev) { ...x, ops: x.ops.set("send", { ...op, at: 2 }) }
    else drop(putRoles(x, op, "waits"), "send")
  }
  // A soft claim of another session on a role of session s reads `complete`, the mark, and last the
  // silence of the holder. It ends within 30 seconds, and a holder is silent after 300. So a holder that
  // it finds silent was silent when it read the mark.
  pure def claim(x: World, s: str): World =
    if (not(x.lease.get(s).held)) x
    else begin(x, "claim", { ...IDLE, kind: "claim", s: s, n: x.lease.get(s).rev })
  pure def claimStep(x: World, op: Op): World = {
    if (op.at == 1) go(x, "claim", { ...op, complete: x.complete.get(op.s) })
    else if (op.at == 2) go(x, "claim", { ...op, mark: x.marks.get(op.s), serial: x.serial })
    else if (op.at == 3) (if (x.silent.get(op.s) and x.beat.get(op.s) <= op.serial) go(x, "claim", op) else drop(x, "claim"))
    else if (keeps(op.mark, op.complete, x.ids.get("marks")) or op.n != x.lease.get(op.s).rev) drop(x, "claim")
    else {
      val y = { ...x, lease: x.lease.set(op.s, { held: false, rev: op.n + 1 }) }
      val isHeldBack = (kept(x, op.s) or isAway(x, op.s)) and not(isLetGo(x, op.s)) and
        not(x.quiet.contains(op.s)) and op.serial >= x.since.get(op.s)
      val isAtWork = not(x.silent.get(op.s)) and x.awake.get(op.s) <= op.serial
      drop(sees(breaks(breaks(y, "markedKeepsRole", isHeldBack), "workingKeepsRole", isAtWork), "roleTakenAfterOwnerGone",
        not(isUp(x, "P")) and not(isUp(x, "Q")) and frozen(x, "a") and op.s == "a"), "claim")
    }
  }
  // ---- The read service, and the agent that signs in, handles its mail and leaves.
  pure def writeEntry(x: World, s: str, entry: Entry): World = {
    val n = x.seqs.get("log") + 1
    tellSlice({ ...x, seqs: x.seqs.set("log", n), lists: x.lists.set(s, { ...entry, n: n }) }, s)
  }
  pure def renew(x: World, s: str): World =
    if (x.lists.get(s).st != "list" or x.lists.get(s).age != 1) x
    else begin(x, "renew", { ...IDLE, kind: "renew", s: s, n: x.lists.get(s).n })
  pure def renewStep(x: World, op: Op): World = {
    val entry = x.lists.get(op.s)
    if (op.at == 1) go(x, "renew", { ...op, complete: x.complete.get(op.s) })
    else if (op.at == 2) go(x, "renew", { ...op, mark: x.marks.get(op.s), serial: x.serial })
    else if (op.n != entry.n) drop(x, "renew")
    else if (keeps(op.mark, op.complete, x.ids.get("marks")) or not(x.silent.get(op.s)))
      drop(writeEntry(x, op.s, { ...entry, age: 0 }), "renew")
    else drop({ ...x, lists: x.lists.set(op.s, { ...entry, age: 2, judged: op.serial }) }, "renew")
  }
  // An agent states its topics when it starts, and at its next heartbeat after a loss of the log, unless
  // it has ended its session. It can be marked before that heartbeat.
  pure def signIn(x: World, s: str): World =
    if (frozen(x, s) or (x.signed.get(s) != 0 and (isListed(x, s) or x.signed.get(s) == x.left.get(s)))) x
    else begin(x, "sign", { ...IDLE, kind: "sign", s: s, n: x.lists.get(s).n })
  // An agent hears that mail may be missing where its list is missing or of a lost log, where its place
  // is missing or names a lost mailbox, or where copies above its place are gone.
  pure def isTold(x: World, s: str): bool = {
    val place = x.places.get(s)
    not(isListed(x, s)) or not(isOfTheMailbox(x, place)) or x.newest.get(s) > place.n
  }
  pure def signStep(x: World, op: Op): World = {
    val place = x.places.get(op.s)
    if (op.n != x.lists.get(op.s).n or frozen(x, op.s) or (x.signed.get(op.s) != 0 and isListed(x, op.s))) drop(x, "sign")
    else {
      val y = breaks(x, "wakesTold", x.gap.get(op.s) and not(isTold(x, op.s)))
      val entry = { st: "list", sig: x.nextSig + 1, gen: x.records.get(op.s).gen, n: 0, log: x.ids.get("log"), age: 0, judged: 0 }
      drop(report(writeEntry({ ...y, nextSig: x.nextSig + 1, signed: x.signed.set(op.s, x.nextSig + 1), gap: x.gap.set(op.s, false),
        serial: x.serial + 1, silent: x.silent.set(op.s, false), awake: x.awake.set(op.s, x.serial + 1),
        places: if (isOfTheMailbox(x, place)) x.places
          else x.places.set(op.s, { box: x.ids.get("mailbox"), n: 0 }) }, op.s, entry), op.s), "sign")
    }
  }
  pure def handle(x: World, s: str): World = {
    val mine = x.posts.filter(m => m.s == s and m.c > 0)
    val place = x.places.get(s)
    if (frozen(x, s) or x.signed.get(s) == 0 or x.silent.get(s) or x.newest.get(s) < 0) x
    else { ...x, posts: x.posts.exclude(mine), gap: x.gap.set(s, x.gap.get(s) and not(isTold(x, s))),
      places: if (isOfTheMailbox(x, place) and x.newest.get(s) <= place.n) x.places
        else x.places.set(s, { box: x.ids.get("mailbox"), n: x.newest.get(s) }) }
  }
  // The agent's own end names its sign-in. The same end can be sent again later. Only the
  // first agent leaves.
  pure def leave(x: World, s: str): World = {
    val sig = if (x.left.get(s) > 0) x.left.get(s) else x.signed.get(s)
    if (sig == 0 or (frozen(x, s) and x.left.get(s) == 0)) x
    else begin({ ...x, left: x.left.set(s, sig) }, "leave", { ...IDLE, kind: "leave", s: s, id: sig })
  }
  pure def leaveStep(x: World, op: Op): World = {
    val entry = x.lists.get(op.s)
    if (op.at == 1) (if (entry.st == "list" and entry.sig == op.id) go(x, "leave", { ...op, n: entry.n }) else drop(x, "leave"))
    else if (op.n != entry.n) drop(x, "leave")
    else drop(writeEntry(x, op.s, { ...entry, st: "end", sig: op.id, gen: 1, log: x.ids.get("log") }), "leave")
  }

  // ---- What the world does: mail, silence, age, stops and losses.
  pure def publish(x: World, s: str): World = {
    val n = x.seqs.get("log") + 1
    val r = x.records.get(s)
    val isMarked = s == "a" and r.st == "suspending" and x.marks.get(s).id == r.id and x.marks.get(s).st == "stands"
    val step = if (x.mail.get(s).id != r.id and x.roles.get(s).id != r.id) "mailBeforeAnswers"
      else if (x.mail.get(s).id != r.id or x.roles.get(s).id != r.id) "mailBetweenAnswers"
      else if (r.mail.st == "missing" and r.roles.st == "missing") "mailAfterAnswers" else "mailBeforeFreeze"
    if (x.sends >= SENDS) x
    else sees({ ...x, serial: x.serial + 1, sends: x.sends + 1, seqs: x.seqs.set("log", n),
      posts: x.posts.union(Set({ s: s, sent: x.serial + 1, n: n, c: 0, role: false })) }, step, isMarked)
  }
  pure def goSilent(x: World, s: str): World =
    if (x.silent.get(s)) x else { ...x, serial: x.serial + 1, silent: x.silent.set(s, true), beat: x.beat.set(s, x.serial + 1) }
  pure def outlived(x: World, op: Op, s: str): Op =
    if (op.kind == "mark" and op.s == s and op.mark.rev != x.marks.get(s).rev) { ...op, n: CLOSED } else op
  // The key of a mark comes to hold a value that nobody can decode, in place of any other.
  pure def damage(x: World, s: str): World =
    putMark({ ...x, losses: x.losses + 1, strays: x.strays.union(Set(s)), closed: x.closed.exclude(Set(s)),
      lostEnds: if (x.marks.get(s).st == "ended") x.lostEnds.union(Set(s)) else x.lostEnds }, s, { ...NO_MARK, st: "damaged" })
  // Only the owner's own end goes by its age. It lasts far longer than a connection. So once it goes by its age, no write goes out any more that rests on a
  // value from before it.
  pure def expireEnd(x: World, s: str): World =
    if (x.marks.get(s).st != "ended" or x.marks.get(s).stays) x
    else since(x, { ...x, ops: x.ops.keys().mapBy(p => outlived(x, x.ops.get(p), s)), marks: x.marks.set(s, NO_MARK), oldMarks: x.oldMarks.setBy(s, old => old.union(Set(x.marks.get(s)))) })
  pure def ageList(x: World, s: str): World =
    if (x.lists.get(s).st != "list" or x.lists.get(s).age != 0) x
    else { ...x, lists: x.lists.setBy(s, entry => { ...entry, age: 1 }) }
  // A list ends by the log's age where the read service judged that nothing keeps it, or stood still
  // until then. A session's own end leaves the log by age too.
  pure def expireEntry(x: World, s: str): World = {
    val entry = x.lists.get(s)
    val isLate = entry.age == 2 or (entry.age == 1 and not(isUp(x, "D")))
    if (entry.st == "missing" or (entry.st == "list" and not(isLate))) x
    else tellSlice(sees(breaks({ ...x, lists: x.lists.set(s, NO_ENTRY) }, "listStays",
      entry.age == 2 and kept(x, s) and entry.judged >= x.since.get(s)),
      "listEndsInOutage", entry.st == "list" and entry.age == 1 and frozen(x, s)), s)
  }
  // A place ends 72 hours after it was last written, and each copy that it stood for has ended before.
  pure def expirePlace(x: World, s: str): World = if (not(frozen(x, s))) x else { ...x, places: x.places.set(s, { box: 0, n: 0 }) }
  pure def expireCopies(x: World, s: str): World = {
    val old = x.posts.filter(m => m.s == s and m.c > 0)
    if (old == Set()) x else { ...x, posts: x.posts.exclude(old), gap: x.gap.set(s, old.exists(m => not(m.role)) or x.gap.get(s)) }
  }
  pure def changeRoom(x: World): World = { ...x, room: not(x.room) }
  pure def stop(x: World, p: str): World = { ...x, down: x.down.union(Set(p)),
    ops: x.ops.keys().mapBy(t => if (PROCESS_OF.get(t) == p) IDLE else x.ops.get(t)),
    knows: OWNERS.mapBy(o => if (o == p) 0 else x.knows.get(o)),
    terms: SLICES.mapBy(f => if (f == p) -1 else x.terms.get(f)),
    asked: SLICES.mapBy(f => if (f == p) { store: 0, n: 0 } else x.asked.get(f)),
    follows: SLICES.mapBy(f => if (f == p) KNOWS_NONE else x.follows.get(f)),
    todo: x.todo.keys().mapBy(o => if (o == p) Set() else x.todo.get(o)) }
  pure def start(x: World, p: str): World = {
    val y = { ...x, down: x.down.exclude(Set(p)) }
    if (p == "R") compareRoles(y) else y
  }
  // A lost store comes back empty under a new identity, and its numbers start again. No writer
  // reaches it before each connection from before is closed, so every act of a service that was
  // under way is dropped. What a process holds in memory stays. An owner's process goes on, since its record
  // lies elsewhere.
  // Each making of the store of marks draws its first number at random, one of 2^52. A write over a value of the
  // store before it names one number there, and is compared once, so it fits a key of the next store with that chance.
  // The model takes it that none does: the numbers of the marks go on over a loss. So it also lets an end arrive late that
  // fan-out or an operator has decided. A write that found nothing under its key names no number, and lands late in an
  // empty one.
  pure def isDecidedEnd(op: Op): bool =
    (op.kind == "look" and op.at == 4 and op.verdict == "ended" and op.mark.st == "stands") or (op.kind == "end" and op.at == 2)
  pure def lose(x: World, stores: Set[str]): World = {
    val lost = x.posts.filter(m => (stores.contains("mailbox") and m.c > 0) or (stores.contains("log") and m.c == 0))
    val isStarted = Set("marks", "mailbox", "log", "places").exists(k => stores.contains(k))
    val y = { ...x, losses: x.losses + 1,
      ids: STORES.mapBy(k => x.ids.get(k) + (if (stores.contains(k)) 1 else 0)),
      seqs: STORES.mapBy(k => if (stores.contains(k) and k != "marks") 0 else x.seqs.get(k)),
      marks: if (stores.contains("marks")) SESSIONS.mapBy(_ => NO_MARK) else x.marks,
      oldMarks: if (stores.contains("marks")) SESSIONS.mapBy(_ => Set()) else x.oldMarks,
      oldMail: if (stores.contains("fanout")) SESSIONS.mapBy(_ => Set()) else x.oldMail,
      oldRoles: if (stores.contains("roles")) SESSIONS.mapBy(_ => Set()) else x.oldRoles,
      complete: if (stores.contains("marks")) SESSIONS.mapBy(_ => NO_COMPLETE) else x.complete,
      freed: if (stores.contains("marks")) SESSIONS.mapBy(s => x.freed.get(s) and x.records.get(s).isEnded) else x.freed,
      closed: if (stores.contains("marks")) Set() else x.closed,
      mustEnd: if (stores.contains("marks")) Set() else x.mustEnd,
      lostEnds: if (stores.contains("marks")) x.lostEnds.union(SESSIONS.filter(s => x.marks.get(s).st == "ended")) else x.lostEnds,
      isMute: x.isMute and not(stores.contains("marks")),
      mail: if (stores.contains("fanout")) SESSIONS.mapBy(_ => NO_ANSWER) else x.mail,
      slice: if (stores.contains("fanout")) 0 else x.slice,
      terms: if (stores.contains("fanout")) SLICES.mapBy(_ => -1) else x.terms,
      passed: if (stores.contains("fanout") or stores.contains("log")) 0 else x.passed,
      newest: if (stores.contains("fanout") or stores.contains("mailbox")) SESSIONS.mapBy(_ => -1) else x.newest,
      roles: if (stores.contains("roles")) SESSIONS.mapBy(_ => NO_ANSWER) else x.roles,
      posts: x.posts.exclude(lost),
      gap: SESSIONS.mapBy(s => x.gap.get(s) or lost.exists(m => m.s == s and not(m.role))),
      places: if (stores.contains("places")) SESSIONS.mapBy(_ => { box: 0, n: 0 }) else x.places,
      lists: if (stores.contains("log")) SESSIONS.mapBy(_ => NO_ENTRY) else x.lists,
      owed: if (isStarted) x.owed.union(SESSIONS.filter(s => frozen(x, s))) else x.owed,
      ops: x.ops.keys().mapBy(t => if (OWNERS.contains(t) or (stores == Set("marks") and isDecidedEnd(x.ops.get(t)))) x.ops.get(t) else IDLE) }
    val z = lookAt(since(x, y), "R", SESSIONS)
    val isFrozen = SESSIONS.exists(s => x.records.get(s).st == "suspended")
    val seen = if (stores == STORES) Set("lostAll") else stores.map(k => if (k == "marks") "lostMarks"
      else if (k == "fanout") "lostFanout" else if (k == "roles") "lostRoles"
      else if (k == "mailbox") "lostMailbox" else if (k == "log") "lostLog" else "lostPlaces")
    if (isFrozen) { ...z, seen: z.seen.union(seen) } else z
  }
  // The owner's records come back from a backup: from before the suspend of an agent that sleeps, or from right after it
  // began. isDozing says that the runtime has yet to suspend the agent, as it was told before.
  pure def restoreRecord(x: World, s: str, st: str, isDozing: bool): World = {
    val r = x.records.get(s)
    val before = { ...rest(r), st: st, found: 0, mustReport: false }
    val as = if (st == "suspending") { ...before, id: r.id, store: r.store, drains: true, asks: false } else { ...before, word: 0 }
    if (not(frozen(x, s)) or (st == "suspending" and r.id == 0)) x
    else setRecord({ ...x, losses: x.losses + 1, restored: x.restored.union(Set(s)), told: x.told.exclude(Set(s)), replaced: x.replaced.set(s, Set()), mustEnd: x.mustEnd.exclude(Set(s)),
      closed: if (isUnanswered(as, x.marks.get(s))) x.closed else x.closed.exclude(Set(s)),
      strays: if (x.marks.get(s).st == "stands") x.strays.union(Set(s)) else x.strays,
      owed: if (isDozing) x.owed.exclude(Set(s)) else x.owed.union(Set(s)),
      sleeping: if (isDozing) x.sleeping.exclude(Set(s)) else x.sleeping,
      dozing: if (isDozing) x.dozing.union(Set(s)) else x.dozing }, s, as)
  }
  // The agent sleeps from here on, and falls silent only long after the owner's next pass. Where the record has suspended it
  // meanwhile, on answers that it has kept, that suspend explains its sleep.
  pure def doze(x: World, s: str): World = {
    val y = { ...x, dozing: x.dozing.exclude(Set(s)), sleeping: x.sleeping.union(Set(s)) }
    if (not(x.dozing.contains(s))) x else if (x.records.get(s).st == "suspended") y
    else { ...y, owed: x.owed.union(Set(s)), quiet: x.quiet.union(Set(s)) }
  }
  // The log comes back from a backup that is older than the last sign-in of a second agent: the end of
  // the first one is the last entry again.
  pure def restoreLog(x: World): World = {
    val y = lose(x, Set("log"))
    { ...y, seqs: y.seqs.set("log", 2), lists: SESSIONS.mapBy(s => {
      val entry = x.lists.get(s)
      val old = { ...entry, n: if (s == "a") 1 else 2 }
      if (entry.st != "missing" and x.left.get(s) > 0) { ...old, st: "end", sig: x.left.get(s), gen: 1 } else old }) }
  }
  // The servers lose the last write of a store, which they had confirmed, and nobody hears of it. The key has
  // the value before it again, the store keeps its identity, and its next write takes the lost number again. A server
  // that lags can still show the lost value.
  pure def markBefore(old: Set[Mark], rev: int): Mark = old.fold(NO_MARK, (top, m) => if (m.rev > top.rev and m.rev < rev) m else top)
  pure def answerBefore(old: Set[Answer], rev: int): Answer = old.fold(NO_ANSWER, (top, a) => if (a.rev > top.rev and a.rev < rev) a else top)
  pure def loseQuietly(x: World, s: str): World = {
    val lost = x.marks.get(s)
    val before = markBefore(x.oldMarks.get(s), lost.rev)
    val r = x.records.get(s)
    val sleepsOn = lost.st == "ended" and before.st == "stands" and before.id == r.id and r.st == "suspended" and r.mail.stores == storesOf(x)
    if (lost.st == "missing" or lost.rev != x.seqs.get("marks")) x
    else since(x, { ...x, losses: x.losses + 1, marks: x.marks.set(s, before), oldMarks: x.oldMarks.setBy(s, old => old.exclude(Set(before)).union(Set(lost))),
      ended: x.ended.exclude(Set((x.ids.get("marks"), s, lost.id))), lostEnds: if (lost.st == "ended") x.lostEnds.union(Set(s)) else x.lostEnds,
      quiet: if (lost.st == "stands") x.quiet.union(Set(s)) else x.quiet, strays: if (lost.st == "ended" and before.st == "stands") x.strays.union(Set(s)) else x.strays.exclude(Set(s)),
      owed: if (sleepsOn) x.owed.exclude(Set(s)) else x.owed,
      closed: x.closed.exclude(Set(s)), seqs: x.seqs.setBy("marks", n => n - 1) })
  }
  // The same loss of an answer, that a service has written or removed.
  pure def loseAnswer(x: World, s: str): World = {
    val y = { ...x, losses: x.losses + 1 }
    if (x.mail.get(s).rev > 0 and x.mail.get(s).rev == x.seqs.get("fanout")) {
      val lost = x.mail.get(s)
      val before = answerBefore(x.oldMail.get(s), lost.rev)
      { ...y, lostWakes: if (lost.st == "waits") y.lostWakes.union(Set(s)) else y.lostWakes,
        mail: x.mail.set(s, before), oldMail: x.oldMail.setBy(s, old => old.exclude(Set(before)).union(Set(lost))), seqs: x.seqs.setBy("fanout", n => n - 1) }
    } else if (x.roles.get(s).rev > 0 and x.roles.get(s).rev == x.seqs.get("roles")) {
      val lost = x.roles.get(s)
      val before = answerBefore(x.oldRoles.get(s), lost.rev)
      { ...y, lostWakes: if (lost.st == "waits") y.lostWakes.union(Set(s)) else y.lostWakes,
        roles: x.roles.set(s, before), oldRoles: x.oldRoles.setBy(s, old => old.exclude(Set(before)).union(Set(lost))), seqs: x.seqs.setBy("roles", n => n - 1) }
    } else x
  }

  pure def advance(x: World, t: str): World = {
    val op = x.ops.get(t)
    if (op.kind == "idle") x
    else if (op.kind == "mark") markStep(x, t, op)
    else if (op.kind == "complete") completeStep(x, t, op)
    else if (op.kind == "mail" or op.kind == "roles") answerStep(x, t, op)
    else if (op.kind == "end") endStep(x, op)
    else if (op.kind == "close") closeStep(x, op)
    else if (op.kind == "look") lookStep(x, t, op)
    else if (op.kind == "judge") judgeStep(x, op)
    else if (op.kind == "send") sendStep(x, op)
    else if (op.kind == "claim") claimStep(x, op)
    else if (op.kind == "renew") renewStep(x, op)
    else if (op.kind == "sign") signStep(x, op)
    else leaveStep(x, op)
  }

  // ---- "For good": the state that is reached once every part runs and nothing else happens. Each
  // part ends the acts under way and then makes its passes, by the same steps as above.
  pure def through(x: World, t: str): World =
    range(0, 8).foldl(x, (y, _) => if (y.ops.get(t).kind == "idle") y else advance(y, t))
  pure def finish(x: World): World = x.ops.keys().filter(t => x.ops.get(t).kind != "idle").fold(x, (y, t) => through(y, t))
  pure def leader(x: World): str = if (leads(x, "G")) "G" else "F"
  pure def copyAll(x: World): World = {
    val y = if (SLICES.exists(f => leads(x, f))) x else takeOver(x, "F")
    val f = leader(y)
    range(0, SENDS + 1).foldl(SESSIONS.fold(y, (z, s) => readTail(z, f, s)), (z, _) => copy(z, f))
  }
  pure def slicePass(x: World): World = {
    val f = leader(x)
    SESSIONS.fold(compare(ask(x, f), f), (y, s) => through(look(y, f, s), f))
  }
  pure def rolesPass(x: World): World = SESSIONS.fold(compareRoles(x), (y, s) => through(judge(y, s), "judge"))
  // A pass: which store of marks there is, the reader from the first mark on, a look at each key of an agent that is
  // not at rest, `complete`, and the agents to start.
  pure def keysOf(r: Record): List[str] =
    if (isAtRest(r)) [] else if (r.st == "running") ["mark"] else ["mark", "mail", "roles"]
  pure def ownerPass(x: World, p: str): World = {
    val s = sessionOf(p)
    val asked = askStore(compareAgent(seeAgent(x, p), p), p)
    val heard = ["mark", "mail", "roles"].foldl(tell(asked, s, "mark"), (y, key) => through(deliver(y, p, key), p))
    val seen = keysOf(heard.records.get(s)).foldl(heard, (y, key) => through(passLook(y, p, key), p))
    startAgent(through(completes(seen, p), p), p)
  }
  // In each pass the owner asks for the key itself, and not only for what its reader brings.
  pure def passLook(x: World, p: str, key: str): World = ownerLook(x, p, key)
  pure def agentPass(x: World, s: str): World = report(handle(through(signIn(x, s), "sign"), s), s)
  pure def round(x: World): World =
    SESSIONS.fold(ownerPass(ownerPass(rolesPass(slicePass(copyAll(x))), "P"), "S"), (y, s) => agentPass(y, s))
  // What the slice does by itself, without its comparison of each minute: it reads the log and the news, and looks where
  // a copy, a list, a takeover or a refused write asked for it.
  pure def slicePrompt(x: World): World = {
    val y = copyAll(x)
    val f = leader(y)
    SESSIONS.fold(ask(through(y, f), f), (z, s) => through(look(z, f, s), f))
  }
  pure def isLeftAsleep(x: World, s: str): bool = {
    val place = x.places.get(s)
    x.marks.get(s).st == "stands" and x.mail.get(s).st == "none" and x.mail.get(s).id == x.marks.get(s).id and
      x.posts.exists(m => m.s == s and not(m.role) and m.c > place.n)
  }
  pure def allUp(x: World): World = SESSIONS.fold(
    Set("P", "Q", "S", "F", "G", "R", "D").fold({ ...x, isBlind: false }, (y, p) => if (isUp(y, p)) y else start(y, p)), (y, s) => doze(y, s))
  pure def isLeft(x: World, s: str): bool = x.records.get(s).st == "running" and
    (not(isAtRest(x.records.get(s))) or x.mail.get(s).st != "missing" or x.roles.get(s).st != "missing")
  // The key of a mark holds one end. So answers to three marks go one after the other, and those take three rounds more.
  pure def settle(x: World): World =
    range(0, 9).foldl(finish(copyAll(allUp({ ...x, room: true }))), (y, n) => if (n < 6 or SESSIONS.exists(s => isLeft(y, s))) round(y) else y)
  // What the services do while no process of an owner runs.
  pure def served(x: World): World =
    rolesPass(slicePass(copyAll(finish(copyAll(Set("F", "G", "R", "D").fold(OWNERS.fold(x, (y, p) => stop(y, p)), (y, p) => if (isUp(y, p)) y else start(y, p)))))))
  // Mail waits for an agent that sleeps, and nothing says so. Without its mark and without an answer nobody can know.
  pure def isUnheard(x: World, s: str): bool = frozen(x, s) and not(isLetGo(x, s)) and
    x.posts.exists(m => m.s == s and not(m.role) and m.c > x.places.get(s).n) and
    (x.mail.get(s).st == "none" or (x.mail.get(s).st == "missing" and x.marks.get(s).st == "stands"))
  // The properties of that state: no agent sleeps while mail waits, without its list or without its
  // mark, no mark stands over an agent that runs, and each agent that slept through a loss has been
  // started and has signed in. And after one pass of each owner, no mark is missing while its agent is
  // away. An owner whose reader brings no mark knows of no stray one.
  // Once the store of marks answers, each agent that runs is at rest, also where that reader stands still, and no answer
  // is left once it goes on.
  pure def restsWell(x: World): World = {
    val y = settle(x)
    val z = ownerPass(ownerPass(finish(allUp(x)), "P"), "S")
    val prompt = range(0, 4).foldl(finish(copyAll(allUp({ ...x, isMute: false }))), (v, _) => slicePrompt(v))
    val isLate = x.losses == 0 and x.scope.exists(s => isLeftAsleep(prompt, s))
    val isLeftOpen = x.scope.exists(s => isAway(z, s) and z.marks.get(s).st != "stands" and not(isLetGo(z, s)))
    val sleepsOn = x.scope.exists(s => isAway(y, s) and (y.records.get(s).st != "suspended" or
      y.posts.exists(m => m.s == s) or not(isListed(y, s)) or y.marks.get(s).st != "stands"))
    val full = if (x.isMute) settle({ ...x, isMute: false }) else y
    val isLeft = x.scope.exists(s => full.records.get(s).st == "running" and (not(isAtRest(full.records.get(s))) or
      (not(x.isDeaf) and (full.mail.get(s).st != "missing" or full.roles.get(s).st != "missing"))))
    val isOthersLeft = x.scope.exists(s => y.records.get(s).st == "running" and (isOthers(y.marks.get(s)) or y.replaced.get(s) != Set()))
    val isNotOver = x.scope.exists(s => y.mustEnd.contains(s) and (frozen(y, s) or isOn(y.marks.get(s))))
    val without = served(x)
    val staysMarked = x.scope.exists(s => y.records.get(s).st == "running" and isOn(y.marks.get(s)) and
      not(y.isDeaf and y.strays.contains(s) and isAtRest(y.records.get(s))))
    breaks(breaks(breaks(breaks(breaks(breaks(breaks(breaks(breaks({ ...x, broken: y.broken.union(z.broken).union(without.broken) }, "wakesBeforeTheMinute", isLate), "frozenHearsMail", sleepsOn),
      "endNotRefusedForGood", staysMarked), "markedKeepsRole", isLeftOpen),
      "startsAfterLoss", y.owed.intersect(x.scope) != Set()), "answersGo", isLeft), "othersEndStays", isOthersLeft), "endHolds", isNotOver),
      "wakesWithoutItsOwner", x.scope.exists(s => isUnheard(without, s)))
  }

  // ---- Start states: each is reached by the steps above from `ready`, and each lets begin only
  // the acts of its scene, so that a short search goes deep.
  pure val ready: World = {
    ids: STORES.mapBy(_ => 1), seqs: Map("marks" -> 2, "fanout" -> 0, "roles" -> 0, "mailbox" -> 0, "log" -> 2, "places" -> 0),
    marks: SESSIONS.mapBy(_ => NO_MARK), isMute: false, isDeaf: false,
    complete: Map("a" -> { store: 1, rev: 1, gone: false }, "b" -> { store: 1, rev: 2, gone: false }),
    mail: SESSIONS.mapBy(_ => NO_ANSWER), roles: SESSIONS.mapBy(_ => NO_ANSWER),
    lists: Map("a" -> { st: "list", sig: 1, gen: 1, n: 1, log: 1, age: 0, judged: 0 },
      "b" -> { st: "list", sig: 2, gen: 1, n: 2, log: 1, age: 0, judged: 0 }),
    places: SESSIONS.mapBy(_ => { box: 1, n: 0 }), posts: Set(),
    slice: 1, passed: 2, newest: SESSIONS.mapBy(_ => 0), lease: SESSIONS.mapBy(_ => { held: true, rev: 1 }),
    records: SESSIONS.mapBy(_ => { st: "running", id: 0, gen: 1, mail: NO_ANSWER, roles: NO_ANSWER, isEnded: false, isOver: false, store: 0, open: 0, openStore: 0, unmarked: 0, word: 0, drains: false, asks: false, found: 0, mustReport: false, debts: Set() }), room: true,
    sleeping: Set(), dozing: Set(), isBlind: false, reported: Set(), strange: SESSIONS.mapBy(_ => 0),
    oldMarks: SESSIONS.mapBy(_ => Set()), oldMail: SESSIONS.mapBy(_ => Set()), oldRoles: SESSIONS.mapBy(_ => Set()),
    news: SESSIONS.mapBy(_ => Set()), knows: OWNERS.mapBy(_ => 1),
    terms: Map("F" -> 1, "G" -> -1), asked: SLICES.mapBy(_ => { store: 1, n: 0 }), follows: SLICES.mapBy(_ => KNOWS_NONE), todo: Set("F", "G", "R").mapBy(_ => Set()),
    ops: PROCESS_OF.keys().mapBy(_ => IDLE), down: Set(),
    silent: SESSIONS.mapBy(_ => false), beat: SESSIONS.mapBy(_ => 0), awake: SESSIONS.mapBy(_ => 0), signed: Map("a" -> 1, "b" -> 2), left: SESSIONS.mapBy(_ => 0),
    nextId: 0, nextSig: 2, serial: 0, sends: 0, losses: 0, scene: "", scope: SESSIONS, age: 0,
    broken: Set(), seen: Set(), cut: SESSIONS.mapBy(_ => 0), since: SESSIONS.mapBy(_ => 0),
    freed: SESSIONS.mapBy(_ => false), ended: Set(), gap: SESSIONS.mapBy(_ => false), owed: Set(), quiet: Set(), lostWakes: Set(), told: Set(), replaced: SESSIONS.mapBy(_ => Set()), mustEnd: Set(), givenAway: Set(), strays: Set(), closed: Set(), lostEnds: Set(), restored: Set(),
  }
  pure val asleep: World = { ...settle(suspend(suspend(ready, "P"), "S")), silent: SESSIONS.mapBy(_ => true) }
  // Only session a sleeps, for the second time, so its mark is the last write of its store, over an ended one.
  pure val alone: World = { ...settle(suspend(settle(giveUp(marked, "P")), "P")), silent: SESSIONS.mapBy(_ => true) }
  // Mail has come for it, and "waits since" is the last write of fan-out's store.
  pure val woken: World = slicePass(copy(publish(alone, "a"), "F"))
  type Scene = { owners: Set[str], acts: Set[str] }
  pure val marked: World = through(ownerLook(suspend(ready, "P"), "P", "mark"), "P")
  // The first agent has ended its session, and the second has signed in.
  pure val second: World = copy(agentPass(newAgent(through(leave(ready, "a"), "leave"), "P"), "a"), "F")
  // P has given its suspend up and has read the mark that it will end. Its successor Q is up.
  pure val late: World = ownerLook(giveUp(marked, "P"), "P", "mark")
  // P is about to end the mark of its first suspend. Its successor Q has ended that mark, has set and ended a second one,
  // and has set a third, to which both answers say that nothing waits.
  pure val overtaken: World = {
    pure def marks(x: World): World = through(ownerLook(suspend(x, "Q"), "Q", "mark"), "Q")
    pure def ends(x: World): World = through(ownerLook(giveUp(x, "Q"), "Q", "mark"), "Q")
    pure def looks(x: World): World = through(ownerLook(x, "Q", "mark"), "Q")
    pure def clears(x: World): World = looks(looks(rolesPass(slicePass(x))))
    rolesPass(slicePass(marks(clears(ends(marks(clears(through(ownerLook(advance(late, "P"), "Q", "mark"), "Q"))))))))
  }
  // Both answers say that nothing waits, and P has noted neither.
  pure val answered: World = rolesPass(slicePass(marked))
  // The store of marks is lost while both processes of session a's owner are down, and an operator has
  // written `complete` for them.
  pure val orphaned: World = through(operatorCloses(lose(stop(stop(asleep, "P"), "Q"), Set("marks"))), "O")
  // The worlds have a table of their own: a translation writes a table out at each use, and only the start of a search uses these.
  pure val WORLDS: str -> World = Map(
    "suspend" -> ready,
    "freeze" -> marked,
    "answered" -> answered,
    "slice" -> marked,
    "wake" -> asleep,
    "logLoss" -> ready,
    "owner" -> marked,
    "loss" -> asleep,
    "lossInSuspend" -> marked,
    "lossInSlice" -> asleep,
    "late" -> late,
    "overtaken" -> overtaken,
    "quiet" -> alone,
    "lostWake" -> woken,
    "restored" -> asleep,
    "owners" -> asleep,
    "gone" -> asleep,
    "orphaned" -> orphaned,
    "roles" -> asleep,
    "outage" -> asleep,
    "agents" -> second,
    "leaves" -> marked,
    "mute" -> { ...asleep, isMute: true }
  )
  pure val SCENES: str -> Scene = Map(
    "suspend" -> { owners: Set("P"), acts: Set("suspend", "mail", "roleMail", "secondThoughts") },
    "freeze" -> { owners: Set("P"), acts: Set("suspend", "mail", "roleMail", "reader") },
    "answered" -> { owners: Set("P"), acts: Set("suspend", "mail", "roleMail", "reader") },
    "slice" -> { owners: Set("P"), acts: Set("suspend", "mail", "slice") },
    "wake" -> { owners: Set("P"), acts: Set("suspend", "mail", "roleMail", "reader", "slice", "machines", "placeAges") },
    "logLoss" -> { owners: Set("P"), acts: Set("suspend", "mail", "lose", "slice", "secondThoughts") },
    "owner" -> { owners: Set("P", "Q"), acts: Set("suspend", "mail", "stopOwner", "marksAge", "operator", "claim", "secondThoughts") },
    "loss" -> { owners: Set("P", "Q"), acts: Set("mail", "lose", "stopOwner", "claim", "placeAges") },
    "lossInSuspend" -> { owners: Set("P", "Q"), acts: Set("suspend", "mail", "lose", "claim", "secondThoughts") },
    "lossInSlice" -> { owners: Set("P"), acts: Set("mail", "lose", "slice", "placeAges") },
    "late" -> { owners: Set("P", "Q"), acts: Set("suspend", "claim", "secondThoughts") },
    "overtaken" -> { owners: Set("P", "Q"), acts: Set("suspend", "mail", "claim", "secondThoughts") },
    "quiet" -> { owners: Set("P", "Q"), acts: Set("suspend", "mail", "loseQuietly", "stopOwner", "claim", "machines", "operator") },
    "lostWake" -> { owners: Set("P", "Q"), acts: Set("loseQuietly", "stopOwner", "claim", "machines") },
    "restored" -> { owners: Set("P", "Q"), acts: Set("restore", "mail", "loseQuietly", "lose", "stopOwner", "claim", "machines", "operator") },
    "owners" -> { owners: Set("P", "S"), acts: Set("lose", "stopOwner", "claim") },
    "gone" -> { owners: Set("P", "Q"), acts: Set("lose", "stopOwner", "claim", "close") },
    "orphaned" -> { owners: Set("P", "Q"), acts: Set("stopOwner", "claim", "close") },
    "roles" -> { owners: Set("P"), acts: Set("suspend", "roleMail", "claim", "stopRoles", "operator") },
    "outage" -> { owners: Set("P"), acts: Set("mail", "listAges", "stopReads", "lose") },
    "agents" -> { owners: Set("P", "Q"), acts: Set("suspend", "mail", "leave", "marksAge", "lose") },
    "leaves" -> { owners: Set("P"), acts: Set("suspend", "mail", "leave", "listAges", "slice") },
    "mute" -> { owners: Set("P"), acts: Set("mail", "slice", "mute", "placeAges") }
  )

  var w: World
  // In a search a step that changes nothing is none. In a scripted run a refused act is a step too,
  // since a fault may let it pass.
  action act(x: World): bool = all { x != w, w' = { ...x, age: x.age + 1 } }
  action do(x: World): bool = w' = x
  action begins(scene: str): bool = w' = { ...WORLDS.get(scene), scene: scene, scope: SCENES.get(scene).owners.map(sessionOf) }
  action init = {
    nondet scene = SCENES.keys().oneOf()
    begins(scene)
  }

  // Each group offers what the state can allow, so that few choices of a search are wasted. The acts
  // themselves decide.
  def owners: Set[str] = SCENES.get(w.scene).owners
  def sessions: Set[str] = owners.map(p => sessionOf(p))
  def offered(cause: str): bool = SCENES.get(w.scene).acts.contains(cause)
  action goesOn = {
    nondet t = PROCESS_OF.keys().filter(k => w.ops.get(k).kind != "idle").oneOf()
    act(advance(w, t))
  }
  def ownerChoices(p: str): Set[str] = {
    val s = sessionOf(p)
    val st = w.records.get(s).st
    val store = w.knows.get(p)
    val base = (if (store != w.ids.get("marks")) Set("store") else Set())
      .union(if (completes(w, p) == w) Set() else Set("complete"))
    if (not(isIdle(w, p))) Set()
    else if (st == "running") base
      .union(if (offered("suspend") and isAtRest(w.records.get(s))) Set("suspend") else Set())
      .union(if (not(isAtRest(w.records.get(s))) or w.marks.get(s).word > 0 or (w.marks.get(s).st == "stands" and not(w.isDeaf))) Set("mark") else Set())
      .union(if (w.left.get(s) > 0) Set("new") else Set())
      .union(if (frozen(w, s)) Set("compare") else Set())
      .union(if (w.reported.contains(s)) Set("see") else Set())
    else if (st == "suspending" or st == "suspended") base.union(Set("mark", "mail", "roles"))
    else base.union(Set("mark")).union(if (st == "started" and frozen(w, s)) Set("compare") else Set())
      .union(if (st == "starting") Set("start") else if (w.reported.contains(s)) Set("see") else Set())
  }
  action looksAt(p: str, key: str): bool = {
    val s = sessionOf(p)
    any {
      act(ownerLook(w, p, key)),
      act(ownerLook(w, p, key)),
      if (key == "mark") { nondet seen = w.oldMarks.get(s).union(Set(NO_MARK)).oneOf()
        act(lookAtMark(w, p, seen)) }
      else { nondet seen = (if (key == "mail") w.oldMail.get(s) else w.oldRoles.get(s)).union(Set(NO_ANSWER)).oneOf()
        act(lookAtAnswer(w, p, key, seen)) },
    }
  }
  action ownerActs = {
    nondet p = owners.filter(o => ownerChoices(o) != Set()).oneOf()
    nondet choice = ownerChoices(p).oneOf()
    if (choice == "store") act(askStore(w, p))
    else if (choice == "complete") act(completes(w, p))
    else if (choice == "compare") act(compareAgent(w, p))
    else if (choice == "suspend") act(suspend(w, p))
    else if (choice == "new") act(newAgent(w, p))
    else if (choice == "start") act(startAgent(w, p))
    else if (choice == "see") act(seeAgent(w, p))
    else looksAt(p, choice)
  }
  action ownerHears = {
    nondet p = owners.filter(o => isIdle(w, o) and w.news.get(sessionOf(o)) != Set()).oneOf()
    nondet key = w.news.get(sessionOf(p)).oneOf()
    act(deliver(w, p, key))
  }
  def serviceChoices(s: str): Set[str] =
    (if (w.passed < w.seqs.get("log")) Set("copy") else Set())
      .union(if (w.newest.get(s) < 0) Set("tail") else Set())
      .union(if (not(w.isMute) and SLICES.exists(f => isUp(w, f) and w.asked.get(f) != { store: w.ids.get("marks"), n: w.seqs.get("marks") })) Set("ask") else Set())
      .union(if (SLICES.exists(f => isIdle(w, f) and leads(w, f) and w.todo.get(f).contains(s))) Set("look") else Set())
      .union(if (isIdle(w, "judge") and w.todo.get("R").contains(s)) Set("judge") else Set())
      .union(if (isIdle(w, "sign") and (w.signed.get(s) == 0 or not(isListed(w, s)))) Set("sign") else Set())
      .union(if (report(w, s) != w) Set("report") else Set())
      .union(if (w.newest.get(s) > w.places.get(s).n or w.posts.exists(m => m.s == s and m.role)) Set("handle") else Set())
  action servicesAct = {
    nondet s = sessions.filter(k => serviceChoices(k) != Set()).oneOf()
    nondet choice = serviceChoices(s).oneOf()
    if (choice == "copy") act(copy(w, leader(w)))
    else if (choice == "tail") act(readTail(w, leader(w), s))
    else if (choice == "ask") { nondet f = SLICES.oneOf()
      act(ask(w, f)) }
    else if (choice == "look") act(look(w, leader(w), s))
    else if (choice == "judge") act(judge(w, s))
    else if (choice == "sign") act(signIn(w, s))
    else if (choice == "report") act(report(w, s))
    else act(handle(w, s))
  }
  // What each part does from time to time, whether or not anything has changed.
  action passes = any {
    { nondet p = owners.oneOf()
      act(tell(w, sessionOf(p), "mark")) },
    { nondet s = sessions.oneOf()
      act(renew(w, s)) },
    act(compare(w, leader(w))),
    act(compareRoles(w)),
  }
  action stops(processes: Set[str]): bool = {
    nondet p = processes.oneOf()
    if (isUp(w, p)) act(stop(w, p)) else act(start(w, p))
  }
  def worldChoices: Set[str] = SCENES.get(w.scene).acts.filter(cause =>
    if (cause == "suspend") false
    else if (cause == "mail") w.sends < SENDS
    else if (cause == "roleMail") w.sends < SENDS and isIdle(w, "send")
    else if (cause == "claim") isIdle(w, "claim") and sessions.exists(s => w.lease.get(s).held)
    else if (cause == "lose") w.losses < LOSSES
    else if (cause == "loseQuietly") w.losses < LOSSES
    else if (cause == "restore") w.dozing != Set() or (w.losses < LOSSES and sessions.exists(s => frozen(w, s)))
    else if (cause == "placeAges") sessions.exists(s => frozen(w, s) and w.places.get(s).box > 0)
    else if (cause == "marksAge") sessions.exists(s => (w.marks.get(s).st == "ended" and not(w.marks.get(s).stays)) or w.posts.exists(m => m.s == s and m.c > 0))
    else if (cause == "secondThoughts") owners.exists(p => isIdle(w, p) and w.records.get(sessionOf(p)).st == "suspending")
    else true)
  action ofSession(cause: str, s: str): bool =
    if (cause == "mail") act(publish(w, s))
    else if (cause == "roleMail") act(send(w, s))
    else if (cause == "claim") act(if (w.silent.get(s)) claim(w, s) else goSilent(w, s))
    else if (cause == "leave") act(leave(w, s))
    else if (cause == "operator") act(operatorEnds(w, s))
    else if (cause == "placeAges") act(expirePlace(w, s))
    else if (cause == "restore") (if (w.dozing.contains(s)) act(doze(w, s)) else {
      nondet st = Set("running", "suspending").oneOf()
      nondet isDozing = Set(false, true).oneOf()
      any { act(restoreRecord(w, s, st, isDozing)), act({ ...w, isBlind: not(w.isBlind) }) } })
    else if (cause == "loseQuietly") any { act(loseQuietly(w, s)), act(loseAnswer(w, s)), act(damage(w, s)) }
    else if (cause == "marksAge") act(if (w.marks.get(s).st == "ended" and not(w.marks.get(s).stays)) expireEnd(w, s) else expireCopies(w, s))
    else act(if (not(w.silent.get(s))) goSilent(w, s)
      else if (w.lists.get(s).age == 0 and w.lists.get(s).st == "list") ageList(w, s) else expireEntry(w, s))
  action worldActs = {
    nondet cause = worldChoices.oneOf()
    if (cause == "slice") any { stops(SLICES), { nondet f = SLICES.oneOf()
      act(takeOver(w, f)) }, { nondet s = sessions.oneOf()
      act(expireMarker(w, s)) } }
    else if (cause == "reader") { nondet s = sessions.oneOf()
      any { act(breakReader(w, s)), act({ ...w, isDeaf: not(w.isDeaf) }) } }
    else if (cause == "secondThoughts") { nondet p = owners.oneOf()
      act(giveUp(w, p)) }
    else if (cause == "mute") act({ ...w, isMute: not(w.isMute) })
    else if (cause == "lose") any { act(lose(w, STORES)), act(restoreLog(w)), act(lose(w, Set("fanout", "mailbox"))),
      { nondet store = STORES.oneOf()
        act(lose(w, Set(store))) } }
    else if (cause == "machines") act(changeRoom(w))
    else if (cause == "close") act(operatorCloses(w))
    else if (cause == "stopOwner") stops(owners)
    else if (cause == "stopRoles") stops(Set("R"))
    else if (cause == "stopReads") stops(Set("D"))
    else { nondet s = sessions.oneOf()
      ofSession(cause, s) }
  }
  action step = if (w.age % 16 == 15) w' = { ...restsWell(w), age: w.age + 1 }
    else any { goesOn, goesOn, ownerActs, ownerHears, servicesAct, passes, worldActs }

  // ---- Properties. Each names the requirement that it proves (README.md).
  def holds(property: str): bool = not(w.broken.contains(property))
  val frozenMissedNothing = holds("frozenMissedNothing")
  val markedKeepsRole = holds("markedKeepsRole")
  val workingKeepsRole = holds("workingKeepsRole")
  val endHolds = holds("endHolds")
  val lateEndHarmless = holds("lateEndHarmless")
  val listStays = holds("listStays")
  val wakesTold = holds("wakesTold")
  val startsAfterLoss = holds("startsAfterLoss")
  val startsForCause = holds("startsForCause")
  val frozenHearsMail = holds("frozenHearsMail")
  val wakesBeforeTheMinute = holds("wakesBeforeTheMinute")
  val endNotRefusedForGood = holds("endNotRefusedForGood")
  val answerStays = holds("answerStays")
  val answersGo = holds("answersGo")
  val foundEndsAfterAReport = holds("foundEndsAfterAReport")
  val othersEndStays = holds("othersEndStays")
  val wakesWithoutItsOwner = holds("wakesWithoutItsOwner")

  // ---- The situations that a search must reach.
  observation agentFrozen = SESSIONS.exists(s => w.records.get(s).st == "suspended")
  observation mailBeforeAnswers = w.seen.contains("mailBeforeAnswers")
  observation mailBetweenAnswers = w.seen.contains("mailBetweenAnswers")
  observation mailAfterAnswers = w.seen.contains("mailAfterAnswers")
  observation mailBeforeFreeze = w.seen.contains("mailBeforeFreeze")
  observation takeoverBesidePausedOwner = w.seen.contains("takeoverBesidePausedOwner")
  observation lostMarkQuietly = w.quiet != Set()
  observation lostWakeQuietly = w.lostWakes != Set()
  observation lostMarks = w.seen.contains("lostMarks")
  observation lostFanout = w.seen.contains("lostFanout")
  observation lostRoles = w.seen.contains("lostRoles")
  observation lostMailbox = w.seen.contains("lostMailbox")
  observation lostLog = w.seen.contains("lostLog")
  observation lostPlaces = w.seen.contains("lostPlaces")
  observation lostAll = w.seen.contains("lostAll")
  observation roleTakenAfterOwnerGone = w.seen.contains("roleTakenAfterOwnerGone")
  observation listEndsInOutage = w.seen.contains("listEndsInOutage")
  observation markEndsBeforeTheLogIsRead = w.seen.contains("markEndsBeforeTheLogIsRead")
  observation asleepAgainstItsRecord = SESSIONS.exists(s => frozen(w, s) and isAtRest(w.records.get(s)))
  observation markDamaged = SESSIONS.exists(s => w.marks.get(s).st == "damaged" and frozen(w, s))
  observation secondAgentMarked = w.marks.get("a").st == "stands" and w.marks.get("a").gen == 2
}
