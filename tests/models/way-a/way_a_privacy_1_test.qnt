// -*- mode: Bluespec; -*-
module way_a_privacy_1_test {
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

  // W7 on fan-out's path: P closes at c = 105; 15 s later r1 reads the list from a leader without a quorum, which still
  // shows P public. r1's connection ends at 120 (c + 75 s), and r1 signs in on a hub server whose clock stepped back.
  // Keeping the old list on the new connection, r1 judges u3 for s2 at the list's 60th second and pauses. It sends the
  // copy in the closing connection's last 25 s, and the hub server holds it 395 s: it is stored at c + 1150 s. Its live
  // push is held 395 s at the leader, 395 s at s2's server and QUEUE in s2's queue: it reaches s2 50 s after the empty
  // write.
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
}
