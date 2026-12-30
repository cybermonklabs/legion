// -*- mode: Bluespec; -*-
module way_a_privacy_test {
  import wayA.* from "./way_a"
  import wayARuns.* from "./way_a_runs"
  import waFault.* from "./way_a_fault"

  // Where the form refuses a step of a fault, only the fault's copy takes that step and those after it; on the form
  // this one stands for them.
  action noStep: bool = all { env' = env, log' = log, mbox' = mbox, bkt' = bkt, backup' = backup, nodes' = nodes,
    rd' = rd, wire' = wire, ses' = ses, priv' = priv, ghost' = ghost }

  // W1: the read service judges u3 for s2 before the closing and pauses; after P counts as private it sends the old
  // answer on its next connection.
  run oldAnswerOnNewConnTest =
    initProfile("readPause").then(s2GetsU3).then(pushAny).then(storeAny).then(qJudge("s2", 1)).then(qPause).then(close)
      .then(waitOut).then(barrier("r1")).then(qResume).then(qConnect(false))
      .then(if (FAULT == "old-answer-new-conn") sendAny.then(deliverAny) else noStep)
      .expect(LiveSecrecy)

  // W2: r1 judged u3 for s2 before the closing; just before its connection ends it sends the copy, and the hub server
  // stands still for 240 s. With a wait of the connection's life plus the stale leader's time, the empty write comes
  // first.
  run waitWithoutMarginTest =
    initProfile("lateCopy").then(s2GetsU3).then(close).then(tick(STALL)).then(tick(STALL)).then(tick(MIN)).then(pushAny)
      .then(tick(MIN)).then(r1Again).then(tick(LEADER))
      .then(if (FAULT == "wait-without-margin") barrier("r1").then(storeAny) else noStep)
      .expect(LateCopySecrecy)

  // W3: the read service serves on a connection without an end; it judges u3 for s2 before the closing, pauses, and
  // sends after P counts as private.
  run endlessConnectionTest =
    initProfile("readPause").then(s2GetsU3).then(pushAny).then(storeAny).then(tick(LIFE))
      .then(if (FAULT == "endless-ok") qConnect(true).then(qRead(false)).then(qJudge("s2", 1)).then(qPause)
        .then(close).then(tick(FULL_WAIT)).then(r1Again).then(barrier("r1")).then(qResume).then(sendAny)
          .then(deliverAny) else noStep)
      .expect(LiveSecrecy)

  // W5: a stream without quorum takes r1's copy of u3 for s2; with no empty write at the end of the wait, P counts as
  // private while the copy waits, and the stream stores it after.
  run noBarrierTest =
    initProfile("noQuorum").then(s2GetsU3).then(pushAny).then(takeAny).then(close).then(waitOut)
      .then(if (FAULT == "no-barrier") barrier("r1").then(storeAny) else noStep)
      .expect(LateCopySecrecy)

  // W6: r1 judged u3 for s2 before the closing; its connection ends before the client sent the copy, and the client
  // sends it on the next connection after P counts as private.
  run clientResendTest =
    initProfile("lateCopy").then(s2GetsU3).then(close).then(waitOut).then(barrier("r1"))
      .then(if (FAULT == "client-resend") pushAny.then(storeAny) else noStep)
      .expect(LateCopySecrecy)

  // W7 on fan-out's path: P closes at c = 105; 15 s later r1 reads the list from a leader without a quorum, which still
  // shows P public. r1's connection ends at 120 (c + 75 s), and r1 signs in on a hub server whose clock stepped back.
  // Keeping the old list on the new connection, r1 judges u3 for s2 at the list's 60th second and pauses. It sends the
  // copy in the closing connection's last 25 s, and the hub server holds it 395 s: it is stored at c + 1150 s. Its live
  // push is held 395 s at the leader, 395 s at s2's server and QUEUE in s2's queue: it reaches s2 50 s after the empty
  // write. (W7 on the read service's path no longer breaks: its text has one hold, and the wait now covers it with
  // room.)
  run newConnKeepsListTest =
    initProfile("lateCopy").then(publish("A")).then(tick(105)).then(close).then(tick(3)).then(readList("r1", true))
      .then(tick(MIN)).then(reconnectAt("r1", CLOCK)).then(readIds("r1"))
      .then(if (FAULT == "new-conn-keeps-list") handle("r1", "s2", false).then(handle("r1", "s2", false))
        .then(handle("r1", "s2", false)).then(pause("r1")).then(tick(LIFE)).then(tick(MIN)).then(tick(4))
          .then(resume("r1")).then(pushAny).then(tick(1)).then(r1Again).then(tick(STALL)).then(tick(MIN))
            .then(tick(MIN)).then(tick(6)).then(storeAny).then(tick(HOLD)).then(forwardAny).then(tick(HOLD))
              .then(forwardAny).then(r1Again).then(tick(QUEUE - 10)).then(barrier("r1")).then(tick(10))
                .then(deliverAny) else noStep)
      .expect(LiveSecrecy)

  // W9: with a wait 5 s short of the store's sum, the empty write comes at c + 1095 s, and the latest late copy is
  // stored after it; the latest late text reaches its session after it.
  run marginShortTest =
    latestCopy.then(if (FAULT == "margin-short") barrier("r1").then(storeAny) else noStep).expect(LateCopySecrecy)
  run marginShortReadTest =
    latestText.then(if (FAULT == "margin-short") barrier("r1").then(deliverAny) else noStep).expect(LiveSecrecy)

  // W10: with a wait 5 s short of the landing's sum, the empty write comes while the latest live push of
  // the latest late copy still waits in the slow session's queue.
  run liveShortTest =
    latestCopy.then(storeAny).then(pushHeldToTheEnd)
      .then(if (FAULT == "live-short") barrier("r1").then(deliverAny) else noStep)
      .expect(LiveSecrecy)

  // V3, the stale read up to and including 20 s: the latest late copy is stored at c + 1100 s, and its latest live
  // push reaches the session in the same step as the empty write, with nothing to order them. (On the read service's
  // path the latest text arrives at c + 1100 s, long before the empty write.)
  run staleAtTwentyTest =
    (if (FAULT == "stale-inclusive") latestCopyAt(116).then(storeAny).then(pushHeldToTheEnd).then(barrier("r1"))
      .then(deliverAny) else latestCopy)
      .expect(LiveSecrecy)

  // ReadPause's case: the read service judged u3 for s2 before the closing and is paused with it after P counts as
  // private; it cannot send it on a later connection.
  run readPausedCaseTest =
    initProfile("readPause")
      .then(s2GetsU3).then(pushAny).then(storeAny)
      .then(qJudge("s2", 1)).then(qPause)
      .then(close)
      .then(waitOut)
      .then(barrier("r1"))
      .expect(readPausedSeen and allHold)

  // The wait leaves nothing spare: the latest late copy is stored at c + 1095 s, and its live push, held to the end
  // of each hop, reaches s2 5 s before the empty write. The 5 s are the step's rounding of "less than 20 s" for the
  // stale leader's read.
  run latestCopyCaseTest =
    latestCopy.then(storeAny).then(pushHeldToTheEnd).then(deliverAny).then(tick(1)).then(barrier("r1"))
      .expect(allHold and priv.counted and env.now == priv.closedAt + FULL_WAIT
        and mbox.copies.exists(c => c.st == priv.closedAt + STORE_WAIT - 1))
  // The read service's latest late text reaches its session at c + 1095 s, long before the empty write.
  run latestTextCaseTest =
    latestText.then(deliverAny).then(tick(FULL_WAIT - STORE_WAIT + 1)).then(r1Again).then(barrier("r1"))
      .expect(allHold and priv.counted and env.now == priv.closedAt + FULL_WAIT)

  // Fault W11, the wait of 1,100 s: the latest late copy is stored 5 s before the empty write, and its live push
  // reaches s2 after P counts as private.
  run livePushLateFindingTest =
    latestCopy.then(storeAny).then(tick(1))
      .then(if (FAULT == "wait-1100") barrier("r1").then(forwardAny).then(forwardAny).then(deliverAny) else noStep)
      .expect(LiveSecrecy)
  // The latest such delivery under fault W11: the live push held to the end of each hop reaches s2 5 s before the
  // landing's sum, 785 s + QUEUE after the empty write.
  run livePushLatestFindingTest =
    latestCopy.then(storeAny).then(tick(1))
      .then(if (FAULT == "wait-1100") barrier("r1").then(tick(HOLD - 1)).then(forwardAny).then(tick(HOLD))
        .then(forwardAny).then(tick(QUEUE)).then(deliverAny) else noStep)
      .expect(LiveSecrecy)
}
