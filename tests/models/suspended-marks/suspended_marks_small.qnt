// -*- mode: Bluespec; -*-
/// The instance that is searched whole: session a, two suspends, both processes of its owner, one
/// message and one loss of the store of marks. The owner's processes can pause between any two of their
/// steps. Q takes over from P within any act of P, and from then on P only goes on with that act. Fan-out,
/// the role service, a sign-in and a full reading of the owner act in one step each. So does a soft claim,
/// which finds the agent silent at every state.
module suspended_marks_small {
  import suspended_marks as S from "./suspended_marks"

  // One state stands for all that differ only in what no later step tells apart. A step compares a
  // revision only with the present one, and an id with that of the record or of a mark that stands. So
  // OLD stands for every revision and id that no key and no record will have again.
  pure val OLD = -1
  // The act writes nothing any more: its condition is gone for good.
  pure def isSpent(x: S::World, op: S::Op): bool = {
    val isOld = op.mark.rev != x.marks.get("a").rev
    val r = x.records.get("a")
    if (op.kind == "end") op.at > 1 and isOld
    else if (op.kind == "mark") op.at == 3 and isOld
    else if (op.kind == "recover") (op.at == 3 and isOld) or (op.at == 4 and op.complete.rev != x.complete.get("a").rev)
    else op.kind == "freeze" and (r.st != "suspending" or r.id != op.id)
  }
  pure def plainOp(x: S::World, op: S::Op): S::Op =
    if (isSpent(x, op)) S::IDLE
    else {
      val isOld = op.mark.rev != x.marks.get("a").rev
      val writes = op.kind == "mark" and op.at == 3
      val rev = if (isOld) OLD else if (op.mark.rev > 0) 1 else 0
      val mark = if (op.at == 1 or op.at == 4) S::NO_MARK
        else if (writes or (isOld and op.kind == "recover")) { ...S::NO_MARK, rev: rev } else { ...op.mark, rev: rev }
      { ...op, mark: mark, id: if (op.at == 4) 0 else op.id,
        complete: { store: 0, rev: if (op.kind != "recover") 0 else if (op.complete.rev != x.complete.get("a").rev) OLD
          else if (op.complete.rev > 0) 1 else 0 } }
    }
  // What a view of the owner says about an earlier mark than that of the record tells no step more.
  pure def plainView(r: S::Record, v: S::View): S::View = {
    val nothing = { ...S::NO_ANSWER, id: OLD }
    pure def ofAnswer(seen: S::Answer, frozenOn: S::Answer): S::Answer =
      if (if (r.st == "suspended") seen == frozenOn else r.st == "suspending" and r.id > 0 and seen.id == r.id) seen else nothing
    { known: v.known, mark: { ...S::NO_MARK, st: v.mark.st, id: if (r.id > 0 and v.mark.id == r.id) r.id else OLD },
      mail: ofAnswer(v.mail, r.mail), roles: ofAnswer(v.roles, r.roles) }
  }
  // Answers of one content are told apart by their order alone.
  pure def plainAnswer(answers: Set[S::Answer], a: S::Answer): S::Answer =
    { ...a, rev: answers.filter(b => b.rev < a.rev and { ...b, rev: a.rev } == a).size() }
  pure def plain(x: S::World): S::World = {
    val cut = x.cut.get("a")
    val m = x.marks.get("a")
    val c = x.complete.get("a")
    val old = x.records.get("a")
    val r = { ...old, id: if (Set("suspending", "suspended").contains(old.st)) old.id else 0,
      mail: if (old.st == "suspended") old.mail else S::NO_ANSWER, roles: if (old.st == "suspended") old.roles else S::NO_ANSWER }
    val views = S::OWNERS.mapBy(o => if (o == x.scene) plainView(r, x.views.get(o)) else S::NO_VIEW)
    val ops = Set("P", "Q").mapBy(t => plainOp({ ...x, records: x.records.set("a", r) }, x.ops.get(t)))
    val mails = Set(x.mail.get("a"), r.mail).union(Set("P", "Q").map(t => ops.get(t).answer)).union(Set("P", "Q").map(o => views.get(o).mail))
    val roles = Set(x.roles.get("a"), r.roles).union(Set("P", "Q").map(t => ops.get(t).roles)).union(Set("P", "Q").map(o => views.get(o).roles))
    { ...x,
      news: S::ready.news, todo: S::ready.todo, follows: S::ready.follows, asked: S::ready.asked,
      age: 0, seen: Set(), used: Set(), owed: Set(), gap: S::ready.gap,
      lists: S::ready.lists, passed: S::ready.passed, nextSig: S::ready.nextSig,
      seqs: x.seqs.set("log", S::ready.passed).set("marks", 1).set("fanout", mails.size()).set("roles", roles.size()),
      signed: x.signed.setBy("a", sig => if (sig == 0) 0 else 1),
      serial: 2, since: S::ready.since, awake: S::ready.awake,
      cut: x.cut.set("a", 1), posts: x.posts.map(p => { ...p, sent: if (p.sent < cut) 0 else 1 }),
      marks: x.marks.set("a", { ...m, id: if (m.st == "stands") m.id else 0, rev: if (m.rev > 0) 1 else 0 }),
      complete: x.complete.set("a", { ...c, rev: if (c.rev > 0) 1 else 0 }),
      mail: x.mail.setBy("a", a => plainAnswer(mails, a)), roles: x.roles.setBy("a", a => plainAnswer(roles, a)),
      records: x.records.set("a", { ...r, mail: plainAnswer(mails, r.mail), roles: plainAnswer(roles, r.roles) }),
      views: views.keys().mapBy(o => { ...views.get(o), mail: plainAnswer(mails, views.get(o).mail), roles: plainAnswer(roles, views.get(o).roles) }),
      ops: x.ops.keys().mapBy(t => if (Set("P", "Q").contains(t))
        { ...ops.get(t), answer: plainAnswer(mails, ops.get(t).answer), roles: plainAnswer(roles, ops.get(t).roles) } else S::IDLE) }
  }
  action becomes(x: S::World): bool = all { x != S::w, S::w' = plain(x) }

  action init = S::w' = plain({ ...S::ready, scope: Set("a"), scene: "P" })
  // The scene is the owner's process that begins new acts.
  // From an idle P there is no takeover: Q could do nothing that P cannot.
  action takesOver = all { S::w.scene == "P", S::w.ops.get("P").kind != "idle",
    becomes({ ...S::w, scene: "Q", views: S::OWNERS.mapBy(_ => S::NO_VIEW) }) }
  action ownerDoes(p: str): bool = any {
    becomes(S::through(S::readAll(S::w, p), p)),
    all { S::w.nextId < 2, becomes(S::suspend(S::w, p)) },
    all { S::w.nextId < 3, becomes(S::mark(S::w, p)) },
    becomes(S::giveUp(S::w, p)),
    becomes(S::freeze(S::w, p)),
    becomes(S::wake(S::w, p)),
    becomes(S::startAgent(S::w, p)),
    becomes(S::seeAgent(S::w, p)),
    becomes(S::endMark(S::w, p)),
    all { S::w.nextId < 3, becomes(S::recover(S::w, p)) },
  }
  // A claim that breaks nothing ends where it began, since a role that is taken tells no later step more.
  action claims = {
    val after = S::through(S::claim(S::goSilent(S::w, "a"), "a"), "claim")
    all { after.broken != Set(), becomes(after) }
  }
  action step = any {
    { nondet t = Set("P", "Q").oneOf()
      becomes(S::advance(S::w, t)) },
    ownerDoes(S::w.scene),
    takesOver,
    becomes(S::through(S::look(S::lookAt(S::w, "F", Set("a")), "F", "a"), "F")),
    becomes(S::through(S::judge(S::lookAt(S::w, "R", Set("a")), "a"), "judge")),
    becomes(S::copy(S::through(S::signIn(S::w, "a"), "sign"), "F")),
    becomes(S::handle(S::w, "a")),
    all { S::w.sends < 1, becomes(S::copy(S::publish(S::w, "a"), "F")) },
    claims,
    all { S::w.losses < 1, becomes(S::lose(S::w, Set("marks"))) },
  }

  val holdsAtEachStep = S::w.broken == Set()
  observation frozenTwice = S::w.nextId > 1 and S::w.records.get("a").st == "suspended"
  observation frozenAfterTheLoss = S::w.losses > 0 and S::w.records.get("a").st == "suspended" and S::w.marks.get("a").st == "stands"
}
