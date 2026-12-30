// -*- mode: Bluespec; -*-
/// The instance that is searched whole: session a, any number of suspends, both processes of its owner, one
/// message and one loss, which is that of the store of marks or, without a word, that of its last mark, or a record of the
/// owner that comes back from before the suspend. The
/// owner's processes work side by side, and each can pause or stop before each of its writes. An operator can end the
/// mark, and an end can go by its age. Fan-out, the role service, the operator and a sign-in act in one step each. So
/// does a soft claim, which finds the agent silent at every state.
module suspended_marks_small {
  import suspended_marks as S from "./suspended_marks"

  // One state stands for all that differ only in what no later step tells apart. Ids and numbers are compared
  // for being the same alone, so each is told by its place in their order. OLD stands for a number that no key
  // has or will have again.
  pure val OLD = -1
  // An operator's end without a name keeps its id. It is no missing answer, whose id is 0.
  pure def place(ids: Set[int], id: int): int = if (id < 0) id else ids.filter(i => i > 0 and i <= id).size()
  // The kinds of loss of which an order can have one: that of the store of marks, that of its last mark without a word, a mark that nobody can
  // decode any more, and a record of the owner that comes back from before the suspend. The scene names the one that can still happen, or all.
  pure val LOSSES = Set("store", "mark", "damage", "record")
  pure def canLose(x: S::World, kind: str): bool = x.losses < 1 and (x.scene == kind or not(LOSSES.contains(x.scene)))
  // A record that comes back names its mark again, and finds each answer that is left. So nothing that tells of them goes before that.
  pure def canComeBack(x: S::World): bool = canLose(x, "record") and S::frozen(x, "a")
  // The mark before the present one matters while the servers can still lose the present one, and before an empty key while they can lose
  // the next one.
  pure def before(x: S::World): S::Mark = {
    val now = x.marks.get("a").rev
    if (not(canLose(x, "mark"))) S::NO_MARK else S::markBefore(x.oldMarks.get("a"), if (now > 0) now else x.seqs.get("marks") + 1)
  }
  // A mark that was lost without a word matters until its number is given out again and used up: while the store has yet to give it out, or
  // the present mark has it.
  pure def lost(x: S::World): Set[S::Mark] =
    x.oldMarks.get("a").filter(m => x.losses > 0 and m.st != "missing" and (m.rev > x.seqs.get("marks") or m.rev == x.marks.get("a").rev))
  pure def plainRev(x: S::World, rev: int): int = {
    val now = x.marks.get("a").rev
    val last = x.seqs.get("marks")
    if (rev == 0) 0 else if (rev == now) 2 else if (rev == before(x).rev) 1
      else if (rev == last + 1) (if (now == last) 3 else 4) else OLD
  }
  // A mark that the store refuses changes the record only while that names what it named before the mark. An id that it can name no
  // more is none of these.
  pure def formerId(x: S::World, was: int): int = {
    val r = x.records.get("a")
    if (was == 0 or canComeBack(x) or (was == r.id and not(r.isEnded))) was else -1
  }
  // An owner's act reads its value before the write alone, and there the value of another number only for
  // being missing or not.
  pure def plainOp(x: S::World, op: S::Op): S::Op = {
    val rev = plainRev(x, op.mark.rev)
    val mark = if (op.at != 2) S::NO_MARK
      else if (rev == OLD or (op.mark.st == "missing" and x.marks.get("a").st != "missing")) { ...S::NO_MARK, st: op.mark.st, rev: rev }
      else { ...op.mark, rev: rev }
    // An act that has written a mark notes that it stands, whatever has become of the record meanwhile.
    val isStale = op.isStale and op.verdict != "mark"
    // A write over a value that is gone for good is refused, and leaves nothing behind. Only a mark for an empty key does.
    val isRefused = op.at == 2 and ((rev == OLD and op.verdict != "rest" and (op.verdict != "mark" or op.mark.st != "missing")) or
      not(Set(0, x.complete.get("a").rev).contains(op.complete.rev)))
    if (op.kind == "idle" or isRefused or (isStale and (op.at == 3 or op.verdict == "rest"))) S::IDLE
    else { ...op, isStale: isStale, mark: mark, complete: { ...op.complete, rev: if (op.complete.rev == 0) 0 else 1 },
      gen: 1, was: if (op.verdict == "mark" and op.at == 2 and op.mark.st == "missing") formerId(x, op.was) else 0 }
  }
  pure val VERDICTS: str -> int = Map("" -> 0, "mark" -> 1, "end" -> 2, "over" -> 3, "again" -> 4, "rest" -> 5)
  // An act of the short form comes after none, and most acts that differ have different ranks.
  pure def rank(op: S::Op): int = op.at + 10 * (op.mark.rev + 1) + (if (op.isStale) 100 else 0) + 1000 * VERDICTS.get(op.verdict)
  // Nobody reads the number of an answer that is gone.
  pure def present(a: S::Answer): S::Answer = if (a.st == "missing") S::NO_ANSWER else a
  // Answers of one content are told apart by their order alone.
  pure def plainAnswer(answers: Set[S::Answer], a: S::Answer): S::Answer =
    { ...a, rev: answers.filter(b => b.rev < a.rev and { ...b, rev: a.rev } == a).size() }
  // An older answer counts for something while the owner suspends the agent, and only one to a mark that its record names, or to the open
  // mark of an agent that is away. Beside an agent that runs, any one takes away the question for rest, whatever it says.
  pure def older(x: S::World, r: S::Record, answers: Set[S::Answer]): Set[S::Answer] = {
    val left = if (answers.exists(a => a.st != "missing")) Set({ ...S::NO_ANSWER, st: "waits" }) else Set()
    answers.filter(a => r.st != "running" and a.st != "missing" and S::names(r, a.id) and (r.st == "suspending" or a.id == r.open or canComeBack(x))).union(left)
  }
  // An operator's ends are told apart by their time, and each time by its place in their order.
  // Of the answers on which an agent slept that runs again, only the mark that they are about counts. The record knows it, also once it
  // names another one.
  pure def frozenOn(r: S::Record): S::Answer = {
    val id = if (r.mail.id > 0) r.mail.id else r.roles.id
    if (id == 0 or S::isAtRest(r)) S::NO_ANSWER else { ...S::NO_ANSWER, st: "none", id: id }
  }
  pure def plainRecord(x: S::World, r: S::Record): S::Record = {
    val isKept = r.st == "suspending" or r.st == "suspended"
    // An end that is over is owed again where an answer to its mark turns up, and an agent that then sleeps against its record is started.
    val isStoreRead = canComeBack(x) or not(r.isEnded)
    { ...r, store: if (isStoreRead) r.store else 0, openStore: if (r.open > 0) r.openStore else 0,
      unmarked: if (Set("suspended", "starting", "started").contains(r.st)) r.unmarked else 0,
      mail: if (isKept) present(r.mail) else frozenOn(r), roles: if (isKept) present(r.roles) else S::NO_ANSWER }
  }
  // The owner's reader brings each answer once. Whether it still has to bring one counts beside a record that is at rest, that is about to be
  // saved so, or that comes back so or is so again once its suspend is given up: no look at the mark leads to an answer that comes then.
  pure def unheard(x: S::World): Set[str] = {
    val r = x.records.get("a")
    if (canComeBack(x) or S::isAtRest(r) or (r.st == "suspending" and not(r.drains)) or Set("P", "Q").exists(p => x.ops.get(p).verdict == "rest" and not(x.ops.get(p).isStale)))
      x.news.get("a").filter(key => key != "mark" and S::answerOf(x, "a", key).st != "missing")
    else Set()
  }
  pure def plain(from: S::World): S::World = {
    val r = plainRecord(from, from.records.get("a"))
    val x = { ...from, records: from.records.set("a", r), mail: from.mail.setBy("a", present), roles: from.roles.setBy("a", present) }
    val cut = x.cut.get("a")
    val m = x.marks.get("a")
    val b = before(x)
    val stale = lost(x)
    // The owner's processes are alike, so what they do and know alone gives them their names.
    val doesP = plainOp(x, x.ops.get("P"))
    val doesQ = plainOp(x, x.ops.get("Q"))
    val isTurned = rank(doesQ) < rank(doesP) or (rank(doesQ) == rank(doesP) and x.knows.get("Q") > x.knows.get("P"))
    val ops = if (isTurned) Map("P" -> doesQ, "Q" -> doesP) else Map("P" -> doesP, "Q" -> doesQ)
    // A record that came back can say of an agent that sleeps, or is about to, that it runs.
    val isAtWork = r.st == "running" and not(S::frozen(x, "a")) and not(x.dozing.contains("a"))
    val oldMail = older(x, r, x.oldMail.get("a"))
    val oldRoles = older(x, r, x.oldRoles.get("a"))
    val mails = oldMail.union(Set(x.mail.get("a"), r.mail))
    val roles = oldRoles.union(Set(x.roles.get("a"), r.roles))
    val ids = mails.union(roles).map(a => a.id).union(Set(r.id, r.open, r.found, m.id, b.id)).union(r.debts).union(x.replaced.get("a")).union(stale.map(l => l.id))
      .union(Set("P", "Q").map(t => ops.get(t).id)).union(Set("P", "Q").map(t => ops.get(t).was)).union(Set("P", "Q").map(t => ops.get(t).mark.id))
      .filter(i => i > 0 and i < S::DAMAGED)
    val words = Set(r.word, m.word, b.word).union(stale.map(l => l.word)).union(Set("P", "Q").map(t => ops.get(t).mark.word)).filter(i => i > 0)
    // Of the values that nobody can decode, only the one that is there differs from the others.
    pure def named(id: int): int = if (id < 0) id else if (id >= S::DAMAGED) S::DAMAGED + (if (id == S::DAMAGED + m.rev) 2 else 1) else place(ids, id)
    pure def word(mark: S::Mark): int = place(words, mark.word)
    pure def answer(answers: Set[S::Answer], a: S::Answer): S::Answer = { ...plainAnswer(answers, a), id: place(ids, a.id) }
    { ...x, knows: if (isTurned) x.knows.set("P", x.knows.get("Q")).set("Q", x.knows.get("P")) else x.knows,
      news: S::ready.news.set("a", unheard(x)), todo: S::ready.todo, follows: S::ready.follows, asked: S::ready.asked,
      age: 0, seen: Set(), ended: Set(), owed: x.owed, gap: S::ready.gap, told: if (isAtWork) Set() else x.told, closed: if (isAtWork) Set() else x.closed,
      replaced: x.replaced.setBy("a", old => old.map(id => place(ids, id))),
      strange: x.strange.setBy("a", id => if (id == 0) 0 else 1), strays: x.strays, reported: if (S::awaits(r)) x.reported else Set(),
      lists: S::ready.lists, passed: S::ready.passed, nextSig: S::ready.nextSig, nextId: ids.size(),
      seqs: x.seqs.set("log", S::ready.passed).set("marks", if (m.rev == x.seqs.get("marks")) 2 else 3)
        .set("fanout", mails.size()).set("roles", roles.size()),
      signed: x.signed.setBy("a", sig => if (sig == 0) 0 else 1),
      serial: 2 + words.size(), since: S::ready.since, awake: S::ready.awake,
      // The place in the log counts only for a message that has no copy yet.
      cut: x.cut.set("a", 1), posts: x.posts.map(p => { ...p, n: if (p.c > 0) 0 else p.n, sent: if (p.sent < cut) 0 else 1 }),
      marks: x.marks.set("a", { ...m, id: place(ids, m.id), rev: plainRev(x, m.rev), word: word(m) }),
      oldMarks: x.oldMarks.set("a", (if (b.st == "missing") stale else stale.union(Set(b))).map(l => { ...l, id: place(ids, l.id), rev: plainRev(x, l.rev), word: word(l) })),
      complete: x.complete.setBy("a", c => { ...c, rev: if (c.rev > 0) 1 else 0 }),
      mail: x.mail.setBy("a", a => answer(mails, a)), roles: x.roles.setBy("a", a => answer(roles, a)),
      oldMail: x.oldMail.set("a", oldMail.map(a => answer(mails, a))), oldRoles: x.oldRoles.set("a", oldRoles.map(a => answer(roles, a))),
      records: x.records.set("a", { ...r, id: place(ids, r.id), open: place(ids, r.open), found: named(r.found), debts: r.debts.map(d => place(ids, d)), word: place(words, r.word), mail: answer(mails, r.mail), roles: answer(roles, r.roles) }),
      ops: x.ops.keys().mapBy(t => if (Set("P", "Q").contains(t)) { val op = ops.get(t)
        { ...op, id: place(ids, op.id), was: named(op.was), mark: { ...op.mark, id: place(ids, op.mark.id), word: word(op.mark) } } } else S::IDLE) }
  }
  // suspended_marks_small_form goes through the same steps in the full form, to compare the two.
  pure val WHOLE = "whole"
  action becomes(x: S::World): bool = all { x != S::w, S::w' = if (x.scene == WHOLE) x else plain(x) }

  // It begins with an agent at work, or with one that sleeps, which a search by chance seldom reaches.
  pure val starts: Set[S::World] = Set(S::ready, { ...S::settle(S::suspend(S::ready, "P")), silent: S::ready.silent }).map(x => { ...x, scope: Set("a") })
  action begins(scene: str): bool = {
    nondet start = starts.oneOf()
    S::w' = plain({ ...start, scene: scene })
  }
  action init = begins("small")
  // What a look at the mark can show. An older mark adds nothing where its number would be refused, unless the servers have lost it and
  // give its number out again. But a record that has found a mark notes another one without a write, so there a look can show one from long ago.
  // No id tells its age, so that one takes a new id.
  pure def shows(x: S::World): Set[S::Mark] = lost(x).union(Set(S::NO_MARK, x.marks.get("a"))).union(
    if (x.records.get("a").found > 0) Set({ ...S::NO_MARK, st: "stands", id: x.nextId + 1, gen: 1, rev: OLD }) else Set())
  pure def looks(x: S::World, p: str, seen: S::Mark): S::World = S::advance(S::lookAtMark({ ...x, nextId: x.nextId + 1 }, p, seen), p)
  // A look and the owner's judgement of it are one step: what the key held before is among the older values.
  // A process that starts again has read no identity yet. It then does nothing that one with an older identity cannot.
  action ownerDoes(p: str): bool = all { S::w.ops.get(p).kind == "idle", any {
    { nondet seen = shows(S::w).oneOf()
      becomes(looks(S::w, p, seen)) },
    becomes(S::askStore(S::w, p)),
    becomes(S::advance(S::completes(S::w, p), p)),
    { nondet seen = S::w.oldMail.get("a").union(Set(S::NO_ANSWER, S::w.mail.get("a"))).oneOf()
      becomes(S::through(S::lookAtAnswer(S::w, p, "mail", seen), p)) },
    { nondet seen = S::w.oldRoles.get("a").union(Set(S::NO_ANSWER, S::w.roles.get("a"))).oneOf()
      becomes(S::through(S::lookAtAnswer(S::w, p, "roles", seen), p)) },
    { nondet key = Set("mail", "roles").oneOf()
      becomes(S::through(S::deliver(S::w, p, key), p)) },
    becomes(S::suspend(S::w, p)),
    becomes(S::giveUp(S::w, p)),
    becomes(S::startAgent(S::w, p)),
    becomes(S::seeAgent(S::w, p)),
    becomes(S::compareAgent(S::w, p)),
  } }
  // A claim that breaks nothing ends where it began, since a role that is taken tells no later step more.
  action claims = {
    val after = S::through(S::claim(S::goSilent(S::w, "a"), "a"), "claim")
    all { after.broken != Set(), becomes(after) }
  }
  // What the parts come to once all of them run is looked at in every state, also with an owner whose reader
  // brings no mark.
  action rests = {
    nondet isDeaf = Set(false, true).oneOf()
    val after = S::restsWell({ ...S::w, isDeaf: isDeaf })
    all { after.broken != Set(), becomes(after) }
  }
  action losses = any {
    all { canLose(S::w, "store"), becomes(S::lose(S::w, Set("marks"))) },
    all { canLose(S::w, "mark"), becomes(S::loseQuietly(S::w, "a")) },
    all { canLose(S::w, "damage"), becomes(S::damage(S::w, "a")) },
    { nondet st = Set("running", "suspending").oneOf()
      nondet isDozing = Set(false, true).oneOf()
      all { canLose(S::w, "record"), becomes(S::restoreRecord(S::w, "a", st, isDozing)) } },
  }
  action step = any {
    { nondet t = Set("P", "Q").oneOf()
      any { becomes(S::advance(S::w, t)), becomes(S::drop(S::w, t)), ownerDoes(t) } },
    becomes(S::through(S::look(S::lookAt(S::w, "F", Set("a")), "F", "a"), "F")),
    becomes(S::through(S::judge(S::lookAt(S::w, "R", Set("a")), "a"), "judge")),
    becomes(S::copy(S::through(S::signIn(S::w, "a"), "sign"), "F")),
    becomes(S::handle(S::w, "a")),
    becomes(S::report(S::w, "a")),
    all { S::w.sends < 1, becomes(S::copy(S::publish(S::w, "a"), "F")) },
    claims,
    becomes(S::through(S::operatorEnds(S::w, "a"), "O")),
    becomes(S::expireEnd(S::w, "a")),
    becomes(S::doze(S::w, "a")),
    rests,
    losses,
  }

  val holdsAtEachStep = S::w.broken == Set()
  // The same, for the planted faults that break it in a scripted run. The whole search does not run those again.
  val holdsInEachRun = holdsAtEachStep
  // One process has opened the only mark of a suspend and has not written it yet, and the other one has given that suspend up.
  observation givenUpBeforeItsMark = S::w.records.get("a").st == "running" and
    Set("P", "Q").exists(p => S::w.ops.get(p).at == 2 and S::w.ops.get(p).verdict == "mark" and S::w.ops.get(p).id == S::w.records.get("a").id)
  // Both are about to write the same mark again after a loss.
  observation bothWriteOneRepair = S::w.records.get("a").open > 0 and Set("suspended", "starting").contains(S::w.records.get("a").st) and
    Set("P", "Q").forall(p => S::w.ops.get(p).at == 2 and S::w.ops.get(p).verdict == "mark")
  // A mark is about to go over an operator's end that nobody has saved, on a number that the servers have given out twice.
  observation endAboutToBeLostUnsaved = Set("P", "Q").exists(p => S::w.ops.get(p).verdict == "mark" and S::w.ops.get(p).at == 2 and
    S::isOnAnotherValue(S::w, S::w.ops.get(p)) and S::isUnsaved(S::w, "a"))
  observation asleepAgainstItsRecord = S::frozen(S::w, "a") and S::isAtRest(S::w.records.get("a"))
  observation frozenAfterTheLoss = S::w.losses > 0 and S::w.records.get("a").st == "suspended" and S::w.marks.get("a").st == "stands"
}

// Each of the four instances below lets one kind of loss happen, and has every other step. An order has one loss at most, so the four go
// together through the orders of suspended_marks_small.

// The store of marks is lost.
module suspended_marks_small_store {
  import suspended_marks as S from "./suspended_marks"
  import suspended_marks_small as small

