// -*- mode: Bluespec; -*-
/// Orders of steps that chance seldom meets. Each run ends with the property that the planted fault on it breaks, and each
/// step before that can be taken with the fault too.
module role_move_test {
  import role_move(SETTINGS = Set()).* from "./role_move"

  pure val PLAIN: Setting = {
    name: "", serves: LISTENER, holder: "a", client: "new", mail: ["m1"], messages: Set("m2"), sessions: Set("b"),
    acts: Set("send", "claim", "release", "end"), begins: 2, moves: 2, loses: Set(),
  }
  pure val LOSING: Setting = { ...PLAIN, loses: Set("roles") }
  pure val APART: Setting = { ...PLAIN, serves: BOTH, mail: ["m1", "m2"], sessions: Set("b", "c") }

  action rest: bool = become(now, acts, movers)
  /// Where the rules refuse a step, the run goes on without it.
  action ifItCan(a: bool): bool = any { rest, a }

  /// A step of one of these movers. It copies ahead whatever it finds before it stops the group.
  action goesOnce(those: Set[Mover]): bool = {
    nondet p = those.oneOf()
    if (p.at != "copy ahead" or p.carries != NONE) moverStep(p)
    else if (toCopy(p) != Set()) copyMail(p)
    else if (differs(p) and now.holder.get(p.leaves).who != NOBODY) readHolder(p)
    else stop(p)
  }
  def latest: Set[Mover] = movers.filter(p => movers.forall(q => q.number <= p.number))

  /// The mover that does not stand still goes on until it comes to a step, or until it has opened a side.
  pure val OPENED = "it has opened a side"
  def hasCome(still: str, at: str): bool = movers.forall(p => Set(still, at).contains(p.at))
  run until(still: str, at: str): bool =
    30.reps(_ => if (hasCome(still, at)) rest else goesOnce(movers.filter(p => p.at != still))).then(all { hasCome(still, at), rest })
  /// The mover that stood still goes on as far as it can.
  run wakes(steps: int): bool = steps.reps(_ => ifItCan(goesOnce(movers)))

  action begins_(kind: str, who: str, side: str): bool = beginRole(kind, who, side, roleCutoff(side))
  action writes(who: str): bool = { nondet a = acts.filter(a => a.of == who).oneOf() writeRole(a) }
  action looks(who: str): bool = { nondet a = acts.filter(a => a.of == who).oneOf() look(a) }
  action givesLast: bool = give(LISTENER, now.box.get(LISTENER).length() - 1)
  run does(kind: str, who: str, side: str): bool = begins_(kind, who, side).then(writes(who)).then(looks(who))

  /// The first mover stands still before it empties the mailbox, and a second one opens the service meanwhile.
  run slowEmptyingTest =
    begin(PLAIN).then(beginMove).then(until("", "empty")).then(beginMove).then(4.reps(_ => goesOnce(latest)))
      .then(until("empty", OPENED)).then(wakes(1)).expect(noMessageIsLost)

  /// The same, but the first mover stands still before its first cutoff.
  run slowCutoffTest =
    begin(PLAIN).then(beginMove).then(beginMove).then(goesOnce(latest)).then(until("cut off the mail there", OPENED))
      .then(wakes(4)).expect(noMessageIsLost)

  /// A send stands still from before the move until the mover has copied what is new.
  run slowSendTest =
    begin(PLAIN).then(beginSend("m2", LISTENER)).then(beginMove).then(until("", "cut off the mail here"))
      .then({ nondet a = acts.oneOf() writeSend(a, true) }).then(until("", OPENED)).expect(noMessageIsLost)

  /// A claim at the listener stands still over the whole move, and writes then.
  run slowClaimTest =
    begin(PLAIN).then(begins_("claim", "b", LISTENER)).then(beginMove).then(until("", OPENED))
      .then(writes("b")).then(ifItCan(looks("b"))).expect(oneHolder)

