// The schedules of the suspend records: the three steps that make one, a take between any two of them, the
// second form of a record that is made again, the losses of the leases with and without a backup, a second
// loss, the replicas of the generation before, the wakes of a session that no record matches, and the end
// of a record.
module lease_suspend_schedules {
  import role_epoch as R from "./role_epoch"
  import lease_log.* from "./lease_log"
  import lease_replica.* from "./lease_replica"
  import lease_suspend.* from "./lease_suspend"
  import lease_suspend_state.* from "./lease_suspend_state"

  action from(stage: int): bool = all { R::init, apply(suspendStart(stage)), suspends' = suspendFixture(stage) }
  action init: bool = from(0)
  action step: bool = suspendStep

  def answered(answer: str): bool = suspends.event.answer == answer
  def recordOf(x: str): SuspendRecord = suspends.records.get(x)
  def heldBy(who: str, g: int, count: int): bool = lease.state == "active" and lease.holder == who and lease.pair == { generation: g, count: count }
  def holds: bool = all { suspendRoleHasOneHolder, suspendRecoveryKeepsHolders, suspendUnmatchedIsWoken, suspendMatchedIsNotWoken, suspendGoneMarkWakesEnd }

  run made(before: bool, x: str): bool = before.then(makeRead(x)).then(makeStore(x)).then(makeRewrite(x)).then(makeComplete(x))
  run taken(before: bool, who: str): bool = before.then(takeRead(who)).then(takeMark(who, true)).then(takeCommit(who))
  run recovered(before: bool, restore: bool): bool = before.then(loseLeases(restore)).then(recoverRecords).then(recoverLease)

  // The answer that none waits comes only once the record is complete.
  run threeStepsMakeARecordTest =
    init
      .then(makeRead("s1"))
      .then(makeStore("s1"))
      .expect(recordOf("s1").state == "incomplete" and not(answersNoneWaits(suspends, "s1", lease)))
      .then(makeRewrite("s1"))
      .expect(lease.rev == SUSPEND_HELD.rev + 1 and lease.pair == SUSPEND_HELD.pair)
      .then(makeComplete("s1"))
      .then(noneWaits("s1"))
      .then(stops("s1"))
      .expect(answered("suspended"))
      .then(expires("s1"))
      .then(suspendPass("s1", true))
      .expect(answered("rests") and holds)

  // A claim that read no record fails at the lease that was written again, and finds the record next.
  run claimUnderWayFindsTheRecordTest =
    made(init.then(takeRead("s2")).then(takeMark("s2", true)).expect(answered("absent")), "s1")
      .then(takeCommit("s2"))
      .expect(answered("conflict") and lease.holder == "s1")
      .then(takeRead("s2"))
      .then(takeMark("s2", true))
      .expect(answered("marked"))
      .then(takeCommit("s2"))
      .expect(heldBy("s2", 1, 3) and holds)

  // A take that commits before the lease is written again fails the making, which begins again without
  // the role.
  run takeBeforeTheRewriteWinsTest =
    init
      .then(takeRead("s2"))
      .then(takeMark("s2", true))
      .then(makeRead("s1"))
      .then(makeStore("s1"))
      .then(takeCommit("s2"))
      .expect(answered("granted"))
      .then(makeRewrite("s1"))
      .expect(answered("conflict"))
      .then(makeRead("s1"))
      .then(makeStore("s1"))
      .then(makeComplete("s1"))
      .expect(recordOf("s1") == { ...completeRecord({ id: FIRST_MARK, roles: Map() }), rev: 3 } and holds)

  // While a record is made again it keeps its last complete form, a take marks the role in both, and the
  // making whose record a take marked fails.
  run takeMarksBothFormsTest =
    from(1)
      .then(takeRead("s2"))
      .then(takeMark("s2", true))
      .then(takeStop("s2"))
      .then(makeRead("s1"))
      .then(makeStore("s1"))
      .expect(recordOf("s1").last == leavingIn(roleForm(FIRST_MARK, SUSPEND_HELD.pair), SUSPEND_HELD.pair) and not(entryOf(recordOf("s1").form).leaving))
      .then(suspendPass("s1", true))
      .expect(answered("rests"))
      .then(takeRead("s2"))
      .then(takeMark("s2", true))
      .expect(entryOf(recordOf("s1").form).leaving and entryOf(recordOf("s1").last).leaving)
      .then(makeRewrite("s1"))
      .then(makeComplete("s1"))
      .expect(answered("conflict"))
      .then(takeCommit("s2"))
      .expect(answered("conflict") and lease.holder == "s1" and holds)

  // A lease whose pair is above the record's makes the take wait until the record is made again.
  run takeWaitsForTheRemadeRecordTest =
    made(from(1).then(resumes("s1")).then(claimAgain("s1", true)).then(takeRead("s2")).then(takeMark("s2", true)).expect(answered("remake") and holds), "s1")
      .then(takeRead("s2"))
      .then(takeMark("s2", true))
      .then(takeCommit("s2"))
      .expect(heldBy("s2", 1, 4) and holds)

  // An unread record is no absent one.
  run unreadRecordRefusesTheTakeTest =
    from(1)
      .then(takeRead("s2"))
      .then(takeMark("s2", false))
      .expect(answered("unavailable") and suspends.takes.get("s2") == NO_TAKE and recordOf("s1") == suspendFixture(1).records.get("s1"))

  run lossWithoutABackupGivesTheRoleBackTest =
    recovered(from(1), false)
      .expect(heldBy("s1", 2, 1) and entryOf(recordOf("s1").form).pair == lease.pair and suspendRecordGivesRoleBack)
      .then(suspendPass("s1", true))
      .expect(answered("rests") and holds)

  // The backup names the holder from before s1's claim.
  run recordBeatsAnOlderBackupTest = recovered(from(1), true).expect(heldBy("s1", 2, 1) and answered("record") and holds)

  // The lease of the backup has a higher pair than the record, since s1's next process claimed again.
  run newerLeaseBeatsTheRecordTest =
    recovered(from(1).then(resumes("s1")).then(claimAgain("s1", true)).then(backUp), true)
      .expect(heldBy("s1", 2, 1) and answered("lease") and entryOf(recordOf("s1").form).pair == lease.pair and holds)

  // A committed take is not given back, and since no store names its holder any more, the session is woken.
  run committedTakeIsNotGivenBackTest =
    recovered(taken(from(1), "s2"), false)
      .expect(heldBy("", 2, 0) and recordOf("s1").state == "lost")
      .then(suspendPass("s1", true))
      .expect(suspendLostRoleIsWoken and holds)

  // The same for a take that stopped before its commit. A take that a newer lease shows wakes nobody.
  run stoppedTakeFreesTheRoleTest =
    recovered(from(1).then(takeRead("s2")).then(takeMark("s2", true)).then(takeStop("s2")), true)
      .expect(heldBy("", 2, 0) and recordOf("s1").state == "lost" and holds)
  run newerLeaseShowsTheOtherHolderTest =
    recovered(taken(from(1), "s2").then(backUp), true)
      .expect(heldBy("s2", 2, 1) and recordOf("s1").state == "complete")
      .then(suspendPass("s1", true))
      .expect(answered("rests") and holds)

  // The lease that came back names s1, whose complete record was made again after s2's claim.
  run restoredLeaseOfAnUnnamedRoleIsVacantTest =
    recovered(taken(from(1).then(backUp), "s2").then(makeRead("s1")).then(makeStore("s1")).then(makeComplete("s1")), true)
      .expect(heldBy("", 2, 0) and recordOf("s1").state == "lost" and holds)

  run secondLossBeforeTheNextPassTest = recovered(recovered(from(1), false), true).expect(heldBy("s1", 3, 1) and holds)

  // The recovery stops between the records and the lease, once at another loss, and the next one finds the
  // same holder.
  run recoveryStopsBeforeItsLeaseTest =
    recovered(from(1).then(loseLeases(false)).then(recoverRecords), true).expect(heldBy("s1", 3, 1) and holds)
  run recoveryStopsAfterTheLostRecordTest =
    from(1).then(takeRead("s2")).then(takeMark("s2", true)).then(loseLeases(false)).then(recoverRecords)
      .then(recoveryBeginsAgain).then(recoverRecords).then(recoverLease)
      .expect(heldBy("", 2, 0) and recordOf("s1").state == "lost")
      .then(suspendPass("s1", true))
      .expect(answered("wakes_lost") and holds)

  // A take that read the lease before the loss finds the pair that the recovery wrote, and marks nothing.
  run takeOfTheGenerationBeforeMarksNothingTest =
    recovered(recovered(from(1).then(takeRead("s2")), false).then(takeMark("s2", true)).expect(answered("again")), false)
      .expect(heldBy("s1", 3, 1) and holds)

  // A making that read the leases of an older generation ends, also where the bucket that came back names
  // another holder.
  run makingOfTheGenerationBeforeEndsTest =
    from(1).then(loseLeases(true)).then(makeRead("s1")).then(makeStore("s1")).expect(answered("superseded"))
      .then(recoverRecords).then(recoverLease).expect(heldBy("s1", 2, 1) and holds)

  run missingLeaseTakesNoRoleOutTest = from(1).then(loseLeases(false)).then(makeRead("s1")).then(makeStore("s1")).fail()

  // A lost record waits for a holder of the role that it lost, also while its session's presence is live and
  // for a later mark. A heartbeat after the loss, whose claim failed, changes nothing, so the session that
  // then stops on its old answer is woken.
  run lostRecordWaitsWhileExpiredTest = from(4).then(makeRead("s1")).then(makeStore("s1")).fail()
  run lostRecordWaitsWhileLiveTest = from(5).then(makeRead("s1")).then(makeStore("s1")).fail()
  run lostRecordWaitsForALaterMarkTest =
    from(5).then(loseMark("s1", false)).then(setMark("s1", false, true)).then(makeRead("s1")).then(makeStore("s1")).fail()
  run heartbeatAfterTheLoss: bool =
    made(init, "s1")
      .then(noneWaits("s1"))
      .then(takeRead("s2"))
      .then(takeMark("s2", true))
      .then(takeStop("s2"))
      .then(loseLeases(false))
      .then(recoverRecords)
      .then(recoverLease)
      .then(beats("s1"))
      .expect(suspends.beats.get("s1") == 2)
      .then(stops("s1"))
      .expect(answered("suspended") and suspends.live.contains("s1"))
      .then(makeRead("s1"))
  run heartbeatAfterTheLossMakesNoRecordTest = heartbeatAfterTheLoss.then(makeStore("s1")).fail()
  run heartbeatAfterTheLossStillWakesTest =
    heartbeatAfterTheLoss.then(expires("s1")).then(suspendPass("s1", true)).expect(answered("wakes_lost") and holds)

  // Once the role has a holder again the record goes on: s1 that claimed it, or s2, which leaves s1 without
  // the role and with nothing to be woken for.
  run lostRecordEndsWithItsSessionBackTest =
    made(
      from(4)
        .then(suspendPass("s1", true))
        .expect(answered("wakes_lost"))
        .then(resumes("s1"))
        .then(claimVacant("s1"))
        .expect(heldBy("s1", 2, 1)),
      "s1").then(noneWaits("s1")).expect(recordOf("s1").state == "complete" and keepsRole(recordOf("s1")) and holds)
  run lostRecordEndsWithAnotherHolderTest =
    from(5)
      .then(claimVacant("s2"))
      .then(makeRead("s1"))
      .then(makeStore("s1"))
      .then(makeComplete("s1"))
      .then(expires("s1"))
      .then(suspendPass("s1", true))
      .expect(answered("rests") and recordOf("s1").form.roles == Map() and holds)

  // Where the record was lost too, its first successor needs a heartbeat of the new generation.
  run firstRecordNeedsANewHeartbeatTest = from(6).then(makeRead("s1")).then(makeStore("s1")).fail()
  run lostRecordAndRoleWakeTest = from(6).then(expires("s1")).then(suspendPass("s1", true)).expect(answered("wakes") and holds)
  run firstRecordAfterANewHeartbeatTest =
    made(from(6).then(resumes("s1")).then(claimVacant("s1")), "s1").then(noneWaits("s1")).expect(keepsRole(recordOf("s1")) and holds)

  // The same while a record is made again for a lease that s1's next process claimed: the last complete form
  // had an older pair, and the backup has the pair that the take read.
  run takeWhileTheRecordIsMadeAgainIsNotGivenBackTest =
    recovered(
      taken(from(1).then(resumes("s1")).then(claimAgain("s1", true)).then(makeRead("s1")).then(makeStore("s1")).then(backUp), "s2"),
      true).expect(heldBy("", 2, 0) and recordOf("s1").state == "lost" and holds)

  // A take of a role from a session whose record says lost marks it too: a backup from before the take
  // names s1 at a pair above the one that the lost record kept.
  run takeFromALostRecordIsNotGivenBackTest =
    recovered(taken(from(4).then(resumes("s1")).then(claimVacant("s1")).then(stops("s1")).then(expires("s1")).then(backUp), "s2"), true)
      .expect(heldBy("", 3, 0) and holds)

  // The first record of a mark needs a live presence, so a session whose mark was written again with a
  // higher N is woken. Its earlier record still gives the role back.
  run firstRecordNeedsPresenceTest = from(2).then(makeRead("s1")).then(makeStore("s1")).fail()
  run nextMarkWakesTest =
    recovered(from(2).then(suspendPass("s1", true)).expect(answered("wakes")), false).expect(heldBy("s1", 2, 1) and holds)

  run unknownVisibilityWakesTest = from(1).then(rewriteMark("s1")).then(suspendPass("s1", true)).expect(answered("wakes") and holds)
  run unreadProjectWakesTest = from(1).then(suspendPass("s1", false)).expect(answered("wakes") and holds)
  run unknownScopeWakesTest =
    made(init.then(claimAgain("s1", false)), "s1").expect(not(answersNoneWaits(suspends, "s1", lease)))
      .then(stops("s1")).then(expires("s1")).then(suspendPass("s1", true)).expect(answered("wakes") and holds)

  // The wakes for a mark that is gone end after 72 hours, and with them the record.
  run absentMarkEndsItsRecordTest =
    from(1)
      .then(loseMark("s1", false))
      .then(suspendPass("s1", true))
      .expect(answered("wakes") and recordOf("s1").noted == 1)
      .then(nextDay)
      .then(suspendPass("s1", true))
      .expect(suspendAbsentMarkRecordEnds and recordOf("s1") == NO_RECORD)
      .then(suspendPass("s1", true))
      .expect(answered("rests") and holds)
  run markReadAgainTakesTheNoteOutTest =
    from(1)
      .then(loseMark("s1", false))
      .then(suspendPass("s1", true))
      .then(setMark("s1", false, true))
      .then(suspendPass("s1", true))
      .expect(recordOf("s1").noted == 0)
      .then(nextDay)
      .then(suspendPass("s1", true))
      .expect(answered("wakes") and recordOf("s1") != NO_RECORD and holds)

  // The end of an earlier mark, which a backup of the marks brings back, is no end of this one.
  run endOfAnEarlierMarkIsNoEndTest =
    made(from(1).then(resumes("s1")).then(loseMark("s1", false)).then(setMark("s1", false, true)), "s1")
      .then(stops("s1"))
      .then(expires("s1"))
      .then(loseMark("s1", true))
      .then(suspendPass("s1", true))
      .expect(answered("wakes") and recordOf("s1").noted == 1 and holds)
  run endedMarkEndsItsRecordTest = from(1).then(endMark("s1")).then(suspendPass("s1", true)).expect(answered("ended") and recordOf("s1") == NO_RECORD)

  // A session that runs gets the record of its next mark beside the complete one, which it then replaces.
  run nextMarksRecordReplacesTheLastTest =
    from(1)
      .then(resumes("s1"))
      .then(loseMark("s1", false))
      .then(setMark("s1", true, true))
      .then(makeRead("s1"))
      .then(makeStore("s1"))
      .expect(recordOf("s1").last.id == FIRST_MARK and not(suspendMatchesAt(suspends, "s1", true)))
      .then(makeRewrite("s1"))
      .then(makeComplete("s1"))
      .expect(recordOf("s1").form.id == { ...FIRST_MARK, binding: 2 } and recordOf("s1").last == NO_FORM and holds)

  // No mark protects s1 any more: the reap marks its record too.
  run reapMarksTheRecordTest =
    from(1)
      .then(endMark("s1"))
      .then(takeRead(REAPER))
      .then(takeMark(REAPER, true))
      .expect(entryOf(recordOf("s1").form).leaving)
      .then(takeCommit(REAPER))
      .expect(heldBy("", 1, 3) and holds)
}