  action init = small::begins("store")
  action step = small::step
  val holdsAtEachStep = small::holdsAtEachStep
  observation lossHappens = S::w.losses > 0
  observation bothWriteOneRepair = small::bothWriteOneRepair
}

// The servers lose the last mark without a word.
module suspended_marks_small_mark {
  import suspended_marks as S from "./suspended_marks"
  import suspended_marks_small as small

  action init = small::begins("mark")
  action step = small::step
  val holdsAtEachStep = small::holdsAtEachStep
  observation lossHappens = S::w.losses > 0
  observation endAboutToBeLostUnsaved = small::endAboutToBeLostUnsaved
}

// Nobody can decode the mark any more.
module suspended_marks_small_damage {
  import suspended_marks as S from "./suspended_marks"
  import suspended_marks_small as small

  action init = small::begins("damage")
  action step = small::step
  val holdsAtEachStep = small::holdsAtEachStep
  observation lossHappens = S::w.losses > 0
}

// A record of the owner comes back from before the suspend.
module suspended_marks_small_record {
  import suspended_marks as S from "./suspended_marks"
  import suspended_marks_small as small

  action init = small::begins("record")
  action step = small::step
  val holdsAtEachStep = small::holdsAtEachStep
  observation lossHappens = S::w.losses > 0
}

// The search takes the short form for the full one. Here the steps of the small instance go through the full form, and each state is compared
// with its short form.
module suspended_marks_small_form {
  import suspended_marks as S from "./suspended_marks"
  import suspended_marks_small as small