  /// The same, and the cutoff that would tell of it is lost.
  run slowClaimAfterALossTest =
    begin(LOSING).then(begins_("claim", "b", LISTENER)).then(beginMove).then(until("", OPENED)).then(lose("roles", LISTENER))
      .then(writes("b")).then(ifItCan(looks("b"))).expect(oneHolder)

  /// A mover begins, and stands still in the stop before its cutoff of the holders. The stop is given up.
  run stopsAndStands = beginMove.then(until("cut off the roles here", "cut off the roles here")).then(giveUp)
  /// The last mover goes on until the service is open, whoever stands still.
  run opensTheService = 40.reps(_ => if (now.note.side == SERVICE) rest else goesOnce(latest))

  /// A second mover opens the service, and its cutoff at the listener is lost. Then the first one goes on.
  run slowMoverAfterALossTest =
    begin(LOSING).then(stopsAndStands).then(beginMove).then(opensTheService).then(lose("roles", LISTENER)).then(wakes(12))
      .then(does("claim", "b", SERVICE)).then(ifItCan(giveDone(0))).expect(noMessageAtAFormerHolder)

  /// The same with two that stand still. The first one leaves an empty cutoff behind, which the second one finds.
  run foreignEmptyCutoffTest =
    begin({ ...LOSING, moves: 3 }).then(stopsAndStands).then(stopsAndStands).then(beginMove).then(opensTheService)
      .then(lose("roles", LISTENER)).then(12.reps(_ => ifItCan(goesOnce(movers.filter(p => movers.forall(q => p.number <= q.number))))))
      .then(12.reps(_ => ifItCan(goesOnce(latest))))
      .then(does("claim", "b", SERVICE)).then(ifItCan(giveDone(0))).expect(noMessageAtAFormerHolder)

  /// The first mover stands still with the holder that it has read. The holder releases its role before a second move.
  run slowCopyOfTheHolderTest =
    begin({ ...PLAIN, mail: [] }).then(beginMove).then(until("", "copy ahead")).then(goesOnce(movers)).then(does("release", "a", LISTENER))
      .then(beginMove).then(until("copy ahead", "look")).then(goesOnce(latest)).then(goesOnce(latest))
      .then(goesOnce(latest)).then(until("copy ahead", OPENED)).then(wakes(1)).expect(oneHolder)

  /// After a way back a new message comes while an older one still waits in the lane.
  run newMessageAfterAWayBackTest =
    begin({ ...PLAIN, serves: SERVICE }).then(beginMove).then(until("", OPENED)).then(beginSend("m2", LISTENER))
      .then({ nondet a = acts.oneOf() writeSend(a, true) }).then(ifItCan(give(LISTENER, 1))).then(forward)
      .then(ifItCan(givesLast)).expect(noMessageComesLate)

  /// On a way back a message ends at the service after it was copied, and the holder reads the next one there.
  run endAfterTheCopyTest =
    begin({ ...PLAIN, serves: SERVICE, mail: ["m1", "m2"] }).then(beginMove).then(until("", "copy ahead"))
      .then(goesOnce(movers)).then(goesOnce(movers)).then(endAtService(0)).then(give(SERVICE, 0)).then(until("", OPENED))
      .then(forward).then(ifItCan(givesLast)).expect(noMessageComesLate)

  /// Two records stood under one number, and the service took a message that the listener never had. The move there keeps it.
  run unreadOnTheReceivingSideTest = begin(APART).then(beginAnew(SERVICE)).then(until("", OPENED)).expect(noMessageIsLost)

  /// The same, and each side has its message as the copy of a move that was finished, so the other side has none of it.
  run copiesOfAFinishedMoveTest =
    begin({ ...APART, serves: MOVED, holder: NOBODY }).then(beginAnew(SERVICE)).then(until("", OPENED))
      .expect(and { noMessageIsLost, stands(SERVICE, "m1"), stands(SERVICE, "m2") })

