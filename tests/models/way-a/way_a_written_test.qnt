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

  // r1 signs in 20 s after the closing on a hub whose clock stepped back 60 s, and reads the list from a leader without
  // a quorum, which still shows the project as public. It stands still with its clock, holding its reading and its
  // connection.
  action oldOwnerIn(p: str): bool =
    winitWith(p)
      .then(wtick(C)).then(wclose)
      .then(wtick(STALE)).then(connect("r1", "h1", CLOCK)).then(readListAs("r1", "public"))
      .then(standStill("r1"))
  action oldOwner: bool = oldOwnerIn("written")
  // r1's hub stands still from the connection's last second for HOLD.
  action fromLastSecond: bool =
    wtick(LIFE + CLOCK + CLOSING - 1).then(hubStill("h1")).then(wtick(HOLD))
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

  // The list's leader stands still from the closing for LISTSTILL, wakes and shows the old list for STALE; r1 signs in at
  // the end of that, on a hub whose clock stepped back 60 s, reads the old list and stands still with it. One second
  // after the connection's last the hub has ended it: nothing more reaches r1, and no write of it passes.
  run lastMomentOneLaterCaseTest =
    winitWith("written")
      .then(wtick(C)).then(listStill).then(wclose).then(wtick(LISTSTILL)).then(listWake)
      .then(wtick(STALE)).then(connect("r1", "h1", CLOCK)).then(readListAs("r1", "public")).then(standStill("r1"))
      .then(wtick(LIFE + CLOCK + CLOSING)).then(wpublish).then(comeBack("r1"))
      .expect(not(connAlive("r1")) and not(canPass("r1")) and judges.get("r1").rcv < msgs.get(0).t)

  // The same when r1's hub has stood still for HOLD from the connection's last second: once it has resumed and a second
  // has passed, the connection is over.
  run writtenOneLaterCaseTest =
    oldOwner.then(fromLastSecond).then(hubResume("h1")).then(wtick(1)).then(wpublish).then(comeBack("r1"))
      .expect(not(connAlive("r1")) and not(canPass("r1")) and judges.get("r1").rcv < msgs.get(0).t)
  run honestLatestCaseTest = honestOld(UNKNOWN - 1).then(judgeMsg("r1", 0))
    .expect(WrittenSecrecy and oldLatest == STALE + UNKNOWN - 1)
  run honestOneLaterCaseTest = honestOld(UNKNOWN).expect(not(readingValid("r1")))

  // A restore of the list 300 s after the closing, the key's time kept; the operator confirms 100 s later. Readings in
  // between are unknown, and Dispatch counts from the `confirmed` key's time: a message written WAIT after the
  // confirmation counts as written after the showing, one a second earlier does not.
  run restoreCaseTest =
    oldOwnerIn("restore")
      .then(wtick(300 - STALE)).then(wrestore(false)).then(connect("r2", "h2", 0)).then(readListAs("r2", NOREAD))
      .then(wtick(100)).then(wconfirm).then(readListAs("r2", "private"))
      .then(wtick(WAIT - 1)).then(wpublish).then(wtick(1)).then(wpublish)
      .expect(WrittenSecrecy and countFrom == C + 400 and not(msgs.get(0).priv) and msgs.get(1).priv)
  run lostAfterShowingCaseTest =
    lostAfterShowing(NOREAD).expect(WrittenSecrecy and shownNow and msgs.get(0).priv and not(readingValid("r1")))
  // Fault "no-synced" (WS7): the restored list is read without `synced`, as it is; the project, without its key, is
  // public, and r1 judges by that a message written after the showing.
  run noSyncedTest =
    (if (FAULT == "no-synced") lostAfterShowing("public").then(judgeMsg("r1", 0)) else lostAfterShowing(NOREAD))
      .expect(WrittenSecrecy)

  // Fault "list-carried": r1 comes back in each connection's last second, signs in again and keeps its old reading;
  // standing still again, it judges by the old list a message written WAIT after the closing on its third connection.
  run listCarriedTest =
    oldOwner.then(wtick(LIFE + CLOCK + CLOSING - 1)).then(comeBack("r1")).then(connect("r1", "h1", CLOCK))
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