  pure def looksAt(x: S::World, p: str, key: str): S::World = S::advance(S::ownerLook(x, p, key), p)
  pure def writes(x: S::World, p: str): S::World = S::advance(S::advance(looksAt(x, p, "mark"), p), p)
  pure def answers(x: S::World): S::World = S::through(S::look(S::lookAt(x, "F", Set("a")), "F", "a"), "F")
  pure val marked: S::World = writes(S::suspend({ ...S::ready, scope: Set("a"), scene: small::WHOLE }, "P"), "P")
  // P has seen the owner's end, and is about to save that the agent is at rest. The servers have lost that end, and fan-out answers the mark
  // that stands again. Q has ended it once more. Once that end goes by its age and P saves, only the owner's reader leads to the answer.
  pure val answerIsLeft: S::World = {
    val x = S::loseQuietly(looksAt(writes(S::giveUp(marked, "P"), "P"), "P", "mark"), "a")
    val end = x.oldMarks.get("a").fold(S::NO_MARK, (last, m) => if (m.st == "ended") m else last)
    S::advance(answers(S::advance(S::lookAtMark(looksAt(x, "Q", "mark"), "P", end), "P")), "Q")
  }
  // The owner's end is over and has gone by its age, and fan-out's answer to the mark is left. The owner owes that end again once it looks.
  pure val endIsOwedAgain: S::World = S::expireEnd(writes(S::giveUp(answers(marked), "P"), "P"), "a")
  // An operator then ends that suspend. That end names no mark, and the owner has answered it. The role service has no answer. Once the
  // servers lose the owner's answer, the operator's end shows again.
  pure val endNamesNoMark: S::World = writes(S::through(S::operatorEnds(endIsOwedAgain, "a"), "O"), "P")
  // The search by chance also begins at these three, which it seldom reaches by itself.
  action init = {
    nondet start = small::starts.union(Set(answerIsLeft, endIsOwedAgain, endNamesNoMark)).oneOf()
    S::w' = { ...start, scene: small::WHOLE }
  }
  action step = small::step