  /// The same, and the last one to claim the role did it at the service.
  run newerHolderOnTheReceivingSideTest =
    begin({ ...APART, mail: [] }).then(does("claim", "c", SERVICE)).then(beginAnew(SERVICE)).then(until("", OPENED)).expect(oneHolder)

  /// The holder at the service releases the role, and the one at the listener asks again and hears "held" under that epoch.
  run releaseUnderTheSameEpochTest =
    begin({ ...APART, mail: [], acts: Set("claim", "release") }).then(does("release", "b", SERVICE)).then(does("claim", "a", LISTENER))
      .then(beginAnew(LISTENER)).then(until("", OPENED)).expect(and { oneHolder, now.holder.get(LISTENER).who == NOBODY })

  /// Each side names another holder under one epoch, and no one can say who came last.
  run sameEpochTest =
    begin({ ...APART, mail: [] }).then(beginAnew(SERVICE)).then(until("", OPENED))
      .expect(and { oneHolder, now.holder.get(SERVICE).who == NOBODY })

  /// After two records the first move is given up in its stop. The listener serves again, and the message that the service
  /// took waits there, until the next move opens the service.
  run stopGivenUpAfterTwoRecordsTest =
    begin(APART).then(beginAnew(SERVICE)).then(until("", "cut off the mail here")).then(giveUp)
      .expect(and { noMessageIsLost, now.note.side == LISTENER, not(stands(LISTENER, "m2")), stands(SERVICE, "m2") })
      .then(beginMove).then(opensTheService)
      .expect(and { noMessageIsLost, not(now.apart), stands(SERVICE, "m1"), stands(SERVICE, "m2") })

  /// The end of a message stands still until the listener is cut off. Its mark comes too late to count, so the message goes
  /// over, and the sender hears of no end.
  run slowEndTest =
    begin({ ...PLAIN, holder: NOBODY }).then(beginEnd(0)).then(beginMove).then(until("", "copy the rest"))
      .then({ nondet a = acts.oneOf() mark(a) }).then(until("", OPENED)).then(ifItCan({ nondet a = acts.oneOf() notice(a) }))
      .expect(noMessageEndsAndGoesOn)

  /// What the design accepts after two records: m1 waits at the listener while the holder reads m3 at the service, which was
  /// sent later. The move to the listener brings m1 after it.
  run olderMessageAfterTwoRecordsTest =
    begin({ ...APART, messages: Set("m3") }).then(does("claim", "c", SERVICE)).then(beginAnew(LISTENER)).then(until("", "copy ahead"))
      .then(beginSend("m3", SERVICE)).then({ nondet a = acts.oneOf() writeSend(a, true) }).then(give(SERVICE, 0)).then(give(SERVICE, 1))
      .then(until("", OPENED)).expect(now.seen == Set("m2", "m3"))
      .then(forward).then(givesLast).expect(and { noMessageComesLate, now.seen == Set("m1", "m2", "m3") })

  /// The service has noted a receipt and not deleted the copy yet when a way back begins.
  run receiptBeforeAWayBackTest =
    begin({ ...PLAIN, serves: SERVICE, mail: ["m1"], acts: Set("receipt") }).then(give(SERVICE, 0)).then(confirm("m1"))
      .then(beginMove).then(until("", OPENED)).expect(noReadMessageEnds)

  /// The loss that the design accepts: a send stands still over a whole move, and then the cutoff that would refuse it is
  /// lost. Its message lies unread at the side that the group has left, until its age ends it there.
  run acceptedLossTest =
    begin({ ...PLAIN, loses: Set("mail and its sends") }).then(beginSend("m2", LISTENER)).then(beginMove).then(until("", OPENED))
      .then(lose("mail and its sends", LISTENER)).then({ nondet a = acts.oneOf() writeSend(a, true) }).expect(not(noMessageIsLost))
}
