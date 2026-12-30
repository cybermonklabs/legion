// -*- mode: Bluespec; -*-
// Scripted runs of module wayAWritten. The closing is at C. Each passes on the form; each fault's run fails on its
// fault's copy.
module way_a_written_test {
  import wayAWritten.* from "./way_a_written"
  import waFault.* from "./way_a_fault"

  // Where the form refuses a step of a fault, only the fault's copy takes that step and those after it; on the form
  // this one stands for them.
  action noStep: bool = all { wenv' = wenv, judges' = judges, hubs' = hubs, msgs' = msgs, nmsg' = nmsg,
    oldJudged' = oldJudged, leaks' = leaks }
  pure val C = 100
  // The latest message that a judge that stood still judges by the old list when the one NATS server that stands
  // still is its hub (the stale leader's 20 s, the connection, and the hub's HOLD).
  pure val HUBLAST = STALE + LIFE + CLOCK + CLOSING + HOLD - 1

  // r1 signs in 20 s after the closing on a hub whose clock stepped back 60 s, and reads the list from a leader without
  // a quorum, which still shows the project as public. It stands still with its clock, holding its reading and its
  // connection. Under the old count the store's leader changed at the closing to one whose clock leads by `l`.
  action leadBy(l: int): bool = if (l == 0) all { wenv' = wenv, wkeepJudges, wkeepGhost } else leaderChange(l)
  action oldOwnerIn(p: str, l: int): bool =
    winitWith(p)
      .then(wtick(C)).then(wclose).then(leadBy(l))
      .then(wtick(STALE)).then(connect("r1", "h1", CLOCK)).then(readListAs("r1", "public"))
      .then(standStill("r1"))
  action oldOwner(l: int): bool = oldOwnerIn("written", l)
  // r1's hub stands still from the connection's last second for HOLD. A message is written in the second it resumes; the
  // hub passes it on to r1 with what it holds; r1 comes back, judges it by the old list, and the hub still passes on the
  // copy. The message is written HUBLAST (1,099 s) after the closing.
  action fromLastSecond: bool =
    wtick(LIFE + CLOCK + CLOSING - 1).then(hubStill("h1")).then(wtick(HOLD))
  action latestOld(l: int): bool =
    oldOwner(l).then(fromLastSecond).then(wpublish).then(hubResume("h1")).then(comeBack("r1")).then(judgeMsg("r1", 0))

  // The list's leader stands still from the closing for LISTSTILL, wakes and shows the old list for STALE; r1 signs in
  // at the end of that, on a hub whose clock stepped back by `step`, reads the old list and stands still with it. A
  // message is written in its connection's last second; r1 comes back and judges it by the old list.
  action listLeaderOld(p: str, step: int, l: int): bool =
    winitWith(p)
      .then(wtick(C)).then(listStill).then(wclose).then(leadBy(l)).then(wtick(LISTSTILL)).then(listWake)
      .then(wtick(STALE)).then(connect("r1", "h1", step)).then(readListAs("r1", "public")).then(standStill("r1"))
  action listLeaderLatest(step: int, l: int): bool =
    listLeaderOld("written", step, l).then(wtick(LIFE + step + CLOSING - 1)).then(wpublish).then(deliver("r1"))
      .then(comeBack("r1")).then(judgeMsg("r1", 0))
  // With the leader hanging at closing and r1's hub hanging in the connection's last second, the old list is in use up
  // to LAST + HOLD (1,579 s). This scripted control holds against 1,800 s; fault "wait-two-short" (WS5) waits one step
  // less.
  action twoStillLatest =
    listLeaderOld("twoStill", CLOCK, 0).then(wtick(LIFE + CLOCK + CLOSING - 1)).then(hubStill("h1")).then(wtick(HOLD))
      .then(wpublish).then(hubResume("h1")).then(comeBack("r1")).then(judgeMsg("r1", 0))
  // Judges that do not stand still: r1 reads the old list in the last stale second and judges by it while the reading is
  // younger than UNKNOWN; the latest message so judged is written 79 s after the closing. A second later the reading is
  // unknown.
  action honestOld(d: int): bool =
    winitWith("written")
      .then(wtick(C)).then(wclose).then(wtick(STALE)).then(connect("r1", "h1", CLOCK)).then(readListAs("r1", "public"))
      .then(wtick(d)).then(wpublish).then(deliver("r1"))
  // A loss of envoy_private_projects after the switch has ended: the list comes back from a backup from before the
  // closing, without the key. Dispatch still shows the project as private; until the operator confirms, r1's reading on
  // a new connection is unknown and it judges nothing.
  action lostAfterShowing(v: str): bool =
    winitWith("restore")
      .then(wtick(C)).then(wclose).then(wtick(WAIT)).then(wrestore(true))
      .then(connect("r1", "h1", 0)).then(readListAs("r1", v)).then(wpublish).then(deliver("r1"))
  // The case as it stands (480 + 20 + 600, with the 25 s of a closing connection): it holds.
  run listLeaderCaseTest =
    listLeaderLatest(0, 0).expect(WrittenSecrecy and oldLatest == LISTSTILL + STALE + LIFE + CLOSING - 1)
  // LAST (1,184 s): the leader-at-closing order with the hub's clock step at r1's sign-in. It holds.
  run lastMomentCaseTest = listLeaderLatest(CLOCK, 0).expect(WrittenSecrecy and oldLatest == LAST)
  // One second later the hub has ended r1's connection: nothing more reaches r1, and no write of it passes.
  run lastMomentOneLaterCaseTest =
    listLeaderOld("written", CLOCK, 0).then(wtick(LIFE + CLOCK + CLOSING)).then(wpublish).then(comeBack("r1"))
      .expect(not(connAlive("r1")) and not(canPass("r1")) and judges.get("r1").rcv < msgs.get(0).t)
  run twoStillCaseTest = twoStillLatest.expect(WrittenSecrecy and oldLatest == LAST + HOLD)
  run twoStillWaitShortTest = twoStillLatest.expect(WrittenSecrecy)

  // Questions 1 and 2 with the hub as the server that stands still: a second owner that stood still and comes back
  // judges by the old list a message written HUBLAST after the closing.
  run writtenLatestCaseTest = latestOld(0).expect(WrittenSecrecy and oldLatest == HUBLAST)
  // The same with the other owner's takeover: r2 signs in and reads the list after the stale window.
  run secondOwnerCaseTest =
    oldOwner(0)
      .then(wtick(STALE)).then(connect("r2", "h2", 0)).then(readListAs("r2", "private"))
      .then(wtick(LIFE + CLOCK + CLOSING - 1 - STALE)).then(hubStill("h1")).then(wtick(HOLD))
      .then(wpublish).then(hubResume("h1")).then(comeBack("r1")).then(judgeMsg("r1", 0))
      .expect(WrittenSecrecy and oldLatest == HUBLAST)
  // One second later the hub has ended r1's connection: nothing more reaches r1, and no write of it passes.
  run writtenOneLaterCaseTest =
    oldOwner(0).then(fromLastSecond).then(hubResume("h1")).then(wtick(1)).then(wpublish).then(comeBack("r1"))
      .expect(not(connAlive("r1")) and not(canPass("r1")) and judges.get("r1").rcv < msgs.get(0).t)
  run honestLatestCaseTest = honestOld(UNKNOWN - 1).then(judgeMsg("r1", 0))
    .expect(WrittenSecrecy and oldLatest == STALE + UNKNOWN - 1)
  run honestOneLaterCaseTest = honestOld(UNKNOWN).expect(not(readingValid("r1")))

  // The old count (fault "old-count", WS6) by the store's two times: a new leader whose clock leads by 60 s shortens it
  // enough for the last moment's message to count as written after the showing. Dispatch's own count uses no NATS time.
  run oldCountLeadTest =
    (if (FAULT == "old-count") listLeaderLatest(CLOCK, MAXLEAD) else listLeaderLatest(CLOCK, 0)).expect(WrittenSecrecy)

  // A restore of the list 300 s after the closing, the key's time kept; the operator confirms 100 s later. Readings in
  // between are unknown, and Dispatch counts from the `confirmed` key's time: a message written WAIT after the
  // confirmation counts as written after the showing, one a second earlier does not.
  run restoreCaseTest =
    oldOwnerIn("restore", 0)
      .then(wtick(300 - STALE)).then(wrestore(false)).then(connect("r2", "h2", 0)).then(readListAs("r2", NOREAD))
      .then(wtick(100)).then(wconfirm).then(readListAs("r2", "private"))
      .then(wtick(WAIT - 1)).then(wpublish).then(wtick(1)).then(wpublish)
      .expect(WrittenSecrecy and countFrom == C + 400 and not(msgs.get(0).priv) and msgs.get(1).priv)
  // The latest case of r1 with that restore during the wait.
  run restoreLatestCaseTest =
    oldOwnerIn("restore", 0)
      .then(wtick(300 - STALE)).then(wrestore(true)).then(wtick(100)).then(wconfirm)
      .then(wtick(LIFE + CLOCK + CLOSING - 1 - (300 - STALE) - 100)).then(hubStill("h1")).then(wtick(HOLD))
      .then(wpublish).then(hubResume("h1")).then(comeBack("r1")).then(judgeMsg("r1", 0))
      .expect(WrittenSecrecy and oldLatest == HUBLAST and countFrom == C + 400)
  run lostAfterShowingCaseTest =
    lostAfterShowing(NOREAD).expect(WrittenSecrecy and shownNow and msgs.get(0).priv and not(readingValid("r1")))
  // Fault "no-synced" (WS7): the restored list is read without `synced`, as it is; the project, without its key, is
  // public, and r1 judges by that a message written after the showing.
  run noSyncedTest =
    (if (FAULT == "no-synced") lostAfterShowing("public").then(judgeMsg("r1", 0)) else lostAfterShowing(NOREAD))
      .expect(WrittenSecrecy)

  // Fault "wait-short": a wait one step below the last moment; the message written LAST after the closing counts as
  // written after the showing.
  run waitShortTest = listLeaderLatest(CLOCK, 0).expect(WrittenSecrecy)
  // Fault "list-carried": r1 comes back in each connection's last second, signs in again and keeps its old reading;
  // standing still again, it judges by the old list a message written WAIT after the closing on its third connection.
  run listCarriedTest =
    oldOwner(0).then(wtick(LIFE + CLOCK + CLOSING - 1)).then(comeBack("r1")).then(connect("r1", "h1", CLOCK))
      .then(standStill("r1")).then(wtick(LIFE + CLOCK + CLOSING - 1)).then(comeBack("r1"))
      .then(connect("r1", "h1", CLOCK)).then(standStill("r1"))
      .then(wtick(WAIT - 2 * (LIFE + CLOCK + CLOSING - 1) - STALE)).then(wpublish).then(deliver("r1"))
      .then(comeBack("r1")).then(if (FAULT == "list-carried") judgeMsg("r1", 0) else noStep)
      .expect(WrittenSecrecy)
  // Fault "direct-get" (WS4): a judge reads the list by a direct get from a follower that lags, which still shows the
  // old list. r1, on a connection that starts after the showing, reads it so and judges by it a message written then.
  run directGetTest =
    winitWith("written").then(wtick(C)).then(wclose).then(wtick(WAIT)).then(connect("r1", "h1", 0))
      .then(if (FAULT == "direct-get") readListAs("r1", "public").then(wpublish).then(deliver("r1"))
        .then(judgeMsg("r1", 0)) else noStep)
      .expect(WrittenSecrecy)
}
