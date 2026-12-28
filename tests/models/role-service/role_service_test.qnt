// -*- mode: Bluespec; -*-
/// Orders of events that are too long for the simulator to meet by chance. Each run ends with the
/// property that the planted faults on it break, and each step before that can also be taken with
/// one of those faults.
module role_service_test {
  import role_service(BUDGETS = Set()).* from "./role_service"

  pure val MAIL = "from a session"

  /// Something is done with the one act that fits, and nothing if none does.
  action nextOf(who: str): bool =
    val mine = acts.filter(a => a.of == who)
    if (mine == Set()) settle(now, "nothing") else nextWrite(mine.getOnlyElement())
  action crashOf(who: str): bool =
    val mine = acts.filter(a => a.of == who)
    if (mine == Set()) settle(now, "nothing") else crash(mine.getOnlyElement())
  action does(what: str): bool = nextWrite(acts.filter(a => a.todo[0] == what).getOnlyElement())
  action softClaim(s: str): bool = claim(s, false, false, false)

  run holds = begin({ messages: Set(MAIL), sends: 2, holders: 3, suspends: 1, losses: 1 }).then(softClaim("a")).then(does(LEASE))
  run told = holds.then(suspend("a")).then(keepKey("a")).then(nextOf("a"))
    .then(if (runs("a")) nextOf("a") else settle(now, "nothing"))
    .expect(now.suspended.get("a").kept)

  run softClaimAfterALossTest =
    told.then(lose("leases")).then(softClaim("b")).then(nextOf("b")).expect(noSuspendedRoleLost)

  run passAfterALossTest =
    told.then(lose("leases")).then(dropKey).then(softClaim("b")).then(nextOf("b")).expect(noSuspendedRoleLost)

  /// A message that the session was not told of ends after the loss, and its gap makes a new lease.
  run gapAfterALossTest =
    told.then(send(MAIL, false, false)).then(does(STORED)).then(lose("leases"))
      .then(expire(MAIL)).then(does(ENDED)).then(does(GAP)).then(does(DELETE))
      .then(softClaim("b")).then(nextOf("b")).expect(noSuspendedRoleLost)

  /// The owner ends the mark, and the session has not shown its presence again.
  run softClaimJustAfterTheMarkTest =
    told.then(resume("a")).then(resume("a")).then(claim("b", false, true, false)).then(nextOf("b")).expect(noSuspendedRoleLost)

  /// The replica of a hard claim dies after its first write, and a soft claim follows.
  run crashOfAHardClaimTest =
    told.then(lose("leases")).then(claim("b", true, false, false)).then(nextOf("b")).then(crashOf("b"))
      .then(softClaim("b")).then(nextOf("b")).expect(noSuspendedRoleLost)

  /// The session takes back the role that it handed back. That claim is judged before its owner hears
  /// that none waits, and written after it.
  run ownClaimUnderWayTest =
    holds.then(handBack).then(suspend("a")).then(keepKey("a")).then(does(KEY)).then(softClaim("a"))
      .then(does(ANSWER)).expect(now.suspended.get("a").kept)
      .then(does(LEASE)).then(nextOf("a")).then(lose("leases"))
      .then(softClaim("b")).then(nextOf("b")).expect(noSuspendedRoleLost)

  run releaseOfAMarkedSessionTest =
    holds.then(suspend("a")).then(keepKey("a")).then(does(KEY)).then(crashOf("a"))
      .then(release("a")).then(nextOf("a")).then(lose("leases")).expect(noAgentShutOut)

  /// The end of a first copy is slow. The holder confirms that copy meanwhile, and the sender, who had
  /// no answer, sends the message again.
  run slowEndOfAnOldCopyTest =
    holds.then(send(MAIL, false, false)).then(crashOf(MAIL)).then(expire(MAIL))
      .then(receipt(MAIL, false)).then(does(CONFIRM))
      .then(send(MAIL, false, false)).then(does(STORED))
      .then(does(ENDED)).then(does(GAP)).then(does(DELETE)).expect(noMessageEndsUntold)
}
