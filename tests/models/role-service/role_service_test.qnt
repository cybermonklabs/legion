// -*- mode: Bluespec; -*-
/// Orders of events that are too long for the simulator to meet by chance. Each run checks the property
/// that the planted faults on it break, and each step before that check can also be taken with one of
/// those faults. A run of a message plays the order of an engine test to its end, which README.md names.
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
  action doesIf(what: str): bool =
    val mine = acts.filter(a => a.todo[0] == what)
    if (mine == Set()) settle(now, "nothing") else nextWrite(mine.getOnlyElement())
  /// Of two acts that are the same, one does its next write.
  action twinDoes(what: str): bool = nextWrite(acts.filter(a => a.todo[0] == what and a.twin).getOnlyElement())
  action softClaim(s: str): bool = claim(s, false, false, false)
  def message: Message = now.mail.get(MAIL)

  run holds = begin({ messages: Set(MAIL), sends: 2, holders: 3, suspends: 1, losses: 1 }).then(softClaim("a")).then(does(LEASE))
  run told = holds.then(suspend("a")).then(keepKey("a")).then(nextOf("a"))
    .then(if (runs("a")) nextOf("a") else settle(now, "nothing"))
    .expect(now.suspended.get("a").kept)

  run softClaimAfterALossTest =
    told.then(lose("leases")).then(softClaim("b")).then(nextOf("b")).expect(noSuspendedRoleLost)

  run passAfterALossTest =
    told.then(lose("leases")).then(dropKey(false)).then(softClaim("b")).then(nextOf("b")).expect(noSuspendedRoleLost)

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

  /// A copy of the message is stored, and its outcome recorded.
  run stored = holds.then(send(MAIL, false, false)).then(does(STORED))

  /// The pass decides that the first copy expired, tells the sender, notes the gap, and is slow to
  /// delete the copy. A receipt of that copy finishes the same end. The outcome goes by its age, the
  /// sender sends the message again, and then the slow delete names the first copy.
  run slowEndOfAnOldCopyTest =
    stored.then(expire(MAIL)).then(does(NOTICE)).then(does(GAP))
      .then(receipt(MAIL, false)).then(does(DECIDE)).then(does(NOTICE)).then(does(GAP)).then(twinDoes(DELETE))
      .then(age(MAIL)).then(send(MAIL, false, false)).then(does(STORED))
      .then(does(DELETE)).expect(noMessageEndsUntold)

  /// A send stores its copy and stops before it records its outcome. The sender sends again, and the
  /// holder confirms the copy before the repeat stores it again. The copy that is stored again goes with
  /// no second end: the pass and the repeat each only delete it.
  run storedAgainAfterItsReceiptTest =
    holds.then(send(MAIL, false, false)).then(crashOf(MAIL))
      .then(send(MAIL, false, false)).then(receipt(MAIL, false)).then(does(DECIDE)).then(does(DELETE))
      .then(does(COPY)).then(expire(MAIL)).then(doesIf(NOTICE)).expect(theFirstEndDecides)
      .then(does(STORED)).then(twinDoes(DELETE)).then(does(DELETE))
      .expect(not(message.copy) and message.stored == 2 and message.received == 1 and message.told == NO_END)

  /// A receipt decides that its copy was confirmed and stops before it deletes the copy. The pass finishes
  /// that end, before the outcome goes by its age: the sender hears of no expiry.
  run receiptLeftUndoneTest =
    stored.then(receipt(MAIL, false)).then(does(DECIDE)).then(crashOf(MAIL))
      .then(expire(MAIL)).then(nextOf(MAIL)).then(age(MAIL))
      .expect(noMessageEndsUntold)
      .expect(message.received == 1 and message.told == NO_END and now.lease.kind == "held")

  /// A refusal decides its end and stops before it tells the sender. The pass finishes that end: the
  /// sender hears once that the holder refused the message, and of no expiry.
  run refusalLeftUndoneTest =
    stored.then(refusal(MAIL, false)).then(crashOf(MAIL)).then(expire(MAIL)).then(nextOf(MAIL)).then(nextOf(MAIL))
      .expect(noMessageEndsUntold)
      .expect(message.told == "recipient_refused" and not(message.copy))

  /// A receipt of the first copy waits while the pass ends that copy, the outcome goes by its age, and
  /// the message is sent again. The late receipt decides nothing for the second copy, and the pass tells
  /// the sender that the second one expired.
  run lateReceiptOfAnOldCopyTest =
    stored.then(receipt(MAIL, false)).then(expire(MAIL)).then(does(NOTICE)).then(does(GAP)).then(does(DELETE))
      .then(age(MAIL)).then(send(MAIL, false, false)).then(does(STORED))
      .then(does(DECIDE)).then(doesIf(DELETE)).then(expire(MAIL)).then(nextOf(MAIL)).then(nextOf(MAIL)).then(nextOf(MAIL))
      .expect(noMessageEndsUntold)
      .expect(message.stored == 2 and message.told == "expired")

  /// The receipt of a copy lands while the pass ends it, so the pass decides after the receipt. The
  /// receipt decides: the sender hears of no expiry, the lease notes no gap, and the copy ends once.
  run receiptWhileThePassEndsItsCopyTest =
    stored.then(receipt(MAIL, false)).then(does(DECIDE)).then(expire(MAIL)).expect(theFirstEndDecides)
      .then(twinDoes(DELETE)).then(does(DELETE))
      .expect(message.received == 1 and message.told == NO_END and now.lease.kind == "held" and not(message.copy))

  def notice: Message = now.mail.get(DAEMONS)
  /// The daemon's message is stored for a, and a confirms it.
  run readByA =
    begin({ messages: Set(DAEMONS), sends: 3, holders: 4, suspends: 0, losses: 0 }).then(softClaim("a")).then(does(LEASE))
      .then(send(DAEMONS, false, false)).then(does(STORED))
      .then(receipt(DAEMONS, false)).then(does(DECIDE)).then(does(DELETE))
      .expect(notice.readBy == "a" and notice.received == 1)

  /// a hands the role back and claims it again, under a new epoch. The repeat stores nothing, since a
  /// confirmed a copy.
  run renewedForItsReaderTest =
    readByA.then(handBack).then(softClaim("a")).then(does(LEASE))
      .then(send(DAEMONS, false, false)).then(doesIf(COPY)).then(doesIf(STORED))
      .then(receipt(DAEMONS, false)).then(doesIf(DECIDE)).expect(noSecondCopyForAReader)
      .expect(notice.stored == 1 and notice.readers == Set())

  /// a releases the role and b claims it. The repeat stores one new copy, which b confirms. b releases the
  /// role, a claims it again, and the repeat stores nothing, since a confirmed a copy before.
  run renewedForAnEarlierReaderTest =
    readByA.then(release("a")).then(softClaim("b")).then(does(LEASE))
      .then(send(DAEMONS, false, false)).then(does(COPY)).then(does(STORED))
      .then(receipt(DAEMONS, false)).then(does(DECIDE)).then(does(DELETE))
      .expect(notice.stored == 2 and notice.readBy == "b" and notice.readers == Set("a") and notice.anewFor == "b")
      .then(release("b")).then(softClaim("a")).then(does(LEASE))
      .then(send(DAEMONS, false, false)).then(doesIf(COPY)).then(doesIf(STORED))
      .then(receipt(DAEMONS, false)).then(doesIf(DECIDE)).expect(noSecondCopyForAReader)
      .expect(notice.stored == 2 and notice.readers == Set("a"))

  /// The repeat for b names a new copy and stops before it stores it. b releases the role and a claims it
  /// again: the repeat hears the first answer and stores nothing. a releases the role, b claims it, and
  /// the repeat stores the new copy for b.
  run firstAnswerWhileItsReaderHoldsTheRoleTest =
    readByA.then(release("a")).then(softClaim("b")).then(does(LEASE))
      .then(send(DAEMONS, false, false)).then(crashOf(DAEMONS))
      .then(release("b")).then(softClaim("a")).then(does(LEASE))
      .then(send(DAEMONS, false, false)).then(doesIf(STORED))
      .then(receipt(DAEMONS, false)).then(doesIf(DECIDE)).expect(noSecondCopyForAReader)
      .expect(not(notice.copy) and notice.stored == 1 and notice.outcome == "none" and notice.readers == Set("a"))
      .then(release("a")).then(softClaim("b")).then(does(LEASE))
      .then(send(DAEMONS, false, false)).then(does(STORED))
      .expect(notice.copy and notice.stored == 2 and notice.outcome == "stored" and notice.anewFor == "b")
}