  // Once every part runs, both break the same properties, with a reader of the owner that works and with one that stands still. So does a
  // claim of the role.
  pure def ends(x: S::World, isDeaf: bool): Set[str] = S::restsWell({ ...x, isDeaf: isDeaf }).broken
  pure def claimed(x: S::World): Set[str] = S::through(S::claim(S::goSilent(x, "a"), "a"), "claim").broken
  val endsAlike = {
    val short = small::plain(S::w)
    Set(false, true).forall(isDeaf => ends(S::w, isDeaf) == ends(short, isDeaf)) and claimed(S::w) == claimed(short)
  }

  // What each step of the small instance leads to, with each of its choices.
  pure def nexts(x: S::World): Set[(str, S::World)] = Set(("P goes on", S::advance(x, "P")), ("Q goes on", S::advance(x, "Q")),
      ("P stops", S::drop(x, "P")), ("Q stops", S::drop(x, "Q")),
      ("fan-out looks", S::through(S::look(S::lookAt(x, "F", Set("a")), "F", "a"), "F")),
      ("the role service looks", S::through(S::judge(S::lookAt(x, "R", Set("a")), "a"), "judge")),
      ("signs in", S::copy(S::through(S::signIn(x, "a"), "sign"), "F")), ("handles", S::handle(x, "a")), ("reports", S::report(x, "a")),
      ("the operator ends it", S::through(S::operatorEnds(x, "a"), "O")), ("the end goes", S::expireEnd(x, "a")), ("sleeps", S::doze(x, "a")))
    .union(Set("P", "Q").filter(p => x.ops.get(p).kind == "idle").map(p => begun(x, p)).flatten())
    .union(if (x.sends < 1) Set(("a message comes", S::copy(S::publish(x, "a"), "F"))) else Set())
    .union(if (small::canLose(x, "store")) Set(("the store is lost", S::lose(x, Set("marks")))) else Set())
    .union(if (small::canLose(x, "mark")) Set(("the mark is lost", S::loseQuietly(x, "a"))) else Set())
    .union(if (small::canLose(x, "damage")) Set(("the mark is damaged", S::damage(x, "a"))) else Set())
    .union(if (small::canLose(x, "record")) tuples(Set("running", "suspending"), Set(false, true)).map(((st, isDozing)) =>
      ("the record is lost", S::restoreRecord(x, "a", st, isDozing))) else Set())
  pure def begun(x: S::World, p: str): Set[(str, S::World)] =
    Set(("asks the store", S::askStore(x, p)), ("completes", S::advance(S::completes(x, p), p)), ("suspends", S::suspend(x, p)),
      ("gives up", S::giveUp(x, p)), ("starts the agent", S::startAgent(x, p)), ("sees the agent", S::seeAgent(x, p)),
      ("compares the agent", S::compareAgent(x, p)))
    .union(small::shows(x).map(seen => ("looks at the mark", small::looks(x, p, seen))))
    .union(x.oldMail.get("a").union(Set(S::NO_ANSWER, x.mail.get("a"))).map(seen => ("looks at the mail", S::through(S::lookAtAnswer(x, p, "mail", seen), p))))
    .union(x.oldRoles.get("a").union(Set(S::NO_ANSWER, x.roles.get("a"))).map(seen => ("looks at the roles", S::through(S::lookAtAnswer(x, p, "roles", seen), p))))
    .union(Set("mail", "roles").map(key => ("hears of an answer", S::through(S::deliver(x, p, key), p))))
  // The full form once each process has ended an act that comes to nothing, which the short form does not hold.
  pure def cleared(x: S::World): S::World =
    Set("P", "Q").fold(x, (y, p) => if (small::plainOp(y, y.ops.get(p)) == S::IDLE) S::drop(y, p) else y)
  // The same state with the names of the owner's processes changed.
  pure def turned(x: S::World): S::World = { ...x, ops: x.ops.set("P", x.ops.get("Q")).set("Q", x.ops.get("P")),
    knows: x.knows.set("P", x.knows.get("Q")).set("Q", x.knows.get("P")) }
  // The steps from one form that no step from the other one matches. What changes nothing in the short form needs no match. A step that the
  // short form lacks could hide a fault, and one that it adds could only show a fault that is none.
  pure def unmatched(x: S::World, y: S::World): Set[str] = {
    val known = nexts(y).union(nexts(cleared(y))).map(n => small::plain(n._2)).union(Set(small::plain(x)))
      .map(z => Set(z, turned(z))).flatten()
    nexts(x).filter(n => not(known.contains(small::plain(n._2)))).map(n => n._1)
  }
  val lacksNoStep = unmatched(S::w, small::plain(S::w)) == Set()
  val addsNoStep = unmatched(small::plain(S::w), S::w) == Set()
}
